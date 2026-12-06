package steward

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/system-inc/steward-go/report"
)

// Event is why a steward runs, as a runner says it in STEWARD_EVENT.
type Event string

// The events of libraries/nexus/source/steward/contract/Commands.md, Inputs.
const (
	// EventLand judges a candidate before it lands.
	EventLand Event = "Land"
	// EventFill judges the base itself, to warm what's kept. It measures nothing and lands nothing.
	EventFill Event = "Fill"
	// EventPush runs after a change landed.
	EventPush Event = "Push"
	// EventAsk is a run asked for by hand, and the event when none is given.
	EventAsk Event = "Ask"
)

// Replay says whether a step may replay a verdict that was kept, as a runner says it in STEWARD_REPLAY.
type Replay string

// The replays of libraries/nexus/source/steward/contract/Commands.md, Inputs.
const (
	// ReplayKept lets a step replay what a landed or base run kept, and is the replay when none is given.
	ReplayKept Replay = "Kept"
	// ReplayNone reads nothing kept: no verdict is replayed, STEWARD_CACHE is not read, and every unit runs.
	// Writes still follow the event's rule, so a Push refreshes the kept cache from a cold run.
	ReplayNone Replay = "None"
)

// BuiltFrom is which commit the steward itself was built from, as a runner says it in STEWARD_BUILT_FROM.
type BuiltFrom string

// The builds of libraries/nexus/source/steward/contract/Commands.md, Inputs.
const (
	// BuiltFromCandidate is a steward built from the code it judges, and the build when none is given.
	BuiltFromCandidate BuiltFrom = "Candidate"
	// BuiltFromBase is a steward built from the commit STEWARD_BASE names, so its own code and the policy it reads
	// are landed code, while the candidate's code still runs untrusted inside its steps.
	BuiltFromBase BuiltFrom = "Base"
)

// The variables a runner hands a steward, and through nothing else. Run reads every one, so each is in
// every declaration's inputs.
const (
	VariableEvent     = "STEWARD_EVENT"
	VariableCandidate = "STEWARD_CANDIDATE"
	VariableBase      = "STEWARD_BASE"
	VariableHistory   = "STEWARD_HISTORY"
	VariableTask      = "STEWARD_TASK"
	VariableBaseline  = "STEWARD_BASELINE"
	VariableCache     = "STEWARD_CACHE"
	VariableReplay    = "STEWARD_REPLAY"
	VariableBuiltFrom = "STEWARD_BUILT_FROM"
)

// stewardVariables are the runner's variables in the order Commands.md lists them, the order a declaration
// names them in.
var stewardVariables = []string{
	VariableEvent, VariableCandidate, VariableBase, VariableHistory, VariableTask, VariableBaseline, VariableCache, VariableReplay,
	VariableBuiltFrom,
}

// libraryVariables are the variables the library's own helpers read from the environment beyond the STEWARD_ ones,
// sorted, so every declaration names them as inputs beside the STEWARD_ ones and the project's own: GOFLAGS, which
// GoLay reads for whether a project builds from vendor/, and the variables gotest's helpers read in a project's test
// binary, the ones that change what a go build produces and GO111MODULE. A project reads them through those helpers
// and never declares them itself. TestTheDeclarationNamesEveryVariableTheLibraryReads holds this list to the
// library's reads both ways, so a read added without naming it here, or a name kept here that nothing reads, fails.
var libraryVariables = []string{
	"CGO_ENABLED", "GO111MODULE", "GOAMD64", "GOARCH", "GOARM64", "GOEXPERIMENT", "GOFLAGS", "GOOS", "GOTOOLCHAIN", "GOWORK",
}

// Inputs are what the runner handed the steward, each read strictly by its grammar, once, as the run
// begins: nothing a step does later moves them. A variable that isn't set is nil here, never a default,
// except Event, whose absence means Ask, Replay, whose absence means Kept, and BuiltFrom, whose absence means
// Candidate.
type Inputs struct {
	Event Event
	// Candidate is the full commit to judge when it isn't the checkout's own HEAD, 40 lowercase hex digits.
	Candidate *string
	// Base is the full commit the candidate is judged against, the base's tip the runner laid it onto, 40
	// lowercase hex digits. Nil when the runner handed none, and a step that needs one refuses, naming
	// STEWARD_BASE, rather than guess one such as HEAD^.
	Base *string
	// History is a directory holding a git repository with the candidate's history, to read only.
	History *string
	// Task is the task the change finishes, for a landing's message.
	Task *string
	// Baseline is the JSON the last Baseline object held, from the run that last landed on the base. Nil
	// when the runner handed none, or handed it empty to say there is none: a step says so rather than
	// comparing with nothing.
	Baseline json.RawMessage
	// Cache is a directory the steward may keep across runs on this machine. On Land and Ask it may be a
	// copy that dies with the run, so nothing written there is expected to be there next time. Under
	// ReplayNone a step reads nothing from it, and still writes it as the event's rule says.
	Cache *string
	// Replay says whether a step may replay a verdict that was kept: ReplayKept, or ReplayNone for a run
	// that reads nothing kept and runs every unit.
	Replay Replay
	// BuiltFrom is which commit the steward itself was built from: BuiltFromCandidate, or BuiltFromBase, the commit
	// Base names, which is then never nil.
	BuiltFrom BuiltFrom
}

// readInputs reads every STEWARD_ variable of environment by its grammar. A variable set but unreadable is refused,
// naming it, and never read as unset.
func readInputs(environment Environment) (Inputs, error) {
	workingDirectory := environment.WorkingDirectory
	inputs := Inputs{Event: EventAsk, Replay: ReplayKept, BuiltFrom: BuiltFromCandidate}
	if value, set := environment.variable(VariableEvent); set {
		switch Event(value) {
		case EventLand, EventFill, EventPush, EventAsk:
			inputs.Event = Event(value)
		default:
			return Inputs{}, fmt.Errorf("%s is %q, and an event is Land, Fill, Push or Ask", VariableEvent, value)
		}
	}
	if value, set := environment.variable(VariableCandidate); set {
		if !isLowercaseHex(value, 40) {
			return Inputs{}, fmt.Errorf("%s is %q, and a commit is 40 lowercase hex digits", VariableCandidate, value)
		}
		inputs.Candidate = new(value)
	}
	if value, set := environment.variable(VariableBase); set {
		if !isLowercaseHex(value, 40) {
			return Inputs{}, fmt.Errorf("%s is %q, and a commit is 40 lowercase hex digits", VariableBase, value)
		}
		inputs.Base = new(value)
	}
	if value, set := environment.variable(VariableHistory); set {
		if failure := checkDirectory(VariableHistory, value, workingDirectory); failure != nil {
			return Inputs{}, failure
		}
		inputs.History = new(value)
	}
	if value, set := environment.variable(VariableTask); set {
		// A task has no grammar of its own, but an empty one names no task, and a set variable is never
		// read as unset.
		if value == "" {
			return Inputs{}, fmt.Errorf("%s is set but empty, and names no task", VariableTask)
		}
		inputs.Task = new(value)
	}
	if value, set := environment.variable(VariableBaseline); set && value != "" {
		decoded, failure := base64.StdEncoding.Strict().DecodeString(value)
		if failure != nil {
			return Inputs{}, fmt.Errorf("%s isn't base64: %v", VariableBaseline, failure)
		}
		// The report's own reader, not encoding/json's, which lets a duplicate key or a lone surrogate through:
		// what a Baseline held is handed back here, and is held to the grammar Report.md wrote it in.
		if !report.ValidJSON(decoded) {
			return Inputs{}, fmt.Errorf("%s is base64, but what it holds isn't JSON as Report.md reads it: one value, valid UTF-8, no duplicate key, no lone surrogate", VariableBaseline)
		}
		inputs.Baseline = json.RawMessage(decoded)
	}
	if value, set := environment.variable(VariableCache); set {
		if failure := checkDirectory(VariableCache, value, workingDirectory); failure != nil {
			return Inputs{}, failure
		}
		inputs.Cache = new(value)
	}
	if value, set := environment.variable(VariableReplay); set {
		switch Replay(value) {
		case ReplayKept, ReplayNone:
			inputs.Replay = Replay(value)
		default:
			return Inputs{}, fmt.Errorf("%s is %q, and a replay is Kept or None", VariableReplay, value)
		}
	}
	if value, set := environment.variable(VariableBuiltFrom); set {
		switch BuiltFrom(value) {
		case BuiltFromCandidate, BuiltFromBase:
			inputs.BuiltFrom = BuiltFrom(value)
		default:
			return Inputs{}, fmt.Errorf("%s is %q, and a build is Candidate or Base", VariableBuiltFrom, value)
		}
	}
	// A steward built from the base names the commit it was built from through STEWARD_BASE alone, so with no base
	// no input names it.
	if inputs.BuiltFrom == BuiltFromBase && inputs.Base == nil {
		return Inputs{}, fmt.Errorf("%s is Base and %s is unset, so no input names the commit the steward was built from", VariableBuiltFrom, VariableBase)
	}
	return inputs, nil
}

// checkDirectory refuses a variable that doesn't name a directory. A relative path is read from the
// project's root. The message names the variable and not its value, which is a path on the machine.
func checkDirectory(variable string, value string, workingDirectory string) error {
	if value == "" {
		return fmt.Errorf("%s is set but empty, and names no directory", variable)
	}
	path := value
	if !filepath.IsAbs(path) {
		path = filepath.Join(workingDirectory, path)
	}
	information, failure := os.Stat(path)
	if failure != nil {
		return fmt.Errorf("%s names no directory that can be read", variable)
	}
	if !information.IsDir() {
		return fmt.Errorf("%s names a file, and it must name a directory", variable)
	}
	return nil
}

func isLowercaseHex(text string, length int) bool {
	if len(text) != length {
		return false
	}
	for index := range len(text) {
		character := text[index]
		if (character < '0' || character > '9') && (character < 'a' || character > 'f') {
			return false
		}
	}
	return true
}
