package gotest

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strconv"
	"strings"

	"github.com/system-inc/steward-go/source/steward"
)

// The Counts VerdictCounts.WriteCounts writes, one of each on the step that ran the tests: the test-result cache gets a
// snapshot answered, those a local cache answered, and those neither did. A runner reads them by these names, so each
// is written once.
const (
	CountVerdictsSnapshot = "VerdictsSnapshot"
	CountVerdictsLocal    = "VerdictsLocal"
	CountVerdictsMissed   = "VerdictsMissed"
)

// VerdictCountsStart is where a step's test-result cache gets are counted, read before its tests run. Path is the
// counts file a runner's Go cache program appends a line to as it answers each go process's close, and Offset its size
// before the tests, 0 when it wasn't there yet, so the lines past Offset are the tests' own and those before it are
// earlier runs'. The project hands the path: where a runner keeps the file is the project's to know.
type VerdictCountsStart struct {
	Path   string
	Offset int64
}

// VerdictCountsBefore reads where the counts file at path ends now, before the step's tests run, for ReadVerdictCounts
// to read the lines the tests append past it. A file not there yet starts at 0, since the tests' first go process
// writes it. A path it can't read the size of otherwise is the error, never a start at 0, which would count earlier
// runs' lines as the tests', and so is an empty path.
func VerdictCountsBefore(path string) (VerdictCountsStart, error) {
	if path == "" {
		return VerdictCountsStart{}, errors.New("gotest: no counts file was named to read the test-result cache gets from")
	}
	start := VerdictCountsStart{Path: path}
	information, statError := os.Stat(path)
	switch {
	case errors.Is(statError, fs.ErrNotExist):
	case statError != nil:
		return VerdictCountsStart{}, fmt.Errorf("gotest: the counts file's size before the tests couldn't be read: %w",
			statError)
	default:
		start.Offset = information.Size()
	}
	return start, nil
}

// VerdictCounts is a counts file's three columns, each summed over the lines a step's tests appended: the test-result
// cache gets a snapshot answered, those a local cache answered and those neither did. A get is a cache lookup, not a
// package: a package replayed from a cache costs about two, its test log and then its output.
type VerdictCounts struct {
	Snapshot uint64
	Local    uint64
	Missed   uint64
}

// ReadVerdictCounts is each column of the counts file start names, summed over its lines past start.Offset. A line is
// `<snapshot> <local> <missed>`, three decimals with one space between each, ended by a newline, and a cache program
// writes each line whole, so one that isn't is a writer this reader doesn't know: a line that isn't three decimals, or
// a last line with no newline, makes the sums unread, the error naming how many there were and the first, never a sum
// of the rest. So does a file it can't read, a file shorter than start.Offset, and a file with no line past it, since
// every go process the tests ran writes one. An unread file is the error and zero counts, which a caller says as
// unread and never writes as zeros.
func ReadVerdictCounts(start VerdictCountsStart) (VerdictCounts, error) {
	file, openError := os.Open(start.Path)
	if openError != nil {
		return VerdictCounts{}, fmt.Errorf("gotest: the counts file couldn't be opened: %w", openError)
	}
	// Ignored: the file is only read.
	defer file.Close()
	information, statError := file.Stat()
	if statError != nil {
		return VerdictCounts{}, fmt.Errorf("gotest: the counts file's size couldn't be read: %w", statError)
	}
	if information.Size() < start.Offset {
		return VerdictCounts{}, fmt.Errorf("gotest: %s is %d bytes, shorter than the %d it was before the tests",
			start.Path, information.Size(), start.Offset)
	}
	if _, seekError := file.Seek(start.Offset, io.SeekStart); seekError != nil {
		return VerdictCounts{}, fmt.Errorf("gotest: the counts file couldn't be read past byte %d: %w", start.Offset,
			seekError)
	}
	written, readError := io.ReadAll(file)
	if readError != nil {
		return VerdictCounts{}, fmt.Errorf("gotest: the counts file couldn't be read: %w", readError)
	}
	if len(written) == 0 {
		return VerdictCounts{}, fmt.Errorf("gotest: %s has no line past byte %d, so the tests' go processes wrote none",
			start.Path, start.Offset)
	}
	// Every line ends in a newline, so the text after the last one is empty, and anything else is a line cut short.
	lines := strings.Split(string(written), "\n")
	cut := lines[len(lines)-1]
	lines = lines[:len(lines)-1]
	sum, malformed := VerdictCounts{}, []string{}
	for _, line := range lines {
		columns, isCounts := verdictCountsLine(line)
		if !isCounts {
			malformed = append(malformed, line)
			continue
		}
		sum.Snapshot += columns.Snapshot
		sum.Local += columns.Local
		sum.Missed += columns.Missed
	}
	if cut != "" {
		lines, malformed = append(lines, cut), append(malformed, cut)
	}
	if len(malformed) > 0 {
		return VerdictCounts{}, fmt.Errorf(
			"gotest: %d of the %d lines of %s past byte %d aren't three decimals and a newline, the first %q",
			len(malformed), len(lines), start.Path, start.Offset, malformed[0])
	}
	return sum, nil
}

// verdictCountsLine is a counts file line's three columns, and whether it is one: three decimals with one space
// between each.
func verdictCountsLine(line string) (VerdictCounts, bool) {
	columns := strings.Split(line, " ")
	if len(columns) != 3 {
		return VerdictCounts{}, false
	}
	figures := []uint64{}
	for _, column := range columns {
		// ParseUint takes only digits in base 10, never a sign, a space or an underscore.
		figure, parseError := strconv.ParseUint(column, 10, 63)
		if parseError != nil {
			return VerdictCounts{}, false
		}
		figures = append(figures, figure)
	}
	return VerdictCounts{Snapshot: figures[0], Local: figures[1], Missed: figures[2]}, true
}

// WriteCounts writes counts on stepContext, the step that ran the tests, as three Counts, CountVerdictsSnapshot,
// CountVerdictsLocal and CountVerdictsMissed, one of each. A step calls it once, and only with counts ReadVerdictCounts
// read, so a count it couldn't read is never written as a zero. Each count is written though one is refused, and the
// first refusal is answered.
func (counts VerdictCounts) WriteCounts(stepContext *steward.Context) error {
	var unwritten error
	for _, count := range []struct {
		name  string
		value uint64
	}{
		{name: CountVerdictsSnapshot, value: counts.Snapshot},
		{name: CountVerdictsLocal, value: counts.Local},
		{name: CountVerdictsMissed, value: counts.Missed},
	} {
		if written := stepContext.Count(count.name, count.value); written != nil && unwritten == nil {
			unwritten = fmt.Errorf("gotest: the %s count couldn't be written: %w", count.name, written)
		}
	}
	return unwritten
}
