package steward

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// The bounds a laid tree is held to (libraries/nexus/source/steward/contract/Commands.md, Inputs, Where a candidate
// is laid, the third wall), so a candidate can't make a lay take the machine's disk or its time. A lay past any of
// them is refused, naming the bound.
const (
	// LaidTreeFilesMost is how many files, links and submodule pins a laid tree may hold, its directories aside.
	LaidTreeFilesMost = 200_000
	// LaidTreeBytesMost is how many bytes the files and links of a laid tree may hold in all, 8 GiB.
	LaidTreeBytesMost = 8 << 30
	// LaidTreePathBytesMost is how long a laid path may be, in bytes, from the tree's root.
	LaidTreePathBytesMost = 4096
	// LaidTreeDepthMost is how many directories deep a laid path may sit.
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

// treeLayOptions say how layTree lays a tree beyond what every lay does.
type treeLayOptions struct {
	bounds layBounds
	// readOnly leaves no file or directory of the tree writable once it is laid: files 0444, or 0555 when the tree
	// records them executable, and directories 0555.
	readOnly bool
	// gitDirectory, when set, is the laid repository's git directory, and each gitlink is laid with its commit's tree,
	// read from the submodule's git directory beneath it, where git keeps it by its name. Empty, each gitlink is laid
	// as an empty directory, as git's own checkout leaves a submodule it wasn't asked to fill.
	gitDirectory string
	// each, when set, is told of every entry once it is laid, with its path in the laid tree and a file's or a link's
	// bytes, for a caller that lays more beside it or refuses what it can't use.
	each func(entry TreeEntry, laidPath string, content []byte) error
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

// treeLay is one lay under way: the handle every write goes through, and what it has laid so far.
type treeLay struct {
	root    *os.Root
	options treeLayOptions
	laid    laidTree
	files   int64
	bytes   int64
	// folded maps each path laid, folded to one case, to the path as laid, so two that a disk folding case takes for
	// one are named together.
	folded      map[string]string
	directories []string
}

// layTree lays the tree commit records into directory, which it makes, as History's doc says to lay a commit, behind
// the walls of Where a candidate is laid: only what Tree lists is laid, and nothing of the disk's; every write goes
// through a handle rooted at directory, so nothing is written outside it; a directory is made, a file written once
// with its blob's bytes, and a symlink made last, once every file and directory is there, so laying follows no link.
// A path with a `.` or `..` part or an absolute one is refused, naming it; so are two paths that differ only in case
// on a disk that doesn't tell them apart, naming both; so is a lay past its bounds, naming the bound; and, laying
// submodules, so is a gitlink whose commit its submodule's git directory doesn't hold, naming the submodule and the
// commit, since nothing is fetched. A read of the history that fails answers an unreadHistory.
func layTree(read *History, commit string, directory string, options treeLayOptions) (laidTree, error) {
	if failure := os.Mkdir(directory, 0o755); failure != nil {
		return laidTree{}, fmt.Errorf("making the tree's directory: %w", unwrapPath(failure))
	}
	root, failure := os.OpenRoot(directory)
	if failure != nil {
		return laidTree{}, fmt.Errorf("opening the tree's directory: %w", unwrapPath(failure))
	}
	defer root.Close()
	lay := &treeLay{root: root, options: options, laid: laidTree{links: []laidLink{}, emptySubmodules: []string{}}, folded: map[string]string{}}
	if failure := lay.layCommit(read, commit, "", options.gitDirectory); failure != nil {
		return laidTree{}, failure
	}
	for _, link := range lay.laid.links {
		if failure := root.Symlink(link.target, filepath.FromSlash(link.path)); failure != nil {
			return laidTree{}, lay.layingFailed(link.path, failure)
		}
	}
	if options.readOnly {
		// Each directory's write permission goes last, deepest first, once nothing more is laid in it.
		for _, laidDirectory := range slices.Backward(lay.directories) {
			if failure := root.Chmod(filepath.FromSlash(laidDirectory), 0o555); failure != nil {
				return laidTree{}, lay.layingFailed(laidDirectory, failure)
			}
		}
		if failure := os.Chmod(directory, 0o555); failure != nil {
			return laidTree{}, fmt.Errorf("leaving the tree read-only: %w", unwrapPath(failure))
		}
	}
	return lay.laid, nil
}

// layCommit lays the tree commit records under prefix, the path of the submodule it is the commit of, or empty for
// the tree's own commit. gitDirectory is its repository's git directory when submodules are laid.
func (lay *treeLay) layCommit(read *History, commit string, prefix string, gitDirectory string) error {
	entries, _, failure := read.Tree(commit, "")
	if failure != nil {
		return &unreadHistory{failure: failure}
	}
	// submoduleNames are the names .gitmodules gives each gitlink's path, read once the first gitlink is met.
	var submoduleNames map[string]string
	for _, entry := range entries {
		laidPath := entry.Path
		if prefix != "" {
			laidPath = prefix + "/" + entry.Path
		}
		if failure := lay.admit(laidPath, entry.Mode); failure != nil {
			return failure
		}
		name := filepath.FromSlash(laidPath)
		var content []byte
		switch entry.Mode {
		case ModeDirectory:
			if failure := lay.root.Mkdir(name, 0o755); failure != nil {
				return lay.layingFailed(laidPath, failure)
			}
			lay.directories = append(lay.directories, laidPath)
		case ModeGitlink:
			if failure := lay.root.Mkdir(name, 0o755); failure != nil {
				return lay.layingFailed(laidPath, failure)
			}
			lay.directories = append(lay.directories, laidPath)
			if gitDirectory == "" {
				lay.laid.emptySubmodules = append(lay.laid.emptySubmodules, laidPath)
				break
			}
			if submoduleNames == nil {
				if submoduleNames, failure = readSubmoduleNames(read, commit); failure != nil {
					return failure
				}
			}
			if failure := lay.laySubmodule(entry, laidPath, submoduleNames[entry.Path], gitDirectory); failure != nil {
				return failure
			}
		case ModeSymlink, ModeRegular, ModeExecutable:
			if content, failure = read.Blob(entry.Object); failure != nil {
				return &unreadHistory{failure: failure}
			}
			lay.bytes += int64(len(content))
			if lay.bytes > lay.options.bounds.bytes {
				return fmt.Errorf("the tree holds more than %d bytes, past the bound a lay holds, by %s", lay.options.bounds.bytes, laidPath)
			}
			if entry.Mode == ModeSymlink {
				lay.laid.links = append(lay.laid.links, laidLink{path: laidPath, target: string(content)})
				break
			}
			if failure := layFile(lay.root, name, content, lay.fileMode(entry.Mode)); failure != nil {
				return lay.layingFailed(laidPath, failure)
			}
		}
		if lay.options.each != nil {
			if failure := lay.options.each(entry, laidPath, content); failure != nil {
				return failure
			}
		}
	}
	return nil
}

// admit holds one path to the walls before it is laid: no `.` or `..` part and no root, the bounds on its length,
// its depth and the number of files, and no other path laid that differs from it only in case.
func (lay *treeLay) admit(laidPath string, mode Mode) error {
	if !isLaidPath(laidPath) {
		return fmt.Errorf("the tree records the path %q, which holds a . or .. part or starts from a root, so the tree can't be laid", laidPath)
	}
	if len(laidPath) > lay.options.bounds.pathBytes {
		return fmt.Errorf("the tree records a path of %d bytes, past the %d a lay holds: %s", len(laidPath), lay.options.bounds.pathBytes, laidPath)
	}
	if depth := strings.Count(laidPath, "/"); depth > lay.options.bounds.depth {
		return fmt.Errorf("the tree records a path %d directories deep, past the %d a lay holds: %s", depth, lay.options.bounds.depth, laidPath)
	}
	if mode != ModeDirectory {
		lay.files++
		if lay.files > lay.options.bounds.files {
			return fmt.Errorf("the tree holds more than %d files, past the bound a lay holds, by %s", lay.options.bounds.files, laidPath)
		}
	}
	key := strings.ToLower(laidPath)
	if _, seen := lay.folded[key]; !seen {
		lay.folded[key] = laidPath
	}
	return nil
}

// fileMode is the mode a file the tree records as mode is laid with.
func (lay *treeLay) fileMode(mode Mode) fs.FileMode {
	switch {
	case lay.options.readOnly && mode == ModeExecutable:
		return 0o555
	case lay.options.readOnly:
		return 0o444
	case mode == ModeExecutable:
		return 0o755
	}
	return 0o644
}

// laySubmodule lays the tree of the commit a gitlink pins, from the submodule's git directory beneath gitDirectory,
// where git keeps it by name, the name .gitmodules gives it. A gitlink .gitmodules names no submodule for, a name git
// refuses, and a commit that git directory doesn't hold are each refused, naming the submodule, since nothing is
// fetched.
func (lay *treeLay) laySubmodule(entry TreeEntry, laidPath string, name string, gitDirectory string) error {
	if name == "" {
		return fmt.Errorf("the tree pins the submodule %s at %s, and its .gitmodules names no submodule there, so there is no history to lay it from", laidPath, entry.Object)
	}
	if !isSubmoduleName(name) {
		return fmt.Errorf("the submodule %s is named %q, which git refuses, since its git directory would leave its parent's", laidPath, name)
	}
	submoduleDirectory := filepath.Join(gitDirectory, "modules", filepath.FromSlash(name))
	submodule, failure := openGitDirectory(submoduleDirectory)
	if failure == nil {
		_, failure = submodule.store.readCommit(entry.Object)
	}
	if failure != nil {
		return fmt.Errorf("the submodule %s is pinned at %s, which the history doesn't hold, so it isn't laid, and nothing is fetched: %w", laidPath, entry.Object, failure)
	}
	return lay.layCommit(submodule, entry.Object, laidPath, submoduleDirectory)
}

// readSubmoduleNames reads the name .gitmodules gives each submodule's path at commit, none when it holds none.
func readSubmoduleNames(read *History, commit string) (map[string]string, error) {
	names := map[string]string{}
	file, found, failure := read.File(commit, gitModulesPath)
	if failure != nil {
		return nil, &unreadHistory{failure: failure}
	}
	if !found || (file.Mode != ModeRegular && file.Mode != ModeExecutable) {
		return names, nil
	}
	submodules, failure := readSubmodules(file.Content)
	if failure != nil {
		return nil, fmt.Errorf("the tree's %s doesn't read as git reads it: %w", gitModulesPath, failure)
	}
	for _, submodule := range submodules {
		names[submodule.path] = submodule.name
	}
	return names, nil
}

// layingFailed says why a path couldn't be laid. A path already there is one a disk folding case took for another
// laid before it, and both are named.
func (lay *treeLay) layingFailed(laidPath string, failure error) error {
	if errors.Is(failure, fs.ErrExist) {
		if earlier, seen := lay.folded[strings.ToLower(laidPath)]; seen && earlier != laidPath {
			return fmt.Errorf("the tree records %s and %s, which differ only in case, and this disk doesn't tell them apart, so the tree can't be laid", earlier, laidPath)
		}
		return fmt.Errorf("the tree's %s couldn't be laid, since another of its paths is already there, as two names that differ only in case are on a disk that doesn't tell them apart", laidPath)
	}
	return fmt.Errorf("laying the tree's %s: %w", laidPath, unwrapPath(failure))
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

// isLaidPath says whether a path may be laid: slash-separated names from the tree's root, none empty, . or .., and
// none holding the system's own separator where that isn't a slash, so no name reads as a root or a step out.
func isLaidPath(laidPath string) bool {
	if laidPath == "" || path.IsAbs(laidPath) || filepath.IsAbs(filepath.FromSlash(laidPath)) {
		return false
	}
	for name := range strings.SplitSeq(laidPath, "/") {
		if name == "" || name == "." || name == ".." || (filepath.Separator != '/' && strings.ContainsRune(name, filepath.Separator)) {
			return false
		}
	}
	return true
}

// removeLaidTree removes scratch, which holds a tree laid read-only, giving each directory under it its write
// permission back first so its entries can be removed. Links are passed, never followed.
func removeLaidTree(scratch string) error {
	walked := filepath.WalkDir(scratch, func(place string, entry fs.DirEntry, failure error) error {
		if failure != nil || !entry.IsDir() {
			return nil
		}
		return os.Chmod(place, 0o755)
	})
	// The scratch directory is the run's own, made for this lay, so removing it removes nothing else.
	return errors.Join(walked, os.RemoveAll(scratch))
}
