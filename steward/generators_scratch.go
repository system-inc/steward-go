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
// tree it judges, as CheckGenerators says: the candidate's tree is laid there, the tool runs in it, and what it
// leaves under Owns is compared against the candidate's files under Owns, laid beside it before the tool ran. It
// answers whether the generator failed, with its Failure recorded, and an error only for what stops the step.
func judgeInScratch(stepContext *Context, generator Generator) (bool, error) {
	judged, failure := readCandidateHistory(stepContext)
	if failure != nil {
		return false, failure
	}
	read, failure := stepContext.History()
	if failure != nil {
		return false, failure
	}
	scratch, failure := os.MkdirTemp("", "steward-generator-")
	if failure != nil {
		return false, fmt.Errorf("steward: a scratch directory for the generator %s couldn't be made: %w", generator.Name, unwrapPath(failure))
	}
	// The scratch directory is this call's own, made above, so removing it removes nothing else.
	defer os.RemoveAll(scratch)

	tree, candidate := filepath.Join(scratch, "tree"), filepath.Join(scratch, "candidate")
	laid, failure := layCandidate(read, judged.candidate, tree, candidate, generator)
	var unread *unreadHistory
	switch {
	case errors.As(failure, &unread):
		return false, judged.unreadable(unread.failure)
	case failure != nil:
		return generatorFailed(stepContext, generator, scratch, failure, "")
	}
	note := laid.note()
	made, failure := runInPlaceTool(stepContext, generator, tree)
	if failure != nil {
		// The tree the tool ran in is the scratch a person would name, so its path is the one said in words.
		return generatorFailed(stepContext, generator, tree, failure, note)
	}
	return compareGenerated(stepContext, generator, tree, made, candidate, note)
}

// unreadHistory is a read of the candidate's history that failed while its tree was laid, which the runner handed,
// so judgeInScratch answers it as a refusal rather than a failure of the generator.
type unreadHistory struct {
	failure error
}

func (unread *unreadHistory) Error() string {
	return unread.failure.Error()
}

// laidCandidate is what laying a candidate's tree found worth saying of it.
type laidCandidate struct {
	// submodules are the gitlinks laid as empty directories, in the tree's order.
	submodules []string
}

// note is the clause a Failure of the generator ends with when the tree it ran in held a submodule, which was laid
// with nothing in it, empty when there was none.
func (laid laidCandidate) note() string {
	switch count := len(laid.submodules); {
	case count == 0:
		return ""
	case count == 1:
		return fmt.Sprintf("the tree it ran in was laid from the candidate without submodule content, so %s was an empty directory", laid.submodules[0])
	case count <= 3:
		return fmt.Sprintf("the tree it ran in was laid from the candidate without submodule content, so %s were empty directories", strings.Join(laid.submodules, ", "))
	default:
		return fmt.Sprintf("the tree it ran in was laid from the candidate without submodule content, so its %d submodules, %s among them, were empty directories", count, laid.submodules[0])
	}
}

// noted is a note as the end of a Failure's message, after a semicolon, or nothing for no note.
func noted(note string) string {
	if note == "" {
		return ""
	}
	return "; " + note
}

// layCandidate lays the tree commit records into tree, as History's doc says to lay a commit, and the files it
// records under the generator's Owns into candidate too, for the comparison once the tool has run. Only what Tree
// lists is laid, and nothing of the disk's: a directory is made, a file is written once with its blob's bytes,
// 0644 or 0755, a gitlink is an empty directory, and a symlink is made last, once every file and directory is
// there, so laying follows no link. Each link is then followed through the laid tree as the system would, and one
// that leads outside it is an error, so the tool, which runs only once this answers, never meets one. A name laid
// twice, as two names that differ only in case are on a file system that doesn't tell them apart, is an error too,
// since the tree laid wouldn't be the candidate's. A read of the history that fails answers an unreadHistory.
func layCandidate(read *History, commit string, tree string, candidate string, generator Generator) (laidCandidate, error) {
	var laid laidCandidate
	entries, _, failure := read.Tree(commit, "")
	if failure != nil {
		return laid, &unreadHistory{failure: failure}
	}
	for _, root := range []string{tree, candidate} {
		if failure := os.Mkdir(root, 0o755); failure != nil {
			return laid, fmt.Errorf("making the scratch tree: %w", unwrapPath(failure))
		}
	}
	type link struct {
		path   string
		target string
	}
	var links []link
	for _, entry := range entries {
		owned := slices.ContainsFunc(generator.Owns, func(owned string) bool { return isUnder(entry.Path, owned) })
		place := filepath.Join(tree, filepath.FromSlash(entry.Path))
		switch entry.Mode {
		case ModeDirectory:
			if failure := os.Mkdir(place, 0o755); failure != nil {
				return laid, layingFailed(entry.Path, failure)
			}
		case ModeGitlink, ModeSymlink:
			if owned {
				return laid, fmt.Errorf("the candidate records %s, under what the generator owns, as a %s, and a generator makes only regular files", entry.Path, strings.ToLower(string(entry.Mode)))
			}
			if entry.Mode == ModeGitlink {
				if failure := os.Mkdir(place, 0o755); failure != nil {
					return laid, layingFailed(entry.Path, failure)
				}
				laid.submodules = append(laid.submodules, entry.Path)
				continue
			}
			target, failure := read.Blob(entry.Object)
			if failure != nil {
				return laid, &unreadHistory{failure: failure}
			}
			links = append(links, link{path: entry.Path, target: string(target)})
		case ModeRegular, ModeExecutable:
			content, failure := read.Blob(entry.Object)
			if failure != nil {
				return laid, &unreadHistory{failure: failure}
			}
			mode := fs.FileMode(0o644)
			if entry.Mode == ModeExecutable {
				mode = 0o755
			}
			if failure := layFile(place, content, mode); failure != nil {
				return laid, layingFailed(entry.Path, failure)
			}
			if owned {
				// The candidate's side holds no link, only these files and the directories they need, so making
				// those directories follows nothing.
				beside := filepath.Join(candidate, filepath.FromSlash(entry.Path))
				if failure := os.MkdirAll(filepath.Dir(beside), 0o755); failure != nil {
					return laid, layingFailed(entry.Path, failure)
				}
				if failure := layFile(beside, content, mode); failure != nil {
					return laid, layingFailed(entry.Path, failure)
				}
			}
		}
	}
	for _, laidLink := range links {
		if failure := os.Symlink(laidLink.target, filepath.Join(tree, filepath.FromSlash(laidLink.path))); failure != nil {
			return laid, layingFailed(laidLink.path, failure)
		}
	}
	// Every link is there before any is followed, since a target can pass through a link listed after it.
	for _, laidLink := range links {
		if linkLeavesTree(tree, laidLink.path) {
			return laid, fmt.Errorf("the candidate's symlink %s leads outside its tree, to %q, so no tree was laid for %s to run in", laidLink.path, laidLink.target, generator.InPlace.Name)
		}
	}
	return laid, nil
}

// layFile writes content as a new file at place with mode, set on the file itself so the process's umask can't
// narrow it. A file already there is an error rather than written over.
func layFile(place string, content []byte, mode fs.FileMode) error {
	file, failure := os.OpenFile(place, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if failure != nil {
		return failure
	}
	_, written := file.Write(content)
	moded := file.Chmod(mode)
	closed := file.Close()
	return errors.Join(written, moded, closed)
}

// layingFailed says why the candidate's path couldn't be laid, naming the case a file system that folds names
// meets, where two of the candidate's paths are one.
func layingFailed(entry string, failure error) error {
	if errors.Is(failure, fs.ErrExist) {
		return fmt.Errorf("the candidate's %s couldn't be laid, since another of its paths is already there, as two names that differ only in case are on a file system that doesn't tell them apart", entry)
	}
	return fmt.Errorf("laying the candidate's %s: %w", entry, unwrapPath(failure))
}

// linkLeavesTree says whether the symlink at link, relative to root with forward slashes, leads outside root when
// followed as the system follows it: its target read from its own directory, each name in turn, each link met on
// the way followed in its place, and each .. taking the name before it away. The laid tree is asked about each name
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
