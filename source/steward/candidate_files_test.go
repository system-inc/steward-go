package steward

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/system-inc/steward-go/source/report"
)

// candidateFilesCheckout makes a checkout at directory with the machine's own git whose one commit holds nested
// directories, a link, an executable, names that sort one way as a tree's entries and another as paths, and a
// submodule, lib, beside a file, lib.go, whose name sorts after the submodule's as a tree's entry and before its
// files as a path. It answers the commit and what `git ls-files -z --recurse-submodules` lists for it.
func candidateFilesCheckout(t *testing.T, git sealedGit, directory string) (candidate string, listed string) {
	t.Helper()
	write := func(root string, files map[string]string) {
		for path, content := range files {
			place := filepath.Join(root, filepath.FromSlash(path))
			if failure := os.MkdirAll(filepath.Dir(place), 0o755); failure != nil {
				t.Fatal(failure)
			}
			if failure := os.WriteFile(place, []byte(content), 0o644); failure != nil {
				t.Fatal(failure)
			}
		}
	}
	library := filepath.Join(t.TempDir(), "library")
	git.run(git.home, "init", "--quiet", library)
	write(library, map[string]string{"inner.txt": "inner\n", "z/deep.txt": "deep\n"})
	git.run(library, "add", "--all")
	git.run(library, "commit", "--quiet", "--message", "library: a change")

	git.run(git.home, "init", "--quiet", directory)
	write(directory, map[string]string{
		"a.c": "a.c\n", "a/b": "a/b\n", "a-b": "a-b\n", "lib.go": "package lib\n",
		"docs/deep/notes.txt": "notes\n", "tools/run.sh": "#!/bin/sh\necho run\n",
	})
	if failure := os.Chmod(filepath.Join(directory, "tools", "run.sh"), 0o755); failure != nil {
		t.Fatal(failure)
	}
	if failure := os.Symlink("a.c", filepath.Join(directory, "link")); failure != nil {
		t.Fatal(failure)
	}
	// git refuses a submodule from a local path unless the file protocol is allowed, since git 2.38.
	git.run(directory, "-c", "protocol.file.allow=always", "submodule", "--quiet", "add", library, "lib")
	git.run(directory, "add", "--all")
	git.run(directory, "commit", "--quiet", "--message", "area: a change")
	candidate = strings.TrimSpace(git.run(directory, "rev-parse", "HEAD"))
	return candidate, git.run(directory, "ls-files", "-z", "--recurse-submodules")
}

// TestCandidateFilesListWhatGitLists lists the candidate's files in the bytes and order `git ls-files -z
// --recurse-submodules` lists them in the test's own repository, a submodule's under its full path and after the file
// beside it whose name sorts first as a path, and writes that list once a run, NUL after each path, into a read-only
// file beside the copied tree and never inside it, every ask after sharing it.
func TestCandidateFilesListWhatGitLists(t *testing.T) {
	t.Parallel()
	git := newSealedGit(t)
	root := filepath.Join(t.TempDir(), "checkout")
	candidate, listed := candidateFilesCheckout(t, git, root)
	// git lists a submodule's files where its gitlink sorts among the superproject's paths, so a bytewise sort of the
	// paths, which puts lib.go first, lists them otherwise.
	if !strings.Contains(listed, "lib/z/deep.txt\x00lib.go\x00") {
		t.Fatalf("git lists %q, want lib/z/deep.txt before lib.go, the order the test holds the list to", listed)
	}
	manifests := []string{}
	lists := func(stepContext *Context) error {
		files, failure := stepContext.CandidateFiles()
		if failure != nil {
			return failure
		}
		if joined := strings.Join(files, "\x00") + "\x00"; joined != listed {
			t.Errorf("CandidateFiles listed %q, want what git lists, %q", joined, listed)
		}
		tree, failure := stepContext.CandidateTree()
		if failure != nil {
			return failure
		}
		defer tree.Close()
		for range 2 {
			manifest, failure := stepContext.CandidateFilesManifest()
			if failure != nil {
				return failure
			}
			manifests = append(manifests, manifest)
		}
		manifest := manifests[0]
		if content, failure := os.ReadFile(manifest); failure != nil || string(content) != listed {
			t.Errorf("the manifest holds %q, %v, want what git lists, %q", content, failure, listed)
		}
		if information, failure := os.Lstat(manifest); failure != nil || information.Mode() != 0o444 {
			t.Errorf("the manifest is %v, %v, want a read-only file", information.Mode(), failure)
		}
		if !filepath.IsAbs(manifest) || filepath.Dir(manifest) != filepath.Dir(tree.Name()) || liesWithin(manifest, tree.Name()) {
			t.Errorf("the manifest is %s, want it beside the copied tree %s and never inside it", manifest, tree.Name())
		}
		beside, failure := os.ReadDir(filepath.Dir(manifest))
		if failure != nil {
			return failure
		}
		names := []string{}
		for _, entry := range beside {
			names = append(names, entry.Name())
		}
		if !slices.Equal(names, []string{candidateTreeName, candidateFilesName}) {
			t.Errorf("the run's scratch holds %q, want the copied tree and one manifest", names)
		}
		return nil
	}
	asksAgain := func(stepContext *Context) error {
		manifest, failure := stepContext.CandidateFilesManifest()
		manifests = append(manifests, manifest)
		return failure
	}
	expectScratchRun(t, candidateSteps(t, root, candidate, lists, asksAgain), 0, "Started StepA", "Ended StepA Passed", "Started StepB", "Ended StepB Passed", "End Passed")
	if len(manifests) != 3 || manifests[1] != manifests[0] || manifests[2] != manifests[0] {
		t.Errorf("three asks were answered %q, want one manifest", manifests)
	}
}

// TestCandidateFilesOrderATreeWrittenOutOfOrder lists the files of a tree written with its entries out of git's order
// as git's index holds a checkout of it: bytewise, with a submodule's files where its gitlink sorts, though the copy
// walks them in the order the tree wrote them.
func TestCandidateFilesOrderATreeWrittenOutOfOrder(t *testing.T) {
	t.Parallel()
	root, gitDirectory := writeCheckout(t, "")
	writer := &objectWriter{t: t, gitDirectory: gitDirectory}
	pinned := writer.commit("library: a change", map[string]committedFile{"inner.txt": regular("inner\n")})
	blob := writeLoose(t, gitDirectory, objectBlob, []byte("file\n"))
	// Each entry's text alone, joined in the order written, so the tree holds them out of git's order.
	tree := writeLoose(t, gitDirectory, objectTree, slices.Concat(
		treeText(gitTreeEntry{mode: copiedFileMode, name: "z.txt", object: blob}),
		treeText(gitTreeEntry{mode: copiedFileMode, name: "lib.go", object: blob}),
		treeText(gitTreeEntry{mode: gitlinkMode, name: "lib", object: pinned}),
	))
	candidate := writeLoose(t, gitDirectory, objectCommit, commitOn(tree, "area: a change"))
	lists := func(stepContext *Context) error {
		files, failure := stepContext.CandidateFiles()
		if failure != nil {
			return failure
		}
		if want := []string{"lib/inner.txt", "lib.go", "z.txt"}; !slices.Equal(files, want) {
			t.Errorf("CandidateFiles listed %q, want %q", files, want)
		}
		return nil
	}
	expectScratchRun(t, candidateSteps(t, root, candidate, lists), 0, "Started StepA", "Ended StepA Passed", "End Passed")
}

// TestCandidateFilesManifestIsSaidNowhere takes the manifest's path out of the report and of standard error, though a
// step names it in a Failure and a tool says it, so each reads the file's name alone.
func TestCandidateFilesManifestIsSaidNowhere(t *testing.T) {
	t.Parallel()
	root, _, candidate := candidateCheckout(t, map[string]committedFile{"README.md": regular("hello\n")})
	// echo says its arguments on standard error, as a tool reading the manifest might name it.
	echo := ToolRunner{
		Find: func(name string) (string, error) { return "/fake/bin/" + name, nil },
		Run: func(_ context.Context, command ToolCommand) (ToolExit, error) {
			_, failure := io.WriteString(command.StandardError, strings.Join(command.Arguments, " ")+"\n")
			return ToolExit{}, failure
		},
	}
	manifest := ""
	names := func(stepContext *Context) error {
		named, failure := stepContext.CandidateFilesManifest()
		if failure != nil {
			return failure
		}
		manifest = named
		result, failure := stepContext.RunTool(Tool{Name: "echo", Arguments: []string{"reading", manifest}})
		if failure != nil {
			return failure
		}
		return stepContext.Fail(report.Failure{Message: "the list at " + manifest + " is short", Lines: result.Lines()})
	}
	// The report is written as plain lines to a file of the test's own, so its text is read as written.
	reportFile := filepath.Join(t.TempDir(), "report.txt")
	var standardOutput, standardError bytes.Buffer
	exit := Run(Project{Name: "example", Verify: &Command{Steps: []Step{{Name: "StepA", Phase: report.PhaseTest, Run: names}}}}, []string{"verify", "--report", reportFile}, Environment{
		StandardOutput:     &standardOutput,
		StandardError:      &standardError,
		Variables:          map[string]string{VariableCandidate: candidate},
		WorkingDirectory:   root,
		Now:                func() time.Time { return time.Date(2026, time.December, 5, 12, 0, 0, 0, time.UTC) },
		Tools:              echo,
		TemporaryDirectory: t.TempDir(),
	})
	if exit != 1 || manifest == "" {
		t.Fatalf("exit %d with the manifest %q, want the step failed naming it\n%s", exit, manifest, standardError.String())
	}
	written, failure := os.ReadFile(reportFile)
	if failure != nil {
		t.Fatal(failure)
	}
	scratch := rootsOf(filepath.Dir(manifest))
	for _, said := range []struct{ where, text string }{{"the report", string(written)}, {"standard error", standardError.String()}} {
		for _, spelling := range scratch {
			if strings.Contains(said.text, spelling) {
				t.Errorf("%s names the run's scratch %s:\n%s", said.where, spelling, said.text)
			}
		}
		for _, want := range []string{"the list at candidate-files is short", "reading candidate-files"} {
			if !strings.Contains(said.text, want) {
				t.Errorf("%s doesn't say %q:\n%s", said.where, want, said.text)
			}
		}
	}
}

// TestCandidateFilesAnswerTheCheckoutWithoutACandidate answers ErrCandidateIsCheckout from both asks when
// STEWARD_CANDIDATE is unset, holding nothing back, so a step that goes on passes; a candidate that can't be copied
// answers the refusal CandidateTree would, and ends the run refused though the step goes on.
func TestCandidateFilesAnswerTheCheckoutWithoutACandidate(t *testing.T) {
	t.Parallel()
	root, _, _ := candidateCheckout(t, map[string]committedFile{"README.md": regular("hello\n")})
	asks := func(stepContext *Context) error {
		if files, failure := stepContext.CandidateFiles(); !errors.Is(failure, ErrCandidateIsCheckout) || files != nil {
			t.Errorf("CandidateFiles answered %q, %v, want ErrCandidateIsCheckout", files, failure)
		}
		if manifest, failure := stepContext.CandidateFilesManifest(); !errors.Is(failure, ErrCandidateIsCheckout) || manifest != "" {
			t.Errorf("CandidateFilesManifest answered %q, %v, want ErrCandidateIsCheckout", manifest, failure)
		}
		return nil
	}
	expectScratchRun(t, candidateSteps(t, root, "", asks), 0, "Started StepA", "Ended StepA Passed", "End Passed")

	caught := func(stepContext *Context) error {
		if _, failure := stepContext.CandidateFiles(); failure == nil || errors.Is(failure, ErrCandidateIsCheckout) {
			t.Errorf("a candidate that can't be copied listed its files: %v", failure)
		}
		if _, failure := stepContext.CandidateFilesManifest(); failure == nil || errors.Is(failure, ErrCandidateIsCheckout) {
			t.Errorf("a candidate that can't be copied wrote its manifest: %v", failure)
		}
		return nil
	}
	absent := strings.Repeat("d4", 20)
	ran := candidateSteps(t, root, absent, caught)
	expectCopyRefusedSaying(t, ran, "refused by StepA: STEWARD_CANDIDATE is "+absent)
	expectScratchRun(t, ran, 2, "Started StepA", "Ended StepA Skipped", "End Refused")
}
