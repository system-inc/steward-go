// Package launcher is steward-go's launch check: it holds a Go project to how the contract says a runner launches its
// steward (libraries/nexus/source/steward/contract/Commands.md, Launching a steward), launching it as a runner does,
// through the `tool` line in the go.mod at its root naming its steward's package, a package go names the tool
// `steward`, its path ending in `/steward` or in `/steward/v2` and above, as `go tool steward <command> --report Log ...`
// from the root. No root holds a `steward` that is no folder, since the `steward` folder holds a project's steward
// package, settings and checks, and a root with both a TypeScript steward, a package.json whose `steward` script
// launches its steward file, and a steward tool line gives a runner no one way to launch it. Launched, the steward runs, gets every argument as given, hands its exit code and both
// streams back unchanged, and writes nothing in the tree but the root's `.cache`, where its caches live. Each claim is
// proven by launching the real steward from the root, the go the `PATH` finds started directly with no shell between,
// its `TMPDIR` a scratch directory this makes outside the tree and removes, and each run held to a bound. The steward
// is only ever asked for its help, a command it doesn't hold, describe, and describe with a flag it doesn't take, so a
// verify that checks its own launch never launches a verify. Its checks and their words are nexus's
// source/steward/launcher/StewardLaunchCheck.ts's, which holds a TypeScript project's launch.
//
// A project's test calls Problems with its root and fails on each problem it answers:
//
//	problems, failure := launcher.Problems(root, launcher.Options{})
//
// Problems are answered rather than failed, so a failing test shows each one, and a test can say which check found a
// fault without matching an error's text.
package launcher

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/system-inc/steward-go/source/gomodule"
	"github.com/system-inc/steward-go/source/report"
)

// launchProgram and launchArguments are what a runner runs a Go project's steward with, before a command's own
// arguments: go's own `go tool`, which runs the tool the go.mod names and passes every argument and the exact exit
// code through, where `go run` turns every failing exit into 1.
const launchProgram = "go"

var launchArguments = []string{"tool", "steward"}

// stewardName is the name go gives the tool a steward tool line names, which `go tool steward` runs, and the name of
// the folder at the root that holds it.
const stewardName = "steward"

// unknownWord is the word no steward holds, so a launch must hand back the steward's refusal of it.
const unknownWord = "steward-launch-check-unknown"

// quotedFlag is a flag no steward takes, holding spaces and both quotes, so a launch that splits or requotes its
// arguments hands the steward something else, and the steward's refusal names that instead. It holds no `=`, since a
// steward names only the part of a flag before its value.
const quotedFlag = `--steward-launch-check "double" 'single' spaced`

// defaultRunBound is the longest one run may take when Options names no bound.
const defaultRunBound = 2 * time.Minute

// namedPathsBound is how many changed paths a Tree problem names before it counts the rest.
const namedPathsBound = 20

// quotedTextBound is how much of what a run printed a problem quotes.
const quotedTextBound = 300

// plainArgument is an argument a person types as it stands.
var plainArgument = regexp.MustCompile(`^[A-Za-z0-9._/:=-]+$`)

// commandLine is the launch's command line as a person would type it, each argument that needs it quoted.
func commandLine(arguments []string) string {
	words := append([]string{launchProgram}, launchArguments...)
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

// runEnvironment is environment with every `STEWARD_` variable left out, then inputs, and `TMPDIR` naming scratch.
func runEnvironment(environment []string, inputs []string, scratch string) []string {
	variables := []string{}
	for _, variable := range environment {
		name, _, _ := strings.Cut(variable, "=")
		if strings.HasPrefix(name, "STEWARD_") || name == "TMPDIR" {
			continue
		}
		variables = append(variables, variable)
	}
	variables = append(variables, inputs...)
	return append(variables, "TMPDIR="+scratch)
}

// checkHelp holds `go tool steward --help` to exiting 0 and saying something on standard output.
func checkHelp(ran launchRun) []Problem {
	line := commandLine([]string{"--help"})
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
func checkUnknownCommand(ran launchRun) []Problem {
	line := commandLine([]string{unknownWord, "--report", "Log"})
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

// checkDescribe holds `go tool steward describe --report Log` to exiting 0 with a framed report on standard output that
// reads as Passed.
func checkDescribe(ran launchRun) []Problem {
	line := commandLine([]string{"describe", "--report", "Log"})
	if !ran.ended {
		return []Problem{{Check: CheckDescribe, Message: ran.saying}}
	}
	problems := []Problem{}
	if ran.exitCode != 0 {
		problems = append(problems, Problem{Check: CheckDescribe, Message: fmt.Sprintf(
			"%s %s, where describe exits 0; standard error said %s", line, ran.exitSaid(), quoted(ran.standardError))})
	}
	options := report.ReadOptions{}
	if ran.exitCode >= 0 {
		options.Exit = &ran.exitCode
	}
	read, failure := report.ReadLog(bytes.NewReader(ran.standardOutput), options)
	switch {
	case failure != nil:
		problems = append(problems, Problem{Check: CheckDescribe, Message: fmt.Sprintf(
			"%s printed no report that reads on standard output: %v", line, failure)})
	case read.Answer == report.AnswerRefused:
		problems = append(problems, Problem{Check: CheckDescribe, Message: fmt.Sprintf(
			"%s printed no report that reads on standard output: %v", line, read.Refusal)})
	case read.Outcome != report.OutcomePassed:
		problems = append(problems, Problem{Check: CheckDescribe, Message: fmt.Sprintf(
			"%s printed a report that reads as %s, not Passed", line, read.Outcome)})
	}
	return problems
}

// checkArguments holds a flag holding spaces and quotes to reaching the steward whole: it is refused with 2, and
// standard error names all of it, as given or quoted.
func checkArguments(ran launchRun) []Problem {
	line := commandLine([]string{"describe", "--report", "Log", quotedFlag})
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
			"%s didn't name the flag whole on standard error, so the launch changed it on the way; "+
				"standard error said %s", line, quoted(ran.standardError))})
	}
	return problems
}

// goStewardTool says whether the go.mod at root names a steward on a `tool` line, alone or in a block: a package go
// names the tool `steward`, which `go tool steward` runs, its last path element `steward` or, past a major version
// element of `/v2` or above, the one before it. A root holding no go.mod names none. A go.mod that is there and can't
// be read, that the go command's grammar refuses, or whose tool lines name two different packages the tool `steward`,
// is a problem of the Present check, since a runner launching through it would find no one tool either.
func goStewardTool(root string) (bool, *Problem) {
	content, failure := os.ReadFile(filepath.Join(root, "go.mod"))
	if errors.Is(failure, fs.ErrNotExist) {
		return false, nil
	}
	if failure != nil {
		return false, &Problem{Check: CheckPresent, Message: fmt.Sprintf("the go.mod at the root can't be read: %v", failure)}
	}
	goMod, failure := gomodule.ParseMod("go.mod", content)
	if failure != nil {
		return false, &Problem{Check: CheckPresent, Message: fmt.Sprintf("the go.mod at the root doesn't read: %v", failure)}
	}
	tools, failure := goMod.Tools()
	if failure != nil {
		return false, &Problem{Check: CheckPresent, Message: fmt.Sprintf("the go.mod at the root doesn't read: %v", failure)}
	}
	// One package written on two tool lines is one tool, as go keeps a module's tools by package path and runs it, so
	// each path is counted once.
	var stewards []string
	for _, tool := range tools {
		if tool.Name() == stewardName && !slices.Contains(stewards, tool.Package) {
			stewards = append(stewards, tool.Package)
		}
	}
	// go refuses `go tool steward` as ambiguous when two different packages both name the tool, so such a root has
	// no one way to launch its steward.
	if len(stewards) > 1 {
		named := strings.Join(stewards[:len(stewards)-1], ", ") + " and " + stewards[len(stewards)-1]
		return false, &Problem{Check: CheckPresent, Message: fmt.Sprintf("the go.mod at the root holds tool lines that name one tool twice: %s both name the tool %s, which go refuses as ambiguous, so keep one", named, stewardName)}
	}
	return len(stewards) == 1, nil
}

// launchProblem is the problem that leaves a runner no one way to launch the steward at root through `go tool`, nil
// when there is one, read as nexus's check reads it and in its order: the TypeScript side first, then a `steward` at
// the root that is no folder, then both kinds of steward at once. A root whose steward is TypeScript alone is one
// nexus's check launches through node, and this check, which launches a Go project's, says so.
func launchProblem(root string) *Problem {
	typeScript := readTypeScriptSteward(root)
	if typeScript.problem != nil {
		return typeScript.problem
	}
	// The steward folder at a root holds a Go project's steward package and the project's settings and checks, so
	// only a steward at the root that is no folder is a launcher of its own.
	if information, failure := os.Stat(filepath.Join(root, stewardName)); failure == nil && !information.IsDir() {
		return &Problem{Check: CheckPresent, Message: "the root holds a `steward` that is no folder, and no root " +
			"holds one: a runner launches a steward through its language's own way"}
	}
	hasToolLine, problem := goStewardTool(root)
	switch {
	case problem != nil:
		return problem
	case typeScript.stewardFile != "" && hasToolLine:
		return &Problem{Check: CheckPresent, Message: "the root holds both a TypeScript steward, launched by " +
			"package.json's steward script, and a steward tool line in go.mod, so a runner has no one way to launch the steward"}
	case typeScript.stewardFile != "":
		return &Problem{Check: CheckPresent, Message: fmt.Sprintf("the root's steward is a TypeScript one, launched "+
			"by package.json's %s script as `%s %s`, which nexus's launch check holds; this check launches a Go "+
			"project's steward, through a steward tool line in go.mod", stewardScriptName, nodeProgram, typeScript.stewardFile)}
	case !hasToolLine:
		return &Problem{Check: CheckPresent, Message: fmt.Sprintf("nothing at the root launches a steward, neither a "+
			"package.json whose %s script launches its steward file nor a steward tool line in go.mod", stewardScriptName)}
	}
	return nil
}

// Problems checks how the steward at root launches, answering every problem found, none when it holds. Runs never
// overlap, and the tree is compared before the first and after the last, a root that is a link as the directory it
// points to. The error is for a check that couldn't run, such as a scratch it couldn't make, never for a problem with
// the launch.
func Problems(root string, options Options) (problems []Problem, failure error) {
	if problem := launchProblem(root); problem != nil {
		return []Problem{*problem}, nil
	}

	temporary := options.TemporaryDirectory
	if temporary == "" {
		temporary = os.TempDir()
	}
	scratch, failure := os.MkdirTemp(temporary, "steward-launch-check-")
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
	bound := options.RunBound
	if bound == 0 {
		bound = defaultRunBound
	}
	// A root that is a link is snapshotted as the directory it points to, since the snapshot judges a link as itself
	// and would see nothing written inside it. One that can't be resolved is snapshotted as given.
	treeRoot := root
	if resolved, resolveFailure := filepath.EvalSymlinks(root); resolveFailure == nil {
		treeRoot = resolved
	}
	before := snapshotTree(treeRoot, options.SkipPaths)
	run := func(arguments ...string) launchRun {
		return runLaunch(root, runEnvironment(environment, options.Inputs, scratch), arguments, bound)
	}
	problems = []Problem{}
	problems = append(problems, checkHelp(run("--help"))...)
	problems = append(problems, checkUnknownCommand(run(unknownWord, "--report", "Log"))...)
	problems = append(problems, checkDescribe(run("describe", "--report", "Log"))...)
	problems = append(problems, checkArguments(run("describe", "--report", "Log", quotedFlag))...)
	if changes := snapshotTree(treeRoot, options.SkipPaths).changesSince(before); len(changes) > 0 {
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
