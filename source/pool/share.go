package pool

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

// DefaultLookInterval is how long a waiting run waits between its looks at the line and the tokens: a token freed is
// taken within a second, which a run of minutes never notices.
const DefaultLookInterval = time.Second

// Host is what a run reads of the machine and the process it runs in to take part in the pool. FromProcess gives the
// real one; a test gives its own, so no test sets its own process's niceness or reads the account's home. Its zero
// value is no pool at all, and TakeShare answers that.
type Host struct {
	// System is the operating system as Go's GOOS names it, which says where the default pool lives.
	System string
	// ProcessIdentifier is this process's id, which its tickets name.
	ProcessIdentifier int
	// AccountHome answers the home the user database names for the account, never `HOME`.
	AccountHome func() (string, error)
	// Cores answers how many processors this process may run on.
	Cores func() int
	// SetNiceness makes this process, and so the command it starts next, at least that nice, keeping a niceness it
	// already has past it.
	SetNiceness func(niceness int) error
	// Now reads the clock a ticket's arrival is taken from.
	Now func() time.Time
	// LookInterval is how long a waiting run waits between its looks. Zero is DefaultLookInterval.
	LookInterval time.Duration
	// WaitLongest is how long a run waits in line before it stops waiting, as its waiting context ending would stop it.
	// Zero waits as long as the line takes, as a real run does. A test's host sets a few seconds, so a pool that never
	// serves a run fails the test in seconds, saying so, rather than at go test's own timeout.
	WaitLongest time.Duration
	// Directory is the pool's directory when STEWARD_POOL_DIRECTORY names none, in place of the account's: a test's own.
	// Empty is the account's default (DefaultDirectory).
	Directory string
}

// FromProcess is the Host of the running process.
func FromProcess() Host {
	return Host{
		System:            runtime.GOOS,
		ProcessIdentifier: os.Getpid(),
		AccountHome:       accountHome,
		Cores:             runtime.NumCPU,
		SetNiceness:       SetNiceness,
		Now:               time.Now,
	}
}

// accountHome is the home the user database names for this process's account, looked up by its id. Never user.Current,
// which reads `HOME` when the database doesn't answer, so a run with `HOME` pointed at a scratch directory would open
// a pool of its own and run outside the machine's.
func accountHome() (string, error) {
	account, failure := user.LookupId(strconv.Itoa(os.Getuid()))
	if failure != nil {
		return "", failure
	}
	if account.HomeDir == "" {
		return "", errors.New("the user database names no home for this account")
	}
	return account.HomeDir, nil
}

// Request is what a share of the pool is taken for.
type Request struct {
	// Subject is the command asking, as what it says on standard error begins: `steward run`, `steward measure`.
	Subject  string
	Priority Priority
	// Alone waits until the share holds every token.
	Alone bool
	// What is what the share runs, which its holder files name for a person.
	What string
	// InsideShare says the run was started inside a share another run holds, with VariableTokenHeld set: it takes no
	// token, joins no line, borrows nothing and leaves its niceness as it is.
	InsideShare bool
	// CoresNamed says VariableCores is set, whether or not it reads. Inside a share that names no cores the run takes
	// the processors it is given (TakeShare); one that names them, even ones that don't read, is run as it says.
	CoresNamed bool
	// Directory is STEWARD_POOL_DIRECTORY's absolute path, empty when it names none.
	Directory string
	// Tokens are STEWARD_POOL_TOKENS's, 0 when it names none.
	Tokens int
}

// Share is a share of the pool held: its tokens, borrowed ones included, and the cores they are worth, until Release.
type Share struct {
	held []*HeldToken
	// insideParent says the share is inside a share another run holds, whose held mark is set already.
	insideParent bool
	// Cores are the cores the share's tokens are worth. Inside its parent's share, which holds none of its own, they are
	// the processors the run is given when the parent names no cores, and 0 when it names them.
	Cores int
	// HoldsEveryToken says the share holds every token of the pool, borrowed ones included, as a run alone does: it
	// shares the machine with nothing, so a go it starts takes no -p or `GOMAXPROCS` from it (GoShare). False for a
	// share inside its parent's, which holds none.
	HoldsEveryToken bool
}

// Variables are the variables every command the share starts runs with beside its own: the held mark and the cores
// the share is worth. A share inside its parent's adds only the cores, and only when the parent names none, since the
// parent's mark is set already.
func (share *Share) Variables() map[string]string {
	switch {
	case share.Cores == 0:
		return nil
	case share.insideParent:
		return map[string]string{VariableCores: strconv.Itoa(share.Cores)}
	}
	return map[string]string{VariableTokenHeld: TokenHeldValue, VariableCores: strconv.Itoa(share.Cores)}
}

// Release gives every token of the share back. A share inside its parent's holds none, and its parent gives them back.
func (share *Share) Release() {
	for _, token := range share.held {
		token.Release()
	}
}

// TakeShare takes a share of the machine's pool for request: it waits in line for a token at the request's rung, or for
// every token alone, borrows what the rung lets it, and sets the process's niceness to the rung's, saying on said when
// it has to wait and who holds the tokens. Inside a parent's share it takes nothing (insideShare). An error is the pool
// that can't be used here, and waiting ends with one when waiting is done. Every token goes with the process however it
// ends.
func TakeShare(waiting context.Context, host Host, request Request, said io.Writer) (*Share, error) {
	// Inside a parent's share: the parent holds the tokens and the niceness, and a token taken here could deadlock a
	// pool the parent already filled.
	if request.InsideShare {
		return insideShare(host, request, said), nil
	}
	if host.Cores == nil || host.SetNiceness == nil || host.Now == nil {
		return nil, errors.New("this steward has no pool to wait in here")
	}
	directory := request.Directory
	if directory == "" {
		directory = host.Directory
	}
	if directory == "" {
		if host.AccountHome == nil {
			return nil, errors.New("this steward can't read the account's home here, so the machine's pool can't be found; " + VariableDirectory + " names one")
		}
		home, failure := host.AccountHome()
		if failure != nil {
			return nil, fmt.Errorf("the user database names no home for this account, so the machine's pool can't be found (%v); %s names one", failure, VariableDirectory)
		}
		directory = DefaultDirectory(host.System, home)
	}
	tokens := request.Tokens
	if tokens == 0 {
		tokens = DefaultTokens(host.Cores())
	}
	pool := &Pool{Directory: directory, Tokens: tokens}
	if failure := pool.Open(); failure != nil {
		return nil, failure
	}
	if host.WaitLongest > 0 {
		var stopWaiting context.CancelFunc
		waiting, stopWaiting = context.WithTimeoutCause(waiting, host.WaitLongest, fmt.Errorf("its host lets a run wait at most %s, and the line never served it", host.WaitLongest))
		defer stopWaiting()
	}
	ticket, failure := pool.JoinLine(request.Priority, request.Alone, host.ProcessIdentifier, host.Now())
	if failure != nil {
		return nil, failure
	}
	// Out of line as soon as it holds its tokens, so the next in line moves up while this one runs; this covers every
	// way out before that.
	defer ticket.Leave()
	holder := fmt.Sprintf("pid %d, %s: %s", host.ProcessIdentifier, request.Priority, oneLine(request.What))
	if request.Alone {
		holder = fmt.Sprintf("pid %d, %s alone: %s", host.ProcessIdentifier, request.Priority, oneLine(request.What))
	}
	share := &Share{}
	taken := false
	defer func() {
		if !taken {
			share.Release()
		}
	}()
	held, failure := waitForTokens(waiting, pool, ticket, host, request, holder, said)
	share.held = held
	if failure != nil {
		return nil, failure
	}
	ticket.Leave()
	if !request.Alone {
		borrowed, failure := borrowTokens(pool, request.Priority, holder)
		share.held = append(share.held, borrowed...)
		if failure != nil {
			return nil, failure
		}
	}
	// A niceness the system refuses leaves the run where it was started, which is never ahead of it.
	if failure := host.SetNiceness(Niceness(request.Priority)); failure != nil {
		fmt.Fprintf(said, "%s: its niceness couldn't be set to %d: %v\n", request.Subject, Niceness(request.Priority), failure)
	}
	share.Cores = CoresWorth(host.Cores(), pool.Tokens, len(share.held))
	share.HoldsEveryToken = len(share.held) == pool.Tokens
	taken = true
	return share, nil
}

// widthSaid are the writers a run inside a share that names no cores has said its width on, so each run says it once
// however many shares it takes. A writer whose value can't be compared, which no process's standard error is, is said
// on every time.
var widthSaid = struct {
	sync.Mutex
	writers map[io.Writer]bool
}{writers: map[io.Writer]bool{}}

// insideShare is the share of a run inside a share another run holds, which takes nothing of the pool. A parent that
// names no cores leaves the run to take the machine, so it runs as wide as the processors host gives it, names them in
// its variables for what it starts, and says so once on said. A host with no cores reader says so without a number,
// and names none.
func insideShare(host Host, request Request, said io.Writer) *Share {
	share := &Share{insideParent: true}
	if request.CoresNamed {
		return share
	}
	processors := ""
	if host.Cores != nil {
		share.Cores = host.Cores()
		processors = strconv.Itoa(share.Cores) + " "
	}
	if firstWidthSaid(said) {
		fmt.Fprintf(said, "%s: runs inside a share another run holds, which names no cores (%s is unset), so as wide as the %sprocessors it is given\n", request.Subject, VariableCores, processors)
	}
	return share
}

// firstWidthSaid says whether said has yet to be told a run's width, marking it told.
func firstWidthSaid(said io.Writer) bool {
	if !reflect.ValueOf(said).Comparable() {
		return true
	}
	widthSaid.Lock()
	defer widthSaid.Unlock()
	if widthSaid.writers[said] {
		return false
	}
	widthSaid.writers[said] = true
	return true
}

// waitForTokens waits in line until the run holds its tokens: one, or every token for a run alone. It says on said when
// it has to wait and who holds the tokens, again when they change, and how long it waited once it took them. It answers
// the tokens it holds, whatever it answers beside them, for its caller to give back.
func waitForTokens(waiting context.Context, pool *Pool, ticket *HeldTicket, host Host, request Request, holder string, said io.Writer) ([]*HeldToken, error) {
	interval := host.LookInterval
	if interval <= 0 {
		interval = DefaultLookInterval
	}
	want := 1
	if request.Alone {
		want = pool.Tokens
	}
	var held []*HeldToken
	waitingSince := host.Now()
	lastHolders := ""
	announced := false
	for {
		line, failure := pool.Line()
		if failure != nil {
			return held, failure
		}
		look, failure := pool.Look()
		if failure != nil {
			return held, failure
		}
		ahead := line
		for index, name := range line {
			if name == ticket.Name {
				ahead = line[:index]
				break
			}
		}
		take := TokensToTake(request.Priority, request.Alone, LineState{Tokens: pool.Tokens, Free: look.Free, Holding: len(held), Ahead: ahead})
		for range take {
			token, failure := pool.TakeToken(holder)
			if failure != nil {
				return held, failure
			}
			if token == nil {
				break
			}
			held = append(held, token)
		}
		if len(held) == want {
			if announced {
				took := "every token"
				if !request.Alone {
					took = "token " + strconv.Itoa(held[0].Token)
				}
				fmt.Fprintf(said, "%s: took %s after waiting %s\n", request.Subject, took, host.Now().Sub(waitingSince).Round(time.Second))
			}
			return held, nil
		}
		if holders := strings.Join(look.Holders, "\n"); !announced || holders != lastHolders {
			opening := fmt.Sprintf("%s: the holders changed; now:", request.Subject)
			if !announced {
				wanted := "a token"
				if request.Alone {
					wanted = "every token"
				}
				opening = fmt.Sprintf("%s: waiting for %s as %s; the pool holds %d, and these hold them:", request.Subject, wanted, request.Priority, pool.Tokens)
			}
			lines := []string{opening}
			for _, line := range look.Holders {
				lines = append(lines, "  "+oneLine(line))
			}
			fmt.Fprintln(said, strings.Join(lines, "\n"))
			announced, lastHolders = true, holders
		}
		timer := time.NewTimer(interval)
		select {
		case <-waiting.Done():
			timer.Stop()
			return held, fmt.Errorf("it stopped waiting for the pool: %w", context.Cause(waiting))
		case <-timer.C:
		}
	}
}

// borrowTokens borrows, for a run that holds its one token, what its rung lets it (TokensToBorrow), from the tokens free
// now, and answers them held. A borrowing meant to leave a token free that left none, since another run took one
// meanwhile, gives its last back. It answers the tokens it holds, whatever it answers beside them, for its caller to
// give back.
func borrowTokens(pool *Pool, priority Priority, holder string) ([]*HeldToken, error) {
	line, failure := pool.Line()
	if failure != nil {
		return nil, failure
	}
	look, failure := pool.Look()
	if failure != nil {
		return nil, failure
	}
	wanted := TokensToBorrow(priority, look.Free, len(line))
	var borrowed []*HeldToken
	for len(borrowed) < wanted {
		token, failure := pool.TakeToken(holder + ", borrowed")
		if failure != nil {
			return borrowed, failure
		}
		if token == nil {
			break
		}
		borrowed = append(borrowed, token)
	}
	if wanted < look.Free && len(borrowed) > 0 {
		if after, failure := pool.Look(); failure == nil && after.Free == 0 {
			borrowed[len(borrowed)-1].Release()
			borrowed = borrowed[:len(borrowed)-1]
		}
	}
	return borrowed, nil
}

// oneLine is text a holder file or a command line gave, as one line a person's terminal shows rather than obeys: every
// control character, a line's end among them, a space.
func oneLine(text string) string {
	return strings.Map(func(character rune) rune {
		if unicode.IsControl(character) {
			return ' '
		}
		return character
	}, text)
}
