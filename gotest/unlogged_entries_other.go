//go:build !darwin && !linux

package gotest

import "io/fs"

// unloggedEntries reads no directory here: a descriptor the test log never sees is opened through darwin's and linux's
// system calls alone, so ReopenListing walks as os does, opening each directory, which keys more than the walk judges
// and never less.
func unloggedEntries(string) ([]fs.DirEntry, bool) {
	return nil, false
}
