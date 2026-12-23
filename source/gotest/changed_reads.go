package gotest

import (
	"maps"
	"path"
	"path/filepath"
	"strings"

	"github.com/system-inc/steward-go/source/tree"
)

// TreeObjects is every path of listing, a tree's `git ls-tree -r -t -z` output with or without --full-tree, its
// submodules' gitlinks among them, by its mode, type and object as git lists them, `100644 blob <id>`, `040000 tree
// <id>` or `160000 commit <id>`: what a run keeps in its record (RerunRecord.Tree) so the next can say which path a
// rerun's test log read changed since, by its object, as the tree package stamps each file by its object. A line that
// isn't a mode, a type, an id and a path is refused (tree.ParseListing).
func TreeObjects(listing string) (map[string]string, error) {
	entries, parseError := tree.ParseListing(listing)
	if parseError != nil {
		return nil, parseError
	}
	objects := map[string]string{}
	for _, entry := range entries {
		objects[entry.Path] = entry.Mode + " " + entry.Type + " " + entry.Object
	}
	return objects, nil
}

// readsNamed is what CauseOfRerun names a rerun reread: ReadsChanged of its log, once the last run's record holds the
// tree under test and this run read its own; nil when either is missing, so a record without the tree, or a tree that
// couldn't be read, names nothing rather than every path the log holds as changed.
func readsNamed(log []string, directory string, root string, last *RerunRecord, now map[string]string) []string {
	if last == nil || last.Tree == nil || now == nil {
		return nil
	}
	return ReadsChanged(log, directory, root, last.Tree, now)
}

// ReadsChanged is each path of the tree under test at root that log, a package's test log (TestReads), says its test
// read and whose key moved between last and now, the tree's objects at the last run and at this one (TreeObjects), in
// the order it read them, each once. A path is keyed as go test's key reads it (cmd/go's computeTestInputsID), against
// a tree the tree package stamped:
//
//   - a file it opened or statted by its mode and blob, since the stamp times it by its blob;
//   - a directory it statted by the names and kinds in it, since the stamp times it by them (tree.StampInput), and its
//     size on some file systems follows their count;
//   - a directory it opened by each entry's stat: its entries' names, its files' modes and blobs, and each
//     subdirectory's names and kinds.
//
// A submodule's gitlink is a directory on disk, keyed as one. A path is read and named as TreeReads reads and names it,
// so a path outside the tree, the module cache's or the system's, isn't named.
func ReadsChanged(log []string, directory string, root string, last map[string]string, now map[string]string) []string {
	before, after := directoryEntries(last), directoryEntries(now)
	changed, said := []string{}, map[string]bool{}
	for _, read := range TreeReads(log, directory, root) {
		if said[read.Path] {
			continue
		}
		moved := last[read.Path] != now[read.Path]
		// The root is no entry of the tree's objects, and a directory all the same.
		if read.Path == "." || isDirectoryObject(last[read.Path]) || isDirectoryObject(now[read.Path]) {
			moved = entryStampInput(before[read.Path]) != entryStampInput(after[read.Path])
			if read.Kind == "open" {
				moved = !maps.Equal(entryKeys(before, before[read.Path]), entryKeys(after, after[read.Path]))
			}
		}
		if moved {
			said[read.Path] = true
			changed = append(changed, read.Path)
		}
	}
	return changed
}

// TreeRead is one path a test log says its test opened or statted in the tree under test (TreeReads).
type TreeRead struct {
	// Kind is `open` or `stat`, as the log says the read.
	Kind string
	// Path is the path named from the tree's root with forward slashes, `.` for the root itself.
	Path string
	// Line is the log's own line, its path as the test named it.
	Line string
}

// TreeReads is each open and stat log, a package's test log (TestReads), holds whose path is in the tree under test at
// root, in the order the log holds them, each time it is read. A path is the log's own, read from directory, the tested
// package's, and each chdir after it, every log starting from that directory again at its header line
// (LogHeaderLine), and named from root, as handed or with its links followed, with forward slashes. A path outside
// the tree, the module cache's or the system's, is left out.
func TreeReads(log []string, directory string, root string) []TreeRead {
	roots := []string{filepath.Clean(root)}
	if resolved, resolveError := filepath.EvalSymlinks(root); resolveError == nil && resolved != roots[0] {
		roots = append(roots, resolved)
	}
	within := func(readPath string) (string, bool) {
		for _, candidate := range roots {
			if relative, relativeError := filepath.Rel(candidate, readPath); relativeError == nil &&
				relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
				return filepath.ToSlash(relative), true
			}
		}
		return "", false
	}
	working := directory
	reads := []TreeRead{}
	for _, line := range log {
		if line == LogHeaderLine {
			working = directory
			continue
		}
		kind, readPath, found := strings.Cut(line, " ")
		if !found || (kind != "open" && kind != "stat" && kind != "chdir") {
			continue
		}
		if !filepath.IsAbs(readPath) {
			readPath = filepath.Join(working, readPath)
		}
		readPath = filepath.Clean(readPath)
		if kind == "chdir" {
			working = readPath
			continue
		}
		if relative, inTree := within(readPath); inTree {
			reads = append(reads, TreeRead{Kind: kind, Path: relative, Line: line})
		}
	}
	return reads
}

// isDirectoryObject reports whether an object of the tree under test is a directory on disk: a tree, or a submodule's
// gitlink, which a checkout writes as one.
func isDirectoryObject(object string) bool {
	fields := strings.Fields(object)
	return len(fields) == 3 && (fields[1] == "tree" || fields[1] == "commit")
}

// directoryEntries is each directory of a tree's objects, the root as ".", by the entries it holds, each by its
// whole path and its object.
func directoryEntries(objects map[string]string) map[string]map[string]string {
	entries := map[string]map[string]string{}
	for entryPath, object := range objects {
		parent := path.Dir(entryPath)
		if entries[parent] == nil {
			entries[parent] = map[string]string{}
		}
		entries[parent][entryPath] = object
	}
	return entries
}

// entryStampInput is what a directory's stamped time follows of entries, the directory's, each by its whole path and
// its object: their names and kinds (tree.StampInput).
func entryStampInput(entries map[string]string) string {
	held := make([]tree.Entry, 0, len(entries))
	for entryPath, object := range entries {
		// An object reads `<mode> <type> <id>`, and its mode says its kind.
		mode, _, _ := strings.Cut(object, " ")
		held = append(held, tree.Entry{Mode: mode, Path: entryPath})
	}
	return tree.StampInput(held)
}

// entryKeys is what go test's key reads of a directory it opened, entry by entry: a file's mode and blob, which its
// stamped stat follows, and a subdirectory's or a submodule's names and kinds, which its stamped time follows.
func entryKeys(directories map[string]map[string]string, entries map[string]string) map[string]string {
	keys := map[string]string{}
	for entryPath, object := range entries {
		if isDirectoryObject(object) {
			keys[path.Base(entryPath)] = "directory holding " + entryStampInput(directories[entryPath])
			continue
		}
		keys[path.Base(entryPath)] = object
	}
	return keys
}
