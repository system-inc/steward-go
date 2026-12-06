// Package tree stamps a checked-out git tree's modification times from its content, so Go's test cache replays a
// result across fresh checkouts of the same content.
//
// Go replays a test's cached result only when every file the test opened or statted inside its module has the size,
// mode and modification time it had when the result was saved (cmd/go's computeTestInputsID). It never reads a file's
// bytes for that key. A checkout stamps every file with the moment it was written, so a tree written fresh for each run
// reads to Go as all new, and its tests run again though nothing in them changed.
//
// The stamp gives each tracked file a modification time drawn from its git blob's id (ObjectTime), so the same content
// written again, anywhere, reads the same, and changed content reads changed: its blob id is new, so is its time, and
// its tests run. The time stands in for the bytes Go never reads, and follows them. A file the tree doesn't track, a
// build's output or a test's scratch, keeps the time it was written, and reads as new, which it is.
//
// Every directory, the root among them, is given a time drawn from the names git tracks directly in it and the kind of
// each, a file, a symbolic link, a directory or a submodule (DirectoryTimes), so it moves when an entry is added,
// removed, renamed or written as another kind there, and at no other change. Go keys a test that opens a directory on
// its stat and on the name and stat of every entry in it (cmd/go's hashOpen), and one that only stats it on its own
// size, mode and time (hashStat), which is how a test keys on what a directory holds without keying on every file
// beneath it. The kind is in the time because Go rechecks only the paths the last run logged: a file swapped for a
// directory of its name keeps the parent's names and their count, and a test that stats the parent and never read the
// file would otherwise replay. A directory stamped by its tree's id would move whenever anything beneath it changed,
// and with it the listing of every directory above it, so an edit to one file would rerun every test that lists a
// directory on its path. An edit beneath a directory changes none of the names above it, so a time drawn from names
// stays put, while a directory an entry was added to reads changed on any file system.
package tree

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"
)

// StampScheme names how this package times a tree. A caller that keeps it beside its cached results can say, when it
// differs from the one a result was saved under, that every path's time moved because the scheme did. It changes with
// the scheme and only then, since every time the scheme gives is a cache key someone kept.
const StampScheme = "files by their blobs, directories by the names and kinds in them"

// objectTimeEpoch is where ObjectTime's range starts, and objectTimeSpan its width in seconds: 1980 to 1997, so a
// stamped time is always years in the past and never meets Go's rule that a file younger than two seconds can't be
// cached (cmd/go's modTimeCutoff).
var (
	objectTimeEpoch = time.Date(1980, time.January, 1, 0, 0, 0, 0, time.UTC)
	objectTimeSpan  = uint64(17 * 365 * 24 * 60 * 60)
)

// The kinds of entry a directory's time is drawn from (entryKind). Their spelling is part of the scheme: each is hashed
// into a directory's time as written here, so a different word would move every directory's time.
const (
	kindFile      = "file"
	kindDirectory = "directory"
	kindLink      = "link"
	kindSubmodule = "submodule"
)

// The modes `git ls-tree` gives the entries that aren't an ordinary file.
const (
	modeDirectory = "040000"
	modeLink      = "120000"
	modeSubmodule = "160000"
)

// GitEntryTime is the modification time the stamp gives a tree's .git, which git doesn't track: the start of
// ObjectTime's range, so it is as old as any stamped file and as safe from Go's two-second rule.
func GitEntryTime() time.Time {
	return objectTimeEpoch
}

// Entry is one line of `git ls-tree`: the entry's mode, its type, its object's id, and its path from the tree's root
// with forward slashes.
type Entry struct {
	// Mode is git's mode for the entry: 100644 or 100755 for a file, 040000 for a directory, 120000 for a symbolic
	// link and 160000 for a submodule's gitlink.
	Mode string
	// Type is git's type for the entry's object: blob, tree or commit.
	Type string
	// Object is the id of the entry's object, in hex.
	Object string
	// Path is where the entry lies, from the tree's root, with forward slashes.
	Path string
}

// ParseListing reads listing, the output of `git ls-tree -z` with any of its other flags, into its entries in the
// order git listed them. A line that isn't a mode, a type, an id and a path is refused, quoted.
func ParseListing(listing string) ([]Entry, error) {
	entries := []Entry{}
	for line := range strings.SplitSeq(listing, "\x00") {
		if line == "" {
			continue
		}
		header, entryPath, found := strings.Cut(line, "\t")
		fields := strings.Fields(header)
		if !found || len(fields) != 3 {
			return nil, fmt.Errorf("git ls-tree said %q, not a mode, a type, an id and a path", line)
		}
		entries = append(entries, Entry{Mode: fields[0], Type: fields[1], Object: fields[2], Path: entryPath})
	}
	return entries, nil
}

// ParsePaths reads output, a list of paths each ended by a NUL as `git diff-index --name-only -z` writes it, into its
// paths in order, with no empty ones.
func ParsePaths(output string) []string {
	paths := []string{}
	for listed := range strings.SplitSeq(output, "\x00") {
		if listed != "" {
			paths = append(paths, listed)
		}
	}
	return paths
}

// DirectoryTimes is the time the stamp gives each directory of a tree, the root as ".", from listing, the tree's
// `git ls-tree -r -t -z --full-tree` output: ObjectTime of the sha256 of the names and kinds directly in it
// (directoryStampInput). Every kind of entry counts, a file, a directory, a symbolic link and a submodule's gitlink
// alike, since each is an entry a listing of the directory holds.
func DirectoryTimes(listing string) (map[string]time.Time, error) {
	entries, parseError := ParseListing(listing)
	if parseError != nil {
		return nil, parseError
	}
	held := map[string][]directoryEntry{".": {}}
	for _, entry := range entries {
		if entry.Type == "tree" {
			if _, seen := held[entry.Path]; !seen {
				held[entry.Path] = []directoryEntry{}
			}
		}
		parent := path.Dir(entry.Path)
		held[parent] = append(held[parent], directoryEntry{name: path.Base(entry.Path), kind: entryKind(entry.Mode)})
	}
	times := map[string]time.Time{}
	for directory, inside := range held {
		digest := sha256.Sum256([]byte(directoryStampInput(inside)))
		stamp, timeError := ObjectTime(hex.EncodeToString(digest[:]))
		if timeError != nil {
			return nil, fmt.Errorf("stamping %s: %w", directory, timeError)
		}
		times[directory] = stamp
	}
	return times, nil
}

// StampInput is what the stamp draws the time of a directory from, given entries, the entries directly in it: each by
// the last element of its Path and the kind its Mode makes on disk (entryKind), as DirectoryTimes hashes them. A
// caller holding two listings of one directory can compare their inputs to say whether its stamped time moved, without
// timing it.
func StampInput(entries []Entry) string {
	held := make([]directoryEntry, 0, len(entries))
	for _, entry := range entries {
		held = append(held, directoryEntry{name: path.Base(entry.Path), kind: entryKind(entry.Mode)})
	}
	return directoryStampInput(held)
}

// directoryEntry is one entry directly in a directory, by its name and its kind (entryKind).
type directoryEntry struct {
	name string
	kind string
}

// directoryStampInput is what a directory's stamped time is drawn from: each entry directly in it, in name order, as
// its name, a NUL, its kind and a NUL. A name holds no NUL and a kind is one of entryKind's words, so two different
// listings never read the same.
func directoryStampInput(entries []directoryEntry) string {
	sorted := slices.Clone(entries)
	slices.SortFunc(sorted, func(first directoryEntry, second directoryEntry) int {
		return strings.Compare(first.name, second.name)
	})
	var input strings.Builder
	for _, entry := range sorted {
		input.WriteString(entry.name + "\x00" + entry.kind + "\x00")
	}
	return input.String()
}

// entryKind is the kind of entry a `git ls-tree` mode makes on disk: a directory for a tree, a link for a symbolic
// link, a submodule for a gitlink, a directory on disk but a tree of its own, and a file for a blob, executable or
// not. An executable bit is no kind: it moves the file's own mode, which Go keys wherever it reads the file, and
// nothing a listing of its directory holds.
func entryKind(mode string) string {
	switch mode {
	case modeDirectory:
		return kindDirectory
	case modeLink:
		return kindLink
	case modeSubmodule:
		return kindSubmodule
	}
	return kindFile
}

// ObjectTime is the modification time the stamp gives a git object, from its id in hex: seconds past 1980 from the
// id's first eight bytes, within seventeen years, and nanoseconds from its next eight, so two different objects of one
// size share a time with odds of about one in 2^59. A sha1 id and a sha256 id read alike, and a string shorter than
// sixteen bytes of hex is refused, never stamped.
func ObjectTime(id string) (time.Time, error) {
	raw, decodeError := hex.DecodeString(id)
	if decodeError != nil || len(raw) < 16 {
		return time.Time{}, fmt.Errorf("%q is no git object id", id)
	}
	var seconds uint64
	var nanoseconds uint64
	for _, value := range raw[:8] {
		seconds = seconds<<8 | uint64(value)
	}
	for _, value := range raw[8:16] {
		nanoseconds = nanoseconds<<8 | uint64(value)
	}
	return objectTimeEpoch.Add(time.Duration(seconds%objectTimeSpan)*time.Second +
		time.Duration(nanoseconds%uint64(time.Second))), nil
}
