package performance

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// Declaration is what a project says of its measurement: the machine it measures on, its groups of metrics, the floor
// a move must pass and the bound it mustn't, and how quiet the machine must be. Everything else is this package's.
type Declaration struct {
	// Reference is the name of the machine the project measures on. A run on any other is refused, since its numbers
	// would never compare with the series. Empty measures on any machine.
	Reference string
	// Floor is every metric's floor that doesn't set its own. Nil is DefaultFloor.
	Floor *Floor
	Quiet Quiet
	// Groups are taken in this order, and the Baseline and the report say them in it.
	Groups []GroupDeclaration
}

// GroupDeclaration is one group's metrics, in the order the report says them.
type GroupDeclaration struct {
	Name    string
	Metrics []MetricDeclaration
}

// MetricDeclaration is one metric as the report declares it, with its floor and its bound.
type MetricDeclaration struct {
	report.DeclaredMetric
	// Floor is this metric's own floor. Nil takes the declaration's.
	Floor *Floor
	// Bound fails the run when the metric moves the wrong way past it. Nil never fails it.
	Bound *Bound
}

// Metrics are every metric of the declaration, for the project's own Metrics.
func (declaration Declaration) Metrics() []report.DeclaredMetric {
	declared := []report.DeclaredMetric{}
	for _, group := range declaration.Groups {
		for _, metric := range group.Metrics {
			declared = append(declared, metric.DeclaredMetric)
		}
	}
	return declared
}

// metric is the named metric's declaration, and whether there is one.
func (declaration Declaration) metric(name string) (MetricDeclaration, bool) {
	for _, group := range declaration.Groups {
		for _, metric := range group.Metrics {
			if metric.Name == name {
				return metric, true
			}
		}
	}
	return MetricDeclaration{}, false
}

// group is the named group's declaration, and whether there is one.
func (declaration Declaration) group(name string) (GroupDeclaration, bool) {
	index := slices.IndexFunc(declaration.Groups, func(group GroupDeclaration) bool { return group.Name == name })
	if index < 0 {
		return GroupDeclaration{}, false
	}
	return declaration.Groups[index], true
}

// floorOf is metric's floor: its own, else the declaration's, else DefaultFloor.
func (declaration Declaration) floorOf(metric MetricDeclaration) Floor {
	switch {
	case metric.Floor != nil:
		return *metric.Floor
	case declaration.Floor != nil:
		return *declaration.Floor
	}
	return DefaultFloor
}

// check holds a declaration to what Measure can keep: every group and metric named once, each metric with a unit and
// a direction, and every floor and bound a finite amount of zero or more.
func (declaration Declaration) check() error {
	if len(declaration.Groups) == 0 {
		return errors.New("the declaration has no groups, so there is nothing to measure")
	}
	groups, metrics := map[string]bool{}, map[string]bool{}
	amounts := func(name string, relative float64, absolute float64) error {
		for _, value := range []float64{relative, absolute} {
			if math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
				return fmt.Errorf("%s holds %v, and takes a finite amount of zero or more", name, value)
			}
		}
		return nil
	}
	if declaration.Floor != nil {
		if failure := amounts("the declaration's floor", declaration.Floor.Relative, declaration.Floor.Absolute); failure != nil {
			return failure
		}
	}
	for _, group := range declaration.Groups {
		if group.Name == "" || groups[group.Name] {
			return fmt.Errorf("the group %q is unnamed or named twice", group.Name)
		}
		groups[group.Name] = true
		if len(group.Metrics) == 0 {
			return fmt.Errorf("the group %q has no metrics", group.Name)
		}
		for _, metric := range group.Metrics {
			switch {
			case metric.Name == "" || metrics[metric.Name]:
				return fmt.Errorf("the metric %q is unnamed or named twice", metric.Name)
			case metric.Unit == "":
				return fmt.Errorf("the metric %q has no unit", metric.Name)
			case metric.Better != report.BetterLower && metric.Better != report.BetterHigher:
				return fmt.Errorf("the metric %q's better is %q, neither Lower nor Higher", metric.Name, metric.Better)
			}
			metrics[metric.Name] = true
			if metric.Floor != nil {
				if failure := amounts("the metric "+metric.Name+"'s floor", metric.Floor.Relative, metric.Floor.Absolute); failure != nil {
					return failure
				}
			}
			if metric.Bound != nil {
				if failure := amounts("the metric "+metric.Name+"'s bound", metric.Bound.Relative, metric.Bound.Absolute); failure != nil {
					return failure
				}
			}
		}
	}
	return nil
}

// Measurement is one run's measuring: the commit and machine, how the machine is read, the groups the project knows
// changed nothing, and the measuring itself.
type Measurement struct {
	// Commit is the commit measured, all 40 lowercase hex digits.
	Commit  string
	Machine Machine
	// Sampler reads how busy the machine is. Nil reads it through DefaultSampler, from Files.
	Sampler Sampler
	// Files are where DefaultSampler reads the machine when Sampler is nil. Their zero value is the running system's.
	Files MachineFiles
	// Unchanged names the groups nothing changed for against the baseline, such as a program built again to the
	// same bytes, so they aren't taken and their last numbers carry. A project reads the baseline with Read to decide.
	Unchanged []string
	// Take measures every group not unchanged, once the machine has settled, while the sampler reads it.
	Take  func(taking context.Context) (Taken, error)
	Clock Clock
}

// Taken is what Take measured: every group it took, and the machine's cores its own runs kept busy, in core-seconds,
// so the quiet judged is what others used. Zero counts every busy core as another's.
type Taken struct {
	Groups         []GroupTaken
	OwnCoreSeconds float64
}

// GroupTaken is one group's taking: what it measured, the keys it was taken with beside the machine, its rounds, and
// each metric's values, one a round.
type GroupTaken struct {
	Name    string
	Subject string
	With    map[string]string
	Rounds  int
	Values  map[string][]float64
}

// Measure is a measure command's step: it waits for the machine to settle, measures through measurement.Take while it
// samples the machine, and writes a Metric for every declared metric and one Baseline. A machine that never settles,
// or that wasn't quiet while the measurement ran, ends the run NotNow, exit 75, with every metric NotQuiet and its
// last numbers carried in the Baseline. Groups the measurement names unchanged are written Unchanged and carried. The
// run is read against the Baseline the runner handed back, a group at a time, and the note says how in words, on the
// step's standard output and in the Baseline. A metric that moves the wrong way past its bound fails the step, with a
// Failure naming the metric and both numbers.
func (declaration Declaration) Measure(stepContext *steward.Context, measurement Measurement) error {
	if failure := declaration.check(); failure != nil {
		return failure
	}
	if failure := measurement.check(declaration); failure != nil {
		return failure
	}
	if declaration.Reference != "" && measurement.Machine.Name != declaration.Reference {
		return steward.Refuse(fmt.Sprintf("the project measures on %s, and this machine is %s, whose numbers would never "+
			"compare with the series", declaration.Reference, measurement.Machine.Name))
	}
	previous := Read(stepContext.Inputs.PreviousBaseline)
	toTake := slices.DeleteFunc(slices.Clone(declaration.Groups), func(group GroupDeclaration) bool {
		return slices.Contains(measurement.Unchanged, group.Name)
	})
	if len(toTake) == 0 {
		return declaration.finish(stepContext, measurement, previous, nil, "")
	}
	cores := measurement.Machine.Cores
	sampler := measurement.Sampler
	if sampler == nil {
		defaulted, failure := DefaultSampler(measurement.Files, measurement.Clock, cores)
		if failure != nil {
			return steward.Refuse("the machine can't be read, so it can't be judged quiet: " + failure.Error())
		}
		sampler = defaulted
	}
	unsettled, failure := settle(stepContext, sampler, cores, declaration.Quiet, measurement.Clock)
	if failure != nil {
		return failure
	}
	if unsettled != "" {
		return declaration.finish(stepContext, measurement, previous, nil, unsettled)
	}
	watcher := watch(stepContext, sampler, cores, declaration.Quiet, measurement.Clock)
	taken, failure := measurement.Take(stepContext)
	samples := watcher.stop()
	if failure != nil {
		return failure
	}
	if failure := taken.check(declaration, measurement.Unchanged); failure != nil {
		return failure
	}
	if busy := judge(samples, cores, declaration.Quiet, taken.OwnCoreSeconds); busy != "" {
		return declaration.finish(stepContext, measurement, previous, nil, busy)
	}
	return declaration.finish(stepContext, measurement, previous, taken.Groups, "")
}

// check holds a measurement to what Measure needs before it waits on anything.
func (measurement Measurement) check(declaration Declaration) error {
	switch {
	case !fullCommit.MatchString(measurement.Commit):
		return fmt.Errorf("the measurement's commit %q isn't 40 lowercase hex digits", measurement.Commit)
	case measurement.Machine.Name == "" || measurement.Machine.Cores < 1:
		return errors.New("the measurement names no machine, or no cores, and the machine is a key of every group")
	case measurement.Take == nil:
		return errors.New("the measurement has nothing to take")
	}
	for _, name := range measurement.Unchanged {
		if _, declared := declaration.group(name); !declared {
			return fmt.Errorf("the measurement names %q unchanged, a group the declaration doesn't hold", name)
		}
	}
	return nil
}

// check holds what Take measured to the declaration: every group not unchanged taken once, at least one round, every
// metric of a group with one finite value a round, and nothing undeclared.
func (taken Taken) check(declaration Declaration, unchanged []string) error {
	if math.IsNaN(taken.OwnCoreSeconds) || math.IsInf(taken.OwnCoreSeconds, 0) || taken.OwnCoreSeconds < 0 {
		return fmt.Errorf("the measurement says its own runs kept %v core-seconds busy, not a finite amount of zero or more",
			taken.OwnCoreSeconds)
	}
	seen := map[string]bool{}
	for _, group := range taken.Groups {
		declared, found := declaration.group(group.Name)
		switch {
		case !found:
			return fmt.Errorf("the measurement took the group %q, which the declaration doesn't hold", group.Name)
		case slices.Contains(unchanged, group.Name):
			return fmt.Errorf("the measurement took the group %q, which it named unchanged", group.Name)
		case seen[group.Name]:
			return fmt.Errorf("the measurement took the group %q twice", group.Name)
		case group.Rounds < 1:
			return fmt.Errorf("the measurement took the group %q in %d rounds, and a group takes at least one", group.Name, group.Rounds)
		}
		seen[group.Name] = true
		for name := range group.With {
			if name == "" {
				return fmt.Errorf("the measurement took the group %q with a key that has no name", group.Name)
			}
		}
		for _, name := range slices.Sorted(maps.Keys(group.Values)) {
			if !slices.ContainsFunc(declared.Metrics, func(metric MetricDeclaration) bool { return metric.Name == name }) {
				return fmt.Errorf("the measurement took the metric %q in the group %q, which declares no such metric", name, group.Name)
			}
		}
		for _, metric := range declared.Metrics {
			values, found := group.Values[metric.Name]
			if !found {
				return fmt.Errorf("the measurement took the group %q without its metric %q", group.Name, metric.Name)
			}
			if len(values) != group.Rounds {
				return fmt.Errorf("the measurement took the metric %q %d times, and its group %q takes %d rounds", metric.Name,
					len(values), group.Name, group.Rounds)
			}
			if _, failure := SpreadOf(values); failure != nil {
				return fmt.Errorf("the metric %q: %w", metric.Name, failure)
			}
		}
	}
	for _, group := range declaration.Groups {
		if !seen[group.Name] && !slices.Contains(unchanged, group.Name) {
			return fmt.Errorf("the measurement didn't take the group %q, and didn't name it unchanged", group.Name)
		}
	}
	return nil
}

// finish writes the run's report and Baseline from what was taken. With notQuiet, why the machine wasn't quiet, nothing
// taken is kept: every group carries, NotQuiet, or Unchanged when the measurement named it so, and the run ends
// NotNow. Otherwise every group taken is this run's, every group named unchanged carries, the run is compared against
// previous, and a metric past its bound fails the step.
func (declaration Declaration) finish(
	stepContext *steward.Context,
	measurement Measurement,
	previous Previous,
	taken []GroupTaken,
	notQuiet string,
) error {
	groups := []Group{}
	for _, declared := range declaration.Groups {
		why := report.MeasurementNotQuiet
		if slices.Contains(measurement.Unchanged, declared.Name) {
			why = report.MeasurementUnchanged
		}
		index := slices.IndexFunc(taken, func(group GroupTaken) bool { return group.Name == declared.Name })
		if notQuiet != "" || index < 0 {
			if carried, found := carry(declared, previous, why); found {
				groups = append(groups, carried)
			}
			for _, metric := range declared.Metrics {
				if failure := stepContext.Metric(report.Metric{Name: metric.Name, Unit: metric.Unit, Better: metric.Better, Measured: why}); failure != nil {
					return failure
				}
			}
			continue
		}
		group := groupOf(declared, taken[index], measurement)
		groups = append(groups, group)
		for _, metric := range group.Metrics {
			if failure := stepContext.Metric(report.Metric{Name: metric.Name, Value: new(metric.Spread.Median),
				Unit: metric.Unit, Better: metric.Better, Measured: report.MeasurementMeasured}); failure != nil {
				return failure
			}
		}
	}
	compared := compare(declaration, previous, groups)
	note := compared.note
	if notQuiet != "" {
		note = "the machine wasn't quiet: " + notQuiet + ", so nothing was taken and every group's last numbers carry"
	}
	baseline := Baseline{Schema: Schema, Commit: measurement.Commit, Note: note, Groups: groups}
	if failure := baseline.check(); failure != nil {
		return fmt.Errorf("the baseline this run made doesn't hold: %w", failure)
	}
	if failure := stepContext.Baseline(baseline); failure != nil {
		return failure
	}
	fmt.Fprintf(stepContext.StandardOutput, "performance at %s: %s\n", shortCommit(measurement.Commit), note)
	if notQuiet != "" {
		return steward.NotNow(notQuiet)
	}
	for _, crossed := range compared.past {
		if failure := stepContext.Failure(report.Failure{Message: crossed.message()}); failure != nil {
			return failure
		}
	}
	if len(compared.past) > 0 {
		return steward.ErrStepFailed
	}
	return nil
}

// groupOf is a group this run took, its metrics in the declaration's order.
func groupOf(declared GroupDeclaration, taken GroupTaken, measurement Measurement) Group {
	with := map[string]string{}
	maps.Copy(with, taken.With)
	group := Group{Name: declared.Name, Commit: measurement.Commit, Machine: measurement.Machine, Subject: taken.Subject,
		With: with, Rounds: taken.Rounds, Metrics: []Metric{}}
	for _, metric := range declared.Metrics {
		// Taken.check has held every value finite and every metric taken, so the spread always reads.
		spread, _ := SpreadOf(taken.Values[metric.Name])
		group.Metrics = append(group.Metrics, Metric{Name: metric.Name, Unit: metric.Unit, Better: metric.Better, Spread: spread})
	}
	return group
}

// carry is declared's last numbers, from previous, carried by this run for why: the commit, machine, keys and rounds
// they were taken with kept, so the next run compares against them as they were taken. A metric the declaration no
// longer holds in the same unit and direction isn't carried, since it could never be compared again. A group with
// nothing to carry, none in previous or none of its metrics still declared, isn't carried at all.
func carry(declared GroupDeclaration, previous Previous, why report.Measurement) (Group, bool) {
	if previous.Unread != "" {
		return Group{}, false
	}
	index := slices.IndexFunc(previous.Baseline.Groups, func(group Group) bool { return group.Name == declared.Name })
	if index < 0 {
		return Group{}, false
	}
	carried := previous.Baseline.Groups[index]
	carried.Carried = why
	carried.With = maps.Clone(carried.With)
	if carried.With == nil {
		carried.With = map[string]string{}
	}
	carried.Metrics = slices.DeleteFunc(slices.Clone(carried.Metrics), func(metric Metric) bool {
		return !slices.ContainsFunc(declared.Metrics, func(still MetricDeclaration) bool {
			return still.Name == metric.Name && still.Unit == metric.Unit && still.Better == metric.Better
		})
	})
	if len(carried.Metrics) == 0 {
		return Group{}, false
	}
	return carried, true
}
