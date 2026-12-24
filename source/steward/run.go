package steward

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/system-inc/steward-go/source/report"
)

// phaseOrder is the order a command runs its phases in, libraries/nexus/source/steward/contract/Commands.md's Steps and
// their order.
var phaseOrder = []report.Phase{
	report.PhasePrepare,
	report.PhasePreflight,
	report.PhaseBuild,
	report.PhaseCheck,
	report.PhaseTest,
	report.PhaseMeasure,
	report.PhasePackage,
	report.PhasePublish,
	report.PhaseDeploy,
}

// phaseIndex is a phase's place in phaseOrder, or -1 for a phase outside the contract's set.
func phaseIndex(phase report.Phase) int {
	return slices.Index(phaseOrder, phase)
}

// exitCodes are each outcome's exit code, libraries/nexus/source/steward/contract/Commands.md's Exit codes.
var exitCodes = map[report.Outcome]int{
	report.OutcomePassed:   0,
	report.OutcomeFailed:   1,
	report.OutcomeRefused:  2,
	report.OutcomeNotNow:   75,
	report.OutcomeTimedOut: 124,
}

// ruleMeasurementFailed is the rule of the Finding a measurement that failed on a verify is written as.
const ruleMeasurementFailed = "MeasurementFailed"

// ruleFindingsLeftOut is the rule of the Finding that names the Findings left out past the report's bound.
const ruleFindingsLeftOut = "FindingsLeftOut"

// notAsked is why a step a verify of named steps wasn't asked is Skipped, as Report.md's StepEnded spells it.
const notAsked = "not asked"

// commandRun is one run of one command: what it was asked, where its report goes, and what its steps left for
// after the last of them.
type commandRun struct {
	project     Project
	environment Environment
	output      *lineGuard
	writer      *report.Writer
	invocation  invocation
	command     report.Command
	held        *Command
	inputs      Inputs
	// runReasonNamed is the run reason Begin names, nil when it names none.
	runReasonNamed *report.RunReason
	started        time.Time
	// roots are the project's root as the machine spells it, taken out of every text the run writes or says.
	roots []string
	// copiedRoots are the change's read-only copy and the scratch it lies in, as the machine spells them, each once a
	// step has asked for it, taken out of every text as roots are. rootsMutex guards them, since a step
	// copies a tree from its own goroutine.
	rootsMutex  sync.Mutex
	copiedRoots []string

	// mutex guards what steps hand back from their own goroutines.
	mutex       sync.Mutex
	integration *report.Integration
	// integrates is the integration a run whose every step let it writes as it ends, nil while none is. Only the run's own
	// goroutine reads or writes it.
	integrates *report.Integration
	// artifactsKept names every artifact a step kept with its bytes, or is keeping, each one file, so a name is kept
	// once a run.
	artifactsKept map[string]bool
	// reportFailure is the first object the skeleton couldn't write. A report that doesn't read whole is no
	// report, so a run that would pass doesn't.
	reportFailure error
	// endReason is why a run that judged nothing ended: the first refusal, hold or deadline, written as End's
	// reason, since such a run has no Failure to say it.
	endReason string
	// judged is true once a step of the project's own that judges passed or replayed. A run in which none did judged
	// nothing, and is refused rather than passed. Only the run's own goroutine reads or writes it, as it does every
	// StepEnded.
	judged bool
	// firstSkipped names the first step that ended Skipped, whatever skipped it, empty while none has. A
	// measurement on a verify that skipped holds nothing back, so it is never this step.
	firstSkipped string
	// failedAt names the first step that ended Failed, empty while none has, for the reason every later step is
	// Skipped with.
	failedAt string
	// measureSkipped are the measurements on a verify that ended Skipped, in the order they ended, each with its
	// reason, for the Integration to name.
	measureSkipped []report.MeasureSkip
	// machineRead delivers the machine read as the run began, nil when nothing was read, and stopMachineRead
	// stops what is still being read. Both are nil for a run that reads no machine.
	machineRead     <-chan *report.Machine
	stopMachineRead context.CancelFunc
	// machine is the Machine written, nil while none is: set once before any step starts, and only read after.
	machine *report.Machine
	// declared is the Declaration a describe run wrote, so the words it says hold the same install as its report.
	declared *report.Declaration
	// unreadBeneath are the submodules the declared install holds at their pin whose own submodules weren't read, for
	// describe to name.
	unreadBeneath []report.InstallModule
	// changeTree is the change's tree, copied read-only on the first step that asks for it, and removed as the run
	// ends.
	changeTree changeTreeCopy
	// stepsRan are the steps started this run, in the order each started, for the Failure of a copied tree that changed
	// to name. Only the run's own goroutine reads or writes them.
	stepsRan []Step
	// countedMutex guards findings and failures, and is held across the write of a Finding or a Failure, so what is
	// counted is what the report holds, whichever goroutine writes.
	countedMutex sync.Mutex
	findings     countedObjects
	failures     countedObjects
	// poolCores are the cores the share of the machine's pool the run's tools run in is worth, so a go they start runs
	// that wide (sharedGoTool): a measure's own share once it holds it, or else the share the steward was started
	// inside, as STEWARD_POOL_CORES says it, read once as the run begins. 0 is no share.
	poolCores int
	// poolHoldsEveryToken says the run's own share holds every token, as a measure's does, so a go its tools start
	// takes no -p or `GOMAXPROCS` from poolCores (sharedGoTool). False inside a parent's share, whose tokens it can't
	// see.
	poolHoldsEveryToken bool
	// replayedFrom says the key a kept verdict that answers this verify was found at, empty while none does: every step
	// the run would run then ends Replayed, and every Measure step Skipped (verdicts.go).
	replayedFrom string
	// verdictToKeep is the verdict this verify keeps once it ends Passed, its report whole, nil when it keeps none.
	verdictToKeep *verdictToKeep
	// judgedCommit is the commit the run judges (judgedCommitOf), nil when it can't be named,
	// and then no step verdict is kept, since a kept verdict names the run it came from by its commit.
	judgedCommit *string
	// stepVerdicts is how the run keeps and replays step verdicts, read on the first step that declares what it reads
	// (step_verdicts.go), nil until then. Only the run's own goroutine reads or writes it.
	stepVerdicts *stepVerdictPolicy
	// keptStepVerdicts is true once a step's verdict was kept, so the store is pruned once as the run ends.
	keptStepVerdicts bool
}

// countedObjects counts the objects of one type a report holds a bounded number of: those written, and those left out
// past the bound, by the step that wrote each, the steps in the order each first left one out.
type countedObjects struct {
	written       int
	leftOut       int
	leftOutSteps  []string
	leftOutByStep map[string]int
}

// leaveOut counts one object of step left out.
func (counted *countedObjects) leaveOut(step string) {
	if counted.leftOutByStep == nil {
		counted.leftOutByStep = map[string]int{}
	}
	if counted.leftOutByStep[step] == 0 {
		counted.leftOutSteps = append(counted.leftOutSteps, step)
	}
	counted.leftOutByStep[step]++
	counted.leftOut++
}

// leftOutSaid says how many were left out past bound and of which steps, singular and plural naming one and many.
func (counted *countedObjects) leftOutSaid(singular string, plural string, bound int) string {
	steps := make([]string, 0, len(counted.leftOutSteps))
	for _, step := range counted.leftOutSteps {
		steps = append(steps, fmt.Sprintf("%s %d", step, counted.leftOutByStep[step]))
	}
	if counted.leftOut == 1 {
		return fmt.Sprintf("1 %s past the report's bound of %d wasn't written: %s", singular, bound, strings.Join(steps, ", "))
	}
	return fmt.Sprintf("%d %s past the report's bound of %d weren't written: %s", counted.leftOut, plural, bound, strings.Join(steps, ", "))
}

// because keeps the first reason a run ended without judging, and later ones only on standard error.
func (run *commandRun) because(reason string) {
	if run.endReason == "" {
		run.endReason = reason
	}
}

// Run runs the command its arguments name, writes its report, and answers the exit code: 0 Passed, 1 Failed,
// 2 Refused, 75 NotNow, 124 TimedOut. run and generate, which judge nothing, and the project's own commands write no
// report and answer their own exit codes (runUnderPool, runGenerate, runProjectCommand). It reads nothing of the
// process but what environment holds.
func Run(project Project, arguments []string, environment Environment) int {
	if environment.StandardOutput == nil {
		environment.StandardOutput = io.Discard
	}
	if environment.StandardError == nil {
		environment.StandardError = io.Discard
	}
	// Run and generate write no frame for a half line to hide, so their output passes through unguarded.
	if len(arguments) > 0 && arguments[0] == runWord {
		return runUnderPool(project, arguments[1:], environment)
	}
	if len(arguments) > 0 && arguments[0] == generateWord {
		return runGenerate(project, arguments[1:], environment)
	}
	// The project's own commands write no report either, and their exit is their own.
	if findsProjectCommand(project, arguments) {
		return runProjectCommand(project, arguments, environment)
	}
	output := newLineGuard(environment.StandardOutput, environment.StandardError)
	// Everything the run writes to standard error, its own words and the programs its steps run, goes through the
	// guard, so a frame on standard output starts a fresh line in a log that joins the two.
	environment.StandardError = standardErrorView{guard: output}
	parsed := parseArguments(project, arguments)
	refuse := func(problem error) int {
		fmt.Fprintf(environment.StandardError, "steward: refused: %s\n", problem)
		return exitCodes[report.OutcomeRefused]
	}

	// A retired name refuses the steward before anything runs, whatever it was asked (retiredVariableProblem). Help and
	// a command line naming no command the project holds write no report, so they say it on standard error alone; a
	// command that writes one says it in its End too (execute).
	if retired := retiredVariableProblem(environment); retired != nil && (parsed.help || parsed.command == "") {
		return refuse(retired)
	}
	// Help beside a command the project doesn't hold, or an argument it doesn't know, isn't help: the run is
	// refused, and where a command is named its report says so below.
	if parsed.help && parsed.commandProblem == nil && parsed.argumentProblem == nil {
		// A project whose declaration doesn't read is refused on every run of its steward, help among them.
		if problem := validateProject(project); problem != nil {
			return refuse(problem)
		}
		writeHelp(lineStart{guard: output}, project, parsed)
		return exitCodes[report.OutcomePassed]
	}
	// With no command there is no Begin to write, so the refusal is said on standard error alone.
	if parsed.command == "" {
		return refuse(parsed.commandProblem)
	}
	if environment.Now == nil {
		return refuse(errors.New("the environment has no clock to time the command with"))
	}
	if !filepath.IsAbs(environment.WorkingDirectory) {
		return refuse(errors.New("the working directory couldn't be read, and it is the project's root"))
	}
	writer, closeDestination, failure := openReport(parsed.reportDestination, environment, output)
	if failure != nil {
		return refuse(failure)
	}
	roots := rootsOf(environment.WorkingDirectory)
	// The writer is the one place every text a report holds passes through, whichever code built it, so the
	// project's root comes out there: a step's own Failure as surely as an error the skeleton words.
	writer.SetRoots(roots...)

	run := &commandRun{
		project:     project,
		environment: environment,
		output:      output,
		writer:      writer,
		invocation:  parsed,
		command:     parsed.command,
		held:        parsed.held,
		started:     environment.Now(),
		roots:       roots,
	}
	outcome := run.execute()
	if failure := run.changeTree.remove(); failure != nil {
		fmt.Fprintf(environment.StandardError, "steward %s: the change's copied tree couldn't be removed: %v\n", parsed.word, unwrapPath(failure))
	}
	// A run that would pass fails when its report isn't whole, and notWhole says why. Every step it ran passed, so no
	// Failure holds it, and End does. A run a step already failed keeps its own outcome and says nothing here.
	notWhole := ""
	failNotWhole := func() {
		if outcome == report.OutcomePassed && run.reportFailure != nil {
			outcome, notWhole = report.OutcomeFailed, reportNotWhole(run.reportFailure)
		}
	}
	failNotWhole()
	// A verify that printed past its project's budget fails with no Failure either, since every step it ran has already
	// ended as it ended. Standard error says it on every run.
	pastBudget := run.printedPastBudget(outcome)
	if pastBudget != "" {
		fmt.Fprintf(environment.StandardError, "steward %s: %s\n", parsed.word, pastBudget)
		outcome = report.OutcomeFailed
	}
	run.say("%s %s in %.1fs", parsed.word, outcome, run.secondsSince(run.started))
	if environment.CountLines {
		run.write(report.Count{Name: linesPrintedCount, Value: run.output.linesPrinted()})
	}
	// Nothing but End may follow an Integration, so it is written after the count, which waits for the last line the run
	// says, and only by a run that still passes: one past its line budget, or whose report isn't whole, integrates nothing.
	if run.integrates != nil && outcome == report.OutcomePassed && run.reportFailure == nil {
		run.write(*run.integrates)
	}
	// The count or the Integration may be what the report couldn't hold, so End says the outcome the exit does, and why.
	failNotWhole()
	end := report.End{Outcome: outcome, Seconds: run.secondsSince(run.started)}
	switch {
	case outcome == report.OutcomeRefused || outcome == report.OutcomeNotNow || outcome == report.OutcomeTimedOut:
		reason := run.endReason
		if reason == "" {
			// Unreachable while every such outcome sets a reason, and a report still says something if one doesn't.
			reason = "the run ended without judging, and no reason was kept"
		}
		end.Reason = &reason
	case pastBudget != "":
		end.Reason = &pastBudget
	case notWhole != "":
		end.Reason = &notWhole
	}
	run.write(end)
	if closeFailure := writer.Close(); closeFailure != nil {
		run.noteReportFailure(closeFailure)
	}
	if closeFailure := closeDestination(); closeFailure != nil {
		run.noteReportFailure(closeFailure)
	}
	failNotWhole()
	// Only a verify that ends Passed, its report whole and its lines within its budget, is kept as green.
	if outcome == report.OutcomePassed {
		run.keepVerdict()
	}
	run.pruneStepVerdicts()
	return exitCodes[outcome]
}

// linesPrintedCount is the name of the count of the lines a run printed for a person, its report's frames left out,
// written with no step as the run ends (libraries/nexus/source/steward/contract/Report.md, Count).
const linesPrintedCount = "LinesPrinted"

// printedPastBudget is why a verify that would end Passed ends Failed instead, having printed more lines for a person
// than its project's LinesMost allows, the line it ends with counted (libraries/nexus/source/steward/contract/
// Commands.md, Output), naming the count and the budget. It is empty for a run within its budget, one that wouldn't
// pass, any command but verify, and a project that sets no budget.
func (run *commandRun) printedPastBudget(outcome report.Outcome) string {
	if run.command != report.CommandVerify || outcome != report.OutcomePassed || run.project.LinesMost == 0 {
		return ""
	}
	printed := run.output.linesOnceSaid()
	if printed <= run.project.LinesMost {
		return ""
	}
	return fmt.Sprintf("the run printed %d lines, past the %d the project allows (LinesMost); a passing test prints nothing, so what printed the rest is the step to quiet", printed, run.project.LinesMost)
}

// rootsOf is the project's root as the machine may spell it in a tool's words: as it was handed, and as the
// path its links resolve to, such as macOS's /private/var for /var, when that differs.
func rootsOf(root string) []string {
	roots := []string{root}
	if resolved, failure := filepath.EvalSymlinks(root); failure == nil && resolved != root {
		roots = append(roots, resolved)
	}
	return roots
}

// relative is text a step built, readied for a person's terminal: the project's root taken out, as the
// report's writer takes it out, and every control character shown rather than obeyed.
func (run *commandRun) relative(text string) string {
	return plain(report.RelativeToRoots(text, run.textRoots()...))
}

// textRoots are every root taken out of a text the run writes or says: each of the change's copied trees once it is
// copied, then the project's.
func (run *commandRun) textRoots() []string {
	run.rootsMutex.Lock()
	defer run.rootsMutex.Unlock()
	return append(slices.Clone(run.copiedRoots), run.roots...)
}

// addCopiedRoots takes one of the change's copied trees out of every text the run writes or says from now on, in
// the report and on standard error alike, as the project's root is: a tool run in the tree names its files by the
// tree's path, as a panic's trace does, and neither names a path of the machine's.
func (run *commandRun) addCopiedRoots(roots []string) {
	run.rootsMutex.Lock()
	run.copiedRoots = append(run.copiedRoots, roots...)
	run.rootsMutex.Unlock()
	// Generate's run writes no report, and holds no writer.
	if run.writer != nil {
		run.writer.SetRoots(run.textRoots()...)
	}
}

// openReport opens the report's destination: framed on standard output for Log, or when none is named and
// standard output isn't a terminal; plain lines in a file for a path; kept back from a person's terminal
// otherwise, through a writer that still holds every object to the contract.
func openReport(destination *string, environment Environment, output *lineGuard) (*report.Writer, func() error, error) {
	closeNothing := func() error { return nil }
	switch {
	case destination == nil && environment.StandardOutputIsTerminal:
		return report.NewFileWriter(io.Discard), closeNothing, nil
	case destination == nil || *destination == reportToLog:
		return report.NewLogWriter(lineStart{guard: output, frames: true}), closeNothing, nil
	}
	path := *destination
	if !filepath.IsAbs(path) {
		path = filepath.Join(environment.WorkingDirectory, path)
	}
	file, failure := os.Create(path)
	if failure != nil {
		return nil, nil, fmt.Errorf("the report's file %q can't be written: %v", *destination, unwrapPath(failure))
	}
	return report.NewFileWriter(file), file.Close, nil
}

// execute writes Begin, refuses what can't run, and runs the command, answering its outcome. Run writes End.
func (run *commandRun) execute() report.Outcome {
	// The machine is read as the run begins, beside reading the inputs and the checkout, and waited for just
	// before the first step (runSteps), since the report holds it before any step's object. A run refused
	// before any step stops the reads and writes no Machine, and describe and explain, which hold no step, read none.
	if run.held != nil {
		var machineContext context.Context
		machineContext, run.stopMachineRead = context.WithCancel(context.Background())
		defer run.stopMachineRead()
		run.machineRead = startMachineRead(machineContext, run.environment.Machine, run.project)
	}
	inputs, inputProblem := readInputs(run.environment)
	run.inputs = inputs
	run.poolCores = parentCores(run.environment)
	// One commit is the run's everywhere: what Begin names, what describe reads its pins from, what a step is told it
	// judges and what a kept verdict comes from. A change commit set but unreadable is refused below.
	run.judgedCommit = judgedCommitOf(run.environment, inputs)
	// Begin names the run reason the runner set, so a preview's report never reads as an integration's. One the inputs
	// couldn't be read for is named nowhere, as the base isn't, since the inputs read in its place are none.
	var runReason *report.RunReason
	if _, runReasonSet := run.environment.variable(VariableRunReason); runReasonSet && inputProblem == nil {
		runReason = &inputs.RunReason
	}
	run.runReasonNamed = runReason
	// The FirstParent step exists only on Integrate or Preview with a base: on any other run there is no merge to hold
	// the change to. The Generated step is verify's alone, whenever the project holds a generator, and so is the Secrets
	// step, whenever it declares a secret pattern.
	var steps []Step
	if run.held != nil {
		steps = orderedSteps(run.held, (run.inputs.RunReason == report.RunReasonIntegrate || run.inputs.RunReason == report.RunReasonPreview) && run.inputs.BaseCommit != nil, run.generatorsJudged(), run.secretsJudged())
	}
	// A retired name comes first, before any other refusal, since a runner that set one learns from it to set the new
	// names whatever else it asked.
	problems := []error{
		retiredVariableProblem(run.environment), run.invocation.commandProblem, run.invocation.argumentProblem,
		validateProject(run.project), inputProblem,
		run.askedProblem(steps), run.previewProblem(steps), run.poolProblem(), run.packagesProblem(), run.publishProblem(),
	}
	// Every problem a run is refused for before any step is known before Begin is written, so Begin names the steps
	// asked, in the order they run, only on a run that goes on to run them: what a refused run was asked may not be a
	// list a report can hold.
	var asked []string
	if !slices.ContainsFunc(problems, func(problem error) bool { return problem != nil }) {
		for _, step := range steps {
			if slices.Contains(run.invocation.steps, step.Name) {
				asked = append(asked, step.Name)
			}
		}
	}
	run.write(report.Begin{Command: run.command, Project: run.project.Name, Commit: run.judgedCommit, Base: inputs.BaseCommit, Steps: asked, RunReason: runReason})
	// Describe reads the install's pins from the commit its Begin names (Commands.md, describe, The install).
	if run.command == report.CommandDescribe {
		problems = append(problems, run.writeDeclaration(errors.Join(problems...) == nil, run.judgedCommit))
	}
	for _, problem := range problems {
		var held *notNow
		switch {
		case problem == nil:
		case errors.As(problem, &held):
			// Ignored: standard error is a person's view of the run, and the report's End holds the reason whatever it
			// takes.
			fmt.Fprintf(run.environment.StandardError, "steward %s: not now: %s\n", run.invocation.word, problem)
			run.because(problem.Error())
			return report.OutcomeNotNow
		default:
			fmt.Fprintf(run.environment.StandardError, "steward %s: refused: %s\n", run.invocation.word, problem)
			run.because(problem.Error())
			return report.OutcomeRefused
		}
	}
	switch run.command {
	case report.CommandDescribe:
		return run.describe()
	case report.CommandExplain:
		return run.explain()
	}
	return run.runSteps(steps)
}

// generatorsJudged are the generators the run's command judges in the library's Generated step: the project's on
// verify, and none on any other command.
func (run *commandRun) generatorsJudged() []Generator {
	if run.command != report.CommandVerify {
		return nil
	}
	return run.project.Generators
}

// secretsJudged are the secret patterns the run's command holds the tree to in the library's Secrets step: the
// project's on verify, and none on any other command.
func (run *commandRun) secretsJudged() []string {
	if run.command != report.CommandVerify {
		return nil
	}
	return run.project.Secrets
}

// askedProblem refuses a --step naming a step this run doesn't hold: the library's own FirstParent holds only on
// Integrate or Preview with a base, so naming it on any other run is refused like any other name the verify doesn't
// hold.
func (run *commandRun) askedProblem(steps []Step) error {
	for _, name := range run.invocation.steps {
		if slices.ContainsFunc(steps, func(step Step) bool { return step.Name == name }) {
			continue
		}
		if name == FirstParentStepName {
			return fmt.Errorf("--%s %s names the library's own step, which runs only on Integrate or Preview with %s set, and this run is not one", flagStep, name, VariableBaseCommit)
		}
		return fmt.Errorf("--%s %q names no step %s holds", flagStep, name, run.invocation.word)
	}
	return nil
}

// packagesProblem refuses a package a test of one tier was asked to run alone that is no directory under the project's
// root, naming it. Whether it holds tests of the tier only a step's own listing knows, and the step refuses one that
// holds none.
func (run *commandRun) packagesProblem() error {
	for _, named := range run.invocation.packages {
		information, failure := os.Stat(filepath.Join(run.environment.WorkingDirectory, filepath.FromSlash(named)))
		if failure != nil || !information.IsDir() {
			return fmt.Errorf("the package %s is no directory under the project's root", named)
		}
	}
	return nil
}

// publishProblem refuses a release that would publish with no commit git can name: no change named and no HEAD to read
// (libraries/nexus/source/steward/contract/Commands.md, release). The base is then only the caller's word for what was
// laid, which is enough to build from on a dry run, and not to publish, which can't be taken back.
func (run *commandRun) publishProblem() error {
	if run.command != report.CommandRelease || run.isDryRun() {
		return nil
	}
	if _, changeNamed := run.environment.variable(VariableChangeCommit); changeNamed || readHead(run.environment.WorkingDirectory) != nil {
		return nil
	}
	return fmt.Errorf("release needs a commit git can name, since what it publishes can't be taken back: %s is unset and the checkout's HEAD can't be read; with --%s it does every step but Publish without one", VariableChangeCommit, flagDryRun)
}

// previewProblem refuses a Preview that would run a step that ships, one of the Publish or Deploy phase, naming the
// first in the order the steps run: a preview judges a merge that may never be integrated, so it never pushes and never
// writes the base's history. A step the run won't run refuses nothing: one a verify of named steps didn't ask, or a dry
// run's Publish.
func (run *commandRun) previewProblem(steps []Step) error {
	if run.inputs.RunReason != report.RunReasonPreview {
		return nil
	}
	for _, step := range steps {
		switch {
		case step.Phase != report.PhasePublish && step.Phase != report.PhaseDeploy:
			// The step ships nothing.
		case len(run.invocation.steps) > 0 && !slices.Contains(run.invocation.steps, step.Name), run.publishesNothing(step):
			// The run won't run the step.
		default:
			return fmt.Errorf("%s is Preview, which never pushes or releases, and %s is a step of the %s phase, which ships", VariableRunReason, step.Name, step.Phase)
		}
	}
	return nil
}

// publishesNothing says whether step is the Publish of a release's dry run, which is skipped rather than run.
func (run *commandRun) publishesNothing(step Step) bool {
	return run.command == report.CommandRelease && step.Phase == report.PhasePublish && run.isDryRun()
}

// runSteps runs the command's steps, already in phase order, failing fast: once a step fails, refuses, is held or
// times out, every later step is recorded Skipped, standing alone. Under --all a failed step stops nothing: every step
// after it runs but a measurement on a verify, which measures only a run whose every step that judges passed, and the
// run still ends Failed; a refusal, a hold or a deadline still stops it. On a verify of named steps, the steps asked
// run in phase order, failing fast among themselves, and every other is Skipped, not asked, wherever it falls, since it
// was never asked whatever the steps before it did. A verify a kept verdict answers runs no step.
func (run *commandRun) runSteps(steps []Step) report.Outcome {
	// A measure's steps run alone on the machine's pool, since a number taken beside other work is noise: it waits until
	// it holds every token before its first step, and its deadline counts from then, since waiting is not running. A
	// test of a heavy tier waits for its share the same way, though not alone.
	if run.takesShare() {
		share, outcome := run.takeShare()
		if share == nil {
			return outcome
		}
		defer share.Release()
	}
	commandContext, cancel := run.startDeadline()
	defer cancel()
	run.writeMachine(commandContext)
	// A verify a Local run makes on the checkout is answered by a green verdict of its exact inputs, every step it would
	// run Replayed, and otherwise runs and keeps one once it passes. Its key names the toolchains the Machine read.
	run.lookUpVerdict(commandContext, steps)

	// The change's copied tree is checked once the last step that judges has ended, before any measurement on a verify
	// after it, which judges nothing, so what a later step does to the tree changes no verdict, and before the
	// Integration, which a tree that changed holds back. A command of measurements on a verify alone judges nothing, so
	// it checks nothing.
	lastJudging := -1
	for index, step := range steps {
		if !run.measuresOnVerify(step.Phase) {
			lastJudging = index
		}
	}
	// outcome is the command's, the first a step left other than Passed, and stoppedBy the outcome that stopped the run,
	// Passed while it runs on: the same, but for a failure under --all, which stops nothing.
	outcome, stoppedBy := report.OutcomePassed, report.OutcomePassed
	checked := false
	for index := 0; index < len(steps); {
		// Steps declared alongside each other run at once only while nothing has stopped the run and no verdict answers
		// it, since otherwise every one of them ends as a step run alone would.
		var left report.Outcome
		if group := alongsideGroup(steps, index); len(group) > 1 && stoppedBy == report.OutcomePassed && commandContext.Err() == nil && run.replayedFrom == "" {
			left = run.runAlongside(commandContext, group)
			index += len(group)
		} else {
			left = run.stepOrSkip(commandContext, steps[index], outcome, stoppedBy)
			index++
		}
		outcome, stoppedBy = run.afterStep(outcome, stoppedBy, left)
		if !checked && lastJudging >= 0 && index > lastJudging {
			checked = true
			outcome, stoppedBy = run.afterStep(outcome, stoppedBy, run.checkChangeTree(outcome))
		}
	}
	// Every step has ended, so no Finding or Failure is left to count.
	run.writeLeftOut()

	// A skip judged nothing, so a run whose every step of the project's own was skipped never reads green.
	if outcome == report.OutcomePassed && !run.judged {
		reason := "no step that judges the change passed or replayed, so the run judged nothing"
		if len(run.held.Steps) == 0 {
			reason = "the command holds no step, so the run judged nothing"
		}
		fmt.Fprintf(run.environment.StandardError, "steward %s: refused: %s\n", run.invocation.word, reason)
		run.because(reason)
		outcome = report.OutcomeRefused
	}

	// A step cut off by the deadline may still be running, so what steps hand back is read under the mutex.
	run.mutex.Lock()
	integration := run.integration
	run.mutex.Unlock()
	if integration != nil && outcome == report.OutcomePassed && run.firstSkipped != "" {
		// An integration is printed only once every step that judges the change passed, and the runner would otherwise
		// integrate the change without the tree its project asked for, so the run fails. A measurement that skipped
		// holds nothing back.
		fmt.Fprintf(run.environment.StandardError, "steward %s: a step asked for an integration, and %s was skipped, so nothing can be integrated\n", run.invocation.word, plain(run.firstSkipped))
		return report.OutcomeFailed
	}
	if integration != nil && outcome == report.OutcomePassed {
		// The integration names each measurement that skipped, so a runner sees what it integrates without.
		if len(run.measureSkipped) > 0 {
			integration.MeasureSkipped = run.measureSkipped
		}
		// It is written as the run ends (Run).
		run.integrates = integration
	}
	return outcome
}

// afterStep is the command's outcome and the outcome that stopped the run once a step, or the check of the change's
// tree, left left, given both before it. The first outcome other than Passed is the command's, so a run that failed
// under --all still ends Failed whatever a later step leaves. The run stops at that outcome, or at a later refusal, hold
// or deadline under --all, but never at a failure under --all.
func (run *commandRun) afterStep(outcome report.Outcome, stoppedBy report.Outcome, left report.Outcome) (report.Outcome, report.Outcome) {
	if outcome == report.OutcomePassed {
		outcome = left
	}
	if stoppedBy == report.OutcomePassed && left != report.OutcomePassed && (left != report.OutcomeFailed || !run.invocation.all) {
		stoppedBy = left
	}
	return outcome, stoppedBy
}

// stepOrSkip runs one step, or records it Skipped when the run won't run it, answering what the step leaves the
// command's outcome as, Passed for one skipped, given the command's outcome before it and the outcome that stopped the
// run, Passed while it runs on.
func (run *commandRun) stepOrSkip(commandContext context.Context, step Step, outcome report.Outcome, stoppedBy report.Outcome) report.Outcome {
	switch {
	case run.notAsked(step):
		run.skip(step, notAsked, notAsked)
	case run.runsOnlyWhenNamed(step):
		reason := "runs only when named, as steward test " + step.Tier.Word()
		run.skip(step, reason, reason)
	case stoppedBy != report.OutcomePassed:
		// A step skipped after one that failed says which, so a person sees why it didn't run. After a refusal, a
		// hold, or a deadline that passed between steps, nothing failed, and it says nothing.
		recorded := ""
		if (stoppedBy == report.OutcomeFailed || stoppedBy == report.OutcomeTimedOut) && run.failedAt != "" {
			recorded = "after the run failed at " + run.failedAt
		}
		run.skip(step, "an earlier step ended the run", recorded)
	case outcome == report.OutcomeFailed && run.measuresOnVerify(step.Phase):
		// Under --all the run goes on past a failure, and a measurement still measures only a run whose every step that
		// judges passed. A failure no step holds, the change's tree that changed, names no step to say.
		recorded := ""
		if run.failedAt != "" {
			recorded = "after the run failed at " + run.failedAt
		}
		run.skip(step, "a measurement measures only a run that passed", recorded)
	case run.warmMeasures(step):
		run.skip(step, "a warm run measures nothing", "")
	case run.publishesNothing(step):
		run.skip(step, "a dry run publishes nothing", "")
	case commandContext.Err() != nil:
		fmt.Fprintf(run.environment.StandardError, "steward %s: the deadline of %s passed before %s began\n", run.invocation.word, run.held.Deadline, plain(step.Name))
		run.skip(step, "the deadline passed", "")
		run.because(fmt.Sprintf("the deadline of %s passed before %s began", run.held.Deadline, step.Name))
		return report.OutcomeTimedOut
	case run.replayedFrom != "" && run.measuresOnVerify(step.Phase):
		run.skip(step, replayedMeasuresNothing, replayedMeasuresNothing)
	case run.replayedFrom != "":
		// A replayed step stands alone with 0 seconds, as Report.md's StepEnded holds a Replayed end.
		run.endStep(step, report.StepReplayed, 0, run.replayedFrom)
	default:
		// A step whose kept verdict answers this run replays it, standing alone, rather than running.
		deciding := run.environment.Now()
		verdict := run.stepVerdictOf(commandContext, step)
		if verdict != nil && verdict.found != nil && verdict.replays {
			run.endReplayedStep(step, verdict, run.secondsSince(deciding))
			return report.OutcomePassed
		}
		return run.finishStep(commandContext, run.startStep(commandContext, step, nil, verdict))
	}
	return report.OutcomePassed
}

// notAsked says whether a verify of named steps, or a test of one tier, left step out.
func (run *commandRun) notAsked(step Step) bool {
	return len(run.invocation.steps) > 0 && !slices.Contains(run.invocation.steps, step.Name)
}

// runsOnlyWhenNamed says whether a bare test leaves step out: a step of the WebBrowser or Deployed tier, which runs only
// when its tier is named (libraries/nexus/source/steward/contract/Commands.md, test).
func (run *commandRun) runsOnlyWhenNamed(step Step) bool {
	return run.command == report.CommandTest && run.invocation.tier == "" && step.Tier.runsOnlyWhenNamed()
}

// warmMeasures says whether step is a measurement on a Warm run, which measures nothing.
func (run *commandRun) warmMeasures(step Step) bool {
	return run.inputs.RunReason == report.RunReasonWarm && step.Phase == report.PhaseMeasure
}

// alongsideGroup is the steps from index that run at once: the step there and every step after it of the same phase,
// as long as each says Alongside, or the step there alone when it doesn't.
func alongsideGroup(steps []Step, index int) []Step {
	end := index + 1
	if steps[index].Alongside {
		for end < len(steps) && steps[end].Alongside && steps[end].Phase == steps[index].Phase {
			end++
		}
	}
	return steps[index:end]
}

// runAlongside runs a group of steps declared alongside each other at once, and writes each whole in declared order:
// a step's turn comes once it has ended and every step before it has been written, its objects and what it said held
// until then, so the report reads as if they ran one at a time (libraries/nexus/source/steward/contract/Commands.md,
// Fail fast). A step the run wouldn't run alone, one a verify of named steps or a test of one tier didn't ask, a bare
// test's step of a tier that runs only when named, or a dry run's Publish, isn't started, and is recorded Skipped at its
// turn. When one fails, refuses, is held or times out, the others already running end on their own and keep their
// outcomes, and the group leaves the command the first such outcome in declared order, so every step after the group
// is Skipped, after the run failed at the first step that failed, unless --all runs on past a failure.
func (run *commandRun) runAlongside(commandContext context.Context, group []Step) report.Outcome {
	started := make([]*startedStep, len(group))
	// A step its kept verdict answers isn't started either, and is recorded Replayed at its turn, its seconds what
	// deciding took.
	replayed := make([]*stepVerdictOfRun, len(group))
	replayedSeconds := make([]float64, len(group))
	for index, step := range group {
		if !run.notAsked(step) && !run.runsOnlyWhenNamed(step) && !run.warmMeasures(step) && !run.publishesNothing(step) {
			deciding := run.environment.Now()
			verdict := run.stepVerdictOf(commandContext, step)
			if verdict != nil && verdict.found != nil && verdict.replays {
				replayed[index], replayedSeconds[index] = verdict, run.secondsSince(deciding)
				continue
			}
			started[index] = run.startStep(commandContext, step, &stepLane{}, verdict)
		}
	}
	outcome := report.OutcomePassed
	for index, step := range group {
		ended := report.OutcomePassed
		switch {
		case replayed[index] != nil:
			run.endReplayedStep(step, replayed[index], replayedSeconds[index])
		case started[index] == nil:
			ended = run.stepOrSkip(commandContext, step, report.OutcomePassed, report.OutcomePassed)
		default:
			ended = run.finishStep(commandContext, started[index])
		}
		if outcome == report.OutcomePassed {
			outcome = ended
		}
	}
	return outcome
}

// startDeadline is the context every step runs under: done once the command's deadline passes, its cause then
// context.DeadlineExceeded, through the Environment's Deadline when it hands one and the clock otherwise, and never
// done before the run ends for a command with no deadline.
func (run *commandRun) startDeadline() (context.Context, context.CancelFunc) {
	switch {
	case run.held.Deadline <= 0:
		return context.WithCancel(context.Background())
	case run.environment.Deadline != nil:
		return run.environment.Deadline(context.Background(), run.held.Deadline)
	}
	return context.WithTimeout(context.Background(), run.held.Deadline)
}

// writeMachine waits for the machine read as the run began and writes it, before any step's object. Each read
// is bounded on its own, so the wait is at most the slowest read's bound; a command's deadline that passes first
// ends the wait with no Machine written, and the steps then meet the deadline themselves.
func (run *commandRun) writeMachine(commandContext context.Context) {
	if run.machineRead == nil {
		return
	}
	select {
	case machine := <-run.machineRead:
		if machine != nil {
			run.write(*machine)
			run.machine = machine
		}
	case <-commandContext.Done():
		run.stopMachineRead()
	}
}

func (run *commandRun) isDryRun() bool {
	_, given := run.invocation.flags[flagDryRun]
	return given
}

// startedStep is a step started on its own goroutine, whose return its finish waits for.
type startedStep struct {
	step        Step
	stepContext *Context
	began       time.Time
	returned    chan stepReturn
}

// stepReturn is what a step's Run answered, and, for a step running alongside others, when it did and whether the
// command's deadline had passed by then, since its turn may come later and the deadline pass in between.
type stepReturn struct {
	failure        error
	endedAt        time.Time
	deadlinePassed bool
}

// startStep starts one step on its own goroutine, so a deadline can end the command even when the step doesn't
// listen for it and a panic becomes a Failed step rather than a crash with no End. A step run alone has its
// StepStarted written now and writes straight to the report; one running alongside others, lane not nil, has what it
// writes held in lane until its turn, its StepStarted then too, and is closed to writing as soon as it returns. verdict
// is how the step's verdict is kept on this run, nil for a step that declares nothing.
func (run *commandRun) startStep(commandContext context.Context, step Step, lane *stepLane, verdict *stepVerdictOfRun) *startedStep {
	stepContext := &Context{
		Context:          commandContext,
		inputs:           run.inputs,
		verdict:          verdict,
		WorkingDirectory: run.environment.WorkingDirectory,
		StandardOutput:   run.output,
		StandardError:    run.environment.StandardError,
		step:             step,
		run:              run,
		lane:             lane,
	}
	run.stepsRan = append(run.stepsRan, step)
	if lane == nil {
		run.write(report.StepStarted{Name: step.Name, Phase: step.Phase})
	} else {
		stepContext.StandardOutput, stepContext.StandardError = lane.writer(laneOutput), lane.writer(laneError)
	}
	started := &startedStep{step: step, stepContext: stepContext, began: run.environment.Now(), returned: make(chan stepReturn, 1)}
	stepContext.began = started.began
	// Every generator's key is read here, on the run's own goroutine, which alone reads the policy and the tree's
	// digests, before the step's goroutine starts.
	if step.generators != nil {
		stepContext.generatorVerdicts = run.generatorVerdictsOf(commandContext, step.generators, true)
		if stepContext.generatorVerdicts != nil {
			stepContext.generatorVerdicts.decideAll(commandContext, step.generators)
		}
	}
	answer := func(failure error) stepReturn {
		answered := stepReturn{failure: failure}
		if lane != nil {
			answered.endedAt = run.environment.Now()
			answered.deadlinePassed = errors.Is(context.Cause(commandContext), context.DeadlineExceeded)
			stepContext.end()
			lane.close()
		}
		return answered
	}
	go func() {
		finished := false
		defer func() {
			if finished {
				return
			}
			if value := recover(); value != nil {
				started.returned <- answer(fmt.Errorf("the step panicked: %v", value))
				return
			}
			// Only runtime.Goexit leaves a step without returning or panicking.
			started.returned <- answer(errors.New("the step stopped without returning"))
		}()
		failure := step.Run(stepContext)
		finished = true
		started.returned <- answer(failure)
	}()
	return started
}

// finishStep waits for a started step to return or the command's deadline to pass, writes its end, and answers what
// the step leaves the command's outcome as. A step that ran alongside others is written whole here, its turn: its
// StepStarted, then what it held, then its end.
func (run *commandRun) finishStep(commandContext context.Context, started *startedStep) report.Outcome {
	step, stepContext, began := started.step, started.stepContext, started.began
	lane := stepContext.lane
	var failure error
	var returned *stepReturn
	timedOut := false
	if lane != nil {
		// A step that ended before its turn ended then, whatever the deadline has done since.
		select {
		case answered := <-started.returned:
			returned = &answered
		default:
		}
	}
	if returned == nil {
		select {
		case answered := <-started.returned:
			returned = &answered
		case <-commandContext.Done():
			timedOut = true
		}
	}
	if returned != nil {
		failure = returned.failure
		// A step that gave up because the deadline cancelled its context timed out, whatever it returned. One that ran
		// alongside others is read as it stood when it returned, never at its turn, by which the deadline may have
		// passed while a sibling ran on.
		deadlinePassed := errors.Is(context.Cause(commandContext), context.DeadlineExceeded)
		if lane != nil {
			deadlinePassed = returned.deadlinePassed
		}
		timedOut = failure != nil && deadlinePassed
	}
	// A step cut off by the deadline may still be running; from here it writes nothing more.
	stepReportedFailure, measurementFailure := stepContext.end()
	seconds := run.secondsSince(began)
	if lane != nil {
		lane.close()
		run.write(report.StepStarted{Name: step.Name, Phase: step.Phase})
		lane.replay(run, step)
		if returned != nil {
			seconds = max(0, returned.endedAt.Sub(began).Seconds())
		}
	}
	// What part of the tree the step judged, nil for the whole, is read from what the step read and said, never handed
	// by the step, so every end of a step that judged carries it: one that passed, failed, timed out or replayed.
	scope := stepContext.scope()

	var refused *refusal
	var held *notNow
	var skip *skipped
	// A change's tree that couldn't be copied ends the step as its own refusal or hold would, even when the step
	// went on without returning it, since the tree it would have judged was never copied.
	if heldBack := stepContext.heldBackNow(); heldBack != nil && !errors.As(failure, &refused) && !errors.As(failure, &held) {
		failure = heldBack
	}
	// A run that runs everything compares what replay would have answered: a step that fails fresh where a kept green
	// verdict would have replayed it records a Failure naming its key too small, beside its own, since its key couldn't
	// see what changed.
	failedFresh := stepReportedFailure || (failure != nil && !errors.As(failure, &refused) && !errors.As(failure, &held) &&
		!errors.As(failure, &skip) && !errors.Is(failure, errorReplayed))
	if verdict := stepContext.verdict; !timedOut && failedFresh && verdict != nil && verdict.found != nil && !verdict.replays {
		run.writeFailure(step, keyTooSmall(step, verdict))
	}
	switch {
	case timedOut:
		run.writeFailure(step, fmt.Sprintf("the command's deadline of %s passed while this step ran", run.held.Deadline))
		run.endJudged(step, report.StepFailed, seconds, scope)
		fmt.Fprintf(run.environment.StandardError, "steward %s: the deadline of %s passed during %s\n", run.invocation.word, run.held.Deadline, plain(step.Name))
		run.because(fmt.Sprintf("the deadline of %s passed during %s", run.held.Deadline, step.Name))
		return report.OutcomeTimedOut
	case errors.As(failure, &refused):
		// A refusal judged nothing, so the step is Skipped rather than Failed, and the run is Refused.
		run.endStep(step, report.StepSkipped, seconds, "refused")
		fmt.Fprintf(run.environment.StandardError, "steward %s: refused by %s: %s\n", run.invocation.word, plain(step.Name), run.relative(refused.reason))
		run.because(fmt.Sprintf("refused by %s: %s", step.Name, refused.reason))
		return report.OutcomeRefused
	case errors.As(failure, &held):
		run.endStep(step, report.StepSkipped, seconds, "not now")
		fmt.Fprintf(run.environment.StandardError, "steward %s: not now, said %s: %s\n", run.invocation.word, plain(step.Name), run.relative(held.reason))
		run.because(fmt.Sprintf("not now, said %s: %s", step.Name, held.reason))
		return report.OutcomeNotNow
	case stepReportedFailure && measurementFailure != nil:
		// The step's Failures were written as MeasurementFailed Findings as they came, so its first says why.
		return run.endMeasurementFailed(step, seconds, *measurementFailure)
	case stepReportedFailure:
		run.endJudged(step, report.StepFailed, seconds, scope)
		return report.OutcomeFailed
	case errors.As(failure, &skip):
		// The step said it doesn't belong to this run: it ends Skipped with its reason, as one line, and the command goes
		// on. A recorded Failure is met first, since a step that said why it failed ends Failed whatever it returns.
		reason := report.OneLine(skip.reason)
		if reason == "" {
			reason = "the step skipped itself and gave no reason"
		}
		run.endStepWith(report.StepEnded{Name: step.Name, Phase: step.Phase, Outcome: report.StepSkipped, Seconds: seconds, Reason: &reason}, run.relative(reason))
		return report.OutcomePassed
	case failure == nil:
		run.endJudged(step, report.StepPassed, seconds, scope)
		run.keepStepVerdict(stepContext)
		stepContext.generatorVerdicts.keep(commandContext)
		return report.OutcomePassed
	case errors.Is(failure, errorReplayed) && run.inputs.Replay == ReplayNone:
		// A run that reads nothing kept has no verdict to replay, so a step that says it replayed one judged
		// nothing this run can trust, and fails closed.
		return run.failStep(step, seconds, fmt.Sprintf("the step says its verdict was replayed, and %s is None, so nothing kept may be replayed", VariableReplay), scope)
	case errors.Is(failure, errorReplayed):
		if from := stepContext.generatorVerdicts.replayedFrom(); from != nil {
			run.endStepWith(report.StepEnded{Name: step.Name, Phase: step.Phase, Outcome: report.StepReplayed, Seconds: seconds,
				ReplayedFrom: from.replayedFrom()}, keptRunText(from.Run))
			return report.OutcomePassed
		}
		run.endJudged(step, report.StepReplayed, seconds, scope)
		return report.OutcomePassed
	}
	// The writer takes the project's root out of the message, as it does of every text.
	message := failure.Error()
	if strings.TrimSpace(message) == "" {
		message = "the step failed and gave no reason"
	}
	return run.failStep(step, seconds, message, scope)
}

// failStep ends a step that failed for message, answering what it leaves the command's outcome as, its end carrying
// scope, the part of the tree it judged, nil for the whole. On a verify a measurement that failed is a
// MeasurementFailed Finding and a Skipped step, and fails nothing, since performance is awareness and never a gate;
// any other step's failure is its Failure, and fails the run.
func (run *commandRun) failStep(step Step, seconds float64, message string, scope *string) report.Outcome {
	if run.measuresOnVerify(step.Phase) {
		finding := report.Finding{Step: step.Name, Rule: ruleMeasurementFailed, Message: message}
		run.write(finding)
		run.tellMeasurementFailed(finding)
		return run.endMeasurementFailed(step, seconds, message)
	}
	run.writeFailure(step, message)
	run.endJudged(step, report.StepFailed, seconds, scope)
	return report.OutcomeFailed
}

// endMeasurementFailed ends a measurement on a verify that failed for message Skipped, its reason saying so as one
// line, and lets the run go on.
func (run *commandRun) endMeasurementFailed(step Step, seconds float64, message string) report.Outcome {
	if strings.TrimSpace(message) == "" {
		message = "the step failed and gave no reason"
	}
	reason := report.OneLine("measurement failed: " + message)
	run.endStepWith(report.StepEnded{Name: step.Name, Phase: step.Phase, Outcome: report.StepSkipped, Seconds: seconds, Reason: &reason}, run.relative(reason))
	return report.OutcomePassed
}

// measuresOnVerify says whether a step of phase measures on a verify, where a measurement never holds back the
// verdict or the integration.
func (run *commandRun) measuresOnVerify(phase report.Phase) bool {
	return run.command == report.CommandVerify && phase == report.PhaseMeasure
}

// tellMeasurementFailed says a measurement that failed on standard error, since a person's terminal keeps the
// report back, and says it fails nothing.
func (run *commandRun) tellMeasurementFailed(finding report.Finding) {
	fmt.Fprintf(run.environment.StandardError, "steward %s: the measurement %s failed, which fails nothing: %s\n", run.invocation.word, plain(finding.Step), run.relative(finding.Message))
}

func (run *commandRun) writeFailure(step Step, message string) {
	failure := report.Failure{Step: step.Name, Message: message}
	run.write(failure)
	run.tellFailure(run.environment.StandardError, failure)
}

// tellFailure says a Failure on standard error too, since a person's terminal keeps the report back and
// would otherwise show a failed step with no reason. person is the standard error it is said on: a step's own, which a
// step running alongside others holds for its turn, or the run's.
func (run *commandRun) tellFailure(person io.Writer, failure report.Failure) {
	fmt.Fprintf(person, "steward %s: %s failed: %s\n", run.invocation.word, plain(failure.Step), run.relative(failure.Message))
	// A failed test is said in full, since a test step says nothing of a passing one: where it failed and what the case
	// printed, as its Failure holds them (libraries/nexus/source/steward/contract/Commands.md, Output).
	if failure.Test != nil {
		if failure.File != nil && failure.Line != nil {
			fmt.Fprintf(person, "  at %s:%d\n", run.relative(*failure.File), *failure.Line)
		}
		for _, line := range report.FailureLines(failure.Lines) {
			fmt.Fprintf(person, "    %s\n", run.relative(line))
		}
	}
	if failure.Rerun != nil {
		fmt.Fprintf(person, "  rerun it alone: %s\n", run.relative(*failure.Rerun))
	}
}

// endStep writes a step's end and its line on standard output: name, outcome and seconds, and the reason when
// there is one.
func (run *commandRun) endStep(step Step, outcome report.StepOutcome, seconds float64, reason string) {
	run.endStepWith(report.StepEnded{Name: step.Name, Phase: step.Phase, Outcome: outcome, Seconds: seconds}, reason)
}

// endJudged writes the end of a step that judged, one that passed, failed or replayed, with scope, the part of the tree
// it judged, nil for the whole. It is the one end that carries a scope: a Skipped step judged nothing, and a reader
// refuses a scope there.
func (run *commandRun) endJudged(step Step, outcome report.StepOutcome, seconds float64, scope *string) {
	run.endStepWith(report.StepEnded{Name: step.Name, Phase: step.Phase, Outcome: outcome, Seconds: seconds, Scope: scope}, "")
}

// endStepWith writes a step's end as given and its line on standard output, and keeps what the run's outcome reads
// from it: whether a step of the project's own judged, the first step failed, the first step skipped, and each
// measurement on a verify that skipped. Its line says the step's scope when its end carries one.
func (run *commandRun) endStepWith(ended report.StepEnded, reason string) {
	if ended.Scope != nil && reason == "" {
		reason = "judged " + run.relative(report.OneLine(*ended.Scope))
	}
	run.write(ended)
	measures := run.measuresOnVerify(ended.Phase)
	if ended.Outcome == report.StepFailed && run.failedAt == "" {
		run.failedAt = ended.Name
	}
	switch {
	case ended.Outcome == report.StepSkipped && measures:
		skippedReason := reason
		if ended.Reason != nil {
			skippedReason = *ended.Reason
		}
		run.measureSkipped = append(run.measureSkipped, report.MeasureSkip{Step: ended.Name, Reason: skippedReason})
	case ended.Outcome == report.StepSkipped && run.firstSkipped == "":
		run.firstSkipped = ended.Name
	case (ended.Outcome == report.StepPassed || ended.Outcome == report.StepReplayed) && ended.Name != FirstParentStepName && !measures:
		// The steward's own FirstParent step judges where the change sits, never the project, and on a verify a
		// measurement is awareness and never a gate, so neither counts as judging.
		run.judged = true
	}
	if reason != "" {
		run.say("%s %s %.1fs, %s", plain(ended.Name), ended.Outcome, ended.Seconds, reason)
		return
	}
	run.say("%s %s %.1fs", plain(ended.Name), ended.Outcome, ended.Seconds)
}

// skip records a step that didn't run, standing alone with no StepStarted, so the report shows what
// wasn't judged. reason is said on its line; recorded is the reason the report holds, when the contract names one,
// and empty otherwise.
func (run *commandRun) skip(step Step, reason string, recorded string) {
	if recorded == "" {
		run.endStep(step, report.StepSkipped, 0, reason)
		return
	}
	run.endStepWith(report.StepEnded{Name: step.Name, Phase: step.Phase, Outcome: report.StepSkipped, Reason: &recorded}, reason)
}

// claimArtifactName claims name for an artifact this run keeps, answering false when it was claimed already.
func (run *commandRun) claimArtifactName(name string) bool {
	run.mutex.Lock()
	defer run.mutex.Unlock()
	if run.artifactsKept == nil {
		run.artifactsKept = map[string]bool{}
	}
	if run.artifactsKept[name] {
		return false
	}
	run.artifactsKept[name] = true
	return true
}

// releaseArtifactName gives back a name an artifact that wasn't kept claimed, so it may be kept again.
func (run *commandRun) releaseArtifactName(name string) {
	run.mutex.Lock()
	defer run.mutex.Unlock()
	delete(run.artifactsKept, name)
}

// say prints one line for a person on standard output, starting on a fresh line.
func (run *commandRun) say(format string, arguments ...any) {
	// Generate's run writes no report whose frames a half line could hide, and holds no guard.
	if run.output == nil {
		fmt.Fprintf(run.environment.StandardOutput, format+"\n", arguments...)
		return
	}
	fmt.Fprintf(lineStart{guard: run.output}, format+"\n", arguments...)
}

// write writes an object the skeleton itself builds, keeping the first that fails.
func (run *commandRun) write(object report.Object) {
	if failure := run.writeObject(object); failure != nil {
		run.noteReportFailure(failure)
	}
}

// writeObject writes one object to the report, a step's or the skeleton's. A Finding or a Failure is written while the
// report holds one fewer than its bound on that type, the last place kept for writeLeftOut, and past that it is
// counted by its step and left out, answering nil, so a step that hands more than the bound leaves a report its runner
// still reads (libraries/nexus/source/steward/contract/Report.md, Bounds). A Failure left out still fails its step,
// and its writer still says it on standard error.
func (run *commandRun) writeObject(object report.Object) error {
	var counted *countedObjects
	var step string
	switch written := object.(type) {
	case report.Finding:
		counted, step = &run.findings, written.Step
	case report.Failure:
		counted, step = &run.failures, written.Step
	default:
		return run.writer.Write(object)
	}
	bound, _ := report.ObjectCountBound(object.Type())
	run.countedMutex.Lock()
	defer run.countedMutex.Unlock()
	if counted.written >= bound-1 {
		counted.leaveOut(step)
		return nil
	}
	if failure := run.writer.Write(object); failure != nil {
		return failure
	}
	counted.written++
	return nil
}

// writeLeftOut writes, once every step has ended, one Finding and one Failure more in the place kept for each, naming
// how many of that type were left out past the report's bound and of which steps, under the first step that left one
// out, since the report holds that step already. A type with none left out writes nothing.
func (run *commandRun) writeLeftOut() {
	run.countedMutex.Lock()
	var said []report.Object
	if run.findings.leftOut > 0 {
		bound, _ := report.ObjectCountBound(report.TypeFinding)
		said = append(said, report.Finding{Step: run.findings.leftOutSteps[0], Rule: ruleFindingsLeftOut,
			Message: run.findings.leftOutSaid("finding", "findings", bound)})
	}
	if run.failures.leftOut > 0 {
		bound, _ := report.ObjectCountBound(report.TypeFailure)
		said = append(said, report.Failure{Step: run.failures.leftOutSteps[0],
			Message: run.failures.leftOutSaid("failure", "failures", bound)})
	}
	run.countedMutex.Unlock()
	for _, object := range said {
		// Written past writeObject, which would leave it out too: it takes the place kept for it.
		if failure := run.writer.Write(object); failure != nil {
			run.noteReportFailure(failure)
		}
	}
}

func (run *commandRun) noteReportFailure(failure error) {
	run.mutex.Lock()
	defer run.mutex.Unlock()
	if run.reportFailure == nil {
		run.reportFailure = failure
		fmt.Fprintf(run.environment.StandardError, "steward %s: %s\n", run.invocation.word, reportNotWhole(failure))
	}
}

// reportNotWhole says failure, the first object the report couldn't hold, on standard error and as End's reason.
func reportNotWhole(failure error) string {
	return fmt.Sprintf("the report can't be written whole: %v", failure)
}

// secondsSince is the time since a moment, never below zero, since a report refuses negative seconds and
// a clock can step back.
func (run *commandRun) secondsSince(moment time.Time) float64 {
	return max(0, run.environment.Now().Sub(moment).Seconds())
}
