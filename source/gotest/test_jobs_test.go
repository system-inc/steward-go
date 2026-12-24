package gotest

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/system-inc/steward-go/source/report"
)

// commandVariables are the variables a go test was handed, by name, with their values.
func commandVariables(variables []string) map[string]string {
	named := map[string]string{}
	for _, variable := range variables {
		name, value, _ := strings.Cut(variable, "=")
		named[name] = value
	}
	return named
}

// TestJobsRunAfterTheRestWithTheirOwnFlagsAndVariables runs the plain tests, then two test jobs one after another,
// though the plan runs its jobs side by side: the first under a wrapper with `-exec` and a variable only it sees, the
// second under -race with a run. Each job's go test gets the plan's flags, then its own, then -race and -run, and each
// of its packages is a unit `<package> <Name>`, apart from the plain run's.
func TestJobsRunAfterTheRestWithTheirOwnFlagsAndVariables(t *testing.T) {
	t.Parallel()
	fake := &fakeTestGo{answer: func(arguments []string) fakeAnswer {
		return fakeAnswer{stream: streamOf(t, "plain.jsonl", packagesNamed(arguments)...)}
	}}
	result := runPlan(t, Plan{
		Module:    fixtureModule,
		Packages:  []string{alphaPackage, emptyPackage},
		CountOnce: true,
		Beside:    true,
		Jobs: []TestJob{
			{Name: "under exec", Packages: []string{alphaPackage}, Flags: []string{"-exec", "/wrap/run"},
				Variables: map[string]string{"EXTRA_ONLY": "a b"}},
			{Name: "exec race", Packages: []string{emptyPackage}, Race: true, Run: "^TestAdd$"},
		},
	}, fake)
	if result.exit != 0 {
		t.Fatalf("the run exited %d, want 0:\n%s", result.exit, result.stderr)
	}
	expectEqual(t, "the go tests", fake.notes(), []string{
		"start test -json -count=1 " + alphaPackage + " " + emptyPackage,
		"ended test -json -count=1 " + alphaPackage + " " + emptyPackage,
		"start test -json -count=1 -exec /wrap/run " + alphaPackage,
		"ended test -json -count=1 -exec /wrap/run " + alphaPackage,
		"start test -json -count=1 -race -run ^TestAdd$ " + emptyPackage,
		"ended test -json -count=1 -race -run ^TestAdd$ " + emptyPackage,
	})
	expectEqual(t, "the units", result.units(), []string{
		alphaPackage + " Passed",
		alphaPackage + " under exec Passed",
		emptyPackage + " Skipped",
		emptyPackage + " exec race Skipped",
	})
	for index, command := range fake.commands {
		value, set := commandVariables(command.Variables)["EXTRA_ONLY"]
		if wantSet := index == 1; set != wantSet || (set && value != "a b") {
			t.Errorf("%q was handed EXTRA_ONLY %q (set %t), and only the job under exec is, as a b", command.Arguments,
				value, set)
		}
	}
}

// TestAJobsTagsReachItsGoTestsAlone runs a plan built with one tag, whose job over alpha and manyPackage is built with
// another: the job's plain go test, manyPackage's listing and each of its shards are handed both as one word, and the
// plan's own go test its one. No go test is handed them in its environment, which the tests they run would read.
func TestAJobsTagsReachItsGoTestsAlone(t *testing.T) {
	t.Parallel()
	fake := shardFake(t, map[string]string{pinnedRun: "pinned.jsonl", secondRun: "second.jsonl", thirdRun: "third.jsonl"},
		map[string]fakeAnswer{"": {stream: streamOf(t, "plain.jsonl", alphaPackage)}})
	result := runPlan(t, Plan{
		Module:    fixtureModule,
		Packages:  []string{alphaPackage},
		Shards:    []ShardRow{manyRow},
		Cores:     4,
		Tags:      []string{IntegrationTag},
		Variables: map[string]string{"GOFLAGS": "-trimpath"},
		Jobs:      []TestJob{{Name: "ruled", Packages: []string{alphaPackage, manyPackage}, Tags: []string{"every_rule"}}},
	}, fake)
	if result.exit != 0 {
		t.Fatalf("the run exited %d, want 0:\n%s", result.exit, result.stderr)
	}
	if len(fake.commands) != 6 {
		t.Fatalf("the run started %d go tests, want the plan's own, the job's, and manyPackage's listing and three shards",
			len(fake.commands))
	}
	for index, command := range fake.commands {
		want := "-tags=every_rule,integration"
		if index == 0 {
			want = "-tags=integration"
		}
		tagged := slices.DeleteFunc(slices.Clone(command.Arguments), func(word string) bool {
			return !strings.HasPrefix(word, "-tags")
		})
		if !slices.Equal(tagged, []string{want}) {
			t.Errorf("%q was handed the tags %q, want %s once", command.Arguments, tagged, want)
		}
		if goFlags := commandVariables(command.Variables)["GOFLAGS"]; goFlags != "-trimpath" {
			t.Errorf("%q was handed GOFLAGS %q, want the plan's own", command.Arguments, goFlags)
		}
	}
}

// TestARedStopsTheJobsAfterItBeforeTheyStart fails beta before any job, and then in the first job: either way no job
// after the red starts, side by side or in series, and its units are Skipped. A job's Failure is in its own unit, and
// its rerun carries the job's tags and flags and sets its variables, as a shell reads them.
func TestARedStopsTheJobsAfterItBeforeTheyStart(t *testing.T) {
	t.Parallel()
	jobs := []TestJob{
		{Name: "under exec", Packages: []string{betaPackage}, Tags: []string{"every_rule"}, Flags: []string{"-exec", "/wrap/run"},
			Variables: map[string]string{"EXTRA_ONLY": "a b"}},
		{Name: "after", Packages: []string{alphaPackage}},
	}
	for _, given := range []struct {
		name     string
		packages []string
		units    []string
		where    string
		rerun    string
	}{
		{"a red before the jobs", []string{betaPackage}, []string{
			alphaPackage + " after Skipped", betaPackage + " Failed", betaPackage + " under exec Skipped",
		}, betaPackage, "go test -run '^TestHalf$' ./beta"},
		{"a red in a job", []string{alphaPackage}, []string{
			alphaPackage + " Passed", alphaPackage + " after Skipped", betaPackage + " under exec Failed",
		}, betaPackage + " under exec", "EXTRA_ONLY='a b' go test -tags=every_rule -exec /wrap/run -run '^TestHalf$' ./beta"},
	} {
		for _, beside := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s beside %t", given.name, beside), func(t *testing.T) {
				t.Parallel()
				fake := &fakeTestGo{answer: func(arguments []string) fakeAnswer {
					named := packagesNamed(arguments)
					if slices.Contains(named, betaPackage) {
						return fakeAnswer{stream: streamOf(t, "plain.jsonl", named...), exit: 1}
					}
					return fakeAnswer{stream: streamOf(t, "plain.jsonl", named...)}
				}}
				result := runPlan(t, Plan{Module: fixtureModule, Packages: given.packages, Beside: beside, Jobs: jobs},
					fake)
				// alpha starts only as the plain run's, never as the job after the red.
				alphaStarts, wantStarts := 0, 0
				for _, note := range fake.notes() {
					if strings.HasPrefix(note, "start ") && strings.HasSuffix(note, " "+alphaPackage) {
						alphaStarts++
					}
				}
				if slices.Contains(given.packages, alphaPackage) {
					wantStarts = 1
				}
				if alphaStarts != wantStarts {
					t.Errorf("alpha started %d times, want %d: %q", alphaStarts, wantStarts, fake.notes())
				}
				expectEqual(t, "the units", result.units(), given.units)
				failures := result.failures()
				if result.exit != 1 || len(failures) == 0 {
					t.Fatalf("the run exited %d with %d Failures, want 1 and beta's", result.exit, len(failures))
				}
				if said := said(failures[0]); !strings.HasPrefix(said, given.where+" | TestHalf |") ||
					!strings.HasSuffix(said, " | "+given.rerun) {
					t.Errorf("the first Failure reads %q, want it in %s rerun by %s", said, given.where, given.rerun)
				}
			})
		}
	}
}

// TestAJobUnderReplayNoneReadsNothingKept runs a job naming its own `GOCACHEPROG` under STEWARD_REPLAY None: its go
// test is handed an empty one and -count=1, as every other go test of the run is.
func TestAJobUnderReplayNoneReadsNothingKept(t *testing.T) {
	t.Parallel()
	fake := &fakeTestGo{answer: func(arguments []string) fakeAnswer {
		return fakeAnswer{stream: streamOf(t, "plain.jsonl", packagesNamed(arguments)...)}
	}}
	plan := Plan{Jobs: []TestJob{{Name: "kept", Packages: []string{alphaPackage},
		Variables: map[string]string{"GOCACHEPROG": "/project/program"}}}}
	result := runPlanWith(t, plan, fake, planOptions{variables: map[string]string{"STEWARD_REPLAY": "None",
		"GOCACHEPROG": runnerCacheProgram}})
	if result.exit != 0 || len(fake.commands) != 1 {
		t.Fatalf("the run exited %d after %d go tests, want 0 after 1:\n%s", result.exit, len(fake.commands),
			result.stderr)
	}
	if program, set := cacheProgramOf(fake.commands[0]); !set || program != "" ||
		!slices.Contains(fake.commands[0].Arguments, "-count=1") {
		t.Errorf("the job ran %q with `GOCACHEPROG` %q (set %t), want -count=1 and it set empty",
			fake.commands[0].Arguments, program, set)
	}
	if plan.Jobs[0].Variables["GOCACHEPROG"] != "/project/program" {
		t.Errorf("RunTests changed the job it was handed: %v", plan.Jobs[0].Variables)
	}
}

// TestAJobsShardedPackageRunsInItsShardsWithItsVariables runs manyPackage in its shards in the plain run, then again
// in a job beside alpha, with a variable only the job's tests see: the job's listing, every one of its shards and its
// alpha go test carry it, and no go test of the plain run does. Each of the job's shards is a unit of the job's name
// with the shard it ran as, and they run on the plan's threads unless the job's variables set GOMAXPROCS, which wins
// as the plan's would.
func TestAJobsShardedPackageRunsInItsShardsWithItsVariables(t *testing.T) {
	t.Parallel()
	for _, given := range []struct {
		name      string
		variables map[string]string
		threads   string
	}{
		{"on the plan's threads", map[string]string{"WHOLE_TREE": "on"}, "2"},
		{"on the job's threads", map[string]string{"WHOLE_TREE": "on", "GOMAXPROCS": "3"}, "3"},
	} {
		t.Run(given.name, func(t *testing.T) {
			t.Parallel()
			fake := shardFake(t, map[string]string{pinnedRun: "pinned.jsonl", secondRun: "second.jsonl",
				thirdRun: "third.jsonl"}, map[string]fakeAnswer{"": {stream: streamOf(t, "plain.jsonl", alphaPackage)}})
			result := runPlan(t, Plan{
				Module:    fixtureModule,
				Packages:  []string{alphaPackage, manyPackage},
				Shards:    []ShardRow{manyRow},
				Cores:     4,
				CountOnce: true,
				Jobs: []TestJob{{Name: "whole tree", Packages: []string{alphaPackage, manyPackage},
					Variables: given.variables}},
			}, fake)
			if result.exit != 0 || len(result.failures()) != 0 {
				t.Fatalf("the run exited %d with Failures %q, want 0 and none", result.exit, result.saidFailures())
			}
			expectEqual(t, "the units", result.units(), slices.Concat(
				[]string{alphaPackage + " Passed", alphaPackage + " whole tree Passed"},
				manyShards(manyPackage, "Passed", "Passed", "Passed"),
				manyShards(manyPackage+" whole tree", "Passed", "Passed", "Passed")))
			// The plain run is alpha's go test, the listing and three shards, all before the job's pass starts.
			if len(fake.commands) != 10 {
				t.Fatalf("the run started %d go tests, want the plain run's 5 and the job's 5", len(fake.commands))
			}
			for index, command := range fake.commands {
				variables, inJob := commandVariables(command.Variables), index >= 5
				for name, value := range given.variables {
					if got, set := variables[name]; inJob && (!set || got != value) {
						t.Errorf("the job's %q was handed %s %q (set %t), want %q", command.Arguments, name, got, set,
							value)
					}
				}
				if _, set := variables["WHOLE_TREE"]; !inJob && set {
					t.Errorf("the plain run's %q was handed WHOLE_TREE, which only the job's tests see",
						command.Arguments)
				}
				if threads := variables["GOMAXPROCS"]; inJob && runOf(command.Arguments) != "" &&
					threads != given.threads {
					t.Errorf("the job's shard %q ran with GOMAXPROCS %q, want %q", command.Arguments, threads,
						given.threads)
				}
			}
		})
	}
}

// TestAJobsShardsAreProvedToRunItsListingOnce runs manyPackage in a job alone, under a wrapper and with a variable,
// its third shard never running ExampleTwice: the gap is a Failure in the job's unit, whose rerun carries the job's
// flags and sets its variables, and the step fails, though each shard passed.
func TestAJobsShardsAreProvedToRunItsListingOnce(t *testing.T) {
	t.Parallel()
	fake := shardFake(t, map[string]string{pinnedRun: "pinned.jsonl", secondRun: "second.jsonl",
		thirdRun: "third-short.jsonl"}, nil)
	result := runPlan(t, Plan{Module: fixtureModule, Shards: []ShardRow{manyRow}, Jobs: []TestJob{{
		Name: "whole tree", Packages: []string{manyPackage}, Flags: []string{"-exec", "/wrap/run"},
		Variables: map[string]string{"WHOLE_TREE": "on"},
	}}}, fake)
	expectEqual(t, "the Failures", result.saidFailures(), []string{
		manyPackage + " whole tree | ExampleTwice | ExampleTwice in " + manyPackage + " ran in no shard, so its " +
			"shards didn't run each listed test exactly once | WHOLE_TREE=on go test -exec /wrap/run " +
			"-run '^ExampleTwice$' ./many",
	})
	expectEqual(t, "the units", result.units(), manyShards(manyPackage+" whole tree", "Passed", "Passed", "Passed"))
	for _, command := range fake.commands {
		if !slices.Contains(command.Arguments, "-exec") {
			t.Errorf("%q runs without the job's flags", command.Arguments)
		}
	}
	if result.exit != 1 || result.stepOutcome() != report.StepFailed {
		t.Errorf("the run exited %d with its step %s, want 1 and Failed", result.exit, result.stepOutcome())
	}
}

// TestAJobsShardedPackageRunsUnderItsRace runs manyPackage in a job under -race: its listing and every shard carry
// -race, and its shards are units of the job's name.
func TestAJobsShardedPackageRunsUnderItsRace(t *testing.T) {
	t.Parallel()
	fake := shardFake(t, map[string]string{pinnedRun: "pinned.jsonl", secondRun: "second.jsonl",
		thirdRun: "third.jsonl"}, nil)
	result := runPlan(t, Plan{Module: fixtureModule, Shards: []ShardRow{manyRow},
		Jobs: []TestJob{{Name: "raced", Packages: []string{manyPackage}, Race: true}}}, fake)
	if result.exit != 0 || len(fake.commands) != 4 {
		t.Fatalf("the run exited %d after %d go tests, want 0 after the listing and 3 shards:\n%s", result.exit,
			len(fake.commands), result.stderr)
	}
	for _, command := range fake.commands {
		if !isRace(command.Arguments) {
			t.Errorf("%q runs without -race", command.Arguments)
		}
	}
	expectEqual(t, "the units", result.units(), manyShards(manyPackage+" raced", "Passed", "Passed", "Passed"))
}

// TestAnUnshardedJobRunsAShardedPackageWhole runs manyPackage, which has a shard row, in an Unsharded job: one go test
// with no listing, carrying the job's -exec wrapper, -race and its -run of a few tests, and one unit of the job's name,
// since a wrapper that chooses the tests its binaries run can't be split into shards.
func TestAnUnshardedJobRunsAShardedPackageWhole(t *testing.T) {
	t.Parallel()
	fake := shardFake(t, map[string]string{secondRun: "second.jsonl"}, nil)
	result := runPlan(t, Plan{Module: fixtureModule, Shards: []ShardRow{manyRow}, Jobs: []TestJob{{
		Name: "wrapped", Packages: []string{manyPackage}, Unsharded: true, Race: true, Run: secondRun,
		Flags: []string{"-exec", "/wrapper"},
	}}}, fake)
	if result.exit != 0 || len(fake.commands) != 1 {
		t.Fatalf("the run exited %d after %d go tests, want 0 after one:\n%s", result.exit, len(fake.commands),
			result.stderr)
	}
	expectEqual(t, "the go test", fake.commands[0].Arguments,
		[]string{"test", "-json", "-exec", "/wrapper", "-race", "-run", secondRun, manyPackage})
	expectEqual(t, "the units", result.units(), []string{manyPackage + " wrapped Passed"})
}

// TestJobsThatCantRunAsDeclaredAreRefused refuses a plan's jobs before any go test: a job with no name, one opening
// with a dash, two of one name, one with no package, an empty one or a pattern, a -run that doesn't compile, a -run
// beside a sharded package, or a unit a pass already names; shards on fewer than no threads; and tags go can't be
// handed as one word, an empty one, one with a dash, one twice, or a -tags among the plan's flags or a job's, which
// would replace the plan's own Tags, and a job's tag the plan builds with already.
func TestJobsThatCantRunAsDeclaredAreRefused(t *testing.T) {
	t.Parallel()
	job := func(name string, packages ...string) TestJob { return TestJob{Name: name, Packages: packages} }
	for _, given := range []struct {
		name   string
		plan   Plan
		refuse string
	}{
		{"no name", Plan{Jobs: []TestJob{job(" ", alphaPackage)}}, "a test job has no name"},
		{"a dash", Plan{Jobs: []TestJob{job("-race", alphaPackage)}}, "opens its name with a dash"},
		{"a name twice", Plan{Jobs: []TestJob{job("again", alphaPackage), job("again", betaPackage)}},
			`two test jobs are named "again"`},
		{"no package", Plan{Jobs: []TestJob{job("none")}}, `the test job "none" names no package`},
		{"an empty package", Plan{Jobs: []TestJob{job("empty", "")}}, "names an empty package"},
		{"a relative pattern", Plan{Jobs: []TestJob{job("every", "./...")}}, "names the pattern ./..."},
		{"a pattern of a module", Plan{Jobs: []TestJob{job("every", fixtureModule+"/...")}},
			"names the pattern " + fixtureModule + "/..."},
		{"all", Plan{Jobs: []TestJob{job("every", "all")}}, "names the pattern all"},
		{"a run that doesn't compile", Plan{Jobs: []TestJob{{Name: "broken", Packages: []string{alphaPackage},
			Run: "^(Test"}}}, "doesn't compile"},
		{"a pass's unit", Plan{
			Passes: []Pass{{Name: "wave 1", Tests: []NamedTest{{Package: alphaPackage, Test: "TestAdd"}}}},
			Jobs:   []TestJob{job("TestAdd", alphaPackage)},
		}, `runs ` + alphaPackage + ` TestAdd, which the pass "wave 1" runs already`},
		{"a run beside a sharded package", Plan{Shards: []ShardRow{manyRow}, Jobs: []TestJob{{Name: "some",
			Packages: []string{alphaPackage, manyPackage}, Run: "^TestAlpha$"}}},
			`runs ` + manyPackage + `, which is sharded, with the -run "^TestAlpha$"`},
		{"shards on fewer than no threads", Plan{ShardGoMaxProcs: -1}, "GOMAXPROCS -1"},
		{"tags among a test job's flags", Plan{Tags: []string{IntegrationTag}, Jobs: []TestJob{{Name: "tagged",
			Packages: []string{alphaPackage}, Flags: []string{"-tags", "planted"}}}},
			`the test job "tagged"'s flags hand go -tags`},
		{"a test job's tag with a dash", Plan{Jobs: []TestJob{{Name: "tagged", Packages: []string{alphaPackage},
			Tags: []string{"web-browser"}}}}, `the test job "tagged"'s tag "web-browser" isn't a build tag`},
		{"a test job's tag the plan builds with", Plan{Tags: []string{IntegrationTag}, Jobs: []TestJob{{Name: "tagged",
			Packages: []string{alphaPackage}, Tags: []string{IntegrationTag}}}},
			`the test job "tagged"'s tags name integration, which the plan builds every go test with`},
		{"tags among the plan's flags", Plan{Flags: []string{"-work", "--tags=planted"}},
			"the plan's flags hand go --tags=planted"},
		{"a tag with a dash", Plan{Tags: []string{"web-browser"}}, `the plan's tag "web-browser" isn't a build tag`},
		{"an empty tag", Plan{Tags: []string{IntegrationTag, ""}}, "the plan's tags hold an empty one"},
		{"a tag twice", Plan{Tags: []string{IntegrationTag, IntegrationTag}}, "the plan's tags name integration twice"},
	} {
		t.Run(given.name, func(t *testing.T) {
			t.Parallel()
			if _, failure := testPasses(given.plan); failure == nil || !strings.Contains(failure.Error(), given.refuse) {
				t.Errorf("the plan was answered %v, want a refusal saying %q", failure, given.refuse)
			}
		})
	}
}

// TestEveryRedPackageWritesItsFailures reads one go test whose stream holds beta's red, then broken's, which didn't
// build, and panics', then alpha passing. The stop is beta's, and the run's red its reason, but the stream reads on
// for reds: broken and panics are Failed with their Failures after beta's, in the stream's order, panics' tests
// counted, and alpha, which passed after the stop, stays Skipped.
func TestEveryRedPackageWritesItsFailures(t *testing.T) {
	t.Parallel()
	brokenPackage, panicsPackage := fixtureModule+"/broken", fixtureModule+"/panics"
	fake := &fakeTestGo{answer: func([]string) fakeAnswer {
		return fakeAnswer{stream: streamOf(t, "plain.jsonl", betaPackage) + streamOf(t, "broken.jsonl", brokenPackage) +
			streamOf(t, "panics.jsonl", panicsPackage) + streamOf(t, "plain.jsonl", alphaPackage), exit: 1}
	}}
	result := runPlan(t, Plan{
		Module:   fixtureModule,
		Packages: []string{betaPackage, brokenPackage, panicsPackage, alphaPackage},
	}, fake)
	expectEqual(t, "the units", result.units(), []string{
		alphaPackage + " Skipped",
		betaPackage + " Failed",
		brokenPackage + " Failed",
		panicsPackage + " Failed",
	})
	wheres := []string{}
	for _, failure := range result.failures() {
		test := "-"
		if failure.Test != nil {
			test = *failure.Test
		}
		wheres = append(wheres, *failure.Where+" "+test)
	}
	expectEqual(t, "the Failures", wheres, []string{
		betaPackage + " TestHalf",
		betaPackage + " TestHalfOfNothing/two",
		brokenPackage + " -",
		panicsPackage + " TestPanics",
	})
	if want := betaPackage + " failed: TestHalf, TestHalfOfNothing/two"; result.ran.Red != want {
		t.Errorf("the red reads %q, want the first's, %q", result.ran.Red, want)
	}
	expectEqual(t, "the counts", result.counts(), testCounts(2, 4, 0, 0))
}

// floodStream is a go test's stream of packages, each failing tests failing top-level tests and then its package.
func floodStream(packages []string, tests int) string {
	stream := ""
	for _, importPath := range packages {
		for index := range tests {
			stream += fmt.Sprintf(`{"Action":"fail","Package":%q,"Test":"TestFlood%02d"}`+"\n", importPath, index)
		}
		stream += fmt.Sprintf(`{"Action":"fail","Package":%q}`+"\n", importPath)
	}
	return stream
}

// TestTheRedsKeepToTheirBoundOnFailures reads three packages of twenty failing tests each in one go test: the first
// two write a Failure for each, the third its first ten, which reaches the bound of 50, and one Failure more names the
// third, whose other ten passed the bound, so the report keeps inside its own bound on Failures.
func TestTheRedsKeepToTheirBoundOnFailures(t *testing.T) {
	t.Parallel()
	packages := []string{fixtureModule + "/flood1", fixtureModule + "/flood2", fixtureModule + "/flood3"}
	fake := &fakeTestGo{answer: func([]string) fakeAnswer {
		return fakeAnswer{stream: floodStream(packages, failedTestsShown), exit: 1}
	}}
	result := runPlan(t, Plan{Module: fixtureModule, Packages: packages}, fake)
	failures := result.failures()
	if len(failures) != redFailuresBound+1 {
		t.Fatalf("the reds wrote %d Failures, want the bound's %d and one more", len(failures), redFailuresBound+1)
	}
	if last := failures[len(failures)-1]; last.Where != nil || last.Message != fmt.Sprintf(
		"and 10 more Failures of %s, past the %d the run's reds write", packages[2], redFailuresBound) {
		t.Errorf("the last Failure reads %q", said(last))
	}
	if where := *failures[redFailuresBound-1].Where; where != packages[2] {
		t.Errorf("the last Failure within the bound is in %s, want the third package's", where)
	}
}

// TestAShardsGapsPastTheBoundAreCounted runs the flood's three packages beside manyPackage in shards. The pinned and
// third shards pass first, the third never running ExampleTwice; then the flood goes red, filling the bound; then the
// second shard fails after the stop. Its failed test and its package's gap pass the bound too, so the one Failure more
// counts them with the flood's, naming both units.
func TestAShardsGapsPastTheBoundAreCounted(t *testing.T) {
	t.Parallel()
	packages := []string{fixtureModule + "/flood1", fixtureModule + "/flood2", fixtureModule + "/flood3"}
	pinnedEnded, thirdEnded, secondStarted, floodEnded := make(chan struct{}), make(chan struct{}),
		make(chan struct{}), make(chan struct{})
	shardsReady := make(chan struct{})
	go func() {
		<-pinnedEnded
		<-thirdEnded
		<-secondStarted
		close(shardsReady)
	}()
	fake := shardFake(t, map[string]string{}, map[string]fakeAnswer{
		"":        {stream: floodStream(packages, failedTestsShown), exit: 1, await: shardsReady, finished: floodEnded},
		pinnedRun: {stream: streamOf(t, "shards/pinned.jsonl", manyPackage), finished: pinnedEnded},
		secondRun: {stream: streamOf(t, "shards/second-red.jsonl", manyPackage), exit: 1, announce: secondStarted,
			await: floodEnded},
		thirdRun: {stream: streamOf(t, "shards/third-short.jsonl", manyPackage), finished: thirdEnded},
	})
	result := runPlan(t, Plan{Module: fixtureModule, Packages: append(slices.Clone(packages), manyPackage),
		Shards: []ShardRow{manyRow}, Beside: true}, fake)
	failures := result.failures()
	if len(failures) != redFailuresBound+1 {
		t.Fatalf("the reds wrote %d Failures, want the bound's %d and one more", len(failures), redFailuresBound+1)
	}
	if last := failures[len(failures)-1]; last.Message != fmt.Sprintf(
		"and 12 more Failures of %s, %s, past the %d the run's reds write", packages[2], manyPackage, redFailuresBound) {
		t.Errorf("the last Failure reads %q", said(last))
	}
}

// accountOf is a package's account once it has read events, each a test's line of output.
func accountOf(events ...testEvent) *packageAccount {
	account := &packageAccount{}
	for _, event := range events {
		event.Action = "output"
		event.Output += "\n"
		account.read(event)
	}
	return account
}

// raceReport is a race report of frames lines between its rules, as the race detector prints it.
func raceReport(test string, frames int) []testEvent {
	events := []testEvent{{Test: test, Output: raceReportRule}, {Test: test, Output: raceReportStart}}
	for index := range frames {
		events = append(events, testEvent{Test: test, Output: fmt.Sprintf("  frame %d of %s", index, test)})
	}
	return append(events, testEvent{Test: test, Output: raceReportRule})
}

// TestARacyTestsFailureOpensWithItsFirstRaceReports reads a test that printed a flood of race reports before it
// failed: its Failure holds the report's 30 lines, opening with the first report from its rule, cut at the end of
// the reports with how many lines were cut, then its own last lines. A test whose own lines hold no report opens with
// the package's first, and a package with no race keeps a test's own lines as they are.
func TestARacyTestsFailureOpensWithItsFirstRaceReports(t *testing.T) {
	t.Parallel()
	events := []testEvent{}
	for range 3 {
		events = append(events, raceReport("TestFlood", 30)...)
	}
	events = append(events, testEvent{Test: "TestFlood", Output: "    testing.go:1867: race detected during execution of test"},
		testEvent{Test: "TestFlood", Output: "--- FAIL: TestFlood (0.00s)"},
		testEvent{Test: "TestCalm", Output: "    calm_test.go:9: race detected during execution of test"})
	account := accountOf(events...)
	lines := report.FailureLines(account.failureLines("TestFlood"))
	if len(lines) != failureLinesBound || lines[0] != raceReportRule || lines[1] != raceReportStart ||
		lines[2] != "  frame 0 of TestFlood" {
		t.Fatalf("the flood's Failure doesn't open with its first report whole:\n%s", strings.Join(lines, "\n"))
	}
	expectEqual(t, "the flood's last lines", lines[27:], []string{
		"[the last 72 lines of race reports cut, from 99]",
		"    testing.go:1867: race detected during execution of test",
		"--- FAIL: TestFlood (0.00s)",
	})
	calm := account.failureLines("TestCalm")
	if len(calm) != failureLinesBound || calm[1] != raceReportStart ||
		calm[failureLinesBound-1] != "    calm_test.go:9: race detected during execution of test" {
		t.Errorf("a test whose own lines hold no report doesn't open with the package's first:\n%s",
			strings.Join(calm, "\n"))
	}
	quiet := accountOf(testEvent{Test: "TestQuiet", Output: "    quiet_test.go:3: wrong"})
	expectEqual(t, "a test's lines with no race", quiet.failureLines("TestQuiet"), []string{"    quiet_test.go:3: wrong"})
}
