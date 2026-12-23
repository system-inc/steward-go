package gotest

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// workDirectoryPrefix opens what `go test -work` says before it builds, under -json a build-output event: the work
// directory it keeps, `WORK=<path>`.
const workDirectoryPrefix = "WORK="

// testLogName is the file go test has a test binary write its test log to, in the binary's own directory of the work
// directory (`-test.testlogfile`).
const testLogName = "testlog.txt"

// outputLineBound is the longest line SplitRuns and RanPackages read: go test's -json writes one event to a line, and
// a test's output can make one long.
const outputLineBound = 16 * 1024 * 1024

// TestRun is one go test's part of an output that holds several, as SplitRuns cuts it: the work directory it named,
// and the lines it printed.
type TestRun struct {
	// Work is the last element of the work directory the go test named in its `WORK=` line, which is how TestReads
	// keys its logs once the directory is moved into a folder of them; empty when it named none.
	Work string
	// Stream is the lines the go test printed, its `WORK=` line left out, each ended by a newline.
	Stream []byte
	// Race is whether the go test ran under -race, set by the caller, which knows how it ran each: ExplainReruns
	// reads a race run's reruns against the race binaries.
	Race bool
}

// SplitRuns reads output, the `go test -json -work` output of one or more go tests one after another, into a TestRun
// for each, in the order they printed. Each go test opens its own lines with the work directory it names, so a run
// lasts from its work directory's line to the next one; the lines before the first such line are the first run's, and
// an output with no such line is one run that named no work directory. Output read only in part, a line longer than
// the reader takes, returns the runs before it and why.
//
// An output whose go tests are separated by lines of the caller's own, such as a marker before its race runs, is cut
// at those lines first, and each piece handed here: a piece always yields at least one run, so a run is never merged
// across the caller's cut.
func SplitRuns(output []byte) ([]TestRun, error) {
	runs := []TestRun{{}}
	scanner := bufio.NewScanner(bytes.NewReader(output))
	scanner.Buffer(make([]byte, 0, 64*1024), outputLineBound)
	for scanner.Scan() {
		line := scanner.Text()
		var event struct{ Action, Output string }
		if strings.HasPrefix(line, "{") && json.Unmarshal([]byte(line), &event) == nil &&
			event.Action == "build-output" {
			if path, isWork := strings.CutPrefix(strings.TrimSpace(event.Output), workDirectoryPrefix); isWork {
				if runs[len(runs)-1].Work != "" {
					runs = append(runs, TestRun{})
				}
				runs[len(runs)-1].Work = filepath.Base(path)
				continue
			}
		}
		runs[len(runs)-1].Stream = append(append(runs[len(runs)-1].Stream, line...), '\n')
	}
	return runs, scanner.Err()
}

// RanPackages is every package stream, one go test's `go test -json`, says ran rather than replayed, in name order:
// each the stream ended, passed or failed, whose package output never said `(cached)` as a field of its own, wherever
// it stands, since go test writes a coverage note or `[no tests to run]` after it on some lines. A stream read only in
// part, a line longer than the reader takes, returns none and why.
func RanPackages(stream []byte) ([]string, error) {
	ended, readError := endedPackages(stream)
	if readError != nil {
		return nil, readError
	}
	ran := []string{}
	for name, replayed := range ended {
		if !replayed {
			ran = append(ran, name)
		}
	}
	slices.Sort(ran)
	return ran, nil
}

// endedPackages is each package stream, one go test's `go test -json`, says ended, passed or failed, by whether it was
// replayed: whether its package output said `(cached)` as a field of its own, as RanPackages reads it. A package that
// skipped, as one with no test files does, or that never ended isn't there. A stream read only in part, a line longer
// than the reader takes, returns none and why.
func endedPackages(stream []byte) (map[string]bool, error) {
	ended, replayed := map[string]bool{}, map[string]bool{}
	scanner := bufio.NewScanner(bytes.NewReader(stream))
	scanner.Buffer(make([]byte, 0, 64*1024), outputLineBound)
	for scanner.Scan() {
		var event struct{ Action, Package, Test, Output string }
		if json.Unmarshal(scanner.Bytes(), &event) != nil || event.Package == "" || event.Test != "" {
			continue
		}
		switch event.Action {
		case "pass", "fail":
			ended[event.Package] = true
		case "output":
			if slices.Contains(strings.Fields(event.Output), "(cached)") {
				replayed[event.Package] = true
			}
		}
	}
	if scanError := scanner.Err(); scanError != nil {
		return nil, scanError
	}
	for name := range ended {
		ended[name] = replayed[name]
	}
	return ended, nil
}

// TestReads reads every test log the go tests left in folder, a folder each go test's work directory was moved into
// under its own name (TestRun.Work), by work directory and then by the import path of the package it tested. A log
// is each file named testlog.txt, or one of logNames, a name the caller had a test write its log under instead, in a
// directory of a work directory whose importcfg.link names the link's main `<import path>.test`. Each log is its
// lines as the test wrote them, `open <path>`, `stat <path>`, `chdir <path>` and `getenv <name>`, after a `# test log`
// line of its own, so a reader starts each log from the package's directory again. Every directory in folder is
// there, one whose tests all replayed holding no log, since a package whose test replayed was never linked or run. A
// folder that isn't there reads as none. It is TestLogs' Reads.
func TestReads(folder string, logNames ...string) (map[string]map[string][]string, error) {
	logs, logsError := TestLogs(folder, logNames...)
	return logs.Reads, logsError
}

// TestLogsRead is what TestLogs reads of a folder of the go tests' work directories.
type TestLogsRead struct {
	// Reads are the logs' lines, by work directory and then by import path, as TestReads says them; nil when the
	// folder wasn't read.
	Reads map[string]map[string][]string
	// Measures are each log's size as go wrote it (LogMeasure), by work directory and then by import path, one for
	// each log in the order its lines were read.
	Measures map[string]map[string][]LogMeasure
}

// TestLogs reads every test log the go tests left in folder as TestReads does, and measures each as it reads it:
// by the measure TrimLog wrote beside it, which is of the log before its trim, or, with none there, by the log itself,
// which is then as go wrote it, its paths named against this process's environment, since only the test binary knew
// its own. A measure beside a log that doesn't read is said in its Unread, and never read as size zero; a log that
// doesn't read fails the whole read, as TestReads does.
func TestLogs(folder string, logNames ...string) (TestLogsRead, error) {
	entries, readError := os.ReadDir(folder)
	if readError != nil && !errors.Is(readError, fs.ErrNotExist) {
		return TestLogsRead{}, readError
	}
	reads, measures := map[string]map[string][]string{}, map[string]map[string][]LogMeasure{}
	for _, entry := range entries {
		if entry.IsDir() {
			reads[entry.Name()] = map[string][]string{}
			measures[entry.Name()] = map[string][]LogMeasure{}
		}
	}
	// Named once for every log without a measure beside it.
	roots := knownRoots("", os.LookupEnv)
	logs := []string{}
	for _, name := range slices.Concat([]string{testLogName}, logNames) {
		named, globError := filepath.Glob(filepath.Join(folder, "*", "b*", name))
		if globError != nil {
			return TestLogsRead{}, globError
		}
		logs = append(logs, named...)
	}
	for _, log := range logs {
		tested, lines, contents, logError := readTestLog(log)
		if logError != nil {
			return TestLogsRead{}, logError
		}
		if tested == "" {
			continue
		}
		directory := filepath.Base(filepath.Dir(filepath.Dir(log)))
		// A link to a directory is no directory to ReadDir, and the glob follows it all the same.
		if reads[directory] == nil {
			reads[directory] = map[string][]string{}
			measures[directory] = map[string][]LogMeasure{}
		}
		reads[directory][tested] = append(reads[directory][tested], lines...)
		measures[directory][tested] = append(measures[directory][tested], measureOf(log, contents, roots))
	}
	return TestLogsRead{Reads: reads, Measures: measures}, nil
}

// linkConfigurationName is the file go writes beside a test binary it links, naming the packages it links it from.
const linkConfigurationName = "importcfg.link"

// testedPackage is the import path of the package a test binary tests, as configuration, the importcfg.link beside it,
// names the link's main, `<import path>.test`, or empty when it names none.
func testedPackage(configuration string) (string, error) {
	contents, failure := os.ReadFile(configuration)
	if failure != nil {
		return "", failure
	}
	for line := range strings.SplitSeq(string(contents), "\n") {
		name, _, found := strings.Cut(strings.TrimPrefix(line, "packagefile "), "=")
		if !found || !strings.HasPrefix(line, "packagefile ") {
			continue
		}
		if path, isMain := strings.CutSuffix(name, ".test"); isMain {
			return path, nil
		}
	}
	return "", nil
}

// readTestLog reads one test log: the import path of the package it tested (testedPackage), empty when nothing names
// it; its lines after a LogHeaderLine of its own; and its bytes as they are.
func readTestLog(log string) (tested string, lines []string, contents []byte, failure error) {
	tested, failure = testedPackage(filepath.Join(filepath.Dir(log), linkConfigurationName))
	if failure != nil || tested == "" {
		return "", nil, nil, failure
	}
	contents, failure = os.ReadFile(log)
	if failure != nil {
		return "", nil, nil, failure
	}
	lines = []string{LogHeaderLine}
	for line := range strings.SplitSeq(string(contents), "\n") {
		if line != "" && !strings.HasPrefix(line, "#") {
			lines = append(lines, line)
		}
	}
	return tested, lines, contents, nil
}

// JoinedLogs is every package's test log from runs, read from reads (TestReads) by each run's work directory, each
// package's lines from all of the runs that logged it joined in the order the runs are given: the reads of every
// shard of a package, say, as one log.
func JoinedLogs(runs []TestRun, reads map[string]map[string][]string) map[string][]string {
	logs := map[string][]string{}
	for _, run := range runs {
		for importPath, log := range reads[run.Work] {
			logs[importPath] = append(logs[importPath], log...)
		}
	}
	return logs
}

// logsMissing is why a run's go test, which named work as its work directory, has no logs in reads (TestReads) to
// read, empty when its work directory is there: the folder wasn't read, the go test named no work directory, or the
// one it named was never moved into the folder.
func logsMissing(reads map[string]map[string][]string, work string) string {
	switch {
	case reads == nil:
		return "the tests' work folder wasn't read"
	case work == "":
		return "its go test named no work directory"
	case reads[work] == nil:
		return "its work directory " + work + " isn't in the work folder"
	}
	return ""
}
