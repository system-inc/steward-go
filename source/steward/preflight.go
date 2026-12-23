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
// that can't be integrated stops in seconds, before the slow work. Each reads the change as FirstParent does, from
// git's own files with no git on the machine: the commit judged (commitJudged), its history STEWARD_GIT_REPOSITORY's,
// or the checkout's when that is unset. A history the reader can't read whole is a
// refusal, never a pass, since the runner handed it; what the change itself records is the change's, and a check it
// breaks fails.

// notHeldDescription, pinnedDescription and subjectsDescription say what each step of the kit checks, for --help and
// describe's declaration.
const (
	notHeldDescription  = "the library's preflight check that the base doesn't already hold the change: it is neither the base nor one of its ancestors, and its tree isn't the base's, so integrating it changes something"
	pinnedDescription   = "the library's preflight check that every submodule the change's .gitmodules names is recorded in its tree as a gitlink, pinned to a commit"
	subjectsDescription = "the library's preflight check that every commit the change brings, reachable from it and not from the base, has a subject the project's rule accepts"
)

// NotHeldByBase is a Preflight step, named name, that fails a change the base already holds, so a change that
// integrates nothing stops before anything judges it. The base holds the change when the change is the base or one
// of its ancestors, or when the change's tree is the base's: integrating it would change no file, every change it
// makes being on the base already by another road, as a merge of a branch the base has already taken is. Whether the
// change is an ancestor is answered exactly, whatever the commits' clocks say: with no walk on an Integrate run, whose
// change has the base as a parent; by a walk in time order where that walk proves it; and otherwise by reading the
// base's whole history, which the step's output says. It needs STEWARD_BASE_COMMIT and refuses without it, naming it.
func NotHeldByBase(name string) Step {
	return Step{Name: name, Phase: report.PhasePreflight, Description: notHeldDescription, Run: checkNotHeldByBase}
}

// SubmodulesPinned is a Preflight step, named name, that fails a change recording a submodule its .gitmodules
// names as anything but a gitlink, mode 160000: a symlink or a directory staged in the submodule's place, or nothing
// at all. A gitlink is what pins the commit the submodule is built at, and with none a checkout of the change
// holds no submodule there, whatever the disk the change was made on held. It reads the change's tree, never the
// disk, and a change with no .gitmodules names no submodule and passes.
func SubmodulesPinned(name string) Step {
	return Step{Name: name, Phase: report.PhasePreflight, Description: pinnedDescription, Run: checkSubmodulesPinned}
}

// BroughtCommit is one commit a change brings to its base, as a SubjectRule reads it.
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

// SubjectsFit is a Preflight step, named name, that holds every commit the change brings to the project's own rule, and
// fails naming each commit that breaks it, with its subject and the rule's reason, so one run says everything to fix.
// The commits the change brings are those reachable from it and not from the base, the change itself among them. The
// answer doesn't depend on the commits' clocks: they are found by a walk in time order, which reads as far as what the
// change brings, and a refusal is confirmed by reading the base's whole history, which the step's output says, so only
// a run about to fail pays for it. It needs STEWARD_BASE_COMMIT and refuses without it, naming it.
func SubjectsFit(name string, rule SubjectRule) Step {
	return Step{Name: name, Phase: report.PhasePreflight, Description: subjectsDescription, Run: func(stepContext *Context) error {
		return checkSubjectsFit(stepContext, rule)
	}}
}

// changeHistory is the change a step judges and the store its history is read from.
type changeHistory struct {
	change       string
	gitDirectory string
	// source names where the history was read, for a refusal's words: the checkout's, or STEWARD_GIT_REPOSITORY's.
	source string
}

// readChangeHistory finds the change and its history: the commit judged (commitJudged), in STEWARD_GIT_REPOSITORY's
// repository, or the checkout's when that is unset. Either missing is a refusal, but for a change
// STEWARD_GIT_REPOSITORY's repository is behind on, which holds the run.
func readChangeHistory(stepContext *Context) (changeHistory, error) {
	change, failure := commitJudged(stepContext)
	if failure != nil {
		return changeHistory{}, failure
	}
	gitDirectory, source, found := stepGitDirectory(stepContext)
	if !found {
		return changeHistory{}, Refuse(fmt.Sprintf("the checkout holds no git directory and %s is unset, so the change %s can't be read", VariableGitRepository, change))
	}
	if behind := changeBehind(stepContext.WorkingDirectory, stepContext.GitRepository(), change); behind != nil {
		return changeHistory{}, behind
	}
	return changeHistory{change: change, gitDirectory: gitDirectory, source: source}, nil
}

// commitJudged is the commit a step reads as the change (libraries/nexus/source/steward/contract/Commands.md, Inputs):
// STEWARD_CHANGE_COMMIT when it is set. Otherwise, on a run that judges the base itself, a Warm, a ReleaseCandidate or
// a Local run of one commit, it is STEWARD_BASE_COMMIT when that is set, since the runner names the commit there and
// may lay its tree with no .git to read a HEAD from. Otherwise it is the checkout's HEAD. An Integrate or a Preview
// never takes its base as the change, since the base is what the change's first parent must be, and an Integrated run
// judges the checkout it integrated. Finding none is a refusal naming each variable that would have named the commit.
func commitJudged(stepContext *Context) (string, error) {
	if change := stepContext.changeCommitInput(); change != nil {
		return *change, nil
	}
	judgesBase := judgesBaseWithoutChange(stepContext.RunReason())
	if judgesBase {
		if base := stepContext.BaseCommit(); base != nil {
			return *base, nil
		}
	}
	if head := readHead(stepContext.WorkingDirectory); head != nil {
		return *head, nil
	}
	if judgesBase {
		return "", Refuse(fmt.Sprintf("%s and %s are unset and the checkout's HEAD can't be read, so there is no commit to judge", VariableChangeCommit, VariableBaseCommit))
	}
	return "", Refuse(fmt.Sprintf("%s is unset and the checkout's HEAD can't be read, so there is no change to judge", VariableChangeCommit))
}

// judgedCommitOf is the commit a run judges, the first of these it can read: STEWARD_CHANGE_COMMIT, where one set and
// unreadable names none, since the runner asked for another than the checkout's; the checkout's HEAD; and
// STEWARD_BASE_COMMIT, only on a run that judges the base itself, whose tree a runner may lay with no .git.
func judgedCommitOf(environment Environment, inputs Inputs) *string {
	if _, changeNamed := environment.variable(VariableChangeCommit); changeNamed {
		return inputs.ChangeCommit
	}
	if head := readHead(environment.WorkingDirectory); head != nil {
		return head
	}
	if judgesBaseWithoutChange(inputs.RunReason) {
		return inputs.BaseCommit
	}
	return nil
}

// judgesBaseWithoutChange says whether a run for reason that names no change judges STEWARD_BASE_COMMIT itself when that
// is set: a Warm, a ReleaseCandidate or a Local run of one commit.
func judgesBaseWithoutChange(reason report.RunReason) bool {
	switch reason {
	case report.RunReasonWarm, report.RunReasonReleaseCandidate, report.RunReasonLocal:
		return true
	}
	return false
}

// stepGitDirectory is the git directory a step reads history from: STEWARD_GIT_REPOSITORY's, or the checkout's when
// that is unset, and source names which for a refusal's words. found is false when neither names one.
func stepGitDirectory(stepContext *Context) (gitDirectory string, source string, found bool) {
	if repository := stepContext.GitRepository(); repository != nil {
		return historyGitDirectory(stepContext.WorkingDirectory, *repository), VariableGitRepository, true
	}
	gitDirectory, found = gitDirectoryOf(stepContext.WorkingDirectory)
	return gitDirectory, "the checkout's history", found
}

// unreadable is the refusal for a history that doesn't read whole: the runner handed it, so it judged nothing.
func (judged changeHistory) unreadable(failure error) error {
	return Refuse(fmt.Sprintf("the history of the change %s can't be read from %s: %v", judged.change, judged.source, failure))
}

// requireBase answers the base, or a refusal naming STEWARD_BASE_COMMIT for a step that needs one.
func requireBase(stepContext *Context, purpose string) (string, error) {
	base := stepContext.BaseCommit()
	if base == nil {
		return "", Refuse(fmt.Sprintf("%s is unset, and %s needs the base", VariableBaseCommit, purpose))
	}
	return *base, nil
}

// checkNotHeldByBase is NotHeldByBase's work.
func checkNotHeldByBase(stepContext *Context) error {
	base, failure := requireBase(stepContext, "the check that the base doesn't already hold the change")
	if failure != nil {
		return failure
	}
	judged, failure := readChangeHistory(stepContext)
	if failure != nil {
		return failure
	}
	if judged.change == base {
		return fmt.Errorf("the change %s is the base itself, so integrating it changes nothing", judged.change)
	}
	walk, failure := readCommitWalk(judged.gitDirectory)
	if failure != nil {
		return judged.unreadable(failure)
	}
	changeCommit, failure := walk.store.readCommit(judged.change)
	if failure != nil {
		return judged.unreadable(failure)
	}
	baseCommit, failure := walk.store.readCommit(base)
	if failure != nil {
		return judged.unreadable(failure)
	}
	if changeCommit.tree == baseCommit.tree {
		return fmt.Errorf("the change %s has the tree of the base %s, so integrating it changes nothing: every change it makes is on the base already", judged.change, base)
	}
	// A change made on the base has it as a parent, and no commit is an ancestor of its own parent, so there is
	// nothing to walk.
	if slices.Contains(changeCommit.parents, base) {
		return nil
	}
	reached, wholeHistory, failure := walk.holds(base, judged.change)
	if wholeHistory {
		fmt.Fprintf(stepContext.StandardOutput, "%s: the walk in time order can't prove whether the base %s holds the change %s, which forked from its line, so the base's whole history was read\n",
			stepContext.step.Name, base, judged.change)
	}
	if failure != nil {
		return judged.unreadable(failure)
	}
	if reached {
		return fmt.Errorf("the base %s already holds the change %s, one of its ancestors, so integrating it changes nothing", base, judged.change)
	}
	return nil
}

// checkSubmodulesPinned is SubmodulesPinned's work.
func checkSubmodulesPinned(stepContext *Context) error {
	judged, failure := readChangeHistory(stepContext)
	if failure != nil {
		return failure
	}
	store := newObjectStore(judged.gitDirectory)
	commit, failure := store.readCommit(judged.change)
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
		return fmt.Errorf("the change %s records .gitmodules as %s, not a file, so git reads no submodule from it", judged.change, describedMode(declared.mode))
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
		return fmt.Errorf("the change %s holds a .gitmodules git can't read: %w", judged.change, failure)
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
		return fmt.Errorf("the change %s records submodules its .gitmodules names as something other than a gitlink (mode %s), so no commit pins them:\n%s",
			judged.change, gitlinkMode, strings.Join(unpinned, "\n"))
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
	base, failure := requireBase(stepContext, "the subjects check, to know which commits the change brings,")
	if failure != nil {
		return failure
	}
	judged, failure := readChangeHistory(stepContext)
	if failure != nil {
		return failure
	}
	walk, failure := readCommitWalk(judged.gitDirectory)
	if failure != nil {
		return judged.unreadable(failure)
	}
	brought, failure := broughtCommits(walk, judged.change, base)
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
	// The walk in time order names every commit the change brings, so when all of them fit, so do those the
	// change truly brings. It can also name one the base holds, so a refusal is confirmed by the whole history's
	// walk before the step fails.
	fmt.Fprintf(stepContext.StandardOutput, "%s: the rule refuses %d of the commits the walk in time order found the change %s bringing, so the base %s's whole history was read to confirm the change brings them\n",
		stepContext.step.Name, len(refused), judged.change, base)
	exact, failure := walk.exactBrought(judged.change, base)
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

// broughtCommits are the commits the walk in time order finds reachable from change and not from base: the
// change first, then the others in the order the walk meets them, the newest committer time first. It reads as far
// as what the change brings and where it forked, not the base's whole history. It holds every commit the change
// brings, and with a clock gone wrong it can hold one the base holds too, which commitWalk.exactBrought tells apart.
func broughtCommits(walk commitWalk, change string, base string) ([]BroughtCommit, error) {
	painted, failure := walk.paint(change, base)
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
