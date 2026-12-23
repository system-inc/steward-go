package gotest

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// recordedStreams are what `go test -json` printed under go 1.27.4 for a small module, example.com/fixture, one file
// a go test: plain.jsonl of alpha (a passing test, a subtest and a skip), beta (two tests failing, one in a subtest,
// beside one passing) and empty (no test files), with -count=1; broken.jsonl of a package whose test doesn't compile;
// timeout.jsonl of slow under -timeout 2s; race.jsonl of racy under -race, a race in one test; panics.jsonl of a test
// that panics; cached.jsonl of alpha replayed from the test cache; missing.jsonl of an import path no module holds;
// deaths.jsonl of the packages a process died in: goroutine (a panic in a goroutine a subtest started), exits (a test
// that calls os.Exit while another waits its parallel turn), concurrent (two goroutines writing one map), beside (a test
// failing, then a goroutine's panic in the next) and prints (a test that prints a panic's words and passes, beside one
// failing); and deaths-race.jsonl of concurrent under -race. Those two were built with -trimpath.
//
//go:embed testdata/test_streams
var recordedStreams embed.FS

// The fixture's packages.
const (
	fixtureModule = "example.com/fixture"
	alphaPackage  = fixtureModule + "/alpha"
	betaPackage   = fixtureModule + "/beta"
	emptyPackage  = fixtureModule + "/empty"
	racyPackage   = fixtureModule + "/racy"
)

// siblingGuard is how long a go test meant to be stopped waits before it runs to its end, which a test then fails on.
const siblingGuard = 3 * time.Second

// streamOf is the lines a recorded go test printed of each package, packages in the order given: its events, and the
// build lines naming it or its test variant.
func streamOf(t *testing.T, file string, packages ...string) string {
	t.Helper()
	contents, readError := recordedStreams.ReadFile("testdata/test_streams/" + file)
	if readError != nil {
		t.Fatalf("reading the recorded %s: %v", file, readError)
	}
	stream := ""
	for _, importPath := range packages {
		for line := range strings.SplitSeq(string(contents), "\n") {
			var event testEvent
			if json.Unmarshal([]byte(line), &event) != nil {
				continue
			}
			if event.Package == importPath || event.ImportPath == importPath ||
				strings.HasPrefix(event.ImportPath, importPath+" [") {
				stream += line + "\n"
			}
		}
	}
	return stream
}

// fakeAnswer is what the fake go does for one go test.
type fakeAnswer struct {
	// stream is written to the go test's standard output a line at a time, and exit is its code.
	stream string
	exit   int
	// standardError is written to its standard error first.
	standardError string
	// announce, when set, is closed as the go test starts, and await, when set, is waited on before it writes.
	announce chan struct{}
	await    <-chan struct{}
	// waits blocks the go test once it has written, until it is stopped, as a slow sibling would run on.
	waits bool
	// finished, when set, is closed as the go test ends.
	finished chan struct{}
}

// askedOfGo are the arguments a step asked go for, read from those a fake go was handed. steward.RunTool hands every go
// marked UnderTest -trimpath right after a subcommand that builds, and every go this package runs is marked UnderTest,
// so a subcommand that builds without it is an error, and with it the flag is taken out, leaving the step's own. The
// -work RunTests has a go test keep its folder with is taken out too, and root_reads_test.go holds when it is there.
func askedOfGo(arguments []string) ([]string, error) {
	switch {
	case len(arguments) > 2 && arguments[1] == "-trimpath" && arguments[2] == workFlag:
		return slices.Delete(slices.Clone(arguments), 1, 3), nil
	case len(arguments) > 1 && arguments[1] == "-trimpath":
		return slices.Delete(slices.Clone(arguments), 1, 2), nil
	case len(arguments) > 0 && slices.Contains([]string{"build", "install", "list", "run", "test", "vet"}, arguments[0]):
		return nil, fmt.Errorf("go %q was handed no -trimpath after its subcommand", arguments)
	}
	return arguments, nil
}

// fakeTestGo is a ToolRunner that starts nothing: go is found under /fake/bin, and each go test does what answer says of
// the arguments the step asked for (askedOfGo), or answerCommand of its whole command when it is set, noting when it
// starts and how it ends, in order. A go test handed no -trimpath can't be run.
type fakeTestGo struct {
	answer        func(arguments []string) fakeAnswer
	answerCommand func(command steward.ToolCommand) fakeAnswer
	mutex         sync.Mutex
	said          []string
	// commands are the go tests asked for, as the runner handed them, in the order they started.
	commands []steward.ToolCommand
}

func (fake *fakeTestGo) note(line string) {
	fake.mutex.Lock()
	defer fake.mutex.Unlock()
	fake.said = append(fake.said, line)
}

func (fake *fakeTestGo) notes() []string {
	fake.mutex.Lock()
	defer fake.mutex.Unlock()
	return slices.Clone(fake.said)
}

func (fake *fakeTestGo) runner() steward.ToolRunner {
	return steward.ToolRunner{
		Find: func(name string) (string, error) { return "/fake/bin/" + name, nil },
		Run: func(cancel context.Context, command steward.ToolCommand) (steward.ToolExit, error) {
			asked, untrimmed := askedOfGo(command.Arguments)
			if untrimmed != nil {
				return steward.ToolExit{Code: -1}, untrimmed
			}
			command.Arguments = asked
			words := strings.Join(command.Arguments, " ")
			fake.mutex.Lock()
			fake.commands = append(fake.commands, command)
			fake.mutex.Unlock()
			fake.note("start " + words)
			var answer fakeAnswer
			if fake.answerCommand != nil {
				answer = fake.answerCommand(command)
			} else {
				answer = fake.answer(command.Arguments)
			}
			if answer.finished != nil {
				defer close(answer.finished)
			}
			if answer.announce != nil {
				close(answer.announce)
			}
			if answer.await != nil {
				select {
				case <-answer.await:
				case <-time.After(siblingGuard):
					fake.note("never released " + words)
				}
			}
			if answer.standardError != "" {
				_, _ = command.StandardError.Write([]byte(answer.standardError))
			}
			for line := range strings.SplitAfterSeq(answer.stream, "\n") {
				_, _ = command.StandardOutput.Write([]byte(line))
			}
			if answer.waits {
				select {
				case <-cancel.Done():
					fake.note("stopped " + words)
					return steward.ToolExit{Code: -1}, nil
				case <-time.After(siblingGuard):
					fake.note("ran to its end " + words)
					return steward.ToolExit{}, nil
				}
			}
			fake.note("ended " + words)
			return steward.ToolExit{Code: answer.exit}, nil
		},
	}
}

// planRan is what one RunTests left: the run's exit, its report, and what RunTests answered.
type planRan struct {
	exit   int
	report report.Result
	ran    TestsRan
	err    error
	stderr string
	// output is the run's standard output whole: the report's frames and the step's own lines.
	output string
	// beforeUnits is the run's standard output as RunTests answered, before WriteUnits wrote a unit.
	beforeUnits string
	// writtenAgain is what a second WriteUnits answered.
	writtenAgain error
}

// lockedBuffer is a buffer the run writes and a fake reads at once.
type lockedBuffer struct {
	mutex  sync.Mutex
	buffer bytes.Buffer
}

func (locked *lockedBuffer) Write(text []byte) (int, error) {
	locked.mutex.Lock()
	defer locked.mutex.Unlock()
	return locked.buffer.Write(text)
}

func (locked *lockedBuffer) String() string {
	locked.mutex.Lock()
	defer locked.mutex.Unlock()
	return locked.buffer.String()
}

// planOptions are what runPlanWith runs a plan with beyond runPlan: explain answers the RerunReport its units are
// written with, nil writing them with none, output takes its standard output, so a fake can read it as the run goes,
// variables are what the runner hands the steward, none when nil, and machine reads the machine the run is on, its
// zero value reading none.
type planOptions struct {
	explain   func(ran TestsRan) *RerunReport
	output    *lockedBuffer
	variables map[string]string
	machine   steward.MachineReader
	// metrics are the Metrics the project declares.
	metrics []report.DeclaredMetric
	// tools, when its Run is set, runs the step's programs in place of the fake's runner, so a test can start real
	// programs of its own.
	tools steward.ToolRunner
	// root is the project's root the run is in, a directory of the test's own when empty.
	root string
	// all gives the verify --all.
	all bool
}

// runPlan runs plan as the one Test step of a verify, its go tests through fake, writes its units with no RerunReport,
// and reads the report it wrote.
func runPlan(t *testing.T, plan Plan, fake *fakeTestGo) planRan {
	t.Helper()
	return runPlanWith(t, plan, fake, planOptions{})
}

// runPlanWith is runPlan with options: the step writes the units RunTests held with the RerunReport
// options.explain answers, then asks to write them again, and reads the report it wrote.
func runPlanWith(t *testing.T, plan Plan, fake *fakeTestGo, options planOptions) planRan {
	t.Helper()
	result := planRan{}
	standardOutput := options.output
	if standardOutput == nil {
		standardOutput = &lockedBuffer{}
	}
	project := steward.Project{Name: "fixture", Metrics: options.metrics, Verify: &steward.Command{Steps: []steward.Step{{
		Name:  "Tests",
		Phase: report.PhaseTest,
		Run: func(stepContext *steward.Context) error {
			result.ran, result.err = RunTests(stepContext, plan)
			result.beforeUnits = standardOutput.String()
			var rerunReport *RerunReport
			if options.explain != nil {
				rerunReport = options.explain(result.ran)
			}
			written := result.ran.WriteUnits(stepContext, rerunReport)
			result.writtenAgain = result.ran.WriteUnits(stepContext, rerunReport)
			return errors.Join(result.err, written)
		},
	}}}}
	var ticks atomic.Int64
	start := time.Date(2026, time.December, 3, 12, 0, 0, 0, time.UTC)
	var standardError bytes.Buffer
	variables := options.variables
	if variables == nil {
		variables = map[string]string{}
	}
	tools := options.tools
	if tools.Run == nil {
		tools = fake.runner()
	}
	root := options.root
	if root == "" {
		root = t.TempDir()
	}
	arguments := []string{"verify"}
	if options.all {
		arguments = append(arguments, "--all")
	}
	result.exit = steward.Run(project, arguments, steward.Environment{
		StandardOutput:   standardOutput,
		StandardError:    &standardError,
		Variables:        variables,
		WorkingDirectory: root,
		Now:              func() time.Time { return start.Add(time.Duration(ticks.Add(1)) * time.Millisecond) },
		Tools:            tools,
		Machine:          options.machine,
	})
	result.output = standardOutput.String()
	read, readError := report.ReadLog(strings.NewReader(result.output), report.ReadOptions{Exit: new(result.exit)})
	if readError != nil || read.Kind != report.ResultRead {
		t.Fatalf("the report doesn't read: %v %v\n%s", readError, read.Refusal, result.output)
	}
	result.report = read
	result.stderr = standardError.String()
	return result
}

// everyRunExplained is a RerunReport that names every package of ran's units as rerun in every one of its runs, each
// cause saying its run and package, so a unit's Why says which Rerun it was matched to.
func everyRunExplained(ran TestsRan) *RerunReport {
	rerunReport := &RerunReport{}
	for index := range ran.Runs {
		for _, unit := range ran.Units {
			rerunReport.Reruns = append(rerunReport.Reruns, Rerun{Run: index, Work: ran.Runs[index].Work, Package: unit.Package,
				Cause: fmt.Sprintf("run %d of %s", index, unit.Package)})
		}
	}
	return rerunReport
}

// runHolding is the index of the run whose stream holds text, which a test names its run by from what it printed.
func (result planRan) runHolding(text string) int {
	return slices.IndexFunc(result.ran.Runs, func(run TestRun) bool { return strings.Contains(string(run.Stream), text) })
}

// whys are the report's units, each its name, the shard it ran as, its outcome and its Why, `-` for none, in name
// order.
func (result planRan) whys() []string {
	whys := []string{}
	for _, read := range result.report.Objects {
		if unit, isUnit := read.Object.(report.UnitEnded); isUnit {
			why := "-"
			if unit.Why != nil {
				why = *unit.Why
			}
			whys = append(whys, unit.Name+shardSaid(unit)+" "+string(unit.Outcome)+" | "+why)
		}
	}
	slices.Sort(whys)
	return whys
}

// units are the report's units, each its name, the shard it ran as when it ran as one, and its outcome, in name
// order, since jobs side by side report in any.
func (result planRan) units() []string {
	units := []string{}
	for _, read := range result.report.Objects {
		if unit, isUnit := read.Object.(report.UnitEnded); isUnit {
			units = append(units, unit.Name+shardSaid(unit)+" "+string(unit.Outcome))
		}
	}
	slices.Sort(units)
	return units
}

// skippedReasons are the report's Skipped units, each its name, the shard it ran as, and its reason, `-` for none, in
// name order.
func (result planRan) skippedReasons() []string {
	skipped := []string{}
	for _, read := range result.report.Objects {
		if unit, isUnit := read.Object.(report.UnitEnded); isUnit && unit.Outcome == report.StepSkipped {
			reason := "-"
			if unit.Reason != nil {
				reason = *unit.Reason
			}
			skipped = append(skipped, unit.Name+shardSaid(unit)+": "+reason)
		}
	}
	slices.Sort(skipped)
	return skipped
}

// failures are the report's Failures, in the order written, each read whole.
func (result planRan) failures() []report.Failure {
	failures := []report.Failure{}
	for _, read := range result.report.Objects {
		if failure, isFailure := read.Object.(report.Failure); isFailure {
			failures = append(failures, failure)
		}
	}
	return failures
}

// counts are the report's Counts, in the order written, each its step, its name and its value.
func (result planRan) counts() []string {
	counts := []string{}
	for _, read := range result.report.Objects {
		if count, isCount := read.Object.(report.Count); isCount {
			step := "-"
			if count.Step != nil {
				step = *count.Step
			}
			counts = append(counts, fmt.Sprintf("%s %s %d", step, count.Name, count.Value))
		}
	}
	return counts
}

// testCounts are the four standard counts the Tests step writes, as counts says them.
func testCounts(passed uint64, failed uint64, skipped uint64, replayed uint64) []string {
	return []string{
		fmt.Sprintf("Tests TestsPassed %d", passed),
		fmt.Sprintf("Tests TestsFailed %d", failed),
		fmt.Sprintf("Tests TestsSkipped %d", skipped),
		fmt.Sprintf("Tests TestsReplayed %d", replayed),
	}
}

// said is one Failure in a line: where, its test, its message and its rerun.
func said(failure report.Failure) string {
	text := func(value *string) string {
		if value == nil {
			return "-"
		}
		return *value
	}
	return fmt.Sprintf("%s | %s | %s | %s", text(failure.Where), text(failure.Test), failure.Message, text(failure.Rerun))
}

// expectEqual fails the test when got isn't want, showing both a line an item.
func expectEqual(t *testing.T, what string, got []string, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s:\n  %s\nwant:\n  %s", what, strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

// stepOutcome is how the report says the Tests step ended.
func (result planRan) stepOutcome() report.StepOutcome {
	for _, read := range result.report.Objects {
		if ended, isEnded := read.Object.(report.StepEnded); isEnded && ended.Name == "Tests" {
			return ended.Outcome
		}
	}
	return ""
}

// isRace says whether a go test's arguments run it under -race.
func isRace(arguments []string) bool {
	return slices.Contains(arguments, "-race")
}

// TestARedStopsASlowSiblingAndAloneFailsTheStep runs the plain tests beside a race run that would run on. beta's
// fail, the first package-level red, stops the race run, which writes no Failure; empty reported before the red and
// keeps its own word; alpha, after the red in beta's own go test, and racy's race run, stopped before it reported, are
// Skipped, never Passed. The step fails on beta's Failures alone, one for each failed test none of whose subtests
// failed, each with its own last lines and the command that reruns it.
func TestARedStopsASlowSiblingAndAloneFailsTheStep(t *testing.T) {
	t.Parallel()
	siblingStarted := make(chan struct{})
	fake := &fakeTestGo{answer: func(arguments []string) fakeAnswer {
		if isRace(arguments) {
			return fakeAnswer{stream: strings.SplitAfter(streamOf(t, "race.jsonl", racyPackage), "\n")[0],
				announce: siblingStarted, waits: true}
		}
		return fakeAnswer{stream: streamOf(t, "plain.jsonl", emptyPackage, betaPackage, alphaPackage), exit: 1,
			await: siblingStarted}
	}}
	result := runPlan(t, Plan{
		Module:   fixtureModule,
		Packages: []string{alphaPackage, betaPackage, emptyPackage},
		Races:    []RaceToken{{Package: racyPackage}},
		Beside:   true,
	}, fake)
	if result.exit != 1 || result.stepOutcome() != report.StepFailed {
		t.Errorf("the run exited %d with its step %s, want 1 and Failed", result.exit, result.stepOutcome())
	}
	notes := fake.notes()
	if !slices.Contains(notes, "stopped test -json -race "+racyPackage) {
		t.Errorf("the race run wasn't stopped by the red: %q", notes)
	}
	expectEqual(t, "the units", result.units(), []string{
		alphaPackage + " Skipped",
		betaPackage + " Failed",
		emptyPackage + " Skipped",
		racyPackage + " -race Skipped",
	})
	failures := result.failures()
	saidFailures := []string{}
	for _, failure := range failures {
		saidFailures = append(saidFailures, said(failure))
	}
	expectEqual(t, "the Failures", saidFailures, []string{
		betaPackage + " | TestHalf | TestHalf failed in " + betaPackage + " | go test -run '^TestHalf$' ./beta",
		betaPackage + " | TestHalfOfNothing/two | TestHalfOfNothing/two failed in " + betaPackage +
			" | go test -run '^TestHalfOfNothing$/^two$' ./beta",
	})
	if len(failures) == 2 {
		expectEqual(t, "TestHalf's lines", failures[0].Lines, []string{
			"halving ten", "    beta_test.go:11: Half(10) is 3, want 5", "--- FAIL: TestHalf (0.00s)",
		})
	}
	if want := betaPackage + " failed: TestHalf, TestHalfOfNothing/two"; result.ran.Red != want {
		t.Errorf("the red reads %q, want %q", result.ran.Red, want)
	}
	// Only beta's tests are counted: alpha's ended in the stream after the red, and the race run never reported.
	expectEqual(t, "the counts", result.counts(), testCounts(2, 3, 0, 0))
	var red stoppedAtRed
	if !errors.As(result.err, &red) {
		t.Errorf("RunTests answered %v, not the red", result.err)
	}
}

// TestInSeriesARedStopsTheJobsAfterItBeforeTheyStart runs the jobs one after another: beta's red in the plain tests
// stops the race run before it starts, so go is never asked for it, and its unit is Skipped.
func TestInSeriesARedStopsTheJobsAfterItBeforeTheyStart(t *testing.T) {
	t.Parallel()
	fake := &fakeTestGo{answer: func(arguments []string) fakeAnswer {
		if isRace(arguments) {
			return fakeAnswer{stream: streamOf(t, "race.jsonl", racyPackage), exit: 1}
		}
		return fakeAnswer{stream: streamOf(t, "plain.jsonl", alphaPackage, betaPackage), exit: 1}
	}}
	result := runPlan(t, Plan{
		Module:   fixtureModule,
		Packages: []string{alphaPackage, betaPackage},
		Races:    []RaceToken{{Package: racyPackage}},
	}, fake)
	expectEqual(t, "the go tests", fake.notes(), []string{
		"start test -json " + alphaPackage + " " + betaPackage,
		"ended test -json " + alphaPackage + " " + betaPackage,
	})
	expectEqual(t, "the units", result.units(), []string{
		alphaPackage + " Passed",
		betaPackage + " Failed",
		racyPackage + " -race Skipped",
	})
	if result.exit != 1 || len(result.failures()) != 2 {
		t.Errorf("the run exited %d with %d Failures, want 1 and beta's 2", result.exit, len(result.failures()))
	}
}

// runnerCacheProgram is the `GOCACHEPROG` a runner hands every job, a program answering Go's cache from a snapshot of
// what integrated runs kept.
const runnerCacheProgram = "/runner/cache-program"

// fakeTestCache is Go's test cache as a fake go keeps it: the packages whose verdict each cache holds, by the
// `GOCACHEPROG` a go test was handed, empty for the go command's own cache. A go test without -count=1 replays each
// package its cache holds and keeps the verdict of each it runs; one with -count=1 runs every package and keeps none,
// as go does.
type fakeTestCache struct {
	mutex sync.Mutex
	kept  map[string]map[string]bool
}

// cacheProgramOf is the `GOCACHEPROG` a go test was handed, empty when it was handed none or an empty one, which go
// reads alike, and whether it was set.
func cacheProgramOf(command steward.ToolCommand) (string, bool) {
	for _, variable := range command.Variables {
		if program, found := strings.CutPrefix(variable, "GOCACHEPROG="); found {
			return program, true
		}
	}
	return "", false
}

// answer is a go test of the fixture's packages through the cache: each replayed from cached.jsonl when its cache
// holds it, run from plain.jsonl when it doesn't.
func (cache *fakeTestCache) answer(t *testing.T, command steward.ToolCommand) fakeAnswer {
	cache.mutex.Lock()
	defer cache.mutex.Unlock()
	program, _ := cacheProgramOf(command)
	if cache.kept[program] == nil {
		cache.kept[program] = map[string]bool{}
	}
	countOnce := slices.Contains(command.Arguments, "-count=1")
	stream := ""
	for _, argument := range command.Arguments {
		if !strings.HasPrefix(argument, fixtureModule) {
			continue
		}
		if !countOnce && cache.kept[program][argument] {
			stream += streamOf(t, "cached.jsonl", argument)
			continue
		}
		stream += streamOf(t, "plain.jsonl", argument)
		if !countOnce {
			cache.kept[program][argument] = true
		}
	}
	return fakeAnswer{stream: stream}
}

// TestReplayNoneRunsCold runs alpha twice through one Go test cache, the runner handing every job its cache program.
// Under STEWARD_REPLAY Kept the second run replays the first's verdict, counting the two tests its kept run passed as
// replayed and none as passed, and go is handed the environment as given: the runner's program, or the plan's own over
// it. Under None every unit runs both times, its tests counted as they ran, though the runner's program
// already holds alpha's verdict from an integrated run: every go test is given -count=1 and an empty `GOCACHEPROG`,
// over the runner's program and the plan's, and in place of the plan's unset, which steward.Tool would refuse beside a
// set. The plan RunTests was handed is left as it was.
func TestReplayNoneRunsCold(t *testing.T) {
	t.Parallel()
	for _, given := range []struct {
		name        string
		replay      string
		variables   map[string]string
		unset       []string
		landed      bool
		units       []string
		wantCount   bool
		wantProgram string
	}{
		{"Kept replays the second run", "Kept", nil, nil, false, []string{"Passed", "Replayed"}, false,
			runnerCacheProgram},
		{"Kept hands go the plan's program", "Kept", map[string]string{"GOCACHEPROG": "/project/program"}, nil, false,
			[]string{"Passed", "Replayed"}, false, "/project/program"},
		{"None runs every unit", "None", nil, nil, true, []string{"Passed", "Passed"}, true, ""},
		{"None empties the plan's program", "None", map[string]string{"GOCACHEPROG": "/project/program"}, nil, true,
			[]string{"Passed", "Passed"}, true, ""},
		{"None sets what the plan unsets", "None", nil, []string{"GOCACHEPROG"}, true, []string{"Passed", "Passed"},
			true, ""},
	} {
		t.Run(given.name, func(t *testing.T) {
			t.Parallel()
			cache := &fakeTestCache{kept: map[string]map[string]bool{runnerCacheProgram: {alphaPackage: given.landed}}}
			plan := Plan{Packages: []string{alphaPackage}, Variables: given.variables, Unset: given.unset}
			handed := fmt.Sprint(plan.Variables, plan.Unset)
			for run, wantOutcome := range given.units {
				fake := &fakeTestGo{answerCommand: func(command steward.ToolCommand) fakeAnswer {
					return cache.answer(t, command)
				}}
				result := runPlanWith(t, plan, fake, planOptions{variables: map[string]string{
					"STEWARD_REPLAY": given.replay, "GOCACHEPROG": runnerCacheProgram}})
				if result.exit != 0 || len(fake.commands) != 1 {
					t.Fatalf("run %d exited %d after %d go tests, want 0 after 1:\n%s", run+1, result.exit,
						len(fake.commands), result.stderr)
				}
				expectEqual(t, fmt.Sprintf("run %d's units", run+1), result.units(),
					[]string{alphaPackage + " " + wantOutcome})
				wantCounts := testCounts(2, 0, 1, 0)
				if wantOutcome == "Replayed" {
					wantCounts = testCounts(0, 0, 0, 2)
				}
				expectEqual(t, fmt.Sprintf("run %d's counts", run+1), result.counts(), wantCounts)
				command := fake.commands[0]
				if counted := slices.Contains(command.Arguments, "-count=1"); counted != given.wantCount {
					t.Errorf("run %d's go test ran with -count=1 %t, want %t: %q", run+1, counted, given.wantCount,
						command.Arguments)
				}
				if program, set := cacheProgramOf(command); !set || program != given.wantProgram {
					t.Errorf("run %d's go test was handed `GOCACHEPROG` %q (set %t), want %q set", run+1, program, set,
						given.wantProgram)
				}
			}
			if after := fmt.Sprint(plan.Variables, plan.Unset); after != handed {
				t.Errorf("RunTests changed the plan it was handed from %s to %s", handed, after)
			}
		})
	}
}

// TestReplayNoneRunsShardsCold runs a sharded package under STEWARD_REPLAY None: its listing and every shard are
// given -count=1 and an empty `GOCACHEPROG` over the runner's program, as a plain run is.
func TestReplayNoneRunsShardsCold(t *testing.T) {
	t.Parallel()
	fake := shardFake(t, map[string]string{pinnedRun: "pinned.jsonl", secondRun: "second.jsonl", thirdRun: "third.jsonl"},
		nil)
	result := runPlanWith(t, Plan{Module: fixtureModule, Packages: []string{manyPackage}, Shards: []ShardRow{manyRow}},
		fake, planOptions{variables: map[string]string{"STEWARD_REPLAY": "None", "GOCACHEPROG": runnerCacheProgram}})
	if result.exit != 0 || len(fake.commands) != 4 {
		t.Fatalf("the run exited %d after %d go tests, want 0 after the listing and 3 shards:\n%s", result.exit,
			len(fake.commands), result.stderr)
	}
	for _, command := range fake.commands {
		program, set := cacheProgramOf(command)
		if !slices.Contains(command.Arguments, "-count=1") || !set || program != "" {
			t.Errorf("%q ran with `GOCACHEPROG` %q (set %t), want -count=1 and it set empty", command.Arguments,
				program, set)
		}
	}
}

// TestAWholeRunReplaysNoTest runs alpha, whose verdict the runner's Go test cache already holds, under each run reason
// with STEWARD_REPLAY Kept. Warm and ReleaseCandidate judge everything whole, so their go test is given -count=1 and
// runs alpha, its tests counted as they ran, while the runner's program still reaches go, since the run keeps what it
// warms. Local and Integrate replay alpha from the cache, its tests counted as replayed.
func TestAWholeRunReplaysNoTest(t *testing.T) {
	t.Parallel()
	for _, given := range []struct {
		runReason report.RunReason
		countOnce bool
	}{
		{report.RunReasonWarm, true},
		{report.RunReasonReleaseCandidate, true},
		{report.RunReasonLocal, false},
		{report.RunReasonIntegrate, false},
	} {
		t.Run(string(given.runReason), func(t *testing.T) {
			t.Parallel()
			cache := &fakeTestCache{kept: map[string]map[string]bool{runnerCacheProgram: {alphaPackage: true}}}
			fake := &fakeTestGo{answerCommand: func(command steward.ToolCommand) fakeAnswer {
				return cache.answer(t, command)
			}}
			result := runPlanWith(t, Plan{Packages: []string{alphaPackage}}, fake, planOptions{variables: map[string]string{
				"STEWARD_RUN_REASON": string(given.runReason), "STEWARD_REPLAY": "Kept",
				"GOCACHEPROG": runnerCacheProgram}})
			if result.exit != 0 || len(fake.commands) != 1 {
				t.Fatalf("the run exited %d after %d go tests, want 0 after 1:\n%s", result.exit, len(fake.commands),
					result.stderr)
			}
			command := fake.commands[0]
			if counted := slices.Contains(command.Arguments, "-count=1"); counted != given.countOnce {
				t.Errorf("the go test ran with -count=1 %t, want %t: %q", counted, given.countOnce, command.Arguments)
			}
			if program, set := cacheProgramOf(command); !set || program != runnerCacheProgram {
				t.Errorf("the go test was handed `GOCACHEPROG` %q (set %t), want the runner's", program, set)
			}
			wantUnit, wantCounts := alphaPackage+" Replayed", testCounts(0, 0, 0, 2)
			if given.countOnce {
				wantUnit, wantCounts = alphaPackage+" Passed", testCounts(2, 0, 1, 0)
			}
			expectEqual(t, "the units", result.units(), []string{wantUnit})
			expectEqual(t, "the counts", result.counts(), wantCounts)
		})
	}
}

// noTestsToRun is what go test -json prints of fixture's noTests, a package with test files none of which a -run
// selected: it ran its binary, which ran no test, and passed.
const noTestsToRun = `{"Action":"start","Package":"example.com/fixture/notests"}` + "\n" +
	`{"Action":"output","Package":"example.com/fixture/notests","Output":"ok  \texample.com/fixture/notests\t0.1s ` +
	`[no tests to run]\n"}` + "\n" +
	`{"Action":"pass","Package":"example.com/fixture/notests","Elapsed":0.1}` + "\n"

// TestAStepWhoseEveryTestReplayedEndsReplayed runs packages whose results Go's test cache replays beside packages that
// ran. A step whose every package replayed, or replayed beside one with no test files, which counts as neither, ends
// Replayed and names no run it replayed from, since Go's test cache names none. One package that ran, though another
// replayed, ends the step Passed: a race run that ran its tests, or a package that passed running no test, which still
// ran its binary. A step of no test files alone passes, as a step that ran no test does.
func TestAStepWhoseEveryTestReplayedEndsReplayed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		plan    Plan
		stream  func(arguments []string) string
		outcome report.StepOutcome
		counts  []string
	}{
		{"every package replayed", Plan{Packages: []string{alphaPackage}},
			func([]string) string { return streamOf(t, "cached.jsonl", alphaPackage) },
			report.StepReplayed, testCounts(0, 0, 0, 2)},
		{"a replay beside no test files", Plan{Packages: []string{alphaPackage, emptyPackage}},
			func([]string) string {
				return streamOf(t, "cached.jsonl", alphaPackage) + streamOf(t, "plain.jsonl", emptyPackage)
			},
			report.StepReplayed, testCounts(0, 0, 0, 2)},
		{"a race run that ran", Plan{Packages: []string{alphaPackage}, Races: []RaceToken{{Package: alphaPackage}}},
			func(arguments []string) string {
				if isRace(arguments) {
					return streamOf(t, "plain.jsonl", alphaPackage)
				}
				return streamOf(t, "cached.jsonl", alphaPackage)
			},
			report.StepPassed, testCounts(2, 0, 1, 2)},
		{"a package that ran no test", Plan{Packages: []string{alphaPackage, fixtureModule + "/notests"}},
			func([]string) string { return streamOf(t, "cached.jsonl", alphaPackage) + noTestsToRun },
			report.StepPassed, testCounts(0, 0, 0, 2)},
		{"no test files alone", Plan{Packages: []string{emptyPackage}},
			func([]string) string { return streamOf(t, "plain.jsonl", emptyPackage) },
			report.StepPassed, testCounts(0, 0, 0, 0)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := &fakeTestGo{answer: func(arguments []string) fakeAnswer {
				return fakeAnswer{stream: row.stream(arguments)}
			}}
			result := runPlan(t, row.plan, fake)
			if result.exit != 0 || result.stepOutcome() != row.outcome {
				t.Errorf("the run exited %d with its step %s, want 0 and %s:\n%s", result.exit, result.stepOutcome(),
					row.outcome, result.stderr)
			}
			if replayed := errors.Is(result.err, steward.Replayed()); replayed != (row.outcome == report.StepReplayed) {
				t.Errorf("RunTests answered %v, Replayed %t, want it %t", result.err, replayed,
					row.outcome == report.StepReplayed)
			}
			expectEqual(t, "the counts", result.counts(), row.counts)
			for _, read := range result.report.Objects {
				if ended, isEnded := read.Object.(report.StepEnded); isEnded && ended.ReplayedFrom != nil {
					t.Errorf("the step names the run %+v it replayed from, which Go's test cache never says",
						*ended.ReplayedFrom)
				}
			}
		})
	}
}

// TestTheFirstPassRunsBeforeTheRest runs the package First names, its plain run and its race run side by side, and
// only once both have ended the rest, which leaves it out. The runs come back in the plan's order, the race run's
// marked.
func TestTheFirstPassRunsBeforeTheRest(t *testing.T) {
	t.Parallel()
	fake := &fakeTestGo{answer: func(arguments []string) fakeAnswer {
		packages := []string{}
		for _, argument := range arguments {
			if strings.HasPrefix(argument, fixtureModule) {
				packages = append(packages, argument)
			}
		}
		return fakeAnswer{stream: streamOf(t, "plain.jsonl", packages...)}
	}}
	result := runPlan(t, Plan{
		Packages:  []string{emptyPackage, alphaPackage},
		Races:     []RaceToken{{Package: alphaPackage}},
		First:     []string{alphaPackage},
		Beside:    true,
		CountOnce: true,
	}, fake)
	notes := fake.notes()
	rest := slices.Index(notes, "start test -json -count=1 "+emptyPackage)
	for _, first := range []string{"test -json -count=1 " + alphaPackage, "test -json -count=1 -race " + alphaPackage} {
		if ended := slices.Index(notes, "ended "+first); ended < 0 || rest < 0 || ended > rest {
			t.Errorf("the first pass's %q didn't end before the rest started: %q", first, notes)
		}
	}
	if len(notes) != 6 {
		t.Errorf("go was asked for other go tests than the two passes': %q", notes)
	}
	expectEqual(t, "the units", result.units(), []string{
		alphaPackage + " -race Passed",
		alphaPackage + " Passed",
		emptyPackage + " Skipped",
	})
	races := []bool{}
	for _, run := range result.ran.Runs {
		races = append(races, run.Race)
	}
	if !slices.Equal(races, []bool{false, true, false}) || result.exit != 0 {
		t.Errorf("the runs are marked race %v and the run exited %d, want [false true false] and 0", races,
			result.exit)
	}
}

// TestARaceRunsUnitsAndRerunCarryRace runs a race token with a run: its unit is named by the package, -race and the
// run, apart from the plain unit, its go test carries both, and its Failure's rerun carries -race, says the race
// report the test failed on, and runs in the plan's directory.
func TestARaceRunsUnitsAndRerunCarryRace(t *testing.T) {
	t.Parallel()
	fake := &fakeTestGo{answer: func([]string) fakeAnswer {
		return fakeAnswer{stream: streamOf(t, "race.jsonl", racyPackage), exit: 1}
	}}
	result := runPlan(t, Plan{
		Directory: "module",
		Module:    fixtureModule,
		Races:     []RaceToken{ParseRaceToken(racyPackage + "@^TestCounterAtOnce$")},
		Timeout:   30 * time.Minute,
	}, fake)
	expectEqual(t, "the go tests", fake.notes(), []string{
		"start test -json -timeout 30m -race -run ^TestCounterAtOnce$ " + racyPackage,
		"ended test -json -timeout 30m -race -run ^TestCounterAtOnce$ " + racyPackage,
	})
	expectEqual(t, "the units", result.units(), []string{racyPackage + " -race -run ^TestCounterAtOnce$ Failed"})
	failures := result.failures()
	if len(failures) != 1 {
		t.Fatalf("the run wrote %d Failures, want 1", len(failures))
	}
	if want := racyPackage + " -race -run ^TestCounterAtOnce$ | TestCounterAtOnce | TestCounterAtOnce failed in " +
		racyPackage + " -race -run ^TestCounterAtOnce$ (the race detector reported a race in it) | " +
		"go -C module test -race -run '^TestCounterAtOnce$' ./racy"; said(failures[0]) != want {
		t.Errorf("the Failure reads\n  %s\nwant\n  %s", said(failures[0]), want)
	}
	if !slices.Contains(failures[0].Lines, "WARNING: DATA RACE") {
		t.Errorf("the Failure's lines hold no race report: %q", failures[0].Lines)
	}
}

// TestEachWayAPackageEndsIsSaid reads each recorded way a package ends, alone in a run: a test binary that didn't
// build, a timeout, a panic, an import path no module holds, a result replayed, and no test files.
func TestEachWayAPackageEndsIsSaid(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		file       string
		importPath string
		exit       int
		unit       string
		failure    string
		line       string
	}{
		{"a build", "broken.jsonl", fixtureModule + "/broken", 1, "Failed",
			fixtureModule + "/broken | - | " + fixtureModule + "/broken didn't build: " + fixtureModule +
				"/broken [" + fixtureModule + "/broken.test] | go test ./broken",
			"broken/broken_test.go:6:6: declared and not used: unused"},
		{"a timeout", "timeout.jsonl", fixtureModule + "/slow", 1, "Failed",
			fixtureModule + "/slow | - | " + fixtureModule + "/slow timed out: panic: test timed out after 2s, " +
				"running TestSlow (2s) | go test ./slow",
			"\texample.com/fixture/slow/slow_test.go:8 +0x28"},
		{"a panic", "panics.jsonl", fixtureModule + "/panics", 1, "Failed",
			fixtureModule + "/panics | TestPanics | TestPanics failed in " + fixtureModule + "/panics | " +
				"go test -run '^TestPanics$' ./panics",
			"panic: assignment to entry in nil map [recovered, repanicked]"},
		{"no module", "missing.jsonl", fixtureModule + "/nothere", 1, "Failed",
			fixtureModule + "/nothere | - | " + fixtureModule + "/nothere didn't build: " + fixtureModule +
				"/nothere | go test ./nothere",
			"no required module provides package example.com/fixture/nothere; to add it:"},
		{"a replay", "cached.jsonl", alphaPackage, 0, "Replayed", "", ""},
		{"no test files", "plain.jsonl", emptyPackage, 0, "Skipped", "", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := &fakeTestGo{answer: func([]string) fakeAnswer {
				return fakeAnswer{stream: streamOf(t, row.file, row.importPath), exit: row.exit}
			}}
			result := runPlan(t, Plan{Module: fixtureModule, Packages: []string{row.importPath}}, fake)
			expectEqual(t, "the units", result.units(), []string{row.importPath + " " + row.unit})
			saidFailures := []string{}
			for _, failure := range result.failures() {
				saidFailures = append(saidFailures, said(failure))
			}
			if row.failure == "" {
				expectEqual(t, "the Failures", saidFailures, []string{})
				return
			}
			expectEqual(t, "the Failures", saidFailures, []string{row.failure})
			if failures := result.failures(); len(failures) == 1 && !slices.Contains(failures[0].Lines, row.line) {
				t.Errorf("the Failure's lines don't hold %q: %q", row.line, failures[0].Lines)
			}
		})
	}
}

// TestAProcessThatDiesSaysHow reads each recorded way a test's process dies without failing the test it was running:
// go gives what it printed to that test, which never ends, so the Failure names the tests running then and the line
// the process died with, and holds the process's own words. A test paused for its parallel turn wasn't running, and one waiting on its subtest isn't named
// beside it. A test that failed first keeps its own Failure, and a test that only printed a panic's words and passed
// says nothing of its package.
func TestAProcessThatDiesSaysHow(t *testing.T) {
	t.Parallel()
	outside := func(name string, while string, crashed string) string {
		importPath := fixtureModule + "/" + name
		return importPath + " | - | " + importPath + " failed outside any test, in its process, while " + while + " was running" + crashed + " | go test ./" + name
	}
	fails := func(name string, test string) string {
		importPath := fixtureModule + "/" + name
		return importPath + " | " + test + " | " + test + " failed in " + importPath + " | go test -run '^" + test + "$' ./" + name
	}
	for _, row := range []struct {
		name     string
		failures []string
		// lines are the last Failure's.
		lines []string
	}{
		{"goroutine", []string{outside("goroutine", "TestStartsOne/inner", ": panic: lost in a goroutine")}, []string{
			"panic: lost in a goroutine",
			"",
			"goroutine 8 [running]:",
			"example.com/fixture/goroutine.TestStartsOne.func1.1()",
			"\texample.com/fixture/goroutine/goroutine_test.go:13 +0x2c",
			"created by example.com/fixture/goroutine.TestStartsOne.func1 in goroutine 7",
			"\texample.com/fixture/goroutine/goroutine_test.go:13 +0x4c",
			"FAIL\texample.com/fixture/goroutine\t0.123s",
		}},
		{"exits", []string{outside("exits", "TestExits", "")}, []string{
			"no configuration, so leaving",
			"FAIL\texample.com/fixture/exits\t0.150s",
		}},
		{"concurrent", []string{outside("concurrent", "TestWritesAtOnce", ": fatal error: concurrent map writes")}, []string{
			"fatal error: concurrent map writes",
			"",
			"goroutine 7 [running]:",
			"internal/runtime/maps.fatal({0x102addc3c?, 0x0?})",
			"\truntime/panic.go:1197 +0x20",
			"example.com/fixture/concurrent.TestWritesAtOnce.func1()",
			"\texample.com/fixture/concurrent/concurrent_test.go:10 +0x30",
			"created by example.com/fixture/concurrent.TestWritesAtOnce in goroutine 5",
			"\texample.com/fixture/concurrent/concurrent_test.go:8 +0x30",
			"FAIL\texample.com/fixture/concurrent\t0.184s",
		}},
		{"beside", []string{fails("beside", "TestFailsFirst"), outside("beside", "TestStartsOne", ": panic: lost in a goroutine")}, []string{
			"panic: lost in a goroutine",
			"",
			"goroutine 7 [running]:",
			"example.com/fixture/beside.TestStartsOne.func1()",
			"\texample.com/fixture/beside/beside_test.go:11 +0x2c",
			"created by example.com/fixture/beside.TestStartsOne in goroutine 6",
			"\texample.com/fixture/beside/beside_test.go:11 +0x24",
			"FAIL\texample.com/fixture/beside\t0.145s",
		}},
		{"prints", []string{fails("prints", "TestFails")}, []string{
			"    prints_test.go:10: one is not two",
			"--- FAIL: TestFails (0.00s)",
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			failures := failuresOf(t, streamOf(t, "deaths.jsonl", fixtureModule+"/"+row.name), fixtureModule+"/"+row.name)
			saidFailures := []string{}
			for _, failure := range failures {
				saidFailures = append(saidFailures, said(failure))
			}
			expectEqual(t, "the Failures", saidFailures, row.failures)
			if len(failures) > 0 {
				expectEqual(t, "the last Failure's lines", failures[len(failures)-1].Lines, row.lines)
			}
		})
	}
}

// failuresOf are the Failures of a run of one package whose go test prints stream and exits 1.
func failuresOf(t *testing.T, stream string, importPath string) []report.Failure {
	t.Helper()
	fake := &fakeTestGo{answer: func([]string) fakeAnswer { return fakeAnswer{stream: stream, exit: 1} }}
	return runPlan(t, Plan{Module: fixtureModule, Packages: []string{importPath}}, fake).failures()
}

// TestALongDeathKeepsItsStart reads two deaths longer than a Failure holds. The first lines say what happened and where,
// so they are the ones kept: a panic followed by a hundred lines of stack keeps its first, and says how many were cut.
// And one the race detector reported on first keeps the start of both, the death and the race.
func TestALongDeathKeepsItsStart(t *testing.T) {
	t.Parallel()
	const importPath = fixtureModule + "/goroutine"
	stream := streamOf(t, "deaths.jsonl", importPath)
	stack := ""
	for index := range 100 {
		stack += fmt.Sprintf(`{"Action":"output","Package":%q,"Test":"TestStartsOne/inner","Output":"\tframe %d\n"}`+"\n", importPath, index)
	}
	end := strings.Index(stream, `"Output":"FAIL`)
	end = strings.LastIndex(stream[:end], "\n") + 1
	long := failuresOf(t, stream[:end]+stack+stream[end:], importPath)
	if len(long) != 1 || len(long[0].Lines) != 30 || long[0].Lines[0] != "panic: lost in a goroutine" ||
		long[0].Lines[28] != "\tframe 21" || long[0].Lines[29] != "[the last 79 lines cut, from 108]" {
		t.Errorf("the long panic's Failures are %+v, want one that keeps its first 29 lines and says 79 of 108 were cut", long)
	}

	raced := failuresOf(t, streamOf(t, "deaths-race.jsonl", fixtureModule+"/concurrent"), fixtureModule+"/concurrent")
	if len(raced) != 1 || len(raced[0].Lines) > 30 || raced[0].Lines[0] != "fatal error: concurrent map writes" ||
		!strings.HasSuffix(raced[0].Message, "while TestWritesAtOnce was running: fatal error: concurrent map writes (the race detector reported 2 races in it)") {
		t.Fatalf("the raced death's Failures are %+v, want one opening with the fatal error and saying its races", raced)
	}
	for _, want := range []string{"example.com/fixture/concurrent.TestWritesAtOnce.func1()", "WARNING: DATA RACE",
		"      example.com/fixture/concurrent/concurrent_test.go:10 +0x38"} {
		if !slices.Contains(raced[0].Lines, want) {
			t.Errorf("the raced death's lines don't hold %q: %q", want, raced[0].Lines)
		}
	}
}

// TestManyRunningTestsAreCounted reads a death while seven parallel tests ran: the Failure names the first five and
// counts the rest.
func TestManyRunningTestsAreCounted(t *testing.T) {
	t.Parallel()
	const importPath = fixtureModule + "/many"
	stream := ""
	for index := range 7 {
		stream += fmt.Sprintf(`{"Action":"run","Package":%q,"Test":"Test%d"}`+"\n", importPath, index)
		stream += fmt.Sprintf(`{"Action":"pause","Package":%q,"Test":"Test%d"}`+"\n", importPath, index)
	}
	for index := range 7 {
		stream += fmt.Sprintf(`{"Action":"cont","Package":%q,"Test":"Test%d"}`+"\n", importPath, index)
	}
	stream += fmt.Sprintf(`{"Action":"fail","Package":%q,"Elapsed":1}`+"\n", importPath)
	failures := failuresOf(t, stream, importPath)
	if len(failures) != 1 || !strings.HasSuffix(failures[0].Message, "in its process, while Test0, Test1, Test2, Test3, Test4 and 2 more were running") {
		t.Errorf("the Failures are %+v, want one naming five of the seven tests running and counting two more", failures)
	}
}

// TestTheStepCountsItsTests reads the four standard counts each run writes, once, as RunTests ends: every test that
// passed, failed or was skipped, a subtest and the test holding it each one; of a package replayed from Go's test
// cache, which ran none, each test its kept run passed as replayed, a subtest and the test holding it each one, and its
// skip as nothing; a race run's beside the plain run's, since the step ran them again; every shard's of a sharded
// package, examples among them; and four zeros for a run of no test and for a plan that doesn't read.
func TestTheStepCountsItsTests(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		plan   Plan
		file   string
		counts []string
	}{
		{"a pass, a subtest and a skip", Plan{Packages: []string{alphaPackage, emptyPackage}}, "plain.jsonl",
			testCounts(2, 0, 1, 0)},
		{"failures in a test and a subtest", Plan{Packages: []string{betaPackage}}, "plain.jsonl",
			testCounts(2, 3, 0, 0)},
		{"a replay", Plan{Packages: []string{alphaPackage}}, "cached.jsonl", testCounts(0, 0, 0, 2)},
		{"a race run beside the plain run", Plan{Packages: []string{alphaPackage},
			Races: []RaceToken{{Package: alphaPackage}}}, "plain.jsonl", testCounts(4, 0, 2, 0)},
		{"no test files", Plan{Packages: []string{emptyPackage}}, "plain.jsonl", testCounts(0, 0, 0, 0)},
		{"a plan that doesn't read", Plan{Races: []RaceToken{ParseRaceToken("@run")}}, "plain.jsonl",
			testCounts(0, 0, 0, 0)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := &fakeTestGo{answer: func(arguments []string) fakeAnswer {
				packages := []string{}
				for _, argument := range arguments {
					if strings.HasPrefix(argument, fixtureModule) {
						packages = append(packages, argument)
					}
				}
				exit := 0
				if slices.Contains(packages, betaPackage) {
					exit = 1
				}
				return fakeAnswer{stream: streamOf(t, row.file, packages...), exit: exit}
			}}
			result := runPlan(t, row.plan, fake)
			expectEqual(t, "the counts", result.counts(), row.counts)
			got := testCounts(result.ran.Passed, result.ran.Failed, result.ran.Skipped, result.ran.Replayed)
			if !slices.Equal(got, row.counts) {
				t.Errorf("RunTests answered the counts %q, want %q", got, row.counts)
			}
		})
	}
	t.Run("a sharded package", func(t *testing.T) {
		t.Parallel()
		fake := shardFake(t, map[string]string{pinnedRun: "pinned.jsonl", secondRun: "second.jsonl",
			thirdRun: "third.jsonl"}, nil)
		result := runPlan(t, Plan{Module: fixtureModule, Packages: []string{manyPackage}, Shards: []ShardRow{manyRow}},
			fake)
		expectEqual(t, "the counts", result.counts(), testCounts(7, 0, 0, 0))
	})
}

// TestAGoTestThatFailsUnsaidIsARed fails a go test that ended without a result for a package it was handed, or exited
// with another code than 0 when every package it tested passed, in go's own words, and stops the run there. A package
// unreported is Skipped saying its go test ended without reporting it, since it is the red itself, and the race run the
// red stopped says the run stopped at its first failure.
func TestAGoTestThatFailsUnsaidIsARed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		stream  string
		message string
		skipped []string
	}{
		{"a package unreported", "", "the tests run's go test ended without a result for " + alphaPackage, []string{
			alphaPackage + ": " + NotRunGoTestUnreported, racyPackage + " -race: " + NotRunAtFirstFailure,
		}},
		{"an exit unexplained", "alpha", "the tests run's go test exited 2, and no package it tested said it failed",
			[]string{racyPackage + " -race: " + NotRunAtFirstFailure}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := &fakeTestGo{answer: func(arguments []string) fakeAnswer {
				if isRace(arguments) {
					return fakeAnswer{stream: streamOf(t, "race.jsonl", racyPackage), exit: 1}
				}
				stream := ""
				if row.stream != "" {
					stream = streamOf(t, "plain.jsonl", alphaPackage)
				}
				return fakeAnswer{stream: stream, exit: 2, standardError: "go: something went wrong\n"}
			}}
			result := runPlan(t, Plan{Packages: []string{alphaPackage}, Races: []RaceToken{{Package: racyPackage}}},
				fake)
			failures := result.failures()
			if len(failures) != 1 || failures[0].Message != row.message ||
				!slices.Contains(failures[0].Lines, "go: something went wrong") {
				t.Fatalf("the Failures are %+v, want one saying %q in go's words", failures, row.message)
			}
			if rerun := failures[0].Rerun; rerun == nil || *rerun != "go test -json "+alphaPackage {
				t.Errorf("the Failure's rerun is %v", rerun)
			}
			if len(fake.notes()) != 2 {
				t.Errorf("the red didn't stop the race run before it started: %q", fake.notes())
			}
			expectEqual(t, "the Skipped units", result.skippedReasons(), row.skipped)
		})
	}
}

// TestAUnitGetsTheWhyOfItsOwnRunAndPackage writes the units of a run in series, alpha passing and beta failing in
// one go test, with a RerunReport naming every package as rerun in every run: each unit that ran gets the Why of its
// own run and package, and racy's race run, which beta's red stopped before it started, is Skipped with none.
func TestAUnitGetsTheWhyOfItsOwnRunAndPackage(t *testing.T) {
	t.Parallel()
	fake := &fakeTestGo{answer: func(arguments []string) fakeAnswer {
		if isRace(arguments) {
			return fakeAnswer{stream: streamOf(t, "race.jsonl", racyPackage), exit: 1}
		}
		return fakeAnswer{stream: streamOf(t, "plain.jsonl", alphaPackage, betaPackage), exit: 1}
	}}
	result := runPlanWith(t, Plan{
		Module:   fixtureModule,
		Packages: []string{alphaPackage, betaPackage},
		Races:    []RaceToken{{Package: racyPackage}},
	}, fake, planOptions{explain: everyRunExplained})
	expectEqual(t, "the units and their whys", result.whys(), []string{
		alphaPackage + " Passed | run 0 of " + alphaPackage,
		betaPackage + " Failed | run 0 of " + betaPackage,
		racyPackage + " -race Skipped | -",
	})
	runs := []string{}
	for _, unit := range result.ran.Units {
		runs = append(runs, fmt.Sprintf("%s %d %s", unit.Unit.Name, unit.Run, unit.Package))
	}
	expectEqual(t, "the units' runs and packages", runs, []string{
		alphaPackage + " 0 " + alphaPackage,
		betaPackage + " 0 " + betaPackage,
		racyPackage + " -race -1 " + racyPackage,
	})
}

// TestAUnitGetsNoWhyFromAnotherGoTest runs alpha, then alpha's race run, each go test naming its work directory, and
// hands WriteUnits a RerunReport whose reruns name the runs in the other order: neither unit takes the other go test's
// Why. With the runs in their own order each takes its own.
func TestAUnitGetsNoWhyFromAnotherGoTest(t *testing.T) {
	t.Parallel()
	fake := &fakeTestGo{answer: func(arguments []string) fakeAnswer {
		work := "/tmp/go-build-plain"
		if isRace(arguments) {
			work = "/tmp/go-build-race"
		}
		return fakeAnswer{stream: workLine(work) + streamOf(t, "plain.jsonl", alphaPackage)}
	}}
	plan := Plan{Module: fixtureModule, Packages: []string{alphaPackage}, Races: []RaceToken{{Package: alphaPackage}}}
	explained := func(swapped bool) func(ran TestsRan) *RerunReport {
		return func(ran TestsRan) *RerunReport {
			rerunReport := &RerunReport{}
			for index, run := range ran.Runs {
				if swapped {
					run = ran.Runs[len(ran.Runs)-1-index]
				}
				rerunReport.Reruns = append(rerunReport.Reruns, Rerun{Run: index, Work: run.Work, Package: alphaPackage,
					Cause: "explained by " + run.Work})
			}
			return rerunReport
		}
	}
	swapped := runPlanWith(t, plan, fake, planOptions{explain: explained(true)})
	expectEqual(t, "the units and their whys with the runs swapped", swapped.whys(), []string{
		alphaPackage + " -race Passed | -",
		alphaPackage + " Passed | -",
	})
	own := runPlanWith(t, plan, fake, planOptions{explain: explained(false)})
	expectEqual(t, "the units and their whys with the runs in order", own.whys(), []string{
		alphaPackage + " -race Passed | explained by go-build-race",
		alphaPackage + " Passed | explained by go-build-plain",
	})
}

// TestUnitsAreWrittenOnceAndOnlyByWriteUnits runs alpha and empty, then alpha's race run, in series. No package is
// said on the step's standard output as it reports; the units that ran are said among the slowest as the run ends, and
// empty, which ran nothing, isn't. No unit is in the report until WriteUnits writes them, after RunTests answered. A second WriteUnits writes nothing and says why, and with no
// RerunReport no unit has a Why.
func TestUnitsAreWrittenOnceAndOnlyByWriteUnits(t *testing.T) {
	t.Parallel()
	output := &lockedBuffer{}
	var raceStarted string
	fake := &fakeTestGo{answer: func(arguments []string) fakeAnswer {
		if isRace(arguments) {
			raceStarted = output.String()
		}
		packages := []string{}
		for _, argument := range arguments {
			if strings.HasPrefix(argument, fixtureModule) {
				packages = append(packages, argument)
			}
		}
		return fakeAnswer{stream: streamOf(t, "plain.jsonl", packages...)}
	}}
	result := runPlanWith(t, Plan{
		Packages: []string{alphaPackage, emptyPackage},
		Races:    []RaceToken{{Package: alphaPackage}},
	}, fake, planOptions{output: output})
	// A passing package is said nowhere as it reports; the step says its units that ran, the slowest first, as it ends.
	if strings.Contains(raceStarted, alphaPackage) || strings.Contains(raceStarted, emptyPackage) {
		t.Errorf("the standard output said a package before the race run started:\n%s", raceStarted)
	}
	for _, line := range []string{"s " + alphaPackage + " -race\n", "s " + alphaPackage + "\n"} {
		if !strings.Contains(result.beforeUnits, line) {
			t.Errorf("the step's end didn't say %q before RunTests answered:\n%s", line, result.beforeUnits)
		}
	}
	if strings.Contains(result.beforeUnits, emptyPackage) {
		t.Errorf("the step's end says %s, which ran nothing:\n%s", emptyPackage, result.beforeUnits)
	}
	// The objects RunTests' step wrote before WriteUnits are the frames its standard output held then.
	writtenBefore := 0
	for line := range strings.SplitSeq(result.beforeUnits, "\n") {
		fields := strings.Fields(line)
		if len(fields) > 1 && fields[0] == "steward-report:" {
			if number, numberError := strconv.Atoi(fields[1]); numberError == nil {
				writtenBefore = max(writtenBefore, number)
			}
		}
	}
	units := 0
	for _, read := range result.report.Objects {
		if _, isUnit := read.Object.(report.UnitEnded); isUnit {
			units++
			if read.Number <= writtenBefore {
				t.Errorf("unit %d of the report was written before WriteUnits, by the %d objects before it", read.Number,
					writtenBefore)
			}
		}
	}
	if writtenBefore == 0 || units != len(result.ran.Units) || units != 3 {
		t.Errorf("the report holds %d units after %d objects, want the 3 RunTests held after at least one", units,
			writtenBefore)
	}
	if !errors.Is(result.writtenAgain, ErrUnitsWritten) {
		t.Errorf("the second WriteUnits answered %v, want ErrUnitsWritten", result.writtenAgain)
	}
	expectEqual(t, "the units and their whys", result.whys(), []string{
		alphaPackage + " -race Passed | -",
		alphaPackage + " Passed | -",
		emptyPackage + " Skipped | -",
	})
}

// TestThePlanOrdersItsPasses sets a plan out: the first pass of the packages and race tokens First names, then the
// rest, each pass its plain run, its whole-package race run and its race runs with a run, every go test with the
// plan's flags before its packages; a package First names that the plan doesn't run is left out.
func TestThePlanOrdersItsPasses(t *testing.T) {
	t.Parallel()
	passes, planError := testPasses(Plan{
		Packages:  []string{"a", "b", "c"},
		Races:     []RaceToken{{Package: "a", Run: "^TestX$"}, {Package: "b"}, {Package: "c", Run: "Y|Z"}, {Package: "c"}},
		First:     []string{"a", "z"},
		Timeout:   90 * time.Second,
		CountOnce: true,
		Flags:     []string{"-work"},
	})
	if planError != nil {
		t.Fatal(planError)
	}
	ordered := []string{}
	for index, pass := range passes {
		for _, job := range pass {
			for _, invocation := range job.invocations {
				ordered = append(ordered, fmt.Sprintf("%d %s: %s", index, job.name, strings.Join(invocation.arguments, " ")))
			}
		}
	}
	flags := "test -json -timeout 1m30s -count=1 -work"
	expectEqual(t, "the passes", ordered, []string{
		"0 first tests: " + flags + " a",
		"0 first race runs: " + flags + " -race -run ^TestX$ a",
		"1 tests: " + flags + " b c",
		"1 race: " + flags + " -race b c",
		"1 race runs: " + flags + " -race -run Y|Z c",
	})
	if _, emptyError := testPasses(Plan{Races: []RaceToken{ParseRaceToken("@run")}}); emptyError == nil {
		t.Error("a race token naming no package was taken")
	}
	if token := ParseRaceToken("x/y@^A$|B@c"); token != (RaceToken{Package: "x/y", Run: "^A$|B@c"}) ||
		token.String() != "x/y@^A$|B@c" {
		t.Errorf("the token reads as %+v and writes as %q", token, token.String())
	}
}

// TestEveryGoTestOfAPlanCarriesItsTags runs a plan built with two tags, given out of order, through every kind of go
// test it starts: alpha's plain run, its whole-package race run, a test job over alpha, and manyPackage's listing and
// its three shards. Each is handed the tags once, as the one word -tags=integration,planted, sorted, after its count
// and before the job's own flags, so a test file of the Unit tier, which no tag leaves out, and one of the Integration
// tier both run in every go test verify starts.
func TestEveryGoTestOfAPlanCarriesItsTags(t *testing.T) {
	t.Parallel()
	fake := shardFake(t, map[string]string{pinnedRun: "pinned.jsonl", secondRun: "second.jsonl", thirdRun: "third.jsonl"},
		map[string]fakeAnswer{"": {stream: streamOf(t, "plain.jsonl", alphaPackage)}})
	result := runPlan(t, Plan{
		Module:    fixtureModule,
		Packages:  []string{alphaPackage, manyPackage},
		Races:     []RaceToken{{Package: alphaPackage}},
		Shards:    []ShardRow{manyRow},
		Cores:     4,
		CountOnce: true,
		Tags:      []string{"planted", IntegrationTag},
		Jobs:      []TestJob{{Name: "under exec", Packages: []string{alphaPackage}, Flags: []string{"-exec", "/wrap/run"}}},
	}, fake)
	if result.exit != 0 {
		t.Fatalf("the run exited %d, want 0:\n%s", result.exit, result.stderr)
	}
	if len(fake.commands) != 7 {
		t.Fatalf("the run started %d go tests, want alpha's plain and race runs, the job's, and manyPackage's listing "+
			"and three shards", len(fake.commands))
	}
	for _, command := range fake.commands {
		tagged := slices.DeleteFunc(slices.Clone(command.Arguments), func(word string) bool {
			return !strings.HasPrefix(word, "-tags")
		})
		if !slices.Equal(tagged, []string{"-tags=integration,planted"}) {
			t.Errorf("%q was handed the tags %q, want -tags=integration,planted once", command.Arguments, tagged)
		}
		if wrapped := slices.Index(command.Arguments, "-exec"); wrapped >= 0 &&
			wrapped < slices.Index(command.Arguments, "-tags=integration,planted") {
			t.Errorf("%q was handed the job's flags before the plan's tags", command.Arguments)
		}
	}
}

// TestAFailuresRerunCarriesThePlansTags fails beta in a plan built with the Integration tier's tag: each Failure's
// rerun hands go the tag, so a person's rerun builds the file that holds the test it names, rather than building
// without it, finding no test to run, and passing.
func TestAFailuresRerunCarriesThePlansTags(t *testing.T) {
	t.Parallel()
	fake := &fakeTestGo{answer: func([]string) fakeAnswer {
		return fakeAnswer{stream: streamOf(t, "plain.jsonl", betaPackage), exit: 1}
	}}
	result := runPlan(t, Plan{Module: fixtureModule, Packages: []string{betaPackage}, Tags: []string{IntegrationTag}}, fake)
	expectEqual(t, "the go tests", fake.notes(), []string{
		"start test -json -tags=integration " + betaPackage,
		"ended test -json -tags=integration " + betaPackage,
	})
	failures := result.failures()
	if len(failures) == 0 {
		t.Fatalf("the run wrote no Failure, want beta's")
	}
	for _, failure := range failures {
		if failure.Rerun == nil || !strings.HasPrefix(*failure.Rerun, "go test -tags=integration -run ") {
			t.Errorf("the Failure %q reruns without the plan's tags", said(failure))
		}
	}
}
