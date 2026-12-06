package gotest

import (
	"context"
	"errors"
	"fmt"
	"math"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/system-inc/steward-go/performance"
	"github.com/system-inc/steward-go/report"
	"github.com/system-inc/steward-go/steward"
)

// A unit's budget is how long it takes on the project's reference machine, and it is judged by the box's load while
// it ran. Past its budget on a quiet box, the code is slower, and the step fails. Past it on a loaded box, the unit's
// time says the box's wait for a core as much as the code's, so it can't say whether the code is slow: the step ends
// NotNow, exit 75, and the run goes to a quieter box, where the same budget can judge it. A box whose load is unknown,
// since the plan hands no sampler or no read of it answered while the unit ran, is never called quiet, so a unit past
// its budget there is NotNow too, never red: a project whose boxes are Macs hands RunTests a sampler that fills Load,
// such as performance.LoadSampler, or its budgets can never fail a step. A unit that failed is red
// whatever its time, so a budget never turns a failure into NotNow, and go test's own -timeout stays the outer bound
// of every unit, with a budget or without.

// QuietLoadPerCore is the most load each of the box's cores may carry while it still reads quiet: the one threshold
// a budget is judged by. Past it, threads waited for a core, so a unit's time holds the box's wait beside its own
// work.
const QuietLoadPerCore = 1.0

// UnitBudget is how long one unit, or one top-level test of it, takes on the project's reference machine.
type UnitBudget struct {
	// Unit is the unit's name as RunTests names it: a package's import path for its plain run, `<package> -race` for
	// its whole-package race run, `<package> <Test>` for a pass's named test, a pass's package with its -run or -skip
	// after it. A sharded package's shards share its name, and its budget holds each shard's test binary, since each
	// is timed alone and the package has no one time of its own.
	Unit string
	// Test is a top-level test the unit runs whose own time the budget holds, test2json's elapsed for it. Empty holds
	// the unit's test binary, the package's elapsed, its compile not counted.
	Test string
	// Seconds is the budget: how long the unit, or its test, takes on the reference machine.
	Seconds float64
}

// String names what the budget holds: the unit, or its test in it.
func (budget UnitBudget) String() string {
	if budget.Test == "" {
		return budget.Unit
	}
	return budget.Test + " in " + budget.Unit
}

// budgetKey is what a budget holds: a unit by its name, and one of its top-level tests, empty for the whole unit.
type budgetKey struct {
	unit string
	test string
}

// checkBudgets refuses budgets that can't be judged as written: one that names no unit the plan runs, or a test that
// isn't top-level, or holds no time past zero, or two of the same unit and test, which would judge it twice.
func checkBudgets(budgets []UnitBudget, passes [][]testJob) error {
	units := map[string]bool{}
	for _, pass := range passes {
		for _, job := range pass {
			if job.sharded != nil {
				units[job.sharded.unitName()] = true
			}
			for _, invocation := range job.invocations {
				for _, importPath := range invocation.packages {
					units[invocation.unitName(importPath)] = true
				}
			}
		}
	}
	seen := map[budgetKey]bool{}
	for _, budget := range budgets {
		key := budgetKey{unit: budget.Unit, test: budget.Test}
		switch {
		case budget.Unit == "":
			return errors.New("gotest: a budget names no unit")
		case !units[budget.Unit]:
			return fmt.Errorf("gotest: the plan holds a budget of %s, and runs no unit of that name", budget.Unit)
		case budget.Test != "" && (!listedTestPattern.MatchString(budget.Test) || strings.Contains(budget.Test, "/")):
			return fmt.Errorf("gotest: the budget of %s names %q, which isn't a top-level test", budget.Unit, budget.Test)
		case math.IsNaN(budget.Seconds) || math.IsInf(budget.Seconds, 0) || budget.Seconds <= 0:
			return fmt.Errorf("gotest: the budget of %s is %v seconds, and a budget is a time past zero", budget, budget.Seconds)
		case seen[key]:
			return fmt.Errorf("gotest: the plan holds two budgets of %s", budget)
		}
		seen[key] = true
	}
	return nil
}

// loadSample is one read of the box's load: when it ended, the seconds it spanned before then, and the load.
type loadSample struct {
	ended   time.Time
	seconds float64
	load    float64
}

// loadWatch reads the box's load through a sampler again and again on its own goroutine while the tests run.
type loadWatch struct {
	cancel  context.CancelFunc
	done    sync.WaitGroup
	mutex   sync.Mutex
	samples []loadSample
}

// watchLoad reads sampler until stop or parent's end, at least once, so a run that ends before the watch's goroutine
// starts still asks the sampler, which answers what it can of a read already stopped. A read that failed, or read
// no load, waits performance.DefaultPause before the next, so a sampler that answers at once never spins.
func watchLoad(parent context.Context, sampler performance.Sampler) *loadWatch {
	watching, cancel := context.WithCancel(parent)
	watch := &loadWatch{cancel: cancel}
	watch.done.Go(func() {
		for first := true; first || watching.Err() == nil; first = false {
			sample, failure := sampler(watching)
			ended := time.Now()
			if failure == nil && sample.Load != nil && !math.IsNaN(*sample.Load) && !math.IsInf(*sample.Load, 0) &&
				*sample.Load >= 0 && !math.IsNaN(sample.Seconds) && !math.IsInf(sample.Seconds, 0) && sample.Seconds > 0 {
				// A read that answered whole is kept even when the stop came as it answered, since it covers the
				// seconds it says.
				watch.mutex.Lock()
				watch.samples = append(watch.samples, loadSample{ended: ended, seconds: sample.Seconds, load: *sample.Load})
				watch.mutex.Unlock()
				continue
			}
			if watching.Err() != nil {
				return
			}
			timer := time.NewTimer(performance.DefaultPause)
			select {
			case <-timer.C:
			case <-watching.Done():
			}
			timer.Stop()
		}
	})
	return watch
}

// stop ends the reads and answers every sample read whole. A nil watch read nothing.
func (watch *loadWatch) stop() []loadSample {
	if watch == nil {
		return nil
	}
	watch.cancel()
	watch.done.Wait()
	watch.mutex.Lock()
	defer watch.mutex.Unlock()
	return watch.samples
}

// timedUnit is one budgeted unit, or test, that ran and passed, with its time: when its end was read and the seconds
// test2json says it took before then.
type timedUnit struct {
	budget     UnitBudget
	seconds    float64
	ended      time.Time
	importPath string
	invocation *testInvocation
	shard      *report.Shard
}

// said names the unit as a Failure does: its test in it, and the shard it ran as.
func (timed timedUnit) said() string {
	unit := timed.budget.Unit + shardSaid(report.UnitEnded{Shard: timed.shard})
	if timed.budget.Test == "" {
		return unit
	}
	return timed.budget.Test + " in " + unit
}

// budgetOf is the budget of a unit, or of a test of it, and whether it has one. The mutex is held.
func (runner *testsRunner) budgetOf(unit string, test string) (UnitBudget, bool) {
	seconds, budgeted := runner.budgets[budgetKey{unit: unit, test: test}]
	return UnitBudget{Unit: unit, Test: test, Seconds: seconds}, budgeted
}

// timeTest keeps a top-level test's time when it has a budget, in its package's account until the package reports,
// since only a package that ran and passed is judged: one replayed from Go's test cache says its tests' times from
// the run that cached them. The mutex is held.
func (stream *invocationStream) timeTest(event testEvent, account *packageAccount) {
	budget, budgeted := stream.runner.budgetOf(stream.invocation.unitName(event.Package), event.Test)
	if !budgeted {
		return
	}
	account.timed = append(account.timed, timedUnit{budget: budget, seconds: event.Elapsed, ended: time.Now(),
		importPath: event.Package, invocation: stream.invocation})
}

// timeUnit keeps the times of a unit that reported, when it passed: its tests' with budgets, and its own when it has
// one. The mutex is held.
func (stream *invocationStream) timeUnit(unit report.UnitEnded, importPath string, account *packageAccount) {
	if unit.Outcome != report.StepPassed {
		return
	}
	runner := stream.runner
	for _, timed := range account.timed {
		timed.shard = unit.Shard
		runner.timed = append(runner.timed, timed)
	}
	if budget, budgeted := runner.budgetOf(unit.Name, ""); budgeted {
		runner.timed = append(runner.timed, timedUnit{budget: budget, seconds: unit.Seconds, ended: time.Now(),
			importPath: importPath, invocation: stream.invocation, shard: unit.Shard})
	}
}

// loadPerCore is the highest load a core carried while a unit ran, by every sample whose seconds met the unit's, to
// hundredths, and nil when no sample met them. Each sample spans its seconds before it ended, and the unit its
// seconds before its end was read.
func loadPerCore(samples []loadSample, timed timedUnit, cores int) *float64 {
	started := timed.ended.Add(-time.Duration(timed.seconds * float64(time.Second)))
	var highest *float64
	for _, sample := range samples {
		sampleStarted := sample.ended.Add(-time.Duration(sample.seconds * float64(time.Second)))
		if sampleStarted.After(timed.ended) || sample.ended.Before(started) {
			continue
		}
		perCore := math.Round(sample.load/float64(cores)*100) / 100
		if highest == nil || perCore > *highest {
			highest = &perCore
		}
	}
	return highest
}

// pastBudget is a run whose every test passed and some unit ran past its budget on a quiet box.
type pastBudget struct {
	reason string
}

func (past pastBudget) Error() string {
	return past.reason
}

// judgeBudgets judges each budgeted unit that ran and passed by its time and the box's load while it ran. Within its
// budget it is nothing. Past it with the box at or under QuietLoadPerCore, it is a Failure naming the unit, its
// budget, its time and the load, and the run is red. Past it with the box over, or with its load unknown while it
// ran, since a box unread is never called quiet, it is the box's gap: when nothing is red, the answer is a NotNow
// naming the box, its load, or that its load is unknown, and each unit past its budget with its time against its
// budget, and beside a red it is said on the step's standard output. The mutex is held.
func (runner *testsRunner) judgeBudgets(samples []loadSample) error {
	machine := runner.stepContext.Machine()
	cores := runtime.NumCPU()
	if machine != nil && machine.Cores != nil && *machine.Cores > 0 {
		cores = int(*machine.Cores)
	}
	box := machineSaid(machine)
	red, loaded := []string{}, []string{}
	var highest *float64
	for _, timed := range runner.timed {
		if timed.seconds <= timed.budget.Seconds {
			continue
		}
		load := loadPerCore(samples, timed, cores)
		budget := strconv.FormatFloat(timed.budget.Seconds, 'f', -1, 64)
		took := fmt.Sprintf("%s took %.2fs, past its budget of %ss", timed.said(), timed.seconds, budget)
		// A NotNow says how far over each unit ran, its time against its budget, beside the load it ran under.
		against := fmt.Sprintf("%s took %.2fs against %ss", timed.said(), timed.seconds, budget)
		if load == nil {
			loaded = append(loaded, against+", load unknown")
			continue
		}
		if *load > QuietLoadPerCore {
			loaded = append(loaded, fmt.Sprintf("%s, at %.2f load a core", against, *load))
			if highest == nil || *load > *highest {
				highest = load
			}
			continue
		}
		message := fmt.Sprintf("%s on the reference machine, on %s at %.2f load a core, where a quiet box carries at most "+
			"%.2f", took, box, *load, QuietLoadPerCore)
		red = append(red, message)
		failure := report.Failure{Where: new(timed.budget.Unit), Message: message,
			Rerun: new(runner.rerun(timed.invocation, timed.importPath, timed.invocation.run))}
		if timed.budget.Test != "" {
			failure.Test = new(timed.budget.Test)
			failure.Rerun = new(runner.rerun(timed.invocation, timed.importPath, testRunPattern(timed.budget.Test)))
		}
		runner.writeFailure(failure)
	}
	loadSaid := "with its load unknown, which is never called quiet"
	if highest != nil {
		loadSaid = fmt.Sprintf("loaded at %.2f a core, past the %.2f a quiet box carries", *highest, QuietLoadPerCore)
	}
	switch {
	case len(red) > 0 && len(loaded) > 0:
		_, _ = fmt.Fprintf(runner.stepContext.StandardOutput, "gotest: beside the red, units ran past their budgets on %s "+
			"%s: %s\n", box, loadSaid, strings.Join(loaded, "; "))
	case len(loaded) > 0:
		return steward.NotNow(fmt.Sprintf("units ran past their budgets on %s %s, so their times can't say whether the "+
			"code is slow, and a quieter box judges them: %s", box, loadSaid, strings.Join(loaded, "; ")))
	}
	if len(red) == 0 {
		return nil
	}
	runner.red = "units ran past their budgets on a quiet box: " + strings.Join(red, "; ")
	return pastBudget{reason: runner.red}
}

// machineSaid is the box as the report's Machine names it, its model and its chip, and "this machine" when the run
// read neither.
func machineSaid(machine *report.Machine) string {
	if machine == nil {
		return "this machine"
	}
	switch {
	case machine.Model != nil && machine.Chip != nil:
		return *machine.Model + " (" + *machine.Chip + ")"
	case machine.Model != nil:
		return *machine.Model
	case machine.Chip != nil:
		return *machine.Chip
	}
	return "this machine"
}

// budgetsHeld is the plan's budgets by what each holds, nil when the plan holds none. A plan with no sampler still
// has its budgets judged, each against a load unknown.
func budgetsHeld(plan Plan) map[budgetKey]float64 {
	if len(plan.Budgets) == 0 {
		return nil
	}
	held := map[budgetKey]float64{}
	for _, budget := range plan.Budgets {
		held[budgetKey{unit: budget.Unit, test: budget.Test}] = budget.Seconds
	}
	return held
}

// budgetsSaid is the line the step says when the plan's budgets have no sampler to read the box's load by, for a
// person reading the log, and empty when they have one or there are none.
func budgetsSaid(plan Plan) string {
	if len(plan.Budgets) == 0 || plan.Sampler != nil {
		return ""
	}
	return "gotest: the plan holds budgets and hands no sampler, so the box's load is unknown and a unit past its " +
		"budget can end the run NotNow and never red\n"
}
