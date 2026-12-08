package steward

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Holds History to a repository whose objects it borrows through alternates, as a clone made with `--shared` or
// `--reference` borrows them, and as a sealed tree borrows its mirror's: OpenHistory, File and Tree read a commit
// whose every object lives only in an alternate, through an absolute path, a relative one and an alternate's own
// alternates, loose and packed, each layout written by the machine's own git and read by it first, so the test holds
// History to what git reads. An alternate that can't be read refuses the read rather than reading as none.

// sealedGit is the machine's own git, skipping the test when it has none, run with every setting it reads made in
// the test's temporary directory: no system or global configuration, a home of its own, and a fixed author, committer
// and time, so nothing of the machine's own git setup reaches the history it writes.
type sealedGit struct {
	test    *testing.T
	program string
	home    string
}

func newSealedGit(test *testing.T) sealedGit {
	test.Helper()
	program, failure := exec.LookPath("git")
	if failure != nil {
		test.Skipf("the alternates tests run the machine's own git, and it has none: %v", failure)
	}
	return sealedGit{test: test, program: program, home: test.TempDir()}
}

// run runs git in directory with arguments and answers what it said on standard output, failing the test when it
// exits other than 0.
func (git sealedGit) run(directory string, arguments ...string) string {
	git.test.Helper()
	command := exec.Command(git.program, arguments...)
	command.Dir = directory
	command.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + git.home,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=Example", "GIT_AUTHOR_EMAIL=example@example.com", "GIT_AUTHOR_DATE=1764763200 +0000",
		"GIT_COMMITTER_NAME=Example", "GIT_COMMITTER_EMAIL=example@example.com", "GIT_COMMITTER_DATE=1764763200 +0000",
	}
	var output, standardError bytes.Buffer
	command.Stdout = &output
	command.Stderr = &standardError
	if failure := command.Run(); failure != nil {
		git.test.Fatalf("git %s in %s: %v\n%s", strings.Join(arguments, " "), directory, failure, standardError.String())
	}
	return output.String()
}

// committedCheckout makes a checkout at directory with git and commits a file of each kind History reads, in a
// directory two deep among them, packed into one pack with no loose object left when packed is set, and answers the
// commit.
func (git sealedGit) committedCheckout(directory string, packed bool) string {
	git.test.Helper()
	git.run(git.home, "init", "--quiet", directory)
	for path, content := range map[string]string{"README.md": "hello\n", "tools/run.sh": "#!/bin/sh\necho run\n", "docs/deep/notes.txt": "notes\n"} {
		place := filepath.Join(directory, filepath.FromSlash(path))
		if failure := os.MkdirAll(filepath.Dir(place), 0o755); failure != nil {
			git.test.Fatal(failure)
		}
		if failure := os.WriteFile(place, []byte(content), 0o644); failure != nil {
			git.test.Fatal(failure)
		}
	}
	if failure := os.Chmod(filepath.Join(directory, "tools", "run.sh"), 0o755); failure != nil {
		git.test.Fatal(failure)
	}
	if failure := os.Symlink("README.md", filepath.Join(directory, "link")); failure != nil {
		git.test.Fatal(failure)
	}
	git.run(directory, "add", "--all")
	git.run(directory, "commit", "--quiet", "--message", "area: a file of each kind")
	if packed {
		git.run(directory, "repack", "--quiet", "-a", "-d")
	}
	return strings.TrimSpace(git.run(directory, "rev-parse", "HEAD"))
}

// expectNoObjectsOfItsOwn fails the test when the objects directory holds a loose object or a pack, so what is read
// from it is read through its alternates alone.
func expectNoObjectsOfItsOwn(test *testing.T, objectsDirectory string) {
	test.Helper()
	listed, failure := os.ReadDir(objectsDirectory)
	if failure != nil {
		test.Fatal(failure)
	}
	for _, entry := range listed {
		if isLowercaseHex(entry.Name(), 2) {
			test.Fatalf("the objects directory holds loose objects under %s, want none of its own", entry.Name())
		}
	}
	packs, failure := os.ReadDir(filepath.Join(objectsDirectory, "pack"))
	if failure != nil && !os.IsNotExist(failure) {
		test.Fatal(failure)
	}
	if len(packs) > 0 {
		test.Fatalf("the objects directory holds the pack files %v, want none of its own", packs)
	}
}

// expectReadsTheCommit holds the history of directory, which borrows every object of commit, to what git reads of it
// there: git's own cat-file reads the commit, File reads each kind of file and its mode, and Tree lists what git's
// ls-tree -r -t lists, in git's order.
func expectReadsTheCommit(test *testing.T, git sealedGit, directory string, commit string) {
	test.Helper()
	git.run(directory, "cat-file", "-e", commit+"^{commit}")
	opened, failure := OpenHistory(directory)
	if failure != nil {
		test.Fatalf("the history doesn't open: %v", failure)
	}
	for _, given := range []struct {
		path    string
		mode    Mode
		content string
	}{
		{path: "README.md", mode: ModeRegular, content: "hello\n"},
		{path: "tools/run.sh", mode: ModeExecutable, content: "#!/bin/sh\necho run\n"},
		{path: "docs/deep/notes.txt", mode: ModeRegular, content: "notes\n"},
		{path: "link", mode: ModeSymlink, content: "README.md"},
	} {
		file, found, failure := opened.File(commit, given.path)
		if failure != nil || !found {
			test.Errorf("%s: found %t, %v, want it read through the alternates", given.path, found, failure)
			continue
		}
		if file.Mode != given.mode || string(file.Content) != given.content {
			test.Errorf("%s: read as %s holding %q, want %s holding %q", given.path, file.Mode, file.Content, given.mode, given.content)
		}
	}
	entries, found, failure := opened.Tree(commit, "")
	if failure != nil || !found {
		test.Fatalf("the root's tree: found %t, %v, want it read through the alternates", found, failure)
	}
	listed := []string{}
	for _, entry := range entries {
		listed = append(listed, entry.Object+" "+entry.Path)
	}
	want := []string{}
	for line := range strings.Lines(git.run(directory, "ls-tree", "-r", "-t", commit)) {
		described, path, tabbed := strings.Cut(strings.TrimSuffix(line, "\n"), "\t")
		fields := strings.Fields(described)
		if !tabbed || len(fields) != 3 {
			test.Fatalf("git ls-tree printed %q, which isn't a mode, a type, an object and a path", line)
		}
		want = append(want, fields[2]+" "+path)
	}
	if !slices.Equal(listed, want) {
		test.Errorf("listed\n  %s\nwant what git lists\n  %s", strings.Join(listed, "\n  "), strings.Join(want, "\n  "))
	}
}

// TestHistoryReadsAClonesBorrowedObjects reads a commit of a clone made with `git clone --shared`, whose alternates
// file names its origin's objects directory by an absolute path and whose own objects directory holds none, loose and
// packed.
func TestHistoryReadsAClonesBorrowedObjects(test *testing.T) {
	test.Parallel()
	for _, packed := range []bool{false, true} {
		test.Run(fmt.Sprintf("Packed%t", packed), func(test *testing.T) {
			test.Parallel()
			git := newSealedGit(test)
			root := test.TempDir()
			origin := filepath.Join(root, "origin")
			commit := git.committedCheckout(origin, packed)
			clone := filepath.Join(root, "clone")
			git.run(root, "clone", "--quiet", "--shared", "--no-checkout", origin, clone)
			expectNoObjectsOfItsOwn(test, filepath.Join(clone, ".git", "objects"))
			if head := strings.TrimSpace(git.run(clone, "rev-parse", "HEAD")); head != commit {
				test.Fatalf("the clone's HEAD is %s, want the origin's %s", head, commit)
			}
			expectReadsTheCommit(test, git, clone, commit)
		})
	}
}

// TestHistoryReadsAnAlternatesOwnAlternates reads a commit of a fresh checkout whose objects directory is empty and
// whose alternates file names, by a relative path, a store holding no objects either, whose own alternates file names,
// relatively again, the repository that holds them, loose and packed. Each relative path is read from the objects
// directory whose file names it, as git reads it, so a reader that resolves the second from the checkout's objects
// directory finds nothing there.
func TestHistoryReadsAnAlternatesOwnAlternates(test *testing.T) {
	test.Parallel()
	for _, packed := range []bool{false, true} {
		test.Run(fmt.Sprintf("Packed%t", packed), func(test *testing.T) {
			test.Parallel()
			git := newSealedGit(test)
			root := test.TempDir()
			commit := git.committedCheckout(filepath.Join(root, "deep"), packed)
			middle := filepath.Join(root, "middle")
			// From middle/objects, ../../deep/.git/objects is the root's deep/.git/objects.
			writeAlternates(test, middle, "../../deep/.git/objects")
			expectNoObjectsOfItsOwn(test, filepath.Join(middle, "objects"))
			checkout := filepath.Join(root, "checkout")
			git.run(root, "init", "--quiet", checkout)
			// From checkout/.git/objects, ../../../middle/objects is the root's middle/objects.
			writeAlternates(test, filepath.Join(checkout, ".git"), "../../../middle/objects")
			expectNoObjectsOfItsOwn(test, filepath.Join(checkout, ".git", "objects"))
			expectReadsTheCommit(test, git, checkout, commit)
		})
	}
}

// TestHistoryRefusesAnAlternateItCantRead answers an error naming the alternate, never a file found or missing, when
// a commit the store lacks must be looked for in an alternate that isn't there.
func TestHistoryRefusesAnAlternateItCantRead(test *testing.T) {
	test.Parallel()
	git := newSealedGit(test)
	root := test.TempDir()
	commit := git.committedCheckout(filepath.Join(root, "origin"), false)
	checkout := filepath.Join(root, "checkout")
	git.run(root, "init", "--quiet", checkout)
	writeAlternates(test, filepath.Join(checkout, ".git"), "../../../nowhere/objects")
	opened, failure := OpenHistory(checkout)
	if failure != nil {
		test.Fatalf("the history doesn't open: %v", failure)
	}
	file, found, failure := opened.File(commit, "README.md")
	saying := `objects/info/alternates names the alternate "../../../nowhere/objects", which can't be read`
	if failure == nil || !strings.Contains(failure.Error(), saying) {
		test.Errorf("read %q, found %t, %v, want an error saying %q", file.Content, found, failure, saying)
	}
	entries, found, failure := opened.Tree(commit, "")
	if failure == nil || !strings.Contains(failure.Error(), saying) {
		test.Errorf("listed %d entries, found %t, %v, want an error saying %q", len(entries), found, failure, saying)
	}
}
