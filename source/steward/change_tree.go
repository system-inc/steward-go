package steward

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

// The names in the run's scratch: the change's read-only copy ChangeTree opens, and the list of the change's files
// ChangeFilesManifest writes beside it, never inside it, so the tree judged holds exactly the change's files.
const (
	changeTreeName  = "change"
	changeFilesName = "change-files"
)

// ErrChangeIsCheckout is what ChangeFiles, ChangeEntries and ChangeFilesManifest answer when STEWARD_CHANGE_COMMIT is
// unset: the tree to judge is then the checkout itself and nothing is copied, so the steward holds no list of its
// files, and a step that wants one lists the checkout's as it would any checkout's. It holds nothing back, so a step
// that checks for it with errors.Is goes on.
var ErrChangeIsCheckout = errors.New("steward: STEWARD_CHANGE_COMMIT is unset, so the tree to judge is the checkout, and no copy of it lists its files")

// changeTreeCopy is the run's read-only copy of the change's tree, holding no git: made once, on the first step that
// asks, and shared by every step that asks after it, those asking at the same moment among them, the refusal or hold
// included when it couldn't be made.
type changeTreeCopy struct {
	mutex sync.Mutex
	asked bool
	// scratch is the run's own directory the tree is copied under, empty when none was made, and directory the tree.
	scratch   string
	directory string
	failure   error
	// files are the paths of every file and link the copy laid, a submodule's under its full path, in the order and
	// bytes `git ls-files -z --recurse-submodules` lists them for the change, set once the copy is whole.
	files []string
	// treeEntries are the change's own repository's files, links and gitlinks, each with its mode and object, in the
	// order `git ls-tree -r` lists the change, set once the copy is whole; a submodule's own entries aren't among them.
	treeEntries []TreeEntry
	// laid is what the copy held as it was laid, nil until it is whole, for the run to check it against once the last
	// step that judges has ended (checkChangeTree).
	laid *copyDigest
	// manifestAsked is true once a step asked for the list of files written out, and manifest is the file it was
	// written to, or manifestFailure the hold its write answered, shared by every ask after.
	manifestAsked   bool
	manifest        string
	manifestFailure error
}

// ChangeCommit is the commit the run judges, as its Begin names it (judgedCommitOf): STEWARD_CHANGE_COMMIT, or the
// checkout's HEAD, read from git's own files, or, where neither is there to read, STEWARD_BASE_COMMIT on a Warm, a
// ReleaseCandidate or a Local run. False when there is none. With no STEWARD_CHANGE_COMMIT the tree to judge is the
// checkout itself, as ChangeTree opens it, which may hold edits HEAD doesn't. The read is noted as the commit judged,
// so a verdict kept of the step answers only a run judging the same commit.
func (stepContext *Context) ChangeCommit() (string, bool) {
	commit := copyOf(judgedCommitOf(stepContext.run.environment, stepContext.inputs))
	stepContext.noteRead(commitReadName, commit)
	if commit == nil {
		return "", false
	}
	return *commit, true
}

// ChangeTree opens the tree the run judges (libraries/nexus/source/steward/contract/Commands.md, Inputs, Where a
// change is copied) through a handle rooted at it, which the step closes. With STEWARD_CHANGE_COMMIT unset it is the
// checkout. With it set, the steward copies the change's tree on the first step that asks, from git's own objects in
// the run's history, into the run's own scratch in the Environment's TemporaryDirectory, outside the checkout, and
// every step that asks after shares it; the run removes it as it ends. That tree holds the contract's walls: nothing in
// it is writable, so a step that runs the change's code can't change what a later step judges, and a step that needs
// to write copies what it needs into its own scratch; every read through the handle stays inside it, so a link out of
// the tree reads nothing outside; copyTree's refusals hold, a path reaching out of the tree, case twins on a disk that
// folds case and a copy past its bounds (CopiedTreeFilesMost, CopiedTreeBytesMost, CopiedTreePathBytesMost,
// CopiedTreeDepthMost) among them; and each submodule is copied at its gitlink from objects the history holds, a commit
// it doesn't hold refused and never fetched. A change the history doesn't hold is refused, naming it, but for one
// STEWARD_GIT_REPOSITORY's repository is behind on, which holds the run, naming it. The run records what the copy holds
// as it is laid, and once the last step that judges has ended, a path changed, added or removed since, by a tool that
// gave itself a mode back, fails the run, naming the path (checkChangeTree).
//
// A tree that can't be copied answers a refusal (exit 2), and one the machine can't write, a scratch it can't make
// among them, or a change STEWARD_GIT_REPOSITORY's repository is behind on, answers a hold (NotNow, 75). Either ends
// the run that way even when the step goes on without returning it, since the tree it would have judged was never
// copied. Root.Name is the tree's directory, for a tool the step runs on it that only reads it; such a tool reads it
// unrooted.
//
// A step runs the change's own code in the checkout, which holds the change's tree, with Tool.UnderTest, while its
// judging reads, the files a check lists or the place a compiler names, go through this tree: the two hold the same
// files, but what a tool adds to the checkout never shows here, so a judging read reads only what the change's author
// wrote.
func (stepContext *Context) ChangeTree() (*os.Root, error) {
	directory, failure := stepContext.changeDirectory()
	if failure != nil {
		return nil, failure
	}
	return stepContext.openTree(directory)
}

// ChangeFiles answers the paths of every file and link in the change's tree, a submodule's under its full path, with no
// directory or gitlink among them, in the order and bytes `git ls-files -z --recurse-submodules` lists them for the
// change: bytewise, with a submodule's files where its gitlink sorts (sortAsGitLists). The copied tree holds no git to
// ask, and the tree judged stays exactly the change's, so the list is gathered as the copy lays each file, never by a
// second read of the history. It copies the tree when no step has yet, as ChangeTree does, and a copy that failed
// answers the refusal or hold ChangeTree would, ending the run that way. With STEWARD_CHANGE_COMMIT unset it answers
// ErrChangeIsCheckout and holds nothing back. The slice is the step's own to change.
func (stepContext *Context) ChangeFiles() ([]string, error) {
	if !stepContext.changeNamed() {
		return nil, ErrChangeIsCheckout
	}
	if _, failure := stepContext.changeDirectory(); failure != nil {
		return nil, failure
	}
	copied := &stepContext.run.changeTree
	copied.mutex.Lock()
	defer copied.mutex.Unlock()
	return slices.Clone(copied.files), nil
}

// ChangeEntries answers the change's tree as `git ls-tree -r` lists the change's commit: every file and link of the
// change's own repository with its Mode and the blob it names, and each submodule as one ModeGitlink entry at its
// path, whose Object is the commit it pins, in the order the tree holds them, which is the order git lists them.
// Where ChangeFiles lists a submodule's files under its full path and no gitlink, this lists the gitlink and none of
// its files, and no directory; a step reads a submodule's files through ChangeTree, where the copy lays them. The
// entries are gathered as the copy lays the tree, never by a second read of the history. It copies the tree when no
// step has yet, as ChangeTree does, and a copy that failed answers the refusal or hold ChangeTree would, ending the run
// that way. With STEWARD_CHANGE_COMMIT unset it answers ErrChangeIsCheckout and holds nothing back. The slice is the
// step's own to change.
func (stepContext *Context) ChangeEntries() ([]TreeEntry, error) {
	if !stepContext.changeNamed() {
		return nil, ErrChangeIsCheckout
	}
	if _, failure := stepContext.changeDirectory(); failure != nil {
		return nil, failure
	}
	copied := &stepContext.run.changeTree
	copied.mutex.Lock()
	defer copied.mutex.Unlock()
	return slices.Clone(copied.treeEntries), nil
}

// ChangeFilesManifest answers the absolute path of a file holding ChangeFiles' list, each path followed by a NUL byte
// as `git ls-files -z` writes it, for a tool that reads its files from a list. The file is written once a run, on the
// first ask, read-only, into the run's own scratch beside the change's copied tree and never inside it, and every ask
// after shares it; the run removes it as it ends. Its path is said nowhere, as the copied tree's isn't: from the first
// ask the run's scratch comes out of every text the run writes or says, so a step that names the file names it
// change-files. A copy that failed answers as ChangeFiles does, a file the machine can't write answers a hold (NotNow,
// 75) that ends the run that way, and with STEWARD_CHANGE_COMMIT unset it answers ErrChangeIsCheckout and holds nothing
// back.
func (stepContext *Context) ChangeFilesManifest() (string, error) {
	if !stepContext.changeNamed() {
		return "", ErrChangeIsCheckout
	}
	if _, failure := stepContext.changeDirectory(); failure != nil {
		return "", failure
	}
	manifest, failure := stepContext.run.changeTree.writeManifest(stepContext)
	if failure != nil {
		stepContext.holdBack(failure)
		return "", failure
	}
	return manifest, nil
}

// changeNamed says whether the runner named the change, so the steward holds a copy of it to list. What a step does with
// no list is its own to say, so whether there was one is noted as its read.
func (stepContext *Context) changeNamed() bool {
	named := stepContext.inputs.ChangeCommit != nil
	stepContext.noteRead(changeNamedReadName, changeNamedValue(named))
	return named
}

// changeDirectory is the directory of the tree the run judges, ChangeTree's, copying the change's tree when
// STEWARD_CHANGE_COMMIT is set. A copy that failed is held back for the run to end with.
func (stepContext *Context) changeDirectory() (string, error) {
	// The step reads the change's files and never which commit it is, so that is what is noted, whether or not a change is
	// named. A generator's own verdict is held to the same rule by its key (generatorVerdicts.commitUnkeyed).
	stepContext.noteStepRead(changeTreeReadName, new(changeTreeIsCheckout))
	change := stepContext.inputs.ChangeCommit
	if change == nil {
		return stepContext.WorkingDirectory, nil
	}
	directory, failure := stepContext.run.changeTree.copy(stepContext, *change)
	if failure != nil {
		stepContext.holdBack(failure)
		return "", failure
	}
	return directory, nil
}

// openTree opens directory as a tree a step reads through, holding the run back when it can't be opened.
func (stepContext *Context) openTree(directory string) (*os.Root, error) {
	root, failure := os.OpenRoot(directory)
	if failure != nil {
		held := NotNow(fmt.Sprintf("the tree to judge can't be opened: %v", unwrapPath(failure)))
		stepContext.holdBack(held)
		return nil, held
	}
	return root, nil
}

// copy answers the directory the change's tree is copied into, copying it on the first ask.
func (copied *changeTreeCopy) copy(stepContext *Context, change string) (string, error) {
	copied.mutex.Lock()
	defer copied.mutex.Unlock()
	if !copied.asked {
		copied.asked = true
		copied.failure = copied.copyOnce(stepContext, change)
	}
	return copied.directory, copied.failure
}

// copyOnce copies change's tree, with its submodules, read-only into a scratch directory of the run's own. What the
// tree or the history gets wrong refuses the run, and what the machine can't write, or a history behind the change,
// holds it for later.
func (copied *changeTreeCopy) copyOnce(stepContext *Context, change string) error {
	// Where the copy is read from is the library's to know and no input of the step that asked first.
	repository := stepContext.inputs.GitRepository
	gitDirectory, source, found := runGitDirectory(stepContext.WorkingDirectory, repository)
	if !found {
		return Refuse(fmt.Sprintf("the checkout holds no git directory and %s is unset, so the change %s can't be copied", VariableGitRepository, change))
	}
	if _, failure := openGitDirectory(gitDirectory); failure != nil {
		return Refuse(fmt.Sprintf(
			"the history of the change %s can't be read from %s: %v", change, source, failure,
		))
	}
	if behind := changeBehind(stepContext.WorkingDirectory, repository, change); behind != nil {
		return behind
	}
	if held, failure := newObjectStore(gitDirectory).holds(change); failure != nil || !held {
		if failure != nil {
			return Refuse(fmt.Sprintf("the change %s can't be looked for in %s: %v", change, source, failure))
		}
		return Refuse(fmt.Sprintf("%s is %s, a commit %s doesn't hold, so its tree can't be copied", VariableChangeCommit, change, source))
	}
	temporary := stepContext.run.environment.TemporaryDirectory
	switch {
	case temporary == "":
		return Refuse("this steward was handed no temporary directory, so it has no scratch of its own to copy the change's tree into")
	case liesWithin(temporary, stepContext.WorkingDirectory):
		return Refuse("the temporary directory lies inside the project's root, and the change's tree is copied outside the checkout")
	}
	scratch, failure := os.MkdirTemp(temporary, "steward-run-")
	if failure != nil {
		return NotNow(fmt.Sprintf("the run's scratch can't be made: %v", unwrapPath(failure)))
	}
	copied.scratch = scratch
	directory := filepath.Join(scratch, changeTreeName)
	// Each file and link is listed as the copy lays it, and a directory or a gitlink, which git lists none of, isn't;
	// the gitlinks are kept to order the list by. Each file's and link's bytes are hashed while the copy holds them,
	// so the check after the last step that judges reads back only what it finds changed. The tree's entries are
	// listed beside them as `git ls-tree -r` lists them, each gitlink in place of its submodule's own entries.
	files, gitlinks, sums, treeEntries := []string{}, []string{}, map[string][sha256.Size]byte{}, []TreeEntry{}
	listFile := func(entry TreeEntry, content []byte) error {
		switch entry.Mode {
		case ModeRegular, ModeExecutable, ModeSymlink:
			files = append(files, entry.Path)
			sums[entry.Path] = sha256.Sum256(content)
			treeEntries = append(treeEntries, entry)
		case ModeGitlink:
			gitlinks = append(gitlinks, entry.Path)
			// The copy tells of a gitlink once its submodule's tree is laid, so the submodule's entries, its own
			// submodules' among them, are the last ones listed, and the gitlink takes their place.
			within := entry.Path + "/"
			for len(treeEntries) > 0 && strings.HasPrefix(treeEntries[len(treeEntries)-1].Path, within) {
				treeEntries = treeEntries[:len(treeEntries)-1]
			}
			treeEntries = append(treeEntries, entry)
		}
		return nil
	}
	_, failure = copyTree(gitDirectory, change, directory, treeCopyOptions{bounds: copiedTreeBounds, readOnly: true, submodules: true, each: listFile})
	var written *copyWriteFailed
	var unread *unreadHistory
	switch {
	case errors.As(failure, &written):
		return NotNow(fmt.Sprintf("the change %s's tree can't be copied into the run's scratch: %v", change, written.failure))
	case errors.As(failure, &unread):
		return Refuse(fmt.Sprintf("the change %s's tree can't be copied from %s: %v", change, source, unread.failure))
	case failure != nil:
		return Refuse(fmt.Sprintf("the change %s's tree can't be copied from %s: %v", change, source, failure))
	}
	entries, unreadable := readCopiedEntries(directory)
	if len(unreadable) > 0 {
		return NotNow(fmt.Sprintf("the change %s's copied tree can't be read back to record what it holds, at %s", change, unreadable[0]))
	}
	copied.laid = &copyDigest{entries: entries, sums: sums}
	// The tree's path is said nowhere, as the project's root isn't, so it comes out of every text.
	stepContext.run.addCopiedRoots(rootsOf(directory))
	sortAsGitLists(files, gitlinks)
	copied.files = files
	copied.treeEntries = treeEntries
	copied.directory = directory
	return nil
}

// sortAsGitLists sorts files, the tree's gitlinks named in gitlinks, in the order `git ls-files --recurse-submodules`
// lists a checkout of them: each repository's own paths bytewise, as its index holds them, and a submodule's files in
// the place its gitlink, one entry of its superproject's index, sorts among them. So lib/inner.txt comes before lib.go
// when lib is a submodule, since lib sorts before lib.go, and after it when lib is a directory. A tree git wrote is
// walked in this order already; sorting holds a tree written out of order to it too.
func sortAsGitLists(files []string, gitlinks []string) {
	// Shortest first, so a submodule's gitlink is met before those nested in it.
	slices.SortFunc(gitlinks, func(first string, second string) int { return len(first) - len(second) })
	parts := make(map[string][]string, len(files))
	for _, file := range files {
		// Each part is a path within one repository: the superproject's down to the first gitlink, then the
		// submodule's own down to the next, and so on to the file.
		split, start := []string{}, 0
		for _, gitlink := range gitlinks {
			if strings.HasPrefix(file, gitlink+"/") {
				split = append(split, file[start:len(gitlink)])
				start = len(gitlink) + 1
			}
		}
		parts[file] = append(split, file[start:])
	}
	slices.SortFunc(files, func(first string, second string) int { return slices.Compare(parts[first], parts[second]) })
}

// writeManifest writes the list of the change's files into the run's scratch on the first ask, the copy made
// already, and answers the file's absolute path, or the hold its write answered, to every ask.
func (copied *changeTreeCopy) writeManifest(stepContext *Context) (string, error) {
	copied.mutex.Lock()
	defer copied.mutex.Unlock()
	if !copied.manifestAsked {
		copied.manifestAsked = true
		copied.manifest, copied.manifestFailure = copied.writeManifestOnce(stepContext)
	}
	return copied.manifest, copied.manifestFailure
}

// writeManifestOnce writes each of the change's files followed by a NUL byte into a new read-only file in the run's
// scratch, beside the copied tree, through a handle rooted at the scratch so nothing is written outside it.
func (copied *changeTreeCopy) writeManifestOnce(stepContext *Context) (string, error) {
	scratch, failure := filepath.Abs(copied.scratch)
	if failure != nil {
		return "", NotNow(fmt.Sprintf("the run's scratch can't be named for the list of the change's files: %v", failure))
	}
	var content strings.Builder
	for _, file := range copied.files {
		content.WriteString(file)
		content.WriteByte(0)
	}
	root, failure := os.OpenRoot(scratch)
	if failure != nil {
		return "", NotNow(fmt.Sprintf("the run's scratch can't be opened to write the list of the change's files: %v", unwrapPath(failure)))
	}
	defer root.Close()
	if failure := writeNewFile(root, changeFilesName, []byte(content.String()), 0o444); failure != nil {
		return "", NotNow(fmt.Sprintf("the list of the change's files can't be written into the run's scratch: %v", unwrapPath(failure)))
	}
	// The scratch comes out of every text, rather than the file alone, so a step naming the file reads as its name,
	// change-files, where the file alone taken out would read as `.`, the project's root. The copied tree's own
	// root, taken out first, still makes its paths relative to the tree.
	stepContext.run.addCopiedRoots(rootsOf(scratch))
	return filepath.Join(scratch, changeFilesName), nil
}

// liesWithin says whether place is root or lies under it, each read through its links first, so a scratch reached by
// a link into the checkout counts as inside.
func liesWithin(place string, root string) bool {
	resolve := func(given string) string {
		if resolved, failure := filepath.EvalSymlinks(given); failure == nil {
			return resolved
		}
		return filepath.Clean(given)
	}
	resolvedPlace, resolvedRoot := resolve(place), resolve(root)
	return resolvedPlace == resolvedRoot || strings.HasPrefix(resolvedPlace, resolvedRoot+string(filepath.Separator))
}

// remove removes the run's scratch and the tree copied into it, when one was made. A step the deadline cut off may
// still be reading it, and reads nothing after.
func (copied *changeTreeCopy) remove() error {
	copied.mutex.Lock()
	defer copied.mutex.Unlock()
	if copied.scratch == "" {
		return nil
	}
	return removeCopiedTree(copied.scratch)
}
