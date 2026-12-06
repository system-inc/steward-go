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
// A tree with no `.git`, as a candidate's tree copied for a run built from the base is, holds no commit of its own,
// and explain reads the submodule pins `.gitmodules` names from the commit it explains in a history. The entry is then
// checked with the history and the candidate the run that copied the tree was handed, so explain reads there the pins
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

// copiedTreeInputs are the inputs explain reads the submodule pins by in a tree copied with no `.git`: the history and
// the candidate this test's own run was handed, since the tree is the candidate's. A history named relative to the
// checkout's root, which this tree isn't, or none at all, names nothing here, so the test is skipped, saying why.
func copiedTreeInputs(test *testing.T) []string {
	test.Helper()
	history, candidate := os.Getenv("STEWARD_HISTORY"), os.Getenv("STEWARD_CANDIDATE")
	if !filepath.IsAbs(history) || candidate == "" {
		test.Skip("the tree holds no .git, and this run names no absolute STEWARD_HISTORY and no STEWARD_CANDIDATE, " +
			"so explain has no history to read the submodule pins from")
	}
	return []string{"STEWARD_HISTORY=" + history, "STEWARD_CANDIDATE=" + candidate}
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
