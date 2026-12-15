// Package pool is the machine's shared budget (libraries/nexus/source/steward/contract/Commands.md, run, The pool): one
// pool of tokens per machine that every steward takes from the same way, whatever language it is written in, so a Go
// steward and a TypeScript steward running side by side share one machine rather than each taking every core.
//
// Every heavy command on a machine, of any size, a test run, a build, a commit gate, takes a token before it starts.
// Unheld, every command takes every core, so a dozen at once on sixteen cores held the load at 110 to 180, a 27 second
// gate took 7 to 10 minutes, a package's processor time grew about nineteen times, tests' wall-clock deadlines failed,
// and a person's typing lagged.
//
// This file holds the protocol's pure rules, which libraries/nexus/source/steward/pool/tests/PoolCases.json holds every
// implementation to: the names of the files, the ladder, the order of the line, who takes a token and who borrows. The
// files they act on live in tokens_unix.go, and share.go waits in line and takes a share.
package pool

import (
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Priority is a rung of the ladder: a run's place in line and how much of the machine it may take.
type Priority string

// The ladder's rungs, highest first.
const (
	PriorityNow    Priority = "Now"
	PriorityMust   Priority = "Must"
	PriorityShould Priority = "Should"
	PriorityWant   Priority = "Want"
	PriorityIdea   Priority = "Idea"
)

// Priorities are the ladder, highest first, the order the line is served in.
var Priorities = []Priority{PriorityNow, PriorityMust, PriorityShould, PriorityWant, PriorityIdea}

// DefaultPriority is the rung a run takes when neither --priority nor STEWARD_PRIORITY names one.
const DefaultPriority = PriorityShould

// UnsortedPriority is what a task board calls a task not yet sorted, which reads as DefaultPriority.
const UnsortedPriority = "Sort"

// The variables the pool reads and sets. A runner sets STEWARD_PRIORITY from whatever it knows, and --priority wins
// over it. STEWARD_POOL_DIRECTORY and STEWARD_POOL_TOKENS name the machine's pool rather than anything about a run.
// STEWARD_POOL_TOKEN_HELD and STEWARD_POOL_CORES are set in the environment of every command a run starts.
const (
	VariablePriority  = "STEWARD_PRIORITY"
	VariableDirectory = "STEWARD_POOL_DIRECTORY"
	VariableTokens    = "STEWARD_POOL_TOKENS"
	// VariableTokenHeld marks a held share, so a steward started beneath it runs inside its parent's share and takes no
	// token, which would count the same work twice and could deadlock a pool its parent already filled.
	VariableTokenHeld = "STEWARD_POOL_TOKEN_HELD"
	// VariableCores holds the cores a share's tokens are worth, borrowed ones included, so a command that sizes its own
	// parallelism runs that wide.
	VariableCores = "STEWARD_POOL_CORES"
)

// TokenHeldValue is VariableTokenHeld's one value. Its readers ask only whether it is set, and a value naming the token
// would move the cached result of every test that reads it whenever its run held another token.
const TokenHeldValue = "Held"

// VariableGoThreads is the variable a Go command takes its threads from, which a share that doesn't hold every token
// sets for a go it starts, beside the -p on its line (GoShare).
const VariableGoThreads = "GOMAXPROCS"

// TokensMost is the most tokens a pool may hold, far past any machine's cores divided by four.
const TokensMost = 4096

// LineDirectory is the directory in the pool's that holds the line.
const LineDirectory = "queue"

// LockByte is the byte of a token's or a ticket's file that its fcntl write lock covers, one byte long: SQLite's
// reserved byte, the one its `BEGIN IMMEDIATE` takes, at 2^30 + 1, past any byte a file the pool writes holds. So a
// steward with SQLite at hand takes the token as SQLite's write lock on the file, and this package takes the byte
// itself, and either refuses the other.
const LockByte = 1073741825

// niceness is how nice a run makes the command it starts, by rung. Now and Must run at the normal scheduling priority;
// Should at 10, where tests compiling on every core still take every idle cycle and yield to what a person is doing;
// Want and Idea nicer still. Giving way is niceness and not borrowing: a running command is never paused or stopped for
// another, since a steward signals only what it started.
var niceness = map[Priority]int{
	PriorityNow:    0,
	PriorityMust:   0,
	PriorityShould: 10,
	PriorityWant:   15,
	PriorityIdea:   19,
}

// rungDigits are the digit a rung's tickets begin with, so the line sorts by rung first.
var rungDigits = map[Priority]string{
	PriorityNow:    "1",
	PriorityMust:   "2",
	PriorityShould: "3",
	PriorityWant:   "4",
	PriorityIdea:   "5",
}

// aloneMark ends a ticket's name for a run that waits to hold every token.
const aloneMark = "-alone"

// ticketNamePattern is a ticket's name: its rung's digit, its arrival in nanoseconds since the Unix epoch as 20 digits,
// the waiting process's id, and the alone mark for a run that waits to hold every token.
var ticketNamePattern = regexp.MustCompile(`^([1-5])-([0-9]{20})-([1-9][0-9]*)(-alone)?$`)

// tokensPattern is STEWARD_POOL_TOKENS's grammar: a whole number in decimal digits with no leading zero.
var tokensPattern = regexp.MustCompile(`^[1-9][0-9]*$`)

// deadlinePattern is a deadline as a person writes one: hours, minutes and seconds, each a whole number given at most
// once, in that order, as 90s, 15m or 1h30m.
var deadlinePattern = regexp.MustCompile(`^(?:([0-9]+)h)?(?:([0-9]+)m)?(?:([0-9]+)s)?$`)

// DeadlineLongest is the longest --deadline, a day.
const DeadlineLongest = 24 * time.Hour

// deadlinePartLargest is the largest number any one part of a deadline may name, so adding them up never overflows.
const deadlinePartLargest = 86400

// ReadPriority reads a priority's text as spelled: one of the ladder's rungs, or Sort, which reads as DefaultPriority.
// Anything else answers false, and is refused, since a variable that can't be read is never read as unset.
func ReadPriority(text string) (Priority, bool) {
	if text == UnsortedPriority {
		return DefaultPriority, true
	}
	if slices.Contains(Priorities, Priority(text)) {
		return Priority(text), true
	}
	return "", false
}

// ReadPriorityAnyCase reads a priority as --priority takes it, without regard to case, as a person types a choice.
func ReadPriorityAnyCase(text string) (Priority, bool) {
	if strings.EqualFold(text, UnsortedPriority) {
		return DefaultPriority, true
	}
	for _, priority := range Priorities {
		if strings.EqualFold(text, string(priority)) {
			return priority, true
		}
	}
	return "", false
}

// ReadDeadline reads `run --deadline`'s text, answering false for one that doesn't read, names no time, or is past a
// day. A deadline counts from when the command starts, never from when the run joined the line, since waiting is not
// running.
func ReadDeadline(text string) (time.Duration, bool) {
	match := deadlinePattern.FindStringSubmatch(text)
	if text == "" || match == nil {
		return 0, false
	}
	var seconds int64
	for index, unit := range []int64{3600, 60, 1} {
		if match[index+1] == "" {
			continue
		}
		part, failure := strconv.ParseInt(match[index+1], 10, 64)
		if failure != nil || part > deadlinePartLargest {
			return 0, false
		}
		seconds += part * unit
	}
	deadline := time.Duration(seconds) * time.Second
	if deadline < time.Second || deadline > DeadlineLongest {
		return 0, false
	}
	return deadline, true
}

// Niceness is how nice a run of priority makes the command it starts.
func Niceness(priority Priority) int {
	return niceness[priority]
}

// DefaultTokens are the tokens a pool holds when STEWARD_POOL_TOKENS names none: the cores divided by four, rounded
// down, and at least one.
func DefaultTokens(cores int) int {
	return max(1, cores/4)
}

// ReadTokens reads STEWARD_POOL_TOKENS: a whole number from 1 to TokensMost in decimal digits, answering false for
// anything else, which is refused.
func ReadTokens(text string) (int, bool) {
	if !tokensPattern.MatchString(text) || len(text) > len(strconv.Itoa(TokensMost)) {
		return 0, false
	}
	tokens, failure := strconv.Atoi(text)
	if failure != nil || tokens > TokensMost {
		return 0, false
	}
	return tokens, true
}

// CoresWorth are the cores held tokens of a pool of tokens are worth on a machine of cores: their share of the cores,
// rounded down, and at least one.
func CoresWorth(cores int, tokens int, held int) int {
	return max(1, cores*held/tokens)
}

// GoShare is how a Go command runs on cores: threads, its `GOMAXPROCS`, the threads each of its processes uses, is the
// largest whole number whose square is at most cores and which divides them, and packages, its -p, how many packages
// it builds or tests at once, is cores divided by that. `GOMAXPROCS` alone is no budget, since go's -p defaults to it:
// eight meant up to eight test binaries at eight threads each, and the load stayed at 107 to 140 on sixteen cores. So a
// share costs about -p times `GOMAXPROCS` threads, and a lone long test binary gains threads as a run widens. A run
// holding every token, as measure and `run --alone` do, shares the machine with nothing, so it sets neither, sets
// false, and Go takes the whole machine as it would unheld.
func GoShare(cores int, holdsEveryToken bool) (packages int, threads int, sets bool) {
	if holdsEveryToken {
		return 0, 0, false
	}
	threads = 1
	for candidate := 1; candidate*candidate <= cores; candidate++ {
		if cores%candidate == 0 {
			threads = candidate
		}
	}
	return max(1, cores/threads), threads, true
}

// DefaultDirectory is the pool's directory when STEWARD_POOL_DIRECTORY names none: steward/pool in the user cache
// directory under accountHome, the home the user database names for the account, on system, as Go's GOOS names it.
// Never `HOME` or `XDG_CACHE_HOME`: a run with `HOME` pointed at a scratch directory opened a pool of its own and ran
// outside the machine's, and so did a cache moved by `XDG_CACHE_HOME`.
func DefaultDirectory(system string, accountHome string) string {
	switch system {
	case "darwin":
		return filepath.Join(accountHome, "Library", "Caches", "steward", "pool")
	case "windows":
		return filepath.Join(accountHome, "AppData", "Local", "steward", "pool")
	}
	return filepath.Join(accountHome, ".cache", "steward", "pool")
}

// TokenFileName is the file whose lock is token number token, counted from 1.
func TokenFileName(token int) string {
	return "slot-" + strconv.Itoa(token) + ".lock"
}

// HolderFileName is the file beside a token's lock that names its holder for a person. It is never read as the lock,
// which a run killed outright lets go of while its holder file stays.
func HolderFileName(token int) string {
	return "slot-" + strconv.Itoa(token) + ".holder"
}

// Ticket is a run waiting in line, as its ticket's name says it.
type Ticket struct {
	Priority Priority
	// ArrivalNanoseconds is when it joined the line, in nanoseconds since the Unix epoch.
	ArrivalNanoseconds uint64
	ProcessIdentifier  int
	// Alone says it waits to hold every token.
	Alone bool
}

// TicketName is a ticket's name, which sorts by rung, then arrival, then process, so the names sort in the order the
// line is served.
func TicketName(ticket Ticket) string {
	name := fmt.Sprintf("%s-%020d-%d", rungDigits[ticket.Priority], ticket.ArrivalNanoseconds, ticket.ProcessIdentifier)
	if ticket.Alone {
		name += aloneMark
	}
	return name
}

// ReadTicketName reads the ticket a name says, answering false for a name no steward writes, which still waits in line
// where it sorts. An arrival past what 64 bits hold is a name no steward writes either, since no clock reads that far.
func ReadTicketName(name string) (Ticket, bool) {
	match := ticketNamePattern.FindStringSubmatch(name)
	if match == nil {
		return Ticket{}, false
	}
	arrival, failure := strconv.ParseUint(match[2], 10, 64)
	if failure != nil {
		return Ticket{}, false
	}
	processIdentifier, failure := strconv.Atoi(match[3])
	if failure != nil {
		return Ticket{}, false
	}
	for priority, digit := range rungDigits {
		if digit == match[1] {
			return Ticket{Priority: priority, ArrivalNanoseconds: arrival, ProcessIdentifier: processIdentifier, Alone: match[4] != ""}, true
		}
	}
	return Ticket{}, false
}

// LineOrder are live tickets' names in the order the line is served: by name, byte by byte, so by rung, then by arrival.
// The line keeps the order: waiters that each took the first lock they found free served whoever looked first, and a
// run waited twenty minutes behind runs that arrived after it.
func LineOrder(names []string) []string {
	ordered := slices.Clone(names)
	slices.Sort(ordered)
	return ordered
}

// LineState is what a waiting run sees when it looks at the pool.
type LineState struct {
	Tokens int
	// Free are the tokens no run holds.
	Free int
	// Holding are the tokens this run holds already, which only a run waiting to hold every token keeps while it waits.
	Holding int
	// Ahead are the live tickets ahead of this run's, in the line's order.
	Ahead []string
}

// TokensToTake is how many tokens a waiting run of priority takes on this look, alone when it waits to hold every
// token. No one passes a run waiting to hold every token, and only as many runs as there are free tokens, counted from
// the front of the line, may take one, so no one later in line passes them. An Idea takes a token only when the pool is
// idle, no token held, and no one waits ahead of it. A run waiting to hold every token takes every free one once it is
// first in line, and keeps them while it waits for the rest; an Idea doing so starts only on an idle pool.
func TokensToTake(priority Priority, alone bool, state LineState) int {
	for _, name := range state.Ahead {
		if ticket, readable := ReadTicketName(name); readable && ticket.Alone {
			return 0
		}
	}
	if alone {
		if len(state.Ahead) > 0 {
			return 0
		}
		if priority == PriorityIdea && state.Holding == 0 && state.Free < state.Tokens {
			return 0
		}
		return state.Free
	}
	if priority == PriorityIdea {
		if len(state.Ahead) == 0 && state.Free == state.Tokens {
			return 1
		}
		return 0
	}
	if len(state.Ahead) < state.Free {
		return 1
	}
	return 0
}

// TokensToBorrow is how many of the free tokens a run that has taken its own borrows, and so how much wider it runs. A
// run alone on an idle machine uses it rather than a quarter of it: a whole-module gate alone on sixteen cores,
// borrowing nothing, averaged 3.7 of them with three tokens free the whole time. Now borrows every free token. Must
// borrows all but one, so a run that arrives next starts at once rather than waiting out a borrower. Should borrows all
// but one too, and only when no one waits, since the free tokens are theirs, in the line's order. Want and Idea never
// borrow.
func TokensToBorrow(priority Priority, free int, othersWaiting int) int {
	switch priority {
	case PriorityNow:
		return free
	case PriorityMust:
		return max(0, free-1)
	case PriorityShould:
		if othersWaiting == 0 {
			return max(0, free-1)
		}
	}
	return 0
}
