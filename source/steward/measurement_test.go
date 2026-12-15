package steward_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// The rule these tests hold (nexus's Commands.md, verify, A measurement never holds back a verify): on a verify, a
// step of the Measure phase never holds back the verdict or the Integration, while the measure command is unchanged.

const measureTree = "89abcdef0123456789abcdef0123456789abcdef"

// integrateRun runs verify on an Integrate run.
func integrateRun(t *testing.T, project steward.Project) ran {
	t.Helper()
	return runCommand(t, project, setup{arguments: []string{"verify"}, variables: map[string]string{steward.VariableRunReason: "Integrate"}})
}

// stampStep asks for an integration and passes.
func stampStep() steward.Step {
	return steward.Step{Name: "Stamp", Phase: report.PhaseBuild, Run: func(stepContext *steward.Context) error {
		return stepContext.Integration(measureTree, "Stamp the version")
	}}
}

// integrationOf is the report's Integration, failing when it holds none.
func integrationOf(t *testing.T, read report.Result) report.Integration {
	t.Helper()
	for _, object := range read.Objects {
		if integration, isIntegration := object.Object.(report.Integration); isIntegration {
			return integration
		}
	}
	t.Fatalf("the report holds no Integration: %v", describe(read))
	return report.Integration{}
}

// reasonOf is the reason the report's StepEnded for name holds, empty when it holds none.
func reasonOf(read report.Result, name string) string {
	for _, object := range read.Objects {
		if ended, isEnded := object.Object.(report.StepEnded); isEnded && ended.Name == name && ended.Reason != nil {
			return *ended.Reason
		}
	}
	return ""
}

// TestAMeasureSkipIsIntegratedOnVerify holds that a Measure step that skips doesn't hold the Integration or the
// verdict: once every judging step passed, the run passes and integrates, the Integration naming the skip with its
// reason, and the Baseline the step wrote stays the report's one.
func TestAMeasureSkipIsIntegratedOnVerify(t *testing.T) {
	t.Parallel()
	project := verifyProject(
		stampStep(),
		step(&journal{}, "Tests", report.PhaseTest, nil),
		step(&journal{}, "Speed", report.PhaseMeasure, func(stepContext *steward.Context) error {
			if failure := stepContext.Baseline(map[string]float64{"build": 41.2}); failure != nil {
				return failure
			}
			return steward.Skip("the box is busy")
		}),
	)
	result := integrateRun(t, project)
	expectExit(t, result, 0)
	read := readLog(t, result)
	expectReport(t, read,
		"Begin Verify", "Started Stamp", "Ended Stamp Passed", "Started Tests", "Ended Tests Passed",
		"Started Speed", `Baseline {"build":41.2}`, "Ended Speed Skipped", "Integration "+measureTree, "End Passed",
	)
	want := []report.MeasureSkip{{Step: "Speed", Reason: "the box is busy"}}
	if got := integrationOf(t, read).MeasureSkipped; !reflect.DeepEqual(got, want) {
		t.Errorf("the Integration names %v, want %v", got, want)
	}
}

// TestAJudgingSkipStillHoldsTheIntegration holds that a skip in a judging phase holds the Integration whatever the
// Measure steps did: the run fails, saying which step skipped, and prints no Integration.
func TestAJudgingSkipStillHoldsTheIntegration(t *testing.T) {
	t.Parallel()
	project := verifyProject(
		stampStep(),
		step(&journal{}, "Tests", report.PhaseTest, func(*steward.Context) error { return steward.Skip("this machine has no display") }),
		step(&journal{}, "Speed", report.PhaseMeasure, func(*steward.Context) error { return steward.Skip("the box is busy") }),
	)
	result := integrateRun(t, project)
	expectExit(t, result, 1)
	expectReport(t, readLog(t, result),
		"Begin Verify", "Started Stamp", "Ended Stamp Passed", "Started Tests", "Ended Tests Skipped",
		"Started Speed", "Ended Speed Skipped", "End Failed",
	)
	if !strings.Contains(result.stderr, "Tests was skipped, so nothing can be integrated") {
		t.Errorf("standard error doesn't say the Test skip held the integration:\n%s", result.stderr)
	}
}

// TestAMeasurementNeverJudges holds that on a verify a Measure step never counts as judging: a run whose judging
// steps all skipped is Refused, even with a Measure step that passed.
func TestAMeasurementNeverJudges(t *testing.T) {
	t.Parallel()
	skipping := func(*steward.Context) error { return steward.Skip("this run's stage is build") }
	project := verifyProject(
		step(&journal{}, "Compile", report.PhaseBuild, skipping),
		step(&journal{}, "Tests", report.PhaseTest, skipping),
		step(&journal{}, "Speed", report.PhaseMeasure, nil),
	)
	result := runCommand(t, project, setup{arguments: []string{"verify"}})
	expectExit(t, result, 2)
	read := readLog(t, result)
	expectReport(t, read,
		"Begin Verify", "Started Compile", "Ended Compile Skipped", "Started Tests", "Ended Tests Skipped",
		"Started Speed", "Ended Speed Passed", "End Refused",
	)
	end := read.Objects[len(read.Objects)-1].Object.(report.End)
	if end.Reason == nil || !strings.Contains(*end.Reason, "judged nothing") {
		t.Errorf("End's reason is %v, want one saying nothing was judged", end.Reason)
	}
}

// TestAMeasurementThatFailsFailsNothing holds that on a verify a Measure step that fails, by its error, a Failure
// it recorded through Context, or a panic, is recorded Skipped with the reason `measurement failed: <error>`, with
// one MeasurementFailed Finding about no file holding the error and its lines, and no Failure: the run passes, and
// on an Integrate run it integrates, naming the skip with that same reason.
func TestAMeasurementThatFailsFailsNothing(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		run     func(*steward.Context) error
		message string
		lines   []string
	}{
		{
			name:    "ByItsError",
			run:     func(*steward.Context) error { return errors.New("the benchmark harness exited 2") },
			message: "the benchmark harness exited 2",
		},
		{
			name: "ByAFailureThroughContext",
			run: func(stepContext *steward.Context) error {
				if failure := stepContext.Failure(report.Failure{Message: "the benchmark harness exited 2", Lines: []string{"harness: reading the baseline", "harness: exit status 2"}}); failure != nil {
					return failure
				}
				// A second Failure is a second Finding, and the first stays the reason.
				return stepContext.Fail(report.Failure{Message: "and the baseline was empty"})
			},
			message: "the benchmark harness exited 2",
			lines:   []string{"harness: reading the baseline", "harness: exit status 2"},
		},
		{
			name:    "ByAPanic",
			run:     func(*steward.Context) error { panic("an index out of range") },
			message: "the step panicked: an index out of range",
		},
	}
	for _, failed := range cases {
		t.Run(failed.name, func(t *testing.T) {
			t.Parallel()
			project := verifyProject(stampStep(), step(&journal{}, "Tests", report.PhaseTest, nil), step(&journal{}, "Speed", report.PhaseMeasure, failed.run))
			result := integrateRun(t, project)
			expectExit(t, result, 0)
			read := readLog(t, result)
			if read.Outcome != report.OutcomePassed || len(read.Notes) != 0 {
				t.Errorf("the report reads %s with notes %v, want Passed with none", read.Outcome, read.Notes)
			}
			findings := []report.Finding{}
			for _, object := range read.Objects {
				switch typed := object.Object.(type) {
				case report.Failure:
					t.Errorf("a measurement wrote a Failure: %+v", typed)
				case report.Finding:
					findings = append(findings, typed)
				case report.StepEnded:
					if typed.Name == "Speed" && typed.Outcome != report.StepSkipped {
						t.Errorf("Speed ended %s, want Skipped", typed.Outcome)
					}
				}
			}
			if len(findings) == 0 {
				t.Fatalf("no Finding was written: %v", describe(read))
			}
			first := findings[0]
			if first.Step != "Speed" || first.Rule != "MeasurementFailed" || first.File != nil || first.Message != failed.message || !reflect.DeepEqual(first.Lines, failed.lines) {
				t.Errorf("the Finding is %+v, want a MeasurementFailed about no file saying %q with lines %q", first, failed.message, failed.lines)
			}
			if failed.name != "ByAFailureThroughContext" && len(findings) != 1 {
				t.Errorf("%d Findings were written, want one", len(findings))
			}
			wantReason := "measurement failed: " + failed.message
			if got := reasonOf(read, "Speed"); got != wantReason {
				t.Errorf("Speed's reason is %q, want %q", got, wantReason)
			}
			want := []report.MeasureSkip{{Step: "Speed", Reason: wantReason}}
			if got := integrationOf(t, read).MeasureSkipped; !reflect.DeepEqual(got, want) {
				t.Errorf("the Integration names %v, want %v", got, want)
			}
			if !strings.Contains(result.stderr, "the measurement Speed failed, which fails nothing") {
				t.Errorf("standard error doesn't say the measurement failed:\n%s", result.stderr)
			}
		})
	}
}

// TestAMeasurementFailsNothingButTheDeadline holds that a deadline that passes during a Measure step still times
// the verify out, with its Failure, since the text leaves the deadline as it is.
func TestAMeasurementFailsNothingButTheDeadline(t *testing.T) {
	t.Parallel()
	deadline := &testDeadline{}
	project := verifyProject(
		step(&journal{}, "Tests", report.PhaseTest, nil),
		step(&journal{}, "Speed", report.PhaseMeasure, func(stepContext *steward.Context) error {
			deadline.pass()
			<-stepContext.Done()
			return stepContext.Err()
		}),
	)
	project.Verify.Deadline = 20 * time.Millisecond
	result := runCommand(t, project, setup{arguments: []string{"verify"}, deadline: deadline})
	expectExit(t, result, 124)
	expectReport(t, readLog(t, result),
		"Begin Verify", "Started Tests", "Ended Tests Passed", "Started Speed",
		"Failure Speed: the command's deadline of 20ms passed while this step ran", "Ended Speed Failed", "End TimedOut",
	)
}

// TestTheMeasureCommandIsUnchanged holds that the measure command still judges by its measurements: a step's error
// fails it, exit 1 with its Failure, and a busy box is NotNow, exit 75.
func TestTheMeasureCommandIsUnchanged(t *testing.T) {
	t.Parallel()
	measureProject := func(run func(*steward.Context) error) steward.Project {
		return steward.Project{Name: "example", Measure: &steward.Command{Steps: []steward.Step{step(&journal{}, "Speed", report.PhaseMeasure, run)}}}
	}
	failed := runCommand(t, measureProject(func(*steward.Context) error { return errors.New("the benchmark harness exited 2") }), setup{arguments: []string{"measure"}})
	expectExit(t, failed, 1)
	expectReport(t, readLog(t, failed),
		"Begin Measure", "Started Speed", "Failure Speed: the benchmark harness exited 2", "Ended Speed Failed", "End Failed",
	)
	busy := runCommand(t, measureProject(func(*steward.Context) error { return steward.NotNow("the box is busy") }), setup{arguments: []string{"measure"}})
	expectExit(t, busy, 75)
	expectReport(t, readLog(t, busy), "Begin Measure", "Started Speed", "Ended Speed Skipped", "End NotNow")
}

// TestExplainSaysAMeasurementThatFailed says a Finding about no file by its rule alone, with the tool's lines, and
// the measurements an Integration was printed without.
func TestExplainSaysAMeasurementThatFailed(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	project := verifyProject(stampStep(), step(&journal{}, "Speed", report.PhaseMeasure, func(stepContext *steward.Context) error {
		return stepContext.Fail(report.Failure{Message: "the benchmark harness exited 2", Lines: []string{"harness: exit status 2"}})
	}))
	variables := map[string]string{steward.VariableRunReason: "Integrate"}
	expectExit(t, runCommand(t, project, setup{arguments: []string{"verify", "--report", "run.jsonl"}, directory: directory, variables: variables}), 0)
	explained := runCommand(t, project, setup{arguments: []string{"explain", "run.jsonl"}, directory: directory})
	expectExit(t, explained, 0)
	for _, said := range []string{
		"  MeasurementFailed: the benchmark harness exited 2 (Speed)\n    | harness: exit status 2\n",
		"  Speed measured nothing: measurement failed: the benchmark harness exited 2\n",
	} {
		if !strings.Contains(explained.stdout, said) {
			t.Errorf("explain doesn't say %q:\n%s", said, explained.stdout)
		}
	}
}
