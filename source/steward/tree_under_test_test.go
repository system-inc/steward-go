package steward

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/system-inc/steward-go/source/report"
)

// baseCommit is the base a run built from the base names in STEWARD_BASE. Nothing here reads it from the history.
const baseCommit = "1111111111111111111111111111111111111111"

// treeReadingTools is a ToolRunner whose one program reads which.txt in the directory it runs in and says what it
// read and where, noting each directory and the arguments it was handed, so a test sees which tree a tool ran in and
// how. Its git, which writes the work tree's index on a run built from the base, passes and is not noted.
type treeReadingTools struct {
	mutex       sync.Mutex
	directories []string
	arguments   [][]string
}

func (tools *treeReadingTools) runner() ToolRunner {
	return ToolRunner{
		Find: func(name string) (string, error) { return "/fake/bin/" + name, nil },
		Run: func(cancel context.Context, command ToolCommand) (ToolExit, error) {
			if command.Path == "/fake/bin/git" {
				return ToolExit{}, nil
			}
			tools.mutex.Lock()
			tools.directories = append(tools.directories, command.Directory)
			tools.arguments = append(tools.arguments, command.Arguments)
			tools.mutex.Unlock()
			content, failure := os.ReadFile(filepath.Join(command.Directory, "which.txt"))
			if failure != nil {
				_, _ = fmt.Fprintf(command.StandardError, "nothing to read: %v\n", failure)
				return ToolExit{Code: 1}, nil
			}
			_, _ = fmt.Fprintf(command.StandardError, "read %s at %s\n", strings.TrimSpace(string(content)), filepath.Join(command.Directory, "which.txt"))
			return ToolExit{}, nil
		},
	}
}

// underTestCheckout is a checkout whose working tree holds the base's which.txt and whose history holds a candidate
// with its own, answering the root and the candidate.
func underTestCheckout(t *testing.T) (root string, candidate string) {
	t.Helper()
	root, _, candidate = candidateCheckout(t, map[string]committedFile{"which.txt": regular("candidate\n")})
	if failure := os.WriteFile(filepath.Join(root, "which.txt"), []byte("base\n"), 0o644); failure != nil {
		t.Fatal(failure)
	}
	return root, candidate
}

// runUnderTest runs verify of a project whose one step is run, in the checkout at root with the variables given and
// tools' program, its scratch in temporary.
func runUnderTest(t *testing.T, root string, variables map[string]string, tools *treeReadingTools, temporary string, run func(*Context) error) scratchRun {
	t.Helper()
	project := Project{Name: "example", Verify: &Command{Steps: []Step{{Name: "Tests", Phase: report.PhaseTest, Run: run}}}}
	return runVerifyStepIn(t, "verify", root, variables, tools.runner(), temporary, project)
}

// TestAToolUnderTestRunsInTheCandidatesTreeWhenBuiltFromTheBase runs a tool marked UnderTest in the run's work tree,
// a copy of the candidate's tree, when the steward was built from the base, since the checkout holds the base's tree,
// while a tool not marked runs in the checkout, and TreeUnderTest opens the candidate's read-only copy, a tree apart
// from the work tree. Each copied tree's path is taken out of what the tool says and out of the report and standard
// error, as the project's root is.
func TestAToolUnderTestRunsInTheCandidatesTreeWhenBuiltFromTheBase(t *testing.T) {
	t.Parallel()
	root, candidate := underTestCheckout(t)
	variables := map[string]string{VariableCandidate: candidate, VariableBuiltFrom: string(BuiltFromBase), VariableBase: baseCommit}
	tools := &treeReadingTools{}
	temporary := t.TempDir()
	judged := ""
	ran := runUnderTest(t, root, variables, tools, temporary, func(stepContext *Context) error {
		underTest, failure := stepContext.RunTool(Tool{Name: "go", UnderTest: true})
		if failure != nil {
			return failure
		}
		if said := string(underTest.Output); said != "read candidate at which.txt\n" {
			t.Errorf("the tool under test said %q, want the candidate's which.txt named relative to its tree", said)
		}
		settings, failure := stepContext.RunTool(Tool{Name: "go"})
		if failure != nil {
			return failure
		}
		if said := string(settings.Output); said != "read base at which.txt\n" {
			t.Errorf("the tool not under test said %q, want the checkout's which.txt", said)
		}
		tree, failure := stepContext.TreeUnderTest()
		if failure != nil {
			return failure
		}
		defer tree.Close()
		if content, failure := tree.ReadFile("which.txt"); failure != nil || string(content) != "candidate\n" {
			t.Errorf("TreeUnderTest read %q, %v, want the candidate's", content, failure)
		}
		judged = tree.Name()
		return stepContext.Fail(report.Failure{Message: "named " + filepath.Join(tree.Name(), "which.txt")})
	})
	expectScratchRun(t, ran, 1, "Started Tests", "Failure", "Ended Tests Failed", "End Failed")
	if len(ran.failures) != 1 || ran.failures[0] != "named which.txt" {
		t.Errorf("the report's Failure says %q, want the copied tree's path taken out", ran.failures)
	}
	if !strings.Contains(ran.stderr, "Tests failed: named which.txt") || strings.Contains(ran.stderr, temporary) {
		t.Errorf("standard error names the copied tree's path, or doesn't say the Failure:\n%s", ran.stderr)
	}
	if len(tools.directories) != 2 || !strings.HasPrefix(tools.directories[0], temporary) || tools.directories[0] == judged || tools.directories[1] != root {
		t.Errorf("the tools ran in %q, want the work tree under %s apart from the read-only copy %s, then the checkout %s", tools.directories, temporary, judged, root)
	}
}

// TestAGoUnderTestBuildsWithTrimpath hands -trimpath to each go subcommand that builds when the go is marked UnderTest,
// after a `-C` and before the step's own flags, on a run in the candidate's copied tree and on one in the checkout
// alike, so a test that reads its own source's path reads it the same way on every run. Every other go subcommand, a
// go not marked UnderTest and any other program are handed their arguments as the step gave them.
func TestAGoUnderTestBuildsWithTrimpath(t *testing.T) {
	t.Parallel()
	root, candidate := underTestCheckout(t)
	type toolAsked struct {
		tool    Tool
		trimmed []string
	}
	asked := []toolAsked{
		{Tool{Name: "go", UnderTest: true, Arguments: []string{"test", "-json", "./..."}}, []string{"test", "-trimpath", "-json", "./..."}},
		{Tool{Name: "go", UnderTest: true, Arguments: []string{"build", "-o", os.DevNull, "./..."}}, []string{"build", "-trimpath", "-o", os.DevNull, "./..."}},
		{Tool{Name: "go", UnderTest: true, Arguments: []string{"vet"}}, []string{"vet", "-trimpath"}},
		{Tool{Name: "go", UnderTest: true, Arguments: []string{"list", "-json", "./..."}}, []string{"list", "-trimpath", "-json", "./..."}},
		{Tool{Name: "go", UnderTest: true, Arguments: []string{"-C", "sub", "test", "./..."}}, []string{"-C", "sub", "test", "-trimpath", "./..."}},
		{Tool{Name: "go", UnderTest: true, Arguments: []string{"test", "-C", "sub", "./..."}}, []string{"test", "-C", "sub", "-trimpath", "./..."}},
		{Tool{Name: "go", UnderTest: true, Arguments: []string{"test", "-C=sub", "-trimpath=false"}}, []string{"test", "-C=sub", "-trimpath", "-trimpath=false"}},
		{Tool{Name: "go", UnderTest: true, Arguments: []string{"env", "GOVERSION"}}, []string{"env", "GOVERSION"}},
		{Tool{Name: "go", UnderTest: true, Arguments: []string{"test", "-C"}}, []string{"test", "-C"}},
		{Tool{Name: "go", UnderTest: true}, nil},
		{Tool{Name: "gofmt", UnderTest: true, Arguments: []string{"test"}}, []string{"test"}},
		{Tool{Name: "go", Arguments: []string{"test", "./..."}}, []string{"test", "./..."}},
	}
	for name, want := range map[string]struct {
		variables map[string]string
		copied    bool
	}{
		"built from the base, in the copied tree":   {variables: map[string]string{VariableCandidate: candidate, VariableBuiltFrom: string(BuiltFromBase), VariableBase: baseCommit}, copied: true},
		"built from the candidate, in the checkout": {variables: map[string]string{VariableCandidate: candidate}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tools := &treeReadingTools{}
			temporary := t.TempDir()
			ran := runUnderTest(t, root, want.variables, tools, temporary, func(stepContext *Context) error {
				for _, each := range asked {
					if _, failure := stepContext.RunTool(each.tool); failure != nil {
						return failure
					}
				}
				return nil
			})
			expectScratchRun(t, ran, 0, "Started Tests", "Ended Tests Passed", "End Passed")
			if len(tools.arguments) != len(asked) {
				t.Fatalf("%d tools ran, want %d\n%s", len(tools.arguments), len(asked), ran.stderr)
			}
			// The first go is marked UnderTest, so it says which tree the run judged in.
			if inCopy := strings.HasPrefix(tools.directories[0], temporary); inCopy != want.copied || (!inCopy && tools.directories[0] != root) {
				t.Errorf("the go under test ran in %s, want the copied tree under %s %v, else the checkout %s", tools.directories[0], temporary, want.copied, root)
			}
			for index, each := range asked {
				if !slices.Equal(tools.arguments[index], each.trimmed) {
					t.Errorf("%s %q ran with %q, want %q", each.tool.Name, each.tool.Arguments, tools.arguments[index], each.trimmed)
				}
			}
		})
	}
}

// TestAToolUnderTestRunsInTheCheckoutWhenBuiltFromTheCandidate runs a tool marked UnderTest in the checkout when the
// steward was built from the candidate, since the checkout then holds the candidate's tree, and copies nothing.
func TestAToolUnderTestRunsInTheCheckoutWhenBuiltFromTheCandidate(t *testing.T) {
	t.Parallel()
	root, candidate := underTestCheckout(t)
	for name, variables := range map[string]map[string]string{
		"a candidate named":                 {VariableCandidate: candidate},
		"built from the base, no candidate": {VariableBuiltFrom: string(BuiltFromBase), VariableBase: baseCommit},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tools := &treeReadingTools{}
			temporary := t.TempDir()
			ran := runUnderTest(t, root, variables, tools, temporary, func(stepContext *Context) error {
				result, failure := stepContext.RunTool(Tool{Name: "go", UnderTest: true})
				if failure != nil {
					return failure
				}
				if said := string(result.Output); said != "read base at which.txt\n" {
					t.Errorf("the tool under test said %q, want the checkout's which.txt", said)
				}
				tree, failure := stepContext.TreeUnderTest()
				if failure != nil {
					return failure
				}
				defer tree.Close()
				if tree.Name() != root {
					t.Errorf("TreeUnderTest opened %s, want the checkout %s", tree.Name(), root)
				}
				return nil
			})
			expectScratchRun(t, ran, 0, "Started Tests", "Ended Tests Passed", "End Passed")
			if entries, failure := os.ReadDir(temporary); failure != nil || len(entries) != 0 {
				t.Errorf("the run made %d entries in its temporary directory, %v, want none copied", len(entries), failure)
			}
		})
	}
}

// TestAToolUnderTestIsRefusedWhenTheCandidateCantBeCopied refuses the run, naming the candidate, when a tool marked
// UnderTest asks for a candidate the history doesn't hold, and runs no tool.
func TestAToolUnderTestIsRefusedWhenTheCandidateCantBeCopied(t *testing.T) {
	t.Parallel()
	root, _ := underTestCheckout(t)
	missing := "2222222222222222222222222222222222222222"
	variables := map[string]string{VariableCandidate: missing, VariableBuiltFrom: string(BuiltFromBase), VariableBase: baseCommit}
	tools := &treeReadingTools{}
	ran := runUnderTest(t, root, variables, tools, t.TempDir(), func(stepContext *Context) error {
		_, failure := stepContext.RunTool(Tool{Name: "go", UnderTest: true})
		return failure
	})
	expectCopyRefusedSaying(t, ran, missing)
	if len(tools.directories) != 0 {
		t.Errorf("a tool ran in %q, want none", tools.directories)
	}
}

// TestAGoWorkspaceIsReadThroughTheRoot refuses a go.work, a go.mod or a vendor directory that is a link leading out of
// the project's root, naming the file and reading nothing outside, since a candidate's copied tree holds every read the
// steward makes to it, while a link inside the root reads.
func TestAGoWorkspaceIsReadThroughTheRoot(t *testing.T) {
	t.Parallel()
	outside := t.TempDir()
	for name, content := range map[string]string{"go.work": "go 1.27\n\nuse ./elsewhere\n", "go.mod": "module example.com/elsewhere\n\ngo 1.27\n"} {
		if failure := os.WriteFile(filepath.Join(outside, name), []byte(content), 0o644); failure != nil {
			t.Fatal(failure)
		}
	}
	if failure := os.Mkdir(filepath.Join(outside, "vendor"), 0o755); failure != nil {
		t.Fatal(failure)
	}
	if failure := os.WriteFile(filepath.Join(outside, "vendor", "modules.txt"), []byte("## workspace\n"), 0o644); failure != nil {
		t.Fatal(failure)
	}
	layout := func(t *testing.T, files map[string]string, links map[string]string) string {
		t.Helper()
		root := t.TempDir()
		for name, content := range files {
			if failure := os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o755); failure != nil {
				t.Fatal(failure)
			}
			if failure := os.WriteFile(filepath.Join(root, name), []byte(content), 0o644); failure != nil {
				t.Fatal(failure)
			}
		}
		for name, target := range links {
			if failure := os.Symlink(target, filepath.Join(root, name)); failure != nil {
				t.Fatal(failure)
			}
		}
		return root
	}
	for name, root := range map[string]string{
		"go.work": layout(t, nil, map[string]string{"go.work": filepath.Join(outside, "go.work")}),
		"go.mod":  layout(t, nil, map[string]string{"go.mod": filepath.Join(outside, "go.mod")}),
		"vendor": layout(t, map[string]string{"go.mod": "module example.com/fixture\n\ngo 1.27\n"},
			map[string]string{"vendor": filepath.Join(outside, "go.mod")}),
		"vendor/modules.txt": layout(t, map[string]string{"go.mod": "module example.com/fixture\n\ngo 1.27\n", "vendor/keep": ""},
			map[string]string{"vendor/modules.txt": filepath.Join(outside, "vendor", "modules.txt")}),
	} {
		workspace, failure := ReadGoWorkspace(root)
		if failure == nil || !strings.Contains(failure.Error(), name) || strings.Contains(failure.Error(), outside) {
			t.Errorf("a %s leading out of the root read %+v, %v, want a refusal naming %s and not the path outside", name, workspace, failure, name)
		}
	}
	inside := layout(t, map[string]string{"real.work": "go 1.27\n\nuse .\n", "go.mod": "module example.com/fixture\n\ngo 1.27\n"},
		map[string]string{"go.work": "real.work"})
	if workspace, failure := ReadGoWorkspace(inside); failure != nil || len(workspace.Modules) != 1 || workspace.Modules[0].Directory != "." {
		t.Errorf("a go.work linked inside the root read %+v, %v, want the root's module", workspace, failure)
	}
}

// TestAToolUnderTestRefusesAWorkFileByPath refuses a tool marked UnderTest whose `GOWORK` names a go.work by its path,
// when it would run in the candidate's copied tree, since go would build that file's modules, the checkout's, and judge
// the base; `GOWORK` off runs it, and so does a path on a run that copies nothing.
func TestAToolUnderTestRefusesAWorkFileByPath(t *testing.T) {
	t.Parallel()
	root, candidate := underTestCheckout(t)
	builtFromBase := map[string]string{VariableCandidate: candidate, VariableBuiltFrom: string(BuiltFromBase), VariableBase: baseCommit}
	for name, want := range map[string]struct {
		variables map[string]string
		work      string
		exit      int
	}{
		"a path, copied":     {variables: builtFromBase, work: filepath.Join(root, "go.work"), exit: 2},
		"off, copied":        {variables: builtFromBase, work: "off", exit: 0},
		"a path, not copied": {variables: map[string]string{VariableCandidate: candidate}, work: filepath.Join(root, "go.work"), exit: 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tools := &treeReadingTools{}
			ran := runUnderTest(t, root, want.variables, tools, t.TempDir(), func(stepContext *Context) error {
				_, failure := stepContext.RunTool(Tool{Name: "go", UnderTest: true, Variables: map[string]string{"GOWORK": want.work}})
				return failure
			})
			if ran.exit != want.exit {
				t.Errorf("exit %d, want %d\n%s", ran.exit, want.exit, ran.stderr)
			}
			if ran.exit == 2 && (len(tools.directories) != 0 || !strings.Contains(ran.stderr, "`GOWORK` names a go.work by its path")) {
				t.Errorf("a refused tool ran in %q, or the refusal doesn't say why:\n%s", tools.directories, ran.stderr)
			}
		})
	}
}

// generatorCheckout is a checkout whose working tree holds the base's generated file, gen/out.txt as the generator
// makes it, and whose history holds a candidate whose gen/out.txt is candidateOut, with which.txt in each saying whose
// tree it is.
func generatorCheckout(t *testing.T, candidateOut committedFile) (root string, candidate string) {
	t.Helper()
	root, _, candidate = candidateCheckout(t, map[string]committedFile{"which.txt": regular("candidate\n"), "gen/out.txt": candidateOut})
	for name, content := range map[string]string{"which.txt": "base\n", "gen/out.txt": "made\n"} {
		if failure := os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o755); failure != nil {
			t.Fatal(failure)
		}
		if failure := os.WriteFile(filepath.Join(root, name), []byte(content), 0o644); failure != nil {
			t.Fatal(failure)
		}
	}
	return root, candidate
}

// madeGenerator is a Write generator that makes gen/out.txt as made, after running a tool that says whose tree it
// ran in, kept in said.
func madeGenerator(said *string) Generator {
	return Generator{Name: "out", Owns: []string{"gen"}, Write: func(stepContext *Context, output string) error {
		result, failure := stepContext.RunTool(Tool{Name: "go"})
		if failure != nil {
			return failure
		}
		*said = string(result.Output)
		if failure := os.MkdirAll(filepath.Join(output, "gen"), 0o755); failure != nil {
			return failure
		}
		return os.WriteFile(filepath.Join(output, "gen", "out.txt"), []byte("made\n"), 0o644)
	}}
}

// TestBuiltFromTheBaseGeneratorsJudgeTheCandidate checks a Write generator's files against the candidate's tree and
// runs its tools there, and runs a generator's Check in that tree, when the steward was built from the base, so a
// candidate whose generated file drifted fails though the checkout's, the base's, matches. Built from the candidate,
// the checkout is judged and passes.
func TestBuiltFromTheBaseGeneratorsJudgeTheCandidate(t *testing.T) {
	t.Parallel()
	root, candidate := generatorCheckout(t, regular("drifted\n"))
	builtFromBase := map[string]string{VariableCandidate: candidate, VariableBuiltFrom: string(BuiltFromBase), VariableBase: baseCommit}
	for name, want := range map[string]struct {
		variables map[string]string
		exit      int
		read      string
	}{
		"built from the base":      {variables: builtFromBase, exit: 1, read: "candidate"},
		"built from the candidate": {variables: map[string]string{VariableCandidate: candidate}, exit: 0, read: "base"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var said string
			tools := &treeReadingTools{}
			ran := runUnderTest(t, root, want.variables, tools, t.TempDir(), func(stepContext *Context) error {
				return CheckGenerators(stepContext, []Generator{madeGenerator(&said)})
			})
			if ran.exit != want.exit || said != "read "+want.read+" at which.txt\n" {
				t.Errorf("exit %d with the Write's tool saying %q, want exit %d and its tool reading the %s's which.txt\n%s", ran.exit, said, want.exit, want.read, ran.stderr)
			}
			checked := &treeReadingTools{}
			check := Generator{Name: "checked", Owns: []string{"gen"}, InPlace: &Tool{Name: "go"}, Check: &Tool{Name: "go"}}
			ran = runUnderTest(t, root, want.variables, checked, t.TempDir(), func(stepContext *Context) error {
				return CheckGenerators(stepContext, []Generator{check})
			})
			if ran.exit != 0 || len(checked.directories) != 1 || (want.read == "candidate") == (checked.directories[0] == root) {
				t.Errorf("the Check ran in %q, exit %d, want the %s's tree\n%s", checked.directories, ran.exit, want.read, ran.stderr)
			}
		})
	}
}

// TestAGeneratorsFileIsReadThroughTheTree never reads a candidate's generated file that is a link leading out of its
// tree, even when what it leads to is what the generator makes, so such a candidate never passes.
func TestAGeneratorsFileIsReadThroughTheTree(t *testing.T) {
	t.Parallel()
	outside := filepath.Join(t.TempDir(), "out.txt")
	if failure := os.WriteFile(outside, []byte("made\n"), 0o644); failure != nil {
		t.Fatal(failure)
	}
	root, candidate := generatorCheckout(t, symlink(outside))
	variables := map[string]string{VariableCandidate: candidate, VariableBuiltFrom: string(BuiltFromBase), VariableBase: baseCommit}
	var said string
	ran := runUnderTest(t, root, variables, &treeReadingTools{}, t.TempDir(), func(stepContext *Context) error {
		return CheckGenerators(stepContext, []Generator{madeGenerator(&said)})
	})
	if ran.exit == 0 {
		t.Errorf("a generated file linked out of the tree passed:\n%s", ran.stderr)
	}
}
