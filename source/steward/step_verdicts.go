package steward

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/system-inc/steward-go/source/report"
)

// A verify keeps each green step's verdict, and a later verify whose step reads the same replays it rather than
// running it, step by step (libraries/nexus/source/steward/contract/Commands.md, verify, Verdicts kept step by step). A
// step that declares what it reads (Step.Reads) is keyed by the sha256 of every input it declares and every input the
// steward holds of every step (step_verdict_key.go), and what it reads of the run as it runs, a STEWARD_ variable, the
// commit judged or one of the project's variables, is noted through its Context and kept beside the verdict, which
// answers only a run where each reads the same. A step that declares nothing never replays. The library's Generated step
// keeps and replays each of the project's generators apart, by the same rules (generator_verdicts.go).
//
// Every run that can name the commit it judges keeps the verdicts of what it ran green: Integrate, Preview, Local and
// Integrated runs replay what was kept, a Warm and a ReleaseCandidate run run every step and keep what they ran, a Warm
// run looking for what replay would have answered so a step that fails fresh where a kept verdict would have replayed
// names its key too small, and under STEWARD_REPLAY=None nothing kept is read. A verdict replays however long ago it
// was kept, since tests are sealed and time is never an input, and the Warm run is the honesty check. A step replayed
// is never kept again; its replay sets its verdict's file's modification time to now instead. A step that ends red
// keeps nothing, and so does one green while a file its globs match no longer holds what its key read, as a test told
// to update its goldens passes by writing them and judges neither the tree before nor the one after.
//
// The store is STEWARD_VERDICTS_DIRECTORY, or .cache/steward/verdicts/steps of the main checkout of the project's
// repository, kept only where git ignores it. Each verdict is its own file, `<key>.json`, holding the line
// `sha256 <digest>` and then the verdict's JSON whose digest that is, checked on every read, so a damaged verdict is a
// miss. It is written whole and renamed into place, and a run that kept one removes every verdict no run has replayed
// in 30 days as it ends, at most once a day, judging each by its file's modification time, which is its last use.
//
// This store is apart from the whole-verify verdict a Local run keeps (verdicts.go): on a Local verify of the checkout
// that one is looked up first, and when it answers, every step replays from it and no step verdict is read or kept.

// stepVerdictsDirectoryPath is where step verdicts are kept below the store's root when STEWARD_VERDICTS_DIRECTORY is
// unset, beside the whole-verify verdicts in a folder of their own, since each kind prunes what isn't its own.
const stepVerdictsDirectoryPath = verdictDirectoryPath + "/steps"

// commitReadName is the name a verdict's reads keep the commit judged under, as Context.ChangeCommit reads it.
const commitReadName = "commit"

// changeTreeReadName and changeTreeIsCheckout are the name and value a step's read of the change's files is kept under
// (Context.ChangeTree). The step judges those files and its key reads the checkout's, so its verdict is kept, and answers
// a run, only where the two are the same: where the change named is the commit the checkout holds, with nothing
// uncommitted, or no change is named and the checkout is the tree judged. The same files at a later commit then replay.
const (
	changeTreeReadName   = "change tree"
	changeTreeIsCheckout = "the checkout"
)

// changeNamedReadName is the name a step's read of whether a change is named is kept under (Context.ChangeFiles).
const changeNamedReadName = "change named"

// changeNamedValue is the value that read is kept with.
func changeNamedValue(named bool) *string {
	if named {
		return new("yes")
	}
	return new("no")
}

// stepVerdictDigestPrefix starts a kept step verdict's first line, before the sha256 of the JSON that follows it.
const stepVerdictDigestPrefix = "sha256 "

// stepVerdictsPrunedFileName is the prune's stamp beside the verdicts in a store: when a prune last went through the
// whole store, in milliseconds since 1970, as text. Every reader of the store passes over it by this name.
const stepVerdictsPrunedFileName = "pruned"

// stepVerdictsPruneInterval is how often a prune goes through the whole store: once a day, since what waits on the
// prune is only the store's size.
const stepVerdictsPruneInterval = 24 * time.Hour

// stepVerdict is one kept step verdict as the contract spells it.
type stepVerdict struct {
	// Key is the key it is kept under, the sha256 of Inputs.
	Key string `json:"key"`
	// Subject is the project, the command and the step, for a person reading it.
	Subject string `json:"subject"`
	// RecordedAtInMilliseconds is when it was kept, in milliseconds since the Unix epoch.
	RecordedAtInMilliseconds int64 `json:"recordedAtInMilliseconds"`
	// RecordedBy is who kept it: `steward verify`.
	RecordedBy string `json:"recordedBy"`
	// Run is the run that kept it: the commit it judged, its run reason and what its tree held beside its commits.
	Run keptRun `json:"run"`
	// Reads are each value of the run the step read, which must read the same for the verdict to answer.
	Reads []verdictRead `json:"reads"`
	// Inputs are the key's lines.
	Inputs []string `json:"inputs"`
}

// keptRun is the run a kept step verdict came from: the commit it judged, why it ran, and what its tree held beside
// that commit, which a replayed step's end names, so a replay of a lane's own edits never reads as a replay of its
// commit alone. A verdict kept with no tree reads its Tree empty, as Unknown, never as Committed.
type keptRun struct {
	Commit    string           `json:"commit"`
	RunReason report.RunReason `json:"runReason"`
	Tree      StepVerdictTree  `json:"tree"`
}

// keptRunText is how a replayed step's end names the run its kept verdict came from: its run reason and commit, and
// whether that run's tree held changes not committed. A verdict kept with no tree may have held them.
func keptRunText(kept keptRun) string {
	named := fmt.Sprintf("from the %s run of %s", kept.RunReason, kept.Commit[:12])
	switch kept.Tree {
	case StepVerdictTreeCommitted:
		return named
	case StepVerdictTreeUncommitted:
		return named + " with uncommitted changes"
	}
	return named + ", which may have held uncommitted changes"
}

// stepVerdictPolicy is how this run keeps and replays step verdicts, read once, on the first step that declares what it
// reads: whether it looks for kept verdicts, whether one found replays, whether it keeps what it ran green, the
// directory they are kept in, why a step that may replay runs, and the key lines every step's holds. A run that keeps
// and replays none holds why alone.
type stepVerdictPolicy struct {
	looks     bool
	replays   bool
	keeps     bool
	directory string
	why       string
	base      []string
	sources   stepKeySources
}

// stepVerdictOfRun is how one step's verdict is kept and replayed on this run: its key's lines, nil when they can't be
// named now, why it runs when it may replay, the kept verdict that answers its key, and whether a verdict found
// replays and whether a green run of it is kept.
type stepVerdictOfRun struct {
	lines   []string
	why     string
	found   *stepVerdict
	replays bool
	keeps   bool
}

// readStepVerdictPolicy is this run's stepVerdictPolicy, read the first time a step asks: only a verify or a test with a
// keeper keeps step verdicts, in STEWARD_VERDICTS_DIRECTORY or the store root's .cache when git ignores it there; it looks for
// kept verdicts unless STEWARD_REPLAY is None or the run is a ReleaseCandidate, which runs every step; one found
// replays on any run but a Warm one, which runs everything and compares; and a run keeps what it ran green when it can
// name the commit it judges. What can't be read, a tree or a build that can't be named, keeps and replays nothing, and
// is said once.
func (run *commandRun) readStepVerdictPolicy(commandContext context.Context) *stepVerdictPolicy {
	if run.stepVerdicts != nil {
		return run.stepVerdicts
	}
	none := func(why string) *stepVerdictPolicy {
		run.stepVerdicts = &stepVerdictPolicy{why: why}
		return run.stepVerdicts
	}
	if run.environment.StepVerdicts.Read == nil {
		return none("this run keeps no step verdicts")
	}
	root := run.environment.WorkingDirectory
	read, failure := run.environment.StepVerdicts.Read(commandContext, root, run.environment.Variables, run.treeHistory())
	if failure != nil {
		why := "no step verdict is kept or replayed: " + run.relative(failure.Error())
		run.say("%s", why)
		return none(why)
	}
	directory := filepath.Join(read.StoreRoot, filepath.FromSlash(stepVerdictsDirectoryPath))
	if run.inputs.VerdictsDirectory != nil {
		directory = *run.inputs.VerdictsDirectory
		if !filepath.IsAbs(directory) {
			directory = filepath.Join(root, directory)
		}
	} else if !read.StoreIgnored {
		why := fmt.Sprintf("%s is unset and the checkout the store would be kept in doesn't ignore %s, so no step verdict is kept or replayed, since one kept there would be a change in its tree", VariableVerdictsDirectory, stepVerdictsDirectoryPath)
		run.say("%s", why)
		return none(why)
	}
	toolchains := map[string]string{}
	for name := range run.project.Toolchains {
		if run.machine != nil {
			toolchains[name] = run.machine.Toolchains[name]
		} else {
			toolchains[name] = ""
		}
	}
	sources := stepKeySources{project: run.project.Name, flags: run.invocation.flags, toolchains: toolchains, read: read, digests: newTreeDigests(root)}
	base, failure := stepKeyBase(sources)
	if failure != nil {
		why := "no step verdict is kept or replayed: " + run.relative(failure.Error())
		run.say("%s", why)
		return none(why)
	}
	policy := &stepVerdictPolicy{
		looks:     run.inputs.Replay == ReplayKept && run.inputs.RunReason != report.RunReasonReleaseCandidate,
		keeps:     run.judgedCommit != nil,
		directory: directory,
		base:      base,
		sources:   sources,
		why:       "no kept green run of these inputs",
	}
	policy.replays = policy.looks && run.inputs.RunReason != report.RunReasonWarm
	switch {
	case run.inputs.RunReason == report.RunReasonReleaseCandidate:
		policy.why = "a ReleaseCandidate run runs every step"
	case run.inputs.Replay == ReplayNone:
		policy.why = VariableReplay + " is None, so nothing kept is read"
	case run.inputs.RunReason == report.RunReasonWarm:
		policy.why = "a Warm run runs every step, and compares what replay would have answered"
	}
	run.stepVerdicts = policy
	return policy
}

// treeHistory is what a folder of the tree with no `.git` is listed through: the history STEWARD_GIT_REPOSITORY names, or
// the checkout's own when that is unset, at the commit the run judges.
func (run *commandRun) treeHistory() TreeHistory {
	root := run.environment.WorkingDirectory
	history := TreeHistory{Named: run.inputs.GitRepository != nil, Scratch: run.environment.TemporaryDirectory}
	if history.Named {
		history.GitDirectory = historyGitDirectory(root, *run.inputs.GitRepository)
	} else if gitDirectory, found := gitDirectoryOf(root); found {
		history.GitDirectory = gitDirectory
	}
	if run.judgedCommit != nil {
		history.Commit = *run.judgedCommit
	}
	return history
}

// stepVerdictOf is how step's verdict is kept and replayed on this run, nil for a step that declares nothing, which
// never replays, and on any command but verify and test, which alone keep step verdicts: a step test runs is one of
// verify's or runs only when named, and keeps and replays as verify's do (libraries/nexus/source/steward/contract/
// Commands.md, test). A test asked for packages alone keeps and replays nothing, since a person who names one asked for
// it to run. A step that may replay and doesn't says why on standard output, so a person sees which input moved.
func (run *commandRun) stepVerdictOf(commandContext context.Context, step Step) *stepVerdictOfRun {
	if step.Reads == nil || (run.command != report.CommandVerify && run.command != report.CommandTest) || len(run.invocation.packages) > 0 {
		return nil
	}
	policy := run.readStepVerdictPolicy(commandContext)
	if policy.base == nil {
		return &stepVerdictOfRun{why: policy.why}
	}
	verdict := &stepVerdictOfRun{why: policy.why, replays: policy.replays, keeps: policy.keeps}
	verdict.lines, verdict.why = run.stepVerdictLines(step, policy)
	if verdict.lines != nil && policy.looks {
		found, reason := run.findStepVerdict(commandContext, policy.directory, verdictKey(verdict.lines), step.Reads.Files)
		verdict.found = found
		if found == nil {
			verdict.why = reason
		}
	}
	if verdict.found == nil || !verdict.replays {
		run.say("%s runs: %s", plain(step.Name), verdict.why)
	}
	return verdict
}

// stepVerdictLines are step's key lines, the base's and then its own, or nil and why its own inputs can't be named now.
// The lines it declares are named first, even when its own can't be, so the files its globs match are read before it
// runs even when it names its own only after, and its keep holds those files to what was read then
// (filesChangedSinceKeyed).
func (run *commandRun) stepVerdictLines(step Step, policy *stepVerdictPolicy) ([]string, string) {
	declared := stepKeyLines(step, policy.sources, run.projectVariable, nil)
	var own []string
	if step.Reads.Lines != nil {
		named, failure := step.Reads.Lines(run.environment.WorkingDirectory)
		if failure != nil {
			return nil, "its own inputs can't be named now: " + run.relative(failure.Error())
		}
		own = named
	}
	return slices.Concat(stepKeyBaseOf(step, policy.base), declared, own), policy.why
}

// projectVariable reads one of the project's own variables by its name, as a step's key and its kept reads hold it.
func (run *commandRun) projectVariable(name string) (string, bool) {
	value, set := run.environment.Variables[name]
	return value, set
}

// runValue is a value of the run as a step reads it, by the name a kept verdict's reads keep it under: the commit
// judged, a STEWARD_ variable as its grammar read it, or one of the project's own variables. Nil is unset.
func (run *commandRun) runValue(name string) *string {
	switch name {
	case commitReadName:
		return run.judgedCommit
	case changeNamedReadName:
		return changeNamedValue(run.inputs.ChangeCommit != nil)
	case changeTreeReadName:
		// Whether it is one is asked of git once every other read answers (findStepVerdict).
		return new(changeTreeIsCheckout)
	case VariableRunReason:
		return new(string(run.inputs.RunReason))
	case VariableChangeCommit:
		return run.inputs.ChangeCommit
	case VariableBaseCommit:
		return run.inputs.BaseCommit
	case VariableGitRepository:
		return run.inputs.GitRepository
	case VariableTask:
		return run.inputs.Task
	case VariablePreviousBaseline:
		if run.inputs.PreviousBaseline == nil {
			return nil
		}
		return new(string(run.inputs.PreviousBaseline))
	case VariableCacheDirectory:
		return run.inputs.CacheDirectory
	case VariableVerdictsDirectory:
		return run.inputs.VerdictsDirectory
	case VariableArtifactsDirectory:
		return run.inputs.ArtifactsDirectory
	case VariableReplay:
		return new(string(run.inputs.Replay))
	}
	if value, set := run.projectVariable(name); set {
		return &value
	}
	return nil
}

// findStepVerdict is the kept verdict at key in directory that answers this run, every value of the run it read
// reading the same now, or nil and why none does. One of a step that read the change's files, declaring those its globs
// match, answers only where the checkout is the change's tree, asked of git last (changeTreeProblem).
func (run *commandRun) findStepVerdict(bounded context.Context, directory string, key string, globs []string) (*stepVerdict, string) {
	found, reason := findStepVerdict(directory, key)
	if found == nil {
		return nil, reason
	}
	for _, read := range found.Reads {
		now := run.runValue(read.Name)
		if (now == nil) != (read.Value == nil) || (now != nil && *now != *read.Value) {
			return nil, fmt.Sprintf("the kept run read %s as %s, and this run reads %s", read.Name, readText(read.Value), readText(now))
		}
	}
	if slices.ContainsFunc(found.Reads, func(read verdictRead) bool { return read.Name == changeTreeReadName }) {
		if problem := run.changeTreeProblem(bounded, globs); problem != "" {
			return nil, "the kept run judged the change's tree, and " + problem
		}
	}
	return found, ""
}

// checkoutHeld is what the checkout held when git was asked: the commit checked out, nil when it can't be read or moved
// meanwhile, and whether anything beside it was there.
type checkoutHeld struct {
	head *string
	tree StepVerdictTree
}

// checkedOut is the commit checked out now: HEAD's, or, for a root laid with no `.git` and listed through the history the
// runner named, the commit it is listed by, which its files are held to.
func (run *commandRun) checkedOut() *string {
	root := run.environment.WorkingDirectory
	if _, failure := os.Stat(filepath.Join(root, ".git")); errors.Is(failure, os.ErrNotExist) && run.inputs.GitRepository != nil {
		return run.judgedCommit
	}
	return readHead(root)
}

// readCheckout reads what the checkout holds now, the commit read on both sides of git's status, so a checkout moved
// between them is none.
func (run *commandRun) readCheckout(bounded context.Context, policy *stepVerdictPolicy) checkoutHeld {
	held := checkoutHeld{head: run.checkedOut(), tree: StepVerdictTreeUnknown}
	if policy.sources.read.ReadTree != nil {
		held.tree = policy.sources.read.ReadTree(bounded)
	}
	if after := run.checkedOut(); held.head != nil && (after == nil || *after != *held.head) {
		held.head = nil
	}
	return held
}

// notHolding is why a checkout that held this isn't exactly the tree of commit, in the words that follow what was
// judged, empty when it is.
func (held checkoutHeld) notHolding(commit string) string {
	switch {
	case held.head == nil || *held.head != commit:
		return fmt.Sprintf("the commit %s isn't the one checked out", commit[:12])
	case held.tree != StepVerdictTreeCommitted:
		return fmt.Sprintf("the checkout may hold changes not committed, which aren't in the commit %s", commit[:12])
	}
	return ""
}

// changeTreeProblem is why the change's tree isn't the checkout the keys of this run are read from, asked of git now,
// empty when it is, as it is where no change is named. The files globs match are then held to what a key read of them,
// since one edited as it was read and put back before git was asked would key the edit as the change's.
func (run *commandRun) changeTreeProblem(bounded context.Context, globs []string) string {
	if run.inputs.ChangeCommit == nil {
		return ""
	}
	policy := run.readStepVerdictPolicy(bounded)
	if problem := run.readCheckout(bounded, policy).notHolding(*run.inputs.ChangeCommit); problem != "" {
		return problem
	}
	if changes := run.keyedFilesChanged(globs, policy); len(changes) > 0 {
		return "the files its globs match changed since its key read them: " + plain(namedAtMost(changes, stepFilesChangedNamedMost))
	}
	return ""
}

// readText is a read value in words for a person: its text, or unset.
func readText(value *string) string {
	if value == nil {
		return "unset"
	}
	return plain(*value)
}

// endReplayedStep ends a step its kept verdict answered: Replayed, standing alone, its seconds what deciding took,
// naming the run the verdict came from and whether its tree held uncommitted changes, and saying so on standard output.
// The verdict's file is marked as used now first, so the prune counts its 30 days from this run.
func (run *commandRun) endReplayedStep(step Step, verdict *stepVerdictOfRun, seconds float64) {
	from := verdict.found
	run.markStepVerdictReplayed(from.Key)
	run.endStepWith(report.StepEnded{Name: step.Name, Phase: step.Phase, Outcome: report.StepReplayed, Seconds: seconds,
		ReplayedFrom: from.replayedFrom()},
		keptRunText(from.Run))
}

// replayedFrom is the run that kept the verdict, as a replayed step's end names it.
func (kept *stepVerdict) replayedFrom() *report.ReplayedFrom {
	return &report.ReplayedFrom{Commit: kept.Run.Commit, RunReason: kept.Run.RunReason, RecordedAtInMilliseconds: uint64(kept.RecordedAtInMilliseconds)}
}

// markStepVerdictReplayed marks the kept step verdict at key replayed now, so the prune counts its 30 days from this
// run, saying on standard error when it can't be: a mark left unmade costs at most a rerun once the prune removes the
// verdict, so it changes no outcome.
func (run *commandRun) markStepVerdictReplayed(key string) {
	// A verdict is found only through the run's policy, so a run without one has nothing to mark.
	if run.stepVerdicts == nil {
		return
	}
	if failure := markVerdictReplayed(run.stepVerdicts.directory, key, run.environment.Now()); failure != nil {
		fmt.Fprintf(run.environment.StandardError, "steward %s: the replayed step verdict's use can't be marked: %s\n", run.invocation.word, run.relative(failure.Error()))
	}
}

// keyTooSmall is the Failure a step that failed fresh records where a kept green verdict would have replayed it, on a
// run that runs everything and compares, since its key couldn't see what changed.
func keyTooSmall(step Step, verdict *stepVerdictOfRun) string {
	return fmt.Sprintf("replay would have answered %s green from the %s run of %s, and it failed fresh: its key is too small to see what changed",
		step.Name, verdict.found.Run.RunReason, verdict.found.Run.Commit[:12])
}

// stepFilesChangedNamedMost bounds how many paths the line saying a step's verdict isn't kept for its files names, the
// rest counted: the first few are what a person reads to find what wrote them.
const stepFilesChangedNamedMost = 3

// keepStepVerdict keeps the verdict of a step that ended Passed on a run that keeps, with what it read of the run. A
// step whose own inputs couldn't be named before it ran is asked again now, and kept under the key they make. One
// whose files no longer hold what its key read keeps nothing (filesChangedSinceKeyed). A verdict that isn't kept is
// said, and changes no outcome.
func (run *commandRun) keepStepVerdict(stepContext *Context) {
	verdict := stepContext.verdict
	policy := run.stepVerdicts
	if verdict == nil || !verdict.keeps || policy == nil || policy.base == nil || run.judgedCommit == nil {
		return
	}
	step := stepContext.step
	lines := verdict.lines
	if lines == nil {
		var why string
		lines, why = run.stepVerdictLines(step, policy)
		if lines == nil {
			run.say("%s's green verdict isn't kept: %s", plain(step.Name), why)
			return
		}
	}
	reads := stepContext.readsNow()
	// A step that read the change's files judged those and not the files its key names, so git is asked whether the
	// checkout is exactly them.
	readsChange := run.inputs.ChangeCommit != nil && slices.ContainsFunc(reads, func(read verdictRead) bool { return read.Name == changeTreeReadName })
	why := ""
	if readsChange {
		why = run.changeTreeProblem(stepContext, step.Reads.Files)
	}
	if why == "" {
		why = run.filesChangedSinceKeyed(step.Reads.Files, policy, run.listTreeAgain(stepContext, policy))
	}
	// The checkout may have moved while the files were read again, with none of them changing.
	if head := run.checkedOut(); why == "" && readsChange && (head == nil || *head != *run.inputs.ChangeCommit) {
		why = checkoutHeld{head: head}.notHolding(*run.inputs.ChangeCommit)
	}
	if why != "" {
		run.say("%s's green verdict isn't kept: %s", plain(step.Name), why)
		return
	}
	run.recordGreen(policy, step.Name, lines, reads)
}

// recordGreen keeps a green verdict under the key lines make, named for a person by the step, or by the step and its
// unit, with the values of the run it read. One that can't be written is said, and changes no outcome. A run that can't
// name the commit it judges keeps none.
func (run *commandRun) recordGreen(policy *stepVerdictPolicy, named string, lines []string, reads []verdictRead) {
	if run.judgedCommit == nil {
		return
	}
	if reads == nil {
		reads = []verdictRead{}
	}
	// The tree was read once, with the run's other sources, and one the keeper couldn't say is Unknown.
	tree := policy.sources.read.Tree
	if !slices.Contains(stepVerdictTrees, tree) {
		tree = StepVerdictTreeUnknown
	}
	kept := stepVerdict{
		Key:                      verdictKey(lines),
		Subject:                  run.project.Name + " " + run.invocation.word + " " + named,
		RecordedAtInMilliseconds: run.environment.Now().UnixMilli(),
		RecordedBy:               "steward " + run.invocation.word,
		Run:                      keptRun{Commit: *run.judgedCommit, RunReason: run.inputs.RunReason, Tree: tree},
		Reads:                    reads,
		Inputs:                   lines,
	}
	if failure := recordStepVerdict(policy.directory, kept); failure != nil {
		fmt.Fprintf(run.environment.StandardError, "steward %s: %s's green verdict can't be kept: %s\n", run.invocation.word, plain(named), run.relative(failure.Error()))
		return
	}
	run.keptStepVerdicts = true
}

// treeListedAgain is the tree's files listed again after a step ran, or why they can't be.
type treeListedAgain struct {
	TreeFiles
	problem string
}

// listTreeAgain lists the tree's files as they are now, bounded ending with the command's deadline.
func (run *commandRun) listTreeAgain(bounded context.Context, policy *stepVerdictPolicy) treeListedAgain {
	if policy.sources.read.ListFiles == nil {
		return treeListedAgain{problem: "the tree's files can't be listed again, so a file added under its globs can't be seen"}
	}
	listed, failure := policy.sources.read.ListFiles(bounded)
	if failure != nil {
		return treeListedAgain{problem: "the tree's files can't be listed again, so a file added under its globs can't be seen: " + run.relative(failure.Error())}
	}
	return treeListedAgain{TreeFiles: listed}
}

/*
 * filesChangedSinceKeyed is why a green verdict isn't kept when the tree the globs it declares match no longer holds what
 * its key read, empty when it does: a step may write what it judges, as a test told to update its goldens passes by writing
 * them, and that pass certifies neither tree. Each file of the run's listing its globs match is read fresh and held to
 * the entry and digest its key line was read with (treeDigests.changeOf), so a write by the step, by a step that ran
 * before it once its key was read, or by one running alongside it, each keeps nothing. again is the tree's files listed
 * again since, so a file its globs match that the run's listing didn't hold is one added. A tree whose files can't be
 * listed again keeps nothing, since an added file can't be seen, and neither does one whose submodules nothing was laid of
 * are others now, since every key names those and their pins. Declaring no globs reads no file of the tree.
 */
func (run *commandRun) filesChangedSinceKeyed(globs []string, policy *stepVerdictPolicy, again treeListedAgain) string {
	changes := run.keyedFilesChanged(globs, policy)
	if again.problem != "" {
		return again.problem
	}
	if !slices.Equal(again.Unlaid, policy.sources.read.Unlaid) {
		return "a submodule was laid, or its pin moved, since its key was read"
	}
	for _, file := range again.Files {
		// The run's listing is sorted by code point, which is how Go orders strings.
		if _, listedBefore := slices.BinarySearch(policy.sources.read.Files, file); !listedBefore && globsMatch(globs, file) {
			changes = append(changes, file+" added")
		}
	}
	if len(changes) == 0 {
		return ""
	}
	slices.Sort(changes)
	return "the files its globs match changed since its key read them: " + plain(namedAtMost(changes, stepFilesChangedNamedMost))
}

// keyedFilesChanged are the files of the run's listing globs match that no longer hold what a key read of them, each
// with how, in the listing's order.
func (run *commandRun) keyedFilesChanged(globs []string, policy *stepVerdictPolicy) []string {
	// A tree that can't be opened holds no bytes to compare, so every file whose size or a time moved counts as changed.
	root, failure := os.OpenRoot(run.environment.WorkingDirectory)
	if failure == nil {
		defer root.Close()
	}
	var changes []string
	for _, file := range policy.sources.read.Files {
		if !globsMatch(globs, file) {
			continue
		}
		if change := policy.sources.digests.changeOf(file, root); change != "" {
			changes = append(changes, file+" "+change)
		}
	}
	return changes
}

// pruneStepVerdicts removes every kept step verdict no run has replayed in 30 days, at most once a day, once a run has
// kept one, saying on standard error what couldn't be removed.
func (run *commandRun) pruneStepVerdicts() {
	if !run.keptStepVerdicts || run.stepVerdicts == nil {
		return
	}
	if failure := pruneStepVerdicts(run.stepVerdicts.directory, run.environment.Now()); failure != nil {
		fmt.Fprintf(run.environment.StandardError, "steward %s: the step verdicts no run has replayed in 30 days can't be removed: %s\n", run.invocation.word, run.relative(failure.Error()))
	}
}

// findStepVerdict is the verdict directory keeps for key when it is there, its digest is its JSON's, it reads whole,
// and names the same key, or nil and why it doesn't answer. When it was kept is a fact a reader shows and never a
// reason to refuse it. Why names the entry by its key, never by the store's path, which is the machine's own.
func findStepVerdict(directory string, key string) (*stepVerdict, string) {
	if !verdictKeyPattern.MatchString(key) {
		return nil, key + " is no verdict key"
	}
	text, failure := os.ReadFile(filepath.Join(directory, key+".json"))
	if errors.Is(failure, os.ErrNotExist) {
		return nil, "no kept green run of these inputs"
	}
	if failure != nil {
		return nil, fmt.Sprintf("the kept verdict %s can't be read: %v", key[:12], unwrapPath(failure))
	}
	found, failure := readStepVerdict(text)
	if failure != nil {
		return nil, fmt.Sprintf("the kept verdict %s is no verdict: %v", key[:12], failure)
	}
	if found.Key != key {
		return nil, fmt.Sprintf("the kept verdict %s holds the verdict of another key", key[:12])
	}
	return found, ""
}

// readStepVerdict reads a step verdict's file whole: the line `sha256 <digest>`, the digest of what follows it, and
// then one JSON object holding every field and nothing else, its run naming a commit of 40 lowercase hex digits, a
// run reason of the contract's and, when it names one, a tree of the contract's, and each read a name. A run naming no
// tree reads its Tree empty, as Unknown.
func readStepVerdict(text []byte) (*stepVerdict, error) {
	digestLine, body, found := bytes.Cut(text, []byte("\n"))
	if !found || string(digestLine) != stepVerdictDigestPrefix+sha256Text(body) {
		return nil, errors.New("it doesn't hold the digest of its verdict")
	}
	var read struct {
		Key                      *string        `json:"key"`
		Subject                  *string        `json:"subject"`
		RecordedAtInMilliseconds *int64         `json:"recordedAtInMilliseconds"`
		RecordedBy               *string        `json:"recordedBy"`
		Run                      *keptRun       `json:"run"`
		Reads                    *[]verdictRead `json:"reads"`
		Inputs                   *[]string      `json:"inputs"`
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if failure := decoder.Decode(&read); failure != nil {
		return nil, failure
	}
	if _, failure := decoder.Token(); !errors.Is(failure, io.EOF) {
		return nil, errors.New("something follows its object")
	}
	if read.Key == nil || read.Subject == nil || read.RecordedAtInMilliseconds == nil || read.RecordedBy == nil || read.Run == nil ||
		read.Reads == nil || read.Inputs == nil {
		return nil, errors.New("a field is missing")
	}
	if !isLowercaseHex(read.Run.Commit, 40) || !slices.Contains(report.RunReasons, read.Run.RunReason) {
		return nil, errors.New("its run names no commit or run reason of the contract's")
	}
	if read.Run.Tree != "" && !slices.Contains(stepVerdictTrees, read.Run.Tree) {
		return nil, errors.New("its run names a tree that isn't one of the contract's")
	}
	if slices.ContainsFunc(*read.Reads, func(each verdictRead) bool { return each.Name == "" }) {
		return nil, errors.New("a read names nothing")
	}
	return &stepVerdict{Key: *read.Key, Subject: *read.Subject, RecordedAtInMilliseconds: *read.RecordedAtInMilliseconds,
		RecordedBy: *read.RecordedBy, Run: *read.Run, Reads: *read.Reads, Inputs: *read.Inputs}, nil
}

// stepVerdictText is a kept step verdict's file: the line `sha256 <digest>`, the digest of the verdict's JSON, then that
// JSON.
func stepVerdictText(kept stepVerdict) ([]byte, error) {
	var body bytes.Buffer
	encoder := json.NewEncoder(&body)
	encoder.SetEscapeHTML(false)
	if failure := encoder.Encode(kept); failure != nil {
		return nil, failure
	}
	// The encoder ends its value with a line feed, which the verdict's JSON, as JSON.stringify writes it, doesn't hold.
	encoded := bytes.TrimSuffix(body.Bytes(), []byte("\n"))
	return append([]byte(stepVerdictDigestPrefix+sha256Text(encoded)+"\n"), encoded...), nil
}

// recordStepVerdict keeps kept in directory under its key, whole or not at all: written to a file of its own beside it
// and renamed over it, so a lane reading the store at once sees the old verdict or the new, never part of one.
func recordStepVerdict(directory string, kept stepVerdict) error {
	if !verdictKeyPattern.MatchString(kept.Key) {
		return fmt.Errorf("%s is no verdict key", kept.Key)
	}
	text, failure := stepVerdictText(kept)
	if failure != nil {
		return failure
	}
	return writeFileWhole(directory, kept.Key+".json", text)
}

// stepVerdictsPrunedAt is when the prune last went through the store in directory, as its stamp says, or false when
// no stamp there reads as a time: a stamp that is missing or doesn't read is none, so a damaged stamp never stops a
// prune.
func stepVerdictsPrunedAt(directory string) (time.Time, bool) {
	text, failure := os.ReadFile(filepath.Join(directory, stepVerdictsPrunedFileName))
	if failure != nil {
		return time.Time{}, false
	}
	milliseconds, failure := strconv.ParseInt(strings.TrimSpace(string(text)), 10, 64)
	if failure != nil {
		return time.Time{}, false
	}
	return time.UnixMilli(milliseconds), true
}

// pruneStepVerdicts removes every step verdict in directory no run has replayed in 30 days before now, at most once a
// day: a store whose stamp says it was pruned within the day before now is left as it is, and a stamp that is missing,
// doesn't read or is after now prunes, then is written anew. Each verdict's last use is its file's modification time,
// read without reading the file (pruneUnusedVerdicts): its run wrote it whole and renamed it into place, and each
// replay sets its time since. A damaged verdict is a miss at every lookup, so no replay marks it, and it goes once its
// file's 30 days pass. A directory that isn't there holds none to remove, and is never made for the stamp.
func pruneStepVerdicts(directory string, now time.Time) error {
	if prunedAt, stamped := stepVerdictsPrunedAt(directory); stamped && !prunedAt.After(now) && now.Sub(prunedAt) < stepVerdictsPruneInterval {
		return nil
	}
	if _, failure := os.Lstat(directory); errors.Is(failure, os.ErrNotExist) {
		return nil
	}
	// The stamp's name is no key's, so the prune passes over it as no verdict of the store's.
	if failure := pruneUnusedVerdicts(directory, now); failure != nil {
		return failure
	}
	return writeFileWhole(directory, stepVerdictsPrunedFileName, []byte(strconv.FormatInt(now.UnixMilli(), 10)+"\n"))
}

// writeFileWhole writes content to name in directory, making the directory, whole or not at all: to a file of its own
// beside it, then renamed over it, so a reader sees the old file or the new, never part of one.
func writeFileWhole(directory string, name string, content []byte) error {
	if failure := os.MkdirAll(directory, 0o755); failure != nil {
		return unwrapPath(failure)
	}
	written, failure := os.CreateTemp(directory, name+".*.writing")
	if failure != nil {
		return unwrapPath(failure)
	}
	_, failure = written.Write(content)
	failure = errors.Join(failure, written.Close())
	if failure == nil {
		failure = os.Rename(written.Name(), filepath.Join(directory, name))
	}
	if failure != nil {
		// Ignored: the file half written is the run's own, and one left behind matches no verdict's name.
		_ = os.Remove(written.Name())
		return unwrapPath(failure)
	}
	return nil
}
