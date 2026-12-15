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
	"strings"
	"testing"
	"time"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// Holds a verify to libraries/nexus/source/steward/contract/Commands.md's Verdicts kept step by step: a step that
// declares what it reads keeps its green verdict, the next verify whose step reads the same replays it, naming the run
// it came from, and anything that moves, a file it reads, a value of the run it read, the week, a damaged entry, runs
// it again. Each tree is a scratch directory whose keeper lists its files by walking it and says go's facts as fixed
// text, so nothing reads the machine's git or go; TestAStepVerdictIsSharedByEveryWorktree reads both, sealed from the
// machine's own setup.

// stepVerdictTree is one test's project: its root, holding a detached HEAD at exampleCommit, a go.mod, steward/main.go
// and source/, and the store root whose .cache keeps its step verdicts, which git ignores unless ignored is false.
type stepVerdictTree struct {
	t         *testing.T
	root      string
	storeRoot string
	ignored   bool
	// runs counts the verifies run in the tree, each starting a minute after the one before unless it names its moment,
	// so a verdict is never read before the moment it was kept.
	runs int
}

func newStepVerdictTree(t *testing.T) *stepVerdictTree {
	t.Helper()
	tree := &stepVerdictTree{t: t, root: t.TempDir(), storeRoot: t.TempDir(), ignored: true}
	tree.write(".git/HEAD", exampleCommit+"\n")
	tree.write("go.mod", "module example.com/example\n\ngo 1.27\n")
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

// keeper reads the tree as a checkout's would: every file under the root but .git's and .cache's, go's facts for a
// darwin arm64 machine with cgo off and no workspace, steward/main.go's package as its build, and git found on the path
// at a fixed digest.
func (tree *stepVerdictTree) keeper() steward.StepVerdictKeeper {
	return steward.StepVerdictKeeper{Read: func(_ context.Context, root string, _ map[string]string) (steward.StepVerdictSources, error) {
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
		module := "."
		return steward.StepVerdictSources{
			Files: files, StoreRoot: tree.storeRoot, StoreIgnored: tree.ignored, Roots: []string{root}, Release: "25.2.0",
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
	} `json:"run"`
	Reads []struct {
		Name  string  `json:"name"`
		Value *string `json:"value"`
	} `json:"reads"`
	Inputs []string `json:"inputs"`
}

// kept are the step verdicts directory holds, each by its key, every file's first line held to the sha256 of the rest.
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
		"contract 1", `project "example"`, "command Verify",
		"runtime go go1.27.4", `variable CGO_ENABLED "0"`, `variable GOEXPERIMENT ""`, `variable GOFLAGS ""`, `variable GOARM64 "v8.0"`,
		`variable GO111MODULE ""`, `variable GOWORK ""`, "platform darwin arm64 25.2.0",
		`build "go.mod" ` + digestOf("module example.com/example\n\ngo 1.27\n"),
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
			verdict.RecordedBy != "steward verify" || verdict.Run.Commit != exampleCommit || verdict.Run.RunReason != "Local" ||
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
	// A replayed step is never kept again, so its week counts from the run that ran it.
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

func TestAVerdictAnswersForAWeekAndIsPrunedPastIt(t *testing.T) {
	t.Parallel()
	tree := newStepVerdictTree(t)
	kept := &journal{}
	expectExit(t, tree.verify(lintProject(kept, nil), nil, time.Time{}), 0)
	var first string
	for each := range keptStepVerdicts(t, tree.store()) {
		first = each
	}
	// A verdict of other inputs kept the same day is past its week too, eight days on.
	tree.write("source/lint.go", "package source // other\n")
	expectExit(t, tree.verify(lintProject(kept, nil), nil, time.Time{}), 0)
	tree.write("source/lint.go", "package source\n")
	within := tree.verify(lintProject(kept, nil), nil, fakeClockStart.Add(6*24*time.Hour))
	expectExit(t, within, 0)
	if from := replayedFrom(t, within, "Lint"); from == nil {
		t.Errorf("six days on Lint didn't replay:\n%s", within.stdout)
	}
	past := tree.verify(lintProject(kept, nil), nil, fakeClockStart.Add(8*24*time.Hour))
	expectExit(t, past, 0)
	if !strings.Contains(past.stdout, "Lint runs: the green run of these inputs kept at 2026-12-03T12:00:0") || !strings.Contains(past.stdout, "is past its week") {
		t.Errorf("eight days on, standard output doesn't say the verdict is past its week:\n%s", past.stdout)
	}
	verdicts := keptStepVerdicts(t, tree.store())
	if len(verdicts) != 1 || verdicts[first].RecordedAtInMilliseconds < fakeClockStart.Add(8*24*time.Hour).UnixMilli() {
		t.Errorf("the store past the week holds %v, want only the fresh verdict at %s", verdicts, first)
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
// ignores, keyed by the steward's build as go list names it from steward/main.go; a verify of the same tree in the main
// checkout replays it; and once the whole-verify verdict a Local run keeps answers too, every step replays from that,
// naming no run, and no step verdict is read.
func TestAStepVerdictIsSharedByEveryWorktree(t *testing.T) {
	checkout := newVerdictCheckout(t, "/.cache/\n")
	if _, failure := exec.LookPath("go"); failure != nil {
		t.Skipf("a step verdict's build is read by the machine's own go, and it has none: %v", failure)
	}
	checkout.variables["GOPROXY"] = "off"
	checkout.variables["GOFLAGS"] = "-mod=mod"
	checkout.write(checkout.directory, "go.mod", "module example.com/example\n\ngo 1.27\n")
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
		for _, want := range []string{
			`build "go.mod" ` + digestOf("module example.com/example\n\ngo 1.27\n"),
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
