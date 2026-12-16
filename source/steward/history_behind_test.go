package steward

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/system-inc/steward-go/source/report"
)

// historyBehindRows are the histories a change is looked for in (nexus's contract/Commands.md, Inputs):
// STEWARD_GIT_REPOSITORY a repository that lacks it holds the run, NotNow (75), since the runner's copy of the history
// is behind; STEWARD_GIT_REPOSITORY no repository, one whose pack directory can't be read, and the checkout's own
// history with STEWARD_GIT_REPOSITORY unset, refuse it, exit 2. Each names the change.
var historyBehindRows = []struct {
	name    string
	history string
	exit    int
	saying  string
}{
	{name: "ARepositoryThatLacksIt", history: "Repository", exit: 75, saying: "the history is behind it"},
	{name: "NoRepository", history: "NotARepository", exit: 2, saying: "can't be read from STEWARD_GIT_REPOSITORY"},
	{name: "AnUnreadablePackDirectory", history: "UnreadablePack", exit: 2, saying: "the pack directory can't be read"},
	{name: "TheCheckoutsOwn", history: "", exit: 2, saying: "the checkout's history"},
}

// historyBehindVariables are the variables given and a change neither the checkout nor the history holds, with
// STEWARD_GIT_REPOSITORY a directory under root of the kind named, a repository holding no objects, one whose pack
// directory no one may read, or a directory that is none, or unset when kind is empty.
func historyBehindVariables(test *testing.T, root string, kind string, given map[string]string) map[string]string {
	test.Helper()
	variables := maps.Clone(given)
	variables[VariableChangeCommit] = exampleBaseB
	if kind == "" {
		return variables
	}
	history := filepath.Join(root, "history")
	directory := history
	switch kind {
	case "Repository":
		directory = filepath.Join(history, "objects")
	case "UnreadablePack":
		directory = filepath.Join(history, "objects", "pack")
	}
	if failure := os.MkdirAll(directory, 0o755); failure != nil {
		test.Fatal(failure)
	}
	if kind == "UnreadablePack" {
		unreadable(test, directory)
	}
	variables[VariableGitRepository] = history
	return variables
}

// unreadable takes every permission from directory for the rest of the test, and gives them back as it ends so the
// test's own directory can be removed. A test run where the directory still reads, as for root, is skipped.
func unreadable(test *testing.T, directory string) {
	test.Helper()
	if failure := os.Chmod(directory, 0); failure != nil {
		test.Fatal(failure)
	}
	test.Cleanup(func() {
		if failure := os.Chmod(directory, 0o755); failure != nil {
			test.Error(failure)
		}
	})
	if _, failure := os.ReadDir(directory); failure == nil {
		test.Skip("a directory with no permissions still reads here, as it does for root")
	}
}

// expectHistoryBehind holds a run to the exit a row names, its standard error naming the change and saying the
// row's words.
func expectHistoryBehind(test *testing.T, exit int, stderr string, wantExit int, saying string) {
	test.Helper()
	if exit != wantExit || !strings.Contains(stderr, exampleBaseB) || !strings.Contains(stderr, saying) {
		test.Errorf("exit %d, want %d naming %s and saying %q:\n%s", exit, wantExit, exampleBaseB, saying, stderr)
	}
}

// TestChangeTreeHoldsAHistoryBehind copies no tree for a change the history lacks, holding the run when
// STEWARD_GIT_REPOSITORY is a repository and refusing it otherwise.
func TestChangeTreeHoldsAHistoryBehind(test *testing.T) {
	test.Parallel()
	for _, row := range historyBehindRows {
		test.Run(row.name, func(test *testing.T) {
			test.Parallel()
			root, _ := writeCheckout(test, "")
			asks := func(stepContext *Context) error {
				_, failure := stepContext.ChangeTree()
				return failure
			}
			variables := historyBehindVariables(test, root, row.history, map[string]string{})
			steps := []Step{{Name: "Reader", Phase: report.PhaseCheck, Run: asks}}
			project := Project{Name: "example", Verify: &Command{Steps: steps}}
			ran := runVerifyStepIn(test, "verify", root, variables, ToolRunner{}, test.TempDir(), project)
			expectHistoryBehind(test, ran.exit, ran.stderr, row.exit, row.saying)
		})
	}
}

// TestFirstParentHoldsAHistoryBehind holds an Integrate run whose change STEWARD_GIT_REPOSITORY's repository lacks, and
// refuses one whose history is no repository or is the checkout's own.
func TestFirstParentHoldsAHistoryBehind(test *testing.T) {
	test.Parallel()
	for _, row := range historyBehindRows {
		test.Run(row.name, func(test *testing.T) {
			test.Parallel()
			root, _ := writeCheckout(test, "")
			ran := runWithFirstParent(test, root, historyBehindVariables(test, root, row.history, map[string]string{
				"STEWARD_RUN_REASON": "Integrate", "STEWARD_BASE_COMMIT": exampleBaseA,
			}))
			expectHistoryBehind(test, ran.exit, ran.stderr, row.exit, row.saying)
		})
	}
}
