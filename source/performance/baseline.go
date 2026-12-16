// Package performance is a project's measure command over the report's Metric and Baseline. Each measurement is a
// median of its rounds with their least and most, compared only with one taken on the same machine, with the same
// tools and the same rounds, and a number this run didn't take is carried in the Baseline from the run that last took
// it, never reported as this run's.
package performance

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"

	"github.com/system-inc/steward-go/source/report"
)

// Schema is the version of the Baseline this package writes and reads. A Baseline of any other is read as none, so a
// key another schema names otherwise is never read as a zero.
const Schema = 5

// Spread is one metric's rounds: their median, the mean of the middle two when there are an even number of them, and
// their least and most, in the metric's own unit.
type Spread struct {
	Median  float64 `json:"median"`
	Minimum float64 `json:"minimum"`
	Maximum float64 `json:"maximum"`
}

// SpreadOf is the spread of values, one a round. It refuses none, and any value that isn't a finite number, since a
// spread of them would compare as a number.
func SpreadOf(values []float64) (Spread, error) {
	if len(values) == 0 {
		return Spread{}, errors.New("a spread is of at least one round, and was given none")
	}
	for _, value := range values {
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return Spread{}, fmt.Errorf("a round's value is %v, not a finite number", value)
		}
	}
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	middle := len(sorted) / 2
	median := sorted[middle]
	if len(sorted)%2 == 0 {
		median = (sorted[middle-1] + sorted[middle]) / 2
	}
	return Spread{Median: median, Minimum: sorted[0], Maximum: sorted[len(sorted)-1]}, nil
}

// Machine is the machine a group's numbers were taken on. It is a key of every group: numbers from another machine
// are never compared, and a machine keeps its name across a change of hardware, so its chip and cores are keys too.
type Machine struct {
	Name  string `json:"name"`
	Chip  string `json:"chip"`
	Cores int    `json:"cores"`
}

// Baseline is what a measure run hands its next run: every group's last numbers, each with the commit they were taken
// at, and the run's note on how it compared with the one before.
type Baseline struct {
	Schema int `json:"schema"`
	// Commit is the commit this run measured.
	Commit string  `json:"commit"`
	Note   string  `json:"note"`
	Groups []Group `json:"groups"`
}

// Group is a set of metrics taken together, with the same things: the machine, the keys in With, and the rounds. A
// difference in any of them leaves the group's metrics measured and not compared.
type Group struct {
	Name string `json:"name"`
	// Commit is the commit these numbers were taken at, which is an earlier run's when they are carried.
	Commit string `json:"commit"`
	// Carried says why this run didn't take the group's numbers, NotQuiet or Unchanged, so they are an earlier run's.
	// Empty when this run took them.
	Carried report.Measurement `json:"carried,omitempty"`
	Machine Machine            `json:"machine"`
	// Subject names what was measured, such as the measured program's digest. It is never compared: a project reads
	// it from the baseline to decide a group is unchanged, as a program built again to the same bytes is.
	Subject string `json:"subject,omitempty"`
	// With are the keys the numbers were taken with beside the machine, such as a toolchain's version or how the
	// measured program was built, each a name to its value.
	With    map[string]string `json:"with"`
	Rounds  int               `json:"rounds"`
	Metrics []Metric          `json:"metrics"`
}

// Metric is one metric's spread, with the unit and direction it was declared in when it was taken.
type Metric struct {
	Name   string        `json:"name"`
	Unit   string        `json:"unit"`
	Better report.Better `json:"better"`
	Spread Spread        `json:"spread"`
}

// Previous is the Baseline a run is read against, as the runner handed it in STEWARD_PREVIOUS_BASELINE.
type Previous struct {
	Baseline Baseline
	// Unread says why there is none to read against: none was handed, or what was handed isn't a Baseline of Schema.
	// Empty when Baseline holds one.
	Unread string
}

// fullCommit is a commit as a Baseline names one: all 40 lowercase hex digits.
var fullCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)

// Read reads the Baseline the runner handed back. A Baseline that doesn't read is never fatal: the run's numbers stand
// without a comparison, and Unread says why. JSON that isn't a Baseline of Schema, with nothing unknown in it and
// every field whole, doesn't read, since a field read as a zero would compare as a number. The Baseline is JSON with
// no comments, as Report.md holds every Baseline to.
func Read(handed json.RawMessage) Previous {
	if len(bytes.TrimSpace(handed)) == 0 {
		return Previous{Unread: "no baseline was handed"}
	}
	// The probe reads the whole text, so anything after the object refuses here, before the schema is trusted.
	var probe struct {
		Schema *int `json:"schema"`
	}
	if failure := json.Unmarshal(handed, &probe); failure != nil {
		return Previous{Unread: "the baseline isn't one JSON object: " + failure.Error()}
	}
	if probe.Schema == nil {
		return Previous{Unread: "the baseline names no schema"}
	}
	if *probe.Schema != Schema {
		return Previous{Unread: fmt.Sprintf("the baseline is schema %d, not %d", *probe.Schema, Schema)}
	}
	decoder := json.NewDecoder(bytes.NewReader(handed))
	decoder.DisallowUnknownFields()
	baseline := Baseline{}
	if failure := decoder.Decode(&baseline); failure != nil {
		return Previous{Unread: "the baseline doesn't read: " + failure.Error()}
	}
	if failure := baseline.check(); failure != nil {
		return Previous{Unread: "the baseline doesn't read: " + failure.Error()}
	}
	return Previous{Baseline: baseline}
}

// check holds a Baseline to what this package writes, so one read back is whole and one written is one Read reads.
func (baseline Baseline) check() error {
	if baseline.Schema != Schema {
		return fmt.Errorf("it is schema %d, not %d", baseline.Schema, Schema)
	}
	if !fullCommit.MatchString(baseline.Commit) {
		return fmt.Errorf("its commit %q isn't 40 lowercase hex digits", baseline.Commit)
	}
	groups := map[string]bool{}
	metrics := map[string]bool{}
	for _, group := range baseline.Groups {
		switch {
		case group.Name == "":
			return errors.New("a group has no name")
		case groups[group.Name]:
			return fmt.Errorf("the group %q is named twice", group.Name)
		case !fullCommit.MatchString(group.Commit):
			return fmt.Errorf("the group %q's commit %q isn't 40 lowercase hex digits", group.Name, group.Commit)
		case group.Carried != "" && group.Carried != report.MeasurementNotQuiet && group.Carried != report.MeasurementUnchanged:
			return fmt.Errorf("the group %q is carried as %q, which is neither NotQuiet nor Unchanged", group.Name, group.Carried)
		case group.Machine.Name == "" || group.Machine.Cores < 1:
			return fmt.Errorf("the group %q names no machine, or no cores", group.Name)
		case group.Rounds < 1:
			return fmt.Errorf("the group %q took %d rounds, and a group takes at least one", group.Name, group.Rounds)
		}
		groups[group.Name] = true
		for name := range group.With {
			if name == "" {
				return fmt.Errorf("the group %q has a key with no name", group.Name)
			}
		}
		for _, metric := range group.Metrics {
			switch {
			case metric.Name == "":
				return fmt.Errorf("a metric of the group %q has no name", group.Name)
			case metrics[metric.Name]:
				return fmt.Errorf("the metric %q is named twice", metric.Name)
			case metric.Unit == "":
				return fmt.Errorf("the metric %q has no unit", metric.Name)
			case metric.Better != report.BetterLower && metric.Better != report.BetterHigher:
				return fmt.Errorf("the metric %q's better is %q, neither Lower nor Higher", metric.Name, metric.Better)
			}
			metrics[metric.Name] = true
			spread := metric.Spread
			for _, value := range []float64{spread.Median, spread.Minimum, spread.Maximum} {
				if math.IsNaN(value) || math.IsInf(value, 0) {
					return fmt.Errorf("the metric %q's spread holds %v, not a finite number", metric.Name, value)
				}
			}
			if spread.Minimum > spread.Median || spread.Median > spread.Maximum {
				return fmt.Errorf("the metric %q's median %v isn't between its minimum %v and maximum %v", metric.Name,
					spread.Median, spread.Minimum, spread.Maximum)
			}
		}
	}
	return nil
}

// shortCommit is a commit as a note names it.
func shortCommit(commit string) string {
	return commit[:min(7, len(commit))]
}
