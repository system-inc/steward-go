package steward

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/system-inc/steward-go/source/report"
)

// Holds step verdicts to a tree whose files a runner laid with no repository beside them (tree_files.go), as Nexus's
// source/steward/commands/tests/StewardCommandLaidTrees.Test.ts holds its kit: a submodule, or the whole tree, laid as
// plain files is listed through the history the runner names, so a change in it runs the step again and the same tree
// replays; a submodule not laid is keyed by its pin; and files no history can list keep nothing. Each case runs verify on
// a real tree, listed by the machine's own git, sealed from its setup.

// What each repository of the cases' tree holds: the root, `child` in it, and `inner` in child.
var (
	laidRootFiles  = map[string]string{"go.mod": "module example.com/example\n\ngo 1.27\n\ntool example.com/example/steward\n", "steward/main.go": "package main\n\nfunc main() {}\n", "source/a.go": "package source\n"}
	laidChildFiles = map[string]string{".gitignore": "build/\n", "code.go": "package child\n"}
	laidInnerFiles = map[string]string{"deep.go": "package inner\n"}
)

// laidCase is one case's git, the variables the steward's own git runs with, and its store.
type laidCase struct {
	t         *testing.T
	git       sealedGit
	variables map[string]string
	store     string
	runs      int
}

func newLaidCase(t *testing.T) *laidCase {
	t.Helper()
	git := newSealedGit(t)
	return &laidCase{t: t, git: git, variables: sealedVariables(git), store: t.TempDir()}
}

// commitAll commits what directory holds, making it a repository first where it is none, and answers the commit.
func (laid *laidCase) commitAll(directory string) string {
	laid.t.Helper()
	laid.git.run(directory, "init", "--quiet")
	laid.git.run(directory, "add", "--all")
	laid.git.run(directory, "commit", "--quiet", "--message", "files")
	return strings.TrimSpace(laid.git.run(directory, "rev-parse", "HEAD"))
}

// addSubmodule checks the repository at from out as a submodule of the one at directory, its own repository in modules
// under gitDirectory, and its path in .gitmodules, as `git submodule add` does.
func (laid *laidCase) addSubmodule(directory string, gitDirectory string, from string, place string) {
	laid.t.Helper()
	repository := filepath.Join(gitDirectory, "modules", filepath.FromSlash(place))
	if failure := os.MkdirAll(filepath.Dir(repository), 0o755); failure != nil {
		laid.t.Fatal(failure)
	}
	laid.git.run(directory, "clone", "--quiet", "--separate-git-dir", repository, from, place)
	writeFiles(laid.t, directory, map[string]string{".gitmodules": fmt.Sprintf("[submodule %q]\n\tpath = %s\n\turl = ../%s\n", place, place, filepath.Base(place))})
}

// history is a checkout of the cases' tree, its submodules' repositories in its own modules, and the commit it holds.
func (laid *laidCase) history() (directory string, commit string) {
	laid.t.Helper()
	inner, child, directory := laid.t.TempDir(), laid.t.TempDir(), laid.t.TempDir()
	writeFiles(laid.t, inner, laidInnerFiles)
	laid.commitAll(inner)
	writeFiles(laid.t, child, laidChildFiles)
	laid.git.run(child, "init", "--quiet")
	laid.addSubmodule(child, filepath.Join(child, ".git"), inner, "inner")
	laid.commitAll(child)
	writeFiles(laid.t, directory, laidRootFiles)
	laid.git.run(directory, "init", "--quiet")
	laid.addSubmodule(directory, filepath.Join(directory, ".git"), child, "libraries/child")
	// The clone left the inner folder empty, for its own checkout.
	laid.addSubmodule(filepath.Join(directory, "libraries", "child"), filepath.Join(directory, ".git", "modules", "libraries", "child"), inner, "inner")
	return directory, laid.commitAll(directory)
}

// layPlain lays the history's tree in a new directory as plain files, no `.git` anywhere in it.
func (laid *laidCase) layPlain(history string) string {
	laid.t.Helper()
	root := laid.t.TempDir()
	failure := filepath.WalkDir(history, func(walked string, entry fs.DirEntry, failure error) error {
		if failure != nil {
			return failure
		}
		if entry.Name() == ".git" {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		relative, failure := filepath.Rel(history, walked)
		if failure != nil || entry.IsDir() {
			return failure
		}
		content, failure := os.ReadFile(walked)
		writeFiles(laid.t, root, map[string]string{filepath.ToSlash(relative): string(content)})
		return failure
	})
	if failure != nil {
		laid.t.Fatal(failure)
	}
	return root
}

// layBeneathRepository lays the history's tree with the root a repository at commit and each submodule plain files.
func (laid *laidCase) layBeneathRepository(history string, commit string) string {
	laid.t.Helper()
	root := laid.layPlain(history)
	laid.git.run(root, "init", "--quiet")
	laid.git.run(root, "fetch", "--quiet", history, commit)
	laid.git.run(root, "update-ref", "HEAD", commit)
	laid.git.run(root, "reset", "--quiet")
	return root
}

// verify runs a verify of one step that reads every file of the tree at root, with the history named when it isn't
// empty, and answers how the step ended and what the run said.
func (laid *laidCase) verify(root string, history string, commit string) (report.StepOutcome, string) {
	laid.t.Helper()
	return laid.verifyStep(root, history, commit, StepReads{Files: []string{"**"}}, nil)
}

func (laid *laidCase) verifyStep(root string, history string, commit string, reads StepReads, does func(*Context) error) (report.StepOutcome, string) {
	laid.t.Helper()
	variables := map[string]string{VariableRunReason: "Local", VariableVerdictsDirectory: laid.store}
	for name, value := range laid.variables {
		variables[name] = value
	}
	if history != "" {
		variables[VariableGitRepository], variables[VariableBaseCommit] = history, commit
	}
	if does == nil {
		does = func(*Context) error { return nil }
	}
	start := time.Date(2026, time.December, 22, 12, laid.runs, 0, 0, time.UTC)
	laid.runs++
	module := "."
	var standardOutput, standardError bytes.Buffer
	temporary := laid.t.TempDir()
	exit := Run(Project{Name: "example", Verify: &Command{Steps: []Step{{Name: "Lint", Phase: report.PhaseCheck, Reads: &reads, Run: does}}}}, []string{"verify", "--report", "Log"}, Environment{
		StandardOutput: &standardOutput, StandardError: &standardError, Variables: variables, WorkingDirectory: root,
		Now: func() time.Time { return start }, TemporaryDirectory: temporary,
		StepVerdicts: StepVerdictKeeper{Read: func(bounded context.Context, root string, variables map[string]string, history TreeHistory) (StepVerdictSources, error) {
			files, failure := listTreeFiles(bounded, root, variables, history)
			return StepVerdictSources{
				TreeFiles: files, ListFiles: func(bounded context.Context) (TreeFiles, error) {
					return listTreeFiles(bounded, root, variables, history)
				},
				StoreRoot: laid.store, StoreIgnored: true, Tree: treeAgainstHead(bounded, root, variables, history), Roots: []string{root}, Release: "25.2.0",
				GoEnvironment: map[string]string{"GOVERSION": "go1.27.4", "GOOS": "darwin", "GOARCH": "arm64", "CGO_ENABLED": "0"},
				Packages:      []GoPackage{{Directory: "steward", Module: &module, Files: []string{"main.go"}}},
			}, failure
		}},
	})
	if left, failure := os.ReadDir(temporary); failure != nil || len(left) != 0 {
		laid.t.Errorf("the run left %v in its scratch: %v", left, failure)
	}
	read, failure := report.ReadLog(strings.NewReader(standardOutput.String()), report.ReadOptions{Exit: &exit})
	if failure != nil || read.Kind != report.ResultRead || exit != 0 {
		laid.t.Fatalf("exit %d, and the report reads %v %v\n%s", exit, failure, read.Refusal, standardError.String())
	}
	for _, object := range read.Objects {
		if ended, isEnded := object.Object.(report.StepEnded); isEnded {
			return ended.Outcome, standardOutput.String()
		}
	}
	laid.t.Fatal("the report ends no step")
	return "", ""
}

// expectLaid holds a verify of root to ending its step so.
func (laid *laidCase) expect(why string, root string, history string, commit string, want report.StepOutcome) {
	laid.t.Helper()
	if outcome, said := laid.verify(root, history, commit); outcome != want {
		laid.t.Errorf("%s: the step ended %s, want %s\n%s", why, outcome, want, said)
	}
}

// kept are the files of the case's store that hold a verdict.
func (laid *laidCase) kept() []string {
	laid.t.Helper()
	kept, failure := filepath.Glob(filepath.Join(laid.store, "*.json"))
	if failure != nil {
		laid.t.Fatal(failure)
	}
	return kept
}

func TestAChangeInASubmoduleLaidWithNoGitRunsTheStepAgain(t *testing.T) {
	t.Parallel()
	for name, file := range map[string]string{
		"InTheSubmodule": "libraries/child/code.go", "InItsOwnSubmodule": "libraries/child/inner/deep.go", "NeitherTrackedNorIgnored": "libraries/child/new.go",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			laid := newLaidCase(t)
			history, commit := laid.history()
			root := laid.layBeneathRepository(history, commit)
			laid.expect("the first run", root, history, commit, report.StepPassed)
			laid.expect("the same tree", root, history, commit, report.StepReplayed)
			writeFiles(t, root, map[string]string{file: "package changed\n"})
			laid.expect("the file changed", root, history, commit, report.StepPassed)
		})
	}
}

// TestATreeLaidWithNoGitReplaysWhatACheckoutKept keys a tree laid with no `.git` anywhere, and one with a `.git` at its
// root alone, as a checkout of the same commit is keyed.
func TestATreeLaidWithNoGitReplaysWhatACheckoutKept(t *testing.T) {
	t.Parallel()
	laid := newLaidCase(t)
	history, commit := laid.history()
	laid.expect("the checkout", history, "", "", report.StepPassed)
	laid.expect("laid plain", laid.layPlain(history), history, commit, report.StepReplayed)
	laid.expect("laid beneath a repository", laid.layBeneathRepository(history, commit), history, commit, report.StepReplayed)
}

func TestAFileGitIgnoresInALaidSubmoduleIsNoInput(t *testing.T) {
	t.Parallel()
	laid := newLaidCase(t)
	history, commit := laid.history()
	root := laid.layPlain(history)
	writeFiles(t, root, map[string]string{"libraries/child/code.go": "package changed\n"})
	laid.expect("the first run", root, history, commit, report.StepPassed)
	writeFiles(t, root, map[string]string{"libraries/child/build/out": "built\n"})
	writeFiles(t, history, map[string]string{"libraries/child/code.go": "package changed\n", "libraries/child/build/out": "built differently\n"})
	laid.expect("an ignored file added", root, history, commit, report.StepReplayed)
	laid.expect("the checkout, its ignored file another", history, "", "", report.StepReplayed)
}

// TestThePinOfASubmoduleNothingIsLaidOfIsInEveryKey moves the pin of a submodule whose folder is empty, and lays it
// while a step runs: a step may still read it from the history, one that declares no file of the tree among them.
func TestThePinOfASubmoduleNothingIsLaidOfIsInEveryKey(t *testing.T) {
	t.Parallel()
	for name, reads := range map[string]StepReads{"EveryFile": {Files: []string{"**"}}, "NoFile": {}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			laid := newLaidCase(t)
			root := t.TempDir()
			writeFiles(t, root, laidRootFiles)
			laid.git.run(root, "init", "--quiet")
			// The folder is there first, since git drops the pin of one that isn't.
			child := filepath.Join(root, "libraries", "child")
			if failure := os.MkdirAll(child, 0o755); failure != nil {
				t.Fatal(failure)
			}
			pinAt := func(commit string) {
				laid.git.run(root, "update-index", "--add", "--cacheinfo", "160000,"+commit+",libraries/child")
				laid.commitAll(root)
			}
			expect := func(why string, want report.StepOutcome, does func(*Context) error) string {
				t.Helper()
				outcome, said := laid.verifyStep(root, "", "", reads, does)
				if outcome != want {
					t.Errorf("%s: the step ended %s, want %s\n%s", why, outcome, want, said)
				}
				return said
			}
			pinAt(strings.Repeat("1", 40))
			listed, failure := listTreeFiles(t.Context(), root, laid.variables, TreeHistory{})
			if want := []UnlaidSubmodule{{Path: "libraries/child", Commit: strings.Repeat("1", 40)}}; failure != nil || !slices.Equal(listed.Unlaid, want) || slices.Contains(listed.Files, "libraries/child") {
				t.Errorf("the tree lists %+v, %v, want %v unlaid and no file of its path", listed, failure, want)
			}
			expect("the first run", report.StepPassed, nil)
			expect("the same pin", report.StepReplayed, nil)
			pinAt(strings.Repeat("2", 40))
			before := len(laid.kept())
			said := expect("the pin moved, and the submodule laid as the step runs", report.StepPassed, func(*Context) error {
				writeFiles(t, child, map[string]string{"code.go": "package child\n"})
				laid.commitAll(child)
				return nil
			})
			if want := "Lint's green verdict isn't kept: a submodule was laid, or its pin moved, since its key was read"; !strings.Contains(said, want) || len(laid.kept()) != before {
				t.Errorf("the run doesn't say %q, or kept a verdict: %d, %d before\n%s", want, len(laid.kept()), before, said)
			}
		})
	}
}

func TestFilesNoHistoryCanListKeepNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		named   bool
		library bool
		says    string
	}{
		{name: "NoneNamed", says: "libraries/child holds files and no .git, and the history doesn't hold its commit"},
		{name: "OneThatLacksTheCommit", named: true, says: "libraries/child holds files and no .git, and the history doesn't hold its commit"},
		// The repository above lists the whole folder as one name, which reads as a tree of no files.
		{name: "ALibrarysOwnSteward", library: true, says: "the root is a submodule and holds no .git, so the files it holds can't be listed"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			laid := newLaidCase(t)
			history, commit := laid.history()
			root := laid.layBeneathRepository(history, commit)
			if row.library {
				root = filepath.Join(root, "libraries", "child")
				writeFiles(t, root, laidRootFiles)
			}
			lacking := ""
			if row.named {
				lacking = t.TempDir()
				laid.git.run(lacking, "init", "--quiet")
				laid.git.run(lacking, "fetch", "--quiet", history, commit)
			}
			for range 2 {
				outcome, said := laid.verify(root, lacking, commit)
				if outcome != report.StepPassed || !strings.Contains(said, "no step verdict is kept or replayed") || !strings.Contains(said, row.says) {
					t.Errorf("the step ended %s, and the run doesn't say %q\n%s", outcome, row.says, said)
				}
			}
			if kept := laid.kept(); len(kept) != 0 {
				t.Errorf("it kept %v", kept)
			}
		})
	}
}

// TestATreeLaidWithNoGitIsHeldToItsCommit reads what a laid tree holds beside the commit it was laid from.
func TestATreeLaidWithNoGitIsHeldToItsCommit(t *testing.T) {
	t.Parallel()
	laid := newLaidCase(t)
	directory, commit := laid.history()
	history := TreeHistory{Named: true, GitDirectory: filepath.Join(directory, ".git"), Commit: commit, Scratch: t.TempDir()}
	// A checkout of part of the tree, whose settings ask git to pass over the rest.
	laid.git.run(directory, "config", "core.sparseCheckout", "true")
	writeFiles(t, directory, map[string]string{".git/info/sparse-checkout": "/steward/\n"})
	for name, lay := range map[string]func() string{
		"Plain": func() string { return laid.layPlain(directory) }, "BeneathARepository": func() string { return laid.layBeneathRepository(directory, commit) },
	} {
		for _, row := range []struct {
			change string
			does   func(root string) error
			want   StepVerdictTree
		}{
			{"Nothing", func(string) error { return nil }, StepVerdictTreeCommitted},
			{"IgnoredFile", func(root string) error {
				built := filepath.Join(root, "libraries", "child", "build")
				if failure := os.MkdirAll(built, 0o755); failure != nil {
					return failure
				}
				return os.WriteFile(filepath.Join(built, "out"), []byte("built\n"), 0o644)
			}, StepVerdictTreeCommitted},
			{"RootFile", func(root string) error {
				return os.WriteFile(filepath.Join(root, "source", "a.go"), []byte("package edited\n"), 0o644)
			}, StepVerdictTreeUncommitted},
			{"SubmoduleFile", func(root string) error {
				return os.WriteFile(filepath.Join(root, "libraries", "child", "code.go"), []byte("package edited\n"), 0o644)
			}, StepVerdictTreeUncommitted},
			{"FileLost", func(root string) error { return os.Remove(filepath.Join(root, "libraries", "child", "code.go")) }, StepVerdictTreeUncommitted},
			{"RootFileLost", func(root string) error { return os.Remove(filepath.Join(root, "source", "a.go")) }, StepVerdictTreeUncommitted},
			{"FileAdded", func(root string) error {
				return os.WriteFile(filepath.Join(root, "libraries", "child", "inner", "new.go"), []byte("package inner\n"), 0o644)
			}, StepVerdictTreeUncommitted},
		} {
			root := lay()
			if failure := row.does(root); failure != nil {
				t.Fatal(failure)
			}
			if got := treeAgainstHead(t.Context(), root, laid.variables, history); got != row.want {
				t.Errorf("%s, %s: the tree is %s, want %s", name, row.change, got, row.want)
			}
		}
	}
	if left, failure := os.ReadDir(history.Scratch); failure != nil || len(left) != 0 {
		t.Errorf("the listings left %v in the scratch: %v", left, failure)
	}
	inside := laid.layPlain(directory)
	if _, failure := listTreeFiles(t.Context(), inside, laid.variables, TreeHistory{Named: true, GitDirectory: history.GitDirectory, Commit: commit, Scratch: inside}); failure == nil || !strings.Contains(failure.Error(), "no scratch outside the tree") {
		t.Errorf("a scratch inside the tree answers %v", failure)
	}
}

// TestListingALaidTreeWritesInNoRepository holds the history, a runner's shared copy, and the tree's own repository to
// every file as it was, a stale index among them, which a status would else refresh.
func TestListingALaidTreeWritesInNoRepository(t *testing.T) {
	t.Parallel()
	laid := newLaidCase(t)
	history, commit := laid.history()
	root := laid.layBeneathRepository(history, commit)
	later := time.Now().Add(time.Hour)
	if failure := os.Chtimes(filepath.Join(root, "source", "a.go"), later, later); failure != nil {
		t.Fatal(failure)
	}
	everyFile := func(directory string) []string {
		var files []string
		if failure := filepath.WalkDir(directory, func(walked string, entry fs.DirEntry, failure error) error {
			if failure != nil {
				return failure
			}
			information, failure := entry.Info()
			if failure == nil {
				files = append(files, fmt.Sprintf("%s %d %d", walked, information.Size(), information.ModTime().UnixNano()))
			}
			return failure
		}); failure != nil {
			t.Fatal(failure)
		}
		return files
	}
	beforeHistory, beforeRoot := everyFile(history), everyFile(root)
	laid.expect("the first run", root, history, commit, report.StepPassed)
	laid.expect("the second", root, history, commit, report.StepReplayed)
	if !slices.Equal(everyFile(history), beforeHistory) || !slices.Equal(everyFile(root), beforeRoot) {
		t.Error("a verify wrote in the history or in the tree's own repository")
	}
}

// TestTheProcesssKeeperListsALaidTree reads a tree laid with no `.git` through the keeper a real process is handed, its
// files listed, listed again and held to their commit through the history alike.
func TestTheProcesssKeeperListsALaidTree(t *testing.T) {
	t.Parallel()
	if _, failure := exec.LookPath("go"); failure != nil {
		t.Skipf("a step verdict's build is read by the machine's own go, and it has none: %v", failure)
	}
	laid := newLaidCase(t)
	directory, commit := laid.history()
	laid.variables["GOPROXY"], laid.variables["GOFLAGS"], laid.variables["GOWORK"] = "off", "-mod=mod", "off"
	history := TreeHistory{Named: true, GitDirectory: filepath.Join(directory, ".git"), Commit: commit, Scratch: t.TempDir()}
	read, failure := ReadStepVerdictSources(t.Context(), laid.layPlain(directory), laid.variables, history)
	if failure != nil {
		t.Fatal(failure)
	}
	again, failure := read.ListFiles(t.Context())
	if failure != nil || !slices.Equal(again.Files, read.Files) || !slices.Contains(read.Files, "libraries/child/inner/deep.go") {
		t.Errorf("the tree lists %v, then %v, %v", read.Files, again.Files, failure)
	}
	// git lists a submodule's own path among its parent's files, and it is no file.
	if slices.Contains(read.Files, "libraries/child") || slices.Contains(read.Files, "libraries/child/inner") {
		t.Errorf("a submodule's own path is listed as a file: %v", read.Files)
	}
	if now := read.ReadTree(t.Context()); read.Tree != StepVerdictTreeCommitted || now != StepVerdictTreeCommitted {
		t.Errorf("the tree is %s, then %s, want Committed", read.Tree, now)
	}
}
