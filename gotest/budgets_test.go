package gotest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/system-inc/steward-go/performance"
	"github.com/system-inc/steward-go/report"
	"github.com/system-inc/steward-go/steward"
)

// testBox is the fake box the budget tests run on: a Linux machine of 8 cores whose chip is Test Chip 1, read from
// its /proc/cpuinfo alone, so the report's Machine names it by its chip.
func testBox() steward.MachineReader {
	cpuInfo := ""
	for core := range 8 {
		cpuInfo += fmt.Sprintf("processor\t: %d\nmodel name\t: Test Chip 1\n\n", core)
	}
	return steward.MachineReader{System: "linux", ReadFile: func(path string) ([]byte, error) {
		if path != "/proc/cpuinfo" {
			return nil, errors.New("not on the test box")
		}
		return []byte(cpuInfo), nil
	}}
}

// loadReads is a sampler that answers its reads the box's loads in turn, and the last of them every read after, so a
// run's read before its first go test reads loads[0] and its read after its last reads loads[1]. A nil load reads a
// sample with none, as a sampler that reads busy cores alone does.
func loadReads(loads ...*float64) performance.Sampler {
	var reads atomic.Int64
	return func(context.Context) (performance.Sample, error) {
		return performance.Sample{BusyCores: 8, Seconds: 2, Load: loads[min(int(reads.Add(1)), len(loads))-1]}, nil
	}
}

// steadyLoad is a sampler that reads the box's load as load at every read.
func steadyLoad(load *float64) performance.Sampler {
	return loadReads(load)
}

// suiteLoad is a fake go test whose every go test answers stream, and a sampler of a box at 4 load, half a core,
// before its first go test starts and after its last ends, and at 24, three a core, while one runs, as the suite's own
// load lifts it. A go test holds until a read while it runs, or a fraction of a second, so a judge that read the box
// during the run would read the load.
func suiteLoad(t *testing.T, stream string) (*fakeTestGo, performance.Sampler) {
	t.Helper()
	release := make(chan struct{})
	var released sync.Once
	timer := time.AfterFunc(300*time.Millisecond, func() { released.Do(func() { close(release) }) })
	t.Cleanup(func() { timer.Stop() })
	fake := &fakeTestGo{answer: func([]string) fakeAnswer { return fakeAnswer{stream: stream, await: release} }}
	sampler := func(context.Context) (performance.Sample, error) {
		started, ended := 0, 0
		for _, note := range fake.notes() {
			switch {
			case strings.HasPrefix(note, "start "):
				started++
			case strings.HasPrefix(note, "ended "):
				ended++
			}
		}
		load := 4.0
		if started > ended {
			load = 24
			released.Do(func() { close(release) })
		}
		return performance.Sample{BusyCores: 8, Seconds: 2, Load: &load}, nil
	}
	return fake, sampler
}

// slowed is a recorded stream with the elapsed of one end in it set to seconds: a top-level test's, or the package's
// when test is empty, so a recorded run of a fraction of a second says the time a budget is held to.
func slowed(t *testing.T, stream string, importPath string, test string, seconds float64) string {
	t.Helper()
	lines := []string{}
	found := false
	for line := range strings.SplitSeq(strings.TrimSuffix(stream, "\n"), "\n") {
		event := map[string]any{}
		if json.Unmarshal([]byte(line), &event) != nil {
			lines = append(lines, line)
			continue
		}
		eventTest, _ := event["Test"].(string)
		action, _ := event["Action"].(string)
		if event["Package"] == importPath && eventTest == test && slices.Contains([]string{"pass", "fail", "skip"}, action) {
			event["Elapsed"] = seconds
			found = true
			written, _ := json.Marshal(event)
			line = string(written)
		}
		lines = append(lines, line)
	}
	if !found {
		t.Fatalf("the stream holds no end of %q in %s", test, importPath)
	}
	return strings.Join(lines, "\n") + "\n"
}

// runOnTestBox runs plan on the test box, every go test of it answering stream and exiting exit.
func runOnTestBox(t *testing.T, plan Plan, stream string, exit int) planRan {
	t.Helper()
	fake := &fakeTestGo{answer: func([]string) fakeAnswer { return fakeAnswer{stream: stream, exit: exit} }}
	return runPlanWith(t, plan, fake, planOptions{machine: testBox()})
}

// metrics are the report's Metrics, each its name, its value and its unit, in the order written.
func (result planRan) metrics() []string {
	metrics := []string{}
	for _, read := range result.report.Objects {
		if metric, isMetric := read.Object.(report.Metric); isMetric && metric.Value != nil {
			metrics = append(metrics, fmt.Sprintf("%s %.2f %s", metric.Name, *metric.Value, metric.Unit))
		}
	}
	return metrics
}

// quietRed is the red of alpha past a budget of 30 seconds on the test box, which started at perCore load a core.
func quietRed(perCore string) string {
	return alphaPackage + " took 45.20s, past its budget of 30s on the reference machine, on Test Chip 1 at " + perCore +
		" load a core as the run started, where a quiet box carries at most 1.00"
}

// expectQuietRed holds result to alpha's red past its budget on a box that started at perCore load a core: exit 1, its
// one Failure, its unit Passed.
func expectQuietRed(t *testing.T, name string, result planRan, perCore string) {
	t.Helper()
	if result.exit != 1 || result.stepOutcome() != report.StepFailed {
		t.Errorf("%s: the run exited %d with its step %s and reason %q, want 1 and Failed", name, result.exit,
			result.stepOutcome(), result.endReason())
	}
	expectEqual(t, name+": the Failures", result.saidFailures(), []string{
		alphaPackage + " | - | " + quietRed(perCore) + " | go test ./alpha",
	})
	expectEqual(t, name+": the units", result.units(), []string{alphaPackage + " Passed"})
}

// endReason is the reason the report's End gives, empty when it gives none.
func (result planRan) endReason() string {
	for _, read := range result.report.Objects {
		if end, isEnd := read.Object.(report.End); isEnd && end.Reason != nil {
			return *end.Reason
		}
	}
	return ""
}

// alphaSlowed is alpha's recorded run with its test binary taking 45.2 seconds.
func alphaSlowed(t *testing.T) string {
	return slowed(t, streamOf(t, "plain.jsonl", alphaPackage), alphaPackage, "", 45.2)
}

// TestAUnitWithinItsBudgetPassesOnALoadedBox holds a unit that took 45.2 seconds of its 60 to nothing, however
// loaded the box: within its budget, its time says nothing.
func TestAUnitWithinItsBudgetPassesOnALoadedBox(t *testing.T) {
	t.Parallel()
	result := runOnTestBox(t, Plan{Module: fixtureModule, Packages: []string{alphaPackage},
		Budgets: []UnitBudget{{Unit: alphaPackage, Seconds: 60}}, Sampler: steadyLoad(new(24.0))}, alphaSlowed(t), 0)
	if result.exit != 0 || result.err != nil || len(result.failures()) > 0 {
		t.Errorf("the run exited %d, answering %v, with Failures %q, want 0 and nothing", result.exit, result.err,
			result.saidFailures())
	}
}

// TestAUnitPastItsBudgetOnAQuietBoxFails holds a unit past its budget on a box at or under one load a core to a
// Failure naming it, its budget, its time and the load, with the command that reruns it, and fails the step. Its
// tests passed, so its unit still says Passed.
func TestAUnitPastItsBudgetOnAQuietBoxFails(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		load    float64
		perCore string
	}{
		{"half a core", 4, "0.50"},
		{"one load a core, the most a quiet box carries", 8, "1.00"},
	} {
		result := runOnTestBox(t, Plan{Module: fixtureModule, Packages: []string{alphaPackage},
			Budgets: []UnitBudget{{Unit: alphaPackage, Seconds: 30}}, Sampler: steadyLoad(new(test.load))}, alphaSlowed(t), 0)
		message := quietRed(test.perCore)
		expectQuietRed(t, test.name, result, test.perCore)
		if want := "units ran past their budgets on a quiet box: " + message; result.ran.Red != want ||
			result.err == nil || !strings.Contains(result.err.Error(), want) {
			t.Errorf("%s: the red reads %q, answering %v, want %q", test.name, result.ran.Red, result.err, want)
		}
	}
}

// TestAUnitPastItsBudgetOnALoadedBoxIsNotNow holds a unit past its budget on a box that started over one load a core
// to the box's gap, however quiet it was as the run ended: the run ends NotNow, exit 75, naming the box, its load at
// the start and the unit with its time against its budget, writes no Failure, and still writes the unit as its tests
// said.
func TestAUnitPastItsBudgetOnALoadedBoxIsNotNow(t *testing.T) {
	t.Parallel()
	reason := "not now, said Tests: units ran past their budgets on Test Chip 1 loaded at 3.00 a core as the run " +
		"started, past the 1.00 a quiet box carries, so their times can't say whether the code is slow, and a quieter " +
		"box judges them: " + alphaPackage + " took 45.20s against 30s"
	for _, test := range []struct {
		name    string
		sampler performance.Sampler
		reason  string
	}{
		{"loaded throughout", steadyLoad(new(24.0)), reason},
		{"loaded at the start and quiet at the end", loadReads(new(24.0), new(4.0)), reason},
	} {
		result := runOnTestBox(t, Plan{Module: fixtureModule, Packages: []string{alphaPackage},
			Budgets: []UnitBudget{{Unit: alphaPackage, Seconds: 30}}, Sampler: test.sampler}, alphaSlowed(t), 0)
		if result.exit != 75 || result.endReason() != test.reason {
			t.Errorf("%s: the run exited %d saying %q, want 75 saying %q", test.name, result.exit, result.endReason(),
				test.reason)
		}
		expectEqual(t, test.name+": the Failures", result.saidFailures(), []string{})
		expectEqual(t, test.name+": the units", result.units(), []string{alphaPackage + " Passed"})
	}
}

// TestAFailingTestOnALoadedBoxIsStillRed holds a run whose test failed to its red, whatever the load and the time of
// any unit past its budget beside it, on a box loaded throughout or one that got busy during the run: a budget never
// turns a failure into NotNow.
func TestAFailingTestOnALoadedBoxIsStillRed(t *testing.T) {
	t.Parallel()
	stream := alphaSlowed(t) + slowed(t, streamOf(t, "plain.jsonl", betaPackage), betaPackage, "", 50)
	for _, test := range []struct {
		name    string
		sampler performance.Sampler
	}{
		{"loaded throughout", steadyLoad(new(24.0))},
		{"got busy during the run", loadReads(new(4.0), new(24.0))},
	} {
		result := runOnTestBox(t, Plan{Module: fixtureModule, Packages: []string{alphaPackage, betaPackage},
			Budgets: []UnitBudget{{Unit: alphaPackage, Seconds: 30}, {Unit: betaPackage, Seconds: 30}},
			Sampler: test.sampler}, stream, 1)
		if result.exit != 1 || result.endReason() != "" {
			t.Errorf("%s: the run exited %d saying %q, want 1, red", test.name, result.exit, result.endReason())
		}
		expectEqual(t, test.name+": the Failures", result.saidFailures(), []string{
			betaPackage + " | TestHalf | TestHalf failed in " + betaPackage + " | go test -run '^TestHalf$' ./beta",
			betaPackage + " | TestHalfOfNothing/two | TestHalfOfNothing/two failed in " + betaPackage +
				" | go test -run '^TestHalfOfNothing$/^two$' ./beta",
		})
	}
}

// TestAUnitWithNoBudgetIsJudgedAsToday holds a unit with no budget of its own to its tests alone, however long it
// took on a quiet box, though a test in it has a budget it kept.
func TestAUnitWithNoBudgetIsJudgedAsToday(t *testing.T) {
	t.Parallel()
	result := runOnTestBox(t, Plan{Module: fixtureModule, Packages: []string{alphaPackage},
		Budgets: []UnitBudget{{Unit: alphaPackage, Test: "TestSkipped", Seconds: 60}}, Sampler: steadyLoad(new(4.0))},
		alphaSlowed(t), 0)
	if result.exit != 0 || result.err != nil || len(result.failures()) > 0 {
		t.Errorf("the run exited %d, answering %v, with Failures %q, want 0 and nothing", result.exit, result.err,
			result.saidFailures())
	}
}

// TestALoadUnknownIsNeverQuiet holds a unit past its budget on a box whose load at the start is unknown to NotNow,
// never red, however quiet it read at the end: a plan that hands no sampler, which the step says, a sampler whose
// every read fails, as performance's DefaultSampler refuses a Mac, a sampler that reads busy cores and no load, and
// one whose read at the start reads no load and at the end reads a quiet box. A project whose boxes are Macs hands a
// sampler of its own, or its budgets never fail a step.
func TestALoadUnknownIsNeverQuiet(t *testing.T) {
	t.Parallel()
	failing := func(sampling context.Context) (performance.Sample, error) {
		return performance.Sample{}, errors.New("the machine's CPU can't be read on darwin")
	}
	for _, test := range []struct {
		name    string
		sampler performance.Sampler
	}{
		{"no sampler", nil},
		{"a sampler that fails", failing},
		{"a sampler that reads no load", steadyLoad(nil)},
		{"a sampler that reads no load at the start", loadReads(nil, new(4.0))},
	} {
		result := runOnTestBox(t, Plan{Module: fixtureModule, Packages: []string{alphaPackage},
			Budgets: []UnitBudget{{Unit: alphaPackage, Seconds: 30}}, Sampler: test.sampler}, alphaSlowed(t), 0)
		reason := "not now, said Tests: units ran past their budgets on Test Chip 1 with its load unknown as the run " +
			"started, which is never called quiet, so their times can't say whether the code is slow, and a quieter box " +
			"judges them: " + alphaPackage + " took 45.20s against 30s"
		if result.exit != 75 || result.endReason() != reason {
			t.Errorf("%s: the run exited %d saying %q, want 75 saying %q", test.name, result.exit, result.endReason(), reason)
		}
		expectEqual(t, test.name+": the Failures", result.saidFailures(), []string{})
		said := "gotest: the plan holds budgets and hands no sampler, so the box's load is unknown and a unit past its " +
			"budget can end the run NotNow and never red\n"
		if strings.Contains(result.beforeUnits, said) != (test.sampler == nil) {
			t.Errorf("%s: the step's output says %q only without a sampler:\n%s", test.name, said, result.beforeUnits)
		}
	}
}

// TestANotNowSaysHowFarOverEachUnitRan holds a NotNow's words to every unit past its budget, each its time against
// its budget, beside the box and its load unknown, since the plan hands no sampler.
func TestANotNowSaysHowFarOverEachUnitRan(t *testing.T) {
	t.Parallel()
	result := runOnTestBox(t, Plan{Module: fixtureModule, Packages: []string{alphaPackage},
		Races: []RaceToken{{Package: alphaPackage}}, Budgets: []UnitBudget{{Unit: alphaPackage, Seconds: 30},
			{Unit: alphaPackage + " -race", Seconds: 41.5}}}, alphaSlowed(t), 0)
	reason := "not now, said Tests: units ran past their budgets on Test Chip 1 with its load unknown as the run " +
		"started, which is never called quiet, so their times can't say whether the code is slow, and a quieter box " +
		"judges them: " + alphaPackage + " took 45.20s against 30s; " + alphaPackage + " -race took 45.20s against 41.5s"
	if result.exit != 75 || result.endReason() != reason {
		t.Errorf("the run exited %d saying %q, want 75 saying %q", result.exit, result.endReason(), reason)
	}
}

// TestATestsBudgetHoldsItsOwnTime holds a top-level test to its budget by its own elapsed, a Failure naming the test
// and the command that reruns it alone, and holds no test of a package replayed from Go's test cache, whose times are
// the run's that cached it.
func TestATestsBudgetHoldsItsOwnTime(t *testing.T) {
	t.Parallel()
	plan := Plan{Module: fixtureModule, Packages: []string{alphaPackage},
		Budgets: []UnitBudget{{Unit: alphaPackage, Test: "TestAdd", Seconds: 30}}, Sampler: steadyLoad(new(4.0))}
	result := runOnTestBox(t, plan, slowed(t, alphaSlowed(t), alphaPackage, "TestAdd", 45.2), 0)
	if result.exit != 1 {
		t.Errorf("the run exited %d saying %q, want 1", result.exit, result.endReason())
	}
	expectEqual(t, "the Failures", result.saidFailures(), []string{
		alphaPackage + " | TestAdd | TestAdd in " + alphaPackage + " took 45.20s, past its budget of 30s on the " +
			"reference machine, on Test Chip 1 at 0.50 load a core as the run started, where a quiet box carries at " +
			"most 1.00 | " +
			"go test -run '^TestAdd$' ./alpha",
	})

	plan.Sampler = steadyLoad(new(4.0))
	replayed := runOnTestBox(t, plan, slowed(t, streamOf(t, "cached.jsonl", alphaPackage), alphaPackage, "TestAdd", 45.2), 0)
	if replayed.exit != 0 || len(replayed.failures()) > 0 {
		t.Errorf("the replayed run exited %d with Failures %q, want 0 and none", replayed.exit, replayed.saidFailures())
	}
	expectEqual(t, "the replayed units", replayed.units(), []string{alphaPackage + " Replayed"})
}

// TestABudgetThatCantBeJudgedIsRefused refuses a plan whose budget names a unit the plan doesn't run, a test that
// isn't top-level, no time past zero, or a unit and test twice, before any go test starts.
func TestABudgetThatCantBeJudgedIsRefused(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		budgets []UnitBudget
		want    string
	}{
		{[]UnitBudget{{Unit: alphaPackage + " -race", Seconds: 30}},
			"gotest: the plan holds a budget of " + alphaPackage + " -race, and runs no unit of that name"},
		{[]UnitBudget{{Unit: alphaPackage, Test: "TestAdd/small", Seconds: 30}},
			`gotest: the budget of ` + alphaPackage + ` names "TestAdd/small", which isn't a top-level test`},
		{[]UnitBudget{{Unit: alphaPackage, Seconds: 0}},
			"gotest: the budget of " + alphaPackage + " is 0 seconds, and a budget is a time past zero"},
		{[]UnitBudget{{Unit: alphaPackage, Test: "TestAdd", Seconds: 30}, {Unit: alphaPackage, Test: "TestAdd", Seconds: 40}},
			"gotest: the plan holds two budgets of TestAdd in " + alphaPackage},
	} {
		fake := &fakeTestGo{answer: func([]string) fakeAnswer { return fakeAnswer{stream: alphaSlowed(t)} }}
		result := runPlanWith(t, Plan{Module: fixtureModule, Packages: []string{alphaPackage}, Budgets: test.budgets,
			Sampler: steadyLoad(new(4.0))}, fake, planOptions{machine: testBox()})
		if result.err == nil || result.err.Error() != test.want || len(fake.notes()) > 0 {
			t.Errorf("RunTests answered %v after %q, want %q before any go test", result.err, fake.notes(), test.want)
		}
	}
}

// TestAShardedPackagesBudgetHoldsEachShard holds each shard of a sharded package to its package's budget by its own
// test binary's time, since the package has no one time of its own, and a test's budget to its time in whichever
// shard ran it: each past it on a quiet box is a Failure naming the shard and rerunning what it ran.
func TestAShardedPackagesBudgetHoldsEachShard(t *testing.T) {
	t.Parallel()
	fake := shardFake(t, map[string]string{pinnedRun: "pinned.jsonl"}, map[string]fakeAnswer{
		secondRun: {stream: slowed(t, streamOf(t, "shards/second.jsonl", manyPackage), manyPackage, "", 45.2)},
		thirdRun:  {stream: slowed(t, streamOf(t, "shards/third.jsonl", manyPackage), manyPackage, "TestBravo", 45.2)},
	})
	result := runPlanWith(t, Plan{Module: fixtureModule, Packages: []string{manyPackage}, Shards: []ShardRow{manyRow},
		Beside: true, CountOnce: true, Sampler: steadyLoad(new(4.0)), Budgets: []UnitBudget{
			{Unit: manyPackage, Seconds: 30}, {Unit: manyPackage, Test: "TestBravo", Seconds: 30}}},
		fake, planOptions{machine: testBox()})
	if result.exit != 1 {
		t.Errorf("the run exited %d saying %q, want 1", result.exit, result.endReason())
	}
	failures := result.saidFailures()
	slices.Sort(failures)
	quiet := " on the reference machine, on Test Chip 1 at 0.50 load a core as the run started, where a quiet box " +
		"carries at most 1.00 | "
	expectEqual(t, "the Failures", failures, []string{
		manyPackage + " | - | " + manyPackage + " shard 2 of 3 took 45.20s, past its budget of 30s" + quiet +
			"go test -run '" + secondRun + "' ./many",
		manyPackage + " | TestBravo | TestBravo in " + manyPackage + " shard 3 of 3 took 45.20s, past its budget of 30s" +
			quiet + "go test -run '^TestBravo$' ./many",
	})
	expectEqual(t, "the units", result.units(), manyShards(manyPackage, "Passed", "Passed", "Passed"))
}

// TestAQuietStartIsRedThoughTheEndRose holds a unit past its budget on a box that started quiet to its red, though
// the box read busier as the run ended: past one load a core but no more than double the start's, as the run's own
// load lifts it, or more than double the start's and still quiet.
func TestAQuietStartIsRedThoughTheEndRose(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name       string
		start, end float64
		perCore    string
	}{
		{"0.75 to 1.25, past one load a core and under double", 6, 10, "0.75"},
		{"0.75 to 1.50, double and no more", 6, 12, "0.75"},
		{"0.25 to 1.00, past double and still quiet", 2, 8, "0.25"},
	} {
		result := runOnTestBox(t, Plan{Module: fixtureModule, Packages: []string{alphaPackage},
			Budgets: []UnitBudget{{Unit: alphaPackage, Seconds: 30}}, Sampler: loadReads(new(test.start), new(test.end))},
			alphaSlowed(t), 0)
		expectQuietRed(t, test.name, result, test.perCore)
	}
}

// TestTheSuitesOwnLoadIsNotTheBoxsGap holds a unit past its budget on a box quiet before the run and after it to its
// red, though the box carried three loads a core while the suite ran: the run's own load is never read as the box's.
func TestTheSuitesOwnLoadIsNotTheBoxsGap(t *testing.T) {
	t.Parallel()
	fake, sampler := suiteLoad(t, alphaSlowed(t))
	result := runPlanWith(t, Plan{Module: fixtureModule, Packages: []string{alphaPackage},
		Budgets: []UnitBudget{{Unit: alphaPackage, Seconds: 30}}, Sampler: sampler}, fake, planOptions{machine: testBox()})
	expectQuietRed(t, "the suite's own load", result, "0.50")
}

// TestABoxThatGotBusyDuringTheRunIsNotNow holds a unit past its budget on a box that started quiet and ended past one
// load a core and more than double its start to NotNow, naming both loads and the unit with its time against its
// budget, and writing no Failure.
func TestABoxThatGotBusyDuringTheRunIsNotNow(t *testing.T) {
	t.Parallel()
	result := runOnTestBox(t, Plan{Module: fixtureModule, Packages: []string{alphaPackage},
		Budgets: []UnitBudget{{Unit: alphaPackage, Seconds: 30}}, Sampler: loadReads(new(4.0), new(12.0))},
		alphaSlowed(t), 0)
	reason := "not now, said Tests: units ran past their budgets on Test Chip 1, which got busy during the run, from " +
		"0.50 load a core as it started to 1.50 as it ended, more than 2 times as much, so their times can't say " +
		"whether the code is slow, and a quieter box judges them: " + alphaPackage + " took 45.20s against 30s"
	if result.exit != 75 || result.endReason() != reason {
		t.Errorf("the run exited %d saying %q, want 75 saying %q", result.exit, result.endReason(), reason)
	}
	expectEqual(t, "the Failures", result.saidFailures(), []string{})
	expectEqual(t, "the units", result.units(), []string{alphaPackage + " Passed"})
}

// TestTheLoadsAreWrittenAsMetricsTheProjectDeclares holds the box's load a core as the run started and as it ended
// to the two Metrics LoadMetrics declares, each written when the project declares it, whether or not it declares the
// other, and each it doesn't named in one line on the step's output, the run ending as it would.
func TestTheLoadsAreWrittenAsMetricsTheProjectDeclares(t *testing.T) {
	t.Parallel()
	refusal := func(name string) string {
		return `steward: the metric "` + name + `" isn't one the project declares`
	}
	for _, test := range []struct {
		name    string
		metrics []report.DeclaredMetric
		want    []string
		said    []string
	}{
		{"both declared", LoadMetrics(), []string{"gotest.load.start 0.50 load per core",
			"gotest.load.end 1.50 load per core"}, []string{}},
		{"only the end declared", LoadMetrics()[1:], []string{"gotest.load.end 1.50 load per core"}, []string{
			"gotest: the box's load a core goes unwritten as gotest.load.start, which the report refused: " +
				refusal("gotest.load.start") + "; a project adds gotest.LoadMetrics() to its Project.Metrics to have it " +
				"written\n"}},
		{"neither declared", nil, []string{}, []string{
			"gotest: the box's load a core goes unwritten as gotest.load.start and gotest.load.end, which the report " +
				"refused: " + refusal("gotest.load.start") + "; " + refusal("gotest.load.end") + "; a project adds " +
				"gotest.LoadMetrics() to its Project.Metrics to have it written\n"}},
	} {
		fake := &fakeTestGo{answer: func([]string) fakeAnswer { return fakeAnswer{stream: alphaSlowed(t)} }}
		result := runPlanWith(t, Plan{Module: fixtureModule, Packages: []string{alphaPackage},
			Budgets: []UnitBudget{{Unit: alphaPackage, Seconds: 60}}, Sampler: loadReads(new(4.0), new(12.0))}, fake,
			planOptions{machine: testBox(), metrics: test.metrics})
		if result.exit != 0 || result.err != nil {
			t.Errorf("%s: the run exited %d, answering %v, want 0", test.name, result.exit, result.err)
		}
		expectEqual(t, test.name+": the Metrics", result.metrics(), test.want)
		lines := []string{}
		for line := range strings.SplitAfterSeq(result.beforeUnits, "\n") {
			if strings.Contains(line, "goes unwritten") {
				lines = append(lines, line)
			}
		}
		expectEqual(t, test.name+": the step's lines", lines, test.said)
	}
}

// TestALoadUnknownAtTheEndChangesNothing holds a unit past its budget on a box that started quiet and whose load at
// the end is unknown, a read that read no load or one that failed, to its red, with the start's Metric written and no
// end's.
func TestALoadUnknownAtTheEndChangesNothing(t *testing.T) {
	t.Parallel()
	failingAtTheEnd := func() performance.Sampler {
		var reads atomic.Int64
		return func(context.Context) (performance.Sample, error) {
			if reads.Add(1) > 1 {
				return performance.Sample{}, errors.New("the machine's load can't be read on linux")
			}
			return performance.Sample{BusyCores: 8, Seconds: 2, Load: new(4.0)}, nil
		}
	}
	for _, test := range []struct {
		name    string
		sampler performance.Sampler
	}{
		{"a read of no load at the end", loadReads(new(4.0), nil)},
		{"a read that failed at the end", failingAtTheEnd()},
	} {
		fake := &fakeTestGo{answer: func([]string) fakeAnswer { return fakeAnswer{stream: alphaSlowed(t)} }}
		result := runPlanWith(t, Plan{Module: fixtureModule, Packages: []string{alphaPackage},
			Budgets: []UnitBudget{{Unit: alphaPackage, Seconds: 30}}, Sampler: test.sampler}, fake,
			planOptions{machine: testBox(), metrics: LoadMetrics()})
		expectQuietRed(t, test.name, result, "0.50")
		expectEqual(t, test.name+": the Metrics", result.metrics(), []string{"gotest.load.start 0.50 load per core"})
	}
}
