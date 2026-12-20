package steward_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// Holds a project's Gates to libraries/nexus/source/steward/contract/Commands.md's Test settings: WebBrowser is the one
// tier a gate may name, and only where a step of test declares it; every other refuses every run, saying why; and
// describe marks the step of a tier that gates, and no other.

// TestGatesAreRefusedWhereAGateCouldntReadThem refuses, on verify, a test, describe and help alike, gates naming Unit
// or Integration, which verify gates already, Deployed, which never runs at a gate, a tier outside the set, one named
// twice, and WebBrowser on a project with no step declaring it, each saying why, exit 2 before any step runs.
func TestGatesAreRefusedWhereAGateCouldntReadThem(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		gates  []steward.Tier
		change func(project *steward.Project)
		says   string
	}{
		{name: "Unit", gates: []steward.Tier{steward.TierUnit},
			says: "the project's gates name Unit, which verify runs on every change and so gates already"},
		{name: "Integration", gates: []steward.Tier{steward.TierWebBrowser, steward.TierIntegration},
			says: "the project's gates name Integration, which verify runs on every change and so gates already"},
		{name: "Deployed", gates: []steward.Tier{steward.TierDeployed},
			says: "the project's gates name Deployed, which runs only by hand, never at a gate"},
		{name: "ATierOutsideTheSet", gates: []steward.Tier{"Smoke"},
			says: `the project's gates name "Smoke", which isn't one of the contract's tiers; WebBrowser is the one a gate may name`},
		{name: "ATierNamedTwice", gates: []steward.Tier{steward.TierWebBrowser, steward.TierWebBrowser},
			says: "the project's gates name WebBrowser twice"},
		{name: "ATierNoStepDeclares", gates: []steward.Tier{steward.TierWebBrowser},
			change: func(project *steward.Project) { project.TestSteps = project.TestSteps[1:] },
			says:   "the project's gates name WebBrowser, and no step of test declares it"},
	} {
		for _, arguments := range [][]string{{"verify"}, {"test", "unit"}, {"describe"}, {"verify", "--help"}} {
			t.Run(row.name+"/"+strings.Join(arguments, " "), func(t *testing.T) {
				t.Parallel()
				kept := &journal{}
				project := testProject(kept)
				project.Gates = row.gates
				if row.change != nil {
					row.change(&project)
				}
				result := runCommand(t, project, setup{arguments: arguments})
				expectExit(t, result, 2)
				if !strings.Contains(result.stderr, row.says) {
					t.Errorf("standard error doesn't say %q:\n%s", row.says, result.stderr)
				}
				if got := kept.list(); len(got) != 0 {
					t.Errorf("a refused run ran %v", got)
				}
			})
		}
	}
	project := testProject(&journal{})
	project.Gates = []steward.Tier{steward.TierWebBrowser}
	expectExit(t, runCommand(t, project, setup{arguments: []string{"verify"}}), 0)
}

// TestDescribeMarksTheStepsOfATierThatGates writes `gates` on test's step of the tier the project's gates name, and on
// no other step, and says it in words; a project naming no gates writes `gates` on no step, and neither does a refused
// describe's Declaration of gates that don't read.
func TestDescribeMarksTheStepsOfATierThatGates(t *testing.T) {
	t.Parallel()
	gated := testProject(&journal{})
	gated.Gates = []steward.Tier{steward.TierWebBrowser}
	result := runCommand(t, gated, setup{arguments: []string{"describe", "--report", "Log"}})
	expectExit(t, result, 0)
	if marked, want := markedGates(t, result), []string{"Test WebBrowser"}; !slices.Equal(marked, want) {
		t.Errorf("the steps marked gates are %v, want %v", marked, want)
	}
	if said := "\n  Test       WebBrowser        its red run at a gate refuses the change\n"; !strings.Contains(result.stdout, said) {
		t.Errorf("describe's words don't say %q:\n%s", said, result.stdout)
	}

	ungated := runCommand(t, testProject(&journal{}), setup{arguments: []string{"describe", "--report", "Log"}})
	expectExit(t, ungated, 0)
	if marked := markedGates(t, ungated); len(marked) != 0 || strings.Contains(ungated.stdout, "refuses the change") {
		t.Errorf("a project naming no gates marks %v, saying:\n%s", marked, ungated.stdout)
	}

	refused := testProject(&journal{})
	refused.Gates = []steward.Tier{steward.TierWebBrowser, steward.TierUnit}
	refusedRun := runCommand(t, refused, setup{arguments: []string{"describe", "--report", "Log"}})
	expectExit(t, refusedRun, 2)
	if marked := markedGates(t, refusedRun); len(marked) != 0 {
		t.Errorf("a refused describe of gates that don't read marks %v", marked)
	}
}

// markedGates are the declared steps of a describe's report that carry `gates`, each as its command and its name.
func markedGates(t *testing.T, result ran) []string {
	t.Helper()
	marked := []string{}
	for _, declared := range readLog(t, result).Objects[1].Object.(report.Declaration).Commands {
		for _, declaredStep := range declared.Steps {
			if declaredStep.Gates {
				marked = append(marked, string(declared.Command)+" "+declaredStep.Name)
			}
		}
	}
	return marked
}
