package steward_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// Holds a run's printed lines to libraries/nexus/source/steward/contract/Commands.md's Output: a run counts the lines it
// printed for a person on its two streams, its report's frames left out, and writes them as LinesPrinted with no step
// as it ends on a Local run or one naming no run reason; and a verify that would pass having printed more than its
// project's LinesMost ends Failed through End alone, with no Failure, keeping no verdict of its whole.

// printingProject is a project whose verify's one step prints three lines for a person, two on standard output and one
// on standard error, and leaves a fourth unfinished on standard output, which the next line the run says ends.
func printingProject() steward.Project {
	return verifyProject(step(&journal{}, "Tests", report.PhaseTest, func(stepContext *steward.Context) error {
		_, _ = io.WriteString(stepContext.StandardOutput, "one\ntwo\n")
		_, _ = io.WriteString(stepContext.StandardError, "three\n")
		_, _ = io.WriteString(stepContext.StandardOutput, "four")
		return nil
	}))
}

// linesPrintedOf is the value of the LinesPrinted count a run's report holds, and whether it holds one, failing the
// test when the count names a step or isn't the report's last object before End.
func linesPrintedOf(t *testing.T, read report.Result) (uint64, bool) {
	t.Helper()
	for index, object := range read.Objects {
		count, isCount := object.Object.(report.Count)
		if !isCount || count.Name != "LinesPrinted" {
			continue
		}
		if count.Step != nil {
			t.Errorf("LinesPrinted names the step %s, and is the run's own", *count.Step)
		}
		if index != len(read.Objects)-2 {
			t.Errorf("LinesPrinted is object %d of %d, and is written as the run ends, just before End", index+1, len(read.Objects))
		}
		return count.Value, true
	}
	return 0, false
}

// linesForAPerson are the lines a run printed for a person: every line of standard output but a frame, and every line
// of standard error.
func linesForAPerson(result ran) uint64 {
	lines := uint64(strings.Count(result.stderr, "\n"))
	for line := range strings.SplitAfterSeq(result.stdout, "\n") {
		if strings.HasSuffix(line, "\n") && !strings.HasPrefix(line, "steward-report") {
			lines++
		}
	}
	return lines
}

// TestARunCountsTheLinesItPrinted writes LinesPrinted, with no step, just before End, on every run, among them one whose
// run reason couldn't be read and a describe, counting every line it printed for
// a person on both streams and none of its frames: the line a step left unfinished once the run ends it, the line the
// run ends with, and everything said after the count was taken. An Environment that doesn't ask has none written.
func TestARunCountsTheLinesItPrinted(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		arguments  []string
		runReason  string
		countLines bool
		counts     bool
	}{
		{name: "NoRunReason", arguments: []string{"verify"}, countLines: true, counts: true},
		{name: "Local", arguments: []string{"verify"}, runReason: "Local", countLines: true, counts: true},
		{name: "ARunReasonOutsideItsSet", arguments: []string{"verify"}, runReason: "Nightly", countLines: true, counts: true},
		{name: "Describe", arguments: []string{"describe"}, countLines: true, counts: true},
		{name: "Integrate", arguments: []string{"verify"}, runReason: "Integrate", countLines: true, counts: true},
		{name: "Warm", arguments: []string{"verify"}, runReason: "Warm", countLines: true, counts: true},
		{name: "AnEnvironmentThatDoesntAsk", arguments: []string{"verify"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			variables := map[string]string{}
			if row.runReason != "" {
				variables["STEWARD_RUN_REASON"] = row.runReason
			}
			result := runCommand(t, printingProject(), setup{arguments: append(row.arguments, "--report", "Log"),
				variables: variables, countLines: row.countLines})
			printed, counted := linesPrintedOf(t, readLog(t, result))
			if counted != row.counts {
				t.Fatalf("the report holds LinesPrinted %t, want %t\n%s", counted, row.counts, result.stdout)
			}
			if counted && printed != linesForAPerson(result) {
				t.Errorf("LinesPrinted is %d, and the run printed %d lines for a person\nstdout:\n%s\nstderr:\n%s", printed, linesForAPerson(result), result.stdout, result.stderr)
			}
		})
	}
}

// integratingProject is printingProject whose step asks for an integration.
func integratingProject() steward.Project {
	project := printingProject()
	printing := project.Verify.Steps[0].Run
	project.Verify.Steps[0].Run = func(stepContext *steward.Context) error {
		if failure := stepContext.Integration(strings.Repeat("ab", 20), "Stamp the version"); failure != nil {
			return failure
		}
		return printing(stepContext)
	}
	return project
}

// TestAnIntegrationIsWrittenAfterTheLineCount runs an Integrate verify that integrates and counts its lines, as every
// real one does, since steward.FromProcess asks for the count: the report holds the count, then the Integration, which
// only End may follow, and the run passes. One that printed past its budget fails, so it integrates nothing.
func TestAnIntegrationIsWrittenAfterTheLineCount(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		linesMost uint64
		exit      int
		ends      []report.ObjectType
		says      string
	}{
		{name: "Integrates", ends: []report.ObjectType{report.TypeCount, report.TypeIntegration, report.TypeEnd}},
		{name: "PastItsBudget", linesMost: 1, exit: 1,
			ends: []report.ObjectType{report.TypeStepEnded, report.TypeCount, report.TypeEnd}, says: "past the 1 the project allows"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			project := integratingProject()
			project.LinesMost = row.linesMost
			result := runCommand(t, project, setup{arguments: []string{"verify", "--report", "Log"},
				variables: map[string]string{"STEWARD_RUN_REASON": "Integrate"}, countLines: true})
			expectExit(t, result, row.exit)
			objects := readLog(t, result).Objects
			ends := []report.ObjectType{}
			for _, object := range objects[max(0, len(objects)-len(row.ends)):] {
				ends = append(ends, object.Object.Type())
			}
			if !slices.Equal(ends, row.ends) {
				t.Errorf("the report ends with %v, want %v\n%s", ends, row.ends, result.stderr)
			}
			if !strings.Contains(result.stderr, row.says) || strings.Contains(result.stderr, "can't be written whole") {
				t.Errorf("standard error should say %q and no fault in the report:\n%s", row.says, result.stderr)
			}
			for _, object := range objects {
				if count, isCount := object.Object.(report.Count); isCount && count.Value != linesForAPerson(result) {
					t.Errorf("LinesPrinted is %d, and the run printed %d lines for a person", count.Value, linesForAPerson(result))
				}
			}
		})
	}
}

// reportRoom is how many bytes of frames a report on a log takes before its writer refuses every object but End: the
// 4,194,304 a reader takes, less the 32,168 of the largest End and the 92 of the longest end line, which it keeps back.
const reportRoom = 4194304 - 32168 - 92

// frameCounter counts the bytes of the frame lines written through it, each written whole.
type frameCounter struct {
	bytes.Buffer
	framed int
}

func (counter *frameCounter) Write(text []byte) (int, error) {
	for line := range bytes.Lines(text) {
		if bytes.HasPrefix(line, []byte("steward-report: ")) {
			counter.framed += len(line)
		}
	}
	return counter.Buffer.Write(text)
}

// fillReportTo writes Findings until left bytes of the report's room are left, or a few more, where fillReport leaves none.
func fillReportTo(stepContext *steward.Context, counter *frameCounter, left int) error {
	const emptyFinding = `{"type":"Finding","step":"Tests","rule":"Fills","message":""}`
	for number := 3; ; number++ {
		room := reportRoom - counter.framed - left
		header := len(fmt.Sprintf("steward-report: %d 1/1 \n", number))
		// Whole messages while there is room for two, then shorter ones, so the last is never asked for less than nothing.
		// base64 writes four characters for each three bytes, or fewer, of the object's text.
		length := (room-header)/4*3 - len(emptyFinding)
		last := room <= 5000
		switch {
		case room > 12000:
			length = 4000
		case !last:
			length = 2000
		}
		if failure := stepContext.Finding(report.Finding{Rule: "Fills", Message: strings.Repeat("a", length)}); failure != nil {
			return failure
		}
		if last {
			return nil
		}
	}
}

// TestARunWithNoRoomForItsLastObjectsEndsFailed runs a verify that integrates and counts its lines, whose step leaves the
// report room for neither the count nor the Integration, or for the count alone: the exit is 1 and End says Failed, as
// the exit does, and why, since every step passed and no Failure says it, with no Integration in the report. With room for
// both it passes, and End gives no reason.
func TestARunWithNoRoomForItsLastObjectsEndsFailed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// left is the room the step leaves, of which its own end takes some 140 bytes, the count 90 and the Integration 170.
		left int
		exit int
		ends []report.ObjectType
	}{
		{name: "Neither", left: 200, exit: 1, ends: []report.ObjectType{report.TypeStepEnded, report.TypeEnd}},
		{name: "TheCountAlone", left: 300, exit: 1, ends: []report.ObjectType{report.TypeStepEnded, report.TypeCount, report.TypeEnd}},
		{name: "Both", left: 500, ends: []report.ObjectType{report.TypeStepEnded, report.TypeCount, report.TypeIntegration, report.TypeEnd}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			counter := &frameCounter{}
			project := verifyProject(step(&journal{}, "Tests", report.PhaseTest, func(stepContext *steward.Context) error {
				if failure := stepContext.Integration(strings.Repeat("ab", 20), "Stamp the version"); failure != nil {
					return failure
				}
				return fillReportTo(stepContext, counter, row.left)
			}))
			var standardError bytes.Buffer
			exit := steward.Run(project, []string{"verify", "--report", "Log"}, steward.Environment{
				StandardOutput: counter, StandardError: &standardError, WorkingDirectory: t.TempDir(),
				Variables: map[string]string{"STEWARD_RUN_REASON": "Integrate"}, Now: fakeClock(), CountLines: true,
			})
			result := ran{exit: exit, stdout: counter.String(), stderr: standardError.String()}
			if exit != row.exit {
				t.Errorf("exited %d, want %d\n%s", exit, row.exit, result.stderr)
			}
			objects := readLog(t, result).Objects
			ends := []report.ObjectType{}
			for _, object := range objects[max(0, len(objects)-len(row.ends)):] {
				ends = append(ends, object.Object.Type())
			}
			if !slices.Equal(ends, row.ends) {
				t.Errorf("the report ends with %v, want %v\n%s", ends, row.ends, result.stderr)
			}
			outcome := map[int]report.Outcome{0: report.OutcomePassed, 1: report.OutcomeFailed}[row.exit]
			end, isEnd := objects[len(objects)-1].Object.(report.End)
			if !isEnd || end.Outcome != outcome {
				t.Fatalf("the report ends %+v, want %s, as exit %d says", objects[len(objects)-1].Object, outcome, row.exit)
			}
			expectNotWholeReason(t, end, result, row.exit != 0, "report refused: ReportTooLarge at object ")
		})
	}
}

// expectNotWholeReason holds that End says the report can't be written whole for failure, in the words standard error says
// it in, or, where says is false, that it gives no reason.
func expectNotWholeReason(t *testing.T, end report.End, result ran, says bool, failure string) {
	t.Helper()
	switch {
	case !says && end.Reason != nil:
		t.Errorf("End gives the reason %q, want none", *end.Reason)
	case says && end.Reason == nil:
		t.Errorf("End gives no reason, want one naming %q\n%s", failure, result.stderr)
	case says && !strings.HasPrefix(*end.Reason, "the report can't be written whole: "+failure):
		t.Errorf("End's reason is %q, want one naming %q", *end.Reason, failure)
	case says && !strings.Contains(result.stderr, "steward verify: "+*end.Reason+"\n"):
		t.Errorf("standard error doesn't say %q:\n%s", *end.Reason, result.stderr)
	}
}

// TestAnObjectRefusedAtItsTurnIsEndsReason has a step running alongside another write a second Baseline, which the
// report refuses only at the step's turn, when the step can't be told. Where every step passed, the run fails with no
// Failure, and End says why. Where the other step failed, its Failure says why the run did, and End gives no reason.
func TestAnObjectRefusedAtItsTurnIsEndsReason(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		fails  error
		report []string
	}{
		{name: "EveryStepPassed", report: []string{"Begin Verify", "Started Vet", "Baseline 1", "Ended Vet Passed",
			"Started Lint", "Ended Lint Passed", "End Failed"}},
		{name: "AStepFailed", fails: errors.New("a name is shadowed"), report: []string{"Begin Verify", "Started Vet", "Baseline 1", "Ended Vet Passed",
			"Started Lint", "Failure Lint: a name is shadowed", "Ended Lint Failed", "End Failed"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			project := verifyProject(alongside(
				step(&journal{}, "Vet", report.PhaseCheck, func(stepContext *steward.Context) error {
					return errors.Join(stepContext.Baseline(1), stepContext.Baseline(2))
				}),
				step(&journal{}, "Lint", report.PhaseCheck, func(*steward.Context) error { return row.fails }),
			)...)
			result := runCommand(t, project, setup{arguments: []string{"verify", "--report", "Log"}})
			expectExit(t, result, 1)
			read := readLog(t, result)
			expectReport(t, read, row.report...)
			end := read.Objects[len(read.Objects)-1].Object.(report.End)
			expectNotWholeReason(t, end, result, row.fails == nil, "Vet's Baseline, held for its turn, was refused there: report refused: ObjectMisplaced")
			if !strings.Contains(result.stderr, "the report can't be written whole: Vet's Baseline") {
				t.Errorf("standard error doesn't say the Baseline was refused:\n%s", result.stderr)
			}
		})
	}
}

// TestAVerifyPastItsLinesMostFails ends a verify that would pass having printed more lines than its project's
// LinesMost, the line it ends with counted, Failed through End alone: every step Passed, no Failure, End's reason naming
// the count and the budget, and standard error saying it, on every run. A verify at exactly its budget passes, and neither measure nor
// test is held to it.
func TestAVerifyPastItsLinesMostFails(t *testing.T) {
	t.Parallel()
	measured := runCommand(t, printingProject(), setup{arguments: []string{"verify", "--report", "Log"}, countLines: true})
	expectExit(t, measured, 0)
	budget, counted := linesPrintedOf(t, readLog(t, measured))
	if !counted {
		t.Fatalf("the run counted no lines:\n%s", measured.stdout)
	}

	atBudget := printingProject()
	atBudget.LinesMost = budget
	within := runCommand(t, atBudget, setup{arguments: []string{"verify", "--report", "Log"}})
	expectExit(t, within, 0)
	if end := readLog(t, within).Objects; end[len(end)-1].Object.(report.End).Reason != nil {
		t.Errorf("a verify at its budget ends with a reason:\n%s", within.stderr)
	}

	past := printingProject()
	past.LinesMost = budget - 1
	says := fmt.Sprintf("the run printed %d lines, past the %d the project allows (LinesMost)", budget, budget-1)
	for _, runReason := range []string{"", "Local", "Integrate", "Warm"} {
		t.Run("RunReason"+runReason, func(t *testing.T) {
			t.Parallel()
			variables := map[string]string{}
			if runReason != "" {
				variables["STEWARD_RUN_REASON"] = runReason
			}
			result := runCommand(t, past, setup{arguments: []string{"verify", "--report", "Log"}, variables: variables})
			expectExit(t, result, 1)
			read := readLog(t, result)
			expectReport(t, read, "Begin Verify", "Started Tests", "Ended Tests Passed", "End Failed")
			end := read.Objects[len(read.Objects)-1].Object.(report.End)
			if end.Reason == nil || !strings.HasPrefix(*end.Reason, says) {
				t.Errorf("End's reason is %v, want one starting %q", end.Reason, says)
			}
			if !strings.Contains(result.stderr, "steward verify: "+says) {
				t.Errorf("standard error doesn't say %q:\n%s", says, result.stderr)
			}
		})
	}

	for _, word := range []string{"measure", "test"} {
		t.Run(word, func(t *testing.T) {
			t.Parallel()
			project := printingProject()
			project.LinesMost = 1
			printing := project.Verify.Steps[0]
			printing.Phase = report.PhaseMeasure
			project.Measure = &steward.Command{Steps: []steward.Step{printing}}
			project.Verify.Steps[0].Tier = steward.TierUnit
			expectExit(t, runCommand(t, project, setup{arguments: []string{word}}), 0)
		})
	}
}

// TestAVerifyPastItsLinesMostKeepsNoVerdict keeps no green verdict of a verify that printed past its budget, so the next
// verify of the same inputs runs every step; the same verify with no budget keeps one.
func TestAVerifyPastItsLinesMostKeepsNoVerdict(t *testing.T) {
	checkout := newVerdictCheckout(t, "/.cache/\n")
	project := verdictProject(&journal{}, false)
	project.LinesMost = 1
	expectExit(t, checkout.verify(project, nil, time.Time{}), 1)
	if verdicts := checkout.kept(); verdicts != nil {
		t.Errorf("a verify past its budget kept %v", verdicts)
	}
	project.LinesMost = 0
	expectExit(t, checkout.verify(project, nil, time.Time{}), 0)
	if verdicts := checkout.kept(); len(verdicts) != 1 {
		t.Errorf("a verify with no budget kept %d verdicts, want 1", len(verdicts))
	}
}
