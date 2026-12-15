package performance

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/system-inc/steward-go/source/pool"
	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// The commits the tests measure, each 40 hex digits.
var (
	commitBefore  = strings.Repeat("a", 40)
	commitBetween = strings.Repeat("b", 40)
	commitNow     = strings.Repeat("c", 40)
)

// bench is the machine the tests measure on, and otherBench one with the same chip under another name.
var (
	bench      = Machine{Name: "bench", Chip: "Test Chip 1", Cores: 8}
	otherBench = Machine{Name: "other", Chip: "Test Chip 1", Cores: 8}
)

// fakeClock is time that moves only when a sample spans its seconds or a wait passes, so no test waits on the wall.
type fakeClock struct {
	mutex sync.Mutex
	now   time.Time
	waits int
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, time.December, 4, 12, 0, 0, 0, time.UTC)}
}

// advance moves the clock on by duration.
func (clock *fakeClock) advance(duration time.Duration) {
	clock.mutex.Lock()
	defer clock.mutex.Unlock()
	clock.now = clock.now.Add(duration)
}

// clock is the Clock a measurement reads.
func (clock *fakeClock) clock() Clock {
	return Clock{
		Now: func() time.Time {
			clock.mutex.Lock()
			defer clock.mutex.Unlock()
			return clock.now
		},
		Wait: func(waiting context.Context, duration time.Duration) error {
			if waiting.Err() != nil {
				return waiting.Err()
			}
			clock.mutex.Lock()
			clock.waits++
			clock.mutex.Unlock()
			clock.advance(duration)
			return nil
		},
	}
}

// reading is one read of a fake machine: a sample, or the failure it answers instead.
type reading struct {
	sample  Sample
	failure error
}

// errUnread is a read of the machine that failed, as a sampler with nothing to run answers.
var errUnread = errors.New("the sampler gave no report")

// fakeSampler answers settling's readings first, in order, then always's for as long as it is set, and otherwise
// each reading the measurement hands it, waiting for the next, so a test says exactly what was read while it ran.
type fakeSampler struct {
	clock    *fakeClock
	mutex    sync.Mutex
	settling []reading
	always   *reading
	handed   chan reading
	reads    atomic.Int64
}

func newFakeSampler(clock *fakeClock, settling ...reading) *fakeSampler {
	return &fakeSampler{clock: clock, settling: settling, handed: make(chan reading)}
}

// sampler is the Sampler a measurement reads. A sample spans its seconds on the clock.
func (fake *fakeSampler) sampler() Sampler {
	return func(sampling context.Context) (Sample, error) {
		fake.reads.Add(1)
		fake.mutex.Lock()
		var next *reading
		switch {
		case len(fake.settling) > 0:
			next = &fake.settling[0]
			fake.settling = fake.settling[1:]
		case fake.always != nil:
			next = fake.always
		}
		fake.mutex.Unlock()
		if next == nil {
			select {
			case handed := <-fake.handed:
				next = &handed
			case <-sampling.Done():
				return Sample{}, sampling.Err()
			}
		}
		if next.failure != nil {
			return Sample{}, next.failure
		}
		fake.clock.advance(time.Duration(next.sample.Seconds * float64(time.Second)))
		return next.sample, nil
	}
}

// quietSample is a machine with one core busy over two seconds, and busySample one with six.
var (
	quietSample = Sample{BusyCores: 1, Seconds: 2}
	busySample  = Sample{BusyCores: 6, Seconds: 2}
)

// take is a Take that hands the sampler each of samples, as the machine read while the runs ran, and answers taken.
// taken counts the calls.
func (fake *fakeSampler) take(calls *atomic.Int64, taken Taken, samples ...Sample) func(context.Context) (Taken, error) {
	return func(taking context.Context) (Taken, error) {
		calls.Add(1)
		for _, sample := range samples {
			select {
			case fake.handed <- reading{sample: sample}:
			case <-taking.Done():
				return Taken{}, taking.Err()
			}
		}
		return taken, nil
	}
}

// timeDeclaration is a declaration of two groups: build, two times in milliseconds, and size, a binary's bytes.
func timeDeclaration() Declaration {
	return Declaration{
		Groups: []GroupDeclaration{
			{Name: "build", Metrics: []MetricDeclaration{
				{DeclaredMetric: report.DeclaredMetric{Name: "build.cold", Unit: "ms", Better: report.BetterLower}},
				{DeclaredMetric: report.DeclaredMetric{Name: "build.warm", Unit: "ms", Better: report.BetterLower}},
			}},
			{Name: "size", Metrics: []MetricDeclaration{
				{DeclaredMetric: report.DeclaredMetric{Name: "size.binary", Unit: "bytes", Better: report.BetterLower}},
			}},
		},
	}
}

// buildTaken and sizeTaken are takings of each group of timeDeclaration.
func buildTaken(cold []float64, warm []float64) GroupTaken {
	return GroupTaken{Name: "build", With: map[string]string{"go": "go1.27.4"}, Rounds: len(cold),
		Values: map[string][]float64{"build.cold": cold, "build.warm": warm}}
}

func sizeTaken(bytes float64) GroupTaken {
	return GroupTaken{Name: "size", With: map[string]string{"go": "go1.27.4"}, Rounds: 1,
		Values: map[string][]float64{"size.binary": {bytes}}}
}

// ran is a measure run: its exit, its report, and what it said.
type ran struct {
	exit   int
	report report.Result
	output string
	errors string
}

// runMeasure runs declaration's measure command once over measurement, the baseline handed back as previous, nil for
// none, and reads its report.
func runMeasure(t *testing.T, declaration Declaration, measurement Measurement, previous any) ran {
	t.Helper()
	variables := map[string]string{}
	if previous != nil {
		text, isText := previous.(string)
		if !isText {
			encoded, failure := json.Marshal(previous)
			if failure != nil {
				t.Fatal(failure)
			}
			text = string(encoded)
		}
		variables[steward.VariablePreviousBaseline] = base64.StdEncoding.EncodeToString([]byte(text))
	}
	project := steward.Project{
		Name:    "fixture",
		Metrics: declaration.Metrics(),
		Measure: &steward.Command{Steps: []steward.Step{{Name: "Measure", Phase: report.PhaseMeasure,
			Run: func(stepContext *steward.Context) error { return declaration.Measure(stepContext, measurement) }}}},
	}
	var output, errorOutput bytes.Buffer
	var ticks atomic.Int64
	start := time.Date(2026, time.December, 4, 12, 0, 0, 0, time.UTC)
	exit := steward.Run(project, []string{"measure"}, steward.Environment{
		StandardOutput:   &output,
		StandardError:    &errorOutput,
		Variables:        variables,
		WorkingDirectory: t.TempDir(),
		Now:              func() time.Time { return start.Add(time.Duration(ticks.Add(1)) * time.Millisecond) },
		// A measure holds every token of the machine's pool, so it is handed one of the test's own, on four cores,
		// that sets no niceness and reads no home.
		Pool: pool.Host{
			ProcessIdentifier: os.Getpid(),
			Cores:             func() int { return 4 },
			SetNiceness:       func(int) error { return nil },
			Now:               time.Now,
			LookInterval:      5 * time.Millisecond,
			Directory:         filepath.Join(t.TempDir(), "pool"),
		},
	})
	read, failure := report.ReadLog(strings.NewReader(output.String()), report.ReadOptions{Exit: new(exit)})
	if failure != nil || read.Answer != report.AnswerRead {
		t.Fatalf("the report doesn't read: %v %v\n%s", failure, read.Refusal, output.String())
	}
	return ran{exit: exit, report: read, output: output.String(), errors: errorOutput.String()}
}

// metrics are the run's Metric objects, by name.
func (result ran) metrics() map[string]report.Metric {
	metrics := map[string]report.Metric{}
	for _, read := range result.report.Objects {
		if metric, isMetric := read.Object.(report.Metric); isMetric {
			metrics[metric.Name] = metric
		}
	}
	return metrics
}

// baseline is the run's Baseline, read as the next run reads it.
func (result ran) baseline(t *testing.T) Baseline {
	t.Helper()
	for _, read := range result.report.Objects {
		if held, isBaseline := read.Object.(report.Baseline); isBaseline {
			previous := Read(held.Value)
			if previous.Unread != "" {
				t.Fatalf("the run's baseline doesn't read back: %s\n%s", previous.Unread, held.Value)
			}
			return previous.Baseline
		}
	}
	t.Fatalf("the run wrote no baseline\n%s", result.errors)
	return Baseline{}
}

// failures are the messages of the run's Failure objects.
func (result ran) failures() []string {
	messages := []string{}
	for _, read := range result.report.Objects {
		if failure, isFailure := read.Object.(report.Failure); isFailure {
			messages = append(messages, failure.Message)
		}
	}
	return messages
}

// reason is the run's End's reason, empty when it gave none.
func (result ran) reason() string {
	for _, read := range result.report.Objects {
		if ended, isEnd := read.Object.(report.End); isEnd && ended.Reason != nil {
			return *ended.Reason
		}
	}
	return ""
}

// groupNamed is the baseline's named group, failing the test when it has none.
func groupNamed(t *testing.T, baseline Baseline, name string) Group {
	t.Helper()
	for _, group := range baseline.Groups {
		if group.Name == name {
			return group
		}
	}
	t.Fatalf("the baseline holds no group %q: %+v", name, baseline.Groups)
	return Group{}
}

// previousOf is a baseline of commit holding groups.
func previousOf(commit string, groups ...Group) Baseline {
	return Baseline{Schema: Schema, Commit: commit, Note: "", Groups: groups}
}

// buildGroup and sizeGroup are groups of timeDeclaration as an earlier run took them on machine at commit.
func buildGroup(commit string, machine Machine, cold Spread, warm Spread) Group {
	return Group{Name: "build", Commit: commit, Machine: machine, With: map[string]string{"go": "go1.27.4"}, Rounds: 3,
		Metrics: []Metric{
			{Name: "build.cold", Unit: "ms", Better: report.BetterLower, Spread: cold},
			{Name: "build.warm", Unit: "ms", Better: report.BetterLower, Spread: warm},
		}}
}

func sizeGroup(commit string, machine Machine, bytes float64) Group {
	return Group{Name: "size", Commit: commit, Machine: machine, With: map[string]string{"go": "go1.27.4"}, Rounds: 1,
		Metrics: []Metric{{Name: "size.binary", Unit: "bytes", Better: report.BetterLower,
			Spread: Spread{Median: bytes, Minimum: bytes, Maximum: bytes}}}}
}

// quietMeasurement is a measurement at commitNow on bench that settles at once and is read quiet twice while it
// takes taken. calls counts its takes.
func quietMeasurement(taken Taken, calls *atomic.Int64) (Measurement, *fakeSampler, *fakeClock) {
	clock := newFakeClock()
	sampler := newFakeSampler(clock, reading{sample: quietSample})
	return Measurement{
		Commit:  commitNow,
		Machine: bench,
		Sampler: sampler.sampler(),
		Take:    sampler.take(calls, taken, quietSample, quietSample),
		Clock:   clock.clock(),
	}, sampler, clock
}
