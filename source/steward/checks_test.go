package steward_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// check is a scripted check: it notes that it ran, then does what it's given.
func check(kept *journal, name string, run func(*steward.Context) error) steward.Check {
	return steward.Check{Name: name, Run: func(stepContext *steward.Context) error {
		kept.add(name)
		if run == nil {
			return nil
		}
		return run(stepContext)
	}}
}

// checksStep is a step named Checks, of phase, that runs checks through RunChecks.
func checksStep(phase report.Phase, checks ...steward.Check) steward.Step {
	return steward.Step{Name: "Checks", Phase: phase, Run: func(stepContext *steward.Context) error {
		return steward.RunChecks(stepContext, checks)
	}}
}

// failuresOf are a report's Failures, each as its Where, empty for none, then its message.
func failuresOf(result report.Result) []string {
	failures := []string{}
	for _, read := range result.Objects {
		if failure, isFailure := read.Object.(report.Failure); isFailure {
			where := ""
			if failure.Where != nil {
				where = *failure.Where
			}
			failures = append(failures, where+": "+failure.Message)
		}
	}
	return failures
}

func expectFailures(t *testing.T, result report.Result, want ...string) {
	t.Helper()
	if got := failuresOf(result); !slices.Equal(got, want) {
		t.Errorf("the report's Failures are\n  %q\nwant\n  %q", got, want)
	}
}

func expectRan(t *testing.T, kept *journal, want ...string) {
	t.Helper()
	if got := kept.list(); !slices.Equal(got, want) {
		t.Errorf("ran %v, want %v", got, want)
	}
}

// TestRunChecksSaysEveryFailure runs every check of a step though each fails, through Fail, through a Failure and nil,
// and through Fail again, and passing ones beside them, and ends the step Failed with all three Failures in order, each
// with its check's name as its Where, then fails fast to the next step.
func TestRunChecksSaysEveryFailure(t *testing.T) {
	t.Parallel()
	kept := &journal{}
	project := verifyProject(
		checksStep(report.PhaseCheck,
			check(kept, "Format", func(stepContext *steward.Context) error {
				return stepContext.Fail(report.Failure{Message: "source/main.go isn't formatted"})
			}),
			check(kept, "Vet", nil),
			check(kept, "Names", func(stepContext *steward.Context) error {
				return stepContext.Failure(report.Failure{Message: "a name is spelled short"})
			}),
			check(kept, "Dashes", func(stepContext *steward.Context) error {
				return stepContext.Fail(report.Failure{Message: "README.md holds a dash"})
			}),
			check(kept, "Licenses", nil),
		),
		step(kept, "Tests", report.PhaseTest, nil),
	)
	result := runCommand(t, project, setup{arguments: []string{"verify"}})
	expectExit(t, result, 1)
	read := readLog(t, result)
	expectReport(t, read,
		"Begin Verify",
		"Started Checks",
		"Failure Checks: source/main.go isn't formatted",
		"Failure Checks: a name is spelled short",
		"Failure Checks: README.md holds a dash",
		"Ended Checks Failed",
		"Ended Tests Skipped",
		"End Failed",
	)
	expectFailures(t, read, "Format: source/main.go isn't formatted", "Names: a name is spelled short", "Dashes: README.md holds a dash")
	expectRan(t, kept, "Format", "Vet", "Names", "Dashes", "Licenses")
}

// TestRunChecksPassesWhenEveryCheckPasses answers nil when no check failed, and the step passes.
func TestRunChecksPassesWhenEveryCheckPasses(t *testing.T) {
	t.Parallel()
	kept := &journal{}
	project := verifyProject(checksStep(report.PhaseCheck, check(kept, "Format", nil), check(kept, "Vet", nil)))
	result := runCommand(t, project, setup{arguments: []string{"verify"}})
	expectExit(t, result, 0)
	expectReport(t, readLog(t, result), "Begin Verify", "Started Checks", "Ended Checks Passed", "End Passed")
	expectRan(t, kept, "Format", "Vet")
}

// TestRunChecksRecordsAnErrorAsTheChecksFailure records a check's error, an empty one, and a Replayed answer each as
// that check's Failure and goes on, since a step returning any of them fails on it.
func TestRunChecksRecordsAnErrorAsTheChecksFailure(t *testing.T) {
	t.Parallel()
	kept := &journal{}
	project := verifyProject(checksStep(report.PhaseCheck,
		check(kept, "Compile", func(*steward.Context) error { return errors.New("source/main.go:3: undefined: reader") }),
		check(kept, "Quiet", func(*steward.Context) error { return errors.New(" ") }),
		check(kept, "Kept", func(*steward.Context) error { return steward.Replayed() }),
		check(kept, "Vet", nil),
	))
	result := runCommand(t, project, setup{arguments: []string{"verify"}})
	expectExit(t, result, 1)
	read := readLog(t, result)
	expectFailures(t, read,
		"Compile: source/main.go:3: undefined: reader",
		"Quiet: the check Quiet failed and gave no reason",
		"Kept: the check Kept says its verdict was replayed, and only a whole step's verdict is kept, so the check judged nothing",
	)
	expectRan(t, kept, "Compile", "Quiet", "Kept", "Vet")
}

// TestRunChecksStopsAtARefusal stops at a check that refuses, after one that failed: the run is Refused, the step
// Skipped, the earlier check's Failure stays in the report, and no check after the refusal runs.
func TestRunChecksStopsAtARefusal(t *testing.T) {
	t.Parallel()
	for _, given := range []struct {
		name    string
		answer  error
		exit    int
		ending  string
		outcome string
	}{
		{name: "Refused", answer: steward.Refuse("the toolchain isn't there"), exit: 2, ending: "Ended Checks Skipped", outcome: "End Refused"},
		{name: "NotNow", answer: steward.NotNow("the machine is busy"), exit: 75, ending: "Ended Checks Skipped", outcome: "End NotNow"},
		// A recorded Failure is met before a skip, so the step that failed and then skipped ends Failed.
		{name: "Skipped", answer: steward.Skip("this check belongs to the build machine"), exit: 1, ending: "Ended Checks Failed", outcome: "End Failed"},
	} {
		t.Run(given.name, func(t *testing.T) {
			t.Parallel()
			kept := &journal{}
			project := verifyProject(checksStep(report.PhaseCheck,
				check(kept, "Format", func(stepContext *steward.Context) error {
					return stepContext.Fail(report.Failure{Message: "source/main.go isn't formatted"})
				}),
				check(kept, "Toolchain", func(*steward.Context) error { return given.answer }),
				check(kept, "Vet", nil),
			))
			result := runCommand(t, project, setup{arguments: []string{"verify"}})
			expectExit(t, result, given.exit)
			read := readLog(t, result)
			expectReport(t, read, "Begin Verify", "Started Checks", "Failure Checks: source/main.go isn't formatted", given.ending, given.outcome)
			expectFailures(t, read, "Format: source/main.go isn't formatted")
			expectRan(t, kept, "Format", "Toolchain")
		})
	}
}

// TestRunChecksStopsAtAPanic ends the step Failed at a check that panics, as a step that panics ends, with the panic
// recorded beside the earlier check's Failure, and runs no check after it.
func TestRunChecksStopsAtAPanic(t *testing.T) {
	t.Parallel()
	kept := &journal{}
	project := verifyProject(checksStep(report.PhaseCheck,
		check(kept, "Format", func(stepContext *steward.Context) error {
			return stepContext.Fail(report.Failure{Message: "source/main.go isn't formatted"})
		}),
		check(kept, "Vet", func(*steward.Context) error { panic("an index out of range") }),
		check(kept, "Names", nil),
	))
	result := runCommand(t, project, setup{arguments: []string{"verify"}})
	expectExit(t, result, 1)
	read := readLog(t, result)
	expectFailures(t, read, "Format: source/main.go isn't formatted", "Vet: the check Vet panicked: an index out of range")
	expectRan(t, kept, "Format", "Vet")
}

// TestRunChecksInAMeasurementFailsNothing runs every check of a Measure step on a verify, writes each failure as a
// MeasurementFailed Finding, and ends the step Skipped on the first one's words, so the run still passes.
func TestRunChecksInAMeasurementFailsNothing(t *testing.T) {
	t.Parallel()
	kept := &journal{}
	project := verifyProject(
		step(kept, "Tests", report.PhaseTest, nil),
		checksStep(report.PhaseMeasure,
			check(kept, "Startup", func(stepContext *steward.Context) error {
				return stepContext.Fail(report.Failure{Message: "the startup harness exited 2"})
			}),
			check(kept, "Memory", func(*steward.Context) error { return errors.New("the memory harness exited 2") }),
			check(kept, "Size", nil),
		),
	)
	result := runCommand(t, project, setup{arguments: []string{"verify"}})
	expectExit(t, result, 0)
	read := readLog(t, result)
	expectReport(t, read,
		"Begin Verify",
		"Started Tests", "Ended Tests Passed",
		"Started Checks", "Finding Checks MeasurementFailed", "Finding Checks MeasurementFailed", "Ended Checks Skipped",
		"End Passed",
	)
	if got := reasonOf(read, "Checks"); got != "measurement failed: the startup harness exited 2" {
		t.Errorf("the step's reason is %q", got)
	}
	expectRan(t, kept, "Tests", "Startup", "Memory", "Size")
}
