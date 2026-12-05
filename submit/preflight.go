package submit

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/system-inc/steward-go/steward"
)

// The preflight is the library's preflight kit run on the merge the runner would judge, before anything else, since
// it reads objects alone and answers in a tenth of a second. submit lays that merge as the merge queue lays a group,
// the head onto the newest of origin's base and the queue's groups on it, by `git merge-tree --write-tree` and `git
// commit-tree`, so only objects are written and no checkout, index or ref moves: the author's worktree is never
// touched. The merge's first parent is what it was laid onto, as the runner's merge has it.
//
// The kit then runs as a runner runs it, through steward.Run on a Land, the merge the candidate and what it was laid
// onto the base: the library's own FirstParent, then NotHeldByBase, SubmodulesPinned, and SubjectsFit when the project
// declares a rule, then the project's own Preflight steps, its scans of the merge. Each reads the merge from the worktree's own git directory, where commit-tree wrote it. The record
// such a run writes is kept back, as it is from a person's terminal, since submit writes none; the steps' lines and
// any failure are said on standard error.

// preflightIdentity is who makes the merge, set for that one git: a machine with no identity of its own still makes
// it, and the merge, an object no ref holds, names no one's account.
var preflightIdentity = map[string]string{
	"GIT_AUTHOR_NAME":     "submit preflight",
	"GIT_AUTHOR_EMAIL":    "preflight@submit.invalid",
	"GIT_COMMITTER_NAME":  "submit preflight",
	"GIT_COMMITTER_EMAIL": "preflight@submit.invalid",
}

// preflightSaid names the preflight on its verdict line by what it checks.
const preflightSaid = "the preflight: the merge onto the queue held to the library's preflight kit, its first parent, that it changes something, its submodules pinned and its subjects"

// The names the kit's steps run under in the preflight's verify.
const (
	notHeldStepName  = "NotHeldByBase"
	pinnedStepName   = "SubmodulesPinned"
	subjectsStepName = "SubjectsFit"
)

// merged is the merge the preflight judges: onto, its first parent, and ontoRef, the ref it was read from; head, the
// pull request's, its second; and merge itself.
type merged struct {
	onto    string
	ontoRef string
	head    string
	merge   string
}

// preflightCheck is the preflight as submit's first check, on the merge of head, to be pushed to branch and titled
// title, onto the queue.
func preflightCheck(session *session, declaration Declaration, environment steward.Environment, head string, branch string, title string) Check {
	return Check{Said: preflightSaid, Run: func(checking *Checking) (string, error) {
		laid, refusal, failure := layMerge(session, declaration.Base, head, branch, title)
		if failure != nil {
			return "", failure
		}
		if refusal != "" {
			return "", errors.New(refusal)
		}
		fmt.Fprintf(checking.StandardError, "submit: the preflight merged %s onto %s at %s as %s, as a merge group is laid\n", short(laid.head), laid.ontoRef, short(laid.onto), short(laid.merge))
		note := "onto " + short(laid.onto) + " (" + laid.ontoRef + ")"
		if declaration.Subjects == nil {
			note += ", subjects unchecked: the project declares no rule"
		}
		code := steward.Run(kitProject(declaration.Subjects, declaration.Preflight), []string{"verify"}, steward.Environment{
			StandardOutput:   checking.StandardError,
			StandardError:    checking.StandardError,
			Variables:        kitVariables(environment.Variables, laid),
			WorkingDirectory: session.root,
			// submit writes no record, so the run keeps its record back as it does from a person's terminal.
			StandardOutputIsTerminal: true,
			Now:                      environment.Now,
			Tools:                    environment.Tools,
		})
		if code != 0 {
			return note, fmt.Errorf("the preflight kit's verify of the merge %s exited %d, in its words above", short(laid.merge), code)
		}
		return note, nil
	}}
}

// kitProject holds verify with the library's preflight kit, SubjectsFit among it only when there is a rule, then
// the project's own steps. Steps run in phase order and keep their order within a phase, so a project's Preflight step
// runs after the kit's.
func kitProject(rule steward.SubjectRule, own []steward.Step) steward.Project {
	steps := []steward.Step{steward.NotHeldByBase(notHeldStepName), steward.SubmodulesPinned(pinnedStepName)}
	if rule != nil {
		steps = append(steps, steward.SubjectsFit(subjectsStepName, rule))
	}
	steps = append(steps, own...)
	return steward.Project{Name: "submit-preflight", Verify: &steward.Command{Steps: steps}}
}

// kitVariables are the variables the kit's Land of the merge runs with: the process's, so a project's step runs its
// programs as the author's shell would, with every STEWARD_ variable of the process's taken out, since it is the
// merge this run judges and not whatever a runner handed the shell, and the event, candidate and base set.
func kitVariables(process map[string]string, laid merged) map[string]string {
	variables := map[string]string{}
	for name, value := range process {
		if !strings.HasPrefix(name, "STEWARD_") {
			variables[name] = value
		}
	}
	variables[steward.VariableEvent] = string(steward.EventLand)
	variables[steward.VariableCandidate] = laid.merge
	variables[steward.VariableBase] = laid.onto
	return variables
}

// layMerge lays the merge the queue would make of head onto the newest by committer date of origin's base and the
// queue's groups on it, as the fetch left them, or says why it can't: no base fetched, or a merge that conflicts,
// naming its paths. Its message is a merge group's, `Merge pull request #0 from <branch>`, a blank line and the title,
// the number 0 since the pull request isn't open yet. It writes objects alone, never signed, whatever the account's
// configuration asks, since the merge is judged and then left for git to collect.
func layMerge(session *session, base string, head string, branch string, title string) (merged, string, error) {
	// Ties go to the base, by refname descending: a group that landed is the base's tip, the same commit, and names no
	// entry ahead.
	newest, failure := session.git("for-each-ref", "--sort=-refname", "--sort=-committerdate", "--count=1",
		"--format=%(refname)%09%(refname:short)", "refs/remotes/origin/"+base, "refs/remotes/origin/gh-readonly-queue/"+base+"/")
	if failure != nil {
		return merged{}, "", failure
	}
	full, ontoRef, found := strings.Cut(strings.TrimSpace(newest), "\t")
	if !found {
		return merged{}, fmt.Sprintf("neither origin's %s nor a group of the merge queue on it was fetched, so there is no base to merge onto", base), nil
	}
	onto, failure := session.git("rev-parse", "--verify", "--quiet", full+"^{commit}")
	if failure != nil {
		return merged{}, "", fmt.Errorf("reading %s: %w", ontoRef, failure)
	}
	onto = strings.TrimSpace(onto)
	tree, conflicts, failure := mergedTree(session, onto, head)
	if failure != nil {
		return merged{}, "", failure
	}
	if len(conflicts) > 0 {
		return merged{}, fmt.Sprintf("%s doesn't merge onto %s at %s, so the queue makes no merge to judge: it conflicts in %s", short(head), ontoRef, short(onto), strings.Join(conflicts, ", ")), nil
	}
	message := "Merge pull request #0 from " + branch + "\n\n" + title
	merge, failure := session.gitWith(preflightIdentity, "commit-tree", "--no-gpg-sign", "-p", onto, "-p", head, "-m", message, tree)
	if failure != nil {
		return merged{}, "", fmt.Errorf("laying the merge: %w", failure)
	}
	return merged{onto: onto, ontoRef: ontoRef, head: head, merge: strings.TrimSpace(merge)}, "", nil
}

// mergedTree is the tree `git merge-tree --write-tree` writes of head merged onto onto, and the paths that conflict,
// none when it merges clean. git says a merge conflicts by exiting 1 with the tree it wrote first; any other end is a
// git that couldn't merge.
func mergedTree(session *session, onto string, head string) (string, []string, error) {
	result, failure := session.run(runAsked{name: "git", arguments: []string{"merge-tree", "--write-tree", "--name-only", "--no-messages", "-z", onto, head}})
	if failure != nil {
		return "", nil, failure
	}
	fields := strings.Split(strings.TrimRight(result.output, "\x00"), "\x00")
	tree := strings.TrimSpace(fields[0])
	if (result.code != 0 && result.code != 1) || !isCommitName(tree) {
		return "", nil, fmt.Errorf("git merge-tree of %s onto %s exited %d and said no tree: %s", short(head), short(onto), result.code, strings.TrimSpace(result.said))
	}
	conflicts := []string{}
	if result.code == 1 {
		for _, conflicted := range fields[1:] {
			if conflicted != "" && !slices.Contains(conflicts, conflicted) {
				conflicts = append(conflicts, conflicted)
			}
		}
		if len(conflicts) == 0 {
			return "", nil, fmt.Errorf("git merge-tree of %s onto %s exited 1 and named no path that conflicts", short(head), short(onto))
		}
	}
	return tree, conflicts, nil
}

// isCommitName says whether text is an object's name in a SHA-1 repository: 40 lowercase hex digits.
func isCommitName(text string) bool {
	if len(text) != 40 {
		return false
	}
	for _, character := range text {
		if (character < '0' || character > '9') && (character < 'a' || character > 'f') {
			return false
		}
	}
	return true
}
