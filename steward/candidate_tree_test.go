package steward

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/system-inc/steward-go/report"
)

// candidateCheckout is a checkout whose history holds a commit of files, the candidate, and answers its root, its git
// directory, and the candidate.
func candidateCheckout(t *testing.T, files map[string]laidFile) (root string, gitDirectory string, candidate string) {
	t.Helper()
	root, gitDirectory = laidCheckout(t, "")
	candidate = (&objectLayer{t: t, gitDirectory: gitDirectory}).commit("area: a change", files)
	return root, gitDirectory, candidate
}

// candidateSteps runs verify of a project whose steps are runs, in order, each named by its place, in the checkout at
// root, judging candidate when it isn't empty.
func candidateSteps(t *testing.T, root string, candidate string, runs ...func(stepContext *Context) error) scratchRun {
	t.Helper()
	variables := map[string]string{}
	if candidate != "" {
		variables[VariableCandidate] = candidate
	}
	steps := []Step{}
	for index, run := range runs {
		steps = append(steps, Step{Name: "Step" + string(rune('A'+index)), Phase: report.PhaseTest, Run: run})
	}
	return runVerifyStep(t, "verify", root, variables, ToolRunner{}, Project{Name: "example", Verify: &Command{Steps: steps}})
}

// expectLayRefusedSaying holds a run to exit 2, its standard error saying each of words.
func expectLayRefusedSaying(t *testing.T, ran scratchRun, words ...string) {
	t.Helper()
	if ran.exit != 2 {
		t.Errorf("exit %d, want 2\n%s", ran.exit, ran.stderr)
	}
	for _, said := range words {
		if !strings.Contains(ran.stderr, said) {
			t.Errorf("standard error doesn't say %q:\n%s", said, ran.stderr)
		}
	}
}

// TestCandidateTreeIsReadOnly lays the candidate's tree with no file or directory writable, so a step that writes into
// it is refused, and the next step reads the bytes laid.
func TestCandidateTreeIsReadOnly(t *testing.T) {
	t.Parallel()
	root, _, candidate := candidateCheckout(t, map[string]laidFile{"README.md": regular("hello\n"), "tools/run.sh": executable("#!/bin/sh\n")})
	writes := func(stepContext *Context) error {
		tree, failure := stepContext.CandidateTree()
		if failure != nil {
			return failure
		}
		defer tree.Close()
		for name, want := range map[string]fs.FileMode{".": 0o555, "README.md": 0o444, "tools": 0o555, "tools/run.sh": 0o555} {
			information, failure := tree.Lstat(name)
			if failure != nil || information.Mode().Perm() != want {
				t.Errorf("%s is laid %v, %v, want %v", name, information.Mode().Perm(), failure, want)
			}
		}
		// The run's account may write anything when it is the superuser, which permissions don't hold back.
		if os.Geteuid() == 0 {
			return nil
		}
		if failure := os.WriteFile(filepath.Join(tree.Name(), "README.md"), []byte("changed\n"), 0o644); failure == nil {
			t.Error("a step wrote over a laid file")
		}
		if failure := os.WriteFile(filepath.Join(tree.Name(), "added.txt"), []byte("added\n"), 0o644); failure == nil {
			t.Error("a step added a file to the laid tree")
		}
		return nil
	}
	reads := func(stepContext *Context) error {
		tree, failure := stepContext.CandidateTree()
		if failure != nil {
			return failure
		}
		defer tree.Close()
		if content, failure := tree.ReadFile("README.md"); failure != nil || string(content) != "hello\n" {
			t.Errorf("the next step read %q, %v, want the bytes laid", content, failure)
		}
		return nil
	}
	expectScratchRun(t, candidateSteps(t, root, candidate, writes, reads), 0, "Started StepA", "Ended StepA Passed", "Started StepB", "Ended StepB Passed", "End Passed")
}

// TestCandidateTreeReadsNothingThroughALinkOut lays links as links, and a read through the tree's handle of one that
// leads out of the tree, by an absolute target or by climbing, reads nothing outside it, while one inside reads.
func TestCandidateTreeReadsNothingThroughALinkOut(t *testing.T) {
	t.Parallel()
	outside := filepath.Join(t.TempDir(), "secret")
	if failure := os.WriteFile(outside, []byte("secret\n"), 0o644); failure != nil {
		t.Fatal(failure)
	}
	root, _, candidate := candidateCheckout(t, map[string]laidFile{
		"README.md": regular("hello\n"),
		"inside":    symlink("README.md"),
		"absolute":  symlink(outside),
		"climbing":  symlink(strings.Repeat("../", 32) + strings.TrimPrefix(filepath.ToSlash(outside), "/")),
	})
	reads := func(stepContext *Context) error {
		tree, failure := stepContext.CandidateTree()
		if failure != nil {
			return failure
		}
		defer tree.Close()
		if target, failure := tree.Readlink("absolute"); failure != nil || target != outside {
			t.Errorf("the link was laid as %q, %v, want a link to %q", target, failure, outside)
		}
		for _, link := range []string{"absolute", "climbing"} {
			if content, failure := tree.ReadFile(link); failure == nil {
				t.Errorf("reading %s through the tree read %q from outside it", link, content)
			}
		}
		if content, failure := tree.ReadFile("inside"); failure != nil || string(content) != "hello\n" {
			t.Errorf("reading a link inside the tree read %q, %v", content, failure)
		}
		return nil
	}
	expectScratchRun(t, candidateSteps(t, root, candidate, reads), 0, "Started StepA", "Ended StepA Passed", "End Passed")
}

// TestCandidateTreeRefusesPathsItCantLay refuses, exit 2 and naming it, a tree recording a `..` part, and on a disk
// that doesn't tell case apart two paths that differ only in case, naming both; a disk that tells them apart lays
// both. A rooted path or a `.` part can't be recorded in a tree git reads, so isLaidPath is held to them alone.
func TestCandidateTreeRefusesPathsItCantLay(t *testing.T) {
	t.Parallel()
	asks := func(stepContext *Context) error {
		tree, failure := stepContext.CandidateTree()
		if failure != nil {
			return failure
		}
		return tree.Close()
	}
	root, _, candidate := candidateCheckout(t, map[string]laidFile{"README.md": regular("hello\n"), "../escape.txt": regular("out\n")})
	expectLayRefusedSaying(t, candidateSteps(t, root, candidate, asks), `the tree records the path "..", which holds a . or .. part`)

	root, _, candidate = candidateCheckout(t, map[string]laidFile{"README.md": regular("upper\n"), "Readme.md": regular("mixed\n")})
	ran := candidateSteps(t, root, candidate, asks)
	if foldsCase(t) {
		expectLayRefusedSaying(t, ran, "the tree records README.md and Readme.md, which differ only in case")
	} else if ran.exit != 0 {
		t.Errorf("a disk that tells case apart refused the twins, exit %d:\n%s", ran.exit, ran.stderr)
	}

	for _, refused := range []string{"", "/etc/passwd", "a/../b", "./a", "a//b", "a/."} {
		if isLaidPath(refused) {
			t.Errorf("isLaidPath took %q", refused)
		}
	}
	if !isLaidPath("a/b.c/d") {
		t.Error("isLaidPath refused a plain path")
	}
}

// foldsCase says whether the disk the tests' temporary directories are on takes two names that differ only in case
// for one.
func foldsCase(t *testing.T) bool {
	t.Helper()
	directory := t.TempDir()
	if failure := os.WriteFile(filepath.Join(directory, "probe"), nil, 0o644); failure != nil {
		t.Fatal(failure)
	}
	_, failure := os.Stat(filepath.Join(directory, "PROBE"))
	return failure == nil
}

// TestLayTreeHoldsItsBounds refuses a lay past each bound, naming it, with bounds small enough to meet: the files, the
// bytes, a path's length and its depth. A lay inside every bound is laid.
func TestLayTreeHoldsItsBounds(t *testing.T) {
	t.Parallel()
	files := map[string]laidFile{"a.txt": regular("12345"), "deep/er/b.txt": regular("67890")}
	loose := layBounds{files: 10, bytes: 100, pathBytes: 100, depth: 10}
	for _, row := range []struct {
		name   string
		bounds layBounds
		says   string
	}{
		{"Files", layBounds{files: 1, bytes: loose.bytes, pathBytes: loose.pathBytes, depth: loose.depth}, "the tree holds more than 1 files, past the bound a lay holds"},
		{"Bytes", layBounds{files: loose.files, bytes: 9, pathBytes: loose.pathBytes, depth: loose.depth}, "the tree holds more than 9 bytes, past the bound a lay holds"},
		{"PathBytes", layBounds{files: loose.files, bytes: loose.bytes, pathBytes: 8, depth: loose.depth}, "the tree records a path of 13 bytes, past the 8 a lay holds: deep/er/b.txt"},
		{"Depth", layBounds{files: loose.files, bytes: loose.bytes, pathBytes: loose.pathBytes, depth: 1}, "the tree records a path 2 directories deep, past the 1 a lay holds: deep/er/b.txt"},
		{"Within", loose, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, gitDirectory, candidate := candidateCheckout(t, files)
			_, failure := layTree(openedHistory(t, gitDirectory), candidate, filepath.Join(t.TempDir(), "tree"), treeLayOptions{bounds: row.bounds})
			switch {
			case row.says == "" && failure != nil:
				t.Errorf("a lay within its bounds was refused: %v", failure)
			case row.says != "" && (failure == nil || !strings.Contains(failure.Error(), row.says)):
				t.Errorf("the lay answered %v, want a refusal saying %q", failure, row.says)
			}
		})
	}
	if laidTreeBounds != (layBounds{files: 200_000, bytes: 8 << 30, pathBytes: 4096, depth: 128}) {
		t.Errorf("the library's bounds are %+v, and the contract's are 200,000 files, 8 GiB, 4,096-byte paths, 128 deep", laidTreeBounds)
	}
}

// TestCandidateTreeLaysSubmodulesFromTheHistory lays each submodule at the candidate's gitlink from its git directory
// in the history, where git keeps it by its name, and refuses, exit 2 and naming the submodule and the commit, a
// gitlink whose commit the history doesn't hold, and one its .gitmodules names no submodule for.
func TestCandidateTreeLaysSubmodulesFromTheHistory(t *testing.T) {
	t.Parallel()
	gitmodules := regular("[submodule \"library\"]\n\tpath = vendor/library\n")
	reads := func(stepContext *Context) error {
		tree, failure := stepContext.CandidateTree()
		if failure != nil {
			return failure
		}
		defer tree.Close()
		if content, failure := tree.ReadFile("vendor/library/inner.txt"); failure != nil || string(content) != "inner\n" {
			t.Errorf("the submodule's file read %q, %v", content, failure)
		}
		return nil
	}
	root, gitDirectory := laidCheckout(t, "")
	pinned := (&objectLayer{t: t, gitDirectory: filepath.Join(gitDirectory, "modules", "library")}).commit("library: a change", map[string]laidFile{"inner.txt": regular("inner\n")})
	candidate := (&objectLayer{t: t, gitDirectory: gitDirectory}).commit("area: a change", map[string]laidFile{
		".gitmodules": gitmodules, "vendor/library": {mode: gitlinkMode, content: pinned},
	})
	expectScratchRun(t, candidateSteps(t, root, candidate, reads), 0, "Started StepA", "Ended StepA Passed", "End Passed")

	// Once with no git directory for the submodule, and once with one that holds other commits but not the one pinned.
	for _, fetched := range []bool{false, true} {
		root, gitDirectory, candidate = candidateCheckout(t, map[string]laidFile{".gitmodules": gitmodules, "vendor/library": {mode: gitlinkMode, content: pinnedCommit}})
		if fetched {
			(&objectLayer{t: t, gitDirectory: filepath.Join(gitDirectory, "modules", "library")}).commit("library: another change", map[string]laidFile{"inner.txt": regular("other\n")})
		}
		expectLayRefusedSaying(t, candidateSteps(t, root, candidate, reads), "the submodule vendor/library is pinned at "+pinnedCommit+", which the history doesn't hold, so it isn't laid, and nothing is fetched")
	}

	root, _, candidate = candidateCheckout(t, map[string]laidFile{"vendor/library": {mode: gitlinkMode, content: pinnedCommit}})
	expectLayRefusedSaying(t, candidateSteps(t, root, candidate, reads), "the tree pins the submodule vendor/library at "+pinnedCommit+", and its .gitmodules names no submodule there")
}

// TestCandidateTreeRefusesACandidateTheHistoryLacks refuses, exit 2 and naming STEWARD_CANDIDATE, a candidate the
// history doesn't hold.
func TestCandidateTreeRefusesACandidateTheHistoryLacks(t *testing.T) {
	t.Parallel()
	root, _, _ := candidateCheckout(t, map[string]laidFile{"README.md": regular("hello\n")})
	asks := func(stepContext *Context) error {
		_, failure := stepContext.CandidateTree()
		return failure
	}
	absent := strings.Repeat("d4", 20)
	expectLayRefusedSaying(t, candidateSteps(t, root, absent, asks), "STEWARD_CANDIDATE is "+absent+", a commit the checkout's history doesn't hold")
}

// TestCandidateTreeIsLaidOnce lays the candidate's tree once though two steps ask, both reading the one tree, and
// removes it as the run ends; with no candidate, the tree is the checkout, and Candidate says there is none.
func TestCandidateTreeIsLaidOnce(t *testing.T) {
	t.Parallel()
	root, _, candidate := candidateCheckout(t, map[string]laidFile{"README.md": regular("hello\n")})
	directories := []string{}
	asks := func(stepContext *Context) error {
		tree, failure := stepContext.CandidateTree()
		if failure != nil {
			return failure
		}
		directories = append(directories, tree.Name())
		if named, handed := stepContext.Candidate(); !handed || named != candidate {
			t.Errorf("Candidate answered %q, %t, want %s", named, handed, candidate)
		}
		return tree.Close()
	}
	expectScratchRun(t, candidateSteps(t, root, candidate, asks, asks), 0, "Started StepA", "Ended StepA Passed", "Started StepB", "Ended StepB Passed", "End Passed")
	if len(directories) != 2 || directories[0] != directories[1] || directories[0] == root {
		t.Fatalf("two steps were handed %q, want one laid tree", directories)
	}
	if _, failure := os.Lstat(filepath.Dir(directories[0])); !os.IsNotExist(failure) {
		t.Errorf("the laid tree's scratch is still there after the run: %v", failure)
	}

	checkout := ""
	noCandidate := func(stepContext *Context) error {
		if named, handed := stepContext.Candidate(); handed {
			t.Errorf("Candidate answered %q with no STEWARD_CANDIDATE", named)
		}
		tree, failure := stepContext.CandidateTree()
		if failure != nil {
			return failure
		}
		checkout = tree.Name()
		return tree.Close()
	}
	expectScratchRun(t, candidateSteps(t, root, "", noCandidate), 0, "Started StepA", "Ended StepA Passed", "End Passed")
	if checkout != root {
		t.Errorf("with no candidate the tree is %q, want the checkout %q", checkout, root)
	}
}
