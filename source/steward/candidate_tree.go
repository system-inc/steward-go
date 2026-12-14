package steward

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

// The names a run's copies of the candidate's tree take in their scratch: read-only for CandidateTree, and the work
// tree, writable directory by directory, that a Tool marked UnderTest runs in. candidateFilesName is the list of the
// candidate's files CandidateFilesManifest writes beside the read-only copy, never inside it, so the tree judged holds
// exactly the candidate's files.
const (
	candidateTreeName  = "candidate"
	workTreeName       = "under-test"
	candidateFilesName = "candidate-files"
)

// ErrCandidateIsCheckout is what CandidateFiles and CandidateFilesManifest answer when STEWARD_CANDIDATE is unset: the
// tree to judge is then the checkout itself and nothing is copied, so the steward holds no list of its files, and a
// step that wants one lists the checkout's as it would any checkout's. It holds nothing back, so a step that checks
// for it with errors.Is goes on.
var ErrCandidateIsCheckout = errors.New("steward: STEWARD_CANDIDATE is unset, so the tree to judge is the checkout, and no copy of it lists its files")

// gitPlaceVariables point git at another repository, index or object store than the one it finds from where it runs,
// so the git that writes the work tree's index runs without them and writes the work tree's own.
var gitPlaceVariables = []string{
	"GIT_DIR",
	"GIT_WORK_TREE",
	"GIT_INDEX_FILE",
	"GIT_OBJECT_DIRECTORY",
	"GIT_ALTERNATE_OBJECT_DIRECTORIES",
	"GIT_COMMON_DIR",
}

// candidateTreeCopy is one of a run's copies of the candidate's tree: made once, on the first step that asks, and
// shared by every step that asks after it, those asking at the same moment among them, the refusal or hold included
// when it couldn't be made.
type candidateTreeCopy struct {
	mutex sync.Mutex
	asked bool
	// work says the copy is the run's work tree: its directories left writable and the tree made a git checkout of the
	// candidate. Without it the copy is read-only and holds no git.
	work bool
	// scratch is the run's own directory the tree is copied under, empty when none was made, and directory the tree.
	scratch   string
	directory string
	failure   error
	// files are the paths of every file and link the copy laid, a submodule's under its full path, in the order and
	// bytes `git ls-files -z --recurse-submodules` lists them for the candidate, set once the copy is whole.
	files []string
	// manifestAsked is true once a step asked for the list of files written out, and manifest is the file it was
	// written to, or manifestFailure the hold its write answered, shared by every ask after.
	manifestAsked   bool
	manifest        string
	manifestFailure error
}

// Candidate is the commit the run judges: STEWARD_CANDIDATE, or the checkout's HEAD, read from git's own files, when
// that is unset, and false only when HEAD can't be read. With no STEWARD_CANDIDATE the tree to judge is the checkout
// itself, as CandidateTree opens it, which may hold edits HEAD doesn't.
func (stepContext *Context) Candidate() (string, bool) {
	if stepContext.Inputs.Candidate != nil {
		return *stepContext.Inputs.Candidate, true
	}
	if head := readHead(stepContext.WorkingDirectory); head != nil {
		return *head, true
	}
	return "", false
}

// CandidateTree opens the tree the run judges (libraries/nexus/source/steward/contract/Commands.md, Inputs, Where a
// candidate is copied) through a handle rooted at it, which the step closes. With STEWARD_CANDIDATE unset it is the
// checkout. With it set, the steward copies the candidate's tree on the first step that asks, from git's own objects in
// the run's history, into the run's own scratch in the Environment's TemporaryDirectory, outside the checkout, and
// every step that asks after shares it; the run removes it as it ends. That tree holds the contract's walls: nothing in
// it is writable, so a step that runs the candidate's code can't change what a later step judges, and a step that needs
// to write copies what it needs into its own scratch; every read through the handle stays inside it, so a link out of
// the tree reads nothing outside; copyTree's refusals hold, a path reaching out of the tree, case twins on a disk that
// folds case and a copy past its bounds (CopiedTreeFilesMost, CopiedTreeBytesMost, CopiedTreePathBytesMost,
// CopiedTreeDepthMost) among them; and each submodule is copied at its gitlink from objects the history holds, a commit
// it doesn't hold refused and never fetched. A candidate the history doesn't hold is refused, naming it, but for one
// STEWARD_HISTORY's repository is behind on, which holds the run, naming it.
//
// A tree that can't be copied answers a refusal (exit 2), and one the machine can't write, a scratch it can't make
// among them, or a candidate STEWARD_HISTORY's repository is behind on, answers a hold (NotNow, 75). Either ends the
// run that way even when the step goes on without returning it, since the tree it would have judged was never copied.
// Root.Name is the tree's directory, for a tool the step runs on it that only reads it; such a tool reads it unrooted.
// A step running the candidate's own code names it as the thing under test with Tool.UnderTest, which built from the
// base runs it in the run's work tree, never here.
func (stepContext *Context) CandidateTree() (*os.Root, error) {
	directory, failure := stepContext.candidateDirectory()
	if failure != nil {
		return nil, failure
	}
	return stepContext.openTree(directory)
}

// TreeUnderTest opens the tree whose code a step runs as the thing under test, for the reads that judge it, through a
// handle rooted at it, which the step closes. Built from the base, with STEWARD_CANDIDATE naming the candidate, that is
// the candidate's read-only copy, CandidateTree's, since the checkout then holds the base's tree. On any other run it
// is the checkout, which holds the candidate's tree, or is the tree to judge when STEWARD_CANDIDATE is unset, so
// nothing is copied. A tree that can't be copied or opened answers as CandidateTree's does, and ends the run that way.
//
// A tool that runs the candidate's code asks RunTool for it with Tool.UnderTest, and built from the base it runs in the
// run's work tree instead, a writable copy of the same tree: the two hold the same files, but what a tool adds to the
// work tree never shows here, so a judging read, the files a check lists or the place a compiler names, reads only
// what the candidate's author wrote.
func (stepContext *Context) TreeUnderTest() (*os.Root, error) {
	directory, failure := stepContext.underTestDirectory()
	if failure != nil {
		return nil, failure
	}
	return stepContext.openTree(directory)
}

// CandidateFiles answers the paths of every file and link in the candidate's tree, a submodule's under its full path,
// with no directory or gitlink among them, in the order and bytes `git ls-files -z --recurse-submodules` lists them for
// the candidate: bytewise, with a submodule's files where its gitlink sorts (sortAsGitLists). The copied tree holds no
// git to ask, and the tree judged stays exactly the candidate's, so the list is gathered as the copy lays each file,
// never by a second read of the history. It copies the tree when no step has yet, as CandidateTree does, and a copy
// that failed answers the refusal or hold CandidateTree would, ending the run that way. With STEWARD_CANDIDATE unset it
// answers ErrCandidateIsCheckout and holds nothing back. The slice is the step's own to change.
func (stepContext *Context) CandidateFiles() ([]string, error) {
	if stepContext.Inputs.Candidate == nil {
		return nil, ErrCandidateIsCheckout
	}
	if _, failure := stepContext.candidateDirectory(); failure != nil {
		return nil, failure
	}
	copied := &stepContext.run.candidateTree
	copied.mutex.Lock()
	defer copied.mutex.Unlock()
	return slices.Clone(copied.files), nil
}

// CandidateFilesManifest answers the absolute path of a file holding CandidateFiles' list, each path followed by a NUL
// byte as `git ls-files -z` writes it, for a tool that reads its files from a list. The file is written once a run, on
// the first ask, read-only, into the run's own scratch beside the candidate's copied tree and never inside it, and every
// ask after shares it; the run removes it as it ends. Its path is said nowhere, as the copied tree's isn't: from the
// first ask the run's scratch comes out of every text the run writes or says, so a step that names the file names it
// candidate-files. A copy that failed answers as CandidateFiles does, a file the machine can't write answers a hold
// (NotNow, 75) that ends the run that way, and with STEWARD_CANDIDATE unset it answers ErrCandidateIsCheckout and holds
// nothing back.
func (stepContext *Context) CandidateFilesManifest() (string, error) {
	if stepContext.Inputs.Candidate == nil {
		return "", ErrCandidateIsCheckout
	}
	if _, failure := stepContext.candidateDirectory(); failure != nil {
		return "", failure
	}
	manifest, failure := stepContext.run.candidateTree.writeManifest(stepContext)
	if failure != nil {
		stepContext.holdBack(failure)
		return "", failure
	}
	return manifest, nil
}

// candidateDirectory is the directory of the tree the run judges, CandidateTree's, copying the candidate's tree when
// STEWARD_CANDIDATE is set. A copy that failed is held back for the run to end with.
func (stepContext *Context) candidateDirectory() (string, error) {
	candidate := stepContext.Inputs.Candidate
	if candidate == nil {
		return stepContext.WorkingDirectory, nil
	}
	directory, failure := stepContext.run.candidateTree.copy(stepContext, *candidate)
	if failure != nil {
		stepContext.holdBack(failure)
		return "", failure
	}
	return directory, nil
}

// underTestDirectory is the directory of the tree TreeUnderTest opens: the candidate's read-only copy when the steward
// was built from the base and a candidate is named, and the checkout otherwise.
func (stepContext *Context) underTestDirectory() (string, error) {
	if stepContext.Inputs.BuiltFrom != BuiltFromBase {
		return stepContext.WorkingDirectory, nil
	}
	return stepContext.candidateDirectory()
}

// runsInWorkTree says whether a Tool marked UnderTest runs in the run's work tree: when the steward was built from the
// base and STEWARD_CANDIDATE names the candidate, since the checkout then holds the base's tree.
func (stepContext *Context) runsInWorkTree() bool {
	return stepContext.Inputs.BuiltFrom == BuiltFromBase && stepContext.Inputs.Candidate != nil
}

// workTreeDirectory is the directory a Tool marked UnderTest runs in: the run's work tree, made on the first ask, when
// runsInWorkTree says so, and the checkout otherwise. A work tree that couldn't be made is held back for the run to
// end with, as a copy that failed is.
func (stepContext *Context) workTreeDirectory() (string, error) {
	if !stepContext.runsInWorkTree() {
		return stepContext.WorkingDirectory, nil
	}
	directory, failure := stepContext.run.workTree.copy(stepContext, *stepContext.Inputs.Candidate)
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

// copy answers the directory the candidate's tree is copied into, copying it on the first ask.
func (copied *candidateTreeCopy) copy(stepContext *Context, candidate string) (string, error) {
	copied.mutex.Lock()
	defer copied.mutex.Unlock()
	if !copied.asked {
		copied.asked = true
		copied.failure = copied.copyOnce(stepContext, candidate)
	}
	return copied.directory, copied.failure
}

// copyOnce copies candidate's tree, with its submodules, into a scratch directory of the run's own: read-only, or as
// the work tree, every file read-only and every directory writable, then made a git checkout of the candidate
// (makeWorkTreeCheckout). What the tree or the history gets wrong refuses the run, and what the machine can't write, a
// history behind the candidate, or a box without git for the work tree, holds it for later.
func (copied *candidateTreeCopy) copyOnce(stepContext *Context, candidate string) error {
	// The work tree's git is looked for first, so a box that can't make the work tree copies nothing for it.
	gitProgram := ""
	if copied.work {
		find := stepContext.run.environment.Tools.Find
		if find == nil {
			return Refuse(fmt.Sprintf("this steward was handed no way to run outside tools, so it can't make the work tree a git checkout of the candidate %s", candidate))
		}
		program, failure := find("git")
		if failure != nil {
			return NotNow(fmt.Sprintf("git isn't on the path, and the work tree is made a git checkout of the candidate %s with it: the box's gap", candidate))
		}
		gitProgram = program
	}
	gitDirectory, source, found := stepGitDirectory(stepContext)
	if !found {
		return Refuse(fmt.Sprintf("the checkout holds no git directory and %s is unset, so the candidate %s can't be copied", VariableHistory, candidate))
	}
	if _, failure := openGitDirectory(gitDirectory); failure != nil {
		return Refuse(fmt.Sprintf(
			"the history of the candidate %s can't be read from %s: %v", candidate, source, failure,
		))
	}
	if behind := candidateBehind(stepContext.WorkingDirectory, stepContext.Inputs.History, candidate); behind != nil {
		return behind
	}
	if held, failure := newObjectStore(gitDirectory).holds(candidate); failure != nil || !held {
		if failure != nil {
			return Refuse(fmt.Sprintf("the candidate %s can't be looked for in %s: %v", candidate, source, failure))
		}
		return Refuse(fmt.Sprintf("%s is %s, a commit %s doesn't hold, so its tree can't be copied", VariableCandidate, candidate, source))
	}
	temporary := stepContext.run.environment.TemporaryDirectory
	switch {
	case temporary == "":
		return Refuse("this steward was handed no temporary directory, so it has no scratch of its own to copy the candidate's tree into")
	case liesWithin(temporary, stepContext.WorkingDirectory):
		return Refuse("the temporary directory lies inside the project's root, and the candidate's tree is copied outside the checkout")
	}
	scratch, failure := os.MkdirTemp(temporary, "steward-run-")
	if failure != nil {
		return NotNow(fmt.Sprintf("the run's scratch can't be made: %v", unwrapPath(failure)))
	}
	copied.scratch = scratch
	name := candidateTreeName
	if copied.work {
		name = workTreeName
	}
	directory := filepath.Join(scratch, name)
	// Each file and link is listed as the copy lays it, and a directory or a gitlink, which git lists none of, isn't;
	// the gitlinks are kept to order the list by.
	files, gitlinks := []string{}, []string{}
	listFile := func(entry TreeEntry, _ []byte) error {
		switch entry.Mode {
		case ModeRegular, ModeExecutable, ModeSymlink:
			files = append(files, entry.Path)
		case ModeGitlink:
			gitlinks = append(gitlinks, entry.Path)
		}
		return nil
	}
	_, failure = copyTree(gitDirectory, candidate, directory, treeCopyOptions{bounds: copiedTreeBounds, readOnly: true, directoriesWritable: copied.work, submodules: true, each: listFile})
	var written *copyWriteFailed
	var unread *unreadHistory
	switch {
	case errors.As(failure, &written):
		return NotNow(fmt.Sprintf("the candidate %s's tree can't be copied into the run's scratch: %v", candidate, written.failure))
	case errors.As(failure, &unread):
		return Refuse(fmt.Sprintf("the candidate %s's tree can't be copied from %s: %v", candidate, source, unread.failure))
	case failure != nil:
		return Refuse(fmt.Sprintf("the candidate %s's tree can't be copied from %s: %v", candidate, source, failure))
	}
	// The tree's path is said nowhere, as the project's root isn't, so it comes out of every text before git runs in
	// it.
	stepContext.run.addCopiedRoots(rootsOf(directory))
	if copied.work {
		if failure := makeWorkTreeCheckout(stepContext, gitProgram, gitDirectory, candidate, directory); failure != nil {
			return failure
		}
	}
	sortAsGitLists(files, gitlinks)
	copied.files = files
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

// writeManifest writes the list of the candidate's files into the run's scratch on the first ask, the copy made
// already, and answers the file's absolute path, or the hold its write answered, to every ask.
func (copied *candidateTreeCopy) writeManifest(stepContext *Context) (string, error) {
	copied.mutex.Lock()
	defer copied.mutex.Unlock()
	if !copied.manifestAsked {
		copied.manifestAsked = true
		copied.manifest, copied.manifestFailure = copied.writeManifestOnce(stepContext)
	}
	return copied.manifest, copied.manifestFailure
}

// writeManifestOnce writes each of the candidate's files followed by a NUL byte into a new read-only file in the run's
// scratch, beside the copied tree, through a handle rooted at the scratch so nothing is written outside it.
func (copied *candidateTreeCopy) writeManifestOnce(stepContext *Context) (string, error) {
	scratch, failure := filepath.Abs(copied.scratch)
	if failure != nil {
		return "", NotNow(fmt.Sprintf("the run's scratch can't be named for the list of the candidate's files: %v", failure))
	}
	var content strings.Builder
	for _, file := range copied.files {
		content.WriteString(file)
		content.WriteByte(0)
	}
	root, failure := os.OpenRoot(scratch)
	if failure != nil {
		return "", NotNow(fmt.Sprintf("the run's scratch can't be opened to write the list of the candidate's files: %v", unwrapPath(failure)))
	}
	defer root.Close()
	if failure := writeNewFile(root, candidateFilesName, []byte(content.String()), 0o444); failure != nil {
		return "", NotNow(fmt.Sprintf("the list of the candidate's files can't be written into the run's scratch: %v", unwrapPath(failure)))
	}
	// The scratch comes out of every text, rather than the file alone, so a step naming the file reads as its name,
	// candidate-files, where the file alone taken out would read as `.`, the project's root. The copied tree's own
	// root, taken out first, still makes its paths relative to the tree.
	stepContext.run.addCopiedRoots(rootsOf(scratch))
	return filepath.Join(scratch, candidateFilesName), nil
}

// makeWorkTreeCheckout makes the work tree at directory a git checkout of the candidate, so a tool that asks git about
// its own repository is answered about the candidate: a .git of its own whose `HEAD` names the candidate, whose objects
// are borrowed through alternates from gitDirectory's repository, the history the tree was copied from, with that
// history's shallow list when it has one, and whose index git itself writes, `git read-tree <candidate>` run in the
// tree without git's place variables. Nothing is written into the history. A .git that can't be written, or a git that
// can't write the index, holds the run, since that is the box's and never the candidate's.
func makeWorkTreeCheckout(stepContext *Context, gitProgram string, gitDirectory string, candidate string, directory string) error {
	common := commonDirectoryOf(gitDirectory)
	objects, failure := filepath.Abs(filepath.Join(common, "objects"))
	if failure != nil {
		return NotNow(fmt.Sprintf("the history's objects can't be named for the work tree's git to borrow: %v", failure))
	}
	files := [][2]string{
		{"HEAD", candidate + "\n"},
		{"config", "[core]\n\trepositoryformatversion = 0\n\tbare = false\n"},
		{"objects/info/alternates", objects + "\n"},
	}
	switch shallow, failure := os.ReadFile(filepath.Join(common, "shallow")); {
	case failure == nil:
		files = append(files, [2]string{"shallow", string(shallow)})
	case !errors.Is(failure, fs.ErrNotExist):
		return NotNow(fmt.Sprintf("the history's shallow list can't be read for the work tree's git: %v", unwrapPath(failure)))
	}
	dotGit := filepath.Join(directory, ".git")
	if failure := os.MkdirAll(filepath.Join(dotGit, "refs", "heads"), 0o755); failure != nil {
		return NotNow(fmt.Sprintf("the work tree's git can't be written in the run's scratch: %v", unwrapPath(failure)))
	}
	for _, file := range files {
		place := filepath.Join(dotGit, filepath.FromSlash(file[0]))
		if failure := os.MkdirAll(filepath.Dir(place), 0o755); failure != nil {
			return NotNow(fmt.Sprintf("the work tree's git can't be written in the run's scratch: %v", unwrapPath(failure)))
		}
		if failure := os.WriteFile(place, []byte(file[1]), 0o644); failure != nil {
			return NotNow(fmt.Sprintf("the work tree's git can't be written in the run's scratch: %v", unwrapPath(failure)))
		}
	}
	readTree := Tool{Name: "git", Arguments: []string{"read-tree", candidate}, Unset: gitPlaceVariables}
	variables, failure := toolVariables(stepContext.run.environment.Variables, readTree)
	if failure != nil {
		return failure
	}
	result, failure := stepContext.runProgram(readTree, gitProgram, variables, directory, append(rootsOf(directory), stepContext.run.roots...))
	switch {
	case failure != nil && stepContext.Err() != nil:
		return failure
	case failure != nil:
		return NotNow(fmt.Sprintf("git couldn't be run to write the work tree's index: %v", failure))
	case result.Failed():
		said := ""
		if lines := result.Lines(); len(lines) > 0 {
			said = ": " + lines[len(lines)-1]
		}
		return NotNow(fmt.Sprintf("git read-tree exited %d, so the work tree's index wasn't written%s", result.ExitCode, said))
	}
	return nil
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
func (copied *candidateTreeCopy) remove() error {
	copied.mutex.Lock()
	defer copied.mutex.Unlock()
	if copied.scratch == "" {
		return nil
	}
	return removeCopiedTree(copied.scratch)
}

// holds says whether directory is this copy's tree, once it is made.
func (copied *candidateTreeCopy) holds(directory string) bool {
	copied.mutex.Lock()
	defer copied.mutex.Unlock()
	return copied.directory != "" && copied.directory == directory
}
