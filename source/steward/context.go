package steward

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/system-inc/steward-go/source/report"
)

// Context is what a step is handed: cancellation, the runner's inputs, its command's flags, the project's
// root and the output streams, and a method for each report object a step may add, each written under the
// step's own name. Its methods are safe to call from several goroutines, as a step running work side by
// side may.
type Context struct {
	// Context is cancelled when the command's deadline passes. A step passes it to whatever it waits on.
	context.Context
	// WorkingDirectory is the project's root, an absolute path. Text a step puts in the report names
	// paths relative to it, never this path.
	WorkingDirectory string
	// StandardOutput is for a person reading the log. StandardError is for what the step's tools say.
	StandardOutput io.Writer
	StandardError  io.Writer

	step Step
	run  *commandRun
	// began is when the step started, for the seconds TestsEnded says.
	began time.Time
	// inputs are the STEWARD_ variables, already read by their grammar, which a step reads through the method named
	// for each, so each one it reads is noted in reads.
	inputs Inputs
	// reads are each value of the run the step read, in the order first read: a STEWARD_ variable, one of the
	// project's own variables, or the commit judged. A verdict kept of the step answers only a run that reads the same
	// (step_verdicts.go).
	reads []verdictRead
	// verdict is how the step's verdict is kept and replayed on this run, nil for a step that declares nothing.
	verdict *stepVerdictOfRun
	// generatorVerdicts are how the Generated step's generators are kept and replayed on this run, each apart
	// (generator_verdicts.go), nil for any other step and when a generator says nothing of what it reads.
	generatorVerdicts *generatorVerdicts
	// generatorReads are the values of the run read by the generator now running, through its own functions, each once,
	// in the order first read, and inGenerator is true while one of those functions runs.
	generatorReads []verdictRead
	inGenerator    bool
	// lane holds what the step writes until its turn when it runs alongside other steps, and is nil when it runs alone,
	// writing straight to the report and the streams.
	lane   *stepLane
	mutex  sync.Mutex
	ended  bool
	failed bool
	// measurementFailure is the first message a Measure step on a verify recorded as its failure, nil while it has
	// recorded none.
	measurementFailure *string
	// check names the check RunChecks is running, empty outside one, and is the Where of a Failure written with none.
	check string
	// toolsRoot is the tree RunTool runs tools under in place of the project's root: the one InTree names while its work
	// runs, or the scratch tree an InPlace generator is judged in. Empty is the project's root.
	toolsRoot string
	// heldBack is the first refusal or hold ChangeTree answered, which ends the step that way whatever it returns.
	heldBack error
	// changeRead is true once ChangedPaths answered the step a Known change, which it may judge less than the whole
	// tree by, so its end carries a scope unless it said, through JudgesWhole, that it judged the whole.
	changeRead bool
	// judgedParts are the words each JudgesPart said, made one line, in the order said and each once.
	judgedParts []string
	// judgedWhole is true once the step said, through JudgesWhole, that it judged the whole tree.
	judgedWhole bool
}

// holdBack keeps the first refusal or hold ChangeTree answered, for the run to end the step with.
func (stepContext *Context) holdBack(failure error) {
	stepContext.mutex.Lock()
	defer stepContext.mutex.Unlock()
	if stepContext.heldBack == nil {
		stepContext.heldBack = failure
	}
}

// heldBackNow is the refusal or hold ChangeTree answered, nil when it answered none.
func (stepContext *Context) heldBackNow() error {
	stepContext.mutex.Lock()
	defer stepContext.mutex.Unlock()
	return stepContext.heldBack
}

// ErrStepEnded is answered by a Context whose step has already ended, since an object written then
// would belong to no open step. A step cut off by its command's deadline meets it.
var ErrStepEnded = errors.New("steward: the step has ended, and writes nothing more to the report")

// errNoReport is answered by the Context generate hands a generator when it asks to write a report object, since
// generate writes no report: a generator answers its files, or an error saying why it failed.
var errNoReport = errors.New("steward: generate writes no report, so a generator writes nothing to one: it answers its files, or an error saying why it failed")

// Flag is the value of one of the command's flags: its value when it takes one, empty for a switch. given is
// false when the flag wasn't given.
func (stepContext *Context) Flag(name string) (value string, given bool) {
	value, given = stepContext.run.invocation.flags[name]
	return value, given
}

// All says the run was given --all, which a step hands on to a steward it launches; a step asks RunsPastFailure whether
// it runs its own tests past the first that fails. It is no part of any key, so reading it notes nothing: a green verdict means every
// test passed either way.
func (stepContext *Context) All() bool {
	return stepContext.run.invocation.all
}

// RunsPastFailure says whether a step runs every test it holds past the first that fails, and says every failure: the
// run was given --all, or it named the packages it tests, since naming them asks for each one's verdict
// (libraries/nexus/source/steward/contract/Commands.md, Arguments, `--all`).
func (stepContext *Context) RunsPastFailure() bool {
	return stepContext.All() || len(stepContext.run.invocation.packages) > 0
}

// Variable reads one of the variables the project declares in Project.Inputs, noting the read, so a verdict kept of
// the step answers only a run where it reads the same. Reading a variable the project doesn't declare panics, which
// fails the step: a declaration that leaves out what the steward reads would mislead whoever trusts it. The STEWARD_
// variables are read already, each through the method named for it.
func (stepContext *Context) Variable(name string) (value string, set bool) {
	if !slices.Contains(stepContext.run.project.Inputs, name) {
		panic(fmt.Sprintf("the step reads the variable %s, which the project doesn't declare in its inputs", name))
	}
	value, set = stepContext.run.environment.variable(name)
	if set {
		stepContext.noteRead(name, &value)
	} else {
		stepContext.noteRead(name, nil)
	}
	return value, set
}

// verdictRead is one value of the run a step read, as a kept step verdict holds it: its name, and its value, nil for
// a variable that wasn't set.
type verdictRead struct {
	Name  string  `json:"name"`
	Value *string `json:"value,omitempty"`
}

// noteRead notes that the step read name as value, nil for unset, keeping the place of its first read, and notes it
// against the generator whose own function is running too, when one is.
func (stepContext *Context) noteRead(name string, value *string) {
	stepContext.mutex.Lock()
	defer stepContext.mutex.Unlock()
	stepContext.reads = withRead(stepContext.reads, name, value)
	if stepContext.inGenerator {
		stepContext.generatorReads = withRead(stepContext.generatorReads, name, value)
	}
}

// noteStepRead notes a read against the step alone, never against a generator it is running.
func (stepContext *Context) noteStepRead(name string, value *string) {
	stepContext.mutex.Lock()
	defer stepContext.mutex.Unlock()
	stepContext.reads = withRead(stepContext.reads, name, value)
}

// withRead is reads with name read as value at its end, or reads as they are when name is among them.
func withRead(reads []verdictRead, name string, value *string) []verdictRead {
	if slices.ContainsFunc(reads, func(read verdictRead) bool { return read.Name == name }) {
		return reads
	}
	return append(reads, verdictRead{Name: name, Value: copyOf(value)})
}

// startGenerator forgets what the generator before read, as the next one starts.
func (stepContext *Context) startGenerator() {
	stepContext.mutex.Lock()
	defer stepContext.mutex.Unlock()
	stepContext.generatorReads = nil
}

// enterGenerator notes every read against the running generator until the function it answers is called. It stands
// around a generator's own functions alone: what the library reads to find the tree a generator is judged on is no
// input of the generator's, whose key names that tree's files.
func (stepContext *Context) enterGenerator() (leave func()) {
	stepContext.mutex.Lock()
	defer stepContext.mutex.Unlock()
	stepContext.inGenerator = true
	return func() {
		stepContext.mutex.Lock()
		defer stepContext.mutex.Unlock()
		stepContext.inGenerator = false
	}
}

// generatorReadsNow are the values of the run the generator now running has read so far, in the order first read.
func (stepContext *Context) generatorReadsNow() []verdictRead {
	stepContext.mutex.Lock()
	defer stepContext.mutex.Unlock()
	return slices.Clone(stepContext.generatorReads)
}

// readsNow are the values of the run the step has read so far, in the order first read.
func (stepContext *Context) readsNow() []verdictRead {
	stepContext.mutex.Lock()
	defer stepContext.mutex.Unlock()
	return slices.Clone(stepContext.reads)
}

// RunReason is STEWARD_RUN_REASON: why the steward runs, Local when the runner set none. A Local run of one commit,
// rather than of a change, and every ReleaseCandidate run name it as BaseCommit with no change commit, so the tree
// judged is the base itself, as on Warm. Each of these methods notes the read, so a verdict kept of the step answers
// only a run where it reads the same.
func (stepContext *Context) RunReason() report.RunReason {
	stepContext.noteRead(VariableRunReason, new(string(stepContext.inputs.RunReason)))
	return stepContext.inputs.RunReason
}

// changeCommitInput is STEWARD_CHANGE_COMMIT, nil when it isn't set: the commit to judge when it isn't the checkout's
// own HEAD. A step reads the commit judged through ChangeCommit.
func (stepContext *Context) changeCommitInput() *string {
	stepContext.noteRead(VariableChangeCommit, stepContext.inputs.ChangeCommit)
	return copyOf(stepContext.inputs.ChangeCommit)
}

// BaseCommit is STEWARD_BASE_COMMIT, nil when it isn't set: the full commit the change is judged against, the base's
// tip the runner merged it onto. A step that needs one and finds nil refuses, naming STEWARD_BASE_COMMIT, rather than
// guess one such as HEAD^.
func (stepContext *Context) BaseCommit() *string {
	stepContext.noteRead(VariableBaseCommit, stepContext.inputs.BaseCommit)
	return copyOf(stepContext.inputs.BaseCommit)
}

// GitRepository is STEWARD_GIT_REPOSITORY, nil when it isn't set: a directory holding a git repository with the
// change's history, to read only.
func (stepContext *Context) GitRepository() *string {
	stepContext.noteRead(VariableGitRepository, stepContext.inputs.GitRepository)
	return copyOf(stepContext.inputs.GitRepository)
}

// Task is STEWARD_TASK, nil when it isn't set: the task the change finishes, for an integration's message.
func (stepContext *Context) Task() *string {
	stepContext.noteRead(VariableTask, stepContext.inputs.Task)
	return copyOf(stepContext.inputs.Task)
}

// PreviousBaseline is the JSON the last Baseline object held, from STEWARD_PREVIOUS_BASELINE, nil when the runner
// handed none or handed it empty to say there is none: a step says so rather than comparing with nothing.
func (stepContext *Context) PreviousBaseline() json.RawMessage {
	if stepContext.inputs.PreviousBaseline == nil {
		stepContext.noteRead(VariablePreviousBaseline, nil)
		return nil
	}
	stepContext.noteRead(VariablePreviousBaseline, new(string(stepContext.inputs.PreviousBaseline)))
	return slices.Clone(stepContext.inputs.PreviousBaseline)
}

// CacheDirectory is STEWARD_CACHE_DIRECTORY, nil when it isn't set: a directory the steward may keep across runs on
// this machine, as Inputs.CacheDirectory says.
func (stepContext *Context) CacheDirectory() *string {
	stepContext.noteRead(VariableCacheDirectory, stepContext.inputs.CacheDirectory)
	return copyOf(stepContext.inputs.CacheDirectory)
}

// ArtifactsDirectory is STEWARD_ARTIFACTS_DIRECTORY, nil when it isn't set: where release writes each Artifact's
// file, as Inputs.ArtifactsDirectory says.
func (stepContext *Context) ArtifactsDirectory() *string {
	stepContext.noteRead(VariableArtifactsDirectory, stepContext.inputs.ArtifactsDirectory)
	return copyOf(stepContext.inputs.ArtifactsDirectory)
}

// Replay is STEWARD_REPLAY, Kept when the runner set none: whether a step may replay a verdict that was kept, or
// ReplayNone for a run that reads nothing kept and runs every unit.
func (stepContext *Context) Replay() Replay {
	stepContext.noteRead(VariableReplay, new(string(stepContext.inputs.Replay)))
	return stepContext.inputs.Replay
}

// Machine is the machine the run is on, as the report's Machine says it, read as the run began: nil when nothing
// was read, or the command's deadline passed before the read ended. A step reads it to say the machine in its own
// words, such as a NotNow naming the machine too busy to judge on. The answer is the step's own copy.
func (stepContext *Context) Machine() *report.Machine {
	written := stepContext.run.machine
	if written == nil {
		return nil
	}
	return &report.Machine{Model: copyOf(written.Model), Chip: copyOf(written.Chip), Cores: copyOf(written.Cores),
		MemoryBytes: copyOf(written.MemoryBytes), OperatingSystem: copyOf(written.OperatingSystem),
		OperatingSystemVersion: copyOf(written.OperatingSystemVersion), Load: copyOf(written.Load),
		Toolchains: maps.Clone(written.Toolchains)}
}

// copyOf is a pointer to a copy of what value points to, nil for nil, so a copy shares nothing with its original.
func copyOf[Value any](value *Value) *Value {
	if value == nil {
		return nil
	}
	return new(*value)
}

// write writes one object while the step is open, a Finding or a Failure past the report's bound left out and counted
// as the run's writeObject says. A step running alongside others has the object held for its turn, once the report
// has checked what it can of it now, its shape, so the step is told at once of what it got wrong in the object itself.
func (stepContext *Context) write(object report.Object) error {
	return stepContext.writeOrUndo(object, nil)
}

// writeOrUndo writes one object as write does, and when the step runs alongside others and the report refuses the held
// object at its turn, calls undo, when it isn't nil, to take back what the step did beside writing it.
func (stepContext *Context) writeOrUndo(object report.Object, undo func() error) error {
	stepContext.mutex.Lock()
	defer stepContext.mutex.Unlock()
	if stepContext.ended {
		return ErrStepEnded
	}
	if stepContext.run.writer == nil {
		return errNoReport
	}
	if stepContext.lane == nil {
		return stepContext.run.writeObject(object)
	}
	if failure := stepContext.run.writer.CheckShape(object); failure != nil {
		return failure
	}
	return stepContext.lane.hold(object, undo)
}

// isEnded says whether the step is over, so a step cut off by the deadline changes nothing more.
func (stepContext *Context) isEnded() bool {
	stepContext.mutex.Lock()
	defer stepContext.mutex.Unlock()
	return stepContext.ended
}

// end closes the Context to writing, once its step is over, answering whether the step recorded why it failed and,
// for a measurement on a verify, the first message it recorded.
func (stepContext *Context) end() (failed bool, measurementFailure *string) {
	stepContext.mutex.Lock()
	defer stepContext.mutex.Unlock()
	stepContext.ended = true
	return stepContext.failed, stepContext.measurementFailure
}

// hasFailed says whether the step has recorded why it failed.
func (stepContext *Context) hasFailed() bool {
	stepContext.mutex.Lock()
	defer stepContext.mutex.Unlock()
	return stepContext.failed
}

// enterCheck names the check whose Failures are written next, empty for none, answering the one named before.
func (stepContext *Context) enterCheck(name string) (before string) {
	stepContext.mutex.Lock()
	defer stepContext.mutex.Unlock()
	before, stepContext.check = stepContext.check, name
	return before
}

// runToolsIn has RunTool run every tool under root, a scratch tree copied from the change, until the function it
// answers is called, which gives the root RunTool ran under before back. A caller defers that call, so the step's
// later tools run in the project's root again however the judge ended, a panic among the ways. A tool the step runs
// side by side meanwhile runs under root too, as each RunChecks check's Failure names the check running.
func (stepContext *Context) runToolsIn(root string) (giveBack func()) {
	stepContext.mutex.Lock()
	defer stepContext.mutex.Unlock()
	before := stepContext.toolsRoot
	stepContext.toolsRoot = root
	return func() {
		stepContext.mutex.Lock()
		defer stepContext.mutex.Unlock()
		stepContext.toolsRoot = before
	}
}

// claimToolsRoot has RunTool run every tool under root, as runToolsIn does, only while no tree holds the step's tools
// already, and answers false, changing nothing, when one does. The look and the claim are one hold of the mutex, so of
// two claims at the same moment one is answered false, and a tool run side by side meanwhile reads one root or the
// other, never a root half given.
func (stepContext *Context) claimToolsRoot(root string) (giveBack func(), claimed bool) {
	stepContext.mutex.Lock()
	defer stepContext.mutex.Unlock()
	if stepContext.toolsRoot != "" {
		return nil, false
	}
	stepContext.toolsRoot = root
	return func() {
		stepContext.mutex.Lock()
		defer stepContext.mutex.Unlock()
		stepContext.toolsRoot = ""
	}, true
}

// InTree runs work with every tool the step runs meanwhile running in the tree at path in place of the project's
// root, and answers what work answers. The tree is a copy of the project's tree that lies outside its root, such as one
// a project copies its change into and runs its tests in. Every tool the step runs runs there, RunTool's and through
// it a go test's or a generator's, from any goroutine, a Tool's Directory then relative to the tree's root, and the
// tree's path is taken out of what each tool says, as the project's root is, so its words name paths relative to the
// tree.
//
// path is the tree's absolute path, and names a directory that exists. role names the tree in words for a person, a
// short phrase such as "the job's copy of the change", and is how the step names it, never by its path: the steward
// says on standard error that the step runs its tools in role, since the report holds no field that names where a
// step's tools ran. An empty role, a path that isn't absolute and one that names no directory are refused, and work
// doesn't run.
//
// The tree holds the step's tools alone until work returns: InTree within InTree is refused, and so is InTree while a
// generator's scratch tree holds them. When work returns, by an error or a panic among the ways, the tools run where
// they ran before, and a panic goes on as it was.
//
// The caller named the tree, so a Tool marked UnderTest runs in it too, and so does a Write generator judged meanwhile.
// Which code the tree holds is the caller's to answer for. An InPlace generator judged meanwhile still runs its tool in
// a scratch tree of its own, since that tool writes, and the tools run in this tree again once it is judged.
// What ChangeTree opens is the same as without it.
func (stepContext *Context) InTree(role string, path string, work func() error) error {
	named := strings.TrimSpace(report.OneLine(role))
	if named == "" {
		return Refuse("a tree a step runs its tools in is named by its role, and the step gave none")
	}
	if !filepath.IsAbs(path) {
		return Refuse(fmt.Sprintf("the step can't run its tools in %s: its path isn't absolute", named))
	}
	tree := filepath.Clean(path)
	information, failure := os.Stat(tree)
	switch {
	case failure != nil:
		return Refuse(fmt.Sprintf("the step can't run its tools in %s: it can't be read: %v", named, unwrapPath(failure)))
	case !information.IsDir():
		return Refuse(fmt.Sprintf("the step can't run its tools in %s: it isn't a directory", named))
	}
	giveBack, claimed := stepContext.claimToolsRoot(tree)
	if !claimed {
		return Refuse(fmt.Sprintf("the step can't run its tools in %s: they run in another tree already, which holds them until its work ends", named))
	}
	defer giveBack()
	run := stepContext.run
	fmt.Fprintf(stepContext.StandardError, "steward %s: %s runs its tools in %s\n", run.invocation.word, plain(stepContext.step.Name), run.relative(named))
	return work()
}

// toolsRootNow is the tree RunTool runs tools under, empty when it runs them in the project's root.
func (stepContext *Context) toolsRootNow() string {
	stepContext.mutex.Lock()
	defer stepContext.mutex.Unlock()
	return stepContext.toolsRoot
}

// Unit records one unit of the step's work finished: a package's tests, a target's build. Its Step is
// filled in with this step's name. A Replayed unit is refused when STEWARD_REPLAY is None, since that run reads
// nothing kept and every unit runs. A Skipped unit's Reason is written only on a Local run, whose Begin names Local or
// no run reason, and left out on every other, until every runner's reader reads it
// (libraries/nexus/source/steward/contract/Commands.md, Arguments, `--all`).
func (stepContext *Context) Unit(unit report.UnitEnded) error {
	if unit.Outcome == report.StepReplayed && stepContext.inputs.Replay == ReplayNone {
		return fmt.Errorf("steward: the unit %q says it was replayed, and %s is None, so every unit runs", unit.Name, VariableReplay)
	}
	if stepContext.inputs.RunReason != report.RunReasonLocal {
		unit.Reason = nil
	}
	unit.Step = stepContext.step.Name
	return stepContext.write(unit)
}

// Count records a number the step counted, under a name of the project's own. A step's tests are counted under the
// standard names by TestsEnded.
func (stepContext *Context) Count(name string, value uint64) error {
	return stepContext.write(report.Count{Name: name, Value: value, Step: new(stepContext.step.Name)})
}

// TestsEnded are a test step's tests by how each ended, and the units it ran, as the step says them once it ends
// (Context.TestsEnded).
type TestsEnded struct {
	// Passed, Failed and Skipped are the tests the step ran by how each ended, and Replayed the tests a kept green run
	// passed that the step replayed rather than ran, which none of the first three counts.
	Passed   uint64
	Failed   uint64
	Skipped  uint64
	Replayed uint64
	// Units are the units the step ran, a Go package's tests each, with the seconds each took, from which the ten
	// slowest are said. A unit replayed or skipped ran nothing, and isn't among them.
	Units []TimedUnit
}

// TimedUnit is one unit a test step ran, by its name, and the seconds it took.
type TimedUnit struct {
	Name    string
	Seconds float64
}

// slowestUnitsSaid is how many of a test step's units it names as it ends, the slowest first.
const slowestUnitsSaid = 10

// The seconds past which a slow unit is said in yellow, and past which in red, on a terminal; below the first it is
// gray.
const (
	slowUnitSeconds     = 5
	verySlowUnitSeconds = 30
)

// TestsEnded records the step's tests under the four standard count names, one of each, so a runner reads how many ran
// knowing nothing of the project: TestsPassed, TestsFailed and TestsSkipped, the tests the step ran by how each ended,
// and TestsReplayed, the tests a kept green run passed that the step replayed rather than ran (Report.md, Count). It
// then says the step's end for a person on its standard output: one line of its counts, the tests replayed and the
// seconds since it started, then the ten slowest units it ran, each with its seconds, gray on a terminal, yellow past 5
// seconds and red past 30 (libraries/nexus/source/steward/contract/Commands.md, Output). A step that runs tests calls
// it once, as it ends, zeros and all when no test ran or none replayed. Each count is written though one is refused,
// and the first refusal is answered.
func (stepContext *Context) TestsEnded(ended TestsEnded) error {
	var unwritten error
	for _, count := range []struct {
		name  string
		value uint64
	}{
		{report.CountTestsPassed, ended.Passed}, {report.CountTestsFailed, ended.Failed}, {report.CountTestsSkipped, ended.Skipped},
		{report.CountTestsReplayed, ended.Replayed},
	} {
		if written := stepContext.Count(count.name, count.value); written != nil && unwritten == nil {
			unwritten = written
		}
	}
	run := stepContext.run
	var said strings.Builder
	fmt.Fprintf(&said, "%s: %d passed, %d failed, %d skipped, %d replayed in %.1fs\n", plain(stepContext.step.Name),
		ended.Passed, ended.Failed, ended.Skipped, ended.Replayed, run.secondsSince(stepContext.began))
	slowest := slices.Clone(ended.Units)
	slices.SortStableFunc(slowest, func(first TimedUnit, second TimedUnit) int {
		return cmp.Compare(second.Seconds, first.Seconds)
	})
	for _, unit := range slowest[:min(len(slowest), slowestUnitsSaid)] {
		line := fmt.Sprintf("  %7.2fs %s", unit.Seconds, run.relative(unit.Name))
		if run.environment.StandardOutputIsTerminal {
			color := terminalGray
			switch {
			case unit.Seconds > verySlowUnitSeconds:
				color = terminalRed
			case unit.Seconds > slowUnitSeconds:
				color = terminalYellow
			}
			line = color + line + terminalPlain
		}
		said.WriteString(line + "\n")
	}
	// Ignored: standard output is a person's view of the run, and the counts are in the report whatever it takes.
	_, _ = io.WriteString(stepContext.StandardOutput, said.String())
	return unwritten
}

// The terminal's escapes for the colors a slow unit is said in, and the one that ends a color.
const (
	terminalGray   = "\x1b[90m"
	terminalYellow = "\x1b[33m"
	terminalRed    = "\x1b[31m"
	terminalPlain  = "\x1b[0m"
)

// Tier is the tier the step declares, empty for a step that runs no tests by tier.
func (stepContext *Context) Tier() Tier {
	return stepContext.step.Tier
}

// Packages are the packages `steward test <tier> <package>...` asked the step to run alone, each a directory relative
// to the root, as `./source/report`, or `.` for the root's own, a `_test.go` file named read as its directory, in the
// order given; nil runs every package. A step asked for packages keeps and replays no verdict, since a person who names
// one asked for it to run, runs each past another's failure (RunsPastFailure), and refuses one that holds none of its
// tier's tests, naming it.
func (stepContext *Context) Packages() []string {
	return slices.Clone(stepContext.run.invocation.packages)
}

// DeployedEnvironment is the deployment a Deployed step reaches, as `--environment` named it: Test when none was
// named, Staging or Local. Every program the step runs reads it in VariableDeployedEnvironment. A step of any other tier
// reaches none, and answers empty.
func (stepContext *Context) DeployedEnvironment() string {
	if stepContext.step.Tier != TierDeployed {
		return ""
	}
	if stepContext.run.invocation.environment == "" {
		return DeployedEnvironmentTest
	}
	return stepContext.run.invocation.environment
}

// TestRerun is the line a person types at the project's root to run one package of the step's tier again alone, as a
// failure's rerun says it: `go tool steward test unit ./source/report`, Project.Launch's words in place of
// `go tool steward` when it names them, each word quoted as a shell needs. packageDirectory is the package's directory
// relative to the root, as Packages names one. A step with no tier has no such line, and answers empty.
func (stepContext *Context) TestRerun(packageDirectory string) string {
	if stepContext.step.Tier.Word() == "" {
		return ""
	}
	launch := stepContext.run.project.Launch
	if launch == nil {
		launch = []string{"go", "tool", "steward"}
	}
	words := slices.Concat(launch, []string{"test", stepContext.step.Tier.Word(), packageDirectory})
	quoted := make([]string, len(words))
	for index, word := range words {
		quoted[index] = shellQuoted(word)
	}
	return strings.Join(quoted, " ")
}

// shellSafeWord is a word a shell reads as it stands.
var shellSafeWord = regexp.MustCompile(`^[A-Za-z0-9_./=:,+@-]+$`)

// shellQuoted is one word a shell reads as it is given, quoted when it needs to be.
func shellQuoted(word string) string {
	if shellSafeWord.MatchString(word) {
		return word
	}
	return "'" + strings.ReplaceAll(word, "'", `'\''`) + "'"
}

// Finding records something a check reported about the project's own files. Its Step is filled in. One past the
// report's bound on Findings is left out, and named in the one Finding the run writes for those left out once its last
// step has ended.
func (stepContext *Context) Finding(finding report.Finding) error {
	finding.Step = stepContext.step.Name
	return stepContext.write(finding)
}

// ErrStepFailed is what Fail answers once the step's Failure is recorded. A step that returns it ends Failed
// with that Failure alone, since the Failure already says why.
var ErrStepFailed = errors.New("steward: the step recorded why it failed")

// Fail records why the step failed, as Failure does, and answers ErrStepFailed for the step to return. It is
// the way to fail a step: a helper that fails through it hands its caller an error, so the caller stops there
// instead of going on to publish or integrate what the failed check was guarding. Once the step has ended it
// answers ErrStepEnded.
func (stepContext *Context) Fail(failure report.Failure) error {
	if written := stepContext.Failure(failure); written != nil {
		return written
	}
	return ErrStepFailed
}

// Failure records why the step failed and answers nil, so a step that names each of several failures, such
// as every failing test, records them all before it returns. Its Step is filled in. A step that records a
// Failure ends Failed even when it returns nil, since a report that says why a step failed is never read as
// a pass. A step that fails once, or a helper that fails for its caller, uses Fail instead, whose answer
// stops the caller. On a verify a Measure step's failure is a measurement that failed, which is reported and
// fails nothing, so it is written as a MeasurementFailed Finding in place of the Failure, and the step ends
// Skipped. Within RunChecks a Failure with no Where is written with the running check's name as its Where. One past the
// report's bound on Failures is left out of the report, and named in the one Failure the run writes for those left out
// once its last step has ended, and it still fails the step and is still said on standard error.
func (stepContext *Context) Failure(failure report.Failure) error {
	failure.Step = stepContext.step.Name
	stepContext.mutex.Lock()
	if failure.Where == nil && stepContext.check != "" {
		failure.Where = new(stepContext.check)
	}
	stepContext.mutex.Unlock()
	if stepContext.run.measuresOnVerify(stepContext.step.Phase) {
		return stepContext.measurementFailed(failure)
	}
	if written := stepContext.write(failure); written != nil {
		return written
	}
	stepContext.mutex.Lock()
	stepContext.failed = true
	stepContext.mutex.Unlock()
	stepContext.run.tellFailure(stepContext.StandardError, failure)
	return nil
}

// measurementFailed writes a Measure step's Failure on a verify as what it is there, a measurement that failed: a
// Finding with rule MeasurementFailed, about no file, holding the Failure's message and lines. The first such
// message is kept as the step's reason, and the step ends Skipped rather than Failed.
func (stepContext *Context) measurementFailed(failure report.Failure) error {
	finding := report.Finding{Step: failure.Step, Rule: ruleMeasurementFailed, Message: failure.Message, Lines: failure.Lines}
	if written := stepContext.write(finding); written != nil {
		return written
	}
	stepContext.mutex.Lock()
	stepContext.failed = true
	if stepContext.measurementFailure == nil {
		stepContext.measurementFailure = new(failure.Message)
	}
	stepContext.mutex.Unlock()
	stepContext.run.tellMeasurementFailed(finding)
	return nil
}

// Metric records one measurement. It must be a metric the project declares, with the same unit and the
// same direction, so a number compared by name across runs always means the same thing.
func (stepContext *Context) Metric(metric report.Metric) error {
	declared := slices.IndexFunc(stepContext.run.project.Metrics, func(declared report.DeclaredMetric) bool {
		return declared.Name == metric.Name
	})
	if declared < 0 {
		return fmt.Errorf("steward: the metric %q isn't one the project declares", metric.Name)
	}
	if want := stepContext.run.project.Metrics[declared]; want.Unit != metric.Unit || want.Better != metric.Better {
		return fmt.Errorf("steward: the metric %q is declared in %s, %s is better, and was given in %s, %s is better",
			metric.Name, want.Unit, want.Better, metric.Unit, metric.Better)
	}
	return stepContext.write(metric)
}

// Event records an event of the project's own. It must match an event the project declares: its name,
// every field listed with the type declared, and no declared field missing, as a runner holding the
// declaration would require.
func (stepContext *Context) Event(event report.Event) error {
	if failure := checkEventDeclared(stepContext.run.project.Events, event); failure != nil {
		return failure
	}
	return stepContext.write(event)
}

// Artifact records something the command produced to keep or publish, with its sha256. Its Step is filled in.
func (stepContext *Context) Artifact(artifact report.Artifact) error {
	artifact.Step = stepContext.step.Name
	return stepContext.write(artifact)
}

// KeepArtifact keeps something release made, the file at file, a path relative to the project's root with forward
// slashes or an absolute one, as the Artifact name, and records that Artifact for the step. The Artifact's sha256 and
// byte count are read from the bytes kept, never handed. With `STEWARD_ARTIFACTS_DIRECTORY` set the bytes are written
// there under name too (libraries/nexus/source/steward/contract/Commands.md, Inputs), with the file's own permission
// bits, so an executable is kept executable, and nothing beyond them: the file is written whole first, beside its name
// under a name starting with a dot, and linked into place only if no file of that name is there, so a runner reading
// the directory never meets half a file and a file the directory held before is never taken for this run's. The
// Artifact is recorded only once the file is there, and an Artifact the report refuses takes its file away again, so
// the directory holds no file without its Artifact and the report no kept Artifact without its file. With it unset only
// the Artifact is recorded.
//
// name is one file name, with no slash and not starting with a dot, . and .. among them, since a file in
// `STEWARD_ARTIFACTS_DIRECTORY` whose name starts with a dot is one a keep writes first. A name kept already this run
// is refused, naming it, since it names one file. Only release keeps an artifact. An Artifact naming where something
// was published, with no bytes in hand or with bytes kept already, is recorded through Artifact instead, which writes
// no file.
func (stepContext *Context) KeepArtifact(name string, file string) error {
	return stepContext.keepArtifact(name, func() (io.ReadCloser, fs.FileMode, error) {
		path := filepath.FromSlash(file)
		if !filepath.IsAbs(path) {
			path = filepath.Join(stepContext.WorkingDirectory, path)
		}
		information, failure := os.Lstat(path)
		if failure != nil {
			return nil, 0, failure
		}
		if !information.Mode().IsRegular() {
			return nil, 0, errors.New("it isn't a regular file")
		}
		opened, failure := os.Open(path)
		if failure != nil {
			return nil, 0, failure
		}
		return opened, information.Mode().Perm(), nil
	})
}

// KeepArtifactBytes keeps content as the Artifact name, as KeepArtifact keeps a file's bytes, written with mode's
// permission bits and nothing beyond them: 0o755 for an executable, 0o644 for a file only read.
func (stepContext *Context) KeepArtifactBytes(name string, content []byte, mode fs.FileMode) error {
	return stepContext.keepArtifact(name, func() (io.ReadCloser, fs.FileMode, error) {
		return io.NopCloser(bytes.NewReader(content)), mode.Perm(), nil
	})
}

// keepArtifact is KeepArtifact's work, its bytes and the permission bits they are kept with read from what open
// answers.
func (stepContext *Context) keepArtifact(name string, open func() (io.ReadCloser, fs.FileMode, error)) error {
	run := stepContext.run
	if stepContext.isEnded() {
		return ErrStepEnded
	}
	if run.command != report.CommandRelease {
		return errors.New("steward: only release keeps an artifact with its bytes")
	}
	if !isArtifactName(name) {
		return fmt.Errorf("steward: an artifact's name is one file name, with no slash and not starting with a dot, "+
			"and was given %q", name)
	}
	if !run.claimArtifactName(name) {
		return fmt.Errorf("steward: the artifact %s was kept already in this run, and a name is one file", name)
	}
	kept := false
	defer func() {
		if !kept {
			run.releaseArtifactName(name)
		}
	}()
	content, mode, failure := open()
	if failure != nil {
		return fmt.Errorf("steward: the artifact %s's file can't be read: %w", name, unwrapPath(failure))
	}
	defer content.Close() // Ignored: the bytes were only read, and what was read is checked as it is copied.
	artifactsDirectory := stepContext.ArtifactsDirectory()
	if artifactsDirectory == nil {
		artifact, failure := describeArtifact(name, content, io.Discard)
		if failure != nil {
			return failure
		}
		if failure := stepContext.Artifact(artifact); failure != nil {
			return failure
		}
		kept = true
		return nil
	}
	directory := *artifactsDirectory
	if !filepath.IsAbs(directory) {
		directory = filepath.Join(stepContext.WorkingDirectory, directory)
	}
	path := filepath.Join(directory, name)
	artifact, failure := writeArtifactFile(name, content, mode, directory, path)
	if failure != nil {
		return failure
	}
	artifact.Step = stepContext.step.Name
	// Refused at the turn of a step running alongside others, the Artifact takes its file and its name back with it.
	refusedAtItsTurn := func() error {
		run.releaseArtifactName(name)
		return os.Remove(path)
	}
	if failure := stepContext.writeOrUndo(artifact, refusedAtItsTurn); failure != nil {
		if removeFailure := os.Remove(path); removeFailure != nil {
			return fmt.Errorf("steward: the artifact %s was refused by the report (%w), and its file in %s can't be "+
				"removed: %w", name, failure, VariableArtifactsDirectory, unwrapPath(removeFailure))
		}
		return failure
	}
	kept = true
	return nil
}

// Baseline records what the next run compares against, handed back to it in STEWARD_PREVIOUS_BASELINE. The value
// is any value encoding/json writes, or JSON text already written as a json.RawMessage. A report holds
// one Baseline.
func (stepContext *Context) Baseline(value any) error {
	text, failure := json.Marshal(value)
	if failure != nil {
		return fmt.Errorf("steward: the baseline isn't JSON: %w", failure)
	}
	return stepContext.write(report.Baseline{Value: text})
}

// Integration asks the runner to integrate tree in place of the change, with message, when the project changes what
// is integrated. Only a verify run whose run reason is Integrate and that runs every step integrates, and only once
// every step passed, so the integration is held and written after the last step; any other run answers an error.
func (stepContext *Context) Integration(tree string, message string) error {
	run := stepContext.run
	if stepContext.isEnded() {
		return ErrStepEnded
	}
	if run.command != report.CommandVerify {
		return errors.New("steward: only verify integrates a change")
	}
	if run.inputs.RunReason != report.RunReasonIntegrate {
		return fmt.Errorf("steward: only an Integrate run integrates a change, and this run's reason is %s", run.inputs.RunReason)
	}
	if len(run.invocation.steps) > 0 {
		// An integration speaks for the whole change, and a verify of named steps has judged only some of it.
		return errors.New("steward: a verify of named steps integrates nothing, since it judged only part of the change")
	}
	if !isLowercaseHex(tree, 40) {
		return fmt.Errorf("steward: an integration's tree is 40 lowercase hex digits, and was given %q", tree)
	}
	run.mutex.Lock()
	defer run.mutex.Unlock()
	if run.integration != nil {
		return errors.New("steward: a run integrates one tree, and an integration was given already")
	}
	run.integration = &report.Integration{Tree: tree, Message: message}
	return nil
}

// unwrapPath keeps a file error's cause and drops its path, which is the machine's own.
func unwrapPath(failure error) error {
	var pathError *fs.PathError
	if errors.As(failure, &pathError) {
		return pathError.Err
	}
	return failure
}

// isRelativePath holds a path to the report's grammar for a relative path, so a generated file's Finding is one a
// reader accepts and generate's write of it lands under the project's root.
func isRelativePath(path string) bool {
	if path == "" || strings.HasPrefix(path, "/") || strings.Contains(path, `\`) {
		return false
	}
	if len(path) >= 2 && path[1] == ':' {
		return false
	}
	for segment := range strings.SplitSeq(path, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return false
		}
	}
	return true
}

// checkEventDeclared holds an event to the project's declaration, in the order a reader handed it checks.
func checkEventDeclared(declared []report.DeclaredEvent, event report.Event) error {
	index := slices.IndexFunc(declared, func(change report.DeclaredEvent) bool { return change.Name == event.Name })
	if index < 0 {
		return fmt.Errorf("steward: the event %q isn't one the project declares", event.Name)
	}
	fields := declared[index].Fields
	for _, eventField := range event.Fields {
		fieldIndex := slices.IndexFunc(fields, func(change report.DeclaredField) bool { return change.Name == eventField.Name })
		if fieldIndex < 0 {
			return fmt.Errorf("steward: the event %s has a field %q its declaration doesn't list", event.Name, eventField.Name)
		}
		if eventField.Value == nil || eventField.Value.FieldType() != fields[fieldIndex].Type {
			return fmt.Errorf("steward: the event %s's field %s is declared %s", event.Name, eventField.Name, fields[fieldIndex].Type)
		}
	}
	for _, declaredField := range fields {
		if !slices.ContainsFunc(event.Fields, func(eventField report.EventField) bool { return eventField.Name == declaredField.Name }) {
			return fmt.Errorf("steward: the event %s lacks its declared field %s", event.Name, declaredField.Name)
		}
	}
	return nil
}
