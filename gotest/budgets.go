package gotest

import (
	"context"
	"errors"
	"fmt"
	"math"
	"runtime"
	"strconv"
	"strings"

	"github.com/system-inc/steward-go/performance"
	"github.com/system-inc/steward-go/report"
	"github.com/system-inc/steward-go/steward"
)

// A unit's budget is how long it takes on the project's reference machine, and it is judged by the box's load as the
// run started. Quiet is judged at the start, because the run's own load isn't the box's gap: go test runs as many
// packages side by side as the box has cores, and each test binary can use every core, so a long suite on an idle box
// can carry past QuietLoadPerCore by itself, and a load read while it ran would call every box busy. Past its budget
// on a box that started quiet, the code is slower, and the step fails. Past it on a box that started loaded, the
// unit's time says the box's wait for a core as much as the code's, so it can't say whether the code is slow: the step
// ends NotNow, exit 75, and the run goes to a quieter box, where the same budget can judge it. A box that started
// quiet and got busy during the run, its load as the run ended past QuietLoadPerCore and more than GotBusyFactor
// times its load at the start, more than the run's own load explains, ends NotNow too. A box whose load at the start
// is unknown, since the plan hands no sampler or its read answered no load, is never called quiet, so a unit past its
// budget there is NotNow too, never red: a project whose boxes are Macs hands RunTests a sampler that fills Load, such
// as performance.LoadSampler, or its budgets can never fail a step. A load unknown at the end changes nothing. A unit
// that failed is red whatever its time, so a budget never turns a failure into NotNow, and go test's own -timeout
// stays the outer bound of every unit, with a budget or without.

// QuietLoadPerCore is the most load each of the box's cores may carry as the run starts while it still reads quiet:
// the threshold a budget is judged by. Past it, threads waited for a core, so a unit's time holds the box's wait beside
// its own work.
const QuietLoadPerCore = 1.0

// GotBusyFactor is how many times its load at the start a box that started quiet may carry as the run ends, once past
// QuietLoadPerCore, before it reads as a box that got busy during the run: double. The run's own load lifts the end,
// and more than double it is something else's too, so a red past a budget there is NotNow instead.
const GotBusyFactor = 2.0

// The Metrics a run with a sampler writes of the box's load a core, as the run started and as it ended, so a reader
// sees each run's times beside the load they ran under. They judge nothing.
var (
	startLoadMetric = report.DeclaredMetric{Name: "gotest.load.start", Unit: "load per core", Better: report.BetterLower}
	endLoadMetric   = report.DeclaredMetric{Name: "gotest.load.end", Unit: "load per core", Better: report.BetterLower}
)

// LoadMetrics are the declarations of the two Metrics a run with a sampler writes, the box's load a core as the run
// started and as it ended, for a project's Project.Metrics. A project that leaves them out has neither written, and
// the step says so.
func LoadMetrics() []report.DeclaredMetric {
	return []report.DeclaredMetric{startLoadMetric, endLoadMetric}
}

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

// readLoad is the box's load a core by one read of sampler, to hundredths, and nil when there is no sampler or the
// read failed or read no load, which is never called quiet.
func readLoad(reading context.Context, sampler performance.Sampler, cores int) *float64 {
	if sampler == nil {
		return nil
	}
	sample, failure := sampler(reading)
	if failure != nil || sample.Load == nil || math.IsNaN(*sample.Load) || math.IsInf(*sample.Load, 0) || *sample.Load < 0 {
		return nil
	}
	return new(math.Round(*sample.Load/float64(cores)*100) / 100)
}

// coresOf is how many cores the box has, as the report's Machine says, or as Go's runtime knows when it says none.
func coresOf(machine *report.Machine) int {
	if machine != nil && machine.Cores != nil && *machine.Cores > 0 {
		return int(*machine.Cores)
	}
	return runtime.NumCPU()
}

// writeLoads writes the box's load a core as the run started and as it ended, each that was read, as the Metrics
// LoadMetrics declares, each on its own, so a project that declares one has it written. The Metrics the report
// refuses, as steward refuses one the project doesn't declare, are named in one line on the step's output with
// steward's words, and never fail the run, since the Metrics judge nothing.
func (runner *testsRunner) writeLoads(start *float64, end *float64) {
	refusedNames, refusals := []string{}, []string{}
	for _, load := range []struct {
		declared report.DeclaredMetric
		value    *float64
	}{{startLoadMetric, start}, {endLoadMetric, end}} {
		if load.value == nil {
			continue
		}
		refused := runner.stepContext.Metric(report.Metric{Name: load.declared.Name, Value: load.value,
			Unit: load.declared.Unit, Better: load.declared.Better, Measured: report.MeasurementMeasured})
		if refused != nil {
			refusedNames = append(refusedNames, load.declared.Name)
			refusals = append(refusals, refused.Error())
		}
	}
	if len(refusedNames) > 0 {
		_, _ = fmt.Fprintf(runner.stepContext.StandardOutput, "gotest: the box's load a core goes unwritten as %s, "+
			"which the report refused: %s; a project adds gotest.LoadMetrics() to its Project.Metrics to have it "+
			"written\n", strings.Join(refusedNames, " and "), strings.Join(refusals, "; "))
	}
}

// timedUnit is one budgeted unit, or test, that ran and passed, with the seconds test2json says it took.
type timedUnit struct {
	budget     UnitBudget
	seconds    float64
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
	account.timed = append(account.timed, timedUnit{budget: budget, seconds: event.Elapsed,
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
		runner.timed = append(runner.timed, timedUnit{budget: budget, seconds: unit.Seconds,
			importPath: importPath, invocation: stream.invocation, shard: unit.Shard})
	}
}

// pastBudget is a run whose every test passed and some unit ran past its budget on a quiet box.
type pastBudget struct {
	reason string
}

func (past pastBudget) Error() string {
	return past.reason
}

// judgeBudgets judges each budgeted unit that ran and passed by its time and the box's load a core as the run started
// and as it ended. Within its budget it is nothing. Past it on a box that started at or under QuietLoadPerCore and
// didn't get busy during the run, it is a Failure naming the unit, its budget, its time and the load at the start,
// and the run is red. Past it on a box that started over, or whose load at the start is unknown, since a box unread is
// never called quiet, or that got busy during the run, it is the box's gap, and the answer is a NotNow naming the box
// and why, with each unit past its budget with its time against its budget. The mutex is held.
func (runner *testsRunner) judgeBudgets(start *float64, end *float64) error {
	past := []timedUnit{}
	for _, timed := range runner.timed {
		if timed.seconds > timed.budget.Seconds {
			past = append(past, timed)
		}
	}
	if len(past) == 0 {
		return nil
	}
	box := machineSaid(runner.stepContext.Machine())
	var gap string
	switch {
	case start == nil:
		gap = box + " with its load unknown as the run started, which is never called quiet"
	case *start > QuietLoadPerCore:
		gap = fmt.Sprintf("%s loaded at %.2f a core as the run started, past the %.2f a quiet box carries", box, *start,
			QuietLoadPerCore)
	case end != nil && *end > QuietLoadPerCore && *end > GotBusyFactor**start:
		gap = fmt.Sprintf("%s, which got busy during the run, from %.2f load a core as it started to %.2f as it ended, "+
			"more than %g times as much", box, *start, *end, GotBusyFactor)
	}
	if gap != "" {
		// A NotNow says how far over each unit ran, its time against its budget.
		against := []string{}
		for _, timed := range past {
			against = append(against, fmt.Sprintf("%s took %.2fs against %ss", timed.said(), timed.seconds,
				strconv.FormatFloat(timed.budget.Seconds, 'f', -1, 64)))
		}
		return steward.NotNow(fmt.Sprintf("units ran past their budgets on %s, so their times can't say whether the "+
			"code is slow, and a quieter box judges them: %s", gap, strings.Join(against, "; ")))
	}
	red := []string{}
	for _, timed := range past {
		message := fmt.Sprintf("%s took %.2fs, past its budget of %ss on the reference machine, on %s at %.2f load a "+
			"core as the run started, where a quiet box carries at most %.2f", timed.said(), timed.seconds,
			strconv.FormatFloat(timed.budget.Seconds, 'f', -1, 64), box, *start, QuietLoadPerCore)
		red = append(red, message)
		failure := report.Failure{Where: new(timed.budget.Unit), Message: message,
			Rerun: new(runner.rerun(timed.invocation, timed.importPath, timed.invocation.run))}
		if timed.budget.Test != "" {
			failure.Test = new(timed.budget.Test)
			failure.Rerun = new(runner.rerun(timed.invocation, timed.importPath, testRunPattern(timed.budget.Test)))
		}
		runner.writeFailure(failure)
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
// has its budgets judged, against a load unknown.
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
