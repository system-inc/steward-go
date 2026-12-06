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

// judgeInScratch judges an InPlace generator with no Check in a scratch directory of its own, never touching the
// tree it judges, as CheckGenerators says: the candidate's tree is copied there, the tool runs in it, and what it
// leaves under Owns is compared against the candidate's files under Owns, copied beside it before the tool ran. It
// answers whether the generator failed, with its Failure recorded, and an error only for what stops the step.
func judgeInScratch(stepContext *Context, generator Generator) (bool, error) {
	judged, failure := readCandidateHistory(stepContext)
	if failure != nil {
		return false, failure
	}
	// Opening the history refuses one that holds no objects, in the words every step's refusal of it uses.
	if _, failure := stepContext.History(); failure != nil {
		return false, failure
	}
	scratch, failure := os.MkdirTemp("", "steward-generator-")
	if failure != nil {
		return false, fmt.Errorf("steward: a scratch directory for the generator %s couldn't be made: %w", generator.Name, unwrapPath(failure))
	}
	// The scratch directory is this call's own, made above, so removing it removes nothing else.
	defer os.RemoveAll(scratch)

	tree, candidate := filepath.Join(scratch, "tree"), filepath.Join(scratch, "candidate")
	copied, failure := copyCandidate(judged.gitDirectory, judged.candidate, tree, candidate, generator)
	var unread *unreadHistory
	switch {
	case errors.As(failure, &unread):
		return false, judged.unreadable(unread.failure)
	case failure != nil:
		return generatorFailed(stepContext, generator, scratch, failure, "")
	}
	note := copied.note()
	made, failure := runInPlaceTool(stepContext, generator, tree)
	if failure != nil {
		// The tree the tool ran in is the scratch a person would name, so its path is the one said in words.
		return generatorFailed(stepContext, generator, tree, failure, note)
	}
	return compareGenerated(stepContext, generator, tree, made, candidate, note)
}

// candidateCopy is what copying a candidate's tree found worth saying of it.
type candidateCopy struct {
	// submodules are the gitlinks copied as empty directories, in the tree's order.
	submodules []string
}

// note is the clause a Failure of the generator ends with when the tree it ran in held a submodule, which was copied
// with nothing in it, empty when there was none.
func (copied candidateCopy) note() string {
	switch count := len(copied.submodules); {
	case count == 0:
		return ""
	case count == 1:
		return fmt.Sprintf("the tree it ran in was copied from the candidate without submodule content, so %s was an empty directory", copied.submodules[0])
	case count <= 3:
		return fmt.Sprintf("the tree it ran in was copied from the candidate without submodule content, so %s were empty directories", strings.Join(copied.submodules, ", "))
	default:
		return fmt.Sprintf("the tree it ran in was copied from the candidate without submodule content, so its %d submodules, %s among them, were empty directories", count, copied.submodules[0])
	}
}

// noted is a note as the end of a Failure's message, after a semicolon, or nothing for no note.
func noted(note string) string {
	if note == "" {
		return ""
	}
	return "; " + note
}

// copyCandidate copies the tree commit records into tree through copyTree, the library's one copy, with the files it
// records under the generator's Owns copied into candidate too, for the comparison once the tool has run. The tree
// stays writable, since the tool writes in it, and each gitlink is an empty directory. Each link copied is then
// followed through the copied tree as the system would, and one that leads outside it is an error, so the tool, which
// runs only once this answers and reads the tree through no handle rooted at it, never meets one. An owned path the
// candidate records as anything but a file is an error too, since a generator makes only regular files. A read of the
// history that fails answers an unreadHistory.
func copyCandidate(gitDirectory string, commit string, tree string, candidate string, generator Generator) (candidateCopy, error) {
	var copied candidateCopy
	if failure := os.Mkdir(candidate, 0o755); failure != nil {
		return copied, fmt.Errorf("making the scratch tree: %w", unwrapPath(failure))
	}
	candidateRoot, failure := os.OpenRoot(candidate)
	if failure != nil {
		return copied, fmt.Errorf("opening the scratch tree: %w", unwrapPath(failure))
	}
	defer candidateRoot.Close()
	besideOwned := func(entry TreeEntry, content []byte) error {
		if !slices.ContainsFunc(generator.Owns, func(owned string) bool { return isUnder(entry.Path, owned) }) {
			return nil
		}
		switch entry.Mode {
		case ModeGitlink, ModeSymlink:
			return fmt.Errorf("the candidate records %s, under what the generator owns, as a %s, and a generator makes only regular files", entry.Path, strings.ToLower(string(entry.Mode)))
		case ModeRegular, ModeExecutable:
			// The candidate's side holds no link, only these files and the directories they need, so making those
			// directories follows nothing.
			beside := filepath.FromSlash(entry.Path)
			if failure := candidateRoot.MkdirAll(filepath.Dir(beside), 0o755); failure != nil {
				return fmt.Errorf("copying the candidate's %s: %w", entry.Path, unwrapPath(failure))
			}
			mode := fs.FileMode(0o644)
			if entry.Mode == ModeExecutable {
				mode = 0o755
			}
			if failure := writeNewFile(candidateRoot, beside, content, mode); failure != nil {
				return fmt.Errorf("copying the candidate's %s: %w", entry.Path, unwrapPath(failure))
			}
		}
		return nil
	}
	copiedFromCommit, failure := copyTree(gitDirectory, commit, tree, treeCopyOptions{bounds: copiedTreeBounds, each: besideOwned})
	if failure != nil {
		return copied, failure
	}
	copied.submodules = copiedFromCommit.emptySubmodules
	for _, link := range copiedFromCommit.links {
		if linkLeavesTree(tree, link.path) {
			return copied, fmt.Errorf("the candidate's symlink %s leads outside its tree, to %q, so no tree was copied for %s to run in", link.path, link.target, generator.InPlace.Name)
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
