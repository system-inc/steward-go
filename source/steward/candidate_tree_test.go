package steward

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/system-inc/steward-go/source/report"
)

// candidateCheckout is a checkout whose history holds a commit of files, the candidate, and answers its root, its git
// directory, and the candidate.
func candidateCheckout(t *testing.T, files map[string]committedFile) (root string, gitDirectory string, candidate string) {
	t.Helper()
	root, gitDirectory = writeCheckout(t, "")
	candidate = (&objectWriter{t: t, gitDirectory: gitDirectory}).commit("area: a change", files)
	return root, gitDirectory, candidate
}

// candidateSteps runs verify of a project whose steps are runs, in order, each named by its place, in the checkout at
// root, judging candidate when it isn't empty, with the run's scratch in a temporary directory of the test's own.
func candidateSteps(t *testing.T, root string, candidate string, runs ...func(stepContext *Context) error) scratchRun {
	t.Helper()
	return candidateStepsIn(t, root, candidate, t.TempDir(), runs...)
}

// candidateStepsIn is candidateSteps with the run's scratch made in temporary.
func candidateStepsIn(t *testing.T, root string, candidate string, temporary string, runs ...func(stepContext *Context) error) scratchRun {
	t.Helper()
	variables := map[string]string{}
	if candidate != "" {
		variables[VariableCandidate] = candidate
	}
	steps := []Step{}
	for index, run := range runs {
		steps = append(steps, Step{Name: "Step" + string(rune('A'+index)), Phase: report.PhaseTest, Run: run})
	}
	return runVerifyStepIn(t, "verify", root, variables, ToolRunner{}, temporary, Project{Name: "example", Verify: &Command{Steps: steps}})
}

// expectCopyRefusedSaying holds a run to exit 2, its standard error saying each of words.
func expectCopyRefusedSaying(t *testing.T, ran scratchRun, words ...string) {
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

// TestCandidateTreeIsReadOnly copies the candidate's tree with no file or directory writable, so a step that writes
// into it is refused, and the next step reads the bytes copied.
func TestCandidateTreeIsReadOnly(t *testing.T) {
	t.Parallel()
	root, _, candidate := candidateCheckout(t, map[string]committedFile{"README.md": regular("hello\n"), "tools/run.sh": executable("#!/bin/sh\n")})
	writes := func(stepContext *Context) error {
		tree, failure := stepContext.CandidateTree()
		if failure != nil {
			return failure
		}
		defer tree.Close()
		for name, want := range map[string]fs.FileMode{".": 0o555, "README.md": 0o444, "tools": 0o555, "tools/run.sh": 0o555} {
			information, failure := tree.Lstat(name)
			if failure != nil || information.Mode().Perm() != want {
				t.Errorf("%s is copied %v, %v, want %v", name, information.Mode().Perm(), failure, want)
			}
		}
		// The run's account may write anything when it is the superuser, which permissions don't hold back.
		if os.Geteuid() == 0 {
			return nil
		}
		if failure := os.WriteFile(filepath.Join(tree.Name(), "README.md"), []byte("changed\n"), 0o644); failure == nil {
			t.Error("a step wrote over a copied file")
		}
		if failure := os.WriteFile(filepath.Join(tree.Name(), "added.txt"), []byte("added\n"), 0o644); failure == nil {
			t.Error("a step added a file to the copied tree")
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
			t.Errorf("the next step read %q, %v, want the bytes copied", content, failure)
		}
		return nil
	}
	expectScratchRun(t, candidateSteps(t, root, candidate, writes, reads), 0, "Started StepA", "Ended StepA Passed", "Started StepB", "Ended StepB Passed", "End Passed")
}

// TestCandidateTreeReadsNothingThroughALinkOut copies links as links, and a read through the tree's handle of one that
// leads out of the tree, by an absolute target or by climbing, reads nothing outside it, while one inside reads.
func TestCandidateTreeReadsNothingThroughALinkOut(t *testing.T) {
	t.Parallel()
	outside := filepath.Join(t.TempDir(), "secret")
	if failure := os.WriteFile(outside, []byte("secret\n"), 0o644); failure != nil {
		t.Fatal(failure)
	}
	root, _, candidate := candidateCheckout(t, map[string]committedFile{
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
			t.Errorf("the link was copied as %q, %v, want a link to %q", target, failure, outside)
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

// TestCandidateTreeRefusesPathsItCantCopy refuses, exit 2 and naming it, a tree recording a `..` part or `.git`, and on
// a disk that doesn't tell case apart two paths that differ only in case, naming both; a disk that tells them apart
// copies both. A rooted name, one holding a slash and one that isn't UTF-8 can't reach a copy through a tree parseTree
// reads, so checkCopiedName is held to them alone.
func TestCandidateTreeRefusesPathsItCantCopy(t *testing.T) {
	t.Parallel()
	asks := func(stepContext *Context) error {
		tree, failure := stepContext.CandidateTree()
		if failure != nil {
			return failure
		}
		return tree.Close()
	}
	root, _, candidate := candidateCheckout(t, map[string]committedFile{"README.md": regular("hello\n"), "../escape.txt": regular("out\n")})
	expectCopyRefusedSaying(t, candidateSteps(t, root, candidate, asks), `the path ".." has a .. part, which would reach out of the tree`)
	root, _, candidate = candidateCheckout(t, map[string]committedFile{"README.md": regular("hello\n"), "vendor/.Git/config": regular("[core]\n")})
	expectCopyRefusedSaying(t, candidateSteps(t, root, candidate, asks), `the path "vendor/.Git" names .git, which git itself never checks out`)

	root, _, candidate = candidateCheckout(t, map[string]committedFile{"README.md": regular("upper\n"), "Readme.md": regular("mixed\n")})
	ran := candidateSteps(t, root, candidate, asks)
	if foldsCase(t) {
		expectCopyRefusedSaying(t, ran, "the tree records README.md and Readme.md, which differ only in case")
	} else if ran.exit != 0 {
		t.Errorf("a disk that tells case apart refused the twins, exit %d:\n%s", ran.exit, ran.stderr)
	}

	for name, says := range map[string]string{
		"":         "an entry with no name",
		"/etc":     "is absolute",
		"..":       "has a .. part",
		".":        "isn't one part of a path",
		"a/b":      "isn't one part of a path",
		".GIT":     "names .git",
		"\xffname": "isn't UTF-8",
	} {
		if failure := checkCopiedName(name, name, ""); failure == nil || !strings.Contains(failure.Error(), says) {
			t.Errorf("checkCopiedName(%q) answered %v, want %q", name, failure, says)
		}
	}
	if failure := checkCopiedName("b.c", "a/b.c", "a"); failure != nil {
		t.Errorf("checkCopiedName refused a plain name: %v", failure)
	}
}

// TestCopyTreeRefusesWhatGitNeverWrites refuses a mode git never writes, naming it, and a tree naming one entry twice,
// which parseTree refuses as it reads it, and copies the mode git once wrote for a file its group could write as a
// file.
func TestCopyTreeRefusesWhatGitNeverWrites(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		entries func(blob string) []gitTreeEntry
		says    string
	}{
		{"ModeNeverWritten", func(blob string) []gitTreeEntry { return []gitTreeEntry{{mode: "100600", name: "a.txt", object: blob}} }, "the path a.txt has the mode 100600, which git never writes"},
		{"NameTwice", func(blob string) []gitTreeEntry {
			return []gitTreeEntry{{mode: "100644", name: "a.txt", object: blob}, {mode: "100644", name: "a.txt", object: blob}}
		}, `names "a.txt" twice`},
		{"GroupWritable", func(blob string) []gitTreeEntry { return []gitTreeEntry{{mode: "100664", name: "a.txt", object: blob}} }, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, gitDirectory := writeCheckout(t, "")
			blob := writeLoose(t, gitDirectory, objectBlob, []byte("a\n"))
			// treeText sorts its entries and keeps a name given twice, as a tree git would refuse holds it.
			tree := writeLoose(t, gitDirectory, objectTree, treeText(row.entries(blob)...))
			commit := writeLoose(t, gitDirectory, objectCommit, commitOn(tree, "area: a change"))
			_, failure := copyTree(gitDirectory, commit, filepath.Join(t.TempDir(), "tree"), treeCopyOptions{bounds: copiedTreeBounds})
			switch {
			case row.says == "" && failure != nil:
				t.Errorf("the copy refused a file of mode 100664: %v", failure)
			case row.says != "" && (failure == nil || !strings.Contains(failure.Error(), row.says)):
				t.Errorf("the copy answered %v, want a refusal saying %q", failure, row.says)
			}
		})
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

// TestCopyTreeHoldsItsBounds refuses a copy past each bound, naming it, with bounds small enough to meet: the files,
// the bytes, a path's length and its depth. A tree inside every bound is copied.
func TestCopyTreeHoldsItsBounds(t *testing.T) {
	t.Parallel()
	files := map[string]committedFile{"a.txt": regular("12345"), "deep/er/b.txt": regular("67890")}
	loose := copyBounds{files: 10, bytes: 100, pathBytes: 100, depth: 10}
	for _, row := range []struct {
		name   string
		bounds copyBounds
		says   string
	}{
		// The tree holds a.txt, deep, deep/er and deep/er/b.txt, each counting one.
		{"Files", copyBounds{files: 3, bytes: loose.bytes, pathBytes: loose.pathBytes, depth: loose.depth}, "the tree holds more than 3 files, the bound a copy holds, at deep/er/b.txt"},
		{"Bytes", copyBounds{files: loose.files, bytes: 9, pathBytes: loose.pathBytes, depth: loose.depth}, "the tree's files take more than 9 bytes, the bound a copy holds, at deep/er/b.txt"},
		{"PathBytes", copyBounds{files: loose.files, bytes: loose.bytes, pathBytes: 8, depth: loose.depth}, "the path deep/er/b.txt takes 13 bytes, past the 8 a path may take"},
		{"Depth", copyBounds{files: loose.files, bytes: loose.bytes, pathBytes: loose.pathBytes, depth: 1}, "the directory deep/er is 2 directories deep, past the 1 a copy holds"},
		{"Within", loose, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, gitDirectory, candidate := candidateCheckout(t, files)
			_, failure := copyTree(gitDirectory, candidate, filepath.Join(t.TempDir(), "tree"), treeCopyOptions{bounds: row.bounds})
			switch {
			case row.says == "" && failure != nil:
				t.Errorf("a copy within its bounds was refused: %v", failure)
			case row.says != "" && (failure == nil || !strings.Contains(failure.Error(), row.says)):
				t.Errorf("the copy answered %v, want a refusal saying %q", failure, row.says)
			}
		})
	}
	if copiedTreeBounds != (copyBounds{files: 200_000, bytes: 8 << 30, pathBytes: 4096, depth: 128}) {
		t.Errorf("the library's bounds are %+v, and the contract's are 200,000 files, 8 GiB, 4,096-byte paths, 128 deep", copiedTreeBounds)
	}
}

// writeSubmoduleRepository writes a repository at gitDirectory as git keeps a submodule's under modules: its objects, a
// commit of files, and a HEAD naming it. It answers the commit.
func writeSubmoduleRepository(t *testing.T, gitDirectory string, files map[string]committedFile) string {
	t.Helper()
	commit := (&objectWriter{t: t, gitDirectory: gitDirectory}).commit("library: a change", files)
	if failure := os.WriteFile(filepath.Join(gitDirectory, "HEAD"), []byte(commit+"\n"), 0o644); failure != nil {
		t.Fatal(failure)
	}
	return commit
}

// TestCandidateTreeCopiesSubmodulesFromTheHistory copies each submodule at the candidate's gitlink from objects the
// history already holds: its own store, or a repository under its modules directory, a nested one under its parent's
// own modules, found by looking, never by the names .gitmodules gives, which the candidate wrote, a linked worktree's
// under its own git directory. A gitlink whose commit no store holds is refused, exit 2 and naming the submodule and
// the commit, and never fetched.
func TestCandidateTreeCopiesSubmodulesFromTheHistory(t *testing.T) {
	t.Parallel()
	reads := func(path string, want string) func(stepContext *Context) error {
		return func(stepContext *Context) error {
			tree, failure := stepContext.CandidateTree()
			if failure != nil {
				return failure
			}
			defer tree.Close()
			if content, failure := tree.ReadFile(path); failure != nil || string(content) != want {
				t.Errorf("%s read %q, %v, want %q", path, content, failure, want)
			}
			return nil
		}
	}
	// A submodule kept under a name .gitmodules doesn't give it, holding a nested submodule under its own modules.
	root, gitDirectory := writeCheckout(t, "")
	library := filepath.Join(gitDirectory, "modules", "kept-elsewhere")
	nested := writeSubmoduleRepository(t, filepath.Join(library, "modules", "nested"), map[string]committedFile{"deep.txt": regular("deep\n")})
	pinned := writeSubmoduleRepository(t, library, map[string]committedFile{"inner.txt": regular("inner\n"), "nested": {mode: gitlinkMode, content: nested}})
	candidate := (&objectWriter{t: t, gitDirectory: gitDirectory}).commit("area: a change", map[string]committedFile{
		".gitmodules": regular("[submodule \"library\"]\n\tpath = vendor/library\n"), "vendor/library": {mode: gitlinkMode, content: pinned},
	})
	expectScratchRun(t, candidateSteps(t, root, candidate, reads("vendor/library/inner.txt", "inner\n"), reads("vendor/library/nested/deep.txt", "deep\n")), 0,
		"Started StepA", "Ended StepA Passed", "Started StepB", "Ended StepB Passed", "End Passed")

	// A submodule whose commit the history's own store holds, as a runner that fetched every object into one has.
	root, gitDirectory = writeCheckout(t, "")
	writer := &objectWriter{t: t, gitDirectory: gitDirectory}
	pinned = writer.commit("library: a change", map[string]committedFile{"inner.txt": regular("own\n")})
	candidate = writer.commit("area: a change", map[string]committedFile{"vendor/library": {mode: gitlinkMode, content: pinned}})
	expectScratchRun(t, candidateSteps(t, root, candidate, reads("vendor/library/inner.txt", "own\n")), 0, "Started StepA", "Ended StepA Passed", "End Passed")

	// A linked worktree's checkout keeps its submodules under its own git directory, its objects in the common one.
	root = t.TempDir()
	common := filepath.Join(t.TempDir(), "common")
	worktree := filepath.Join(common, "worktrees", "linked")
	for _, file := range []struct{ path, content string }{
		{filepath.Join(root, ".git"), "gitdir: " + worktree + "\n"},
		{filepath.Join(worktree, "commondir"), "../..\n"},
	} {
		if failure := os.MkdirAll(filepath.Dir(file.path), 0o755); failure != nil {
			t.Fatal(failure)
		}
		if failure := os.WriteFile(file.path, []byte(file.content), 0o644); failure != nil {
			t.Fatal(failure)
		}
	}
	pinned = writeSubmoduleRepository(t, filepath.Join(worktree, "modules", "library"), map[string]committedFile{"inner.txt": regular("linked\n")})
	candidate = (&objectWriter{t: t, gitDirectory: common}).commit("area: a change", map[string]committedFile{"vendor/library": {mode: gitlinkMode, content: pinned}})
	expectScratchRun(t, candidateSteps(t, root, candidate, reads("vendor/library/inner.txt", "linked\n")), 0, "Started StepA", "Ended StepA Passed", "End Passed")

	// Once with no repository for the submodule, and once with one that holds other commits but not the one pinned.
	for _, fetched := range []bool{false, true} {
		root, gitDirectory, candidate = candidateCheckout(t, map[string]committedFile{"vendor/library": {mode: gitlinkMode, content: pinnedCommit}})
		if fetched {
			writeSubmoduleRepository(t, filepath.Join(gitDirectory, "modules", "library"), map[string]committedFile{"inner.txt": regular("other\n")})
		}
		expectCopyRefusedSaying(t, candidateSteps(t, root, candidate, reads("vendor/library/inner.txt", "")),
			"the submodule vendor/library pins the commit "+pinnedCommit+", which the history doesn't hold, and a copy never fetches it")
	}
}

// TestCandidateTreeRefusesACandidateTheHistoryLacks refuses, exit 2 and naming STEWARD_CANDIDATE, a candidate the
// history doesn't hold.
func TestCandidateTreeRefusesACandidateTheHistoryLacks(t *testing.T) {
	t.Parallel()
	root, _, _ := candidateCheckout(t, map[string]committedFile{"README.md": regular("hello\n")})
	asks := func(stepContext *Context) error {
		_, failure := stepContext.CandidateTree()
		return failure
	}
	absent := strings.Repeat("d4", 20)
	expectCopyRefusedSaying(t, candidateSteps(t, root, absent, asks), "STEWARD_CANDIDATE is "+absent+", a commit the checkout's history doesn't hold")
}

// TestCandidateTreeIsCopiedOnce copies the candidate's tree once though two steps ask, both reading the one tree, and
// removes it as the run ends; with no candidate, the tree is the checkout, and Candidate says there is none.
func TestCandidateTreeIsCopiedOnce(t *testing.T) {
	t.Parallel()
	root, _, candidate := candidateCheckout(t, map[string]committedFile{"README.md": regular("hello\n")})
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
		t.Fatalf("two steps were handed %q, want one copied tree", directories)
	}
	if _, failure := os.Lstat(filepath.Dir(directories[0])); !os.IsNotExist(failure) {
		t.Errorf("the copied tree's scratch is still there after the run: %v", failure)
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

// TestCandidateTreeEndsTheRunItCouldntCopy ends the run refused (2) when the tree can't be copied, even when the step
// goes on without returning the refusal, and held (75) when the machine can't make the run's scratch; a run handed no
// temporary directory, or one inside the checkout, is refused, since the tree is copied outside the checkout.
func TestCandidateTreeEndsTheRunItCouldntCopy(t *testing.T) {
	t.Parallel()
	caught := func(stepContext *Context) error {
		if _, failure := stepContext.CandidateTree(); failure == nil {
			t.Error("a tree that can't be copied opened")
		}
		return nil
	}
	root, _, _ := candidateCheckout(t, map[string]committedFile{"README.md": regular("hello\n")})
	absent := strings.Repeat("d4", 20)
	ran := candidateSteps(t, root, absent, caught)
	expectCopyRefusedSaying(t, ran, "refused by StepA: STEWARD_CANDIDATE is "+absent)
	expectScratchRun(t, ran, 2, "Started StepA", "Ended StepA Skipped", "End Refused")

	root, _, candidate := candidateCheckout(t, map[string]committedFile{"README.md": regular("hello\n")})
	expectCopyRefusedSaying(t, candidateStepsIn(t, root, candidate, "", caught), "this steward was handed no temporary directory")
	expectCopyRefusedSaying(t, candidateStepsIn(t, root, candidate, root, caught), "the temporary directory lies inside the project's root")

	// The superuser writes a directory whatever its mode, so the scratch can't be kept from it this way.
	if os.Geteuid() == 0 {
		return
	}
	unwritable := t.TempDir()
	if failure := os.Chmod(unwritable, 0o555); failure != nil {
		t.Fatal(failure)
	}
	t.Cleanup(func() { _ = os.Chmod(unwritable, 0o755) })
	ran = candidateStepsIn(t, root, candidate, unwritable, caught)
	if ran.exit != 75 || !strings.Contains(ran.stderr, "not now, said StepA: the run's scratch can't be made") {
		t.Errorf("a scratch the machine can't make exited %d:\n%s", ran.exit, ran.stderr)
	}
}

// TestCandidateIsTheCheckoutsHeadWithoutOne answers the checkout's HEAD as the candidate when STEWARD_CANDIDATE is
// unset, while the tree to judge stays the checkout itself.
func TestCandidateIsTheCheckoutsHeadWithoutOne(t *testing.T) {
	t.Parallel()
	root, gitDirectory, candidate := candidateCheckout(t, map[string]committedFile{"README.md": regular("hello\n")})
	if failure := os.WriteFile(filepath.Join(gitDirectory, "HEAD"), []byte(candidate+"\n"), 0o644); failure != nil {
		t.Fatal(failure)
	}
	asks := func(stepContext *Context) error {
		if named, handed := stepContext.Candidate(); !handed || named != candidate {
			t.Errorf("Candidate answered %q, %t, want the checkout's HEAD %s", named, handed, candidate)
		}
		tree, failure := stepContext.CandidateTree()
		if failure != nil {
			return failure
		}
		if tree.Name() != root {
			t.Errorf("the tree is %q, want the checkout %q", tree.Name(), root)
		}
		return tree.Close()
	}
	expectScratchRun(t, candidateSteps(t, root, "", asks), 0, "Started StepA", "Ended StepA Passed", "End Passed")
}
