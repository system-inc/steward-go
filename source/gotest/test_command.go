package gotest

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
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
// whose tests the command can't carry. The library names no runner and reads no variable of its own for it, so a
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
	// Uncarried are the import paths whose tests the command can't carry: a test that reads what only the project's
	// environment holds, such as a variable the runner's go doesn't get, or what the runner's copy of the work lacks,
	// such as the repository's git, which would skip green or fail red there. Each runs on the account's own go, as
	// without the command, beside the command's runs, and its result is recorded by no runner.
	Uncarried []string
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
	case slices.Contains(command.Uncarried, ""):
		return errors.New("gotest: a package the go-test command can't carry is an import path, and one is empty")
	}
	for _, pass := range plan.Passes {
		if pass.Skip != "" {
			return fmt.Errorf("gotest: the pass %q skips %s, and a runner's go-test command carries -race and -run "+
				"alone", pass.Name, pass.Skip)
		}
	}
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
