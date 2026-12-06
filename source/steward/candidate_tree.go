package steward

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// candidateTreeCopy is a run's copy of the candidate's tree: made once, on the first step that asks, and shared by
// every step that asks after it, the refusal or hold included when it couldn't be copied.
type candidateTreeCopy struct {
	mutex sync.Mutex
	asked bool
	// scratch is the run's own directory the tree is copied under, empty when none was made, and directory the tree.
	scratch   string
	directory string
	failure   error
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
// Root.Name is the tree's directory, for a tool the step runs on it; such a tool reads it unrooted, so a step running
// the candidate's own code there names it as the thing under test.
func (stepContext *Context) CandidateTree() (*os.Root, error) {
	directory, failure := stepContext.candidateDirectory()
	if failure != nil {
		return nil, failure
	}
	return stepContext.openTree(directory)
}

// TreeUnderTest opens the tree whose code a step runs as the thing under test, through a handle rooted at it, which
// the step closes. Built from the base, with STEWARD_CANDIDATE naming the candidate, that is the candidate's tree as
// CandidateTree copies it, since the checkout then holds the base's tree and running the code there would judge the
// base. On any other run it is the checkout, which holds the candidate's tree, or is the tree to judge when
// STEWARD_CANDIDATE is unset, so nothing is copied. A tree that can't be copied or opened answers as CandidateTree's
// does, and ends the run that way. A tool that runs the candidate's code there asks RunTool for it with Tool.UnderTest.
func (stepContext *Context) TreeUnderTest() (*os.Root, error) {
	directory, failure := stepContext.underTestDirectory()
	if failure != nil {
		return nil, failure
	}
	return stepContext.openTree(directory)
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

// underTestDirectory is the directory of the tree TreeUnderTest opens: the candidate's copied tree when the steward was
// built from the base and a candidate is named, and the checkout otherwise.
func (stepContext *Context) underTestDirectory() (string, error) {
	if stepContext.Inputs.BuiltFrom != BuiltFromBase {
		return stepContext.WorkingDirectory, nil
	}
	return stepContext.candidateDirectory()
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

// copyOnce copies candidate's tree read-only, with its submodules, into a scratch directory of the run's own. What the
// tree or the history gets wrong refuses the run, and what the machine can't write, or a history behind the candidate,
// holds it for later.
func (copied *candidateTreeCopy) copyOnce(stepContext *Context, candidate string) error {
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
	directory := filepath.Join(scratch, "candidate")
	_, failure = copyTree(gitDirectory, candidate, directory, treeCopyOptions{bounds: copiedTreeBounds, readOnly: true, submodules: true})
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
	copied.directory = directory
	stepContext.run.addCopiedRoots(rootsOf(directory))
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
