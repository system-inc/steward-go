package pool

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"
)

// poolCasesFile is the file every steward that takes part in the machine's pool reads, whatever its language, so a Go
// steward and a TypeScript steward name the same token files, mark the same held share, read the same variables, and
// decide the same way who takes a token next. It is nexus's, which this repository pins as a submodule.
const poolCasesFile = "../../libraries/nexus/source/steward/pool/tests/PoolCases.json"

// poolCases are the file's cases, every member it holds. The file is read with every member refused that this type
// doesn't name, so a member added to the file fails here until a test reads it.
type poolCases struct {
	TokenFiles []struct {
		Token  int    `json:"token"`
		Lock   string `json:"lock"`
		Holder string `json:"holder"`
	} `json:"tokenFiles"`
	Lock struct {
		Operation string `json:"operation"`
		Type      string `json:"type"`
		Whence    string `json:"whence"`
		Start     int64  `json:"start"`
		Length    int64  `json:"length"`
	} `json:"lock"`
	CrossLocks []crossLockCase `json:"crossLocks"`
	HeldMark   struct {
		Variable string `json:"variable"`
		Value    string `json:"value"`
	} `json:"heldMark"`
	CoresVariable string `json:"coresVariable"`
	CoresWorth    []struct {
		Cores  int `json:"cores"`
		Tokens int `json:"tokens"`
		Held   int `json:"held"`
		Worth  int `json:"worth"`
	} `json:"coresWorth"`
	// GoShares are null in packages and threads for a run holding every token, which sets neither.
	GoShares []struct {
		Cores           int  `json:"cores"`
		HoldsEveryToken bool `json:"holdsEveryToken"`
		Packages        *int `json:"packages"`
		Threads         *int `json:"threads"`
	} `json:"goShares"`
	DefaultTokens []struct {
		Cores  int `json:"cores"`
		Tokens int `json:"tokens"`
	} `json:"defaultTokens"`
	TokensVariable []struct {
		Text   string `json:"text"`
		Tokens *int   `json:"tokens"`
	} `json:"tokensVariable"`
	DefaultDirectory []struct {
		System    string `json:"system"`
		Home      string `json:"home"`
		Directory string `json:"directory"`
	} `json:"defaultDirectory"`
	Priorities []struct {
		Text     string  `json:"text"`
		Priority *string `json:"priority"`
	} `json:"priorities"`
	Niceness []struct {
		Priority string `json:"priority"`
		Niceness int    `json:"niceness"`
	} `json:"niceness"`
	TicketNames []struct {
		Priority           string `json:"priority"`
		ArrivalNanoseconds string `json:"arrivalNanoseconds"`
		ProcessIdentifier  int    `json:"processIdentifier"`
		Alone              bool   `json:"alone"`
		Name               string `json:"name"`
	} `json:"ticketNames"`
	UnreadableTicketNames []string `json:"unreadableTicketNames"`
	LineOrders            []struct {
		Description string   `json:"description"`
		Names       []string `json:"names"`
		Order       []string `json:"order"`
	} `json:"lineOrders"`
	Takes []struct {
		Description string   `json:"description"`
		Priority    string   `json:"priority"`
		Alone       bool     `json:"alone"`
		Tokens      int      `json:"tokens"`
		Free        int      `json:"free"`
		Holding     int      `json:"holding"`
		Ahead       []string `json:"ahead"`
		Take        int      `json:"take"`
	} `json:"takes"`
	Borrows []struct {
		Description   string `json:"description"`
		Priority      string `json:"priority"`
		Free          int    `json:"free"`
		OthersWaiting int    `json:"othersWaiting"`
		Borrow        int    `json:"borrow"`
	} `json:"borrows"`
	Deadlines []struct {
		Text         string `json:"text"`
		Milliseconds *int64 `json:"milliseconds"`
	} `json:"deadlines"`
}

// crossLockCase is one process holding a token one way, Fcntl, SqliteBeginImmediate or None, and whether another
// process taking it a way of its own is given it.
type crossLockCase struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Holder      string `json:"holder"`
	Taker       string `json:"taker"`
	Taken       bool   `json:"taken"`
}

// readPoolCases reads the file whole, refusing a member poolCases doesn't name, and fails the test on any list the
// file holds empty or not at all, since a list read as empty would hold nothing.
func readPoolCases(t *testing.T) poolCases {
	t.Helper()
	text, failure := os.ReadFile(filepath.FromSlash(poolCasesFile))
	if failure != nil {
		t.Fatalf("reading %s: %v", poolCasesFile, failure)
	}
	decoder := json.NewDecoder(bytes.NewReader(text))
	decoder.DisallowUnknownFields()
	var cases poolCases
	if failure := decoder.Decode(&cases); failure != nil {
		t.Fatalf("reading %s: %v", poolCasesFile, failure)
	}
	value := reflect.ValueOf(cases)
	for index := range value.NumField() {
		if field := value.Field(index); field.Kind() == reflect.Slice && field.Len() == 0 {
			t.Fatalf("%s holds no %s", poolCasesFile, value.Type().Field(index).Tag.Get("json"))
		}
	}
	return cases
}

// priorityOf is a case's rung, as the file spells it.
func priorityOf(t *testing.T, text string) Priority {
	t.Helper()
	priority, readable := ReadPriority(text)
	if !readable || string(priority) != text {
		t.Fatalf("a case's priority %q is no rung", text)
	}
	return priority
}

// TestTheFilesOfAToken names each token's lock and holder files as the file does.
func TestTheFilesOfAToken(t *testing.T) {
	t.Parallel()
	for _, entry := range readPoolCases(t).TokenFiles {
		if got := TokenFileName(entry.Token); got != entry.Lock {
			t.Errorf("token %d's lock is %q, want %q", entry.Token, got, entry.Lock)
		}
		if got := HolderFileName(entry.Token); got != entry.Holder {
			t.Errorf("token %d's holder is %q, want %q", entry.Token, got, entry.Holder)
		}
	}
}

// TestTheHeldShare marks a held share with the file's variable and value, and tells its commands the cores their tokens
// are worth, borrowed ones included, in the file's variable.
func TestTheHeldShare(t *testing.T) {
	t.Parallel()
	cases := readPoolCases(t)
	if VariableTokenHeld != cases.HeldMark.Variable || TokenHeldValue != cases.HeldMark.Value {
		t.Errorf("the held mark is %s=%s, want %s=%s", VariableTokenHeld, TokenHeldValue, cases.HeldMark.Variable, cases.HeldMark.Value)
	}
	if VariableCores != cases.CoresVariable {
		t.Errorf("the cores variable is %s, want %s", VariableCores, cases.CoresVariable)
	}
	for _, entry := range cases.CoresWorth {
		if got := CoresWorth(entry.Cores, entry.Tokens, entry.Held); got != entry.Worth {
			t.Errorf("%d of %d tokens on %d cores are worth %d, want %d", entry.Held, entry.Tokens, entry.Cores, got, entry.Worth)
		}
	}
	share := &Share{Cores: 12}
	if got, want := share.Variables(), map[string]string{cases.HeldMark.Variable: cases.HeldMark.Value, cases.CoresVariable: "12"}; !reflect.DeepEqual(got, want) {
		t.Errorf("a share's variables are %v, want %v", got, want)
	}
}

// TestGoShares splits a Go command's cores between -p and `GOMAXPROCS` as the file does, and sets neither for a run
// holding every token.
func TestGoShares(t *testing.T) {
	t.Parallel()
	for _, entry := range readPoolCases(t).GoShares {
		packages, threads, sets := GoShare(entry.Cores, entry.HoldsEveryToken)
		switch {
		case entry.Packages == nil || entry.Threads == nil:
			if sets {
				t.Errorf("%d cores holding every token %t are -p %d on %d threads, want neither set", entry.Cores, entry.HoldsEveryToken, packages, threads)
			}
		case !sets || packages != *entry.Packages || threads != *entry.Threads:
			t.Errorf("%d cores holding every token %t are -p %d on %d threads, set %t, want -p %d on %d", entry.Cores, entry.HoldsEveryToken, packages, threads, sets, *entry.Packages, *entry.Threads)
		}
	}
}

// TestHowManyTokens holds the cores divided by four, at least one, when STEWARD_POOL_TOKENS names none, and reads the
// variable strictly, refusing what the file refuses.
func TestHowManyTokens(t *testing.T) {
	t.Parallel()
	cases := readPoolCases(t)
	for _, entry := range cases.DefaultTokens {
		if got := DefaultTokens(entry.Cores); got != entry.Tokens {
			t.Errorf("%d cores hold %d tokens, want %d", entry.Cores, got, entry.Tokens)
		}
	}
	for _, entry := range cases.TokensVariable {
		tokens, readable := ReadTokens(entry.Text)
		switch {
		case entry.Tokens == nil && readable:
			t.Errorf("STEWARD_POOL_TOKENS %q read as %d, and the file refuses it", entry.Text, tokens)
		case entry.Tokens != nil && (!readable || tokens != *entry.Tokens):
			t.Errorf("STEWARD_POOL_TOKENS %q read as %d (%t), want %d", entry.Text, tokens, readable, *entry.Tokens)
		}
	}
}

// TestTheDefaultDirectory finds the default pool in the user cache directory under the account's home.
func TestTheDefaultDirectory(t *testing.T) {
	t.Parallel()
	for _, entry := range readPoolCases(t).DefaultDirectory {
		if got := filepath.ToSlash(DefaultDirectory(entry.System, filepath.FromSlash(entry.Home))); got != entry.Directory {
			t.Errorf("on %s the pool is %s, want %s", entry.System, got, entry.Directory)
		}
	}
}

// TestTheLadder reads each rung as spelled and Sort as Should, refusing anything else, and gives each rung the file's
// niceness, the rungs in the file's order.
func TestTheLadder(t *testing.T) {
	t.Parallel()
	cases := readPoolCases(t)
	for _, entry := range cases.Priorities {
		priority, readable := ReadPriority(entry.Text)
		switch {
		case entry.Priority == nil && readable:
			t.Errorf("%q read as %s, and the file refuses it", entry.Text, priority)
		case entry.Priority != nil && (!readable || string(priority) != *entry.Priority):
			t.Errorf("%q read as %q (%t), want %s", entry.Text, priority, readable, *entry.Priority)
		}
	}
	var listed []Priority
	for _, entry := range cases.Niceness {
		priority := priorityOf(t, entry.Priority)
		listed = append(listed, priority)
		if got := Niceness(priority); got != entry.Niceness {
			t.Errorf("%s's niceness is %d, want %d", priority, got, entry.Niceness)
		}
	}
	if !slices.Equal(listed, Priorities) {
		t.Errorf("the ladder is %v, and the file lists %v", Priorities, listed)
	}
}

// TestPriorityAnyCase reads --priority without regard to case, as a person types a choice, and still refuses what no
// rung is.
func TestPriorityAnyCase(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]Priority{"now": PriorityNow, "MUST": PriorityMust, "sort": PriorityShould, "Idea": PriorityIdea, "Gate": "", "": ""} {
		priority, readable := ReadPriorityAnyCase(text)
		if priority != want || readable != (want != "") {
			t.Errorf("--priority %q read as %q (%t), want %q", text, priority, readable, want)
		}
	}
}

// TestTicketNames writes and reads each ticket name the file holds, and reads no ticket from a name no steward writes.
func TestTicketNames(t *testing.T) {
	t.Parallel()
	cases := readPoolCases(t)
	for _, entry := range cases.TicketNames {
		arrival, failure := strconv.ParseUint(entry.ArrivalNanoseconds, 10, 64)
		if failure != nil {
			t.Fatalf("a case's arrival %q: %v", entry.ArrivalNanoseconds, failure)
		}
		ticket := Ticket{Priority: priorityOf(t, entry.Priority), ArrivalNanoseconds: arrival, ProcessIdentifier: entry.ProcessIdentifier, Alone: entry.Alone}
		if got := TicketName(ticket); got != entry.Name {
			t.Errorf("%+v is named %q, want %q", ticket, got, entry.Name)
		}
		if read, readable := ReadTicketName(entry.Name); !readable || read != ticket {
			t.Errorf("%q reads as %+v (%t), want %+v", entry.Name, read, readable, ticket)
		}
	}
	for _, name := range cases.UnreadableTicketNames {
		if read, readable := ReadTicketName(name); readable {
			t.Errorf("%q reads as %+v, and no steward writes it", name, read)
		}
	}
}

// TestTheLine serves the line by rung, then by arrival, whatever order the names were listed in.
func TestTheLine(t *testing.T) {
	t.Parallel()
	for _, entry := range readPoolCases(t).LineOrders {
		if got := LineOrder(entry.Names); !slices.Equal(got, entry.Order) {
			t.Errorf("%s\n got: %v\nwant: %v", entry.Description, got, entry.Order)
		}
	}
}

// TestWhoTakesAToken decides how many tokens a waiting run takes on a look as the file does.
func TestWhoTakesAToken(t *testing.T) {
	t.Parallel()
	for _, entry := range readPoolCases(t).Takes {
		state := LineState{Tokens: entry.Tokens, Free: entry.Free, Holding: entry.Holding, Ahead: entry.Ahead}
		if got := TokensToTake(priorityOf(t, entry.Priority), entry.Alone, state); got != entry.Take {
			t.Errorf("%s: takes %d, want %d", entry.Description, got, entry.Take)
		}
	}
}

// TestBorrowing borrows by rung as the file does.
func TestBorrowing(t *testing.T) {
	t.Parallel()
	for _, entry := range readPoolCases(t).Borrows {
		if got := TokensToBorrow(priorityOf(t, entry.Priority), entry.Free, entry.OthersWaiting); got != entry.Borrow {
			t.Errorf("%s: borrows %d, want %d", entry.Description, got, entry.Borrow)
		}
	}
}

// TestDeadlines reads a --deadline's hours, minutes and seconds, refusing what the file refuses.
func TestDeadlines(t *testing.T) {
	t.Parallel()
	for _, entry := range readPoolCases(t).Deadlines {
		deadline, readable := ReadDeadline(entry.Text)
		switch {
		case entry.Milliseconds == nil && readable:
			t.Errorf("--deadline %q read as %s, and the file refuses it", entry.Text, deadline)
		case entry.Milliseconds != nil && (!readable || deadline != time.Duration(*entry.Milliseconds)*time.Millisecond):
			t.Errorf("--deadline %q read as %s (%t), want %dms", entry.Text, deadline, readable, *entry.Milliseconds)
		}
	}
}
