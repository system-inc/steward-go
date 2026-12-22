package steward

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/system-inc/steward-go/source/report"
)

// Verify's Generated step and generate keep and replay each generator apart, as a unit of the step
// (libraries/nexus/source/steward/contract/Commands.md, verify, What a step declares, and generate, Kept verdicts), when
// every generator of the project says what it reads (Generator.Inputs). A generator's key is the Generated step's own,
// the steward's build in it since a generator is the steward's code at work, then `unit "<words>"`, then a line for each
// file its globs match and the lines it names itself, so a change that reaches one generator's inputs runs that
// generator alone. A kept green says two things: the generator made these files from these inputs, and the tree held
// them as made. verify and generate find and keep under one key in one store, so each replays what the other kept.
//
// The key is read from the checkout's disk, and a generator may be judged on a commit instead: an InPlace one always is
// on verify, and any is when STEWARD_CHANGE_COMMIT is set. Such a generator is neither looked up nor kept unless the
// checkout holds exactly that commit, since a green of the commit kept under the bytes of an edit would answer for the
// edit once it was committed, though nothing ever judged it.

// GeneratorInputs is what a generator says it reads, so a green run of it is kept and a later verify or generate whose
// inputs read the same replays it rather than running it.
type GeneratorInputs struct {
	// Files are globs of the tree's files, relative to the root with forward slashes, each over whole folders as
	// StepReads.Files are: every file the generator reads, and every file it makes or no longer makes, since a kept green
	// also says the tree holds those as made. A generator that makes a file none of these match keeps nothing, and
	// standard error names the file.
	Files []string
	// Lines names the inputs no glob over whole folders names, such as the version of a tool other than go that it runs,
	// each a line written as the key's other lines are. root is the project's root. An error says why they can't be named
	// now, and the generator then runs and keeps nothing. Nil names none.
	Lines func(root string) ([]string, error)
}

// generatorVerdict is how one generator's verdict is kept and replayed on this run.
type generatorVerdict struct {
	words string
	// files are the globs it declares.
	files []string
	// lines are its key's lines, nil when it can't be keyed on this run, and why says why it runs.
	lines []string
	why   string
	// found is the kept verdict that answers its key, nil for none, and replays whether one found replays, which a Warm
	// run's doesn't.
	found   *stepVerdict
	replays bool
	// keeps says whether a green run of it is kept.
	keeps bool
	// reads are the values of the run the generator's own functions read, which a kept verdict answers only when they
	// read the same.
	reads []verdictRead
}

// answered says whether a kept verdict stands for the generator, so it doesn't run. A nil verdict answers nothing.
func (verdict *generatorVerdict) answered() bool {
	return verdict != nil && verdict.found != nil && verdict.replays
}

// generatorVerdicts are how a Generated step, or a generate, keeps and replays the project's generators. The run's own
// goroutine reads every key and keeps every verdict; the step's only reads what was decided before it started and notes
// each generator that ran green.
type generatorVerdicts struct {
	run    *commandRun
	policy *stepVerdictPolicy
	// judging is true on verify, which judges the tree, and false on generate, which writes the checkout.
	judging bool
	// decided is each generator's verdict by its words, all decided before a Generated step starts. Generate decides
	// each at its turn, and leaves it empty.
	decided map[string]*generatorVerdict
	// green are the generators that ran and found the tree holding what they make, for keep.
	green []*generatorVerdict
}

// generatorVerdictsOf is how the run keeps and replays generators, nil when any of them says nothing of what it reads:
// the step then declares nothing, so none is kept or replayed and no unit is written.
func (run *commandRun) generatorVerdictsOf(bounded context.Context, generators []Generator, judging bool) *generatorVerdicts {
	if !everyInputsSaid(generators) {
		return nil
	}
	return &generatorVerdicts{run: run, policy: run.readStepVerdictPolicy(bounded), judging: judging, decided: map[string]*generatorVerdict{}}
}

// everyInputsSaid says whether every generator says what it reads, and there is one.
func everyInputsSaid(generators []Generator) bool {
	listed := generatorGrammar.listed(generators, nil)
	return len(listed) > 0 && !slices.ContainsFunc(listed, func(each listedGenerator) bool { return each.entry.Inputs == nil })
}

// decideAll decides every generator before the Generated step starts, saying on standard output why each that may
// replay and doesn't runs, as a step that may replay says it.
func (verdicts *generatorVerdicts) decideAll(generators []Generator) {
	for _, listed := range generatorGrammar.listed(generators, nil) {
		verdict := verdicts.decide(listed)
		verdicts.decided[listed.words] = verdict
		if verdicts.policy.base != nil && !verdict.answered() {
			verdicts.run.say("%s runs %s: %s", GeneratedStepName, plain(listed.words), verdict.why)
		}
	}
}

// of is what was decided of the generator words name, nil when generators aren't kept on this run.
func (verdicts *generatorVerdicts) of(words string) *generatorVerdict {
	if verdicts == nil {
		return nil
	}
	return verdicts.decided[words]
}

// decide keys one generator and looks for the kept verdict that answers it, marking one that replays as used now.
func (verdicts *generatorVerdicts) decide(listed listedGenerator) *generatorVerdict {
	run, policy, inputs := verdicts.run, verdicts.policy, listed.entry.Inputs
	verdict := &generatorVerdict{words: listed.words, files: inputs.Files, why: policy.why}
	if policy.base == nil {
		return verdict
	}
	if problem := verdicts.commitUnkeyed(listed.entry); problem != "" {
		verdict.why = problem
		return verdict
	}
	// The files are read before the generator names its own lines, so what its keep is held to is read first.
	lines := slices.Concat(policy.base, []string{
		"step " + string(report.PhaseCheck) + " " + jsonText(GeneratedStepName),
		"unit " + jsonText(listed.words),
	}, fileKeyLines(inputs.Files, policy.sources))
	if inputs.Lines != nil {
		own, failure := inputs.Lines(run.environment.WorkingDirectory)
		if failure != nil {
			verdict.why = "its inputs can't be named: " + run.relative(failure.Error())
			return verdict
		}
		lines = append(lines, own...)
	}
	verdict.lines = lines
	// Generate runs an InPlace tool in the checkout, where files git ignores stand that verify's copy of the commit
	// lacks, so its green there isn't the green verify would find, and it is looked up and never kept.
	verdict.keeps = policy.keeps && (verdicts.judging || listed.entry.InPlace == nil)
	if !policy.looks {
		return verdict
	}
	found, reason := run.findStepVerdict(policy.directory, verdictKey(lines))
	if found == nil {
		verdict.why = reason
		return verdict
	}
	verdict.found, verdict.replays = found, policy.replays
	if verdict.replays {
		run.markStepVerdictReplayed(found.Key)
	}
	return verdict
}

// commitUnkeyed is why a generator judged on a commit can't be keyed from the checkout's disk, empty when the checkout
// holds exactly that commit or the generator is judged on the checkout itself.
func (verdicts *generatorVerdicts) commitUnkeyed(generator Generator) string {
	run := verdicts.run
	head := readHead(run.environment.WorkingDirectory)
	judged := run.inputs.ChangeCommit
	if judged == nil {
		if !verdicts.judging || generator.InPlace == nil {
			return ""
		}
		judged = head
		if judgesBaseWithoutChange(run.inputs.RunReason) && run.inputs.BaseCommit != nil {
			judged = run.inputs.BaseCommit
		}
	}
	switch {
	case judged == nil:
		return "the commit it is judged on can't be named"
	case head == nil || *head != *judged:
		return fmt.Sprintf("it is judged on the commit %s, which isn't the one checked out, so its key can't be read from the checkout", (*judged)[:12])
	case verdicts.policy.sources.read.Tree != StepVerdictTreeCommitted:
		return fmt.Sprintf("it is judged on the commit %s, and the checkout may hold changes not committed, so its key can't be read from the checkout", (*judged)[:12])
	}
	return ""
}

// ranGreen notes that a generator ran and found the tree holding what it makes, to be kept, unless its key can't see
// every file it makes or no longer makes: one no glob of its matches, or one it makes that git doesn't list, as an
// ignored file isn't, holds no line in the key, so an edit of it by hand would replay green. Standard error names the
// generator and the file.
func (verdicts *generatorVerdicts) ranGreen(stepContext *Context, verdict *generatorVerdict, made Generated) {
	if verdicts == nil || verdict == nil || verdict.lines == nil || !verdict.keeps {
		return
	}
	unkept := func(file string, why string) {
		fmt.Fprintf(stepContext.StandardError, "steward %s: the generator %s writes %s, which %s, so its verdict isn't kept\n",
			verdicts.run.invocation.word, plain(verdict.words), plain(file), why)
	}
	makes := slices.Sorted(maps.Keys(made.Files))
	for _, file := range slices.Concat(makes, made.Retired) {
		if !globsMatch(verdict.files, file) {
			unkept(file, "no glob it reads matches")
			return
		}
	}
	for _, file := range makes {
		// The run's listing is sorted by code point, which is how Go orders strings.
		if _, listed := slices.BinarySearch(verdicts.policy.sources.read.Files, file); !listed {
			unkept(file, "git doesn't list among the tree's files")
			return
		}
	}
	verdict.reads = stepContext.generatorReadsNow()
	verdicts.green = append(verdicts.green, verdict)
}

// keep keeps the verdict of each generator that ran green, while the files its globs match still hold what its key
// read (filesChangedSinceKeyed), and forgets them, so each is kept once. The tree is listed again once for all of them.
func (verdicts *generatorVerdicts) keep(bounded context.Context) {
	if verdicts == nil || len(verdicts.green) == 0 {
		return
	}
	run := verdicts.run
	again := run.listTreeAgain(bounded, verdicts.policy)
	for _, verdict := range verdicts.green {
		named := GeneratedStepName + " " + verdict.words
		if why := run.filesChangedSinceKeyed(verdict.files, verdicts.policy, again); why != "" {
			run.say("%s's green verdict isn't kept: %s", plain(named), why)
			continue
		}
		run.recordGreen(verdicts.policy, named, verdict.lines, verdict.reads)
	}
	verdicts.green = nil
}

// replayedFrom is the earliest kept run a Generated step whose every generator replayed answers from, nil when any ran.
func (verdicts *generatorVerdicts) replayedFrom() *stepVerdict {
	if verdicts == nil {
		return nil
	}
	var earliest *stepVerdict
	for _, verdict := range verdicts.decided {
		if !verdict.answered() {
			return nil
		}
		if earliest == nil || verdict.found.RecordedAtInMilliseconds < earliest.RecordedAtInMilliseconds {
			earliest = verdict.found
		}
	}
	return earliest
}

// generatorKeyTooSmall is the Failure a generator that failed fresh records where a kept green verdict would have
// replayed it, on a run that runs everything and compares.
func generatorKeyTooSmall(verdict *generatorVerdict) report.Failure {
	return report.Failure{
		Where: new(verdict.words),
		Message: fmt.Sprintf("%s failed, and replay would have answered it green from the %s run of %s: its key is too small to see what changed",
			verdict.words, verdict.found.Run.RunReason, verdict.found.Run.Commit[:12]),
	}
}
