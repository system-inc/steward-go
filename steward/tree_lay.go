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

// The bounds a laid tree is held to (libraries/nexus/source/steward/contract/Commands.md, Inputs, Where a candidate
// is laid, the third wall), so a candidate can't make a lay take the machine's disk or its time. A lay past any of
// them is refused, naming the bound. They count as nexus's lay counts them.
const (
	// LaidTreeFilesMost is how many entries a laid tree may hold, a file, a link, a directory and a submodule each
	// counting one.
	LaidTreeFilesMost = 200_000
	// LaidTreeBytesMost is how many bytes the files' contents and the links' targets of a laid tree may take in all,
	// 8 GiB.
	LaidTreeBytesMost = 8 << 30
	// LaidTreePathBytesMost is how many bytes a laid path may take, from the tree's root.
	LaidTreePathBytesMost = 4096
	// LaidTreeDepthMost is how many directories deep a laid directory may sit, one for each at the tree's root.
	LaidTreeDepthMost = 128
)

// layBounds are the bounds one lay is held to: the library's own, or a test's smaller ones.
type layBounds struct {
	files     int64
	bytes     int64
	pathBytes int
	depth     int
}

// laidTreeBounds are the library's bounds, which every lay outside a test is held to.
var laidTreeBounds = layBounds{files: LaidTreeFilesMost, bytes: LaidTreeBytesMost, pathBytes: LaidTreePathBytesMost, depth: LaidTreeDepthMost}

// The modes a tree's entry may hold, as git writes them: a file, a file its group could write, which git once wrote
// and reads as a plain file, an executable, a link, a directory and a submodule's gitlink. Any other is one git never
// writes, and is refused rather than read as the nearest kind.
const (
	laidFileMode          = "100644"
	laidGroupWritableMode = "100664"
	laidExecutableMode    = "100755"
	laidLinkMode          = "120000"
)

// submoduleWalkDeepest bounds how deep the look for submodules' repositories goes under a modules directory. A
// submodule named with slashes nests a directory a part, and no history nests anywhere near this deep.
const submoduleWalkDeepest = 64

// treeLayOptions say how layTree lays a tree beyond what every lay does.
type treeLayOptions struct {
	bounds layBounds
	// readOnly leaves no file or directory of the tree writable once it is laid: files 0444, or 0555 when the tree
	// records them executable, and directories 0555.
	readOnly bool
	// submodules lays each gitlink with its commit's tree, read from the history's own store or from the repositories
	// under its modules directory, where git keeps a submodule's objects. Without it, each gitlink is laid as an empty
	// directory, as git's own checkout leaves a submodule it wasn't asked to fill.
	submodules bool
	// each, when set, is told of every entry once it is laid, with a file's or a link's bytes, for a caller that lays
	// more beside it or refuses what it can't use.
	each func(entry TreeEntry, content []byte) error
}

// laidTree is what laying a tree found worth saying of it.
type laidTree struct {
	// links are the symlinks laid, each with its target, in the tree's order.
	links []laidLink
	// emptySubmodules are the gitlinks laid as empty directories, in the tree's order.
	emptySubmodules []string
}

type laidLink struct {
	path   string
	target string
}

// layWriteFailed is a write the machine couldn't make while laying a tree: no fault of the tree's, so a run that
// asked for it is held for later rather than refused.
type layWriteFailed struct {
	failure error
}

func (failed *layWriteFailed) Error() string {
	return failed.failure.Error()
}

// unreadHistory is a read of the history that failed while a tree was laid, the history the runner handed rather
// than the tree, so a generator judged in scratch answers it as a refusal rather than as a failure of its own.
type unreadHistory struct {
	failure error
}

func (unread *unreadHistory) Error() string {
	return unread.failure.Error()
}

// treeLay is one lay under way: the handle every write goes through, the stores its objects are read from, and what
// it has laid so far.
type treeLay struct {
	root      *os.Root
	options   treeLayOptions
	own       objectStore
	foldsCase bool
	// gitDirectory is the history's git directory, under whose modules the submodules' stores are found, and
	// submoduleStores those stores, found on the first object the history's own store doesn't hold.
	gitDirectory    string
	submoduleStores []objectStore
	laid            laidTree
	files           int64
	bytes           int64
	directories     []string
}

// layTree lays the tree commit records into directory, which it makes, from the objects of the git directory, with no
// git on the machine and no network, behind the walls of Where a candidate is laid. Every write goes through a handle
// rooted at directory, so nothing is written outside it; a file is written once with its blob's bytes, and a link is
// made last, as a link, once every file and directory is there, so laying follows none. Each object is held to its
// name as it is read, whichever store answers.
//
// It refuses, naming the path or the bound, a name that would reach out of the tree or isn't one part of a path (empty,
// `.`, `..`, rooted, holding a slash), `.git`, a name that isn't UTF-8, a mode git never writes, two names in one
// directory that differ only in case on a disk that folds case, a link whose target isn't a path, a lay past any of
// its bounds, counted as it is laid so a tree naming one subtree many times is refused at the bound rather than walked
// whole, and, laying submodules, a gitlink whose commit the history doesn't hold, since nothing is fetched. A tree that
// names one entry twice is refused as it is read. A read of the history that fails answers an unreadHistory, and a
// write the machine can't make a layWriteFailed.
func layTree(gitDirectory string, commit string, directory string, options treeLayOptions) (laidTree, error) {
	lay := &treeLay{
		options:      options,
		own:          newObjectStore(gitDirectory),
		gitDirectory: gitDirectory,
		laid:         laidTree{links: []laidLink{}, emptySubmodules: []string{}},
	}
	committed, failure := lay.own.readCommit(commit)
	if failure != nil {
		return laidTree{}, &unreadHistory{failure: failure}
	}
	if failure := os.Mkdir(directory, 0o755); failure != nil {
		return laidTree{}, &layWriteFailed{failure: fmt.Errorf("the tree's directory can't be made: %w", unwrapPath(failure))}
	}
	if lay.foldsCase, failure = diskFoldsCase(directory); failure != nil {
		return laidTree{}, &layWriteFailed{failure: failure}
	}
	if lay.root, failure = os.OpenRoot(directory); failure != nil {
		return laidTree{}, &layWriteFailed{failure: fmt.Errorf("the tree's directory can't be opened: %w", unwrapPath(failure))}
	}
	defer lay.root.Close()
	if failure := lay.layTreeObject(committed.tree, "", 0); failure != nil {
		return laidTree{}, failure
	}
	for _, link := range lay.laid.links {
		if failure := lay.root.Symlink(link.target, filepath.FromSlash(link.path)); failure != nil {
			return laidTree{}, lay.writeFailed(link.path, failure)
		}
	}
	if options.readOnly {
		// The modes leave nothing writable to the run's accounts, the way the contract's first wall says. The run's own
		// account owns what it laid, so code it runs could give a mode back; a second account, which owns the tree and
		// runs nothing of the candidate's, is what makes the wall absolute, and is the runner's to bring (#dwnp5t8). Each
		// directory's write permission goes last, deepest first, once nothing more is laid in it.
		for _, laidDirectory := range slices.Backward(lay.directories) {
			if failure := lay.root.Chmod(filepath.FromSlash(laidDirectory), 0o555); failure != nil {
				return laidTree{}, lay.writeFailed(laidDirectory, failure)
			}
		}
		if failure := os.Chmod(directory, 0o555); failure != nil {
			return laidTree{}, &layWriteFailed{failure: fmt.Errorf("the tree can't be left read-only: %w", unwrapPath(failure))}
		}
	}
	return lay.laid, nil
}

// layTreeObject lays the entries of the tree object named under prefix, empty for the tree's root, which sits depth
// directories deep.
func (lay *treeLay) layTreeObject(tree string, prefix string, depth int) error {
	content, failure := lay.read(tree, objectTree)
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
		laidPath := entry.name
		if prefix != "" {
			laidPath = prefix + "/" + entry.name
		}
		if failure := checkLaidName(entry.name, laidPath, prefix); failure != nil {
			return failure
		}
		if lay.foldsCase {
			key := strings.ToLower(entry.name)
			if twin, seen := folded[key]; seen {
				return fmt.Errorf("the tree records %s and %s, which differ only in case, and the disk the tree is laid on doesn't tell them apart", joinUnder(prefix, twin), laidPath)
			}
			folded[key] = entry.name
		}
		if failure := lay.count(laidPath); failure != nil {
			return failure
		}
		if failure := lay.layEntry(entry, laidPath, depth); failure != nil {
			return failure
		}
	}
	return nil
}

// layEntry lays one entry of a tree at laidPath, in a directory depth directories deep.
func (lay *treeLay) layEntry(entry gitTreeEntry, laidPath string, depth int) error {
	name := filepath.FromSlash(laidPath)
	told := TreeEntry{Path: laidPath, Object: entry.object}
	var content []byte
	var failure error
	switch entry.mode {
	case treeMode, gitlinkMode:
		if depth+1 > lay.options.bounds.depth {
			return fmt.Errorf("the directory %s is %d directories deep, past the %d a lay holds", laidPath, depth+1, lay.options.bounds.depth)
		}
		if failure := lay.root.Mkdir(name, 0o755); failure != nil {
			return lay.writeFailed(laidPath, failure)
		}
		lay.directories = append(lay.directories, laidPath)
		told.Mode = ModeDirectory
		if entry.mode == gitlinkMode {
			told.Mode = ModeGitlink
			subtree, failure := lay.submoduleTree(entry, laidPath)
			if failure != nil || subtree == "" {
				return failure
			}
			if failure := lay.layTreeObject(subtree, laidPath, depth+1); failure != nil {
				return failure
			}
			break
		}
		if failure := lay.layTreeObject(entry.object, laidPath, depth+1); failure != nil {
			return failure
		}
	case laidLinkMode:
		told.Mode = ModeSymlink
		if content, failure = lay.readCounted(entry.object, laidPath); failure != nil {
			return failure
		}
		if target := string(content); target == "" || !utf8.ValidString(target) || strings.ContainsRune(target, 0) {
			return fmt.Errorf("the link %s points at a target that isn't a path", laidPath)
		}
		lay.laid.links = append(lay.laid.links, laidLink{path: laidPath, target: string(content)})
	case laidFileMode, laidGroupWritableMode, laidExecutableMode:
		told.Mode = ModeRegular
		if entry.mode == laidExecutableMode {
			told.Mode = ModeExecutable
		}
		if content, failure = lay.readCounted(entry.object, laidPath); failure != nil {
			return failure
		}
		if failure := layFile(lay.root, name, content, lay.fileMode(told.Mode)); failure != nil {
			return lay.writeFailed(laidPath, failure)
		}
	default:
		return fmt.Errorf("the path %s has the mode %s, which git never writes", laidPath, entry.mode)
	}
	if lay.options.each != nil {
		return lay.options.each(told, content)
	}
	return nil
}

// submoduleTree is the tree of the commit a gitlink pins, laying submodules, or empty when the gitlink is laid as an
// empty directory. A commit no store of the history holds is refused, naming the submodule, since nothing is fetched.
func (lay *treeLay) submoduleTree(entry gitTreeEntry, laidPath string) (string, error) {
	if !lay.options.submodules {
		lay.laid.emptySubmodules = append(lay.laid.emptySubmodules, laidPath)
		return "", nil
	}
	store, held, failure := lay.storeOf(entry.object)
	if failure != nil {
		return "", failure
	}
	if !held {
		return "", fmt.Errorf("the submodule %s pins the commit %s, which the history doesn't hold, and a lay never fetches it", laidPath, entry.object)
	}
	committed, failure := store.readCommit(entry.object)
	if failure != nil {
		return "", &unreadHistory{failure: failure}
	}
	return committed.tree, nil
}

// storeOf is the store that holds an object: the history's own first, then each submodule's repository under its
// modules directory, found on the first object the history's own store doesn't hold.
func (lay *treeLay) storeOf(name string) (objectStore, bool, error) {
	held, failure := lay.own.holds(name)
	if failure != nil || held {
		return lay.own, held, failure
	}
	if !lay.options.submodules {
		return objectStore{}, false, nil
	}
	if lay.submoduleStores == nil {
		lay.submoduleStores = []objectStore{}
		for _, gitDirectory := range submoduleGitDirectories(lay.gitDirectory) {
			lay.submoduleStores = append(lay.submoduleStores, newObjectStore(gitDirectory))
		}
	}
	for _, store := range lay.submoduleStores {
		held, failure := store.holds(name)
		if failure != nil || held {
			return store, held, failure
		}
	}
	return objectStore{}, false, nil
}

// read reads an object of kind from whichever store holds it, held to its name as the store reads it.
func (lay *treeLay) read(name string, kind objectKind) ([]byte, error) {
	store, held, failure := lay.storeOf(name)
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

// readCounted reads the blob of the entry at laidPath, adding what it takes to the bytes laid and refusing past the
// bound.
func (lay *treeLay) readCounted(blob string, laidPath string) ([]byte, error) {
	content, failure := lay.read(blob, objectBlob)
	if failure != nil {
		return nil, failure
	}
	lay.bytes += int64(len(content))
	if lay.bytes > lay.options.bounds.bytes {
		return nil, fmt.Errorf("the tree's files take more than %d bytes, the bound a lay holds, at %s", lay.options.bounds.bytes, laidPath)
	}
	return content, nil
}

// count counts one entry laid at laidPath, refusing past the bounds on entries and on a path's bytes.
func (lay *treeLay) count(laidPath string) error {
	if len(laidPath) > lay.options.bounds.pathBytes {
		return fmt.Errorf("the path %s takes %d bytes, past the %d a path may take", laidPath, len(laidPath), lay.options.bounds.pathBytes)
	}
	lay.files++
	if lay.files > lay.options.bounds.files {
		return fmt.Errorf("the tree holds more than %d files, the bound a lay holds, at %s", lay.options.bounds.files, laidPath)
	}
	return nil
}

// fileMode is the mode a file of kind is laid with.
func (lay *treeLay) fileMode(kind Mode) fs.FileMode {
	switch {
	case lay.options.readOnly && kind == ModeExecutable:
		return 0o555
	case lay.options.readOnly:
		return 0o444
	case kind == ModeExecutable:
		return 0o755
	}
	return 0o644
}

// writeFailed says why a path couldn't be written. Something already there is another path of the tree landing on it
// on a disk that doesn't tell their names apart, the tree's fault; any other failure is the machine's.
func (lay *treeLay) writeFailed(laidPath string, failure error) error {
	if errors.Is(failure, fs.ErrExist) {
		return fmt.Errorf("the path %s lands where another path of the tree was laid, on a disk that doesn't tell their names apart", laidPath)
	}
	return &layWriteFailed{failure: fmt.Errorf("%s can't be laid: %w", laidPath, unwrapPath(failure))}
}

// checkLaidName refuses a name that would reach out of the tree or isn't one part of a path, empty, `.` or `..`,
// rooted or holding a slash or the system's own separator, a name that isn't UTF-8, and `.git` in any case, which git
// itself never checks out.
func checkLaidName(name string, laidPath string, prefix string) error {
	switch {
	case name == "":
		return fmt.Errorf("the tree holds an entry with no name under %s", placeOf(prefix))
	case !utf8.ValidString(name):
		return fmt.Errorf("a name under %s isn't UTF-8, so it can't be laid as a path", placeOf(prefix))
	case strings.HasPrefix(name, "/") || filepath.IsAbs(name):
		return fmt.Errorf("the path %q is absolute, and a lay holds every path inside its tree", laidPath)
	case slices.Contains(strings.Split(name, "/"), ".."):
		return fmt.Errorf("the path %q has a .. part, which would reach out of the tree", laidPath)
	case name == "." || strings.Contains(name, "/") || strings.ContainsRune(name, filepath.Separator):
		return fmt.Errorf("the path %q holds a name that isn't one part of a path", laidPath)
	case strings.EqualFold(name, ".git"):
		return fmt.Errorf("the path %q names .git, which git itself never checks out", laidPath)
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
		return false, fmt.Errorf("the disk the tree is laid on can't be probed for whether it tells case apart: %w", unwrapPath(failure))
	}
	closed := file.Close()
	_, found := os.Lstat(filepath.Join(directory, "CASE-PROBE"))
	removed := os.Remove(probe)
	if failure := errors.Join(closed, removed); failure != nil {
		return false, fmt.Errorf("the disk the tree is laid on can't be probed for whether it tells case apart: %w", unwrapPath(failure))
	}
	return found == nil, nil
}

// layFile writes content as a new file at name under root with mode, set on the file itself so the process's umask
// can't narrow it. A file already there is an error rather than written over.
func layFile(root *os.Root, name string, content []byte, mode fs.FileMode) error {
	file, failure := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if failure != nil {
		return failure
	}
	_, written := file.Write(content)
	moded := file.Chmod(mode)
	closed := file.Close()
	return errors.Join(written, moded, closed)
}

// removeLaidTree removes scratch, which may hold a tree laid read-only, giving each directory under it its write
// permission back first so its entries can be removed. Links are passed, never followed.
func removeLaidTree(scratch string) error {
	walked := filepath.WalkDir(scratch, func(place string, entry fs.DirEntry, failure error) error {
		if failure != nil || !entry.IsDir() {
			return nil
		}
		return os.Chmod(place, 0o755)
	})
	// The scratch directory is the run's own, made for this run, so removing it removes nothing else.
	return errors.Join(walked, os.RemoveAll(scratch))
}
