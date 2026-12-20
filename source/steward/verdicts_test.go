package steward_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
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

// Holds a verify to libraries/nexus/source/steward/contract/Commands.md's Verdicts a local run keeps: a Local verify
// of the checkout itself that ends Passed keeps a verdict in .cache/steward/verdicts under the sha256 of its exact
// inputs, and the next such verify of the same inputs, however long after, replays every step it would run, each
// Measure step Skipped, and marks the verdict's file as used. A red run, a tree with anything on disk its index doesn't hold, STEWARD_REPLAY=None and every other run
// reason each run the steps, and keep and read what the contract says. Every checkout is a repository the machine's
// git makes in the test's temporary directory, sealed from the machine's own git setup.

// verdictCheckout is one test's checkout and the variables a run in it is handed: the path, a home of the test's own,
// git with no system or global configuration and a fixed author, committer and time, and go held to the toolchain
// installed, so nothing of the machine's own setup reaches the run or the history.
type verdictCheckout struct {
	t         *testing.T
	directory string
	variables map[string]string
}

// newVerdictCheckout makes a repository at a fresh directory holding a README and a .gitignore of ignored, and commits
// them. It skips the test when the machine has no git.
func newVerdictCheckout(t *testing.T, ignored string) verdictCheckout {
	t.Helper()
	if _, failure := exec.LookPath("git"); failure != nil {
		t.Skipf("a verdict's checkout is read by the machine's own git, and it has none: %v", failure)
	}
	checkout := verdictCheckout{t: t, directory: t.TempDir(), variables: map[string]string{
		"PATH":                os.Getenv("PATH"),
		"HOME":                t.TempDir(),
		"GIT_CONFIG_NOSYSTEM": "1",
		"GIT_CONFIG_GLOBAL":   os.DevNull,
		"GIT_TERMINAL_PROMPT": "0",
		"GIT_AUTHOR_NAME":     "Example", "GIT_AUTHOR_EMAIL": "example@example.com", "GIT_AUTHOR_DATE": "1764763200 +0000",
		"GIT_COMMITTER_NAME": "Example", "GIT_COMMITTER_EMAIL": "example@example.com", "GIT_COMMITTER_DATE": "1764763200 +0000",
		"GOTOOLCHAIN": "local",
	}}
	checkout.initialize(checkout.directory, ignored)
	return checkout
}

// initialize makes a repository at directory holding a README and a .gitignore of ignored, and commits them.
func (checkout verdictCheckout) initialize(directory string, ignored string) {
	checkout.t.Helper()
	checkout.git(directory, "init", "--quiet", "--initial-branch=main")
	checkout.write(directory, "README.md", "hello\n")
	checkout.write(directory, ".gitignore", ignored)
	checkout.commit(directory)
}

// git runs git in directory with the checkout's variables, failing the test when it exits other than 0, and answers
// what it printed, trimmed.
func (checkout verdictCheckout) git(directory string, arguments ...string) string {
	checkout.t.Helper()
	return checkout.gitGiven(directory, "", arguments...)
}

// gitGiven is git, with input handed to it on standard input.
func (checkout verdictCheckout) gitGiven(directory string, input string, arguments ...string) string {
	checkout.t.Helper()
	command := exec.Command("git", arguments...)
	command.Dir = directory
	command.Stdin = strings.NewReader(input)
	for name, value := range checkout.variables {
		command.Env = append(command.Env, name+"="+value)
	}
	var output, standardError bytes.Buffer
	command.Stdout, command.Stderr = &output, &standardError
	if failure := command.Run(); failure != nil {
		checkout.t.Fatalf("git %s: %v\n%s", strings.Join(arguments, " "), failure, standardError.String())
	}
	return strings.TrimSpace(output.String())
}

// write writes one file at path below directory, making its directories.
func (checkout verdictCheckout) write(directory string, path string, content string) {
	checkout.t.Helper()
	place := filepath.Join(directory, filepath.FromSlash(path))
	if failure := os.MkdirAll(filepath.Dir(place), 0o755); failure != nil {
		checkout.t.Fatal(failure)
	}
	if failure := os.WriteFile(place, []byte(content), 0o644); failure != nil {
		checkout.t.Fatal(failure)
	}
}

// commit stages everything in directory and commits it.
func (checkout verdictCheckout) commit(directory string) {
	checkout.t.Helper()
	checkout.git(directory, "add", "--all")
	checkout.git(directory, "commit", "--quiet", "--message", "example")
}

// verdictDirectory is where the checkout's verdicts are kept.
func (checkout verdictCheckout) verdictDirectory() string {
	return filepath.Join(checkout.directory, ".cache", "steward", "verdicts")
}

// kept are the verdicts the checkout keeps, each file's name and what it holds.
func (checkout verdictCheckout) kept() map[string]keptVerdict {
	checkout.t.Helper()
	entries, failure := os.ReadDir(checkout.verdictDirectory())
	if errors.Is(failure, os.ErrNotExist) {
		return nil
	}
	if failure != nil {
		checkout.t.Fatal(failure)
	}
	verdicts := map[string]keptVerdict{}
	for _, entry := range entries {
		text, failure := os.ReadFile(filepath.Join(checkout.verdictDirectory(), entry.Name()))
		if failure != nil {
			checkout.t.Fatal(failure)
		}
		var verdict keptVerdict
		if failure := json.Unmarshal(text, &verdict); failure != nil {
			checkout.t.Fatalf("%s isn't a verdict: %v\n%s", entry.Name(), failure, text)
		}
		verdicts[entry.Name()] = verdict
	}
	return verdicts
}

// keptVerdict is a verdict's file as the contract spells it.
type keptVerdict struct {
	Key                      string   `json:"key"`
	Subject                  string   `json:"subject"`
	RecordedAtInMilliseconds int64    `json:"recordedAtInMilliseconds"`
	RecordedBy               string   `json:"recordedBy"`
	Inputs                   []string `json:"inputs"`
}

// verify runs a verify of project in the checkout with the real keeper, the variables given set beside the
// checkout's, its clock started at clock's moment, fakeClock's when zero.
func (checkout verdictCheckout) verify(project steward.Project, variables map[string]string, clock time.Time, arguments ...string) ran {
	checkout.t.Helper()
	given := map[string]string{}
	for name, value := range checkout.variables {
		given[name] = value
	}
	for name, value := range variables {
		given[name] = value
	}
	if clock.IsZero() {
		clock = fakeClockStart
	}
	return runCommand(checkout.t, project, setup{
		arguments: append([]string{"verify", "--report", "Log"}, arguments...),
		variables: given,
		directory: checkout.directory,
		verdicts:  steward.VerdictKeeper{Inputs: steward.ReadCheckoutInputs},
		clock:     fakeClockFrom(clock),
	})
}

// verdictProject is a project whose verify checks, tests and measures, each step noting that it ran in kept, the
// tests failing when red, with a switch of its own and a variable it reads.
func verdictProject(kept *journal, red bool) steward.Project {
	return steward.Project{
		Name:   "example",
		Inputs: []string{"EXAMPLE_TIER"},
		Verify: &steward.Command{
			Steps: []steward.Step{
				step(kept, "Lint", report.PhaseCheck, nil),
				step(kept, "Tests", report.PhaseTest, func(*steward.Context) error {
					if red {
						return errors.New("a test failed")
					}
					return nil
				}),
				step(kept, "Speed", report.PhaseMeasure, nil),
			},
			Flags: []steward.Flag{{Name: "quick", Help: "runs the quick tier"}},
		},
	}
}

// goEnvironment is what `go env` says of names in the checkout, as the keeper reads it.
func (checkout verdictCheckout) goEnvironment(names ...string) []string {
	checkout.t.Helper()
	command := exec.Command("go", append([]string{"env"}, names...)...)
	command.Dir = checkout.directory
	for name, value := range checkout.variables {
		command.Env = append(command.Env, name+"="+value)
	}
	output, failure := command.Output()
	if failure != nil {
		checkout.t.Fatalf("go env: %v", failure)
	}
	return strings.Split(strings.TrimSuffix(string(output), "\n"), "\n")
}

// programDigest is the sha256 of the file name finds on the path, or missing when it finds none, as a key's program
// line holds it.
func programDigest(t *testing.T, name string) string {
	t.Helper()
	found, failure := exec.LookPath(name)
	if failure != nil {
		return "missing"
	}
	content, failure := os.ReadFile(found)
	if failure != nil {
		t.Fatal(failure)
	}
	digest := sha256.Sum256(content)
	return hex.EncodeToString(digest[:])
}

func TestAVerdictsKeyIsTheSha256OfTheLinesTheContractSpells(t *testing.T) {
	checkout := newVerdictCheckout(t, "/.cache/\n")
	kept := &journal{}
	result := checkout.verify(verdictProject(kept, false), nil, time.Time{}, "--quick", "--step", "Tests", "--step", "Lint")
	expectExit(t, result, 0)

	verdicts := checkout.kept()
	if len(verdicts) != 1 {
		t.Fatalf("%d verdicts kept, want 1\nstdout:\n%s", len(verdicts), result.stdout)
	}
	release, failure := exec.Command("uname", "-r").Output()
	if failure != nil {
		t.Fatalf("uname -r: %v", failure)
	}
	goSays := checkout.goEnvironment("GOVERSION", "GOOS", "GOARCH", "CGO_ENABLED", "GOEXPERIMENT", "GOFLAGS", "GOAMD64", "GOARM64",
		"GO111MODULE", "GOWORK", "CC", "CXX", "CGO_CFLAGS", "CGO_CPPFLAGS", "CGO_CXXFLAGS", "CGO_LDFLAGS")
	want := []string{
		"contract 1",
		"keying 1",
		`project "example"`,
		"command Verify",
		`step Check "Lint"`,
		`step Test "Tests"`,
		`step Measure "Speed"`,
		`asked "Lint"`,
		`asked "Tests"`,
		`flag quick ""`,
		"variable EXAMPLE_TIER unset",
		"tree . " + checkout.git(checkout.directory, "rev-parse", "HEAD^{tree}"),
		"runtime go " + goSays[0],
		`variable CGO_ENABLED "` + goSays[3] + `"`,
		`variable GOEXPERIMENT "` + goSays[4] + `"`,
		`variable GOFLAGS "` + goSays[5] + `"`,
	}
	switch goSays[2] {
	case "amd64":
		want = append(want, `variable GOAMD64 "`+goSays[6]+`"`)
	case "arm64":
		want = append(want, `variable GOARM64 "`+goSays[7]+`"`)
	}
	// The checkout is outside every workspace, so go env says GOWORK is empty.
	want = append(want, `variable GO111MODULE "`+goSays[8]+`"`, `variable GOWORK "`+goSays[9]+`"`)
	if goSays[3] == "1" {
		for index, name := range []string{"CC", "CXX", "CGO_CFLAGS", "CGO_CPPFLAGS", "CGO_CXXFLAGS", "CGO_LDFLAGS"} {
			want = append(want, "variable "+name+` "`+goSays[10+index]+`"`)
		}
		for _, compiler := range []string{goSays[10], goSays[11]} {
			name := strings.Fields(compiler)[0]
			want = append(want, "program "+name+" "+programDigest(t, name))
		}
	}
	want = append(want, "platform "+goSays[1]+" "+goSays[2]+" "+strings.TrimSpace(string(release)))
	digest := sha256.Sum256([]byte(strings.Join(want, "\n") + "\n"))
	key := hex.EncodeToString(digest[:])
	verdict, found := verdicts[key+".json"]
	if !found {
		t.Fatalf("no verdict at %s.json; kept %v", key, verdicts)
	}
	if !slices.Equal(verdict.Inputs, want) {
		t.Errorf("the key's lines differ\n got:\n  %s\nwant:\n  %s", strings.Join(verdict.Inputs, "\n  "), strings.Join(want, "\n  "))
	}
	if verdict.Key != key || verdict.Subject != "example verify" || verdict.RecordedBy != "steward verify" || verdict.RecordedAtInMilliseconds <= fakeClockStart.UnixMilli() {
		t.Errorf("the verdict says %+v", verdict)
	}
}

func TestAGreenLocalVerifyIsKeptAndTheNextReplaysEveryStep(t *testing.T) {
	checkout := newVerdictCheckout(t, "/.cache/\n")
	kept := &journal{}
	first := checkout.verify(verdictProject(kept, false), nil, time.Time{})
	expectExit(t, first, 0)
	if !strings.Contains(first.stdout, "no green run of these inputs is recorded") || !strings.Contains(first.stdout, "kept: these exact inputs are green at ") {
		t.Errorf("the first run doesn't say it found none and kept one:\n%s", first.stdout)
	}

	again := &journal{}
	second := checkout.verify(verdictProject(again, false), nil, fakeClockStart.Add(time.Hour))
	expectExit(t, second, 0)
	if ran := again.list(); len(ran) != 0 {
		t.Errorf("a replayed verify ran %v", ran)
	}
	read := readLog(t, second)
	expectReport(t, read, "Begin Verify", "Ended Lint Replayed", "Ended Tests Replayed", "Ended Speed Skipped", "End Passed")
	for _, object := range read.Objects {
		if ended, isEnded := object.Object.(report.StepEnded); isEnded {
			reason := ""
			if ended.Reason != nil {
				reason = *ended.Reason
			}
			wantReason := ""
			if ended.Name == "Speed" {
				wantReason = "a replayed verify measures nothing"
			}
			if reason != wantReason || ended.Seconds != 0 {
				t.Errorf("%s ended %s in %vs, reason %q, want 0s and %q", ended.Name, ended.Outcome, ended.Seconds, reason, wantReason)
			}
		}
	}
	if !strings.Contains(second.stdout, "replayed: these exact inputs were green at ") || !strings.Contains(second.stdout, "recorded by steward verify at 2026-12-03T12:00:") {
		t.Errorf("the replay doesn't say whose verdict it read and when:\n%s", second.stdout)
	}
	if len(checkout.kept()) != 1 {
		t.Errorf("a replayed run kept another verdict: %v", checkout.kept())
	}
}

// TestAnIgnoredWorkspaceIsKeyedByItsBytes keeps a green verify in a checkout whose go.work git ignores, as Go advises,
// so no tree line holds it: the key holds the workspace file's bytes and its .sum's, and an edit to either runs every
// step again rather than replaying the green kept before it.
func TestAnIgnoredWorkspaceIsKeyedByItsBytes(t *testing.T) {
	checkout := newVerdictCheckout(t, "/.cache/\n/go.work\n/go.work.sum\n")
	checkout.write(checkout.directory, "go.mod", "module example.com/example\n\ngo 1.27\n")
	checkout.commit(checkout.directory)
	workspace := "go 1.27\n\nuse .\n"
	checkout.write(checkout.directory, "go.work", workspace)
	expectExit(t, checkout.verify(verdictProject(&journal{}, false), nil, time.Time{}), 0)
	verdicts := checkout.kept()
	if len(verdicts) != 1 {
		t.Fatalf("%d verdicts kept, want 1", len(verdicts))
	}
	// The workspace file and then the .sum beside it follow the platform line, and end the key.
	for _, verdict := range verdicts {
		want := []string{`build "go.work" ` + digestOf(workspace), `build "go.work.sum" missing`}
		count := len(verdict.Inputs)
		if count < 3 || !strings.HasPrefix(verdict.Inputs[count-3], "platform ") || !slices.Equal(verdict.Inputs[count-2:], want) {
			t.Errorf("the key's lines don't end with the platform line and then %q:\n  %s", want, strings.Join(verdict.Inputs, "\n  "))
		}
	}
	for _, edit := range []struct{ file, content string }{
		{"go.work", workspace + "\n// edited\n"},
		{"go.work.sum", "example.com/other v1.0.0 h1:0000000000000000000000000000000000000000000=\n"},
	} {
		checkout.write(checkout.directory, edit.file, edit.content)
		kept := &journal{}
		again := checkout.verify(verdictProject(kept, false), nil, fakeClockStart.Add(time.Hour))
		expectExit(t, again, 0)
		if ran := kept.list(); !slices.Equal(ran, []string{"Lint", "Tests", "Speed"}) {
			t.Errorf("a verify after %s changed ran %v, want every step:\n%s", edit.file, ran, again.stdout)
		}
	}
}

func TestARedVerifyKeepsNothing(t *testing.T) {
	checkout := newVerdictCheckout(t, "/.cache/\n")
	expectExit(t, checkout.verify(verdictProject(&journal{}, true), nil, time.Time{}), 1)
	if verdicts := checkout.kept(); verdicts != nil {
		t.Errorf("a red run kept %v", verdicts)
	}
	kept := &journal{}
	expectExit(t, checkout.verify(verdictProject(kept, false), nil, time.Time{}), 0)
	if ran := kept.list(); !slices.Equal(ran, []string{"Lint", "Tests", "Speed"}) {
		t.Errorf("the run after a red one ran %v", ran)
	}
}

func TestATreeWithAnythingItsIndexDoesntHoldKeepsAndReplaysNothing(t *testing.T) {
	for _, change := range []struct {
		name string
		make func(checkout verdictCheckout)
		says string
	}{
		{"a file git doesn't track", func(checkout verdictCheckout) {
			checkout.write(checkout.directory, "notes.txt", "notes\n")
		}, "notes.txt is a file git doesn't track or ignore"},
		{"a change git hasn't staged", func(checkout verdictCheckout) {
			checkout.write(checkout.directory, "README.md", "changed\n")
		}, "README.md has a change git hasn't staged"},
	} {
		t.Run(change.name, func(t *testing.T) {
			checkout := newVerdictCheckout(t, "/.cache/\n")
			expectExit(t, checkout.verify(verdictProject(&journal{}, false), nil, time.Time{}), 0)
			before := checkout.kept()
			change.make(checkout)
			kept := &journal{}
			result := checkout.verify(verdictProject(kept, false), nil, fakeClockStart.Add(time.Minute))
			expectExit(t, result, 0)
			if ran := kept.list(); !slices.Equal(ran, []string{"Lint", "Tests", "Speed"}) {
				t.Errorf("a changed tree ran %v", ran)
			}
			if !strings.Contains(result.stdout, "this checkout's exact inputs can't be named") || !strings.Contains(result.stdout, change.says) {
				t.Errorf("the run doesn't say why nothing is kept:\n%s", result.stdout)
			}
			if after := checkout.kept(); len(after) != len(before) {
				t.Errorf("a changed tree kept a verdict: %v", after)
			}
		})
	}
	t.Run("a staged change", func(t *testing.T) {
		checkout := newVerdictCheckout(t, "/.cache/\n")
		checkout.write(checkout.directory, "README.md", "staged\n")
		checkout.git(checkout.directory, "add", "README.md")
		expectExit(t, checkout.verify(verdictProject(&journal{}, false), nil, time.Time{}), 0)
		kept := &journal{}
		expectExit(t, checkout.verify(verdictProject(kept, false), nil, fakeClockStart.Add(time.Minute)), 0)
		if ran := kept.list(); len(ran) != 0 {
			t.Errorf("a tree staged with nothing else changed is named, and replays, but ran %v", ran)
		}
	})
	t.Run("a repository that doesn't ignore .cache", func(t *testing.T) {
		checkout := newVerdictCheckout(t, "")
		result := checkout.verify(verdictProject(&journal{}, false), nil, time.Time{})
		expectExit(t, result, 0)
		if verdicts := checkout.kept(); verdicts != nil {
			t.Errorf("a repository that doesn't ignore .cache kept %v", verdicts)
		}
		if !strings.Contains(result.stdout, "doesn't ignore .cache/steward/verdicts") {
			t.Errorf("the run doesn't say why nothing is kept:\n%s", result.stdout)
		}
	})
}

func TestReplayNoneReadsNoVerdictAndStillKeepsAGreenOne(t *testing.T) {
	checkout := newVerdictCheckout(t, "/.cache/\n")
	expectExit(t, checkout.verify(verdictProject(&journal{}, false), nil, time.Time{}), 0)
	kept := &journal{}
	later := fakeClockStart.Add(time.Hour)
	result := checkout.verify(verdictProject(kept, false), map[string]string{steward.VariableReplay: "None"}, later)
	expectExit(t, result, 0)
	if ran := kept.list(); !slices.Equal(ran, []string{"Lint", "Tests", "Speed"}) {
		t.Errorf("STEWARD_REPLAY=None ran %v", ran)
	}
	if strings.Contains(result.stdout, "replayed:") || !strings.Contains(result.stdout, "kept: these exact inputs are green at ") {
		t.Errorf("STEWARD_REPLAY=None should read no verdict and keep the green run:\n%s", result.stdout)
	}
	for _, verdict := range checkout.kept() {
		if verdict.RecordedAtInMilliseconds < later.UnixMilli() {
			t.Errorf("the verdict wasn't kept again by the run under None: %+v", verdict)
		}
	}
}

// TestALocalVerdictReplaysHoweverLongAgoItWasKeptAndOnlyAnUnusedOneIsPruned keeps a verdict of one commit and then
// of another, both 400 days before the case's moment: the second replays on a run whose clock is before it was kept, and 390
// days on, each replay setting its file's time to the run's while the first's is left as it was; then keeping a verdict
// of a third commit prunes the first, unused past 30 days, and keeps the second, kept long ago and replayed within them.
// Every run's clock is before the machine's own, so a file a run writes reads as after that run's now, which a prune
// leaves.
func TestALocalVerdictReplaysHoweverLongAgoItWasKeptAndOnlyAnUnusedOneIsPruned(t *testing.T) {
	checkout := newVerdictCheckout(t, "/.cache/\n")
	longAgo := fakeClockStart.Add(-400 * 24 * time.Hour)
	expectExit(t, checkout.verify(verdictProject(&journal{}, false), nil, longAgo), 0)
	firstVerdicts := checkout.kept()
	checkout.write(checkout.directory, "README.md", "second\n")
	checkout.commit(checkout.directory)
	expectExit(t, checkout.verify(verdictProject(&journal{}, false), nil, longAgo.Add(time.Minute)), 0)
	var first, second string
	for name := range checkout.kept() {
		if _, isFirst := firstVerdicts[name]; isFirst {
			first = name
		} else {
			second = name
		}
	}
	if first == "" || second == "" {
		t.Fatalf("the two runs kept %v", checkout.kept())
	}
	// The prune judges each by its file's modification time, so each file is given the moment its run kept it at on the
	// run's clock.
	for _, name := range []string{first, second} {
		if failure := os.Chtimes(filepath.Join(checkout.verdictDirectory(), name), longAgo, longAgo); failure != nil {
			t.Fatal(failure)
		}
	}
	lastUsed := func(name string) time.Time {
		t.Helper()
		information, failure := os.Stat(filepath.Join(checkout.verdictDirectory(), name))
		if failure != nil {
			t.Fatal(failure)
		}
		return information.ModTime()
	}

	for _, row := range []struct {
		name string
		at   time.Time
	}{
		{"a clock set back before the verdict was kept", longAgo.Add(-time.Hour)},
		{"390 days on", longAgo.Add(390 * 24 * time.Hour)},
	} {
		kept := &journal{}
		result := checkout.verify(verdictProject(kept, false), nil, row.at)
		expectExit(t, result, 0)
		if ran := kept.list(); len(ran) != 0 || !strings.Contains(result.stdout, "replayed: these exact inputs were green at ") {
			t.Errorf("on %s the verify ran %v:\n%s", row.name, ran, result.stdout)
		}
		if used := lastUsed(second); used.Before(row.at) || used.After(row.at.Add(time.Minute)) {
			t.Errorf("on %s the replayed verdict's file was last used at %s, want the run's moment, %s", row.name, used, row.at)
		}
		if used := lastUsed(first); !used.Equal(longAgo) {
			t.Errorf("on %s the verdict no run replayed was last used at %s, want %s", row.name, used, longAgo)
		}
	}

	checkout.write(checkout.directory, "README.md", "third\n")
	checkout.commit(checkout.directory)
	expectExit(t, checkout.verify(verdictProject(&journal{}, false), nil, fakeClockStart), 0)
	verdicts := checkout.kept()
	if _, stays := verdicts[second]; !stays || len(verdicts) != 2 {
		t.Errorf("keeping the third verdict left %v, want the second, replayed 10 days before, and the third", verdicts)
	}
	if _, stays := verdicts[first]; stays {
		t.Error("the verdict no run replayed in 400 days wasn't pruned")
	}
}

func TestOnlyALocalVerifyOfTheCheckoutKeepsOrReplays(t *testing.T) {
	checkout := newVerdictCheckout(t, "/.cache/\n")
	head := checkout.git(checkout.directory, "rev-parse", "HEAD")
	for _, variables := range []map[string]string{
		{steward.VariableRunReason: "Integrate"},
		{steward.VariableRunReason: "Warm"},
		{steward.VariableRunReason: "Integrated"},
		{steward.VariableBaseCommit: head},
		{steward.VariableGitRepository: checkout.directory},
	} {
		expectExit(t, checkout.verify(verdictProject(&journal{}, false), variables, time.Time{}), 0)
		if verdicts := checkout.kept(); verdicts != nil {
			t.Errorf("a run with %v kept %v", variables, verdicts)
		}
	}
	expectExit(t, checkout.verify(verdictProject(&journal{}, false), nil, time.Time{}), 0)
	if len(checkout.kept()) != 1 {
		t.Fatalf("the Local run kept %v", checkout.kept())
	}
	kept := &journal{}
	result := checkout.verify(verdictProject(kept, false), map[string]string{steward.VariableRunReason: "Integrate"}, fakeClockStart.Add(time.Minute))
	expectExit(t, result, 0)
	if ran := kept.list(); !slices.Equal(ran, []string{"Lint", "Tests", "Speed"}) {
		t.Errorf("an Integrate run replayed a Local verdict, and ran %v", ran)
	}
}

func TestEverySubmodulesTreeIsKeyedDepthFirst(t *testing.T) {
	checkout := newVerdictCheckout(t, "/.cache/\n")
	inner := t.TempDir()
	checkout.initialize(inner, "")
	checkout.git(checkout.directory, "-c", "protocol.file.allow=always", "submodule", "add", "--quiet", inner, "libraries/child")
	checkout.commit(checkout.directory)

	named, failure := steward.ReadCheckoutInputs(t.Context(), checkout.directory, checkout.variables)
	if failure != nil {
		t.Fatalf("the checkout's inputs can't be named: %v", failure)
	}
	trees := []string{}
	for _, line := range named.Lines {
		if strings.HasPrefix(line, "tree ") {
			trees = append(trees, line)
		}
	}
	// The root's tree is keyed with the gitlink's commit written as zeros, as git's own mktree names it, its libraries
	// folder made first.
	libraries := checkout.gitGiven(checkout.directory, "160000 commit "+strings.Repeat("0", 40)+"\tchild\n", "mktree", "--missing")
	rootListing := checkout.git(checkout.directory, "ls-tree", "HEAD")
	rootListing = strings.Replace(rootListing, checkout.git(checkout.directory, "rev-parse", "HEAD:libraries"), libraries, 1)
	want := []string{
		"tree . " + checkout.gitGiven(checkout.directory, rootListing+"\n", "mktree", "--missing"),
		"tree libraries/child " + checkout.git(inner, "rev-parse", "HEAD^{tree}"),
	}
	if !slices.Equal(trees, want) {
		t.Errorf("the trees keyed differ\n got: %v\nwant: %v", trees, want)
	}

	child := filepath.Join(checkout.directory, "libraries", "child")
	checkout.write(child, "README.md", "changed\n")
	if _, failure := steward.ReadCheckoutInputs(t.Context(), checkout.directory, checkout.variables); failure == nil || !strings.Contains(failure.Error(), "libraries/child/README.md has a change git hasn't staged") {
		t.Errorf("a change in a submodule is named %v", failure)
	}
	checkout.commit(child)
	if _, failure := steward.ReadCheckoutInputs(t.Context(), checkout.directory, checkout.variables); failure == nil || !strings.Contains(failure.Error(), "libraries/child has a change git hasn't staged") {
		t.Errorf("a submodule checked out at a commit its parent's index doesn't record is named %v", failure)
	}
}
