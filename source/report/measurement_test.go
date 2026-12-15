package report

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// The rules a measurement on a verify brings to the report (nexus's Report.md, Finding, Integration and Reading): a
// Finding may be about no file and carry the tool's lines, an Integration names each Measure step that skipped, and an
// Integration may follow such a skip and no other.

const (
	measureBegin    = `{"type":"Begin","format":"StewardReport","version":1,"command":"Verify","project":"example","commit":"0123456789abcdef0123456789abcdef01234567"}`
	buildStarted    = `{"type":"StepStarted","name":"Build","phase":"Build"}`
	buildPassed     = `{"type":"StepEnded","name":"Build","phase":"Build","outcome":"Passed","seconds":41.2}`
	speedSkipped    = `{"type":"StepEnded","name":"Speed","phase":"Measure","outcome":"Skipped","seconds":0.4,"reason":"the machine isn't quiet enough to measure"}`
	integrationTree = "89abcdef0123456789abcdef0123456789abcdef"
	measureEndPass  = `{"type":"End","outcome":"Passed","seconds":830.1}`
)

// readLines reads objects' JSON text as a file holds them, one a line, handed exit.
func readLines(t *testing.T, exit int, lines ...string) Result {
	t.Helper()
	result, failure := ReadFile(strings.NewReader(strings.Join(lines, "\n")+"\n"), ReadOptions{Exit: new(exit)})
	if failure != nil {
		t.Fatalf("reading: %v", failure)
	}
	return result
}

// integrationWith is an Integration whose measureSkipped is the JSON text given.
func integrationWith(measureSkipped string) string {
	return `{"type":"Integration","tree":"` + integrationTree + `","message":"Stamp the version","measureSkipped":` + measureSkipped + `}`
}

// TestAFindingAboutNoFileRoundTrips holds Finding's file optional and its lines bounded as a Failure's: a
// measurement that failed is written about no file with the tool's last lines, past 30 kept to the last as a
// Failure's are, and reads back as written.
func TestAFindingAboutNoFileRoundTrips(t *testing.T) {
	t.Parallel()
	toolLines := make([]string, 31)
	for index := range toolLines {
		toolLines[index] = fmt.Sprintf("harness: line %d", index+1)
	}
	objects := []Object{
		Begin{Command: CommandVerify, Project: "example"},
		StepStarted{Name: "Build", Phase: PhaseBuild},
		StepEnded{Name: "Build", Phase: PhaseBuild, Outcome: StepPassed, Seconds: 41.2},
		StepStarted{Name: "Speed", Phase: PhaseMeasure},
		Finding{Step: "Speed", Rule: "MeasurementFailed", Message: "the benchmark harness exited 2", Lines: toolLines},
		StepEnded{Name: "Speed", Phase: PhaseMeasure, Outcome: StepSkipped, Seconds: 3.2, Reason: new("measurement failed: the benchmark harness exited 2")},
		End{Outcome: OutcomePassed, Seconds: 830.1},
	}
	for _, reportForm := range forms {
		t.Run(reportForm.name, func(t *testing.T) {
			t.Parallel()
			result := readReport(t, reportForm, writeReport(t, reportForm, objects), 0)
			if result.Outcome != OutcomePassed || len(result.Notes) != 0 {
				t.Errorf("outcome %s with notes %v, want Passed with none", result.Outcome, result.Notes)
			}
			finding := typedObjects(result)[4].(Finding)
			want := Finding{Step: "Speed", Rule: "MeasurementFailed", Message: "the benchmark harness exited 2", Lines: FailureLines(toolLines)}
			if !reflect.DeepEqual(finding, want) {
				t.Errorf("the finding read back as %#v, want %#v", finding, want)
			}
			if len(finding.Lines) != 30 || finding.Lines[0] != "[the first 2 lines cut, from 31]" {
				t.Errorf("the finding's lines are %q, want the last 29 under a line saying what was cut", finding.Lines)
			}
		})
	}
}

// TestAnIntegrationNamesTheMeasurementsThatSkipped holds Integration's measureSkipped: written after a Measure step
// that skipped, naming it with its reason, it reads back as written, and the report passes.
func TestAnIntegrationNamesTheMeasurementsThatSkipped(t *testing.T) {
	t.Parallel()
	reason := "the machine isn't quiet enough to measure"
	objects := []Object{
		Begin{Command: CommandVerify, Project: "example"},
		StepStarted{Name: "Build", Phase: PhaseBuild},
		StepEnded{Name: "Build", Phase: PhaseBuild, Outcome: StepPassed, Seconds: 41.2},
		StepStarted{Name: "Speed", Phase: PhaseMeasure},
		Baseline{Value: []byte(`{"build":41.2}`)},
		StepEnded{Name: "Speed", Phase: PhaseMeasure, Outcome: StepSkipped, Seconds: 0.4, Reason: &reason},
		Integration{Tree: integrationTree, Message: "Stamp the version", MeasureSkipped: []MeasureSkip{{Step: "Speed", Reason: reason}}},
		End{Outcome: OutcomePassed, Seconds: 830.1},
	}
	for _, reportForm := range forms {
		t.Run(reportForm.name, func(t *testing.T) {
			t.Parallel()
			result := readReport(t, reportForm, writeReport(t, reportForm, objects), 0)
			if !reflect.DeepEqual(typedObjects(result), objects) || result.Outcome != OutcomePassed {
				t.Errorf("read back %#v, %s", typedObjects(result), result.Outcome)
			}
		})
	}
}

// TestAnIntegrationMayFollowOnlyAMeasureSkip holds Reading's place rule for an Integration: after a step that ended
// Skipped in the Measure phase it reads, and after one Skipped in any other phase, or Failed, it is ObjectMisplaced.
func TestAnIntegrationMayFollowOnlyAMeasureSkip(t *testing.T) {
	t.Parallel()
	reads := readLines(t, 0, measureBegin, buildStarted, buildPassed, speedSkipped,
		integrationWith(`[{"step":"Speed","reason":"the machine isn't quiet enough to measure"}]`), measureEndPass)
	if reads.Answer != AnswerRead || reads.Outcome != OutcomePassed {
		t.Errorf("an Integration after a Measure skip answered %s, %s, %v", reads.Answer, reads.Outcome, reads.Refusal)
	}
	integration := `{"type":"Integration","tree":"` + integrationTree + `","message":"Stamp the version"}`
	for name, ended := range map[string]string{
		"SkippedInTest":    `{"type":"StepEnded","name":"Tests","phase":"Test","outcome":"Skipped","seconds":0,"reason":"this run's stage is build"}`,
		"SkippedInPrepare": `{"type":"StepEnded","name":"Toolchain","phase":"Prepare","outcome":"Skipped","seconds":0}`,
		"FailedInMeasure":  `{"type":"StepEnded","name":"Speed","phase":"Measure","outcome":"Failed","seconds":0}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			lines := []string{measureBegin, buildStarted, buildPassed}
			if name == "FailedInMeasure" {
				lines = append(lines, `{"type":"StepStarted","name":"Speed","phase":"Measure"}`)
			}
			lines = append(lines, ended, integration, measureEndPass)
			refused := readLines(t, 0, lines...)
			if refused.Answer != AnswerRefused || refused.Refusal.Reason != ReasonObjectMisplaced || refused.Refusal.Object != len(lines)-1 {
				t.Errorf("answered %s with %v, want ObjectMisplaced at the Integration, object %d", refused.Answer, refused.Refusal, len(lines)-1)
			}
		})
	}
}

// TestTheShapesOfAFindingAndAMeasureSkip holds each new shape rule of Finding and Integration to the reason and field
// Reading names: a line only with a file, checked right after it, a column only with a line, a Finding's lines
// bounded as a Failure's, and a measureSkipped present only when one skipped, each entry exactly a step and a
// reason that is a line.
func TestTheShapesOfAFindingAndAMeasureSkip(t *testing.T) {
	t.Parallel()
	speedStarted := `{"type":"StepStarted","name":"Speed","phase":"Measure"}`
	thirtyOneLines := strings.TrimSuffix(strings.Repeat(`"l",`, 31), ",")
	cases := []struct {
		name   string
		object string
		reason Reason
		field  string
	}{
		{name: "ALineWithoutAFile", object: `{"type":"Finding","step":"Speed","line":3,"rule":"r","message":"m"}`, reason: ReasonFieldUnknown, field: "line"},
		{name: "AColumnWithoutALine", object: `{"type":"Finding","step":"Speed","file":"reader/frames.go","column":4,"rule":"r","message":"m"}`, reason: ReasonFieldUnknown, field: "column"},
		{name: "ALineWithoutAFileMetBeforeARuleMissing", object: `{"type":"Finding","step":"Speed","line":3,"message":"m"}`, reason: ReasonFieldUnknown, field: "line"},
		{name: "ALineFromZero", object: `{"type":"Finding","step":"Speed","file":"a.go","line":0,"rule":"r","message":"m"}`, reason: ReasonValueNotInSet, field: "line"},
		{name: "ThirtyOneLines", object: `{"type":"Finding","step":"Speed","rule":"MeasurementFailed","message":"m","lines":[` + thirtyOneLines + `]}`, reason: ReasonFieldPastBound, field: "lines"},
		{name: "ALineOf401Characters", object: `{"type":"Finding","step":"Speed","rule":"MeasurementFailed","message":"m","lines":["` + strings.Repeat("l", 401) + `"]}`, reason: ReasonFieldPastBound, field: "lines.0"},
		{name: "AFindingWithNoRule", object: `{"type":"Finding","step":"Speed","message":"m"}`, reason: ReasonFieldMissing, field: "rule"},
	}
	for _, refused := range cases {
		t.Run(refused.name, func(t *testing.T) {
			t.Parallel()
			result := readLines(t, 0, measureBegin, speedStarted, refused.object)
			expectRefusedAt(t, result, refused.reason, 3, refused.field)
		})
	}
	integrationCases := []struct {
		name           string
		measureSkipped string
		reason         Reason
		field          string
	}{
		{name: "AnEmptyMeasureSkipped", measureSkipped: `[]`, reason: ReasonValueNotInSet, field: "measureSkipped"},
		{name: "AMeasureSkippedNotAList", measureSkipped: `{"step":"Speed"}`, reason: ReasonFieldWrongType, field: "measureSkipped"},
		{name: "AReasonOfTwoLines", measureSkipped: `[{"step":"Speed","reason":"the machine\nis busy"}]`, reason: ReasonValueNotInSet, field: "measureSkipped.0.reason"},
		{name: "AnEntryWithNoReason", measureSkipped: `[{"step":"Speed"}]`, reason: ReasonFieldMissing, field: "measureSkipped.0.reason"},
		{name: "AnEntryWithNoStep", measureSkipped: `[{"reason":"busy"}]`, reason: ReasonFieldMissing, field: "measureSkipped.0.step"},
		{name: "AnEntryHoldingMore", measureSkipped: `[{"step":"Speed","reason":"busy","seconds":0.4}]`, reason: ReasonFieldUnknown, field: "measureSkipped.0.seconds"},
		{name: "AReasonOf401Characters", measureSkipped: `[{"step":"Speed","reason":"` + strings.Repeat("r", 401) + `"}]`, reason: ReasonFieldPastBound, field: "measureSkipped.0.reason"},
	}
	for _, refused := range integrationCases {
		t.Run(refused.name, func(t *testing.T) {
			t.Parallel()
			result := readLines(t, 0, measureBegin, buildStarted, buildPassed, speedSkipped, integrationWith(refused.measureSkipped), measureEndPass)
			expectRefusedAt(t, result, refused.reason, 5, refused.field)
		})
	}
}

// expectRefusedAt fails unless result was refused for reason at object, naming field.
func expectRefusedAt(t *testing.T, result Result, reason Reason, object int, field string) {
	t.Helper()
	if result.Answer != AnswerRefused {
		t.Fatalf("read, want %s at object %d field %q", reason, object, field)
	}
	named := ""
	if result.Refusal.Field != nil {
		named = *result.Refusal.Field
	}
	if result.Refusal.Reason != reason || result.Refusal.Object != object || named != field {
		t.Errorf("refused %s at object %d field %q, want %s at %d field %q", result.Refusal.Reason, result.Refusal.Object, named, reason, object, field)
	}
}
