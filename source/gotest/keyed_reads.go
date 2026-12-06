package gotest

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// KeyedReads is what Go's test cache keys a result on from a test binary's log of its reads, the file
// -test.testlogfile names, written out one read to a line so two can be compared and a difference shown: for each
// stat, the path's stat and lstat, and for each open, its stat and, for a directory, every entry's name and stat. It
// mirrors cmd/go's computeTestInputsID, which hashes the same of what lies in the tested package's module root, and
// keys what lies in root, so a test can read what a temporary module would key. Outside it, a read such as the
// /dev/null each child process opens, whose time moves on every write, is nothing cmd/go keys. Read again after a
// change, one run's log gives the key that run's cached result is looked up under, since cmd/go reads the reads the
// run logged against the tree as it stands: a change moves it only when it moves something that run read.
func KeyedReads(log string, root string) string {
	var keyed strings.Builder
	// cmd/go starts a relative path from the package's directory, which is where the test binary runs.
	workingDirectory, workingDirectoryError := os.Getwd()
	if workingDirectoryError != nil {
		workingDirectory = ""
	}
	for line := range strings.SplitSeq(log, "\n") {
		operation, path, found := strings.Cut(line, " ")
		if !found {
			continue
		}
		if operation == "chdir" {
			workingDirectory = path
			continue
		}
		if operation != "stat" && operation != "open" {
			continue
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(workingDirectory, path)
		}
		if !isWithin(path, root) {
			continue
		}
		fmt.Fprintf(&keyed, "%s %s: %s", operation, path, statDescription(os.Stat(path)))
		if operation == "stat" {
			fmt.Fprintf(&keyed, "; lstat %s", statDescription(os.Lstat(path)))
		} else if entries, readError := os.ReadDir(path); readError == nil {
			// A directory's open is keyed on each entry, and a file's on its stat alone.
			for _, entry := range entries {
				fmt.Fprintf(&keyed, "; entry %s %s", entry.Name(), statDescription(entry.Info()))
			}
		}
		keyed.WriteString("\n")
	}
	return keyed.String()
}

// statDescription is what cmd/go's hashWriteStat writes of a stat: size, mode, modification time and whether it is a
// directory, or the error in its place.
func statDescription(information fs.FileInfo, statError error) string {
	if statError != nil {
		return "error " + statError.Error()
	}
	return fmt.Sprintf("size %d mode %x modified %v directory %v", information.Size(), uint64(information.Mode()),
		information.ModTime(), information.IsDir())
}
