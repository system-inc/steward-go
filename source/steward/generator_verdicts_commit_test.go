package steward

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/system-inc/steward-go/source/report"
)

// Holds a generator judged on a commit rather than on the disk to being replayed only for what was judged
// (generator_verdicts.go), on histories of git's own objects written by the test, with a keeper that says what the
// checkout holds beside its commits.

// commitTree is one test's checkout: its root, its history's writer, the files of each commit it holds, and where its
// verdicts are kept.
type commitTree struct {
	t       *testing.T
	root    string
	writer  *objectWriter
	commits map[string]map[string]committedFile
	store   string
	// says, when set, is what git says of the tree whatever the disk holds.
	says *StepVerdictTree
	// asked, when set, runs as git is asked of the tree again, before it answers.
	asked func()
	// relisted, when set, runs as the tree's files are listed again, before they are.
	relisted func()
	runs     int
}

// commitTreeFiles are the files of a commitTree's first commit: a steward, a source, and the table made from it.
var commitTreeFiles = map[string]committedFile{
	"go.mod":           regular("module example.com/example\n\ngo 1.27\n\ntool example.com/example/steward\n"),
	"steward/main.go":  regular("package main\n\nfunc main() {}\n"),
	"source/words.txt": regular("one\n"),
	"tables/table.txt": regular("one\n"),
}

// newCommitTree is a checkout holding a commit of commitTreeFiles, checked out.
func newCommitTree(t *testing.T) (tree *commitTree, commit string) {
	t.Helper()
	root, commit := scratchCheckout(t, commitTreeFiles, commitTreeFiles)
	tree = &commitTree{t: t, root: root, writer: &objectWriter{t: t, gitDirectory: filepath.Join(root, ".git")},
		commits: map[string]map[string]committedFile{commit: commitTreeFiles}, store: t.TempDir()}
	tree.checkOut(commit)
	return tree, commit
}

// commit writes a commit of files, checked out by none.
func (tree *commitTree) commit(message string, files map[string]committedFile) string {
	tree.t.Helper()
	commit := tree.writer.commit(message, files)
	tree.commits[commit] = files
	return commit
}

// checkOut names commit as the checkout's own, its files as the disk has them already.
func (tree *commitTree) checkOut(commit string) {
	tree.t.Helper()
	if failure := os.WriteFile(filepath.Join(tree.root, ".git", "HEAD"), []byte(commit+"\n"), 0o644); failure != nil {
		tree.t.Fatal(failure)
	}
}

// files lists the checkout's files as git would.
func (tree *commitTree) files() ([]string, error) {
	entries, failure := filesUnder(tree.root, ".")
	var files []string
	for _, entry := range entries {
		if !strings.HasPrefix(entry.path, ".git/") {
			files = append(files, entry.path)
		}
	}
	slices.Sort(files)
	return files, failure
}

// held is what the checkout holds beside the commit checked out, as git would say it: Committed only while the disk
// holds that commit's files and no other.
func (tree *commitTree) held() StepVerdictTree {
	if tree.says != nil {
		return *tree.says
	}
	head := readHead(tree.root)
	files, failure := tree.files()
	if head == nil || failure != nil {
		return StepVerdictTreeUnknown
	}
	committed := tree.commits[*head]
	if len(files) != len(committed) {
		return StepVerdictTreeUncommitted
	}
	for _, file := range files {
		content, failure := os.ReadFile(filepath.Join(tree.root, filepath.FromSlash(file)))
		if want, found := committed[file]; failure != nil || !found || want.content != string(content) {
			return StepVerdictTreeUncommitted
		}
	}
	return StepVerdictTreeCommitted
}

// heldAgain is held, asked again as a run goes.
func (tree *commitTree) heldAgain(context.Context) StepVerdictTree {
	if tree.asked != nil {
		tree.asked()
	}
	return tree.held()
}

// run runs command of project in the checkout and answers its exit, the Generated step's units, and its standard output.
func (tree *commitTree) run(command string, project Project, variables map[string]string, tools ToolRunner, machine MachineReader) (exit int, units []string, said string) {
	tree.t.Helper()
	var standardOutput, standardError bytes.Buffer
	var ticks atomic.Int64
	start := time.Date(2026, time.December, 5, 12, tree.runs, 0, 0, time.UTC)
	tree.runs++
	module := "."
	exit = Run(project, []string{command}, Environment{
		StandardOutput: &standardOutput, StandardError: &standardError, Variables: variables, WorkingDirectory: tree.root,
		Now:   func() time.Time { return start.Add(time.Duration(ticks.Add(1)) * time.Millisecond) },
		Tools: tools, Machine: machine, TemporaryDirectory: tree.t.TempDir(),
		StepVerdicts: StepVerdictKeeper{Read: func(_ context.Context, root string, _ map[string]string, _ TreeHistory) (StepVerdictSources, error) {
			files, failure := tree.files()
			return StepVerdictSources{
				TreeFiles: TreeFiles{Files: files}, ListFiles: func(context.Context) (TreeFiles, error) {
					if tree.relisted != nil {
						tree.relisted()
					}
					again, failure := tree.files()
					return TreeFiles{Files: again}, failure
				},
				StoreRoot: tree.store, StoreIgnored: true, Tree: tree.held(), ReadTree: tree.heldAgain, Roots: []string{root}, Release: "25.2.0",
				GoEnvironment: map[string]string{"GOVERSION": "go1.27.4", "GOOS": "darwin", "GOARCH": "arm64", "CGO_ENABLED": "0"},
				Packages:      []GoPackage{{Directory: "steward", Module: &module, Files: []string{"main.go"}}},
			}, failure
		}},
	})
	if command == generateWord {
		return exit, nil, standardOutput.String() + standardError.String()
	}
	read, failure := report.ReadLog(strings.NewReader(standardOutput.String()), report.ReadOptions{Exit: &exit})
	if failure != nil || read.Kind != report.ResultRead {
		tree.t.Fatalf("the report doesn't read: %v %v\n%s", failure, read.Refusal, standardOutput.String())
	}
	for _, object := range read.Objects {
		if unit, isUnit := object.Object.(report.UnitEnded); isUnit {
			units = append(units, unit.Name+" "+string(unit.Outcome))
			if unit.Why != nil {
				units[len(units)-1] += ": " + *unit.Why
			}
		}
	}
	return exit, units, standardOutput.String() + standardError.String()
}

// copyWords is the tests' in place tool: it writes tables/table.txt as source/words.txt says.
func copyWords() *scratchTool {
	return &scratchTool{does: func(directory string) int {
		words, failure := os.ReadFile(filepath.Join(directory, "source", "words.txt"))
		if failure != nil {
			return 1
		}
		writeQuietly(directory, "tables/table.txt", string(words))
		return 0
	}}
}

// commitGenerators are a generator of the table each way one may read the commit judged: in place in its scratch copy,
// and through ChangeTree.
func commitGenerators() map[string]Generator {
	inputs := &GeneratorInputs{Files: []string{"source/**", "tables/**"}}
	inPlace := tablesInScratch()
	inPlace.Inputs = inputs
	return map[string]Generator{
		"InPlace": inPlace,
		"ChangeTree": {Name: "tables", Description: "the tables", Inputs: inputs, Generate: func(stepContext *Context) (Generated, error) {
			tree, failure := stepContext.ChangeTree()
			if failure != nil {
				return Generated{}, failure
			}
			defer tree.Close()
			words, failure := tree.ReadFile("source/words.txt")
			return Generated{Files: map[string][]byte{"tables/table.txt": words}}, failure
		}},
	}
}

func generatorProject(generator Generator) Project {
	return Project{Name: "example", Generators: []Generator{generator}, Verify: &Command{}}
}

func expectCommitRun(t *testing.T, when string, exit int, units []string, said string, wantExit int, want string) {
	t.Helper()
	if exit != wantExit || !slices.Equal(units, []string{want}) {
		t.Errorf("%s: exit %d with the units %q, want exit %d with %q\n%s", when, exit, units, wantExit, want, said)
	}
}

// uncommittedBeside and notCheckedOut are why a generator judged on commit runs, where the checkout holds a change beside
// it, and where it holds another commit.
func uncommittedBeside(commit string) string {
	return "it is judged on a commit, and the checkout may hold changes not committed, which aren't in the commit " + commit[:12] + ", so its key can't be read from the checkout"
}

func notCheckedOut(commit string) string {
	return "it is judged on a commit, and the commit " + commit[:12] + " isn't the one checked out, so its key can't be read from the checkout"
}

const ranForNoVerdict = "tables Passed: no kept green run of these inputs"

// TestAGeneratorKeptOnOneRunAnswersAnyRunOfTheSameFiles replays what a Local run kept on a run handed the change by the
// runner, of the same commit and of a later one that holds the same files where the generator reads, since the commit,
// the run reason and the history are the library's to find the tree by and no input of the generator's.
func TestAGeneratorKeptOnOneRunAnswersAnyRunOfTheSameFiles(t *testing.T) {
	t.Parallel()
	for name, generator := range commitGenerators() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tree, commit := newCommitTree(t)
			project := generatorProject(generator)
			fake := copyWords()
			exit, units, said := tree.run("verify", project, nil, fake.runner(), MachineReader{})
			expectCommitRun(t, "the first run", exit, units, said, 0, ranForNoVerdict)
			integrated := func(commit string) map[string]string {
				return map[string]string{"STEWARD_RUN_REASON": "Integrated", "STEWARD_CHANGE_COMMIT": commit, "STEWARD_GIT_REPOSITORY": filepath.Join(tree.root, ".git")}
			}
			exit, units, said = tree.run("verify", project, integrated(commit), fake.runner(), MachineReader{})
			expectCommitRun(t, "the same commit", exit, units, said, 0, "tables Replayed")

			later := map[string]committedFile{"notes.md": regular("notes\n")}
			for file, content := range commitTreeFiles {
				later[file] = content
			}
			writeQuietly(tree.root, "notes.md", "notes\n")
			next := tree.commit("area: notes", later)
			tree.checkOut(next)
			exit, units, said = tree.run("verify", project, integrated(next), fake.runner(), MachineReader{})
			expectCommitRun(t, "a later commit", exit, units, said, 0, "tables Replayed")
		})
	}
}

// TestAGeneratorFirstRunByTheRunnerAnswersALaterCommit keeps a verdict on a run that was handed its change, and replays
// it on a run handed a later one of the same files.
func TestAGeneratorFirstRunByTheRunnerAnswersALaterCommit(t *testing.T) {
	t.Parallel()
	for name, generator := range commitGenerators() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tree, commit := newCommitTree(t)
			project := generatorProject(generator)
			fake := copyWords()
			exit, units, said := tree.run("verify", project, map[string]string{"STEWARD_RUN_REASON": "Integrated", "STEWARD_CHANGE_COMMIT": commit}, fake.runner(), MachineReader{})
			expectCommitRun(t, "the first run", exit, units, said, 0, ranForNoVerdict)
			next := tree.commit("area: the same files again", commitTreeFiles)
			tree.checkOut(next)
			exit, units, said = tree.run("verify", project, map[string]string{"STEWARD_RUN_REASON": "Integrated", "STEWARD_CHANGE_COMMIT": next}, fake.runner(), MachineReader{})
			expectCommitRun(t, "a later commit", exit, units, said, 0, "tables Replayed")
		})
	}
}

// TestAnEditNeverTakesTheVerdictOfTheCommitUnderIt verifies an uncommitted edit that leaves the table stale. An InPlace
// generator is judged on the commit and finds no drift, so its green is kept under no key, and the edit, once committed,
// is judged and found stale.
func TestAnEditNeverTakesTheVerdictOfTheCommitUnderIt(t *testing.T) {
	t.Parallel()
	tree, commit := newCommitTree(t)
	project := generatorProject(commitGenerators()["InPlace"])
	fake := copyWords()
	writeQuietly(tree.root, "source/words.txt", "two\n")
	for _, held := range []StepVerdictTree{StepVerdictTreeUncommitted, StepVerdictTreeUnknown, ""} {
		tree.says = &held
		exit, units, said := tree.run("verify", project, nil, fake.runner(), MachineReader{})
		expectCommitRun(t, "a tree "+string(held), exit, units, said, 0, "tables Passed: "+uncommittedBeside(commit))
	}

	tree.commitEdit()
	tree.says = nil
	exit, units, said := tree.run("verify", project, nil, fake.runner(), MachineReader{})
	expectCommitRun(t, "the edit committed", exit, units, said, 1, "tables Failed: no kept green run of these inputs")
}

// editingProject is generator's project with two steps before Generated: one that declares what it reads, so the run's
// policy is read before the second, which does edit.
func editingProject(generator Generator, edit func()) Project {
	project := generatorProject(generator)
	project.Verify = &Command{Steps: []Step{
		{Name: "First", Phase: report.PhasePreflight, Reads: &StepReads{Files: []string{"steward/**"}}, Run: func(*Context) error { return nil }},
		{Name: "Second", Phase: report.PhasePreflight, Run: func(*Context) error { edit(); return nil }},
	}}
	return project
}

// commitEdit commits the edit of source/words.txt, its table left stale, and checks it out.
func (tree *commitTree) commitEdit() string {
	tree.t.Helper()
	edited := map[string]committedFile{}
	for file, content := range commitTreeFiles {
		edited[file] = content
	}
	edited["source/words.txt"] = regular("two\n")
	commit := tree.commit("area: two", edited)
	tree.checkOut(commit)
	return commit
}

// TestAnEditSavedWhileVerifyRunsIsNeverKeptAsTheCommit saves an edit after the run first asked git of the tree and
// before the generator's key is read, or saves one before the key is read and undoes it as git is asked again. Either
// way the key holds the edit and the generator is judged on the commit, so nothing is kept, and the edit, once
// committed, is judged and its stale table found.
func TestAnEditSavedWhileVerifyRunsIsNeverKeptAsTheCommit(t *testing.T) {
	t.Parallel()
	for name, generator := range commitGenerators() {
		for _, undone := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/Undone%t", name, undone), func(t *testing.T) {
				t.Parallel()
				tree, commit := newCommitTree(t)
				named := func(commit string) map[string]string {
					if name == "InPlace" {
						return nil
					}
					return map[string]string{"STEWARD_RUN_REASON": "Integrated", "STEWARD_CHANGE_COMMIT": commit}
				}
				fake := copyWords()
				project := editingProject(generator, func() { writeQuietly(tree.root, "source/words.txt", "two\n") })
				why := uncommittedBeside(commit)
				if undone {
					why = "the files its globs match changed as its key was read: source/words.txt changed"
					tree.asked = func() { writeQuietly(tree.root, "source/words.txt", "one\n") }
				}
				exit, units, said := tree.run("verify", project, named(commit), fake.runner(), MachineReader{})
				expectCommitRun(t, "the edit saved", exit, units, said, 0, "tables Passed: "+why)

				tree.asked = nil
				writeQuietly(tree.root, "source/words.txt", "two\n")
				exit, units, said = tree.run("verify", generatorProject(generator), named(tree.commitEdit()), fake.runner(), MachineReader{})
				expectCommitRun(t, "the edit committed", exit, units, said, 1, "tables Failed: no kept green run of these inputs")
			})
		}
	}
}

// TestACheckoutMovedAsGitIsAskedKeysNothing checks another commit out as git is asked of the tree, so what git says is
// of no one commit.
func TestACheckoutMovedAsGitIsAskedKeysNothing(t *testing.T) {
	t.Parallel()
	tree, commit := newCommitTree(t)
	another := tree.commit("area: another", commitTreeFiles)
	tree.asked = func() { tree.checkOut(another) }
	exit, units, said := tree.run("verify", generatorProject(commitGenerators()["ChangeTree"]),
		map[string]string{"STEWARD_RUN_REASON": "Integrated", "STEWARD_CHANGE_COMMIT": commit}, copyWords().runner(), MachineReader{})
	expectCommitRun(t, "a moved checkout", exit, units, said, 0, "tables Passed: "+notCheckedOut(commit))
}

// TestAGeneratorIsNotKeptOnceTheCheckoutMovedUnderIt moves `HEAD` alone between an InPlace generator's key and its run,
// as `git reset --soft` does, to a commit whose sources and table differ from the disk's and agree with each other. The
// generator is judged on that commit and finds no drift, and its green is kept under none of the disk's files.
func TestAGeneratorIsNotKeptOnceTheCheckoutMovedUnderIt(t *testing.T) {
	t.Parallel()
	tree, commit := newCommitTree(t)
	moved := map[string]committedFile{}
	for file, content := range commitTreeFiles {
		moved[file] = content
	}
	moved["source/words.txt"], moved["tables/table.txt"] = regular("two\n"), regular("two\n")
	another := tree.commit("area: two, table and all", moved)
	project := generatorProject(commitGenerators()["InPlace"])
	project.Generators = append([]Generator{{Name: "first", Description: "moves the checkout", Inputs: &GeneratorInputs{Files: []string{"steward/**"}},
		Generate: func(*Context) (Generated, error) {
			tree.checkOut(another)
			return Generated{Files: map[string][]byte{"steward/main.go": []byte(commitTreeFiles["steward/main.go"].content)}}, nil
		}}}, project.Generators...)
	exit, units, said := tree.run("verify", project, nil, copyWords().runner(), MachineReader{})
	if exit != 0 || !slices.Equal(units, []string{"first Passed: no kept green run of these inputs", ranForNoVerdict}) {
		t.Fatalf("exit %d with the units %q\n%s", exit, units, said)
	}
	if want := "Generated tables's green verdict isn't kept: the commit checked out is no longer " + commit[:12] + ", which its key was read at\n"; !strings.Contains(said, want) {
		t.Errorf("the run doesn't say %q:\n%s", want, said)
	}
	if kept := keptIn(t, tree.store); len(kept) != 1 {
		t.Errorf("%d verdicts kept, want the first generator's alone, judged on the disk: %v", len(kept), kept)
	}
}

// TestAGeneratorJudgedOnACommitNotCheckedOutIsNeverKept runs a generator judged on a commit other than the checkout's, the
// change the runner names.
func TestAGeneratorJudgedOnACommitNotCheckedOutIsNeverKept(t *testing.T) {
	t.Parallel()
	generators := commitGenerators()
	for _, row := range []struct {
		name      string
		generator Generator
		variables func(judged string) map[string]string
	}{
		{"InPlace/Change", generators["InPlace"], func(judged string) map[string]string {
			return map[string]string{"STEWARD_RUN_REASON": "Integrated", "STEWARD_CHANGE_COMMIT": judged}
		}},
		{"ChangeTree/Change", generators["ChangeTree"], func(judged string) map[string]string {
			return map[string]string{"STEWARD_RUN_REASON": "Integrated", "STEWARD_CHANGE_COMMIT": judged}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			tree, judged := newCommitTree(t)
			tree.checkOut(tree.commit("area: another", commitTreeFiles))
			for range 2 {
				exit, units, said := tree.run("verify", generatorProject(row.generator), row.variables(judged), copyWords().runner(), MachineReader{})
				expectCommitRun(t, "a run", exit, units, said, 0, "tables Passed: "+notCheckedOut(judged))
			}
			if kept := keptIn(t, tree.store); len(kept) != 0 {
				t.Errorf("it kept %v", kept)
			}
		})
	}
}

// keptIn are the verdicts' files in the store under root.
func keptIn(t *testing.T, root string) []string {
	t.Helper()
	kept, failure := filepath.Glob(filepath.Join(root, ".cache", "steward", "verdicts", "steps", "*.json"))
	if failure != nil {
		t.Fatal(failure)
	}
	return kept
}

// TestGenerateLooksUpAnInPlaceGeneratorAndNeverKeepsIt runs an InPlace tool in the checkout, where files git ignores
// stand that verify's copy of the commit lacks, so its green there is kept under no key verify reads, while a verdict
// verify kept answers generate.
func TestGenerateLooksUpAnInPlaceGeneratorAndNeverKeepsIt(t *testing.T) {
	t.Parallel()
	tree, _ := newCommitTree(t)
	project := generatorProject(commitGenerators()["InPlace"])
	fake := copyWords()
	if exit, _, said := tree.run("generate", project, nil, fake.runner(), MachineReader{}); exit != 0 || len(fake.ran()) != 1 {
		t.Fatalf("generate exited %d, its tool run %d times\n%s", exit, len(fake.ran()), said)
	}
	if kept := keptIn(t, tree.store); len(kept) != 0 {
		t.Errorf("generate kept %v", kept)
	}
	exit, units, said := tree.run("verify", project, nil, fake.runner(), MachineReader{})
	expectCommitRun(t, "verify", exit, units, said, 0, ranForNoVerdict)
	if exit, _, said := tree.run("generate", project, nil, fake.runner(), MachineReader{}); exit != 0 || len(fake.ran()) != 2 {
		t.Errorf("generate exited %d, its tool run %d times in all, want 2, one of generate's and one of verify's\n%s", exit, len(fake.ran()), said)
	}
}

// TestGenerateKeysTheToolchainsAsVerifyDoes reads the machine for the version of each toolchain the project declares,
// so generate's key is verify's and each replays what the other kept.
func TestGenerateKeysTheToolchainsAsVerifyDoes(t *testing.T) {
	t.Parallel()
	tree, _ := newCommitTree(t)
	project := generatorProject(commitGenerators()["ChangeTree"])
	project.Toolchains = map[string]string{"node": "24.14.1"}
	project.ToolchainVersions = map[string]VersionCommand{"node": {Name: "node", Arguments: []string{"--version"}}}
	machine := MachineReader{System: "other", Cores: func() int { return 4 }, Command: func(context.Context, string, map[string]string, ...string) ([]byte, error) {
		return []byte("v24.14.1\n"), nil
	}}
	if exit, _, said := tree.run("generate", project, nil, ToolRunner{}, machine); exit != 0 || len(keptIn(t, tree.store)) != 1 {
		t.Fatalf("generate exited %d and kept %v\n%s", exit, keptIn(t, tree.store), said)
	}
	exit, units, said := tree.run("verify", project, nil, ToolRunner{}, machine)
	expectCommitRun(t, "verify", exit, units, said, 0, "tables Replayed")
}
