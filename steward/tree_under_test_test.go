package steward

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/system-inc/steward-go/report"
)

// baseCommit is the base a run built from the base names in STEWARD_BASE. Nothing here reads it from the history.
const baseCommit = "1111111111111111111111111111111111111111"

// treeReadingTools is a ToolRunner whose one program reads which.txt in the directory it runs in and says what it
// read and where, noting each directory, so a test sees which tree a tool ran in.
type treeReadingTools struct {
	mutex       sync.Mutex
	directories []string
}

func (tools *treeReadingTools) runner() ToolRunner {
	return ToolRunner{
		Find: func(name string) (string, error) { return "/fake/bin/" + name, nil },
		Run: func(cancel context.Context, command ToolCommand) (ToolExit, error) {
			tools.mutex.Lock()
			tools.directories = append(tools.directories, command.Directory)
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
	root, _, candidate = candidateCheckout(t, map[string]laidFile{"which.txt": regular("candidate\n")})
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

// TestAToolUnderTestRunsInTheCandidatesTreeWhenBuiltFromTheBase runs a tool marked UnderTest in the candidate's laid
// tree when the steward was built from the base, since the checkout holds the base's tree, while a tool not marked
// runs in the checkout, and TreeUnderTest opens the laid tree. The laid tree's path is taken out of what the tool says
// and out of the report and standard error, as the project's root is.
func TestAToolUnderTestRunsInTheCandidatesTreeWhenBuiltFromTheBase(t *testing.T) {
	t.Parallel()
	root, candidate := underTestCheckout(t)
	variables := map[string]string{VariableCandidate: candidate, VariableBuiltFrom: string(BuiltFromBase), VariableBase: baseCommit}
	tools := &treeReadingTools{}
	temporary := t.TempDir()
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
		return stepContext.Fail(report.Failure{Message: "named " + filepath.Join(tree.Name(), "which.txt")})
	})
	expectScratchRun(t, ran, 1, "Started Tests", "Failure", "Ended Tests Failed", "End Failed")
	if len(ran.failures) != 1 || ran.failures[0] != "named which.txt" {
		t.Errorf("the report's Failure says %q, want the laid tree's path taken out", ran.failures)
	}
	if !strings.Contains(ran.stderr, "Tests failed: named which.txt") || strings.Contains(ran.stderr, temporary) {
		t.Errorf("standard error names the laid tree's path, or doesn't say the Failure:\n%s", ran.stderr)
	}
	if len(tools.directories) != 2 || !strings.HasPrefix(tools.directories[0], temporary) || tools.directories[1] != root {
		t.Errorf("the tools ran in %q, want the laid tree under %s, then the checkout %s", tools.directories, temporary, root)
	}
}

// TestAToolUnderTestRunsInTheCheckoutWhenBuiltFromTheCandidate runs a tool marked UnderTest in the checkout when the
// steward was built from the candidate, since the checkout then holds the candidate's tree, and lays nothing.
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
				t.Errorf("the run made %d entries in its temporary directory, %v, want none laid", len(entries), failure)
			}
		})
	}
}

// TestAToolUnderTestIsRefusedWhenTheCandidateCantBeLaid refuses the run, naming the candidate, when a tool marked
// UnderTest asks for a candidate the history doesn't hold, and runs no tool.
func TestAToolUnderTestIsRefusedWhenTheCandidateCantBeLaid(t *testing.T) {
	t.Parallel()
	root, _ := underTestCheckout(t)
	missing := "2222222222222222222222222222222222222222"
	variables := map[string]string{VariableCandidate: missing, VariableBuiltFrom: string(BuiltFromBase), VariableBase: baseCommit}
	tools := &treeReadingTools{}
	ran := runUnderTest(t, root, variables, tools, t.TempDir(), func(stepContext *Context) error {
		_, failure := stepContext.RunTool(Tool{Name: "go", UnderTest: true})
		return failure
	})
	expectLayRefusedSaying(t, ran, missing)
	if len(tools.directories) != 0 {
		t.Errorf("a tool ran in %q, want none", tools.directories)
	}
}

// TestAGoWorkspaceIsReadThroughTheRoot refuses a go.work, a go.mod or a vendor directory that is a link leading out of
// the project's root, naming the file and reading nothing outside, since a candidate's laid tree holds every read the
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
// when it would run in the candidate's laid tree, since go would build that file's modules, the checkout's, and judge
// the base; `GOWORK` off runs it, and so does a path on a run that lays nothing.
func TestAToolUnderTestRefusesAWorkFileByPath(t *testing.T) {
	t.Parallel()
	root, candidate := underTestCheckout(t)
	builtFromBase := map[string]string{VariableCandidate: candidate, VariableBuiltFrom: string(BuiltFromBase), VariableBase: baseCommit}
	for name, want := range map[string]struct {
		variables map[string]string
		work      string
		exit      int
	}{
		"a path, laid":   {variables: builtFromBase, work: filepath.Join(root, "go.work"), exit: 2},
		"off, laid":      {variables: builtFromBase, work: "off", exit: 0},
		"a path, unlaid": {variables: map[string]string{VariableCandidate: candidate}, work: filepath.Join(root, "go.work"), exit: 0},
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
