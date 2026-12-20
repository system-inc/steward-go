package steward_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// allProject is a verify whose Compile and Lint fail, between a step before them and one after, and a measurement last,
// each noting when it runs; Tests notes whether its Context says --all was given.
func allProject(kept *journal, given *[]bool) steward.Project {
	return verifyProject(
		step(kept, "Format", report.PhasePreflight, nil),
		step(kept, "Compile", report.PhaseBuild, func(*steward.Context) error { return errors.New("main.go:3: undefined: reader") }),
		step(kept, "Lint", report.PhaseCheck, func(*steward.Context) error { return errors.New("main.go:5: unused") }),
		step(kept, "Tests", report.PhaseTest, func(stepContext *steward.Context) error {
			*given = append(*given, stepContext.All())
			return nil
		}),
		step(kept, "Speed", report.PhaseMeasure, nil),
	)
}

// skippedReasons are the report's Skipped steps, each its name and its reason, `-` for none, in the order they ended.
func skippedReasons(result report.Result) []string {
	skipped := []string{}
	for _, read := range result.Objects {
		if ended, isEnded := read.Object.(report.StepEnded); isEnded && ended.Outcome == report.StepSkipped {
			reason := "-"
			if ended.Reason != nil {
				reason = *ended.Reason
			}
			skipped = append(skipped, ended.Name+": "+reason)
		}
	}
	return skipped
}

// TestAllRunsEveryStepPastAFailure runs, under --all, every step after a failed one, each failure said and the run
// still Failed, while a measurement stays Skipped after the run failed at the first failed step; without --all the run
// stops at its first failed step, as it always did.
func TestAllRunsEveryStepPastAFailure(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		arguments []string
		ran       []string
		failures  []string
		skipped   []string
		given     []bool
	}{
		{
			name:      "All",
			arguments: []string{"verify", "--all"},
			ran:       []string{"Format", "Compile", "Lint", "Tests"},
			failures:  []string{"Compile", "Lint"},
			skipped:   []string{"Speed: after the run failed at Compile"},
			given:     []bool{true},
		},
		{
			name:      "FailFast",
			arguments: []string{"verify"},
			ran:       []string{"Format", "Compile"},
			failures:  []string{"Compile"},
			skipped: []string{
				"Lint: after the run failed at Compile", "Tests: after the run failed at Compile",
				"Speed: after the run failed at Compile",
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			kept := &journal{}
			var given []bool
			result := runCommand(t, allProject(kept, &given), setup{arguments: row.arguments})
			expectExit(t, result, 1)
			read := readLog(t, result)
			if read.Outcome != report.OutcomeFailed {
				t.Errorf("the run read %s, want Failed", read.Outcome)
			}
			if got := kept.list(); !slices.Equal(got, row.ran) {
				t.Errorf("ran %v, want %v", got, row.ran)
			}
			failures := []string{}
			for _, object := range read.Objects {
				if failure, isFailure := object.Object.(report.Failure); isFailure {
					failures = append(failures, failure.Step)
				}
			}
			if !slices.Equal(failures, row.failures) {
				t.Errorf("the Failures are of %v, want %v", failures, row.failures)
			}
			if got := skippedReasons(read); !slices.Equal(got, row.skipped) {
				t.Errorf("skipped %q, want %q", got, row.skipped)
			}
			if !slices.Equal(given, row.given) {
				t.Errorf("Tests' Context said --all %v, want %v", given, row.given)
			}
		})
	}
}

// TestAllStopsAtARefusal goes on past a failure under --all, and still stops at a step that refuses, since a refusal
// judged nothing: every step after it is Skipped, and the run ends Failed, the first outcome a step left.
func TestAllStopsAtARefusal(t *testing.T) {
	t.Parallel()
	kept := &journal{}
	project := verifyProject(
		step(kept, "Compile", report.PhaseBuild, func(*steward.Context) error { return errors.New("main.go:3: undefined: reader") }),
		step(kept, "Lint", report.PhaseCheck, func(*steward.Context) error { return steward.Refuse("no linter on the path") }),
		step(kept, "Tests", report.PhaseTest, nil),
	)
	result := runCommand(t, project, setup{arguments: []string{"verify", "--all"}})
	expectExit(t, result, 1)
	if got := kept.list(); !slices.Equal(got, []string{"Compile", "Lint"}) {
		t.Errorf("ran %v, want Compile and Lint alone", got)
	}
	if got, want := skippedReasons(readLog(t, result)), []string{"Lint: -", "Tests: -"}; !slices.Equal(got, want) {
		t.Errorf("skipped %q, want %q", got, want)
	}
}

// TestAllIsAVerifySwitch takes --all on verify alone, once, with no value, and keeps its name from a project's flag; help
// says it.
func TestAllIsAVerifySwitch(t *testing.T) {
	t.Parallel()
	kept := &journal{}
	twoCommands := verifyProject(step(kept, "Tests", report.PhaseTest, nil))
	twoCommands.Measure = &steward.Command{Steps: []steward.Step{step(kept, "Speed", report.PhaseMeasure, nil)}}
	for _, refused := range []struct {
		name      string
		arguments []string
		says      string
	}{
		{name: "Twice", arguments: []string{"verify", "--all", "--all"}, says: "--all was given twice"},
		{name: "WithAValue", arguments: []string{"verify", "--all=yes"}, says: `--all takes no value, and was given "yes"`},
		{name: "OnMeasure", arguments: []string{"measure", "--all"}, says: `measure doesn't take the argument "--all"`},
	} {
		t.Run(refused.name, func(t *testing.T) {
			t.Parallel()
			result := runCommand(t, twoCommands, setup{arguments: refused.arguments})
			expectExit(t, result, 2)
			if !strings.Contains(result.stderr, refused.says) {
				t.Errorf("standard error doesn't say %q:\n%s", refused.says, result.stderr)
			}
		})
	}
	taken := verifyProject(step(kept, "Tests", report.PhaseTest, nil))
	taken.Verify.Flags = []steward.Flag{{Name: "all", Help: "every tier"}}
	result := runCommand(t, taken, setup{arguments: []string{"verify"}})
	expectExit(t, result, 2)
	if !strings.Contains(result.stderr, "the project's verify flag --all is taken already") {
		t.Errorf("a project flag named all wasn't refused:\n%s", result.stderr)
	}
	help := runCommand(t, twoCommands, setup{arguments: []string{"verify", "--help"}})
	expectExit(t, help, 0)
	if !strings.Contains(help.stdout, "  --all ") {
		t.Errorf("verify's help doesn't say --all:\n%s", help.stdout)
	}
	if got := kept.list(); len(got) != 0 {
		t.Errorf("ran %v, and a refused run or help runs nothing", got)
	}
}

// TestASkippedUnitsReasonIsWrittenOnALocalRunAlone writes a Skipped unit's reason in a report whose Begin names Local
// or no run reason, and leaves it out on every other run, whose readers may not read it yet.
func TestASkippedUnitsReasonIsWrittenOnALocalRunAlone(t *testing.T) {
	t.Parallel()
	project := verifyProject(step(&journal{}, "Tests", report.PhaseTest, func(stepContext *steward.Context) error {
		return stepContext.Unit(report.UnitEnded{Name: "writer", Outcome: report.StepSkipped, Reason: new("not run: the run stopped at its first failure")})
	}))
	for _, row := range []struct {
		name      string
		variables map[string]string
		written   bool
	}{
		{name: "None", variables: map[string]string{}, written: true},
		{name: "Local", variables: map[string]string{steward.VariableRunReason: "Local"}, written: true},
		{name: "Integrated", variables: map[string]string{steward.VariableRunReason: "Integrated"}},
		{name: "Warm", variables: map[string]string{steward.VariableRunReason: "Warm"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			result := runCommand(t, project, setup{arguments: []string{"verify"}, variables: row.variables})
			var unit *report.UnitEnded
			for _, read := range readLog(t, result).Objects {
				if written, isUnit := read.Object.(report.UnitEnded); isUnit {
					unit = &written
				}
			}
			switch {
			case unit == nil:
				t.Fatalf("no unit was written:\n%s", result.stdout)
			case row.written && (unit.Reason == nil || *unit.Reason != "not run: the run stopped at its first failure"):
				t.Errorf("the unit's reason is %v, want it written", unit.Reason)
			case !row.written && unit.Reason != nil:
				t.Errorf("the unit's reason is %q, want none on this run", *unit.Reason)
			}
		})
	}
}

// TestAllIsNoPartOfTheVerdictsKey replays, on a verify given --all, the green verdict a verify without it kept, every
// step Replayed, since a green verdict means every test passed either way.
func TestAllIsNoPartOfTheVerdictsKey(t *testing.T) {
	checkout := newVerdictCheckout(t, "/.cache/\n")
	expectExit(t, checkout.verify(verdictProject(&journal{}, false), nil, time.Time{}), 0)
	again := &journal{}
	second := checkout.verify(verdictProject(again, false), nil, fakeClockStart.Add(time.Hour), "--all")
	expectExit(t, second, 0)
	if ran := again.list(); len(ran) != 0 {
		t.Errorf("a verify given --all ran %v, where the kept verdict answers it", ran)
	}
	expectReport(t, readLog(t, second), "Begin Verify", "Ended Lint Replayed", "Ended Tests Replayed", "Ended Speed Skipped", "End Passed")
}
