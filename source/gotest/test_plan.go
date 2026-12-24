package gotest

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/system-inc/steward-go/source/performance"
)

// RaceRunSeparator divides a race token's package from its run when the token is written as one word,
// `<package>@<run>`, as a project's list of race tokens may keep them. No import path holds it.
const RaceRunSeparator = "@"

// RaceToken is one package whose tests run a second time under the race detector: a concurrency test catches its
// race only there, and the plain run goes without it. A token runs the whole package, or only the tests its Run
// selects, for a package whose every test under -race would take too long.
type RaceToken struct {
	// Package is the package's import path, as go test names it in its events.
	Package string
	// Run is a -run pattern selecting the tests that run under -race, empty for every test of the package.
	Run string
}

// ParseRaceToken reads a token written as one word: the import path, then, when only some tests run, the separator
// and the run. The run is everything after the first separator, so a pattern may hold one of its own.
func ParseRaceToken(word string) RaceToken {
	importPath, run, _ := strings.Cut(word, RaceRunSeparator)
	return RaceToken{Package: importPath, Run: run}
}

// String writes the token as one word, as ParseRaceToken reads it.
func (token RaceToken) String() string {
	if token.Run == "" {
		return token.Package
	}
	return token.Package + RaceRunSeparator + token.Run
}

// Plan is one Test step's go test runs, as plain data: what RunTests runs, under which flags, in which order, and
// whether its jobs run side by side.
type Plan struct {
	// Directory is where every go test runs, relative to the project's root with forward slashes, the module's own
	// directory. Empty is the root.
	Directory string
	// Module is the module's path, so a Rerun names a package by its directory, `./<directory>`, as a person types it.
	// Empty names it by its import path, which go test reads as well.
	Module string
	// Packages are the import paths whose tests run, as go list names them: never a pattern, since a package a job was
	// handed and never reported is judged by its name, and a pattern names none. ListPackages lists every package of a
	// module, for a step that runs them all.
	Packages []string
	// Races are the packages whose tests run again under -race. Each token's package is an import path, as in Packages.
	Races []RaceToken
	// Shards are the packages whose tests run as several go tests side by side, each a shard of their top-level tests,
	// for a package whose test binary is slow alone. A row runs for a package of Packages, for a race token with no run
	// whose package it names, under -race, and for a test job naming its package, with the job's flags and variables;
	// a row whose package none of them names is not run.
	Shards []ShardRow
	// Cores is how many cores the step's go tests may take, which a shard row asking for 0 shards is dealt one shard
	// per two of. Zero is every core Go's runtime knows of.
	Cores int
	// ShardGoMaxProcs is the GOMAXPROCS each shard's go test runs with. Zero chooses: with Beside unset, a sharded
	// package's shards are all that runs, so they share Cores, each Cores over the package's dealt shards and at least
	// 2; with Beside set, 2, since other jobs run beside them. The plan's Variables setting GOMAXPROCS still wins, since
	// they set it for every go test, shards among them. A row asking for 0 shards is dealt one per two Cores whatever
	// this says.
	ShardGoMaxProcs int
	// Platform is the operating system the tests are built for, as GOOS names it, which a shard pin naming one holds
	// on alone. Empty is the GOOS of Variables when it sets one, else the steward's own.
	Platform string
	// First are the packages expected to rerun, run in a first pass before the rest, so a change's own packages report
	// in seconds and a red among them stops the run before the rest starts. A race token whose package is here runs in
	// the first pass too, and so does a sharded package. A package here that isn't in Packages or Races is not run.
	First []string
	// Passes are ordered passes run before First and the rest, each only once every pass before it has ended and
	// nothing is red, so a red in one stops every pass after it through the run's one stop. Each names its own tests
	// or packages, with their own -run and -skip, and the named tests of earlier passes it waits on. A plan with no
	// passes runs as it did before they were added.
	Passes []Pass
	// Jobs are extra go tests run after the first pass and the rest, one after another in the order given, each only
	// once everything before it has ended and nothing is red, so a red anywhere before stops every job before it
	// starts, and a red in one stops the jobs after it. Each is a go test of its own, with its own flags and variables.
	Jobs []TestJob
	// Beside runs a pass's jobs side by side, each its own go test, so the pass takes about as long as its longest job.
	// Unset, they run one after another, and a red stops every job after it before it starts.
	Beside bool
	// Timeout is go test's -timeout for each package's test binary; zero leaves go's own default. It bounds every
	// unit, with a budget or without.
	Timeout time.Duration
	// Budgets are how long units, or top-level tests of them, take on the project's reference machine, each judged by
	// the box's load as the run started, as QuietLoadPerCore says. A unit with no budget is judged by its tests and
	// Timeout alone. A budget naming no unit the plan runs is refused, so a misspelt one never goes unjudged unseen.
	Budgets []UnitBudget
	// Sampler reads the box's load for Budgets, once before the first go test starts and once after the last pass
	// ends, each read written as a Metric LoadMetrics declares; the read at the end judges nothing. Nil leaves the load unknown, and a box whose load is
	// unknown is never called quiet, so a unit past its budget ends the run NotNow and never red, as the step says on
	// its standard output. A project whose boxes are Macs hands one that fills Load, such as performance.LoadSampler,
	// since performance.DefaultSampler is refused there, or its budgets can never fail a step.
	Sampler performance.Sampler
	// CountOnce gives every go test -count=1, so no result is replayed from Go's test cache: the run for a cache that
	// can't be trusted. Unset, a package whose inputs didn't change replays, unless the run's STEWARD_REPLAY is None,
	// which RunTests holds to -count=1 too, as Plan.replaysNothing says, or its run reason is Warm or ReleaseCandidate,
	// which RunTests holds to -count=1 alone, as RunsEveryTest says.
	CountOnce bool
	// Tags are the build tags every go test of the plan is built with (tags.go). A tier's step leaves them empty and
	// runs its plan through RunTier, which builds each tier with its own tag, and refuses Tags of the plan's. Each go
	// test is handed them as one word, `-tags=<tag>,<tag>`, sorted, after its timeout and count and before Flags: the
	// plain run, the race runs, each pass, each test job, with the job's own Tags in the word and before its own flags,
	// a sharded package's listing and each of its shards, and each Failure's rerun, so a person's rerun builds the test
	// it names. A -tags among Flags or a job's Flags is refused, since a second -tags replaces the first, and so are
	// Tags under a TestCommand, which carries -race and -run alone. Empty builds with no tag.
	Tags []string
	// Flags are any other flags every go test gets, after the plan's own and before the packages, such as -work.
	Flags []string
	// TestLogBound is how many bytes a tested package's test log may hold as go wrote it, before any trim, which
	// TestsRan.JudgeLogSizes holds each package that ran to: past it, the package fails, naming its log's largest path
	// prefixes. Zero holds none, and no bound is set for a project, since what a package's tests should read is its
	// own: a type checker's read far more than a parser's. Its logs are read through TestLogs, from work directories
	// kept with -work, so a plan that sets it keeps them.
	TestLogBound uint64
	// RootReaders are the packages whose tests read their module's root folder on purpose, each with the reason. Go runs
	// such a package again whenever a file is added at the root. A list, an empty one too, holds the plan to it: a
	// package that reads the root and isn't on it fails the step, and so does one on it that no longer does. Nil keeps no
	// list, and each package that reads the root is a Finding (RuleReadsModuleRoot) and fails nothing.
	RootReaders []RootReader
	// Variables and Unset are the go tests' environment over the run's own, as steward.Tool takes them: the project's
	// choice of Go cache, its GOFLAGS. A run whose STEWARD_REPLAY is None hands every go test an empty `GOCACHEPROG`
	// whatever they say, as replaysNothing says why.
	Variables map[string]string
	Unset     []string
	// TestCommand, when set, is a runner's go-test command every go test runs through in place of go, but those of its
	// Uncarried packages and tests and a sharded package's listing, which run on the account's own go. Its runs are
	// read as go test's own, so units, counts, Failures and budgets read as without it, and every go test runs one
	// after another, shards among them, since the runner runs one at a time. The runner's own flags and environment
	// rule its go, so Timeout, CountOnce, Variables, Unset and a shard's thread count reach only the account's own go;
	// a plan that asks what the command can't carry, a Directory, Tags, Flags, a pass's Skip, the Tags, Flags or Variables
	// of a test job not marked Uncarried, a TestLogBound, or tests it can't carry that can't be told apart from the rest, is
	// refused, and so is a program or an end that can't be used (checkTestCommand). An Uncarried job runs on the
	// account's own go. Nil runs every go test on the account's own go.
	TestCommand *TestCommand

	// tierRuns are the go tests RunTier runs for a tier with a tag, each its packages and the -run naming exactly the
	// tier's top-level tests in them, in place of Packages, which it leaves empty; nil for every other plan.
	tierRuns []tierRun
	// packageDirectories are the directory of each package a tier's run judges, by its import path, relative to the
	// root as `./source/report`, from which a Failure's rerun is `steward test <tier> <directory>`
	// (steward.Context.TestRerun); nil for a plan RunTests is handed, whose reruns are go's own.
	packageDirectories map[string]string
}

// tierRun is one go test of a tier's run (RunTier): its packages, and the -run naming exactly the tier's top-level
// tests in them, so no test of a file without the tier's tag runs beside them.
type tierRun struct {
	packages []string
	run      string
}

// replaysNothing is the plan as a run whose STEWARD_REPLAY is None runs it, reading nothing kept: every go test given
// -count=1, so Go's test cache replays no verdict, and an empty `GOCACHEPROG`, which cmd/go reads as no program, so no
// cache program the runner hands the job answers go from what another run kept. It is set empty as
// OwnCacheEnvironment sets it, over the run's own and the plan's and every job's, and taken out of Unset, since
// steward.Tool refuses a name both set and unset. The plan it was handed is left as it was.
func (plan Plan) replaysNothing() Plan {
	plan.CountOnce = true
	variables := maps.Clone(plan.Variables)
	if variables == nil {
		variables = map[string]string{}
	}
	variables["GOCACHEPROG"] = ""
	plan.Variables = variables
	plan.Unset = slices.DeleteFunc(slices.Clone(plan.Unset), func(name string) bool { return name == "GOCACHEPROG" })
	// A job's own variables are set over the plan's, so one naming the cache program would hand it back.
	jobs := slices.Clone(plan.Jobs)
	for index := range jobs {
		if _, names := jobs[index].Variables["GOCACHEPROG"]; names {
			jobs[index].Variables = maps.Clone(jobs[index].Variables)
			delete(jobs[index].Variables, "GOCACHEPROG")
		}
	}
	plan.Jobs = jobs
	return plan
}

// testInvocation is one go test a job starts: its arguments after the program's name, the import paths it is handed,
// each of which reports or is judged unreported, and the race token it runs, when it runs under -race. A shard's
// names its package's sharded job and its index, from 1, and its run is the shard's tests. Its arguments end with its
// packages.
type testInvocation struct {
	arguments []string
	packages  []string
	race      bool
	run       string
	skip      string
	// named is the top-level test a pass's named test runs alone, whose unit is its package and its name.
	named   string
	sharded *shardedPackage
	shard   int
	// throughCommand runs it through the plan's go-test command (runThroughCommand) in place of the account's own go.
	throughCommand bool
	// job is the plan's test job it runs, nil for every other go test.
	job *TestJob
	// tiered marks a go test of a tier's run (Plan.tierRuns), whose run selects the tier's tests and whose units are
	// its packages' own, by their import paths alone.
	tiered bool
}

// unitName is a package's unit as one invocation tested it: the import path for the plain run, and after it `-race`
// and the run's pattern for a race run, so a package's race unit never takes its plain unit's name. A shard's is its
// package's one unit, whichever tests it ran. A pass's named test is its package and its name, `<package> <Test>`,
// and a pass's package run with -run or -skip carries them after its import path, so a package two passes run names
// two units. A test job's is its package and the job's name, `<package> <Name>`. A tier's run's is the import path
// alone, since its run selects the tier's tests and the step is the tier's: the package is the tier's one unit.
func (invocation testInvocation) unitName(importPath string) string {
	switch {
	case invocation.tiered:
		return importPath
	case invocation.job != nil:
		return importPath + " " + invocation.job.Name
	case invocation.named != "":
		return importPath + " " + invocation.named
	case invocation.race && (invocation.run == "" || invocation.shard > 0):
		return importPath + " -race"
	case invocation.race:
		return importPath + " -race -run " + invocation.run
	case invocation.shard > 0:
		return importPath
	}
	name := importPath
	if invocation.run != "" {
		name += " -run " + invocation.run
	}
	if invocation.skip != "" {
		name += " -skip " + invocation.skip
	}
	return name
}

// testJob is go tests run one after another, as one job of a pass: the plain run, the whole-package race run, or the
// race runs each selecting their tests; or a sharded package, whose go tests are dealt once its listing is read and
// run side by side.
type testJob struct {
	name        string
	invocations []testInvocation
	sharded     *shardedPackage
}

// testPasses sets the plan out as its passes, each a list of jobs: the plan's ordered passes, in order, then the first
// pass, of the packages and race tokens First names, when it names any the plan runs, then the rest, then each of the
// plan's test jobs, a pass of its own. An empty job is left out, and so is an empty pass.
func testPasses(plan Plan) ([][]testJob, error) {
	if slices.ContainsFunc(plan.Packages, func(importPath string) bool { return importPath == "" }) {
		return nil, errors.New("gotest: a plan's package is an import path, and one is empty")
	}
	for _, token := range plan.Races {
		if token.Package == "" {
			return nil, fmt.Errorf("gotest: the race token %q names no package", token.String())
		}
	}
	if tagsError := checkPlanTags(plan); tagsError != nil {
		return nil, tagsError
	}
	if rowsError := checkShardRows(plan.Shards); rowsError != nil {
		return nil, rowsError
	}
	if passesError := checkPasses(plan); passesError != nil {
		return nil, passesError
	}
	if jobsError := checkJobs(plan); jobsError != nil {
		return nil, jobsError
	}
	if plan.ShardGoMaxProcs < 0 {
		return nil, fmt.Errorf("gotest: the plan's shards run with GOMAXPROCS %d, and a shard runs on one thread or "+
			"more", plan.ShardGoMaxProcs)
	}
	first := func(importPath string) bool { return slices.Contains(plan.First, importPath) }
	firstPackages, restPackages := []string{}, []string{}
	for _, importPath := range plan.Packages {
		if first(importPath) {
			firstPackages = append(firstPackages, importPath)
		} else {
			restPackages = append(restPackages, importPath)
		}
	}
	firstRaces, restRaces := []RaceToken{}, []RaceToken{}
	for _, token := range plan.Races {
		if first(token.Package) {
			firstRaces = append(firstRaces, token)
		} else {
			restRaces = append(restRaces, token)
		}
	}
	passes := [][]testJob{}
	for _, pass := range plan.Passes {
		if jobs := orderedPassJobs(plan, pass); len(jobs) > 0 {
			passes = append(passes, jobs)
		}
	}
	for _, pass := range []struct {
		prefix   string
		packages []string
		races    []RaceToken
	}{
		{"first ", firstPackages, firstRaces},
		{"", restPackages, restRaces},
	} {
		if jobs := passJobs(plan, pass.prefix, pass.packages, pass.races); len(jobs) > 0 {
			passes = append(passes, jobs)
		}
	}
	if jobs := tierJobs(plan); len(jobs) > 0 {
		passes = append(passes, jobs)
	}
	return append(passes, jobPasses(plan)...), nil
}

// tierJobs are a tier's run's go tests (Plan.tierRuns), one job each, in one pass: each go test its packages under
// the plan's flags and the run naming the tier's tests in them.
func tierJobs(plan Plan) []testJob {
	flags := slices.Concat([]string{"test", "-json"}, planFlags(plan, nil))
	jobs := []testJob{}
	for index, each := range plan.tierRuns {
		jobs = append(jobs, testJob{name: fmt.Sprintf("tier %d", index+1), invocations: []testInvocation{{
			arguments: slices.Concat(flags, []string{"-run", each.run}, each.packages),
			packages:  each.packages,
			run:       each.run,
			tiered:    true,
		}}})
	}
	return jobs
}

// passJobs are one pass's jobs: its packages in one go test, each of its sharded packages in a job of its own, its
// whole-package race tokens in another go test under -race, each sharded one in a job of its own, and its race tokens
// with a run each in a go test of its own, one after another in one job. Each job's name opens with prefix, so a stop
// names the pass it was in.
func passJobs(plan Plan, prefix string, packages []string, races []RaceToken) []testJob {
	flags := slices.Concat([]string{"test", "-json"}, planFlags(plan, nil))
	jobs := []testJob{}
	plain, sharded := []string{}, []testJob{}
	for _, importPath := range packages {
		if shardRow := plan.shardRowOf(importPath); shardRow != nil {
			sharded = append(sharded, testJob{name: prefix + "sharded " + importPath,
				sharded: &shardedPackage{row: *shardRow}})
			continue
		}
		plain = append(plain, importPath)
	}
	if len(plain) > 0 {
		jobs = append(jobs, testJob{name: prefix + "tests", invocations: []testInvocation{{
			arguments: slices.Concat(flags, plain),
			packages:  plain,
		}}})
	}
	jobs = append(jobs, sharded...)
	whole, selected, raceSharded := []string{}, []testInvocation{}, []testJob{}
	for _, token := range races {
		if shardRow := plan.shardRowOf(token.Package); shardRow != nil && token.Run == "" {
			raceSharded = append(raceSharded, testJob{name: prefix + "race sharded " + token.Package,
				sharded: &shardedPackage{row: *shardRow, race: true}})
			continue
		}
		if token.Run == "" {
			whole = append(whole, token.Package)
			continue
		}
		selected = append(selected, testInvocation{
			arguments: slices.Concat(flags, []string{"-race", "-run", token.Run, token.Package}),
			packages:  []string{token.Package},
			race:      true,
			run:       token.Run,
		})
	}
	if len(whole) > 0 {
		jobs = append(jobs, testJob{name: prefix + "race", invocations: []testInvocation{{
			arguments: slices.Concat(flags, []string{"-race"}, whole),
			packages:  whole,
			race:      true,
		}}})
	}
	jobs = append(jobs, raceSharded...)
	if len(selected) > 0 {
		jobs = append(jobs, testJob{name: prefix + "race runs", invocations: selected})
	}
	return jobs
}
