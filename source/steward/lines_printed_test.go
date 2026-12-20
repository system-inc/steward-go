package steward_test

import (
	"fmt"
	"io"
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

// TestARunCountsTheLinesItPrinted writes LinesPrinted, with no step, just before End, on a run whose Begin names Local
// or no run reason, among them one whose run reason couldn't be read and a describe, counting every line it printed for
// a person on both streams and none of its frames: the line a step left unfinished once the run ends it, the line the
// run ends with, and everything said after the count was taken. A run naming any other run reason writes none, and
// neither does an Environment that doesn't ask.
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
		{name: "Integrate", arguments: []string{"verify"}, runReason: "Integrate", countLines: true},
		{name: "Warm", arguments: []string{"verify"}, runReason: "Warm", countLines: true},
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

// TestAVerifyPastItsLinesMostFails ends a verify that would pass having printed more lines than its project's
// LinesMost, the line it ends with counted, Failed through End alone: every step Passed, no Failure, End's reason naming
// the count and the budget on a run naming Local or no run reason, held back on any other while every reader doesn't
// read it, and standard error saying it on every run. A verify at exactly its budget passes, and neither measure nor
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
	for _, row := range []struct {
		runReason string
		reason    bool
	}{
		{reason: true},
		{runReason: "Local", reason: true},
		{runReason: "Integrate"},
		{runReason: "Warm"},
	} {
		t.Run("RunReason"+row.runReason, func(t *testing.T) {
			t.Parallel()
			variables := map[string]string{}
			if row.runReason != "" {
				variables["STEWARD_RUN_REASON"] = row.runReason
			}
			result := runCommand(t, past, setup{arguments: []string{"verify", "--report", "Log"}, variables: variables})
			expectExit(t, result, 1)
			read := readLog(t, result)
			expectReport(t, read, "Begin Verify", "Started Tests", "Ended Tests Passed", "End Failed")
			end := read.Objects[len(read.Objects)-1].Object.(report.End)
			switch {
			case row.reason && (end.Reason == nil || !strings.HasPrefix(*end.Reason, says)):
				t.Errorf("End's reason is %v, want one starting %q", end.Reason, says)
			case !row.reason && end.Reason != nil:
				t.Errorf("End's reason is %q on a run naming %s, which writes none until every reader reads it", *end.Reason, row.runReason)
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
