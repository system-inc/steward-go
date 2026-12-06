package steward

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/system-inc/steward-go/source/report"
)

// The preflight kit: steps a project adds to its Preflight phase, beside the library's own FirstParent, so a change
// that can't land stops in seconds, before the slow work. Each reads the candidate as FirstParent does, from git's own
// files with no git on the machine: STEWARD_CANDIDATE, or the checkout's HEAD when that is unset, its history
// STEWARD_HISTORY's, or the checkout's when that is unset. A history the reader can't read whole is a refusal, never
// a pass, since the runner handed it; what the candidate itself records is the change's, and a check it breaks
// fails.

// notHeldDescription, pinnedDescription and subjectsDescription say what each step of the kit checks, for --help and
// explain's declaration.
const (
	notHeldDescription  = "the library's preflight check that the base doesn't already hold the candidate: it is neither the base nor one of its ancestors, and its tree isn't the base's, so landing it changes something"
	pinnedDescription   = "the library's preflight check that every submodule the candidate's .gitmodules names is recorded in its tree as a gitlink, pinned to a commit"
	subjectsDescription = "the library's preflight check that every commit the candidate brings, reachable from it and not from the base, has a subject the project's rule accepts"
)

// NotHeldByBase is a Preflight step, named name, that fails a candidate the base already holds, so a change that
// lands nothing stops before anything judges it. The base holds the candidate when the candidate is the base or one
// of its ancestors, or when the candidate's tree is the base's: landing it would change no file, every change it
// makes being on the base already by another road, as a merge of a branch the base has already taken is. Whether the
// candidate is an ancestor is answered exactly, whatever the commits' clocks say: with no walk on a Land, whose
// candidate has the base as a parent; by a walk in time order where that walk proves it; and otherwise by reading the
// base's whole history, which the step's output says. It needs STEWARD_BASE and refuses without it, naming it.
func NotHeldByBase(name string) Step {
	return Step{Name: name, Phase: report.PhasePreflight, Description: notHeldDescription, Run: checkNotHeldByBase}
}

// SubmodulesPinned is a Preflight step, named name, that fails a candidate recording a submodule its .gitmodules
// names as anything but a gitlink, mode 160000: a symlink or a directory staged in the submodule's place, or nothing
// at all. A gitlink is what pins the commit the submodule is built at, and with none a checkout of the candidate
// holds no submodule there, whatever the disk the change was made on held. It reads the candidate's tree, never the
// disk, and a candidate with no .gitmodules names no submodule and passes.
func SubmodulesPinned(name string) Step {
	return Step{Name: name, Phase: report.PhasePreflight, Description: pinnedDescription, Run: checkSubmodulesPinned}
}

// BroughtCommit is one commit a candidate brings to its base, as a SubjectRule reads it.
type BroughtCommit struct {
	// Name is the commit's full name, 40 lowercase hex digits.
	Name string
	// Parents are its parents in order. A merge has more than one, and a rule that holds a merge to other words
	// than a commit of its own tells them apart by these.
	Parents []string
	// Subject is the first paragraph of its message, its lines joined by spaces, as git log's %s prints it.
	Subject string
	// Message is its whole message, as the commit holds it.
	Message string
}

// SubjectRule is a project's rule for its commits' subjects: it answers why a commit's subject breaks the rule, or
// empty when it fits.
type SubjectRule func(commit BroughtCommit) string

// SubjectsFit is a Preflight step, named name, that holds every commit the candidate brings to the project's own
// rule, and fails naming each commit that breaks it, with its subject and the rule's reason, so one run says
// everything to fix. The commits the candidate brings are those reachable from it and not from the base, the
// candidate itself among them. The answer doesn't depend on the commits' clocks: they are found by a walk in time
// order, which reads as far as what the candidate brings, and a refusal is confirmed by reading the base's whole
// history, which the step's output says, so only a run about to fail pays for it. It needs STEWARD_BASE and refuses
// without it, naming it.
func SubjectsFit(name string, rule SubjectRule) Step {
	return Step{Name: name, Phase: report.PhasePreflight, Description: subjectsDescription, Run: func(stepContext *Context) error {
		return checkSubjectsFit(stepContext, rule)
	}}
}

// candidateHistory is the candidate a step judges and the store its history is read from.
type candidateHistory struct {
	candidate    string
	gitDirectory string
	// source names where the history was read, for a refusal's words: the checkout's, or STEWARD_HISTORY's.
	source string
}

// readCandidateHistory finds the candidate and its history: STEWARD_CANDIDATE, or the checkout's HEAD when that is
// unset, in STEWARD_HISTORY's repository, or the checkout's when that is unset. Either missing is a refusal, but for a
// candidate STEWARD_HISTORY's repository is behind on, which holds the run.
func readCandidateHistory(stepContext *Context) (candidateHistory, error) {
	candidate := stepContext.Inputs.Candidate
	if candidate == nil {
		candidate = readHead(stepContext.WorkingDirectory)
	}
	if candidate == nil {
		return candidateHistory{}, Refuse(fmt.Sprintf("%s is unset and the checkout's HEAD can't be read, so there is no candidate to judge", VariableCandidate))
	}
	gitDirectory, source, found := stepGitDirectory(stepContext)
	if !found {
		return candidateHistory{}, Refuse(fmt.Sprintf("the checkout holds no git directory and %s is unset, so the candidate %s can't be read", VariableHistory, *candidate))
	}
	if behind := candidateBehind(stepContext.WorkingDirectory, stepContext.Inputs.History, *candidate); behind != nil {
		return candidateHistory{}, behind
	}
	return candidateHistory{candidate: *candidate, gitDirectory: gitDirectory, source: source}, nil
}

// stepGitDirectory is the git directory a step reads history from: STEWARD_HISTORY's, or the checkout's when that is
// unset, and source names which for a refusal's words. found is false when neither names one.
func stepGitDirectory(stepContext *Context) (gitDirectory string, source string, found bool) {
	if stepContext.Inputs.History != nil {
		return historyGitDirectory(stepContext.WorkingDirectory, *stepContext.Inputs.History), VariableHistory, true
	}
	gitDirectory, found = gitDirectoryOf(stepContext.WorkingDirectory)
	return gitDirectory, "the checkout's history", found
}

// unreadable is the refusal for a history that doesn't read whole: the runner handed it, so it judged nothing.
func (judged candidateHistory) unreadable(failure error) error {
	return Refuse(fmt.Sprintf("the history of the candidate %s can't be read from %s: %v", judged.candidate, judged.source, failure))
}

// requireBase answers the base, or a refusal naming STEWARD_BASE for a step that needs one.
func requireBase(stepContext *Context, purpose string) (string, error) {
	if stepContext.Inputs.Base == nil {
		return "", Refuse(fmt.Sprintf("%s is unset, and %s needs the base", VariableBase, purpose))
	}
	return *stepContext.Inputs.Base, nil
}

// checkNotHeldByBase is NotHeldByBase's work.
func checkNotHeldByBase(stepContext *Context) error {
	base, failure := requireBase(stepContext, "the check that the base doesn't already hold the candidate")
	if failure != nil {
		return failure
	}
	judged, failure := readCandidateHistory(stepContext)
	if failure != nil {
		return failure
	}
	if judged.candidate == base {
		return fmt.Errorf("the candidate %s is the base itself, so landing it changes nothing", judged.candidate)
	}
	walk, failure := readCommitWalk(judged.gitDirectory)
	if failure != nil {
		return judged.unreadable(failure)
	}
	candidateCommit, failure := walk.store.readCommit(judged.candidate)
	if failure != nil {
		return judged.unreadable(failure)
	}
	baseCommit, failure := walk.store.readCommit(base)
	if failure != nil {
		return judged.unreadable(failure)
	}
	if candidateCommit.tree == baseCommit.tree {
		return fmt.Errorf("the candidate %s has the tree of the base %s, so landing it changes nothing: every change it makes is on the base already", judged.candidate, base)
	}
	// A candidate made on the base has it as a parent, and no commit is an ancestor of its own parent, so there is
	// nothing to walk.
	if slices.Contains(candidateCommit.parents, base) {
		return nil
	}
	reached, wholeHistory, failure := walk.holds(base, judged.candidate)
	if wholeHistory {
		fmt.Fprintf(stepContext.StandardOutput, "%s: the walk in time order can't prove whether the base %s holds the candidate %s, which forked from its line, so the base's whole history was read\n",
			stepContext.step.Name, base, judged.candidate)
	}
	if failure != nil {
		return judged.unreadable(failure)
	}
	if reached {
		return fmt.Errorf("the base %s already holds the candidate %s, one of its ancestors, so landing it changes nothing", base, judged.candidate)
	}
	return nil
}

// checkSubmodulesPinned is SubmodulesPinned's work.
func checkSubmodulesPinned(stepContext *Context) error {
	judged, failure := readCandidateHistory(stepContext)
	if failure != nil {
		return failure
	}
	store := newObjectStore(judged.gitDirectory)
	commit, failure := store.readCommit(judged.candidate)
	if failure != nil {
		return judged.unreadable(failure)
	}
	declared, found, failure := store.entryAt(commit.tree, ".gitmodules")
	if failure != nil {
		return judged.unreadable(failure)
	}
	if !found {
		return nil
	}
	if declared.mode != "100644" && declared.mode != "100755" {
		return fmt.Errorf("the candidate %s records .gitmodules as %s, not a file, so git reads no submodule from it", judged.candidate, describedMode(declared.mode))
	}
	kind, content, failure := store.read(declared.object)
	if failure != nil {
		return judged.unreadable(failure)
	}
	if kind != objectBlob {
		return judged.unreadable(fmt.Errorf("its .gitmodules is recorded as a file and names the %s %s", objectKindWords[kind], declared.object))
	}
	submodules, failure := readSubmodules(content)
	if failure != nil {
		return fmt.Errorf("the candidate %s holds a .gitmodules git can't read: %w", judged.candidate, failure)
	}
	unpinned := []string{}
	for _, submodule := range submodules {
		entry, found, failure := store.entryAt(commit.tree, submodule.path)
		if failure != nil {
			return judged.unreadable(failure)
		}
		switch {
		case !found:
			unpinned = append(unpinned, fmt.Sprintf("  %s: nothing is recorded there", submodule.path))
		case entry.mode != gitlinkMode:
			unpinned = append(unpinned, fmt.Sprintf("  %s: recorded as %s", submodule.path, describedMode(entry.mode)))
		}
	}
	if len(unpinned) > 0 {
		return fmt.Errorf("the candidate %s records submodules its .gitmodules names as something other than a gitlink (mode %s), so no commit pins them:\n%s",
			judged.candidate, gitlinkMode, strings.Join(unpinned, "\n"))
	}
	return nil
}

// describedMode says what a tree's mode records, in words and its digits.
func describedMode(mode string) string {
	switch {
	case mode == gitlinkMode:
		return "a gitlink, mode " + mode
	case isTreeMode(mode):
		return "a directory, mode " + mode
	case mode == "120000":
		return "a symlink, mode " + mode
	case mode == "100644" || mode == "100755":
		return "a file, mode " + mode
	}
	return "mode " + mode
}

// checkSubjectsFit is SubjectsFit's work.
func checkSubjectsFit(stepContext *Context, rule SubjectRule) error {
	if rule == nil {
		return Refuse("the subjects check was given no rule, so there is nothing to hold the subjects to")
	}
	base, failure := requireBase(stepContext, "the subjects check, to know which commits the candidate brings,")
	if failure != nil {
		return failure
	}
	judged, failure := readCandidateHistory(stepContext)
	if failure != nil {
		return failure
	}
	walk, failure := readCommitWalk(judged.gitDirectory)
	if failure != nil {
		return judged.unreadable(failure)
	}
	brought, failure := broughtCommits(walk, judged.candidate, base)
	if failure != nil {
		return judged.unreadable(failure)
	}
	refused := map[string]string{}
	for _, commit := range brought {
		if why := rule(commit); why != "" {
			refused[commit.Name] = why
		}
	}
	if len(refused) == 0 {
		return nil
	}
	// The walk in time order names every commit the candidate brings, so when all of them fit, so do those the
	// candidate truly brings. It can also name one the base holds, so a refusal is confirmed by the whole history's
	// walk before the step fails.
	fmt.Fprintf(stepContext.StandardOutput, "%s: the rule refuses %d of the commits the walk in time order found the candidate %s bringing, so the base %s's whole history was read to confirm the candidate brings them\n",
		stepContext.step.Name, len(refused), judged.candidate, base)
	exact, failure := walk.exactBrought(judged.candidate, base)
	if failure != nil {
		return judged.unreadable(failure)
	}
	broken := false
	for _, commit := range exact {
		why, isRefused := refused[commit.Name]
		if !isRefused {
			continue
		}
		broken = true
		message := fmt.Sprintf("the commit %s, %q, breaks the project's rule for subjects: %s", commit.Name, commit.Subject, why)
		if written := stepContext.Failure(report.Failure{Message: message}); written != nil {
			return written
		}
	}
	if broken {
		return ErrStepFailed
	}
	return nil
}

// broughtCommits are the commits the walk in time order finds reachable from candidate and not from base: the
// candidate first, then the others in the order the walk meets them, the newest committer time first. It reads as far
// as what the candidate brings and where it forked, not the base's whole history. It holds every commit the candidate
// brings, and with a clock gone wrong it can hold one the base holds too, which commitWalk.exactBrought tells apart.
func broughtCommits(walk commitWalk, candidate string, base string) ([]BroughtCommit, error) {
	painted, failure := walk.paint(candidate, base)
	if failure != nil {
		return nil, failure
	}
	return painted.brought, nil
}

// subjectOf is a message's subject as git log's %s prints it: blank lines before it skipped, then the lines of its
// first paragraph, each without the space at its end, joined by spaces.
func subjectOf(message string) string {
	lines := strings.Split(message, "\n")
	subject := []string{}
	for _, line := range lines {
		line = strings.TrimRight(line, " \t\v\f\r")
		if line == "" {
			if len(subject) > 0 {
				break
			}
			continue
		}
		subject = append(subject, line)
	}
	return strings.Join(subject, " ")
}

// commitWalk is a git directory's commits, walked from a commit to its parents: what FirstParent and the preflight kit
// read, apart from History, which reads files, trees and changes at a commit.
type commitWalk struct {
	store objectStore
	// shallow are the commits a shallow history holds without their parents, as its shallow file names them. A walk
	// stops at each, since their parents are no commits of this history's.
	shallow map[string]bool
}

// readCommitWalk opens a git directory's commits for a walk: its store, and the shallow file of a shallow one.
func readCommitWalk(gitDirectory string) (commitWalk, error) {
	read := commitWalk{store: newObjectStore(gitDirectory), shallow: map[string]bool{}}
	text, failure := os.ReadFile(filepath.Join(commonDirectoryOf(gitDirectory), "shallow"))
	if errors.Is(failure, fs.ErrNotExist) {
		return read, nil
	}
	if failure != nil {
		return commitWalk{}, fmt.Errorf("its shallow file: %w", unwrapPath(failure))
	}
	for line := range strings.Lines(string(text)) {
		commit := strings.TrimSuffix(line, "\n")
		if !isLowercaseHex(commit, 40) {
			return commitWalk{}, errors.New("its shallow file holds a line that isn't a commit, 40 lowercase hex digits")
		}
		read.shallow[commit] = true
	}
	return read, nil
}
