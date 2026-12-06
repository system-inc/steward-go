package performance

import (
	"encoding/json"
	"math"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/system-inc/steward-go/source/report"
)

// TestASpreadIsTheMedianAndTheRangeOfItsRounds holds a spread to its rounds: an odd count's middle value, an even
// count's mean of the middle two, and the least and most, whatever order the rounds came in. No rounds, or a round that
// isn't a finite number, is refused, since a spread of them would compare as a number.
func TestASpreadIsTheMedianAndTheRangeOfItsRounds(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		values []float64
		want   Spread
	}{
		{[]float64{120, 100, 110}, Spread{Median: 110, Minimum: 100, Maximum: 120}},
		{[]float64{4, 1, 3, 2}, Spread{Median: 2.5, Minimum: 1, Maximum: 4}},
		{[]float64{7}, Spread{Median: 7, Minimum: 7, Maximum: 7}},
	} {
		got, failure := SpreadOf(test.values)
		if failure != nil || got != test.want {
			t.Errorf("SpreadOf(%v) is %+v, %v, want %+v", test.values, got, failure, test.want)
		}
	}
	for _, values := range [][]float64{nil, {1, math.NaN()}, {math.Inf(1)}} {
		if _, failure := SpreadOf(values); failure == nil {
			t.Errorf("SpreadOf(%v) read, and it holds no finite round", values)
		}
	}
}

// TestAMoveIsItsRangeApartAndItsMedianPastTheFloor holds Moved to both halves of its rule. Ranges that overlap, or
// share an end, are level whatever the medians did. Ranges apart are level while the median moved no more than the
// floor, the larger of its share of the old median and its amount in the metric's unit, and moved past it. A floor of
// both zero is the ranges alone.
func TestAMoveIsItsRangeApartAndItsMedianPastTheFloor(t *testing.T) {
	t.Parallel()
	before := Spread{Median: 100, Minimum: 98, Maximum: 102}
	for _, test := range []struct {
		name  string
		after Spread
		floor Floor
		want  Direction
	}{
		{"ranges overlap", Spread{Median: 104, Minimum: 101, Maximum: 106}, Floor{}, DirectionLevel},
		{"ranges share an end", Spread{Median: 104, Minimum: 102, Maximum: 106}, Floor{}, DirectionLevel},
		{"ranges overlap, the median well below", Spread{Median: 96, Minimum: 94, Maximum: 99}, Floor{}, DirectionLevel},
		{"apart, ranges alone", Spread{Median: 104, Minimum: 103, Maximum: 106}, Floor{}, DirectionHigher},
		{"apart below, ranges alone", Spread{Median: 96, Minimum: 95, Maximum: 97}, Floor{}, DirectionLower},
		{"apart, within two percent", Spread{Median: 102, Minimum: 102.5, Maximum: 103}, DefaultFloor, DirectionLevel},
		{"apart, exactly two percent", Spread{Median: 102, Minimum: 102.5, Maximum: 102.5}, DefaultFloor, DirectionLevel},
		{"apart, past two percent", Spread{Median: 103, Minimum: 102.5, Maximum: 104}, DefaultFloor, DirectionHigher},
		{"apart, past the share and within the amount", Spread{Median: 104, Minimum: 103, Maximum: 106}, Floor{Relative: 0.02, Absolute: 5}, DirectionLevel},
		{"apart, past the share and the amount", Spread{Median: 106, Minimum: 103, Maximum: 108}, Floor{Relative: 0.02, Absolute: 5}, DirectionHigher},
		{"apart, the amount alone", Spread{Median: 106, Minimum: 103, Maximum: 108}, Floor{Absolute: 6}, DirectionLevel},
	} {
		if got := Moved(before, test.after, test.floor); got != test.want {
			t.Errorf("%s: Moved(%+v, %+v, %+v) is %s, want %s", test.name, before, test.after, test.floor, got, test.want)
		}
	}
}

// TestABaselineReadsBackOnlyAsThisSchemaWhole holds Read to what Measure writes: a Baseline it wrote reads back as
// it was, and none handed, another schema, a key it doesn't know, something after the object, or a spread that isn't
// one each read as none, saying why, so nothing is compared against a number read wrong.
func TestABaselineReadsBackOnlyAsThisSchemaWhole(t *testing.T) {
	t.Parallel()
	whole := `{"schema":5,"commit":"` + commitBefore + `","note":"","groups":[{"name":"size","commit":"` + commitBefore +
		`","machine":{"name":"bench","chip":"Test Chip 1","cores":8},"with":{},"rounds":1,"metrics":[{"name":"size.binary",` +
		`"unit":"bytes","better":"Lower","spread":{"median":5,"minimum":5,"maximum":5}}]}]}`
	if previous := Read([]byte(whole)); previous.Unread != "" || groupNamed(t, previous.Baseline, "size").Metrics[0].Spread.Median != 5 {
		t.Fatalf("a whole baseline didn't read: %+v", previous)
	}
	for _, test := range []struct {
		name   string
		handed string
		want   string
	}{
		{"none", "", "no baseline was handed"},
		{"another schema", `{"schema":4,"commit":"` + commitBefore + `"}`, "the baseline is schema 4, not 5"},
		{"no schema", `{"commit":"` + commitBefore + `"}`, "the baseline names no schema"},
		{"a key it doesn't know", strings.Replace(whole, `"note":""`, `"note":"","notes":""`, 1), `unknown field "notes"`},
		{"something after", whole + `{}`, "the baseline isn't one JSON object: invalid character '{' after top-level value"},
		{"a median outside its range", strings.Replace(whole, `"median":5`, `"median":9`, 1), "isn't between its minimum"},
		{"a short commit", strings.Replace(whole, `"commit":"`+commitBefore+`","note"`, `"commit":"abc","note"`, 1), "isn't 40 lowercase hex digits"},
	} {
		previous := Read([]byte(test.handed))
		if !strings.Contains(previous.Unread, test.want) {
			t.Errorf("%s: Read says %q, want it to say %q", test.name, previous.Unread, test.want)
		}
	}
}

// TestAnotherSchemaStopsEverything holds that a baseline of another schema is compared with nothing, and no bound
// fails against it, though its numbers sit where this schema's would.
func TestAnotherSchemaStopsEverything(t *testing.T) {
	t.Parallel()
	declaration := timeDeclaration()
	declaration.Groups[1].Metrics[0].Bound = &Bound{}
	older := strings.Replace(mustJSON(t, previousOf(commitBefore, sizeGroup(commitBefore, bench, 10))), `"schema":5`, `"schema":4`, 1)
	var calls atomic.Int64
	measurement, _, _ := quietMeasurement(Taken{Groups: []GroupTaken{buildTaken([]float64{1, 2, 3}, []float64{1, 2, 3}), sizeTaken(99)}}, &calls)
	result := runMeasure(t, declaration, measurement, older)
	if result.exit != 0 || len(result.failures()) != 0 {
		t.Fatalf("a run against another schema exited %d with %v, and compares nothing", result.exit, result.failures())
	}
	if note := result.baseline(t).Note; note != "the baseline is schema 4, not 5, so nothing is compared" {
		t.Errorf("the note is %q", note)
	}
}

// TestAGroupTakenWithOtherKeysIsMeasuredAndNotCompared holds the group rule: a group whose keys or rounds differ from
// its baseline's is measured, its metrics written with their values, and not compared, the note naming each key that
// differs, while another group whose keys match is compared.
func TestAGroupTakenWithOtherKeysIsMeasuredAndNotCompared(t *testing.T) {
	t.Parallel()
	previousBuild := buildGroup(commitBefore, bench, Spread{Median: 100, Minimum: 98, Maximum: 102}, Spread{Median: 50, Minimum: 49, Maximum: 51})
	previousBuild.With = map[string]string{"go": "go1.26.0"}
	previous := previousOf(commitBefore, previousBuild, sizeGroup(commitBefore, bench, 1000))
	var calls atomic.Int64
	measurement, _, _ := quietMeasurement(Taken{Groups: []GroupTaken{
		buildTaken([]float64{200, 210, 205}, []float64{90, 91, 92}),
		sizeTaken(2000),
	}}, &calls)
	result := runMeasure(t, timeDeclaration(), measurement, previous)
	if result.exit != 0 {
		t.Fatalf("the run exited %d: %s", result.exit, result.errors)
	}
	if metric := result.metrics()["build.cold"]; metric.Measured != report.MeasurementMeasured || metric.Value == nil || *metric.Value != 205 {
		t.Errorf("build.cold is written %+v, and was measured at a median of 205", metric)
	}
	note := result.baseline(t).Note
	for _, want := range []string{
		`build taken with other keys than the baseline's at aaaaaaa (go "go1.26.0" to "go1.27.4"), so not compared`,
		"size against aaaaaaa: size.binary worse by 1000 bytes, 100%, ranges apart (2000 bytes, was 1000 bytes)",
	} {
		if !strings.Contains(note, want) {
			t.Errorf("the note doesn't say %q:\n%s", want, note)
		}
	}
	if strings.Contains(note, "build.cold") {
		t.Errorf("the note compares a group taken with other keys:\n%s", note)
	}
}

// TestAnotherMachineStopsEveryGroup holds that numbers from another machine are compared with none of this run's, in
// any group, and a different number of rounds is a key like any other.
func TestAnotherMachineStopsEveryGroup(t *testing.T) {
	t.Parallel()
	previous := previousOf(commitBefore,
		buildGroup(commitBefore, otherBench, Spread{Median: 100, Minimum: 98, Maximum: 102}, Spread{Median: 50, Minimum: 49, Maximum: 51}),
		sizeGroup(commitBefore, otherBench, 1000))
	var calls atomic.Int64
	measurement, _, _ := quietMeasurement(Taken{Groups: []GroupTaken{
		buildTaken([]float64{200, 210, 205}, []float64{90, 91, 92}),
		sizeTaken(2000),
	}}, &calls)
	note := runMeasure(t, timeDeclaration(), measurement, previous).baseline(t).Note
	for _, group := range []string{"build", "size"} {
		want := group + " taken on bench (Test Chip 1, 8 cores), and the baseline's at aaaaaaa on other (Test Chip 1, 8 cores): another machine, so not compared"
		if !strings.Contains(note, want) {
			t.Errorf("the note doesn't say %q:\n%s", want, note)
		}
	}
	if strings.Contains(note, "worse") {
		t.Errorf("the note compares numbers from another machine:\n%s", note)
	}
	rounds := previousOf(commitBefore, sizeGroup(commitBefore, bench, 1000))
	rounds.Groups[0].Rounds = 3
	measurement, _, _ = quietMeasurement(Taken{Groups: []GroupTaken{buildTaken([]float64{1, 2, 3}, []float64{1, 2, 3}), sizeTaken(2000)}}, &calls)
	if note := runMeasure(t, timeDeclaration(), measurement, rounds).baseline(t).Note; !strings.Contains(note, "(rounds 3 to 1), so not compared") {
		t.Errorf("a group taken in other rounds is compared:\n%s", note)
	}
}

// TestAMoveTheWrongWayPastItsBoundFailsTheRun holds a bound to its rule: a metric that moved the wrong way past it
// fails the step with a Failure naming the metric and both numbers; one that moved the right way as far, or the wrong
// way within its bound, passes.
func TestAMoveTheWrongWayPastItsBoundFailsTheRun(t *testing.T) {
	t.Parallel()
	declaration := timeDeclaration()
	declaration.Groups[0].Metrics[0].Bound = &Bound{Relative: 0.10}
	previous := previousOf(commitBefore,
		buildGroup(commitBefore, bench, Spread{Median: 100, Minimum: 98, Maximum: 102}, Spread{Median: 50, Minimum: 49, Maximum: 51}),
		sizeGroup(commitBefore, bench, 1000))
	for _, test := range []struct {
		name   string
		cold   []float64
		failed bool
	}{
		{"worse past its bound", []float64{128, 130, 132}, true},
		{"worse within its bound", []float64{108, 109, 110}, false},
		{"better past its bound", []float64{68, 70, 72}, false},
	} {
		var calls atomic.Int64
		measurement, _, _ := quietMeasurement(Taken{Groups: []GroupTaken{
			buildTaken(test.cold, []float64{50, 50, 50}),
			sizeTaken(1000),
		}}, &calls)
		result := runMeasure(t, declaration, measurement, previous)
		if !test.failed {
			if result.exit != 0 {
				t.Errorf("%s: the run exited %d with %v", test.name, result.exit, result.failures())
			}
			continue
		}
		want := "build.cold moved the wrong way past its bound: 130 ms, was 100 ms at aaaaaaa, a change of 30 ms where its bound allows 10 ms"
		if result.exit != 1 || len(result.failures()) != 1 || result.failures()[0] != want {
			t.Errorf("%s: the run exited %d with %q, want 1 with %q", test.name, result.exit, result.failures(), want)
		}
	}
}

// mustJSON is value's JSON text.
func mustJSON(t *testing.T, value any) string {
	t.Helper()
	text, failure := json.Marshal(value)
	if failure != nil {
		t.Fatal(failure)
	}
	return string(text)
}
