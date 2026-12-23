package steward

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Holds the store of step verdicts to libraries/nexus/source/steward/contract/Commands.md, verify, Verdicts kept step
// by step, Where they are kept, and Replaying, as Nexus's source/steward/verdicts/StewardStepVerdicts.test.ts holds its
// own: a kept verdict answers however long ago it was kept, a replay sets its file's modification time to now, and a
// prune, at most once a day as its stamp says, removes a verdict no run has replayed in 30 days by its file's
// modification time alone; a tree is Committed
// only while every repository under the root holds what its HEAD commits; and the store's root is the main checkout of
// the project's repository, a submodule's own among them, and the project's own root wherever none is found; and each
// store keeps only where git ignores the store's folder, a store linked to another checkout's among them. The trees
// are repositories the machine's own git makes in the test's temporary directory, sealed from its own setup
// (sealedGit).

// storeNow is a moment the prune cases keep and prune at, so no case reads the clock.
var storeNow = time.UnixMilli(1_765_000_000_000)

// storeVerdictOf is a green verdict of inputs, kept at recordedAt by a Local run.
func storeVerdictOf(inputs []string, recordedAt time.Time) stepVerdict {
	return stepVerdict{
		Key: verdictKey(inputs), Subject: "example verify Lint", RecordedAtInMilliseconds: recordedAt.UnixMilli(),
		RecordedBy: "steward verify", Run: keptRun{Commit: strings.Repeat("0a", 20), RunReason: "Local", Tree: StepVerdictTreeCommitted},
		Reads: []verdictRead{}, Inputs: inputs,
	}
}

// modifiedAt sets a file's modification time, which is all a prune reads of a verdict.
func modifiedAt(t *testing.T, path string, moment time.Time) {
	t.Helper()
	if failure := os.Chtimes(path, moment, moment); failure != nil {
		t.Fatal(failure)
	}
}

// writeStoreFile writes content to name in directory, modified at moment, and answers its path.
func writeStoreFile(t *testing.T, directory string, name string, content string, moment time.Time) string {
	t.Helper()
	path := filepath.Join(directory, name)
	if failure := os.WriteFile(path, []byte(content), 0o644); failure != nil {
		t.Fatal(failure)
	}
	modifiedAt(t, path, moment)
	return path
}

// exists says whether path is there.
func exists(t *testing.T, path string) bool {
	t.Helper()
	_, failure := os.Lstat(path)
	if failure != nil && !errors.Is(failure, os.ErrNotExist) {
		t.Fatal(failure)
	}
	return failure == nil
}

// TestAPruneRemovesEveryFileUnusedFor30DaysByItsModificationTime prunes a store holding a verdict of each last use by
// its file and of each age by what it says, a damaged verdict of each last use, and a file whose name is no key's: only
// a file no run has replayed in 30 days by its modification time goes, whatever the verdict inside says, so the prune
// never reads one, and a verdict kept long ago and replayed since stays.
func TestAPruneRemovesEveryFileUnusedFor30DaysByItsModificationTime(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	pastUse := storeNow.Add(-verdictUnusedLifetime - time.Millisecond)
	longAgo := storeNow.Add(-400 * 24 * time.Hour)
	record := func(name string, recordedAt time.Time, modified time.Time) string {
		kept := storeVerdictOf([]string{"contract 1", name}, recordedAt)
		if failure := recordStepVerdict(directory, kept); failure != nil {
			t.Fatal(failure)
		}
		path := filepath.Join(directory, kept.Key+".json")
		modifiedAt(t, path, modified)
		return path
	}
	fresh := record("fresh", storeNow, storeNow)
	unused := record("unused", pastUse, pastUse)
	// Kept long ago and replayed since, so its file says it was used within the 30 days.
	replayed := record("replayed", longAgo, storeNow.Add(-time.Hour))
	// Last used 30 days ago exactly, which is within them.
	lastDay := record("last day", longAgo, storeNow.Add(-verdictUnusedLifetime))
	// One whose file is older than what it says goes by its file.
	aged := record("aged", storeNow, pastUse)
	// A file whose time is after now, as a clock set back leaves one, stays.
	ahead := record("ahead", storeNow, storeNow.Add(time.Hour))
	// A damaged verdict is a miss at every lookup, so no replay marks it, and it stays until its file's 30 days pass.
	damagedFresh := writeStoreFile(t, directory, strings.Repeat("a", 64)+".json", "no verdict", storeNow)
	damagedStale := writeStoreFile(t, directory, strings.Repeat("b", 64)+".json", "no verdict", pastUse)
	// A file whose name is no key's is never the prune's.
	other := writeStoreFile(t, directory, "notes.txt", "kept", pastUse)

	if failure := pruneStepVerdicts(directory, storeNow); failure != nil {
		t.Fatal(failure)
	}
	for _, row := range []struct {
		name  string
		path  string
		stays bool
	}{
		{"fresh", fresh, true}, {"unused", unused, false}, {"replayed", replayed, true}, {"last day", lastDay, true},
		{"aged", aged, false}, {"ahead", ahead, true},
		{"damaged and fresh", damagedFresh, true}, {"damaged and stale", damagedStale, false}, {"no key's", other, true},
	} {
		if stays := exists(t, row.path); stays != row.stays {
			t.Errorf("the %s file stays %v, want %v", row.name, stays, row.stays)
		}
	}
	if failure := pruneStepVerdicts(filepath.Join(directory, "never-made"), storeNow); failure != nil {
		t.Errorf("a store not made yet answers %v", failure)
	}
	if exists(t, filepath.Join(directory, "never-made")) {
		t.Error("a prune made a store that wasn't there")
	}
}

// TestAPruneGoesThroughTheStoreAtMostOnceADay holds the prune to its stamp: written as now and a line feed, a stamp
// within the day leaves the store as it is, and a stamp from after now, one a day old, one that reads as no time and
// none at all each prune.
func TestAPruneGoesThroughTheStoreAtMostOnceADay(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	stampPath := filepath.Join(directory, stepVerdictsPrunedFileName)
	// Unused past 30 days at every moment the case prunes at.
	pastUse := storeNow.Add(-verdictUnusedLifetime - stepVerdictsPruneInterval)
	if failure := pruneStepVerdicts(directory, storeNow); failure != nil {
		t.Fatal(failure)
	}
	if stamp, failure := os.ReadFile(stampPath); failure != nil || string(stamp) != strconv.FormatInt(storeNow.UnixMilli(), 10)+"\n" {
		t.Fatalf("the stamp reads %q, %v", stamp, failure)
	}
	staleName := strings.Repeat("c", 64) + ".json"
	stale := writeStoreFile(t, directory, staleName, "no verdict", pastUse)
	// The stamp is never a verdict to the prune, however old its file.
	modifiedAt(t, stampPath, pastUse)

	prune := func(at time.Time) {
		t.Helper()
		if failure := pruneStepVerdicts(directory, at); failure != nil {
			t.Fatal(failure)
		}
	}
	prune(storeNow.Add(stepVerdictsPruneInterval - time.Millisecond))
	if !exists(t, stale) {
		t.Error("within the day of the last prune, the store was gone through")
	}
	prune(storeNow.Add(-time.Millisecond))
	if exists(t, stale) {
		t.Error("a stamp from after now, as a clock set back leaves, was read as a stamp")
	}
	if !exists(t, stampPath) {
		t.Error("the prune removed its own stamp")
	}

	writeStoreFile(t, directory, staleName, "no verdict", pastUse)
	prune(storeNow.Add(-time.Millisecond + stepVerdictsPruneInterval))
	if exists(t, stale) {
		t.Error("a day after the last prune, the store wasn't gone through again")
	}

	writeStoreFile(t, directory, staleName, "no verdict", pastUse)
	writeStoreFile(t, directory, stepVerdictsPrunedFileName, "not a time\n", storeNow)
	prune(storeNow)
	if exists(t, stale) {
		t.Error("a stamp that reads as no time was read as a stamp")
	}

	writeStoreFile(t, directory, staleName, "no verdict", pastUse)
	if failure := os.Remove(stampPath); failure != nil {
		t.Fatal(failure)
	}
	prune(storeNow)
	if exists(t, stale) {
		t.Error("a store with no stamp wasn't pruned")
	}
}

// TestAKeptVerdictAnswersHoweverLongAgoItWasKept looks up, in each store, a verdict kept 400 days before now and one
// kept after now, as a clock set back leaves one: each answers, since when it was kept is a fact and never a refusal.
func TestAKeptVerdictAnswersHoweverLongAgoItWasKept(t *testing.T) {
	t.Parallel()
	inputs := []string{"contract 1", "kept"}
	for _, recordedAt := range []time.Time{storeNow.Add(-400 * 24 * time.Hour), storeNow.Add(time.Hour)} {
		steps := t.TempDir()
		kept := storeVerdictOf(inputs, recordedAt)
		if failure := recordStepVerdict(steps, kept); failure != nil {
			t.Fatal(failure)
		}
		if found, reason := findStepVerdict(steps, kept.Key); found == nil || found.RecordedAtInMilliseconds != recordedAt.UnixMilli() {
			t.Errorf("a step verdict kept at %s answers %+v, %s", recordedAt, found, reason)
		}
		whole := t.TempDir()
		if failure := recordVerdict(whole, verdict{Key: kept.Key, Subject: "example verify", RecordedAtInMilliseconds: recordedAt.UnixMilli(),
			RecordedBy: "steward verify", Inputs: inputs}, storeNow); failure != nil {
			t.Fatal(failure)
		}
		if found, reason := findVerdict(whole, kept.Key); found == nil || found.RecordedAtInMilliseconds != recordedAt.UnixMilli() {
			t.Errorf("a whole verify's verdict kept at %s answers %+v, %s", recordedAt, found, reason)
		}
	}
}

// TestMarkingAReplaySetsTheVerdictsFileTimeToNow marks a verdict last used 40 days before now: its file's modification
// time becomes now and the verdict still answers; a verdict already gone is nothing to mark; and a key that is a path
// is refused, naming it.
func TestMarkingAReplaySetsTheVerdictsFileTimeToNow(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	kept := storeVerdictOf([]string{"contract 1", "marked"}, storeNow.Add(-40*24*time.Hour))
	if failure := recordStepVerdict(directory, kept); failure != nil {
		t.Fatal(failure)
	}
	path := filepath.Join(directory, kept.Key+".json")
	modifiedAt(t, path, storeNow.Add(-40*24*time.Hour))
	if failure := markVerdictReplayed(directory, kept.Key, storeNow); failure != nil {
		t.Fatal(failure)
	}
	information, failure := os.Stat(path)
	if failure != nil {
		t.Fatal(failure)
	}
	if !information.ModTime().Equal(storeNow) {
		t.Errorf("the marked verdict's file was last modified at %s, want %s", information.ModTime(), storeNow)
	}
	if found, reason := findStepVerdict(directory, kept.Key); found == nil {
		t.Errorf("the marked verdict no longer answers: %s", reason)
	}
	if failure := markVerdictReplayed(directory, verdictKey([]string{"gone"}), storeNow); failure != nil {
		t.Errorf("marking a verdict already gone answers %v", failure)
	}
	if failure := markVerdictReplayed(directory, "../escape", storeNow); failure == nil || failure.Error() != "../escape is no verdict key" {
		t.Errorf("marking a key that is a path answers %v", failure)
	}
}

// sealedVariables are the variables the steward's own git is handed in a case: the path, the case's home, and no
// system or global configuration, so it reads the repositories as sealedGit wrote them.
func sealedVariables(git sealedGit) map[string]string {
	return map[string]string{
		"PATH": os.Getenv("PATH"), "HOME": git.home, "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.DevNull, "GIT_TERMINAL_PROMPT": "0",
	}
}

// writeFiles writes each file below directory, making its directories.
func writeFiles(t *testing.T, directory string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		place := filepath.Join(directory, filepath.FromSlash(name))
		if failure := os.MkdirAll(filepath.Dir(place), 0o755); failure != nil {
			t.Fatal(failure)
		}
		if failure := os.WriteFile(place, []byte(content), 0o644); failure != nil {
			t.Fatal(failure)
		}
	}
}

// TestATrackedFileTheDiskLostIsKeyedMissing deletes a file git tracks without committing the deletion: the tree's
// listing still names it, its digest is missing, and reading it fails nothing, so a key names the deletion and never
// replays a verdict kept for the tree before it. Once the deletion is committed the listing no longer names it.
// Nexus's case of #3d1dkkw holds its kit to the same.
func TestATrackedFileTheDiskLostIsKeyedMissing(t *testing.T) {
	t.Parallel()
	git := newSealedGit(t)
	variables := sealedVariables(git)
	root := t.TempDir()
	writeFiles(t, root, map[string]string{"kept.go": "package kept\n", "gone.go": "package kept // gone\n"})
	git.run(root, "init", "--quiet")
	git.run(root, "add", "--all")
	git.run(root, "commit", "--quiet", "--message", "both")
	if failure := os.Remove(filepath.Join(root, "gone.go")); failure != nil {
		t.Fatal(failure)
	}

	listed, failure := listTreeFiles(context.Background(), root, variables, TreeHistory{})
	if failure != nil {
		t.Fatalf("a tree with a tracked file the disk lost can't be listed: %v", failure)
	}
	if want := []string{"gone.go", "kept.go"}; !slices.Equal(listed.Files, want) {
		t.Errorf("the deletion not committed lists %q, want %q", listed.Files, want)
	}
	digests := newTreeDigests(root)
	if got := digests.digest("gone.go"); got != missingDigest {
		t.Errorf("the lost file's digest is %q, want %q", got, missingDigest)
	}
	if got := digests.digest("kept.go"); got == missingDigest {
		t.Error("the file still on disk reads as missing")
	}

	git.run(root, "commit", "--quiet", "--all", "--message", "gone")
	listed, failure = listTreeFiles(context.Background(), root, variables, TreeHistory{})
	if failure != nil {
		t.Fatal(failure)
	}
	if want := []string{"kept.go"}; !slices.Equal(listed.Files, want) {
		t.Errorf("the deletion committed lists %q, want %q", listed.Files, want)
	}
}

// TestATreeIsCommittedOnlyWhileEveryRepositoryHoldsWhatItsHeadCommits makes each way a repository under the root, a
// submodule among them, can hold what its HEAD commit doesn't, and each reads as Uncommitted; what git ignores, as the
// kept verdicts, moves nothing, and a root in no repository is Unknown.
func TestATreeIsCommittedOnlyWhileEveryRepositoryHoldsWhatItsHeadCommits(t *testing.T) {
	t.Parallel()
	git := newSealedGit(t)
	variables := sealedVariables(git)
	treeOf := func(root string) StepVerdictTree {
		return treeAgainstHead(context.Background(), root, variables, TreeHistory{})
	}
	root := t.TempDir()
	child := filepath.Join(root, "child")
	writeFiles(t, child, map[string]string{"code.go": "package child\n"})
	git.run(child, "init", "--quiet")
	git.run(child, "add", "--all")
	git.run(child, "commit", "--quiet", "--message", "child")
	writeFiles(t, root, map[string]string{".gitignore": ".cache\n", "code.go": "package first\n"})
	git.run(root, "init", "--quiet")
	git.run(root, "add", ".gitignore", "code.go")
	childCommit := strings.TrimSpace(git.run(child, "rev-parse", "HEAD"))
	git.run(root, "update-index", "--add", "--cacheinfo", "160000,"+childCommit+",child")
	git.run(root, "commit", "--quiet", "--message", "root")
	expect := func(want StepVerdictTree, why string) {
		t.Helper()
		if got := treeOf(root); got != want {
			t.Errorf("%s: the tree is %s, want %s", why, got, want)
		}
	}
	expect(StepVerdictTreeCommitted, "every repository at its HEAD")

	writeFiles(t, root, map[string]string{".cache/steward/verdicts/steps/kept.json": "{}\n"})
	expect(StepVerdictTreeCommitted, "what git ignores, as the kept verdicts, is no change")

	writeFiles(t, root, map[string]string{"code.go": "package second\n"})
	expect(StepVerdictTreeUncommitted, "a change not staged")
	git.run(root, "add", "code.go")
	expect(StepVerdictTreeUncommitted, "a change staged and not committed")
	git.run(root, "commit", "--quiet", "--message", "second")
	expect(StepVerdictTreeCommitted, "the change committed")

	writeFiles(t, root, map[string]string{"notes.txt": "draft\n"})
	expect(StepVerdictTreeUncommitted, "a file git neither tracks nor ignores")
	if failure := os.Remove(filepath.Join(root, "notes.txt")); failure != nil {
		t.Fatal(failure)
	}

	writeFiles(t, child, map[string]string{"code.go": "package child // edited\n"})
	expect(StepVerdictTreeUncommitted, "a change inside a submodule, which is the submodule's own")
	git.run(child, "commit", "--quiet", "--all", "--message", "child, moved")
	expect(StepVerdictTreeUncommitted, "a submodule off the commit its parent records")
	git.run(root, "commit", "--quiet", "--all", "--message", "child moved")
	expect(StepVerdictTreeCommitted, "the submodule's commit recorded")

	if got := treeOf(t.TempDir()); got != StepVerdictTreeUnknown {
		t.Errorf("a root in no repository is %s, want Unknown", got)
	}
}

// TestTheStoreRootIsTheMainCheckoutOfTheRepository finds the store's root from each place a project's root can be:
// the main checkout, a folder under it and a linked worktree of it all answer the main checkout; a superproject answers
// itself; a submodule and a linked worktree of one answer the submodule's checkout, through core.worktree; and a bare
// repository kept as a folder's `.git`, a bare repository of its own, a core.worktree naming another repository's
// checkout, and a root in no repository each answer the root itself, so nothing is written beside a bare repository or
// in another checkout. Nexus's source/version-control/Git.test.ts holds mainWorktreeOf to the same cases.
func TestTheStoreRootIsTheMainCheckoutOfTheRepository(t *testing.T) {
	t.Parallel()
	git := newSealedGit(t)
	variables := sealedVariables(git)
	storeRootOf := func(root string) string {
		return stepVerdictStoreRoot(context.Background(), root, variables)
	}
	real := func(path string) string {
		t.Helper()
		resolved, failure := filepath.EvalSymlinks(path)
		if failure != nil {
			t.Fatal(failure)
		}
		return resolved
	}
	places := t.TempDir()
	checkout := filepath.Join(places, "checkout")
	git.committedCheckout(checkout, false)
	lane := filepath.Join(places, "lane")
	git.run(checkout, "worktree", "add", "--quiet", "--detach", lane)

	// A bare repository kept as a folder's .git, whose every worktree is linked.
	project := filepath.Join(places, "project")
	git.run(places, "clone", "--quiet", "--bare", checkout, filepath.Join(project, ".git"))
	projectLane := filepath.Join(project, "main")
	git.run(filepath.Join(project, ".git"), "worktree", "add", "--quiet", "--detach", projectLane)
	// A bare repository of its own, with a linked worktree.
	bare := filepath.Join(places, "bare.git")
	git.run(places, "clone", "--quiet", "--bare", checkout, bare)
	bareLane := filepath.Join(places, "bare-lane")
	git.run(bare, "worktree", "add", "--quiet", "--detach", bareLane)

	// A superproject holding the checkout as a library two folders down, as a project holds one, and a linked worktree
	// of that submodule, as a lane makes. git refuses a submodule from a local path unless the file protocol is allowed,
	// for this command alone.
	super := filepath.Join(places, "super")
	git.committedCheckout(super, false)
	git.run(super, "-c", "protocol.file.allow=always", "submodule", "add", "--quiet", checkout, "libraries/child")
	git.run(super, "commit", "--quiet", "--message", "child")
	child := filepath.Join(super, "libraries", "child")
	childLane := filepath.Join(places, "child-lane")
	git.run(child, "worktree", "add", "--quiet", "--detach", childLane)

	for _, row := range []struct {
		name string
		root string
		want string
	}{
		{"the main checkout", checkout, real(checkout)},
		{"a folder under the main checkout", filepath.Join(checkout, "docs"), real(checkout)},
		{"a linked worktree", lane, real(checkout)},
		{"a linked worktree of a bare repository kept as a folder's .git", projectLane, projectLane},
		{"a linked worktree of a bare repository", bareLane, bareLane},
		{"a superproject", super, real(super)},
		{"a submodule", child, real(child)},
		{"a linked worktree of a submodule", childLane, real(child)},
		{"a root in no repository", filepath.Join(places, "outside"), filepath.Join(places, "outside")},
	} {
		if row.name == "a root in no repository" {
			writeFiles(t, row.root, map[string]string{"notes.txt": "notes\n"})
		}
		if got := storeRootOf(row.root); got != row.want {
			t.Errorf("%s keeps its store in %s, want %s", row.name, got, row.want)
		}
	}

	// A core.worktree left naming a moved checkout, where another repository's checkout now stands, names no checkout
	// whose shared directory is the submodule's.
	childConfig := filepath.Join(super, ".git", "modules", "libraries", "child", "config")
	git.run(super, "config", "--file", childConfig, "core.worktree", checkout)
	if got := storeRootOf(childLane); got != childLane {
		t.Errorf("a submodule whose core.worktree names another repository's checkout keeps its store in %s, want its own root", got)
	}
}

// TestAVerdictStoreKeepsOnlyWhereGitIgnoresItsFolder links each store to a folder outside its checkout, as a runner
// links a commit-verify extract's library stores to their main checkouts', each in a committed repository of its own:
// the step store at .cache/steward/verdicts/steps, and the store a local verify keeps, .cache/steward/verdicts. git
// refuses to judge a file past a link, so each is asked of as a folder (treeIgnores): it keeps where the folder is
// ignored, the link under an ignored .cache/ among them, and never where only a pattern for the link itself or for the
// files in it would ignore what it holds. Nexus's source/steward/verdicts/StewardStepVerdicts.test.ts holds its own
// stores to the same cases. A store that is a real folder only its files' pattern would ignore keeps nothing either,
// since git asked of a file in it would say it is ignored, and the folder holds whatever else is written there.
func TestAVerdictStoreKeepsOnlyWhereGitIgnoresItsFolder(t *testing.T) {
	t.Parallel()
	git := newSealedGit(t)
	variables := sealedVariables(git)
	// repositoryHolding makes a committed repository ignoring what gitignore says, its folder, relative to its root, a
	// link to a folder outside it when linked is set and a real folder when it isn't, and answers its root.
	repositoryHolding := func(gitignore string, folder string, linked bool) string {
		t.Helper()
		root := t.TempDir()
		writeFiles(t, root, map[string]string{".gitignore": gitignore, "code.go": "package code\n"})
		git.run(root, "init", "--quiet")
		git.run(root, "add", "--all")
		git.run(root, "commit", "--quiet", "--message", "first")
		store := filepath.Join(root, filepath.FromSlash(folder))
		if !linked {
			if failure := os.MkdirAll(store, 0o755); failure != nil {
				t.Fatal(failure)
			}
			return root
		}
		if failure := os.MkdirAll(filepath.Dir(store), 0o755); failure != nil {
			t.Fatal(failure)
		}
		if failure := os.Symlink(t.TempDir(), store); failure != nil {
			t.Fatal(failure)
		}
		return root
	}
	for _, row := range []struct {
		name      string
		gitignore func(folder string) string
		linked    bool
		keeps     bool
	}{
		{"an ignored .cache/, the store a link", func(string) string { return ".cache/\n" }, true, true},
		// A pattern ending in a slash matches a real folder and never a link.
		{"only the store's folder ignored, the store a link", func(folder string) string { return "/" + folder + "/\n" }, true, false},
		{"only the verdicts ignored, by *.json, the store a link", func(string) string { return "*.json\n" }, true, false},
		{"only the verdicts ignored, by *.json, the store a real folder", func(string) string { return "*.json\n" }, false, false},
	} {
		stepRoot := repositoryHolding(row.gitignore(stepVerdictsDirectoryPath), stepVerdictsDirectoryPath, row.linked)
		if keeps := treeIgnores(context.Background(), stepRoot, variables, stepVerdictsDirectoryPath); keeps != row.keeps {
			t.Errorf("%s: the step store keeps %v, want %v", row.name, keeps, row.keeps)
		}
		wholeRoot := repositoryHolding(row.gitignore(verdictDirectoryPath), verdictDirectoryPath, row.linked)
		_, _, failure := readCheckoutTrees(context.Background(), wholeRoot, variables)
		switch {
		case row.keeps && failure != nil:
			t.Errorf("%s: the store a local verify keeps keeps nothing: %v", row.name, failure)
		case !row.keeps && (failure == nil || !strings.Contains(failure.Error(), "doesn't ignore "+verdictDirectoryPath)):
			t.Errorf("%s: the store a local verify keeps answers %v, want that the checkout doesn't ignore it", row.name, failure)
		}
	}
}
