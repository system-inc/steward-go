package performance

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/system-inc/steward-go/source/report"
)

// TestAMeasuredRunWritesEachMediansMetricAndItsSpreadInTheBaseline holds a quiet run with no baseline to its report:
// a Metric for every declared metric, measured, its value the median of its rounds; one Baseline of this schema
// holding each group's spread, the commit it was taken at, the machine and keys it was taken with; and a note saying
// nothing is compared.
func TestAMeasuredRunWritesEachMediansMetricAndItsSpreadInTheBaseline(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	measurement, _, _ := quietMeasurement(Taken{Groups: []GroupTaken{
		buildTaken([]float64{120, 100, 110}, []float64{51, 50, 49}),
		sizeTaken(4096),
	}}, &calls)
	result := runMeasure(t, timeDeclaration(), measurement, nil)
	if result.exit != 0 {
		t.Fatalf("the run exited %d: %s", result.exit, result.errors)
	}
	metrics := result.metrics()
	for name, want := range map[string]float64{"build.cold": 110, "build.warm": 50, "size.binary": 4096} {
		if metric := metrics[name]; metric.Measured != report.MeasurementMeasured || metric.Value == nil || *metric.Value != want {
			t.Errorf("%s is written %+v, want measured at %v", name, metric, want)
		}
	}
	baseline := result.baseline(t)
	build := groupNamed(t, baseline, "build")
	if baseline.Commit != commitNow || build.Commit != commitNow || build.Carried != "" || build.Machine != bench ||
		build.With["go"] != "go1.27.4" || build.Rounds != 3 {
		t.Errorf("the build group is held as %+v", build)
	}
	if build.Metrics[0].Spread != (Spread{Median: 110, Minimum: 100, Maximum: 120}) {
		t.Errorf("build.cold's spread is %+v", build.Metrics[0].Spread)
	}
	if baseline.Note != "no baseline was handed, so nothing is compared" {
		t.Errorf("the note is %q", baseline.Note)
	}
	if !strings.Contains(result.output, "performance at ccccccc: no baseline was handed") {
		t.Errorf("the run doesn't say its note on its output:\n%s", result.output)
	}
}

// TestAMachineThatIsntQuietCarriesTheLastNumbers holds the carry: a run whose machine wasn't quiet while it measured
// keeps none of its numbers. Every Metric says NotQuiet with no value, the Baseline carries each group's last numbers
// as they were taken, with the commit they were taken at, and the run ends NotNow, exit 75.
func TestAMachineThatIsntQuietCarriesTheLastNumbers(t *testing.T) {
	t.Parallel()
	previous := previousOf(commitBefore,
		buildGroup(commitBefore, bench, Spread{Median: 100, Minimum: 98, Maximum: 102}, Spread{Median: 50, Minimum: 49, Maximum: 51}),
		sizeGroup(commitBefore, bench, 1000))
	clock := newFakeClock()
	sampler := newFakeSampler(clock, reading{sample: quietSample})
	var calls atomic.Int64
	measurement := Measurement{Commit: commitNow, Machine: bench, Sampler: sampler.sampler(), Clock: clock.clock(),
		Take: sampler.take(&calls, Taken{Groups: []GroupTaken{
			buildTaken([]float64{300, 300, 300}, []float64{300, 300, 300}),
			sizeTaken(3000),
		}}, busySample, busySample)}
	result := runMeasure(t, timeDeclaration(), measurement, previous)
	if result.exit != 75 || !strings.Contains(result.reason(), "other processes kept 6.00 of its 8 cores busy") {
		t.Fatalf("a busy machine's run exited %d saying %q, want 75 and why", result.exit, result.reason())
	}
	for name, metric := range result.metrics() {
		if metric.Measured != report.MeasurementNotQuiet || metric.Value != nil {
			t.Errorf("%s is written %+v, and a number a busy machine took is never reported", name, metric)
		}
	}
	baseline := result.baseline(t)
	build := groupNamed(t, baseline, "build")
	if baseline.Commit != commitNow || build.Commit != commitBefore || build.Carried != report.MeasurementNotQuiet ||
		build.Metrics[0].Spread.Median != 100 {
		t.Errorf("the build group is carried as %+v in a baseline of %s", build, baseline.Commit)
	}
}

// TestACarryKeepsTheCommitItWasTakenAt holds a carry across runs: a group carried twice still names the commit it was
// taken at, and the next quiet run is compared against the carried numbers, saying they were carried.
func TestACarryKeepsTheCommitItWasTakenAt(t *testing.T) {
	t.Parallel()
	carried := previousOf(commitBetween,
		buildGroup(commitBefore, bench, Spread{Median: 100, Minimum: 98, Maximum: 102}, Spread{Median: 50, Minimum: 49, Maximum: 51}),
		sizeGroup(commitBefore, bench, 1000))
	carried.Groups[0].Carried = report.MeasurementNotQuiet
	carried.Groups[1].Carried = report.MeasurementNotQuiet

	clock := newFakeClock()
	sampler := newFakeSampler(clock, reading{sample: quietSample})
	var calls atomic.Int64
	busy := Measurement{Commit: commitNow, Machine: bench, Sampler: sampler.sampler(), Clock: clock.clock(),
		Take: sampler.take(&calls, Taken{Groups: []GroupTaken{buildTaken([]float64{1, 1, 1}, []float64{1, 1, 1}), sizeTaken(1)}}, busySample)}
	if build := groupNamed(t, runMeasure(t, timeDeclaration(), busy, carried).baseline(t), "build"); build.Commit != commitBefore {
		t.Errorf("a group carried again names %s, and was taken at %s", build.Commit, commitBefore)
	}

	quiet, _, _ := quietMeasurement(Taken{Groups: []GroupTaken{
		buildTaken([]float64{100, 101, 99}, []float64{80, 81, 79}),
		sizeTaken(1000),
	}}, &calls)
	note := runMeasure(t, timeDeclaration(), quiet, carried).baseline(t).Note
	want := "build against aaaaaaa (carried): build.warm worse by 30 ms, 60%, ranges apart (80 ms, was 50 ms)"
	if !strings.Contains(note, want) {
		t.Errorf("the note doesn't say %q:\n%s", want, note)
	}
}

// TestAnUnchangedGroupIsntTakenAndCarries holds Unchanged: a group the measurement names unchanged isn't taken, its
// Metrics say Unchanged with no value, and its last numbers carry, while the rest is taken and compared. With every
// group unchanged nothing is taken and the machine isn't read at all.
func TestAnUnchangedGroupIsntTakenAndCarries(t *testing.T) {
	t.Parallel()
	previous := previousOf(commitBefore,
		buildGroup(commitBefore, bench, Spread{Median: 100, Minimum: 98, Maximum: 102}, Spread{Median: 50, Minimum: 49, Maximum: 51}),
		sizeGroup(commitBefore, bench, 1000))
	previous.Groups[0].Subject = "digest one"
	var calls atomic.Int64
	size := sizeTaken(1000)
	size.Subject = "digest two"
	measurement, _, _ := quietMeasurement(Taken{Groups: []GroupTaken{size}}, &calls)
	measurement.Unchanged = []string{"build"}
	result := runMeasure(t, timeDeclaration(), measurement, previous)
	if result.exit != 0 {
		t.Fatalf("the run exited %d: %s", result.exit, result.errors)
	}
	if metric := result.metrics()["build.cold"]; metric.Measured != report.MeasurementUnchanged || metric.Value != nil {
		t.Errorf("build.cold is written %+v", metric)
	}
	baseline := result.baseline(t)
	if build := groupNamed(t, baseline, "build"); build.Carried != report.MeasurementUnchanged || build.Commit != commitBefore ||
		build.Subject != "digest one" {
		t.Errorf("the build group is held as %+v", build)
	}
	if subject := groupNamed(t, baseline, "size").Subject; subject != "digest two" {
		t.Errorf("the size group's subject is %q, and was taken as digest two", subject)
	}
	if !strings.Contains(baseline.Note, "build not taken (Unchanged), its numbers from aaaaaaa carried; size against aaaaaaa: level") {
		t.Errorf("the note is %q", baseline.Note)
	}

	clock := newFakeClock()
	unread := Measurement{Commit: commitNow, Machine: bench, Unchanged: []string{"build", "size"}, Clock: clock.clock(),
		Take: newFakeSampler(clock).take(&calls, Taken{})}
	calls.Store(0)
	if result := runMeasure(t, timeDeclaration(), unread, previous); result.exit != 0 || calls.Load() != 0 {
		t.Errorf("a run with every group unchanged exited %d and took %d times: %s", result.exit, calls.Load(), result.errors)
	}
}

// TestAMachineThatNeverSettlesTakesNothing holds the settle: a machine whose busy cores stay over the quiet share
// through the settle's wait is never measured, and the run ends NotNow, saying how busy it was and for how long.
func TestAMachineThatNeverSettlesTakesNothing(t *testing.T) {
	t.Parallel()
	clock := newFakeClock()
	sampler := newFakeSampler(clock)
	sampler.always = &reading{sample: Sample{BusyCores: 5, Seconds: 2}}
	var calls atomic.Int64
	measurement := Measurement{Commit: commitNow, Machine: bench, Sampler: sampler.sampler(), Clock: clock.clock(),
		Take: sampler.take(&calls, Taken{})}
	result := runMeasure(t, timeDeclaration(), measurement, nil)
	want := "the machine never settled before the runs: 5.00 of its 8 cores were still busy after 3m0s, where a quiet machine settles at or under 2.00"
	if result.exit != 75 || result.reason() != "not now, said Measure: "+want || calls.Load() != 0 {
		t.Errorf("an unsettled machine's run exited %d saying %q, and took %d times", result.exit, result.reason(), calls.Load())
	}
	for name, metric := range result.metrics() {
		if metric.Measured != report.MeasurementNotQuiet {
			t.Errorf("%s is written %+v", name, metric)
		}
	}
}

// TestAFailedReadPausesAndNothingReadIsntQuiet holds that a read that fails waits the quiet's pause before the next,
// so a sampler that fails at once never spins, and that a machine nothing was read of is never quiet: not when it
// settles, and not while it is measured. Holding the machine is a claim, and a claim is not a reading.
func TestAFailedReadPausesAndNothingReadIsntQuiet(t *testing.T) {
	t.Parallel()
	clock := newFakeClock()
	sampler := newFakeSampler(clock)
	sampler.always = &reading{failure: errUnread}
	var calls atomic.Int64
	measurement := Measurement{Commit: commitNow, Machine: bench, Sampler: sampler.sampler(), Clock: clock.clock(),
		Take: sampler.take(&calls, Taken{})}
	result := runMeasure(t, timeDeclaration(), measurement, nil)
	if result.exit != 75 || !strings.Contains(result.reason(), "no sample of the machine read in 3m0s") {
		t.Errorf("a machine never read exited %d saying %q", result.exit, result.reason())
	}
	// 180 s of 5 s pauses: a read at each, and one more as the wait runs out.
	if reads := sampler.reads.Load(); reads != 37 || clock.waits != 36 {
		t.Errorf("the settle read %d times and paused %d times, want 37 and 36", reads, clock.waits)
	}

	var unwatchedCalls atomic.Int64
	unwatched, _, _ := quietMeasurement(Taken{}, &unwatchedCalls)
	settled := newFakeClock()
	unwatchedSampler := newFakeSampler(settled, reading{sample: quietSample})
	unwatched.Sampler, unwatched.Clock = unwatchedSampler.sampler(), settled.clock()
	unwatched.Take = unwatchedSampler.take(&unwatchedCalls, Taken{Groups: []GroupTaken{
		buildTaken([]float64{1, 1, 1}, []float64{1, 1, 1}), sizeTaken(1),
	}})
	result = runMeasure(t, timeDeclaration(), unwatched, nil)
	if result.exit != 75 || !strings.Contains(result.reason(), "no sample of the machine read while the measurement ran") {
		t.Errorf("a measurement nothing was read across exited %d saying %q", result.exit, result.reason())
	}
}

// TestTheMeasurementsOwnCoresArentAnothers holds the quiet judged across the runs to what other processes used: the
// busy core-seconds sampled, less the measurement's own, over the seconds sampled. Five of eight cores busy is busy
// for a measurement that used none of them, and quiet for one that used four of them.
func TestTheMeasurementsOwnCoresArentAnothers(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		own   float64
		exit  int
		cores string
	}{
		{own: 0, exit: 75, cores: "other processes kept 5.00 of its 8 cores busy"},
		{own: 16, exit: 0},
	} {
		clock := newFakeClock()
		sampler := newFakeSampler(clock, reading{sample: quietSample})
		var calls atomic.Int64
		taken := Taken{Groups: []GroupTaken{buildTaken([]float64{1, 1, 1}, []float64{1, 1, 1}), sizeTaken(1)}, OwnCoreSeconds: test.own}
		five := Sample{BusyCores: 5, Seconds: 2}
		measurement := Measurement{Commit: commitNow, Machine: bench, Sampler: sampler.sampler(), Clock: clock.clock(),
			Take: sampler.take(&calls, taken, five, five)}
		result := runMeasure(t, timeDeclaration(), measurement, nil)
		if result.exit != test.exit || !strings.Contains(result.reason(), test.cores) {
			t.Errorf("own %v core-seconds: the run exited %d saying %q, want %d", test.own, result.exit, result.reason(), test.exit)
		}
	}
}

// TestAnotherMachineThanTheReferenceIsRefused holds the reference: a project that names the machine it measures on
// refuses a run on another, exit 2, before it reads or takes anything.
func TestAnotherMachineThanTheReferenceIsRefused(t *testing.T) {
	t.Parallel()
	declaration := timeDeclaration()
	declaration.Reference = "bench"
	var calls atomic.Int64
	measurement, sampler, _ := quietMeasurement(Taken{}, &calls)
	measurement.Machine = otherBench
	result := runMeasure(t, declaration, measurement, nil)
	if result.exit != 2 || !strings.Contains(result.reason(), "the project measures on bench, and this machine is other") ||
		sampler.reads.Load() != 0 || calls.Load() != 0 {
		t.Errorf("a run on another machine exited %d saying %q, read %d times and took %d", result.exit, result.reason(),
			sampler.reads.Load(), calls.Load())
	}
}

// TestATakingThatIsntItsDeclarationFails holds what Take answers to the declaration: a metric taken another number of
// times than its group's rounds fails the step, naming it, and writes no Baseline, since a spread of other rounds
// would compare as one.
func TestATakingThatIsntItsDeclarationFails(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	short := buildTaken([]float64{1, 2, 3}, []float64{1, 2})
	measurement, _, _ := quietMeasurement(Taken{Groups: []GroupTaken{short, sizeTaken(1)}}, &calls)
	result := runMeasure(t, timeDeclaration(), measurement, nil)
	want := `the measurement took the metric "build.warm" 2 times, and its group "build" takes 3 rounds`
	if result.exit != 1 || len(result.failures()) != 1 || result.failures()[0] != want {
		t.Errorf("the run exited %d with %q, want 1 with %q", result.exit, result.failures(), want)
	}
	for _, read := range result.report.Objects {
		if _, isBaseline := read.Object.(report.Baseline); isBaseline {
			t.Errorf("a taking that isn't its declaration wrote a baseline")
		}
	}
}

// TestTheRealClockWaitsAndEndsWithItsContext holds the clock a project gets when it hands none: a wait that passes
// answers nil, and one whose context ends answers its error.
func TestTheRealClockWaitsAndEndsWithItsContext(t *testing.T) {
	t.Parallel()
	clock := Clock{}
	if failure := clock.wait(t.Context(), time.Millisecond); failure != nil {
		t.Errorf("a millisecond's wait answered %v", failure)
	}
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	if failure := clock.wait(ended, time.Hour); failure == nil {
		t.Errorf("a wait whose context ended answered nil")
	}
}
