package gotest

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// listedFixture is a module of two packages, alpha, with a file its constraint leaves out, and beta/gamma, with a .s
// file its constraint leaves out and a .syso, and beta between them a directory of no package, whose one test file
// its constraint leaves out; with a go.sum, a go.work and a go.work.sum beside its go.mod; and with directories go's
// walk looks in but not below, vendor, or never, _hidden, .dot, testdata and nested, a module of its own; at its path
// with symbolic links followed, as a test log names it.
func listedFixture(t *testing.T) string {
	t.Helper()
	workspace := resolvedTemporaryDirectory(t)
	for name, contents := range map[string]string{
		"go.mod":                    "module example.com/fixture\n\ngo 1.27\n",
		"alpha/alpha.go":            "package alpha\n",
		"alpha/excluded.go":         "//go:build ignore\n\npackage alpha\n",
		"beta/notes.txt":            "a directory with no Go file, where a new package would appear\n",
		"beta/beta_test.go":         "//go:build ignore\n\npackage beta\n",
		"beta/gamma/gamma.go":       "package gamma\n",
		"beta/gamma/gamma.s":        "//go:build ignore\n",
		"beta/gamma/gamma.syso":     "an object go/build takes whole\n",
		"go.sum":                    "example.com/pinned v1.0.0 h1:pinned=\n",
		"go.work":                   "go 1.27\n\nuse .\n",
		"go.work.sum":               "example.com/pinned v1.0.0/go.mod h1:pinned=\n",
		"vendor/example.com/v/v.go": "package v\n",
		"_hidden/hidden.go":         "package hidden\n",
		".dot/dot.go":               "package dot\n",
		"testdata/fixture.go":       "package fixture\n",
		"nested/go.mod":             "module example.com/nested\n\ngo 1.27\n",
		"nested/nested.go":          "package nested\n",
	} {
		place := filepath.Join(workspace, filepath.FromSlash(name))
		makeDirectories(t, filepath.Dir(place))
		writeFile(t, place, contents)
	}
	return workspace
}

// reopenedFixture runs ReopenListing's reads on pattern, ./alpha or ./..., in workspace, a listedFixture, with what go
// list says of the fixture, as a loader's listing hands it: alpha's excluded.go is the file its constraint leaves
// out, and once flipped in, a loader would read it itself, an open just the same. It answers the reads as a test log
// would hold them, a line each, and the paths opened and statted.
func reopenedFixture(t *testing.T, pattern string, workspace string) (string, []string, []string) {
	t.Helper()
	packages := []ListedPackage{
		{ImportPath: "example.com/fixture/alpha", Directory: filepath.Join(workspace, "alpha"), Root: true,
			MainModule: true, MainGoMod: filepath.Join(workspace, "go.mod"), IgnoredFiles: []string{"excluded.go"}},
	}
	if pattern == "./..." {
		packages = append(packages, ListedPackage{ImportPath: "example.com/fixture/beta/gamma",
			Directory: filepath.Join(workspace, "beta", "gamma"), Root: true, MainModule: true,
			MainGoMod: filepath.Join(workspace, "go.mod")})
	}
	recording := &recordingReads{}
	reopenListing(recording.reads(), workspace, []string{pattern}, packages)
	opened, statted := []string{}, []string{}
	for _, line := range recording.lines {
		if path, isOpen := strings.CutPrefix(line, "open "); isOpen {
			opened = append(opened, path)
		}
		if path, isStat := strings.CutPrefix(line, "stat "); isStat {
			statted = append(statted, path)
		}
	}
	return strings.Join(recording.lines, "\n") + "\n", opened, statted
}

// slashed is the path under workspace named by name, with forward slashes, as recordingReads notes it.
func slashed(workspace string, name string) string {
	return filepath.ToSlash(filepath.Join(workspace, filepath.FromSlash(name)))
}

// TestAListedDirectoryIsStattedNotOpened keys a package a pattern names outright by its directory's stat, so an edit
// to a file in it moves nothing ReopenListing read, and a file added there moves the directory's stat. An open of the
// directory would key every entry's size and time, so a test would rerun on an edit to a file there it never reads.
func TestAListedDirectoryIsStattedNotOpened(t *testing.T) {
	t.Parallel()
	workspace := listedFixture(t)
	// One run's reads, keyed before each change and after it, as cmd/go looks a cached result up: by the reads the run
	// that cached it logged, read again against the tree as it stands.
	log, opened, statted := reopenedFixture(t, "./alpha", workspace)
	if alpha := slashed(workspace, "alpha"); !slices.Contains(statted, alpha) || slices.Contains(opened, alpha) {
		t.Errorf("alpha is listed, so its directory is statted and never opened: statted %q, opened %q", statted, opened)
	}
	before := KeyedReads(log, workspace)
	writeFile(t, filepath.Join(workspace, "alpha", "alpha.go"), "package alpha\n\n// An edit.\n")
	edited := KeyedReads(log, workspace)
	if edited != before {
		t.Errorf("an edit to a file in a listed directory moved what ReopenListing read, so its test reruns on an edit it never judges:\nbefore:\n%s\nafter:\n%s", before, edited)
	}
	writeFile(t, filepath.Join(workspace, "alpha", "added.go"), "package alpha\n")
	if added := KeyedReads(log, workspace); added == edited {
		t.Errorf("a file added to a listed directory moved nothing ReopenListing read, so its test replays a pass:\n%s", added)
	}
}

// TestAConstraintFlippedInPlaceMovesWhatReopenListingRead opens a file the build constraints leave out, so its
// constraint flipped in place, which makes it one of the package's files with none added or removed, moves what
// ReopenListing read. The directory's stat alone would not move.
func TestAConstraintFlippedInPlaceMovesWhatReopenListingRead(t *testing.T) {
	t.Parallel()
	workspace := listedFixture(t)
	log, _, _ := reopenedFixture(t, "./alpha", workspace)
	before := KeyedReads(log, workspace)
	writeFile(t, filepath.Join(workspace, "alpha", "excluded.go"), "//go:build !ignore\n\npackage alpha\n")
	if after := KeyedReads(log, workspace); after == before {
		t.Errorf("alpha/excluded.go's constraint flipped in place, so it is built now, and nothing ReopenListing read moved:\n%s", after)
	}
}

// TestAWildcardStatsEveryDirectoryItsWalkLooksIn judges which packages exist below a `/...` pattern, so its walk stats
// every directory it looks in, one with no package among them, and opens none: a file added, removed or renamed there
// moves the directory's stat, and an edit in place to a file go/build never reads, a text file beside the code, moves
// nothing. It looks where go's walk looks: in vendor and not below it, and never in a directory named with a dot or an
// underscore first, testdata, or one holding a module of its own, whose go.mod it stats.
func TestAWildcardStatsEveryDirectoryItsWalkLooksIn(t *testing.T) {
	t.Parallel()
	workspace := listedFixture(t)
	log, opened, statted := reopenedFixture(t, "./...", workspace)
	for _, directory := range []string{"", "alpha", "beta", "beta/gamma", "vendor"} {
		path := slashed(workspace, directory)
		if !slices.Contains(statted, path) {
			t.Errorf("the walk of ./... looks in %q, and ReopenListing never statted it (it opened %v)", directory, opened)
		}
		if slices.Contains(opened, path) {
			t.Errorf("the walk of ./... opened %q, which keys every entry's size and time, so an edit to a file go/build never reads reruns the test", directory)
		}
	}
	for _, directory := range []string{"_hidden", ".dot", "testdata", "vendor/example.com", "nested"} {
		path := slashed(workspace, directory)
		if slices.Contains(statted, path) || slices.Contains(opened, path) {
			t.Errorf("the walk of ./... read %q, where go's walk never looks", directory)
		}
	}
	if path := slashed(workspace, "nested/go.mod"); !slices.Contains(statted, path) {
		t.Errorf("the walk never statted %s, so a module of its own added or removed there moves nothing", path)
	}
	before := KeyedReads(log, workspace)
	writeFile(t, filepath.Join(workspace, "beta", "notes.txt"), "a directory with no Go file, edited in place\n")
	edited := KeyedReads(log, workspace)
	if edited != before {
		t.Errorf("an edit to a file go/build never reads moved what ReopenListing read, so a wildcard's test reruns on an edit it never judges:\nbefore:\n%s\nafter:\n%s", before, edited)
	}
	if renameError := os.Rename(filepath.Join(workspace, "beta", "notes.txt"), filepath.Join(workspace, "beta", "notes.go")); renameError != nil {
		t.Fatal(renameError)
	}
	if renamed := KeyedReads(log, workspace); renamed == edited {
		t.Errorf("beta/notes.txt was renamed to notes.go, a package where there was none, and nothing ReopenListing read moved, so a wildcard's test replays a pass:\n%s", renamed)
	}
}

// TestAFileGoBuildReadsTheHeaderOfMovesWhatAWildcardRead opens each file go/build reads the header of in a wildcard's
// walk, so each one's contents changed in place, which moves no directory's stat, moves what ReopenListing read. It
// carries the key itself: the listing names none of these files. A test file is among them for every caller, since
// go/build reads its header whether or not the caller loads tests: beta holds one test file its constraint leaves
// out, and flipped in, beta is a package. A .syso go/build takes whole and never reads, but it is one of the files
// fileListForExt matches, so it is opened all the same.
func TestAFileGoBuildReadsTheHeaderOfMovesWhatAWildcardRead(t *testing.T) {
	t.Parallel()
	for name, change := range map[string][2]string{
		"an assembly constraint flipped in place":   {"beta/gamma/gamma.s", "//go:build !ignore\n"},
		"an object rewritten in place":              {"beta/gamma/gamma.syso", "other bytes\n"},
		"a test file's constraint flipped in place": {"beta/beta_test.go", "//go:build !ignore\n\npackage beta\n"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			workspace := listedFixture(t)
			log, _, _ := reopenedFixture(t, "./...", workspace)
			before := KeyedReads(log, workspace)
			writeFile(t, filepath.Join(workspace, filepath.FromSlash(change[0])), change[1])
			if after := KeyedReads(log, workspace); after == before {
				t.Errorf("%s changed in place, which go list reads, and nothing ReopenListing read moved:\n%s", change[0], after)
			}
		})
	}
}

// TestAModuleFileEditedInPlaceMovesWhatReopenListingRead opens a main module's go.sum, go.work and go.work.sum beside
// its go.mod, so each edited in place, which moves no directory's stat, moves what it read: a go.sum line removed fails
// go list for the module it pinned, and a go.work edited changes the workspace.
func TestAModuleFileEditedInPlaceMovesWhatReopenListingRead(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"go.sum", "go.work", "go.work.sum"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			workspace := listedFixture(t)
			log, _, _ := reopenedFixture(t, "./...", workspace)
			before := KeyedReads(log, workspace)
			writeFile(t, filepath.Join(workspace, name), "edited in place\n")
			if after := KeyedReads(log, workspace); after == before {
				t.Errorf("%s edited in place moved nothing ReopenListing read:\n%s", name, after)
			}
		})
	}
}

// TestADirectoryTheWalkCannotReadIsOpenedAsOsOpensIt opens a directory the walk cannot read without the log seeing it,
// as os reads it, and never passes it over: a directory left out of the walk keys nothing, and a package that appears
// there replays a pass. beta/gamma, made unreadable, fails the unlogged read, so the walk falls back to opening each
// directory, the one it could not read among them.
func TestADirectoryTheWalkCannotReadIsOpenedAsOsOpensIt(t *testing.T) {
	t.Parallel()
	workspace := listedFixture(t)
	locked := filepath.Join(workspace, "beta", "gamma")
	if changeModeError := os.Chmod(locked, 0o000); changeModeError != nil {
		t.Fatal(changeModeError)
	}
	t.Cleanup(func() {
		// Put back so the temporary directory's removal can list it.
		if changeModeError := os.Chmod(locked, 0o755); changeModeError != nil {
			t.Error(changeModeError)
		}
	})
	if entries, readError := os.ReadDir(locked); readError == nil {
		t.Skipf("this user can read a mode 000 directory (%d entries), so the fixture cannot make one unreadable", len(entries))
	}
	_, opened, _ := reopenedFixture(t, "./...", workspace)
	if !slices.Contains(opened, filepath.ToSlash(locked)) {
		t.Errorf("the walk could not read %s unlogged, and never opened it as os does, so nothing of it is keyed (it opened %v)", locked, opened)
	}
}

// TestTheTestFilesSplitApart keeps the files that aren't tests and the test files apart, each in its order.
func TestTheTestFilesSplitApart(t *testing.T) {
	t.Parallel()
	names := []string{"a.go", "a_test.go", "b.s", "b_test.go"}
	if got, want := WithoutTestFiles(names), []string{"a.go", "b.s"}; !slices.Equal(got, want) {
		t.Errorf("WithoutTestFiles gave %q, want %q", got, want)
	}
	if got, want := TestFiles(names), []string{"a_test.go", "b_test.go"}; !slices.Equal(got, want) {
		t.Errorf("TestFiles gave %q, want %q", got, want)
	}
}

// TestKeyedReadsKeysOnlyWhatLiesInTheRoot keys a stat by the path's stat and lstat, an open of a directory by each
// entry, and a relative path from the last directory change, and leaves out a read outside the root and a line that
// is no read.
func TestKeyedReadsKeysOnlyWhatLiesInTheRoot(t *testing.T) {
	t.Parallel()
	root := resolvedTemporaryDirectory(t)
	makeDirectories(t, filepath.Join(root, "directory"))
	writeFile(t, filepath.Join(root, "directory", "file.txt"), "file\n")
	outside := filepath.Join(t.TempDir(), "outside.txt")
	log := strings.Join([]string{
		"# test log",
		"getenv HOME",
		"stat " + filepath.Join(root, "directory"),
		"open " + outside,
		"chdir " + filepath.Join(root, "directory"),
		"open file.txt",
		"open " + root,
	}, "\n")
	keyed := strings.Split(strings.TrimSuffix(KeyedReads(log, root), "\n"), "\n")
	if len(keyed) != 3 {
		t.Fatalf("KeyedReads keyed %d reads, want 3:\n%s", len(keyed), strings.Join(keyed, "\n"))
	}
	for index, want := range []string{
		"stat " + filepath.Join(root, "directory") + ": size",
		"open " + filepath.Join(root, "directory", "file.txt") + ": size",
		"open " + root + ": size",
	} {
		if !strings.HasPrefix(keyed[index], want) {
			t.Errorf("read %d is keyed as %q, want it to start %q", index, keyed[index], want)
		}
	}
	if !strings.Contains(keyed[0], "; lstat size") || !strings.Contains(keyed[2], "; entry directory size") {
		t.Errorf("a stat keys its lstat and a directory's open its entries:\n%s", strings.Join(keyed, "\n"))
	}
}
