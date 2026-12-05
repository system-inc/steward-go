//go:build darwin || linux

package gotest

import (
	"io/fs"
	"os"
	"slices"
	"strings"
	"syscall"
)

// unloggedEntries is directory's entries, in name order, read through a descriptor os.Open never made, so the test log
// records no open of it: Go keys an opened directory on every entry's size and time, and ReopenListing keys the
// directory by its stat instead. It reports false where it cannot read them so.
func unloggedEntries(directory string) ([]fs.DirEntry, bool) {
	descriptor, openError := syscall.Open(directory, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if openError != nil {
		return nil, false
	}
	file := os.NewFile(uintptr(descriptor), directory)
	entries, readError := file.ReadDir(-1)
	if closeError := file.Close(); readError != nil || closeError != nil {
		return nil, false
	}
	slices.SortFunc(entries, func(first fs.DirEntry, second fs.DirEntry) int {
		return strings.Compare(first.Name(), second.Name())
	})
	return entries, true
}
