package steward

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/system-inc/steward-go/source/report"
)

// generateWord is the standard command that writes every file the project derives from its sources
// (libraries/nexus/source/steward/contract/Commands.md, generate):
//
//	steward generate [<words>]
//
// runs the generators its words reach, and every generator they read, in the order the project declares them, and
// writes what they answer: each file whose bytes the tree doesn't hold, keeping the mode a file already there had, and
// the removal of each file they no longer make, with each directory that removal leaves empty. It is an action a person
// takes: it judges nothing and writes no report, and a runner never runs it, since verify's Generated step judges
// whether the tree holds what the generators make.
const generateWord = "generate"

// generateDescription says what generate does in a line, for --help.
const generateDescription = "write every derived file from its sources"

// helpArgument is --help as a person types it, the one flag generate takes.
const helpArgument = "--" + flagHelp

// generatorsReached is what the words at the front of generate's arguments reach: a generator or a group, nil for every
// generator the project holds, the words that reached it, and the arguments after them.
type generatorsReached struct {
	entry *Generator
	words []string
	after []string
}

// reachedBy walks generate's arguments into the project's generators, each word naming what the one before holds, as
// the project's own commands are walked, and answers false when the first word names nothing. No words, or --help
// first, reach every generator.
func reachedBy(generators []Generator, arguments []string) (generatorsReached, bool) {
	if len(arguments) == 0 || arguments[0] == helpArgument {
		return generatorsReached{after: arguments}, true
	}
	entry, words, after, found := generatorGrammar.walk(generators, arguments)
	if !found {
		return generatorsReached{}, false
	}
	return generatorsReached{entry: entry, words: words, after: after}, true
}

// isGroup says whether the words reached a group of generators rather than one generator, every generator counting as
// one group.
func (reached generatorsReached) isGroup() bool {
	return reached.entry == nil || reached.entry.Generators != nil
}

// listed are the generators reached, each by its full words, in the order generate runs them.
func (reached generatorsReached) listed(generators []Generator) []listedGenerator {
	switch {
	case reached.entry == nil:
		return generatorGrammar.listed(generators, nil)
	case reached.entry.Generators != nil:
		return generatorGrammar.listed(reached.entry.Generators, reached.words)
	}
	return []listedGenerator{{words: strings.Join(reached.words, " "), entry: *reached.entry}}
}

// argumentsProblem is why generate refuses the arguments after the words that reached what it holds, naming what it
// was given and listing every generator a group reached holds, or every generator there is.
func (reached generatorsReached) argumentsProblem(generators []Generator) string {
	given := strings.Join(reached.words, " ")
	typed := typedGenerate(given)
	listedAmong, among := reached.listed(generators), "it holds"
	if !reached.isGroup() || reached.entry == nil {
		listedAmong, among = generatorGrammar.listed(generators, nil), "there are"
	}
	names := make([]string, len(listedAmong))
	for index, each := range listedAmong {
		names[index] = each.words
	}
	first, beside := "", ""
	if len(reached.after) > 0 {
		first = reached.after[0]
	}
	if len(reached.after) > 1 {
		beside = reached.after[1]
	}
	var problem string
	switch {
	case first == helpArgument:
		problem = fmt.Sprintf("%s --help takes nothing beside it, and was given %q", typed, beside)
	case strings.HasPrefix(first, "-"):
		flag, _, _ := strings.Cut(first, "=")
		problem = fmt.Sprintf("%s takes no flag but --help, and was given %q", typed, flag)
	case !reached.isGroup():
		problem = fmt.Sprintf("%s is one generator and takes nothing after its words, and was given %q", typed, first)
	default:
		problem = fmt.Sprintf("%s holds no generator %q", typed, first)
	}
	return fmt.Sprintf("%s; the generators %s: %s", problem, among, strings.Join(names, ", "))
}

// writeGenerateHelp says what generate does and each generator the words reached by its full words, with what it
// derives; or, for words that reached one generator, what it derives and what it reads first.
func writeGenerateHelp(destination io.Writer, generators []Generator, reached generatorsReached) {
	given := strings.Join(reached.words, " ")
	if !reached.isGroup() {
		fmt.Fprintf(destination, "%s\n\n%s\n", typedGenerate(given), capitalized(plain(reached.entry.Description)))
		if len(reached.entry.Reads) > 0 {
			read := make([]string, len(reached.entry.Reads))
			for index, words := range reached.entry.Reads {
				read[index] = plain(words)
			}
			fmt.Fprintf(destination, "\nRuns first the generators it reads: %s\n", strings.Join(read, ", "))
		}
		fmt.Fprintf(destination, "\nWrites what it makes and removes what it no longer makes; commit what it changes.\n")
		return
	}
	if reached.entry == nil {
		fmt.Fprintf(destination, "%s [<words>]\n\n%s.\nWrites every file the project derives from its sources, as its generators make it, and removes each file\nthey no longer make. A person runs it, never a runner: verify judges whether the tree holds what they make.\n", typedGenerate(""), capitalized(generateDescription))
	} else {
		fmt.Fprintf(destination, "%s [<words>]\n\n%s\n", typedGenerate(given), capitalized(plain(reached.entry.Description)))
	}
	listed := reached.listed(generators)
	width := 10
	for _, each := range listed {
		width = max(width, utf8.RuneCountInString(plain(each.words)))
	}
	fmt.Fprintf(destination, "\nGenerators:\n")
	for _, each := range listed {
		fmt.Fprintf(destination, "  %-*s %s\n", width, plain(each.words), plain(each.entry.Description))
	}
	fmt.Fprintf(destination, "\n%s <words> runs the generators under those words, after the ones they read.\n", typedGenerate(given))
}

// withReads are the generators chosen and each generator they read, however deep, in the order declared, which puts
// each after every one it reads.
func withReads(listed []listedGenerator, chosen []listedGenerator) []listedGenerator {
	needed := map[string]bool{}
	for _, each := range chosen {
		needed[each.words] = true
	}
	// A generator reads only generators declared before it, so one pass from the last takes in every one read.
	for _, each := range slices.Backward(listed) {
		if needed[each.words] {
			for _, read := range each.entry.Reads {
				needed[read] = true
			}
		}
	}
	return slices.DeleteFunc(slices.Clone(listed), func(each listedGenerator) bool { return !needed[each.words] })
}

// runGenerate runs `steward generate` with the arguments after its word and answers its exit code: 0 once every
// generator it ran has answered and what they answered is written, whether or not anything changed; 1 when a generator
// failed, saying which and why on standard error, with what earlier generators wrote left written and no later one run;
// and 2 for a request it refuses before anything is written: a retired input name, a project whose declaration doesn't
// read, a run reason other than Local, since a runner never runs generate and one that did would rewrite the tree it
// judges, a project holding no generator, or words, a flag or anything else that reaches none. A generator that refuses
// or is held ends it as a step's refusal or hold would, 2 or 75. It writes no report, and says on standard output each
// file it wrote or removed, then how many, and that what changed wants committing.
//
// When every generator says what it reads, one whose kept green verdict answers its inputs is current and doesn't run,
// and one that runs and finds the tree holding what it makes is kept, under the key verify's Generated step has for it,
// until generate has written or removed a file (generator_verdicts.go).
func runGenerate(project Project, arguments []string, environment Environment) int {
	refuse := func(problem string) int {
		fmt.Fprintf(environment.StandardError, "%s: refused: %s\n", typedGenerate(""), plain(problem))
		return exitCodes[report.OutcomeRefused]
	}
	if retired := retiredVariableProblem(environment); retired != nil {
		return refuse(retired.Error())
	}
	if problem := validateProject(project); problem != nil {
		return refuse(problem.Error())
	}
	if reason, set := environment.variable(VariableRunReason); set && reason != string(report.RunReasonLocal) {
		return refuse(fmt.Sprintf("%s is %q, and generate writes the tree, which only a person asks for: a runner learns whether generated files are current from verify's %s step", VariableRunReason, reason, GeneratedStepName))
	}
	if len(project.Generators) == 0 {
		return refuse("this project holds no generator")
	}
	reached, found := reachedBy(project.Generators, arguments)
	if !found {
		return refuse(generatorsReached{after: arguments}.argumentsProblem(project.Generators))
	}
	if len(reached.after) == 1 && reached.after[0] == helpArgument {
		writeGenerateHelp(environment.StandardOutput, project.Generators, reached)
		return exitCodes[report.OutcomePassed]
	}
	if len(reached.after) > 0 {
		return refuse(reached.argumentsProblem(project.Generators))
	}
	if environment.Now == nil {
		return refuse("the environment has no clock to time the generators' tools with")
	}
	if !filepath.IsAbs(environment.WorkingDirectory) {
		return refuse("the working directory couldn't be read, and it is the project's root")
	}
	inputs, inputProblem := readInputs(environment)
	var held *notNow
	switch {
	case errors.As(inputProblem, &held):
		fmt.Fprintf(environment.StandardError, "%s: not now: %s\n", typedGenerate(""), plain(inputProblem.Error()))
		return exitCodes[report.OutcomeNotNow]
	case inputProblem != nil:
		return refuse(inputProblem.Error())
	}

	// Generate writes no report, so its run holds no writer, and a generator that asks its Context to write a report
	// object is told so.
	run := &commandRun{
		project:     project,
		environment: environment,
		invocation:  invocation{word: generateWord},
		inputs:      inputs,
		started:     environment.Now(),
		roots:       rootsOf(environment.WorkingDirectory),
		poolCores:   parentCores(environment),
	}
	defer func() {
		if failure := run.changeTree.remove(); failure != nil {
			fmt.Fprintf(environment.StandardError, "%s: the change's copied tree couldn't be removed: %v\n", typedGenerate(""), unwrapPath(failure))
		}
	}()
	verdicts := run.generateVerdicts(project.Generators)
	// What ran green is kept however generate ends, a later generator's failure included.
	defer func() {
		verdicts.keep(context.Background())
		run.pruneStepVerdicts()
	}()
	wrote, removed := 0, 0
	for _, listed := range withReads(generatorGrammar.listed(project.Generators, nil), reached.listed(project.Generators)) {
		// Every key is read from digests taken before anything was written, so once a file is, no later generator is
		// looked up or kept.
		var verdict *generatorVerdict
		if verdicts != nil && wrote+removed == 0 {
			if verdict = verdicts.decide(context.Background(), listed); verdict.answered() {
				continue
			}
		}
		generatorContext := &Context{
			Context:          context.Background(),
			inputs:           inputs,
			WorkingDirectory: environment.WorkingDirectory,
			StandardOutput:   environment.StandardOutput,
			StandardError:    environment.StandardError,
			step:             Step{Name: listed.words, Phase: report.PhaseBuild},
			run:              run,
		}
		failure := answer(generatorContext, listed.entry, false, func(made Generated, tree string, _ string) error {
			drifted, failure := driftOf(tree, made)
			if failure != nil {
				return failure
			}
			if len(drifted) == 0 {
				verdicts.ranGreen(generatorContext, verdict, made)
				return nil
			}
			// What ran green before the first write is kept before it, while the tree still holds what each key read.
			verdicts.keep(generatorContext)
			for _, each := range drifted {
				if failure := writeDrift(tree, each); failure != nil {
					return failure
				}
				done := "wrote"
				if each.kind == driftRetired {
					done = "removed"
					removed++
				} else {
					wrote++
				}
				fmt.Fprintf(environment.StandardOutput, "%s: %s %s\n", plain(listed.words), done, plain(each.path))
			}
			return nil
		})
		if failure == nil {
			continue
		}
		var refused *refusal
		var failed *failedGenerator
		switch {
		case errors.As(failure, &refused):
			fmt.Fprintf(environment.StandardError, "%s: refused by %s: %s\n", typedGenerate(""), plain(listed.words), run.relative(refused.reason))
			return exitCodes[report.OutcomeRefused]
		case errors.As(failure, &held):
			fmt.Fprintf(environment.StandardError, "%s: not now, said %s: %s\n", typedGenerate(""), plain(listed.words), run.relative(held.reason))
			return exitCodes[report.OutcomeNotNow]
		case errors.As(failure, &failed):
			fmt.Fprintf(environment.StandardError, "%s: %s failed: %s\n", typedGenerate(""), plain(listed.words), run.relative(failed.message))
			for _, line := range failed.lines {
				fmt.Fprintf(environment.StandardError, "  %s\n", run.relative(line))
			}
		default:
			fmt.Fprintf(environment.StandardError, "%s: %s failed: %s\n", typedGenerate(""), plain(listed.words), run.relative(failure.Error()))
		}
		return exitCodes[report.OutcomeFailed]
	}
	given := strings.Join(reached.words, " ")
	if wrote == 0 && removed == 0 {
		fmt.Fprintf(environment.StandardOutput, "%s: every file was current, so nothing changed\n", plain(typedGenerate(given)))
		return exitCodes[report.OutcomePassed]
	}
	fmt.Fprintf(environment.StandardOutput, "%s: wrote %s and removed %d; commit what changed\n", plain(typedGenerate(given)), countedFiles(wrote), removed)
	return exitCodes[report.OutcomePassed]
}

// generateVerdicts is how generate keeps and replays generators, by the keys a verify of the checkout given no flag has
// (libraries/nexus/source/steward/contract/Commands.md, generate, Kept verdicts), nil when a generator says nothing of
// what it reads. The machine is read only when the project declares toolchains, whose versions the key holds.
func (run *commandRun) generateVerdicts(generators []Generator) *generatorVerdicts {
	if !everyInputsSaid(generators) {
		return nil
	}
	run.judgedCommit = run.inputs.ChangeCommit
	if run.judgedCommit == nil {
		run.judgedCommit = readHead(run.environment.WorkingDirectory)
	}
	if len(run.project.Toolchains) > 0 && run.environment.StepVerdicts.Read != nil {
		run.machine = readMachine(context.Background(), run.environment.Machine, run.project)
	}
	return run.generatorVerdictsOf(context.Background(), generators, false)
}

// writeDrift writes one drifted file in place under root, through a handle rooted at it, so a link in the tree never
// leads a write outside it: what the generator makes, a file already there keeping its mode, since a write over it
// changes only its bytes, and a new one made 0644; or, for a file no generator makes any more, its removal, and each
// directory that removal leaves empty, up to the root, so a generated directory that no longer holds anything doesn't
// stay behind as one.
func writeDrift(root string, drifted drift) error {
	treeRoot, failure := os.OpenRoot(root)
	if failure != nil {
		return fmt.Errorf("steward: opening the project's root to write %s: %w", drifted.path, unwrapPath(failure))
	}
	defer treeRoot.Close()
	name := filepath.FromSlash(drifted.path)
	if drifted.kind == driftRetired {
		if failure := treeRoot.Remove(name); failure != nil {
			return fmt.Errorf("steward: removing %s: %w", drifted.path, unwrapPath(failure))
		}
		// A directory is removed only when it is empty, so the walk up stops at the first that still holds something,
		// and never reaches past the root.
		for directory := path.Dir(drifted.path); directory != "."; directory = path.Dir(directory) {
			if treeRoot.Remove(filepath.FromSlash(directory)) != nil {
				break
			}
		}
		return nil
	}
	if failure := treeRoot.MkdirAll(filepath.Dir(name), 0o755); failure != nil {
		return fmt.Errorf("steward: making the directory for %s: %w", drifted.path, unwrapPath(failure))
	}
	if failure := treeRoot.WriteFile(name, drifted.content, 0o644); failure != nil {
		return fmt.Errorf("steward: writing %s: %w", drifted.path, unwrapPath(failure))
	}
	return nil
}
