package tree

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// writeFixedTree writes fixedListing's tree under a temporary directory of the test's own, as a checkout writes it: its
// files, the executable among them, its symbolic link, a submodule's checkout holding a file of its own, a .git
// directory holding a file, and an untracked scratch.txt at the root. It answers the tree's root.
func writeFixedTree(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("NTFS keeps a time only to 100 nanoseconds, so a stamp's nanoseconds don't survive there, and a symbolic link needs a privilege")
	}
	tree := t.TempDir()
	for name, mode := range map[string]os.FileMode{
		"go.mod":            0o644,
		"source/a.go":       0o644,
		"source/run.sh":     0o755,
		"source/inner/b.go": 0o644,
		"module/go.mod":     0o644,
		".git/HEAD":         0o644,
		"scratch.txt":       0o644,
	} {
		place := filepath.Join(tree, filepath.FromSlash(name))
		if makeError := os.MkdirAll(filepath.Dir(place), 0o755); makeError != nil {
			t.Fatal(makeError)
		}
		if writeError := os.WriteFile(place, []byte(name+"\n"), mode); writeError != nil {
			t.Fatal(writeError)
		}
	}
	if linkError := os.Symlink("a.go", filepath.Join(tree, "source", "link")); linkError != nil {
		t.Fatal(linkError)
	}
	return tree
}

// modified is the modification time of the path under tree, its own when it is a symbolic link.
func modified(t *testing.T, tree string, name string) time.Time {
	t.Helper()
	information, statError := os.Lstat(filepath.Join(tree, filepath.FromSlash(name)))
	if statError != nil {
		t.Fatal(statError)
	}
	return information.ModTime()
}

// TestStampListingStampsATreeOnDisk gives every tracked file its blob's time and every directory and the root the
// time of the names in it, and the .git its own, and leaves alone a file that differs from its blob, a symbolic link,
// a submodule's checkout and a file the tree doesn't track. A tracked directory with nothing on disk, its files all
// differing, is passed over; a tracked file with nothing on disk that doesn't differ is refused, naming it.
func TestStampListingStampsATreeOnDisk(t *testing.T) {
	t.Parallel()
	tree := writeFixedTree(t)
	// An hour ago, so a path the stamp leaves alone reads apart from one it stamped now.
	anHourAgo := time.Now().Add(-time.Hour).Truncate(time.Second)
	for _, name := range []string{"source/a.go", "module", "scratch.txt"} {
		if changeError := os.Chtimes(filepath.Join(tree, filepath.FromSlash(name)), anHourAgo, anHourAgo); changeError != nil {
			t.Fatal(changeError)
		}
	}
	linkTime := modified(t, tree, "source/link")
	gone := fixedListing + "040000 tree " + fixedTree + "\tgone\x00100644 blob " + fixedBlob + "\tgone/c.go\x00"
	if stampError := StampListing(tree, gone, []string{"source/a.go", "gone/c.go"}); stampError != nil {
		t.Fatal(stampError)
	}

	blobTime, timeError := ObjectTime(fixedBlob)
	if timeError != nil {
		t.Fatal(timeError)
	}
	directoryTimes, timesError := DirectoryTimes(gone)
	if timesError != nil {
		t.Fatal(timesError)
	}
	want := map[string]time.Time{
		"go.mod":            blobTime,
		"source/run.sh":     blobTime,
		"source/inner/b.go": blobTime,
		".":                 directoryTimes["."],
		"source":            directoryTimes["source"],
		"source/inner":      directoryTimes["source/inner"],
		".git":              GitEntryTime(),
		"source/a.go":       anHourAgo,
		"module":            anHourAgo,
		"scratch.txt":       anHourAgo,
		"source/link":       linkTime,
	}
	for name, wantTime := range want {
		if got := modified(t, tree, name); !got.Equal(wantTime) {
			t.Errorf("%s reads %v, want %v", name, got.UTC().Format(time.RFC3339Nano), wantTime.UTC().Format(time.RFC3339Nano))
		}
	}

	missing := fixedListing + "100644 blob " + fixedBlob + "\tsource/missing.go\x00"
	if stampError := StampListing(tree, missing, nil); stampError == nil || !strings.Contains(stampError.Error(), "source/missing.go") {
		t.Errorf("a tracked file missing on disk answered %v, want a refusal naming it", stampError)
	}
}

// fakeGit is a Git that starts nothing: it answers each subcommand what the test says, and notes every call.
type fakeGit struct {
	answers map[string]fakeAnswer
	mutex   sync.Mutex
	calls   []string
}

// fakeAnswer is what fakeGit answers one subcommand: its standard output, and its error.
type fakeAnswer struct {
	output  string
	failure error
}

func (fake *fakeGit) git(directory string, arguments ...string) (string, error) {
	fake.mutex.Lock()
	defer fake.mutex.Unlock()
	fake.calls = append(fake.calls, directory+": "+strings.Join(arguments, " "))
	answer := fake.answers[arguments[0]]
	return answer.output, answer.failure
}

// TestStampAsksGitAndLeavesWhatDiffers refreshes the index, reads which tracked files differ from `HEAD` and lists
// `HEAD`, each in the tree, then stamps the listing and answers the files it left unstamped. A refresh that exits 1, as
// it does when an entry needed updating, is no failure, and a diff that fails stamps nothing.
func TestStampAsksGitAndLeavesWhatDiffers(t *testing.T) {
	t.Parallel()
	tree := writeFixedTree(t)
	fake := &fakeGit{answers: map[string]fakeAnswer{
		"update-index": {failure: errors.New("exit status 1")},
		"diff-index":   {output: "source/a.go\x00"},
		"ls-tree":      {output: fixedListing},
	}}
	unstamped, stampError := Stamp(tree, fake.git)
	if stampError != nil {
		t.Fatal(stampError)
	}
	if !slices.Equal(unstamped, []string{"source/a.go"}) {
		t.Errorf("Stamp left %q unstamped, want source/a.go", unstamped)
	}
	wantCalls := []string{
		tree + ": update-index -q --refresh",
		tree + ": diff-index --name-only -z --no-renames HEAD --",
		tree + ": ls-tree -r -t -z --full-tree HEAD",
	}
	if !slices.Equal(fake.calls, wantCalls) {
		t.Errorf("Stamp asked git\n%s\nwant\n%s", strings.Join(fake.calls, "\n"), strings.Join(wantCalls, "\n"))
	}
	blobTime, timeError := ObjectTime(fixedBlob)
	if timeError != nil {
		t.Fatal(timeError)
	}
	if got := modified(t, tree, "go.mod"); !got.Equal(blobTime) {
		t.Errorf("go.mod reads %v, want its blob's %v", got, blobTime)
	}
	if got := modified(t, tree, "source/a.go"); got.Equal(blobTime) {
		t.Errorf("source/a.go, which differs, was stamped %v", got)
	}

	failing := &fakeGit{answers: map[string]fakeAnswer{"diff-index": {failure: errors.New("no HEAD")}, "ls-tree": {output: fixedListing}}}
	fresh := writeFixedTree(t)
	before := modified(t, fresh, "go.mod")
	if _, stampError := Stamp(fresh, failing.git); stampError == nil || !strings.Contains(stampError.Error(), "no HEAD") {
		t.Errorf("a failing diff answered %v, want its error", stampError)
	}
	if got := modified(t, fresh, "go.mod"); !got.Equal(before) {
		t.Errorf("a failing diff still stamped go.mod %v", got)
	}
}

// TestStampRootPutsTheRootsStampBack gives the root its stamp again after an entry made in it and removed moved its
// time, from a listing of the root alone, which reads the root as the recursive listing does.
func TestStampRootPutsTheRootsStampBack(t *testing.T) {
	t.Parallel()
	tree := writeFixedTree(t)
	if stampError := StampListing(tree, fixedListing, nil); stampError != nil {
		t.Fatal(stampError)
	}
	stamped := modified(t, tree, ".")
	passing := filepath.Join(tree, "passing.txt")
	if writeError := os.WriteFile(passing, nil, 0o644); writeError != nil {
		t.Fatal(writeError)
	}
	if removeError := os.Remove(passing); removeError != nil {
		t.Fatal(removeError)
	}
	if modified(t, tree, ".").Equal(stamped) {
		t.Fatal("making and removing a file left the root's time, so this test can't tell a stamp put back")
	}
	rootListing := strings.Join([]string{
		"100644 blob " + fixedBlob + "\tgo.mod",
		"040000 tree " + fixedTree + "\tsource",
		"160000 commit " + fixedCommit + "\tmodule",
	}, "\x00") + "\x00"
	fake := &fakeGit{answers: map[string]fakeAnswer{"ls-tree": {output: rootListing}}}
	if stampError := StampRoot(tree, fake.git); stampError != nil {
		t.Fatal(stampError)
	}
	if got := modified(t, tree, "."); !got.Equal(stamped) {
		t.Errorf("the root reads %v, want its stamp %v", got, stamped)
	}
	if want := []string{tree + ": ls-tree -z --full-tree HEAD"}; !slices.Equal(fake.calls, want) {
		t.Errorf("StampRoot asked git %q, want %q", fake.calls, want)
	}
}
