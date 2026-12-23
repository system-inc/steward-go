package steward_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// fakeTools is a ToolRunner that starts nothing: every program it is asked for is found under /fake/bin, except
// those named missing, and running one does what the test says, noting each command it was handed.
type fakeTools struct {
	missing []string
	does    func(cancel context.Context, command steward.ToolCommand) (steward.ToolExit, error)
	mutex   sync.Mutex
	ran     []steward.ToolCommand
}

func (fake *fakeTools) runner() steward.ToolRunner {
	return steward.ToolRunner{
		Find: func(name string) (string, error) {
			if slices.Contains(fake.missing, name) {
				return "", errors.New("not found")
			}
			return "/fake/bin/" + name, nil
		},
		Run: func(cancel context.Context, command steward.ToolCommand) (steward.ToolExit, error) {
			fake.mutex.Lock()
			fake.ran = append(fake.ran, command)
			fake.mutex.Unlock()
			return fake.does(cancel, command)
		},
	}
}

func (fake *fakeTools) commands() []steward.ToolCommand {
	fake.mutex.Lock()
	defer fake.mutex.Unlock()
	return slices.Clone(fake.ran)
}

// toolProject holds verify with one step that runs tool and hands what it answered to seen.
func toolProject(tool steward.Tool, seen chan<- steward.ToolResult) steward.Project {
	return verifyProject(step(&journal{}, "Vet", report.PhaseCheck, func(stepContext *steward.Context) error {
		result, failure := stepContext.RunTool(tool)
		seen <- result
		return failure
	}))
}

// TestRunToolRefusesWithoutARunner refuses a step that runs a tool when the Environment was handed no runner,
// as every test's is, so no test can start a real program by accident.
func TestRunToolRefusesWithoutARunner(t *testing.T) {
	t.Parallel()
	seen := make(chan steward.ToolResult, 1)
	result := runCommand(t, toolProject(steward.Tool{Name: "go", Arguments: []string{"vet", "./..."}}, seen), setup{arguments: []string{"verify"}})
	expectExit(t, result, 2)
	expectReport(t, readLog(t, result), "Begin Verify", "Started Vet", "Ended Vet Skipped", "End Refused")
	if !strings.Contains(result.stderr, "no way to run outside tools, so it can't run go") {
		t.Errorf("standard error doesn't say why:\n%s", result.stderr)
	}
}

// TestRunToolHoldsAToolNotOnThePath holds the run NotNow, naming the tool, rather than refusing or failing it, since
// a tool the box lacks is the box's gap and another box may hold it.
func TestRunToolHoldsAToolNotOnThePath(t *testing.T) {
	t.Parallel()
	fake := &fakeTools{missing: []string{"gofmt"}, does: func(context.Context, steward.ToolCommand) (steward.ToolExit, error) { return steward.ToolExit{}, nil }}
	seen := make(chan steward.ToolResult, 1)
	result := runCommand(t, toolProject(steward.Tool{Name: "gofmt", Arguments: []string{"-l", "."}}, seen), setup{arguments: []string{"verify"}, tools: fake.runner()})
	expectExit(t, result, 75)
	expectReport(t, readLog(t, result), "Begin Verify", "Started Vet", "Ended Vet Skipped", "End NotNow")
	if !strings.Contains(result.stderr, "gofmt isn't on the path, and this steward needs it: the box's gap") {
		t.Errorf("standard error doesn't name the tool:\n%s", result.stderr)
	}
	if len(fake.commands()) != 0 {
		t.Errorf("ran %v", fake.commands())
	}
}

// TestRunTool runs the tool found on the path in its directory under the root, hands a step that takes standard
// output the tool's words as written, keeps standard error with the root taken out, passes it on to the step's
// standard error, and answers a failing exit as a result rather than an error.
func TestRunTool(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	fake := &fakeTools{does: func(_ context.Context, command steward.ToolCommand) (steward.ToolExit, error) {
		fmt.Fprintf(command.StandardOutput, "listed %s/a.go\n", command.Directory)
		fmt.Fprintf(command.StandardError, "%s/a.go:3: a value is never read\nand the end, unended", command.Directory)
		return steward.ToolExit{Code: 1}, nil
	}}
	var standardOutput bytes.Buffer
	seen := make(chan steward.ToolResult, 1)
	tool := steward.Tool{Name: "go", Arguments: []string{"vet", "./..."}, Directory: "go/steward", StandardOutput: &standardOutput}
	result := runCommand(t, toolProject(tool, seen), setup{arguments: []string{"verify"}, directory: directory, tools: fake.runner()})
	expectExit(t, result, 0)
	ran := answered(t, seen, result)

	commands := fake.commands()
	if len(commands) != 1 || commands[0].Path != "/fake/bin/go" || !slices.Equal(commands[0].Arguments, []string{"vet", "./..."}) ||
		commands[0].Directory != filepath.Join(directory, "go", "steward") {
		t.Fatalf("ran %+v", commands)
	}
	if want := "listed " + filepath.Join(directory, "go", "steward") + "/a.go\n"; standardOutput.String() != want {
		t.Errorf("standard output taken is %q, want %q as the tool wrote it", standardOutput.String(), want)
	}
	if want := "go/steward/a.go:3: a value is never read\nand the end, unended"; string(ran.Output) != want {
		t.Errorf("output kept is %q, want %q", ran.Output, want)
	}
	if !ran.Failed() || ran.ExitCode != 1 || ran.OutputCut != 0 {
		t.Errorf("result %+v", ran)
	}
	if lines := ran.Lines(); !slices.Equal(lines, []string{"go/steward/a.go:3: a value is never read", "and the end, unended"}) {
		t.Errorf("lines %q", lines)
	}
	if !strings.Contains(result.stderr, "go/steward/a.go:3: a value is never read\n") || strings.Contains(result.stderr, directory) {
		t.Errorf("standard error doesn't hold the tool's words with the root taken out:\n%s", result.stderr)
	}
}

// TestRunToolKeepsBothStreams keeps standard output beside standard error when the step doesn't take it, in the
// order the tool wrote them.
func TestRunToolKeepsBothStreams(t *testing.T) {
	t.Parallel()
	fake := &fakeTools{does: func(_ context.Context, command steward.ToolCommand) (steward.ToolExit, error) {
		fmt.Fprint(command.StandardOutput, "first\n")
		fmt.Fprint(command.StandardError, "second\n")
		fmt.Fprint(command.StandardOutput, "third\n")
		return steward.ToolExit{}, nil
	}}
	seen := make(chan steward.ToolResult, 1)
	result := runCommand(t, toolProject(steward.Tool{Name: "go", Arguments: []string{"run", "."}}, seen), setup{arguments: []string{"verify"}, tools: fake.runner()})
	expectExit(t, result, 0)
	ran := answered(t, seen, result)
	if string(ran.Output) != "first\nsecond\nthird\n" || ran.Failed() {
		t.Errorf("result %+v, output %q", ran, ran.Output)
	}
	if commands := fake.commands(); len(commands) != 1 || commands[0].Directory != result.directory {
		t.Errorf("with no directory named the tool ran in %+v, want the root", commands)
	}
}

// TestRunToolKeepsTheEndOfItsOutput keeps the last ToolOutputKept bytes of a tool that talks past them, and its
// lines as a Failure holds them: the last 30, the first saying how many came before, each bounded.
func TestRunToolKeepsTheEndOfItsOutput(t *testing.T) {
	t.Parallel()
	const lineCount = 200000
	fake := &fakeTools{does: func(_ context.Context, command steward.ToolCommand) (steward.ToolExit, error) {
		var chunk bytes.Buffer
		for index := range lineCount {
			fmt.Fprintf(&chunk, "line %06d of the tool's long account of itself\n", index+1)
			if chunk.Len() > 64<<10 {
				command.StandardError.Write(chunk.Bytes())
				chunk.Reset()
			}
		}
		fmt.Fprintf(&chunk, "%s\n", strings.Repeat("ü", 500))
		command.StandardError.Write(chunk.Bytes())
		return steward.ToolExit{Code: 2}, nil
	}}
	seen := make(chan steward.ToolResult, 1)
	result := runCommand(t, toolProject(steward.Tool{Name: "go", Arguments: []string{"test", "./..."}}, seen), setup{arguments: []string{"verify"}, tools: fake.runner()})
	expectExit(t, result, 0)
	ran := answered(t, seen, result)
	if len(ran.Output) != steward.ToolOutputKept || ran.OutputCut == 0 {
		t.Fatalf("kept %d bytes with %d cut, want %d kept", len(ran.Output), ran.OutputCut, steward.ToolOutputKept)
	}
	if total := int64(len(ran.Output)) + ran.OutputCut; total != int64(lineCount*len("line 000001 of the tool's long account of itself\n")+len(strings.Repeat("ü", 500))+1) {
		t.Errorf("kept and cut add to %d bytes, not what the tool said", total)
	}
	lines := ran.Lines()
	if len(lines) != 30 || !strings.HasPrefix(lines[0], "[the first ") || lines[28] != "line 200000 of the tool's long account of itself" {
		t.Fatalf("%d lines, starting %q, then %q", len(lines), lines[0], lines[28])
	}
	if !strings.HasSuffix(lines[29], " [cut from 500 characters]") {
		t.Errorf("the long last line wasn't bounded: %q", lines[29][max(0, len(lines[29])-40):])
	}
}

// TestRunToolStopsAtTheDeadline cancels a tool still running when the standard command's deadline passes, and the
// step that ran it times out.
func TestRunToolStopsAtTheDeadline(t *testing.T) {
	t.Parallel()
	// The deadline passes only once the tool is running, so a busy machine can't spend it before the step starts.
	deadline := &testDeadline{}
	fake := &fakeTools{does: func(cancel context.Context, _ steward.ToolCommand) (steward.ToolExit, error) {
		deadline.pass()
		select {
		case <-cancel.Done():
			return steward.ToolExit{Code: -1}, nil
		case <-time.After(deadlineGuard):
			return steward.ToolExit{}, errors.New("the tool wasn't stopped")
		}
	}}
	seen := make(chan steward.ToolResult, 1)
	project := toolProject(steward.Tool{Name: "go", Arguments: []string{"test", "./..."}}, seen)
	project.Verify.Deadline = 20 * time.Millisecond
	result := runCommand(t, project, setup{arguments: []string{"verify"}, tools: fake.runner(), deadline: deadline})
	expectExit(t, result, 124)
	// The run ends as its deadline passes, which may be before the step it cut off hands on what its tool answered.
	select {
	case ran := <-seen:
		if ran.ExitCode != -1 {
			t.Errorf("a stopped tool answered %+v", ran)
		}
	case <-time.After(deadlineGuard):
		t.Errorf("the step never handed on what its tool answered; the run said:\n%s", result.stderr)
	}
}

// TestRunToolStopsWhenItsStopEnds stops one tool of two a step runs side by side when the step ends that tool's
// Stop, answers Stop's cause as its error, and leaves the other running to its own end, as a step that fails fast
// stops its siblings.
func TestRunToolStopsWhenItsStopEnds(t *testing.T) {
	t.Parallel()
	sibling := errors.New("a sibling went red")
	fake := &fakeTools{does: func(cancel context.Context, command steward.ToolCommand) (steward.ToolExit, error) {
		if command.Arguments[0] == "finishes" {
			return steward.ToolExit{}, nil
		}
		select {
		case <-cancel.Done():
			return steward.ToolExit{Code: -1}, nil
		case <-time.After(deadlineGuard):
			return steward.ToolExit{}, errors.New("the tool wasn't stopped")
		}
	}}
	stopped := make(chan error, 1)
	finished := make(chan error, 1)
	project := verifyProject(step(&journal{}, "Tests", report.PhaseTest, func(stepContext *steward.Context) error {
		stop, stopTool := context.WithCancelCause(context.Background())
		go func() {
			_, failure := stepContext.RunTool(steward.Tool{Name: "go", Arguments: []string{"waits"}, Stop: stop})
			stopped <- failure
		}()
		_, failure := stepContext.RunTool(steward.Tool{Name: "go", Arguments: []string{"finishes"}, Stop: stop})
		finished <- failure
		stopTool(sibling)
		failure = <-stopped
		stopped <- failure
		return failure
	}))
	result := runCommand(t, project, setup{arguments: []string{"verify"}, tools: fake.runner()})
	expectExit(t, result, 1)
	if failure := answered(t, finished, result); failure != nil {
		t.Errorf("the tool that finished before its Stop ended answered %v", failure)
	}
	if failure := answered(t, stopped, result); !errors.Is(failure, sibling) {
		t.Errorf("the stopped tool answered %v, not its Stop's cause", failure)
	}
}

// TestRunToolStaysUnderTheRoot refuses a directory that would leave the project's root, running nothing.
func TestRunToolStaysUnderTheRoot(t *testing.T) {
	t.Parallel()
	for _, outside := range []string{"../elsewhere", "/elsewhere", "go/../.."} {
		fake := &fakeTools{does: func(context.Context, steward.ToolCommand) (steward.ToolExit, error) { return steward.ToolExit{}, nil }}
		seen := make(chan steward.ToolResult, 1)
		result := runCommand(t, toolProject(steward.Tool{Name: "go", Directory: outside}, seen), setup{arguments: []string{"verify"}, tools: fake.runner()})
		expectExit(t, result, 1)
		if len(fake.commands()) != 0 {
			t.Errorf("%s: ran %v", outside, fake.commands())
		}
	}
}

// TestRunToolCouldNotStart answers an error for a program that couldn't be started, which fails the step.
func TestRunToolCouldNotStart(t *testing.T) {
	t.Parallel()
	fake := &fakeTools{does: func(context.Context, steward.ToolCommand) (steward.ToolExit, error) {
		return steward.ToolExit{Code: -1}, errors.New("exec format error")
	}}
	seen := make(chan steward.ToolResult, 1)
	result := runCommand(t, toolProject(steward.Tool{Name: "go"}, seen), setup{arguments: []string{"verify"}, tools: fake.runner()})
	expectExit(t, result, 1)
	expectReport(t, readLog(t, result), "Begin Verify", "Started Vet", "Failure Vet: go couldn't be run: exec format error", "Ended Vet Failed", "End Failed")
	_ = answered(t, seen, result)
}

// TestRunToolVariables hands a tool the run's own variables with the tool's set over them and its unset taken
// out, sorted by name and each once, and leaves the run's own untouched for the next tool.
func TestRunToolVariables(t *testing.T) {
	t.Parallel()
	fake := &fakeTools{does: func(context.Context, steward.ToolCommand) (steward.ToolExit, error) { return steward.ToolExit{}, nil }}
	runVariables := map[string]string{"PATH": "/usr/bin", "HOME": "/home/example", "TOKEN": "kept from the tool"}
	tool := steward.Tool{
		Name:      "go",
		Variables: map[string]string{"HOME": "/elsewhere", "GOFLAGS": "-mod=readonly"},
		Unset:     []string{"TOKEN", "NEVER_SET"},
	}
	project := verifyProject(step(&journal{}, "Vet", report.PhaseCheck, func(stepContext *steward.Context) error {
		if _, failure := stepContext.RunTool(tool); failure != nil {
			return failure
		}
		_, failure := stepContext.RunTool(steward.Tool{Name: "gofmt"})
		return failure
	}))
	result := runCommand(t, project, setup{arguments: []string{"verify"}, variables: runVariables, tools: fake.runner()})
	expectExit(t, result, 0)
	commands := fake.commands()
	if len(commands) != 2 {
		t.Fatalf("ran %+v", commands)
	}
	if want := []string{"GOFLAGS=-mod=readonly", "HOME=/elsewhere", "PATH=/usr/bin"}; !slices.Equal(commands[0].Variables, want) {
		t.Errorf("the tool saw %q, want %q", commands[0].Variables, want)
	}
	if want := []string{"HOME=/home/example", "PATH=/usr/bin", "TOKEN=kept from the tool"}; !slices.Equal(commands[1].Variables, want) {
		t.Errorf("the next tool saw %q, want the run's own %q", commands[1].Variables, want)
	}
	if runVariables["HOME"] != "/home/example" || runVariables["TOKEN"] != "kept from the tool" || len(runVariables) != 3 {
		t.Errorf("the run's own variables changed: %v", runVariables)
	}
}

// TestRunToolRefusesAVariableSetAndUnset fails the step, running nothing, when a tool both sets and unsets one
// name, since the step asked for two things at once.
func TestRunToolRefusesAVariableSetAndUnset(t *testing.T) {
	t.Parallel()
	fake := &fakeTools{does: func(context.Context, steward.ToolCommand) (steward.ToolExit, error) { return steward.ToolExit{}, nil }}
	seen := make(chan steward.ToolResult, 1)
	tool := steward.Tool{Name: "go", Variables: map[string]string{"GOFLAGS": ""}, Unset: []string{"GOFLAGS"}}
	result := runCommand(t, toolProject(tool, seen), setup{arguments: []string{"verify"}, tools: fake.runner()})
	expectExit(t, result, 1)
	expectReport(t, readLog(t, result), "Begin Verify", "Started Vet",
		"Failure Vet: steward: go is given the variable GOFLAGS both to set and to unset, and a tool's variable is one or the other",
		"Ended Vet Failed", "End Failed")
	if len(fake.commands()) != 0 {
		t.Errorf("ran %v", fake.commands())
	}
	_ = answered(t, seen, result)
}

// TestRunToolStandardInput hands a tool the input its step gives, and an empty one when the step gives none.
func TestRunToolStandardInput(t *testing.T) {
	t.Parallel()
	for _, given := range []struct {
		input io.Reader
		want  string
	}{
		{input: strings.NewReader("package main\n"), want: "package main\n"},
		{input: nil, want: ""},
	} {
		var mutex sync.Mutex
		read := "never read"
		fake := &fakeTools{does: func(_ context.Context, command steward.ToolCommand) (steward.ToolExit, error) {
			if command.StandardInput == nil {
				return steward.ToolExit{Code: 1}, nil
			}
			text, failure := io.ReadAll(command.StandardInput)
			mutex.Lock()
			read = string(text)
			mutex.Unlock()
			return steward.ToolExit{}, failure
		}}
		seen := make(chan steward.ToolResult, 1)
		result := runCommand(t, toolProject(steward.Tool{Name: "gofmt", StandardInput: given.input}, seen), setup{arguments: []string{"verify"}, tools: fake.runner()})
		expectExit(t, result, 0)
		if ran := answered(t, seen, result); ran.Failed() {
			t.Errorf("given %q, the tool was handed no reader", given.want)
		}
		mutex.Lock()
		if read != given.want {
			t.Errorf("the tool read %q, want %q", read, given.want)
		}
		mutex.Unlock()
	}
}

// runWithin runs a standard command and fails the test, rather than hanging it, when the run takes longer than guard.
func runWithin(t *testing.T, guard time.Duration, project steward.Project, given setup) ran {
	t.Helper()
	if given.directory == "" {
		given.directory = t.TempDir()
	}
	finished := make(chan ran, 1)
	go func() { finished <- runCommand(t, project, given) }()
	select {
	case result := <-finished:
		return result
	case <-time.After(guard):
		t.Fatalf("the run was still going after %s", guard)
		return ran{}
	}
}

// TestRunToolNamesHeldOutput stops waiting for a tool's output once something it started has held it open past
// the bound, keeps what was said, and says so in the result, its lines and the step's standard error, whatever
// code the tool exited with.
func TestRunToolNamesHeldOutput(t *testing.T) {
	t.Parallel()
	var stopped sync.Once
	stoppedReading := make(chan struct{})
	fake := &fakeTools{does: func(_ context.Context, command steward.ToolCommand) (steward.ToolExit, error) {
		fmt.Fprint(command.StandardError, "vet: one finding\n")
		// The output ends only once the runner stops reading it, as a pipe a program left running holds does.
		return steward.ToolExit{
			Code:        1,
			OutputEnded: stoppedReading,
			StopReading: func() { stopped.Do(func() { close(stoppedReading) }) },
		}, nil
	}}
	seen := make(chan steward.ToolResult, 1)
	tool := steward.Tool{Name: "go", Arguments: []string{"vet", "./..."}, HeldOutputBound: 5 * time.Millisecond}
	result := runWithin(t, deadlineGuard, toolProject(tool, seen), setup{arguments: []string{"verify"}, tools: fake.runner()})
	expectExit(t, result, 0)
	ran := answered(t, seen, result)
	message := "go exited, and something it started still held its output open, so the steward stopped waiting and kept what was said until then"
	if !ran.HeldOutput || ran.ExitCode != 1 || string(ran.Output) != "vet: one finding\n" || ran.HeldOutputMessage() != message {
		t.Errorf("result %+v, output %q", ran, ran.Output)
	}
	if lines := ran.Lines(); !slices.Equal(lines, []string{"vet: one finding", message}) {
		t.Errorf("lines %q", lines)
	}
	if !strings.Contains(result.stderr, "vet: one finding\n"+message+"\n") {
		t.Errorf("standard error doesn't name the held output after the tool's words:\n%s", result.stderr)
	}
}

// TestRunToolWaitsForOutputWithinTheBound keeps what a tool's output carries after it exits, when it ends within
// the bound, and says nothing was held.
func TestRunToolWaitsForOutputWithinTheBound(t *testing.T) {
	t.Parallel()
	fake := &fakeTools{does: func(_ context.Context, command steward.ToolCommand) (steward.ToolExit, error) {
		outputEnded := make(chan struct{})
		go func() {
			defer close(outputEnded)
			fmt.Fprint(command.StandardError, "said after it exited\n")
		}()
		return steward.ToolExit{OutputEnded: outputEnded, StopReading: func() {}}, nil
	}}
	seen := make(chan steward.ToolResult, 1)
	result := runWithin(t, deadlineGuard, toolProject(steward.Tool{Name: "go"}, seen), setup{arguments: []string{"verify"}, tools: fake.runner()})
	expectExit(t, result, 0)
	ran := answered(t, seen, result)
	if ran.HeldOutput || string(ran.Output) != "said after it exited\n" || ran.HeldOutputMessage() != "" {
		t.Errorf("result %+v, output %q", ran, ran.Output)
	}
	if lines := ran.Lines(); !slices.Equal(lines, []string{"said after it exited"}) {
		t.Errorf("lines %q", lines)
	}
}

// heldOutputScript says the run's variable and echoes its input, then leaves a subshell behind holding its
// output for two seconds, which then marks that it ended and exits on its own.
const heldOutputScript = `echo "$GREETING"; /bin/cat; ( /bin/sleep 2; : > holder-ended ) &`

// TestRunToolHandsFilesAtTheirPlaces runs a real shell through FromProcess's runner, handed a pipe's end as its second
// file and nothing as its first, and finds the end reached the shell at descriptor 4 and nothing at 3. The pipe's end
// is close-on-exec, as every file Go opens is, so Files is the one way it reaches the program.
func TestRunToolHandsFilesAtTheirPlaces(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("runs /bin/sh, which Windows lacks")
	}
	t.Parallel()
	reader, writer, pipeError := os.Pipe()
	if pipeError != nil {
		t.Fatal(pipeError)
	}
	defer reader.Close() // Ignored: the test has read what it reads, and the pipe goes with it
	defer writer.Close() // Ignored: closed already once the tool ran, or the test failed before
	seen := make(chan steward.ToolResult, 1)
	tool := steward.Tool{
		Name:      "/bin/sh",
		Arguments: []string{"-c", `printf four >&4; if printf three 2>/dev/null >&3; then echo "3 was open"; fi`},
		Files:     []*os.File{nil, writer},
	}
	result := runWithin(t, deadlineGuard, toolProject(tool, seen), setup{arguments: []string{"verify"},
		tools: steward.FromProcess().Tools})
	ran := answered(t, seen, result)
	expectExit(t, result, 0)
	if closeError := writer.Close(); closeError != nil {
		t.Fatal(closeError)
	}
	reached, readError := io.ReadAll(reader)
	if readError != nil || string(reached) != "four" {
		t.Errorf("the pipe read %q (%v), want what the shell wrote at 4", reached, readError)
	}
	if ran.ExitCode != 0 || len(ran.Output) > 0 {
		t.Errorf("the shell exited %d saying %q, want 0 and nothing, 3 closed", ran.ExitCode, ran.Output)
	}
}

// TestRunToolProcessHeldOutput runs a real shell through FromProcess's runner, whose subshell holds its output
// after the shell exits, and finds the run ends at the bound, naming it, rather than waiting on the subshell. It
// and TestRunToolHandsFilesAtTheirPlaces are the tests that start a program, since the real runner's pipes and
// descriptors are what the fakes stand in for, and it shows the variables and input reach the program too. It
// signals nothing: the subshell ends on its own, and the test waits for its mark, so nothing it started outlives it.
func TestRunToolProcessHeldOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("runs /bin/sh, which Windows lacks")
	}
	t.Parallel()
	directory := t.TempDir()
	seen := make(chan steward.ToolResult, 1)
	tool := steward.Tool{
		Name:            "/bin/sh",
		Arguments:       []string{"-c", heldOutputScript},
		Variables:       map[string]string{"GREETING": "hello"},
		StandardInput:   strings.NewReader("from the step\n"),
		HeldOutputBound: 100 * time.Millisecond,
	}
	began := time.Now()
	result := runWithin(t, deadlineGuard, toolProject(tool, seen), setup{arguments: []string{"verify"}, directory: directory, tools: steward.FromProcess().Tools})
	elapsed := time.Since(began)
	ran := answered(t, seen, result)
	t.Cleanup(func() {
		// The temporary directory is removed after this, so the subshell's mark is waited for first.
		marked := time.Now().Add(deadlineGuard)
		for time.Now().Before(marked) {
			if _, failure := os.Stat(filepath.Join(directory, "holder-ended")); failure == nil {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Errorf("the subshell never marked that it ended")
	})

	expectExit(t, result, 0)
	if !ran.HeldOutput || ran.ExitCode != 0 || string(ran.Output) != "hello\nfrom the step\n" {
		t.Errorf("result %+v, output %q", ran, ran.Output)
	}
	if elapsed >= 2*time.Second {
		t.Errorf("the run took %s, waiting on the subshell rather than the bound", elapsed)
	}
}
