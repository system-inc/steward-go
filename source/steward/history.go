package steward

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
)

// History reads what a repository's commits hold from git's own files, with no git on the machine, as the sealed
// runners a steward judges on have none: the file a commit records at a path, the tree it records under one, and the
// paths that differ between two commits. A step opens it with Context.History, and a tool outside a step with
// OpenHistory. It reads through the same store as FirstParent and the preflight kit, loose objects and packs alike.
//
// A commit is named by its full name, 40 lowercase hex digits. A revision name, such as a branch, HEAD or HEAD^, is not
// resolved here: the runner hands its commits by name, in STEWARD_CHANGE_COMMIT and STEWARD_BASE_COMMIT, and what a
// name points at is its to say. Each method answers an error for anything it can't read whole: an object that isn't
// there, one of another kind than its place says, content that isn't what its name says. The runner handed the history,
// so a step returns that error as a refusal, through Refuse, never as a pass and never as a failure of the change. What
// a commit itself records, such as a path that names nothing, is an answer and not an error.
//
// To copy a commit's tree into a directory, as scratch to build or judge from, list Tree(commit, "") and take its
// entries in order, which puts each directory before what it holds. Make a directory for each ModeDirectory entry;
// write each ModeRegular and ModeExecutable entry's Blob(entry.Object) as a file, 0644 or 0755; make each ModeSymlink
// entry a symlink whose target is its Blob's bytes, and follow none while copying, since a target is the change's own
// words; and make each ModeGitlink entry an empty directory, as git's own checkout leaves a submodule it wasn't asked
// to fill. Blob reads one object for each file by the name the listing gave, where File would read the trees on its
// path again.
type History struct {
	store objectStore
}

// OpenHistory opens the history of directory, for a tool outside a step: a checkout, whose .git directory holds it
// or whose .git file names where, or a git directory itself, such as a bare repository. A linked worktree's objects
// are its repository's, which its commondir names. It answers an error when that holds no objects directory.
func OpenHistory(directory string) (*History, error) {
	gitDirectory := directory
	if found, isCheckout := gitDirectoryOf(directory); isCheckout {
		gitDirectory = found
	}
	return openGitDirectory(gitDirectory)
}

// History opens the history the run was handed, as FirstParent and the preflight kit read it: STEWARD_GIT_REPOSITORY's
// repository, or the checkout's when that is unset. With neither, or one that holds no objects, it answers a refusal
// for the step to return, since a step that judges a commit judges nothing without its history.
func (stepContext *Context) History() (*History, error) {
	gitDirectory, source, found := stepGitDirectory(stepContext)
	if !found {
		return nil, Refuse(fmt.Sprintf("the checkout holds no git directory and %s is unset, so there is no history to read", VariableGitRepository))
	}
	opened, failure := openGitDirectory(gitDirectory)
	if failure != nil {
		return nil, Refuse(fmt.Sprintf("the history can't be read from %s: %v", source, failure))
	}
	return opened, nil
}

// openGitDirectory opens the history of a git directory, refusing one whose store isn't there, so a path that names
// no repository says so as it opens rather than as every object missing.
func openGitDirectory(gitDirectory string) (*History, error) {
	store := newObjectStore(gitDirectory)
	information, failure := os.Stat(store.directory)
	if failure != nil || !information.IsDir() {
		return nil, errors.New("it holds no objects directory, so it is no git repository")
	}
	return &History{store: store}, nil
}

// Mode is what a tree records an entry as, read from the digits git writes as git itself reads them: by the kind of
// file they name, and for a file whether its owner may execute it, so the 100664 an old tree may hold is a regular
// file as 100644 is.
type Mode string

// The modes a tree records.
const (
	// ModeRegular is a file, 100644.
	ModeRegular Mode = "Regular"
	// ModeExecutable is a file its owner may execute, 100755.
	ModeExecutable Mode = "Executable"
	// ModeSymlink is a symbolic link, 120000, whose blob holds its target.
	ModeSymlink Mode = "Symlink"
	// ModeDirectory is a tree, 40000.
	ModeDirectory Mode = "Directory"
	// ModeGitlink is a submodule's pin, 160000, naming a commit of another repository.
	ModeGitlink Mode = "Gitlink"
)

// File is what a commit records at a path, as History.File reads it.
type File struct {
	// Mode is what the path is recorded as. A ModeDirectory or a ModeGitlink holds no bytes, so its Content is nil,
	// and a caller tells it from an empty file by its Mode.
	Mode Mode
	// Object is the object recorded there: a blob for a file or a symlink, a tree for a directory, and for a gitlink
	// the commit of another repository it pins, which this history needn't hold.
	Object string
	// Content is a file's bytes, or a symlink's target.
	Content []byte
}

// TreeEntry is one entry of a commit's tree, as History.Tree lists it and History.Changes compares it.
type TreeEntry struct {
	// Path is the entry's path from the commit's root, slash-separated, whichever directory was listed, so File reads
	// it as it is.
	Path string
	Mode Mode
	// Object is the object it names: a blob, a tree, or for a gitlink a commit of another repository.
	Object string
}

// ChangeKind is what happened to a path between two commits.
type ChangeKind string

// The kinds of change History.Changes answers.
const (
	ChangeAdded    ChangeKind = "Added"
	ChangeDeleted  ChangeKind = "Deleted"
	ChangeModified ChangeKind = "Modified"
	ChangeRenamed  ChangeKind = "Renamed"
)

// Change is one path that differs between two commits.
type Change struct {
	Kind ChangeKind
	// Path is the path in the later commit, or for a ChangeDeleted, in the earlier.
	Path string
	// Before is the entry in the earlier commit, nil for a ChangeAdded, and After the entry in the later, nil for a
	// ChangeDeleted. A ChangeRenamed's Before.Path is where it was.
	Before *TreeEntry
	After  *TreeEntry
}

// File reads what commit records at path, slash-separated from the commit's root. found is false when the commit
// records nothing there, as when a directory on the way is a file. A path recorded as a directory or a gitlink is
// found with that Mode and no Content.
func (read *History) File(commit string, path string) (file File, found bool, failure error) {
	if !isTreePath(path) {
		return File{}, false, fmt.Errorf("%q names no path in a tree: its names are slash-separated, none empty, . or ..", path)
	}
	tree, failure := read.treeOf(commit)
	if failure != nil {
		return File{}, false, failure
	}
	entry, found, failure := read.store.entryAt(tree, path)
	if failure != nil || !found {
		return File{}, false, failure
	}
	mode, failure := modeOf(entry)
	if failure != nil {
		return File{}, false, failure
	}
	file = File{Mode: mode, Object: entry.object}
	if mode == ModeDirectory || mode == ModeGitlink {
		return file, true, nil
	}
	if file.Content, failure = read.Blob(entry.object); failure != nil {
		return File{}, false, failure
	}
	return file, true, nil
}

// Blob reads the bytes of the blob named object, as a TreeEntry of a file or a symlink names it.
func (read *History) Blob(object string) ([]byte, error) {
	kind, content, failure := read.store.read(object)
	if failure != nil {
		return nil, failure
	}
	if kind != objectBlob {
		return nil, fmt.Errorf("%s is a %s, and a blob was asked for", object, objectKindWords[kind])
	}
	return content, nil
}

// Tree lists every entry commit records under path, slash-separated from the commit's root, or under the root when
// path is empty: each directory, then what it holds, recursively, in git's own order, as git ls-tree -r -t prints
// them. A gitlink is listed and not entered, since it names a commit of another repository. found is false when no
// directory is recorded at path, and File says what is.
func (read *History) Tree(commit string, path string) (entries []TreeEntry, found bool, failure error) {
	if path != "" && !isTreePath(path) {
		return nil, false, fmt.Errorf("%q names no path in a tree: its names are slash-separated, none empty, . or ..", path)
	}
	tree, failure := read.treeOf(commit)
	if failure != nil {
		return nil, false, failure
	}
	if path != "" {
		entry, found, failure := read.store.entryAt(tree, path)
		if failure != nil || !found || !isTreeMode(entry.mode) {
			return nil, false, failure
		}
		tree = entry.object
	}
	entries = []TreeEntry{}
	if failure := read.list(tree, path, &entries); failure != nil {
		return nil, false, failure
	}
	return entries, true, nil
}

// list appends each entry of the tree named, its path under directory, then, for a directory, what it holds.
func (read *History) list(tree string, directory string, entries *[]TreeEntry) error {
	held, failure := read.treeEntries(tree, directory)
	if failure != nil {
		return failure
	}
	for _, entry := range held {
		*entries = append(*entries, entry)
		if entry.Mode == ModeDirectory {
			if failure := read.list(entry.Object, entry.Path, entries); failure != nil {
				return failure
			}
		}
	}
	return nil
}

// treeEntries reads the tree named as the TreeEntries it holds, in the order it holds them, each path under directory.
func (read *History) treeEntries(tree string, directory string) ([]TreeEntry, error) {
	held, failure := read.store.readTree(tree)
	if failure != nil {
		return nil, failure
	}
	entries := make([]TreeEntry, 0, len(held))
	for _, entry := range held {
		mode, failure := modeOf(entry)
		if failure != nil {
			return nil, failure
		}
		path := entry.name
		if directory != "" {
			path = directory + "/" + entry.name
		}
		entries = append(entries, TreeEntry{Path: path, Mode: mode, Object: entry.object})
	}
	return entries, nil
}

// Changes are the paths that differ from the commit from to the commit to, each a file, a symlink or a gitlink and
// never a directory, sorted by Path byte by byte, which is git's own order for paths. A path is Modified when its
// object or its Mode changed, a file becoming a symlink or a gitlink among them, as git's diff reads a change of
// type; and a path that is a file in one commit and a directory in the other is a Deleted and an Added of each path
// under it, as git's diff reads it without -B.
//
// A Renamed pairs a Deleted path with an Added one only when their content is exactly equal, the same object, and
// their modes are of one kind: a regular file and an executable one are one kind, and a symlink or a gitlink pairs
// only with its own, as git's exact rename detection holds them. No similarity is guessed, so the answer never
// depends on a threshold, and a rename that changes a byte is a Deleted and an Added. When several deleted and added
// paths share one content and kind, they pair in sorted path order, the first deleted with the first added and so on,
// and those left over stay Deleted or Added. Git prefers a pair whose file names match, so where several paths move
// at once its pairs can differ from these, never which paths changed.
//
// A directory whose tree is the same object on both sides holds nothing that changed and isn't read, so a change to
// three files of a huge tree reads only the commits and the trees on the way to them.
func (read *History) Changes(from string, to string) ([]Change, error) {
	fromTree, failure := read.treeOf(from)
	if failure != nil {
		return nil, failure
	}
	toTree, failure := read.treeOf(to)
	if failure != nil {
		return nil, failure
	}
	compared := treeComparison{read: read, changes: []Change{}}
	if failure := compared.trees(fromTree, toTree, ""); failure != nil {
		return nil, failure
	}
	changes := append(compared.changes, pairRenames(compared.deleted, compared.added)...)
	slices.SortFunc(changes, func(first Change, second Change) int { return strings.Compare(first.Path, second.Path) })
	return changes, nil
}

// treeComparison is what comparing two trees has found so far: the paths modified, and those deleted and added, which
// pairRenames pairs once every one is found, since a rename's two paths can be anywhere in the trees.
type treeComparison struct {
	read    *History
	changes []Change
	deleted []TreeEntry
	added   []TreeEntry
}

// trees compares the tree from with the tree to, both at directory, entering only directories whose trees differ.
func (compared *treeComparison) trees(from string, to string, directory string) error {
	if from == to {
		return nil
	}
	fromEntries, failure := compared.read.treeEntries(from, directory)
	if failure != nil {
		return failure
	}
	toEntries, failure := compared.read.treeEntries(to, directory)
	if failure != nil {
		return failure
	}
	toByName := map[string]TreeEntry{}
	for _, entry := range toEntries {
		toByName[entry.Path] = entry
	}
	for _, before := range fromEntries {
		after, inBoth := toByName[before.Path]
		delete(toByName, before.Path)
		switch {
		case !inBoth:
			if failure := compared.leaves(before, &compared.deleted); failure != nil {
				return failure
			}
		case before.Mode == ModeDirectory && after.Mode == ModeDirectory:
			if failure := compared.trees(before.Object, after.Object, before.Path); failure != nil {
				return failure
			}
		case before.Mode != ModeDirectory && after.Mode != ModeDirectory:
			if before != after {
				compared.changes = append(compared.changes, Change{Kind: ChangeModified, Path: after.Path, Before: &before, After: &after})
			}
		default:
			// A file on one side and a directory on the other is no file changed: the file goes and what the
			// directory holds comes, or the reverse, as git's diff reads it without -B.
			if failure := compared.leaves(before, &compared.deleted); failure != nil {
				return failure
			}
			if failure := compared.leaves(after, &compared.added); failure != nil {
				return failure
			}
		}
	}
	for _, entry := range toEntries {
		if _, onlyAfter := toByName[entry.Path]; onlyAfter {
			if failure := compared.leaves(entry, &compared.added); failure != nil {
				return failure
			}
		}
	}
	return nil
}

// leaves appends entry to found when it is a file, a symlink or a gitlink, and when it is a directory every one of
// those it holds.
func (compared *treeComparison) leaves(entry TreeEntry, found *[]TreeEntry) error {
	if entry.Mode != ModeDirectory {
		*found = append(*found, entry)
		return nil
	}
	held := []TreeEntry{}
	if failure := compared.read.list(entry.Object, entry.Path, &held); failure != nil {
		return failure
	}
	for _, inside := range held {
		if inside.Mode != ModeDirectory {
			*found = append(*found, inside)
		}
	}
	return nil
}

// pairRenames pairs deleted paths with added ones whose renameKey is the same, in sorted path order, and answers
// each pair Renamed and each path left over Deleted or Added.
func pairRenames(deleted []TreeEntry, added []TreeEntry) []Change {
	byPath := func(first TreeEntry, second TreeEntry) int { return strings.Compare(first.Path, second.Path) }
	slices.SortFunc(deleted, byPath)
	slices.SortFunc(added, byPath)
	waiting := map[string][]TreeEntry{}
	for _, entry := range deleted {
		waiting[renameKey(entry)] = append(waiting[renameKey(entry)], entry)
	}
	paired := map[string]bool{}
	changes := []Change{}
	for _, after := range added {
		key := renameKey(after)
		if len(waiting[key]) == 0 {
			changes = append(changes, Change{Kind: ChangeAdded, Path: after.Path, After: &after})
			continue
		}
		before := waiting[key][0]
		waiting[key] = waiting[key][1:]
		paired[before.Path] = true
		changes = append(changes, Change{Kind: ChangeRenamed, Path: after.Path, Before: &before, After: &after})
	}
	for _, before := range deleted {
		if !paired[before.Path] {
			changes = append(changes, Change{Kind: ChangeDeleted, Path: before.Path, Before: &before})
		}
	}
	return changes
}

// renameKey is what a deleted and an added path must share to pair as a rename: the object, and the kind of their
// mode, a regular file and an executable one being one kind, as git's exact rename detection holds them.
func renameKey(entry TreeEntry) string {
	kind := entry.Mode
	if kind == ModeExecutable {
		kind = ModeRegular
	}
	return entry.Object + " " + string(kind)
}

// treeOf reads the tree the commit named records.
func (read *History) treeOf(commit string) (string, error) {
	committed, failure := read.store.readCommit(commit)
	if failure != nil {
		return "", failure
	}
	return committed.tree, nil
}

// modeOf reads an entry's mode as git's canon_mode does: by the kind of file its digits name, and for a file by
// whether its owner may execute it. A mode of any other kind is refused rather than read as one of these, since git
// writes none.
func modeOf(entry gitTreeEntry) (Mode, error) {
	digits, failure := strconv.ParseUint(entry.mode, 8, 32)
	if failure == nil {
		switch digits & 0o170000 {
		case 0o100000:
			if digits&0o100 != 0 {
				return ModeExecutable, nil
			}
			return ModeRegular, nil
		case 0o120000:
			return ModeSymlink, nil
		case 0o040000:
			return ModeDirectory, nil
		case 0o160000:
			return ModeGitlink, nil
		}
	}
	return "", fmt.Errorf("the entry %q has the mode %s, which is no file's, symlink's, directory's or gitlink's", entry.name, entry.mode)
}

// isTreePath says whether path names a place in a tree: names joined by slashes, none empty, . or .., as a tree
// records no other.
func isTreePath(path string) bool {
	for name := range strings.SplitSeq(path, "/") {
		if name == "" || name == "." || name == ".." {
			return false
		}
	}
	return true
}
