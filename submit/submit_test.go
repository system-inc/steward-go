package submit

import (
	"bytes"
	"compress/zlib"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/system-inc/steward-go/record"
	"github.com/system-inc/steward-go/steward"
)

// submit runs in the author's worktree, here a temporary directory whose .git holds the commits the preflight reads,
// written as git writes loose objects. git and gh are fakes answering through the ToolRunner, and the fake git's
// commit-tree writes the merge it is asked for into that .git, so the kit reads the merge submit laid.

// The address the fake gh answers, and the branch the tests' title makes under the tests' prefix.
const (
	fakeAddress = "https://github.com/example/project/pull/7"
	testTask    = "abc123"
	testTitle   = "Measure the module and gate it"
	testBranch  = "change/abc123-measure-the-module-and"
)

// writeObject lays a loose object of kind and content in a git directory's store, as git writes one, and answers its
// name.
func writeObject(gitDirectory string, kind string, content []byte) (string, error) {
	whole := append([]byte(fmt.Sprintf("%s %d\x00", kind, len(content))), content...)
	digest := sha1.Sum(whole)
	name := hex.EncodeToString(digest[:])
	var deflated bytes.Buffer
	writer := zlib.NewWriter(&deflated)
	if _, failure := writer.Write(whole); failure != nil {
		return "", failure
	}
	if failure := writer.Close(); failure != nil {
		return "", failure
	}
	place := filepath.Join(gitDirectory, "objects", name[:2], name[2:])
	if failure := os.MkdirAll(filepath.Dir(place), 0o755); failure != nil {
		return "", failure
	}
	return name, os.WriteFile(place, deflated.Bytes(), 0o644)
}

// commitContent is a commit as git writes it, on tree, made at the second given, with its parents in order.
func commitContent(tree string, message string, at int64, parents ...string) []byte {
	var text strings.Builder
	fmt.Fprintf(&text, "tree %s\n", tree)
	for _, parent := range parents {
		fmt.Fprintf(&text, "parent %s\n", parent)
	}
	fmt.Fprintf(&text, "author Example <example@example.com> %d +0000\ncommitter Example <example@example.com> %d +0000\n\n%s\n", at, at, message)
	return []byte(text.String())
}

// treeContent is a tree as git writes it, holding one file, a.txt, of the blob named.
func treeContent(blob string) []byte {
	raw, _ := hex.DecodeString(blob)
	return append([]byte("100644 a.txt\x00"), raw...)
}

// world is the author's worktree and what the fakes answer.
type world struct {
	t      *testing.T
	root   string
	gitDir string
	onto   string
	head   string
	tree   string

	// status and staged are what git's status and the index's diff say, zero-separated, and fetchSaid, when set, is
	// what a fetch git refuses says. held is what ls-remote says of the branch, conflicts the paths merge-tree says
	// conflict, and codes each project program's exit code.
	status    string
	staged    string
	fetchSaid string
	held      string
	conflicts []string
	codes     map[string]int

	mutex sync.Mutex
	asked []string
}

// newWorld is a clean worktree whose head, subject headSubject, sits on origin's base, onto, and changes a.txt.
func newWorld(t *testing.T, headSubject string) *world {
	t.Helper()
	root := t.TempDir()
	gitDir := filepath.Join(root, ".git")
	created := &world{t: t, root: root, gitDir: gitDir, codes: map[string]int{}}
	write := func(kind string, content []byte) string {
		t.Helper()
		name, failure := writeObject(gitDir, kind, content)
		if failure != nil {
			t.Fatal(failure)
		}
		return name
	}
	ontoTree := write("tree", treeContent(strings.Repeat("a1", 20)))
	created.tree = write("tree", treeContent(strings.Repeat("b2", 20)))
	created.onto = write("commit", commitContent(ontoTree, "The base", 1764763200))
	created.head = write("commit", commitContent(created.tree, headSubject, 1764763300, created.onto))
	return created
}

// said is a command as the fakes note it: the program's name and its arguments, joined by spaces.
func said(command steward.ToolCommand) string {
	return strings.Join(append([]string{path.Base(command.Path)}, command.Arguments...), " ")
}

// runner is the ToolRunner the world answers through. It starts nothing.
func (world *world) runner() steward.ToolRunner {
	return steward.ToolRunner{
		Find: func(name string) (string, error) { return "/fake/bin/" + name, nil },
		Run: func(cancel context.Context, command steward.ToolCommand) (steward.ToolExit, error) {
			world.mutex.Lock()
			world.asked = append(world.asked, said(command))
			world.mutex.Unlock()
			if command.Directory != world.root {
				return steward.ToolExit{Code: -1}, fmt.Errorf("ran in %s, not the worktree's root", command.Directory)
			}
			code, output, errorSaid := world.answer(command)
			_, _ = command.StandardOutput.Write([]byte(output))
			_, _ = command.StandardError.Write([]byte(errorSaid))
			return steward.ToolExit{Code: code}, nil
		},
	}
}

// answer is what a program says to command, as the world holds it.
func (world *world) answer(command steward.ToolCommand) (int, string, string) {
	arguments := command.Arguments
	joined := strings.Join(arguments, " ")
	switch name := path.Base(command.Path); {
	case name == "gh":
		return 0, "Creating pull request\n" + fakeAddress + "\n", ""
	case name != "git":
		return world.codes[name], name + " checked the head\n", ""
	case strings.HasPrefix(joined, "check-ref-format --branch "):
		if strings.Contains(arguments[2], "..") {
			return 1, "", ""
		}
		return 0, arguments[2] + "\n", ""
	case joined == "rev-parse --show-toplevel":
		return 0, world.root + "\n", ""
	case strings.HasPrefix(joined, "status "):
		return 0, world.status, ""
	case strings.HasPrefix(joined, "diff-index "):
		return 0, world.staged, ""
	case joined == "rev-parse --verify HEAD^{commit}":
		return 0, world.head + "\n", ""
	case arguments[0] == "fetch":
		if world.fetchSaid != "" {
			return 128, "", world.fetchSaid + "\n"
		}
		return 0, "", ""
	case arguments[0] == "ls-remote":
		return 0, world.held, ""
	case arguments[0] == "merge-base":
		return 0, world.onto + "\n", ""
	case arguments[0] == "diff":
		return 0, "a.txt\x00", ""
	case arguments[0] == "for-each-ref":
		return 0, "refs/remotes/origin/main\torigin/main\n", ""
	case joined == "rev-parse --verify --quiet refs/remotes/origin/main^{commit}":
		return 0, world.onto + "\n", ""
	case arguments[0] == "merge-tree":
		if len(world.conflicts) > 0 {
			return 1, world.tree + "\x00" + strings.Join(world.conflicts, "\x00") + "\x00", ""
		}
		return 0, world.tree + "\x00", ""
	case arguments[0] == "commit-tree":
		return world.commitTree(command)
	case arguments[0] == "push":
		return 0, "", ""
	}
	return 2, "", "the fake git doesn't answer " + joined + "\n"
}

// commitTree writes the commit `git commit-tree -p <a> -p <b> -m <message> <tree>` asks for, by the identity its
// variables name, and answers its name.
func (world *world) commitTree(command steward.ToolCommand) (int, string, string) {
	parents, message, tree := []string{}, "", ""
	for index := 1; index < len(command.Arguments); index++ {
		switch argument := command.Arguments[index]; argument {
		case "--no-gpg-sign":
		case "-p":
			index++
			parents = append(parents, command.Arguments[index])
		case "-m":
			index++
			message = command.Arguments[index]
		default:
			tree = argument
		}
	}
	if !slices.Contains(command.Variables, "GIT_COMMITTER_NAME=submit preflight") {
		return 128, "", "commit-tree was handed no identity\n"
	}
	name, failure := writeObject(world.gitDir, "commit", commitContent(tree, message, 1764763400, parents...))
	if failure != nil {
		return 128, "", failure.Error() + "\n"
	}
	return 0, name + "\n", ""
}

// askedAny says whether a command starting with prefix was asked.
func (world *world) askedAny(prefix string) bool {
	world.mutex.Lock()
	defer world.mutex.Unlock()
	return slices.ContainsFunc(world.asked, func(asked string) bool { return strings.HasPrefix(asked, prefix) })
}

// submitted is how one submit ended.
type submitted struct {
	exit   int
	output string
	errors string
}

// submit runs submit in the world with arguments, as declared.
func (world *world) submit(declaration Declaration, arguments ...string) submitted {
	world.t.Helper()
	var standardOutput, standardError bytes.Buffer
	var ticks atomic.Int64
	start := time.Date(2026, time.December, 4, 12, 0, 0, 0, time.UTC)
	exit := Command(arguments, declaration, steward.Environment{
		StandardOutput:   &standardOutput,
		StandardError:    &standardError,
		Variables:        map[string]string{"PATH": "/fake/bin"},
		WorkingDirectory: world.root,
		Now:              func() time.Time { return start.Add(time.Duration(ticks.Add(1)) * 100 * time.Millisecond) },
		Tools:            world.runner(),
	})
	return submitted{exit: exit, output: standardOutput.String(), errors: standardError.String()}
}

// subjectRule is the tests' rule: a merge's subject opens `Merge pull request`, and any other is at most 72
// characters and opens with a capital.
func subjectRule(commit steward.BroughtCommit) string {
	if len(commit.Parents) > 1 {
		if !strings.HasPrefix(commit.Subject, "Merge pull request #") {
			return "a merge's subject opens Merge pull request"
		}
		return ""
	}
	if len(commit.Subject) > 72 {
		return "a subject is at most 72 characters"
	}
	if commit.Subject == "" || commit.Subject[0] < 'A' || commit.Subject[0] > 'Z' {
		return "a subject opens with a capital"
	}
	return ""
}

// declared is the tests' declaration, with checks.
func declared(checks ...Check) Declaration {
	return Declaration{Repository: "example/project", Base: "main", BranchPrefix: "change/", Checks: checks, Subjects: subjectRule}
}

// standardArguments are the task and title every test submits with.
var standardArguments = []string{"--task", testTask, "--title", testTitle}

// expectNothingPushed fails when a push or a pull request was asked.
func expectNothingPushed(t *testing.T, world *world) {
	t.Helper()
	if world.askedAny("git push") || world.askedAny("gh ") {
		t.Errorf("a push or a pull request was asked:\n%s", strings.Join(world.asked, "\n"))
	}
}

// Every check green: the preflight, then the project's checks in order, each said with its seconds and the whole run's
// last; the head pushed, never forced, to the branch made of the title; and the pull request opened onto the base,
// its body each verdict, its address the last line said.
func TestSubmitOpensThePullRequestWhenEveryCheckPasses(t *testing.T) {
	t.Parallel()
	world := newWorld(t, "Measure the module")
	ran := world.submit(declared(Program("the linter on the change", "lint"), Program("the tests", "tests")), standardArguments...)
	if ran.exit != 0 {
		t.Fatalf("submit exited %d\n%s\n%s", ran.exit, ran.output, ran.errors)
	}
	lines := strings.Split(strings.TrimSpace(ran.output), "\n")
	want := []string{
		"submit: " + preflightSaid + ": passed in ",
		"submit: the linter on the change: passed in 100ms",
		"submit: the tests: passed in 100ms",
		"submit: the checks took ",
		fakeAddress,
	}
	if len(lines) != len(want) {
		t.Fatalf("submit said\n%s\nwant %d lines", ran.output, len(want))
	}
	for index, line := range lines {
		if !strings.HasPrefix(line, want[index]) {
			t.Errorf("line %d is %q, want it to open %q", index+1, line, want[index])
		}
	}
	if !strings.Contains(lines[0], "onto "+short(world.onto)+" (origin/main)") {
		t.Errorf("the preflight's verdict doesn't name what it merged onto: %q", lines[0])
	}
	if !world.askedAny("git push origin " + world.head + ":refs/heads/" + testBranch) {
		t.Errorf("the head wasn't pushed to %s:\n%s", testBranch, strings.Join(world.asked, "\n"))
	}
	if slices.ContainsFunc(world.asked, func(asked string) bool {
		return strings.Contains(asked, "--force") || strings.Contains(asked, " +"+world.head)
	}) {
		t.Errorf("a push was forced:\n%s", strings.Join(world.asked, "\n"))
	}
	opened := "gh pr create --repo example/project --base main --head " + testBranch + " --title " + testTitle + " (#" + testTask + ") --body "
	if !world.askedAny(opened) {
		t.Errorf("the pull request wasn't opened as %q:\n%s", opened, strings.Join(world.asked, "\n"))
	}
	for _, line := range lines[:3] {
		if !world.askedAny(opened+"Opened by") || !slices.ContainsFunc(world.asked, func(asked string) bool {
			return strings.Contains(asked, "- "+strings.TrimPrefix(line, "submit: "))
		}) {
			t.Errorf("the body doesn't carry the verdict %q", line)
		}
	}
	if !strings.Contains(ran.errors, "FirstParent Passed") || !strings.Contains(ran.errors, notHeldStepName+" Passed") ||
		!strings.Contains(ran.errors, pinnedStepName+" Passed") || !strings.Contains(ran.errors, subjectsStepName+" Passed") {
		t.Errorf("the preflight didn't run the kit's steps on the merge:\n%s", ran.errors)
	}
}

// A worktree with a change, staged or not, an untracked file, or a staged submodule pin is refused naming each path,
// before anything is fetched, checked or pushed.
func TestSubmitRefusesADirtyWorktree(t *testing.T) {
	t.Parallel()
	for _, dirtied := range []struct {
		name   string
		status string
		staged string
		named  string
	}{
		{"changed", " M a.txt\x00", "", "a.txt"},
		{"staged", "M  a.txt\x00", "a.txt\x00", "a.txt"},
		{"untracked", "?? new.txt\x00", "", "new.txt"},
		{"renamed", "R  b.txt\x00a.txt\x00", "b.txt\x00", "b.txt"},
		{"a staged pin", "", "submodule\x00", "submodule"},
	} {
		t.Run(dirtied.name, func(t *testing.T) {
			t.Parallel()
			world := newWorld(t, "Measure the module")
			world.status, world.staged = dirtied.status, dirtied.staged
			ran := world.submit(declared(Program("the tests", "tests")), standardArguments...)
			if ran.exit != 1 || !strings.Contains(ran.errors, "commit, ignore or set aside "+dirtied.named+"\n") {
				t.Errorf("a %s worktree exited %d, saying\n%s", dirtied.name, ran.exit, ran.errors)
			}
			if world.askedAny("git fetch") || world.askedAny("tests") {
				t.Errorf("a dirty worktree was fetched or checked:\n%s", strings.Join(world.asked, "\n"))
			}
			expectNothingPushed(t, world)
		})
	}
}

// A fetch git refuses is refused in git's words, and nothing after it runs.
func TestSubmitRefusesAFailedFetchInGitsWords(t *testing.T) {
	t.Parallel()
	world := newWorld(t, "Measure the module")
	world.fetchSaid = "fatal: could not read from remote repository"
	ran := world.submit(declared(Program("the tests", "tests")), standardArguments...)
	if ran.exit != 1 || !strings.Contains(ran.errors, "the fetch failed, so no check ran") || !strings.Contains(ran.errors, world.fetchSaid) {
		t.Errorf("a failed fetch exited %d, saying\n%s", ran.exit, ran.errors)
	}
	if !world.askedAny("git fetch --no-recurse-submodules --prune origin +refs/heads/main:refs/remotes/origin/main +refs/heads/gh-readonly-queue/main/*:refs/remotes/origin/gh-readonly-queue/main/*") {
		t.Errorf("the fetch wasn't the base and the queue's groups, pruned, never recursing:\n%s", strings.Join(world.asked, "\n"))
	}
	if world.askedAny("git merge-tree") || world.askedAny("tests") {
		t.Errorf("a check ran after a failed fetch:\n%s", strings.Join(world.asked, "\n"))
	}
	expectNothingPushed(t, world)
}

// A branch origin already has is refused naming it, before any check runs.
func TestSubmitRefusesABranchOriginHas(t *testing.T) {
	t.Parallel()
	world := newWorld(t, "Measure the module")
	world.held = strings.Repeat("d4", 20) + "\trefs/heads/" + testBranch + "\n"
	ran := world.submit(declared(Program("the tests", "tests")), standardArguments...)
	if ran.exit != 1 || !strings.Contains(ran.errors, "origin already has the branch "+testBranch+", at d4d4d4d4d4d4") {
		t.Errorf("a branch origin has exited %d, saying\n%s", ran.exit, ran.errors)
	}
	if world.askedAny("git merge-tree") || world.askedAny("tests") {
		t.Errorf("a check ran on a branch origin has:\n%s", strings.Join(world.asked, "\n"))
	}
	expectNothingPushed(t, world)
}

// The checks stop at the first that fails: the ones after it are said not run and never asked, the run exits 1, and
// nothing is pushed or opened.
func TestSubmitStopsAtTheFirstCheckThatFails(t *testing.T) {
	t.Parallel()
	world := newWorld(t, "Measure the module")
	world.codes["lint"] = 1
	ran := world.submit(declared(Program("the linter on the change", "lint"), Program("the tests", "tests")), standardArguments...)
	if ran.exit != 1 {
		t.Errorf("a failed check exited %d", ran.exit)
	}
	for _, want := range []string{
		"submit: the linter on the change: failed in 100ms: lint exited 1, in its words above\n",
		"submit: the tests: not run\n",
	} {
		if !strings.Contains(ran.output, want) {
			t.Errorf("submit didn't say %q:\n%s", want, ran.output)
		}
	}
	if !strings.Contains(ran.errors, "the linter on the change failed, and no check after it ran, so nothing was pushed") {
		t.Errorf("the failure isn't said:\n%s", ran.errors)
	}
	if world.askedAny("tests") {
		t.Errorf("a check after the failed one ran:\n%s", strings.Join(world.asked, "\n"))
	}
	expectNothingPushed(t, world)
}

// The preflight is the first check: a commit whose subject the project's rule refuses fails it on the merge, naming
// the commit, and the project's checks never run.
func TestSubmitsPreflightRefusesASubjectBeforeTheProjectsChecks(t *testing.T) {
	t.Parallel()
	world := newWorld(t, "measure the module")
	ran := world.submit(declared(Program("the tests", "tests")), standardArguments...)
	if ran.exit != 1 || !strings.Contains(ran.errors, world.head+", \"measure the module\", breaks the project's rule for subjects: a subject opens with a capital") {
		t.Errorf("a subject the rule refuses exited %d, saying\n%s", ran.exit, ran.errors)
	}
	if !strings.Contains(ran.output, "submit: the tests: not run\n") || world.askedAny("tests") {
		t.Errorf("the project's checks ran after the preflight failed:\n%s", ran.output)
	}
	expectNothingPushed(t, world)
}

// A head that doesn't merge onto the base is refused naming the paths that conflict.
func TestSubmitsPreflightRefusesAMergeThatConflicts(t *testing.T) {
	t.Parallel()
	world := newWorld(t, "Measure the module")
	world.conflicts = []string{"a.txt", "b.txt"}
	ran := world.submit(declared(), standardArguments...)
	if ran.exit != 1 || !strings.Contains(ran.output, "so the queue makes no merge to judge: it conflicts in a.txt, b.txt") {
		t.Errorf("a merge that conflicts exited %d, saying\n%s\n%s", ran.exit, ran.output, ran.errors)
	}
	if world.askedAny("git commit-tree") {
		t.Errorf("a merge was laid of a conflict:\n%s", strings.Join(world.asked, "\n"))
	}
	expectNothingPushed(t, world)
}

// A head whose tree is the base's lands nothing, and the kit's NotHeldByBase refuses the merge.
func TestSubmitsPreflightRefusesAMergeThatChangesNothing(t *testing.T) {
	t.Parallel()
	world := newWorld(t, "Measure the module")
	ontoCommit, failure := os.ReadFile(filepath.Join(world.gitDir, "objects", world.onto[:2], world.onto[2:]))
	if failure != nil {
		t.Fatal(failure)
	}
	reading, failure := zlib.NewReader(bytes.NewReader(ontoCommit))
	if failure != nil {
		t.Fatal(failure)
	}
	var inflated bytes.Buffer
	if _, failure := inflated.ReadFrom(reading); failure != nil {
		t.Fatal(failure)
	}
	_, content, _ := strings.Cut(inflated.String(), "\x00")
	world.tree = strings.TrimPrefix(strings.SplitN(content, "\n", 2)[0], "tree ")
	ran := world.submit(declared(), standardArguments...)
	if ran.exit != 1 || !strings.Contains(ran.errors, "so landing it changes nothing") {
		t.Errorf("a merge that changes nothing exited %d, saying\n%s", ran.exit, ran.errors)
	}
	expectNothingPushed(t, world)
}

// A project may declare no checks of its own, and none at all for its subjects: the preflight alone runs, says the
// subjects unchecked, and the pull request opens.
func TestSubmitRunsThePreflightAloneWhenTheProjectDeclaresNoChecks(t *testing.T) {
	t.Parallel()
	world := newWorld(t, "measure the module")
	declaration := declared()
	declaration.Subjects = nil
	ran := world.submit(declaration, standardArguments...)
	if ran.exit != 0 {
		t.Fatalf("submit exited %d\n%s\n%s", ran.exit, ran.output, ran.errors)
	}
	if !strings.Contains(ran.output, "subjects unchecked: the project declares no rule") || strings.Contains(ran.errors, subjectsStepName) {
		t.Errorf("the subjects were checked with no rule declared:\n%s\n%s", ran.output, ran.errors)
	}
	if !strings.HasSuffix(ran.output, fakeAddress+"\n") {
		t.Errorf("the address isn't the last line said:\n%s", ran.output)
	}
}

// A dry run runs every check and says what it would push and open, and pushes and opens nothing.
func TestSubmitsDryRunPushesAndOpensNothing(t *testing.T) {
	t.Parallel()
	world := newWorld(t, "Measure the module")
	ran := world.submit(declared(Program("the tests", "tests")), append(slices.Clone(standardArguments), "--dry-run")...)
	if ran.exit != 0 || !strings.Contains(ran.output, "a dry run, so nothing pushed: it would push "+short(world.head)+" to origin's "+testBranch+" and open a pull request onto main") {
		t.Errorf("a dry run exited %d, saying\n%s\n%s", ran.exit, ran.output, ran.errors)
	}
	if !world.askedAny("tests") {
		t.Errorf("a dry run didn't run the checks")
	}
	expectNothingPushed(t, world)
}

// A command line or a declaration submit can't run is refused with 2, before anything runs.
func TestSubmitRefusesWhatItCantRun(t *testing.T) {
	t.Parallel()
	for _, refused := range []struct {
		name        string
		declaration Declaration
		arguments   []string
		words       string
	}{
		{"no title", declared(), []string{"--task", testTask}, "submit needs --task <id> and --title"},
		{"a task that isn't one", declared(), []string{"--task", "A B", "--title", testTitle}, "--task takes a task's id"},
		{"an unknown flag", declared(), []string{"--force"}, `"--force" is none of them`},
		{"a branch git refuses", declared(), append(slices.Clone(standardArguments), "--branch", "a..b"), `"a..b" is no branch's name git takes`},
		{"no repository", Declaration{Base: "main"}, standardArguments, "gh names one as owner/name"},
		{"a check with nothing to run", declared(Check{Said: "the tests"}), standardArguments, "the project's check 1 needs"},
		{"a preflight step named as the kit's", withPreflight(declared(), steward.Step{Name: notHeldStepName, Phase: record.PhasePreflight, Run: func(*steward.Context) error { return nil }}), standardArguments, `step "NotHeldByBase" takes a name`},
		{"a preflight step named FirstParent", withPreflight(declared(), steward.Step{Name: steward.FirstParentStepName, Phase: record.PhasePreflight, Run: func(*steward.Context) error { return nil }}), standardArguments, `step "FirstParent" takes a name`},
	} {
		t.Run(refused.name, func(t *testing.T) {
			t.Parallel()
			world := newWorld(t, "Measure the module")
			ran := world.submit(refused.declaration, refused.arguments...)
			if ran.exit != 2 || !strings.Contains(ran.errors, refused.words) {
				t.Errorf("exited %d, saying\n%s", ran.exit, ran.errors)
			}
			if world.askedAny("git rev-parse") {
				t.Errorf("something ran:\n%s", strings.Join(world.asked, "\n"))
			}
		})
	}
}

// A check answers its own failure and note, and is handed the head, where it leaves the base and the files it changes.
func TestSubmitHandsAChecksItsHeadAndChangedFiles(t *testing.T) {
	t.Parallel()
	world := newWorld(t, "Measure the module")
	var seen *Checking
	ran := world.submit(declared(Check{Said: "the change's files", Run: func(checking *Checking) (string, error) {
		seen = checking
		return "a.txt read", errors.New("a.txt holds a word it mustn't")
	}}), standardArguments...)
	if ran.exit != 1 || !strings.Contains(ran.output, "submit: the change's files: failed in 100ms: a.txt holds a word it mustn't, a.txt read\n") {
		t.Errorf("a check's own failure exited %d, saying\n%s", ran.exit, ran.output)
	}
	if seen == nil || seen.Head != world.head || seen.ForkPoint != world.onto || !slices.Equal(seen.Changed, []string{"a.txt"}) || seen.Root != world.root {
		t.Errorf("the check was handed %+v", seen)
	}
}

// The branch made of a title is the prefix, the task and the title's words, lowered, cut at a whole word to 40
// characters, its task left out; and a title gains its task unless it already ends in one.
func TestBranchAndTitleAreMadeOfTheTitle(t *testing.T) {
	t.Parallel()
	if got := branchOf("change/", testTitle, testTask); got != testBranch {
		t.Errorf("the branch is %q, want %q", got, testBranch)
	}
	if got := branchOf("change/", "Fix: the (big) thing (#abc123)", testTask); got != "change/abc123-fix-the-big-thing" {
		t.Errorf("the branch is %q", got)
	}
	if got := titleOf(testTitle, testTask); got != testTitle+" (#abc123)" {
		t.Errorf("the title is %q", got)
	}
	if got := titleOf("A title (#zz9)", testTask); got != "A title (#zz9)" {
		t.Errorf("a title ending in a task is %q", got)
	}
}

// withPreflight is declaration with the project's own steps of the merge's preflight.
func withPreflight(declaration Declaration, steps ...steward.Step) Declaration {
	declaration.Preflight = steps
	return declaration
}

// A project's own step of the merge's preflight runs after the kit's, in its Land of the merge, reading the merge as
// the candidate and what it was laid onto as the base; one that fails says its line and stops submit before the
// project's checks, with nothing pushed.
func TestSubmitsPreflightRunsTheProjectsOwnStepsOnTheMerge(t *testing.T) {
	t.Parallel()
	world := newWorld(t, "Measure the module")
	var candidate, base string
	scan := steward.Step{Name: "MessageScan", Phase: record.PhasePreflight, Run: func(stepContext *steward.Context) error {
		candidate, base = *stepContext.Inputs.Candidate, *stepContext.Inputs.Base
		return stepContext.Fail(record.Failure{Message: "the merge's message holds a word the scan refuses"})
	}}
	ran := world.submit(withPreflight(declared(Program("the tests", "tests")), scan), standardArguments...)
	if ran.exit != 1 || !strings.Contains(ran.errors, "steward verify: MessageScan failed: the merge's message holds a word the scan refuses\n") {
		t.Errorf("a failing preflight step exited %d, saying\n%s", ran.exit, ran.errors)
	}
	if !strings.Contains(ran.errors, subjectsStepName+" Passed") || strings.Index(ran.errors, subjectsStepName+" Passed") > strings.Index(ran.errors, "MessageScan Failed") {
		t.Errorf("the project's step didn't run after the kit's:\n%s", ran.errors)
	}
	if candidate == "" || candidate == world.head || base != world.onto {
		t.Errorf("the step read the candidate %s and the base %s, want the merge onto %s", candidate, base, world.onto)
	}
	if !strings.Contains(ran.output, "submit: the tests: not run\n") || world.askedAny("tests") {
		t.Errorf("the project's checks ran after its preflight step failed:\n%s", ran.output)
	}
	expectNothingPushed(t, world)
}
