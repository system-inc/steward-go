package entry

import (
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
func TestThisRepositorysOwnEntryHolds(test *testing.T) {
	test.Parallel()
	options := Options{TemporaryDirectory: test.TempDir(), RunBound: time.Minute}
	problems, failure := Problems(repositoryRoot(test), options)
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
