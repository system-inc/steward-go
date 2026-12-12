package steward

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/system-inc/steward-go/source/report"
)

// inTreeRole is the role every test here names its tree by.
const inTreeRole = "the job's copy of the candidate"

// namedTree is a directory outside the project's root holding which.txt, saying named, and sub/which.txt, saying
// below, so a tool that reads it says which tree it ran in.
func namedTree(t *testing.T) string {
	t.Helper()
	tree := t.TempDir()
	for name, content := range map[string]string{"which.txt": "named\n", "sub/which.txt": "below\n"} {
		if failure := os.MkdirAll(filepath.Dir(filepath.Join(tree, name)), 0o755); failure != nil {
			t.Fatal(failure)
		}
		if failure := os.WriteFile(filepath.Join(tree, name), []byte(content), 0o644); failure != nil {
			t.Fatal(failure)
		}
	}
	return tree
}

// rootReadingTree is a project's root holding which.txt, saying root.
func rootReadingTree(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if failure := os.WriteFile(filepath.Join(root, "which.txt"), []byte("root\n"), 0o644); failure != nil {
		t.Fatal(failure)
	}
	return root
}

// toolSaid runs the tree-reading tool and answers what it said, failing the test when it can't be run.
func toolSaid(t *testing.T, stepContext *Context, tool Tool) string {
	t.Helper()
	result, failure := stepContext.RunTool(tool)
	if failure != nil {
		t.Errorf("running %s: %v", tool.Name, failure)
	}
	return string(result.Output)
}

// TestInTreeRunsEveryToolInTheTree runs every tool the step runs within InTree in the tree it names, a Directory
// relative to that tree and tools run side by side among them, with the tree's path taken out of what each says, and
// runs them in the project's root again once its work returns. Standard error names the tree by its role, never its
// path.
func TestInTreeRunsEveryToolInTheTree(t *testing.T) {
	t.Parallel()
	root, tree := rootReadingTree(t), namedTree(t)
	tools := &treeReadingTools{}
	ran := runUnderTest(t, root, map[string]string{}, tools, t.TempDir(), func(stepContext *Context) error {
		failure := stepContext.InTree(inTreeRole, tree, func() error {
			if said := toolSaid(t, stepContext, Tool{Name: "go"}); said != "read named at which.txt\n" {
				t.Errorf("a tool within InTree said %q, want the tree's which.txt named relative to it", said)
			}
			if said := toolSaid(t, stepContext, Tool{Name: "go", Directory: "sub"}); said != "read below at sub/which.txt\n" {
				t.Errorf("a tool in a directory within InTree said %q, want the tree's sub/which.txt", said)
			}
			var beside sync.WaitGroup
			for range 8 {
				beside.Go(func() {
					if said := toolSaid(t, stepContext, Tool{Name: "go", UnderTest: true}); said != "read named at which.txt\n" {
						t.Errorf("a tool run side by side within InTree said %q, want the tree's which.txt", said)
					}
				})
			}
			beside.Wait()
			return nil
		})
		if failure != nil {
			return failure
		}
		if said := toolSaid(t, stepContext, Tool{Name: "go"}); said != "read root at which.txt\n" {
			t.Errorf("a tool after InTree said %q, want the project's root's which.txt", said)
		}
		return nil
	})
	expectScratchRun(t, ran, 0, "Started Tests", "Ended Tests Passed", "End Passed")
	if len(tools.directories) != 11 || tools.directories[10] != root {
		t.Errorf("the tools ran in %q, want ten in the tree and the last in the root", tools.directories)
	}
	if !strings.Contains(ran.stderr, "steward verify: Tests runs its tools in "+inTreeRole+"\n") {
		t.Errorf("standard error doesn't name the tree by its role:\n%s", ran.stderr)
	}
	for _, spelling := range rootsOf(tree) {
		if strings.Contains(ran.stderr, spelling) {
			t.Errorf("standard error names the tree's path %s:\n%s", spelling, ran.stderr)
		}
	}
}

// TestInTreeRefusesWhatIsNoTree refuses an empty role, a path that isn't absolute and one that names no directory,
// saying why, and never runs the work.
func TestInTreeRefusesWhatIsNoTree(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "file")
	if failure := os.WriteFile(file, nil, 0o644); failure != nil {
		t.Fatal(failure)
	}
	for name, given := range map[string]struct {
		role string
		path string
		says string
	}{
		"no role":          {role: " \n", path: t.TempDir(), says: "is named by its role, and the step gave none"},
		"a relative path":  {role: inTreeRole, path: ".", says: "its path isn't absolute"},
		"a path not there": {role: inTreeRole, path: filepath.Join(t.TempDir(), "absent"), says: "it can't be read"},
		"a path to a file": {role: inTreeRole, path: file, says: "it isn't a directory"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			worked := false
			var answer error
			ran := runUnderTest(t, t.TempDir(), map[string]string{}, &treeReadingTools{}, t.TempDir(), func(stepContext *Context) error {
				answer = stepContext.InTree(given.role, given.path, func() error {
					worked = true
					return nil
				})
				return answer
			})
			var refused *refusal
			if worked || !errors.As(answer, &refused) {
				t.Errorf("the work ran %t, and InTree answered %v, want a refusal with the work never run", worked, answer)
			}
			expectScratchRun(t, ran, 2, "Started Tests", "Ended Tests Skipped", "End Refused")
			if !strings.Contains(ran.stderr, given.says) {
				t.Errorf("standard error doesn't say %q:\n%s", given.says, ran.stderr)
			}
		})
	}
}

// TestInTreeHoldsTheToolsAlone refuses InTree while a tree holds the step's tools already, InTree's own or a
// generator's scratch tree, without running its work, and the tools go on running in the tree that holds them.
func TestInTreeHoldsTheToolsAlone(t *testing.T) {
	t.Parallel()
	for name, hold := range map[string]func(stepContext *Context, tree string, then func() error) error{
		"within InTree": func(stepContext *Context, tree string, then func() error) error {
			return stepContext.InTree("the first tree", tree, then)
		},
		"within a generator's scratch tree": func(stepContext *Context, tree string, then func() error) error {
			defer stepContext.runToolsIn(tree)()
			return then()
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			holding, second := namedTree(t), t.TempDir()
			worked := false
			var answer error
			ran := runUnderTest(t, rootReadingTree(t), map[string]string{}, &treeReadingTools{}, t.TempDir(), func(stepContext *Context) error {
				return hold(stepContext, holding, func() error {
					answer = stepContext.InTree("the second tree", second, func() error {
						worked = true
						return nil
					})
					if said := toolSaid(t, stepContext, Tool{Name: "go"}); said != "read named at which.txt\n" {
						t.Errorf("a tool after the refused InTree said %q, want the holding tree's which.txt", said)
					}
					return answer
				})
			})
			var refused *refusal
			if worked || !errors.As(answer, &refused) || !strings.Contains(answer.Error(), "they run in another tree already") {
				t.Errorf("the work ran %t, and InTree answered %v, want a refusal saying another tree holds the tools", worked, answer)
			}
			expectScratchRun(t, ran, 2, "Started Tests", "Ended Tests Skipped", "End Refused")
		})
	}
}

// TestInTreeGivesTheToolsBack runs the step's tools where they ran before once InTree's work returns, whether it
// answered an error, which InTree answers as it is, or panicked, which goes on as it was.
func TestInTreeGivesTheToolsBack(t *testing.T) {
	t.Parallel()
	failed := errors.New("the work failed")
	for name, work := range map[string]func() error{
		"an error": func() error { return failed },
		"a panic":  func() error { panic(failed) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tree := namedTree(t)
			var answer, recovered any
			ran := runUnderTest(t, rootReadingTree(t), map[string]string{}, &treeReadingTools{}, t.TempDir(), func(stepContext *Context) error {
				func() {
					defer func() { recovered = recover() }()
					answer = stepContext.InTree(inTreeRole, tree, work)
				}()
				if said := toolSaid(t, stepContext, Tool{Name: "go"}); said != "read root at which.txt\n" {
					t.Errorf("a tool after InTree's work ended in %s said %q, want the project's root's which.txt", name, said)
				}
				return nil
			})
			expectScratchRun(t, ran, 0, "Started Tests", "Ended Tests Passed", "End Passed")
			if answered, isError := answer.(error); recovered == nil && (!isError || !errors.Is(answered, failed)) {
				t.Errorf("InTree answered %v, want the work's own error", answer)
			}
			if name == "a panic" && recovered != failed {
				t.Errorf("the panic recovered was %v, want the work's own", recovered)
			}
		})
	}
}

// countingGit counts the git commands a ToolRunner runs, the work tree's among them, and hands every command on.
func countingGit(runner ToolRunner, count *atomic.Int64) ToolRunner {
	run := runner.Run
	runner.Run = func(cancel context.Context, command ToolCommand) (ToolExit, error) {
		if filepath.Base(command.Path) == "git" {
			count.Add(1)
		}
		return run(cancel, command)
	}
	return runner
}

// TestInTreeWinsOverTheWorkTree runs a Tool marked UnderTest, and a Write generator's tool, in InTree's tree on a run
// built from the base with a candidate, where each would otherwise run in the run's work tree, and makes no work tree
// for them, while the generator's files are still judged against the candidate's.
func TestInTreeWinsOverTheWorkTree(t *testing.T) {
	t.Parallel()
	root, candidate := generatorCheckout(t, regular("made\n"))
	tree := namedTree(t)
	variables := map[string]string{VariableCandidate: candidate, VariableBuiltFrom: string(BuiltFromBase), VariableBase: baseCommit}
	tools := &treeReadingTools{}
	var gitRuns atomic.Int64
	var said string
	ran := runVerifyStep(t, "verify", root, variables, countingGit(tools.runner(), &gitRuns), Project{Name: "example", Verify: &Command{Steps: []Step{{
		Name: "Tests", Phase: report.PhaseTest, Run: func(stepContext *Context) error {
			return stepContext.InTree(inTreeRole, tree, func() error {
				if said := toolSaid(t, stepContext, Tool{Name: "go", UnderTest: true}); said != "read named at which.txt\n" {
					t.Errorf("a tool marked UnderTest within InTree said %q, want InTree's tree's which.txt", said)
				}
				return CheckGenerators(stepContext, []Generator{madeGenerator(&said)})
			})
		},
	}}}})
	expectScratchRun(t, ran, 0, "Started Tests", "Ended Tests Passed", "End Passed")
	if said != "read named at which.txt\n" {
		t.Errorf("the Write generator's tool said %q, want InTree's tree's which.txt", said)
	}
	if runs := gitRuns.Load(); runs != 0 {
		t.Errorf("git ran %d times, which makes a work tree, and InTree's tree holds the tools", runs)
	}
}

// TestAGeneratorsScratchTreeWithinInTree judges a generator with no Check within InTree in a scratch tree of its own,
// copied from the candidate, since its tool writes, and runs the tools in InTree's tree again once it is judged.
func TestAGeneratorsScratchTreeWithinInTree(t *testing.T) {
	t.Parallel()
	root, candidate := generatorCheckout(t, regular("made\n"))
	tree := namedTree(t)
	tools := &treeReadingTools{}
	ran := runUnderTest(t, root, map[string]string{VariableCandidate: candidate}, tools, t.TempDir(), func(stepContext *Context) error {
		return stepContext.InTree(inTreeRole, tree, func() error {
			inPlace := Generator{Name: "out", Owns: []string{"gen"}, InPlace: &Tool{Name: "go"}}
			if failure := CheckGenerators(stepContext, []Generator{inPlace}); failure != nil {
				return failure
			}
			if said := toolSaid(t, stepContext, Tool{Name: "go"}); said != "read named at which.txt\n" {
				t.Errorf("a tool after the generator was judged said %q, want InTree's tree's which.txt", said)
			}
			return nil
		})
	})
	expectScratchRun(t, ran, 0, "Started Tests", "Ended Tests Passed", "End Passed")
	if len(tools.directories) != 2 || tools.directories[0] == tree || tools.directories[1] != tree {
		t.Errorf("the tools ran in %q, want the generator's scratch tree and then InTree's %s", tools.directories, tree)
	}
}
