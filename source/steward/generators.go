package steward

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/system-inc/steward-go/source/report"
)

// GeneratedStepName names verify's step of the library's own that holds the tree to what the project's generators make
// (libraries/nexus/source/steward/contract/Commands.md, verify, Generated files). A project's own step may not take
// it, since a report holds each step name once.
const GeneratedStepName = "Generated"

// ruleGenerated is the rule of each Finding the Generated step writes for a file that drifted from what its generator
// makes.
const ruleGenerated = "Generated"

// generatedStepDescription says what the Generated step checks, for --help and describe's declaration, and that it is
// the library's own.
const generatedStepDescription = "the library's own step: every file the project's generators make is in the tree as they make it, and none they no longer make is"

// findingsPerGeneratorBound is how many drifted files the Generated step names one by one for a generator, well inside
// a report's 1,000 Findings; past it, the generator's Failure counts them all.
const findingsPerGeneratorBound = 100

// Generator is one of a project's generators (libraries/nexus/source/steward/contract/Commands.md, generate), or a
// group of them. A generator derives files from the project's sources, such as a fixture, a table or a golden file,
// and answers what it makes: each file with its whole content, and each file it made once and no longer makes. It
// writes nothing in the project's tree itself: `steward generate` writes what it answers, and verify's Generated step
// compares what it answers with the tree the run judges, so the two never disagree about what is derived.
//
// A generator makes its files one of three ways: Generate answers them, Write makes them into a scratch directory of
// its own, read back as its answer, and InPlace is a tool that can write them only in a tree laid out as the project's,
// run where it changes nothing a person or the run keeps. A group holds Generators and makes nothing itself.
type Generator struct {
	// Name is the word a person types for it after `steward generate`, or after its group's words: small letters and
	// digits joined by single dashes. The first word is never a standard command's, and each is used once beside what
	// stands with it.
	Name string
	// Description says in a line what it derives, or for a group what its generators derive, for --help and describe's
	// declaration.
	Description string
	// Reads are the full words of each generator whose files this one reads, joined by single spaces, as
	// `graphql schema`, each declared before it. generate runs them first, so a generator never reads a file left stale.
	Reads []string
	// Generators, when not nil, make this a group: the generators and groups it holds, in the order generate runs
	// them, at least one. A group takes no Reads and none of the fields below.
	Generators []Generator

	// Generate answers every file the generator makes and every file it no longer makes. On verify it reads the sources
	// it derives them from through Context.ChangeTree.
	Generate func(stepContext *Context) (Generated, error)
	// Owns are the files and directories, relative to the project's root with forward slashes, that hold only what this
	// generator makes: a file under them it doesn't make is answered as one it no longer makes, and a file it makes
	// outside them fails it, since nothing would ever remove it. No two generators own the same file. Write and InPlace
	// need it, and Generate may give it.
	Owns []string
	// Write makes the generator's files under output, a scratch directory arranged as the project's root is, and writes
	// nothing else. What it leaves there is what it answers. On verify it reads the sources it makes them from through
	// Context.ChangeTree.
	Write func(stepContext *Context, output string) error
	// InPlace is a tool that can write the generator's files only in a tree laid out as the project's. generate runs it
	// in the project's root, reads back what it left under Owns as its answer, and puts what Owns holds back as it was
	// before writing that answer, so the files it wrote are written by generate as any generator's are. Verify never runs
	// it in the tree it judges, but in a scratch tree copied from the change (answerInScratch).
	InPlace *Tool
	// RunTool, when set, runs InPlace in place of Context.RunTool, for a tool whose exit alone can't say whether it did
	// its work, such as a go test that exits 0 having run no test. It runs the tool through the Context's RunTool and
	// answers its result, whose Output it may put in words a person reads, with RunTool's own error; or a
	// GeneratorFailure, when the tool exited 0 without doing its work, which fails the generator.
	RunTool func(stepContext *Context, tool Tool) (ToolResult, error)
	// Submodules, beside InPlace alone, has the scratch tree verify runs the tool in hold each submodule at the commit
	// the change pins, read from the history's own objects and never fetched, for a tool that reads a submodule's
	// files. Without it each submodule is an empty directory there, as a checkout leaves one it wasn't asked to fill. It
	// costs every submodule's files copied into scratch for this generator on every verify, so only a generator whose
	// tool reads one sets it, and a pin the history doesn't hold fails the generator.
	Submodules bool

	// Inputs says what the generator reads, so a green run of it is kept and a later verify or generate whose inputs read
	// the same replays it. Nil says nothing, and then no generator of the project is kept or replayed, since the
	// Generated step declares nothing when one of its generators does. A run of the generator's functions that reads a
	// variable or the commit judged through its Context has that read noted, and needs no line for it here.
	Inputs *GeneratorInputs
}

// Generated is what a generator answers: every file it makes, and every file it made once and makes no longer.
type Generated struct {
	// Files are each file it makes, its path relative to the project's root with forward slashes, to its whole content.
	Files map[string][]byte
	// Retired are each file it no longer makes, by the same kind of path, which the tree must not hold. A path the tree
	// doesn't hold is no drift.
	Retired []string
}

// GeneratorFailure is what a generator's Generate, Write or RunTool answers when the generator itself failed, such as a
// tool that exited other than 0, so what says it carries the generator's own words in Lines. Any other error it answers
// is said by its text alone.
type GeneratorFailure struct {
	Message string
	Lines   []string
}

func (generatorFailure *GeneratorFailure) Error() string {
	return generatorFailure.Message
}

// failedGenerator is a generator's own failure as the library says it: its words, with any scratch directory named in
// words, its tool's last lines, and whether it wrote its own Failure already, through its Context.
type failedGenerator struct {
	message string
	lines   []string
	said    bool
}

func (failed *failedGenerator) Error() string {
	return failed.message
}

// listedGenerator is one generator that is no group, with its full words joined by single spaces.
type listedGenerator = byWords[Generator]

// generatorGrammar is the grammar the project's generators keep, the one its own commands keep: generatorGrammar.listed
// are each generator that is no group, a group's where the group stands, in the order generate runs them.
var generatorGrammar = wordGrammar[Generator]{
	kind:            "generator",
	kinds:           "generators",
	name:            func(generator Generator) string { return generator.Name },
	description:     func(generator Generator) string { return generator.Description },
	held:            func(generator Generator) []Generator { return generator.Generators },
	firstWordReason: "which no generator's first word takes",
	groupProblem: func(group Generator, words string) error {
		if group.Reads != nil || group.Generate != nil || group.Owns != nil || group.Write != nil || group.InPlace != nil || group.RunTool != nil || group.Submodules || group.Inputs != nil {
			return fmt.Errorf("the project's group %s holds generators and makes nothing itself, so it reads nothing and takes no Generate, Owns, Write, InPlace, RunTool, Submodules or Inputs", words)
		}
		return nil
	},
	entryProblem: generatorKindProblem,
}

// generatorsProblem refuses the project's generators when a person couldn't reach one by its words or a declaration
// couldn't hold them (libraries/nexus/source/steward/contract/Commands.md, generate): a name outside the grammar the
// project's own commands keep, a standard command's word first, a name used twice beside what stands with it, a
// description that says nothing, a group holding none, more than a declaration holds, a generator that makes its files
// no one way, a path two generators own, or one it reads that isn't declared before it, which also keeps generators
// from reading each other in a loop. Nil when they read.
func generatorsProblem(generators []Generator) error {
	listed := generatorGrammar.listed(generators, nil)
	if len(listed) > report.GeneratorsBound {
		return fmt.Errorf("the project holds %d generators, and a declaration holds at most %d", len(listed), report.GeneratorsBound)
	}
	if problem := generatorGrammar.problem(generators, nil); problem != nil {
		return problem
	}
	type ownedBy struct {
		path  string
		words string
	}
	var owned []ownedBy
	for index, each := range listed {
		for _, path := range each.entry.Owns {
			for _, other := range owned {
				if isUnder(path, other.path) || isUnder(other.path, path) {
					return fmt.Errorf("the generators %s and %s both own %s, and each would answer what the other makes as no longer made", other.words, each.words, shorterOf(path, other.path))
				}
			}
			owned = append(owned, ownedBy{path: path, words: each.words})
		}
		for _, read := range each.entry.Reads {
			at := slices.IndexFunc(listed, func(candidate listedGenerator) bool { return candidate.words == read })
			switch {
			case at < 0:
				return fmt.Errorf("the project's generator %s reads %q, which names no generator", each.words, read)
			case at >= index:
				return fmt.Errorf("the project's generator %s reads %s, which is declared after it, and a generator is declared after every one it reads", each.words, read)
			}
		}
	}
	return nil
}

// generatorKindProblem holds one generator to the one way it makes its files: exactly one of Generate, Write and
// InPlace, Owns beside Write and InPlace, each owned path relative to the root, RunTool and Submodules only beside
// InPlace, and each glob of its Inputs over whole folders.
func generatorKindProblem(generator Generator, words string) error {
	ways := 0
	for _, given := range []bool{generator.Generate != nil, generator.Write != nil, generator.InPlace != nil} {
		if given {
			ways++
		}
	}
	switch {
	case ways == 0:
		return fmt.Errorf("the project's generator %s has no Generate, Write or InPlace tool, so nothing makes its files", words)
	case ways > 1:
		return fmt.Errorf("the project's generator %s has more than one of Generate, Write and an InPlace tool, and makes its files one way", words)
	case generator.Generate == nil && len(generator.Owns) == 0:
		return fmt.Errorf("the project's generator %s owns nothing, so nothing it no longer makes could be found", words)
	case generator.RunTool != nil && generator.InPlace == nil:
		return fmt.Errorf("the project's generator %s has a RunTool and no InPlace tool, so nothing would run through it", words)
	case generator.Submodules && generator.InPlace == nil:
		return fmt.Errorf("the project's generator %s asks for Submodules and has no InPlace tool, and only an InPlace tool runs in a scratch tree that could hold them", words)
	}
	for _, path := range generator.Owns {
		if !isRelativePath(path) {
			return fmt.Errorf("the project's generator %s owns %q, and what a generator owns is relative to the project's root, with no empty, . or .. segment", words, path)
		}
	}
	if generator.Inputs != nil {
		for _, glob := range generator.Inputs.Files {
			if problem := wholeFolderGlobProblem(glob); problem != nil {
				return fmt.Errorf("the project's generator %s declares the files it reads, and %w", words, problem)
			}
		}
	}
	return nil
}

// isUnder says whether file is owned path itself or anything under it.
func isUnder(file string, owned string) bool {
	return file == owned || strings.HasPrefix(file, owned+"/")
}

// shorterOf is the shorter of two paths, the one of two overlapping paths that holds the other.
func shorterOf(first string, second string) string {
	if len(second) < len(first) {
		return second
	}
	return first
}

// typedGenerate is how a person types generate, then words, empty for none.
func typedGenerate(words string) string {
	if words == "" {
		return "steward " + generateWord
	}
	return "steward " + generateWord + " " + words
}

// answer runs one generator and hands use what it answers, with the tree that answer is held against and a clause
// that says how that tree was laid, empty for none. On generate (judging false) the tree is the project's root, and
// on verify the tree the run judges, Context.ChangeTree's, or for an InPlace tool the change's own files under Owns,
// copied beside the scratch tree it ran in (answerInScratch). Owns adds each file under it the tree holds and the
// generator didn't make to what it no longer makes. A generator's own failure is a failedGenerator, and what stops the
// run, a refusal, a hold, the deadline or a step that has ended, is answered as it is.
func answer(stepContext *Context, generator Generator, judging bool, use func(made Generated, tree string, note string) error) error {
	if judging && generator.InPlace != nil {
		return answerInScratch(stepContext, generator, use)
	}
	tree := stepContext.WorkingDirectory
	if judging {
		changed, failure := stepContext.changeDirectory()
		if failure != nil {
			return failure
		}
		tree = changed
	}
	made, failure := madeBy(stepContext, generator)
	if failure != nil {
		return failure
	}
	if made, failure = withRetiredUnderOwns(tree, generator, made); failure != nil {
		return failure
	}
	return use(made, tree, "")
}

// madeBy is what a generator answers through Generate, or what its Write or InPlace tool leaves in a scratch directory
// of its own, read back. A generator that fails is a failedGenerator, and so is one whose tool leaves anything but a
// regular file.
func madeBy(stepContext *Context, generator Generator) (Generated, error) {
	if generator.Generate != nil {
		made, failure := generated(stepContext, generator)
		if failure != nil {
			return Generated{}, generatorFailedFor(stepContext, failure, "", "")
		}
		return Generated{Files: maps.Clone(made.Files), Retired: slices.Clone(made.Retired)}, nil
	}
	output, failure := os.MkdirTemp("", "steward-generator-")
	if failure != nil {
		return Generated{}, fmt.Errorf("steward: a scratch directory for a generator couldn't be made: %w", unwrapPath(failure))
	}
	// The scratch directory is this call's own, made above, so removing it removes nothing else.
	defer os.RemoveAll(output)
	var written error
	if generator.Write != nil {
		written = writtenBy(stepContext, generator, output)
	} else {
		written = writeInPlace(stepContext, generator, output)
	}
	if written != nil {
		return Generated{}, generatorFailedFor(stepContext, written, output, "")
	}
	left, failure := filesUnder(output, ".")
	if failure != nil {
		return Generated{}, fmt.Errorf("steward: listing what a generator made: %w", failure)
	}
	made := Generated{Files: map[string][]byte{}}
	var irregular []string
	for _, file := range left {
		if !file.kind.IsRegular() {
			irregular = append(irregular, file.path)
			continue
		}
		content, failure := os.ReadFile(filepath.Join(output, filepath.FromSlash(file.path)))
		if failure != nil {
			return Generated{}, fmt.Errorf("steward: reading back %s, which a generator made: %w", file.path, unwrapPath(failure))
		}
		made.Files[file.path] = content
	}
	if len(irregular) > 0 {
		return Generated{}, &failedGenerator{
			message: fmt.Sprintf("it made %s that isn't a regular file, and a generator makes only regular files", countedFiles(len(irregular))),
			lines:   report.FailureLines(irregular),
		}
	}
	return made, nil
}

// generated is what a generator's Generate answers, every value of the run it reads noted against it.
func generated(stepContext *Context, generator Generator) (Generated, error) {
	defer stepContext.enterGenerator()()
	return generator.Generate(stepContext)
}

// writtenBy is what a generator's Write answers, every value of the run it reads noted against it.
func writtenBy(stepContext *Context, generator Generator, output string) error {
	defer stepContext.enterGenerator()()
	return generator.Write(stepContext, output)
}

// withRetiredUnderOwns is what a generator that gives Owns answered, with each file under Owns in tree it didn't make
// added to what it no longer makes. One that made a file outside Owns fails, since nothing would ever remove it. One
// that gives no Owns is answered as it answered.
func withRetiredUnderOwns(tree string, generator Generator, made Generated) (Generated, error) {
	if len(generator.Owns) == 0 {
		return made, nil
	}
	var outside []string
	for _, file := range slices.Sorted(maps.Keys(made.Files)) {
		if !slices.ContainsFunc(generator.Owns, func(owned string) bool { return isUnder(file, owned) }) {
			outside = append(outside, file)
		}
	}
	if len(outside) > 0 {
		return Generated{}, &failedGenerator{
			message: fmt.Sprintf("it made %s outside what it owns, which nothing would ever write or remove", countedFiles(len(outside))),
			lines:   report.FailureLines(outside),
		}
	}
	stale, failure := staleFiles(tree, generator, slices.Collect(maps.Keys(made.Files)))
	if failure != nil {
		return Generated{}, failure
	}
	for _, file := range stale {
		if !slices.Contains(made.Retired, file) {
			made.Retired = append(made.Retired, file)
		}
	}
	return made, nil
}

// generatorFailedFor reads an error a generator answered in place of its files. What stops the run, a refusal, a hold,
// the deadline or a step that has ended, is answered as it is. Anything else is the generator's own failure, its words
// and lines with each spelling of scratch named in words, since the scratch is a path on this machine outside the
// project's root, which the report's writer can't take out, ending with note when it isn't empty, such as how the tree
// it ran in was copied. A generator that wrote its own Failure through its Context is taken at its word.
func generatorFailedFor(stepContext *Context, written error, scratch string, note string) error {
	var refused *refusal
	var held *notNow
	switch {
	case errors.As(written, &refused), errors.As(written, &held), errors.Is(written, ErrStepEnded), stepContext.Err() != nil:
		return written
	case errors.Is(written, ErrStepFailed):
		return &failedGenerator{message: "it failed and said why" + noted(note), said: true}
	}
	var scratchRoots []string
	if scratch != "" {
		scratchRoots = rootsOf(scratch)
	}
	withoutScratch := func(text string) string {
		for _, root := range scratchRoots {
			text = strings.ReplaceAll(text, root, "<scratch>")
		}
		return text
	}
	message := written.Error()
	var lines []string
	var generatorFailure *GeneratorFailure
	if errors.As(written, &generatorFailure) {
		message, lines = generatorFailure.Message, slices.Clone(generatorFailure.Lines)
	}
	for index, line := range lines {
		lines[index] = withoutScratch(line)
	}
	return &failedGenerator{message: withoutScratch(message) + noted(note), lines: lines}
}

// runGeneratorTool runs a generator's tool, through the generator's own RunTool when it has one, every value of the run
// that reads noted against the generator.
func runGeneratorTool(stepContext *Context, generator Generator, tool Tool) (ToolResult, error) {
	defer stepContext.enterGenerator()()
	if generator.RunTool != nil {
		return generator.RunTool(stepContext, tool)
	}
	return stepContext.RunTool(tool)
}

// driftKind is one way a generated file differs from the tree: its bytes, the tree lacking it, or the tree still
// holding a file no generator makes any more.
type driftKind string

const (
	driftDiffers driftKind = "Differs"
	driftMissing driftKind = "Missing"
	driftRetired driftKind = "Retired"
)

// drift is one file the tree doesn't hold as a generator answered it, with what the generator makes, nil for a file it
// no longer makes.
type drift struct {
	path    string
	kind    driftKind
	content []byte
}

// driftOf is every file made that tree doesn't hold as made, the files it makes in lexical order and then those it no
// longer makes, read through a handle rooted at tree, so a link in the tree never reads outside it. A path that isn't
// relative to the root, one answered as both made and no longer made, and one no longer made that names a directory
// fail the generator, since generate holds files one at a time, by name, and never outside the root.
func driftOf(tree string, made Generated) ([]drift, error) {
	treeRoot, failure := os.OpenRoot(tree)
	if failure != nil {
		return nil, fmt.Errorf("steward: opening the tree to hold a generator's files against: %w", unwrapPath(failure))
	}
	defer treeRoot.Close()
	var drifted []drift
	for _, path := range slices.Sorted(maps.Keys(made.Files)) {
		if !isRelativePath(path) {
			return nil, &failedGenerator{message: fmt.Sprintf("a generated file's path is relative to the project's root, with no empty, . or .. segment, and it answered %q", path)}
		}
		have, failure := treeRoot.ReadFile(filepath.FromSlash(path))
		switch {
		case errors.Is(failure, fs.ErrNotExist):
			drifted = append(drifted, drift{path: path, kind: driftMissing, content: made.Files[path]})
		case failure != nil:
			return nil, &failedGenerator{message: fmt.Sprintf("reading %s: %v", path, unwrapPath(failure))}
		case !bytes.Equal(have, made.Files[path]):
			drifted = append(drifted, drift{path: path, kind: driftDiffers, content: made.Files[path]})
		}
	}
	for _, path := range slices.Compact(slices.Sorted(slices.Values(made.Retired))) {
		_, both := made.Files[path]
		switch {
		case !isRelativePath(path):
			return nil, &failedGenerator{message: fmt.Sprintf("a generated file's path is relative to the project's root, with no empty, . or .. segment, and it answered %q as no longer made", path)}
		case both:
			return nil, &failedGenerator{message: fmt.Sprintf("%s is answered as both made and no longer made", path)}
		}
		information, failure := treeRoot.Lstat(filepath.FromSlash(path))
		switch {
		case errors.Is(failure, fs.ErrNotExist):
			continue
		case failure != nil:
			return nil, &failedGenerator{message: fmt.Sprintf("reading %s: %v", path, unwrapPath(failure))}
		case information.IsDir():
			return nil, &failedGenerator{message: fmt.Sprintf("%s is a directory, and a generator answers what it no longer makes one file at a time, by name", path)}
		}
		drifted = append(drifted, drift{path: path, kind: driftRetired})
	}
	return drifted, nil
}

// driftMessage is what a Finding says of one drifted file, naming the command that writes it.
func driftMessage(drifted drift, words string) string {
	command := typedGenerate(words)
	switch drifted.kind {
	case driftDiffers:
		return fmt.Sprintf("its bytes aren't what %s makes: run it, then commit what it writes", command)
	case driftMissing:
		return fmt.Sprintf("%s makes it and the tree lacks it: run it, then commit what it writes", command)
	}
	return fmt.Sprintf("no generator makes it any more: run %s, then commit its removal", command)
}

// generatedStep is verify's Generated step, which the library gives every project holding a generator, first in Check.
func generatedStep(generators []Generator) Step {
	return Step{Name: GeneratedStepName, Phase: report.PhaseCheck, Description: generatedStepDescription, generators: generators, Run: func(stepContext *Context) error {
		return judgeGenerators(stepContext, generators)
	}}
}

// judgeGenerators runs every generator, in the order generate runs them, and compares what each answers with the tree
// the run judges, writing nothing: each file that differs, that the tree lacks, or that the tree holds though the
// generator no longer makes it is a Finding with rule Generated naming the file and the `steward generate <words>`
// that writes it, at most findingsPerGeneratorBound a generator, and each generator with any is one Failure naming that
// command. A generator that fails is a Failure naming it, and the next generator still runs, so one run names every
// drift. The step then answers ErrStepFailed.
//
// When every generator says what it reads, each is a unit of the step named by its words: Replayed when a kept green
// verdict answers its inputs, and otherwise Passed or Failed with why it ran, one that passed noted to be kept once the
// step passes. A step whose every generator replayed is Replayed (generator_verdicts.go).
func judgeGenerators(stepContext *Context, generators []Generator) error {
	verdicts := stepContext.generatorVerdicts
	anyFailed, ranAny := false, false
	for _, listed := range generatorGrammar.listed(generators, nil) {
		verdict := verdicts.of(listed.words)
		if verdict.answered() {
			if failure := stepContext.Unit(report.UnitEnded{Name: listed.words, Outcome: report.StepReplayed}); failure != nil {
				return failure
			}
			continue
		}
		ranAny = true
		began := stepContext.run.environment.Now()
		stepContext.startGenerator()
		generatorFailed := false
		var current Generated
		judged := answer(stepContext, listed.entry, true, func(made Generated, tree string, note string) error {
			drifted, failure := driftOf(tree, made)
			if failure != nil {
				return failure
			}
			for _, each := range drifted[:min(len(drifted), findingsPerGeneratorBound)] {
				if failure := stepContext.Finding(report.Finding{File: new(each.path), Rule: ruleGenerated, Message: driftMessage(each, listed.words)}); failure != nil {
					return failure
				}
			}
			if len(drifted) == 0 {
				current = made
				return nil
			}
			named := "named in a Generated finding"
			switch {
			case len(drifted) > findingsPerGeneratorBound:
				named = fmt.Sprintf("the first %d named in Generated findings", findingsPerGeneratorBound)
			case len(drifted) > 1:
				named = "each named in a Generated finding"
			}
			paths := make([]string, len(drifted))
			for index, each := range drifted {
				paths[index] = each.path
			}
			command := typedGenerate(listed.words)
			generatorFailed = true
			return stepContext.Failure(report.Failure{
				Message: fmt.Sprintf("%s drifted from what %s makes, %s: run %s, then commit what it writes%s", countedFiles(len(drifted)), command, named, command, noted(note)),
				Lines:   report.FailureLines(paths),
			})
		})
		var failed *failedGenerator
		switch {
		case errors.As(judged, &failed) && failed.said:
			generatorFailed = true
		case errors.As(judged, &failed):
			generatorFailed = true
			if failure := stepContext.Failure(report.Failure{
				Message: fmt.Sprintf("the generator %s failed: %s", listed.words, failed.message),
				Lines:   failed.lines,
				Rerun:   new(typedGenerate(listed.words)),
			}); failure != nil {
				return failure
			}
		case judged != nil:
			return judged
		}
		anyFailed = anyFailed || generatorFailed
		if verdict == nil {
			continue
		}
		unit := report.UnitEnded{Name: listed.words, Outcome: report.StepPassed, Seconds: stepContext.run.secondsSince(began), Why: new(verdict.why)}
		if generatorFailed {
			unit.Outcome = report.StepFailed
		}
		if failure := stepContext.Unit(unit); failure != nil {
			return failure
		}
		switch {
		case !generatorFailed:
			verdicts.ranGreen(stepContext, verdict, current)
		case verdict.found != nil:
			if failure := stepContext.Failure(generatorKeyTooSmall(verdict)); failure != nil {
				return failure
			}
		}
	}
	switch {
	case anyFailed:
		return ErrStepFailed
	case !ranAny && verdicts != nil:
		return Replayed()
	}
	return nil
}

// staleFiles are the files the tree holds under a generator's Owns that it didn't make, in lexical order.
func staleFiles(root string, generator Generator, made []string) ([]string, error) {
	held, failure := ownedEntries(root, generator.Owns)
	if failure != nil {
		return nil, failure
	}
	var stale []string
	for _, entry := range held {
		if !entry.kind.IsDir() && !slices.Contains(made, entry.path) {
			stale = append(stale, entry.path)
		}
	}
	return stale, nil
}

// treeEntry is one file or directory: its path relative to a root with forward slashes, and its type.
type treeEntry struct {
	path string
	kind fs.FileMode
}

// filesUnder are every entry but a directory under directory, relative to root with forward slashes, in lexical
// order. Links are listed as links, never followed. A directory that isn't there holds nothing.
func filesUnder(root string, directory string) ([]treeEntry, error) {
	entries, failure := entriesUnder(root, directory)
	return slices.DeleteFunc(entries, func(entry treeEntry) bool { return entry.kind.IsDir() }), failure
}

// ownedEntries are every file and directory under each owned path in root, the owned paths themselves included,
// in lexical order. An owned path that isn't there holds nothing.
func ownedEntries(root string, owns []string) ([]treeEntry, error) {
	var entries []treeEntry
	for _, owned := range owns {
		under, failure := entriesUnder(root, owned)
		if failure != nil {
			return nil, failure
		}
		entries = append(entries, under...)
	}
	slices.SortFunc(entries, func(first treeEntry, second treeEntry) int { return strings.Compare(first.path, second.path) })
	return entries, nil
}

// entriesUnder are directory and everything under it, relative to root with forward slashes, in lexical order,
// leaving out the root itself when directory is ".". Links are listed as links, never followed.
func entriesUnder(root string, directory string) ([]treeEntry, error) {
	var entries []treeEntry
	failure := filepath.WalkDir(filepath.Join(root, filepath.FromSlash(directory)), func(walked string, entry fs.DirEntry, walkFailure error) error {
		if walkFailure != nil {
			return walkFailure
		}
		relative, relativeFailure := filepath.Rel(root, walked)
		if relativeFailure != nil {
			return relativeFailure
		}
		if relative == "." {
			return nil
		}
		entries = append(entries, treeEntry{path: filepath.ToSlash(relative), kind: entry.Type()})
		return nil
	})
	if failure != nil && !errors.Is(failure, fs.ErrNotExist) {
		return nil, fmt.Errorf("steward: listing %s: %w", directory, unwrapPath(failure))
	}
	return entries, nil
}

// countedFiles is a count of files, singular for one.
func countedFiles(count int) string {
	if count == 1 {
		return "1 file"
	}
	return fmt.Sprintf("%d files", count)
}

// writeInPlace is Write for a generator whose tool writes only in place. It reads what the tree holds under the
// generator's Owns, runs the tool in the root, copies the owned files as the tool left them into output, and then
// puts the tree back exactly as it was. The tree is put back because generate holds what the tool made against it,
// writing and saying each file that changed: a tree the tool had already rewritten would match what it made, and no
// change could ever be said.
func writeInPlace(stepContext *Context, generator Generator, output string) (written error) {
	root := stepContext.WorkingDirectory
	before, failure := takeSnapshot(root, generator.Owns)
	if failure != nil {
		return failure
	}
	// The tree is put back whatever the tool did, its failure and the deadline included, and a tree that can't be
	// put back is said over anything else, since every later comparison would read it.
	defer func() {
		if failure := before.restore(root, generator.Owns); failure != nil {
			written = fmt.Errorf("the tree under what it owns couldn't be put back as it was before %s ran: %w", generator.InPlace.Name, failure)
		}
	}()

	left, failure := runInPlaceTool(stepContext, generator, root)
	if failure != nil {
		return failure
	}
	for _, file := range left {
		content, failure := os.ReadFile(filepath.Join(root, filepath.FromSlash(file)))
		if failure != nil {
			return fmt.Errorf("reading %s, which %s left: %w", file, generator.InPlace.Name, unwrapPath(failure))
		}
		copied := filepath.Join(output, filepath.FromSlash(file))
		if failure := os.MkdirAll(filepath.Dir(copied), 0o755); failure != nil {
			return fmt.Errorf("making the scratch directory for %s: %w", file, unwrapPath(failure))
		}
		if failure := os.WriteFile(copied, content, 0o644); failure != nil {
			return fmt.Errorf("copying %s into the scratch directory: %w", file, unwrapPath(failure))
		}
	}
	return nil
}

// runInPlaceTool runs a generator's InPlace tool, through its RunTool when it has one, with root as its root, the
// project's or a scratch tree's, and answers the files it left under Owns, relative to root with forward slashes, in
// lexical order. Under a scratch tree every tool the Context runs meanwhile runs there, so a RunTool that calls the
// Context's RunTool, as each does, never runs in the tree being judged. A tool that exits other than 0 answers a
// GeneratorFailure with its last lines, as does a RunTool that says its tool did no work, and one that leaves
// anything under Owns that isn't a regular file or a directory answers an error naming it, since a generator makes
// only regular files.
func runInPlaceTool(stepContext *Context, generator Generator, root string) ([]string, error) {
	if root != stepContext.WorkingDirectory {
		defer stepContext.runToolsIn(root)()
	}
	result, failure := runGeneratorTool(stepContext, generator, *generator.InPlace)
	if failure != nil {
		return nil, failure
	}
	if result.Failed() {
		return nil, &GeneratorFailure{Message: fmt.Sprintf("%s exited %d", result.Tool, result.ExitCode), Lines: result.Lines()}
	}
	left, failure := ownedEntries(root, generator.Owns)
	if failure != nil {
		return nil, failure
	}
	var files []string
	for _, entry := range left {
		switch {
		case entry.kind.IsDir():
			continue
		case !entry.kind.IsRegular():
			return nil, fmt.Errorf("%s left %s, which isn't a regular file", generator.InPlace.Name, entry.path)
		}
		files = append(files, entry.path)
	}
	return files, nil
}

// snapshot is what the tree held under a generator's Owns: each file's bytes and permissions, each directory's
// permissions, and which directories above each owned path were there.
type snapshot struct {
	files       map[string]snapshotFile
	directories map[string]fs.FileMode
	// ancestors are the directories above an owned path, each with whether it was there, so a directory the tool
	// made on the way to an owned path is taken away again.
	ancestors map[string]bool
}

type snapshotFile struct {
	content []byte
	mode    fs.FileMode
}

// takeSnapshot reads everything under owns in root. Only regular files and directories can be put back byte for
// byte, so anything else under them is an error.
func takeSnapshot(root string, owns []string) (snapshot, error) {
	taken := snapshot{files: map[string]snapshotFile{}, directories: map[string]fs.FileMode{}, ancestors: map[string]bool{}}
	entries, failure := ownedEntries(root, owns)
	if failure != nil {
		return taken, failure
	}
	for _, entry := range entries {
		full := filepath.Join(root, filepath.FromSlash(entry.path))
		information, failure := os.Lstat(full)
		if failure != nil {
			return taken, fmt.Errorf("reading %s: %w", entry.path, unwrapPath(failure))
		}
		switch {
		case information.IsDir():
			taken.directories[entry.path] = information.Mode().Perm()
		case information.Mode().IsRegular():
			content, failure := os.ReadFile(full)
			if failure != nil {
				return taken, fmt.Errorf("reading %s: %w", entry.path, unwrapPath(failure))
			}
			taken.files[entry.path] = snapshotFile{content: content, mode: information.Mode().Perm()}
		default:
			return taken, fmt.Errorf("%s isn't a regular file or a directory, so it couldn't be put back as it was", entry.path)
		}
	}
	for _, owned := range owns {
		for ancestor := path.Dir(owned); ancestor != "."; ancestor = path.Dir(ancestor) {
			information, failure := os.Lstat(filepath.Join(root, filepath.FromSlash(ancestor)))
			taken.ancestors[ancestor] = failure == nil && information.IsDir()
		}
	}
	return taken, nil
}

// restore puts the tree under owns back as the snapshot holds it: what wasn't there is removed, every directory
// that was is made again, and every file whose bytes or permissions changed, or that is gone, is written again.
func (taken snapshot) restore(root string, owns []string) error {
	now, failure := ownedEntries(root, owns)
	if failure != nil {
		return failure
	}
	// Files go first, then directories deepest first, so each directory that wasn't there is empty by its turn.
	for _, entry := range now {
		if _, kept := taken.files[entry.path]; !entry.kind.IsDir() && !kept {
			if failure := os.Remove(filepath.Join(root, filepath.FromSlash(entry.path))); failure != nil {
				return fmt.Errorf("removing %s: %w", entry.path, unwrapPath(failure))
			}
		}
	}
	for _, entry := range slices.Backward(now) {
		if _, kept := taken.directories[entry.path]; entry.kind.IsDir() && !kept {
			if failure := os.Remove(filepath.Join(root, filepath.FromSlash(entry.path))); failure != nil {
				return fmt.Errorf("removing %s: %w", entry.path, unwrapPath(failure))
			}
		}
	}
	// A directory made on the way to an owned path goes once it is empty again, deepest first, and one still
	// holding something the tool didn't make stays, so its removal failing is no failure.
	for _, ancestor := range slices.Backward(slices.Sorted(maps.Keys(taken.ancestors))) {
		if !taken.ancestors[ancestor] {
			_ = os.Remove(filepath.Join(root, filepath.FromSlash(ancestor)))
		}
	}

	for _, directory := range slices.Sorted(maps.Keys(taken.directories)) {
		full := filepath.Join(root, filepath.FromSlash(directory))
		if failure := os.MkdirAll(full, taken.directories[directory]); failure != nil {
			return fmt.Errorf("making %s again: %w", directory, unwrapPath(failure))
		}
		if failure := os.Chmod(full, taken.directories[directory]); failure != nil {
			return fmt.Errorf("setting the permissions of %s again: %w", directory, unwrapPath(failure))
		}
	}
	for file, kept := range taken.files {
		full := filepath.Join(root, filepath.FromSlash(file))
		information, statFailure := os.Lstat(full)
		if statFailure == nil && information.Mode().IsRegular() && information.Mode().Perm() == kept.mode {
			if content, readFailure := os.ReadFile(full); readFailure == nil && bytes.Equal(content, kept.content) {
				continue
			}
		}
		if failure := os.MkdirAll(filepath.Dir(full), 0o755); failure != nil {
			return fmt.Errorf("making the directory for %s again: %w", file, unwrapPath(failure))
		}
		if failure := os.WriteFile(full, kept.content, kept.mode); failure != nil {
			return fmt.Errorf("writing %s again: %w", file, unwrapPath(failure))
		}
		// WriteFile sets the permissions only of a file it makes, so a file the tool rewrote gets its own back.
		if failure := os.Chmod(full, kept.mode); failure != nil {
			return fmt.Errorf("setting the permissions of %s again: %w", file, unwrapPath(failure))
		}
	}
	return nil
}
