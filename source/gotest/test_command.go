package gotest

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/system-inc/steward-go/source/steward"
)

// A runner that records the verdicts of a job's tests may refuse to keep any go test the job ran itself, since the job
// runs the code under test and could choose what is recorded, and run go itself instead, for a job that asks it
// through a go-test command: `<program> go-test [-race] [-run=<pattern>] <pattern>...`, the runner's program, which
// reads the end of the runner's pair from a descriptor the job's environment names, asks the runner on it, and copies
// what the runner's `go test -json` writes, on standard output and standard error, then exits with go's exit. The
// runner runs one such go test at a time, in a copy of the job's work, with flags and an environment of its own, and
// takes only `-race` and a joined `-run=` from the job. A refusal is the program's line on standard error, its name,
// `go-test` and why, and its exit 1.

// commandWord is the word the runner's program answers its go-test command to.
const commandWord = "go-test"

// commandRefusalPattern is a line the command's program says on its standard error when the runner didn't run go
// test: its own name, then the command's word and why, `<program>: go-test: <word> <why>`, or the program's word on an
// environment that names no end, `<program>: go-test runs in ...`.
var commandRefusalPattern = regexp.MustCompile(`^\S+: ` + regexp.QuoteMeta(commandWord) + `[: ]`)

// TestCommand is a runner's go-test command, which a Plan's go tests run through in place of go, as the project hands
// it in: the program, the descriptor of its end as the project read it from the run's environment, and the packages
// and tests the command can't carry. The library names no runner and reads no variable of its own for it, so a
// project that isn't handed one runs every go test on its own go.
type TestCommand struct {
	// Program is the runner's program, an absolute path to an executable file that answers to the word go-test.
	Program string
	// Descriptor is the descriptor of the command's end in the steward's process, as the project read it from the
	// variable the runner names it in: a number of 3 or more, since 0 to 2 are the steward's standard streams, and
	// open. The program is handed the end at that same number and inherits the run's environment, so the variable it
	// reads the end by names it there as it named it in the steward. The end itself is marked close-on-exec as the
	// step starts, so no other program the steward starts after it holds it: the code under test could ask the runner
	// on it otherwise.
	Descriptor string
	// Uncarried are the packages, or tests of a package, the command can't carry, each package once. Each runs on the
	// account's own go, as without the command, beside the command's runs, and its result is recorded by no runner.
	Uncarried []UncarriedTests
}

// UncarriedTests is what of one package a runner's go-test command can't carry: tests that read what only the
// project's environment holds, such as a variable the runner's go doesn't get, or what the runner's copy of the work
// lacks, such as the repository's git, which would skip green or fail red there. It names a whole package, or some of
// its top-level tests, on every platform or on one alone, as a ShardPin does.
//
// Tests named here run only in a sharded package (a ShardRow of the plan), since the runner carries no -skip: the
// package's listing is what names its other tests, and every shard's -run names its tests exactly, `^(A|B)$`, so a
// shard of tests the command can't carry runs on the account's own go and every other shard through the command. A
// shard dealt both, a named test the listing lacks, so a renamed test never moves onto the command unseen, and a
// listing that failed, which tells no test apart, each fail the package before any of its tests runs.
type UncarriedTests struct {
	// Package is the package's import path, as Plan.Packages names it.
	Package string
	// Platform is the operating system the entry holds on alone, as GOOS names it, for tests compiled only there; on
	// any other the command carries the package as if it were never named. Empty holds on every platform.
	Platform string
	// Tests are the top-level tests of Package the command can't carry, empty for every test of it.
	Tests []string
}

// uncarriedOn are the command's entries that hold on platform.
func (command *TestCommand) uncarriedOn(platform string) []UncarriedTests {
	holding := []UncarriedTests{}
	for _, uncarried := range command.Uncarried {
		if uncarried.Platform == "" || uncarried.Platform == platform {
			holding = append(holding, uncarried)
		}
	}
	return holding
}

// uncarriedPackages are the import paths whose every test the command can't carry on platform.
func (command *TestCommand) uncarriedPackages(platform string) []string {
	packages := []string{}
	for _, uncarried := range command.uncarriedOn(platform) {
		if len(uncarried.Tests) == 0 {
			packages = append(packages, uncarried.Package)
		}
	}
	return packages
}

// uncarriedTestsOf are the tests of importPath the command can't carry on platform, named one by one, and empty for a
// package it carries whole or can't carry at all. checkUncarried holds each package to one entry.
func (command *TestCommand) uncarriedTestsOf(importPath string, platform string) []string {
	for _, uncarried := range command.uncarriedOn(platform) {
		if uncarried.Package == importPath {
			return uncarried.Tests
		}
	}
	return []string{}
}

// checkTestCommand holds a plan handed a go-test command to what the command can carry, before any go test runs, and
// takes the command's end (takeCommandEnd): an error naming what the plan asks that the command can't carry, or a
// refusal for a program or an end that can't be used, or for a run whose tree under test isn't the work the runner
// copies.
func checkTestCommand(stepContext *steward.Context, plan Plan) error {
	command := plan.TestCommand
	switch {
	case plan.Directory != "":
		return fmt.Errorf("gotest: the plan's go tests run in %s, and a runner's go-test command runs go at the root "+
			"of its copy of the work", plan.Directory)
	case len(plan.Flags) > 0:
		return fmt.Errorf("gotest: the plan hands go test the flags %s, and a runner's go-test command carries "+
			"-race and -run alone", strings.Join(plan.Flags, " "))
	case plan.TestLogBound > 0:
		return errors.New("gotest: the plan bounds its test logs, and a runner's go-test command keeps no work " +
			"directory to read them from")
	}
	for _, pass := range plan.Passes {
		if pass.Skip != "" {
			return fmt.Errorf("gotest: the pass %q skips %s, and a runner's go-test command carries -race and -run "+
				"alone", pass.Name, pass.Skip)
		}
	}
	// A job's flags and variables are what make it the job, so one the command would run without them is refused
	// rather than run as another test, as the plan's own Flags are.
	for _, job := range plan.Jobs {
		switch {
		case job.Uncarried:
			// Its go tests run on the account's own go, which carries every flag and variable.
		case len(job.Flags) > 0:
			return fmt.Errorf("gotest: the test job %q hands go test the flags %s, and a runner's go-test command "+
				"carries -race and -run alone", job.Name, strings.Join(job.Flags, " "))
		case len(job.Variables) > 0:
			return fmt.Errorf("gotest: the test job %q sets %s for its go test, and a runner's go-test command runs "+
				"go in an environment of its own", job.Name, strings.Join(slices.Sorted(maps.Keys(job.Variables)), ", "))
		}
	}
	if uncarriedError := checkUncarried(plan); uncarriedError != nil {
		return uncarriedError
	}
	// Failing closed on purpose: the command tests a tree the runner lays from the job's work, and a steward built from
	// the base judges a candidate it lays in a tree of its own, so on such a run the command's tree is not the tree the
	// step judges, and refusing is the right failure.
	if stepContext.Inputs.BuiltFrom == steward.BuiltFromBase && stepContext.Inputs.Candidate != nil {
		return steward.Refuse("the tests are handed a runner's go-test command, which tests the runner's copy of " +
			"the job's work, and this steward, built from the base, judges a candidate it lays in a tree of its own, " +
			"so the command's verdicts would be another tree's")
	}
	if programError := commandProgramHeld(command.Program); programError != nil {
		return steward.Refuse(programError.Error() + ", so no test runs")
	}
	number, numberError := commandEndNumber(command.Descriptor)
	if numberError != nil {
		return steward.Refuse(numberError.Error() + ", so no test runs")
	}
	if takeError := takeCommandEnd(number); takeError != nil {
		return steward.Refuse(fmt.Sprintf("the go-test command's end, descriptor %d, can't be taken: %v, so no test "+
			"runs", number, takeError))
	}
	return nil
}

// checkUncarried holds what the plan's go-test command is told it can't carry to what can be told apart: each entry
// names a package, once, and no empty test. A package whose tests are named one by one is sharded, since only its
// listing names its other tests for the command, and no race token's own run, pass or test job selects its tests,
// since a pattern of the plan's can't be told apart from the tests the command can't carry.
func checkUncarried(plan Plan) error {
	seen := map[string]bool{}
	for _, uncarried := range plan.TestCommand.Uncarried {
		importPath := uncarried.Package
		switch {
		case importPath == "":
			return errors.New("gotest: a package the go-test command can't carry is an import path, and one is empty")
		case seen[importPath]:
			return fmt.Errorf("gotest: the go-test command is told twice what of %s it can't carry", importPath)
		case slices.Contains(uncarried.Tests, ""):
			return fmt.Errorf("gotest: the go-test command is told it can't carry an empty test of %s", importPath)
		}
		seen[importPath] = true
		if len(uncarried.Tests) == 0 {
			continue
		}
		tests := strings.Join(uncarried.Tests, ", ")
		if !slices.ContainsFunc(plan.Shards, func(row ShardRow) bool { return row.Package == importPath }) {
			return fmt.Errorf("gotest: the go-test command can't carry %s of %s, which has no shard row, and only a "+
				"sharded package's listing names its other tests for the command", tests, importPath)
		}
		for _, token := range plan.Races {
			if token.Package == importPath && token.Run != "" {
				return fmt.Errorf("gotest: the race token %s selects tests of %s by its own run, which can't be told "+
					"apart from %s, which the go-test command can't carry", token.String(), importPath, tests)
			}
		}
		for _, pass := range plan.Passes {
			if slices.Contains(pass.Packages, importPath) ||
				slices.ContainsFunc(pass.Tests, func(test NamedTest) bool { return test.Package == importPath }) {
				return fmt.Errorf("gotest: the pass %q runs tests of %s, which can't be told apart from %s, which the "+
					"go-test command can't carry", pass.Name, importPath, tests)
			}
		}
		for _, job := range plan.Jobs {
			if !job.Uncarried && slices.Contains(job.Packages, importPath) {
				return fmt.Errorf("gotest: the test job %q runs tests of %s, which can't be told apart from %s, which "+
					"the go-test command can't carry", job.Name, importPath, tests)
			}
		}
	}
	return nil
}

// commandProgramHeld is why program can't be run as the go-test command's program, nil when it can: it is an absolute
// path, and an executable file stands there.
func commandProgramHeld(program string) error {
	if !filepath.IsAbs(program) {
		return fmt.Errorf("the go-test command's program is %q, and it is named by an absolute path", program)
	}
	information, statError := os.Stat(program)
	switch {
	case statError != nil:
		return fmt.Errorf("the go-test command's program isn't at %s: %w", program, statError)
	case !information.Mode().IsRegular() || information.Mode().Perm()&0o111 == 0:
		return fmt.Errorf("the go-test command's program %s is no executable file but %s", program,
			information.Mode())
	}
	return nil
}

// commandEndNumber is the descriptor named, the go-test command's end as the project read it, as a number: one of 3
// or more, since 0 to 2 are the steward's standard streams, or why named isn't one, quoting it.
func commandEndNumber(named string) (int, error) {
	number, numberError := strconv.Atoi(strings.TrimSpace(named))
	if numberError != nil || number < 3 {
		return 0, fmt.Errorf("the go-test command's end is %q, and an end is a descriptor's number of 3 or more",
			named)
	}
	return number, nil
}

// throughCommand marks each go test of passes that runs through the go-test command, and parts one handed packages
// the command carries beside ones it can't, uncarried, into two: the carried ones through the command, then the rest
// on the account's own go, as one job's go tests run one after another. An invocation's arguments end with its
// packages, so each part keeps the arguments before them. A sharded job's go tests are made as it runs, and marked
// there (runShardedJob).
func throughCommand(passes [][]testJob, uncarried []string) [][]testJob {
	for _, pass := range passes {
		for jobIndex := range pass {
			job := &pass[jobIndex]
			parted := []testInvocation{}
			for _, invocation := range job.invocations {
				// An Uncarried test job's go tests run wholly on the account's own go.
				if invocation.job != nil && invocation.job.Uncarried {
					parted = append(parted, invocation)
					continue
				}
				before := invocation.arguments[:len(invocation.arguments)-len(invocation.packages)]
				carried, own := []string{}, []string{}
				for _, importPath := range invocation.packages {
					if slices.Contains(uncarried, importPath) {
						own = append(own, importPath)
					} else {
						carried = append(carried, importPath)
					}
				}
				for _, part := range []struct {
					packages []string
					through  bool
				}{{carried, true}, {own, false}} {
					if len(part.packages) == 0 {
						continue
					}
					partInvocation := invocation
					partInvocation.arguments = slices.Concat(before, part.packages)
					partInvocation.packages = part.packages
					partInvocation.throughCommand = part.through
					parted = append(parted, partInvocation)
				}
			}
			job.invocations = parted
		}
	}
	return passes
}

// uncarriedShards is which of a sharded package's shards, by index from 0, run on the account's own go since the
// go-test command can't carry their tests, uncarried, the package's tests named one by one: each shard runs wholly
// on one side, so the command, which carries no -skip, runs exactly its shards' tests. Beside them is why the package
// can't be dealt so, empty when it can: its listing failed, so no test is told apart, a named test isn't in it, or a
// shard was dealt tests of both sides. With no uncarried tests every shard is the command's.
func uncarriedShards(importPath string, listingFailed bool, listed []string, shards [][]string,
	uncarried []string,
) ([]bool, string) {
	own := make([]bool, len(shards))
	if len(uncarried) == 0 {
		return own, ""
	}
	tests := strings.Join(uncarried, ", ")
	if listingFailed {
		return own, fmt.Sprintf("the listing of %s failed, so its tests the go-test command can't carry, %s, can't "+
			"be told apart from the rest, and none of its tests runs", importPath, tests)
	}
	missing := []string{}
	for _, test := range uncarried {
		if !slices.Contains(listed, test) {
			missing = append(missing, test)
		}
	}
	if len(missing) > 0 {
		return own, fmt.Sprintf("the go-test command is told it can't carry %s of %s, whose listing holds no such "+
			"test, so none of its tests runs", strings.Join(missing, ", "), importPath)
	}
	for index, shard := range shards {
		mine, carried := []string{}, []string{}
		for _, test := range shard {
			if slices.Contains(uncarried, test) {
				mine = append(mine, test)
			} else {
				carried = append(carried, test)
			}
		}
		if len(mine) > 0 && len(carried) > 0 {
			return make([]bool, len(shards)), fmt.Sprintf("shard %d of %d of %s is dealt %s, which the go-test "+
				"command can't carry, beside %s, which it can, so none of its tests runs: a pin of the plan deals the "+
				"tests it can't carry a shard of their own", index+1, len(shards), importPath,
				strings.Join(mine, ", "), strings.Join(carried, ", "))
		}
		own[index] = len(mine) > 0
	}
	return own, ""
}

// commandArguments are the go-test command's arguments for invocation: the word, `-race` for a race run, its run
// joined to `-run=` when it selects tests, and its packages. The runner adds `-json` and its own flags.
func commandArguments(invocation *testInvocation) []string {
	arguments := []string{commandWord}
	if invocation.race {
		arguments = append(arguments, "-race")
	}
	if invocation.run != "" {
		arguments = append(arguments, "-run="+invocation.run)
	}
	return append(arguments, invocation.packages...)
}

// runThroughCommand runs invocation through the plan's go-test command, its standard output to stream, handed a copy
// of the command's end at the descriptor the project named it at (handCommandEnd), which is closed once it has run.
// It runs in the project's root, marked no UnderTest, since the runner tests its own copy of the work, and with none of
// the plan's variables, which the runner's go never reads, so the program reads the run's own environment, where the
// end is named.
func (runner *testsRunner) runThroughCommand(invocation *testInvocation, stream *invocationStream) (steward.ToolResult,
	error,
) {
	command := runner.plan.TestCommand
	// checkTestCommand read it already, and refused the step had it not been a number.
	number, numberError := commandEndNumber(command.Descriptor)
	if numberError != nil {
		return steward.ToolResult{}, steward.Refuse(numberError.Error())
	}
	end, handError := handCommandEnd(number)
	if handError != nil {
		return steward.ToolResult{}, steward.Refuse(fmt.Sprintf("the go-test command's end, descriptor %d, can't be "+
			"handed to its program: %v", number, handError))
	}
	// Ignored: the program holds its own copy, and this one is closed only so it isn't left open.
	defer func() { _ = end.Close() }()
	files := make([]*os.File, number-3+1)
	files[len(files)-1] = end
	return runner.stepContext.RunTool(steward.Tool{
		Name:           command.Program,
		Arguments:      commandArguments(invocation),
		StandardOutput: stream,
		Files:          files,
		Stop:           runner.stop,
	})
}

// commandRefusal is the go-test command's refusal its program said in output, its standard error, the first line
// commandRefusalPattern matches, empty when it said none.
func commandRefusal(output []byte) string {
	scanner := bufio.NewScanner(bytes.NewReader(output))
	scanner.Buffer(make([]byte, 0, 64*1024), outputLineBound)
	for scanner.Scan() {
		if line := strings.TrimSpace(scanner.Text()); commandRefusalPattern.MatchString(line) {
			return line
		}
	}
	return ""
}
