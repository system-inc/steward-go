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

// linkHopsMost is how many links resolving one symlink's target may pass through before the target is taken as
// leading outside, as a system call gives up on a loop of links; a target that can't be followed to its end is
// never proven inside.
const linkHopsMost = 40

// answerInScratch answers an InPlace generator on verify in a scratch directory of its own, never touching the tree it
// judges, since running the tool there would write that tree, and even a tree put back afterwards is left changed by a
// run stopped mid-write. The change's tree is copied into a scratch directory from git's objects by the library's one
// copy, the one ChangeTree copies through, held to its bounds and refusing a . or .. part and two paths a disk folding
// case takes for one, but left writable for the tool, reading each object Tree lists once and writing each file once,
// with the files under Owns copied a second time beside it as the change holds them. The tool runs in that tree as its
// root, through the generator's RunTool when it has one, and every tool the Context runs meanwhile runs there too, so a
// RunTool that calls the Context's RunTool never runs in the judged tree. What it leaves under Owns is its answer, held
// against the change's files under Owns, never the disk's, so a working tree that differs from the change reads as no
// drift; what it writes outside Owns is the scratch's own, and is never read.
//
// The change is the commit judged (commitJudged): `STEWARD_CHANGE_COMMIT`, or on a run that judges the base itself
// `STEWARD_BASE_COMMIT`, or the checkout's `HEAD`, read from the run's History; none found, or a history that doesn't
// read whole, is a refusal. A symlink whose target leads outside the scratch tree, directly or
// through another link, fails the generator before the tool runs, so nothing ever follows it out, and so does an owned
// path the change records as anything but a file, since a generator makes only regular files. Each gitlink is copied
// as an empty directory, and the note handed to use, which ends what says the generator failed or drifted, says so,
// unless the generator asks for Submodules: then each is copied at the commit the change pins, from the history's own
// objects, and one the history doesn't hold fails the generator. The scratch is removed whatever happens.
func answerInScratch(stepContext *Context, generator Generator, use func(made Generated, tree string, note string) error) error {
	judged, failure := readChangeHistory(stepContext)
	if failure != nil {
		return failure
	}
	// Opening the history refuses one that holds no objects, in the words every step's refusal of it uses.
	if _, failure := stepContext.History(); failure != nil {
		return failure
	}
	scratch, failure := os.MkdirTemp("", "steward-generator-")
	if failure != nil {
		return fmt.Errorf("steward: a scratch directory for a generator couldn't be made: %w", unwrapPath(failure))
	}
	// The scratch directory is this call's own, made above, so removing it removes nothing else.
	defer os.RemoveAll(scratch)

	tree, change := filepath.Join(scratch, "tree"), filepath.Join(scratch, "change")
	copied, failure := copyChange(judged.gitDirectory, judged.change, tree, change, generator)
	var unread *unreadHistory
	switch {
	case errors.As(failure, &unread):
		return judged.unreadable(unread.failure)
	case failure != nil:
		return generatorFailedFor(stepContext, failure, scratch, "")
	}
	note := copied.note()
	left, failure := runInPlaceTool(stepContext, generator, tree)
	if failure != nil {
		// The tree the tool ran in is the scratch a person would name, so its path is the one said in words.
		return generatorFailedFor(stepContext, failure, tree, note)
	}
	made := Generated{Files: map[string][]byte{}}
	for _, file := range left {
		content, failure := os.ReadFile(filepath.Join(tree, filepath.FromSlash(file)))
		if failure != nil {
			return fmt.Errorf("steward: reading %s, which %s left: %w", file, generator.InPlace.Name, unwrapPath(failure))
		}
		made.Files[file] = content
	}
	if made, failure = withRetiredUnderOwns(change, generator, made); failure != nil {
		return failure
	}
	return use(made, change, note)
}

// changeCopy is what copying a change's tree found worth saying of it.
type changeCopy struct {
	// submodules are the gitlinks copied as empty directories, in the tree's order.
	submodules []string
}

// note is the clause a Failure of the generator ends with when the tree it ran in held a submodule, which was copied
// with nothing in it, empty when there was none.
func (copied changeCopy) note() string {
	switch count := len(copied.submodules); {
	case count == 0:
		return ""
	case count == 1:
		return fmt.Sprintf("the tree it ran in was copied from the change without submodule content, so %s was an empty directory", copied.submodules[0])
	case count <= 3:
		return fmt.Sprintf("the tree it ran in was copied from the change without submodule content, so %s were empty directories", strings.Join(copied.submodules, ", "))
	default:
		return fmt.Sprintf("the tree it ran in was copied from the change without submodule content, so its %d submodules, %s among them, were empty directories", count, copied.submodules[0])
	}
}

// noted is a note as the end of a Failure's message, after a semicolon, or nothing for no note.
func noted(note string) string {
	if note == "" {
		return ""
	}
	return "; " + note
}

// copyChange copies the tree commit records into tree through copyTree, the library's one copy, with the files it
// records under the generator's Owns copied into change too, for the comparison once the tool has run. The tree
// stays writable, since the tool writes in it, and each gitlink is an empty directory, or for a generator that asks
// for Submodules the tree of the commit it pins. Each link copied is then
// followed through the copied tree as the system would, and one that leads outside it is an error, so the tool, which
// runs only once this answers and reads the tree through no handle rooted at it, never meets one. An owned path the
// change records as anything but a file is an error too, since a generator makes only regular files. A read of the
// history that fails answers an unreadHistory.
func copyChange(gitDirectory string, commit string, tree string, change string, generator Generator) (changeCopy, error) {
	var copied changeCopy
	if failure := os.Mkdir(change, 0o755); failure != nil {
		return copied, fmt.Errorf("making the scratch tree: %w", unwrapPath(failure))
	}
	changeRoot, failure := os.OpenRoot(change)
	if failure != nil {
		return copied, fmt.Errorf("opening the scratch tree: %w", unwrapPath(failure))
	}
	defer changeRoot.Close()
	besideOwned := func(entry TreeEntry, content []byte) error {
		if !slices.ContainsFunc(generator.Owns, func(owned string) bool { return isUnder(entry.Path, owned) }) {
			return nil
		}
		switch entry.Mode {
		case ModeGitlink, ModeSymlink:
			return fmt.Errorf("the change records %s, under what the generator owns, as a %s, and a generator makes only regular files", entry.Path, strings.ToLower(string(entry.Mode)))
		case ModeRegular, ModeExecutable:
			// The change's side holds no link, only these files and the directories they need, so making those
			// directories follows nothing.
			beside := filepath.FromSlash(entry.Path)
			if failure := changeRoot.MkdirAll(filepath.Dir(beside), 0o755); failure != nil {
				return fmt.Errorf("copying the change's %s: %w", entry.Path, unwrapPath(failure))
			}
			mode := fs.FileMode(0o644)
			if entry.Mode == ModeExecutable {
				mode = 0o755
			}
			if failure := writeNewFile(changeRoot, beside, content, mode); failure != nil {
				return fmt.Errorf("copying the change's %s: %w", entry.Path, unwrapPath(failure))
			}
		}
		return nil
	}
	copiedFromCommit, failure := copyTree(gitDirectory, commit, tree, treeCopyOptions{bounds: copiedTreeBounds, submodules: generator.Submodules, each: besideOwned})
	if failure != nil {
		return copied, failure
	}
	copied.submodules = copiedFromCommit.emptySubmodules
	for _, link := range copiedFromCommit.links {
		if linkLeavesTree(tree, link.path) {
			return copied, fmt.Errorf("the change's symlink %s leads outside its tree, to %q, so no tree was copied for %s to run in", link.path, link.target, generator.InPlace.Name)
		}
	}
	return copied, nil
}

// linkLeavesTree says whether the symlink at link, relative to root with forward slashes, leads outside root when
// followed as the system follows it: its target read from its own directory, each name in turn, each link met on
// the way followed in its place, and each .. taking the name before it away. The copied tree is asked about each name
// rather than the names compared, so a link met under a name spelled in another case, on a file system that folds
// them, is followed as the system would follow it. An absolute target leads outside, as does one that can't be read
// or that passes through more than linkHopsMost links. A name that isn't there is passed as a name, since nothing
// can be followed through it.
func linkLeavesTree(root string, link string) bool {
	target, failure := os.Readlink(filepath.Join(root, filepath.FromSlash(link)))
	if failure != nil || isAbsoluteTarget(target) {
		return true
	}
	pending := append(strings.Split(path.Dir(link), "/"), strings.Split(target, "/")...)
	var reached []string
	for hops := 0; len(pending) > 0; {
		name := pending[0]
		pending = pending[1:]
		switch name {
		case "", ".":
			continue
		case "..":
			if len(reached) == 0 {
				return true
			}
			reached = reached[:len(reached)-1]
			continue
		}
		reached = append(reached, name)
		place := filepath.Join(root, filepath.Join(reached...))
		information, failure := os.Lstat(place)
		if failure != nil || information.Mode()&fs.ModeSymlink == 0 {
			continue
		}
		hops++
		next, failure := os.Readlink(place)
		if hops > linkHopsMost || failure != nil || isAbsoluteTarget(next) {
			return true
		}
		reached = reached[:len(reached)-1]
		pending = append(strings.Split(next, "/"), pending...)
	}
	return false
}

// isAbsoluteTarget says whether a link's target starts from a root rather than from the link's own directory, or
// can't be read name by name at all, as a target holding the system's own separator, where that isn't a slash, can't.
func isAbsoluteTarget(target string) bool {
	return strings.HasPrefix(target, "/") || filepath.IsAbs(target) || (filepath.Separator != '/' && strings.ContainsRune(target, filepath.Separator))
}
