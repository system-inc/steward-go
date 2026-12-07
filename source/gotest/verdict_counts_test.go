package gotest

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/system-inc/steward-go/source/steward"
)

// countsBefore is a counts file as earlier runs left it, and countsDuring the lines a step's tests appended after it,
// as a runner's Go cache program writes them: `<snapshot> <local> <missed>`.
const (
	countsBefore = "100 5 3\n900 1 1\n"
	countsDuring = "7 2 1\n12 0 4\n0 3 0\n"
)

// countsStarted writes countsBefore into a fresh counts file, reads the start of the tests' counts there, then appends
// during, as the tests' go processes would.
func countsStarted(t *testing.T, during string) VerdictCountsStart {
	t.Helper()
	path := filepath.Join(t.TempDir(), "counts")
	if writeError := os.WriteFile(path, []byte(countsBefore), 0o644); writeError != nil {
		t.Fatal(writeError)
	}
	start, startError := VerdictCountsBefore(path)
	if startError != nil || start != (VerdictCountsStart{Path: path, Offset: int64(len(countsBefore))}) {
		t.Fatalf("the start read %+v, %v, want %s at offset %d", start, startError, path, len(countsBefore))
	}
	file, openError := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if openError != nil {
		t.Fatal(openError)
	}
	_, writeError := file.WriteString(during)
	if closeError := file.Close(); writeError != nil || closeError != nil {
		t.Fatalf("appending the tests' counts: %v, %v", writeError, closeError)
	}
	return start
}

// TestVerdictCountsSumEachColumnPastTheOffset sums each column on its own over the lines the tests wrote, those past
// the file's size before them, never the lines earlier runs left.
func TestVerdictCountsSumEachColumnPastTheOffset(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		during string
		want   VerdictCounts
	}{
		{name: "three lines", during: countsDuring, want: VerdictCounts{Snapshot: 19, Local: 5, Missed: 5}},
		{name: "two lines", during: "3 5 1\n2 0 4\n", want: VerdictCounts{Snapshot: 5, Local: 5, Missed: 5}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			counts, countsError := ReadVerdictCounts(countsStarted(t, row.during))
			if countsError != nil || counts != row.want {
				t.Errorf("ReadVerdictCounts reads %+v, %v, want %+v, the columns of the lines past the offset",
					counts, countsError, row.want)
			}
		})
	}
}

// TestVerdictCountsStartAtZeroWhenTheFileIsntThereYet starts a counts file the tests' first go process makes at 0, so
// every line it holds after them is theirs.
func TestVerdictCountsStartAtZeroWhenTheFileIsntThereYet(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "counts")
	start, startError := VerdictCountsBefore(path)
	if startError != nil || start != (VerdictCountsStart{Path: path}) {
		t.Fatalf("the start of a file not there yet read %+v, %v, want %s at offset 0", start, startError, path)
	}
	if writeError := os.WriteFile(path, []byte("1 2 3\n"), 0o644); writeError != nil {
		t.Fatal(writeError)
	}
	counts, countsError := ReadVerdictCounts(start)
	if want := (VerdictCounts{Snapshot: 1, Local: 2, Missed: 3}); countsError != nil || counts != want {
		t.Errorf("ReadVerdictCounts reads %+v, %v, want %+v", counts, countsError, want)
	}
}

// TestVerdictCountsStartUnreadIsRefused refuses a start whose size can't be read for a reason other than the file not
// being there yet, and an empty path, rather than starting at 0 and counting earlier runs' lines as the tests'.
func TestVerdictCountsStartUnreadIsRefused(t *testing.T) {
	t.Parallel()
	notADirectory := filepath.Join(t.TempDir(), "a file")
	if writeError := os.WriteFile(notADirectory, []byte(countsBefore), 0o644); writeError != nil {
		t.Fatal(writeError)
	}
	for _, path := range []string{filepath.Join(notADirectory, "counts"), ""} {
		start, startError := VerdictCountsBefore(path)
		if startError == nil {
			t.Errorf("VerdictCountsBefore(%q) read %+v, want it refused", path, start)
		}
	}
}

// TestVerdictCountsUnreadAreRefusedNeverSummed refuses a counts file it can't read whole, naming why, and never sums
// the lines it could: a malformed line, a line cut short, no line past the offset, a file shorter than the offset and
// a file gone since the start.
func TestVerdictCountsUnreadAreRefusedNeverSummed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		start func(t *testing.T) VerdictCountsStart
		want  string
	}{
		{name: "a malformed line", want: "2 of the 3 lines of ",
			start: func(t *testing.T) VerdictCountsStart { return countsStarted(t, "7 2 1\n12 0\n4 x 1\n") }},
		{name: "a line with a sign", want: "1 of the 1 lines of ",
			start: func(t *testing.T) VerdictCountsStart { return countsStarted(t, "7 +2 1\n") }},
		{name: "a line cut short", want: "1 of the 2 lines of ",
			start: func(t *testing.T) VerdictCountsStart { return countsStarted(t, "7 2 1\n12 0 4") }},
		{name: "no line past the offset", want: "has no line past byte 16",
			start: func(t *testing.T) VerdictCountsStart { return countsStarted(t, "") }},
		{name: "a file shorter than the offset", want: "shorter than the 16 it was before the tests",
			start: func(t *testing.T) VerdictCountsStart {
				start := countsStarted(t, "")
				if writeError := os.WriteFile(start.Path, []byte("1 1 1\n"), 0o644); writeError != nil {
					t.Fatal(writeError)
				}
				return start
			}},
		{name: "a file gone since the start", want: "couldn't be opened",
			start: func(t *testing.T) VerdictCountsStart {
				return VerdictCountsStart{Path: filepath.Join(t.TempDir(), "counts")}
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			counts, countsError := ReadVerdictCounts(row.start(t))
			if countsError == nil || !strings.Contains(countsError.Error(), row.want) || counts != (VerdictCounts{}) {
				t.Errorf("ReadVerdictCounts reads %+v, %v, want no counts and an error saying %q", counts, countsError,
					row.want)
			}
		})
	}
}

// TestVerdictCountsAreWrittenOnceEachOnTheStep writes the three columns as three Counts on the step that ran the
// tests, each under its own name once, as the report reads them back. The step is handed no way to run a tool, since
// writing counts runs none.
func TestVerdictCountsAreWrittenOnceEachOnTheStep(t *testing.T) {
	t.Parallel()
	counts := VerdictCounts{Snapshot: 19, Local: 5, Missed: 4}
	result := runChecksStepWith(t, t.TempDir(), steward.ToolRunner{}, func(stepContext *steward.Context) error {
		return counts.WriteCounts(stepContext)
	})
	if result.exit != 0 || result.answered != nil {
		t.Fatalf("the step exited %d, answering %v", result.exit, result.answered)
	}
	got := planRan{report: result.report}.counts()
	want := []string{"Check VerdictsSnapshot 19", "Check VerdictsLocal 5", "Check VerdictsMissed 4"}
	if !slices.Equal(got, want) {
		t.Errorf("the report holds the Counts %q, want %q", got, want)
	}
}
