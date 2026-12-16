package submit

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// The preflight is the library's preflight kit run on the merge the runner would judge, before anything else, since
// it reads objects alone and answers in a tenth of a second. submit makes that merge as the merge queue makes a group,
// the head onto the newest of the bases the fetch left, origin's base and the queue's groups on it unless the project
// declares its own, by `git merge-tree --write-tree` and `git commit-tree`, so only objects are written and no
// checkout, index or ref moves: the author's worktree is never touched. The merge's first parent is what it was merged
// onto, as the runner's merge has it.
//
// A squash is one commit of the head's tree whose parent is the base itself, the branch the pull request targets as
// the fetch left it in BaseRef, never a group of the queue: it is pushed and lands, and a group's commits are other
// pull requests' work. It too is written by commit-tree alone, and only when merging the head onto the base gives
// the head's own tree. That is a check of trees, not of ancestry: a head that took the base's changes by any road
// passes, and one missing any of them is refused, so a squash never drops a change of the base's. The squash is then
// the head the pull request carries, and the preflight makes its merge onto the newest base as it makes a head's.
//
// The kit then runs as a runner runs it, through steward.Run on an Integrate run, the merge the change and what it was
// merged onto the base: the library's own FirstParent, then NotHeldByBase, SubmodulesPinned, and SubjectsFit when the
// project declares a rule, then the project's own Preflight steps, its scans of the merge. Each reads the merge from
// the worktree's own git directory, where commit-tree wrote it. The report such a run writes is kept back, as it is
// from a person's terminal, since submit writes none; the steps' lines and any failure are said on standard error.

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

// squashListMost is the most subjects a squash's message lists of the head's commits, the rest said as a count, so a
// branch of hundreds of commits lands with a message a person reads.
const squashListMost = 50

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

// squashed is the squash submit made of the worktree's head: the commit, its parent onto, the base read from
// ontoRef, and how many of the head's commits it squashes.
type squashed struct {
	commit  string
	onto    string
	ontoRef string
	commits int
}

// preflightCheck is the preflight as submit's first check, on the merge of head, the worktree's or its squash, to be
// pushed to branch and titled title, onto the newest of the bases fetch left.
func preflightCheck(session *session, declaration Declaration, environment steward.Environment, fetch Fetch, head string, branch string, title string) Check {
	return Check{Said: preflightSaid, Run: func(checking *Checking) (string, error) {
		made, refusal, failure := makeMerge(session, fetch, head, branch, title)
		if failure != nil {
			return "", failure
		}
		if refusal != "" {
			return "", errors.New(refusal)
		}
		fmt.Fprintf(checking.StandardError, "submit: the preflight merged %s onto %s at %s as %s, as a merge group is made\n", short(made.head), made.ontoRef, short(made.onto), short(made.merge))
		note := "onto " + short(made.onto) + " (" + made.ontoRef + ")"
		if declaration.Subjects == nil {
			note += ", subjects unchecked: the project declares no rule"
		}
		code := steward.Run(kitProject(declaration.Subjects, declaration.Preflight), []string{"verify"}, steward.Environment{
			StandardOutput:   checking.StandardError,
			StandardError:    checking.StandardError,
			Variables:        kitVariables(environment.Variables, made),
			WorkingDirectory: session.root,
			// submit writes no report, so the run keeps its report back as it does from a person's terminal.
			StandardOutputIsTerminal: true,
			Now:                      environment.Now,
			Tools:                    environment.Tools,
		})
		if code != 0 {
			return note, fmt.Errorf("the preflight kit's verify of the merge %s exited %d, in its words above", short(made.merge), code)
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

// kitVariables are the variables the kit's Integrate run of the merge runs with: the process's, so a project's step
// runs its programs as the author's shell would, with every STEWARD_ variable of the process's taken out, since it is
// the merge this run judges and not whatever a runner handed the shell, and the run reason, change commit and base
// commit set.
func kitVariables(process map[string]string, made merged) map[string]string {
	variables := map[string]string{}
	for name, value := range process {
		if !strings.HasPrefix(name, "STEWARD_") {
			variables[name] = value
		}
	}
	variables[steward.VariableRunReason] = string(report.RunReasonIntegrate)
	variables[steward.VariableChangeCommit] = made.merge
	variables[steward.VariableBaseCommit] = made.onto
	return variables
}

// newestBase is the newest by committer date of the bases the fetch left, fetch's BaseRef and what its GroupRefs
// name, and the ref it was read from, or says why there is none.
func newestBase(session *session, fetch Fetch) (onto string, ontoRef string, refusal string, failure error) {
	// Ties go by refname descending, which puts GitHub's base ahead of its queue's groups: a group that landed is the
	// base's tip, the same commit, and names no entry ahead. A tie is one commit under two names, so whichever name
	// wins, the same commit is merged onto.
	bases := append([]string{fetch.BaseRef}, fetch.GroupRefs...)
	newest, failure := session.git(append([]string{"for-each-ref", "--sort=-refname", "--sort=-committerdate", "--count=1",
		"--format=%(refname)%09%(refname:short)"}, bases...)...)
	if failure != nil {
		return "", "", "", failure
	}
	full, ontoRef, found := strings.Cut(strings.TrimSpace(newest), "\t")
	if !found {
		return "", "", fmt.Sprintf("nothing was fetched into %s, so there is no base to merge onto", strings.Join(bases, " or ")), nil
	}
	onto, failure = session.git("rev-parse", "--verify", "--quiet", full+"^{commit}")
	if failure != nil {
		return "", "", "", fmt.Errorf("reading %s: %w", ontoRef, failure)
	}
	return strings.TrimSpace(onto), ontoRef, "", nil
}

// makeMerge writes the merge the queue would make of head onto the newest of the bases the fetch left, or says why it
// can't: no base fetched, or a merge that conflicts, naming its paths. Its message is a merge group's, `Merge pull
// request #0 from <branch>`, a blank line and the title, the number 0 since the pull request isn't open yet. It writes
// objects alone, never signed, whatever the account's configuration asks, since the merge is judged and then left for
// git to collect.
func makeMerge(session *session, fetch Fetch, head string, branch string, title string) (merged, string, error) {
	onto, ontoRef, refusal, failure := newestBase(session, fetch)
	if failure != nil || refusal != "" {
		return merged{}, refusal, failure
	}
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
		return merged{}, "", fmt.Errorf("making the merge: %w", failure)
	}
	return merged{onto: onto, ontoRef: ontoRef, head: head, merge: strings.TrimSpace(merge)}, "", nil
}

// readBase is the commit the fetch left in BaseRef, the base a squash is made on, and BaseRef as a line names it, or
// says there is none.
func readBase(session *session, fetch Fetch) (onto string, ontoRef string, refusal string, failure error) {
	ontoRef = strings.TrimPrefix(fetch.BaseRef, "refs/remotes/")
	read, failure := session.run(runAsked{name: "git", arguments: []string{"rev-parse", "--verify", "--quiet", fetch.BaseRef + "^{commit}"}})
	if failure != nil {
		return "", "", "", failure
	}
	if read.code != 0 {
		return "", "", fmt.Sprintf("nothing was fetched into %s, so there is no base to squash onto", fetch.BaseRef), nil
	}
	return strings.TrimSpace(read.output), ontoRef, "", nil
}

// makeSquash makes the squash of head onto the base, BaseRef as the fetch left it, never a group of the queue, since
// the squash is pushed and lands with the base as its parent: one commit, head's tree, its message squashMessage's of
// the title, the branch the head is kept on, and the subjects of the commits head brings. It says why it can't: no
// base fetched; a head that conflicts with the base, naming the paths; a head whose tree isn't the one merging it onto
// the base gives, a check of trees and not of ancestry, failing closed, since a squash of that tree would undo the
// base's changes it lacks; or a head that brings no commit. Its author and committer are the worktree's, as git
// writes them for a commit made there, from its configuration or the process's GIT_AUTHOR_ and GIT_COMMITTER_
// variables, and it is signed when the configuration signs commits, since it is what lands. It is an object alone
// until it is pushed: no ref holds it.
func makeSquash(session *session, fetch Fetch, head string, title string, kept string) (squashed, string, error) {
	onto, ontoRef, refusal, failure := readBase(session, fetch)
	if failure != nil || refusal != "" {
		return squashed{}, refusal, failure
	}
	headTree, failure := session.git("rev-parse", "--verify", head+"^{tree}")
	if failure != nil {
		return squashed{}, "", fmt.Errorf("reading the tree of %s: %w", short(head), failure)
	}
	headTree = strings.TrimSpace(headTree)
	tree, conflicts, failure := mergedTree(session, onto, head)
	if failure != nil {
		return squashed{}, "", failure
	}
	if len(conflicts) > 0 {
		return squashed{}, fmt.Sprintf("%s doesn't merge onto %s at %s, so there is no squash to make: it conflicts in %s", short(head), ontoRef, short(onto), strings.Join(conflicts, ", ")), nil
	}
	if tree != headTree {
		return squashed{}, fmt.Sprintf("%s hasn't taken %s at %s: merging it onto the base gives another tree than its own, so a squash of its tree would undo the base's changes it lacks, and the branch must take the base first, by a merge or a rebase onto it", short(head), ontoRef, short(onto)), nil
	}
	subjects, failure := subjectsOf(session, onto, head)
	if failure != nil {
		return squashed{}, "", failure
	}
	if len(subjects) == 0 {
		return squashed{}, fmt.Sprintf("%s brings no commit onto %s at %s, so there is nothing to squash", short(head), ontoRef, short(onto)), nil
	}
	squash, failure := session.git("commit-tree", "-p", onto, "-m", squashMessage(title, kept, subjects), headTree)
	if failure != nil {
		return squashed{}, "", fmt.Errorf("making the squash: %w", failure)
	}
	return squashed{commit: strings.TrimSpace(squash), onto: onto, ontoRef: ontoRef, commits: len(subjects)}, "", nil
}

// subjectsOf are the subjects of the commits head brings onto onto, oldest first. rev-list is plumbing, so no
// configuration of the account's changes what it prints, and %s is one line.
func subjectsOf(session *session, onto string, head string) ([]string, error) {
	listed, failure := session.git("rev-list", "--reverse", "--no-commit-header", "--format=%s", onto+".."+head)
	if failure != nil {
		return nil, fmt.Errorf("reading the commits %s brings: %w", short(head), failure)
	}
	if listed == "" {
		return nil, nil
	}
	return strings.Split(strings.TrimSuffix(listed, "\n"), "\n"), nil
}

// earlierSquash says why pushed, the commit origin's branch holds, isn't the squash an earlier submit of head pushed
// there before its opener failed, none when it is: its tree is the head's, its one parent is the base as fetched now,
// origin's kept branch, at keptAt, holds the head, and its whole message is the one this run would write of title, so
// a retry under another title never opens over a commit that says another. Its time is no part of it, since a squash
// made again differs in its time alone. The branch is fetched first as objects alone, with no ref or FETCH_HEAD
// written, so its commit is read whichever clone pushed it.
func earlierSquash(session *session, fetch Fetch, branch string, pushed string, head string, title string, kept string, keptAt string) ([]string, error) {
	if _, failure := session.git("fetch", "--no-recurse-submodules", "--no-write-fetch-head", "--refmap=", "origin", "refs/heads/"+branch); failure != nil {
		return nil, fmt.Errorf("origin already has the branch %s, at %s, and fetching it to read whether an earlier submit pushed it failed: %w", branch, short(pushed), failure)
	}
	reasons := []string{}
	trees := []string{}
	for _, commit := range []string{pushed, head} {
		tree, failure := session.git("rev-parse", "--verify", commit+"^{tree}")
		if failure != nil {
			return nil, fmt.Errorf("reading the tree of %s: %w", short(commit), failure)
		}
		trees = append(trees, strings.TrimSpace(tree))
	}
	if trees[0] != trees[1] {
		reasons = append(reasons, fmt.Sprintf("its tree is %s, not the head's %s", short(trees[0]), short(trees[1])))
	}
	listed, failure := session.git("rev-list", "--parents", "-n", "1", pushed)
	if failure != nil {
		return nil, fmt.Errorf("reading the parents of %s: %w", short(pushed), failure)
	}
	parents := strings.Fields(listed)[1:]
	onto, ontoRef, refusal, failure := readBase(session, fetch)
	switch {
	case failure != nil:
		return nil, failure
	case refusal != "":
		reasons = append(reasons, refusal)
	case len(parents) != 1 || parents[0] != onto:
		named := []string{}
		for _, parent := range parents {
			named = append(named, short(parent))
		}
		if len(named) == 0 {
			named = []string{"none"}
		}
		reasons = append(reasons, fmt.Sprintf("its parents are %s, not %s at %s alone", strings.Join(named, ", "), ontoRef, short(onto)))
	}
	if refusal == "" {
		// The message follows the header's first blank line; a signature's own blank lines are written as a space, so
		// none ends the header early. commit-tree ends the message it is handed with a newline.
		content, failure := session.git("cat-file", "commit", pushed)
		if failure != nil {
			return nil, fmt.Errorf("reading the message of %s: %w", short(pushed), failure)
		}
		_, message, _ := strings.Cut(content, "\n\n")
		subjects, failure := subjectsOf(session, onto, head)
		if failure != nil {
			return nil, failure
		}
		subject, _, _ := strings.Cut(message, "\n")
		switch {
		case subject != title:
			reasons = append(reasons, fmt.Sprintf("its subject is %q, not this run's title %q", subject, title))
		case message != squashMessage(title, kept, subjects)+"\n":
			reasons = append(reasons, "its message under the title isn't the one this run would write of the commits "+short(head)+" brings")
		}
	}
	if keptAt == "" {
		reasons = append(reasons, "origin has no "+kept+" keeping the head "+short(head))
	} else if keptAt != head {
		reasons = append(reasons, fmt.Sprintf("origin's %s is at %s, not the head %s", kept, short(keptAt), short(head)))
	}
	return reasons, nil
}

// squashMessage is a squash's message: the title, which the project's rule for subjects holds as any commit's, a blank
// line, a line saying how many commits it squashes and the branch they are kept on, a blank line, and each one's
// subject, oldest first, at most squashListMost of them and then how many more.
func squashMessage(title string, kept string, subjects []string) string {
	lines := []string{title, "", fmt.Sprintf("The %d commits it squashes, oldest first, kept on origin as %s:", len(subjects), kept), ""}
	if len(subjects) == 1 {
		lines[2] = "The commit it squashes, kept on origin as " + kept + ":"
	}
	for index, subject := range subjects {
		if index == squashListMost {
			lines = append(lines, fmt.Sprintf("- and %d more", len(subjects)-squashListMost))
			break
		}
		lines = append(lines, "- "+subject)
	}
	return strings.Join(lines, "\n")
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
