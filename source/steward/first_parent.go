package steward

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/system-inc/steward-go/source/report"
)

// FirstParentStepName names the steward's own step that holds an Integrate run's or a Preview's change to its base. A
// project's own step may not take it, since a report holds each step name once.
const FirstParentStepName = "FirstParent"

// firstParentDescription says what the FirstParent step checks, for --help and describe's declaration, and that
// it is the library's own rather than the project's.
const firstParentDescription = "the library's own step, run on Integrate or Preview with STEWARD_BASE_COMMIT set and on no other run: the change's first parent is that base"

// firstParentStep is the step the library runs on Integrate or Preview with a base, first in Preflight: the merge the
// runner made is judged only when the change is that merge, so a change made on anything but the base fails rather than
// being judged as though it were the merge.
func firstParentStep() Step {
	return Step{Name: FirstParentStepName, Phase: report.PhasePreflight, Description: firstParentDescription, Run: checkFirstParent}
}

// orderedSteps are a command's steps in the order they run: phase order, the project's own order within a phase,
// the library's FirstParent first in Preflight when withFirstParent says it runs, the library's Secrets next in
// Preflight, ahead of the project's own, when secrets holds any pattern, and the library's Generated first in Check
// when generators holds any; secrets and generators hold any for verify alone. FirstParent and Secrets still run after
// a Prepare step, since steps run in phase order whoever wrote them.
func orderedSteps(held *Command, withFirstParent bool, generators []Generator, secrets []string) []Step {
	steps := slices.Clone(held.Steps)
	if len(generators) > 0 {
		steps = slices.Insert(steps, 0, generatedStep(generators))
	}
	if len(secrets) > 0 {
		steps = slices.Insert(steps, 0, secretsStep(secrets))
	}
	if withFirstParent {
		steps = slices.Insert(steps, 0, firstParentStep())
	}
	// A stable sort keeps the project's own order within a phase.
	slices.SortStableFunc(steps, func(first Step, second Step) int {
		return phaseIndex(first.Phase) - phaseIndex(second.Phase)
	})
	return steps
}

// checkFirstParent passes when the change's first parent is STEWARD_BASE_COMMIT, reading the change from git's own
// files. The change is STEWARD_CHANGE_COMMIT, or the checkout's HEAD when that is unset, and its history is
// STEWARD_GIT_REPOSITORY's, or the checkout's when that is unset. A change it can't read is a refusal, never a pass.
func checkFirstParent(stepContext *Context) error {
	base := stepContext.BaseCommit()
	// The step runs only with a base, and says so rather than read a nil one should that ever change.
	if base == nil {
		return Refuse(VariableBaseCommit + " is unset, and the first parent check needs the base to hold the change to")
	}
	judged, failure := readChangeHistory(stepContext)
	if failure != nil {
		return failure
	}
	parent, failure := readFirstParent(judged.gitDirectory, judged.change)
	if failure != nil {
		return Refuse(fmt.Sprintf("the change %s can't be read from %s: %v", judged.change, judged.source, failure))
	}
	if parent == nil {
		return fmt.Errorf("the change %s has no parent, and %s is %s, so it isn't a merge made on the base", judged.change, VariableBaseCommit, *base)
	}
	if *parent != *base {
		return fmt.Errorf("the change %s has the first parent %s, and %s is %s, so it isn't the merge made on the base", judged.change, *parent, VariableBaseCommit, *base)
	}
	return nil
}

// historyGitDirectory is the git directory STEWARD_GIT_REPOSITORY names, read from the project's root when relative:
// the .git of a checkout, or the directory itself when it is a bare repository.
func historyGitDirectory(root string, history string) string {
	if !filepath.IsAbs(history) {
		history = filepath.Join(root, history)
	}
	if gitDirectory, found := gitDirectoryOf(history); found {
		return gitDirectory
	}
	return history
}

// changeBehind is the hold for a change STEWARD_GIT_REPOSITORY's repository doesn't hold
// (libraries/nexus/source/steward/contract/Commands.md, Inputs): the runner names the change from its own merge,
// so a history that is a repository and lacks it is the runner's copy of the history behind, never the change, and
// another try may pass. It is nil when the history is unset, isn't a repository, holds the change, or can't be
// looked in, each read and refused as before.
func changeBehind(root string, history *string, change string) error {
	if history == nil {
		return nil
	}
	return historyBehind(newObjectStore(historyGitDirectory(root, *history)), "the change", change)
}

// historyBehind is the hold for a commit the runner named that store, STEWARD_GIT_REPOSITORY's, doesn't hold: the
// runner's copy of the history is behind it, and another try may pass. Named says which commit it is, in words. It is
// nil when the store isn't a directory, holds the commit, or can't be looked in, each read and refused by its caller.
func historyBehind(store objectStore, named string, commit string) error {
	if information, failure := os.Stat(store.directory); failure != nil || !information.IsDir() {
		return nil
	}
	if held, failure := store.holds(commit); failure != nil || held {
		return nil
	}
	return NotNow(fmt.Sprintf(
		"%s doesn't hold %s %s, so the runner's copy of the history is behind it",
		VariableGitRepository, named, commit,
	))
}
