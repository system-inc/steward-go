package steward_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// Holds a verify to libraries/nexus/source/steward/contract/Commands.md's Verdicts kept step by step: a step that
// declares what it reads keeps its green verdict, the next verify whose step reads the same replays it however long
// after, naming the run it came from and marking its verdict's file as used, and anything that moves, a file it reads,
// a value of the run it read, a damaged entry, runs it again. Each tree is a scratch directory whose keeper lists its files by walking it and says go's facts as fixed
// text, so nothing reads the machine's git or go; TestAStepVerdictIsSharedByEveryWorktree reads both, sealed from the
// machine's own setup.

// stewardGoMod is a test project's go.mod, whose tool line names its steward at steward/, the package a step verdict's
// key walks the build of.
const stewardGoMod = "module example.com/example\n\ngo 1.27\n\ntool example.com/example/steward\n"

// stepVerdictTree is one test's project: its root, holding a detached HEAD at exampleCommit, a go.mod, steward/main.go
// and source/, the store root whose .cache keeps its step verdicts, which git ignores unless ignored is false, and what
// its keeper says the tree holds beside its commits, Committed unless tree says otherwise.
type stepVerdictTree struct {
	t         *testing.T
	root      string
	storeRoot string
	ignored   bool
	tree      steward.StepVerdictTree
	// runs counts the verifies run in the tree, each starting a minute after the one before unless it names its moment,
	// so a verdict is never read before the moment it was kept.
	runs int
}

func newStepVerdictTree(t *testing.T) *stepVerdictTree {
	t.Helper()
	tree := &stepVerdictTree{t: t, root: t.TempDir(), storeRoot: t.TempDir(), ignored: true, tree: steward.StepVerdictTreeCommitted}
	tree.write(".git/HEAD", exampleCommit+"\n")
	tree.write("go.mod", stewardGoMod)
	tree.write("steward/main.go", "package main\n\nfunc main() {}\n")
	tree.write("source/lint.go", "package source\n")
	tree.write("source/rules/quotes.go", "package rules\n")
	tree.write("other/notes.md", "notes\n")
	return tree
}

// write writes one file at path below the root, making its directories.
func (tree *stepVerdictTree) write(path string, content string) {
	tree.t.Helper()
	place := filepath.Join(tree.root, filepath.FromSlash(path))
	if failure := os.MkdirAll(filepath.Dir(place), 0o755); failure != nil {
		tree.t.Fatal(failure)
	}
	if failure := os.WriteFile(place, []byte(content), 0o644); failure != nil {
		tree.t.Fatal(failure)
	}
}

// walkedFiles are every file under root but .git's and .cache's, as a checkout's listing would hold them, relative to
// root with forward slashes, sorted.
func walkedFiles(root string) ([]string, error) {
	var files []string
	walked := filepath.WalkDir(root, func(place string, entry fs.DirEntry, failure error) error {
		if failure != nil {
			return failure
		}
		relative, _ := filepath.Rel(root, place)
		if entry.IsDir() && (relative == ".git" || relative == ".cache") {
			return filepath.SkipDir
		}
		if !entry.IsDir() {
			files = append(files, filepath.ToSlash(relative))
		}
		return nil
	})
	slices.Sort(files)
	return files, walked
}

// keeper reads the tree as a checkout's would: every file under the root but .git's and .cache's, listed again the
// same way, the tree beside its commits as tree.tree says, go's facts for a darwin arm64 machine with cgo off and no
// workspace, steward/main.go's package as its build, and git found on the path at a fixed digest.
func (tree *stepVerdictTree) keeper() steward.StepVerdictKeeper {
	return steward.StepVerdictKeeper{Read: func(_ context.Context, root string, _ map[string]string, _ steward.TreeHistory) (steward.StepVerdictSources, error) {
		files, walked := walkedFiles(root)
		module := "."
		return steward.StepVerdictSources{
			TreeFiles: steward.TreeFiles{Files: files}, ListFiles: func(context.Context) (steward.TreeFiles, error) {
				again, failure := walkedFiles(root)
				return steward.TreeFiles{Files: again}, failure
			},
			StoreRoot: tree.storeRoot, StoreIgnored: tree.ignored, Tree: tree.tree, Roots: []string{root}, Release: "25.2.0",
			GoEnvironment: map[string]string{
				"GOVERSION": "go1.27.4", "GOOS": "darwin", "GOARCH": "arm64", "CGO_ENABLED": "0", "GOARM64": "v8.0",
			},
			Packages: []steward.GoPackage{{Directory: "steward", Module: &module, Files: []string{"main.go"}}},
			ProgramDigest: func(name string) string {
				if name == "git" {
					return strings.Repeat("ab", 32)
				}
				return "missing"
			},
		}, walked
	}}
}

// verify runs a verify of project in the tree with its keeper, the variables given, its clock started at clock's
// moment, or, when zero, a minute after the tree's last run began, its first at fakeClock's.
func (tree *stepVerdictTree) verify(project steward.Project, variables map[string]string, clock time.Time, arguments ...string) ran {
	tree.t.Helper()
	if clock.IsZero() {
		clock = fakeClockStart.Add(time.Duration(tree.runs) * time.Minute)
	}
	tree.runs++
	return runCommand(tree.t, project, setup{
		arguments:    append([]string{"verify", "--report", "Log"}, arguments...),
		variables:    variables,
		directory:    tree.root,
		stepVerdicts: tree.keeper(),
		clock:        fakeClockFrom(clock),
	})
}

// store is the directory the tree's step verdicts are kept in.
func (tree *stepVerdictTree) store() string {
	return filepath.Join(tree.storeRoot, ".cache", "steward", "verdicts", "steps")
}

// keptStepVerdict is a step verdict's file as the contract spells it, its digest line apart.
type keptStepVerdict struct {
	Key                      string `json:"key"`
	Subject                  string `json:"subject"`
	RecordedAtInMilliseconds int64  `json:"recordedAtInMilliseconds"`
	RecordedBy               string `json:"recordedBy"`
	Run                      struct {
		Commit    string `json:"commit"`
		RunReason string `json:"runReason"`
		Tree      string `json:"tree"`
	} `json:"run"`
	Reads []struct {
		Name  string  `json:"name"`
		Value *string `json:"value"`
	} `json:"reads"`
	Inputs []string `json:"inputs"`
}

// kept are the step verdicts directory holds, each by its key, every file's first line held to the sha256 of the rest.
// The prune's two files are passed over by their names, as every reader of the store passes over them.
func keptStepVerdicts(t *testing.T, directory string) map[string]keptStepVerdict {
	t.Helper()
	entries, failure := os.ReadDir(directory)
	if errors.Is(failure, os.ErrNotExist) {
		return nil
	}
	if failure != nil {
		t.Fatal(failure)
	}
	verdicts := map[string]keptStepVerdict{}
	for _, entry := range entries {
		if entry.Name() == "pruned" || entry.Name() == "prune-from" {
			continue
		}
		text, failure := os.ReadFile(filepath.Join(directory, entry.Name()))
		if failure != nil {
			t.Fatal(failure)
		}
		digestLine, body, _ := bytes.Cut(text, []byte("\n"))
		digest := sha256.Sum256(body)
		if string(digestLine) != "sha256 "+hex.EncodeToString(digest[:]) {
			t.Errorf("%s's first line is %q, and the rest's sha256 is %x", entry.Name(), digestLine, digest)
		}
		decoder := json.NewDecoder(bytes.NewReader(body))
		decoder.DisallowUnknownFields()
		var verdict keptStepVerdict
		if failure := decoder.Decode(&verdict); failure != nil {
			t.Fatalf("%s isn't a step verdict: %v\n%s", entry.Name(), failure, text)
		}
		verdicts[strings.TrimSuffix(entry.Name(), ".json")] = verdict
	}
	return verdicts
}

// lintProject is a project whose verify lints source/, declaring that it reads it, and then tests, declaring nothing,
// each step noting in kept that it ran and lint answering what lint does.
func lintProject(kept *journal, lint func(*steward.Context) error) steward.Project {
	lintStep := step(kept, "Lint", report.PhaseCheck, lint)
	lintStep.Reads = &steward.StepReads{Files: []string{"source/**"}, Programs: []string{"git"}}
	return steward.Project{Name: "example", Inputs: []string{"EXAMPLE_TIER"}, Verify: &steward.Command{Steps: []steward.Step{
		lintStep, step(kept, "Tests", report.PhaseTest, nil),
	}}}
}

// replayedFrom is the run a step's end in a report names its kept verdict as coming from, nil when it names none.
func replayedFrom(t *testing.T, result ran, name string) *report.ReplayedFrom {
	t.Helper()
	for _, read := range readLog(t, result).Objects {
		if ended, isEnd := read.Object.(report.StepEnded); isEnd && ended.Name == name {
			return ended.ReplayedFrom
		}
	}
	return nil
}

func TestAGreenStepIsKeptAndTheNextVerifyReplaysIt(t *testing.T) {
	t.Parallel()
	tree := newStepVerdictTree(t)
	kept := &journal{}
	first := tree.verify(lintProject(kept, nil), nil, time.Time{})
	expectExit(t, first, 0)
	if !strings.Contains(first.stdout, "Lint runs: no kept green run of these inputs") {
		t.Errorf("the first run doesn't say why Lint runs:\n%s", first.stdout)
	}
	verdicts := keptStepVerdicts(t, tree.store())
	if len(verdicts) != 1 {
		t.Fatalf("%d step verdicts kept, want Lint's alone: %v", len(verdicts), verdicts)
	}
	want := []string{
		"contract 1", "keying 1", `project "example"`, "command Verify",
		"runtime go go1.27.4", `variable CGO_ENABLED "0"`, `variable GOEXPERIMENT ""`, `variable GOFLAGS ""`, `variable GOARM64 "v8.0"`,
		`variable GO111MODULE ""`, `variable GOWORK ""`, "platform darwin arm64 25.2.0",
		`build "go.mod" ` + digestOf(stewardGoMod),
		`build "go.sum" missing`,
		`build "steward/main.go" ` + digestOf("package main\n\nfunc main() {}\n"),
		`settings "steward/main.go" ` + digestOf("package main\n\nfunc main() {}\n"),
		`step Check "Lint"`,
		"program git " + strings.Repeat("ab", 32),
		`file "source/lint.go" ` + digestOf("package source\n"),
		`file "source/rules/quotes.go" ` + digestOf("package rules\n"),
	}
	for key, verdict := range verdicts {
		if !slices.Equal(verdict.Inputs, want) {
			t.Errorf("the key's lines differ\n got:\n  %s\nwant:\n  %s", strings.Join(verdict.Inputs, "\n  "), strings.Join(want, "\n  "))
		}
		digest := sha256.Sum256([]byte(strings.Join(want, "\n") + "\n"))
		if key != hex.EncodeToString(digest[:]) || verdict.Key != key || verdict.Subject != "example verify Lint" ||
			verdict.RecordedBy != "steward verify" || verdict.Run.Commit != exampleCommit || verdict.Run.RunReason != "Local" || verdict.Run.Tree != "Committed" ||
			verdict.Reads == nil || len(verdict.Reads) != 0 || verdict.RecordedAtInMilliseconds <= fakeClockStart.UnixMilli() {
			t.Errorf("the verdict at %s says %+v", key, verdict)
		}
	}

	second := tree.verify(lintProject(kept, nil), nil, fakeClockStart.Add(time.Hour))
	expectExit(t, second, 0)
	expectReport(t, readLog(t, second), "Begin Verify", "Ended Lint Replayed", "Started Tests", "Ended Tests Passed", "End Passed")
	if from := replayedFrom(t, second, "Lint"); from == nil || from.Commit != exampleCommit || from.RunReason != report.RunReasonLocal ||
		from.RecordedAtInMilliseconds == 0 {
		t.Errorf("the replayed Lint names the run %+v", from)
	}
	if !strings.Contains(second.stdout, "Lint Replayed ") || !strings.Contains(second.stdout, "s, from the Local run of "+exampleCommit[:12]+"\n") {
		t.Errorf("standard output doesn't say Lint replayed and from what:\n%s", second.stdout)
	}
	if got := kept.list(); !slices.Equal(got, []string{"Lint", "Tests", "Tests"}) {
		t.Errorf("the steps ran %v", got)
	}
	// A replayed step is never kept again; its replay marks the verdict's file instead.
	if again := keptStepVerdicts(t, tree.store()); !equalVerdicts(again, verdicts) {
		t.Errorf("the replay kept its verdict again: %v", again)
	}
}

// equalVerdicts says whether two stores hold the same verdicts, each kept at the same moment.
func equalVerdicts(left map[string]keptStepVerdict, right map[string]keptStepVerdict) bool {
	if len(left) != len(right) {
		return false
	}
	for key, verdict := range left {
		if other, found := right[key]; !found || other.RecordedAtInMilliseconds != verdict.RecordedAtInMilliseconds {
			return false
		}
	}
	return true
}

// digestOf is the lowercase hex sha256 of text's bytes.
func digestOf(text string) string {
	digest := sha256.Sum256([]byte(text))
	return hex.EncodeToString(digest[:])
}

func TestAFileTheStepReadsChangingRunsItAgain(t *testing.T) {
	t.Parallel()
	tree := newStepVerdictTree(t)
	kept := &journal{}
	expectExit(t, tree.verify(lintProject(kept, nil), nil, time.Time{}), 0)
	// A file the step's globs don't match moves nothing.
	tree.write("other/notes.md", "more notes\n")
	expectExit(t, tree.verify(lintProject(kept, nil), nil, time.Time{}), 0)
	tree.write("source/rules/quotes.go", "package rules // changed\n")
	third := tree.verify(lintProject(kept, nil), nil, time.Time{})
	expectExit(t, third, 0)
	if got := kept.list(); !slices.Equal(got, []string{"Lint", "Tests", "Tests", "Lint", "Tests"}) {
		t.Errorf("the steps ran %v", got)
	}
	if !strings.Contains(third.stdout, "Lint runs: no kept green run of these inputs") {
		t.Errorf("the run doesn't say why Lint runs:\n%s", third.stdout)
	}
	// So does the steward's own build.
	tree.write("steward/main.go", "package main\n\nfunc main() { println() }\n")
	expectExit(t, tree.verify(lintProject(kept, nil), nil, time.Time{}), 0)
	if got := kept.list(); len(got) != 7 || got[5] != "Lint" {
		t.Errorf("a changed steward didn't rerun Lint: %v", got)
	}
}

// goldenProject is a project whose verify compares testdata/'s golden files, declaring that it reads testdata/, the
// step noting in kept that it ran and doing what golden does.
func goldenProject(kept *journal, golden func(*steward.Context) error) steward.Project {
	goldenStep := step(kept, "Golden", report.PhaseTest, golden)
	goldenStep.Reads = &steward.StepReads{Files: []string{"testdata/**"}}
	return verifyProject(goldenStep)
}

// writeGolden writes testdata/golden.txt in the step's root, as a test told to update its goldens does.
func writeGolden(content string) func(*steward.Context) error {
	return func(stepContext *steward.Context) error {
		return os.WriteFile(filepath.Join(stepContext.WorkingDirectory, "testdata", "golden.txt"), []byte(content), 0o644)
	}
}

// TestAStepThatRewritesAFileItReadsKeepsNoVerdict has a step rewrite the golden file its globs match and pass, as a
// test run told to update its goldens passes by writing them: that pass judged neither the golden before it nor the
// one after, so it keeps no verdict, and once the golden is put back as it was, the next verify runs the step rather
// than replaying it.
func TestAStepThatRewritesAFileItReadsKeepsNoVerdict(t *testing.T) {
	t.Parallel()
	tree := newStepVerdictTree(t)
	tree.write("testdata/golden.txt", "want 1\n")
	kept := &journal{}
	updated := tree.verify(goldenProject(kept, writeGolden("want 2\n")), nil, time.Time{})
	expectExit(t, updated, 0)
	if !strings.Contains(updated.stdout, "Golden's green verdict isn't kept: the files its globs match changed since its key read them: testdata/golden.txt changed\n") {
		t.Errorf("the updating run doesn't say why Golden's verdict isn't kept:\n%s", updated.stdout)
	}
	tree.write("testdata/golden.txt", "want 1\n")
	compared := tree.verify(goldenProject(kept, nil), nil, time.Time{})
	expectExit(t, compared, 0)
	if got := kept.list(); !slices.Equal(got, []string{"Golden", "Golden"}) {
		t.Errorf("the steps ran %v, want Golden run again on the golden put back:\n%s", got, compared.stdout)
	}
}

// TestAStepKeepsNothingOnceWhatItsGlobsMatchMoved has a step change testdata/, which its globs match, as it runs: a
// file rewritten, removed or added, and one rewritten at its size with its modification time set back, each keeps
// nothing and names the path, while a step that changes nothing there, or writes only outside its globs, keeps its
// verdict and the next verify replays it.
func TestAStepKeepsNothingOnceWhatItsGlobsMatchMoved(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// change changes the tree at root as the step runs, nil for none.
		change func(root string) error
		// says is how the run names the file that moved, empty for a step that keeps its verdict.
		says string
	}{
		{"Untouched", nil, ""},
		{"WrittenOutsideItsGlobs", func(root string) error {
			return os.WriteFile(filepath.Join(root, "other", "new.md"), []byte("new\n"), 0o644)
		}, ""},
		{"Rewritten", func(root string) error {
			return os.WriteFile(filepath.Join(root, "testdata", "golden.txt"), []byte("want 22\n"), 0o644)
		}, "testdata/golden.txt changed"},
		{"Removed", func(root string) error {
			return os.Remove(filepath.Join(root, "testdata", "golden.txt"))
		}, "testdata/golden.txt removed"},
		{"Added", func(root string) error {
			return os.WriteFile(filepath.Join(root, "testdata", "nested", "extra.txt"), []byte("want 3\n"), 0o644)
		}, "testdata/nested/extra.txt added"},
		// The same size and modification time leave the status change time, which the disk moves on every write.
		{"RewrittenWithItsTimeSetBack", func(root string) error {
			golden := filepath.Join(root, "testdata", "golden.txt")
			before, failure := os.Stat(golden)
			if failure != nil {
				return failure
			}
			if failure := os.WriteFile(golden, []byte("want 2\n"), 0o644); failure != nil {
				return failure
			}
			return os.Chtimes(golden, before.ModTime(), before.ModTime())
		}, "testdata/golden.txt changed"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			tree := newStepVerdictTree(t)
			tree.write("testdata/golden.txt", "want 1\n")
			makeDirectory(t, filepath.Join(tree.root, "testdata", "nested"))
			kept := &journal{}
			changing := goldenProject(kept, func(stepContext *steward.Context) error {
				if row.change == nil {
					return nil
				}
				return row.change(stepContext.WorkingDirectory)
			})
			first := tree.verify(changing, nil, time.Time{})
			expectExit(t, first, 0)
			verdicts := keptStepVerdicts(t, tree.store())
			if row.says != "" {
				want := "Golden's green verdict isn't kept: the files its globs match changed since its key read them: " + row.says + "\n"
				if len(verdicts) != 0 || !strings.Contains(first.stdout, want) {
					t.Errorf("the run kept %d verdicts, and doesn't say %q:\n%s", len(verdicts), want, first.stdout)
				}
				return
			}
			if len(verdicts) != 1 || strings.Contains(first.stdout, "isn't kept") {
				t.Fatalf("the run kept %d verdicts, want Golden's:\n%s", len(verdicts), first.stdout)
			}
			second := tree.verify(goldenProject(kept, nil), nil, time.Time{})
			expectExit(t, second, 0)
			if from := replayedFrom(t, second, "Golden"); from == nil {
				t.Errorf("Golden didn't replay its kept verdict:\n%s", second.stdout)
			}
		})
	}
}

// TestAStepNamingItsOwnInputsAfterItRunsIsHeldToTheFilesBeforeIt has a step whose own lines can't be named until it
// has run rewrite the golden file its globs match: the files its globs match are read before it runs all the same, so
// it keeps nothing, rather than a verdict keyed by the golden it wrote.
func TestAStepNamingItsOwnInputsAfterItRunsIsHeldToTheFilesBeforeIt(t *testing.T) {
	t.Parallel()
	tree := newStepVerdictTree(t)
	tree.write("testdata/golden.txt", "want 1\n")
	project := goldenProject(&journal{}, writeGolden("want 2\n"))
	asked := 0
	project.Verify.Steps[0].Reads.Lines = func(string) ([]string, error) {
		asked++
		if asked == 1 {
			return nil, errors.New("the tool's version is read as it runs")
		}
		return []string{`tool "1.0"`}, nil
	}
	ran := tree.verify(project, nil, time.Time{})
	expectExit(t, ran, 0)
	want := "Golden's green verdict isn't kept: the files its globs match changed since its key read them: testdata/golden.txt changed\n"
	if verdicts := keptStepVerdicts(t, tree.store()); len(verdicts) != 0 || asked != 2 || !strings.Contains(ran.stdout, want) {
		t.Errorf("the run kept %d verdicts, asked its lines %d times, and doesn't say %q:\n%s", len(verdicts), asked, want, ran.stdout)
	}
}

// TestAStepAlongsideAnotherThatWritesItsFilesKeepsNothing runs Vet, which reads source/, beside Writer, which declares
// nothing and rewrites a file under source/ while Vet runs: Vet ends green and keeps nothing, since what it judged may
// not be what its key read.
func TestAStepAlongsideAnotherThatWritesItsFilesKeepsNothing(t *testing.T) {
	t.Parallel()
	tree := newStepVerdictTree(t)
	written := make(chan struct{})
	vet := step(&journal{}, "Vet", report.PhaseCheck, func(stepContext *steward.Context) error {
		select {
		case <-written:
			return nil
		case <-stepContext.Done():
			return stepContext.Err()
		}
	})
	vet.Alongside, vet.Reads = true, &steward.StepReads{Files: []string{"source/**"}}
	writer := step(&journal{}, "Writer", report.PhaseCheck, func(stepContext *steward.Context) error {
		defer close(written)
		return os.WriteFile(filepath.Join(stepContext.WorkingDirectory, "source", "lint.go"), []byte("package source // rewritten\n"), 0o644)
	})
	writer.Alongside = true
	ran := tree.verify(verifyProject(vet, writer), nil, time.Time{})
	expectExit(t, ran, 0)
	want := "Vet's green verdict isn't kept: the files its globs match changed since its key read them: source/lint.go changed\n"
	if verdicts := keptStepVerdicts(t, tree.store()); len(verdicts) != 0 || !strings.Contains(ran.stdout, want) {
		t.Errorf("the run kept %d verdicts, and doesn't say %q:\n%s", len(verdicts), want, ran.stdout)
	}
}

func TestARedStepKeepsNothing(t *testing.T) {
	t.Parallel()
	tree := newStepVerdictTree(t)
	failed := tree.verify(lintProject(&journal{}, func(*steward.Context) error { return errors.New("a rule broke") }), nil, time.Time{})
	expectExit(t, failed, 1)
	reported := tree.verify(lintProject(&journal{}, func(stepContext *steward.Context) error {
		return stepContext.Failure(report.Failure{Message: "a rule broke, said and returned nil"})
	}), nil, time.Time{})
	expectExit(t, reported, 1)
	if verdicts := keptStepVerdicts(t, tree.store()); len(verdicts) != 0 {
		t.Errorf("a red step kept %v", verdicts)
	}
}

func TestAStepThatDeclaresNothingNeverReplays(t *testing.T) {
	t.Parallel()
	tree := newStepVerdictTree(t)
	kept := &journal{}
	project := verifyProject(step(kept, "Tests", report.PhaseTest, nil))
	expectExit(t, tree.verify(project, nil, time.Time{}), 0)
	second := tree.verify(project, nil, time.Time{})
	expectExit(t, second, 0)
	if got := kept.list(); !slices.Equal(got, []string{"Tests", "Tests"}) || strings.Contains(second.stdout, "runs:") {
		t.Errorf("a step declaring nothing ran %v, saying\n%s", got, second.stdout)
	}
	if verdicts := keptStepVerdicts(t, tree.store()); len(verdicts) != 0 {
		t.Errorf("a step declaring nothing kept %v", verdicts)
	}
}

// TestWhatAStepReadsOfTheRunMustReadTheSame keeps a step that reads its run reason and one of the project's variables,
// and holds its verdict to a run that reads both the same: another run reason or another value runs it, a variable
// unset reads apart from one set to nothing, and a step that reads none replays across run reasons.
func TestWhatAStepReadsOfTheRunMustReadTheSame(t *testing.T) {
	t.Parallel()
	tree := newStepVerdictTree(t)
	kept := &journal{}
	reading := lintProject(kept, func(stepContext *steward.Context) error {
		stepContext.RunReason()
		stepContext.Variable("EXAMPLE_TIER")
		return nil
	})
	expectExit(t, tree.verify(reading, map[string]string{"EXAMPLE_TIER": ""}, time.Time{}), 0)
	verdicts := keptStepVerdicts(t, tree.store())
	for _, verdict := range verdicts {
		if len(verdict.Reads) != 2 || verdict.Reads[0].Name != "STEWARD_RUN_REASON" || verdict.Reads[0].Value == nil || *verdict.Reads[0].Value != "Local" ||
			verdict.Reads[1].Name != "EXAMPLE_TIER" || verdict.Reads[1].Value == nil || *verdict.Reads[1].Value != "" {
			t.Errorf("the verdict's reads are %+v", verdict.Reads)
		}
	}
	unset := tree.verify(reading, nil, time.Time{})
	expectExit(t, unset, 0)
	if !strings.Contains(unset.stdout, "Lint runs: the kept run read EXAMPLE_TIER as , and this run reads unset") {
		t.Errorf("a run reading the variable unset doesn't say why Lint runs:\n%s", unset.stdout)
	}
	preview := tree.verify(reading, map[string]string{"EXAMPLE_TIER": "", "STEWARD_RUN_REASON": "Preview"}, time.Time{})
	expectExit(t, preview, 0)
	if !strings.Contains(preview.stdout, "Lint runs: the kept run read STEWARD_RUN_REASON as Local, and this run reads Preview") {
		t.Errorf("a Preview doesn't say why Lint runs:\n%s", preview.stdout)
	}
	// A key holds one verdict, the last kept, so the Preview's answers a Preview reading the same.
	expectExit(t, tree.verify(reading, map[string]string{"EXAMPLE_TIER": "", "STEWARD_RUN_REASON": "Preview"}, time.Time{}), 0)
	if got := kept.list(); !slices.Equal(got, []string{"Lint", "Tests", "Lint", "Tests", "Lint", "Tests", "Tests"}) {
		t.Errorf("the steps ran %v", got)
	}

	// A step that reads nothing of the run replays what a Local run kept on a Preview.
	quiet := newStepVerdictTree(t)
	expectExit(t, quiet.verify(lintProject(&journal{}, nil), nil, time.Time{}), 0)
	replayed := quiet.verify(lintProject(&journal{}, nil), map[string]string{"STEWARD_RUN_REASON": "Preview"}, time.Time{})
	expectExit(t, replayed, 0)
	if from := replayedFrom(t, replayed, "Lint"); from == nil || from.RunReason != report.RunReasonLocal {
		t.Errorf("a Preview didn't replay the Local run's Lint: %+v\n%s", from, replayed.stdout)
	}
}

// TestEachRunReasonKeepsAndReplaysAsTheContractSays keeps on every run reason that names its commit, replays on
// Integrate, Preview, Local and Integrated, never on Warm or ReleaseCandidate, and under STEWARD_REPLAY=None reads
// nothing kept and still keeps.
func TestEachRunReasonKeepsAndReplaysAsTheContractSays(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		variables map[string]string
		replays   bool
		says      string
	}{
		{"Local", nil, true, ""},
		{"Integrate", map[string]string{"STEWARD_RUN_REASON": "Integrate"}, true, ""},
		{"Preview", map[string]string{"STEWARD_RUN_REASON": "Preview"}, true, ""},
		{"Integrated", map[string]string{"STEWARD_RUN_REASON": "Integrated"}, true, ""},
		{"Warm", map[string]string{"STEWARD_RUN_REASON": "Warm"}, false, "Lint runs: a Warm run runs every step, and compares what replay would have answered"},
		{"ReleaseCandidate", map[string]string{"STEWARD_RUN_REASON": "ReleaseCandidate", "STEWARD_BASE_COMMIT": exampleCommit}, false, "Lint runs: a ReleaseCandidate run runs every step"},
		{"ReplayNone", map[string]string{"STEWARD_REPLAY": "None"}, false, "Lint runs: STEWARD_REPLAY is None, so nothing kept is read"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			tree := newStepVerdictTree(t)
			kept := &journal{}
			first := tree.verify(lintProject(kept, nil), row.variables, time.Time{})
			expectExit(t, first, 0)
			if verdicts := keptStepVerdicts(t, tree.store()); len(verdicts) != 1 {
				t.Fatalf("the run kept %d step verdicts, want 1\n%s", len(verdicts), first.stdout)
			}
			second := tree.verify(lintProject(kept, nil), row.variables, fakeClockStart.Add(time.Minute))
			expectExit(t, second, 0)
			ranLint := slices.Equal(kept.list(), []string{"Lint", "Tests", "Lint", "Tests"})
			if ranLint == row.replays {
				t.Errorf("the second run ran %v, and replays is %v\n%s", kept.list(), row.replays, second.stdout)
			}
			if row.says != "" && !strings.Contains(second.stdout, row.says) {
				t.Errorf("the second run doesn't say %q:\n%s", row.says, second.stdout)
			}
		})
	}
}

// TestAWarmRunNamesAKeyTooSmall keeps a green Lint, then has a Warm run find it failing fresh where the kept verdict
// would have replayed it: the step records a Failure naming its key too small and the run it would have replayed from.
func TestAWarmRunNamesAKeyTooSmall(t *testing.T) {
	t.Parallel()
	tree := newStepVerdictTree(t)
	expectExit(t, tree.verify(lintProject(&journal{}, nil), nil, time.Time{}), 0)
	warm := tree.verify(lintProject(&journal{}, func(*steward.Context) error { return errors.New("a rule broke") }),
		map[string]string{"STEWARD_RUN_REASON": "Warm"}, time.Time{})
	expectExit(t, warm, 1)
	want := "replay would have answered Lint green from the Local run of " + exampleCommit[:12] + ", and it failed fresh: its key is too small to see what changed"
	var failures []string
	for _, read := range readLog(t, warm).Objects {
		if failure, isFailure := read.Object.(report.Failure); isFailure {
			failures = append(failures, failure.Message)
		}
	}
	if !slices.Equal(failures, []string{want, "a rule broke"}) {
		t.Errorf("the Warm run's failures are %q", failures)
	}
}

func TestADamagedVerdictIsAMissAndTheStepRuns(t *testing.T) {
	t.Parallel()
	tree := newStepVerdictTree(t)
	kept := &journal{}
	expectExit(t, tree.verify(lintProject(kept, nil), nil, time.Time{}), 0)
	var key string
	for each := range keptStepVerdicts(t, tree.store()) {
		key = each
	}
	path := filepath.Join(tree.store(), key+".json")
	text, failure := os.ReadFile(path)
	if failure != nil {
		t.Fatal(failure)
	}
	// One byte of the JSON changed by hand leaves the digest line naming other bytes.
	if failure := os.WriteFile(path, bytes.Replace(text, []byte(`"Local"`), []byte(`"Warm" `), 1), 0o644); failure != nil {
		t.Fatal(failure)
	}
	second := tree.verify(lintProject(kept, nil), nil, time.Time{})
	expectExit(t, second, 0)
	if !strings.Contains(second.stdout, "Lint runs: the kept verdict "+key[:12]+" is no verdict: it doesn't hold the digest of its verdict") {
		t.Errorf("standard output doesn't name the damaged entry:\n%s", second.stdout)
	}
	if got := kept.list(); !slices.Equal(got, []string{"Lint", "Tests", "Lint", "Tests"}) {
		t.Errorf("the steps ran %v", got)
	}
	// The green run kept it whole again.
	if verdicts := keptStepVerdicts(t, tree.store()); verdicts[key].Run.RunReason != "Local" {
		t.Errorf("the store holds %+v", verdicts)
	}
}

// lastUsed is when the file of the verdict kept in directory under key was last modified, which is its last use.
func lastUsed(t *testing.T, directory string, key string) time.Time {
	t.Helper()
	information, failure := os.Stat(filepath.Join(directory, key+".json"))
	if failure != nil {
		t.Fatal(failure)
	}
	return information.ModTime()
}

// expectMarkedWithin holds the file of the verdict kept in directory under key to a last use set by a run whose clock
// started at started: at or after it, and within the minute the run's ticking clock reaches.
func expectMarkedWithin(t *testing.T, directory string, key string, started time.Time, why string) {
	t.Helper()
	if used := lastUsed(t, directory, key); used.Before(started) || used.After(started.Add(time.Minute)) {
		t.Errorf("%s, the verdict's file was last used at %s, want the replaying run's moment, %s", why, used, started)
	}
}

// TestAStepVerdictReplaysHoweverLongAgoItWasKeptAndOnlyAnUnusedOneIsPruned keeps Lint's verdict and one of other
// inputs 400 days before the case's moment: Lint replays 8 days on and 390 days on, each replay setting its verdict's file's time
// to the run's, and the other's file is left as it was; then a run that keeps a third verdict prunes the other, unused
// past 30 days, and keeps Lint's, kept long ago and replayed within them. Every run's clock is before the machine's own,
// so a file a run writes reads as after that run's now, which a prune leaves.
func TestAStepVerdictReplaysHoweverLongAgoItWasKeptAndOnlyAnUnusedOneIsPruned(t *testing.T) {
	t.Parallel()
	tree := newStepVerdictTree(t)
	kept := &journal{}
	longAgo := fakeClockStart.Add(-400 * 24 * time.Hour)
	expectExit(t, tree.verify(lintProject(kept, nil), nil, longAgo), 0)
	var first string
	for each := range keptStepVerdicts(t, tree.store()) {
		first = each
	}
	tree.write("source/lint.go", "package source // other\n")
	expectExit(t, tree.verify(lintProject(kept, nil), nil, longAgo.Add(time.Minute)), 0)
	tree.write("source/lint.go", "package source\n")
	var other string
	for each := range keptStepVerdicts(t, tree.store()) {
		if each != first {
			other = each
		}
	}
	// The prune judges each by its file's modification time, so each file is given the moment its run kept it at on the
	// run's clock.
	for _, key := range []string{first, other} {
		if failure := os.Chtimes(filepath.Join(tree.store(), key+".json"), longAgo, longAgo); failure != nil {
			t.Fatal(failure)
		}
	}

	for _, days := range []int{8, 390} {
		at := longAgo.Add(time.Duration(days) * 24 * time.Hour)
		replayed := tree.verify(lintProject(kept, nil), nil, at)
		expectExit(t, replayed, 0)
		if from := replayedFrom(t, replayed, "Lint"); from == nil || int64(from.RecordedAtInMilliseconds) >= longAgo.Add(time.Minute).UnixMilli() {
			t.Errorf("%d days on Lint didn't replay the verdict kept %d days before: %+v\n%s", days, days, from, replayed.stdout)
		}
		expectMarkedWithin(t, tree.store(), first, at, strconv.Itoa(days)+" days on")
		if used := lastUsed(t, tree.store(), other); !used.Equal(longAgo) {
			t.Errorf("%d days on, the verdict no run replayed was last used at %s, want %s", days, used, longAgo)
		}
	}
	// A replayed step is never kept again, so Lint's verdict still says the run that ran it.
	if verdicts := keptStepVerdicts(t, tree.store()); verdicts[first].RecordedAtInMilliseconds >= longAgo.Add(time.Minute).UnixMilli() {
		t.Errorf("a replay kept Lint's verdict again: %+v", verdicts[first])
	}

	tree.write("source/lint.go", "package source // third\n")
	expectExit(t, tree.verify(lintProject(kept, nil), nil, fakeClockStart), 0)
	verdicts := keptStepVerdicts(t, tree.store())
	if _, stays := verdicts[first]; !stays || len(verdicts) != 2 {
		t.Errorf("the prune left %v, want Lint's verdict, replayed 10 days before, and the third", verdicts)
	}
	if _, stays := verdicts[other]; stays {
		t.Error("the verdict no run replayed in 400 days wasn't pruned")
	}
	// The prune stamped the store with the moment its pass started, in milliseconds since 1970, and a line feed.
	stamp, failure := os.ReadFile(filepath.Join(tree.store(), "pruned"))
	if failure != nil {
		t.Fatal(failure)
	}
	if milliseconds, failure := strconv.ParseInt(strings.TrimSuffix(string(stamp), "\n"), 10, 64); failure != nil ||
		!strings.HasSuffix(string(stamp), "\n") || milliseconds < fakeClockStart.UnixMilli() {
		t.Errorf("the prune's stamp is %q", stamp)
	}
}

func TestTheStoreIsTheVerdictsDirectoryOrAnIgnoredCache(t *testing.T) {
	t.Parallel()
	tree := newStepVerdictTree(t)
	directory := t.TempDir()
	kept := &journal{}
	expectExit(t, tree.verify(lintProject(kept, nil), map[string]string{"STEWARD_VERDICTS_DIRECTORY": directory}, time.Time{}), 0)
	if verdicts := keptStepVerdicts(t, directory); len(verdicts) != 1 {
		t.Errorf("STEWARD_VERDICTS_DIRECTORY holds %v", verdicts)
	}
	if verdicts := keptStepVerdicts(t, tree.store()); len(verdicts) != 0 {
		t.Errorf("the checkout's store holds %v though STEWARD_VERDICTS_DIRECTORY was set", verdicts)
	}
	second := tree.verify(lintProject(kept, nil), map[string]string{"STEWARD_VERDICTS_DIRECTORY": directory}, time.Time{})
	if from := replayedFrom(t, second, "Lint"); from == nil {
		t.Errorf("Lint didn't replay from STEWARD_VERDICTS_DIRECTORY:\n%s", second.stdout)
	}

	unignored := newStepVerdictTree(t)
	unignored.ignored = false
	first := unignored.verify(lintProject(&journal{}, nil), nil, time.Time{})
	expectExit(t, first, 0)
	if !strings.Contains(first.stdout, "STEWARD_VERDICTS_DIRECTORY is unset and the checkout the store would be kept in doesn't ignore .cache/steward/verdicts/steps") {
		t.Errorf("a store git doesn't ignore isn't said:\n%s", first.stdout)
	}
	if verdicts := keptStepVerdicts(t, unignored.store()); len(verdicts) != 0 {
		t.Errorf("a store git doesn't ignore holds %v", verdicts)
	}
}

// rewriteKeptRun rewrites the run of the one verdict the store holds through change, its digest line made again over
// the new body, as a verdict kept by another steward would read, and answers its key.
func rewriteKeptRun(t *testing.T, store string, change func(run map[string]any)) string {
	t.Helper()
	var key string
	for each := range keptStepVerdicts(t, store) {
		key = each
	}
	path := filepath.Join(store, key+".json")
	text, failure := os.ReadFile(path)
	if failure != nil {
		t.Fatal(failure)
	}
	_, body, _ := bytes.Cut(text, []byte("\n"))
	var verdict map[string]any
	if failure := json.Unmarshal(body, &verdict); failure != nil {
		t.Fatal(failure)
	}
	run, isObject := verdict["run"].(map[string]any)
	if !isObject {
		t.Fatalf("the verdict's run is %v", verdict["run"])
	}
	change(run)
	rewritten, failure := json.Marshal(verdict)
	if failure != nil {
		t.Fatal(failure)
	}
	if failure := os.WriteFile(path, append([]byte("sha256 "+digestOf(string(rewritten))+"\n"), rewritten...), 0o644); failure != nil {
		t.Fatal(failure)
	}
	return key
}

// TestAReplayedStepNamesWhetherTheKeptRunsTreeHeldUncommittedChanges keeps Lint's verdict with each tree its keeper
// can say, and the replay names the run it came from with what that run's tree held: nothing more for a Committed
// tree, "with uncommitted changes" for an Uncommitted one, and "which may have held uncommitted changes" for one the
// keeper couldn't say and for a verdict kept with no tree, which reads as Unknown, never as Committed. A tree outside
// the contract's makes the verdict none.
func TestAReplayedStepNamesWhetherTheKeptRunsTreeHeldUncommittedChanges(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		said   steward.StepVerdictTree
		kept   string
		drops  bool
		ending string
	}{
		{"Committed", steward.StepVerdictTreeCommitted, "Committed", false, ""},
		{"Uncommitted", steward.StepVerdictTreeUncommitted, "Uncommitted", false, " with uncommitted changes"},
		{"UnsaidIsUnknown", "", "Unknown", false, ", which may have held uncommitted changes"},
		{"KeptWithNoTree", steward.StepVerdictTreeCommitted, "Committed", true, ", which may have held uncommitted changes"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			tree := newStepVerdictTree(t)
			tree.tree = row.said
			kept := &journal{}
			expectExit(t, tree.verify(lintProject(kept, nil), nil, time.Time{}), 0)
			for _, verdict := range keptStepVerdicts(t, tree.store()) {
				if verdict.Run.Tree != row.kept {
					t.Errorf("the verdict keeps the tree %q, want %q", verdict.Run.Tree, row.kept)
				}
			}
			if row.drops {
				rewriteKeptRun(t, tree.store(), func(run map[string]any) { delete(run, "tree") })
			}
			again := tree.verify(lintProject(kept, nil), nil, time.Time{})
			expectExit(t, again, 0)
			if got := kept.list(); !slices.Equal(got, []string{"Lint", "Tests", "Tests"}) {
				t.Errorf("the steps ran %v", got)
			}
			if !strings.Contains(again.stdout, "s, from the Local run of "+exampleCommit[:12]+row.ending+"\n") {
				t.Errorf("the replayed Lint doesn't end %q:\n%s", row.ending, again.stdout)
			}
		})
	}

	tree := newStepVerdictTree(t)
	kept := &journal{}
	expectExit(t, tree.verify(lintProject(kept, nil), nil, time.Time{}), 0)
	key := rewriteKeptRun(t, tree.store(), func(run map[string]any) { run["tree"] = "Clean" })
	again := tree.verify(lintProject(kept, nil), nil, time.Time{})
	expectExit(t, again, 0)
	if !strings.Contains(again.stdout, "Lint runs: the kept verdict "+key[:12]+" is no verdict: its run names a tree that isn't one of the contract's") {
		t.Errorf("a verdict naming a tree outside the contract's isn't said as none:\n%s", again.stdout)
	}
}

// TestAVerdictsDirectoryInsideTheTreeIsRefused refuses, exit 2 and naming the variable, a STEWARD_VERDICTS_DIRECTORY
// that is the project's root or a folder under it, named relative or absolute, through the root's real path, through
// a link outside the tree that leads into it, through another case of the root's letters on a file system that folds
// case, or through a firmlink of macOS's data volume, each row that needs what the machine lacks skipping and saying
// why; and takes one outside the tree, a link inside the tree that leads out of it among them, since links are
// resolved and a write through that one changes nothing in the tree.
func TestAVerdictsDirectoryInsideTheTreeIsRefused(t *testing.T) {
	t.Parallel()
	refusedSays := "STEWARD_VERDICTS_DIRECTORY names a directory inside the tree"
	for _, row := range []struct {
		name    string
		refused bool
		// directory makes the directory to name, given the root and a folder outside it.
		directory func(t *testing.T, root string, outside string) string
	}{
		{"TheRoot", true, func(*testing.T, string, string) string { return "." }},
		{"AFolderRelative", true, func(t *testing.T, root string, _ string) string {
			makeDirectory(t, filepath.Join(root, "kept", "verdicts"))
			return "kept/verdicts"
		}},
		{"AFolderAbsolute", true, func(t *testing.T, root string, _ string) string {
			makeDirectory(t, filepath.Join(root, "kept"))
			return filepath.Join(root, "kept")
		}},
		{"AFolderThroughTheRootsRealPath", true, func(t *testing.T, root string, _ string) string {
			makeDirectory(t, filepath.Join(root, "kept"))
			real, failure := filepath.EvalSymlinks(root)
			if failure != nil {
				t.Fatal(failure)
			}
			return filepath.Join(real, "kept")
		}},
		{"ALinkOutsideLeadingIn", true, func(t *testing.T, root string, outside string) string {
			makeDirectory(t, filepath.Join(root, "kept"))
			link := filepath.Join(outside, "verdicts")
			if failure := os.Symlink(filepath.Join(root, "kept"), link); failure != nil {
				t.Fatal(failure)
			}
			return link
		}},
		// A file system that folds case names the root by every spelling of its letters, and no link says so.
		{"AFolderThroughAnotherCaseOfTheRoot", true, func(t *testing.T, root string, _ string) string {
			makeDirectory(t, filepath.Join(root, "kept"))
			other := filepath.Join(filepath.Dir(root), strings.ToLower(filepath.Base(root)))
			if !sameDirectory(t, other, root) {
				t.Skip("the file system is case-sensitive, so no other case of its letters names the root")
			}
			return filepath.Join(other, "kept")
		}},
		// macOS names its data volume's folders through firmlinks too, which are no symbolic links, so resolving links
		// leaves this spelling of the root as it is.
		{"AFolderThroughAFirmlinkToTheRoot", true, func(t *testing.T, root string, _ string) string {
			makeDirectory(t, filepath.Join(root, "kept"))
			real, failure := filepath.EvalSymlinks(root)
			if failure != nil {
				t.Fatal(failure)
			}
			other := filepath.Join("/System/Volumes/Data", real)
			if !sameDirectory(t, other, root) {
				t.Skip("no firmlink of a data volume names the root another way on this machine")
			}
			return filepath.Join(other, "kept")
		}},
		{"AFolderOutside", false, func(_ *testing.T, _ string, outside string) string { return outside }},
		{"ALinkInsideLeadingOut", false, func(t *testing.T, root string, outside string) string {
			if failure := os.Symlink(outside, filepath.Join(root, "verdicts")); failure != nil {
				t.Fatal(failure)
			}
			return "verdicts"
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			// The root's name holds letters, so another case of them can name it.
			root, outside := filepath.Join(t.TempDir(), "Project"), t.TempDir()
			makeDirectory(t, root)
			kept := &journal{}
			result := runCommand(t, verifyProject(step(kept, "Tests", report.PhaseTest, nil)), setup{
				arguments: []string{"verify"}, directory: root,
				variables: map[string]string{"STEWARD_VERDICTS_DIRECTORY": row.directory(t, root, outside)},
			})
			if !row.refused {
				expectExit(t, result, 0)
				return
			}
			expectExit(t, result, 2)
			if !strings.Contains(result.stderr, refusedSays) || len(kept.list()) > 0 {
				t.Errorf("ran %v, and standard error doesn't say %q:\n%s", kept.list(), refusedSays, result.stderr)
			}
		})
	}
}

// sameDirectory says whether other is there and is the same directory as root, by identity rather than by name.
func sameDirectory(t *testing.T, other string, root string) bool {
	t.Helper()
	otherInformation, failure := os.Stat(other)
	if failure != nil {
		return false
	}
	rootInformation, failure := os.Stat(root)
	if failure != nil {
		t.Fatal(failure)
	}
	return os.SameFile(otherInformation, rootInformation)
}

// makeDirectory makes directory and every directory above it.
func makeDirectory(t *testing.T, directory string) {
	t.Helper()
	if failure := os.MkdirAll(directory, 0o755); failure != nil {
		t.Fatal(failure)
	}
}

func TestAToolchainWhoseVersionWasntReadKeepsNothing(t *testing.T) {
	t.Parallel()
	tree := newStepVerdictTree(t)
	project := lintProject(&journal{}, nil)
	project.Toolchains = map[string]string{"go": "1.27.4"}
	ran := tree.verify(project, nil, time.Time{})
	expectExit(t, ran, 0)
	if !strings.Contains(ran.stdout, "no step verdict is kept or replayed: go's version wasn't read") {
		t.Errorf("standard output doesn't say why nothing is kept:\n%s", ran.stdout)
	}
	if verdicts := keptStepVerdicts(t, tree.store()); len(verdicts) != 0 {
		t.Errorf("an unkeyed run kept %v", verdicts)
	}
}

func TestStepsAlongsideEachOtherReplayAtTheirTurn(t *testing.T) {
	t.Parallel()
	tree := newStepVerdictTree(t)
	kept := &journal{}
	project := func() steward.Project {
		vet := step(kept, "Vet", report.PhaseCheck, nil)
		vet.Alongside, vet.Reads = true, &steward.StepReads{Files: []string{"source/**/*.go"}}
		format := step(kept, "Format", report.PhaseCheck, nil)
		format.Alongside = true
		return verifyProject(vet, format)
	}
	expectExit(t, tree.verify(project(), nil, time.Time{}), 0)
	second := tree.verify(project(), nil, time.Time{})
	expectExit(t, second, 0)
	expectReport(t, readLog(t, second), "Begin Verify", "Ended Vet Replayed", "Started Format", "Ended Format Passed", "End Passed")
}

// TestADeclarationOutsideTheRulesRefusesEveryRun refuses, on verify and describe alike, a step declaring what it reads
// in the Measure phase, a glob naming a file alone, a variable the project doesn't declare, and a program with a slash.
func TestADeclarationOutsideTheRulesRefusesEveryRun(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		phase report.Phase
		reads steward.StepReads
		says  string
	}{
		{"Measure", report.PhaseMeasure, steward.StepReads{}, "a step of the Measure phase declares nothing"},
		{"FileAlone", report.PhaseCheck, steward.StepReads{Files: []string{"go.mod"}}, `names files by "go.mod"`},
		{"FolderByGlob", report.PhaseCheck, steward.StepReads{Files: []string{"source/*/**"}}, `names a folder by a part that is no folder's name: "*"`},
		{"PatternUnread", report.PhaseCheck, steward.StepReads{Files: []string{"src/*.[ch"}}, `"src/*.[ch" names files by "*.[ch", a pattern that can't be read`},
		{"UndeclaredVariable", report.PhaseCheck, steward.StepReads{Variables: []string{"HOME"}}, "HOME, which isn't one of the project's own variables"},
		{"ProgramPath", report.PhaseCheck, steward.StepReads{Programs: []string{"/usr/bin/git"}}, "a program is a name the path finds"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			declaring := step(&journal{}, "Declares", row.phase, nil)
			declaring.Reads = &row.reads
			project := steward.Project{Name: "example", Verify: &steward.Command{Steps: []steward.Step{step(&journal{}, "Lint", report.PhaseCheck, nil)}}}
			if row.phase == report.PhaseMeasure {
				project.Measure = &steward.Command{Steps: []steward.Step{declaring}}
			} else {
				project.Verify.Steps = append(project.Verify.Steps, declaring)
			}
			for _, command := range []string{"verify", "describe"} {
				result := runCommand(t, project, setup{arguments: []string{command}})
				expectExit(t, result, 2)
				if !strings.Contains(result.stderr, "step \"Declares\" ") || !strings.Contains(result.stderr, row.says) {
					t.Errorf("%s refused saying\n%s", command, result.stderr)
				}
			}
		})
	}
}

// TestNoToolIsHandedTheVerdictsDirectory runs a tool on a run handed STEWARD_VERDICTS_DIRECTORY, and the tool's
// variables hold every other of the run's but that one, so no tool's write lands on a step verdict.
func TestNoToolIsHandedTheVerdictsDirectory(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	var handed []string
	tools := steward.ToolRunner{
		Find: func(name string) (string, error) { return "/bin/" + name, nil },
		Run: func(_ context.Context, command steward.ToolCommand) (steward.ToolExit, error) {
			handed = command.Variables
			return steward.ToolExit{}, nil
		},
	}
	project := verifyProject(step(&journal{}, "Lint", report.PhaseCheck, func(stepContext *steward.Context) error {
		_, failure := stepContext.RunTool(steward.Tool{Name: "lint", Variables: map[string]string{"STEWARD_VERDICTS_DIRECTORY": directory}})
		return failure
	}))
	result := runCommand(t, project, setup{arguments: []string{"verify"}, tools: tools, variables: map[string]string{
		"STEWARD_VERDICTS_DIRECTORY": directory, "EXAMPLE_KEPT": "yes",
	}})
	expectExit(t, result, 0)
	if !slices.Contains(handed, "EXAMPLE_KEPT=yes") || slices.ContainsFunc(handed, func(variable string) bool {
		return strings.HasPrefix(variable, "STEWARD_VERDICTS_DIRECTORY=")
	}) {
		t.Errorf("the tool was handed %q", handed)
	}
}

// TestAStepVerdictIsSharedByEveryWorktree keys and keeps a step's verdict through the machine's own git and go, sealed
// from the machine's setup: a verify in a linked worktree keeps it in the main checkout's .cache, which the tree
// ignores, keyed by the steward's build as go list names it for the package go.mod's steward tool line names, its tree
// Committed since the worktree holds what its HEAD commits; a verify of the same tree in the main checkout replays it; and once the whole-verify verdict a Local run keeps answers too, every step replays from that,
// naming no run, and no step verdict is read.
func TestAStepVerdictIsSharedByEveryWorktree(t *testing.T) {
	checkout := newVerdictCheckout(t, "/.cache/\n")
	if _, failure := exec.LookPath("go"); failure != nil {
		t.Skipf("a step verdict's build is read by the machine's own go, and it has none: %v", failure)
	}
	checkout.variables["GOPROXY"] = "off"
	checkout.variables["GOFLAGS"] = "-mod=mod"
	checkout.write(checkout.directory, "go.mod", stewardGoMod)
	checkout.write(checkout.directory, "steward/main.go", "package main\n\nimport \"example.com/example/internal/checks\"\n\nfunc main() { checks.Run() }\n")
	checkout.write(checkout.directory, "internal/checks/checks.go", "package checks\n\nfunc Run() {}\n")
	checkout.write(checkout.directory, "source/lint.go", "package source\n")
	checkout.commit(checkout.directory)
	worktree := filepath.Join(t.TempDir(), "lane")
	checkout.git(checkout.directory, "worktree", "add", "--quiet", "--detach", worktree)

	kept := &journal{}
	run := func(directory string, keepsWhole bool, at time.Duration) ran {
		given := setup{
			arguments: []string{"verify", "--report", "Log"}, variables: checkout.variables, directory: directory,
			stepVerdicts: steward.StepVerdictKeeper{Read: steward.ReadStepVerdictSources}, clock: fakeClockFrom(fakeClockStart.Add(at)),
		}
		if keepsWhole {
			given.verdicts = steward.VerdictKeeper{Inputs: steward.ReadCheckoutInputs}
		}
		return runCommand(t, lintProject(kept, nil), given)
	}
	first := run(worktree, false, 0)
	expectExit(t, first, 0)
	store := filepath.Join(checkout.directory, ".cache", "steward", "verdicts", "steps")
	verdicts := keptStepVerdicts(t, store)
	if len(verdicts) != 1 {
		t.Fatalf("the main checkout's store holds %d step verdicts, want 1\n%s", len(verdicts), first.stdout)
	}
	for _, verdict := range verdicts {
		if verdict.Run.Tree != "Committed" {
			t.Errorf("a worktree at its HEAD keeps the tree %q, want Committed", verdict.Run.Tree)
		}
		for _, want := range []string{
			`build "go.mod" ` + digestOf(stewardGoMod),
			`build "go.sum" missing`,
			`build "internal/checks/checks.go" ` + digestOf("package checks\n\nfunc Run() {}\n"),
			`settings "steward/main.go" `,
			`file "source/lint.go" ` + digestOf("package source\n"),
		} {
			if !slices.ContainsFunc(verdict.Inputs, func(line string) bool { return strings.HasPrefix(line, want) }) {
				t.Errorf("the key's lines hold no %q:\n  %s", want, strings.Join(verdict.Inputs, "\n  "))
			}
		}
	}
	if _, failure := os.Stat(filepath.Join(worktree, ".cache")); !errors.Is(failure, os.ErrNotExist) {
		t.Errorf("the worktree holds a .cache of its own: %v", failure)
	}

	second := run(checkout.directory, true, time.Minute)
	expectExit(t, second, 0)
	if from := replayedFrom(t, second, "Lint"); from == nil || from.RunReason != report.RunReasonLocal {
		t.Errorf("the main checkout didn't replay the worktree's Lint: %+v\n%s", from, second.stdout)
	}
	third := run(checkout.directory, true, 2*time.Minute)
	expectExit(t, third, 0)
	expectReport(t, readLog(t, third), "Begin Verify", "Ended Lint Replayed", "Ended Tests Replayed", "End Passed")
	if from := replayedFrom(t, third, "Lint"); from != nil || strings.Contains(third.stdout, "Lint runs:") {
		t.Errorf("a verify the whole-verify verdict answered read a step verdict: %+v\n%s", from, third.stdout)
	}
	if got := kept.list(); !slices.Equal(got, []string{"Lint", "Tests", "Tests"}) {
		t.Errorf("the steps ran %v", got)
	}

	// A steward go list can't name keeps and replays nothing, saying why.
	checkout.write(worktree, "steward/main.go", "package main\n\nimport \"example.com/missing\"\n\nfunc main() { missing.Run() }\n")
	broken := run(worktree, false, 3*time.Minute)
	expectExit(t, broken, 0)
	if !strings.Contains(broken.stdout, "no step verdict is kept or replayed: the steward's build can't be named: go list") {
		t.Errorf("a steward go list can't name isn't said:\n%s", broken.stdout)
	}
}

// TestTheStewardsBuildIsTheToolLinesPackage reads a step verdict's sources through the machine's own git and go, sealed
// from the machine's setup, for a steward at go/command/steward, the package go.mod's steward tool line names: go list
// walks that package and what it imports, and never the root's steward/ folder, which here holds a settings file and
// a stray main.go of its own.
func TestTheStewardsBuildIsTheToolLinesPackage(t *testing.T) {
	checkout := newVerdictCheckout(t, "/.cache/\n")
	if _, failure := exec.LookPath("go"); failure != nil {
		t.Skipf("a step verdict's build is read by the machine's own go, and it has none: %v", failure)
	}
	checkout.variables["GOPROXY"] = "off"
	checkout.variables["GOFLAGS"] = "-mod=mod"
	checkout.write(checkout.directory, "go.mod", "module example.com/example\n\ngo 1.27\n\ntool example.com/example/go/command/steward\n")
	checkout.write(checkout.directory, "go/command/steward/main.go", "package main\n\nimport \"example.com/example/internal/checks\"\n\nfunc main() { checks.Run() }\n")
	checkout.write(checkout.directory, "internal/checks/checks.go", "package checks\n\nfunc Run() {}\n")
	checkout.write(checkout.directory, "steward/Verify.jsonc", "{}\n")
	checkout.write(checkout.directory, "steward/main.go", "package main\n\nimport \"example.com/example/internal/stray\"\n\nfunc main() { stray.Run() }\n")
	checkout.write(checkout.directory, "internal/stray/stray.go", "package stray\n\nfunc Run() {}\n")
	checkout.commit(checkout.directory)

	read, failure := steward.ReadStepVerdictSources(t.Context(), checkout.directory, checkout.variables, steward.TreeHistory{})
	if failure != nil {
		t.Fatal(failure)
	}
	var directories []string
	for _, built := range read.Packages {
		directories = append(directories, built.Directory)
	}
	slices.Sort(directories)
	if want := []string{"go/command/steward", "internal/checks"}; !slices.Equal(directories, want) {
		t.Errorf("go list named the packages %v, want %v", directories, want)
	}
}
