package launcher

import (
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// treeSnapshot holds, for each path under a root, its kind, size and modification time, or why it couldn't be read.
type treeSnapshot map[string]string

// cacheFolder is the folder at the root a steward keeps its caches in, which the tree's snapshot holds only as there.
const cacheFolder = ".cache"

// snapshotTree reads every path under root, the root itself as `.`, so a file made and removed again still shows in
// its directory's time. `.git` is passed over at every depth, and each path skipped with all below it. The root's
// `.cache` is held only as there, since what a steward keeps in it is no change to the tree. Links are not followed,
// so a link is judged as itself.
func snapshotTree(root string, skipPaths []string) treeSnapshot {
	snapshot := treeSnapshot{}
	waiting := []string{"."}
	for len(waiting) > 0 {
		relative := waiting[len(waiting)-1]
		waiting = waiting[:len(waiting)-1]
		information, failure := os.Lstat(filepath.Join(root, filepath.FromSlash(relative)))
		if failure != nil {
			snapshot[relative] = fmt.Sprintf("unreadable %v", failure)
			continue
		}
		modified := information.ModTime().UnixNano()
		if !information.IsDir() {
			snapshot[relative] = fmt.Sprintf("%s of %d bytes modified at %d", kindOf(information.Mode()),
				information.Size(), modified)
			continue
		}
		entries, failure := os.ReadDir(filepath.Join(root, filepath.FromSlash(relative)))
		if failure != nil {
			snapshot[relative] = fmt.Sprintf("unlistable %v", failure)
			continue
		}
		snapshot[relative] = fmt.Sprintf("Directory modified at %d", modified)
		for _, entry := range entries {
			entryRelative := path.Join(relative, entry.Name())
			if entryRelative == cacheFolder {
				snapshot[entryRelative] = "present"
			} else if entry.Name() != ".git" && !slices.Contains(skipPaths, entryRelative) {
				waiting = append(waiting, entryRelative)
			}
		}
	}
	return snapshot
}

// kindOf names the kind of file a mode says.
func kindOf(mode fs.FileMode) string {
	switch {
	case mode.IsRegular():
		return "File"
	case mode.IsDir():
		return "Directory"
	case mode&fs.ModeSymlink != 0:
		return "SymbolicLink"
	default:
		return "Other"
	}
}

// changesSince are the paths added, removed or changed between before and the snapshot, each in words, in path order.
// A steward making the root's `.cache` is no change: neither the folder nor the root's time it moves is said, unless
// something else at the root was added or removed beside it.
func (snapshot treeSnapshot) changesSince(before treeSnapshot) []string {
	changes := []string{}
	rootListingChanged := false
	for _, change := range snapshot.allChangesSince(before) {
		if change == "added "+cacheFolder {
			continue
		}
		if kind, changed, _ := strings.Cut(change, " "); (kind == "added" || kind == "removed") && !strings.Contains(changed, "/") {
			rootListingChanged = true
		}
		changes = append(changes, change)
	}
	_, cacheBefore := before[cacheFolder]
	_, cacheAfter := snapshot[cacheFolder]
	if cacheAfter && !cacheBefore && !rootListingChanged {
		return slices.DeleteFunc(changes, func(change string) bool { return change == "changed ." })
	}
	return changes
}

// allChangesSince are every path added, removed or changed between before and the snapshot, each in words, in path
// order.
func (snapshot treeSnapshot) allChangesSince(before treeSnapshot) []string {
	paths := []string{}
	for relative := range before {
		paths = append(paths, relative)
	}
	for relative := range snapshot {
		if _, held := before[relative]; !held {
			paths = append(paths, relative)
		}
	}
	slices.Sort(paths)
	changes := []string{}
	for _, relative := range paths {
		was, wasThere := before[relative]
		is, isThere := snapshot[relative]
		switch {
		case !wasThere:
			changes = append(changes, "added "+relative)
		case !isThere:
			changes = append(changes, "removed "+relative)
		case was != is:
			changes = append(changes, "changed "+relative)
		}
	}
	return changes
}
