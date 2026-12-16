package steward_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/system-inc/steward-go/source/pool"
	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// poolRun is a pool of a test's own, on four cores, and every niceness its host was asked for.
type poolRun struct {
	host     pool.Host
	niceness *nicenessKept
}

// newPoolRun is a pool of the test's own, its directory made by the first run that takes a share of it.
func newPoolRun(t *testing.T) poolRun {
	t.Helper()
	niceness := &nicenessKept{}
	return poolRun{host: testPool(t, niceness), niceness: niceness}
}

// onDisk is the pool as a run with tokens tokens finds it.
func (run poolRun) onDisk(tokens int) *pool.Pool {
	return &pool.Pool{Directory: run.host.Directory, Tokens: tokens}
}

// commandTools is a ToolRunner that starts nothing: every program is found under /fake/bin, but those named missing,
// and running one does what does says, the commands it was handed kept.
type commandTools struct {
	missing []string
	does    func(cancel context.Context, command steward.ToolCommand) (steward.ToolExit, error)
	mutex   sync.Mutex
	ran     []steward.ToolCommand
}

func (fake *commandTools) runner() steward.ToolRunner {
	return steward.ToolRunner{
		Find: func(name string) (string, error) {
			if slices.Contains(fake.missing, name) {
				return "", &exec.Error{Name: name, Err: exec.ErrNotFound}
			}
			return "/fake/bin/" + name, nil
		},
		Run: func(cancel context.Context, command steward.ToolCommand) (steward.ToolExit, error) {
			fake.mutex.Lock()
			fake.ran = append(fake.ran, command)
			fake.mutex.Unlock()
			if fake.does == nil {
				return steward.ToolExit{}, nil
			}
			return fake.does(cancel, command)
		},
	}
}

func (fake *commandTools) commands() []steward.ToolCommand {
	fake.mutex.Lock()
	defer fake.mutex.Unlock()
	return slices.Clone(fake.ran)
}

// runOnPool runs `steward run` with arguments after its word and variables, its commands run by tools, on the pool
// host gives.
func runOnPool(t *testing.T, arguments []string, variables map[string]string, tools steward.ToolRunner, host pool.Host, deadline *testDeadline) ran {
	t.Helper()
	if variables == nil {
		variables = map[string]string{}
	}
	directory := t.TempDir()
	var stdout, stderr bytes.Buffer
	exit := steward.Run(steward.Project{Name: "example"}, append([]string{"run"}, arguments...), steward.Environment{
		StandardOutput:   &stdout,
		StandardError:    &stderr,
		Variables:        variables,
		WorkingDirectory: directory,
		Now:              fakeClock(),
		Tools:            tools,
		Pool:             host,
		Deadline:         deadlineOf(deadline),
	})
	return ran{exit: exit, stdout: stdout.String(), stderr: stderr.String(), directory: directory}
}

// freeOf are how many of a pool's tokens are free now.
func freeOf(t *testing.T, onDisk *pool.Pool) int {
	t.Helper()
	look, failure := onDisk.Look()
	if failure != nil {
		t.Fatal(failure)
	}
	return look.Free
}

// TestRunPassesTheCommandThrough runs the command from the working directory in a share of the pool, its output and
// exit code passed through untouched, its variables the steward's with the held mark and the cores beside them, at
// its rung's niceness, and writes no report, giving every token back as it ends.
func TestRunPassesTheCommandThrough(t *testing.T) {
	t.Parallel()
	shared := newPoolRun(t)
	freeWhileRunning := -1
	fake := &commandTools{does: func(_ context.Context, command steward.ToolCommand) (steward.ToolExit, error) {
		freeWhileRunning = freeOf(t, shared.onDisk(1))
		fmt.Fprint(command.StandardOutput, "the command said this\n")
		fmt.Fprint(command.StandardError, "and warned this\n")
		return steward.ToolExit{Code: 3}, nil
	}}
	result := runOnPool(t, []string{"--", "node", "-e", "process.exit(3)"}, map[string]string{"KEPT": "yes"}, fake.runner(), shared.host, nil)
	expectExit(t, result, 3)
	if result.stdout != "the command said this\n" || result.stderr != "and warned this\n" {
		t.Errorf("the command's output wasn't passed through as it was:\nstdout %q\nstderr %q", result.stdout, result.stderr)
	}
	commands := fake.commands()
	if len(commands) != 1 {
		t.Fatalf("ran %d commands", len(commands))
	}
	command := commands[0]
	if command.Path != "/fake/bin/node" || !slices.Equal(command.Arguments, []string{"-e", "process.exit(3)"}) || command.Directory != result.directory {
		t.Errorf("ran %s %v in %s", command.Path, command.Arguments, command.Directory)
	}
	if want := []string{"KEPT=yes", "STEWARD_POOL_CORES=4", "STEWARD_POOL_TOKEN_HELD=Held"}; !slices.Equal(command.Variables, want) {
		t.Errorf("the command ran with %v, want %v", command.Variables, want)
	}
	if read, failure := readAll(command); failure != nil || read != "" {
		t.Errorf("the command was handed standard input %q, %v", read, failure)
	}
	if freeWhileRunning != 0 || freeOf(t, shared.onDisk(1)) != 1 {
		t.Errorf("%d tokens were free while it ran and %d after, want none and every one", freeWhileRunning, freeOf(t, shared.onDisk(1)))
	}
	if got := shared.niceness.list(); !slices.Equal(got, []int{10}) {
		t.Errorf("its niceness was asked for as %v, want [10]", got)
	}
}

// readAll reads what a command was handed on its standard input.
func readAll(command steward.ToolCommand) (string, error) {
	var read bytes.Buffer
	_, failure := read.ReadFrom(command.StandardInput)
	return read.String(), failure
}

// TestRunTakesItsRung takes its rung from --priority, read without regard to case, over STEWARD_PRIORITY, read as
// spelled, then Should, and runs at that rung's niceness.
func TestRunTakesItsRung(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name      string
		arguments []string
		variable  string
		niceness  int
	}{
		{name: "Neither", niceness: 10},
		{name: "TheVariable", variable: "Must", niceness: 0},
		{name: "SortReadsAsShould", variable: "Sort", niceness: 10},
		{name: "TheFlagOverTheVariable", arguments: []string{"--priority", "Want"}, variable: "Must", niceness: 15},
		{name: "TheFlagInAnyCase", arguments: []string{"--priority=now"}, niceness: 0},
		{name: "AnIdeaOnAnIdlePool", arguments: []string{"--priority", "Idea"}, niceness: 19},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			shared := newPoolRun(t)
			variables := map[string]string{}
			if row.variable != "" {
				variables[pool.VariablePriority] = row.variable
			}
			fake := &commandTools{}
			result := runOnPool(t, append(row.arguments, "--", "true"), variables, fake.runner(), shared.host, nil)
			expectExit(t, result, 0)
			if got := shared.niceness.list(); !slices.Equal(got, []int{row.niceness}) {
				t.Errorf("its niceness was asked for as %v, want [%d]", got, row.niceness)
			}
		})
	}
}

// TestRunRefusesWhatItCantRead refuses its own arguments and variables it can't read, exit 2 before anything starts:
// no pool is made, no niceness asked for, no command run.
func TestRunRefusesWhatItCantRead(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name      string
		arguments []string
		variables map[string]string
		says      string
	}{
		{name: "AnUnknownRung", arguments: []string{"--priority", "Gate", "--", "true"}, says: `--priority is "Gate"`},
		{name: "NothingAfterTheDashes", arguments: []string{"--"}, says: "needs a command after --"},
		{name: "NoCommand", arguments: []string{}, says: "needs a command after --"},
		{name: "AReport", arguments: []string{"--report", "Log", "--", "true"}, says: "takes no --report"},
		{name: "ADeadlineThatDoesntRead", arguments: []string{"--deadline", "5", "--", "true"}, says: `--deadline is "5"`},
		{name: "AFlagItDoesntTake", arguments: []string{"--quick", "--", "true"}, says: `doesn't take the argument "--quick"`},
		{name: "ACommandBeforeTheDashes", arguments: []string{"true"}, says: `doesn't take the argument "true"`},
		{name: "AFlagGivenTwice", arguments: []string{"--alone", "--alone", "--", "true"}, says: "--alone was given twice"},
		{name: "ASwitchGivenAValue", arguments: []string{"--alone=yes", "--", "true"}, says: "--alone takes no value"},
		{name: "AFlagGivenNoValue", arguments: []string{"--priority", "--", "true"}, says: "--priority needs a value"},
		{name: "APriorityVariableOffTheLadderBesideTheFlag", arguments: []string{"--priority", "Now", "--", "true"}, variables: map[string]string{pool.VariablePriority: "now"}, says: `STEWARD_PRIORITY is "now"`},
		{name: "NoTokens", arguments: []string{"--", "true"}, variables: map[string]string{pool.VariableTokens: "0"}, says: `STEWARD_POOL_TOKENS is "0"`},
		{name: "ADirectoryThatIsNoAbsolutePath", arguments: []string{"--", "true"}, variables: map[string]string{pool.VariableDirectory: "pool"}, says: `STEWARD_POOL_DIRECTORY is "pool"`},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			shared := newPoolRun(t)
			fake := &commandTools{}
			result := runOnPool(t, row.arguments, row.variables, fake.runner(), shared.host, nil)
			expectExit(t, result, 2)
			if !strings.HasPrefix(result.stderr, "steward run: refused: ") || !strings.Contains(result.stderr, row.says) {
				t.Errorf("it said %q, want a refusal saying %q", result.stderr, row.says)
			}
			if result.stdout != "" || len(fake.commands()) != 0 || len(shared.niceness.list()) != 0 {
				t.Errorf("a refusal said %q, ran %v and asked for niceness %v", result.stdout, fake.commands(), shared.niceness.list())
			}
			if _, failure := os.Stat(shared.host.Directory); !os.IsNotExist(failure) {
				t.Errorf("a refusal made the pool: %v", failure)
			}
		})
	}
}

// TestRunHelp says what run takes with --help, needing no command, and runs nothing; general help names it among the
// standard commands.
func TestRunHelp(t *testing.T) {
	t.Parallel()
	shared := newPoolRun(t)
	fake := &commandTools{}
	result := runOnPool(t, []string{"--help"}, nil, fake.runner(), shared.host, nil)
	expectExit(t, result, 0)
	for _, want := range []string{"--priority <priority>", "--alone", "--deadline <duration>", "--help"} {
		if !strings.Contains(result.stdout, want) {
			t.Errorf("run --help lacks %q:\n%s", want, result.stdout)
		}
	}
	if len(fake.commands()) != 0 {
		t.Errorf("run --help ran %v", fake.commands())
	}
	general := runCommand(t, steward.Project{Name: "example"}, setup{arguments: []string{"--help"}})
	if !strings.Contains(general.stdout, "The standard command that judges nothing:\n  run ") {
		t.Errorf("--help doesn't name run:\n%s", general.stdout)
	}
}

// TestRunInsideAShareTakesNothing runs inside its parent's share when the held mark is set: no token, no line, no pool
// made and its niceness left as it is, the command still marked held. A parent's share that names no cores is run as
// wide as the processors the steward is given, which the command is handed and the run says on standard error.
func TestRunInsideAShareTakesNothing(t *testing.T) {
	t.Parallel()
	shared := newPoolRun(t)
	fake := &commandTools{}
	result := runOnPool(t, []string{"--priority", "Idea", "--alone", "--", "make"}, map[string]string{pool.VariableTokenHeld: pool.TokenHeldValue}, fake.runner(), shared.host, nil)
	expectExit(t, result, 0)
	if commands := fake.commands(); len(commands) != 1 || !slices.Equal(commands[0].Variables, []string{"STEWARD_POOL_CORES=4", "STEWARD_POOL_TOKEN_HELD=Held"}) {
		t.Errorf("ran %v", commands)
	}
	if want := "steward run: runs inside a share another run holds, which names no cores (STEWARD_POOL_CORES is unset), so as wide as the 4 processors it is given\n"; result.stderr != want {
		t.Errorf("it said %q, want %q", result.stderr, want)
	}
	if _, failure := os.Stat(shared.host.Directory); !os.IsNotExist(failure) {
		t.Errorf("a run inside a share made the pool: %v", failure)
	}
	if got := shared.niceness.list(); len(got) != 0 {
		t.Errorf("a run inside a share asked for niceness %v", got)
	}
}

// TestRunGivesGoItsWidth hands a go that builds or tests its share's width: `GOMAXPROCS` and -p from the cores, -p on
// the command's own line after its subcommand, and never in `GOFLAGS`. Inside a parent's share it takes the width from
// the cores the parent's share is worth, or from the processors the steward is given when the parent names none, and
// one whose cores are set but don't read is run as given, saying nothing of its width. A go that builds nothing is run
// as given. A run holding every token, alone or
// on a pool of one token, shares the machine with nothing, so its go takes neither and runs as it would unheld.
func TestRunGivesGoItsWidth(t *testing.T) {
	t.Parallel()
	// Two tokens on four cores, so a run that borrows none holds one, worth two cores: -p 2 on one thread.
	twoTokens := map[string]string{pool.VariableTokens: "2"}
	rows := []struct {
		name      string
		flags     []string
		command   []string
		variables map[string]string
		arguments []string
		// threads is the `GOMAXPROCS` the go runs with, empty when it runs with none.
		threads string
		// says is what the run says on standard error, nothing but its width.
		says string
	}{
		{name: "OwnShare", command: []string{"go", "test", "./..."}, variables: twoTokens, arguments: []string{"test", "-p=2", "./..."}, threads: "GOMAXPROCS=1"},
		{name: "ByItsPath", command: []string{"/usr/local/go/bin/go", "-C", "module", "build", "./..."}, variables: twoTokens, arguments: []string{"-C", "module", "build", "-p=2", "./..."}, threads: "GOMAXPROCS=1"},
		{name: "InsideAParentsShare", command: []string{"go", "vet", "-p=1", "./..."}, variables: map[string]string{pool.VariableTokenHeld: pool.TokenHeldValue, pool.VariableCores: "16"}, arguments: []string{"vet", "-p=4", "-p=1", "./..."}, threads: "GOMAXPROCS=4"},
		{name: "InsideAShareThatNamesNoCores", command: []string{"go", "vet", "./..."}, variables: map[string]string{pool.VariableTokenHeld: pool.TokenHeldValue}, arguments: []string{"vet", "-p=2", "./..."}, threads: "GOMAXPROCS=2", says: "steward run: runs inside a share another run holds, which names no cores (STEWARD_POOL_CORES is unset), so as wide as the 4 processors it is given\n"},
		{name: "InsideAShareWhoseCoresAreNone", command: []string{"go", "vet", "./..."}, variables: map[string]string{pool.VariableTokenHeld: pool.TokenHeldValue, pool.VariableCores: "0"}, arguments: []string{"vet", "./..."}},
		{name: "InsideAShareWhoseCoresDontRead", command: []string{"go", "vet", "./..."}, variables: map[string]string{pool.VariableTokenHeld: pool.TokenHeldValue, pool.VariableCores: "abc"}, arguments: []string{"vet", "./..."}},
		{name: "NothingBuilt", command: []string{"go", "env", "GOOS"}, variables: twoTokens, arguments: []string{"env", "GOOS"}, threads: "GOMAXPROCS=1"},
		{name: "Alone", flags: []string{"--alone"}, command: []string{"go", "test", "./..."}, variables: twoTokens, arguments: []string{"test", "./..."}},
		{name: "ThePoolsOneToken", command: []string{"go", "test", "./..."}, arguments: []string{"test", "./..."}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			shared := newPoolRun(t)
			fake := &commandTools{}
			arguments := append(append(slices.Clone(row.flags), "--"), row.command...)
			result := runOnPool(t, arguments, row.variables, fake.runner(), shared.host, nil)
			expectExit(t, result, 0)
			commands := fake.commands()
			if len(commands) != 1 || !slices.Equal(commands[0].Arguments, row.arguments) {
				t.Fatalf("ran %+v, want the arguments %v", commands, row.arguments)
			}
			if result.stderr != row.says {
				t.Errorf("it said %q, want %q", result.stderr, row.says)
			}
			threads := slices.IndexFunc(commands[0].Variables, func(variable string) bool { return strings.HasPrefix(variable, "GOMAXPROCS=") })
			switch {
			case row.threads == "" && threads >= 0:
				t.Errorf("ran with %s, want no GOMAXPROCS", commands[0].Variables[threads])
			case row.threads != "" && !slices.Contains(commands[0].Variables, row.threads):
				t.Errorf("ran with %v, want %s", commands[0].Variables, row.threads)
			}
		})
	}
}

// TestRunAnswers answers the command's own exit code where it gave one, and otherwise as a shell answers: 127 for a
// command that is no program on the path, 126 for one that can't be started, 128 plus the signal's number for one a
// signal stopped, and 124 for one its deadline stopped, the deadline stopping it through its own start's handle.
func TestRunAnswers(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name      string
		arguments []string
		tools     *commandTools
		passes    bool
		exit      int
		says      string
	}{
		{name: "NoProgram", arguments: []string{"--", "missing"}, tools: &commandTools{missing: []string{"missing"}}, exit: 127, says: `"missing" is no program on the path`},
		{name: "CantStart", arguments: []string{"--", "broken"}, tools: &commandTools{does: func(context.Context, steward.ToolCommand) (steward.ToolExit, error) {
			return steward.ToolExit{Code: -1}, errors.New("exec format error")
		}}, exit: 126, says: `"broken" can't be started: exec format error`},
		{name: "StoppedBySignal", arguments: []string{"--", "stopped"}, tools: &commandTools{does: func(context.Context, steward.ToolCommand) (steward.ToolExit, error) {
			return steward.ToolExit{Code: -1, Signal: 15}, nil
		}}, exit: 143},
		{name: "TheDeadline", arguments: []string{"--deadline", "90s", "--", "sleep", "600"}, tools: &commandTools{does: func(cancel context.Context, _ steward.ToolCommand) (steward.ToolExit, error) {
			timer := time.NewTimer(poolWaitLongest)
			defer timer.Stop()
			select {
			case <-cancel.Done():
				return steward.ToolExit{Code: -1, Signal: 9}, nil
			case <-timer.C:
				return steward.ToolExit{Code: -1}, fmt.Errorf("the command waited %s for its deadline to pass, and it never did", poolWaitLongest)
			}
		}}, passes: true, exit: 124, says: "the deadline of 1m30s passed, so the command was stopped"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			deadline := &testDeadline{}
			if row.passes {
				// Passes the deadline once the run starts it, and stops looking as the case ends, started or not.
				go func() {
					for deadline.pass() == 0 && t.Context().Err() == nil {
						time.Sleep(time.Millisecond)
					}
				}()
			}
			result := runOnPool(t, row.arguments, nil, row.tools.runner(), newPoolRun(t).host, deadline)
			expectExit(t, result, row.exit)
			if !strings.Contains(result.stderr, row.says) {
				t.Errorf("it said %q, want %q", result.stderr, row.says)
			}
		})
	}
}

// TestRunRunsRealPrograms runs real programs as the steward's own runner starts them, each the test's own, in a pool of
// its own: their exit codes and output pass through, a program that stops itself with a signal answers as a shell
// does, a file that can't be run answers 126, and a deadline stops the program the run started, by its own handle.
func TestRunRunsRealPrograms(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the machine's pool holds on a Unix system alone")
	}
	tools := steward.FromProcess().Tools
	notExecutable := filepath.Join(t.TempDir(), "not-executable")
	if failure := os.WriteFile(notExecutable, []byte("#!/bin/sh\nexit 0\n"), 0o644); failure != nil {
		t.Fatal(failure)
	}
	rows := []struct {
		name      string
		arguments []string
		passes    bool
		exit      int
		stdout    string
		stderr    string
	}{
		{name: "ItsOwnCode", arguments: []string{"--", "/bin/sh", "-c", "echo out; echo err >&2; exit 7"}, exit: 7, stdout: "out\n", stderr: "err\n"},
		{name: "NoStandardInput", arguments: []string{"--", "/bin/sh", "-c", "cat; echo read"}, exit: 0, stdout: "read\n"},
		{name: "StoppedBySignal", arguments: []string{"--", "/bin/sh", "-c", "kill -TERM $$"}, exit: 143},
		{name: "NoProgram", arguments: []string{"--", filepath.Join(t.TempDir(), "missing")}, exit: 127},
		{name: "CantBeRun", arguments: []string{"--", notExecutable}, exit: 126},
		// The program sleeps poolWaitLongest at most, so a deadline that never stops it fails the case, exit 0, in seconds.
		{name: "TheDeadline", arguments: []string{"--deadline", "1s", "--", "/bin/sleep", strconv.Itoa(int(poolWaitLongest / time.Second))}, passes: true, exit: 124},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			deadline := &testDeadline{}
			if row.passes {
				// Passes the deadline once the run starts it, and stops looking as the case ends, started or not.
				go func() {
					for deadline.pass() == 0 && t.Context().Err() == nil {
						time.Sleep(time.Millisecond)
					}
				}()
			}
			result := runOnPool(t, row.arguments, nil, tools, newPoolRun(t).host, deadline)
			expectExit(t, result, row.exit)
			if row.stdout != "" && result.stdout != row.stdout || row.stderr != "" && result.stderr != row.stderr {
				t.Errorf("stdout %q and stderr %q, want %q and %q", result.stdout, result.stderr, row.stdout, row.stderr)
			}
		})
	}
}

// TestRunHandsTheCommandItsOwnFiles hands the command the steward's own standard output and standard error when they
// are files, so the command writes there itself and a check for a terminal is answered truly, and reads a writer that
// is no file, as a test's buffer, through a pipe.
func TestRunHandsTheCommandItsOwnFiles(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the machine's pool holds on a Unix system alone")
	}
	// Each stream says whether it is a pipe, read as /dev/fd names it.
	says := `for descriptor in 1 2; do if [ -p /dev/fd/$descriptor ]; then echo "$descriptor pipe" >&$descriptor; else echo "$descriptor file" >&$descriptor; fi; done`
	files := t.TempDir()
	standardOutput, failure := os.Create(filepath.Join(files, "standard-output"))
	if failure != nil {
		t.Fatal(failure)
	}
	defer standardOutput.Close()
	standardError, failure := os.Create(filepath.Join(files, "standard-error"))
	if failure != nil {
		t.Fatal(failure)
	}
	defer standardError.Close()
	exit := steward.Run(steward.Project{Name: "example"}, []string{"run", "--", "/bin/sh", "-c", says}, steward.Environment{
		StandardOutput:   standardOutput,
		StandardError:    standardError,
		Variables:        map[string]string{},
		WorkingDirectory: t.TempDir(),
		Now:              fakeClock(),
		Tools:            steward.FromProcess().Tools,
		Pool:             newPoolRun(t).host,
	})
	if exit != 0 {
		t.Fatalf("exit %d", exit)
	}
	for path, want := range map[string]string{standardOutput.Name(): "1 file\n", standardError.Name(): "2 file\n"} {
		if written, failure := os.ReadFile(path); failure != nil || string(written) != want {
			t.Errorf("%s holds %q, %v, want %q", filepath.Base(path), written, failure, want)
		}
	}
	piped := runOnPool(t, []string{"--", "/bin/sh", "-c", says}, nil, steward.FromProcess().Tools, newPoolRun(t).host, nil)
	expectExit(t, piped, 0)
	if piped.stdout != "1 pipe\n" || piped.stderr != "2 pipe\n" {
		t.Errorf("buffers were handed stdout %q and stderr %q, want each through a pipe", piped.stdout, piped.stderr)
	}
}

// measuringProject measures with one step, which tells seen how many of onDisk's tokens were free, the held mark and
// the cores it ran with, and the go it ran.
func measuringProject(onDisk *pool.Pool, seen chan<- string) steward.Project {
	return steward.Project{
		Name:   "example",
		Inputs: []string{pool.VariableTokenHeld, pool.VariableCores},
		Measure: &steward.Command{Steps: []steward.Step{{Name: "Speed", Phase: report.PhaseMeasure, Run: func(stepContext *steward.Context) error {
			look, failure := onDisk.Look()
			if failure != nil {
				return failure
			}
			mark, _ := stepContext.Variable(pool.VariableTokenHeld)
			cores, _ := stepContext.Variable(pool.VariableCores)
			seen <- fmt.Sprintf("free %d, %s, cores %s", look.Free, mark, cores)
			_, failure = stepContext.RunTool(steward.Tool{Name: "go", Arguments: []string{"test", "-bench", "."}})
			return failure
		}}}},
	}
}

// TestMeasureHoldsThePoolAlone holds every token of the pool while its steps run, at STEWARD_PRIORITY's rung, each step
// inside the share, its go with no -p or `GOMAXPROCS`, since it shares the machine with nothing, and gives the tokens
// back as it ends.
func TestMeasureHoldsThePoolAlone(t *testing.T) {
	t.Parallel()
	shared := newPoolRun(t)
	seen := make(chan string, 1)
	fake := &commandTools{}
	result := runCommandWith(t, measuringProject(shared.onDisk(2), seen), []string{"measure"}, map[string]string{pool.VariableTokens: "2", pool.VariablePriority: "Want"}, fake.runner(), shared.host)
	expectExit(t, result, 0)
	// The run has ended, so the step told seen before then or never ran.
	select {
	case got := <-seen:
		if got != "free 0, Held, cores 4" {
			t.Errorf("the step saw %s, want free 0, Held, cores 4", got)
		}
	default:
		t.Errorf("the step never ran; the run said:\n%s", result.stderr)
	}
	commands := fake.commands()
	if len(commands) != 1 || !slices.Equal(commands[0].Arguments, []string{"test", "-bench", "."}) ||
		slices.ContainsFunc(commands[0].Variables, func(variable string) bool { return strings.HasPrefix(variable, "GOMAXPROCS=") }) {
		t.Errorf("the step ran %+v, want go test -bench . with no -p or GOMAXPROCS", commands)
	}
	if got := shared.niceness.list(); !slices.Equal(got, []int{15}) {
		t.Errorf("its niceness was asked for as %v, want [15]", got)
	}
	if free := freeOf(t, shared.onDisk(2)); free != 2 {
		t.Errorf("%d tokens are free once it ended, want 2", free)
	}
}

// TestMeasureIsRefusedOrHeldBeforeAnyStep refuses a measure started inside a share another run holds, or whose rung or
// pool doesn't read, exit 2, and holds one with no pool to wait in, 75, each before any step, its report saying why.
func TestMeasureIsRefusedOrHeldBeforeAnyStep(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name      string
		variables map[string]string
		noPool    bool
		exit      int
		says      string
	}{
		{name: "InsideAShare", variables: map[string]string{pool.VariableTokenHeld: pool.TokenHeldValue}, exit: 2, says: "measure runs alone on the machine's pool"},
		{name: "APriorityOffTheLadder", variables: map[string]string{pool.VariablePriority: "Gate"}, exit: 2, says: `STEWARD_PRIORITY is "Gate"`},
		{name: "APoolOfNoTokens", variables: map[string]string{pool.VariableTokens: "none"}, exit: 2, says: `STEWARD_POOL_TOKENS is "none"`},
		{name: "NoPool", noPool: true, exit: 75, says: "this steward has no pool to wait in here"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			shared := newPoolRun(t)
			host := shared.host
			if row.noPool {
				host = pool.Host{}
			}
			seen := make(chan string, 1)
			result := runCommandWith(t, measuringProject(shared.onDisk(1), seen), []string{"measure"}, row.variables, (&commandTools{}).runner(), host)
			expectExit(t, result, row.exit)
			if !strings.Contains(result.stderr, row.says) {
				t.Errorf("it said %q, want %q", result.stderr, row.says)
			}
			outcome := map[int]string{2: "End Refused", 75: "End NotNow"}[row.exit]
			expectReport(t, readLog(t, result), "Begin Measure", outcome)
			if len(seen) != 0 {
				t.Error("a step ran")
			}
		})
	}
}

// runCommandWith runs a project through Run with arguments, variables, tools and a pool host of the test's choosing.
func runCommandWith(t *testing.T, project steward.Project, arguments []string, variables map[string]string, tools steward.ToolRunner, host pool.Host) ran {
	t.Helper()
	if variables == nil {
		variables = map[string]string{}
	}
	directory := t.TempDir()
	var stdout, stderr bytes.Buffer
	exit := steward.Run(project, arguments, steward.Environment{
		StandardOutput:   &stdout,
		StandardError:    &stderr,
		Variables:        variables,
		WorkingDirectory: directory,
		Now:              fakeClock(),
		Tools:            tools,
		Pool:             host,
	})
	return ran{exit: exit, stdout: stdout.String(), stderr: stderr.String(), directory: directory}
}
