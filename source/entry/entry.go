// Package entry holds a repository's own `./steward` to the entry the contract names
// (libraries/nexus/source/steward/contract/Commands.md, The entry): it is there and executable at the root, it runs,
// it hands every argument through as given, it hands the exit code and both streams through unchanged, a toolchain the
// box lacks is NotNow (75), and it writes nothing in the tree. Each claim is proven by running the real entry from the
// root as a runner does, `./steward <command> ...`, started directly with no shell between, its `TMPDIR` a scratch
// directory this makes outside the tree and removes, and each run held to a bound. Its checks and their words are
// nexus's source/steward/entry/StewardEntryCheck.ts's, with the toolchain's beside them.
//
// A repository's test calls Problems with its root and fails on each problem it answers:
//
//	problems, failure := entry.Problems(root, entry.Options{})
//
// Problems are answered rather than failed, so a failing test shows each one, and a test can say which check found a
// fault without matching an error's text.
package entry

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/system-inc/steward-go/source/report"
)

// unknownWord is the word no steward holds, so the entry must hand back the steward's refusal of it.
const unknownWord = "steward-entry-check-unknown"

// quotedFlag is a flag no steward takes, holding spaces and both quotes, so an entry that splits or requotes its
// arguments hands the steward something else, and the steward's refusal names that instead. It holds no `=`, since a
// steward names only the part of a flag before its value.
const quotedFlag = `--steward-entry-check "double" 'single' spaced`

// defaultRunBound is the longest one run may take when Options names no bound.
const defaultRunBound = 2 * time.Minute

// namedPathsBound is how many changed paths a Tree problem names before it counts the rest.
const namedPathsBound = 20

// quotedTextBound is how much of what a run printed a problem quotes.
const quotedTextBound = 300

// basePrograms are the programs an entry may run besides its toolchain, linked onto the `PATH` of the run that holds
// a toolchain the box lacks to NotNow, so that run finds the shell's own tools and no toolchain.
var basePrograms = []string{"sh", "cat", "chmod", "dirname", "basename", "env", "mkdir", "mktemp", "pwd", "rm", "uname"}

// plainArgument is an argument a person types as it stands.
var plainArgument = regexp.MustCompile(`^[A-Za-z0-9._/:=-]+$`)

// commandLine is the command line of the entry at its path from the root as a person would type it, each argument
// that needs it quoted.
func commandLine(entry string, arguments []string) string {
	words := []string{"./" + entry}
	for _, argument := range arguments {
		if plainArgument.MatchString(argument) {
			words = append(words, argument)
		} else {
			words = append(words, strconv.Quote(argument))
		}
	}
	return strings.Join(words, " ")
}

// quoted is the start of what a run printed, quoted, so a problem shows what came back without holding all of it.
func quoted(text string) string {
	switch {
	case text == "":
		return "nothing"
	case len(text) > quotedTextBound:
		return strconv.Quote(text[:quotedTextBound] + "...")
	default:
		return strconv.Quote(text)
	}
}

// runEnvironment is environment with every `STEWARD_` variable left out and `TMPDIR` naming scratch, and `PATH`
// naming path when path isn't empty.
func runEnvironment(environment []string, scratch string, path string) []string {
	variables := []string{}
	for _, variable := range environment {
		name, _, _ := strings.Cut(variable, "=")
		if strings.HasPrefix(name, "STEWARD_") || name == "TMPDIR" || (path != "" && name == "PATH") {
			continue
		}
		variables = append(variables, variable)
	}
	variables = append(variables, "TMPDIR="+scratch)
	if path != "" {
		variables = append(variables, "PATH="+path)
	}
	return variables
}

// pathOf is the `PATH` an environment names, empty when it names none.
func pathOf(environment []string) string {
	for _, variable := range environment {
		if value, found := strings.CutPrefix(variable, "PATH="); found {
			return value
		}
	}
	return ""
}

// linkBasePrograms links each of basePrograms found on path into directory, passing over one it doesn't find.
func linkBasePrograms(path string, directory string) error {
	if failure := os.Mkdir(directory, 0o755); failure != nil {
		return failure
	}
	for _, program := range basePrograms {
		for _, place := range filepath.SplitList(path) {
			found := filepath.Join(place, program)
			information, failure := os.Stat(found)
			if failure != nil || information.IsDir() || information.Mode()&0o111 == 0 {
				continue
			}
			if failure := os.Symlink(found, filepath.Join(directory, program)); failure != nil {
				return failure
			}
			break
		}
	}
	return nil
}

// checkHelp holds `./steward --help` to exiting 0 and saying something on standard output.
func checkHelp(entry string, ran entryRun) []Problem {
	line := commandLine(entry, []string{"--help"})
	if !ran.ended {
		return []Problem{{Check: CheckHelp, Message: ran.saying}}
	}
	problems := []Problem{}
	if ran.exitCode != 0 {
		problems = append(problems, Problem{Check: CheckHelp, Message: fmt.Sprintf(
			"%s %s, where help exits 0; standard error said %s", line, ran.exitSaid(), quoted(ran.standardError))})
	}
	if len(ran.standardOutput) == 0 {
		problems = append(problems, Problem{Check: CheckHelp, Message: line + " printed nothing on standard output"})
	}
	return problems
}

// checkUnknownCommand holds a command the steward doesn't hold to a refusal with 2, not collapsed to another failing
// exit, whose standard error names it.
func checkUnknownCommand(entry string, ran entryRun) []Problem {
	line := commandLine(entry, []string{unknownWord, "--report", "Log"})
	if !ran.ended {
		return []Problem{{Check: CheckUnknownCommand, Message: ran.saying}}
	}
	problems := []Problem{}
	if ran.exitCode != 2 {
		problems = append(problems, Problem{Check: CheckUnknownCommand, Message: fmt.Sprintf(
			"%s %s, where the steward refuses an unknown command with 2", line, ran.exitSaid())})
	}
	if !strings.Contains(ran.standardError, unknownWord) {
		problems = append(problems, Problem{Check: CheckUnknownCommand, Message: fmt.Sprintf(
			"%s didn't name %s on standard error, which said %s", line, unknownWord, quoted(ran.standardError))})
	}
	return problems
}

// checkExplain holds `./steward explain --report Log` to exiting 0 with a framed report on standard output that reads
// as Passed.
func checkExplain(entry string, ran entryRun) []Problem {
	line := commandLine(entry, []string{"explain", "--report", "Log"})
	if !ran.ended {
		return []Problem{{Check: CheckExplain, Message: ran.saying}}
	}
	problems := []Problem{}
	if ran.exitCode != 0 {
		problems = append(problems, Problem{Check: CheckExplain, Message: fmt.Sprintf(
			"%s %s, where explain exits 0; standard error said %s", line, ran.exitSaid(), quoted(ran.standardError))})
	}
	options := report.ReadOptions{}
	if ran.exitCode >= 0 {
		options.Exit = &ran.exitCode
	}
	read, failure := report.ReadLog(bytes.NewReader(ran.standardOutput), options)
	switch {
	case failure != nil:
		problems = append(problems, Problem{Check: CheckExplain, Message: fmt.Sprintf(
			"%s printed no report that reads on standard output: %v", line, failure)})
	case read.Answer == report.AnswerRefused:
		problems = append(problems, Problem{Check: CheckExplain, Message: fmt.Sprintf(
			"%s printed no report that reads on standard output: %v", line, read.Refusal)})
	case read.Outcome != report.OutcomePassed:
		problems = append(problems, Problem{Check: CheckExplain, Message: fmt.Sprintf(
			"%s printed a report that reads as %s, not Passed", line, read.Outcome)})
	}
	return problems
}

// checkArguments holds a flag holding spaces and quotes to reaching the steward whole: it is refused with 2, and
// standard error names all of it, as given or quoted.
func checkArguments(entry string, ran entryRun) []Problem {
	line := commandLine(entry, []string{"explain", "--report", "Log", quotedFlag})
	if !ran.ended {
		return []Problem{{Check: CheckArguments, Message: ran.saying}}
	}
	problems := []Problem{}
	if ran.exitCode != 2 {
		problems = append(problems, Problem{Check: CheckArguments, Message: fmt.Sprintf(
			"%s %s, where the steward refuses a flag it doesn't take with 2", line, ran.exitSaid())})
	}
	if !strings.Contains(ran.standardError, quotedFlag) &&
		!strings.Contains(ran.standardError, strconv.Quote(quotedFlag)) {
		problems = append(problems, Problem{Check: CheckArguments, Message: fmt.Sprintf(
			"%s didn't name the flag whole on standard error, so the entry changed it on the way; "+
				"standard error said %s", line, quoted(ran.standardError))})
	}
	return problems
}

// checkToolchain holds a run whose `PATH` holds only the shell's own tools, and so no toolchain, to NotNow (75), the
// box's gap, with a line on standard error saying what it lacks.
func checkToolchain(entry string, ran entryRun) []Problem {
	line := commandLine(entry, []string{"explain", "--report", "Log"}) + ", with no toolchain on PATH,"
	if !ran.ended {
		return []Problem{{Check: CheckToolchain, Message: ran.saying}}
	}
	problems := []Problem{}
	if ran.exitCode != 75 {
		problems = append(problems, Problem{Check: CheckToolchain, Message: fmt.Sprintf(
			"%s %s, where a toolchain the box lacks is NotNow, 75; standard error said %s", line, ran.exitSaid(),
			quoted(ran.standardError))})
	}
	if strings.TrimSpace(ran.standardError) == "" {
		problems = append(problems, Problem{Check: CheckToolchain, Message: line +
			" said nothing on standard error, where it says what the box lacks"})
	}
	return problems
}

// Problems checks the entry at root, answering every problem found, none when it holds. Runs never overlap, and the
// tree is compared before the first and after the last. The error is for a check that couldn't run, such as a scratch
// it couldn't make, never for a problem with the entry.
func Problems(root string, options Options) (problems []Problem, failure error) {
	entry := options.Entry
	if entry == "" {
		entry = "steward"
	}
	information, statFailure := os.Stat(filepath.Join(root, filepath.FromSlash(entry)))
	switch {
	case statFailure != nil:
		return []Problem{{Check: CheckPresent, Message: fmt.Sprintf(
			"there is no %s at the root to run: %v", entry, statFailure)}}, nil
	case !information.Mode().IsRegular():
		return []Problem{{Check: CheckPresent, Message: fmt.Sprintf(
			"the %s at the root is a %s, where a file runs", entry, kindOf(information.Mode()))}}, nil
	case information.Mode().Perm()&0o111 == 0:
		return []Problem{{Check: CheckExecutable, Message: fmt.Sprintf(
			"the %s at the root isn't executable (its mode is %o), so ./%s can't run",
			entry, information.Mode().Perm(), entry)}}, nil
	}

	temporary := options.TemporaryDirectory
	if temporary == "" {
		temporary = os.TempDir()
	}
	scratch, failure := os.MkdirTemp(temporary, "steward-entry-check-")
	if failure != nil {
		return nil, fmt.Errorf("the check couldn't make its scratch: %w", failure)
	}
	// The scratch is this call's own, made above, so removing it removes nothing else, and a scratch left behind is
	// the check's failure.
	defer func() {
		if removeFailure := os.RemoveAll(scratch); removeFailure != nil && failure == nil {
			failure = fmt.Errorf("the check couldn't remove its scratch: %w", removeFailure)
		}
	}()
	environment := options.Environment
	if environment == nil {
		environment = os.Environ()
	}
	baseDirectory := filepath.Join(scratch, "base-programs")
	if failure := linkBasePrograms(pathOf(environment), baseDirectory); failure != nil {
		return nil, fmt.Errorf("the check couldn't link the shell's own tools into its scratch: %w", failure)
	}
	bound := options.RunBound
	if bound == 0 {
		bound = defaultRunBound
	}
	before := snapshotTree(root, options.SkipPaths)
	run := func(path string, arguments ...string) entryRun {
		return runEntry(root, entry, runEnvironment(environment, scratch, path), arguments, bound)
	}
	problems = []Problem{}
	problems = append(problems, checkHelp(entry, run("", "--help"))...)
	problems = append(problems, checkUnknownCommand(entry, run("", unknownWord, "--report", "Log"))...)
	problems = append(problems, checkExplain(entry, run("", "explain", "--report", "Log"))...)
	problems = append(problems, checkArguments(entry, run("", "explain", "--report", "Log", quotedFlag))...)
	problems = append(problems, checkToolchain(entry, run(baseDirectory, "explain", "--report", "Log"))...)
	if changes := snapshotTree(root, options.SkipPaths).changesSince(before); len(changes) > 0 {
		named := changes[:min(len(changes), namedPathsBound)]
		more := ""
		if len(changes) > namedPathsBound {
			more = fmt.Sprintf(", and %d more", len(changes)-namedPathsBound)
		}
		problems = append(problems, Problem{Check: CheckTree, Message: "the runs changed the tree: " +
			strings.Join(named, ", ") + more})
	}
	return problems, nil
}
