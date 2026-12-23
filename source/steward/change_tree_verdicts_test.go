package steward

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/system-inc/steward-go/source/report"
)

// Holds the commit a run judges to one answer everywhere, and a step that reads the change's files through ChangeTree to
// being kept and replayed only where the checkout is that change (libraries/nexus/source/steward/contract/Commands.md,
// verify, What a step reads of the run), on commitTree's histories.

// tablesProject is a verify whose one step reads the change's tree and fails when its table isn't made of its words, each
// step of before running first, one that declares what it reads ahead of them so the run's policy is read before them.
func tablesProject(before ...func()) Project {
	steps := []Step{}
	if len(before) > 0 {
		steps = append(steps, Step{Name: "First", Phase: report.PhasePreflight, Reads: &StepReads{Files: []string{"steward/**"}}, Run: func(*Context) error { return nil }})
	}
	for _, does := range before {
		steps = append(steps, Step{Name: "Before", Phase: report.PhasePreflight, Run: func(*Context) error { does(); return nil }})
	}
	return Project{Name: "example", Verify: &Command{Steps: append(steps, Step{Name: "Tables", Phase: report.PhaseCheck,
		Reads: &StepReads{Files: []string{"source/**", "tables/**"}}, Run: func(stepContext *Context) error { return checkTables(stepContext, nil) }})}}
}

// checkTables fails when the change's table isn't made of its words, running meanwhile, when it isn't nil, in between.
func checkTables(stepContext *Context, meanwhile func()) error {
	tree, failure := stepContext.ChangeTree()
	if failure != nil {
		return failure
	}
	defer tree.Close()
	words, wordsFailure := tree.ReadFile("source/words.txt")
	table, tableFailure := tree.ReadFile("tables/table.txt")
	if meanwhile != nil {
		meanwhile()
	}
	if failure := errors.Join(wordsFailure, tableFailure); failure != nil {
		return failure
	}
	if string(words) != string(table) {
		return errors.New("the table is stale")
	}
	return nil
}

// judged runs a verify of project handed commit as its change, or none when commit is empty.
func (tree *commitTree) judged(project Project, commit string) (exit int, said string) {
	tree.t.Helper()
	variables := map[string]string{}
	if commit != "" {
		variables = map[string]string{VariableRunReason: "Integrated", VariableChangeCommit: commit, VariableGitRepository: filepath.Join(tree.root, ".git")}
	}
	exit, _, said = tree.run("verify", project, variables, ToolRunner{}, MachineReader{})
	return exit, said
}

// expectTables holds a run to its exit and to saying says.
func expectTables(t *testing.T, when string, exit int, said string, wantExit int, says string) {
	t.Helper()
	if exit != wantExit || !strings.Contains(said, says) {
		t.Errorf("%s: exit %d, want %d saying %q\n%s", when, exit, wantExit, says, said)
	}
}

const tablesRan, tablesReplayed = "Tables runs: no kept green run of these inputs\n", "Tables Replayed "

// TestAStepThatReadsTheChangesFilesReplaysAtALaterCommit keeps a step on a run with no change named and on one handed its
// change, and replays it on a run of a later commit that holds the same files, its history read from another path.
func TestAStepThatReadsTheChangesFilesReplaysAtALaterCommit(t *testing.T) {
	t.Parallel()
	for _, named := range []bool{false, true} {
		tree, commit := newCommitTree(t)
		first := ""
		if named {
			first = commit
		}
		exit, said := tree.judged(tablesProject(), first)
		expectTables(t, "the first run", exit, said, 0, tablesRan)
		kept := keptIn(t, tree.store)
		if len(kept) != 1 {
			t.Fatalf("a change named %t kept %v, want one verdict\n%s", named, kept, said)
		}
		content, failure := os.ReadFile(kept[0])
		if want := `"reads":[{"name":"change tree","value":"the checkout"}]`; failure != nil || !strings.Contains(string(content), want) {
			t.Errorf("the verdict doesn't hold the reads %s: %v\n%s", want, failure, content)
		}
		later := tree.commit("area: the same files again", commitTreeFiles)
		tree.checkOut(later)
		exit, _, said = tree.run("verify", tablesProject(), map[string]string{VariableRunReason: "Integrated", VariableChangeCommit: later, VariableGitRepository: tree.root}, ToolRunner{}, MachineReader{})
		expectTables(t, "a later commit", exit, said, 0, tablesReplayed)
	}
}

// TestAStepThatReadsTheChangesFilesIsKeptOnlyWhereTheCheckoutIsTheChange keeps nothing of a step whose key was read from
// files that aren't the change's, however they came not to be: an edit there all along, one saved as the run goes, one put
// back as git is asked, another commit checked out as the step runs, and `HEAD` moved alone after git was asked. The
// edit, once committed, is then judged and its stale table found.
func TestAStepThatReadsTheChangesFilesIsKeptOnlyWhereTheCheckoutIsTheChange(t *testing.T) {
	t.Parallel()
	const uncommitted, moved = "Tables's green verdict isn't kept: the checkout may hold changes not committed, which aren't in the commit ", "Tables's green verdict isn't kept: the commit "
	for _, row := range []struct {
		name string
		says string
		// edits says the disk's words are edited, and each other field when.
		before  bool
		running bool
		undone  bool
		does    func(tree *commitTree, another string) (meanwhile func())
	}{
		{name: "EditedAllAlong", says: uncommitted, before: true},
		{name: "EditedAsTheRunGoes", says: uncommitted, running: true},
		{name: "EditUndoneAsGitIsAsked", says: "Tables's green verdict isn't kept: the files its globs match changed since its key read them: source/words.txt changed", running: true, undone: true},
		{name: "AnotherCommitCheckedOut", says: moved, does: func(tree *commitTree, another string) func() {
			return func() { tree.checkOut(another) }
		}},
		{name: "HeadMovedAfterGitWasAsked", says: moved, does: func(tree *commitTree, another string) func() {
			tree.relisted = func() { tree.checkOut(another) }
			return nil
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			tree, commit := newCommitTree(t)
			another := tree.commit("area: another", commitTreeFiles)
			edit := func() { writeQuietly(tree.root, "source/words.txt", "two\n") }
			project := tablesProject()
			switch {
			case row.before:
				edit()
			case row.running:
				project = tablesProject(edit)
			}
			if row.undone {
				tree.asked = func() { writeQuietly(tree.root, "source/words.txt", "one\n") }
			}
			if row.does != nil {
				meanwhile := row.does(tree, another)
				project.Verify.Steps[0].Run = func(stepContext *Context) error { return checkTables(stepContext, meanwhile) }
			}
			// First, where it runs, declares what it reads and is kept.
			steps := len(project.Verify.Steps)
			exit, said := tree.judged(project, commit)
			expectTables(t, "the run", exit, said, 0, row.says)
			if kept := len(keptIn(t, tree.store)); kept != min(steps-1, 1) {
				t.Errorf("%d verdicts kept, want none of Tables\n%s", kept, said)
			}
			if row.before || row.running {
				tree.asked = nil
				edit()
				exit, said = tree.judged(tablesProject(), tree.commitEdit())
				expectTables(t, "the edit committed", exit, said, 1, "the table is stale")
			}
		})
	}
}

// TestAKeptReadOfTheChangesFilesAnswersOnlyWhereTheCheckoutIsTheChange finds a verdict whose key the checkout's files make
// on a run whose change they aren't, and runs the step: the change names another commit, or the files were an edit when
// the key was read and are put back as git is asked.
func TestAKeptReadOfTheChangesFilesAnswersOnlyWhereTheCheckoutIsTheChange(t *testing.T) {
	t.Parallel()
	stale := map[string]committedFile{}
	for file, content := range commitTreeFiles {
		stale[file] = content
	}
	stale["tables/table.txt"] = regular("old\n")
	t.Run("AnotherCommit", func(t *testing.T) {
		t.Parallel()
		tree, _ := newCommitTree(t)
		exit, said := tree.judged(tablesProject(), "")
		expectTables(t, "the first run", exit, said, 0, tablesRan)
		change := tree.commit("area: a stale table", stale)
		exit, said = tree.judged(tablesProject(), change)
		expectTables(t, "a change not checked out", exit, said, 1, "Tables runs: the kept run judged the change's tree, and the commit "+change[:12]+" isn't the one checked out")
	})
	t.Run("AnEditUndone", func(t *testing.T) {
		t.Parallel()
		tree, _ := newCommitTree(t)
		exit, said := tree.judged(tablesProject(), "")
		expectTables(t, "the first run", exit, said, 0, tablesRan)
		change := tree.commit("area: a stale table", stale)
		tree.checkOut(change)
		// The disk still holds the table that was kept as green, an edit beside the change, until git is asked.
		tree.asked = func() { writeQuietly(tree.root, "tables/table.txt", "old\n") }
		exit, said = tree.judged(tablesProject(), change)
		expectTables(t, "the edit put back", exit, said, 1, "Tables runs: the kept run judged the change's tree, and the files its globs match changed since its key read them: tables/table.txt changed")
	})
}

// TestWhetherAChangeIsNamedIsReadWithItsList runs a step that checks the change's list of files, and nothing where there
// is none, again on the first run that names a change.
func TestWhetherAChangeIsNamedIsReadWithItsList(t *testing.T) {
	t.Parallel()
	for name, lists := range map[string]func(*Context) error{
		"ChangeFiles":         func(stepContext *Context) error { _, failure := stepContext.ChangeFiles(); return failure },
		"ChangeEntries":       func(stepContext *Context) error { _, failure := stepContext.ChangeEntries(); return failure },
		"ChangeFilesManifest": func(stepContext *Context) error { _, failure := stepContext.ChangeFilesManifest(); return failure },
	} {
		tree, commit := newCommitTree(t)
		project := tablesProject()
		project.Verify.Steps[0].Run = func(stepContext *Context) error {
			if failure := lists(stepContext); !errors.Is(failure, ErrChangeIsCheckout) {
				return failure
			}
			return nil
		}
		exit, said := tree.judged(project, "")
		expectTables(t, name+", no change named", exit, said, 0, tablesRan)
		exit, said = tree.judged(project, commit)
		expectTables(t, name+", one named", exit, said, 0, "Tables runs: the kept run read change named as no, and this run reads yes")
		exit, said = tree.judged(project, commit)
		expectTables(t, name+", one named again", exit, said, 0, tablesReplayed)
	}
}

// TestAGeneratorOfATreeLaidWithNoGitIsKept keeps an InPlace generator judged on the base of a tree with no `.git`, whose
// files are held to the commit the history lists them by.
func TestAGeneratorOfATreeLaidWithNoGitIsKept(t *testing.T) {
	t.Parallel()
	tree, commit := newCommitTree(t)
	history := filepath.Join(t.TempDir(), "history.git")
	if failure := os.Rename(filepath.Join(tree.root, ".git"), history); failure != nil {
		t.Fatal(failure)
	}
	committed := StepVerdictTreeCommitted
	tree.says = &committed
	project := generatorProject(commitGenerators()["InPlace"])
	variables := map[string]string{VariableRunReason: "Local", VariableBaseCommit: commit, VariableGitRepository: history}
	exit, units, said := tree.run("verify", project, variables, copyWords().runner(), MachineReader{})
	expectCommitRun(t, "the first run", exit, units, said, 0, ranForNoVerdict)
	exit, units, said = tree.run("verify", project, variables, copyWords().runner(), MachineReader{})
	expectCommitRun(t, "the second", exit, units, said, 0, "tables Replayed")
}

// TestOneCommitIsNamedEverywhere holds a run's Begin, what its steps are told they judge and what the library's own
// judging reads to one commit: the change, then the checkout's HEAD, then the base, and that only on a run that judges
// the base itself.
func TestOneCommitIsNamedEverywhere(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		runReason string
		change    bool
		noHead    bool
		want      string
	}{
		{name: "TheChange", runReason: "Integrated", change: true, want: "change"},
		{name: "HeadBeforeTheBase", runReason: "Warm", want: "head"},
		{name: "TheBaseOnWarm", runReason: "Warm", noHead: true, want: "base"},
		{name: "TheBaseOnReleaseCandidate", runReason: "ReleaseCandidate", noHead: true, want: "base"},
		{name: "TheBaseOnLocal", runReason: "Local", noHead: true, want: "base"},
		{name: "NoneOnIntegrated", runReason: "Integrated", noHead: true, want: ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			tree, head := newCommitTree(t)
			commits := map[string]string{"head": head, "base": tree.commit("area: the base", commitTreeFiles), "change": tree.commit("area: the change", commitTreeFiles), "": ""}
			history := filepath.Join(tree.root, ".git")
			if row.noHead {
				history = filepath.Join(t.TempDir(), "history.git")
				if failure := os.Rename(filepath.Join(tree.root, ".git"), history); failure != nil {
					t.Fatal(failure)
				}
			}
			variables := map[string]string{VariableRunReason: row.runReason, VariableBaseCommit: commits["base"], VariableGitRepository: history}
			if row.change {
				variables[VariableChangeCommit] = commits["change"]
			}
			var told, judges string
			project := Project{Name: "example", Verify: &Command{Steps: []Step{{Name: "Tells", Phase: report.PhaseCheck, Run: func(stepContext *Context) error {
				told, _ = stepContext.ChangeCommit()
				judges, _ = commitJudged(stepContext)
				return nil
			}}}}}
			_, _, said := tree.run("verify", project, variables, ToolRunner{}, MachineReader{})
			begun := ""
			if read, failure := report.ReadLog(strings.NewReader(said), report.ReadOptions{Exit: new(0)}); failure == nil && len(read.Objects) > 0 {
				if begin, isBegin := read.Objects[0].Object.(report.Begin); isBegin && begin.Commit != nil {
					begun = *begin.Commit
				}
			}
			if got, want := []string{begun, told, judges}, commits[row.want]; !slices.Equal(got, []string{want, want, want}) {
				t.Errorf("Begin, the step and the library's judging name %q, want the %s, %q", got, row.want, want)
			}
		})
	}
}
