package tree

import (
	"fmt"
	"io/fs"
	"path/filepath"
	"time"
)

// OffTheStamp walks tree, a tree Stamp stamped, asking git through git for its `HEAD`'s listing, and names every path
// off the stamp, as OffTheStampListing says.
func OffTheStamp(tree string, git Git) ([]string, error) {
	listing, listError := git(tree, "ls-tree", "-r", "-t", "-z", "--full-tree", "HEAD")
	if listError != nil {
		return nil, fmt.Errorf("listing the tree's HEAD: %w", listError)
	}
	return OffTheStampListing(tree, listing)
}

// OffTheStampListing walks tree, a tree on disk whose `git ls-tree -r -t -z --full-tree` output is listing, and names
// every path off the stamp, which is what is left for Go's test cache to see moving once a tree is stamped: `untracked
// <path>` for an entry the listing doesn't hold, a build's output or a test's scratch, its directory once with nothing
// beneath it named; and `moved <path> <time>` for a tracked file, directory, the root or .git whose time isn't the
// stamp's, written by something since. A caller can say these before its tests and after, from the run itself, rather
// than infer why a test reran.
//
// A submodule's gitlink is passed over, since it is a tree of its own, walked by its own call, and so is a symbolic
// link, which the stamp leaves as it is. A tracked file that differed from `HEAD` at the stamp, which it left its own
// time, reads as moved, as it does to Go.
func OffTheStampListing(tree string, listing string) ([]string, error) {
	entries, parseError := ParseListing(listing)
	if parseError != nil {
		return nil, parseError
	}
	// What each tracked path's time should be, and the paths the walk passes over.
	stamps, directoriesError := DirectoryTimes(listing)
	if directoriesError != nil {
		return nil, directoriesError
	}
	stamps[".git"] = GitEntryTime()
	passed := map[string]bool{}
	for _, entry := range entries {
		switch {
		case entry.Type == "commit" || entry.Mode == modeLink:
			passed[entry.Path] = true
		case entry.Type == "tree":
			// Stamped by the names and kinds in it, which DirectoryTimes read above.
		default:
			stamp, timeError := ObjectTime(entry.Object)
			if timeError != nil {
				return nil, fmt.Errorf("reading %s's stamp: %w", entry.Path, timeError)
			}
			stamps[entry.Path] = stamp
		}
	}
	off := []string{}
	walkError := filepath.WalkDir(tree, func(place string, entry fs.DirEntry, pathError error) error {
		if pathError != nil {
			return pathError
		}
		relative, relativeError := filepath.Rel(tree, place)
		if relativeError != nil {
			return relativeError
		}
		walked := filepath.ToSlash(relative)
		if passed[walked] {
			return skipped(entry)
		}
		stamp, tracked := stamps[walked]
		if !tracked {
			if entry.IsDir() {
				off = append(off, "untracked "+walked+"/")
				return fs.SkipDir
			}
			off = append(off, "untracked "+walked)
			return nil
		}
		information, informationError := entry.Info()
		if informationError != nil {
			return informationError
		}
		if !information.ModTime().Equal(stamp) {
			off = append(off, "moved "+walked+" "+information.ModTime().UTC().Format(time.RFC3339Nano))
		}
		// Inside .git is git's own, which Go reads only through the .git entry's own stat.
		if walked == ".git" {
			return skipped(entry)
		}
		return nil
	})
	if walkError != nil {
		return nil, fmt.Errorf("walking %s: %w", tree, walkError)
	}
	return off, nil
}

// skipped is what the walk returns to pass over entry: its whole tree when it is a directory, else nothing more.
func skipped(entry fs.DirEntry) error {
	if entry.IsDir() {
		return fs.SkipDir
	}
	return nil
}
