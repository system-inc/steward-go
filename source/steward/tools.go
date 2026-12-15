package steward

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/system-inc/steward-go/source/pool"
	"github.com/system-inc/steward-go/source/report"
)

// ToolOutputKept is how much of what a tool said RunTool keeps: its last 4 MiB, many times what a Failure's
// lines hold, and bounded so a tool that talks without end can't take the machine's memory with it.
const ToolOutputKept = 4 << 20

// lineHeldMost is how long a line RunTool holds back while it waits for the line to end. A root split across
// two writes is taken out only once the line is whole, and a line longer than this is passed on as it stands.
const lineHeldMost = 64 << 10

// DefaultHeldOutputBound is how long RunTool waits, once a tool has exited, for its output to end when the
// Tool names no bound of its own. A tool's output ends when every program holding it has closed it, and a
// program the tool started and left running may hold it long after the tool is gone.
const DefaultHeldOutputBound = 10 * time.Second

// ToolRunner is how a run starts outside programs for its steps. FromProcess wires the real ones; a test hands
// fakes, so no test starts a program. Its zero value runs nothing, and a step that asks is refused.
type ToolRunner struct {
	// Find answers the path of the program a name names, looked up on the path the steward runs with, or an
	// error when it isn't there.
	Find func(name string) (string, error)
	// Run runs one program until it exits and answers how it exited. It stops the program when cancel ends,
	// and answers an error only when the program couldn't be started or waited for. It may answer before the
	// program's output has ended, since something the program started can hold it open after the program is
	// gone: the ToolExit says how RunTool waits for the rest, and how it stops waiting.
	Run func(cancel context.Context, command ToolCommand) (ToolExit, error)
}

// ToolExit is how a program a ToolRunner ran exited, and how to wait for the rest of its output.
type ToolExit struct {
	// Code is the code it exited with: 0, another code, or -1 when a signal stopped it.
	Code int
	// Signal is the number of the signal that stopped it, 0 when none did or the system names none.
	Signal int
	// OutputEnded is closed once nothing more of the program's output will be written to the command's
	// writers. Nil means it has ended already, as it has for a runner that answers only once all of it is read.
	OutputEnded <-chan struct{}
	// StopReading gives up on output still held open: what is still being read stops, and OutputEnded then
	// closes promptly. RunTool calls it once the output has stayed open past the tool's bound, so a runner that
	// sets OutputEnded sets this too, or a run whose output is never let go waits on it without end.
	StopReading func()
}

// ToolCommand is one program for a ToolRunner to run.
type ToolCommand struct {
	// Path is the program, as Find answered it.
	Path      string
	Arguments []string
	// Directory is where it runs, an absolute path under the project's root, under the tree InTree names while its
	// work runs, under the run's work tree for a Tool marked UnderTest on a run built from the base, or under the scratch
	// tree a generator with no Check is judged in.
	Directory string
	// Variables are every variable the program runs with, as name=value, sorted by name and each name once:
	// the run's own Environment.Variables with the Tool's set over them and its unset taken out. A runner
	// hands the program these, and nothing of its own process's.
	Variables []string
	// StandardInput is what the program reads on its standard input. It is never nil: a Tool that gives none
	// hands an empty reader, so a program never reads the steward's own standard input.
	StandardInput io.Reader
	// StandardOutput and StandardError take what the program writes on each. They may be the same writer, and
	// then it is written to from one goroutine at a time. One that is an *os.File, a terminal among them, the process's
	// runner hands the program as it is, so the program writes there itself.
	StandardOutput io.Writer
	StandardError  io.Writer
	// Files are the Tool's Files, handed to the program beyond its standard streams, each at descriptor 3 and on by
	// its place, a nil one closed there.
	Files []*os.File
}

// Tool is an outside program a step asks RunTool to run.
type Tool struct {
	// Name is the program, found on the path the steward runs with.
	Name      string
	Arguments []string
	// Directory is where it runs, relative to the project's root with forward slashes, to the tree under test when
	// UnderTest is set, or to the tree InTree names while its work runs. Empty is the root.
	Directory string
	// UnderTest says the tool runs the candidate's own code as the thing under test, such as a build or a test run of
	// it (libraries/nexus/source/steward/contract/Commands.md, Where a candidate is copied, walls 1 and 4). Built from
	// the base, with STEWARD_CANDIDATE naming the candidate, it runs in the run's work tree, since the checkout holds
	// the base's: a second copy of the candidate's tree, made on the first ask and shared by every ask after it, whose
	// files are read-only and whose directories are writable, so a tool adds what it makes, a build's output or a
	// cache, but can't change by writing a file a later step judges. The work tree is a git checkout of the candidate,
	// so a tool that asks git about its own repository is answered about the candidate: a .git of its own whose `HEAD`
	// names the candidate, whose objects are borrowed from the history the tree was copied from with nothing written
	// there, and whose index git itself writes, which makes git a tool the box must hold. On any other run the tool
	// runs in the project's root, as without it. A work tree that can't be made answers its refusal or hold, as
	// CandidateTree's does, and the tool isn't run. Every judging read stays on the read-only copy Context.TreeUnderTest
	// opens, so what a tool adds to the work tree is never judged as the candidate's. A tool that only reads the
	// steward's own settings leaves it unset, so on a run built from the base it reads the checkout's, which are landed
	// code. Within InTree it runs in the tree InTree names on any run, since the caller named that tree, and no work
	// tree is made for it. A go marked UnderTest is handed -trimpath on every run, in the checkout as in the work tree,
	// as trimmedGoArguments says why.
	UnderTest bool
	// StandardOutput, when set, takes what the tool writes on standard output, whole and as written, for a step
	// that reads it, such as one that parses a tool's report. The result's Output then keeps standard error
	// alone. Unset, both streams go to Output, in the order the tool wrote them.
	StandardOutput io.Writer
	// StandardInput is what the tool reads on its standard input. Nil is none: the tool reads an empty input,
	// never the steward's own. The run doesn't wait on a reader that blocks: once the tool exits its input is
	// let go, and a read still under way then ends unheard.
	StandardInput io.Reader
	// Variables are set for the tool over the run's own Environment.Variables, replacing any of the same name,
	// and Unset names variables of the run's that the tool runs without. Neither ever reads the process's own
	// variables. A name in both is refused as an error to the step, since the step asked for two things at once.
	Variables map[string]string
	Unset     []string
	// HeldOutputBound is how long RunTool waits, once the tool has exited, for its output to end. Something
	// the tool started may hold its output open after it exits; past the bound RunTool stops waiting, keeps
	// what was said, and the result's HeldOutput says so. Zero is DefaultHeldOutputBound.
	HeldOutputBound time.Duration
	// Stop, when set, stops the tool when it ends, as the step's own Context does at the standard command's
	// deadline. A step that runs tools side by side and fails fast hands each its own Stop and ends the others'
	// when one goes red, so every stop is still the runner's signal to the process its own start returned, and
	// nothing else. A tool Stop ended answers Stop's cause as its error.
	Stop context.Context
	// Files are handed to the program beyond its standard streams, each at descriptor 3 and on by its place in the
	// list, and a nil one leaves its place closed, so a file reaches the descriptor a program is told to read it at:
	// the end of a runner's pair, say, which only the program it was meant for should hold. Go marks every file it
	// opens close-on-exec, so a descriptor of the steward's reaches a program only through Files, but one the steward
	// inherited with close-on-exec clear, which reaches every program until it is marked. The files stay the step's:
	// RunTool closes none of them, and the program holds its own copies.
	Files []*os.File
}

// ToolResult is how a tool's run ended, and what it said.
type ToolResult struct {
	// Tool is the program's name, as the step gave it.
	Tool string
	// ExitCode is the code the tool exited with, -1 when a signal stopped it.
	ExitCode int
	// Output is the end of what the tool said, at most ToolOutputKept bytes, with the project's root taken out
	// of each line.
	Output []byte
	// OutputCut is how many bytes the tool said before Output that weren't kept, 0 when Output is all of it.
	OutputCut int64
	// Seconds is how long it ran, until its output ended or RunTool stopped waiting for it.
	Seconds float64
	// HeldOutput is true when the tool exited and something it started still held its output open past the
	// tool's HeldOutputBound, so RunTool stopped waiting and Output holds what was said until then. It fails
	// nothing by itself: the step decides, and HeldOutputMessage words it.
	HeldOutput bool
}

// Failed says whether the tool exited with any code but 0.
func (result ToolResult) Failed() bool {
	return result.ExitCode != 0
}

// HeldOutputMessage says, in a sentence a step can give a Failure, that the tool exited and something it started
// still held its output, and is empty when nothing did.
func (result ToolResult) HeldOutputMessage() string {
	if !result.HeldOutput {
		return ""
	}
	return fmt.Sprintf("%s exited, and something it started still held its output open, so the steward stopped waiting and kept what was said until then", result.Tool)
}

// Lines are Output's last lines held to a Failure's bounds, ready for its Lines: at most 30, the first saying
// how many came before when there were more, each at most 400 characters. When Output was cut, its first line
// is left out, since it may be the end of a line whose start wasn't kept. When the output was held open past
// its bound, the last line is HeldOutputMessage, so a Failure built from them says why the output may stop short.
func (result ToolResult) Lines() []string {
	text := string(result.Output)
	if result.OutputCut > 0 {
		_, text, _ = strings.Cut(text, "\n")
	}
	text = strings.TrimRight(text, "\r\n")
	var lines []string
	if text != "" {
		lines = strings.Split(text, "\n")
		for index, line := range lines {
			lines[index] = strings.TrimSuffix(line, "\r")
		}
	}
	if result.HeldOutput {
		lines = append(lines, result.HeldOutputMessage())
	}
	if len(lines) == 0 {
		return nil
	}
	return report.FailureLines(lines)
}

// RunTool runs an outside program in a directory under the project's root, and answers how it ended and what
// it said. What it says is passed on to the step's standard error as it comes, line by line with the project's
// root taken out, and the candidate's copied trees and the run's scratch once a step has asked for them, so a person
// reading the log sees why, and its end is kept in the result for a Failure's lines. The program is stopped when the
// standard command's deadline passes.
//
// A program that isn't on the path holds the run NotNow (75), naming it: a toolchain or tool the box lacks is the
// box's gap, since another box may hold it (libraries/nexus/source/steward/contract/Commands.md, The install), never
// the request's refusal or the change's red. A run whose Environment was handed no ToolRunner is refused, since that is
// the steward's own wiring. A program that ran and exited with another code than 0 is no error: the result says it
// failed, and the step words why. Only a program that couldn't be started, or a deadline, answers an error.
//
// Once the program exits, RunTool waits for its output to end for at most the tool's HeldOutputBound, since a
// program it left running may hold that output open without end. Past the bound it stops reading, keeps what
// was said, and the result's HeldOutput says so. It never signals what the program left running: the runner
// stops only the program it started, and only when the deadline passes.
//
// While InTree's work runs, or a generator with no Check is judged in a scratch tree copied from the candidate, the tool
// runs under that tree in place of the project's root, whoever asks, the generator's own RunTool among them, and the
// tree's path is taken out of what it says as the root's is, so its words name paths relative to the tree it ran in. A
// Tool marked UnderTest runs the same way in the run's work tree on a run built from the base with a candidate
// (Tool.UnderTest), unless InTree's tree holds it, and in the project's root on any other. Every go marked UnderTest
// builds with -trimpath, wherever it runs, so the code under test reads its own paths the same way on every run and a
// second run of the same code reads go's caches (trimmedGoArguments).
func (stepContext *Context) RunTool(tool Tool) (ToolResult, error) {
	run := stepContext.run
	if run.environment.Tools.Find == nil || run.environment.Tools.Run == nil {
		return ToolResult{}, Refuse(fmt.Sprintf("this steward was handed no way to run outside tools, so it can't run %s", tool.Name))
	}
	if tool.Directory != "" && !isRelativePath(tool.Directory) {
		return ToolResult{}, fmt.Errorf("steward: a tool runs in a directory relative to the project's root, with no empty, . or .. segment, and was given %q", tool.Directory)
	}
	tool = sharedGoTool(tool, run.poolCores)
	variables, failure := toolVariables(run.environment.Variables, tool)
	if failure != nil {
		return ToolResult{}, failure
	}
	program, failure := run.environment.Tools.Find(tool.Name)
	if failure != nil {
		return ToolResult{}, NotNow(fmt.Sprintf("%s isn't on the path, and this steward needs it: the box's gap", tool.Name))
	}
	directory := stepContext.WorkingDirectory
	roots := run.textRoots()
	if tool.UnderTest {
		tool.Arguments = trimmedGoArguments(tool.Name, tool.Arguments)
	}
	root := stepContext.toolsRootNow()
	// Steps running alongside share the run's work tree, so one whose tool might write there runs alone: a Tool marked
	// UnderTest headed for it, or any tool once a Write generator judged built from the base has pointed the step's
	// tools at it.
	if stepContext.lane != nil && !stepContext.step.WritesOnlyItsScratch &&
		((root == "" && tool.UnderTest && stepContext.runsInWorkTree()) || (root != "" && run.workTree.holds(root))) {
		return ToolResult{}, Refuse(fmt.Sprintf("%s runs alongside other steps, which share the run's work tree, and runs %s there; it runs alone unless it says WritesOnlyItsScratch", stepContext.step.Name, tool.Name))
	}
	switch {
	case root != "":
		// InTree's tree, or a generator's scratch tree copied from the candidate already, holds every tool, one marked
		// UnderTest among them, since the tree was named for the tools to run in.
		directory = root
		roots = append(rootsOf(root), roots...)
	case tool.UnderTest && stepContext.runsInWorkTree():
		// The work tree is made only once the tool is known to run here, so a tool refused makes none.
		if problem := workFileOutsideTree(variables); problem != "" {
			return ToolResult{}, Refuse(fmt.Sprintf("%s can't run in the candidate's tree: %s", tool.Name, problem))
		}
		tree, failure := stepContext.workTreeDirectory()
		if failure != nil {
			return ToolResult{}, failure
		}
		directory = tree
		roots = append(rootsOf(tree), run.textRoots()...)
	}
	if tool.Directory != "" {
		directory = filepath.Join(directory, filepath.FromSlash(tool.Directory))
	}
	return stepContext.runProgram(tool, program, variables, directory, roots)
}

// runProgram is RunTool's run of program, found already, with variables, in directory, every one of roots taken out of
// what it says. The run's work tree is made through it too, its git run in the tree before any step's tool is.
func (stepContext *Context) runProgram(tool Tool, program string, variables []string, directory string, roots []string) (ToolResult, error) {
	run := stepContext.run
	kept := &tailBuffer{limit: ToolOutputKept}
	said := &rootLines{roots: roots, kept: kept, person: stepContext.StandardError}
	command := ToolCommand{
		Path:           program,
		Arguments:      slices.Clone(tool.Arguments),
		Directory:      directory,
		Variables:      variables,
		StandardInput:  tool.StandardInput,
		StandardOutput: said,
		StandardError:  said,
		Files:          slices.Clone(tool.Files),
	}
	if command.StandardInput == nil {
		command.StandardInput = strings.NewReader("")
	}
	if tool.StandardOutput != nil {
		command.StandardOutput = tool.StandardOutput
	}
	bound := tool.HeldOutputBound
	if bound <= 0 {
		bound = DefaultHeldOutputBound
	}
	// The tool runs under the step's Context, ended early too when the step's own Stop ends.
	cancel, stopTool := context.WithCancelCause(stepContext)
	defer stopTool(nil)
	if tool.Stop != nil {
		stopWithStep := context.AfterFunc(tool.Stop, func() { stopTool(context.Cause(tool.Stop)) })
		defer stopWithStep()
	}
	began := run.environment.Now()
	exit, failure := run.environment.Tools.Run(cancel, command)
	heldOutput := awaitOutput(exit, bound)
	said.flush()
	output, cut := kept.contents()
	result := ToolResult{Tool: tool.Name, ExitCode: exit.Code, Output: output, OutputCut: cut, Seconds: run.secondsSince(began), HeldOutput: heldOutput}
	if heldOutput {
		// Every reader has stopped by now, so this line follows the tool's last words rather than crossing them.
		fmt.Fprintf(stepContext.StandardError, "%s\n", result.HeldOutputMessage())
	}
	if stepContext.Err() != nil {
		return result, stepContext.Err()
	}
	if cancel.Err() != nil {
		return result, context.Cause(cancel)
	}
	if failure != nil {
		return result, fmt.Errorf("%s couldn't be run: %v", tool.Name, failure)
	}
	return result, nil
}

// toolVariables are the variables a tool runs with: the run's own, with the tool's set over them and its unset
// taken out, as name=value sorted by name, each name once, so the same run hands the same tool the same list.
// A name both set and unset, or one no program could be handed, is an error to the step.
func toolVariables(runVariables map[string]string, tool Tool) ([]string, error) {
	for name := range tool.Variables {
		if name == "" || strings.ContainsAny(name, "=\x00") {
			return nil, fmt.Errorf("steward: %s is given a variable named %q, and a variable's name is not empty and holds no = or NUL", tool.Name, name)
		}
	}
	for _, name := range tool.Unset {
		if _, set := tool.Variables[name]; set {
			return nil, fmt.Errorf("steward: %s is given the variable %s both to set and to unset, and a tool's variable is one or the other", tool.Name, name)
		}
	}
	merged := maps.Clone(runVariables)
	if merged == nil {
		merged = map[string]string{}
	}
	maps.Copy(merged, tool.Variables)
	for _, name := range tool.Unset {
		delete(merged, name)
	}
	variables := make([]string, 0, len(merged))
	for _, name := range slices.Sorted(maps.Keys(merged)) {
		variables = append(variables, name+"="+merged[name])
	}
	return variables, nil
}

// awaitOutput waits for a program's output to end once it has exited, for at most bound, and answers whether
// it was still held open then. Past the bound it stops the reading and waits only for the readers to return,
// which they do promptly, so what was kept is never read while a reader may still write to it.
func awaitOutput(exit ToolExit, bound time.Duration) bool {
	if exit.OutputEnded == nil {
		return false
	}
	timer := time.NewTimer(bound)
	defer timer.Stop()
	select {
	case <-exit.OutputEnded:
		return false
	case <-timer.C:
	}
	if exit.StopReading != nil {
		exit.StopReading()
	}
	<-exit.OutputEnded
	return true
}

// tailBuffer keeps the last limit bytes written to it, and counts the bytes it let go.
type tailBuffer struct {
	limit   int
	kept    []byte
	dropped int64
}

func (tail *tailBuffer) write(text []byte) {
	tail.kept = append(tail.kept, text...)
	// Letting go only once twice the limit is held copies each byte at most a few times, however much is said.
	if len(tail.kept) > 2*tail.limit {
		tail.trim()
	}
}

func (tail *tailBuffer) trim() {
	if excess := len(tail.kept) - tail.limit; excess > 0 {
		tail.dropped += int64(excess)
		tail.kept = slices.Clone(tail.kept[excess:])
	}
}

// contents are the bytes kept, at most the limit, and how many came before them.
func (tail *tailBuffer) contents() ([]byte, int64) {
	tail.trim()
	return tail.kept, tail.dropped
}

// rootLines passes a tool's words on line by line, with the project's root taken out of each, to what RunTool
// keeps and to the step's standard error. It is written to from the tool's two streams, so it holds a mutex.
type rootLines struct {
	mutex   sync.Mutex
	roots   []string
	kept    *tailBuffer
	person  io.Writer
	pending []byte
}

func (lines *rootLines) Write(text []byte) (int, error) {
	lines.mutex.Lock()
	defer lines.mutex.Unlock()
	lines.pending = append(lines.pending, text...)
	start := 0
	for {
		end := bytes.IndexByte(lines.pending[start:], '\n')
		if end < 0 {
			break
		}
		lines.pass(lines.pending[start : start+end+1])
		start += end + 1
	}
	lines.pending = slices.Clone(lines.pending[start:])
	if len(lines.pending) > lineHeldMost {
		lines.pass(lines.pending)
		lines.pending = nil
	}
	return len(text), nil
}

// flush passes on a last line the tool left unended.
func (lines *rootLines) flush() {
	lines.mutex.Lock()
	defer lines.mutex.Unlock()
	if len(lines.pending) > 0 {
		lines.pass(lines.pending)
		lines.pending = nil
	}
}

func (lines *rootLines) pass(line []byte) {
	relative := []byte(report.RelativeToRoots(string(line), lines.roots...))
	lines.kept.write(relative)
	// A standard error that can't be written to loses only the copy a person would have read; the result
	// still holds the words.
	_, _ = lines.person.Write(relative)
}

// runToolCommand runs one program with os/exec, with the command's variables and none of the process's own, and
// answers once it exits. When cancel ends, exec.CommandContext kills the process its own start returned, and
// nothing else: what the program started is never signalled.
//
// The program's streams are pipes the steward opens itself, handed to it as files, but an output whose writer is a
// file already, which the program is handed as it is, so os/exec copies nothing and its Wait answers as the program
// exits; the wait for the output's end is RunTool's, bounded. exec's own
// WaitDelay closes held pipes too, but says so only for a program that exited 0, and a tool that failed and
// left something holding its output must be named all the same.
func runToolCommand(cancel context.Context, tool ToolCommand) (ToolExit, error) {
	command := exec.CommandContext(cancel, tool.Path, tool.Arguments...)
	command.Dir = tool.Directory
	// A nil Env hands the program the process's own variables, so an empty list stays an empty one.
	command.Env = slices.Clone(tool.Variables)
	if command.Env == nil {
		command.Env = []string{}
	}
	// os/exec hands each at 3 and on by its place, and a nil one as a closed descriptor.
	command.ExtraFiles = slices.Clone(tool.Files)

	// A stream whose writer is a file, a terminal among them, is handed to the program as that file, so the program
	// writes there itself and a program that asks whether it writes to a terminal is told the truth, as run's command
	// is (runCommandHeld). Every other writer is read through a pipe of the steward's own, and one writer for both
	// streams is one pipe, so the program's words reach it in the order it wrote them. pipeAt is each stream's place
	// among writers, standard output's then standard error's, -1 for one handed as its file.
	outputs := []io.Writer{tool.StandardOutput, tool.StandardError}
	var writers []io.Writer
	pipeAt := []int{-1, -1}
	for place, output := range outputs {
		if _, isFile := output.(*os.File); isFile {
			continue
		}
		if place == 1 && pipeAt[0] >= 0 && sameWriter(outputs[0], output) {
			pipeAt[1] = pipeAt[0]
			continue
		}
		pipeAt[place] = len(writers)
		writers = append(writers, output)
	}
	var readingEnds, writingEnds []*os.File
	for range len(writers) + 1 {
		reading, writing, failure := os.Pipe()
		if failure != nil {
			closeFiles(readingEnds)
			closeFiles(writingEnds)
			return ToolExit{Code: -1}, failure
		}
		readingEnds = append(readingEnds, reading)
		writingEnds = append(writingEnds, writing)
	}
	// The last pipe is the program's standard input: it reads one end, and the steward writes the other.
	inputReading, inputWriting := readingEnds[len(writers)], writingEnds[len(writers)]
	outputReading, outputWriting := readingEnds[:len(writers)], writingEnds[:len(writers)]
	command.Stdin = inputReading
	streams := make([]io.Writer, len(outputs))
	for place, output := range outputs {
		streams[place] = output
		if pipeAt[place] >= 0 {
			streams[place] = outputWriting[pipeAt[place]]
		}
	}
	command.Stdout, command.Stderr = streams[0], streams[1]

	startFailure := command.Start()
	// The program holds its own copies of the ends it was handed. The steward's are closed, so each output
	// ends once the program, and whatever it started, close theirs.
	closeFiles(outputWriting)
	_ = inputReading.Close()
	if startFailure != nil {
		closeFiles(outputReading)
		_ = inputWriting.Close()
		return ToolExit{Code: -1}, startFailure
	}

	var inputClosing sync.Once
	closeInput := func() { inputClosing.Do(func() { _ = inputWriting.Close() }) }
	go func() {
		// A program that exits without reading all of its input ends this copy with a broken pipe, which is
		// no failure of the program's.
		if tool.StandardInput != nil {
			_, _ = io.Copy(inputWriting, tool.StandardInput)
		}
		closeInput()
	}()

	var closing sync.Once
	stopReading := func() { closing.Do(func() { closeFiles(outputReading) }) }
	outputEnded := make(chan struct{})
	var readers sync.WaitGroup
	for index, reading := range outputReading {
		writer := writers[index]
		readers.Go(func() {
			// A read ended by stopReading closing the pipe ends what is kept, and is no failure.
			_, _ = io.Copy(writer, reading)
		})
	}
	go func() {
		readers.Wait()
		stopReading()
		close(outputEnded)
	}()

	waitFailure := command.Wait()
	// An input the program never read is let go once it has exited, so the copy above ends as soon as the
	// step's reader returns, and never holds a run open.
	closeInput()
	exit := ToolExit{OutputEnded: outputEnded, StopReading: stopReading}
	var exitError *exec.ExitError
	switch {
	case errors.As(waitFailure, &exitError):
		exit.Code, exit.Signal = exitError.ExitCode(), exitSignal(exitError)
	case waitFailure != nil:
		exit.Code = -1
		return exit, waitFailure
	}
	return exit, nil
}

// closeFiles closes each file, for pipe ends whose close can fail only when they are closed already.
func closeFiles(files []*os.File) {
	for _, file := range files {
		_ = file.Close()
	}
}

// sameWriter says whether two writers are one, as os/exec decides it: equal, where their type can be compared
// at all. A type that can't be compared panics on ==, and two such writers are taken as two.
func sameWriter(first io.Writer, second io.Writer) (same bool) {
	defer func() {
		if recover() != nil {
			same = false
		}
	}()
	return first == second
}

// workFileOutsideTree says why a tool's variables can't run it in the candidate's copied tree, empty when they can: a
// `GOWORK` naming a go.work by its path names one outside that tree, which is copied fresh, and go would build the
// modules that file uses, the checkout's, in place of the candidate's, so the run would judge the base. `GOWORK` unset,
// empty or off leaves go to find the tree's own go.work, or none.
func workFileOutsideTree(variables []string) string {
	for _, variable := range variables {
		value, isWork := strings.CutPrefix(variable, "GOWORK=")
		if isWork && value != "" && value != "off" {
			return "`GOWORK` names a go.work by its path, which go would build in place of the candidate's own; leave it unset, or set it to off"
		}
	}
	return ""
}

// trimmedSubcommands are the go subcommands that take build flags and build what they're handed, so -trimpath reaches
// what they compile.
var trimmedSubcommands = []string{"build", "install", "list", "run", "test", "vet"}

// trimmedGoArguments are the arguments of a go marked UnderTest, on any run, with -trimpath handed to its subcommand.
// Without -trimpath go keys each package it compiles on the package's directory (buildActionID in
// cmd/go/internal/work/exec.go writes it into the key), so every compile in a tree laid at a fresh path misses, the
// run's work tree on each run built from the base, and so does every test result, which go keys on the test
// binary those compiles make; two worktrees of one checkout share none either. With it the key holds the module's path
// where the directory was, and so does what the build records: a position the binary holds, such as runtime.Caller's
// file or a frame of a panic's stack, reads `<module path>/<file>` rather than a path on the disk. It is handed on
// every run, the checkout's included, so a test that finds its files through those positions fails the same way
// wherever it runs, never only on a run built from the base. The compiler's and go vet's words name files as they do
// without it.
//
// A replayed test result still never stands for other inputs. go keys it on the test binary and on every file in the
// test's module that the test opened or statted, by its whole path (computeTestInputsID in
// cmd/go/internal/test/test.go), so the key a result was saved under names the last tree's paths, and a run in another
// tree, which reads those paths as outside its module and its own paths under their new names, never computes it: a
// test that read its module's files runs again, and one that read none of them replays from its binary alone.
//
// -trimpath goes right after the subcommand, and after a `-C`, which go takes only as the first flag, so the step's own
// flags follow it and a -trimpath=false among them has the last word. Any other arguments, go env's and go mod's among
// them, and any other program's, are handed on as they are.
func trimmedGoArguments(name string, arguments []string) []string {
	if name != "go" {
		return arguments
	}
	index, builds := goBuildFlagsAt(arguments)
	if !builds {
		return arguments
	}
	return slices.Insert(slices.Clone(arguments), index, "-trimpath")
}

// sharedGoTool is tool run inside a share of the machine's pool worth cores (pool.GoShare): a go that builds or tests
// takes its -p from them, and its `GOMAXPROCS`, the threads each of its processes uses, unless the step set or unset
// that itself. No test reads `GOMAXPROCS`, since the runtime's own read is no read go keys a test's result on, so a run
// that widens moves no cached result. Any other tool, and any tool outside a share, cores 0, is tool as it is.
func sharedGoTool(tool Tool, cores int) Tool {
	if cores < 1 || tool.Name != "go" {
		return tool
	}
	packages, threads := pool.GoShare(cores)
	tool.Arguments = goShareArguments(tool.Arguments, packages)
	if _, set := tool.Variables[pool.VariableGoThreads]; !set && !slices.Contains(tool.Unset, pool.VariableGoThreads) {
		tool.Variables = maps.Clone(tool.Variables)
		if tool.Variables == nil {
			tool.Variables = map[string]string{}
		}
		tool.Variables[pool.VariableGoThreads] = strconv.Itoa(threads)
	}
	return tool
}

// goShareArguments are a go command's arguments, its subcommand first, with -p, how many packages it builds or tests at
// once, set to packages, a share's (pool.GoShare). -p goes on the command's own line, never in `GOFLAGS`, since every
// test that records what it builds reads `GOFLAGS` and go keys a test's cached result on it, so a -p there would rerun
// those tests whenever a run's width moved. It goes right after the subcommand, as -trimpath does, so a -p of the
// caller's own, later on the line, stands, as go takes a flag's last value. A go command that builds nothing is handed
// on as it is.
func goShareArguments(arguments []string, packages int) []string {
	index, builds := goBuildFlagsAt(arguments)
	if !builds {
		return arguments
	}
	return slices.Insert(slices.Clone(arguments), index, "-p="+strconv.Itoa(packages))
}

// goBuildFlagsAt is where a go command's build flags begin, right after its subcommand and a `-C` after it, answering
// false for a subcommand that takes no build flags, or one with no directory after its `-C`.
func goBuildFlagsAt(arguments []string) (int, bool) {
	index := 0
	skipDirectory := func() {
		switch {
		case index < len(arguments) && (arguments[index] == "-C" || arguments[index] == "--C"):
			index += 2
		case index < len(arguments) && (strings.HasPrefix(arguments[index], "-C=") || strings.HasPrefix(arguments[index], "--C=")):
			index++
		}
	}
	skipDirectory()
	if index >= len(arguments) || !slices.Contains(trimmedSubcommands, arguments[index]) {
		return 0, false
	}
	index++
	skipDirectory()
	if index > len(arguments) {
		// A `-C` with no directory after it is go's own refusal to make, so the arguments go to it as they are.
		return 0, false
	}
	return index, true
}
