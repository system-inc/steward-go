package steward

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/system-inc/steward-go/source/report"
)

// Trees the held tests' commits name. Telling the candidate from the base needs only their names, so neither is
// written.
var (
	exampleTreeOther = strings.Repeat("7f", 20)
	exampleGitlink   = strings.Repeat("c3", 20)
)

// commitOn is a commit's content as git writes it, on the tree given.
func commitOn(tree string, message string, parents ...string) []byte {
	return bytes.Replace(commitText(message, parents...), []byte(exampleTree), []byte(tree), 1)
}

// treeText is a tree's content as git writes it, its entries sorted as git sorts them: by name, a directory's as
// though it ended in a slash.
func treeText(entries ...gitTreeEntry) []byte {
	sortKey := func(entry gitTreeEntry) string {
		if isTreeMode(entry.mode) {
			return entry.name + "/"
		}
		return entry.name
	}
	sorted := slices.Clone(entries)
	slices.SortFunc(sorted, func(first gitTreeEntry, second gitTreeEntry) int {
		return strings.Compare(sortKey(first), sortKey(second))
	})
	var text bytes.Buffer
	for _, entry := range sorted {
		raw, failure := hex.DecodeString(entry.object)
		if failure != nil || len(raw) != 20 {
			panic(fmt.Sprintf("the entry %s names %q, which isn't an object's name", entry.name, entry.object))
		}
		fmt.Fprintf(&text, "%s %s\x00", entry.mode, entry.name)
		text.Write(raw)
	}
	return text.Bytes()
}

// runPreflight runs verify of a project holding steps then a Test step, in the checkout at root with the variables
// given, and reads its report as runWithFirstParent does.
func runPreflight(t *testing.T, root string, variables map[string]string, steps ...Step) firstParentRun {
	t.Helper()
	held := append(slices.Clone(steps), Step{Name: "Tests", Phase: report.PhaseTest, Run: func(*Context) error { return nil }})
	project := Project{Name: "example", Verify: &Command{Steps: held}}
	var standardOutput, standardError bytes.Buffer
	var ticks atomic.Int64
	start := time.Date(2026, time.December, 4, 12, 0, 0, 0, time.UTC)
	exit := Run(project, []string{"verify", "--report", "Log"}, Environment{
		StandardOutput:   &standardOutput,
		StandardError:    &standardError,
		Variables:        variables,
		WorkingDirectory: root,
		Now:              func() time.Time { return start.Add(time.Duration(ticks.Add(1)) * time.Millisecond) },
	})
	read, failure := report.ReadLog(strings.NewReader(standardOutput.String()), report.ReadOptions{Exit: &exit})
	if failure != nil || read.Answer != report.AnswerRead {
		t.Fatalf("the report doesn't read: %v %v\n%s", failure, read.Refusal, standardOutput.String())
	}
	ran := firstParentRun{exit: exit, stdout: standardOutput.String(), stderr: standardError.String()}
	for _, object := range read.Objects {
		switch typed := object.Object.(type) {
		case report.StepStarted:
			ran.objects = append(ran.objects, "Started "+typed.Name)
		case report.StepEnded:
			ran.objects = append(ran.objects, "Ended "+typed.Name+" "+string(typed.Outcome))
		case report.Failure:
			ran.objects = append(ran.objects, "Failure "+typed.Step)
			ran.failures = append(ran.failures, typed.Message)
		case report.End:
			ran.objects = append(ran.objects, "End "+string(typed.Outcome))
		}
	}
	return ran
}

// The reports a run of one kit step named Check leaves before the project's Test step.
var (
	checkPassed  = []string{"Started Check", "Ended Check Passed", "Started Tests", "Ended Tests Passed", "End Passed"}
	checkFailed  = []string{"Started Check", "Failure Check", "Ended Check Failed", "Ended Tests Skipped", "End Failed"}
	checkRefused = []string{"Started Check", "Ended Check Skipped", "Ended Tests Skipped", "End Refused"}
)

// expectFailedSaying holds a run to a failed Check whose one Failure says every one of words.
func expectFailedSaying(t *testing.T, ran firstParentRun, words ...string) {
	t.Helper()
	expectObjects(t, ran, checkFailed...)
	if ran.exit != 1 || len(ran.failures) != 1 {
		t.Fatalf("exit %d with Failures %q, want 1 with one Failure", ran.exit, ran.failures)
	}
	for _, word := range words {
		if !strings.Contains(ran.failures[0], word) {
			t.Errorf("the Failure says %q, want it to say %q", ran.failures[0], word)
		}
	}
}

// expectRefusedSaying holds a run to a refused Check that says words.
func expectRefusedSaying(t *testing.T, ran firstParentRun, words string) {
	t.Helper()
	expectObjects(t, ran, checkRefused...)
	if ran.exit != 2 || !strings.Contains(ran.stderr, words) {
		t.Errorf("exit %d, want 2 saying %q:\n%s", ran.exit, words, ran.stderr)
	}
}

// askAbout are the variables of an Ask judging candidate against base, so the library's FirstParent, which runs on
// Land alone, stays out of the report.
func askAbout(candidate string, base string) map[string]string {
	return map[string]string{"STEWARD_CANDIDATE": candidate, "STEWARD_BASE": base}
}

// heldHistory is a history of a base three commits long, base0 then base1 then base, each on its own tree, written
// in a checkout's git directory.
type heldHistory struct {
	root, gitDirectory  string
	base0, base1, base2 string
}

func writeHeldHistory(t *testing.T) heldHistory {
	t.Helper()
	root, gitDirectory := writeCheckout(t, "")
	written := heldHistory{root: root, gitDirectory: gitDirectory}
	written.base0 = writeLoose(t, gitDirectory, objectCommit, commitOn(strings.Repeat("10", 20), "The first commit"))
	written.base1 = writeLoose(t, gitDirectory, objectCommit, commitOn(strings.Repeat("11", 20), "The second", written.base0))
	written.base2 = writeLoose(t, gitDirectory, objectCommit, commitOn(exampleTree, "The third", written.base1))
	return written
}

// TestNotHeldByBasePassesAChangeThatLandsSomething passes a merge made on the base whose tree isn't the base's, and a
// commit that is no merge and none of the base's ancestors, whose history is walked to its root to say so.
func TestNotHeldByBasePassesAChangeThatLandsSomething(t *testing.T) {
	t.Parallel()
	written := writeHeldHistory(t)
	branch := writeLoose(t, written.gitDirectory, objectCommit, commitOn(exampleTreeOther, "area: a change", written.base0))
	merge := writeLoose(t, written.gitDirectory, objectCommit, commitOn(exampleTreeOther, "Merge", written.base2, branch))
	for _, candidate := range []string{merge, branch} {
		ran := runPreflight(t, written.root, askAbout(candidate, written.base2), NotHeldByBase("Check"))
		expectObjects(t, ran, checkPassed...)
	}
}

// TestNotHeldByBaseFailsAChangeThatLandsNothing fails the base itself, a merge whose tree is the base's, and one of the
// base's ancestors, each with a Failure naming the candidate.
func TestNotHeldByBaseFailsAChangeThatLandsNothing(t *testing.T) {
	t.Parallel()
	written := writeHeldHistory(t)
	branch := writeLoose(t, written.gitDirectory, objectCommit, commitOn(exampleTreeOther, "area: a change", written.base0))
	sameTree := writeLoose(t, written.gitDirectory, objectCommit, commitOn(exampleTree, "Merge", written.base2, branch))
	for _, given := range []struct {
		name      string
		candidate string
		saying    string
	}{
		{name: "TheBase", candidate: written.base2, saying: "is the base itself"},
		{name: "TheBasesTree", candidate: sameTree, saying: "has the tree of the base"},
		{name: "AnAncestor", candidate: written.base0, saying: "already holds the candidate"},
	} {
		t.Run(given.name, func(t *testing.T) {
			t.Parallel()
			ran := runPreflight(t, written.root, askAbout(given.candidate, written.base2), NotHeldByBase("Check"))
			expectFailedSaying(t, ran, given.saying, given.candidate)
		})
	}
}

// TestNotHeldByBaseReadsAShallowHistoryToItsEdge walks a base's history to the edge its shallow file names and not
// past it, and refuses a history that isn't shallow there and doesn't hold a parent, never passing on a walk cut short.
func TestNotHeldByBaseReadsAShallowHistoryToItsEdge(t *testing.T) {
	t.Parallel()
	missing := strings.Repeat("d4", 20)
	write := func(t *testing.T) (root string, gitDirectory string, candidate string, base string) {
		root, gitDirectory = writeCheckout(t, "")
		edge := writeLoose(t, gitDirectory, objectCommit, commitOn(strings.Repeat("10", 20), "The edge", missing))
		base = writeLoose(t, gitDirectory, objectCommit, commitOn(exampleTree, "The base", edge))
		candidate = writeLoose(t, gitDirectory, objectCommit, commitOn(exampleTreeOther, "area: a change", edge))
		return root, gitDirectory, candidate, base
	}
	t.Run("Shallow", func(t *testing.T) {
		t.Parallel()
		root, gitDirectory, candidate, base := write(t)
		edge, _ := readFirstParent(gitDirectory, base)
		if failure := os.WriteFile(filepath.Join(gitDirectory, "shallow"), []byte(*edge+"\n"), 0o644); failure != nil {
			t.Fatal(failure)
		}
		expectObjects(t, runPreflight(t, root, askAbout(candidate, base), NotHeldByBase("Check")), checkPassed...)
	})
	t.Run("NotShallow", func(t *testing.T) {
		t.Parallel()
		root, _, candidate, base := write(t)
		expectRefusedSaying(t, runPreflight(t, root, askAbout(candidate, base), NotHeldByBase("Check")), "the object "+missing+" can't be read")
	})
}

// TestNotHeldByBaseRefusesWhatItCantJudge refuses a run with no base, naming STEWARD_BASE, and a base the history
// doesn't hold.
func TestNotHeldByBaseRefusesWhatItCantJudge(t *testing.T) {
	t.Parallel()
	written := writeHeldHistory(t)
	ran := runPreflight(t, written.root, map[string]string{"STEWARD_CANDIDATE": written.base1}, NotHeldByBase("Check"))
	expectRefusedSaying(t, ran, "STEWARD_BASE is unset")
	ran = runPreflight(t, written.root, askAbout(written.base1, exampleBaseA), NotHeldByBase("Check"))
	expectRefusedSaying(t, ran, "no loose object and no pack holds it")
}

// pinnedCheckout writes a checkout whose HEAD is a commit on a tree holding the entries given, and answers its root.
func pinnedCheckout(t *testing.T, write func(gitDirectory string) []gitTreeEntry) string {
	t.Helper()
	root, gitDirectory := writeCheckout(t, "")
	tree := writeLoose(t, gitDirectory, objectTree, treeText(write(gitDirectory)...))
	head := writeLoose(t, gitDirectory, objectCommit, commitOn(tree, "area: a change", exampleBaseA))
	if failure := os.WriteFile(filepath.Join(gitDirectory, "HEAD"), []byte(head+"\n"), 0o644); failure != nil {
		t.Fatal(failure)
	}
	return root
}

// withGitmodules are a tree's entries with a .gitmodules holding text and a README, written in gitDirectory.
func withGitmodules(t *testing.T, gitDirectory string, text string, entries ...gitTreeEntry) []gitTreeEntry {
	t.Helper()
	modules := writeLoose(t, gitDirectory, objectBlob, []byte(text))
	readme := writeLoose(t, gitDirectory, objectBlob, []byte("hello\n"))
	return append([]gitTreeEntry{{mode: "100644", name: ".gitmodules", object: modules}, {mode: "100644", name: "README.md", object: readme}}, entries...)
}

// directoryOf writes a tree of entries in gitDirectory and answers its entry under name.
func directoryOf(t *testing.T, gitDirectory string, name string, entries ...gitTreeEntry) gitTreeEntry {
	t.Helper()
	return gitTreeEntry{mode: treeMode, name: name, object: writeLoose(t, gitDirectory, objectTree, treeText(entries...))}
}

// twoSubmodules is a .gitmodules naming two submodules, one at the root and one two directories down, spelled as a
// person might: a comment, a quoted path, a key in capitals.
const twoSubmodules = "# The tools the project builds with\n[submodule \"tools\"]\n\tpath = tools\n\turl = https://example.com/tools.git\n[submodule \"structure\"]\n\tPath = \"libraries/structure\" ; pinned\n"

// TestSubmodulesPinnedPassesGitlinks passes a candidate whose every submodule .gitmodules names is a gitlink, one at
// the root and one nested, read from the checkout's HEAD, and a candidate with no .gitmodules at all.
func TestSubmodulesPinnedPassesGitlinks(t *testing.T) {
	t.Parallel()
	pinned := pinnedCheckout(t, func(gitDirectory string) []gitTreeEntry {
		return withGitmodules(t, gitDirectory, twoSubmodules,
			gitTreeEntry{mode: gitlinkMode, name: "tools", object: exampleGitlink},
			directoryOf(t, gitDirectory, "libraries", gitTreeEntry{mode: gitlinkMode, name: "structure", object: exampleGitlink}),
		)
	})
	expectObjects(t, runPreflight(t, pinned, nil, SubmodulesPinned("Check")), checkPassed...)
	none := pinnedCheckout(t, func(gitDirectory string) []gitTreeEntry {
		return []gitTreeEntry{{mode: "100644", name: "README.md", object: writeLoose(t, gitDirectory, objectBlob, []byte("hello\n"))}}
	})
	expectObjects(t, runPreflight(t, none, nil, SubmodulesPinned("Check")), checkPassed...)
}

// TestSubmodulesPinnedFailsWhatIsntAGitlink fails a candidate recording a submodule as a symlink and another as
// nothing, naming both in one Failure, and one whose .gitmodules git can't read.
func TestSubmodulesPinnedFailsWhatIsntAGitlink(t *testing.T) {
	t.Parallel()
	root := pinnedCheckout(t, func(gitDirectory string) []gitTreeEntry {
		link := writeLoose(t, gitDirectory, objectBlob, []byte("../elsewhere/tools"))
		return withGitmodules(t, gitDirectory, twoSubmodules,
			gitTreeEntry{mode: "120000", name: "tools", object: link},
			directoryOf(t, gitDirectory, "libraries", gitTreeEntry{mode: "100644", name: "README.md", object: link}),
		)
	})
	expectFailedSaying(t, runPreflight(t, root, nil, SubmodulesPinned("Check")),
		"tools: recorded as a symlink, mode 120000", "libraries/structure: nothing is recorded there")
	unreadable := pinnedCheckout(t, func(gitDirectory string) []gitTreeEntry {
		return withGitmodules(t, gitDirectory, "[submodule \"tools\"]\n\tpath = \"tools\n",
			gitTreeEntry{mode: gitlinkMode, name: "tools", object: exampleGitlink})
	})
	expectFailedSaying(t, runPreflight(t, unreadable, nil, SubmodulesPinned("Check")), "a .gitmodules git can't read", "a quote isn't closed")
}

// TestSubmodulesPinnedRefusesATreeItCantRead refuses a candidate whose tree the history doesn't hold.
func TestSubmodulesPinnedRefusesATreeItCantRead(t *testing.T) {
	t.Parallel()
	root, gitDirectory := writeCheckout(t, "")
	candidate := writeLoose(t, gitDirectory, objectCommit, commitOn(exampleTreeOther, "area: a change"))
	expectRefusedSaying(t, runPreflight(t, root, map[string]string{"STEWARD_CANDIDATE": candidate}, SubmodulesPinned("Check")),
		"the object "+exampleTreeOther+" can't be read")
}

// TestReadSubmodulesReadsGitsGrammar reads .gitmodules as git's config parser does, each submodule as its name and
// its path, and refuses what git refuses.
func TestReadSubmodulesReadsGitsGrammar(t *testing.T) {
	t.Parallel()
	for _, given := range []struct {
		name string
		text string
		want []string
	}{
		{name: "Plain", text: "[submodule \"a\"]\n\tpath = a\n", want: []string{"a a"}},
		{name: "OlderSpelling", text: "[submodule.A]\npath=one\n", want: []string{"a one"}},
		{name: "CapitalsAndCarriageReturns", text: "[Submodule \"A\"]\r\n\tPATH = one\r\n", want: []string{"A one"}},
		{name: "ByteOrderMark", text: "\xef\xbb\xbf[submodule \"a\"]\npath = a\n", want: []string{"a a"}},
		{name: "QuotedSpaceAndComments", text: "; a comment\n[submodule \"a b\"] # beside\n path = \" spaced dir \" # after\n", want: []string{"a b  spaced dir "}},
		{name: "EscapesAndContinuation", text: "[submodule \"q\\\"uote\"]\n path = one\\\n/two \\\\ x\n", want: []string{"q\"uote one/two \\ x"}},
		{name: "LastPathWins", text: "[submodule \"a\"]\npath = old\n[submodule \"b\"]\npath = b\n[submodule \"a\"]\npath = new\n", want: []string{"a new", "b b"}},
		{name: "OtherSectionsAndKeys", text: "[core]\n\tpath = no\n[submodule \"a\"]\n\turl = x\n\tbranch\n\tpath = a\n", want: []string{"a a"}},
		{name: "SamePathTwice", text: "[submodule \"a\"]\npath = x\n[submodule \"b\"]\npath = x\n", want: []string{"a x"}},
		{name: "NoFinalNewline", text: "[submodule \"a\"]\npath = a", want: []string{"a a"}},
	} {
		t.Run(given.name, func(t *testing.T) {
			t.Parallel()
			submodules, failure := readSubmodules([]byte(given.text))
			namedPaths := []string{}
			for _, submodule := range submodules {
				namedPaths = append(namedPaths, submodule.name+" "+submodule.path)
			}
			if failure != nil || !slices.Equal(namedPaths, given.want) {
				t.Errorf("read %q, %v, want %q", namedPaths, failure, given.want)
			}
		})
	}
	for _, given := range []struct {
		name   string
		text   string
		saying string
	}{
		{name: "UnknownEscape", text: "[submodule \"a\"]\npath = a\\q\n", saying: "the escape \\q"},
		{name: "OpenQuote", text: "[submodule \"a\"]\npath = \"a\n", saying: "a quote isn't closed"},
		{name: "OutsideASection", text: "path = a\n", saying: "before any section"},
		{name: "UnclosedHeader", text: "[submodule \"a\"\npath = a\n", saying: "isn't followed by ]"},
		{name: "NoEquals", text: "[submodule \"a\"]\npath a\n", saying: "not ="},
		{name: "PathWithNoValue", text: "[submodule \"a\"]\npath\n", saying: "with no value"},
		{name: "NotAVariable", text: "[submodule \"a\"]\n1path = a\n", saying: "starts no section"},
	} {
		t.Run(given.name, func(t *testing.T) {
			t.Parallel()
			submodules, failure := readSubmodules([]byte(given.text))
			if failure == nil || !strings.Contains(failure.Error(), given.saying) {
				t.Errorf("read %+v, %v, want an error saying %q", submodules, failure, given.saying)
			}
		})
	}
}

// subjectsHistory is a base whose history took a branch commit, firstBranch, by a merge, and a candidate made on the
// base merging a branch that builds on firstBranch: the candidate brings the merge and the two commits after
// firstBranch, and not firstBranch, which the base already holds.
type subjectsHistory struct {
	root, candidate, base string
	brought               []string
}

func writeSubjectsHistory(t *testing.T) subjectsHistory {
	t.Helper()
	root, gitDirectory := writeCheckout(t, "")
	first := writeLoose(t, gitDirectory, objectCommit, commitOn(exampleTree, "The first commit"))
	firstBranch := writeLoose(t, gitDirectory, objectCommit, commitOn(exampleTree, "a subject the rule refuses, taken already", first))
	base := writeLoose(t, gitDirectory, objectCommit, commitOn(exampleTree, "Merge the first branch", first, firstBranch))
	secondBranch := writeLoose(t, gitDirectory, objectCommit, commitOn(exampleTree, "area: the second\nstill the subject\n\nThe body.", firstBranch))
	thirdBranch := writeLoose(t, gitDirectory, objectCommit, commitOn(exampleTree, "a subject the rule refuses", secondBranch))
	candidate := writeLoose(t, gitDirectory, objectCommit, commitOn(exampleTreeOther, "Merge the branch", base, thirdBranch))
	return subjectsHistory{root: root, candidate: candidate, base: base, brought: []string{candidate, thirdBranch, secondBranch}}
}

// areaRule is a project's rule for the tests: a commit of its own names an area before a colon, and a merge may say
// anything.
func areaRule(commit BroughtCommit) string {
	if len(commit.Parents) > 1 || strings.Contains(commit.Subject, ": ") {
		return ""
	}
	return "no `area: ` before what changed"
}

// TestSubjectsFitHoldsEachBroughtCommitToTheRule hands the rule exactly the commits the candidate brings, the
// candidate first, each subject read as git log's %s reads it, and passes when each fits.
func TestSubjectsFitHoldsEachBroughtCommitToTheRule(t *testing.T) {
	t.Parallel()
	written := writeSubjectsHistory(t)
	var handed []BroughtCommit
	ran := runPreflight(t, written.root, askAbout(written.candidate, written.base), SubjectsFit("Check", func(commit BroughtCommit) string {
		handed = append(handed, commit)
		return ""
	}))
	expectObjects(t, ran, checkPassed...)
	names := []string{}
	for _, commit := range handed {
		names = append(names, commit.Name)
	}
	if !slices.Equal(names, written.brought) {
		t.Fatalf("the rule was handed %q, want the brought commits %q", names, written.brought)
	}
	if handed[2].Subject != "area: the second still the subject" || !strings.HasSuffix(handed[2].Message, "The body.\n") {
		t.Errorf("the second branch commit was handed the subject %q and message %q", handed[2].Subject, handed[2].Message)
	}
	if len(handed[0].Parents) != 2 || handed[0].Parents[0] != written.base {
		t.Errorf("the candidate was handed the parents %q, want the base and the branch", handed[0].Parents)
	}
}

// TestSubjectsFitFailsNamingEachBrokenCommit fails with one Failure for each brought commit the rule refuses, naming
// it, its subject and the rule's reason, and none for the commit the base already took.
func TestSubjectsFitFailsNamingEachBrokenCommit(t *testing.T) {
	t.Parallel()
	written := writeSubjectsHistory(t)
	ran := runPreflight(t, written.root, askAbout(written.candidate, written.base), SubjectsFit("Check", areaRule))
	expectFailedSaying(t, ran, written.brought[1], `"a subject the rule refuses"`, "no `area: ` before what changed")
	ran = runPreflight(t, written.root, askAbout(written.candidate, written.base), SubjectsFit("Check", func(BroughtCommit) string { return "every subject is wrong" }))
	expectObjects(t, ran, "Started Check", "Failure Check", "Failure Check", "Failure Check", "Ended Check Failed", "Ended Tests Skipped", "End Failed")
	for index, name := range written.brought {
		if !strings.Contains(ran.failures[index], name) {
			t.Errorf("Failure %d says %q, want it to name %s", index, ran.failures[index], name)
		}
	}
}

// TestSubjectsFitRefusesWhatItCantJudge refuses a run with no base, naming STEWARD_BASE, a step given no rule, and a
// candidate the history doesn't hold.
func TestSubjectsFitRefusesWhatItCantJudge(t *testing.T) {
	t.Parallel()
	written := writeSubjectsHistory(t)
	expectRefusedSaying(t, runPreflight(t, written.root, map[string]string{"STEWARD_CANDIDATE": written.candidate}, SubjectsFit("Check", areaRule)), "STEWARD_BASE is unset")
	expectRefusedSaying(t, runPreflight(t, written.root, askAbout(written.candidate, written.base), SubjectsFit("Check", nil)), "given no rule")
	expectRefusedSaying(t, runPreflight(t, written.root, askAbout(exampleBaseB, written.base), SubjectsFit("Check", areaRule)), "no loose object and no pack holds it")
}

// TestTheKitRunsBesideFirstParent runs each step of the kit on a Land after the library's FirstParent, in the order
// the project gives them, and passes a merge made on the base that lands a change with a subject that fits.
func TestTheKitRunsBesideFirstParent(t *testing.T) {
	t.Parallel()
	root, gitDirectory := writeCheckout(t, "")
	readme := writeLoose(t, gitDirectory, objectBlob, []byte("hello\n"))
	tree := writeLoose(t, gitDirectory, objectTree, treeText(gitTreeEntry{mode: "100644", name: "README.md", object: readme}))
	base := writeLoose(t, gitDirectory, objectCommit, commitOn(exampleTree, "The first commit"))
	branch := writeLoose(t, gitDirectory, objectCommit, commitOn(tree, "area: a README", base))
	candidate := writeLoose(t, gitDirectory, objectCommit, commitOn(tree, "Merge the branch", base, branch))
	ran := runPreflight(t, root, map[string]string{"STEWARD_EVENT": "Land", "STEWARD_CANDIDATE": candidate, "STEWARD_BASE": base},
		NotHeldByBase("Held"), SubmodulesPinned("Pinned"), SubjectsFit("Subjects", areaRule))
	expectObjects(t, ran,
		"Started FirstParent", "Ended FirstParent Passed", "Started Held", "Ended Held Passed", "Started Pinned", "Ended Pinned Passed",
		"Started Subjects", "Ended Subjects Passed", "Started Tests", "Ended Tests Passed", "End Passed")
}

// TestTheKitRunsAsChecksInOneStep runs the kit's three as checks of one step through RunChecks, and a candidate that
// records a submodule as a symlink and brings a subject the rule refuses fails that step with both Failures in one run.
func TestTheKitRunsAsChecksInOneStep(t *testing.T) {
	t.Parallel()
	root, gitDirectory := writeCheckout(t, "")
	link := writeLoose(t, gitDirectory, objectBlob, []byte("../elsewhere/tools"))
	tree := writeLoose(t, gitDirectory, objectTree, treeText(withGitmodules(t, gitDirectory, twoSubmodules,
		gitTreeEntry{mode: "120000", name: "tools", object: link},
		directoryOf(t, gitDirectory, "libraries", gitTreeEntry{mode: gitlinkMode, name: "structure", object: exampleGitlink}),
	)...))
	base := writeLoose(t, gitDirectory, objectCommit, commitOn(exampleTree, "The first commit"))
	candidate := writeLoose(t, gitDirectory, objectCommit, commitOn(tree, "a subject the rule refuses", base))
	checks := []Check{NotHeldByBase("Held").Check(), SubmodulesPinned("Pinned").Check(), SubjectsFit("Subjects", areaRule).Check()}
	ran := runPreflight(t, root, askAbout(candidate, base), Step{Name: "Kit", Phase: report.PhasePreflight, Run: func(stepContext *Context) error {
		return RunChecks(stepContext, checks)
	}})
	expectObjects(t, ran, "Started Kit", "Failure Kit", "Failure Kit", "Ended Kit Failed", "Ended Tests Skipped", "End Failed")
	if ran.exit != 1 || len(ran.failures) != 2 {
		t.Fatalf("exit %d with Failures %q, want 1 with two Failures", ran.exit, ran.failures)
	}
	for index, words := range [][]string{{"tools: recorded as a symlink, mode 120000"}, {candidate, "no `area: ` before what changed"}} {
		for _, word := range words {
			if !strings.Contains(ran.failures[index], word) {
				t.Errorf("Failure %d says %q, want it to say %q", index, ran.failures[index], word)
			}
		}
	}
}
