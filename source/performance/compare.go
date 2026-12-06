package performance

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/system-inc/steward-go/source/report"
)

// Floor is how far a metric's median must move, beside its range leaving the old one, for it to read moved: past the
// larger of Relative, a share of the old median, and Absolute, in the metric's own unit. Ranges alone read a move in
// noise at a few rounds: for a number that didn't change, the chance that its new rounds all land on one side of the
// old ones is 2 in C(2n, n), 2 in 20 at three rounds. Both at zero is the ranges alone.
type Floor struct {
	Relative float64
	Absolute float64
}

// DefaultFloor is the floor of a metric whose project sets none: two percent of the old median.
var DefaultFloor = Floor{Relative: 0.02}

// Bound is how far a metric may move the wrong way before the run fails: a move past the larger of Relative, a share
// of the old median, and Absolute, in the metric's own unit. It is read only of a metric that moved by its floor, so a
// bound never fails a number that reads level.
type Bound struct {
	Relative float64
	Absolute float64
}

// limit is the larger of a share of median and an amount, the one shape a floor and a bound share.
func limit(relative float64, absolute float64, median float64) float64 {
	return max(relative*math.Abs(median), absolute)
}

// Direction is which way a metric moved against its baseline.
type Direction string

// The ways a metric reads against its baseline.
const (
	// DirectionLevel is a metric whose ranges overlap, an end shared included, or whose median moved no more than its
	// floor.
	DirectionLevel Direction = "Level"
	// DirectionLower and DirectionHigher are a metric whose whole new range is below or above its old one, and whose
	// median moved past its floor.
	DirectionLower  Direction = "Lower"
	DirectionHigher Direction = "Higher"
)

// Moved is how after reads against before, by the floor's rule.
func Moved(before Spread, after Spread, floor Floor) Direction {
	if math.Abs(after.Median-before.Median) <= limit(floor.Relative, floor.Absolute, before.Median) {
		return DirectionLevel
	}
	switch {
	case after.Maximum < before.Minimum:
		return DirectionLower
	case after.Minimum > before.Maximum:
		return DirectionHigher
	}
	return DirectionLevel
}

// worse says whether a move in direction is the wrong way for a metric that is better.
func worse(direction Direction, better report.Better) bool {
	return (direction == DirectionHigher && better == report.BetterLower) ||
		(direction == DirectionLower && better == report.BetterHigher)
}

// past is a metric's move past its bound: the metric, its numbers before and after, the commit it is read against,
// and what its bound allowed.
type past struct {
	metric  string
	before  Spread
	after   Spread
	unit    string
	against string
	allowed float64
}

// message is a bound's Failure, naming the metric and both numbers.
func (crossed past) message() string {
	return fmt.Sprintf("%s moved the wrong way past its bound: %s, was %s at %s, a change of %s where its bound allows %s",
		crossed.metric, amount(crossed.after.Median, crossed.unit), amount(crossed.before.Median, crossed.unit),
		shortCommit(crossed.against), amount(math.Abs(crossed.after.Median-crossed.before.Median), crossed.unit),
		amount(crossed.allowed, crossed.unit))
}

// comparison is a run read against its baseline: the note, in words, and every metric past its bound.
type comparison struct {
	note string
	past []past
}

// compare reads current against previous, a group at a time. A baseline that didn't read, of another schema among
// them, stops everything. A group carried this run isn't compared, since its numbers are an earlier run's. A group
// whose machine, keys or rounds differ from its baseline's is measured and not compared, and the note says why. Within
// a group compared, each metric is read by Moved, and a metric whose unit or direction changed is named, never compared.
func compare(declaration Declaration, previous Previous, current []Group) comparison {
	if previous.Unread != "" {
		return comparison{note: previous.Unread + ", so nothing is compared"}
	}
	said := []string{}
	crossed := []past{}
	for _, declared := range declaration.Groups {
		currentIndex := slices.IndexFunc(current, func(group Group) bool { return group.Name == declared.Name })
		if currentIndex < 0 {
			said = append(said, declared.Name+" not taken, and the baseline holds none of its numbers to carry")
			continue
		}
		group := current[currentIndex]
		index := slices.IndexFunc(previous.Baseline.Groups, func(before Group) bool { return before.Name == group.Name })
		if group.Carried != "" {
			said = append(said, fmt.Sprintf("%s not taken (%s), its numbers from %s carried", group.Name, group.Carried,
				shortCommit(group.Commit)))
			continue
		}
		if index < 0 {
			said = append(said, group.Name+" new")
			continue
		}
		before := previous.Baseline.Groups[index]
		against := shortCommit(before.Commit)
		if before.Carried != "" {
			against += " (carried)"
		}
		if group.Machine != before.Machine {
			said = append(said, fmt.Sprintf("%s taken on %s, and the baseline's at %s on %s: another machine, so not compared",
				group.Name, machineNamed(group.Machine), against, machineNamed(before.Machine)))
			continue
		}
		if differences := keysApart(before, group); len(differences) > 0 {
			said = append(said, fmt.Sprintf("%s taken with other keys than the baseline's at %s (%s), so not compared",
				group.Name, against, strings.Join(differences, "; ")))
			continue
		}
		lines := []string{}
		for _, metric := range group.Metrics {
			beforeIndex := slices.IndexFunc(before.Metrics, func(old Metric) bool { return old.Name == metric.Name })
			if beforeIndex < 0 {
				lines = append(lines, metric.Name+" new")
				continue
			}
			old := before.Metrics[beforeIndex]
			if old.Unit != metric.Unit || old.Better != metric.Better {
				lines = append(lines, fmt.Sprintf("%s in %s, %s better, and the baseline's in %s, %s better, so not compared",
					metric.Name, metric.Unit, metric.Better, old.Unit, old.Better))
				continue
			}
			declared, _ := declaration.metric(metric.Name)
			direction := Moved(old.Spread, metric.Spread, declaration.floorOf(declared))
			if direction == DirectionLevel {
				continue
			}
			lines = append(lines, movedSaid(metric, old.Spread, direction))
			if declared.Bound == nil || !worse(direction, metric.Better) {
				continue
			}
			allowed := limit(declared.Bound.Relative, declared.Bound.Absolute, old.Spread.Median)
			if math.Abs(metric.Spread.Median-old.Spread.Median) > allowed {
				crossed = append(crossed, past{metric: metric.Name, before: old.Spread, after: metric.Spread,
					unit: metric.Unit, against: before.Commit, allowed: allowed})
			}
		}
		for _, old := range before.Metrics {
			if !slices.ContainsFunc(group.Metrics, func(metric Metric) bool { return metric.Name == old.Name }) {
				lines = append(lines, old.Name+" gone")
			}
		}
		if len(lines) == 0 {
			lines = []string{"level"}
		}
		said = append(said, fmt.Sprintf("%s against %s: %s", group.Name, against, strings.Join(lines, ", ")))
	}
	for _, before := range previous.Baseline.Groups {
		if _, declared := declaration.group(before.Name); !declared {
			said = append(said, before.Name+" gone")
		}
	}
	return comparison{note: strings.Join(said, "; "), past: crossed}
}

// keysApart is every way two takings of a group differ beside the machine: each key of With, old to new, a key one
// lacks said as none, and the rounds.
func keysApart(before Group, after Group) []string {
	names := slices.Sorted(maps.Keys(before.With))
	for name := range after.With {
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	differences := []string{}
	for _, name := range names {
		old, hadOld := before.With[name]
		now, hasNow := after.With[name]
		if hadOld == hasNow && old == now {
			continue
		}
		differences = append(differences, fmt.Sprintf("%s %s to %s", name, keyValue(old, hadOld), keyValue(now, hasNow)))
	}
	if before.Rounds != after.Rounds {
		differences = append(differences, fmt.Sprintf("rounds %d to %d", before.Rounds, after.Rounds))
	}
	return differences
}

// keyValue is a key's value as a note says it, quoted so an empty value or one with spaces reads whole, and none when
// the group doesn't have the key.
func keyValue(value string, has bool) string {
	if !has {
		return "none"
	}
	return strconv.Quote(value)
}

// movedSaid is a metric that moved, as the note says it: better or worse, by how much and what share of the old
// median, and both medians.
func movedSaid(metric Metric, before Spread, direction Direction) string {
	way := "better"
	if worse(direction, metric.Better) {
		way = "worse"
	}
	change := math.Abs(metric.Spread.Median - before.Median)
	share := ""
	if before.Median != 0 {
		share = fmt.Sprintf(", %d%%", int(math.Round(change/math.Abs(before.Median)*100)))
	}
	return fmt.Sprintf("%s %s by %s%s, ranges apart (%s, was %s)", metric.Name, way, amount(change, metric.Unit), share,
		amount(metric.Spread.Median, metric.Unit), amount(before.Median, metric.Unit))
}

// amount is a number in its unit, as a note says it, to six places, so a difference of two floats reads as the
// number it is rather than as its last binary digit.
func amount(value float64, unit string) string {
	return strconv.FormatFloat(math.Round(value*1e6)/1e6, 'f', -1, 64) + " " + unit
}

// machineNamed is a machine as a note names it.
func machineNamed(machine Machine) string {
	return fmt.Sprintf("%s (%s, %d cores)", machine.Name, machine.Chip, machine.Cores)
}
