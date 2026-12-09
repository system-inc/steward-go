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

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// submit runs in the author's worktree, here a temporary directory whose .git holds the commits the preflight reads,
// written as git writes loose objects. git and gh are fakes answering through the ToolRunner, and the fake git's
// commit-tree writes the merge it is asked for into that .git, so the kit reads the merge submit made.

// The address the fake gh answers, the landing the project's opener names, the branch the tests' title makes under
// the tests' prefix, and the branch a squash keeps it on.
const (
	fakeAddress = "https://github.com/example/project/pull/7"
	fakeLanding = "landing 41"
	testKept    = "kept/" + testBranch
	testTask    = "abc123"
	testTitle   = "Measure the module and gate it"
	testBranch  = "change/abc123-measure-the-module-and"
)

// writeObject writes a loose object of kind and content in a git directory's store, as git writes one, and answers its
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

	// refs are origin's remote-tracking refs as the fetch left them, which for-each-ref picks the newest of among
	// the patterns it is asked; mergedTrees are the trees merge-tree writes of a merge onto the commit each is keyed
	// by, the head's tree for any other; subjects are the head's commits' subjects, oldest first, as rev-list says
	// them; and forkPoint, when set, is what merge-base answers in place of the base.
	refs        map[string]fetched
	mergedTrees map[string]string
	subjects    []string
	forkPoint   string

	mutex sync.Mutex
	asked []string
	// opened are the arguments the project's opener, land, was handed, each one apart, and squashed the squash
	// commit-tree wrote.
	opened   [][]string
	squashed string
}

// fetched is a remote-tracking ref: the commit it holds and that commit's committer date, in seconds.
type fetched struct {
	commit string
	date   int64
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
	created.refs = map[string]fetched{"refs/remotes/origin/main": {commit: created.onto, date: 1764763200}}
	created.subjects = []string{headSubject}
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
	case name == "land":
		world.mutex.Lock()
		world.opened = append(world.opened, slices.Clone(arguments))
		world.mutex.Unlock()
		if world.codes[name] != 0 {
			return world.codes[name], "", "the queue is closed\n"
		}
		return 0, "landing queued\n" + fakeLanding + "\n", ""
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
		held := ""
		for _, line := range strings.SplitAfter(world.held, "\n") {
			if fields := strings.Fields(line); len(fields) == 2 && fields[1] == arguments[len(arguments)-1] {
				held += line
			}
		}
		return 0, held, ""
	case arguments[0] == "merge-base":
		if world.forkPoint != "" {
			return 0, world.forkPoint + "\n", ""
		}
		return 0, world.onto + "\n", ""
	case arguments[0] == "diff":
		return 0, "a.txt\x00", ""
	case arguments[0] == "for-each-ref":
		return 0, world.newest(arguments[1:]), ""
	case len(arguments) == 4 && joined == "rev-parse --verify --quiet "+arguments[3] && strings.HasSuffix(arguments[3], "^{commit}"):
		held, found := world.refs[strings.TrimSuffix(arguments[3], "^{commit}")]
		if !found {
			return 1, "", ""
		}
		return 0, held.commit + "\n", ""
	case len(arguments) == 3 && arguments[0] == "rev-parse" && arguments[1] == "--verify" && strings.HasSuffix(arguments[2], "^{tree}"):
		tree, _, found := world.commitHeader(strings.TrimSuffix(arguments[2], "^{tree}"))
		if !found {
			return 128, "", "fatal: no such commit\n"
		}
		return 0, tree + "\n", ""
	case len(arguments) == 3 && joined == "cat-file commit "+arguments[2]:
		if _, _, found := world.commitHeader(arguments[2]); !found {
			return 128, "", "fatal: bad object " + arguments[2] + "\n"
		}
		return 0, world.readCommit(arguments[2]), ""
	case len(arguments) == 5 && joined == "rev-list --parents -n 1 "+arguments[4]:
		_, parents, found := world.commitHeader(arguments[4])
		if !found {
			return 128, "", "fatal: bad object " + arguments[4] + "\n"
		}
		return 0, strings.Join(append([]string{arguments[4]}, parents...), " ") + "\n", ""
	case joined == "rev-list --reverse --no-commit-header --format=%s "+world.onto+".."+world.head:
		if len(world.subjects) == 0 {
			return 0, "", ""
		}
		return 0, strings.Join(world.subjects, "\n") + "\n", ""
	case arguments[0] == "merge-tree":
		tree := world.tree
		if merged, found := world.mergedTrees[arguments[len(arguments)-2]]; found {
			tree = merged
		}
		if len(world.conflicts) > 0 {
			return 1, tree + "\x00" + strings.Join(world.conflicts, "\x00") + "\x00", ""
		}
		return 0, tree + "\x00", ""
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
	// The preflight's merge is made by the preflight's identity, and a squash, which lands, by the worktree's own,
	// so it is handed none.
	handed := slices.ContainsFunc(command.Variables, func(variable string) bool {
		return strings.HasPrefix(variable, "GIT_COMMITTER_") || strings.HasPrefix(variable, "GIT_AUTHOR_")
	})
	if len(parents) > 1 && !slices.Contains(command.Variables, "GIT_COMMITTER_NAME=submit preflight") {
		return 128, "", "commit-tree was handed no identity\n"
	}
	if len(parents) == 1 && handed {
		return 128, "", "a squash was handed an identity in place of the worktree's\n"
	}
	name, failure := writeObject(world.gitDir, "commit", commitContent(tree, message, 1764763400, parents...))
	if failure != nil {
		return 128, "", failure.Error() + "\n"
	}
	if len(parents) == 1 {
		world.mutex.Lock()
		world.squashed = name
		world.mutex.Unlock()
	}
	return 0, name + "\n", ""
}

// newest is what for-each-ref says of the refs its patterns match, newest by committer date first, ties by refname
// descending, as `--sort=-refname --sort=-committerdate --count=1 --format=%(refname)%09%(refname:short)` asks. A
// pattern matches a ref in full, up to a slash, or as a glob, as git reads one.
func (world *world) newest(arguments []string) string {
	patterns := slices.DeleteFunc(slices.Clone(arguments), func(argument string) bool { return strings.HasPrefix(argument, "--") })
	matched := []string{}
	for ref := range world.refs {
		if slices.ContainsFunc(patterns, func(pattern string) bool {
			globbed, _ := path.Match(pattern, ref)
			return ref == pattern || strings.HasPrefix(ref, strings.TrimSuffix(pattern, "/")+"/") || globbed
		}) {
			matched = append(matched, ref)
		}
	}
	if len(matched) == 0 {
		return ""
	}
	slices.SortFunc(matched, func(first string, second string) int {
		if world.refs[first].date != world.refs[second].date {
			return int(world.refs[second].date - world.refs[first].date)
		}
		return strings.Compare(second, first)
	})
	return matched[0] + "\t" + strings.TrimPrefix(matched[0], "refs/remotes/") + "\n"
}

// commitHeader is the tree and the parents of a commit the world's .git holds, and whether it holds it.
func (world *world) commitHeader(name string) (string, []string, bool) {
	if !isCommitName(name) {
		return "", nil, false
	}
	if _, failure := os.Stat(filepath.Join(world.gitDir, "objects", name[:2], name[2:])); failure != nil {
		return "", nil, false
	}
	header, _, _ := strings.Cut(world.readCommit(name), "\n\n")
	tree, parents := "", []string{}
	for _, line := range strings.Split(header, "\n") {
		if value, found := strings.CutPrefix(line, "tree "); found {
			tree = value
		}
		if value, found := strings.CutPrefix(line, "parent "); found {
			parents = append(parents, value)
		}
	}
	return tree, parents, true
}

// readCommit is a commit the world's .git holds, as git writes it, after its header.
func (world *world) readCommit(name string) string {
	world.t.Helper()
	compressed, failure := os.ReadFile(filepath.Join(world.gitDir, "objects", name[:2], name[2:]))
	if failure != nil {
		world.t.Fatal(failure)
	}
	reading, failure := zlib.NewReader(bytes.NewReader(compressed))
	if failure != nil {
		world.t.Fatal(failure)
	}
	var inflated bytes.Buffer
	if _, failure := inflated.ReadFrom(reading); failure != nil {
		world.t.Fatal(failure)
	}
	_, content, _ := strings.Cut(inflated.String(), "\x00")
	return content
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

// A project that declares Draft opens its pull request as a draft, and one that doesn't opens it ready, as before.
func TestSubmitOpensADraftWhenTheProjectDeclaresOne(t *testing.T) {
	t.Parallel()
	for _, opens := range []struct {
		name  string
		draft bool
	}{{"draft", true}, {"ready", false}} {
		t.Run(opens.name, func(t *testing.T) {
			t.Parallel()
			world := newWorld(t, "Measure the module")
			declaration := declared()
			declaration.Draft = opens.draft
			ran := world.submit(declaration, standardArguments...)
			if ran.exit != 0 {
				t.Fatalf("submit exited %d\n%s\n%s", ran.exit, ran.output, ran.errors)
			}
			askedDraft := slices.ContainsFunc(world.asked, func(asked string) bool {
				return strings.HasPrefix(asked, "gh pr create ") && strings.HasSuffix(asked, " --draft")
			})
			if askedDraft != opens.draft {
				t.Errorf("gh pr create asked as a draft: %t, want %t:\n%s", askedDraft, opens.draft, strings.Join(world.asked, "\n"))
			}
		})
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
		t.Errorf("a merge was made of a conflict:\n%s", strings.Join(world.asked, "\n"))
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
		{"a preflight step named as the kit's", withPreflight(declared(), steward.Step{Name: notHeldStepName, Phase: report.PhasePreflight, Run: func(*steward.Context) error { return nil }}), standardArguments, `step "NotHeldByBase" takes a name`},
		{"a preflight step named FirstParent", withPreflight(declared(), steward.Step{Name: steward.FirstParentStepName, Phase: report.PhasePreflight, Run: func(*steward.Context) error { return nil }}), standardArguments, `step "FirstParent" takes a name`},
		{"both --squash and --no-squash", squashDeclared(), append(slices.Clone(standardArguments), "--squash", "--no-squash"), "was given both"},
		{"a squash asked with no kept branch declared", declared(), append(slices.Clone(standardArguments), "--squash"), "declares no KeptBranchPrefix"},
		{"a squash declared with no kept branch", withSquash(declared()), standardArguments, "declares no KeptBranchPrefix"},
		{"an opener with no program", withOpener(declared(), &Opener{Arguments: []string{"open"}}), standardArguments, "opener names no program"},
		{"a draft beside an opener", withDraft(withOpener(declared(), &Opener{Program: "land", Arguments: []string{"open"}})), standardArguments, "Draft is gh's alone"},
		{"a fetch with no refspecs", withFetch(declared(), &Fetch{BaseRef: "refs/remotes/origin/main"}), standardArguments, "fetch names no refspec"},
		{"a fetch with no base ref", withFetch(declared(), &Fetch{Refspecs: []string{"+refs/heads/main:refs/remotes/origin/main"}}), standardArguments, "BaseRef"},
		{"a base ref no refspec fetches into", withFetch(declared(), &Fetch{Refspecs: []string{"+refs/heads/main:refs/remotes/origin/trunk", "+refs/heads/queue/*:refs/remotes/origin/queue/*", "refs/heads/main"}, BaseRef: "refs/remotes/origin/main"}), standardArguments, "none of its refspecs fetches into it"},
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
// the candidate and what it was merged onto as the base; one that fails says its line and stops submit before the
// project's checks, with nothing pushed.
func TestSubmitsPreflightRunsTheProjectsOwnStepsOnTheMerge(t *testing.T) {
	t.Parallel()
	world := newWorld(t, "Measure the module")
	var candidate, base string
	scan := steward.Step{Name: "MessageScan", Phase: report.PhasePreflight, Run: func(stepContext *steward.Context) error {
		candidate, base = *stepContext.Inputs.Candidate, *stepContext.Inputs.Base
		return stepContext.Fail(report.Failure{Message: "the merge's message holds a word the scan refuses"})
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

// squashDeclared is the tests' declaration, with checks, keeping a squash's head under kept/.
func squashDeclared(checks ...Check) Declaration {
	declaration := declared(checks...)
	declaration.KeptBranchPrefix = "kept/"
	return declaration
}

// withSquash is declaration squashing every submit unless --no-squash is given.
func withSquash(declaration Declaration) Declaration {
	declaration.Squash = true
	return declaration
}

// withOpener is declaration opening its landings with opener.
func withOpener(declaration Declaration, opener *Opener) Declaration {
	declaration.Opener = opener
	return declaration
}

// withDraft is declaration opening its pull requests as drafts.
func withDraft(declaration Declaration) Declaration {
	declaration.Draft = true
	return declaration
}

// withFetch is declaration fetching what fetch declares.
func withFetch(declaration Declaration, fetch *Fetch) Declaration {
	declaration.Fetch = fetch
	return declaration
}

// squashArguments are the task and title every squash submits with, and --squash.
var squashArguments = append(slices.Clone(standardArguments), "--squash")

// squash is the squash commit-tree wrote, the commit it was asked for with a single parent, or empty when none was.
func (world *world) squash() string {
	world.mutex.Lock()
	defer world.mutex.Unlock()
	return world.squashed
}

// commitTrees counts the commits asked of commit-tree: the squashes, of a single parent, and the merges.
func (world *world) commitTrees() (squashes int, merges int) {
	world.mutex.Lock()
	defer world.mutex.Unlock()
	for _, asked := range world.asked {
		if strings.HasPrefix(asked, "git commit-tree ") {
			if strings.Count(asked, " -p ") == 1 {
				squashes++
			} else {
				merges++
			}
		}
	}
	return squashes, merges
}

// A squash is one commit: the head's tree, on the base, its message the title, a blank line and the head's commits'
// subjects, oldest first, made by the worktree's own identity and signing. The head is kept on origin under the
// declared prefix, pushed as it is and never forced, before the squash is pushed to the branch and opened. The checks
// read the squash, and the preflight its merge onto the base, as it would a head's, so a head whose commits the rule
// refuses lands as one it accepts, the squash's subject being the title.
func TestSubmitSquashesTheHeadIntoOneCommitOnTheBase(t *testing.T) {
	t.Parallel()
	world := newWorld(t, "measure the module")
	world.subjects = []string{"measure the module", "Gate it", "Fix the gate"}
	var checked string
	var candidate, base string
	scan := steward.Step{Name: "MessageScan", Phase: report.PhasePreflight, Run: func(stepContext *steward.Context) error {
		candidate, base = *stepContext.Inputs.Candidate, *stepContext.Inputs.Base
		return nil
	}}
	declaration := withPreflight(squashDeclared(Check{Said: "the head", Run: func(checking *Checking) (string, error) {
		checked = checking.Head
		return "", nil
	}}), scan)
	ran := world.submit(declaration, squashArguments...)
	if ran.exit != 0 {
		t.Fatalf("a squash exited %d\n%s\n%s", ran.exit, ran.output, ran.errors)
	}
	squash := world.squash()
	if squash == "" || squash == world.head {
		t.Fatalf("no squash was said:\n%s", ran.errors)
	}
	wantMessage := testTitle + " (#" + testTask + ")\n\nThe 3 commits it squashes, oldest first, kept on origin as " + testKept + ":\n\n- measure the module\n- Gate it\n- Fix the gate\n"
	content := world.readCommit(squash)
	header, message, _ := strings.Cut(content, "\n\n")
	if !strings.HasPrefix(header, "tree "+world.tree+"\nparent "+world.onto+"\nauthor ") || strings.Count(header, "parent ") != 1 || message != wantMessage {
		t.Errorf("the squash is\n%s\nwant the head's tree on %s, its message\n%s", content, world.onto, wantMessage)
	}
	if world.askedAny("git commit-tree --no-gpg-sign -p " + world.onto + " -m") {
		t.Errorf("the squash wasn't left to the worktree's signing:\n%s", strings.Join(world.asked, "\n"))
	}
	if squashes, merges := world.commitTrees(); squashes != 1 || merges != 1 {
		t.Errorf("commit-tree made %d squashes and %d merges, want the squash and the preflight's merge of it", squashes, merges)
	}
	if checked != squash || candidate == "" || base != world.onto || !strings.Contains(world.readCommit(candidate), "\nparent "+world.onto+"\nparent "+squash+"\n") {
		t.Errorf("the check read %s, and the preflight the candidate %s on %s, want the squash %s and its merge onto %s", checked, candidate, base, squash, world.onto)
	}
	if !strings.Contains(ran.errors, subjectsStepName+" Passed") || !strings.Contains(ran.errors, notHeldStepName+" Passed") {
		t.Errorf("the preflight kit didn't pass the squash:\n%s", ran.errors)
	}
	kept := slices.Index(world.asked, "git push origin "+world.head+":refs/heads/"+testKept)
	pushed := slices.Index(world.asked, "git push origin "+squash+":refs/heads/"+testBranch)
	if kept < 0 || pushed < 0 || kept > pushed {
		t.Errorf("the head wasn't kept as %s before the squash was pushed to %s:\n%s", testKept, testBranch, strings.Join(world.asked, "\n"))
	}
	if slices.ContainsFunc(world.asked, func(asked string) bool {
		return strings.HasPrefix(asked, "git push") && (strings.Contains(asked, "--force") || strings.Contains(asked, " +"))
	}) {
		t.Errorf("a push was forced:\n%s", strings.Join(world.asked, "\n"))
	}
	if !world.askedAny("gh pr create --repo example/project --base main --head "+testBranch+" --title "+testTitle+" (#"+testTask+") --body Opened by `submit`, which ran each check below on "+short(squash)) ||
		!strings.HasSuffix(ran.output, fakeAddress+"\n") {
		t.Errorf("the squash's pull request wasn't opened:\n%s\n%s", strings.Join(world.asked, "\n"), ran.output)
	}
}

// A squash's message lists the first 50 of the head's commits' subjects, and says how many more there are.
func TestSubmitsSquashListsAtMostFiftySubjects(t *testing.T) {
	t.Parallel()
	world := newWorld(t, "Measure the module")
	world.subjects = []string{}
	for index := 1; index <= 53; index++ {
		world.subjects = append(world.subjects, fmt.Sprintf("Commit %d", index))
	}
	ran := world.submit(squashDeclared(), squashArguments...)
	squash := world.squash()
	if ran.exit != 0 || squash == "" {
		t.Fatalf("a squash exited %d\n%s\n%s", ran.exit, ran.output, ran.errors)
	}
	_, message, _ := strings.Cut(world.readCommit(squash), "\n\n")
	if !strings.Contains(message, "\nThe 53 commits it squashes, oldest first,") || !strings.Contains(message, "\n- Commit 1\n") ||
		!strings.HasSuffix(message, "\n- Commit 50\n- and 3 more\n") || strings.Contains(message, "Commit 51") {
		t.Errorf("the squash's message is\n%s", message)
	}
}

// A head the base has moved past is refused, naming that it must take the base first, since a squash of it would
// drop the base's later changes; nothing is made, checked or pushed.
func TestSubmitsSquashRefusesAHeadBehindTheBase(t *testing.T) {
	t.Parallel()
	world := newWorld(t, "Measure the module")
	tree, failure := writeObject(world.gitDir, "tree", treeContent(strings.Repeat("c3", 20)))
	if failure != nil {
		t.Fatal(failure)
	}
	world.mergedTrees = map[string]string{world.onto: tree}
	ran := world.submit(squashDeclared(Program("the tests", "tests")), squashArguments...)
	if ran.exit != 1 || !strings.Contains(ran.errors, "hasn't taken origin/main at "+short(world.onto)) || !strings.Contains(ran.errors, "take the base first") {
		t.Errorf("a head behind the base exited %d, saying\n%s", ran.exit, ran.errors)
	}
	if squashes, _ := world.commitTrees(); squashes != 0 || world.askedAny("tests") {
		t.Errorf("a head behind the base was squashed or checked:\n%s", strings.Join(world.asked, "\n"))
	}
	expectNothingPushed(t, world)
}

// A head that conflicts with the base is refused naming the paths, as a merge that conflicts is.
func TestSubmitsSquashRefusesAConflict(t *testing.T) {
	t.Parallel()
	world := newWorld(t, "Measure the module")
	world.conflicts = []string{"a.txt"}
	ran := world.submit(squashDeclared(), squashArguments...)
	if ran.exit != 1 || !strings.Contains(ran.errors, "doesn't merge onto origin/main at "+short(world.onto)) || !strings.Contains(ran.errors, "it conflicts in a.txt") {
		t.Errorf("a conflict exited %d, saying\n%s", ran.exit, ran.errors)
	}
	if squashes, _ := world.commitTrees(); squashes != 0 {
		t.Errorf("a conflict was squashed:\n%s", strings.Join(world.asked, "\n"))
	}
	expectNothingPushed(t, world)
}

// A kept branch origin already has is refused naming it, before any check runs, since the record is never rewritten.
func TestSubmitsSquashRefusesAKeptBranchOriginHas(t *testing.T) {
	t.Parallel()
	world := newWorld(t, "Measure the module")
	world.held = strings.Repeat("d4", 20) + "\trefs/heads/" + testKept + "\n"
	ran := world.submit(squashDeclared(Program("the tests", "tests")), squashArguments...)
	if ran.exit != 1 || !strings.Contains(ran.errors, "origin already has the branch "+testKept+", at d4d4d4d4d4d4, and the head it would keep is "+short(world.head)) {
		t.Errorf("a kept branch origin has exited %d, saying\n%s", ran.exit, ran.errors)
	}
	if world.askedAny("tests") || world.askedAny("git commit-tree") {
		t.Errorf("a check ran or a squash was made:\n%s", strings.Join(world.asked, "\n"))
	}
	expectNothingPushed(t, world)
}

// A squash writes its commit as an object alone: every git submit asks reads, fetches, writes objects or pushes, and
// none moves the worktree, the index or a local branch.
func TestSubmitsSquashMovesNothingLocal(t *testing.T) {
	t.Parallel()
	world := newWorld(t, "Measure the module")
	ran := world.submit(squashDeclared(), squashArguments...)
	if ran.exit != 0 {
		t.Fatalf("a squash exited %d\n%s\n%s", ran.exit, ran.output, ran.errors)
	}
	if squashes, _ := world.commitTrees(); squashes != 1 {
		t.Errorf("no squash was made:\n%s", strings.Join(world.asked, "\n"))
	}
	objectsOnly := []string{"check-ref-format", "rev-parse", "status", "diff-index", "fetch", "ls-remote", "merge-base", "diff", "for-each-ref", "merge-tree", "rev-list", "commit-tree", "push"}
	for _, asked := range world.asked {
		if command, isGit := strings.CutPrefix(asked, "git "); isGit && !slices.Contains(objectsOnly, strings.Fields(command)[0]) {
			t.Errorf("a squash asked git to %s", command)
		}
	}
}

// A squash's dry run makes the squash and runs every check on it, says what it would keep, push and open, and pushes
// and opens nothing.
func TestSubmitsSquashDryRunPushesNothing(t *testing.T) {
	t.Parallel()
	world := newWorld(t, "Measure the module")
	ran := world.submit(squashDeclared(Program("the tests", "tests")), append(slices.Clone(squashArguments), "--dry-run")...)
	squash := world.squash()
	want := "a dry run, so nothing pushed: it would keep " + short(world.head) + " as origin's " + testKept + ", push its squash " + short(squash) + " to origin's " + testBranch + " and open a pull request onto main"
	if ran.exit != 0 || squash == "" || !strings.Contains(ran.output, want) {
		t.Errorf("a squash's dry run exited %d, saying\n%s\n%s\nwant %q", ran.exit, ran.output, ran.errors, want)
	}
	if !world.askedAny("tests") {
		t.Errorf("a dry run didn't run the checks")
	}
	expectNothingPushed(t, world)
}

// The command line wins over the declaration: a project that squashes every submit opens one as it is with
// --no-squash, and squashes with neither given.
func TestSubmitsCommandLineWinsOverTheDeclaredSquash(t *testing.T) {
	t.Parallel()
	unsquashed := newWorld(t, "Measure the module")
	ran := unsquashed.submit(withSquash(squashDeclared()), append(slices.Clone(standardArguments), "--no-squash")...)
	if squashes, merges := unsquashed.commitTrees(); ran.exit != 0 || squashes != 0 || merges != 1 || !unsquashed.askedAny("git push origin "+unsquashed.head+":refs/heads/"+testBranch) {
		t.Errorf("--no-squash exited %d, making %d squashes and %d merges:\n%s", ran.exit, squashes, merges, strings.Join(unsquashed.asked, "\n"))
	}
	squashed := newWorld(t, "Measure the module")
	ran = squashed.submit(withSquash(squashDeclared()), standardArguments...)
	if squashes, merges := squashed.commitTrees(); ran.exit != 0 || squashes != 1 || merges != 1 {
		t.Errorf("a declared squash exited %d, making %d squashes and %d merges:\n%s", ran.exit, squashes, merges, strings.Join(squashed.asked, "\n"))
	}
}

// A declared opener is handed the commit pushed, the branch, the title and the body, each one argument after its
// own joined to its value by `=`, so a title opening with a dash is no flag, in place of gh, which is never asked; its
// last line is said last. A project with an opener declares no repository on GitHub.
func TestSubmitHandsTheDeclaredOpenerTheLanding(t *testing.T) {
	t.Parallel()
	world := newWorld(t, "Measure the module")
	declaration := withOpener(declared(Program("the tests", "tests")), &Opener{Program: "land", Arguments: []string{"open"}})
	declaration.Repository = ""
	ran := world.submit(declaration, "--task", testTask, "--title", "--dry-run reads as a title", "--branch", testBranch)
	if ran.exit != 0 || !strings.HasSuffix(ran.output, "\n"+fakeLanding+"\n") {
		t.Fatalf("a declared opener exited %d, saying\n%s\n%s", ran.exit, ran.output, ran.errors)
	}
	if len(world.opened) != 1 {
		t.Fatalf("the opener was asked %d times", len(world.opened))
	}
	handed := world.opened[0]
	want := []string{"open", "--commit=" + world.head, "--branch=" + testBranch, "--title=--dry-run reads as a title (#" + testTask + ")"}
	if len(handed) != len(want)+1 || !slices.Equal(handed[:len(want)], want) || !strings.HasPrefix(handed[len(want)], "--body=Opened by `submit`") || !strings.Contains(handed[len(want)], "- the tests: passed in") {
		t.Errorf("the opener was handed %q", handed)
	}
	if world.askedAny("gh ") {
		t.Errorf("gh was asked with an opener declared:\n%s", strings.Join(world.asked, "\n"))
	}
}

// A declared opener that fails is said in its own words, the commit pushed and the landing not open.
func TestSubmitSaysADeclaredOpenerThatFailed(t *testing.T) {
	t.Parallel()
	world := newWorld(t, "Measure the module")
	world.codes["land"] = 3
	ran := world.submit(withOpener(declared(), &Opener{Program: "land"}), standardArguments...)
	if ran.exit != 1 || !strings.Contains(ran.errors, "is pushed to origin's "+testBranch+", and its landing didn't open: land exited 3: the queue is closed") {
		t.Errorf("a failed opener exited %d, saying\n%s", ran.exit, ran.errors)
	}
}

// A declared fetch fetches its refspecs in place of the base and the queue's groups, and the preflight merges onto
// the newest of the bases it names, never a ref it doesn't name however new; a check's fork point is read against its
// BaseRef.
func TestSubmitFetchesTheDeclaredRefspecsAndMergesOntoTheNewestBase(t *testing.T) {
	t.Parallel()
	world := newWorld(t, "Measure the module")
	groupTree, failure := writeObject(world.gitDir, "tree", treeContent(strings.Repeat("c3", 20)))
	if failure != nil {
		t.Fatal(failure)
	}
	group, failure := writeObject(world.gitDir, "commit", commitContent(groupTree, "Land another change", 1764763350, world.onto))
	if failure != nil {
		t.Fatal(failure)
	}
	world.refs = map[string]fetched{
		"refs/remotes/origin/trunk":                        {commit: world.onto, date: 1764763200},
		"refs/remotes/origin/landing/trunk/7":              {commit: group, date: 1764763350},
		"refs/remotes/origin/gh-readonly-queue/trunk/pr-9": {commit: strings.Repeat("e5", 20), date: 1764763390},
	}
	declaration := withFetch(declared(), &Fetch{
		Refspecs:  []string{"+refs/heads/trunk:refs/remotes/origin/trunk", "+refs/heads/landing/trunk/*:refs/remotes/origin/landing/trunk/*"},
		BaseRef:   "refs/remotes/origin/trunk",
		GroupRefs: []string{"refs/remotes/origin/landing/trunk/"},
	})
	declaration.Base = "trunk"
	ran := world.submit(declaration, standardArguments...)
	if ran.exit != 0 {
		t.Fatalf("a declared fetch exited %d\n%s\n%s", ran.exit, ran.output, ran.errors)
	}
	if !slices.Contains(world.asked, "git fetch --no-recurse-submodules --prune origin +refs/heads/trunk:refs/remotes/origin/trunk +refs/heads/landing/trunk/*:refs/remotes/origin/landing/trunk/*") {
		t.Errorf("the declared refspecs weren't fetched, alone:\n%s", strings.Join(world.asked, "\n"))
	}
	if !strings.Contains(ran.output, "onto "+short(group)+" (origin/landing/trunk/7)") {
		t.Errorf("the preflight didn't merge onto the newest declared base:\n%s", ran.output)
	}
	if !world.askedAny("git merge-base refs/remotes/origin/trunk " + world.head) {
		t.Errorf("the fork point wasn't read against the declared base ref:\n%s", strings.Join(world.asked, "\n"))
	}
	if !world.askedAny("gh pr create --repo example/project --base trunk ") {
		t.Errorf("the pull request didn't open onto the base:\n%s", strings.Join(world.asked, "\n"))
	}
}

// A squash is made on the base itself, never on a group of the queue newer than it, since the squash is pushed and a
// group's commits are other pull requests' work: a head up to date with the base is squashed onto the base, though
// merging it onto the group would give another tree, and the preflight then judges the squash's merge onto the group.
func TestSubmitsSquashIsMadeOnTheBaseNeverAGroup(t *testing.T) {
	t.Parallel()
	world := newWorld(t, "Measure the module")
	write := func(kind string, content []byte) string {
		t.Helper()
		name, failure := writeObject(world.gitDir, kind, content)
		if failure != nil {
			t.Fatal(failure)
		}
		return name
	}
	group := write("commit", commitContent(write("tree", treeContent(strings.Repeat("c3", 20))), "Land another change", 1764763350, world.onto))
	groupMerged := write("tree", treeContent(strings.Repeat("c4", 20)))
	world.refs["refs/remotes/origin/gh-readonly-queue/main/pr-5"] = fetched{commit: group, date: 1764763350}
	world.mergedTrees = map[string]string{group: groupMerged}
	ran := world.submit(squashDeclared(), squashArguments...)
	if ran.exit != 0 {
		t.Fatalf("a head up to date with the base exited %d\n%s\n%s", ran.exit, ran.output, ran.errors)
	}
	squash := world.squash()
	if squash == "" || !strings.Contains(world.readCommit(squash), "\nparent "+world.onto+"\nauthor ") {
		t.Errorf("the squash %s isn't on the base %s:\n%s", squash, world.onto, strings.Join(world.asked, "\n"))
	}
	if !world.askedAny("git commit-tree --no-gpg-sign -p "+group+" -p "+squash+" ") || !strings.Contains(ran.output, "onto "+short(group)+" (origin/gh-readonly-queue/main/pr-5)") {
		t.Errorf("the preflight didn't judge the squash's merge onto the newest group:\n%s\n%s", ran.output, strings.Join(world.asked, "\n"))
	}
	if !world.askedAny("git push origin " + squash + ":refs/heads/" + testBranch) {
		t.Errorf("the squash wasn't pushed:\n%s", strings.Join(world.asked, "\n"))
	}
}

// A kept branch origin already holds at this same head is the record an earlier run kept before its push of the
// squash failed: the run goes on, pushing the squash and never the kept branch again.
func TestSubmitsSquashGoesOnWhenTheHeadIsAlreadyKept(t *testing.T) {
	t.Parallel()
	world := newWorld(t, "Measure the module")
	world.held = world.head + "\trefs/heads/" + testKept + "\n"
	ran := world.submit(squashDeclared(), squashArguments...)
	if ran.exit != 0 || !strings.Contains(ran.errors, "origin's "+testKept+" already holds "+short(world.head)) {
		t.Fatalf("a head already kept exited %d\n%s\n%s", ran.exit, ran.output, ran.errors)
	}
	if world.askedAny("git push origin "+world.head) || !world.askedAny("git push origin "+world.squash()+":refs/heads/"+testBranch) {
		t.Errorf("the kept branch was pushed again, or the squash wasn't:\n%s", strings.Join(world.asked, "\n"))
	}
}

// A head that brings no commit onto the base is refused, with nothing to squash, before any check runs.
func TestSubmitsSquashRefusesAHeadThatBringsNoCommit(t *testing.T) {
	t.Parallel()
	world := newWorld(t, "Measure the module")
	world.subjects = nil
	ran := world.submit(squashDeclared(Program("the tests", "tests")), squashArguments...)
	if ran.exit != 1 || !strings.Contains(ran.errors, "brings no commit onto origin/main at "+short(world.onto)+", so there is nothing to squash") {
		t.Errorf("a head that brings no commit exited %d, saying\n%s", ran.exit, ran.errors)
	}
	if squashes, _ := world.commitTrees(); squashes != 0 || world.askedAny("tests") {
		t.Errorf("a head that brings no commit was squashed or checked:\n%s", strings.Join(world.asked, "\n"))
	}
	expectNothingPushed(t, world)
}

// A check's fork point is what merge-base answers of the base ref and the head, which may be other than the base's
// tip, and the files it is handed are those the head changes against that fork point.
func TestSubmitReadsTheChangedFilesFromTheForkPoint(t *testing.T) {
	t.Parallel()
	world := newWorld(t, "Measure the module")
	world.forkPoint = strings.Repeat("f6", 20)
	var seen *Checking
	ran := world.submit(declared(Check{Said: "the change's files", Run: func(checking *Checking) (string, error) {
		seen = checking
		return "", nil
	}}), standardArguments...)
	if ran.exit != 0 || seen == nil || seen.ForkPoint != world.forkPoint {
		t.Fatalf("exited %d, the check handed %+v, want the fork point %s\n%s", ran.exit, seen, world.forkPoint, ran.errors)
	}
	if !world.askedAny("git merge-base refs/remotes/origin/main "+world.head) || !world.askedAny("git diff --name-only --no-renames -z "+world.forkPoint+" "+world.head) {
		t.Errorf("the changed files weren't read against the fork point:\n%s", strings.Join(world.asked, "\n"))
	}
}

// pushedBefore is a commit an earlier submit titled title pushed to the branch, on tree with parents, its message the
// squash's of the head's one commit, written in the world's .git as a fetch of the branch would leave it, and origin's
// branches holding it at the branch and kept at the kept branch.
func (world *world) pushedBefore(title string, tree string, kept string, parents ...string) string {
	world.t.Helper()
	message := title + "\n\nThe commit it squashes, kept on origin as " + testKept + ":\n\n- " + world.subjects[0]
	pushed, failure := writeObject(world.gitDir, "commit", commitContent(tree, message, 1764763250, parents...))
	if failure != nil {
		world.t.Fatal(failure)
	}
	world.held = pushed + "\trefs/heads/" + testBranch + "\n" + kept + "\trefs/heads/" + testKept + "\n"
	return pushed
}

// A retry of a squash whose earlier run pushed the squash and kept the head, and whose opener then failed, takes the
// branch as pushed: the commit there has the head's tree, its one parent is the base, and the kept branch holds the
// head. It makes no squash and pushes nothing, and the preflight, the checks and the opener all read that commit.
func TestSubmitsSquashRetryOpensTheCommitAnEarlierRunPushed(t *testing.T) {
	t.Parallel()
	world := newWorld(t, "Measure the module")
	pushed := world.pushedBefore(testTitle+" (#"+testTask+")", world.tree, world.head, world.onto)
	var checked string
	ran := world.submit(squashDeclared(Check{Said: "the head", Run: func(checking *Checking) (string, error) {
		checked = checking.Head
		return "", nil
	}}), squashArguments...)
	if ran.exit != 0 || !strings.Contains(ran.errors, "origin's "+testBranch+" already holds "+short(pushed)) {
		t.Fatalf("a retry exited %d\n%s\n%s", ran.exit, ran.output, ran.errors)
	}
	if !world.askedAny("git fetch --no-recurse-submodules --no-write-fetch-head --refmap= origin refs/heads/" + testBranch) {
		t.Errorf("the branch's commit wasn't fetched as objects alone:\n%s", strings.Join(world.asked, "\n"))
	}
	if squashes, merges := world.commitTrees(); squashes != 0 || merges != 1 || world.askedAny("git push") {
		t.Errorf("a retry made %d squashes and %d merges, or pushed:\n%s", squashes, merges, strings.Join(world.asked, "\n"))
	}
	if checked != pushed || !world.askedAny("git commit-tree --no-gpg-sign -p "+world.onto+" -p "+pushed+" ") {
		t.Errorf("the check read %s and the preflight didn't merge %s:\n%s", checked, pushed, strings.Join(world.asked, "\n"))
	}
	if !world.askedAny("gh pr create --repo example/project --base main --head "+testBranch+" ") ||
		!slices.ContainsFunc(world.asked, func(asked string) bool {
			return strings.Contains(asked, "which ran each check below on "+short(pushed))
		}) {
		t.Errorf("the pull request wasn't opened with %s:\n%s", pushed, strings.Join(world.asked, "\n"))
	}
}

// A squash whose branch origin has at a commit of another tree than the head's is no earlier run of this one, and is
// refused naming both trees, before any check runs.
func TestSubmitsSquashRetryRefusesABranchOfAnotherTree(t *testing.T) {
	t.Parallel()
	world := newWorld(t, "Measure the module")
	other, failure := writeObject(world.gitDir, "tree", treeContent(strings.Repeat("c3", 20)))
	if failure != nil {
		t.Fatal(failure)
	}
	pushed := world.pushedBefore(testTitle+" (#"+testTask+")", other, world.head, world.onto)
	ran := world.submit(squashDeclared(Program("the tests", "tests")), squashArguments...)
	if ran.exit != 1 || !strings.Contains(ran.errors, "origin already has the branch "+testBranch+", at "+short(pushed)) ||
		!strings.Contains(ran.errors, "its tree is "+short(other)+", not the head's "+short(world.tree)) {
		t.Errorf("a branch of another tree exited %d, saying\n%s", ran.exit, ran.errors)
	}
	if world.askedAny("tests") {
		t.Errorf("a check ran:\n%s", strings.Join(world.asked, "\n"))
	}
	expectNothingPushed(t, world)
}

// A squash whose branch origin has at a commit on another parent than the base is refused naming both.
func TestSubmitsSquashRetryRefusesABranchOnAnotherParent(t *testing.T) {
	t.Parallel()
	world := newWorld(t, "Measure the module")
	pushed := world.pushedBefore(testTitle+" (#"+testTask+")", world.tree, world.head, world.head)
	ran := world.submit(squashDeclared(Program("the tests", "tests")), squashArguments...)
	if ran.exit != 1 || !strings.Contains(ran.errors, "origin already has the branch "+testBranch+", at "+short(pushed)) ||
		!strings.Contains(ran.errors, "its parents are "+short(world.head)+", not origin/main at "+short(world.onto)+" alone") {
		t.Errorf("a branch on another parent exited %d, saying\n%s", ran.exit, ran.errors)
	}
	expectNothingPushed(t, world)
}

// A squash whose branch origin has, whose kept branch holds another commit than the head, is refused naming the
// branch's commit, the kept branch's and the head.
func TestSubmitsSquashRetryRefusesAKeptBranchElsewhere(t *testing.T) {
	t.Parallel()
	world := newWorld(t, "Measure the module")
	pushed := world.pushedBefore(testTitle+" (#"+testTask+")", world.tree, strings.Repeat("d4", 20), world.onto)
	ran := world.submit(squashDeclared(Program("the tests", "tests")), squashArguments...)
	if ran.exit != 1 || !strings.Contains(ran.errors, "origin already has the branch "+testBranch+", at "+short(pushed)) ||
		!strings.Contains(ran.errors, "origin's "+testKept+" is at d4d4d4d4d4d4, not the head "+short(world.head)) {
		t.Errorf("a kept branch elsewhere exited %d, saying\n%s", ran.exit, ran.errors)
	}
	expectNothingPushed(t, world)
}

// A squash whose branch origin has at a commit whose message isn't the one this run would write, as a retry under
// another title leaves it, is refused naming the commit's subject and this run's title, so the landing never opens
// with one title over a commit that says another.
func TestSubmitsSquashRetryRefusesAnotherMessage(t *testing.T) {
	t.Parallel()
	world := newWorld(t, "Measure the module")
	pushed := world.pushedBefore("Measure the module first (#"+testTask+")", world.tree, world.head, world.onto)
	ran := world.submit(squashDeclared(Program("the tests", "tests")), squashArguments...)
	if ran.exit != 1 || !strings.Contains(ran.errors, "origin already has the branch "+testBranch+", at "+short(pushed)) ||
		!strings.Contains(ran.errors, `its subject is "Measure the module first (#`+testTask+`)", not this run's title "`+testTitle+` (#`+testTask+`)"`) {
		t.Errorf("a commit of another message exited %d, saying\n%s", ran.exit, ran.errors)
	}
	if world.askedAny("tests") || world.askedAny("gh ") {
		t.Errorf("a check ran or the landing opened:\n%s", strings.Join(world.asked, "\n"))
	}
	expectNothingPushed(t, world)
}

// A plain submit whose branch origin already has at this same head, as an earlier run whose opener failed left it,
// pushes nothing and opens the pull request on it.
func TestSubmitRetryOpensTheHeadAnEarlierRunPushed(t *testing.T) {
	t.Parallel()
	world := newWorld(t, "Measure the module")
	world.held = world.head + "\trefs/heads/" + testBranch + "\n"
	ran := world.submit(declared(Program("the tests", "tests")), standardArguments...)
	if ran.exit != 0 || !strings.HasSuffix(ran.output, fakeAddress+"\n") {
		t.Fatalf("a retry exited %d\n%s\n%s", ran.exit, ran.output, ran.errors)
	}
	if world.askedAny("git push") || !world.askedAny("gh pr create --repo example/project --base main --head "+testBranch+" ") {
		t.Errorf("a retry pushed, or opened nothing:\n%s", strings.Join(world.asked, "\n"))
	}
}
