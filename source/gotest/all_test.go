package gotest

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// seriesWithARed is a plan whose plain go test says empty, then beta's red, then alpha, and whose race run, in series
// after it, reports racy's race, through a fake go that notes each go test it starts.
func seriesWithARed(t *testing.T) (Plan, *fakeTestGo) {
	t.Helper()
	fake := &fakeTestGo{answer: func(arguments []string) fakeAnswer {
		if isRace(arguments) {
			return fakeAnswer{stream: streamOf(t, "race.jsonl", racyPackage), exit: 1}
		}
		return fakeAnswer{stream: streamOf(t, "plain.jsonl", emptyPackage, betaPackage, alphaPackage), exit: 1}
	}}
	return Plan{
		Module:   fixtureModule,
		Packages: []string{alphaPackage, betaPackage, emptyPackage},
		Races:    []RaceToken{{Package: racyPackage}},
	}, fake
}

// TestASkippedUnitSaysWhyOnALocalRun stops at beta's red: alpha, read after it, and racy's race run, never started, are
// Skipped saying the run stopped at its first failure, and empty, which holds no test file, says so. A run whose Begin
// names a run reason other than Local writes the same units with no reason.
func TestASkippedUnitSaysWhyOnALocalRun(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		variables map[string]string
		want      []string
	}{
		{name: "Local", want: []string{
			alphaPackage + ": " + NotRunAtFirstFailure,
			emptyPackage + ": " + NotRunWithoutTestFiles,
			racyPackage + " -race: " + NotRunAtFirstFailure,
		}},
		{name: "Integrated", variables: map[string]string{steward.VariableRunReason: "Integrated"}, want: []string{
			alphaPackage + ": -",
			emptyPackage + ": -",
			racyPackage + " -race: -",
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			plan, fake := seriesWithARed(t)
			result := runPlanWith(t, plan, fake, planOptions{variables: row.variables})
			if result.exit != 1 {
				t.Errorf("the run exited %d, want 1", result.exit)
			}
			expectEqual(t, "the Skipped units", result.skippedReasons(), row.want)
		})
	}
}

// TestAUnitAHaltKeptFromRunningSaysWhy runs alpha and beta in one go test that never runs: a steward handed no way to
// find a program refuses it, one whose go isn't on the path holds it, and one whose go can't be started fails it.
// Each package is Skipped saying which stopped the run, and so is a sharded package whose listing can't be started.
func TestAUnitAHaltKeptFromRunningSaysWhy(t *testing.T) {
	t.Parallel()
	found := func(name string) (string, error) { return "/fake/bin/" + name, nil }
	for _, row := range []struct {
		name   string
		tools  steward.ToolRunner
		exit   int
		reason string
	}{
		{name: "Refused", tools: steward.ToolRunner{Run: func(context.Context, steward.ToolCommand) (steward.ToolExit, error) {
			return steward.ToolExit{}, nil
		}}, exit: 2, reason: NotRunRefused},
		{name: "Held", tools: steward.ToolRunner{
			Find: func(string) (string, error) { return "", errors.New("not on the path") },
			Run:  func(context.Context, steward.ToolCommand) (steward.ToolExit, error) { return steward.ToolExit{}, nil },
		}, exit: 75, reason: NotRunHeld},
		{name: "NotStarted", tools: steward.ToolRunner{Find: found,
			Run: func(context.Context, steward.ToolCommand) (steward.ToolExit, error) {
				return steward.ToolExit{Code: -1}, errors.New("exec format error")
			}}, exit: 1, reason: NotRunGoTestNotStarted},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			result := runPlanWith(t, Plan{Module: fixtureModule, Packages: []string{alphaPackage, betaPackage}},
				&fakeTestGo{}, planOptions{tools: row.tools})
			if result.exit != row.exit {
				t.Errorf("the run exited %d, want %d", result.exit, row.exit)
			}
			expectEqual(t, "the Skipped units", result.skippedReasons(), []string{
				alphaPackage + ": " + row.reason, betaPackage + ": " + row.reason,
			})
		})
	}
	// A sharded package whose listing can't be started is never dealt, and its one unit says why.
	t.Run("AShardListingNotStarted", func(t *testing.T) {
		t.Parallel()
		tools := steward.ToolRunner{Find: found, Run: func(context.Context, steward.ToolCommand) (steward.ToolExit, error) {
			return steward.ToolExit{Code: -1}, errors.New("exec format error")
		}}
		result := runPlanWith(t, Plan{Module: fixtureModule, Packages: []string{manyPackage}, Shards: []ShardRow{manyRow}},
			&fakeTestGo{}, planOptions{tools: tools})
		expectEqual(t, "the Skipped units", result.skippedReasons(), []string{manyPackage + ": " + NotRunGoTestNotStarted})
	})
}

// TestAUnitAnUnreadGoSumKeptFromRunningSaysWhy runs needs, whose build go couldn't fetch absentModule for, in a tree
// whose go.sum is a directory, so the lines that say whose gap it is can't be read: needs is Skipped saying a module
// the run needs is missing, since go couldn't fetch it either way.
func TestAUnitAnUnreadGoSumKeptFromRunningSaysWhy(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if failure := os.Mkdir(filepath.Join(root, "go.sum"), 0o755); failure != nil {
		t.Fatal(failure)
	}
	fake := &fakeTestGo{answer: func([]string) fakeAnswer {
		return fakeAnswer{stream: needsAbsent, exit: 1, standardError: "go: downloading " + absentModule + " v1.0.0\n"}
	}}
	result := runPlanWith(t, Plan{Module: fixtureModule, Packages: []string{needsPackage}}, fake, planOptions{root: root})
	if result.err == nil || !strings.Contains(result.err.Error(), "can't be read") {
		t.Errorf("RunTests answered %v, want the go.sum that can't be read", result.err)
	}
	expectEqual(t, "the Skipped units", result.skippedReasons(), []string{needsPackage + ": " + NotRunModuleMissing})
}

// TestAUnitTheDeadlineKeptFromRunningSaysWhy runs alpha and beta in one go test that runs past the command's deadline:
// each package is held Skipped saying the run's deadline passed.
func TestAUnitTheDeadlineKeptFromRunningSaysWhy(t *testing.T) {
	t.Parallel()
	fake := &fakeTestGo{answer: func([]string) fakeAnswer { return fakeAnswer{waits: true} }}
	answered := make(chan TestsRan, 1)
	project := steward.Project{Name: "fixture", Verify: &steward.Command{Deadline: 100 * time.Millisecond, Steps: []steward.Step{{
		Name:  "Tests",
		Phase: report.PhaseTest,
		Run: func(stepContext *steward.Context) error {
			ran, failure := RunTests(stepContext, Plan{Module: fixtureModule, Packages: []string{alphaPackage, betaPackage}})
			answered <- ran
			return failure
		},
	}}}}
	exit := steward.Run(project, []string{"verify"}, steward.Environment{
		StandardOutput:   &lockedBuffer{},
		StandardError:    &lockedBuffer{},
		Variables:        map[string]string{},
		WorkingDirectory: t.TempDir(),
		Now:              time.Now,
		Tools:            fake.runner(),
	})
	if exit != 124 {
		t.Errorf("the run exited %d, want 124, its deadline passed", exit)
	}
	select {
	case ran := <-answered:
		reasons := []string{}
		for _, held := range ran.Units {
			reason := "-"
			if held.Unit.Reason != nil {
				reason = *held.Unit.Reason
			}
			reasons = append(reasons, held.Unit.Name+" "+string(held.Unit.Outcome)+": "+reason)
		}
		expectEqual(t, "the units", reasons, []string{
			alphaPackage + " Skipped: " + NotRunDeadlinePassed, betaPackage + " Skipped: " + NotRunDeadlinePassed,
		})
	case <-time.After(siblingGuard):
		t.Fatal("RunTests never answered after the deadline")
	}
}

// TestUnderAllARedStopsNoGoTest runs the same plan under --all: beta's red stops nothing, so alpha, read after it, is
// judged Passed, the race run starts after the red and racy's race is a red of its own with its Failures, empty still
// says it holds no test file, and the run answers its first red, beta's, saying it ran on. No go test's failing exit is
// read as a red no package said, since each was a package's.
func TestUnderAllARedStopsNoGoTest(t *testing.T) {
	t.Parallel()
	plan, fake := seriesWithARed(t)
	result := runPlanWith(t, plan, fake, planOptions{all: true})
	if result.exit != 1 || result.stepOutcome() != report.StepFailed {
		t.Errorf("the run exited %d with its step %s, want 1 and Failed", result.exit, result.stepOutcome())
	}
	expectEqual(t, "the go tests", fake.notes(), []string{
		"start test -json " + alphaPackage + " " + betaPackage + " " + emptyPackage,
		"ended test -json " + alphaPackage + " " + betaPackage + " " + emptyPackage,
		"start test -json -race " + racyPackage,
		"ended test -json -race " + racyPackage,
	})
	expectEqual(t, "the units", result.units(), []string{
		alphaPackage + " Passed",
		betaPackage + " Failed",
		emptyPackage + " Skipped",
		racyPackage + " -race Failed",
	})
	expectEqual(t, "the Skipped units", result.skippedReasons(), []string{emptyPackage + ": " + NotRunWithoutTestFiles})
	failedIn := []string{}
	for _, failure := range result.failures() {
		if failure.Where == nil || strings.Contains(failure.Message, "no package it tested said it failed") {
			t.Errorf("a Failure no package holds: %s", said(failure))
			continue
		}
		if !slices.Contains(failedIn, *failure.Where) {
			failedIn = append(failedIn, *failure.Where)
		}
	}
	expectEqual(t, "the units Failures name", failedIn, []string{betaPackage, racyPackage + " -race"})
	if want := betaPackage + " failed: TestHalf, TestHalfOfNothing/two"; result.ran.Red != want {
		t.Errorf("the red reads %q, want %q", result.ran.Red, want)
	}
	var red stoppedAtRed
	if !errors.As(result.err, &red) || !red.ranOn {
		t.Errorf("RunTests answered %v, want the first red, run on past", result.err)
	}
}

// TestUnderAllARedRunJudgesNoBudget runs beta's red before alpha, past its budget on a loaded box, under --all, so alpha
// is judged Passed after the red: the run is still red, exit 1, and never the box's gap, since a red run judges no
// budget.
func TestUnderAllARedRunJudgesNoBudget(t *testing.T) {
	t.Parallel()
	stream := streamOf(t, "plain.jsonl", betaPackage) + alphaSlowed(t)
	fake := &fakeTestGo{answer: func([]string) fakeAnswer { return fakeAnswer{stream: stream, exit: 1} }}
	result := runPlanWith(t, Plan{Module: fixtureModule, Packages: []string{alphaPackage, betaPackage},
		Budgets: []UnitBudget{{Unit: alphaPackage, Seconds: 30}}, Sampler: steadyLoad(new(24.0))}, fake,
		planOptions{machine: testBox(), all: true})
	if result.exit != 1 || result.endReason() != "" {
		t.Errorf("the run exited %d saying %q, want 1, red", result.exit, result.endReason())
	}
	expectEqual(t, "the units", result.units(), []string{alphaPackage + " Passed", betaPackage + " Failed"})
}

// TestUnderAllARedShardStopsNoSibling runs manyPackage's shards side by side under --all: the second's red, read while
// the first shard still runs, stops neither sibling, the first running on to its end, and each judged Passed, and the
// run fails on the second's Failure alone.
func TestUnderAllARedShardStopsNoSibling(t *testing.T) {
	t.Parallel()
	pinnedStarted := make(chan struct{})
	fake := shardFake(t, map[string]string{thirdRun: "third.jsonl"}, map[string]fakeAnswer{
		pinnedRun: {stream: streamOf(t, "shards/pinned.jsonl", manyPackage), announce: pinnedStarted, waits: true},
		secondRun: {stream: streamOf(t, "shards/second-red.jsonl", manyPackage), exit: 1, await: pinnedStarted},
	})
	result := runPlanWith(t, Plan{
		Module:   fixtureModule,
		Packages: []string{manyPackage},
		Shards:   []ShardRow{manyRow},
		Beside:   true,
	}, fake, planOptions{all: true})
	if notes := fake.notes(); !slices.Contains(notes, "ran to its end test -json -run "+pinnedRun+" "+manyPackage) {
		t.Errorf("the red stopped the first shard: %q", notes)
	}
	expectEqual(t, "the units", result.units(), manyShards(manyPackage, "Passed", "Failed", "Passed"))
	expectEqual(t, "the Failures", result.saidFailures(), []string{
		manyPackage + " | TestCharlie | TestCharlie failed in " + manyPackage + " | go test -run '^TestCharlie$' ./many",
	})
	if result.exit != 1 || result.stepOutcome() != report.StepFailed {
		t.Errorf("the run exited %d with its step %s, want 1 and Failed", result.exit, result.stepOutcome())
	}
}
