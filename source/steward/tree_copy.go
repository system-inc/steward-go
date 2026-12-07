package steward

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"
)

// The bounds a copied tree is held to (libraries/nexus/source/steward/contract/Commands.md, Inputs, Where a candidate
// is copied, the third wall), so a candidate can't make a copy take the machine's disk or its time. A copy past any of
// them is refused, naming the bound. They count as nexus's copy counts them.
const (
	// CopiedTreeFilesMost is how many entries a copied tree may hold, a file, a link, a directory and a submodule each
	// counting one.
	CopiedTreeFilesMost = 200_000
	// CopiedTreeBytesMost is how many bytes the files' contents and the links' targets of a copied tree may take in
	// all, 8 GiB.
	CopiedTreeBytesMost = 8 << 30
	// CopiedTreePathBytesMost is how many bytes a copied path may take, from the tree's root.
	CopiedTreePathBytesMost = 4096
	// CopiedTreeDepthMost is how many directories deep a copied directory may sit, one for each at the tree's root.
	CopiedTreeDepthMost = 128
)

// copyBounds are the bounds one copy is held to: the library's own, or a test's smaller ones.
type copyBounds struct {
	files     int64
	bytes     int64
	pathBytes int
	depth     int
}

// copiedTreeBounds are the library's bounds, which every copy outside a test is held to.
var copiedTreeBounds = copyBounds{files: CopiedTreeFilesMost, bytes: CopiedTreeBytesMost, pathBytes: CopiedTreePathBytesMost, depth: CopiedTreeDepthMost}

// The modes a tree's entry may hold, as git writes them: a file, a file its group could write, which git once wrote
// and reads as a plain file, an executable, a link, a directory and a submodule's gitlink. Any other is one git never
// writes, and is refused rather than read as the nearest kind.
const (
	copiedFileMode          = "100644"
	copiedGroupWritableMode = "100664"
	copiedExecutableMode    = "100755"
	copiedLinkMode          = "120000"
)

// submoduleWalkDeepest bounds how deep the look for submodules' repositories goes under a modules directory. A
// submodule named with slashes nests a directory a part, and no history nests anywhere near this deep.
const submoduleWalkDeepest = 64

// treeCopyOptions say how copyTree copies a tree beyond what every copy does.
type treeCopyOptions struct {
	bounds copyBounds
	// readOnly leaves no file or directory of the tree writable once it is copied: files 0444, or 0555 when the tree
	// records them executable, and directories 0555.
	readOnly bool
	// directoriesWritable, beside readOnly, leaves every directory of the tree its owner's write permission while each
	// file stays read-only, as the run's work tree is copied: a step adds what it makes beside the files, but changes
	// none of them by writing it.
	directoriesWritable bool
	// submodules copies each gitlink with its commit's tree, read from the history's own store or from the repositories
	// under its modules directory, where git keeps a submodule's objects. Without it, each gitlink is copied as an
	// empty directory, as git's own checkout leaves a submodule it wasn't asked to fill.
	submodules bool
	// each, when set, is told of every entry once it is copied, with a file's or a link's bytes, for a caller that
	// copies more beside it or refuses what it can't use.
	each func(entry TreeEntry, content []byte) error
}

// copiedTree is what copying a tree found worth saying of it.
type copiedTree struct {
	// links are the symlinks copied, each with its target, in the tree's order.
	links []copiedLink
	// emptySubmodules are the gitlinks copied as empty directories, in the tree's order.
	emptySubmodules []string
}

type copiedLink struct {
	path   string
	target string
}

// copyWriteFailed is a write the machine couldn't make while copying a tree: no fault of the tree's, so a run that
// asked for it is held for later rather than refused.
type copyWriteFailed struct {
	failure error
}

func (failed *copyWriteFailed) Error() string {
	return failed.failure.Error()
}

// unreadHistory is a read of the history that failed while a tree was copied, the history the runner handed rather
// than the tree, so a generator judged in scratch answers it as a refusal rather than as a failure of its own.
type unreadHistory struct {
	failure error
}

func (unread *unreadHistory) Error() string {
	return unread.failure.Error()
}

// treeCopier is one copy under way: the handle every write goes through, the stores its objects are read from, and what
// it has copied so far.
type treeCopier struct {
	root      *os.Root
	options   treeCopyOptions
	own       objectStore
	foldsCase bool
	// gitDirectory is the history's git directory, under whose modules the submodules' stores are found, and
	// submoduleStores those stores, found on the first object the history's own store doesn't hold.
	gitDirectory    string
	submoduleStores []objectStore
	copied          copiedTree
	files           int64
	bytes           int64
	directories     []string
}

// copyTree copies the tree commit records into directory, which it makes, from the objects of the git directory, with
// no git on the machine and no network, behind the walls of Where a candidate is copied. Every write goes through a
// handle rooted at directory, so nothing is written outside it; a file is written once with its blob's bytes, and a
// link is made last, as a link, once every file and directory is there, so copying follows none. Each object is held to
// its name as it is read, whichever store answers.
//
// It refuses, naming the path or the bound, a name that would reach out of the tree or isn't one part of a path (empty,
// `.`, `..`, rooted, holding a slash), `.git`, a name that isn't UTF-8, a mode git never writes, two names in one
// directory that differ only in case on a disk that folds case, a link whose target isn't a path, a copy past any of
// its bounds, counted as it is copied so a tree naming one subtree many times is refused at the bound rather than
// walked whole, and, copying submodules, a gitlink whose commit the history doesn't hold, since nothing is fetched. A
// tree that names one entry twice is refused as it is read. A read of the history that fails answers an unreadHistory,
// and a write the machine can't make a copyWriteFailed.
func copyTree(gitDirectory string, commit string, directory string, options treeCopyOptions) (copiedTree, error) {
	copier := &treeCopier{
		options:      options,
		own:          newObjectStore(gitDirectory),
		gitDirectory: gitDirectory,
		copied:       copiedTree{links: []copiedLink{}, emptySubmodules: []string{}},
	}
	committed, failure := copier.own.readCommit(commit)
	if failure != nil {
		return copiedTree{}, &unreadHistory{failure: failure}
	}
	if failure := os.Mkdir(directory, 0o755); failure != nil {
		return copiedTree{}, &copyWriteFailed{failure: fmt.Errorf("the tree's directory can't be made: %w", unwrapPath(failure))}
	}
	if copier.foldsCase, failure = diskFoldsCase(directory); failure != nil {
		return copiedTree{}, &copyWriteFailed{failure: failure}
	}
	if copier.root, failure = os.OpenRoot(directory); failure != nil {
		return copiedTree{}, &copyWriteFailed{failure: fmt.Errorf("the tree's directory can't be opened: %w", unwrapPath(failure))}
	}
	defer copier.root.Close()
	if failure := copier.copyTreeObject(committed.tree, "", 0); failure != nil {
		return copiedTree{}, failure
	}
	for _, link := range copier.copied.links {
		if failure := copier.root.Symlink(link.target, filepath.FromSlash(link.path)); failure != nil {
			return copiedTree{}, copier.writeFailed(link.path, failure)
		}
	}
	if options.readOnly && !options.directoriesWritable {
		// The modes leave nothing writable to the run's accounts, the way the contract's first wall says. The run's own
		// account owns what it copied, so code it runs could give a mode back; a second account, which owns the tree
		// and runs nothing of the candidate's, is what makes the wall absolute, and is the runner's to bring
		// (#dwnp5t8). Each directory's write permission goes last, deepest first, once nothing more is copied in it.
		for _, copiedDirectory := range slices.Backward(copier.directories) {
			if failure := copier.root.Chmod(filepath.FromSlash(copiedDirectory), 0o555); failure != nil {
				return copiedTree{}, copier.writeFailed(copiedDirectory, failure)
			}
		}
		if failure := os.Chmod(directory, 0o555); failure != nil {
			return copiedTree{}, &copyWriteFailed{failure: fmt.Errorf("the tree can't be left read-only: %w", unwrapPath(failure))}
		}
	}
	return copier.copied, nil
}

// copyTreeObject copies the entries of the tree object named under prefix, empty for the tree's root, which sits depth
// directories deep.
func (copier *treeCopier) copyTreeObject(tree string, prefix string, depth int) error {
	content, failure := copier.read(tree, objectTree)
	if failure != nil {
		return failure
	}
	entries, failure := parseTree(tree, content)
	if failure != nil {
		return &unreadHistory{failure: failure}
	}
	// folded holds each name of this directory by its folded form, on a disk that folds case, so a twin is named with
	// the name it lands on.
	folded := map[string]string{}
	for _, entry := range entries {
		copiedPath := entry.name
		if prefix != "" {
			copiedPath = prefix + "/" + entry.name
		}
		if failure := checkCopiedName(entry.name, copiedPath, prefix); failure != nil {
			return failure
		}
		if copier.foldsCase {
			key := strings.ToLower(entry.name)
			if twin, seen := folded[key]; seen {
				return fmt.Errorf("the tree records %s and %s, which differ only in case, and the disk the tree is copied onto doesn't tell them apart", joinUnder(prefix, twin), copiedPath)
			}
			folded[key] = entry.name
		}
		if failure := copier.count(copiedPath); failure != nil {
			return failure
		}
		if failure := copier.copyEntry(entry, copiedPath, depth); failure != nil {
			return failure
		}
	}
	return nil
}

// copyEntry copies one entry of a tree at copiedPath, in a directory depth directories deep.
func (copier *treeCopier) copyEntry(entry gitTreeEntry, copiedPath string, depth int) error {
	name := filepath.FromSlash(copiedPath)
	told := TreeEntry{Path: copiedPath, Object: entry.object}
	var content []byte
	var failure error
	switch entry.mode {
	case treeMode, gitlinkMode:
		if depth+1 > copier.options.bounds.depth {
			return fmt.Errorf("the directory %s is %d directories deep, past the %d a copy holds", copiedPath, depth+1, copier.options.bounds.depth)
		}
		if failure := copier.root.Mkdir(name, 0o755); failure != nil {
			return copier.writeFailed(copiedPath, failure)
		}
		copier.directories = append(copier.directories, copiedPath)
		told.Mode = ModeDirectory
		if entry.mode == gitlinkMode {
			told.Mode = ModeGitlink
			subtree, failure := copier.submoduleTree(entry, copiedPath)
			if failure != nil || subtree == "" {
				return failure
			}
			if failure := copier.copyTreeObject(subtree, copiedPath, depth+1); failure != nil {
				return failure
			}
			break
		}
		if failure := copier.copyTreeObject(entry.object, copiedPath, depth+1); failure != nil {
			return failure
		}
	case copiedLinkMode:
		told.Mode = ModeSymlink
		if content, failure = copier.readCounted(entry.object, copiedPath); failure != nil {
			return failure
		}
		if target := string(content); target == "" || !utf8.ValidString(target) || strings.ContainsRune(target, 0) {
			return fmt.Errorf("the link %s points at a target that isn't a path", copiedPath)
		}
		copier.copied.links = append(copier.copied.links, copiedLink{path: copiedPath, target: string(content)})
	case copiedFileMode, copiedGroupWritableMode, copiedExecutableMode:
		told.Mode = ModeRegular
		if entry.mode == copiedExecutableMode {
			told.Mode = ModeExecutable
		}
		if content, failure = copier.readCounted(entry.object, copiedPath); failure != nil {
			return failure
		}
		if failure := writeNewFile(copier.root, name, content, copier.fileMode(told.Mode)); failure != nil {
			return copier.writeFailed(copiedPath, failure)
		}
	default:
		return fmt.Errorf("the path %s has the mode %s, which git never writes", copiedPath, entry.mode)
	}
	if copier.options.each != nil {
		return copier.options.each(told, content)
	}
	return nil
}

// submoduleTree is the tree of the commit a gitlink pins, copying submodules, or empty when the gitlink is copied as an
// empty directory. A commit no store of the history holds is refused, naming the submodule, since nothing is fetched.
func (copier *treeCopier) submoduleTree(entry gitTreeEntry, copiedPath string) (string, error) {
	if !copier.options.submodules {
		copier.copied.emptySubmodules = append(copier.copied.emptySubmodules, copiedPath)
		return "", nil
	}
	store, held, failure := copier.storeOf(entry.object)
	if failure != nil {
		return "", failure
	}
	if !held {
		return "", fmt.Errorf("the submodule %s pins the commit %s, which the history doesn't hold, and a copy never fetches it", copiedPath, entry.object)
	}
	committed, failure := store.readCommit(entry.object)
	if failure != nil {
		return "", &unreadHistory{failure: failure}
	}
	return committed.tree, nil
}

// storeOf is the store that holds an object: the history's own first, then each submodule's repository under its
// modules directory, found on the first object the history's own store doesn't hold.
func (copier *treeCopier) storeOf(name string) (objectStore, bool, error) {
	held, failure := copier.own.holds(name)
	if failure != nil || held {
		return copier.own, held, failure
	}
	if !copier.options.submodules {
		return objectStore{}, false, nil
	}
	if copier.submoduleStores == nil {
		copier.submoduleStores = []objectStore{}
		for _, gitDirectory := range submoduleGitDirectories(copier.gitDirectory) {
			copier.submoduleStores = append(copier.submoduleStores, newObjectStore(gitDirectory))
		}
	}
	for _, store := range copier.submoduleStores {
		held, failure := store.holds(name)
		if failure != nil || held {
			return store, held, failure
		}
	}
	return objectStore{}, false, nil
}

// read reads an object of kind from whichever store holds it, held to its name as the store reads it.
func (copier *treeCopier) read(name string, kind objectKind) ([]byte, error) {
	store, held, failure := copier.storeOf(name)
	if failure == nil && !held {
		failure = fmt.Errorf("the %s %s isn't in the history", objectKindWords[kind], name)
	}
	if failure != nil {
		return nil, &unreadHistory{failure: failure}
	}
	read, content, failure := store.read(name)
	if failure == nil && read != kind {
		failure = fmt.Errorf("%s is a %s, and a %s was asked for", name, objectKindWords[read], objectKindWords[kind])
	}
	if failure != nil {
		return nil, &unreadHistory{failure: failure}
	}
	return content, nil
}

// readCounted reads the blob of the entry at copiedPath, adding what it takes to the bytes copied and refusing past the
// bound.
func (copier *treeCopier) readCounted(blob string, copiedPath string) ([]byte, error) {
	content, failure := copier.read(blob, objectBlob)
	if failure != nil {
		return nil, failure
	}
	copier.bytes += int64(len(content))
	if copier.bytes > copier.options.bounds.bytes {
		return nil, fmt.Errorf("the tree's files take more than %d bytes, the bound a copy holds, at %s", copier.options.bounds.bytes, copiedPath)
	}
	return content, nil
}

// count counts one entry copied at copiedPath, refusing past the bounds on entries and on a path's bytes.
func (copier *treeCopier) count(copiedPath string) error {
	if len(copiedPath) > copier.options.bounds.pathBytes {
		return fmt.Errorf("the path %s takes %d bytes, past the %d a path may take", copiedPath, len(copiedPath), copier.options.bounds.pathBytes)
	}
	copier.files++
	if copier.files > copier.options.bounds.files {
		return fmt.Errorf("the tree holds more than %d files, the bound a copy holds, at %s", copier.options.bounds.files, copiedPath)
	}
	return nil
}

// fileMode is the mode a file of kind is copied with.
func (copier *treeCopier) fileMode(kind Mode) fs.FileMode {
	switch {
	case copier.options.readOnly && kind == ModeExecutable:
		return 0o555
	case copier.options.readOnly:
		return 0o444
	case kind == ModeExecutable:
		return 0o755
	}
	return 0o644
}

// writeFailed says why a path couldn't be written. Something already there is another path of the tree landing on it
// on a disk that doesn't tell their names apart, the tree's fault; any other failure is the machine's.
func (copier *treeCopier) writeFailed(copiedPath string, failure error) error {
	if errors.Is(failure, fs.ErrExist) {
		return fmt.Errorf("the path %s lands where another path of the tree was copied, on a disk that doesn't tell their names apart", copiedPath)
	}
	return &copyWriteFailed{failure: fmt.Errorf("%s can't be copied: %w", copiedPath, unwrapPath(failure))}
}

// checkCopiedName refuses a name that would reach out of the tree or isn't one part of a path, empty, `.` or `..`,
// rooted or holding a slash or the system's own separator, a name that isn't UTF-8, and `.git` in any case, which git
// itself never checks out.
func checkCopiedName(name string, copiedPath string, prefix string) error {
	switch {
	case name == "":
		return fmt.Errorf("the tree holds an entry with no name under %s", placeOf(prefix))
	case !utf8.ValidString(name):
		return fmt.Errorf("a name under %s isn't UTF-8, so it can't be copied as a path", placeOf(prefix))
	case strings.HasPrefix(name, "/") || filepath.IsAbs(name):
		return fmt.Errorf("the path %q is absolute, and a copy holds every path inside its tree", copiedPath)
	case slices.Contains(strings.Split(name, "/"), ".."):
		return fmt.Errorf("the path %q has a .. part, which would reach out of the tree", copiedPath)
	case name == "." || strings.Contains(name, "/") || strings.ContainsRune(name, filepath.Separator):
		return fmt.Errorf("the path %q holds a name that isn't one part of a path", copiedPath)
	case strings.EqualFold(name, ".git"):
		return fmt.Errorf("the path %q names .git, which git itself never checks out", copiedPath)
	}
	return nil
}

// placeOf is where a path sits, in words: the tree's root, or the path itself.
func placeOf(prefix string) string {
	if prefix == "" {
		return "the tree's root"
	}
	return prefix
}

// joinUnder is name's path under prefix, the tree's root when prefix is empty.
func joinUnder(prefix string, name string) string {
	if prefix == "" {
		return name
	}
	return prefix + "/" + name
}

// submoduleGitDirectories are the git directories where a repository keeps its submodules' own repositories: under
// its modules directory, by each submodule's name, a nested submodule's under its parent's own modules, in name order,
// never through .gitmodules, whose names the candidate wrote. The repository's own git directory is looked under first
// and then its common one, since a linked worktree keeps its submodules under its own. A directory is a git directory
// when it holds an objects directory and a HEAD file, as git's own are. Links are never followed, and a directory that
// can't be listed holds none, so a commit only it holds is refused as one the history doesn't hold, never fetched.
func submoduleGitDirectories(gitDirectory string) []string {
	found := []string{}
	var visit func(directory string, depth int)
	visit = func(directory string, depth int) {
		if depth > submoduleWalkDeepest {
			return
		}
		entries, failure := os.ReadDir(directory)
		if failure != nil {
			return
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			place := filepath.Join(directory, entry.Name())
			if !holdsGitDirectory(place) {
				visit(place, depth+1)
				continue
			}
			found = append(found, place)
			visit(filepath.Join(place, "modules"), depth+1)
		}
	}
	visit(filepath.Join(gitDirectory, "modules"), 0)
	if common := commonDirectoryOf(gitDirectory); filepath.Clean(common) != filepath.Clean(gitDirectory) {
		visit(filepath.Join(common, "modules"), 0)
	}
	return found
}

// holdsGitDirectory says whether directory is a git directory: it holds an objects directory and a HEAD file, read
// without following a link.
func holdsGitDirectory(directory string) bool {
	objects, failure := os.Lstat(filepath.Join(directory, "objects"))
	if failure != nil || !objects.IsDir() {
		return false
	}
	head, failure := os.Lstat(filepath.Join(directory, "HEAD"))
	return failure == nil && head.Mode().IsRegular()
}

// diskFoldsCase says whether the disk holding directory takes two names that differ only in case for one: a probe made
// there under a lowercase name is found under its uppercase one. The probe is removed before it answers.
func diskFoldsCase(directory string) (bool, error) {
	probe := filepath.Join(directory, "case-probe")
	file, failure := os.OpenFile(probe, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if failure != nil {
		return false, fmt.Errorf("the disk the tree is copied onto can't be probed for whether it tells case apart: %w", unwrapPath(failure))
	}
	closed := file.Close()
	_, found := os.Lstat(filepath.Join(directory, "CASE-PROBE"))
	removed := os.Remove(probe)
	if failure := errors.Join(closed, removed); failure != nil {
		return false, fmt.Errorf("the disk the tree is copied onto can't be probed for whether it tells case apart: %w", unwrapPath(failure))
	}
	return found == nil, nil
}

// writeNewFile writes content as a new file at name under root with mode, set on the file itself so the process's umask
// can't narrow it. A file already there is an error rather than written over.
func writeNewFile(root *os.Root, name string, content []byte, mode fs.FileMode) error {
	file, failure := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if failure != nil {
		return failure
	}
	_, written := file.Write(content)
	moded := file.Chmod(mode)
	closed := file.Close()
	return errors.Join(written, moded, closed)
}

// removeCopiedTree removes scratch, which may hold a tree copied read-only, giving each directory under it its write
// permission back first so its entries can be removed. Links are passed, never followed.
func removeCopiedTree(scratch string) error {
	walked := filepath.WalkDir(scratch, func(place string, entry fs.DirEntry, failure error) error {
		if failure != nil || !entry.IsDir() {
			return nil
		}
		return os.Chmod(place, 0o755)
	})
	// The scratch directory is the run's own, made for this run, so removing it removes nothing else.
	return errors.Join(walked, os.RemoveAll(scratch))
}
