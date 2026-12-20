package gotest

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/system-inc/steward-go/source/report"
)

// manyPackage is the fixture's package of six top-level tests, TestAlpha to TestEcho and ExampleTwice, listed in that
// order (shards/listing.txt). Its shard streams, under testdata/test_streams/shards, are what go test -json -count=1
// printed for each -run the tests deal it into: pinned.jsonl ^(TestDelta|TestEcho)$, second.jsonl
// ^(TestAlpha|TestCharlie)$ and third.jsonl ^(TestBravo|ExampleTwice)$; second-red.jsonl the second with TestCharlie
// failing; third-twice.jsonl ^(TestAlpha|TestBravo|ExampleTwice)$ and third-short.jsonl ^(TestBravo)$; aside-first,
// aside-second and aside-third.jsonl ^(TestAlpha|TestDelta)$, ^(TestBravo|TestEcho)$ and ^(TestCharlie|ExampleTwice)$;
// and cached-1 to cached-3.jsonl the first three again, replayed from the test cache.
const manyPackage = fixtureModule + "/many"

// manyRow deals manyPackage into three shards, TestDelta and TestEcho pinned to the first: the first shard pinned.jsonl,
// the rest dealt round-robin over the other two, second.jsonl and third.jsonl.
var manyRow = ShardRow{Package: manyPackage, Shards: 3, Pins: []ShardPin{{Tests: []string{"TestDelta", "TestEcho"}}}}

// The -run of each of manyRow's shards.
const (
	pinnedRun = "^(TestDelta|TestEcho)$"
	secondRun = "^(TestAlpha|TestCharlie)$"
	thirdRun  = "^(TestBravo|ExampleTwice)$"
)

// runOf is the -run a go test was handed, empty when none.
func runOf(arguments []string) string {
	if index := slices.Index(arguments, "-run"); index >= 0 && index+1 < len(arguments) {
		return arguments[index+1]
	}
	return ""
}

// isListing says whether a go test lists its package's tests rather than running them.
func isListing(arguments []string) bool {
	return slices.Contains(arguments, "-list")
}

// shardFake answers manyPackage's listing with the recorded one, and each shard by its -run from files; a -run files
// doesn't hold fails the test, since the dealing went other than the test expects.
func shardFake(t *testing.T, files map[string]string, answers map[string]fakeAnswer) *fakeTestGo {
	t.Helper()
	return &fakeTestGo{answer: func(arguments []string) fakeAnswer {
		if isListing(arguments) {
			listing, readError := recordedStreams.ReadFile("testdata/test_streams/shards/listing.txt")
			if readError != nil {
				t.Errorf("reading the recorded listing: %v", readError)
			}
			return fakeAnswer{stream: string(listing)}
		}
		run := runOf(arguments)
		if answer, given := answers[run]; given {
			return answer
		}
		file, known := files[run]
		if !known {
			t.Errorf("a go test ran %q, which the test dealt no shard", arguments)
			return fakeAnswer{exit: 2}
		}
		return fakeAnswer{stream: streamOf(t, "shards/"+file, manyPackage)}
	}}
}

// shardUnits are the report's units of the name that ran as a shard, each its shard, outcome, seconds and slowest
// test, in shard order.
func (result planRan) shardUnits(name string) []string {
	units := []string{}
	for _, read := range result.report.Objects {
		if unit, isUnit := read.Object.(report.UnitEnded); isUnit && unit.Name == name && unit.Shard != nil {
			slowest := "-"
			if unit.Slowest != nil {
				slowest = fmt.Sprintf("%s %gs", unit.Slowest.Name, unit.Slowest.Seconds)
			}
			units = append(units, fmt.Sprintf("%d of %d %s %gs, slowest %s", unit.Shard.Index, unit.Shard.Of,
				unit.Outcome, unit.Seconds, slowest))
		}
	}
	slices.Sort(units)
	return units
}

// manyShards are manyPackage's three shard units with each outcome, in shard order.
func manyShards(name string, outcomes ...string) []string {
	units := []string{}
	for index, outcome := range outcomes {
		units = append(units, fmt.Sprintf("%s shard %d of %d %s", name, index+1, len(outcomes), outcome))
	}
	return units
}

// saidFailures are the report's Failures, each said in a line.
func (result planRan) saidFailures() []string {
	saidFailures := []string{}
	for _, failure := range result.failures() {
		saidFailures = append(saidFailures, said(failure))
	}
	return saidFailures
}

// TestEachShardIsAUnitOfItsOwn runs manyPackage in shards beside alpha's plain run: its listing is read with the
// plan's flags, its tests dealt three ways, the pin first, each shard a go test of its own on two threads, and each a
// unit named by the package with the shard it ran as, its own outcome and seconds, and its slowest top-level test, the
// first when they tie. Every shard's stream comes back as a run.
func TestEachShardIsAUnitOfItsOwn(t *testing.T) {
	t.Parallel()
	fake := shardFake(t, map[string]string{pinnedRun: "pinned.jsonl", secondRun: "second.jsonl", thirdRun: "third.jsonl"},
		map[string]fakeAnswer{"": {stream: streamOf(t, "plain.jsonl", alphaPackage)}})
	result := runPlan(t, Plan{
		Module:    fixtureModule,
		Packages:  []string{alphaPackage, manyPackage},
		Shards:    []ShardRow{manyRow},
		Beside:    true,
		CountOnce: true,
	}, fake)
	if result.exit != 0 || len(result.failures()) != 0 {
		t.Fatalf("the run exited %d with Failures %q, want 0 and none", result.exit, result.saidFailures())
	}
	expectEqual(t, "the units", result.units(), append([]string{alphaPackage + " Passed"},
		manyShards(manyPackage, "Passed", "Passed", "Passed")...))
	expectEqual(t, "the shards", result.shardUnits(manyPackage), []string{
		"1 of 3 Passed 0.074s, slowest TestDelta 0s",
		"2 of 3 Passed 0.075s, slowest TestAlpha 0s",
		"3 of 3 Passed 0.069s, slowest TestBravo 0s",
	})
	started := []string{}
	threads := map[string]bool{}
	for _, command := range fake.commands {
		started = append(started, strings.Join(command.Arguments, " "))
		threads[strings.Join(command.Arguments, " ")] = slices.Contains(command.Variables, "GOMAXPROCS=2")
	}
	slices.Sort(started)
	want := []string{
		"test -count=1 -list .* " + manyPackage,
		"test -json -count=1 " + alphaPackage,
		"test -json -count=1 -run " + pinnedRun + " " + manyPackage,
		"test -json -count=1 -run " + secondRun + " " + manyPackage,
		"test -json -count=1 -run " + thirdRun + " " + manyPackage,
	}
	slices.Sort(want)
	expectEqual(t, "the go tests", started, want)
	listed := slices.Index(fake.notes(), "ended test -count=1 -list .* "+manyPackage)
	for index, note := range fake.notes() {
		if strings.HasPrefix(note, "start ") && strings.Contains(note, "-run") && index < listed {
			t.Errorf("a shard started before the listing ended: %q", fake.notes())
		}
	}
	for words, onTwo := range threads {
		if onTwo != (runOf(strings.Fields(words)) != "") {
			t.Errorf("%q runs with GOMAXPROCS=2 %v, and only a shard does", words, onTwo)
		}
	}
	if len(result.ran.Runs) != 4 {
		t.Errorf("the run handed back %d runs, want alpha's and the three shards'", len(result.ran.Runs))
	}
}

// TestEachShardSaysItsOwnReplay reads manyPackage's shards replayed from Go's test cache, every one of them, and every
// one but the second, which ran: each shard's unit says its own.
func TestEachShardSaysItsOwnReplay(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		second string
		unit   string
	}{
		{"every shard replayed", "cached-2.jsonl", "Replayed"},
		{"one shard ran", "second.jsonl", "Passed"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := shardFake(t, map[string]string{pinnedRun: "cached-1.jsonl", secondRun: row.second,
				thirdRun: "cached-3.jsonl"}, nil)
			result := runPlan(t, Plan{Packages: []string{manyPackage}, Shards: []ShardRow{manyRow}}, fake)
			expectEqual(t, "the units", result.units(), manyShards(manyPackage, "Replayed", row.unit, "Replayed"))
		})
	}
}

// TestEachShardGetsTheWhyOfItsOwnRun writes the units of manyPackage's three shards, beside alpha's plain run, with
// a RerunReport naming every package as rerun in every run: each shard's unit gets the Why of the run that printed its
// own tests, never a sibling's.
func TestEachShardGetsTheWhyOfItsOwnRun(t *testing.T) {
	t.Parallel()
	fake := shardFake(t, map[string]string{pinnedRun: "pinned.jsonl", secondRun: "second.jsonl", thirdRun: "third.jsonl"},
		map[string]fakeAnswer{"": {stream: streamOf(t, "plain.jsonl", alphaPackage)}})
	result := runPlanWith(t, Plan{
		Module:    fixtureModule,
		Packages:  []string{alphaPackage, manyPackage},
		Shards:    []ShardRow{manyRow},
		Beside:    true,
		CountOnce: true,
	}, fake, planOptions{explain: everyRunExplained})
	why := func(text string, importPath string) string {
		return fmt.Sprintf("run %d of %s", result.runHolding(text), importPath)
	}
	expectEqual(t, "the units and their whys", result.whys(), []string{
		alphaPackage + " Passed | " + why(`"Package":"`+alphaPackage+`"`, alphaPackage),
		manyPackage + " shard 1 of 3 Passed | " + why(`"Test":"TestDelta"`, manyPackage),
		manyPackage + " shard 2 of 3 Passed | " + why(`"Test":"TestAlpha"`, manyPackage),
		manyPackage + " shard 3 of 3 Passed | " + why(`"Test":"TestBravo"`, manyPackage),
	})
}

// TestAReplayedOrSkippedUnitGetsNoWhy writes the units of empty, which has no test files, and of manyPackage's shards,
// the second of which ran and the others replayed, with a RerunReport naming every package as rerun in every run:
// only the shard that ran gets a Why.
func TestAReplayedOrSkippedUnitGetsNoWhy(t *testing.T) {
	t.Parallel()
	fake := shardFake(t, map[string]string{pinnedRun: "cached-1.jsonl", secondRun: "second.jsonl",
		thirdRun: "cached-3.jsonl"}, map[string]fakeAnswer{"": {stream: streamOf(t, "plain.jsonl", emptyPackage)}})
	result := runPlanWith(t, Plan{Packages: []string{emptyPackage, manyPackage}, Shards: []ShardRow{manyRow}}, fake,
		planOptions{explain: everyRunExplained})
	expectEqual(t, "the units and their whys", result.whys(), []string{
		emptyPackage + " Skipped | -",
		manyPackage + " shard 1 of 3 Replayed | -",
		manyPackage + fmt.Sprintf(" shard 2 of 3 Passed | run %d of %s", result.runHolding(`"Test":"TestAlpha"`),
			manyPackage),
		manyPackage + " shard 3 of 3 Replayed | -",
	})
}

// TestARedShardStopsItsSiblingsAndEveryOtherJob fails TestCharlie in manyPackage's second shard once its two siblings
// and a race run beside them have started and said a line each: the red stops all three, none of which writes a
// Failure, and the step fails on TestCharlie's alone. The second shard is Failed, the stopped ones and the race run
// Skipped, and no coverage gap is said for the shards the red cut short.
func TestARedShardStopsItsSiblingsAndEveryOtherJob(t *testing.T) {
	t.Parallel()
	pinnedStarted, thirdStarted, raceStarted := make(chan struct{}), make(chan struct{}), make(chan struct{})
	allStarted := make(chan struct{})
	go func() {
		<-pinnedStarted
		<-thirdStarted
		<-raceStarted
		close(allStarted)
	}()
	firstLine := func(file string, importPath string) string {
		return strings.SplitAfter(streamOf(t, file, importPath), "\n")[0]
	}
	fake := shardFake(t, map[string]string{}, map[string]fakeAnswer{
		pinnedRun: {stream: firstLine("shards/pinned.jsonl", manyPackage), announce: pinnedStarted, waits: true},
		secondRun: {stream: streamOf(t, "shards/second-red.jsonl", manyPackage), exit: 1, await: allStarted},
		thirdRun:  {stream: firstLine("shards/third.jsonl", manyPackage), announce: thirdStarted, waits: true},
	})
	answer := fake.answer
	fake.answer = func(arguments []string) fakeAnswer {
		if isRace(arguments) {
			return fakeAnswer{stream: firstLine("race.jsonl", racyPackage), announce: raceStarted, waits: true}
		}
		return answer(arguments)
	}
	result := runPlan(t, Plan{
		Module:   fixtureModule,
		Packages: []string{manyPackage},
		Races:    []RaceToken{{Package: racyPackage}},
		Shards:   []ShardRow{manyRow},
		Beside:   true,
	}, fake)
	notes := fake.notes()
	for _, stopped := range []string{
		"stopped test -json -run " + pinnedRun + " " + manyPackage,
		"stopped test -json -run " + thirdRun + " " + manyPackage,
		"stopped test -json -race " + racyPackage,
	} {
		if !slices.Contains(notes, stopped) {
			t.Errorf("the red didn't stop %q: %q", strings.TrimPrefix(stopped, "stopped "), notes)
		}
	}
	expectEqual(t, "the units", result.units(), append(manyShards(manyPackage, "Skipped", "Failed", "Skipped"),
		racyPackage+" -race Skipped"))
	expectEqual(t, "the Skipped units", result.skippedReasons(), []string{
		manyPackage + " shard 1 of 3: " + NotRunAtFirstFailure,
		manyPackage + " shard 3 of 3: " + NotRunAtFirstFailure,
		racyPackage + " -race: " + NotRunAtFirstFailure,
	})
	expectEqual(t, "the Failures", result.saidFailures(), []string{
		manyPackage + " | TestCharlie | TestCharlie failed in " + manyPackage + " | go test -run '^TestCharlie$' ./many",
	})
	if result.exit != 1 || result.stepOutcome() != report.StepFailed {
		t.Errorf("the run exited %d with its step %s, want 1 and Failed", result.exit, result.stepOutcome())
	}
}

// TestShardsThatMissATestOrRunItTwiceFail reads shards that didn't run manyPackage's listing exactly once: a third
// shard that also ran TestAlpha, dealt the second, and one that never ran ExampleTwice. Each gap is a Failure naming the
// test and its package with the command that runs it alone, and the step fails, though each shard passed. A gap
// beside a failing test is said after it.
func TestShardsThatMissATestOrRunItTwiceFail(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		second   string
		third    string
		failures []string
	}{
		{"a test in two shards", "second.jsonl", "third-twice.jsonl", []string{
			manyPackage + " | TestAlpha | TestAlpha in " + manyPackage + " ran in shards 2 and 3, so its shards didn't " +
				"run each listed test exactly once | go test -run '^TestAlpha$' ./many",
		}},
		{"a test in none", "second.jsonl", "third-short.jsonl", []string{
			manyPackage + " | ExampleTwice | ExampleTwice in " + manyPackage + " ran in no shard, so its shards didn't " +
				"run each listed test exactly once | go test -run '^ExampleTwice$' ./many",
		}},
		{"a test in none beside a red", "second-red.jsonl", "third-short.jsonl", []string{
			manyPackage + " | TestCharlie | TestCharlie failed in " + manyPackage + " | go test -run '^TestCharlie$' ./many",
			manyPackage + " | ExampleTwice | ExampleTwice in " + manyPackage + " ran in no shard, so its shards didn't " +
				"run each listed test exactly once | go test -run '^ExampleTwice$' ./many",
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			// The second shard ends last, so every shard has ended when its result is read, red or not.
			pinnedEnded, thirdEnded := make(chan struct{}), make(chan struct{})
			bothEnded := make(chan struct{})
			go func() {
				<-pinnedEnded
				<-thirdEnded
				close(bothEnded)
			}()
			exit := 0
			if strings.Contains(row.second, "red") {
				exit = 1
			}
			fake := shardFake(t, map[string]string{}, map[string]fakeAnswer{
				pinnedRun: {stream: streamOf(t, "shards/pinned.jsonl", manyPackage), finished: pinnedEnded},
				secondRun: {stream: streamOf(t, "shards/"+row.second, manyPackage), exit: exit, await: bothEnded},
				thirdRun:  {stream: streamOf(t, "shards/"+row.third, manyPackage), finished: thirdEnded},
			})
			result := runPlan(t, Plan{Module: fixtureModule, Packages: []string{manyPackage},
				Shards: []ShardRow{manyRow}}, fake)
			expectEqual(t, "the Failures", result.saidFailures(), row.failures)
			second := "Passed"
			if exit == 1 {
				second = "Failed"
			}
			expectEqual(t, "the units", result.units(), manyShards(manyPackage, "Passed", second, "Passed"))
			if result.exit != 1 || result.stepOutcome() != report.StepFailed {
				t.Errorf("the run exited %d with its step %s, want 1 and Failed", result.exit, result.stepOutcome())
			}
		})
	}
}

// TestAPinTheListingLacksIsAFailure pins a test manyPackage's listing doesn't hold: the plan is wrong, so it is a
// Failure naming the test and the package, no shard runs, and the package is never judged.
func TestAPinTheListingLacksIsAFailure(t *testing.T) {
	t.Parallel()
	fake := shardFake(t, map[string]string{}, nil)
	row := ShardRow{Package: manyPackage, Shards: 2, Pins: []ShardPin{{Tests: []string{"TestAlpha", "TestHotel"}}}}
	result := runPlan(t, Plan{Module: fixtureModule, Packages: []string{manyPackage}, Shards: []ShardRow{row}}, fake)
	expectEqual(t, "the Failures", result.saidFailures(), []string{
		manyPackage + " | - | the plan pins TestHotel to " + manyPackage + ", whose listing holds no such test | " +
			"go test -list '.*' ./many",
	})
	expectEqual(t, "the go tests", fake.notes(), []string{
		"start test -list .* " + manyPackage,
		"ended test -list .* " + manyPackage,
	})
	expectEqual(t, "the units", result.units(), []string{manyPackage + " Skipped"})
	if result.exit != 1 {
		t.Errorf("the run exited %d, want 1", result.exit)
	}
}

// TestAPlatformPinIsSetAsideElsewhere runs manyPackage on linux with its pin held to darwin: the pin is set aside and
// said, its tests dealt with the rest, over one shard per two of the plan's six cores.
func TestAPlatformPinIsSetAsideElsewhere(t *testing.T) {
	t.Parallel()
	fake := shardFake(t, map[string]string{
		"^(TestAlpha|TestDelta)$":      "aside-first.jsonl",
		"^(TestBravo|TestEcho)$":       "aside-second.jsonl",
		"^(TestCharlie|ExampleTwice)$": "aside-third.jsonl",
	}, nil)
	row, rowError := ParseShardRow(manyPackage + " 0 darwin:TestDelta+TestEcho")
	if rowError != nil {
		t.Fatal(rowError)
	}
	result := runPlan(t, Plan{Packages: []string{manyPackage}, Shards: []ShardRow{row}, Cores: 6, Platform: "linux"},
		fake)
	if result.exit != 0 || len(result.failures()) != 0 {
		t.Fatalf("the run exited %d with Failures %q, want 0 and none", result.exit, result.saidFailures())
	}
	expectEqual(t, "the units", result.units(), manyShards(manyPackage, "Passed", "Passed", "Passed"))
	if want := "gotest: " + manyPackage + "'s pin darwin:TestDelta+TestEcho holds on darwin alone, so it is set " +
		"aside on linux\n"; !strings.Contains(result.output, want) {
		t.Errorf("the run didn't say the pin was set aside:\n%s", result.output)
	}
}

// TestARaceTokenOfAShardedPackageRunsInShards runs manyPackage's race token in its row's shards under -race: its
// listing and every shard carry -race, its units are named apart from the plain run's, and a red shard's rerun, of its
// failed test alone, carries -race. The red shard ends last, so its siblings reported first.
func TestARaceTokenOfAShardedPackageRunsInShards(t *testing.T) {
	t.Parallel()
	pinnedEnded, thirdEnded, bothEnded := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		<-pinnedEnded
		<-thirdEnded
		close(bothEnded)
	}()
	fake := shardFake(t, map[string]string{}, map[string]fakeAnswer{
		pinnedRun: {stream: streamOf(t, "shards/pinned.jsonl", manyPackage), finished: pinnedEnded},
		secondRun: {stream: streamOf(t, "shards/second-red.jsonl", manyPackage), exit: 1, await: bothEnded},
		thirdRun:  {stream: streamOf(t, "shards/third.jsonl", manyPackage), finished: thirdEnded},
	})
	result := runPlan(t, Plan{Module: fixtureModule, Races: []RaceToken{{Package: manyPackage}},
		Shards: []ShardRow{manyRow}}, fake)
	for _, command := range fake.commands {
		if !isRace(command.Arguments) {
			t.Errorf("%q runs without -race", command.Arguments)
		}
	}
	expectEqual(t, "the units", result.units(), manyShards(manyPackage+" -race", "Passed", "Failed", "Passed"))
	expectEqual(t, "the Failures", result.saidFailures(), []string{
		manyPackage + " -race | TestCharlie | TestCharlie failed in " + manyPackage + " -race | " +
			"go test -race -run '^TestCharlie$' ./many",
	})
}

// TestShardsRunOnThePlansGoMaxProcs runs manyPackage's three shards on the plan's ShardGoMaxProcs when it says one; with
// none, in series, on the plan's cores shared among them, never fewer than 2 each, and beside other jobs on 2; and on
// the plan's own GOMAXPROCS when its Variables set one for every go test, the listing among them, whatever the rest
// say.
func TestShardsRunOnThePlansGoMaxProcs(t *testing.T) {
	t.Parallel()
	for _, given := range []struct {
		name    string
		plan    Plan
		shards  string
		listing string
	}{
		{"the plan's shard threads", Plan{ShardGoMaxProcs: 4, Cores: 12}, "4", ""},
		{"in series, the cores shared", Plan{Cores: 12}, "4", ""},
		{"in series, never fewer than two", Plan{Cores: 4}, "2", ""},
		{"beside other jobs, two", Plan{Cores: 12, Beside: true}, "2", ""},
		{"the plan's variables over them", Plan{ShardGoMaxProcs: 4, Variables: map[string]string{"GOMAXPROCS": "3"}},
			"3", "3"},
	} {
		t.Run(given.name, func(t *testing.T) {
			t.Parallel()
			fake := shardFake(t, map[string]string{pinnedRun: "pinned.jsonl", secondRun: "second.jsonl",
				thirdRun: "third.jsonl"}, nil)
			plan := given.plan
			plan.Module, plan.Packages, plan.Shards = fixtureModule, []string{manyPackage}, []ShardRow{manyRow}
			result := runPlan(t, plan, fake)
			if result.exit != 0 || len(fake.commands) != 4 {
				t.Fatalf("the run exited %d after %d go tests, want 0 after the listing and 3 shards:\n%s", result.exit,
					len(fake.commands), result.stderr)
			}
			for _, command := range fake.commands {
				want := given.shards
				if isListing(command.Arguments) {
					want = given.listing
				}
				if threads := commandVariables(command.Variables)["GOMAXPROCS"]; threads != want {
					t.Errorf("%q ran with GOMAXPROCS %q, want %q", command.Arguments, threads, want)
				}
			}
		})
	}
}

// TestEachRowsShardsShareTheCoresByItsOwnCount holds one plan in series, on 12 cores, to each row's dealt shards: a row
// dealt 3 runs each on 4 threads and a row dealt 2 on 6, so two rows of one plan run on different counts, which no one
// number for the plan could say; a row dealt 8 keeps 2 each, and beside other jobs every row keeps 2.
func TestEachRowsShardsShareTheCoresByItsOwnCount(t *testing.T) {
	t.Parallel()
	inSeries, beside := Plan{Cores: 12}, Plan{Cores: 12, Beside: true}
	for _, row := range []struct {
		plan   Plan
		shards int
		want   int
	}{
		{inSeries, 3, 4},
		{inSeries, 2, 6},
		{inSeries, 8, 2},
		{beside, 3, 2},
		{beside, 2, 2},
	} {
		if threads := shardGoMaxProcs(row.plan, row.shards); threads != row.want {
			t.Errorf("%d shards beside %t run on %d threads each, want %d", row.shards, row.plan.Beside, threads,
				row.want)
		}
	}
}

// TestADurationIsWrittenAsAPersonWritesIt writes each duration without Duration.String's zero minutes after hours or
// zero seconds after minutes, and time.ParseDuration reads each back as the same duration.
func TestADurationIsWrittenAsAPersonWritesIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		duration time.Duration
		written  string
	}{
		{30 * time.Minute, "30m"},
		{2 * time.Minute, "2m"},
		{time.Hour, "1h"},
		{100 * time.Hour, "100h"},
		{90 * time.Minute, "1h30m"},
		{time.Hour + 30*time.Second, "1h30s"},
		{time.Hour + 10*time.Minute + 5*time.Second, "1h10m5s"},
		{90 * time.Second, "1m30s"},
		{45 * time.Second, "45s"},
		{1500 * time.Millisecond, "1.5s"},
		{10*time.Minute + 500*time.Millisecond, "10m0.5s"},
		{250 * time.Millisecond, "250ms"},
	} {
		written := durationWritten(row.duration)
		read, readError := time.ParseDuration(written)
		if written != row.written || readError != nil || read != row.duration {
			t.Errorf("%s is written %q, which reads back as %s (%v), want %q", row.duration, written, read, readError,
				row.written)
		}
	}
}

// TestAListingWithNoTestsRunsAsOneGoTest runs a sharded package whose listing failed, a package that didn't build, as
// one go test, which reports it as any package's.
func TestAListingWithNoTestsRunsAsOneGoTest(t *testing.T) {
	t.Parallel()
	broken := fixtureModule + "/broken"
	fake := &fakeTestGo{answer: func(arguments []string) fakeAnswer {
		if isListing(arguments) {
			return fakeAnswer{exit: 1, standardError: "broken/broken_test.go:6:6: declared and not used: unused\n"}
		}
		return fakeAnswer{stream: streamOf(t, "broken.jsonl", broken), exit: 1}
	}}
	result := runPlan(t, Plan{Module: fixtureModule, Packages: []string{broken},
		Shards: []ShardRow{{Package: broken, Shards: 4}}}, fake)
	expectEqual(t, "the go tests", fake.notes(), []string{
		"start test -list .* " + broken,
		"ended test -list .* " + broken,
		"start test -json " + broken,
		"ended test -json " + broken,
	})
	expectEqual(t, "the units", result.units(), []string{broken + " Failed"})
	if failures := result.failures(); len(failures) != 1 ||
		!strings.HasPrefix(failures[0].Message, broken+" didn't build") {
		t.Errorf("the Failures are %q, want the build's", result.saidFailures())
	}
}

// TestShardsAreDealtAsTheScriptDeals holds the dealing to the shell script it replaces: each row's expected shards,
// set aside pins and unlisted pins are what that script dealt and said on the same listing, row, platform and cores,
// a few of three thousand random cases on which the two agreed whole.
func TestShardsAreDealtAsTheScriptDeals(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		listing  string
		row      string
		platform string
		cores    int
		shards   string
		aside    string
		unlisted string
	}{
		// Two pins first, a shard each, and the rest round-robin over the three the count leaves.
		{"TestL TestM TestA TestC ExampleI TestH TestF", "example.com/x 5 ExampleI+TestC TestL", "linux", 8,
			"ExampleI TestC, TestL, TestM TestF, TestA, TestH", "", ""},
		// A pin of this platform holds and one of another is set aside, its test dealt with the rest, over a shard
		// per two of eight cores.
		{"TestB FuzzJ ExampleI TestG TestA TestK TestH TestD TestF", "example.com/x 0 linux:TestH darwin:FuzzJ",
			"linux", 8, "TestH, TestB TestG TestD, FuzzJ TestA TestF, ExampleI TestK", "darwin:FuzzJ", ""},
		// A pin naming a test the listing lacks deals nothing.
		{"TestK TestH TestG FuzzJ TestB TestM", "example.com/x 4 TestK+TestM+TestB TestA+TestG", "darwin", 14, "",
			"", "TestA"},
		// Seven cores are three pairs.
		{"ExampleI TestG TestB TestH TestL TestN TestC TestE TestK", "example.com/x 0", "darwin", 7,
			"ExampleI TestH TestC, TestG TestL TestE, TestB TestN TestK", "", ""},
		// One core is no pair, and the rest still get one shard.
		{"TestN TestH TestD TestA TestB ExampleI TestL", "example.com/x 0", "darwin", 1,
			"TestN TestH TestD TestA TestB ExampleI TestL", "", ""},
		// Never more shards than tests.
		{"TestB", "example.com/x 6", "linux", 10, "TestB", "", ""},
		// Pins that hold every test leave no shard for the rest.
		{"TestC TestG TestM", "example.com/x 3 TestG darwin:TestC TestM", "darwin", 8, "TestG, TestC, TestM", "", ""},
		// An empty listing deals nothing, and still sets aside another platform's pins.
		{"", "example.com/x 6 TestC+TestB+TestF linux:TestD+TestH linux:ExampleI+TestA", "darwin", 5, "",
			"linux:TestD+TestH linux:ExampleI+TestA", ""},
	} {
		t.Run(row.row+" on "+row.platform, func(t *testing.T) {
			t.Parallel()
			shardRow, rowError := ParseShardRow(row.row)
			if rowError != nil {
				t.Fatal(rowError)
			}
			deal := dealShards(shardRow, strings.Fields(row.listing), row.platform, row.cores)
			shards := []string{}
			for _, tests := range deal.shards {
				shards = append(shards, strings.Join(tests, " "))
			}
			aside := []string{}
			for _, pin := range deal.setAside {
				aside = append(aside, pin.String())
			}
			got := fmt.Sprintf("%s | %s | %s", strings.Join(shards, ", "), strings.Join(aside, " "),
				strings.Join(deal.unlisted, " "))
			if want := fmt.Sprintf("%s | %s | %s", row.shards, row.aside, row.unlisted); got != want {
				t.Errorf("dealt\n  %s\nwant\n  %s", got, want)
			}
		})
	}
}

// TestAShardRowReadsAsWritten reads rows and pins in their one-line grammar, writes them back the same, and refuses
// what doesn't read; a plan whose rows break their grammar runs nothing.
func TestAShardRowReadsAsWritten(t *testing.T) {
	t.Parallel()
	line := "example.com/x 4 TestA darwin:TestB+TestC"
	row, rowError := ParseShardRow(line)
	want := ShardRow{Package: "example.com/x", Shards: 4, Pins: []ShardPin{
		{Tests: []string{"TestA"}}, {Platform: "darwin", Tests: []string{"TestB", "TestC"}},
	}}
	if rowError != nil || row.String() != line || row.Package != want.Package || row.Shards != want.Shards ||
		!slices.EqualFunc(row.Pins, want.Pins, func(got ShardPin, want ShardPin) bool {
			return got.Platform == want.Platform && slices.Equal(got.Tests, want.Tests)
		}) {
		t.Errorf("%q reads as %+v (%v) and writes as %q", line, row, rowError, row.String())
	}
	for _, refused := range []string{"", "example.com/x", "example.com/x many", "example.com/x -1",
		"example.com/x 2 TestA+", "example.com/x 2 :TestA", "example.com/x 2 darwin:"} {
		if _, refusedError := ParseShardRow(refused); refusedError == nil {
			t.Errorf("the row %q was taken", refused)
		}
	}
	for _, plan := range []Plan{
		{Shards: []ShardRow{{Package: "a"}, {Package: "a"}}},
		{Shards: []ShardRow{{Package: ""}}},
		{Shards: []ShardRow{{Package: "a", Shards: -1}}},
		{Shards: []ShardRow{{Package: "a", Pins: []ShardPin{{}}}}},
	} {
		if _, planError := testPasses(plan); planError == nil {
			t.Errorf("the plan %+v was taken", plan)
		}
	}
}
