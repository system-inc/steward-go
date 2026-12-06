package steward

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
)

// candidateTreeLay is a run's lay of the candidate's tree: made once, on the first step that asks, and shared by
// every step that asks after it, the refusal included when it couldn't be laid.
type candidateTreeLay struct {
	mutex sync.Mutex
	asked bool
	// scratch is the run's own directory the tree is laid under, empty when none was made, and directory the tree.
	scratch   string
	directory string
	failure   error
}

// Candidate is the commit the runner handed to judge, STEWARD_CANDIDATE, and whether it handed one. With none, what a
// step judges is the checkout itself, as CandidateTree opens it.
func (stepContext *Context) Candidate() (string, bool) {
	if stepContext.Inputs.Candidate == nil {
		return "", false
	}
	return *stepContext.Inputs.Candidate, true
}

// CandidateTree opens the tree the run judges (libraries/nexus/source/steward/contract/Commands.md, Inputs, Where a
// candidate is laid) through a handle rooted at it, which the step closes. With no STEWARD_CANDIDATE it is the
// checkout. With one, the steward lays the candidate's tree on the first step that asks, from git's own objects in the
// run's history, into the run's own scratch outside the checkout, and every step that asks after shares it; the run
// removes it as it ends. That tree holds the contract's walls: nothing in it is writable, so a step that runs the
// candidate's code can't change what a later step judges, and a step that needs to write copies what it needs into its
// own scratch; every read through the handle stays inside it, so a link out of the tree reads nothing outside; a path
// with a . or .. part, two paths a disk folding case takes for one, and a lay past its bounds (LaidTreeFilesMost,
// LaidTreeBytesMost, LaidTreePathBytesMost, LaidTreeDepthMost) are refused, naming them; and each submodule is laid at
// the candidate's gitlink from its git directory in the history, a commit it doesn't hold refused and never fetched. A
// candidate the history doesn't hold is refused, naming it. A refusal is for the step to return, which ends the run
// Refused.
//
// Root.Name is the tree's directory, for a tool the step runs on it; such a tool reads it unrooted, so a step running
// the candidate's own code there names it as the thing under test.
func (stepContext *Context) CandidateTree() (*os.Root, error) {
	directory := stepContext.WorkingDirectory
	if _, laid := stepContext.Candidate(); laid {
		var failure error
		if directory, failure = stepContext.run.candidateTree.lay(stepContext); failure != nil {
			return nil, failure
		}
	}
	root, failure := os.OpenRoot(directory)
	if failure != nil {
		return nil, Refuse(fmt.Sprintf("the tree to judge can't be opened: %v", unwrapPath(failure)))
	}
	return root, nil
}

// lay answers the directory the candidate's tree is laid in, laying it on the first ask.
func (laid *candidateTreeLay) lay(stepContext *Context) (string, error) {
	laid.mutex.Lock()
	defer laid.mutex.Unlock()
	if !laid.asked {
		laid.asked = true
		laid.failure = laid.layOnce(stepContext)
	}
	return laid.directory, laid.failure
}

// layOnce lays STEWARD_CANDIDATE's tree read-only, with its submodules, into a scratch directory of the run's own,
// refusing a history that can't be read, a candidate it doesn't hold, and a tree that can't be laid.
func (laid *candidateTreeLay) layOnce(stepContext *Context) error {
	candidate, _ := stepContext.Candidate()
	gitDirectory, source, found := stepGitDirectory(stepContext)
	if !found {
		return Refuse(fmt.Sprintf("the checkout holds no git directory and %s is unset, so the candidate %s can't be laid", VariableHistory, candidate))
	}
	read, failure := openGitDirectory(gitDirectory)
	if failure != nil {
		return Refuse(fmt.Sprintf("the history can't be read from %s: %v", source, failure))
	}
	if _, failure := read.store.readCommit(candidate); failure != nil {
		if errors.Is(failure, fs.ErrNotExist) {
			return Refuse(fmt.Sprintf("%s is %s, a commit %s doesn't hold, so its tree can't be laid", VariableCandidate, candidate, source))
		}
		return Refuse(fmt.Sprintf("the candidate %s can't be read from %s: %v", candidate, source, failure))
	}
	scratch, failure := os.MkdirTemp("", "steward-candidate-")
	if failure != nil {
		return Refuse(fmt.Sprintf("a scratch directory for the candidate's tree couldn't be made: %v", unwrapPath(failure)))
	}
	laid.scratch = scratch
	directory := filepath.Join(scratch, "tree")
	_, failure = layTree(read, candidate, directory, treeLayOptions{bounds: laidTreeBounds, readOnly: true, gitDirectory: gitDirectory})
	var unread *unreadHistory
	switch {
	case errors.As(failure, &unread):
		return Refuse(fmt.Sprintf("the history of the candidate %s can't be read from %s: %v", candidate, source, unread.failure))
	case failure != nil:
		return Refuse(fmt.Sprintf("the candidate %s can't be laid: %v", candidate, failure))
	}
	laid.directory = directory
	return nil
}

// remove removes the laid tree and its scratch, when one was made. A step the deadline cut off may still be reading
// it, and reads nothing after.
func (laid *candidateTreeLay) remove() error {
	laid.mutex.Lock()
	defer laid.mutex.Unlock()
	if laid.scratch == "" {
		return nil
	}
	return removeLaidTree(laid.scratch)
}
