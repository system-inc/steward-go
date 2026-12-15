package steward_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// alongsideWait bounds how long a step of a group waits on a sibling, so a run that ran them one at a time fails the
// test, saying so, rather than hanging it.
const alongsideWait = 30 * time.Second

// waitFor waits for done, failing the step when it never comes: the steps ran one at a time.
func waitFor(done <-chan struct{}, what string) error {
	select {
	case <-done:
		return nil
	case <-time.After(alongsideWait):
		return fmt.Errorf("waited %s for %s, so the steps ran one at a time", alongsideWait, what)
	}
}

// alongside marks each of steps as running alongside the others.
func alongside(steps ...steward.Step) []steward.Step {
	for index := range steps {
		steps[index].Alongside = true
	}
	return steps
}

// TestStepsAlongsideRunAtOnce starts the steps of a group together, each waiting on the ones declared after it, which
// would never end one at a time, and still writes the report and both streams in declared order, each step whole.
func TestStepsAlongsideRunAtOnce(t *testing.T) {
	t.Parallel()
	kept := &journal{}
	lintStarted, docsStarted := make(chan struct{}), make(chan struct{})
	project := verifyProject(append(alongside(
		step(kept, "Vet", report.PhaseCheck, func(stepContext *steward.Context) error {
			if failure := waitFor(lintStarted, "Lint to start"); failure != nil {
				return failure
			}
			if failure := waitFor(docsStarted, "Docs to start"); failure != nil {
				return failure
			}
			fmt.Fprintln(stepContext.StandardError, "vet says")
			return stepContext.Finding(report.Finding{File: new("source/vet.go"), Rule: "Shadow", Message: "a name is shadowed"})
		}),
		step(kept, "Lint", report.PhaseCheck, func(stepContext *steward.Context) error {
			close(lintStarted)
			fmt.Fprintln(stepContext.StandardError, "lint says")
			return stepContext.Count("files", 2)
		}),
		step(kept, "Docs", report.PhaseCheck, func(stepContext *steward.Context) error {
			close(docsStarted)
			fmt.Fprintln(stepContext.StandardError, "docs says")
			return nil
		}),
	), step(kept, "Tests", report.PhaseTest, nil))...)
	result := runCommand(t, project, setup{arguments: []string{"verify"}})
	expectExit(t, result, 0)
	expectReport(t, readLog(t, result),
		"Begin Verify",
		"Started Vet", "Finding Vet source/vet.go Shadow", "Ended Vet Passed",
		"Started Lint", "Count files 2", "Ended Lint Passed",
		"Started Docs", "Ended Docs Passed",
		"Started Tests", "Ended Tests Passed",
		"End Passed",
	)
	if said := saidInOrder(result.stderr, "vet says", "lint says", "docs says"); said != "" {
		t.Errorf("standard error %s:\n%s", said, result.stderr)
	}
	if said := saidInOrder(result.stdout, "Vet Passed", "Lint Passed", "Docs Passed", "Tests Passed"); said != "" {
		t.Errorf("standard output %s:\n%s", said, result.stdout)
	}
}

// saidInOrder answers why text doesn't hold each of lines in order, or empty when it does.
func saidInOrder(text string, lines ...string) string {
	from := 0
	for _, line := range lines {
		at := strings.Index(text[from:], line)
		if at < 0 {
			return fmt.Sprintf("lacks %q in its place", line)
		}
		from += at + len(line)
	}
	return ""
}

// groupProject is a verify with a Build step, a Check group of Vet, Lint and Docs, and a Tests step, the group
// alongside or one at a time. Lint fails when asked to, and says what it found on standard error and in the report;
// alongside, Vet waits until Lint has said all of it, so what the run holds for each step is written in declared
// order whatever order it was said in.
func groupProject(together bool, lintFails bool) steward.Project {
	kept := &journal{}
	linted := make(chan struct{})
	group := []steward.Step{
		step(kept, "Vet", report.PhaseCheck, func(stepContext *steward.Context) error {
			if together {
				if failure := waitFor(linted, "Lint to end"); failure != nil {
					return failure
				}
			}
			fmt.Fprintln(stepContext.StandardError, "vet: two packages read")
			if failure := stepContext.Unit(report.UnitEnded{Name: "reader", Outcome: report.StepPassed, Seconds: 1}); failure != nil {
				return failure
			}
			return stepContext.Finding(report.Finding{File: new("source/reader.go"), Rule: "Shadow", Message: "a name is shadowed"})
		}),
		step(kept, "Docs", report.PhaseCheck, func(stepContext *steward.Context) error {
			fmt.Fprintln(stepContext.StandardOutput, "docs: every package has its comment")
			return stepContext.Count("documented", 2)
		}),
		step(kept, "Lint", report.PhaseCheck, func(stepContext *steward.Context) error {
			defer close(linted)
			fmt.Fprintln(stepContext.StandardError, "lint: one file read")
			if !lintFails {
				return nil
			}
			return stepContext.Fail(report.Failure{Message: "source/reader.go:3: a line is too long"})
		}),
	}
	if together {
		group = alongside(group...)
	}
	steps := append([]steward.Step{step(kept, "Build", report.PhaseBuild, nil)}, group...)
	return verifyProject(append(steps, step(kept, "Tests", report.PhaseTest, nil))...)
}

// secondsWritten is a number of seconds as the report and standard output write them.
var secondsWritten = regexp.MustCompile(`("[Ss]econds":)[0-9.e+-]+|[0-9]+\.[0-9]s\b`)

// readAsOneAtATime is a run's report, each object's JSON text a line, and both streams with the report's frames taken
// out, each with every number of seconds made the same, so two runs whose steps took different times compare equal.
func readAsOneAtATime(t *testing.T, result ran) string {
	t.Helper()
	lines := []string{}
	for _, read := range readLog(t, result).Objects {
		text, failure := json.Marshal(read.Object)
		if failure != nil {
			t.Fatalf("an object read back doesn't encode: %v", failure)
		}
		lines = append(lines, string(text))
	}
	lines = append(lines, "standard output:")
	for line := range strings.Lines(result.stdout) {
		if !strings.HasPrefix(line, "steward-report") {
			lines = append(lines, strings.TrimSuffix(line, "\n"))
		}
	}
	lines = append(lines, "standard error:", result.stderr)
	return secondsWritten.ReplaceAllString(strings.Join(lines, "\n"), "${1}0")
}

// TestAGroupReadsAsTheSameStepsOneAtATime runs the same group alongside and one at a time, green and with its last
// step red, and finds the reports and both streams the same but for seconds, though alongside each step said what it
// said in another order than the one declared.
func TestAGroupReadsAsTheSameStepsOneAtATime(t *testing.T) {
	t.Parallel()
	for _, lintFails := range []bool{false, true} {
		t.Run(fmt.Sprintf("LintFails=%t", lintFails), func(t *testing.T) {
			t.Parallel()
			exit := 0
			if lintFails {
				exit = 1
			}
			oneAtATime := runCommand(t, groupProject(false, lintFails), setup{arguments: []string{"verify"}})
			expectExit(t, oneAtATime, exit)
			together := runCommand(t, groupProject(true, lintFails), setup{arguments: []string{"verify"}})
			expectExit(t, together, exit)
			if want, got := readAsOneAtATime(t, oneAtATime), readAsOneAtATime(t, together); got != want {
				t.Errorf("alongside, the run reads differently from one at a time\n got:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}

// TestTheFirstFailureNamedIsTheFirstDeclared fails a later step of a group first in time and an earlier one after it:
// both run to their end and say why they failed, and every step after the group is Skipped after the run failed at
// the earlier one, the first failure in declared order.
func TestTheFirstFailureNamedIsTheFirstDeclared(t *testing.T) {
	t.Parallel()
	kept := &journal{}
	lintFailed := make(chan struct{})
	project := verifyProject(append(alongside(
		step(kept, "Vet", report.PhaseCheck, func(stepContext *steward.Context) error {
			if failure := waitFor(lintFailed, "Lint to fail"); failure != nil {
				return failure
			}
			return stepContext.Fail(report.Failure{Message: "vet found a shadowed name"})
		}),
		step(kept, "Lint", report.PhaseCheck, func(stepContext *steward.Context) error {
			defer close(lintFailed)
			return stepContext.Fail(report.Failure{Message: "lint found a long line"})
		}),
	), step(kept, "Tests", report.PhaseTest, nil))...)
	result := runCommand(t, project, setup{arguments: []string{"verify"}})
	expectExit(t, result, 1)
	read := readLog(t, result)
	expectReport(t, read,
		"Begin Verify",
		"Started Vet", "Failure Vet: vet found a shadowed name", "Ended Vet Failed",
		"Started Lint", "Failure Lint: lint found a long line", "Ended Lint Failed",
		"Ended Tests Skipped",
		"End Failed",
	)
	for _, object := range read.Objects {
		if ended, isEnd := object.Object.(report.StepEnded); isEnd && ended.Name == "Tests" {
			if ended.Reason == nil || *ended.Reason != "after the run failed at Vet" {
				t.Errorf("Tests was skipped for %v, want after the run failed at Vet", ended.Reason)
			}
		}
	}
	if got := kept.list(); slices.Contains(got, "Tests") {
		t.Errorf("ran %v; nothing after a failed group may run", got)
	}
}

// TestAGroupMeetsTheDeadlineTogether times out every step of a group still running when the command's deadline
// passes, each Failed with the deadline's Failure, and the run TimedOut.
func TestAGroupMeetsTheDeadlineTogether(t *testing.T) {
	t.Parallel()
	kept := &journal{}
	deadline := &testDeadline{}
	vetStarted, lintStarted := make(chan struct{}), make(chan struct{})
	waitOut := func(started chan struct{}) func(*steward.Context) error {
		return func(stepContext *steward.Context) error {
			close(started)
			<-stepContext.Done()
			return stepContext.Err()
		}
	}
	project := steward.Project{Name: "example", Verify: &steward.Command{Deadline: time.Hour, Steps: alongside(
		step(kept, "Vet", report.PhaseCheck, waitOut(vetStarted)),
		step(kept, "Lint", report.PhaseCheck, waitOut(lintStarted)),
	)}}
	go func() {
		if waitFor(vetStarted, "Vet") == nil && waitFor(lintStarted, "Lint") == nil {
			deadline.pass()
		}
	}()
	result := runCommand(t, project, setup{arguments: []string{"verify"}, deadline: deadline})
	expectExit(t, result, 124)
	expectReport(t, readLog(t, result),
		"Begin Verify",
		"Started Vet", "Failure Vet: the command's deadline of 1h0m0s passed while this step ran", "Ended Vet Failed",
		"Started Lint", "Failure Lint: the command's deadline of 1h0m0s passed while this step ran", "Ended Lint Failed",
		"End TimedOut",
	)
}

// TestAlongsideIsRefusedWhereAStepMustRunAlone refuses, before any step runs, a Measure step alongside others, whose
// numbers would be noise, a generate step alongside others, which writes the project's tree, and WritesOnlyItsScratch on
// a step that runs alone, where it says nothing.
func TestAlongsideIsRefusedWhereAStepMustRunAlone(t *testing.T) {
	t.Parallel()
	kept := &journal{}
	scratchAlone := step(kept, "Vet", report.PhaseCheck, nil)
	scratchAlone.WritesOnlyItsScratch = true
	cases := []struct {
		name      string
		project   steward.Project
		arguments []string
		says      string
	}{
		{name: "Measure", project: verifyProject(alongside(step(kept, "Speed", report.PhaseMeasure, nil), step(kept, "Size", report.PhaseMeasure, nil))...),
			arguments: []string{"verify"}, says: "a number taken while other steps share the cores is noise"},
		{name: "Generate", project: steward.Project{Name: "example", Generate: &steward.Command{Steps: alongside(step(kept, "Schema", report.PhaseBuild, nil), step(kept, "Notices", report.PhaseBuild, nil))}},
			arguments: []string{"generate"}, says: "a step that writes the project's tree runs alone"},
		{name: "WritesOnlyItsScratchAlone", project: verifyProject(scratchAlone),
			arguments: []string{"verify"}, says: "says something only of a step that runs alongside others"},
	}
	for _, refused := range cases {
		t.Run(refused.name, func(t *testing.T) {
			t.Parallel()
			result := runCommand(t, refused.project, setup{arguments: refused.arguments})
			expectExit(t, result, 2)
			if !strings.Contains(result.stderr, refused.says) {
				t.Errorf("standard error doesn't say %q:\n%s", refused.says, result.stderr)
			}
		})
	}
	if len(kept.list()) > 0 {
		t.Errorf("ran %v", kept.list())
	}
}

// TestAStepAlongsideRunsNoToolInTheSharedWorkTree refuses a step running alongside others that runs a tool under test in
// the run's work tree, which its siblings share, before the tree is made, unless it says its tools write only its own
// scratch.
func TestAStepAlongsideRunsNoToolInTheSharedWorkTree(t *testing.T) {
	t.Parallel()
	const refusal = "runs alongside other steps, which share the run's work tree"
	for _, scratchOnly := range []bool{false, true} {
		t.Run(fmt.Sprintf("WritesOnlyItsScratch=%t", scratchOnly), func(t *testing.T) {
			t.Parallel()
			kept := &journal{}
			builds := step(kept, "Build", report.PhaseCheck, func(stepContext *steward.Context) error {
				_, failure := stepContext.RunTool(steward.Tool{Name: "go", UnderTest: true, Arguments: []string{"build", "./..."}})
				return failure
			})
			builds.WritesOnlyItsScratch = scratchOnly
			tools := &fakeTools{does: func(context.Context, steward.ToolCommand) (steward.ToolExit, error) {
				return steward.ToolExit{}, nil
			}}
			project := verifyProject(alongside(builds, step(kept, "Lint", report.PhaseCheck, nil))...)
			project.BuiltFromBase = true
			result := runCommand(t, project, setup{arguments: []string{"verify"}, tools: tools.runner(), variables: map[string]string{
				"STEWARD_BUILT_FROM": "Base", "STEWARD_BASE_COMMIT": exampleBase, "STEWARD_CHANGE_COMMIT": exampleCommit,
			}})
			// Either way the run is refused: with the field said, the work tree is made next, from a checkout with no
			// history to copy the change from.
			expectExit(t, result, 2)
			if says := strings.Contains(result.stderr, refusal); says == scratchOnly {
				t.Errorf("standard error says %q is %t, want %t:\n%s", refusal, says, !scratchOnly, result.stderr)
			}
			if ran := tools.commands(); len(ran) != 0 {
				t.Errorf("ran %d tools, want none", len(ran))
			}
		})
	}
}

// TestAStepAlongsideIsToldAtOnceOfAnObjectsShape answers a step running alongside others the report's refusal of an
// object whose own shape is wrong as it writes it, as a step running alone is told, though its objects wait for its
// turn.
func TestAStepAlongsideIsToldAtOnceOfAnObjectsShape(t *testing.T) {
	t.Parallel()
	kept := &journal{}
	told := make(chan error, 1)
	project := verifyProject(alongside(
		step(kept, "Vet", report.PhaseCheck, func(stepContext *steward.Context) error {
			told <- stepContext.Finding(report.Finding{File: new("../outside.go"), Rule: "Shadow", Message: "a name is shadowed"})
			return nil
		}),
		step(kept, "Lint", report.PhaseCheck, nil),
	)...)
	result := runCommand(t, project, setup{arguments: []string{"verify"}})
	expectExit(t, result, 0)
	if failure := answered(t, told, result); failure == nil {
		t.Errorf("a Finding naming a file outside the project was taken, want the report's refusal")
	}
}

// TestAGroupNeverSpansTwoPhases runs steps that say Alongside in two phases one phase after the other: Vet watches for
// a while for Tests, of the next phase, to begin, which it never does while Vet runs.
func TestAGroupNeverSpansTwoPhases(t *testing.T) {
	t.Parallel()
	kept := &journal{}
	testsBegan := make(chan struct{})
	project := verifyProject(alongside(
		step(kept, "Vet", report.PhaseCheck, func(*steward.Context) error {
			select {
			case <-testsBegan:
				return errors.New("Tests, of the next phase, began while Vet ran")
			case <-time.After(200 * time.Millisecond):
				return nil
			}
		}),
		step(kept, "Lint", report.PhaseCheck, nil),
		step(kept, "Tests", report.PhaseTest, func(*steward.Context) error {
			close(testsBegan)
			return nil
		}),
		step(kept, "Race", report.PhaseTest, nil),
	)...)
	result := runCommand(t, project, setup{arguments: []string{"verify"}})
	expectExit(t, result, 0)
}

// TestAStepThatEndedBeforeTheDeadlineKeepsItsOwnEnd ends Fast, which fails, and Skips, which skips itself, while the
// command's deadline still holds, and passes the deadline while Slow, declared before them, runs on: at their turns,
// after it, each keeps the end it returned, with no Failure for a deadline that passed after it ended, and the run is
// Slow's, TimedOut.
func TestAStepThatEndedBeforeTheDeadlineKeepsItsOwnEnd(t *testing.T) {
	t.Parallel()
	kept := &journal{}
	deadline := &testDeadline{}
	fastEnded, skipsEnded := make(chan struct{}), make(chan struct{})
	project := steward.Project{Name: "example", Verify: &steward.Command{Deadline: time.Hour, Steps: alongside(
		step(kept, "Slow", report.PhaseCheck, func(stepContext *steward.Context) error {
			if waitFor(fastEnded, "Fast to end") != nil || waitFor(skipsEnded, "Skips to end") != nil {
				return nil
			}
			// Fast and Skips have returned; the moment each answered is recorded as it returns, a step away.
			time.Sleep(200 * time.Millisecond)
			deadline.pass()
			<-stepContext.Done()
			return stepContext.Err()
		}),
		step(kept, "Fast", report.PhaseCheck, func(stepContext *steward.Context) error {
			defer close(fastEnded)
			return stepContext.Fail(report.Failure{Message: "fast found a long line"})
		}),
		step(kept, "Skips", report.PhaseCheck, func(*steward.Context) error {
			defer close(skipsEnded)
			return steward.Skip("nothing it judges changed")
		}),
	)}}
	result := runCommand(t, project, setup{arguments: []string{"verify"}, deadline: deadline})
	expectExit(t, result, 124)
	expectReport(t, readLog(t, result),
		"Begin Verify",
		"Started Slow", "Failure Slow: the command's deadline of 1h0m0s passed while this step ran", "Ended Slow Failed",
		"Started Fast", "Failure Fast: fast found a long line", "Ended Fast Failed",
		"Started Skips", "Ended Skips Skipped",
		"End TimedOut",
	)
}

// TestAnArtifactRefusedAtItsTurnTakesItsFileBack keeps an artifact in a step running alongside one declared before it
// that fills the report past its bound, so the Artifact is refused at its turn though its file was kept: the file goes
// with it, and `STEWARD_ARTIFACTS_DIRECTORY` holds no file without its Artifact.
func TestAnArtifactRefusedAtItsTurnTakesItsFileBack(t *testing.T) {
	t.Parallel()
	kept := &journal{}
	artifacts := t.TempDir()
	filled := make(chan struct{})
	project := steward.Project{Name: "example", Release: &steward.Command{Steps: alongside(
		step(kept, "Notes", report.PhasePackage, func(stepContext *steward.Context) error {
			defer close(filled)
			// Findings at their message's bound, as many as a report holds, take more than its 4 MiB of frames.
			for index := range 999 {
				// Ignored: past the report's bound a held Finding is refused at its turn, which is the point.
				_ = stepContext.Finding(report.Finding{Rule: "Note", Message: fmt.Sprintf("%03d %s", index, strings.Repeat("n", 3990))})
			}
			return nil
		}),
		step(kept, "Archive", report.PhasePackage, func(stepContext *steward.Context) error {
			if failure := waitFor(filled, "Notes to fill the report"); failure != nil {
				return failure
			}
			return stepContext.KeepArtifactBytes("archive.tar", []byte("archive"), 0o644)
		}),
	)}}
	result := runCommand(t, project, setup{arguments: releaseArguments, variables: map[string]string{steward.VariableArtifactsDirectory: artifacts}})
	expectExit(t, result, 1)
	if files := filesKept(t, artifacts); len(files) != 0 {
		t.Errorf("STEWARD_ARTIFACTS_DIRECTORY holds %+v, whose Artifact the report refused", files)
	}
	if rows := artifactsOf(t, result); len(rows) != 0 {
		t.Errorf("the report holds the Artifacts %+v, refused at their turn", rows)
	}
}
