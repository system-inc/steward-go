package report

import (
	"fmt"
	"strings"
	"testing"
)

// The rules of nexus's Report.md the golden reports don't hold alone: a Declaration's projectCommands, refused twice,
// empty or past 64, and named by words in their grammar, the first never a standard command's, as nexus's
// source/steward/report/StewardReportShape.test.ts holds them; a Describe report's second object, which is its
// Declaration; and a Begin naming one run reason, its runReason or the older event, never both.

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

// TestADescribeReportHoldsItsDeclarationSecond holds a Describe report's place rule: its second object is its
// Declaration, so a Describe report without one is refused there.
func TestADescribeReportHoldsItsDeclarationSecond(t *testing.T) {
	t.Parallel()
	result := readLines(t, 0, describeBegin, describeEnd)
	if result.Answer != AnswerRefused || result.Refusal.Reason != ReasonObjectMisplaced || result.Refusal.Object != 2 {
		t.Errorf("a Describe report without a Declaration answered %s with %v, want ObjectMisplaced at object 2", result.Answer, result.Refusal)
	}
}

// TestAnExplainReportHoldsBeginAndEnd reads an Explain report of Begin and End alone, as explain writes its own, and
// one holding a Declaration second, as a steward older than the standard wrote every Explain report, which the reader
// still accepts. A Declaration anywhere else in an Explain report is refused.
func TestAnExplainReportHoldsBeginAndEnd(t *testing.T) {
	t.Parallel()
	explainBegin := `{"type":"Begin","format":"StewardReport","version":1,"command":"Explain","project":"example"}`
	declaration := `{"type":"Declaration","commands":{},` + declarationEnd
	for name, lines := range map[string][]string{
		"BeginAndEnd":              {explainBegin, describeEnd},
		"AnOlderDeclarationSecond": {explainBegin, declaration, describeEnd},
	} {
		if result := readLines(t, 0, lines...); result.Answer != AnswerRead || result.Outcome != OutcomePassed {
			t.Errorf("%s answered %s, %s, %v", name, result.Answer, result.Outcome, result.Refusal)
		}
	}
	misplaced := readLines(t, 0, explainBegin, `{"type":"Count","name":"c","value":1}`, declaration, describeEnd)
	expectRefusedAt(t, misplaced, ReasonObjectMisplaced, 3, "")
}

// TestABeginNamesOneRunReason holds a Begin to one run reason: its runReason, or its older event, which the reader
// still accepts from a steward older than the standard, and never both.
func TestABeginNamesOneRunReason(t *testing.T) {
	t.Parallel()
	begin := `{"type":"Begin","format":"StewardReport","version":1,"command":"Verify","project":"example","runReason":"Integrate","event":"Land"}`
	result := readLines(t, 0, begin, measureEndPass)
	expectRefusedAt(t, result, ReasonFieldUnknown, 1, "event")
}
