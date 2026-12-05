package gotest

import (
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// fileReads are the reads this package makes so Go's test cache keys a result on a path: a stat, which the test log
// records as a stat line, an open, which it records as an open line, and a walk, which records both as it goes.
// osReads is the os's own, the only reads a caller ever gets; a test hands a stand-in that notes each path it is asked
// for, so it can say which paths were read and how without a child process writing a test log.
type fileReads struct {
	// stat is os.Stat's: the path's information, following symbolic links, or why it couldn't be read.
	stat func(path string) (fs.FileInfo, error)
	// open is os.Open's: the opened file, for the caller to close, or why it couldn't be opened.
	open func(path string) (io.Closer, error)
	// walk is filepath.WalkDir's: it lstats root, then opens each directory visit doesn't skip to read its entries.
	walk func(root string, visit fs.WalkDirFunc) error
}

// osReads are the os's own reads, which the test log records.
var osReads = fileReads{stat: os.Stat, open: openFile, walk: filepath.WalkDir}

// openFile is os.Open's answer as a closer, nil with the error when the open failed, so the error isn't hidden behind
// an interface holding a nil file.
func openFile(path string) (io.Closer, error) {
	file, openError := os.Open(path)
	if openError != nil {
		return nil, openError
	}
	return file, nil
}
