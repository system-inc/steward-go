// Package submit is a project's own submit command beside the five standard commands: the one way its pull request
// opens, from the author's worktree, the pull request's head being its HEAD. A runner judges every change before it
// lands, and each cycle it spends costs minutes, so a red a few seconds here could have said costs a whole cycle.
// Submit's job is to refuse in seconds what would waste one, never to be a second judge, and so it is no standard
// command: it opens work for a runner and judges nothing a runner trusts, so it writes no report. A project runs it
// as it runs release-plan:
//
//	if len(os.Args) > 1 && os.Args[1] == "submit" {
//		os.Exit(submit.Command(os.Args[2:], declaration, steward.FromProcess()))
//	}
//
// It runs in four parts:
//
//  1. Clean: a worktree with a change, staged or not, or a file git doesn't ignore and the head doesn't track, is
//     refused naming its paths. A pull request carries commits, never the working tree, while a check reads the
//     working tree: a file left out of the commit would pass here and fail the runner.
//  2. Fetch: origin's base and the merge queue's groups on it, or the refspecs the project declares, pruned, never
//     recursing into a submodule, and a fetch git refuses is refused in git's words. Then a branch origin already has
//     is refused naming it, before any check runs, since a push never overwrites one, unless it is what this run
//     would push, left by an earlier run whose opener failed: that is taken as pushed, and the landing opened on it.
//  3. Checks, cheapest first, stopping at the first that fails, each said on a line of its own with its seconds, and
//     the whole run's seconds last; one that failed exits 1 with nothing pushed. The preflight runs first, on the
//     merge submit makes of the head onto the queue (preflight.go), then the project's own. A squash is made before
//     them, one commit of the head's tree on the base itself, never a group of the queue, and they all read it in
//     the head's place.
//  4. Green: the head the checks read is pushed to the branch on origin, never forced, and the pull request opened
//     onto the base with gh, or the landing opened by the project's own tool, its body each check's line, so its
//     reviewer reads what was checked. A squash keeps the head on origin first, as it is. Its address is the last
//     line said. With --dry-run it says what it would push and open, and pushes and opens nothing.
package submit

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/system-inc/steward-go/source/steward"
)

// Declaration is what a project declares of its submit. Nothing in it is read from the machine.
type Declaration struct {
	// Repository is the repository on GitHub the pull request opens on, as owner/name, for gh. A project whose Opener
	// opens its landings needs none.
	Repository string
	// Base is the branch the pull request opens onto, which the preflight merges the head onto.
	Base string
	// BranchPrefix opens the branch a pull request is pushed to when no --branch names one, such as `change/`: the
	// prefix, the task, then the title's words, lowered, a hyphen between each, cut at a whole word to 40 characters.
	BranchPrefix string
	// Checks are the project's own, cheapest first, run after the preflight. None is a list a project may declare,
	// as one whose rule is that nothing of it runs on the author's machine does.
	Checks []Check
	// Subjects is the project's rule for its commits' subjects, which the preflight holds every commit the merge brings
	// to, the merge itself among them (steward.SubjectsFit); of a squash's merge, those are the merge and the squash,
	// whose subject is the title. Nil leaves the subjects unchecked, and the preflight's verdict says so.
	Subjects steward.SubjectRule
	// Preflight are the project's own steps of the merge's preflight, its own scans of the merge such as of its
	// messages or a go vet of its tree, run in the kit's Integrate run of the merge after the kit's steps. They read
	// the merge as the change (Inputs.ChangeCommit) and what it was merged onto as the base (Inputs.BaseCommit), with
	// the worktree's root as the project's root, and run their programs through RunTool; the run declares no inputs of
	// the project's own, so a step reads no variable through Context.Variable. A step named as one of the kit's steps
	// or FirstParent is refused.
	Preflight []steward.Step
	// Squash makes every submit a squash unless --no-squash is given: the head's commits are landed as one commit on
	// the base, and the branch they were made on is kept on origin under KeptBranchPrefix. False squashes only when
	// --squash is given. The command line wins over it either way.
	Squash bool
	// KeptBranchPrefix opens the branch a squash keeps the head on, on origin, for the record of its commits: the
	// prefix, then the branch the squash is pushed to, such as `kept/` keeping `change/abc123-fix` as
	// `kept/change/abc123-fix`. A squash with none is refused, since the record would be lost.
	KeptBranchPrefix string
	// Opener is the project's own tool that opens the landing, in place of GitHub's `gh pr create`. Nil opens a pull
	// request with gh, onto Base, on Repository.
	Opener *Opener
	// Draft opens the pull request as a draft, for a project whose rule is that a ready pull request is the ask to
	// land it, so a submission waits for a person to mark it ready. False opens it ready, as it always has. It is gh's
	// alone: a project whose Opener opens its landings decides there how a landing opens, so Draft beside an Opener is
	// refused rather than quietly dropped.
	Draft bool
	// Fetch is what submit fetches from origin and merges onto, in place of GitHub's base and merge queue groups. Nil
	// fetches origin's Base and the queue's groups on it.
	Fetch *Fetch
}

// Opener is a tool that opens a landing. It runs at the worktree's root as Program, its Arguments, then
// `--commit=<the commit pushed> --branch=<the branch it was pushed to> --title=<title> --body=<body>`, each one
// argument with its value joined by `=`, so a title that opens with a dash is never read as a flag. It exits 0 once
// the landing is open, its last line on standard output being the landing's address or name, which submit says as its
// own last line; any other exit is a landing that didn't open, said in the tool's own words from its standard error.
type Opener struct {
	// Program is the tool's name, found on the path as every program submit runs is.
	Program string
	// Arguments come before submit's own, such as the command that opens a landing.
	Arguments []string
}

// Fetch is what submit fetches from origin to merge onto: Refspecs, fetched pruned and never recursing into a
// submodule, each into its remote-tracking ref, and of those refs, BaseRef and the ones GroupRefs name are the bases.
// The newest of the bases by committer date is the one the preflight merges onto.
type Fetch struct {
	// Refspecs are fetched from origin, each as git fetch takes one, such as
	// `+refs/heads/main:refs/remotes/origin/main`.
	Refspecs []string
	// BaseRef is the ref one of Refspecs fetches the base into, in full, such as `refs/remotes/origin/main`. It is
	// a base, a squash's parent, and where a check's ForkPoint is read against. A BaseRef no refspec fetches into is
	// refused, since it would hold whatever an earlier fetch left.
	BaseRef string
	// GroupRefs name further bases among what Refspecs fetch into, such as the groups a merge queue makes on the
	// base, each as git for-each-ref reads a pattern: a full ref, a prefix ending in a slash, or a glob. Empty
	// leaves BaseRef the only base.
	GroupRefs []string
}

// Check is one of the project's checks.
type Check struct {
	// Said names the check on its verdict line and in the pull request's body, by what it checks.
	Said string
	// Run runs the check on the head, saying what it found on the Checking's StandardError, and answers a note its
	// verdict carries beside it, empty when there is none, and why it failed, nil when it passed.
	Run func(checking *Checking) (note string, failure error)
}

// Checking is what a check is handed: the worktree's root, the head it checks, where that head leaves the base, the
// files it changes, and a way to run a program.
type Checking struct {
	// Context ends when submit is stopped. A check passes it to whatever it waits on.
	context.Context
	// Root is the worktree's root, an absolute path, where every program a check runs runs.
	Root string
	// Head is the commit the pull request carries, 40 lowercase hex digits: the worktree's head, or its squash.
	Head string
	// ForkPoint is where the head leaves origin's base, which the changed files are read against.
	ForkPoint string
	// Changed are the files the head changes against ForkPoint, as `git diff --name-only --no-renames` names them,
	// relative to Root with forward slashes, deleted ones among them, for a check that reads only what the change
	// touches.
	Changed []string
	// StandardError is where a check says what it found, for the person reading.
	StandardError io.Writer

	session *session
}

// Run runs a program at the worktree's root, what it says going to the person's StandardError, and answers the code
// it exited with. It answers an error only when the program couldn't be found or run.
func (checking *Checking) Run(name string, arguments ...string) (int, error) {
	ran, failure := checking.session.run(runAsked{name: name, arguments: arguments, said: checking.StandardError})
	return ran.code, failure
}

// Program is a check that runs one program at the worktree's root and passes when it exits 0.
func Program(said string, name string, arguments ...string) Check {
	return Check{Said: said, Run: func(checking *Checking) (string, error) {
		code, failure := checking.Run(name, arguments...)
		if failure != nil {
			return "", failure
		}
		if code != 0 {
			return "", fmt.Errorf("%s exited %d, in its words above", name, code)
		}
		return "", nil
	}}
}

// branchMost is the most characters a branch submit names takes, the title's words cut at a whole word to fit.
const branchMost = 40

// branchUnworded is what a branch's name doesn't take of a title, lowered: anything but letters and digits, each run
// of it a hyphen between two words.
var branchUnworded = regexp.MustCompile(`[^a-z0-9]+`)

// taskPattern is a task as --task names it, and titleTask a title that already ends in one, as ` (#<task>)`.
var (
	taskPattern = regexp.MustCompile(`^[0-9a-z]+$`)
	titleTask   = regexp.MustCompile(`\s*\(#[0-9a-z]+\)$`)
)

// repositoryPattern is a repository on GitHub as gh names it, owner/name.
var repositoryPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

// options are what submit is told: the task the pull request finishes, its title, the branch it is pushed to, empty
// for the one branchOf makes, whether it is a dry run, pushing and opening nothing, and whether --squash or
// --no-squash was given, neither leaving it to the declaration.
type options struct {
	task     string
	title    string
	branch   string
	dryRun   bool
	squash   bool
	noSquash bool
}

// valued are the options that take a value.
var valued = []string{"task", "title", "branch"}

// parseOptions reads `--task <id>`, `--title <title>` and `--branch <name>`, each also as `--name=value`, the task and
// the title required, `--dry-run`, and `--squash` or `--no-squash`, never both.
func parseOptions(arguments []string) (options, error) {
	parsed := options{}
	for index := 0; index < len(arguments); index++ {
		switch arguments[index] {
		case "--dry-run":
			parsed.dryRun = true
			continue
		case "--squash":
			parsed.squash = true
			continue
		case "--no-squash":
			parsed.noSquash = true
			continue
		}
		name, value, joined := strings.Cut(strings.TrimPrefix(arguments[index], "--"), "=")
		if !strings.HasPrefix(arguments[index], "--") || !slices.Contains(valued, name) {
			return options{}, fmt.Errorf("submit takes --task <id>, --title <the pull request's title>, --branch <name>, --squash, --no-squash and --dry-run, and %q is none of them", arguments[index])
		}
		if !joined {
			if index+1 == len(arguments) {
				return options{}, fmt.Errorf("--%s needs a value", name)
			}
			index++
			value = arguments[index]
		}
		switch name {
		case "task":
			parsed.task = strings.TrimPrefix(strings.TrimSpace(value), "#")
		case "title":
			parsed.title = strings.TrimSpace(value)
		case "branch":
			parsed.branch = strings.TrimSpace(value)
		}
	}
	if parsed.task == "" || parsed.title == "" {
		return options{}, errors.New("submit needs --task <id> and --title <the pull request's title>")
	}
	if !taskPattern.MatchString(parsed.task) {
		return options{}, fmt.Errorf("--task takes a task's id, lowercase letters and digits, and %q is none", parsed.task)
	}
	if parsed.squash && parsed.noSquash {
		return options{}, errors.New("submit takes --squash or --no-squash, and was given both")
	}
	return parsed, nil
}

// checkDeclaration refuses a declaration submit can't run, naming what it lacks.
func checkDeclaration(declaration Declaration) error {
	// The repository is gh's alone, so a project whose own tool opens its landings declares none.
	if declaration.Opener == nil && !repositoryPattern.MatchString(declaration.Repository) {
		return fmt.Errorf("the project declares its repository as %q, and gh names one as owner/name", declaration.Repository)
	}
	if declaration.Opener != nil && declaration.Opener.Program == "" {
		return errors.New("the project's opener names no program to run")
	}
	if declaration.Opener != nil && declaration.Draft {
		return errors.New("the project declares Draft beside its own opener, and Draft is gh's alone: the opener decides how its landing opens")
	}
	if declaration.Base == "" {
		return errors.New("the project declares no base for its pull requests to open onto")
	}
	if declaration.Squash && declaration.KeptBranchPrefix == "" {
		return errors.New(keptMissing)
	}
	if fetch := declaration.Fetch; fetch != nil {
		if len(fetch.Refspecs) == 0 || slices.Contains(fetch.Refspecs, "") {
			return errors.New("the project's fetch names no refspec to fetch, or an empty one")
		}
		if !strings.HasPrefix(fetch.BaseRef, "refs/") {
			return fmt.Errorf("the project's fetch declares its BaseRef as %q, and it names the ref the base is fetched into in full, such as refs/remotes/origin/main", fetch.BaseRef)
		}
		if !slices.ContainsFunc(fetch.Refspecs, func(refspec string) bool { return fetchesInto(refspec, fetch.BaseRef) }) {
			return fmt.Errorf("the project's fetch declares its BaseRef as %s, and none of its refspecs fetches into it, so the base read there would be whatever an earlier fetch left", fetch.BaseRef)
		}
		if slices.Contains(fetch.GroupRefs, "") {
			return errors.New("the project's fetch names an empty pattern among its GroupRefs")
		}
	}
	for index, check := range declaration.Checks {
		if check.Said == "" || check.Run == nil {
			return fmt.Errorf("the project's check %d needs both what it is said as and something to run", index+1)
		}
	}
	taken := []string{steward.FirstParentStepName, notHeldStepName, pinnedStepName, subjectsStepName}
	for index, step := range declaration.Preflight {
		switch {
		case step.Name == "" || step.Run == nil:
			return fmt.Errorf("the project's preflight step %d needs both a name and something to run", index+1)
		case slices.Contains(taken, step.Name):
			return fmt.Errorf("the project's preflight step %q takes a name the merge's preflight already runs a step under, and a report holds each name once", step.Name)
		}
		taken = append(taken, step.Name)
	}
	return nil
}

// fetchesInto says whether refspec fetches into ref: its destination, after the colon, is ref, or a pattern whose one
// `*` ref matches, as git matches it, across slashes. A refspec with no destination, or a negative one, opening `^`,
// fetches into no ref of its own.
func fetchesInto(refspec string, ref string) bool {
	_, destination, found := strings.Cut(strings.TrimPrefix(refspec, "+"), ":")
	if !found || strings.HasPrefix(refspec, "^") {
		return false
	}
	before, after, glob := strings.Cut(destination, "*")
	if !glob {
		return destination == ref
	}
	return len(ref) >= len(before)+len(after) && strings.HasPrefix(ref, before) && strings.HasSuffix(ref, after)
}

// keptMissing refuses a squash with nowhere to keep the head it squashes.
const keptMissing = "a squash keeps the head it squashes on origin under the project's KeptBranchPrefix, and the project declares no KeptBranchPrefix, so the record of the head's commits would be lost"

// titleOf is the title ending in its task: one that already ends in a task's ` (#<id>)` is kept as it is, so one
// naming another task is the subjects rule's to refuse in its words, and any other has ` (#<task>)` added.
func titleOf(title string, task string) string {
	if titleTask.MatchString(title) {
		return title
	}
	return title + " (#" + task + ")"
}

// branchOf is the branch a pull request is pushed to when no --branch names one: the prefix, the task, then the
// title's words, lowered, a hyphen between each, its ` (#<task>)` left out, and cut at a whole word to branchMost.
func branchOf(prefix string, title string, task string) string {
	branch := prefix + task
	words := branchUnworded.ReplaceAllString(strings.ToLower(titleTask.ReplaceAllString(title, "")), " ")
	for _, word := range strings.Fields(words) {
		if len(branch)+1+len(word) > branchMost {
			break
		}
		branch += "-" + word
	}
	return branch
}

// Command runs submit with arguments, as the project declares it, in environment, and returns its exit code: 2 for a
// command line or a declaration it refused, 1 for a refusal or a check that failed, and 0 once the pull request, or
// the landing the project's opener opens, is open, or a dry run's checks all passed. It reads nothing of the process
// but what environment holds, and starts every program through its Tools, so a test hands fakes.
func Command(arguments []string, declaration Declaration, environment steward.Environment) int {
	standardOutput, standardError := environment.StandardOutput, environment.StandardError
	if standardOutput == nil {
		standardOutput = io.Discard
	}
	if standardError == nil {
		standardError = io.Discard
	}
	refuse := func(code int, format string, values ...any) int {
		fmt.Fprintf(standardError, "submit: "+format+"\n", values...)
		return code
	}
	if failure := checkDeclaration(declaration); failure != nil {
		return refuse(2, "%v", failure)
	}
	parsed, failure := parseOptions(arguments)
	if failure != nil {
		return refuse(2, "%v", failure)
	}
	// The command line wins over the declaration either way: --squash squashes in a project that declares none, and
	// --no-squash opens the head as it is in one that squashes every submit.
	squash := (declaration.Squash || parsed.squash) && !parsed.noSquash
	if squash && declaration.KeptBranchPrefix == "" {
		return refuse(2, "%s", keptMissing)
	}
	if environment.Now == nil {
		return refuse(2, "the environment has no clock to time the checks with")
	}
	session := &session{
		cancel:        context.Background(),
		tools:         environment.Tools,
		variables:     environment.Variables,
		root:          environment.WorkingDirectory,
		standardError: standardError,
	}
	title := titleOf(parsed.title, parsed.task)
	branch := parsed.branch
	if branch == "" {
		branch = branchOf(declaration.BranchPrefix, parsed.title, parsed.task)
	}
	formatted, failure := session.run(runAsked{name: "git", arguments: []string{"check-ref-format", "--branch", branch}})
	if failure != nil {
		return refuse(1, "%v", failure)
	}
	if formatted.code != 0 {
		return refuse(2, "%q is no branch's name git takes, so nothing ran: name another with --branch <name>", branch)
	}
	kept := ""
	if squash {
		kept = declaration.KeptBranchPrefix + branch
		formatted, failure := session.run(runAsked{name: "git", arguments: []string{"check-ref-format", "--branch", kept}})
		if failure != nil {
			return refuse(1, "%v", failure)
		}
		if formatted.code != 0 {
			return refuse(2, "%q, the branch the squash would keep the head on, the project's KeptBranchPrefix then the branch, is no branch's name git takes, so nothing ran", kept)
		}
	}

	root, failure := session.git("rev-parse", "--show-toplevel")
	if failure != nil {
		return refuse(1, "submit runs from a worktree of the project: %v", failure)
	}
	// Every program runs at the worktree's root, wherever in it submit was started, since a check reads the paths
	// the change touches from there.
	session.root = strings.TrimSpace(root)
	dirty, failure := session.dirtyPaths()
	if failure != nil {
		return refuse(1, "%v", failure)
	}
	if len(dirty) > 0 {
		return refuse(1, "submit refuses a worktree whose files aren't its head's, since a pull request carries commits, never the working tree, and a check reads the working tree, so a file left out of the commit would pass here and fail the runner: commit, ignore or set aside %s", strings.Join(dirty, ", "))
	}
	headSaid, failure := session.git("rev-parse", "--verify", "HEAD^{commit}")
	if failure != nil {
		return refuse(1, "reading the worktree's head: %v", failure)
	}
	head := strings.TrimSpace(headSaid)

	fetch := fetchOf(declaration)
	fetching := fetchArguments(fetch)
	fmt.Fprintf(standardError, "submit: fetching what the preflight merges onto: git %s\n", strings.Join(fetching, " "))
	if _, failure := session.git(fetching...); failure != nil {
		return refuse(1, "the fetch failed, so no check ran: %v", failure)
	}
	// Origin's branches are read before any check runs, since a push never overwrites one. A squash keeps the head
	// first, so a landing is never on origin without its record. A kept branch already at this same head is the record
	// an earlier run kept before its push of the squash failed, so it is taken as kept and never pushed again.
	//
	// A branch origin already has is taken as pushed only when it is what this run would push, left by an earlier run
	// whose opener then failed: the head itself, or for a squash a commit of the head's tree whose one parent is the
	// base and whose message is the one this run would write, with the head kept. It is then what lands, so the checks
	// read it and the opener is handed it, and nothing is pushed. Anything else there is refused naming it.
	onOrigin := func(name string) (string, error) {
		held, failure := session.git("ls-remote", "--heads", "origin", "refs/heads/"+name)
		if fields := strings.Fields(held); failure == nil && len(fields) > 0 {
			return fields[0], nil
		}
		return "", failure
	}
	keptAt := ""
	if squash {
		if keptAt, failure = onOrigin(kept); failure != nil {
			return refuse(1, "reading whether origin has %s: %v", kept, failure)
		}
	}
	branchAt, failure := onOrigin(branch)
	if failure != nil {
		return refuse(1, "reading whether origin has %s: %v", branch, failure)
	}
	keptAlready := squash && keptAt == head
	pushedAlready := ""
	switch {
	case branchAt != "" && !squash && branchAt != head:
		return refuse(1, "origin already has the branch %s, at %s, and submit never overwrites one, so no check ran: name another with --branch <name>", branch, short(branchAt))
	case branchAt != "" && !squash:
		pushedAlready = head
		fmt.Fprintf(standardError, "submit: origin's %s already holds the head %s, pushed by an earlier submit, so it isn't pushed again\n", branch, short(head))
	case branchAt != "":
		reasons, failure := earlierSquash(session, fetch, branch, branchAt, head, title, kept, keptAt)
		if failure != nil {
			return refuse(1, "%v", failure)
		}
		if len(reasons) > 0 {
			return refuse(1, "origin already has the branch %s, at %s, and it isn't the squash an earlier submit of %s pushed: %s; and submit never overwrites one, so no check ran: name another with --branch <name>", branch, short(branchAt), short(head), strings.Join(reasons, "; "))
		}
		pushedAlready = branchAt
		fmt.Fprintf(standardError, "submit: origin's %s already holds %s, the squash of %s an earlier submit pushed, with the head kept as origin's %s, so neither is pushed again\n", branch, short(branchAt), short(head), kept)
	case squash && keptAt != "" && !keptAlready:
		return refuse(1, "origin already has the branch %s, at %s, and the head it would keep is %s, and submit never overwrites one, so no check ran: name another with --branch <name>", kept, short(keptAt), short(head))
	case keptAlready:
		fmt.Fprintf(standardError, "submit: origin's %s already holds %s, kept by an earlier submit\n", kept, short(head))
	}

	// The candidate is the commit the checks read and the landing carries: the head, the squash of it, or the commit
	// an earlier run pushed, which the preflight then merges onto the newest base as it would the head.
	candidate := head
	switch {
	case pushedAlready != "":
		candidate = pushedAlready
	case squash:
		made, refusal, failure := makeSquash(session, fetch, head, title, kept)
		if failure != nil {
			return refuse(1, "%v", failure)
		}
		if refusal != "" {
			return refuse(1, "%s, so no check ran", refusal)
		}
		fmt.Fprintf(standardError, "submit: squashed the %d commits %s brings onto %s at %s as %s\n", made.commits, short(head), made.ontoRef, short(made.onto), short(made.commit))
		candidate = made.commit
	}
	forkPoint, changed, failure := session.changedFiles(fetch.BaseRef, candidate)
	if failure != nil {
		return refuse(1, "%v, so no check ran", failure)
	}

	checking := &Checking{Context: session.cancel, Root: session.root, Head: candidate, ForkPoint: forkPoint, Changed: changed, StandardError: standardError, session: session}
	checks := append([]Check{preflightCheck(session, declaration, environment, fetch, candidate, branch, title)}, declaration.Checks...)
	started := environment.Now()
	verdicts, failed := runChecks(checking, checks, environment.Now, standardOutput)
	fmt.Fprintf(standardOutput, "submit: the checks took %s\n", seconds(environment.Now().Sub(started)))
	if failed != "" {
		return refuse(1, "%s failed, and no check after it ran, so nothing was pushed and no pull request opened", failed)
	}
	if parsed.dryRun {
		opens := "open a pull request onto " + declaration.Base
		if declaration.Opener != nil {
			opens = "hand it to " + declaration.Opener.Program + " to open"
		}
		pushing := "push " + short(head) + " to origin's " + branch
		switch {
		case pushedAlready != "":
			pushing = "push nothing, origin's " + branch + " holding " + short(candidate) + " already,"
		case keptAlready:
			pushing = "find " + short(head) + " kept as origin's " + kept + " already, push its squash " + short(candidate) + " to origin's " + branch
		case squash:
			pushing = "keep " + short(head) + " as origin's " + kept + ", push its squash " + short(candidate) + " to origin's " + branch
		}
		fmt.Fprintf(standardOutput, "submit: a dry run, so nothing pushed: it would %s and %s titled %q\n", pushing, opens, title)
		return 0
	}
	// Never forced: each branch pushed was read absent on origin above, and a push that meets one made since is refused
	// by git rather than moving it. The head is kept as it is, so its record is never rewritten.
	if squash && !keptAlready {
		if _, failure := session.git("push", "origin", head+":refs/heads/"+kept); failure != nil {
			return refuse(1, "every check passed, and keeping %s as origin's %s failed, so nothing landed: %v", short(head), kept, failure)
		}
		fmt.Fprintf(standardError, "submit: kept %s as origin's %s\n", short(head), kept)
	}
	if pushedAlready == "" {
		if _, failure := session.git("push", "origin", candidate+":refs/heads/"+branch); failure != nil {
			return refuse(1, "every check passed, and the push of %s to origin's %s failed: %v", short(candidate), branch, failure)
		}
		fmt.Fprintf(standardError, "submit: pushed %s to origin's %s\n", short(candidate), branch)
	}
	body := bodyOf(candidate, verdicts)
	opening, openerSaid, landing := runAsked{name: "gh", arguments: []string{"pr", "create", "--repo", declaration.Repository, "--base", declaration.Base, "--head", branch, "--title", title, "--body", body}}, "gh pr create", "pull request"
	if declaration.Draft {
		opening.arguments = append(opening.arguments, "--draft")
		landing = "draft pull request"
	}
	if declaration.Opener != nil {
		opening = runAsked{name: declaration.Opener.Program, arguments: append(slices.Clone(declaration.Opener.Arguments), "--commit="+candidate, "--branch="+branch, "--title="+title, "--body="+body)}
		openerSaid, landing = declaration.Opener.Program, "landing"
	}
	opened, failure := session.run(opening)
	if failure == nil && opened.code != 0 {
		failure = fmt.Errorf("%s exited %d: %s", openerSaid, opened.code, strings.TrimSpace(opened.said))
	}
	if failure != nil {
		return refuse(1, "%s is pushed to origin's %s, and its %s didn't open: %v", short(candidate), branch, landing, failure)
	}
	lines := strings.Split(strings.TrimSpace(opened.output), "\n")
	address := strings.TrimSpace(lines[len(lines)-1])
	if address == "" {
		return refuse(1, "%s is pushed to origin's %s, and %s said no address", short(candidate), branch, openerSaid)
	}
	fmt.Fprintln(standardOutput, address)
	return 0
}

// fetchOf is the fetch the project declares, or GitHub's when it declares none: origin's base and the merge queue's
// groups on it, each into its remote-tracking ref, the base and every group a base.
func fetchOf(declaration Declaration) Fetch {
	if declaration.Fetch != nil {
		return *declaration.Fetch
	}
	base := declaration.Base
	return Fetch{
		Refspecs: []string{
			"+refs/heads/" + base + ":refs/remotes/origin/" + base,
			"+refs/heads/gh-readonly-queue/" + base + "/*:refs/remotes/origin/gh-readonly-queue/" + base + "/*",
		},
		BaseRef:   "refs/remotes/origin/" + base,
		GroupRefs: []string{"refs/remotes/origin/gh-readonly-queue/" + base + "/"},
	}
}

// fetchArguments are the fetch of what the preflight merges onto, pruned so a group the queue dropped isn't kept as a
// base. It never recurses into a submodule: a worktree whose submodule is a link to another checkout is one git
// refuses to fetch into, and the preflight reads each submodule's pin from the merge's tree, never from a fetch.
func fetchArguments(fetch Fetch) []string {
	return append([]string{"fetch", "--no-recurse-submodules", "--prune", "origin"}, fetch.Refspecs...)
}

// runChecks runs checks in order and stops at the first that fails, so a refusal a check says in seconds is never kept
// waiting on the ones after it. Each verdict is said on standardOutput as it ends, `<what it checks>: passed in
// <seconds>` or `failed in <seconds>: <why>`, and after a failure each check left is said `not run`. It returns every
// verdict and what failed, empty when nothing did.
func runChecks(checking *Checking, checks []Check, now func() time.Time, standardOutput io.Writer) ([]string, string) {
	verdicts := []string{}
	failed := ""
	for _, check := range checks {
		verdict := check.Said + ": not run"
		if failed == "" {
			started := now()
			note, failure := check.Run(checking)
			took := seconds(now().Sub(started))
			verdict = check.Said + ": passed in " + took
			if failure != nil {
				verdict = check.Said + ": failed in " + took + ": " + failure.Error()
				failed = check.Said
			}
			if note != "" {
				verdict += ", " + note
			}
		}
		fmt.Fprintf(standardOutput, "submit: %s\n", verdict)
		verdicts = append(verdicts, verdict)
	}
	return verdicts, failed
}

// seconds is a time as a verdict line says it, to the tenth of a second.
func seconds(took time.Duration) string {
	return took.Round(100 * time.Millisecond).String()
}

// short is a commit as a line says it, its first 12 digits.
func short(commit string) string {
	if len(commit) > 12 {
		return commit[:12]
	}
	return commit
}

// bodyOf is the pull request's body: what opened it, the head its checks read, and each check's verdict, so its
// reviewer reads what was checked.
func bodyOf(head string, verdicts []string) string {
	return "Opened by `submit`, which ran each check below on " + short(head) + " and pushed it only once every one passed.\n\n- " + strings.Join(verdicts, "\n- ") + "\n"
}
