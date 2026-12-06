package steward

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

// exampleTime is the committer time commitText writes, which commitAt replaces.
const exampleTime = "1764763200"

// commitAt is a commit's content on exampleTree whose author and committer times are at.
func commitAt(message string, at int64, parents ...string) []byte {
	return []byte(strings.ReplaceAll(string(commitText(message, parents...)), exampleTime, strconv.FormatInt(at, 10)))
}

// writeLine writes count commits in gitDirectory, each the parent of the next and a minute older, the first with no
// parent at all, and answers their names oldest first.
func writeLine(t *testing.T, gitDirectory string, count int, first int64) []string {
	t.Helper()
	line := make([]string, 0, count)
	for index := range count {
		parents := []string{}
		if index > 0 {
			parents = append(parents, line[index-1])
		}
		line = append(line, writeLoose(t, gitDirectory, objectCommit, commitAt("main: commit "+strconv.Itoa(index), first+int64(index)*60, parents...)))
	}
	return line
}

// countedWalk opens gitDirectory's commits for a walk, with a counter on its object reads.
func countedWalk(t *testing.T, gitDirectory string) (commitWalk, *atomic.Int64) {
	t.Helper()
	read, failure := readCommitWalk(gitDirectory)
	if failure != nil {
		t.Fatal(failure)
	}
	reads := &atomic.Int64{}
	read.store.reads = reads
	return read, reads
}

// expectBrought holds broughtCommits from candidate against base to want, by name in order, and answers the reads it
// took.
func expectBrought(t *testing.T, gitDirectory string, candidate string, base string, want ...string) int64 {
	t.Helper()
	read, reads := countedWalk(t, gitDirectory)
	brought, failure := broughtCommits(read, candidate, base)
	if failure != nil {
		t.Fatalf("the walk from %s against %s: %v", candidate, base, failure)
	}
	names := []string{}
	for _, commit := range brought {
		names = append(names, commit.Name)
	}
	if !slices.Equal(names, want) {
		t.Errorf("the candidate brings %q, want %q", names, want)
	}
	return reads.Load()
}

// expectHolds holds whether base holds candidate to want, and whether the answer took the base's whole history to
// wantWhole, and answers the reads it took.
func expectHolds(t *testing.T, gitDirectory string, base string, candidate string, want bool, wantWhole bool) int64 {
	t.Helper()
	read, reads := countedWalk(t, gitDirectory)
	held, wholeHistory, failure := read.holds(base, candidate)
	if failure != nil {
		t.Fatalf("whether %s holds %s: %v", base, candidate, failure)
	}
	if held != want || wholeHistory != wantWhole {
		t.Errorf("whether %s holds %s answered %t, reading the whole history %t, want %t and %t", base, candidate, held, wholeHistory, want, wantWhole)
	}
	return reads.Load()
}

// readsMostForTwoCommits bounds the reads of a walk from a candidate bringing two commits that forked three commits
// back: those commits, the base and the commits down to the fork, the parents each read puts in the queue, and the
// slop's few more.
const readsMostForTwoCommits = 16

// TestTheWalkReadsWhatTheCandidateBrings holds the walk for a candidate of two commits, a merge made on the base and
// a branch commit forked three back, to a few reads, the same on a history of N commits and of 2N: the reads grow
// with what the candidate brings and how far back it forked, never with the history's length. Whether the base
// holds that branch commit reads as little.
func TestTheWalkReadsWhatTheCandidateBrings(t *testing.T) {
	t.Parallel()
	const length = 2000
	counts := map[string][]int64{}
	for _, count := range []int{length, 2 * length} {
		gitDirectory := t.TempDir()
		line := writeLine(t, gitDirectory, count, 1_700_000_000)
		base := line[count-1]
		top := int64(1_700_000_000 + count*60)
		branch := writeLoose(t, gitDirectory, objectCommit, commitAt("area: a change", top, line[count-4]))
		candidate := writeLoose(t, gitDirectory, objectCommit, commitAt("Merge", top+60, base, branch))
		counts["brought"] = append(counts["brought"], expectBrought(t, gitDirectory, candidate, base, candidate, branch))
		counts["holds"] = append(counts["holds"], expectHolds(t, gitDirectory, base, candidate, false, false))
		forked := expectHolds(t, gitDirectory, base, branch, false, true)
		t.Logf("whether the base holds the branch commit, which forked from its line, read the whole history: %d objects on %d commits", forked, count)
	}
	for name, reads := range counts {
		t.Logf("%s read %d objects on a history of %d commits and %d on one of %d", name, reads[0], length, reads[1], 2*length)
		if reads[0] > readsMostForTwoCommits || reads[1] != reads[0] {
			t.Errorf("%s read %d objects on %d commits and %d on %d, want at most %d on each and the same on both",
				name, reads[0], length, reads[1], 2*length, readsMostForTwoCommits)
		}
	}
}

// TestTheWalkFindsAForkFarBack walks a candidate forked far back down to the fork and no further, and finds an
// ancestor that far back held by the base.
func TestTheWalkFindsAForkFarBack(t *testing.T) {
	t.Parallel()
	gitDirectory := t.TempDir()
	line := writeLine(t, gitDirectory, 600, 1_700_000_000)
	base := line[len(line)-1]
	branch := writeLoose(t, gitDirectory, objectCommit, commitAt("area: an old change", 1_700_000_000+10*60+30, line[10]))
	candidate := writeLoose(t, gitDirectory, objectCommit, commitAt("Merge", 1_700_000_000+700*60, base, branch))
	// From the base down to the fork is 590 commits, and the 10 below it are read only as far as the slop reaches.
	reads := expectBrought(t, gitDirectory, candidate, base, candidate, branch)
	t.Logf("a candidate forked 590 commits back read %d objects", reads)
	if reads > 590+readsMostForTwoCommits {
		t.Errorf("the walk read %d objects, want at most the %d down to the fork and a few", reads, 590+readsMostForTwoCommits)
	}
	expectHolds(t, gitDirectory, base, line[10], true, false)
	expectHolds(t, gitDirectory, base, branch, false, true)
}

// TestTheWalkFollowsAMergeOnTheCandidatesSide brings a branch that merged the base's line partway, every commit of
// the branch's own and none of the line it merged.
func TestTheWalkFollowsAMergeOnTheCandidatesSide(t *testing.T) {
	t.Parallel()
	gitDirectory := t.TempDir()
	line := writeLine(t, gitDirectory, 200, 1_700_000_000)
	at := func(index int) int64 { return 1_700_000_000 + int64(index)*60 }
	first := writeLoose(t, gitDirectory, objectCommit, commitAt("area: first", at(190)+30, line[190]))
	merged := writeLoose(t, gitDirectory, objectCommit, commitAt("Merge main into the branch", at(195)+30, first, line[195]))
	last := writeLoose(t, gitDirectory, objectCommit, commitAt("area: last", at(195)+40, merged))
	candidate := writeLoose(t, gitDirectory, objectCommit, commitAt("Merge", at(200), line[199], last))
	expectBrought(t, gitDirectory, candidate, line[199], candidate, last, merged, first)
}

// skewedHistory is a base that took a branch commit by a merge whose clock is wrong, older than the commit it
// merges and than the fork, and a candidate made on the base merging that same branch commit. Under the fork are
// below commits whose times fall between the fork's and the skewed merge's, so a walk in time order meets them
// before the merge.
func skewedHistory(t *testing.T, below int) (gitDirectory string, candidate string, base string, branch string) {
	t.Helper()
	gitDirectory = t.TempDir()
	parents := []string{}
	for index := range below {
		parents = []string{writeLoose(t, gitDirectory, objectCommit, commitAt("main: below "+strconv.Itoa(index), int64(1000+index), parents...))}
	}
	fork := writeLoose(t, gitDirectory, objectCommit, commitAt("main: the fork", 1010, parents...))
	// The branch commit has a tree of its own, so whether the base holds it is answered by the walk, not by its tree.
	branch = writeLoose(t, gitDirectory, objectCommit, bytes.Replace(commitAt("area: the branch", 1030, fork), []byte(exampleTree), []byte(exampleTreeOther), 1))
	main := writeLoose(t, gitDirectory, objectCommit, commitAt("main: after the fork", 1035, fork))
	skewed := writeLoose(t, gitDirectory, objectCommit, commitAt("Merge the branch, on a clock that is wrong", 999, fork, branch))
	base = writeLoose(t, gitDirectory, objectCommit, commitAt("Merge", 1040, main, skewed))
	candidate = writeLoose(t, gitDirectory, objectCommit, commitAt("Merge the branch again", 1050, base, branch))
	return gitDirectory, candidate, base, branch
}

// checkoutOf makes a project root whose .git is gitDirectory, moved there whole.
func checkoutOf(t *testing.T, gitDirectory string) string {
	t.Helper()
	root := t.TempDir()
	if failure := os.Rename(gitDirectory, filepath.Join(root, ".git")); failure != nil {
		t.Fatal(failure)
	}
	return root
}

// TestTheWalkUnderASkewedClock walks past the point where every commit queued from the candidate is the base's, as
// far as git's slop, so a skewed merge within it still marks the branch commit as the base's. A skew past the slop
// names the base's commit as brought too, and never leaves out one the candidate truly brings. A clock skewed far
// into the past on the base's line only makes the walk read more.
func TestTheWalkUnderASkewedClock(t *testing.T) {
	t.Parallel()
	t.Run("WithinTheSlop", func(t *testing.T) {
		t.Parallel()
		gitDirectory, candidate, base, branch := skewedHistory(t, 0)
		expectBrought(t, gitDirectory, candidate, base, candidate)
		expectHolds(t, gitDirectory, base, branch, true, false)
	})
	t.Run("PastTheSlop", func(t *testing.T) {
		t.Parallel()
		gitDirectory, candidate, base, branch := skewedHistory(t, paintSlop+1)
		root := checkoutOf(t, gitDirectory)
		// The rule refuses the branch commit, which the walk in time order names and the base holds: the whole
		// history's walk says it isn't brought, so the step passes, saying why it read the whole history.
		refuseBranch := func(commit BroughtCommit) string {
			if commit.Name == branch {
				return "the branch commit's subject is refused"
			}
			return ""
		}
		ran := runPreflight(t, root, askAbout(candidate, base), SubjectsFit("Check", refuseBranch))
		expectObjects(t, ran, checkPassed...)
		if !strings.Contains(ran.stdout, "whole history") {
			t.Errorf("the step's output doesn't say it read the whole history:\n%s", ran.stdout)
		}
		// Off a Land, the base holds the branch commit through the skewed merge, and the check says so.
		ran = runPreflight(t, root, askAbout(branch, base), NotHeldByBase("Check"))
		expectFailedSaying(t, ran, "already holds the candidate", branch)
		if !strings.Contains(ran.stdout, "whole history") {
			t.Errorf("the step's output doesn't say it read the whole history:\n%s", ran.stdout)
		}
	})
	t.Run("FarIntoThePast", func(t *testing.T) {
		t.Parallel()
		gitDirectory := t.TempDir()
		line := writeLine(t, gitDirectory, 50, 1_700_000_000)
		skewed := writeLoose(t, gitDirectory, objectCommit, commitAt("main: on a clock set to zero", 0, line[49]))
		base := writeLoose(t, gitDirectory, objectCommit, commitAt("main: the base", 1_700_000_000+51*60, skewed))
		branch := writeLoose(t, gitDirectory, objectCommit, commitAt("area: a change", 1_700_000_000+50*60, line[47]))
		candidate := writeLoose(t, gitDirectory, objectCommit, commitAt("Merge", 1_700_000_000+52*60, base, branch))
		expectBrought(t, gitDirectory, candidate, base, candidate, branch)
		expectHolds(t, gitDirectory, base, line[47], true, false)
	})
}

// TestTheWalkStopsAtAShallowEdge walks to a shallow history's edge and not past it, and ends with an error when the
// history isn't shallow there and doesn't hold the parent.
func TestTheWalkStopsAtAShallowEdge(t *testing.T) {
	t.Parallel()
	missing := strings.Repeat("d4", 20)
	write := func(t *testing.T) (gitDirectory string, edge string, candidate string, base string, branch string) {
		gitDirectory = t.TempDir()
		edge = writeLoose(t, gitDirectory, objectCommit, commitAt("main: the edge", 1000, missing))
		base = writeLoose(t, gitDirectory, objectCommit, commitAt("main: the base", 1020, edge))
		branch = writeLoose(t, gitDirectory, objectCommit, commitAt("area: a change", 1010, edge))
		candidate = writeLoose(t, gitDirectory, objectCommit, commitAt("Merge", 1030, base, branch))
		return gitDirectory, edge, candidate, base, branch
	}
	t.Run("Shallow", func(t *testing.T) {
		t.Parallel()
		gitDirectory, edge, candidate, base, branch := write(t)
		if failure := os.WriteFile(filepath.Join(gitDirectory, "shallow"), []byte(edge+"\n"), 0o644); failure != nil {
			t.Fatal(failure)
		}
		expectBrought(t, gitDirectory, candidate, base, candidate, branch)
		expectHolds(t, gitDirectory, base, branch, false, true)
	})
	t.Run("NotShallow", func(t *testing.T) {
		t.Parallel()
		gitDirectory, _, candidate, base, branch := write(t)
		read, _ := countedWalk(t, gitDirectory)
		if _, failure := broughtCommits(read, candidate, base); failure == nil || !strings.Contains(failure.Error(), missing) {
			t.Errorf("the walk answered %v, want an error naming the parent %s it can't read", failure, missing)
		}
		if _, _, failure := read.holds(base, branch); failure == nil || !strings.Contains(failure.Error(), missing) {
			t.Errorf("whether the base holds the branch answered %v, want an error naming the parent %s", failure, missing)
		}
	})
}

// TestTheWalkRefusesACommitWithNoTime ends the walk with an error at a commit whose committer time doesn't read, since
// with no time there is no place for it in the walk's order.
func TestTheWalkRefusesACommitWithNoTime(t *testing.T) {
	t.Parallel()
	gitDirectory := t.TempDir()
	base := writeLoose(t, gitDirectory, objectCommit, commitAt("main: the base", 1000))
	untimed := writeLoose(t, gitDirectory, objectCommit, []byte(strings.Replace(string(commitAt("area: a change", 1000, base)), "> 1000 +0000\n\n", "> never +0000\n\n", 1)))
	read, _ := countedWalk(t, gitDirectory)
	if _, failure := broughtCommits(read, untimed, base); failure == nil || !strings.Contains(failure.Error(), "no committer time") {
		t.Errorf("the walk answered %v, want an error saying the commit holds no committer time", failure)
	}
}
