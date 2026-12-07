package steward

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/system-inc/steward-go/source/report"
)

// workTreeBox is a box for a run built from the base: a temporary PATH holding the machine's own git, sh and cat,
// linked under their names, through which the run's real ToolRunner finds and runs them, noting each command it runs.
type workTreeBox struct {
	bin   string
	mutex sync.Mutex
	ran   []ToolCommand
}

// newWorkTreeBox links each of programs, found on the test's own path, into a temporary PATH. A test that needs a
// program the machine lacks is skipped, saying which.
func newWorkTreeBox(t *testing.T, programs ...string) *workTreeBox {
	t.Helper()
	box := &workTreeBox{bin: t.TempDir()}
	for _, program := range programs {
		found, failure := exec.LookPath(program)
		if failure != nil {
			t.Skipf("the work tree's tests run the machine's own %s, and it has none: %v", program, failure)
		}
		if failure := os.Symlink(found, filepath.Join(box.bin, program)); failure != nil {
			t.Fatal(failure)
		}
	}
	return box
}

// runner finds a program only on the box's PATH and runs it as FromProcess's runner does.
func (box *workTreeBox) runner() ToolRunner {
	return ToolRunner{
		Find: func(name string) (string, error) {
			program := filepath.Join(box.bin, name)
			if _, failure := os.Lstat(program); failure != nil {
				return "", failure
			}
			return program, nil
		},
		Run: func(cancel context.Context, command ToolCommand) (ToolExit, error) {
			box.mutex.Lock()
			box.ran = append(box.ran, command)
			box.mutex.Unlock()
			return runToolCommand(cancel, command)
		},
	}
}

// commands are the commands the box ran whose program is named name, in the order run.
func (box *workTreeBox) commands(name string) []ToolCommand {
	box.mutex.Lock()
	defer box.mutex.Unlock()
	named := []ToolCommand{}
	for _, command := range box.ran {
		if filepath.Base(command.Path) == name {
			named = append(named, command)
		}
	}
	return named
}

// workTreeRun runs verify, built from the base with STEWARD_CANDIDATE naming candidate, of a project whose steps are
// runs, in the checkout at root, with box's tools and its scratch in temporary. The run's variables keep git from
// every configuration of the machine's, and name the checkout's own git directory in `GIT_DIR`, so the work tree's git
// is seen to write its own index whatever the run hands its tools.
func workTreeRun(t *testing.T, root string, candidate string, box *workTreeBox, temporary string, runs ...func(*Context) error) scratchRun {
	t.Helper()
	variables := map[string]string{
		VariableCandidate:     candidate,
		VariableBuiltFrom:     string(BuiltFromBase),
		VariableBase:          baseCommit,
		"PATH":                box.bin,
		"HOME":                t.TempDir(),
		"GIT_CONFIG_NOSYSTEM": "1",
		"GIT_CONFIG_GLOBAL":   os.DevNull,
		"GIT_DIR":             filepath.Join(root, ".git"),
	}
	steps := []Step{}
	for index, run := range runs {
		steps = append(steps, Step{Name: "Step" + string(rune('A'+index)), Phase: report.PhaseTest, Run: run})
	}
	return runVerifyStepIn(t, "verify", root, variables, box.runner(), temporary, Project{Name: "example", Verify: &Command{Steps: steps}})
}

// shellUnderTest runs script under sh as a Tool marked UnderTest, without the run's `GIT_DIR`, so a git it runs finds
// the repository of the tree it runs in, and answers what it said on standard output, failing the test when sh can't be
// run or exits other than 0.
func shellUnderTest(t *testing.T, stepContext *Context, script string) string {
	t.Helper()
	var said strings.Builder
	result, failure := stepContext.RunTool(Tool{Name: "sh", UnderTest: true, Arguments: []string{"-c", script}, Unset: []string{"GIT_DIR"}, StandardOutput: &said})
	if failure != nil || result.Failed() {
		t.Errorf("sh -c %q exited %d, %v: %s", script, result.ExitCode, failure, result.Output)
	}
	return said.String()
}

// workTreeCheckout is a checkout whose working tree holds the base's which.txt and whose history holds a candidate with
// its own and a file in a directory, answering the root, its git directory and the candidate.
func workTreeCheckout(t *testing.T) (root string, gitDirectory string, candidate string) {
	t.Helper()
	root, gitDirectory, candidate = candidateCheckout(t, map[string]committedFile{"which.txt": regular("candidate\n"), "tools/run.sh": executable("#!/bin/sh\n")})
	if failure := os.WriteFile(filepath.Join(root, "which.txt"), []byte("base\n"), 0o644); failure != nil {
		t.Fatal(failure)
	}
	return root, gitDirectory, candidate
}

// TestAToolUnderTestWritesInTheWorkTreeAndNeverInTheCopy runs tools marked UnderTest, built from the base, in the run's
// work tree, shared by every step: a tool adds files and directories there that a later step's tool reads, but writes
// over none of the candidate's files, which stay read-only, while the read-only copy CandidateTree and TreeUnderTest
// open never holds what a tool added, nor a .git.
func TestAToolUnderTestWritesInTheWorkTreeAndNeverInTheCopy(t *testing.T) {
	t.Parallel()
	root, _, candidate := workTreeCheckout(t)
	box := newWorkTreeBox(t, "git", "sh", "cat", "mkdir")
	writes := func(stepContext *Context) error {
		said := shellUnderTest(t, stepContext, "echo made > built.txt && mkdir -p tools/out && echo cached > tools/out/cache.txt && "+
			"if (echo changed > which.txt) 2>/dev/null; then echo wrote which.txt; fi")
		// The superuser writes a file whatever its mode, so only another account is held to the files' modes.
		if os.Geteuid() != 0 && said != "" {
			t.Errorf("a tool under test wrote over a file of the candidate's: %q", said)
		}
		return nil
	}
	reads := func(stepContext *Context) error {
		if said := shellUnderTest(t, stepContext, "cat built.txt tools/out/cache.txt which.txt"); said != "made\ncached\ncandidate\n" {
			t.Errorf("a later step's tool read %q, want what the first added beside the candidate's which.txt", said)
		}
		for name, open := range map[string]func() (*os.Root, error){"CandidateTree": stepContext.CandidateTree, "TreeUnderTest": stepContext.TreeUnderTest} {
			tree, failure := open()
			if failure != nil {
				return failure
			}
			for _, added := range []string{"built.txt", "tools/out", ".git"} {
				if _, failure := tree.Lstat(added); failure == nil {
					t.Errorf("%s opened a tree holding %s, which only the work tree may hold", name, added)
				}
			}
			if content, failure := tree.ReadFile("which.txt"); failure != nil || string(content) != "candidate\n" {
				t.Errorf("%s read which.txt as %q, %v, want the candidate's", name, content, failure)
			}
			if failure := tree.Close(); failure != nil {
				return failure
			}
		}
		return nil
	}
	ran := workTreeRun(t, root, candidate, box, t.TempDir(), writes, reads)
	expectScratchRun(t, ran, 0, "Started StepA", "Ended StepA Passed", "Started StepB", "Ended StepB Passed", "End Passed")
	directories := []string{}
	for _, shell := range box.commands("sh") {
		directories = append(directories, shell.Directory)
	}
	if len(directories) != 2 || directories[0] != directories[1] || filepath.Base(directories[0]) != workTreeName {
		t.Errorf("the tools under test ran in %q, want both in the one work tree", directories)
	}
}

// historySnapshot is every entry under gitDirectory, its path, mode, size and time changed, so a test sees that nothing
// under it was written.
func historySnapshot(t *testing.T, gitDirectory string) []string {
	t.Helper()
	entries := []string{}
	walked := filepath.WalkDir(gitDirectory, func(place string, entry fs.DirEntry, failure error) error {
		if failure != nil {
			return failure
		}
		information, failure := entry.Info()
		if failure != nil {
			return failure
		}
		entries = append(entries, fmt.Sprintf("%s %v %d %v", place, information.Mode(), information.Size(), information.ModTime()))
		return nil
	})
	if walked != nil {
		t.Fatal(walked)
	}
	return entries
}

// TestTheWorkTreeIsAGitCheckoutOfTheCandidate answers a tool under test that asks git about its own repository about
// the candidate: `HEAD` names it, its index holds the candidate's tree, so the tree reads as unchanged, and nothing is
// written into the history the work tree borrows its objects from, though the run hands its tools a `GIT_DIR` naming
// that history.
func TestTheWorkTreeIsAGitCheckoutOfTheCandidate(t *testing.T) {
	t.Parallel()
	root, gitDirectory, candidate := workTreeCheckout(t)
	before := historySnapshot(t, gitDirectory)
	box := newWorkTreeBox(t, "git", "sh", "cat")
	asks := func(stepContext *Context) error {
		if said := shellUnderTest(t, stepContext, "git rev-parse HEAD"); said != candidate+"\n" {
			t.Errorf("git in the work tree names HEAD %q, want the candidate %s", said, candidate)
		}
		if said := shellUnderTest(t, stepContext, "git ls-files"); said != "tools/run.sh\nwhich.txt\n" {
			t.Errorf("git in the work tree lists %q, want the candidate's files", said)
		}
		if said := shellUnderTest(t, stepContext, "git status --porcelain"); said != "" {
			t.Errorf("git in the work tree reads it as changed: %q", said)
		}
		return nil
	}
	ran := workTreeRun(t, root, candidate, box, t.TempDir(), asks)
	expectScratchRun(t, ran, 0, "Started StepA", "Ended StepA Passed", "End Passed")
	if after := historySnapshot(t, gitDirectory); !slices.Equal(before, after) {
		t.Errorf("the history was written while the work tree was made:\nbefore %q\nafter  %q", before, after)
	}
}

// TestTheWorkTreeIsMadeOnceForAsksAtTheSameMoment makes the work tree once, one git writing its index, though tools
// under test in one step ask for it at the same moment and a later step asks again, every tool running in that one
// tree.
func TestTheWorkTreeIsMadeOnceForAsksAtTheSameMoment(t *testing.T) {
	t.Parallel()
	root, _, candidate := workTreeCheckout(t)
	box := newWorkTreeBox(t, "git", "sh", "cat")
	atOnce := func(stepContext *Context) error {
		var asking sync.WaitGroup
		for range 8 {
			asking.Go(func() { shellUnderTest(t, stepContext, "cat which.txt") })
		}
		asking.Wait()
		return nil
	}
	later := func(stepContext *Context) error {
		shellUnderTest(t, stepContext, "cat which.txt")
		return nil
	}
	ran := workTreeRun(t, root, candidate, box, t.TempDir(), atOnce, later)
	expectScratchRun(t, ran, 0, "Started StepA", "Ended StepA Passed", "Started StepB", "Ended StepB Passed", "End Passed")
	if gits := box.commands("git"); len(gits) != 1 || !slices.Equal(gits[0].Arguments, []string{"read-tree", candidate}) {
		t.Errorf("git ran %d times, want once, to write the work tree's index", len(gits))
	}
	directories := map[string]bool{}
	for _, shell := range box.commands("sh") {
		directories[shell.Directory] = true
	}
	if len(directories) != 1 || len(box.commands("sh")) != 9 {
		t.Errorf("9 tools under test ran %d times in %d trees, want all in one", len(box.commands("sh")), len(directories))
	}
}

// TestAWorkTreeWithoutGitHoldsTheRun holds the run, NotNow (75), naming git, when the box has no git to make the work
// tree a checkout of the candidate with, and runs no tool under test.
func TestAWorkTreeWithoutGitHoldsTheRun(t *testing.T) {
	t.Parallel()
	root, _, candidate := workTreeCheckout(t)
	box := newWorkTreeBox(t, "sh", "cat")
	asks := func(stepContext *Context) error {
		_, failure := stepContext.RunTool(Tool{Name: "sh", UnderTest: true, Arguments: []string{"-c", "cat which.txt"}})
		return failure
	}
	ran := workTreeRun(t, root, candidate, box, t.TempDir(), asks)
	if ran.exit != 75 || !strings.Contains(ran.stderr, "git isn't on the path, and the work tree is made a git checkout of the candidate "+candidate) {
		t.Errorf("a box without git exited %d, want 75 naming git:\n%s", ran.exit, ran.stderr)
	}
	if shells := box.commands("sh"); len(shells) != 0 {
		t.Errorf("a tool under test ran in %q with no work tree made", shells[0].Directory)
	}
}

// TestTheWorkTreesPathIsSaidNowhere takes the work tree's path, as the machine spells it either way, out of what a
// tool run there says and out of the report and standard error, as the project's root is.
func TestTheWorkTreesPathIsSaidNowhere(t *testing.T) {
	t.Parallel()
	root, _, candidate := workTreeCheckout(t)
	box := newWorkTreeBox(t, "git", "sh", "cat")
	temporary := t.TempDir()
	says := func(stepContext *Context) error {
		said := shellUnderTest(t, stepContext, `echo "$PWD/which.txt" >&2; pwd -P >&2; echo "$(pwd -P)/tools/run.sh"`)
		result, failure := stepContext.RunTool(Tool{Name: "sh", UnderTest: true, Arguments: []string{"-c", `echo "$(pwd -P)/which.txt"`}})
		if failure != nil {
			return failure
		}
		return stepContext.Fail(report.Failure{Message: "the tool said " + strings.TrimSpace(said), Lines: result.Lines()})
	}
	ran := workTreeRun(t, root, candidate, box, temporary, says)
	expectScratchRun(t, ran, 1, "Started StepA", "Failure", "Ended StepA Failed", "End Failed")
	if len(ran.failures) != 1 || ran.failures[0] != "the tool said tools/run.sh" {
		t.Errorf("the report's Failure says %q, want the work tree's path taken out", ran.failures)
	}
	spellings := rootsOf(temporary)
	for _, spelling := range spellings {
		if strings.Contains(ran.stderr, spelling) {
			t.Errorf("standard error names the work tree's path %s:\n%s", spelling, ran.stderr)
		}
	}
	if !strings.Contains(ran.stderr, "which.txt") {
		t.Errorf("standard error doesn't hold what the tool said:\n%s", ran.stderr)
	}
}
