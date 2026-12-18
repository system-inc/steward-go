package steward

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/system-inc/steward-go/source/report"
)

// scratchTool is a ToolRunner whose one program does what the test says in the directory it is run in, noting each
// directory, so a test sees where the tool ran and what it found there. It starts nothing.
type scratchTool struct {
	does        func(directory string) int
	mutex       sync.Mutex
	directories []string
}

func (fake *scratchTool) runner() ToolRunner {
	return ToolRunner{
		Find: func(name string) (string, error) { return "/fake/bin/" + name, nil },
		Run: func(_ context.Context, command ToolCommand) (ToolExit, error) {
			fake.mutex.Lock()
			fake.directories = append(fake.directories, command.Directory)
			fake.mutex.Unlock()
			if fake.does == nil {
				return ToolExit{}, nil
			}
			return ToolExit{Code: fake.does(command.Directory)}, nil
		},
	}
}

func (fake *scratchTool) ran() []string {
	fake.mutex.Lock()
	defer fake.mutex.Unlock()
	return slices.Clone(fake.directories)
}

// scratchRun is what a run of a generator judged in scratch left: its exit, its report in a few words an object,
// its Failures' messages, and its standard error.
type scratchRun struct {
	exit     int
	objects  []string
	failures []string
	stderr   string
}

// runGeneratorCommand runs verify of a project holding generators and no step of its own, so the library's Generated
// step is its one, in the checkout at root with the variables and tools given, and reads its report.
func runGeneratorCommand(t *testing.T, root string, variables map[string]string, tools ToolRunner, generators ...Generator) scratchRun {
	t.Helper()
	return runVerifyStep(t, "verify", root, variables, tools, Project{Name: "example", Generators: generators, Verify: &Command{}})
}

// runVerifyStep runs command of project in the checkout at root with the variables and tools given, and reads its
// report as runGeneratorCommand does. Its run's scratch is made in a temporary directory of the test's own.
func runVerifyStep(t *testing.T, command string, root string, variables map[string]string, tools ToolRunner, project Project) scratchRun {
	t.Helper()
	return runVerifyStepIn(t, command, root, variables, tools, t.TempDir(), project)
}

// runVerifyStepIn is runVerifyStep with the run's scratch made in temporary, the Environment's TemporaryDirectory.
func runVerifyStepIn(t *testing.T, command string, root string, variables map[string]string, tools ToolRunner, temporary string, project Project) scratchRun {
	t.Helper()
	var standardOutput, standardError bytes.Buffer
	var ticks atomic.Int64
	start := time.Date(2026, time.December, 5, 12, 0, 0, 0, time.UTC)
	exit := Run(project, []string{command, "--report", "Log"}, Environment{
		StandardOutput:     &standardOutput,
		StandardError:      &standardError,
		Variables:          variables,
		WorkingDirectory:   root,
		Now:                func() time.Time { return start.Add(time.Duration(ticks.Add(1)) * time.Millisecond) },
		Tools:              tools,
		TemporaryDirectory: temporary,
	})
	read, failure := report.ReadLog(strings.NewReader(standardOutput.String()), report.ReadOptions{Exit: &exit})
	if failure != nil || read.Answer != report.AnswerRead {
		t.Fatalf("the report doesn't read: %v %v\n%s", failure, read.Refusal, standardOutput.String())
	}
	ran := scratchRun{exit: exit, stderr: standardError.String()}
	for _, object := range read.Objects {
		switch typed := object.Object.(type) {
		case report.StepStarted:
			ran.objects = append(ran.objects, "Started "+typed.Name)
		case report.StepEnded:
			ran.objects = append(ran.objects, "Ended "+typed.Name+" "+string(typed.Outcome))
		case report.Finding:
			ran.objects = append(ran.objects, "Finding "+*typed.File+" "+typed.Rule)
		case report.Failure:
			ran.objects = append(ran.objects, "Failure")
			ran.failures = append(ran.failures, typed.Message)
		case report.End:
			ran.objects = append(ran.objects, "End "+string(typed.Outcome))
		}
	}
	return ran
}

func expectScratchRun(t *testing.T, ran scratchRun, exit int, want ...string) {
	t.Helper()
	if ran.exit != exit || strings.Join(ran.objects, "\n") != strings.Join(want, "\n") {
		t.Errorf("exit %d with the report\n  %s\nwant exit %d with\n  %s\nstandard error:\n%s", ran.exit, strings.Join(ran.objects, "\n  "), exit, strings.Join(want, "\n  "), ran.stderr)
	}
}

// changeFiles are the change's tree in the tests of a generator judged in scratch: a file of each mode, a
// symlink, a gitlink, and the generator's own tables.
var changeFiles = map[string]committedFile{
	"README.md":          regular("hello\n"),
	"tools/run.sh":       executable("#!/bin/sh\necho run\n"),
	"link":               symlink("README.md"),
	"vendor/library":     {mode: gitlinkMode, content: pinnedCommit},
	"tables/table.txt":   regular("table\n"),
	"tables/retired.txt": regular("retired\n"),
}

// scratchCheckout is a checkout at root whose history holds a commit of files, its change, with the working tree
// written on disk as disk says, which may differ from the change as a dirty working tree does.
func scratchCheckout(t *testing.T, files map[string]committedFile, disk map[string]committedFile) (root string, change string) {
	t.Helper()
	root, gitDirectory := writeCheckout(t, "")
	writer := &objectWriter{t: t, gitDirectory: gitDirectory}
	change = writer.commit("area: tables", files)
	for path, file := range disk {
		full := filepath.Join(root, filepath.FromSlash(path))
		if failure := os.MkdirAll(filepath.Dir(full), 0o755); failure != nil {
			t.Fatal(failure)
		}
		switch file.mode {
		case "120000":
			if failure := os.Symlink(file.content, full); failure != nil {
				t.Fatal(failure)
			}
		case gitlinkMode:
			if failure := os.MkdirAll(full, 0o755); failure != nil {
				t.Fatal(failure)
			}
		default:
			mode := fs.FileMode(0o644)
			if file.mode == "100755" {
				mode = 0o755
			}
			if failure := os.WriteFile(full, []byte(file.content), mode); failure != nil {
				t.Fatal(failure)
			}
		}
	}
	return root, change
}

// diskState is every entry under root as a word for its kind, its permissions, and a file's bytes or a link's
// target, so two states are equal only when nothing under root was written, made, removed or changed in mode.
func diskState(t *testing.T, root string) map[string]string {
	t.Helper()
	state := map[string]string{}
	failure := filepath.WalkDir(root, func(walked string, entry fs.DirEntry, walkFailure error) error {
		if walkFailure != nil {
			return walkFailure
		}
		information, failure := entry.Info()
		if failure != nil {
			return failure
		}
		relative, _ := filepath.Rel(root, walked)
		switch {
		case entry.Type()&fs.ModeSymlink != 0:
			target, failure := os.Readlink(walked)
			state[relative] = "link " + target
			return failure
		case entry.IsDir():
			state[relative] = fmt.Sprintf("directory %v", information.Mode().Perm())
		default:
			content, failure := os.ReadFile(walked)
			state[relative] = fmt.Sprintf("file %v %q", information.Mode().Perm(), content)
			return failure
		}
		return nil
	})
	if failure != nil {
		t.Fatal(failure)
	}
	return state
}

// tablesInScratch is the tests' generator whose tool writes only in place.
func tablesInScratch() Generator {
	return Generator{Name: "tables", Description: "the tables", Owns: []string{"tables"}, InPlace: &Tool{Name: "generate"}}
}

// expectRanInScratch holds a run's tool to one run in a scratch directory outside root, which is gone once the run
// has ended.
func expectRanInScratch(t *testing.T, fake *scratchTool, root string) {
	t.Helper()
	directories := fake.ran()
	if len(directories) != 1 {
		t.Fatalf("the tool ran in %q, want one run", directories)
	}
	if directories[0] == root || strings.HasPrefix(directories[0], root+string(filepath.Separator)) {
		t.Errorf("the tool ran in %s, in the judged tree %s", directories[0], root)
	}
	if _, failure := os.Lstat(directories[0]); !errors.Is(failure, fs.ErrNotExist) {
		t.Errorf("the scratch tree %s is still there once the run ended: %v", directories[0], failure)
	}
	if _, failure := os.Lstat(filepath.Dir(directories[0])); !errors.Is(failure, fs.ErrNotExist) {
		t.Errorf("the scratch directory %s is still there once the run ended: %v", filepath.Dir(directories[0]), failure)
	}
}

// writeQuietly writes a file under root for a fake tool, which has no test to fail.
func writeQuietly(root string, file string, content string) {
	full := filepath.Join(root, filepath.FromSlash(file))
	_ = os.MkdirAll(filepath.Dir(full), 0o755)
	_ = os.WriteFile(full, []byte(content), 0o644)
}

// TestInPlaceGeneratorIsJudgedInScratch judges a generator whose tool writes only in place by running it in a scratch
// tree copied from the change: one that changes nothing it owns passes, even
// writing outside what it owns; one that changes, adds or removes an owned file is a Generated finding for each and
// a Failure. Every time the judged tree is left byte for byte as it was, and the scratch is gone once the run ends.
func TestInPlaceGeneratorIsJudgedInScratch(t *testing.T) {
	t.Parallel()
	passed := []string{"Started Generated", "Ended Generated Passed", "End Passed"}
	for _, given := range []struct {
		name string
		does func(directory string)
		exit int
		want []string
	}{
		{name: "ChangesNothing", does: func(string) {}, exit: 0, want: passed},
		{name: "WritesTheSameBytes", does: func(directory string) { writeQuietly(directory, "tables/table.txt", "table\n") }, exit: 0, want: passed},
		{name: "WritesOutsideWhatItOwns", does: func(directory string) {
			writeQuietly(directory, "README.md", "rewritten\n")
			writeQuietly(directory, "scratch/notes.txt", "notes\n")
		}, exit: 0, want: passed},
		{name: "ChangesAnOwnedFile", does: func(directory string) { writeQuietly(directory, "tables/table.txt", "new\n") }, exit: 1, want: []string{
			"Started Generated", "Finding tables/table.txt Generated", "Failure", "Ended Generated Failed", "End Failed",
		}},
		{name: "AddsAnOwnedFile", does: func(directory string) { writeQuietly(directory, "tables/deep/added.txt", "added\n") }, exit: 1, want: []string{
			"Started Generated", "Finding tables/deep/added.txt Generated", "Failure", "Ended Generated Failed", "End Failed",
		}},
		{name: "RemovesAnOwnedFile", does: func(directory string) { _ = os.Remove(filepath.Join(directory, "tables", "retired.txt")) }, exit: 1, want: []string{
			"Started Generated", "Finding tables/retired.txt Generated", "Failure", "Ended Generated Failed", "End Failed",
		}},
	} {
		t.Run(given.name, func(t *testing.T) {
			t.Parallel()
			root, change := scratchCheckout(t, changeFiles, changeFiles)
			before := diskState(t, root)
			fake := &scratchTool{does: func(directory string) int {
				given.does(directory)
				return 0
			}}
			ran := runGeneratorCommand(t, root, map[string]string{"STEWARD_CHANGE_COMMIT": change}, fake.runner(), tablesInScratch())
			expectScratchRun(t, ran, given.exit, given.want...)
			if given.exit == 1 && (len(ran.failures) != 1 || !strings.Contains(ran.failures[0], "steward generate tables")) {
				t.Errorf("the Failures say %q, want one naming the generator", ran.failures)
			}
			expectRanInScratch(t, fake, root)
			if after := diskState(t, root); !maps.Equal(after, before) {
				t.Errorf("the judged tree was written:\nbefore %v\nafter  %v", before, after)
			}
		})
	}
}

// TestInPlaceGeneratorInScratchReadsTheChange compares what the tool leaves against the change's tree, never
// the disk's: a working tree whose owned file differs from the change, and which holds an owned file the
// change doesn't, reads as no drift, and nothing of the disk's reaches the scratch.
func TestInPlaceGeneratorInScratchReadsTheChange(t *testing.T) {
	t.Parallel()
	dirty := withFiles(changeFiles, map[string]committedFile{
		"tables/table.txt":     regular("edited and not committed\n"),
		"tables/untracked.txt": regular("untracked\n"),
		"untracked.txt":        regular("untracked\n"),
	})
	root, change := scratchCheckout(t, changeFiles, dirty)
	before := diskState(t, root)
	var seen []string
	fake := &scratchTool{does: func(directory string) int {
		for _, file := range []string{"tables/table.txt", "tables/untracked.txt", "untracked.txt", ".git"} {
			content, failure := os.ReadFile(filepath.Join(directory, filepath.FromSlash(file)))
			seen = append(seen, fmt.Sprintf("%s %q %t", file, content, failure == nil))
		}
		return 0
	}}
	ran := runGeneratorCommand(t, root, map[string]string{"STEWARD_CHANGE_COMMIT": change}, fake.runner(), tablesInScratch())
	expectScratchRun(t, ran, 0, "Started Generated", "Ended Generated Passed", "End Passed")
	want := []string{`tables/table.txt "table\n" true`, `tables/untracked.txt "" false`, `untracked.txt "" false`, `.git "" false`}
	if !slices.Equal(seen, want) {
		t.Errorf("the tool found %q, want the change's tree alone, %q", seen, want)
	}
	expectRanInScratch(t, fake, root)
	if after := diskState(t, root); !maps.Equal(after, before) {
		t.Errorf("the judged tree was written:\nbefore %v\nafter  %v", before, after)
	}
}

// TestInPlaceGeneratorInScratchCopiesEachMode copies the change's tree as a checkout would: a regular file 0644, an
// executable 0755, a symlink as a symlink to its target, a gitlink as an empty directory, and the tool's working
// directory the scratch tree's root.
func TestInPlaceGeneratorInScratchCopiesEachMode(t *testing.T) {
	t.Parallel()
	root, change := scratchCheckout(t, changeFiles, changeFiles)
	seen := map[string]string{}
	fake := &scratchTool{does: func(directory string) int {
		for _, file := range []string{"README.md", "tools/run.sh", "tables/table.txt"} {
			information, failure := os.Lstat(filepath.Join(directory, filepath.FromSlash(file)))
			if failure == nil {
				seen[file] = fmt.Sprintf("%v", information.Mode())
			}
		}
		if target, failure := os.Readlink(filepath.Join(directory, "link")); failure == nil {
			seen["link"] = "link " + target
		}
		if held, failure := os.ReadDir(filepath.Join(directory, "vendor", "library")); failure == nil {
			seen["vendor/library"] = fmt.Sprintf("directory of %d", len(held))
		}
		return 0
	}}
	ran := runGeneratorCommand(t, root, map[string]string{"STEWARD_CHANGE_COMMIT": change}, fake.runner(), tablesInScratch())
	expectScratchRun(t, ran, 0, "Started Generated", "Ended Generated Passed", "End Passed")
	want := map[string]string{
		"README.md":        "-rw-r--r--",
		"tools/run.sh":     "-rwxr-xr-x",
		"tables/table.txt": "-rw-r--r--",
		"link":             "link README.md",
		"vendor/library":   "directory of 0",
	}
	if !maps.Equal(seen, want) {
		t.Errorf("the scratch tree held %v, want %v", seen, want)
	}
	expectRanInScratch(t, fake, root)
}

// TestInPlaceGeneratorInScratchRefusesAnEscapingLink fails the generator, naming the link, when the change holds
// a symlink that leads outside the scratch tree: an absolute target, one that climbs out, and one that climbs out
// only through another link, each link inside on its own. The tool never runs, so nothing follows it.
func TestInPlaceGeneratorInScratchRefusesAnEscapingLink(t *testing.T) {
	t.Parallel()
	for _, given := range []struct {
		name  string
		links map[string]committedFile
		names string
	}{
		{name: "Absolute", links: map[string]committedFile{"outside": symlink("/etc")}, names: "outside"},
		{name: "Climbing", links: map[string]committedFile{"deep/outside": symlink("../../elsewhere")}, names: "deep/outside"},
		{name: "ClimbingThroughAnotherLink", links: map[string]committedFile{
			// a/b/top leads to the root, inside; climb is a/b on its face, and through top it is the root's parent.
			"a/b/top": symlink("../.."),
			"climb":   symlink("a/b/top/.."),
		}, names: "climb"},
	} {
		t.Run(given.name, func(t *testing.T) {
			t.Parallel()
			files := withFiles(changeFiles, given.links)
			root, change := scratchCheckout(t, files, changeFiles)
			before := diskState(t, root)
			fake := &scratchTool{}
			ran := runGeneratorCommand(t, root, map[string]string{"STEWARD_CHANGE_COMMIT": change}, fake.runner(), tablesInScratch())
			expectScratchRun(t, ran, 1, "Started Generated", "Failure", "Ended Generated Failed", "End Failed")
			if len(ran.failures) != 1 || !strings.Contains(ran.failures[0], "the generator tables") || !strings.Contains(ran.failures[0], given.names+" ") ||
				!strings.Contains(ran.failures[0], "outside") {
				t.Errorf("the Failures say %q, want one naming the generator and the link %s", ran.failures, given.names)
			}
			if directories := fake.ran(); len(directories) != 0 {
				t.Errorf("the tool ran in %q over a tree holding a link outside it", directories)
			}
			if after := diskState(t, root); !maps.Equal(after, before) {
				t.Errorf("the judged tree was written:\nbefore %v\nafter  %v", before, after)
			}
		})
	}
}

// TestInPlaceGeneratorInScratchSaysSubmodulesWereEmpty has the Failure of a generator judged in scratch say the
// tree was copied without submodule content, whether its tool failed or its files drifted, since a tool that reads a
// submodule found an empty directory there. The scratch is gone after a failure as after a pass.
func TestInPlaceGeneratorInScratchSaysSubmodulesWereEmpty(t *testing.T) {
	t.Parallel()
	for _, given := range []struct {
		name string
		does func(directory string) int
		says string
	}{
		{name: "ToolFails", does: func(string) int { return 3 }, says: "the generator tables failed: generate exited 3"},
		{name: "FilesDrift", does: func(directory string) int {
			writeQuietly(directory, "tables/table.txt", "new\n")
			return 0
		}, says: "1 file drifted from what steward generate tables makes"},
	} {
		t.Run(given.name, func(t *testing.T) {
			t.Parallel()
			root, change := scratchCheckout(t, changeFiles, changeFiles)
			fake := &scratchTool{does: given.does}
			ran := runGeneratorCommand(t, root, map[string]string{"STEWARD_CHANGE_COMMIT": change}, fake.runner(), tablesInScratch())
			if ran.exit != 1 || len(ran.failures) != 1 {
				t.Fatalf("exit %d with Failures %q, want 1 with one", ran.exit, ran.failures)
			}
			for _, words := range []string{given.says, "without submodule content", "vendor/library"} {
				if !strings.Contains(ran.failures[0], words) {
					t.Errorf("the Failure says %q, want it to say %q", ran.failures[0], words)
				}
			}
			expectRanInScratch(t, fake, root)
		})
	}
	t.Run("NoSubmodule", func(t *testing.T) {
		t.Parallel()
		files := withFiles(changeFiles, nil)
		delete(files, "vendor/library")
		root, change := scratchCheckout(t, files, files)
		fake := &scratchTool{does: func(string) int { return 3 }}
		ran := runGeneratorCommand(t, root, map[string]string{"STEWARD_CHANGE_COMMIT": change}, fake.runner(), tablesInScratch())
		if len(ran.failures) != 1 || strings.Contains(ran.failures[0], "submodule") {
			t.Errorf("the Failures say %q, want one that says nothing of submodules", ran.failures)
		}
	})
}

// TestInPlaceGeneratorWithSubmodulesSeesThemInScratch copies each submodule at the commit the change pins into the
// scratch tree of a generator that asks for Submodules, from the objects the history holds under its modules
// directory, so its tool reads the submodule's files there and no Failure says a submodule was empty.
func TestInPlaceGeneratorWithSubmodulesSeesThemInScratch(t *testing.T) {
	t.Parallel()
	root, gitDirectory := writeCheckout(t, "")
	pinned := writeSubmoduleRepository(t, filepath.Join(gitDirectory, "modules", "library"), map[string]committedFile{"inner.txt": regular("inner\n")})
	change := (&objectWriter{t: t, gitDirectory: gitDirectory}).commit("area: tables", withFiles(changeFiles, map[string]committedFile{
		".gitmodules":    regular("[submodule \"library\"]\n\tpath = vendor/library\n"),
		"vendor/library": {mode: gitlinkMode, content: pinned},
	}))
	var seen string
	fake := &scratchTool{does: func(directory string) int {
		content, failure := os.ReadFile(filepath.Join(directory, "vendor", "library", "inner.txt"))
		seen = fmt.Sprintf("%q %v", content, failure)
		return 3
	}}
	generator := tablesInScratch()
	generator.Submodules = true
	ran := runGeneratorCommand(t, root, map[string]string{"STEWARD_CHANGE_COMMIT": change}, fake.runner(), generator)
	expectScratchRun(t, ran, 1, "Started Generated", "Failure", "Ended Generated Failed", "End Failed")
	if want := `"inner\n" <nil>`; seen != want {
		t.Errorf("the tool read vendor/library/inner.txt as %s, want %s", seen, want)
	}
	if len(ran.failures) != 1 || strings.Contains(ran.failures[0], "submodule") {
		t.Errorf("the Failures say %q, want one that says nothing of an empty submodule", ran.failures)
	}
	expectRanInScratch(t, fake, root)
}

// TestInPlaceGeneratorInScratchFailsAnOwnedLink fails a generator whose owned path the change records as a
// symlink, since a generator makes only regular files and the comparison reads bytes, not links.
func TestInPlaceGeneratorInScratchFailsAnOwnedLink(t *testing.T) {
	t.Parallel()
	files := withFiles(changeFiles, map[string]committedFile{"tables/alias.txt": symlink("table.txt")})
	root, change := scratchCheckout(t, files, changeFiles)
	fake := &scratchTool{}
	ran := runGeneratorCommand(t, root, map[string]string{"STEWARD_CHANGE_COMMIT": change}, fake.runner(), tablesInScratch())
	expectScratchRun(t, ran, 1, "Started Generated", "Failure", "Ended Generated Failed", "End Failed")
	if len(ran.failures) != 1 || !strings.Contains(ran.failures[0], "tables/alias.txt") {
		t.Errorf("the Failures say %q, want one naming tables/alias.txt", ran.failures)
	}
	if directories := fake.ran(); len(directories) != 0 {
		t.Errorf("the tool ran in %q", directories)
	}
}

// TestInPlaceGeneratorInScratchRefusesWithoutAHistory refuses, never passes, a generator judged in scratch when
// there is no change to copy or its history doesn't read whole, and the tool never runs.
func TestInPlaceGeneratorInScratchRefusesWithoutAHistory(t *testing.T) {
	t.Parallel()
	// A run that would judge the base names both variables, since either would have named the commit; an Integrate
	// never takes its base as the change, so it names the change commit alone.
	for _, given := range []struct {
		name      string
		variables map[string]string
		saying    string
	}{
		{name: "NoChangeOnLocal", saying: "STEWARD_CHANGE_COMMIT and STEWARD_BASE_COMMIT are unset and the checkout's HEAD can't be read, so there is no commit to judge"},
		{name: "NoChangeOnWarm", variables: map[string]string{"STEWARD_RUN_REASON": "Warm"},
			saying: "STEWARD_CHANGE_COMMIT and STEWARD_BASE_COMMIT are unset and the checkout's HEAD can't be read, so there is no commit to judge"},
		{name: "NoChangeOnIntegrate", variables: map[string]string{"STEWARD_RUN_REASON": "Integrate"},
			saying: "STEWARD_CHANGE_COMMIT is unset and the checkout's HEAD can't be read, so there is no change to judge"},
	} {
		t.Run(given.name, func(t *testing.T) {
			t.Parallel()
			root, _ := scratchCheckout(t, changeFiles, changeFiles)
			fake := &scratchTool{}
			ran := runGeneratorCommand(t, root, given.variables, fake.runner(), tablesInScratch())
			expectScratchRun(t, ran, 2, "Started Generated", "Ended Generated Skipped", "End Refused")
			if !strings.Contains(ran.stderr, given.saying) || len(fake.ran()) != 0 {
				t.Errorf("ran %q, want it refused saying %q, standard error:\n%s", fake.ran(), given.saying, ran.stderr)
			}
		})
	}
	t.Run("MissingBlob", func(t *testing.T) {
		t.Parallel()
		root, gitDirectory := writeCheckout(t, "")
		missing := strings.Repeat("e6", 20)
		change := writeLoose(t, gitDirectory, objectCommit, commitOn(writeLoose(t, gitDirectory, objectTree, treeText(
			gitTreeEntry{mode: "100644", name: "README.md", object: missing},
		)), "area: a tree missing a blob"))
		fake := &scratchTool{}
		ran := runGeneratorCommand(t, root, map[string]string{"STEWARD_CHANGE_COMMIT": change}, fake.runner(), tablesInScratch())
		expectScratchRun(t, ran, 2, "Started Generated", "Ended Generated Skipped", "End Refused")
		if !strings.Contains(ran.stderr, missing) || len(fake.ran()) != 0 {
			t.Errorf("ran %q, standard error:\n%s", fake.ran(), ran.stderr)
		}
	})
}

// TestInPlaceGeneratorInScratchJudgesTheBase judges the base itself on a run that names it with no change commit, a
// Warm, a ReleaseCandidate and a Local run of one commit, in a checkout laid with no .git, as a runner may lay the
// base, its history STEWARD_GIT_REPOSITORY's: the tool runs in a tree copied from the base and the step passes, and
// the checkout is left as it was.
func TestInPlaceGeneratorInScratchJudgesTheBase(t *testing.T) {
	t.Parallel()
	for _, runReason := range []string{"Warm", "ReleaseCandidate", "Local"} {
		t.Run(runReason, func(t *testing.T) {
			t.Parallel()
			history, gitDirectory := writeCheckout(t, "")
			base := (&objectWriter{t: t, gitDirectory: gitDirectory}).commit("area: tables", changeFiles)
			root := t.TempDir()
			var seen string
			fake := &scratchTool{does: func(directory string) int {
				content, failure := os.ReadFile(filepath.Join(directory, "tables", "table.txt"))
				seen = fmt.Sprintf("%q %v", content, failure)
				return 0
			}}
			ran := runGeneratorCommand(t, root, map[string]string{
				"STEWARD_RUN_REASON": runReason, "STEWARD_BASE_COMMIT": base, "STEWARD_GIT_REPOSITORY": history,
			}, fake.runner(), tablesInScratch())
			expectScratchRun(t, ran, 0, "Started Generated", "Ended Generated Passed", "End Passed")
			if want := `"table\n" <nil>`; seen != want {
				t.Errorf("the tool read tables/table.txt as %s, want the base's, %s", seen, want)
			}
			expectRanInScratch(t, fake, root)
			if held, failure := os.ReadDir(root); failure != nil || len(held) != 0 {
				t.Errorf("the checkout holds %v, %v, want it left empty", held, failure)
			}
		})
	}
}

// TestInPlaceGeneratorInScratchNeverJudgesTheBaseAsTheChange judges the checkout's HEAD on an Integrate or a Preview
// with a base and no change commit, never the base, since the base is what the change's first parent must be: the
// tool reads the merge's table, not the base's.
func TestInPlaceGeneratorInScratchNeverJudgesTheBaseAsTheChange(t *testing.T) {
	t.Parallel()
	for _, runReason := range []string{"Integrate", "Preview"} {
		t.Run(runReason, func(t *testing.T) {
			t.Parallel()
			root, gitDirectory := writeCheckout(t, "")
			writer := &objectWriter{t: t, gitDirectory: gitDirectory}
			base := writer.commit("The base", withFiles(changeFiles, map[string]committedFile{"tables/table.txt": regular("base\n")}))
			merge := writer.write(objectCommit, commitOn(writer.tree(changeFiles, ""), "Merge the tables", base))
			if failure := os.WriteFile(filepath.Join(gitDirectory, "HEAD"), []byte(merge+"\n"), 0o644); failure != nil {
				t.Fatal(failure)
			}
			var seen string
			fake := &scratchTool{does: func(directory string) int {
				content, failure := os.ReadFile(filepath.Join(directory, "tables", "table.txt"))
				seen = fmt.Sprintf("%q %v", content, failure)
				return 0
			}}
			ran := runGeneratorCommand(t, root, map[string]string{"STEWARD_RUN_REASON": runReason, "STEWARD_BASE_COMMIT": base}, fake.runner(), tablesInScratch())
			expectScratchRun(t, ran, 0, "Started FirstParent", "Ended FirstParent Passed", "Started Generated", "Ended Generated Passed", "End Passed")
			if want := `"table\n" <nil>`; seen != want {
				t.Errorf("the tool read tables/table.txt as %s, want the merge's, %s", seen, want)
			}
		})
	}
}

// TestInPlaceGeneratorGeneratesInTheRoot runs the tool in the real tree on generate, as generate exists to write it,
// whatever change a runner's variables name, and writes what it left.
func TestInPlaceGeneratorGeneratesInTheRoot(t *testing.T) {
	t.Parallel()
	root, change := scratchCheckout(t, changeFiles, changeFiles)
	fake := &scratchTool{does: func(directory string) int {
		writeQuietly(directory, "tables/table.txt", "new\n")
		return 0
	}}
	var standardOutput, standardError bytes.Buffer
	exit := Run(Project{Name: "example", Generators: []Generator{tablesInScratch()}}, []string{"generate"}, Environment{
		StandardOutput:   &standardOutput,
		StandardError:    &standardError,
		Variables:        map[string]string{"STEWARD_CHANGE_COMMIT": change},
		WorkingDirectory: root,
		Now:              func() time.Time { return time.Date(2026, time.December, 5, 12, 0, 0, 0, time.UTC) },
		Tools:            fake.runner(),
	})
	if exit != 0 || !strings.Contains(standardOutput.String(), "tables: wrote tables/table.txt\n") {
		t.Errorf("exit %d, standard output:\n%s\nstandard error:\n%s", exit, standardOutput.String(), standardError.String())
	}
	if directories := fake.ran(); !slices.Equal(directories, []string{root}) {
		t.Errorf("the tool ran in %q, want the root %s", directories, root)
	}
	if content, failure := os.ReadFile(filepath.Join(root, "tables", "table.txt")); failure != nil || string(content) != "new\n" {
		t.Errorf("tables/table.txt holds %q, %v, want what the tool wrote", content, failure)
	}
}

// throughHook is tablesInScratch with a RunTool that notes each call and runs the tool through the Context's RunTool,
// as a generator's own hook does, then answers what does says of the result.
func throughHook(calls *atomic.Int64, does func(result ToolResult, failure error) (ToolResult, error)) Generator {
	generator := tablesInScratch()
	generator.RunTool = func(stepContext *Context, tool Tool) (ToolResult, error) {
		calls.Add(1)
		result, failure := stepContext.RunTool(tool)
		return does(result, failure)
	}
	return generator
}

// TestInPlaceGeneratorInScratchRunsThroughItsHook judges an InPlace generator with a RunTool in scratch
// through its RunTool: the hook is called, the Context's RunTool it calls runs in the scratch tree rather than the
// judged one, and the judged tree is left byte for byte as it was.
func TestInPlaceGeneratorInScratchRunsThroughItsHook(t *testing.T) {
	t.Parallel()
	root, change := scratchCheckout(t, changeFiles, changeFiles)
	before := diskState(t, root)
	calls := &atomic.Int64{}
	fake := &scratchTool{does: func(directory string) int {
		writeQuietly(directory, "tables/table.txt", "new\n")
		return 0
	}}
	generator := throughHook(calls, func(result ToolResult, failure error) (ToolResult, error) { return result, failure })
	ran := runGeneratorCommand(t, root, map[string]string{"STEWARD_CHANGE_COMMIT": change}, fake.runner(), generator)
	expectScratchRun(t, ran, 1, "Started Generated", "Finding tables/table.txt Generated", "Failure", "Ended Generated Failed", "End Failed")
	if calls.Load() != 1 {
		t.Errorf("the hook was called %d times, want once", calls.Load())
	}
	expectRanInScratch(t, fake, root)
	if after := diskState(t, root); !maps.Equal(after, before) {
		t.Errorf("the judged tree was written:\nbefore %v\nafter  %v", before, after)
	}
}

// TestInPlaceGeneratorInScratchHookFails fails a generator judged in scratch whose RunTool answers a
// GeneratorFailure, as a go test that ran no test does, with the hook's words, and with the note that the tree was
// copied without submodule content when it held one.
func TestInPlaceGeneratorInScratchHookFails(t *testing.T) {
	t.Parallel()
	for _, given := range []struct {
		name       string
		submodule  bool
		saysAlso   string
		saysNoWord string
	}{
		{name: "WithASubmodule", submodule: true, saysAlso: "without submodule content, so vendor/library was an empty directory"},
		{name: "WithoutASubmodule", saysNoWord: "submodule"},
	} {
		t.Run(given.name, func(t *testing.T) {
			t.Parallel()
			files := withFiles(changeFiles, nil)
			if !given.submodule {
				delete(files, "vendor/library")
			}
			root, change := scratchCheckout(t, files, files)
			calls := &atomic.Int64{}
			fake := &scratchTool{}
			generator := throughHook(calls, func(result ToolResult, failure error) (ToolResult, error) {
				if failure != nil {
					return result, failure
				}
				return result, &GeneratorFailure{Message: "it ran nothing", Lines: []string{"no work to do"}}
			})
			ran := runGeneratorCommand(t, root, map[string]string{"STEWARD_CHANGE_COMMIT": change}, fake.runner(), generator)
			expectScratchRun(t, ran, 1, "Started Generated", "Failure", "Ended Generated Failed", "End Failed")
			if len(ran.failures) != 1 || !strings.HasPrefix(ran.failures[0], "the generator tables failed: it ran nothing") {
				t.Fatalf("the Failures say %q, want the hook's words", ran.failures)
			}
			if given.saysAlso != "" && !strings.Contains(ran.failures[0], given.saysAlso) {
				t.Errorf("the Failure says %q, want it to say %q", ran.failures[0], given.saysAlso)
			}
			if given.saysNoWord != "" && strings.Contains(ran.failures[0], given.saysNoWord) {
				t.Errorf("the Failure says %q, want nothing of %q", ran.failures[0], given.saysNoWord)
			}
			expectRanInScratch(t, fake, root)
		})
	}
}

// TestInPlaceGeneratorInScratchGivesTheRootBack runs a tool in the project's root again once a generator was judged
// in scratch in the same step, after a judge that passed and after one whose hook panicked, so the scratch root is
// never left to the step's later tools.
func TestInPlaceGeneratorInScratchGivesTheRootBack(t *testing.T) {
	t.Parallel()
	for _, given := range []struct {
		name   string
		panics bool
	}{
		{name: "AfterAPass"},
		{name: "AfterAPanic", panics: true},
	} {
		t.Run(given.name, func(t *testing.T) {
			t.Parallel()
			root, change := scratchCheckout(t, changeFiles, changeFiles)
			calls := &atomic.Int64{}
			generator := throughHook(calls, func(result ToolResult, failure error) (ToolResult, error) {
				if given.panics {
					panic("the hook broke")
				}
				return result, failure
			})
			fake := &scratchTool{}
			project := Project{Name: "example", Verify: &Command{Steps: []Step{{Name: "Judge", Phase: report.PhaseCheck, Run: func(stepContext *Context) error {
				judged := func() (failure error) {
					defer func() {
						if recovered := recover(); recovered != nil {
							failure = fmt.Errorf("recovered: %v", recovered)
						}
					}()
					return judgeGenerators(stepContext, []Generator{generator})
				}()
				if given.panics != (judged != nil) {
					return fmt.Errorf("the judge answered %v", judged)
				}
				_, failure := stepContext.RunTool(Tool{Name: "after"})
				return failure
			}}}}}
			ran := runVerifyStep(t, "verify", root, map[string]string{"STEWARD_CHANGE_COMMIT": change}, fake.runner(), project)
			expectScratchRun(t, ran, 0, "Started Judge", "Ended Judge Passed", "End Passed")
			directories := fake.ran()
			if len(directories) != 2 || directories[0] == root || directories[1] != root {
				t.Errorf("the tools ran in %q, want the scratch tree and then the root %s", directories, root)
			}
		})
	}
}
