package report

import (
	"fmt"
	"strings"
	"testing"
)

// The rules of nexus's Report.md the golden reports don't hold alone: a Declaration's projectCommands and generators,
// refused twice, empty or past 64, and named by words in their grammar, the first never a standard command's, as
// nexus's source/steward/report/StewardReportShape.test.ts holds them; a Describe report's second object, which is its
// Declaration; an Explain report, which holds none; a Test command's step's gates, refused on any other command's step
// where the table lists it; Begin's replayOnly, true alone; a UnitEnded's reason, one line on a Skipped unit alone,
// checked where its table lists it; and End's reason on a Failed run.

const (
	describeBegin  = `{"type":"Begin","format":"StewardReport","version":1,"command":"Describe","project":"example"}`
	describeEnd    = `{"type":"End","outcome":"Passed","seconds":0.2}`
	declarationEnd = `"toolchains":{},"inputs":[],"metrics":[],"events":{}}`
)

// declarationWith is a Declaration holding the projectCommands given as JSON text.
func declarationWith(projectCommands string) string {
	return `{"type":"Declaration","commands":{},"projectCommands":` + projectCommands + `,` + declarationEnd
}

// projectCommandsOf are count project commands, each named once, as JSON text.
func projectCommandsOf(count int) string {
	commands := make([]string, count)
	for index := range commands {
		commands[index] = fmt.Sprintf(`{"name":"command%d","description":"x"}`, index)
	}
	return "[" + strings.Join(commands, ",") + "]"
}

// TestADeclarationsProjectCommands holds projectCommands to its shape: a name is words joined by single spaces in the
// grammar, the first never a standard command's word, none twice, at least one and at most 64.
func TestADeclarationsProjectCommands(t *testing.T) {
	t.Parallel()
	reads := readLines(t, 0, describeBegin, declarationWith(projectCommandsOf(ProjectCommandsBound)), describeEnd)
	if reads.Answer != AnswerRead || reads.Outcome != OutcomePassed {
		t.Errorf("64 project commands answered %s, %s, %v", reads.Answer, reads.Outcome, reads.Refusal)
	}
	cases := []struct {
		name            string
		projectCommands string
		reason          Reason
		field           string
	}{
		{name: "AStandardCommandsWord", projectCommands: `[{"name":"verify","description":"x"}]`, reason: ReasonValueNotInSet, field: "projectCommands.0.name"},
		{name: "AStandardCommandsWordFirst", projectCommands: `[{"name":"verify again","description":"x"}]`, reason: ReasonValueNotInSet, field: "projectCommands.0.name"},
		{name: "RunFirst", projectCommands: `[{"name":"run tests","description":"x"}]`, reason: ReasonValueNotInSet, field: "projectCommands.0.name"},
		{name: "TestFirst", projectCommands: `[{"name":"test web-browser","description":"x"}]`, reason: ReasonValueNotInSet, field: "projectCommands.0.name"},
		{name: "ANameOutsideTheGrammar", projectCommands: `[{"name":"Develop","description":"x"}]`, reason: ReasonValueNotInSet, field: "projectCommands.0.name"},
		{name: "TwoSpacesBetweenWords", projectCommands: `[{"name":"orm  studio","description":"x"}]`, reason: ReasonValueNotInSet, field: "projectCommands.0.name"},
		{name: "ASpaceAtTheEnd", projectCommands: `[{"name":"orm ","description":"x"}]`, reason: ReasonValueNotInSet, field: "projectCommands.0.name"},
		{name: "AWordOutsideTheGrammar", projectCommands: `[{"name":"orm Studio","description":"x"}]`, reason: ReasonValueNotInSet, field: "projectCommands.0.name"},
		{name: "ANameGivenTwice", projectCommands: `[{"name":"logs","description":"x"},{"name":"logs","description":"y"}]`, reason: ReasonValueNotInSet, field: "projectCommands.1"},
		{name: "None", projectCommands: `[]`, reason: ReasonValueNotInSet, field: "projectCommands"},
		{name: "SixtyFive", projectCommands: projectCommandsOf(ProjectCommandsBound + 1), reason: ReasonFieldPastBound, field: "projectCommands"},
		{name: "NoDescription", projectCommands: `[{"name":"logs"}]`, reason: ReasonFieldMissing, field: "projectCommands.0.description"},
	}
	for _, refused := range cases {
		t.Run(refused.name, func(t *testing.T) {
			t.Parallel()
			result := readLines(t, 0, describeBegin, declarationWith(refused.projectCommands), describeEnd)
			expectRefusedAt(t, result, refused.reason, 2, refused.field)
		})
	}
}

// TestADeclarationsGenerators holds generators to the shape projectCommands keeps: a name is words in the grammar, the
// first never a standard command's word, generate's among them, none twice, at least one and at most 64.
func TestADeclarationsGenerators(t *testing.T) {
	t.Parallel()
	generatorsOf := func(count int) string {
		generators := make([]string, count)
		for index := range generators {
			generators[index] = fmt.Sprintf(`{"name":"schema%d","description":"x"}`, index)
		}
		return "[" + strings.Join(generators, ",") + "]"
	}
	declaration := func(generators string) string {
		return `{"type":"Declaration","commands":{},"generators":` + generators + `,` + declarationEnd
	}
	reads := readLines(t, 0, describeBegin, declaration(generatorsOf(GeneratorsBound)), describeEnd)
	if reads.Answer != AnswerRead || reads.Outcome != OutcomePassed {
		t.Errorf("64 generators answered %s, %s, %v", reads.Answer, reads.Outcome, reads.Refusal)
	}
	cases := []struct {
		name       string
		generators string
		reason     Reason
		field      string
	}{
		{name: "GenerateFirst", generators: `[{"name":"generate schema","description":"x"}]`, reason: ReasonValueNotInSet, field: "generators.0.name"},
		{name: "AWordOutsideTheGrammar", generators: `[{"name":"graphql Schema","description":"x"}]`, reason: ReasonValueNotInSet, field: "generators.0.name"},
		{name: "ANameGivenTwice", generators: `[{"name":"orm schema","description":"x"},{"name":"orm schema","description":"y"}]`, reason: ReasonValueNotInSet, field: "generators.1"},
		{name: "None", generators: `[]`, reason: ReasonValueNotInSet, field: "generators"},
		{name: "SixtyFive", generators: generatorsOf(GeneratorsBound + 1), reason: ReasonFieldPastBound, field: "generators"},
		{name: "NoDescription", generators: `[{"name":"orm schema"}]`, reason: ReasonFieldMissing, field: "generators.0.description"},
	}
	for _, refused := range cases {
		t.Run(refused.name, func(t *testing.T) {
			t.Parallel()
			result := readLines(t, 0, describeBegin, declaration(refused.generators), describeEnd)
			expectRefusedAt(t, result, refused.reason, 2, refused.field)
		})
	}
}

// TestGenerateIsNoReportsCommand refuses the command Generate in a Begin and as a Declaration's commands key, since
// generate writes no report and no steward writes either (Report.md, Receivers first).
func TestGenerateIsNoReportsCommand(t *testing.T) {
	t.Parallel()
	generateBegin := `{"type":"Begin","format":"StewardReport","version":1,"command":"Generate","project":"example"}`
	begun := readLines(t, 0, generateBegin, `{"type":"End","outcome":"Passed","seconds":0.2}`)
	expectRefusedAt(t, begun, ReasonValueNotInSet, 1, "command")
	declared := readLines(t, 0, describeBegin, `{"type":"Declaration","commands":{"Generate":{"steps":[]}},`+declarationEnd, describeEnd)
	expectRefusedAt(t, declared, ReasonValueNotInSet, 2, "commands.Generate")
}

// TestADescribeReportHoldsItsDeclarationSecond holds a Describe report's place rule: its second object is its
// Declaration, so a Describe report without one is refused there.
func TestADescribeReportHoldsItsDeclarationSecond(t *testing.T) {
	t.Parallel()
	result := readLines(t, 0, describeBegin, describeEnd)
	if result.Answer != AnswerRefused || result.Refusal.Reason != ReasonObjectMisplaced || result.Refusal.Object != 2 {
		t.Errorf("a Describe report without a Declaration answered %s with %v, want ObjectMisplaced at object 2", result.Answer, result.Refusal)
	}
}

// TestAnExplainReportHoldsNoDeclaration refuses a Declaration in an Explain report, second or anywhere else, since an
// Explain report holds Begin and End alone and the Declaration belongs to Describe.
func TestAnExplainReportHoldsNoDeclaration(t *testing.T) {
	t.Parallel()
	explainBegin := `{"type":"Begin","format":"StewardReport","version":1,"command":"Explain","project":"example"}`
	declaration := `{"type":"Declaration","commands":{},` + declarationEnd
	second := readLines(t, 0, explainBegin, declaration, describeEnd)
	expectRefusedAt(t, second, ReasonObjectMisplaced, 2, "")
	third := readLines(t, 0, explainBegin, `{"type":"Count","name":"c","value":1}`, declaration, describeEnd)
	expectRefusedAt(t, third, ReasonObjectMisplaced, 3, "")
}

// declarationOfCommands is a Declaration holding the commands given as JSON text.
func declarationOfCommands(commands string) string {
	return `{"type":"Declaration","commands":` + commands + `,` + declarationEnd
}

// TestOnlyATestCommandsStepGates reads `gates` on a Test command's step and refuses it on every other command's, where
// the step's table lists it, so a field the table doesn't list written before it is named second, and holds it to true
// alone.
func TestOnlyATestCommandsStepGates(t *testing.T) {
	t.Parallel()
	reads := readLines(t, 0, describeBegin, declarationOfCommands(`{"Test":{"steps":[{"name":"WebBrowser","phase":"Test","gates":true}]}}`), describeEnd)
	if reads.Answer != AnswerRead {
		t.Fatalf("gates on a Test command's step answered %s, %v", reads.Answer, reads.Refusal)
	}
	declared := reads.Objects[1].Object.(Declaration)
	if !declared.Commands[0].Steps[0].Gates {
		t.Errorf("the step read is %#v, want it to gate", declared.Commands[0].Steps[0])
	}
	cases := []struct {
		name     string
		commands string
		reason   Reason
		field    string
	}{
		{name: "OnAMeasureStep", commands: `{"Measure":{"steps":[{"name":"Speed","phase":"Measure","gates":true}]}}`, reason: ReasonFieldUnknown, field: "commands.Measure.steps.0.gates"},
		{name: "OnAReleaseStep", commands: `{"Release":{"steps":[{"name":"Ship","phase":"Publish","gates":true}]}}`, reason: ReasonFieldUnknown, field: "commands.Release.steps.0.gates"},
		{name: "OnAVerifyStepAfterAnUnlistedField", commands: `{"Verify":{"steps":[{"later":1,"name":"Tests","phase":"Test","gates":false}]}}`, reason: ReasonFieldUnknown, field: "commands.Verify.steps.0.gates"},
		{name: "OnAVerifyStepWithABadDescription", commands: `{"Verify":{"steps":[{"name":"Tests","phase":"Test","description":1,"gates":true}]}}`, reason: ReasonFieldWrongType, field: "commands.Verify.steps.0.description"},
		{name: "AsText", commands: `{"Test":{"steps":[{"name":"WebBrowser","phase":"Test","gates":"true"}]}}`, reason: ReasonFieldWrongType, field: "commands.Test.steps.0.gates"},
		{name: "OnATestStepBesideAnUnlistedField", commands: `{"Test":{"steps":[{"name":"WebBrowser","phase":"Test","gates":true,"tier":"web-browser"}]}}`, reason: ReasonFieldUnknown, field: "commands.Test.steps.0.tier"},
	}
	for _, refused := range cases {
		t.Run(refused.name, func(t *testing.T) {
			t.Parallel()
			result := readLines(t, 0, describeBegin, declarationOfCommands(refused.commands), describeEnd)
			expectRefusedAt(t, result, refused.reason, 2, refused.field)
		})
	}
}

// TestABeginsReplayOnly holds Begin's replayOnly to true alone, written only on a verify --replay-only.
func TestABeginsReplayOnly(t *testing.T) {
	t.Parallel()
	beginWith := func(replayOnly string) string {
		return `{"type":"Begin","format":"StewardReport","version":1,"command":"Verify","project":"example","replayOnly":` + replayOnly + `}`
	}
	reads := readLines(t, 0, beginWith("true"), describeEnd)
	if reads.Answer != AnswerRead || !reads.Objects[0].Object.(Begin).ReplayOnly {
		t.Errorf("replayOnly true answered %s, %v, %#v", reads.Answer, reads.Refusal, reads.Objects)
	}
	expectRefusedAt(t, readLines(t, 0, beginWith("false"), describeEnd), ReasonValueNotInSet, 1, "replayOnly")
	expectRefusedAt(t, readLines(t, 0, beginWith(`"true"`), describeEnd), ReasonFieldWrongType, 1, "replayOnly")
}

// TestAUnitsReason holds a UnitEnded's reason to one line on a Skipped unit alone, checked right after `why`, where its
// table lists it.
func TestAUnitsReason(t *testing.T) {
	t.Parallel()
	verifyBegin := `{"type":"Begin","format":"StewardReport","version":1,"command":"Verify","project":"example"}`
	started := `{"type":"StepStarted","name":"Tests","phase":"Test"}`
	unitWith := func(fields string) string {
		return `{"type":"UnitEnded","step":"Tests","name":"reader",` + fields + `}`
	}
	cases := []struct {
		name   string
		fields string
		reason Reason
		field  string
	}{
		{name: "OnAFailedUnit", fields: `"outcome":"Failed","seconds":1,"reason":"not run"`, reason: ReasonFieldUnknown, field: "reason"},
		{name: "OnAReplayedUnit", fields: `"outcome":"Replayed","seconds":0,"reason":"not run"`, reason: ReasonFieldUnknown, field: "reason"},
		{name: "OfTwoLines", fields: `"outcome":"Skipped","seconds":0,"reason":"not run:\nthe run stopped"`, reason: ReasonValueNotInSet, field: "reason"},
		{name: "AsANumber", fields: `"outcome":"Skipped","seconds":0,"reason":1`, reason: ReasonFieldWrongType, field: "reason"},
		{name: "AfterAWhyOfTheWrongType", fields: `"outcome":"Passed","seconds":1,"reason":"not run","why":1`, reason: ReasonFieldWrongType, field: "why"},
		{name: "BeforeAShardOutsideItsSet", fields: `"outcome":"Passed","seconds":1,"shard":{"index":0,"of":1},"reason":"not run"`, reason: ReasonFieldUnknown, field: "reason"},
	}
	for _, refused := range cases {
		t.Run(refused.name, func(t *testing.T) {
			t.Parallel()
			result := readLines(t, 0, verifyBegin, started, unitWith(refused.fields))
			expectRefusedAt(t, result, refused.reason, 3, refused.field)
		})
	}
}

// TestAnEndsReasonOnAFailedRun reads a reason on a Failed run, as a verify past its linesMost writes it, and a Failed run
// with none, holds it to a message's bound, and still refuses one on a run that passed.
func TestAnEndsReasonOnAFailedRun(t *testing.T) {
	t.Parallel()
	verifyBegin := `{"type":"Begin","format":"StewardReport","version":1,"command":"Verify","project":"example"}`
	endWith := func(outcome string, reason string) string {
		end := `{"type":"End","outcome":"` + outcome + `","seconds":1`
		if reason != "" {
			end += `,"reason":"` + reason + `"`
		}
		return end + `}`
	}
	for _, read := range []struct {
		name   string
		reason string
	}{{name: "WithAReason", reason: "the run printed 241 lines, past its linesMost of 200"}, {name: "WithNone"}} {
		result := readLines(t, 1, verifyBegin, endWith("Failed", read.reason))
		if result.Answer != AnswerRead || result.Outcome != OutcomeFailed {
			t.Errorf("%s: answered %s, %s, %v", read.name, result.Answer, result.Outcome, result.Refusal)
			continue
		}
		end := result.Objects[1].Object.(End)
		if (read.reason == "") != (end.Reason == nil) || (end.Reason != nil && *end.Reason != read.reason) {
			t.Errorf("%s: the End read is %#v", read.name, end)
		}
	}
	expectRefusedAt(t, readLines(t, 1, verifyBegin, endWith("Failed", strings.Repeat("r", messageBound+1))), ReasonFieldPastBound, 2, "reason")
	expectRefusedAt(t, readLines(t, 0, verifyBegin, endWith("Passed", "it passed")), ReasonFieldUnknown, 2, "reason")
}
