package steward

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/system-inc/steward-go/source/report"
)

// Replay says whether a step may replay a verdict that was kept, as a runner says it in STEWARD_REPLAY.
type Replay string

// The replays of libraries/nexus/source/steward/contract/Commands.md, Inputs.
const (
	// ReplayKept lets a step replay what an integrated or base run kept, and is the replay when none is given.
	ReplayKept Replay = "Kept"
	// ReplayNone reads nothing kept: no verdict is replayed, STEWARD_CACHE_DIRECTORY is not read, and every unit runs.
	// Writes still follow the run reason's rule, so an Integrated run refreshes the kept cache from a cold run.
	ReplayNone Replay = "None"
)

// BuiltFrom is which commit the steward itself was built from, as a runner says it in STEWARD_BUILT_FROM.
type BuiltFrom string

// The builds of libraries/nexus/source/steward/contract/Commands.md, Inputs.
const (
	// BuiltFromCandidate is a steward built from the code it judges, and the build when none is given.
	BuiltFromCandidate BuiltFrom = "Candidate"
	// BuiltFromBase is a steward built from the commit STEWARD_BASE_COMMIT names, so its own code and the policy it
	// reads are integrated code, while the change's code still runs untrusted inside its steps.
	BuiltFromBase BuiltFrom = "Base"
)

// The variables a runner hands a steward, and through nothing else. Run reads every one, so each is in
// every declaration's inputs.
const (
	VariableRunReason          = "STEWARD_RUN_REASON"
	VariableChangeCommit       = "STEWARD_CHANGE_COMMIT"
	VariableBaseCommit         = "STEWARD_BASE_COMMIT"
	VariableGitRepository      = "STEWARD_GIT_REPOSITORY"
	VariableTask               = "STEWARD_TASK"
	VariablePreviousBaseline   = "STEWARD_PREVIOUS_BASELINE"
	VariableCacheDirectory     = "STEWARD_CACHE_DIRECTORY"
	VariableArtifactsDirectory = "STEWARD_ARTIFACTS_DIRECTORY"
	VariableReplay             = "STEWARD_REPLAY"
	VariableBuiltFrom          = "STEWARD_BUILT_FROM"
)

// stewardVariables are the runner's variables in the order Commands.md lists them, the order a declaration
// names them in.
var stewardVariables = []string{
	VariableRunReason, VariableChangeCommit, VariableBaseCommit, VariableGitRepository, VariableTask,
	VariablePreviousBaseline, VariableCacheDirectory, VariableArtifactsDirectory, VariableReplay, VariableBuiltFrom,
}

// libraryVariables are the variables the library's own helpers read from the environment beyond the STEWARD_ ones,
// sorted, so every declaration names them as inputs beside the STEWARD_ ones and the project's own: GOFLAGS, which
// GoInstall reads for whether a project builds from vendor/, and the variables gotest's helpers read in a project's
// test binary, the ones that change what a go build produces and GO111MODULE. A project reads them through those
// helpers and never declares them itself. TestTheDeclarationNamesEveryVariableTheLibraryReads holds this list to the
// library's reads both ways, so a read added without naming it here, or a name kept here that nothing reads, fails.
var libraryVariables = []string{
	"CGO_ENABLED", "GO111MODULE", "GOAMD64", "GOARCH", "GOARM64", "GOEXPERIMENT", "GOFLAGS", "GOOS", "GOTOOLCHAIN", "GOWORK",
}

// Inputs are what the runner handed the steward, each read strictly by its grammar, once, as the run
// begins: nothing a step does later moves them. A variable that isn't set is nil here, never a default,
// except RunReason, whose absence means Local, Replay, whose absence means Kept, and BuiltFrom, whose absence means
// Candidate.
type Inputs struct {
	// RunReason is why the steward runs, one of report.RunReasons. A Local run of one commit, rather than of a change,
	// and every ReleaseCandidate run name it as BaseCommit with no ChangeCommit, so the tree judged is the base itself,
	// the checkout, as on Warm, and a steward built from it is built from the base. A ReleaseCandidate run with a
	// ChangeCommit is refused.
	RunReason report.RunReason
	// ChangeCommit is the full commit to judge when it isn't the checkout's own HEAD, 40 lowercase hex digits.
	ChangeCommit *string
	// BaseCommit is the full commit the change is judged against, the base's tip the runner merged it onto, 40
	// lowercase hex digits. Nil when the runner handed none, and a step that needs one refuses, naming
	// STEWARD_BASE_COMMIT, rather than guess one such as HEAD^.
	BaseCommit *string
	// GitRepository is a directory holding a git repository with the change's history, to read only.
	GitRepository *string
	// Task is the task the change finishes, for an integration's message.
	Task *string
	// PreviousBaseline is the JSON the last Baseline object held, from the run last integrated into the base. Nil
	// when the runner handed none, or handed it empty to say there is none: a step says so rather than
	// comparing with nothing.
	PreviousBaseline json.RawMessage
	// CacheDirectory is a directory the steward may keep across runs on this machine, keyed by every input each entry
	// read, so what a run writes is kept, red or green: on Integrate, Warm, ReleaseCandidate and Preview the kind's
	// shared content-keyed cache, or a layer over it for an author outside the project's; on Local a copy that dies
	// with the run; on Integrated the kept cache itself. A step expects nothing it writes to be there next time.
	// Verdicts are apart from it: a verdict a step replays comes from the runner's recorder, never from what a change
	// wrote here. Under ReplayNone a step reads nothing from it, and still writes it as the run reason's rule says.
	CacheDirectory *string
	// ArtifactsDirectory is a directory the runner hands for what a release makes: Context.KeepArtifact writes each
	// Artifact's file there by its name, and nothing else, and nothing there is read back as input. Nil writes nothing,
	// and the Artifacts are said in the report alone.
	ArtifactsDirectory *string
	// Replay says whether a step may replay a verdict that was kept: ReplayKept, or ReplayNone for a run
	// that reads nothing kept and runs every unit.
	Replay Replay
	// BuiltFrom is which commit the steward itself was built from: BuiltFromCandidate, or BuiltFromBase, the commit
	// BaseCommit names, which is then never nil.
	BuiltFrom BuiltFrom
}

// readInputs reads every STEWARD_ variable of environment by its grammar. A variable set but unreadable is refused,
// naming it, and never read as unset, and so is a variable the standard retired (retiredVariableProblem).
func readInputs(environment Environment) (Inputs, error) {
	if failure := retiredVariableProblem(environment); failure != nil {
		return Inputs{}, failure
	}
	workingDirectory := environment.WorkingDirectory
	inputs := Inputs{RunReason: report.RunReasonLocal, Replay: ReplayKept, BuiltFrom: BuiltFromCandidate}
	if value, set := environment.variable(VariableRunReason); set {
		if !slices.Contains(report.RunReasons, report.RunReason(value)) {
			return Inputs{}, fmt.Errorf("%s is %q, and a run reason is Integrate, Preview, Warm, ReleaseCandidate, "+
				"Integrated or Local", VariableRunReason, value)
		}
		inputs.RunReason = report.RunReason(value)
	}
	if value, set := environment.variable(VariableChangeCommit); set {
		if !isLowercaseHex(value, 40) {
			return Inputs{}, fmt.Errorf("%s is %q, and a commit is 40 lowercase hex digits", VariableChangeCommit, value)
		}
		inputs.ChangeCommit = new(value)
	}
	// A ReleaseCandidate run judges one commit a release will be cut from, the base itself, so a change beside it would
	// name a second commit to judge.
	if inputs.RunReason == report.RunReasonReleaseCandidate && inputs.ChangeCommit != nil {
		return Inputs{}, fmt.Errorf("%s is ReleaseCandidate and %s is set, and a release candidate is judged only at "+
			"the commit %s names, never a change", VariableRunReason, VariableChangeCommit, VariableBaseCommit)
	}
	if value, set := environment.variable(VariableBaseCommit); set {
		if !isLowercaseHex(value, 40) {
			return Inputs{}, fmt.Errorf("%s is %q, and a commit is 40 lowercase hex digits", VariableBaseCommit, value)
		}
		inputs.BaseCommit = new(value)
	}
	if value, set := environment.variable(VariableGitRepository); set {
		if failure := checkDirectory(VariableGitRepository, value, workingDirectory); failure != nil {
			return Inputs{}, failure
		}
		inputs.GitRepository = new(value)
	}
	if value, set := environment.variable(VariableTask); set {
		// A task has no grammar of its own, but an empty one names no task, and a set variable is never
		// read as unset.
		if value == "" {
			return Inputs{}, fmt.Errorf("%s is set but empty, and names no task", VariableTask)
		}
		inputs.Task = new(value)
	}
	if value, set := environment.variable(VariablePreviousBaseline); set && value != "" {
		decoded, failure := base64.StdEncoding.Strict().DecodeString(value)
		if failure != nil {
			return Inputs{}, fmt.Errorf("%s isn't base64: %v", VariablePreviousBaseline, failure)
		}
		// The report's own reader, not encoding/json's, which lets a duplicate key or a lone surrogate through:
		// what a Baseline held is handed back here, and is held to the grammar Report.md wrote it in.
		if !report.ValidJSON(decoded) {
			return Inputs{}, fmt.Errorf("%s is base64, but what it holds isn't JSON as Report.md reads it: one value, valid UTF-8, no duplicate key, no lone surrogate", VariablePreviousBaseline)
		}
		inputs.PreviousBaseline = json.RawMessage(decoded)
	}
	if value, set := environment.variable(VariableCacheDirectory); set {
		if failure := checkDirectory(VariableCacheDirectory, value, workingDirectory); failure != nil {
			return Inputs{}, failure
		}
		inputs.CacheDirectory = new(value)
	}
	if value, set := environment.variable(VariableArtifactsDirectory); set {
		if failure := checkDirectory(VariableArtifactsDirectory, value, workingDirectory); failure != nil {
			return Inputs{}, failure
		}
		inputs.ArtifactsDirectory = new(value)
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
	// A steward built from the base names the commit it was built from through STEWARD_BASE_COMMIT alone, so with no
	// base no input names it.
	if inputs.BuiltFrom == BuiltFromBase && inputs.BaseCommit == nil {
		return Inputs{}, fmt.Errorf("%s is Base and %s is unset, so no input names the commit the steward was built from", VariableBuiltFrom, VariableBaseCommit)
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
