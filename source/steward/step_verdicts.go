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
	"regexp"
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
// answers only a run where each reads the same. A step that declares nothing never replays.
//
// Every run that can name the commit it judges keeps the verdicts of what it ran green: Integrate, Preview, Local and
// Integrated runs replay what was kept, a Warm and a ReleaseCandidate run run every step and keep what they ran, a Warm
// run looking for what replay would have answered so a step that fails fresh where a kept verdict would have replayed
// names its key too small, and under STEWARD_REPLAY=None nothing kept is read. A step replayed is never kept again, so
// its week counts from the run that ran it, and a step that ends red keeps nothing.
//
// The store is STEWARD_VERDICTS_DIRECTORY, or .cache/steward/verdicts/steps of the main checkout of the project's
// repository, kept only where git ignores it. Each verdict is its own file, `<key>.json`, holding the line
// `sha256 <digest>` and then the verdict's JSON whose digest that is, checked on every read, so a damaged verdict is a
// miss. It is written whole and renamed into place, and a run that kept one removes every verdict past its week as it
// ends, at most once a day, judging each by its file's modification time.
//
// This store is apart from the whole-verify verdict a Local run keeps (verdicts.go): on a Local verify of the checkout
// that one is looked up first, and when it answers, every step replays from it and no step verdict is read or kept.

// stepVerdictLifetime is how long a step's kept verdict answers for from when it was kept: a week, 604,800,000
// milliseconds, so even an untouched file is judged fresh weekly.
const stepVerdictLifetime = 7 * 24 * time.Hour

// stepVerdictsDirectoryPath is where step verdicts are kept below the store's root when STEWARD_VERDICTS_DIRECTORY is
// unset, beside the whole-verify verdicts in a folder of their own, since each kind prunes what isn't its own.
const stepVerdictsDirectoryPath = verdictDirectoryPath + "/steps"

// commitReadName is the name a verdict's reads keep the commit judged under, as Context.ChangeCommit reads it.
const commitReadName = "commit"

// stepVerdictDigestPrefix starts a kept step verdict's first line, before the sha256 of the JSON that follows it.
const stepVerdictDigestPrefix = "sha256 "

// stepVerdictFilePattern is a step verdict's file name, its key and `.json`.
var stepVerdictFilePattern = regexp.MustCompile(`^([0-9a-f]{64})\.json$`)

// stepVerdictsPrunedFileName is the prune's stamp beside the verdicts in a store: when a prune last went through the
// whole store, in milliseconds since 1970, as text. Every reader of the store passes over it by this name.
const stepVerdictsPrunedFileName = "pruned"

// stepVerdictsPruneInterval is how often a prune goes through the whole store: once a day, since a verdict past its
// week is already a miss at lookup, and what waits on the prune is only the store's size.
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

// readStepVerdictPolicy is this run's stepVerdictPolicy, read the first time a step asks: only a verify with a keeper
// keeps step verdicts, in STEWARD_VERDICTS_DIRECTORY or the store root's .cache when git ignores it there; it looks for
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
	read, failure := run.environment.StepVerdicts.Read(commandContext, root, run.environment.Variables)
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

// stepVerdictOf is how step's verdict is kept and replayed on this run, nil for a step that declares nothing, which
// never replays, and on any command but verify, which alone keeps step verdicts. A step that may replay and doesn't
// says why on standard output, so a person sees which input moved.
func (run *commandRun) stepVerdictOf(commandContext context.Context, step Step) *stepVerdictOfRun {
	if step.Reads == nil || run.command != report.CommandVerify {
		return nil
	}
	policy := run.readStepVerdictPolicy(commandContext)
	if policy.base == nil {
		return &stepVerdictOfRun{why: policy.why}
	}
	verdict := &stepVerdictOfRun{why: policy.why, replays: policy.replays, keeps: policy.keeps}
	verdict.lines, verdict.why = run.stepVerdictLines(step, policy)
	if verdict.lines != nil && policy.looks {
		found, reason := run.findStepVerdict(policy.directory, verdictKey(verdict.lines))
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
func (run *commandRun) stepVerdictLines(step Step, policy *stepVerdictPolicy) ([]string, string) {
	var own []string
	if step.Reads.Lines != nil {
		named, failure := step.Reads.Lines(run.environment.WorkingDirectory)
		if failure != nil {
			return nil, "its own inputs can't be named now: " + run.relative(failure.Error())
		}
		own = named
	}
	return append(slices.Clone(policy.base), stepKeyLines(step, policy.sources, run.projectVariable, own)...), policy.why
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

// findStepVerdict is the kept verdict at key in directory that answers this run, within its week and every value of
// the run it read reading the same now, or nil and why none does.
func (run *commandRun) findStepVerdict(directory string, key string) (*stepVerdict, string) {
	found, reason := findStepVerdict(directory, key, run.environment.Now())
	if found == nil {
		return nil, reason
	}
	for _, read := range found.Reads {
		now := run.runValue(read.Name)
		if (now == nil) != (read.Value == nil) || (now != nil && *now != *read.Value) {
			return nil, fmt.Sprintf("the kept run read %s as %s, and this run reads %s", read.Name, readText(read.Value), readText(now))
		}
	}
	return found, ""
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
func (run *commandRun) endReplayedStep(step Step, verdict *stepVerdictOfRun, seconds float64) {
	from := verdict.found
	run.endStepWith(report.StepEnded{Name: step.Name, Phase: step.Phase, Outcome: report.StepReplayed, Seconds: seconds,
		ReplayedFrom: &report.ReplayedFrom{Commit: from.Run.Commit, RunReason: from.Run.RunReason, RecordedAtInMilliseconds: uint64(from.RecordedAtInMilliseconds)}},
		keptRunText(from.Run))
}

// keyTooSmall is the Failure a step that failed fresh records where a kept green verdict would have replayed it, on a
// run that runs everything and compares, since its key couldn't see what changed.
func keyTooSmall(step Step, verdict *stepVerdictOfRun) string {
	return fmt.Sprintf("replay would have answered %s green from the %s run of %s, and it failed fresh: its key is too small to see what changed",
		step.Name, verdict.found.Run.RunReason, verdict.found.Run.Commit[:12])
}

// keepStepVerdict keeps the verdict of a step that ended Passed on a run that keeps, with what it read of the run. A
// step whose own inputs couldn't be named before it ran is asked again now, and kept under the key they make. A
// verdict that can't be kept is said on standard error and changes no outcome.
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
		Subject:                  run.project.Name + " " + run.invocation.word + " " + step.Name,
		RecordedAtInMilliseconds: run.environment.Now().UnixMilli(),
		RecordedBy:               "steward " + run.invocation.word,
		Run:                      keptRun{Commit: *run.judgedCommit, RunReason: run.inputs.RunReason, Tree: tree},
		Reads:                    reads,
		Inputs:                   lines,
	}
	if failure := recordStepVerdict(policy.directory, kept); failure != nil {
		fmt.Fprintf(run.environment.StandardError, "steward %s: %s's green verdict can't be kept: %s\n", run.invocation.word, plain(step.Name), run.relative(failure.Error()))
		return
	}
	run.keptStepVerdicts = true
}

// pruneStepVerdicts removes every kept step verdict whose file is past its week, at most once a day, once a run has
// kept one, saying on standard error what couldn't be removed.
func (run *commandRun) pruneStepVerdicts() {
	if !run.keptStepVerdicts || run.stepVerdicts == nil {
		return
	}
	if failure := pruneStepVerdicts(run.stepVerdicts.directory, run.environment.Now()); failure != nil {
		fmt.Fprintf(run.environment.StandardError, "steward %s: the step verdicts past their week can't be removed: %s\n", run.invocation.word, run.relative(failure.Error()))
	}
}

// findStepVerdict is the verdict directory keeps for key when it is there, its digest is its JSON's, it reads whole,
// names the same key, and was kept no more than a week before now and not after it, or nil and why it doesn't answer.
// Why names the entry by its key, never by the store's path, which is the machine's own.
func findStepVerdict(directory string, key string, now time.Time) (*stepVerdict, string) {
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
	age := now.Sub(time.UnixMilli(found.RecordedAtInMilliseconds))
	if age < 0 || age > stepVerdictLifetime {
		return nil, fmt.Sprintf("the green run of these inputs kept at %s is past its week", time.UnixMilli(found.RecordedAtInMilliseconds).UTC().Format("2006-01-02T15:04:05.000Z"))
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

// pruneStepVerdicts removes every step verdict in directory whose file is past its week at now, so the store holds
// about a week of green runs, at most once a day: a store whose stamp says it was pruned within the day before now is
// left as it is, and a stamp that is missing, doesn't read or is after now prunes, then is written anew. Each verdict's
// age is its file's modification time, read without reading the file: a verdict is written whole and renamed into
// place after its run recorded it, so its file is never older than its verdict. A verdict whose file is newer, as a
// copy makes it, or which is damaged, stays until its file's week passes, a miss at every lookup meanwhile. A directory
// that isn't there holds none to remove.
func pruneStepVerdicts(directory string, now time.Time) error {
	if prunedAt, stamped := stepVerdictsPrunedAt(directory); stamped && !prunedAt.After(now) && now.Sub(prunedAt) < stepVerdictsPruneInterval {
		return nil
	}
	entries, failure := os.ReadDir(directory)
	if errors.Is(failure, os.ErrNotExist) {
		return nil
	}
	if failure != nil {
		return unwrapPath(failure)
	}
	for _, entry := range entries {
		// The stamp is passed over by its name, and anything else whose name is no key's is no verdict of the store's.
		if entry.Name() == stepVerdictsPrunedFileName || !stepVerdictFilePattern.MatchString(entry.Name()) {
			continue
		}
		place := filepath.Join(directory, entry.Name())
		information, failure := os.Lstat(place)
		if errors.Is(failure, os.ErrNotExist) {
			continue
		}
		if failure != nil {
			return unwrapPath(failure)
		}
		if now.Sub(information.ModTime()) <= stepVerdictLifetime {
			continue
		}
		if failure := os.Remove(place); failure != nil && !errors.Is(failure, os.ErrNotExist) {
			return unwrapPath(failure)
		}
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
