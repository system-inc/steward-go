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

// Generator is one of a project's generators: a program that makes files from the project's sources, such as a
// fixture writer, a table or a golden file. RunGenerators is generate's step for a project's generators, and
// CheckGenerators is the check verify runs to find the same drift without writing.
type Generator struct {
	// Name says which generator it is, in a Failure and in each of its Findings.
	Name string
	// Owns are the files and directories, relative to the project's root with forward slashes, that hold only what
	// this generator makes. A file under them it no longer makes is stale, and generate removes it. No two
	// generators own the same file, since each would remove the other's as stale.
	Owns []string
	// Write makes the generator's files under output, a scratch directory arranged as the project's root is, and
	// writes nothing else. A Write that answers a GeneratorFailure has its Failure carry the generator's own words. On
	// verify it reads the sources it makes them from through Context.TreeUnderTest, and every tool it runs runs in the
	// tree a Tool marked UnderTest runs in, since on a run built from the base the project's root holds the base's
	// sources and the candidate's are judged.
	Write func(stepContext *Context, output string) error
	// InPlace, given in place of Write, is a tool that can write the generator's files only in the project's own
	// tree. Generate runs it in the root, where it writes nothing outside Owns, since only Owns is read back and put
	// back. Verify never runs it in the tree it judges: it runs the Check when there is one, and otherwise runs the
	// tool in a scratch tree copied from the candidate, as CheckGenerators says.
	InPlace *Tool
	// Check, when set, is what verify runs to judge the generator in place of making its files: a tool that writes
	// nothing and exits other than 0 when the tree differs from what the generator makes. An InPlace generator with
	// a cheap Check declares it, since judging one without copies the candidate's whole tree.
	Check *Tool
	// Rerun is the command a person runs to see the generator fail alone, empty when it has none.
	Rerun string
	// RunTool, when set, runs InPlace and Check in place of Context.RunTool, for a tool whose exit alone can't say
	// whether it did its work, such as a go test that exits 0 having run no test. It runs the tool through the
	// Context's RunTool and answers its result, whose Output it may put in words a person reads, with RunTool's own
	// error; or a GeneratorFailure, when the tool exited 0 without doing its work, which fails the generator.
	RunTool func(stepContext *Context, tool Tool) (ToolResult, error)
}

// GeneratorFailure is what a generator's Write answers when the generator itself failed, such as a tool that
// exited other than 0, so the generator's Failure carries its own words in Lines. Any other error a Write answers
// is said by its text alone.
type GeneratorFailure struct {
	Message string
	Lines   []string
}

func (generatorFailure *GeneratorFailure) Error() string {
	return generatorFailure.Message
}

// RunGenerators runs every generator, each into a scratch directory of its own, then hands each file it made to
// Context.Generated and each file under its Owns it didn't make to Context.RemoveGenerated, so each drift is a
// Generated finding and the tree is left as the generators leave it. A generator that fails records a Failure
// naming it and changes nothing in the tree, and the rest still run, since generate leaves the tree whole; the
// step then answers ErrStepFailed. A list that isn't declared as a Generator says is refused before any runs.
func RunGenerators(stepContext *Context, generators []Generator) error {
	if problem := checkGeneratorsDeclared(generators); problem != nil {
		return Refuse(problem.Error())
	}
	anyFailed := false
	for _, generator := range generators {
		failed, failure := withGenerated(stepContext, generator, func(output string, made []string) (bool, error) {
			for _, file := range made {
				content, failure := os.ReadFile(filepath.Join(output, filepath.FromSlash(file)))
				if failure != nil {
					return false, fmt.Errorf("steward: reading back %s, which the generator %s made: %w", file, generator.Name, unwrapPath(failure))
				}
				if failure := stepContext.Generated(file, content); failure != nil {
					return false, failure
				}
			}
			stale, failure := staleFiles(stepContext.WorkingDirectory, generator, made)
			if failure != nil {
				return false, failure
			}
			for _, file := range stale {
				if failure := stepContext.RemoveGenerated(file); failure != nil {
					return false, failure
				}
			}
			return false, nil
		})
		if failure != nil {
			return failure
		}
		anyFailed = anyFailed || failed
	}
	if anyFailed {
		return ErrStepFailed
	}
	return nil
}

// CheckGenerators judges every generator in verify, writing nothing into the tree. It judges the tree under test,
// Context.TreeUnderTest's: built from the base, the candidate's read-only copy, since the checkout holds the base's. A
// generator with a Check runs it as a Tool marked UnderTest, in the run's work tree on a run built from the base, and
// one that exits other than 0 is a Failure naming the generator with its last lines. A Write generator makes its files
// into a scratch directory, every tool it runs meanwhile running where a Tool marked UnderTest runs, and they are
// compared against the tree under test, read through a handle rooted at it: each file that differs, is missing or is
// stale is a Finding with rule Generated, and a generator with any is a Failure. Every generator is checked even after
// one fails, and the step then answers ErrStepFailed. A list that isn't declared as a Generator says is refused before
// any runs.
//
// An InPlace generator with no Check is judged in a scratch tree, since running it in the tree it judges would write
// that tree, and even a tree put back afterwards is left changed by a run stopped mid-write. The candidate's tree is
// copied into a scratch directory from git's objects by the library's one copy, the one CandidateTree copies through,
// held to its bounds and refusing a . or .. part and two paths a disk folding case takes for one, but left writable for
// the tool, reading each object Tree lists once and writing each file once, with the files under Owns copied a second
// time beside it as the candidate holds them. The tool
// runs in that tree as its root, through the generator's RunTool when it has one, and every tool the Context runs
// meanwhile runs there too, so a RunTool that calls the Context's RunTool never runs in the judged tree. What it leaves
// under Owns is then compared against the candidate's, never the disk's, so a working tree that differs from the
// candidate reads as no drift: each file that changed, appeared or vanished is a Finding with rule Generated, and the
// generator a Failure. What it writes outside Owns is the scratch's own, and is never read. The candidate is
// `STEWARD_CANDIDATE` or the checkout's `HEAD`, read from the run's History; neither found, or a history that doesn't
// read whole, is a refusal. A symlink whose target leads outside the scratch tree, directly or through another link,
// fails the generator before the tool runs, so nothing ever follows it out, and so does an owned path the candidate
// records as anything but a file, since a generator makes only regular files. A submodule's commit is another
// repository's, so each gitlink is copied as an empty directory, and a Failure of the generator then says so. The
// scratch is removed whatever happens. Copying a large tree is real work, so a project whose tool has a cheap Check
// declares it.
func CheckGenerators(stepContext *Context, generators []Generator) error {
	if problem := checkGeneratorsDeclared(generators); problem != nil {
		return Refuse(problem.Error())
	}
	anyFailed := false
	for _, generator := range generators {
		var failed bool
		var failure error
		switch {
		case generator.Check != nil:
			failed, failure = runGeneratorCheck(stepContext, generator)
		case generator.InPlace != nil:
			failed, failure = judgeInScratch(stepContext, generator)
		default:
			failed, failure = judgeWrite(stepContext, generator)
		}
		if failure != nil {
			return failure
		}
		anyFailed = anyFailed || failed
	}
	if anyFailed {
		return ErrStepFailed
	}
	return nil
}

// checkGeneratorsDeclared holds a list of generators to what a Generator says: each named once, owning at least
// one path relative to the root and none another owns, with Write or InPlace and not both, and RunTool only beside
// InPlace.
func checkGeneratorsDeclared(generators []Generator) error {
	names := map[string]bool{}
	type ownedBy struct {
		path      string
		generator string
	}
	var owned []ownedBy
	for index, generator := range generators {
		switch {
		case generator.Name == "":
			return fmt.Errorf("the generator %d has no name", index+1)
		case names[generator.Name]:
			return fmt.Errorf("two generators are named %q, and each is named once", generator.Name)
		case len(generator.Owns) == 0:
			return fmt.Errorf("the generator %s owns nothing, so nothing it no longer makes could be found", generator.Name)
		case generator.Write == nil && generator.InPlace == nil:
			return fmt.Errorf("the generator %s has neither a Write nor an InPlace tool, so nothing makes its files", generator.Name)
		case generator.Write != nil && generator.InPlace != nil:
			return fmt.Errorf("the generator %s has both a Write and an InPlace tool, and makes its files one way", generator.Name)
		case generator.RunTool != nil && generator.InPlace == nil:
			return fmt.Errorf("the generator %s has a RunTool and no InPlace tool, so nothing would run through it", generator.Name)
		}
		names[generator.Name] = true
		for _, path := range generator.Owns {
			if !isRelativePath(path) {
				return fmt.Errorf("the generator %s owns %q, and what a generator owns is relative to the project's root, with no empty, . or .. segment", generator.Name, path)
			}
			for _, other := range owned {
				if isUnder(path, other.path) || isUnder(other.path, path) {
					return fmt.Errorf("the generators %s and %s both own %s, and each would remove what the other makes", other.generator, generator.Name, shorterOf(path, other.path))
				}
			}
			owned = append(owned, ownedBy{path: path, generator: generator.Name})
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

// withGenerated makes one generator's files into a scratch directory of its own and hands use the directory and
// the files made, relative to it with forward slashes, in lexical order. It answers whether the generator failed,
// with its Failure recorded, and an error only for what stops the step: a refusal, the deadline, a report that
// can't be written. A generator that failed, or made a file outside what it owns, is never handed to use, so
// nothing of what it made reaches the tree.
func withGenerated(stepContext *Context, generator Generator, use func(output string, made []string) (bool, error)) (bool, error) {
	output, failure := os.MkdirTemp("", "steward-generator-")
	if failure != nil {
		return false, fmt.Errorf("steward: a scratch directory for the generator %s couldn't be made: %w", generator.Name, unwrapPath(failure))
	}
	// The scratch directory is this call's own, made above, so removing it removes nothing else.
	defer os.RemoveAll(output)

	var written error
	if generator.Write != nil {
		written = generator.Write(stepContext, output)
	} else {
		written = writeInPlace(stepContext, generator, output)
	}
	if written != nil {
		return generatorFailed(stepContext, generator, output, written, "")
	}

	made, failure := filesUnder(output, ".")
	if failure != nil {
		return false, fmt.Errorf("steward: listing what the generator %s made: %w", generator.Name, failure)
	}
	var outside []string
	for _, file := range made {
		switch {
		case !slices.ContainsFunc(generator.Owns, func(owned string) bool { return isUnder(file.path, owned) }):
			outside = append(outside, file.path)
		case !file.kind.IsRegular():
			outside = append(outside, file.path+" (not a regular file)")
		}
	}
	if len(outside) > 0 {
		return true, stepContext.Failure(report.Failure{
			Message: fmt.Sprintf("the generator %s made %s outside what it owns, or that isn't a regular file, which nothing would ever write or remove", generator.Name, countedFiles(len(outside))),
			Lines:   report.FailureLines(outside),
		})
	}
	paths := make([]string, len(made))
	for index, file := range made {
		paths[index] = file.path
	}
	return use(output, paths)
}

// generatorFailed records the Failure of a generator whose Write answered an error, and answers whether it was
// the generator's own failure. What stops the step, a refusal, a hold, the deadline or a step that has ended, is
// answered as it is, and a Write that recorded its own Failure is taken at its word. A note, when not empty, is a
// clause the Failure's message ends with, such as how the tree the generator ran in was copied.
func generatorFailed(stepContext *Context, generator Generator, output string, written error, note string) (bool, error) {
	var refused *refusal
	var held *notNow
	switch {
	case errors.As(written, &refused), errors.As(written, &held), errors.Is(written, ErrStepEnded), stepContext.Err() != nil:
		return false, written
	case errors.Is(written, ErrStepFailed):
		return true, nil
	}
	// The scratch directory is a path on this machine outside the project's root, so the report's writer can't
	// take it out of the generator's words; it is named in words here instead.
	scratchRoots := rootsOf(output)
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
	failure := report.Failure{
		Message: fmt.Sprintf("the generator %s failed: %s%s", generator.Name, withoutScratch(message), noted(note)),
		Lines:   lines,
	}
	if generator.Rerun != "" {
		failure.Rerun = new(generator.Rerun)
	}
	return true, stepContext.Failure(failure)
}

// judgeWrite judges a Write generator on verify: it makes its files into a scratch directory of its own and compares
// them against the tree under test, TreeUnderTest's. Built from the base, that is the candidate's read-only copy, since
// the checkout holds the base's, so a candidate whose files drifted from what its generator makes never reads as the
// base's that didn't; every tool the Context runs meanwhile runs the candidate's code, so it runs in the run's work
// tree, the same files with room to write beside them, and what it adds there is never compared. Within InTree the
// tools run in the tree InTree names instead, as a Tool marked UnderTest does, and no work tree is made for them.
func judgeWrite(stepContext *Context, generator Generator) (bool, error) {
	tree, failure := stepContext.underTestDirectory()
	if failure != nil {
		return false, failure
	}
	if stepContext.runsInWorkTree() && stepContext.toolsRootNow() == "" {
		workTree, failure := stepContext.workTreeDirectory()
		if failure != nil {
			return false, failure
		}
		// A tree InTree claimed between the look above and this claim keeps the tools, as one claimed before it does.
		if giveBack, claimed := stepContext.claimToolsRoot(workTree); claimed {
			defer giveBack()
		}
	}
	return withGenerated(stepContext, generator, func(output string, made []string) (bool, error) {
		return compareGenerated(stepContext, generator, output, made, tree, "")
	})
}

// runGeneratorCheck runs a generator's own Check, which writes nothing, and records a Failure naming the
// generator, with its rerun, when it exits other than 0 or its RunTool says it did no work. The Check judges the
// candidate's files, so it runs as a Tool marked UnderTest, in the run's work tree on a run built from the base.
func runGeneratorCheck(stepContext *Context, generator Generator) (bool, error) {
	check := *generator.Check
	check.UnderTest = true
	result, failure := runGeneratorTool(stepContext, generator, check)
	var generatorFailure *GeneratorFailure
	checkFailure := report.Failure{}
	switch {
	case failure != nil && stepContext.Err() != nil:
		// A check the deadline ended judged nothing, whatever its RunTool made of it.
		return false, failure
	case errors.As(failure, &generatorFailure):
		checkFailure.Message = fmt.Sprintf("the check of the generator %s failed: %s", generator.Name, generatorFailure.Message)
		checkFailure.Lines = generatorFailure.Lines
	case failure != nil:
		return false, failure
	case !result.Failed():
		return false, nil
	default:
		checkFailure.Message = fmt.Sprintf("the check of the generator %s exited %d, so the tree isn't what it makes; run generate to write its files again", generator.Name, result.ExitCode)
		checkFailure.Lines = result.Lines()
	}
	if generator.Rerun != "" {
		checkFailure.Rerun = new(generator.Rerun)
	}
	return true, stepContext.Failure(checkFailure)
}

// runGeneratorTool runs one of a generator's tools, through the generator's own RunTool when it has one.
func runGeneratorTool(stepContext *Context, generator Generator, tool Tool) (ToolResult, error) {
	if generator.RunTool != nil {
		return generator.RunTool(stepContext, tool)
	}
	return stepContext.RunTool(tool)
}

// compareGenerated compares what a generator made in output against the files under its Owns in tree, writing
// nothing: a Finding with rule Generated for each file that differs, is missing or is stale, and a Failure for the
// generator when any did. Tree is the project's root, or for a generator judged in scratch the candidate's files
// under Owns as copied before its tool ran, and a note, when not empty, ends the Failure's message. The rerun is the
// project's own steward's generate, which the library can't name, so the Failure says it in words.
func compareGenerated(stepContext *Context, generator Generator, output string, made []string, tree string, note string) (bool, error) {
	var drifted []string
	drift := func(file string, message string) error {
		drifted = append(drifted, file)
		return stepContext.Finding(report.Finding{File: new(file), Rule: "Generated", Message: message})
	}
	// The tree is read through a handle rooted at it, so a link in the candidate's files never reads outside it.
	treeRoot, failure := os.OpenRoot(tree)
	if failure != nil {
		return false, fmt.Errorf("steward: opening the tree to compare the generator %s's files against: %w", generator.Name, unwrapPath(failure))
	}
	defer treeRoot.Close()
	for _, file := range made {
		want, failure := os.ReadFile(filepath.Join(output, filepath.FromSlash(file)))
		if failure != nil {
			return false, fmt.Errorf("steward: reading back %s, which the generator %s made: %w", file, generator.Name, unwrapPath(failure))
		}
		have, failure := treeRoot.ReadFile(filepath.FromSlash(file))
		switch {
		case errors.Is(failure, fs.ErrNotExist):
			failure = drift(file, "is missing, and the generator "+generator.Name+" makes it")
		case failure != nil:
			return false, fmt.Errorf("steward: reading %s: %w", file, unwrapPath(failure))
		case !bytes.Equal(have, want):
			failure = drift(file, "differs from what the generator "+generator.Name+" makes")
		}
		if failure != nil {
			return false, failure
		}
	}
	stale, failure := staleFiles(tree, generator, made)
	if failure != nil {
		return false, failure
	}
	for _, file := range stale {
		if failure := drift(file, "is stale: it is owned by the generator "+generator.Name+", which no longer makes it"); failure != nil {
			return false, failure
		}
	}
	if len(drifted) == 0 {
		return false, nil
	}
	slices.Sort(drifted)
	return true, stepContext.Failure(report.Failure{
		Message: fmt.Sprintf("the tree differs from what the generator %s makes, in %s; run generate to write it as the generator makes it%s", generator.Name, countedFiles(len(drifted)), noted(note)),
		Lines:   report.FailureLines(drifted),
	})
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
// puts the tree back exactly as it was. The tree is put back because Generated and RemoveGenerated compare against
// it: a tree the tool had already rewritten would match what it made, and no drift could ever be seen.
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
