package gotest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// failedTestsShown is how many failed tests of a red package get a Failure of their own; the rest are named in one
// more, so a package whose every test failed can't fill the report's bound on Failures.
const failedTestsShown = 20

// redFailuresBound is how many Failures the run's red packages write together, their failed tests, their failures
// outside any test and their shards' gaps, in the order the streams said them, so a run where many packages went red
// keeps well inside the report's bound of 100 Failures, which every step of the run shares. What passes it is named in
// one Failure more.
const redFailuresBound = 50

// The reasons a Skipped unit gives for not running (libraries/nexus/source/steward/contract/Commands.md, Arguments,
// `--all`), each written only on a Local run, as steward.Context.Unit writes them.
const (
	// NotRunAtFirstFailure is a unit the run's stop at its first failure kept from running.
	NotRunAtFirstFailure = "not run: the run stopped at its first failure"
	// NotRunWithoutTestFiles is a package with no test files, which go test skips.
	NotRunWithoutTestFiles = "not run: the package has no test files"
	// NotRunModuleMissing is a unit that didn't run because the box's module cache lacks a module the run needs, the
	// box's gap and never the change's.
	NotRunModuleMissing = "not run: a module the run needs is missing from this box"
	// NotRunRefused is a unit a refusal kept from running, such as the runner's go-test command refusing a go test.
	NotRunRefused = "not run: the run was refused"
	// NotRunHeld is a unit a hold kept from running, such as a tool the box lacks.
	NotRunHeld = "not run: the run was held"
	// NotRunDeadlinePassed is a unit the command's deadline kept from running.
	NotRunDeadlinePassed = "not run: the run's deadline passed"
	// NotRunGoTestNotStarted is a unit a go test that couldn't be started kept from running.
	NotRunGoTestNotStarted = "not run: its go test couldn't start"
	// NotRunGoTestUnreported is a package its go test was handed and ended without reporting, a red of its own.
	NotRunGoTestUnreported = "not run: its go test ended without reporting it"
)

// haltedReason is the reason a unit is Skipped with when failure, a go test's that wasn't a red, stopped the run: a
// refusal, a hold, or a go test that couldn't be started.
func haltedReason(failure error) string {
	switch {
	case steward.IsRefusal(failure):
		return NotRunRefused
	case steward.IsNotNow(failure):
		return NotRunHeld
	}
	return NotRunGoTestNotStarted
}

// TestsRan is what RunTests ran, beside how it ended, with its units held for WriteUnits to write.
type TestsRan struct {
	// Runs are each go test that started, in the plan's order, with what it printed on standard output, a race run's
	// marked Race: what ExplainReruns reads to say why each package ran. A go test stopped part way holds what it
	// printed until then.
	Runs []TestRun
	// Units are every unit the run read, in the order it read them, then every unit never judged, Skipped: held
	// unwritten, so each is written once and whole, with its Why, by WriteUnits.
	Units []TestUnit
	// Red is why the run went red at its first red, where it stopped unless --all ran it on, empty when nothing went
	// red.
	Red string
	// Passed, Failed and Skipped are the tests the run ran, by how each ended, and Replayed the tests Go's test cache
	// replayed that its kept run passed, as RunTests wrote them under the standard count names.
	Passed   uint64
	Failed   uint64
	Skipped  uint64
	Replayed uint64

	// written is set by the first WriteUnits, shared by every copy of the TestsRan, so a unit is never written twice.
	written *atomic.Bool
	// logBound is the plan's TestLogBound, and logsJudged is set by the first JudgeLogSizes, shared as written is, so
	// a package's size is never written twice.
	logBound   uint64
	logsJudged *atomic.Bool
}

// TestUnit is one unit RunTests read, held unwritten, with what a Rerun is matched to it by.
type TestUnit struct {
	// Unit is the unit as the report will say it, its Why unset.
	Unit report.UnitEnded
	// Run is the index in TestsRan.Runs of the go test that reported it, or that was handed it when it was never
	// judged; -1 for one handed to a go test that never started. A go test is one run, since it names one work
	// directory.
	Run int
	// Package is the import path of the package that produced it: a shard's is its package's.
	Package string
}

// ErrUnitsWritten is answered by a WriteUnits after the first, which writes nothing, since a unit is written once.
var ErrUnitsWritten = errors.New("gotest: the run's units are written already, and a unit is written once")

// WriteUnits writes each of the run's units to the report once, in the order RunTests read them. A unit that ran,
// Passed or Failed, carries as its Why the Why of rerunReport's Rerun for its own go test and package, when
// rerunReport holds one; a Replayed or Skipped unit never does, since it didn't run. rerunReport is ExplainReruns'
// answer to the runs as TestsRan.Runs gives them, in that order, so a Rerun's Run is a unit's, and a Rerun whose work
// directory isn't its go test's gives no Why, which catches runs handed in another order wherever they named one
// (-work); nil writes every unit with no Why. Every unit is written though one isn't taken, and the first refusal is
// answered. A second call, of this TestsRan or a copy, writes nothing and answers ErrUnitsWritten.
func (ran TestsRan) WriteUnits(stepContext *steward.Context, rerunReport *RerunReport) error {
	// A TestsRan RunTests didn't answer holds no units of a run, and nothing guards them, so it writes none.
	if ran.written == nil || !ran.written.CompareAndSwap(false, true) {
		return ErrUnitsWritten
	}
	// A unit is matched to its rerun by its go test's place in TestsRan.Runs and its package, and only when the
	// rerun names the same work directory as that go test, so a RerunReport made from the runs in another order, or from
	// other runs, gives a unit no Why rather than another's wherever the go tests named their work directories.
	type runPackage struct {
		run         int
		packageName string
	}
	reruns := map[runPackage]Rerun{}
	if rerunReport != nil {
		for _, rerun := range rerunReport.Reruns {
			reruns[runPackage{run: rerun.Run, packageName: rerun.Package}] = rerun
		}
	}
	var unwritten error
	for _, held := range ran.Units {
		unit := held.Unit
		if unit.Outcome == report.StepPassed || unit.Outcome == report.StepFailed {
			rerun, explained := reruns[runPackage{run: held.Run, packageName: held.Package}]
			if explained && held.Run < len(ran.Runs) && rerun.Work == ran.Runs[held.Run].Work {
				unit.Why = new(rerun.Why())
			}
		}
		if writeError := stepContext.Unit(unit); writeError != nil && unwritten == nil {
			unwritten = writeError
		}
	}
	return unwritten
}

// RunsEveryTest says whether a run judges everything whole, as Warm and ReleaseCandidate do: they run every step and
// replay nothing (libraries/nexus/source/steward/contract/Commands.md, verify, Verdicts kept step by step), so every go
// test they run is given -count=1 and Go's test cache replays no result, though their STEWARD_REPLAY is Kept.
func RunsEveryTest(runReason report.RunReason) bool {
	return runReason == report.RunReasonWarm || runReason == report.RunReasonReleaseCandidate
}

// stoppedAtRed is the cause a red hands the run's shared stop, so every go test it stops answers it, and what a red
// run answers. ranOn is true for a run --all ran on past its first red, which stopped nothing.
type stoppedAtRed struct {
	reason string
	ranOn  bool
}

func (red stoppedAtRed) Error() string {
	if red.ranOn {
		return "went red, and ran every test on past it as --all asks: " + red.reason
	}
	return "stopped at the first red: " + red.reason
}

// RunTests runs a plan's go tests as one step's work, through stepContext.RunTool as `go test -json`, and reads each
// package's result as a unit the moment its stream says it: Passed, Failed, Replayed for a result Go's test cache
// replayed, Skipped for a package with no tests. A race run's units are named apart from the plain run's (the import
// path, then `-race` and its run). It writes no unit: each is held in TestsRan.Units, so it can be written once and
// whole with the why ExplainReruns reads after the run, by WriteUnits. It says nothing of a package that passes: a red
// one is said through its Failures, on standard error too, and as the run ends the step says one line of its counts
// and its ten slowest units (steward.Context.TestsEnded) (libraries/nexus/source/steward/contract/Commands.md, Output).
//
// It fails fast. Every go test of the run shares one stop, handed to each as its Tool.Stop, and the first package that
// fails ends it with its reason, so every go test still running is stopped by the runner's signal to the process its
// own start returned, and every go test not yet started never starts: in series the jobs after the red, and the pass
// after the first, and every test job after it. Each red package writes Failures: one for each failed test none of
// whose subtests failed, with its own last lines, opening with its race reports under the race detector
// (packageAccount.failureLines), and the command that reruns it alone, or one for the package when it failed outside
// any test, in its build, its timeout or its process, such as a panic in a goroutine a test started, naming the tests
// that were running and how the process died (packageAccount.diedSaid, processLines). A stream reads on after the stop only for more reds, what the
// go tests had said before the stop killed them: a package that fails then is Failed, its tests counted and its
// Failures written after the first's, in the order the streams said them, while one that passes then, or hadn't
// reported by then, in the red's go test or in one it stopped, is recorded Skipped, never Passed. The reds together
// write at most redFailuresBound Failures, and one more naming what passed it. A go test that fails without a package
// saying so, or ends without reporting a package it was handed, is a red of its own, with a Failure in go's words.
//
// Under --all (steward.Context.All) a red stops nothing: every go test runs to its end, the passes and jobs after the
// red start, every package and shard is judged as it reports, each red writing its Failures, and the run answers its
// first red. A refusal, a module the box lacks, a go test that couldn't start and the deadline still stop it.
//
// A unit never judged is Skipped, with the reason the run stopped: NotRunAtFirstFailure after a red,
// NotRunModuleMissing after a module go couldn't fetch, NotRunRefused after a refusal, NotRunHeld after a hold,
// NotRunGoTestNotStarted after a go test that couldn't be started, and NotRunDeadlinePassed after the deadline. A
// package a go test ended without reporting is the red itself, NotRunGoTestUnreported. A
// package with no test files is Skipped, NotRunWithoutTestFiles. steward.Context.Unit writes a reason only on a Local
// run.
//
// A plan's test jobs (Plan.Jobs) run after the rest, each a go test of its own with its own flags and variables over
// the plan's, one after another, side by side or not, so a red anywhere before stops every job before it starts. Each
// of a job's packages is a unit of its own, `<package> <Name>`, and its Failures' reruns carry its flags and set its
// variables. A job's package with a shard row runs in shards, as below, each shard a unit of that name, its listing
// and every shard with the job's flags, variables and -race.
//
// A sharded package (Plan.Shards) is listed with `go test -list`, its top-level tests dealt into shards, and every
// shard run side by side as a go test of its own under the same stop, so a red in one stops its siblings and every
// other job. Each shard is a unit of its own, the package's name with the shard it ran as, its own outcome and
// seconds and its slowest top-level test, so a reader folds the package's shards by its name; a shard the red stopped
// is Skipped. Every test its listing holds must end exactly once across the shards, in the shard it was dealt, or each
// way they missed is a Failure naming the test and its package, written after any failing test's, and the run is red
// there. A pin its listing doesn't hold is a Failure
// too, since the plan names a test that isn't there, and a pin of another platform is set aside and said on the
// step's standard output.
//
// A plan's Budgets are judged once every go test has ended, and only of a run nothing else ended, by the box's load
// the plan's Sampler reads once before the first go test starts and once after the last pass ends. Quiet is judged at
// the start, since the run's own load isn't the box's gap. Each unit or top-level test with a budget that ran and
// passed is held to it by test2json's elapsed: within its budget it is nothing; past it on a box that started at or
// under QuietLoadPerCore it is a Failure naming it, its budget, its time and the load, and the run is red, answering
// an error saying it; past it on a box that started loaded, or whose load at the start is unknown, the answer is
// steward.NotNow naming the box as the report's Machine does and its load, and each unit past its budget with its time
// against its budget. Either way every unit is held as it reported. A unit replayed from Go's test cache, skipped or
// failed is never held to a budget, and a red run judges none, so a budget never turns a failure into NotNow. A box
// whose load at the start is unknown is never called quiet: a plan with no Sampler, or one whose read failed, can end
// NotNow and never red, and says so, so a project whose boxes are Macs, where performance.DefaultSampler is refused,
// hands a Sampler that fills Load, such as performance.LoadSampler, or its budgets never fail a step. Both reads are
// written as the Metrics LoadMetrics declares, when the project declares them, and said in a line when it doesn't. The
// read at the end judges nothing, since it holds the run's own load; it is recorded to learn from real runs whether
// boxes get busy mid-run.
//
// A run whose STEWARD_REPLAY is None reads nothing kept, and Go's test cache is a kept verdict, so every go test of
// it, a sharded package's listing among them, runs -count=1 with an empty `GOCACHEPROG`, whatever the plan says, as
// Plan.replaysNothing says why. A run whose replay is Kept hands go the plan's environment over the run's as given, and
// on Warm and ReleaseCandidate, which judge everything whole (RunsEveryTest), runs every go test -count=1 too, so Go's
// test cache replays nothing, while the cache program still reaches go, since those runs keep what they warm.
//
// A plan handed a runner's go-test command (Plan.TestCommand) runs every go test through it, one after another, but
// those of its uncarried packages and tests and a sharded package's listing, which run on the account's own go, and
// reads what the command copies of go's `go test -json` exactly as go's own. Before any go test it refuses the step
// for a program that isn't an executable file or an end that isn't an open descriptor's number of 3 or more, and
// answers an error for a plan that asks what the command can't carry, running nothing (checkTestCommand). A go test the runner refused, or that the
// command's program couldn't ask, as its own line on standard error says, refuses the step with it, and is never a
// red: no test ran.
//
// Every go test on the account's own go runs as a steward.Tool marked UnderTest, with the plan's Directory relative to
// the tree it runs in: the checkout, or the tree steward.Context.InTree names while its work runs.
//
// As it ends, however it ends, RunTests writes the step's tests under the four standard counts
// (steward.Context.TestsEnded), so a runner reads how many ran knowing nothing of the project: every test whose pass,
// fail or skip go test's events say, a subtest and the test holding it each one, as nexus's node:test kit counts, of
// every package that reported having run, Passed or Failed. A package replayed from Go's test cache ran none of its
// tests, and go's stream replays each test's end as its kept run said it, so each test that passed there counts as
// TestsReplayed, one a test, and none as passed or skipped, since Go's test cache is a content-keyed cache that holds
// what each test read, as a kept verdict does. A test of a package the red's stop kept from reporting is counted
// nowhere. A race run's tests are counted beside the plain run's, since the step ran them again; a project that wants
// each run read apart runs them as two steps. A step that ran no test writes four zeros, and so does a plan that
// doesn't read.
//
// A package whose build failed only because go couldn't fetch a module, as moduleMissing reads what go said building
// it, and a go test that failed only for one its module graph needs, are judged once their go test ends by the go.sum
// lines go reads (judgeModules). A module no line names is the change's red, a Failure naming it. Otherwise the box's
// module cache lacks it, which judged nothing of the change: the run stops as at a red and answers steward.NotNow, the
// box's gap, writing no Failure, and the package is Skipped. A package read after a red is Skipped too, and a red read
// in the same go test or before it stands, so a red is never answered as NotNow.
//
// Of a green run it says which packages' tests read their module's root folder, which go runs again whenever a file is
// added there (judgeRootReads): a Finding each, or, in a plan that keeps the list of those that do so on purpose
// (Plan.RootReaders), a Failure for each that isn't on it and each on it that no longer does, and the run answers an
// error. It reads the tests' logs, so it has go keep the folder each go test builds in (-work), removes each test
// binary there as its package ends and the folder as the go test does, unless the plan's Flags ask for -work, when the
// folders are the caller's.
//
// The step's own Context bounds everything: at its deadline every go test is stopped, and RunTests answers the
// deadline's error. A red answers an error saying it, beside its Failures. A plan that doesn't read answers an error
// and runs nothing. A run whose every test Go's test cache replayed, at least one test replayed and no unit run, a
// package with no test files counting as neither, answers steward.Replayed, so the step that answers it as its own ends
// Replayed, as a step whose every unit replayed does (Commands.md, verify, Verdicts kept step by step), naming no run it
// replayed from, since Go's test cache names none. RunChecks fails a check that answers Replayed, since only a whole
// step's verdict is kept, so a check that runs tests beside others answers nil in its place. A run of no test, or of
// packages with no test files alone, answers nil, and its step passes. Under STEWARD_REPLAY None, and on Warm and
// ReleaseCandidate, every go test runs -count=1, so Go's test cache replays nothing and the run never answers Replayed.
func RunTests(stepContext *steward.Context, plan Plan) (TestsRan, error) {
	if stepContext.Replay() == steward.ReplayNone {
		plan = plan.replaysNothing()
	}
	if RunsEveryTest(stepContext.RunReason()) {
		plan.CountOnce = true
	}
	passes, planError := testPasses(plan)
	if planError == nil {
		planError = checkBudgets(plan.Budgets, passes)
	}
	if planError == nil {
		planError = checkRootReaders(plan.RootReaders)
	}
	if planError == nil && plan.TestCommand != nil {
		planError = checkTestCommand(stepContext, plan)
	}
	if planError != nil {
		// The plan's error is the answer; a count the report refused beside it would only hide it.
		_ = stepContext.TestsEnded(steward.TestsEnded{})
		return TestsRan{Runs: []TestRun{}, Units: []TestUnit{}, written: &atomic.Bool{}, logBound: plan.TestLogBound,
			logsJudged: &atomic.Bool{}}, planError
	}
	if plan.TestCommand != nil {
		// The runner runs one go test at a time, so each job waits for the one before it.
		plan.Beside = false
		passes = throughCommand(passes, plan.TestCommand.uncarriedPackages(plan.platform()))
	}
	stop, stopAll := context.WithCancelCause(stepContext)
	defer stopAll(nil)
	runner := &testsRunner{stepContext: stepContext, plan: plan, stop: stop, stopAll: stopAll, all: stepContext.RunsPastFailure(),
		held: map[string]bool{}, streams: map[*testInvocation]*invocationStream{}, budgets: budgetsHeld(plan)}
	if said := budgetsSaid(plan); said != "" {
		_, _ = fmt.Fprint(stepContext.StandardOutput, said)
	}
	cores := coresOf(stepContext.Machine())
	startLoad := readLoad(stepContext, plan.Sampler, cores)
	for _, pass := range passes {
		if runner.isStopped() {
			break
		}
		if !plan.Beside {
			for _, job := range pass {
				runner.runJob(job)
			}
			continue
		}
		var jobs sync.WaitGroup
		for _, job := range pass {
			jobs.Go(func() { runner.runJob(job) })
		}
		jobs.Wait()
	}
	endLoad := readLoad(stepContext, plan.Sampler, cores)
	runner.writeLoads(startLoad, endLoad)

	runner.mutex.Lock()
	defer runner.mutex.Unlock()
	defer func() {
		for _, stream := range runner.streams {
			stream.removeWork()
		}
	}()
	// Every package a job was handed and that never reported, in a job the red stopped or one that never started, was
	// never judged.
	for _, pass := range passes {
		for _, job := range pass {
			if job.sharded != nil {
				runner.holdSkipped(job.sharded)
			}
			for index := range job.invocations {
				invocation := &job.invocations[index]
				for _, importPath := range invocation.packages {
					runner.holdUnit(report.UnitEnded{Name: invocation.unitName(importPath), Outcome: report.StepSkipped,
						Reason: runner.cutReason()}, importPath, invocation)
				}
			}
		}
	}
	runner.writeRedFailuresPast()
	// Budgets are judged only of a run nothing else ended and that went red nowhere, --all running it on past a red, so
	// a red is red whatever any unit's time.
	var budgetsJudged error
	if !runner.isStoppedHeld() && runner.red == "" {
		budgetsJudged = runner.judgeBudgets(startLoad)
	}
	// Whether a test reads its module's root is judged only of a green run too, since a red one is fixed and run again.
	var rootsJudged error
	if !runner.isStoppedHeld() && runner.red == "" {
		rootsJudged = runner.judgeRootReads()
	}
	runs, runIndexes := runner.runs(passes)
	ran := TestsRan{Runs: runs, Units: []TestUnit{}, Red: runner.red, Passed: runner.tests.passed,
		Failed: runner.tests.failed, Skipped: runner.tests.skipped, Replayed: runner.testsReplayed,
		written: &atomic.Bool{}, logBound: plan.TestLogBound, logsJudged: &atomic.Bool{}}
	runner.keepUnwritten(stepContext.TestsEnded(steward.TestsEnded{Passed: ran.Passed, Failed: ran.Failed,
		Skipped: ran.Skipped, Replayed: ran.Replayed, Units: runner.timedUnits()}))
	for _, held := range runner.units {
		run, started := runIndexes[held.invocation]
		if !started {
			run = -1
		}
		ran.Units = append(ran.Units, TestUnit{Unit: held.unit, Run: run, Package: held.importPath})
	}
	switch {
	case stepContext.Err() != nil:
		return ran, stepContext.Err()
	case runner.halted != nil:
		return ran, runner.halted
	case rootsJudged != nil:
		return ran, rootsJudged
	case budgetsJudged != nil:
		return ran, budgetsJudged
	case runner.red != "":
		return ran, stoppedAtRed{reason: runner.red, ranOn: runner.all}
	case runner.unwritten != nil:
		return ran, runner.unwritten
	case ran.everyTestReplayed():
		return ran, steward.Replayed()
	}
	return ran, nil
}

// everyTestReplayed says whether Go's test cache replayed the whole run: at least one test replayed, and no unit ran,
// Passed or Failed, so no test ran either, and a package that passed running no test, as `[no tests to run]` says,
// still ran its binary. A package with no test files is Skipped, and counts as neither.
func (ran TestsRan) everyTestReplayed() bool {
	if ran.Replayed == 0 {
		return false
	}
	return !slices.ContainsFunc(ran.Units, func(held TestUnit) bool {
		return held.Unit.Outcome == report.StepPassed || held.Unit.Outcome == report.StepFailed
	})
}

// testsRunner is one RunTests: its shared stop and what every job has reported, behind one mutex, since jobs side by
// side read their streams at once.
type testsRunner struct {
	stepContext *steward.Context
	plan        Plan
	stop        context.Context
	stopAll     context.CancelCauseFunc
	// all is the run's --all: a red stops nothing, and every go test runs on past it.
	all bool

	mutex sync.Mutex
	// red is why the run went red at its first red, empty until one did. It stopped there unless all.
	red string
	// halted is an error that ended the run without a red: a go test that couldn't be started, a refusal, or the
	// NotNow of a module the box's cache lacks.
	halted error
	// cut is the reason each unit never judged is Skipped with, said by what first stopped the run: a red, a module the
	// box lacks, a refusal, a hold or a go test that couldn't start. Empty for a run nothing stopped, or one the deadline
	// stopped first, which cutReason reads from the step's Context.
	cut string
	// units are every unit read, in the order read, and held every one of them by its name and its shard, so each is
	// held once.
	units []heldUnit
	held  map[string]bool
	// streams is each go test's stream once it started, by its invocation.
	streams map[*testInvocation]*invocationStream
	// unwritten is the first object the report didn't take, answered when nothing else went wrong.
	unwritten error
	// redFailures are the Failures the run's reds wrote, and redFailuresPast those past redFailuresBound, of the units
	// redUnitsPast names, in the order they came.
	redFailures     int
	redFailuresPast int
	redUnitsPast    []string
	// tests are the tests of every package that reported having run, counted as each reported, and testsReplayed
	// the tests that passed in every package Go's test cache replayed.
	tests         testsEnded
	testsReplayed uint64
	// budgets are the plan's budgets by what each holds, nil when none is judged, and timed every budgeted unit or
	// test that ran and passed, with its time.
	budgets map[budgetKey]float64
	timed   []timedUnit
}

// heldUnit is a unit read and not yet written, with the package that produced it and the go test it was handed to.
type heldUnit struct {
	unit       report.UnitEnded
	importPath string
	invocation *testInvocation
}

// isStopped says whether the run has ended early: a red, a go test that couldn't start, or the step's deadline.
func (runner *testsRunner) isStopped() bool {
	runner.mutex.Lock()
	defer runner.mutex.Unlock()
	return runner.isStoppedHeld()
}

// isStoppedHeld is isStopped with the mutex held. A red under --all stops nothing.
func (runner *testsRunner) isStoppedHeld() bool {
	return (runner.red != "" && !runner.all) || runner.halted != nil || runner.stepContext.Err() != nil
}

// cutBy keeps reason as why the units the run's stop keeps from being judged are Skipped, when nothing stopped it
// before. The mutex is held.
func (runner *testsRunner) cutBy(reason string) {
	if runner.cut == "" && !runner.isStoppedHeld() {
		runner.cut = reason
	}
}

// cutReason is the reason a unit never judged is Skipped with: what first stopped the run, or the command's deadline,
// which stops it with no word of the runner's, and nil for a run nothing stopped. The mutex is held.
func (runner *testsRunner) cutReason() *string {
	switch {
	case runner.cut != "":
		return new(runner.cut)
	case runner.stepContext.Err() != nil:
		return new(NotRunDeadlinePassed)
	}
	return nil
}

// runJob runs a job's go tests one after another, each only while the run isn't stopped, or a sharded package's
// shards.
func (runner *testsRunner) runJob(job testJob) {
	if job.sharded != nil {
		runner.runShardedJob(job)
		return
	}
	for index := range job.invocations {
		runner.runInvocation(job, &job.invocations[index])
	}
}

// runInvocation runs one go test, reading its stream as it comes, and judges how it ended.
func (runner *testsRunner) runInvocation(job testJob, invocation *testInvocation) {
	stream := &invocationStream{runner: runner, invocation: invocation, accounts: map[string]*packageAccount{},
		reported: map[string]bool{}, buildOutput: map[string][]string{}}
	runner.mutex.Lock()
	// A stopped run starts nothing more: in series the jobs after a red, and in a job the go tests after it.
	if runner.isStoppedHeld() {
		runner.mutex.Unlock()
		return
	}
	runner.streams[invocation] = stream
	runner.mutex.Unlock()

	var result steward.ToolResult
	var runError error
	if invocation.throughCommand {
		result, runError = runner.runThroughCommand(invocation, stream)
	} else {
		variables, unset := runner.environmentOf(invocation)
		arguments := invocation.arguments
		if runner.plan.keepsWork() {
			arguments = withWork(arguments)
		}
		result, runError = runner.stepContext.RunTool(steward.Tool{
			Name:           "go",
			UnderTest:      true,
			Arguments:      arguments,
			Directory:      runner.plan.Directory,
			StandardOutput: stream,
			Variables:      variables,
			Unset:          unset,
			Stop:           runner.stop,
		})
	}
	stream.flush()
	stream.takeLogs()

	runner.mutex.Lock()
	defer runner.mutex.Unlock()
	// A go test the red stopped, or one that ended as the red was read, is judged no further: the stop's cause may
	// reach RunTool after the go test ended, so the run's own word decides.
	if runner.isStoppedHeld() {
		return
	}
	if runError != nil {
		runner.cutBy(haltedReason(runError))
		runner.halted = runError
		runner.stopAll(runError)
		return
	}
	// The runner refusing a go test, or its program failing to ask it, ran no test, so it is the road's refusal and
	// never a red of the change's, whatever packages it left unreported.
	if refusal := commandRefusal(result.Output); invocation.throughCommand && result.Failed() && refusal != "" {
		runner.cutBy(NotRunRefused)
		runner.halted = steward.Refuse(fmt.Sprintf("the runner's go-test command didn't run the %s run's go test: %s",
			job.name, refusal))
		runner.stopAll(runner.halted)
		return
	}
	// A go test that failed only because go couldn't fetch a module, for a package's build or for its module graph, is
	// judged by go.sum.
	missing := moduleMissingFrom(result)
	if missing == "" {
		missing = stream.moduleMissing
	}
	if missing != "" && !stream.unread {
		runner.judgeModules(job, invocation, stream, result, missing)
		return
	}
	unreported := []string{}
	for _, importPath := range invocation.packages {
		if !stream.reported[importPath] {
			unreported = append(unreported, importPath)
		}
	}
	message := ""
	switch {
	case stream.unread:
		message = fmt.Sprintf("a line of the %s run's go test passed %d bytes, so its results weren't read whole",
			job.name, outputLineBound)
	case len(unreported) > 0:
		message = fmt.Sprintf("the %s run's go test ended without a result for %s", job.name,
			strings.Join(unreported, ", "))
		// Each such package is the red itself, never one the red's stop cut, so it is held now with its own reason.
		for _, importPath := range unreported {
			runner.holdUnit(report.UnitEnded{Name: invocation.unitName(importPath), Outcome: report.StepSkipped,
				Reason: new(NotRunGoTestUnreported)}, importPath, invocation)
		}
	case result.Failed() && !stream.wentRed:
		message = fmt.Sprintf("the %s run's go test exited %d, and no package it tested said it failed", job.name,
			result.ExitCode)
	default:
		return
	}
	runner.writeFailure(report.Failure{
		Message: message,
		Lines:   result.Lines(),
		Rerun:   new(jobAssignments(invocation) + runner.command(slices.Clone(invocation.arguments))),
	})
	runner.stopAtRed(message)
}

// environmentOf is what a go test on the account's own go is handed over the run's environment: the plan's variables and
// those it unsets, with a shard's or a test job's own.
func (runner *testsRunner) environmentOf(invocation *testInvocation) (map[string]string, []string) {
	switch {
	case invocation.shard > 0:
		return shardVariables(runner.plan, invocation.job, len(invocation.sharded.dealt))
	case invocation.job != nil:
		return jobVariables(runner.plan, invocation.job)
	}
	return runner.plan.Variables, runner.plan.Unset
}

// stopAtRed keeps reason as the run's red, when it is the first, and stops the run there: every go test still running
// is stopped, and none after starts. On a run that goes past a failure (steward.Context.RunsPastFailure) it stops nothing,
// and every go test runs on. The mutex is held.
func (runner *testsRunner) stopAtRed(reason string) {
	if runner.red != "" {
		return
	}
	if runner.all {
		runner.red = reason
		return
	}
	runner.cutBy(NotRunAtFirstFailure)
	runner.red = reason
	runner.stopAll(stoppedAtRed{reason: reason})
}

// holdUnit holds a unit read of importPath, by the go test invocation was, once, by its name and the shard it ran as,
// answering whether it was the first. The mutex is held.
func (runner *testsRunner) holdUnit(unit report.UnitEnded, importPath string, invocation *testInvocation) bool {
	key := unit.Name + shardSaid(unit)
	if runner.held[key] {
		return false
	}
	runner.held[key] = true
	runner.units = append(runner.units, heldUnit{unit: unit, importPath: importPath, invocation: invocation})
	return true
}

// shardSaid is the shard a unit ran as, ` shard 2 of 3`, and empty for a unit of no shard.
func shardSaid(unit report.UnitEnded) string {
	if unit.Shard == nil {
		return ""
	}
	return fmt.Sprintf(" shard %d of %d", unit.Shard.Index, unit.Shard.Of)
}

// timedUnits are the units the run ran, Passed or Failed, each by its name and its shard, with its seconds, for the step
// to say the slowest of as it ends. A unit replayed or skipped ran nothing. The mutex is held.
func (runner *testsRunner) timedUnits() []steward.TimedUnit {
	timed := []steward.TimedUnit{}
	for _, held := range runner.units {
		if held.unit.Outcome == report.StepPassed || held.unit.Outcome == report.StepFailed {
			timed = append(timed, steward.TimedUnit{Name: held.unit.Name + shardSaid(held.unit), Seconds: held.unit.Seconds})
		}
	}
	return timed
}

// holdReported holds a unit a stream reported, once. It says nothing as it comes: a test step says nothing of a
// passing package, a red one is said through its Failures, and the run's slowest units are said as it ends
// (steward.Context.TestsEnded). The mutex is held.
func (stream *invocationStream) holdReported(unit report.UnitEnded, importPath string) {
	stream.runner.holdUnit(unit, importPath, stream.invocation)
}

// writeFailure writes a Failure to the report. The mutex is held.
func (runner *testsRunner) writeFailure(failure report.Failure) {
	runner.keepUnwritten(runner.stepContext.Failure(failure))
}

func (runner *testsRunner) keepUnwritten(failure error) {
	if failure != nil && runner.unwritten == nil {
		runner.unwritten = failure
	}
}

// runs are the streams of the go tests that started, in the plan's order, beside the index of each one's first run
// among them, by its invocation. The mutex is held.
func (runner *testsRunner) runs(passes [][]testJob) ([]TestRun, map[*testInvocation]int) {
	runs, runIndexes := []TestRun{}, map[*testInvocation]int{}
	for _, pass := range passes {
		for _, job := range pass {
			invocations := job.invocations
			if job.sharded != nil {
				invocations = job.sharded.invocations
			}
			for index := range invocations {
				stream := runner.streams[&invocations[index]]
				if stream == nil {
					continue
				}
				// SplitRuns names the run's work directory from its own `WORK=` line, and a stream of one go test is
				// one run; it fails only on a line past its bound, which the stream already left out.
				split, _ := SplitRuns(stream.kept.Bytes())
				runIndexes[&invocations[index]] = len(runs)
				for _, run := range split {
					run.Race = invocations[index].race
					runs = append(runs, run)
				}
			}
		}
	}
	return runs, runIndexes
}

// command is a go test a person runs from the project's root, in the plan's directory, quoted for a shell.
func (runner *testsRunner) command(arguments []string) string {
	words := []string{"go"}
	if runner.plan.Directory != "" {
		words = append(words, "-C", runner.plan.Directory)
	}
	return shellCommand(append(words, arguments...)...)
}

// packageArgument is a package as go test takes it from the module's directory: `./<directory>` when the plan names
// its module, its import path when it doesn't.
func (runner *testsRunner) packageArgument(importPath string) string {
	module := runner.plan.Module
	switch {
	case module == "":
		return importPath
	case importPath == module:
		return "."
	}
	if inside, found := strings.CutPrefix(importPath, module+"/"); found {
		return "./" + inside
	}
	return importPath
}

// invocationStream reads one go test's standard output as it comes, a line at a time, and keeps it whole for
// ExplainReruns.
type invocationStream struct {
	runner     *testsRunner
	invocation *testInvocation

	// pending is the start of a line not yet ended, and kept everything read. unread is set once a line passed
	// outputLineBound and was dropped.
	pending []byte
	kept    bytes.Buffer
	unread  bool

	// accounts are what each package said until it reported, reported every package that did, and buildOutput what go
	// said building each package, by the import path its build-output lines name.
	accounts    map[string]*packageAccount
	reported    map[string]bool
	buildOutput map[string][]string
	// modulePackages are the packages whose build failed only for a module go couldn't fetch (holdForModule), in the
	// order they reported, moduleMissing the first line go said so in, and moduleLines what go said building them,
	// judged once the go test has ended, since go names each module it tried to fetch on standard error, or in workspace
	// mode in what it said building the package.
	modulePackages []string
	moduleMissing  string
	moduleLines    []string
	// work is the folder the go test builds in, when go keeps it.
	work keptWork
	// wentRed is true once a package or shard of this go test failed and wrote its Failures, so its go test's failing
	// exit is that red's, which --all reads to its end.
	wentRed bool
}

// Write takes what the go test wrote and reads each line it ends.
func (stream *invocationStream) Write(text []byte) (int, error) {
	stream.runner.mutex.Lock()
	defer stream.runner.mutex.Unlock()
	stream.pending = append(stream.pending, text...)
	for {
		end := bytes.IndexByte(stream.pending, '\n')
		if end < 0 {
			break
		}
		stream.readLine(stream.pending[:end+1])
		stream.pending = stream.pending[end+1:]
	}
	if len(stream.pending) > outputLineBound {
		stream.unread = true
		stream.pending = nil
	}
	stream.pending = slices.Clone(stream.pending)
	return len(text), nil
}

// flush reads a last line the go test left unended.
func (stream *invocationStream) flush() {
	stream.runner.mutex.Lock()
	defer stream.runner.mutex.Unlock()
	if len(stream.pending) > 0 {
		stream.readLine(append(stream.pending, '\n'))
		stream.pending = nil
	}
}

// readLine reads one line of the stream. The runner's mutex is held, so a red read here stops every other stream
// before it reads another line. After a red's stop a stream reads on only for more reds, what it holds of the go test
// its stop hadn't yet ended: a package or shard that fails then is judged Failed and writes its Failures, and one that
// passes or skips is judged no further, so it stays Skipped, never Passed. The stop kills the go test's process, which
// leaves it no word to say, so a fail read then is one it said before, the package's own. A run stopped any other way
// reads nothing more. Under --all a red stops nothing, so every line is read as any before the red was.
func (stream *invocationStream) readLine(line []byte) {
	stream.kept.Write(line)
	stream.noteWork(line)
	var event testEvent
	// go test -json writes only events on standard output, and anything else there is no event to read.
	isEvent := json.Unmarshal(line, &event) == nil
	// A package that ended is done with its binary, whatever stopped the run since.
	if isEvent && event.Test == "" && event.Package != "" && slices.Contains([]string{"pass", "fail", "skip"}, event.Action) {
		stream.removeBinary(event.Package)
	}
	runner := stream.runner
	afterRed := runner.isStoppedHeld()
	if afterRed && (runner.red == "" || runner.halted != nil || runner.stepContext.Err() != nil) {
		return
	}
	if !isEvent {
		return
	}
	if event.Action == "build-output" {
		stream.buildOutput[event.ImportPath] = append(stream.buildOutput[event.ImportPath],
			strings.TrimRight(event.Output, "\n"))
		return
	}
	if event.Package == "" {
		return
	}
	account := stream.accounts[event.Package]
	if account == nil {
		account = &packageAccount{}
		stream.accounts[event.Package] = account
	}
	// After a red only a package's fail is judged.
	if afterRed && event.Test == "" && slices.Contains([]string{"pass", "skip"}, event.Action) {
		return
	}
	if event.Test == "" && event.Action == "fail" && stream.holdForModule(event) {
		return
	}
	// A shard's top-level tests are kept for its package's coverage, and its package's end is one shard's, which the
	// package's one unit is read from in its place.
	if sharded := stream.invocation.sharded; sharded != nil && stream.invocation.shard > 0 &&
		event.Package == sharded.row.Package && slices.Contains([]string{"pass", "fail", "skip"}, event.Action) {
		if unit, isEnd := sharded.readEnd(event, stream.invocation.shard, account); isEnd {
			stream.reported[event.Package] = true
			delete(stream.accounts, event.Package)
			stream.holdReported(unit, event.Package)
			stream.countTests(account)
			stream.timeUnit(unit, event.Package, account)
			if event.Action == "fail" {
				sharded.red = true
				stream.writeRed(unit.Name, event, account)
			}
			return
		}
	}
	account.ended.count(event)
	account.track(event)
	switch {
	case event.Action == "output":
		account.read(event)
	case event.Test != "" && event.Action == "fail":
		if !slices.Contains(account.failedTests, event.Test) {
			account.failedTests = append(account.failedTests, event.Test)
		}
	case event.Test != "" && !strings.Contains(event.Test, "/") && (event.Action == "pass" || event.Action == "skip"):
		stream.timeTest(event, account)
	case event.Test == "" && (event.Action == "pass" || event.Action == "fail" || event.Action == "skip"):
		stream.reported[event.Package] = true
		delete(stream.accounts, event.Package)
		unit := report.UnitEnded{Name: stream.invocation.unitName(event.Package), Seconds: event.Elapsed}
		switch {
		case event.Action == "skip":
			// A package with no test files is skipped: it ran nothing, and says so.
			unit.Outcome = report.StepSkipped
			unit.Reason = new(NotRunWithoutTestFiles)
		case event.Action == "fail":
			unit.Outcome = report.StepFailed
		case account.replayed:
			// Go's test cache replays a result only when every input its key holds is the same.
			unit.Outcome = report.StepReplayed
		default:
			unit.Outcome = report.StepPassed
		}
		stream.holdReported(unit, event.Package)
		stream.countTests(account)
		stream.timeUnit(unit, event.Package, account)
		if event.Action == "fail" {
			stream.writeRed(unit.Name, event, account)
		}
	}
}

// holdForModule reads a package's fail, or a shard's, whose build failed only because go couldn't fetch a module, as
// moduleMissing reads what go said building it, and answers whether it was one. Such a package is held no unit yet:
// it is kept among the stream's modulePackages, beside what go said building it, for judgeModules once its go test
// ends, since outside workspace mode go names the module it tried to fetch on standard error alone. A go test the run
// stopped is judged no further, so one read after a red stays Skipped, and the red stands. The runner's mutex is held.
func (stream *invocationStream) holdForModule(event testEvent) bool {
	if event.FailedBuild == "" {
		return false
	}
	missing := moduleMissing(stream.buildOutput[event.FailedBuild])
	if missing == "" {
		return false
	}
	stream.reported[event.Package] = true
	delete(stream.accounts, event.Package)
	stream.modulePackages = append(stream.modulePackages, event.Package)
	stream.moduleLines = append(stream.moduleLines, stream.buildOutput[event.FailedBuild]...)
	if stream.moduleMissing == "" {
		stream.moduleMissing = missing
	}
	return true
}

// judgeModules judges a go test, ended with result, that failed only because go couldn't fetch a module: for the
// build of a package it tested, which holdForModule kept, or for its module graph, which go says on standard error in
// place of any package's result, missing the line it said so in. It is judged by the go.sum lines go reads in the
// plan's directory (judgeModuleMissing). A module no line names is the change's red: every package kept is Failed, and
// one Failure names each such module, with the command that reruns the go test, and the run stops there. Otherwise the
// box's module cache lacks it, which judged nothing of the change: the run is halted NotNow, the box's gap, stopping
// every go test as a red does, and every package kept stays Skipped. A go.sum that doesn't read halts the run with
// its error. The mutex is held.
func (runner *testsRunner) judgeModules(job testJob, invocation *testInvocation, stream *invocationStream,
	result steward.ToolResult, missing string,
) {
	module := runner.plan.Directory
	if module == "" {
		module = RootModule
	}
	verdict, failure := judgeModuleMissing(runner.stepContext, fmt.Sprintf("the %s run's go test", job.name), module,
		missing, slices.Concat(outputLines(result), stream.moduleLines))
	var unsummed *unsummedModules
	switch {
	case failure != nil:
		// go couldn't fetch a module either way, so what the halt keeps from being judged says so.
		runner.cutBy(NotRunModuleMissing)
		runner.halted = failure
		runner.stopAll(failure)
	case errors.As(verdict, &unsummed):
		for _, importPath := range stream.modulePackages {
			stream.holdReported(report.UnitEnded{Name: invocation.unitName(importPath), Outcome: report.StepFailed},
				importPath)
		}
		runner.writeFailure(report.Failure{
			Message: unsummed.Error(),
			Lines:   result.Lines(),
			Rerun:   new(jobAssignments(invocation) + runner.command(slices.Clone(invocation.arguments))),
		})
		runner.stopAtRed(unsummed.Error())
	default:
		// The packages kept, and every one the halt keeps from being judged, are Skipped for the module the box lacks.
		runner.cutBy(NotRunModuleMissing)
		runner.halted = verdict
		runner.stopAll(verdict)
	}
}

// countTests counts a package's tests among the run's as it reports. A package whose result Go's test cache replayed
// ran none of its tests: go's stream says each test's end as its kept run said it, and each that passed there is
// counted replayed, one a test, a subtest and the test holding it each one, while its skips are counted nowhere, since
// a replayed test counts only as one a kept green run passed. The runner's mutex is held.
func (stream *invocationStream) countTests(account *packageAccount) {
	if account.replayed {
		stream.runner.testsReplayed += account.ended.passed
		return
	}
	stream.runner.tests.add(account.ended)
}

// writeRed writes the Failures of a red package, and stops the run at the first, unless --all runs it on. The runner's
// mutex is held.
func (stream *invocationStream) writeRed(unitName string, event testEvent, account *packageAccount) {
	runner := stream.runner
	stream.wentRed = true
	leaves := account.failedLeaves()
	reason := unitName + " failed"
	if len(leaves) > 0 {
		reason += ": " + strings.Join(leaves[:min(len(leaves), failedTestsShown)], ", ")
		if rest := len(leaves) - failedTestsShown; rest > 0 {
			reason += fmt.Sprintf(" and %d more", rest)
		}
	}
	for _, leaf := range leaves[:min(len(leaves), failedTestsShown)] {
		runner.writeRedFailure(report.Failure{
			Where:   new(unitName),
			Test:    new(leaf),
			Message: leaf + " failed in " + unitName + stream.racesSaid(account),
			Lines:   report.FailureLines(account.failureLines(leaf)),
			Rerun:   new(runner.rerun(stream.invocation, event.Package, testRunPattern(leaf))),
		})
	}
	if rest := len(leaves) - failedTestsShown; rest > 0 {
		runner.writeRedFailure(report.Failure{
			Where: new(unitName),
			Message: fmt.Sprintf("and %d more tests failed in %s: %s", rest, unitName,
				strings.Join(leaves[failedTestsShown:], ", ")),
			Rerun: new(runner.rerun(stream.invocation, event.Package, stream.invocation.run)),
		})
	}
	// A package that failed outside any test, or past its timeout or in a crash beside a test that failed first, says so
	// itself.
	if len(leaves) == 0 || len(account.timeout) > 0 || event.FailedBuild != "" || account.diedInAnotherTest() {
		message, lines := unitName+" failed outside any test, in its process"+account.diedSaid(), account.processLines()
		switch {
		case event.FailedBuild != "":
			message, lines = unitName+" didn't build: "+event.FailedBuild, stream.buildOutput[event.FailedBuild]
		case len(account.timeout) > 0:
			message, lines = unitName+" timed out: "+timeoutSaid(account.timeout), account.timeout
		}
		runner.writeRedFailure(report.Failure{
			Where:   new(unitName),
			Message: message + stream.racesSaid(account),
			Lines:   report.FailureLines(lines),
			Rerun:   new(runner.rerun(stream.invocation, event.Package, stream.invocation.run)),
		})
	}
	// A red read after the first's stop keeps the first's reason: the run stopped there.
	if runner.red == "" {
		runner.stopAtRed(reason)
	}
}

// writeRedFailure writes one Failure of a red to the report while the run's reds have written fewer than
// redFailuresBound, and past it counts it, by its unit, for writeRedFailuresPast. The mutex is held.
func (runner *testsRunner) writeRedFailure(failure report.Failure) {
	if runner.redFailures < redFailuresBound {
		runner.redFailures++
		runner.writeFailure(failure)
		return
	}
	runner.redFailuresPast++
	if failure.Where != nil && !slices.Contains(runner.redUnitsPast, *failure.Where) {
		runner.redUnitsPast = append(runner.redUnitsPast, *failure.Where)
	}
}

// writeRedFailuresPast writes one Failure more naming the units whose Failures passed redFailuresBound, and how many
// there were, when any did. The mutex is held.
func (runner *testsRunner) writeRedFailuresPast() {
	if runner.redFailuresPast == 0 {
		return
	}
	runner.writeFailure(report.Failure{Message: fmt.Sprintf("and %d more Failures of %s, past the %d the run's reds "+
		"write", runner.redFailuresPast, strings.Join(runner.redUnitsPast, ", "), redFailuresBound)})
}

// timeoutSaid is a timeout's panic in a line, with the tests it names still running, since a Failure keeps the end of
// the goroutines' stacks after them and would cut them off.
func timeoutSaid(timeout []string) string {
	running := []string{}
	for _, line := range timeout[1:] {
		if strings.TrimSpace(line) == "running tests:" {
			continue
		}
		if !strings.HasPrefix(line, "\t\t") {
			break
		}
		running = append(running, strings.TrimSpace(line))
	}
	said := strings.TrimSpace(timeout[0])
	if len(running) > 0 {
		said += ", running " + strings.Join(running, ", ")
	}
	return said
}

// racesSaid is how many races the package reported, said after a Failure's message, and empty when it reported none.
func (stream *invocationStream) racesSaid(account *packageAccount) string {
	switch account.races {
	case 0:
		return ""
	case 1:
		return " (the race detector reported a race in it)"
	}
	return fmt.Sprintf(" (the race detector reported %d races in it)", account.races)
}

// rerun is the command that runs one package's tests as invocation ran them, those run selects, or every one when
// run is empty: with the plan's tags, so the rerun builds the files that hold the test it names, -race for a race run,
// the pass's -skip for a pass that skips some, and a test job's tags, flags and variables for a job's. A package of a tier's
// run (RunTier) reruns as `steward test <tier> <package>` in place of go's own command.
func (runner *testsRunner) rerun(invocation *testInvocation, importPath string, run string) string {
	// A tier's run reruns a package as the steward runs the tier's, `steward test <tier> <package>`, which builds it
	// with the tier's tag and runs the tier's tests in it alone.
	if directory, held := runner.plan.packageDirectories[importPath]; held {
		return runner.stepContext.TestRerun(directory)
	}
	arguments := slices.Concat([]string{"test"}, tagsArguments(goTestTags(runner.plan, invocation.job)))
	if invocation.job != nil {
		arguments = append(arguments, invocation.job.Flags...)
	}
	if invocation.race {
		arguments = append(arguments, "-race")
	}
	if run != "" {
		arguments = append(arguments, "-run", run)
	}
	if invocation.skip != "" {
		arguments = append(arguments, "-skip", invocation.skip)
	}
	return jobAssignments(invocation) + runner.command(append(arguments, runner.packageArgument(importPath)))
}

// jobAssignments are a test job's variables as a shell sets them before a command, `NAME=value `, sorted by name,
// each value quoted as it needs, and empty for any other go test.
func jobAssignments(invocation *testInvocation) string {
	if invocation.job == nil {
		return ""
	}
	assignments := ""
	for _, name := range slices.Sorted(maps.Keys(invocation.job.Variables)) {
		assignments += name + "=" + shellWord(invocation.job.Variables[name]) + " "
	}
	return assignments
}

// testRunPattern is the -run pattern that matches exactly one test, each level of a subtest matched whole.
func testRunPattern(test string) string {
	levels := strings.Split(test, "/")
	for index, level := range levels {
		levels[index] = "^" + regexp.QuoteMeta(level) + "$"
	}
	return strings.Join(levels, "/")
}

// shellSafePattern is text a shell reads as one word as it stands.
var shellSafePattern = regexp.MustCompile(`^[A-Za-z0-9_./=:,+@-]+$`)

// shellCommand is a command line a person can paste, each word quoted as it needs.
func shellCommand(words ...string) string {
	quoted := make([]string, len(words))
	for index, word := range words {
		quoted[index] = shellWord(word)
	}
	return strings.Join(quoted, " ")
}

// shellWord is one word a shell reads as it is given, quoted when it needs to be.
func shellWord(word string) string {
	if shellSafePattern.MatchString(word) {
		return word
	}
	return "'" + strings.ReplaceAll(word, "'", `'\''`) + "'"
}
