package entry

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestThisRepositorysOwnEntryHolds holds steward-go's own `./steward` to the entry it checks every repository's
// against, so the repository that holds the check holds its own entry first. It runs the real entry from the
// repository's root, which builds command/steward offline from this tree with the go on PATH, a cold build of a few
// seconds for each of the four runs that build, so the whole test takes some seconds; the run with no toolchain on PATH
// builds nothing.
//
// A tree with no `.git`, as a change's tree copied for a run built from the base is, holds no commit of its own,
// and describe reads the submodule pins `.gitmodules` names from the commit it describes in a history. The entry is then
// checked with the history and the change the run that copied the tree was handed, so describe reads there the pins
// it reads in the checkout. A copied tree whose run named no history to read them from can't be checked whole, and the
// test says so and stops.
func TestThisRepositorysOwnEntryHolds(test *testing.T) {
	test.Parallel()
	root := repositoryRoot(test)
	options := Options{TemporaryDirectory: test.TempDir(), RunBound: time.Minute}
	if _, failure := os.Lstat(filepath.Join(root, ".git")); errors.Is(failure, fs.ErrNotExist) {
		options.Inputs = copiedTreeInputs(test)
	} else if failure != nil {
		test.Fatalf("whether the tree holds a .git can't be read: %v", failure)
	}
	problems, failure := Problems(root, options)
	if failure != nil {
		test.Fatal(failure)
	}
	for _, problem := range problems {
		test.Errorf("%s: %s", problem.Check, problem.Message)
	}
}

// copiedTreeInputs are the inputs describe reads the submodule pins by in a tree copied with no `.git`: the history and
// the change this test's own run was handed, since the tree is the change's. A history named relative to the
// checkout's root, which this tree isn't, or none at all, names nothing here, so the test is skipped, saying why.
func copiedTreeInputs(test *testing.T) []string {
	test.Helper()
	history, change := os.Getenv("STEWARD_GIT_REPOSITORY"), os.Getenv("STEWARD_CHANGE_COMMIT")
	if !filepath.IsAbs(history) || change == "" {
		test.Skip("the tree holds no .git, and this run names no absolute STEWARD_GIT_REPOSITORY and no STEWARD_CHANGE_COMMIT, " +
			"so describe has no history to read the submodule pins from")
	}
	return []string{"STEWARD_GIT_REPOSITORY=" + history, "STEWARD_CHANGE_COMMIT=" + change}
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
