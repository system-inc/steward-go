// Package gotest helps a Go project's tests replay from Go's test cache quickly, and only when nothing they judge has
// changed.
//
// Go keys a test's cached result on what the test process itself opened, statted and read of its environment. A test
// that starts a go build or go list child reads files through that child, which Go never sees, so an edit only the
// child reads would replay a stale pass. RecordBuildInputs reads in the test's own process what a build the test
// starts reads, ReopenListing what a go list child read, and OwnCacheEnvironment, IsolateCache and SetOwnCache give the
// go commands a test starts a cache of the test's own.
//
// ExplainReruns says, for each test package that ran rather than replayed, why: its test binary changed, an input it
// reads changed while its binary didn't, or nothing it can name moved. It reads the runs' own test logs and compares
// against the record the last run left, which it takes as an input and answers anew, never keeping it itself. Its
// parts stand alone for a caller that says a cause of its own: TreeReads walks a log's reads in the tree, ReadsChanged
// names those whose key moved, and ChangedReadsSaid says them.
//
// RunTests runs a Plan's go tests as a steward's Test step: its packages, its -race runs, the packages expected to
// rerun in a first pass, jobs side by side or in series, each package read as a unit as its stream says it and held
// for TestsRan.WriteUnits to write once with its why, and the first red package stopping every other go test through
// the one stop they share.
//
// TrimLog keeps a test binary's test log to the lines go reads back, so a replayed result costs what go's key needs
// and no more. go test hands a cacheable test binary `-test.testlogfile`, and the binary writes there every
// environment variable it reads and every file it opens or stats, a line each, never deduplicated. go keeps the log
// with the result, and before it replays the result it reads the whole log back: a line naming a path outside the
// package's module it skips, since it never rechecks those, but only after asking whether the path is in the module,
// which takes a `filepath.EvalSymlinks` of the path and one of the module's root for every such line (cmd/go's
// search.InDir, from computeTestInputsID). A test that loads the standard library opens its sources thousands of
// times, and can log over a million lines, nearly all under `GOROOT` or a temporary directory, so its replay can take
// as long as its tests' own run.
//
// TrimLog rewrites the log once the run has closed it, dropping each line go would skip at the save, so the key go
// computes from the log then is the one it would have computed from the whole log, and a replay reads a few lines. A
// replay recomputes the key against the file system of its own moment, where a line kept or dropped reads as it did at
// the save for every path whose links didn't move. TrimLog keeps a line whenever it can't show go would skip it: every
// line but an open or a stat, every relative path, and every path that is in the module by go's own reading,
// lexically or through a symbolic link of the path or of the root.
//
// Before it trims, TrimLog measures the log as go wrote it (LogMeasure), passed or failed, and writes the measure
// beside it, naming the log it leaves by its size and sha256, and keeps the log whole when it can't, so a log with no measure
// beside it that names it is always as go wrote it. Only
// the test binary sees its log before the trim, and a trimmed log says nothing of the reads that filled it: a test
// that loads the standard library can write hundreds of MB that trim to one. TestLogs reads each log with its measure,
// and TestsRan.JudgeLogSizes writes each tested package's size and holds it to a Plan's TestLogBound.
package gotest

import (
	"bytes"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// logFlag is the flag go test sets to the file the binary writes its test log to, unset when go won't cache the
// result.
const logFlag = "test.testlogfile"

// LogHeaderLine is the line that opens every test log; go reads a log without it as no log (testlogMagic in cmd/go).
// TestReads keeps it at the start of each log it joins, so a caller walking a log itself, as TreeReads does, starts
// again from the package's directory at each. logHeader is the line with its newline, as the log holds it.
const (
	LogHeaderLine = "# test log"
	logHeader     = LogHeaderLine + "\n"
)

// startingDirectory is the directory the binary started in, read before any test runs: go starts it in the package's
// directory, with `PWD` beside it, so os.Getwd says it as go does, and a test that changes directory and doesn't come
// back can't move it. Empty when it can't be read.
var startingDirectory = workingDirectory()

// workingDirectory is os.Getwd's answer, or empty when it has none.
func workingDirectory() string {
	directory, directoryError := os.Getwd()
	if directoryError != nil {
		return ""
	}
	return directory
}

// TrimLog keeps the test log of the run that returned code to the lines go reads back, and returns code, for a
// package's TestMain:
//
//	func TestMain(tests *testing.M) {
//		os.Exit(gotest.TrimLog(tests.Run(), os.Stderr))
//	}
//
// A run that failed keeps its log, since go caches no failed result, and so does a binary go handed no log, one in no
// module, and one run with `GO111MODULE=off`, whose root is a `GOPATH` directory. A log TrimLog can't rewrite is kept
// whole, which costs a replay time and never its truth, and is said to said, the writer TestMain hands in.
//
// Every log go handed it is measured first, passed or failed, and its measure written beside it (LogMeasure): the
// size, the lines and the largest path prefixes of the log as go wrote it, before any trim, named against the module
// root, the binary's directory and its environment. The measure names the log TrimLog leaves by its size and its sha256, so it is
// read only beside that log. A log whose measure can't be written is kept whole, and said, so a log with no measure
// beside it that names it is as go wrote it.
func TrimLog(code int, said io.Writer) int {
	logPath := ""
	if logFile := flag.Lookup(logFlag); logFile != nil {
		logPath = logFile.Value.String()
	}
	return trimLogAt(code, said, logPath, startingDirectory, os.Getenv("GO111MODULE") == "off")
}

// trimLogAt is TrimLog for the log at logPath of a binary started in directory, with modulesOff saying whether the
// run was in `GOPATH` mode, so a test can hand all three without touching its own binary's log.
func trimLogAt(code int, said io.Writer, logPath string, directory string, modulesOff bool) int {
	if logPath == "" || directory == "" {
		return code
	}
	root, inModule := "", false
	if !modulesOff {
		root, inModule = moduleRoot(directory)
	}
	if trimError := trimFile(logPath, directory, root, code == 0 && inModule); trimError != nil {
		// Ignored: the caller's writer is the last place to say it, and the log kept whole is still true.
		_, _ = fmt.Fprintf(said, "gotest: kept the whole test log: %v\n", trimError)
	}
	return code
}

// moduleRoot is the directory of the nearest go.mod at or above directory, the root go reads a package's log against
// (its Package.Root), and whether there was one.
func moduleRoot(directory string) (string, bool) {
	candidate := directory
	for {
		if _, statError := os.Stat(filepath.Join(candidate, "go.mod")); statError == nil {
			return candidate, true
		}
		parent := filepath.Dir(candidate)
		if parent == candidate {
			return "", false
		}
		candidate = parent
	}
}

// trimFile measures the log at logPath of a binary started in directory and writes the measure beside it, then, when
// trims says so, rewrites the log to the lines kept against root, the module root, empty when there is none, through
// a file beside it renamed over it, so the log is either whole or trimmed and never cut. A log whose measure can't be
// written is never trimmed, and a file that isn't a test log is left as it was.
func trimFile(logPath string, directory string, root string, trims bool) error {
	contents, readError := os.ReadFile(logPath)
	if readError != nil {
		return readError
	}
	if !bytes.HasPrefix(contents, []byte(logHeader)) {
		return nil
	}
	trimmed := contents
	if trims {
		trimmed = keptLines(contents, root)
	}
	// The measure is of the log as go wrote it, and names the log as this leaves it, so a trim that fails below leaves
	// a measure that names another log, which a reader passes over and measures the whole log in its place.
	measure := measureLog(contents, directory, knownRoots(root, os.LookupEnv))
	measure.Log, measure.LogBytes = logDigest(trimmed), uint64(len(trimmed))
	if measureError := writeMeasure(logPath, measure); measureError != nil {
		return fmt.Errorf("its measure couldn't be written beside it: %w", measureError)
	}
	if len(trimmed) == len(contents) {
		return nil
	}
	written, createError := os.CreateTemp(filepath.Dir(logPath), filepath.Base(logPath)+".trimmed-*")
	if createError != nil {
		return createError
	}
	_, writeError := written.Write(trimmed)
	closeError := written.Close()
	if writeError == nil {
		writeError = closeError
	}
	if writeError == nil {
		writeError = os.Rename(written.Name(), logPath)
	}
	if writeError != nil {
		// Ignored: the file beside the log is the only thing left, and a stray one changes no result.
		_ = os.Remove(written.Name())
	}
	return writeError
}

// keptLines is the test log contents with every line dropped that go's reading skips against the module at root: an
// open or a stat of an absolute path outside the module, lexically and through any symbolic link of the path or of
// root. Every other line, the header among them, is kept in its order, and a last line with no newline is kept as
// written, so go reads it as it would have.
func keptLines(contents []byte, root string) []byte {
	resolvedRoot := resolved(root)
	// A test opens the same files again and again, so each path is resolved once.
	resolvedPaths := map[string]string{}
	kept := make([]byte, 0, len(contents))
	rest := contents
	for len(rest) > 0 {
		end := bytes.IndexByte(rest, '\n')
		if end < 0 {
			kept = append(kept, rest...)
			break
		}
		line := rest[:end+1]
		rest = rest[end+1:]
		operation, name, found := strings.Cut(string(line[:end]), " ")
		if found && (operation == "open" || operation == "stat") && filepath.IsAbs(name) {
			resolvedPath, seen := resolvedPaths[name]
			if !seen {
				resolvedPath = resolved(name)
				resolvedPaths[name] = resolvedPath
			}
			if !inDirectory(name, root) && !inDirectory(resolvedPath, root) && !inDirectory(name, resolvedRoot) &&
				!inDirectory(resolvedPath, resolvedRoot) {
				continue
			}
		}
		kept = append(kept, line...)
	}
	return kept
}

// resolved is path with its symbolic links followed, or path itself when it has none or can't be followed, as go's
// search.InDir reads a path it compares.
func resolved(path string) string {
	followed, followError := filepath.EvalSymlinks(path)
	if followError != nil {
		return path
	}
	return followed
}

// inDirectory is whether path is directory or under it, by its spelling. It says yes wherever go's
// str.HasFilePathPrefix does: on Windows it reads the whole path without case, where go reads only the volume so,
// which can only keep a line go would skip.
func inDirectory(path string, directory string) bool {
	spelledPath, spelledDirectory := path, directory
	if runtime.GOOS == "windows" {
		spelledPath, spelledDirectory = strings.ToLower(path), strings.ToLower(directory)
	}
	if spelledPath == spelledDirectory {
		return true
	}
	if !strings.HasSuffix(spelledDirectory, string(filepath.Separator)) {
		spelledDirectory += string(filepath.Separator)
	}
	return strings.HasPrefix(spelledPath, spelledDirectory)
}
