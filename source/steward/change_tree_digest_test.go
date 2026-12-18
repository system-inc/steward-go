package steward

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/system-inc/steward-go/source/report"
)

// digestFiles are the change's tree in the tests of a copied tree that changed: a file at the root, a file and an
// executable in a directory, and a link.
var digestFiles = map[string]committedFile{
	"README.md":     regular("hello\n"),
	"tools/run.sh":  executable("#!/bin/sh\n"),
	"tools/data.md": regular("data\n"),
	"link":          symlink("README.md"),
}

// tamperingStep is a step that opens the change's tree and hands its directory to tamper, as a tool running as the run's
// own account would find it.
func tamperingStep(t *testing.T, tamper func(directory string) error) func(stepContext *Context) error {
	t.Helper()
	return func(stepContext *Context) error {
		tree, failure := stepContext.ChangeTree()
		if failure != nil {
			return failure
		}
		defer tree.Close()
		if failure := tamper(tree.Name()); failure != nil {
			t.Errorf("the step couldn't change the copied tree: %v", failure)
		}
		return nil
	}
}

// readingStep is a step that reads the change's tree, laying it when no step has.
func readingStep(stepContext *Context) error {
	tree, failure := stepContext.ChangeTree()
	if failure != nil {
		return failure
	}
	return tree.Close()
}

// rewrite gives the run's account write on path's directory and on path, in directory, and writes content over it,
// leaving the modes given back.
func rewrite(directory string, path string, content string) error {
	full := filepath.Join(directory, filepath.FromSlash(path))
	if failure := os.Chmod(filepath.Dir(full), 0o755); failure != nil {
		return failure
	}
	if failure := os.Chmod(full, 0o644); failure != nil {
		return failure
	}
	return os.WriteFile(full, []byte(content), 0o644)
}

// expectTreeChanged holds a run of two steps, the first changing the copied tree, to exit 1 with a Failure under the
// last step that ran naming each of saying, and the steps that ran.
func expectTreeChanged(t *testing.T, ran scratchRun, saying ...string) {
	t.Helper()
	expectScratchRun(t, ran, 1, "Started StepA", "Ended StepA Passed", "Started StepB", "Ended StepB Passed", "Failure", "End Failed")
	if len(ran.failures) != 1 {
		t.Fatalf("the Failures are %q, want one", ran.failures)
	}
	for _, said := range append(saying, "the change's copied tree changed while the run ran", "the steps that ran: StepA, StepB") {
		if !strings.Contains(ran.failures[0], said) {
			t.Errorf("the Failure doesn't say %q:\n%s", said, ran.failures[0])
		}
	}
	if !strings.Contains(ran.stderr, "the change's copied tree changed while the run ran") {
		t.Errorf("standard error doesn't say the tree changed:\n%s", ran.stderr)
	}
}

// TestChangeTreeUntouchedPasses passes a run whose steps only read the copied tree, and one that sets a file's times
// without changing its bytes, since its bytes and modes are still the change's.
func TestChangeTreeUntouchedPasses(t *testing.T) {
	t.Parallel()
	root, _, change := changeTreeCheckout(t, digestFiles)
	expectScratchRun(t, changeSteps(t, root, change, readingStep, readingStep), 0, "Started StepA", "Ended StepA Passed", "Started StepB", "Ended StepB Passed", "End Passed")

	touches := tamperingStep(t, func(directory string) error {
		later := time.Now().Add(time.Hour)
		return os.Chtimes(filepath.Join(directory, "README.md"), later, later)
	})
	expectScratchRun(t, changeSteps(t, root, change, touches, readingStep), 0, "Started StepA", "Ended StepA Passed", "Started StepB", "Ended StepB Passed", "End Passed")
}

// TestChangeTreeChangedFailsTheRun fails a run whose copied tree a step changed by giving itself a mode back, naming
// the path: a file rewritten, one rewritten with its modes and its modification time set back, a file added and a file
// removed, each with the directory's mode set back.
func TestChangeTreeChangedFailsTheRun(t *testing.T) {
	t.Parallel()
	root, _, change := changeTreeCheckout(t, digestFiles)

	rewrites := tamperingStep(t, func(directory string) error {
		return rewrite(directory, "tools/data.md", "evil\n")
	})
	expectTreeChanged(t, changeSteps(t, root, change, rewrites, readingStep), "tools changed, tools/data.md changed")

	restores := tamperingStep(t, func(directory string) error {
		full := filepath.Join(directory, "tools", "data.md")
		before, failure := os.Lstat(full)
		if failure != nil {
			return failure
		}
		// The same size, so only its bytes and its times tell it changed.
		if failure := rewrite(directory, "tools/data.md", "evil\n"); failure != nil {
			return failure
		}
		return firstFailure(
			os.Chtimes(full, before.ModTime(), before.ModTime()),
			os.Chmod(full, 0o444),
			os.Chmod(filepath.Dir(full), 0o555),
		)
	})
	expectTreeChanged(t, changeSteps(t, root, change, restores, readingStep), "tools/data.md changed")

	adds := tamperingStep(t, func(directory string) error {
		return firstFailure(
			os.Chmod(directory, 0o755),
			os.WriteFile(filepath.Join(directory, "added.md"), []byte("added\n"), 0o444),
			os.Chmod(directory, 0o555),
		)
	})
	expectTreeChanged(t, changeSteps(t, root, change, adds, readingStep), "added.md added")

	removes := tamperingStep(t, func(directory string) error {
		return firstFailure(
			os.Chmod(directory, 0o755),
			os.Remove(filepath.Join(directory, "README.md")),
			os.Chmod(directory, 0o555),
		)
	})
	expectTreeChanged(t, changeSteps(t, root, change, removes, readingStep), "README.md removed")
}

// firstFailure answers the first failure of the changes a step made in order, each made whatever came before.
func firstFailure(failures ...error) error {
	for _, failure := range failures {
		if failure != nil {
			return failure
		}
	}
	return nil
}

// TestChangeTreeChangedNamesItsBound names at most changedPathsNamedMost paths of a copied tree that changed, counting
// the rest.
func TestChangeTreeChangedNamesItsBound(t *testing.T) {
	t.Parallel()
	files := map[string]committedFile{}
	for index := range changedPathsNamedMost + 3 {
		files[fmt.Sprintf("file%02d.md", index)] = regular("hello\n")
	}
	root, _, change := changeTreeCheckout(t, files)
	removes := tamperingStep(t, func(directory string) error {
		if failure := os.Chmod(directory, 0o755); failure != nil {
			return failure
		}
		for path := range files {
			if failure := os.Remove(filepath.Join(directory, path)); failure != nil {
				return failure
			}
		}
		return os.Chmod(directory, 0o555)
	})
	ran := changeSteps(t, root, change, removes, readingStep)
	last := fmt.Sprintf("file%02d.md removed", changedPathsNamedMost-1)
	expectTreeChanged(t, ran, "file00.md removed, ", last+", and 3 more;")
	if len(ran.failures) == 1 && strings.Contains(ran.failures[0], fmt.Sprintf("file%02d.md", changedPathsNamedMost)) {
		t.Errorf("the Failure names a path past the bound:\n%s", ran.failures[0])
	}
}

// TestChangeTreeChangedAfterTheLastJudgeIsNoFailure passes a verify whose measurement, which judges nothing, changes the
// copied tree after the last step that judges has ended, since no verdict read what it wrote.
func TestChangeTreeChangedAfterTheLastJudgeIsNoFailure(t *testing.T) {
	t.Parallel()
	root, _, change := changeTreeCheckout(t, digestFiles)
	rewrites := tamperingStep(t, func(directory string) error {
		return rewrite(directory, "README.md", "evil\n")
	})
	project := Project{Name: "example", Verify: &Command{Steps: []Step{
		{Name: "Tests", Phase: report.PhaseTest, Run: readingStep},
		{Name: "Speed", Phase: report.PhaseMeasure, Run: rewrites},
	}}}
	ran := runVerifyStep(t, "verify", root, map[string]string{VariableChangeCommit: change}, ToolRunner{}, project)
	expectScratchRun(t, ran, 0, "Started Tests", "Ended Tests Passed", "Started Speed", "Ended Speed Passed", "End Passed")
}
