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

	"github.com/system-inc/steward-go/record"
)

// phaseOrder is the order a command runs its phases in, contract/Verbs.md's Steps and their order.
var phaseOrder = []record.Phase{
	record.PhasePrepare,
	record.PhasePreflight,
	record.PhaseBuild,
	record.PhaseCheck,
	record.PhaseTest,
	record.PhaseMeasure,
	record.PhasePackage,
	record.PhasePublish,
	record.PhaseDeploy,
}

// phaseIndex is a phase's place in phaseOrder, or -1 for a phase outside the contract's set.
func phaseIndex(phase record.Phase) int {
	return slices.Index(phaseOrder, phase)
}

// exitCodes are each outcome's exit code, contract/Verbs.md's Exit codes.
var exitCodes = map[record.Outcome]int{
	record.OutcomePassed:   0,
	record.OutcomeFailed:   1,
	record.OutcomeRefused:  2,
	record.OutcomeNotNow:   75,
	record.OutcomeTimedOut: 124,
}

// ruleMeasurementFailed is the rule of the Finding a measurement that failed on a verify is written as.
const ruleMeasurementFailed = "MeasurementFailed"

// commandRun is one run of one command: what it was asked, where its record goes, and what its steps left for
// after the last of them.
type commandRun struct {
	project     Project
	environment Environment
	output      *lineGuard
	writer      *record.Writer
	invocation  invocation
	command     record.Command
	held        *Command
	inputs      Inputs
	started     time.Time
	// roots are the project's root as the machine spells it, taken out of every text the run writes or says.
	roots []string

	// mutex guards what steps hand back from their own goroutines.
	mutex            sync.Mutex
	landing          *record.Landing
	generatedChanged []string
	// recordFailure is the first object the skeleton couldn't write. A record that doesn't read whole is no
	// record, so a run that would pass doesn't.
	recordFailure error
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
	// measureSkipped are the measurements on a verify that ended Skipped, in the order they ended, each with its
	// reason, for the Landing to name.
	measureSkipped []record.MeasureSkip
	// machineRead delivers the machine read as the run began, nil when nothing was read, and stopMachineRead
	// stops what is still being read. Both are nil for a run that reads no machine.
	machineRead     <-chan *record.Machine
	stopMachineRead context.CancelFunc
}

// because keeps the first reason a run ended without judging, and later ones only on standard error.
func (run *commandRun) because(reason string) {
	if run.endReason == "" {
		run.endReason = reason
	}
}

// Run runs the command its arguments name, writes its record, and answers the exit code: 0 Passed, 1 Failed,
// 2 Refused, 75 NotNow, 124 TimedOut. It reads nothing of the process but what environment holds.
func Run(project Project, arguments []string, environment Environment) int {
	if environment.StandardOutput == nil {
		environment.StandardOutput = io.Discard
	}
	if environment.StandardError == nil {
		environment.StandardError = io.Discard
	}
	output := newLineGuard(environment.StandardOutput)
	parsed := parseArguments(project, arguments)
	refuse := func(problem error) int {
		fmt.Fprintf(environment.StandardError, "steward: refused: %s\n", problem)
		return exitCodes[record.OutcomeRefused]
	}

	// Help beside a command the project doesn't hold, or an argument it doesn't know, isn't help: the run is
	// refused, and where a command is named its record says so below.
	if parsed.help && parsed.commandProblem == nil && parsed.argumentProblem == nil {
		writeHelp(lineStart{guard: output}, project, parsed)
		return exitCodes[record.OutcomePassed]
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
	writer, closeDestination, failure := openRecord(parsed.recordDestination, environment, output)
	if failure != nil {
		return refuse(failure)
	}
	roots := rootsOf(environment.WorkingDirectory)
	// The writer is the one place every text a record holds passes through, whichever code built it, so the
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
	if outcome == record.OutcomePassed && run.recordFailure != nil {
		outcome = record.OutcomeFailed
	}
	run.say("%s %s in %.1fs", parsed.word, outcome, run.secondsSince(run.started))
	end := record.End{Outcome: outcome, Seconds: run.secondsSince(run.started)}
	if outcome == record.OutcomeRefused || outcome == record.OutcomeNotNow || outcome == record.OutcomeTimedOut {
		reason := run.endReason
		if reason == "" {
			// Unreachable while every such outcome sets a reason, and a record still says something if one doesn't.
			reason = "the run ended without judging, and no reason was kept"
		}
		end.Reason = &reason
	}
	run.write(end)
	if closeFailure := writer.Close(); closeFailure != nil {
		run.noteRecordFailure(closeFailure)
	}
	if closeFailure := closeDestination(); closeFailure != nil {
		run.noteRecordFailure(closeFailure)
	}
	if outcome == record.OutcomePassed && run.recordFailure != nil {
		outcome = record.OutcomeFailed
	}
	return exitCodes[outcome]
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
// record's writer takes it out, and every control character shown rather than obeyed.
func (run *commandRun) relative(text string) string {
	return plain(record.RelativeToRoots(text, run.roots...))
}

// openRecord opens the record's destination: framed on standard output for Log, or when none is named and
// standard output isn't a terminal; plain lines in a file for a path; kept back from a person's terminal
// otherwise, through a writer that still holds every object to the contract.
func openRecord(destination *string, environment Environment, output *lineGuard) (*record.Writer, func() error, error) {
	closeNothing := func() error { return nil }
	switch {
	case destination == nil && environment.StandardOutputIsTerminal:
		return record.NewFileWriter(io.Discard), closeNothing, nil
	case destination == nil || *destination == recordToLog:
		return record.NewLogWriter(lineStart{guard: output}), closeNothing, nil
	}
	path := *destination
	if !filepath.IsAbs(path) {
		path = filepath.Join(environment.WorkingDirectory, path)
	}
	file, failure := os.Create(path)
	if failure != nil {
		return nil, nil, fmt.Errorf("the record's file %q can't be written: %v", *destination, unwrapPath(failure))
	}
	return record.NewFileWriter(file), file.Close, nil
}

// execute writes Begin, refuses what can't run, and runs the command, answering its outcome. Run writes End.
func (run *commandRun) execute() record.Outcome {
	// The machine is read as the run begins, beside reading the inputs and the checkout, and waited for just
	// before the first step (runSteps), since the record holds it before any step's object. A run refused
	// before any step stops the reads and writes no Machine, and explain, which runs no step, reads none.
	if run.held != nil && run.command != record.CommandExplain {
		var machineContext context.Context
		machineContext, run.stopMachineRead = context.WithCancel(context.Background())
		defer run.stopMachineRead()
		run.machineRead = startMachineRead(machineContext, run.environment.Machine, run.project)
	}
	inputs, inputProblem := readInputs(run.environment.Variables, run.environment.WorkingDirectory)
	run.inputs = inputs
	// The commit judged is the runner's candidate when it names one, and otherwise the checkout's own HEAD,
	// absent when it can't be read rather than guessed. A candidate set but unreadable is refused below, and
	// the checkout's HEAD was never what the runner asked to judge, so Begin names neither.
	commit := inputs.Candidate
	if _, candidateSet := run.environment.Variables[VariableCandidate]; !candidateSet {
		commit = readHead(run.environment.WorkingDirectory)
	}
	run.write(record.Begin{Command: run.command, Project: run.project.Name, Commit: commit})
	if run.command == record.CommandExplain {
		run.write(declarationOf(run.project))
	}
	for _, problem := range []error{run.invocation.commandProblem, run.invocation.argumentProblem, validateProject(run.project), inputProblem} {
		if problem != nil {
			fmt.Fprintf(run.environment.StandardError, "steward %s: refused: %s\n", run.invocation.word, problem)
			run.because(problem.Error())
			return record.OutcomeRefused
		}
	}
	if run.command == record.CommandExplain {
		return run.explain()
	}
	return run.runSteps()
}

// runSteps runs the command's steps in phase order, failing fast: once a step fails, refuses, is held or
// times out, every later step is recorded Skipped, standing alone.
func (run *commandRun) runSteps() record.Outcome {
	// The FirstParent step exists only on Land with a base: on any other run there is no merge to hold the
	// candidate to.
	steps := orderedSteps(run.held, run.inputs.Event == EventLand && run.inputs.Base != nil)
	commandContext, cancel := run.startDeadline()
	defer cancel()
	run.writeMachine(commandContext)

	outcome := record.OutcomePassed
	for _, step := range steps {
		switch {
		case outcome != record.OutcomePassed:
			run.skip(step, "an earlier step ended the run")
		case run.inputs.Event == EventFill && step.Phase == record.PhaseMeasure:
			run.skip(step, "a fill measures nothing")
		case run.command == record.CommandRelease && step.Phase == record.PhasePublish && run.isDryRun():
			run.skip(step, "a dry run publishes nothing")
		case commandContext.Err() != nil:
			fmt.Fprintf(run.environment.StandardError, "steward %s: the deadline of %s passed before %s began\n", run.invocation.word, run.held.Deadline, plain(step.Name))
			run.skip(step, "the deadline passed")
			run.because(fmt.Sprintf("the deadline of %s passed before %s began", run.held.Deadline, step.Name))
			outcome = record.OutcomeTimedOut
		default:
			outcome = run.runStep(commandContext, step)
		}
	}

	// A skip judged nothing, so a run whose every step of the project's own was skipped never reads green.
	if outcome == record.OutcomePassed && !run.judged {
		reason := "no step that judges the change passed or replayed, so the run judged nothing"
		if len(run.held.Steps) == 0 {
			reason = "the command holds no step, so the run judged nothing"
		}
		fmt.Fprintf(run.environment.StandardError, "steward %s: refused: %s\n", run.invocation.word, reason)
		run.because(reason)
		outcome = record.OutcomeRefused
	}

	// A step cut off by the deadline may still be running, so what steps hand back is read under the mutex.
	run.mutex.Lock()
	changed, landing := len(run.generatedChanged), run.landing
	run.mutex.Unlock()
	if outcome == record.OutcomePassed && changed > 0 {
		// Every step did its job, so each passed; the tree they found was not the one they left, and that is
		// the command's failure, said file by file in the Findings.
		run.say("%d generated files changed, and the record's Generated findings name each; commit them", changed)
		outcome = record.OutcomeFailed
	}
	if landing != nil && outcome == record.OutcomePassed && run.firstSkipped != "" {
		// A landing is printed only once every step that judges the change passed, and the runner would otherwise land
		// the candidate without the tree its project asked for, so the run fails. A measurement that skipped holds
		// nothing back.
		fmt.Fprintf(run.environment.StandardError, "steward %s: a step asked for a landing, and %s was skipped, so nothing can land\n", run.invocation.word, plain(run.firstSkipped))
		return record.OutcomeFailed
	}
	if landing != nil && outcome == record.OutcomePassed {
		// The landing names each measurement that skipped, so a runner sees what it lands without.
		if len(run.measureSkipped) > 0 {
			landing.MeasureSkipped = run.measureSkipped
		}
		if failure := run.writer.Write(*landing); failure != nil {
			fmt.Fprintf(run.environment.StandardError, "steward %s: the landing can't be recorded: %v\n", run.invocation.word, failure)
			outcome = record.OutcomeFailed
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
		}
	case <-commandContext.Done():
		run.stopMachineRead()
	}
}

func (run *commandRun) isDryRun() bool {
	_, given := run.invocation.flags[flagDryRun]
	return given
}

// runStep runs one step on its own goroutine, so a deadline can end the command even when the step doesn't
// listen for it and a panic becomes a Failed step rather than a crash with no End. It answers what the
// step leaves the command's outcome as.
func (run *commandRun) runStep(commandContext context.Context, step Step) record.Outcome {
	run.write(record.StepStarted{Name: step.Name, Phase: step.Phase})
	began := run.environment.Now()
	stepContext := &Context{
		Context:          commandContext,
		Inputs:           run.inputs,
		WorkingDirectory: run.environment.WorkingDirectory,
		StandardOutput:   run.output,
		StandardError:    run.environment.StandardError,
		step:             step,
		run:              run,
	}
	returned := make(chan error, 1)
	go func() {
		finished := false
		defer func() {
			if finished {
				return
			}
			if value := recover(); value != nil {
				returned <- fmt.Errorf("the step panicked: %v", value)
				return
			}
			// Only runtime.Goexit leaves a step without returning or panicking.
			returned <- errors.New("the step stopped without returning")
		}()
		failure := step.Run(stepContext)
		finished = true
		returned <- failure
	}()

	var failure error
	timedOut := false
	select {
	case failure = <-returned:
		// A step that gave up because the deadline cancelled its context timed out, whatever it returned.
		timedOut = failure != nil && errors.Is(context.Cause(commandContext), context.DeadlineExceeded)
	case <-commandContext.Done():
		timedOut = true
	}
	// A step cut off by the deadline may still be running; from here it writes nothing more.
	stepRecordedFailure, measurementFailure := stepContext.end()
	seconds := run.secondsSince(began)

	var refused *refusal
	var held *notNow
	var skip *skipped
	switch {
	case timedOut:
		run.writeFailure(step, fmt.Sprintf("the command's deadline of %s passed while this step ran", run.held.Deadline))
		run.endStep(step, record.StepFailed, seconds, "")
		fmt.Fprintf(run.environment.StandardError, "steward %s: the deadline of %s passed during %s\n", run.invocation.word, run.held.Deadline, plain(step.Name))
		run.because(fmt.Sprintf("the deadline of %s passed during %s", run.held.Deadline, step.Name))
		return record.OutcomeTimedOut
	case errors.As(failure, &refused):
		// A refusal judged nothing, so the step is Skipped rather than Failed, and the run is Refused.
		run.endStep(step, record.StepSkipped, seconds, "refused")
		fmt.Fprintf(run.environment.StandardError, "steward %s: refused by %s: %s\n", run.invocation.word, plain(step.Name), run.relative(refused.reason))
		run.because(fmt.Sprintf("refused by %s: %s", step.Name, refused.reason))
		return record.OutcomeRefused
	case errors.As(failure, &held):
		run.endStep(step, record.StepSkipped, seconds, "not now")
		fmt.Fprintf(run.environment.StandardError, "steward %s: not now, said %s: %s\n", run.invocation.word, plain(step.Name), run.relative(held.reason))
		run.because(fmt.Sprintf("not now, said %s: %s", step.Name, held.reason))
		return record.OutcomeNotNow
	case stepRecordedFailure && measurementFailure != nil:
		// The step's Failures were written as MeasurementFailed Findings as they came, so its first says why.
		return run.endMeasurementFailed(step, seconds, *measurementFailure)
	case stepRecordedFailure:
		run.endStep(step, record.StepFailed, seconds, "")
		return record.OutcomeFailed
	case errors.As(failure, &skip):
		// The step said it doesn't belong to this run: it ends Skipped with its reason, as one line, and the command goes
		// on. A recorded Failure is met first, since a step that said why it failed ends Failed whatever it returns.
		reason := record.OneLine(skip.reason)
		if reason == "" {
			reason = "the step skipped itself and gave no reason"
		}
		run.endStepWith(record.StepEnded{Name: step.Name, Phase: step.Phase, Outcome: record.StepSkipped, Seconds: seconds, Reason: &reason}, run.relative(reason))
		return record.OutcomePassed
	case failure == nil:
		run.endStep(step, record.StepPassed, seconds, "")
		return record.OutcomePassed
	case errors.Is(failure, errorReplayed) && run.inputs.Replay == ReplayNone:
		// A run that reads nothing kept has no verdict to replay, so a step that says it replayed one judged
		// nothing this run can trust, and fails closed.
		return run.failStep(step, seconds, fmt.Sprintf("the step says its verdict was replayed, and %s is None, so nothing kept may be replayed", VariableReplay))
	case errors.Is(failure, errorReplayed):
		run.endStep(step, record.StepReplayed, seconds, "")
		return record.OutcomePassed
	}
	// The writer takes the project's root out of the message, as it does of every text.
	message := failure.Error()
	if strings.TrimSpace(message) == "" {
		message = "the step failed and gave no reason"
	}
	return run.failStep(step, seconds, message)
}

// failStep ends a step that failed for message, answering what it leaves the command's outcome as. On a verify a
// measurement that failed is a MeasurementFailed Finding and a Skipped step, and fails nothing, since performance
// is awareness and never a gate; any other step's failure is its Failure, and fails the run.
func (run *commandRun) failStep(step Step, seconds float64, message string) record.Outcome {
	if run.measuresOnVerify(step.Phase) {
		finding := record.Finding{Step: step.Name, Rule: ruleMeasurementFailed, Message: message}
		run.write(finding)
		run.tellMeasurementFailed(finding)
		return run.endMeasurementFailed(step, seconds, message)
	}
	run.writeFailure(step, message)
	run.endStep(step, record.StepFailed, seconds, "")
	return record.OutcomeFailed
}

// endMeasurementFailed ends a measurement on a verify that failed for message Skipped, its reason saying so as one
// line, and lets the run go on.
func (run *commandRun) endMeasurementFailed(step Step, seconds float64, message string) record.Outcome {
	if strings.TrimSpace(message) == "" {
		message = "the step failed and gave no reason"
	}
	reason := record.OneLine("measurement failed: " + message)
	run.endStepWith(record.StepEnded{Name: step.Name, Phase: step.Phase, Outcome: record.StepSkipped, Seconds: seconds, Reason: &reason}, run.relative(reason))
	return record.OutcomePassed
}

// measuresOnVerify says whether a step of phase measures on a verify, where a measurement never holds back the
// verdict or the landing.
func (run *commandRun) measuresOnVerify(phase record.Phase) bool {
	return run.command == record.CommandVerify && phase == record.PhaseMeasure
}

// tellMeasurementFailed says a measurement that failed on standard error, since a person's terminal keeps the
// record back, and says it fails nothing.
func (run *commandRun) tellMeasurementFailed(finding record.Finding) {
	fmt.Fprintf(run.environment.StandardError, "steward %s: the measurement %s failed, which fails nothing: %s\n", run.invocation.word, plain(finding.Step), run.relative(finding.Message))
}

func (run *commandRun) writeFailure(step Step, message string) {
	failure := record.Failure{Step: step.Name, Message: message}
	run.write(failure)
	run.tellFailure(failure)
}

// tellFailure says a Failure on standard error too, since a person's terminal keeps the record back and
// would otherwise show a failed step with no reason.
func (run *commandRun) tellFailure(failure record.Failure) {
	fmt.Fprintf(run.environment.StandardError, "steward %s: %s failed: %s\n", run.invocation.word, plain(failure.Step), run.relative(failure.Message))
	if failure.Rerun != nil {
		fmt.Fprintf(run.environment.StandardError, "  rerun it alone: %s\n", run.relative(*failure.Rerun))
	}
}

// endStep writes a step's end and its line on standard output: name, outcome and seconds, and the reason when
// there is one.
func (run *commandRun) endStep(step Step, outcome record.StepOutcome, seconds float64, reason string) {
	run.endStepWith(record.StepEnded{Name: step.Name, Phase: step.Phase, Outcome: outcome, Seconds: seconds}, reason)
}

// endStepWith writes a step's end as given and its line on standard output, and keeps what the run's outcome reads
// from it: whether a step of the project's own judged, the first step skipped, and each measurement on a verify that
// skipped.
func (run *commandRun) endStepWith(ended record.StepEnded, reason string) {
	run.write(ended)
	measures := run.measuresOnVerify(ended.Phase)
	switch {
	case ended.Outcome == record.StepSkipped && measures:
		skippedReason := reason
		if ended.Reason != nil {
			skippedReason = *ended.Reason
		}
		run.measureSkipped = append(run.measureSkipped, record.MeasureSkip{Step: ended.Name, Reason: skippedReason})
	case ended.Outcome == record.StepSkipped && run.firstSkipped == "":
		run.firstSkipped = ended.Name
	case (ended.Outcome == record.StepPassed || ended.Outcome == record.StepReplayed) && ended.Name != FirstParentStepName && !measures:
		// The steward's own FirstParent step judges where the candidate sits, never the project, and on a verify a
		// measurement is awareness and never a gate, so neither counts as judging.
		run.judged = true
	}
	if reason != "" {
		run.say("%s %s %.1fs, %s", plain(ended.Name), ended.Outcome, ended.Seconds, reason)
		return
	}
	run.say("%s %s %.1fs", plain(ended.Name), ended.Outcome, ended.Seconds)
}

// skip records a step that didn't run, standing alone with no StepStarted, so the record shows what
// wasn't judged.
func (run *commandRun) skip(step Step, reason string) {
	run.endStep(step, record.StepSkipped, 0, reason)
}

// say prints one line for a person on standard output, starting on a fresh line.
func (run *commandRun) say(format string, arguments ...any) {
	fmt.Fprintf(lineStart{guard: run.output}, format+"\n", arguments...)
}

// write writes an object the skeleton itself builds, keeping the first that fails.
func (run *commandRun) write(object record.Object) {
	if failure := run.writer.Write(object); failure != nil {
		run.noteRecordFailure(failure)
	}
}

func (run *commandRun) noteRecordFailure(failure error) {
	run.mutex.Lock()
	defer run.mutex.Unlock()
	if run.recordFailure == nil {
		run.recordFailure = failure
		fmt.Fprintf(run.environment.StandardError, "steward %s: the record can't be written whole: %v\n", run.invocation.word, failure)
	}
}

// secondsSince is the time since a moment, never below zero, since a record refuses negative seconds and
// a clock can step back.
func (run *commandRun) secondsSince(moment time.Time) float64 {
	return max(0, run.environment.Now().Sub(moment).Seconds())
}
