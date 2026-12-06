package entry

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestThisRepositorysOwnEntryHolds holds steward-go's own `./steward` to the entry it checks every repository's
// against, so the repository that holds the check holds its own entry first. It runs the real entry from the
// repository's root, which builds command/steward offline from this tree with the go on PATH, a cold build of a few
// seconds for each of the four runs that build, so the whole test takes some seconds; the run with no toolchain on PATH
// builds nothing.
//
// A tree with no `.git`, as a candidate's tree copied for a run built from the base is, holds no commit, and explain
// derives the install from the commit that pins each submodule `.gitmodules` names, so explain there rightly refuses.
// The entry is then checked in a copy of the tree with neither `.gitmodules` nor the submodules it names, whose
// install explain derives from go.mod and go.work alone: the entry and the steward it builds are the tree's own, and
// only the install explain says differs.
func TestThisRepositorysOwnEntryHolds(test *testing.T) {
	test.Parallel()
	root := repositoryRoot(test)
	if _, failure := os.Lstat(filepath.Join(root, ".git")); errors.Is(failure, fs.ErrNotExist) {
		root = copyWithoutSubmodules(test, root)
	} else if failure != nil {
		test.Fatalf("whether the tree holds a .git can't be read: %v", failure)
	}
	options := Options{TemporaryDirectory: test.TempDir(), RunBound: time.Minute}
	problems, failure := Problems(root, options)
	if failure != nil {
		test.Fatal(failure)
	}
	for _, problem := range problems {
		test.Errorf("%s: %s", problem.Check, problem.Message)
	}
}

// repositoryRoot walks up from the package's directory to the first directory holding a go.mod, the module's root,
// which is the repository's.
func repositoryRoot(test *testing.T) string {
	test.Helper()
	directory, failure := os.Getwd()
	if failure != nil {
		test.Fatalf("finding the working directory: %v", failure)
	}
	for {
		if _, statFailure := os.Stat(filepath.Join(directory, "go.mod")); statFailure == nil {
			return directory
		}
		parent := filepath.Dir(directory)
		if parent == directory {
			test.Fatal("no go.mod above the package's directory")
		}
		directory = parent
	}
}

// copyWithoutSubmodules copies the tree at root into a directory of the test's own, each file with its mode and each
// link as a link, leaving out `.gitmodules` and every path it names, and answers the copy's root.
func copyWithoutSubmodules(test *testing.T, root string) string {
	test.Helper()
	left := []string{".gitmodules"}
	gitModules, failure := os.ReadFile(filepath.Join(root, ".gitmodules"))
	if failure != nil && !errors.Is(failure, fs.ErrNotExist) {
		test.Fatalf("reading .gitmodules: %v", failure)
	}
	for line := range strings.SplitSeq(string(gitModules), "\n") {
		if key, value, found := strings.Cut(strings.TrimSpace(line), "="); found && strings.TrimSpace(key) == "path" {
			left = append(left, filepath.FromSlash(strings.TrimSpace(value)))
		}
	}
	copied := filepath.Join(test.TempDir(), "tree")
	failure = filepath.WalkDir(root, func(path string, entry fs.DirEntry, failure error) error {
		if failure != nil {
			return failure
		}
		relative, failure := filepath.Rel(root, path)
		if failure != nil {
			return failure
		}
		if slices.Contains(left, relative) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		destination := filepath.Join(copied, relative)
		information, failure := entry.Info()
		if failure != nil {
			return failure
		}
		switch {
		case entry.IsDir():
			return os.MkdirAll(destination, 0o755)
		case information.Mode()&fs.ModeSymlink != 0:
			target, failure := os.Readlink(path)
			if failure != nil {
				return failure
			}
			return os.Symlink(target, destination)
		case information.Mode().IsRegular():
			content, failure := os.ReadFile(path)
			if failure != nil {
				return failure
			}
			if failure := os.WriteFile(destination, content, information.Mode().Perm()); failure != nil {
				return failure
			}
			// WriteFile's mode is held to the umask, and the entry must stay executable as it is in the tree.
			return os.Chmod(destination, information.Mode().Perm())
		}
		return fmt.Errorf("%s is neither a file, a directory nor a link", relative)
	})
	if failure != nil {
		test.Fatalf("copying the tree: %v", failure)
	}
	return copied
}
