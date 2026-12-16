package steward_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// The rule these tests hold (nexus's Report.md, Bounds): a writer keeps a report's Findings and Failures within their
// count bounds, so a step that hands more than the bound leaves a report its runner still reads, and one object more
// says how many were left out and of which steps.

// findingsStep writes count Findings, each about its own line, answering the first the report refused.
func findingsStep(name string, phase report.Phase, count int) steward.Step {
	return step(&journal{}, name, phase, func(stepContext *steward.Context) error {
		for index := range count {
			finding := report.Finding{File: new("source/plan.go"), Line: new(uint64(index + 1)), Rule: "Unused", Message: "a value is never read"}
			if failure := stepContext.Finding(finding); failure != nil {
				return failure
			}
		}
		return nil
	})
}

// objectsOf are the report's objects of one type, in the order it holds them.
func objectsOf[Object report.Object](read report.Result) []Object {
	objects := []Object{}
	for _, object := range read.Objects {
		if typed, isType := object.Object.(Object); isType {
			objects = append(objects, typed)
		}
	}
	return objects
}

// TestFindingsPastTheBoundAreLeftOut has a step hand 1,508 Findings: the report reads whole, holding the 999 written
// and one more naming the 509 left out of that step, and the run passes, since a Finding fails nothing.
func TestFindingsPastTheBoundAreLeftOut(t *testing.T) {
	t.Parallel()
	result := runCommand(t, verifyProject(findingsStep("Plan", report.PhaseCheck, 1508)), setup{arguments: []string{"verify"}})
	expectExit(t, result, 0)
	findings := objectsOf[report.Finding](readLog(t, result))
	if len(findings) != 1000 {
		t.Fatalf("the report holds %d Findings, want the bound of 1000", len(findings))
	}
	last := findings[len(findings)-1]
	want := report.Finding{Step: "Plan", Rule: "FindingsLeftOut", Message: "509 findings past the report's bound of 1000 weren't written: Plan 509"}
	if last.Step != want.Step || last.Rule != want.Rule || last.Message != want.Message || last.File != nil {
		t.Errorf("the last Finding is %+v, want %+v", last, want)
	}
	if written := findings[len(findings)-2]; written.Line == nil || *written.Line != 999 {
		t.Errorf("the Finding before it is %+v, want the 999th the step handed", written)
	}
}

// TestFindingsLeftOutOfTwoStepsAreNamedInOne has two steps pass the bound between them: the one Finding more names
// both, under the first that left one out, after the last step and before an Integration, which nothing but End may
// follow.
func TestFindingsLeftOutOfTwoStepsAreNamedInOne(t *testing.T) {
	t.Parallel()
	project := verifyProject(stampStep(), findingsStep("Plan", report.PhaseCheck, 1505), findingsStep("Launchers", report.PhaseCheck, 2))
	result := integrateRun(t, project)
	expectExit(t, result, 0)
	read := readLog(t, result)
	findings := objectsOf[report.Finding](read)
	if len(findings) != 1000 {
		t.Fatalf("the report holds %d Findings, want the bound of 1000", len(findings))
	}
	if want := "508 findings past the report's bound of 1000 weren't written: Plan 506, Launchers 2"; findings[999].Message != want || findings[999].Step != "Plan" {
		t.Errorf("the last Finding is %+v, want %q under Plan", findings[999], want)
	}
	described := describe(read)
	if tail := strings.Join(described[len(described)-4:], "\n"); tail != strings.Join([]string{
		"Ended Launchers Passed", "Finding Plan FindingsLeftOut", "Integration " + measureTree, "End Passed",
	}, "\n") {
		t.Errorf("the report ends\n  %s", strings.ReplaceAll(tail, "\n", "\n  "))
	}
}

// TestFailuresPastTheBoundAreLeftOut has a step record 150 Failures: the report holds the 99 written and one more
// naming the 51 left out, the step ends Failed, and standard error says every one of the 150, since a person's
// terminal sees every red the report leaves out.
func TestFailuresPastTheBoundAreLeftOut(t *testing.T) {
	t.Parallel()
	project := verifyProject(step(&journal{}, "Tests", report.PhaseTest, func(stepContext *steward.Context) error {
		for index := range 150 {
			if failure := stepContext.Failure(report.Failure{Message: fmt.Sprintf("TestReader%d failed", index+1)}); failure != nil {
				return failure
			}
		}
		return nil
	}))
	result := runCommand(t, project, setup{arguments: []string{"verify"}})
	expectExit(t, result, 1)
	read := readLog(t, result)
	failures := objectsOf[report.Failure](read)
	if len(failures) != 100 {
		t.Fatalf("the report holds %d Failures, want the bound of 100", len(failures))
	}
	if want := "51 failures past the report's bound of 100 weren't written: Tests 51"; failures[99].Message != want || failures[99].Step != "Tests" {
		t.Errorf("the last Failure is %+v, want %q under Tests", failures[99], want)
	}
	if len(read.Notes) != 0 {
		t.Errorf("notes %v", read.Notes)
	}
	described := describe(read)
	if tail := strings.Join(described[len(described)-3:], "\n"); tail != strings.Join([]string{
		"Ended Tests Failed", "Failure Tests: " + failures[99].Message, "End Failed",
	}, "\n") {
		t.Errorf("the report ends\n  %s", strings.ReplaceAll(tail, "\n", "\n  "))
	}
	unsaid := []int{}
	for index := range 150 {
		if !strings.Contains(result.stderr, fmt.Sprintf("Tests failed: TestReader%d failed\n", index+1)) {
			unsaid = append(unsaid, index+1)
		}
	}
	if len(unsaid) > 0 {
		t.Errorf("standard error doesn't say %d of the Failures, the first TestReader%d", len(unsaid), unsaid[0])
	}
}

// TestAMeasurementLeftOutStillSkips has a measurement on a verify fail once the report holds all the Findings but the
// place kept: its MeasurementFailed Finding is left out and named, and the step still ends Skipped with its reason, as
// one whose Finding was written does.
func TestAMeasurementLeftOutStillSkips(t *testing.T) {
	t.Parallel()
	project := verifyProject(findingsStep("Plan", report.PhaseCheck, 999),
		step(&journal{}, "Speed", report.PhaseMeasure, func(stepContext *steward.Context) error {
			return stepContext.Failure(report.Failure{Message: "the benchmark didn't build"})
		}))
	result := runCommand(t, project, setup{arguments: []string{"verify"}})
	expectExit(t, result, 0)
	read := readLog(t, result)
	findings := objectsOf[report.Finding](read)
	if want := "1 finding past the report's bound of 1000 wasn't written: Speed 1"; len(findings) != 1000 || findings[999].Message != want || findings[999].Step != "Speed" {
		t.Fatalf("the report holds %d Findings, the last %+v, want %q under Speed", len(findings), findings[len(findings)-1], want)
	}
	if reason := reasonOf(read, "Speed"); reason != "measurement failed: the benchmark didn't build" {
		t.Errorf("Speed ended with the reason %q", reason)
	}
}

// TestARunWithinTheBoundsWritesNothingMore has a step hand one fewer than each bound: every object is written as
// given, and nothing names objects left out.
func TestARunWithinTheBoundsWritesNothingMore(t *testing.T) {
	t.Parallel()
	project := verifyProject(step(&journal{}, "Tests", report.PhaseTest, func(stepContext *steward.Context) error {
		for index := range 999 {
			if failure := stepContext.Finding(report.Finding{Rule: "Unused", Message: fmt.Sprintf("value %d is never read", index+1)}); failure != nil {
				return failure
			}
		}
		for index := range 99 {
			if failure := stepContext.Failure(report.Failure{Message: fmt.Sprintf("TestReader%d failed", index+1)}); failure != nil {
				return failure
			}
		}
		return nil
	}))
	result := runCommand(t, project, setup{arguments: []string{"verify"}})
	expectExit(t, result, 1)
	read := readLog(t, result)
	findings, failures := objectsOf[report.Finding](read), objectsOf[report.Failure](read)
	if len(findings) != 999 || len(failures) != 99 {
		t.Fatalf("the report holds %d Findings and %d Failures, want 999 and 99", len(findings), len(failures))
	}
	if last := findings[998].Message; last != "value 999 is never read" {
		t.Errorf("the last Finding says %q", last)
	}
	if last := failures[98].Message; last != "TestReader99 failed" {
		t.Errorf("the last Failure says %q", last)
	}
}
