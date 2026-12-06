// Package steward is the skeleton every project's steward runs on: the standard commands of
// libraries/nexus/source/steward/contract/Commands.md, their arguments, inputs, exit codes, step order and report, so a
// project's own command/steward/main.go holds only its own steps and calls Run.
//
//	func main() {
//		os.Exit(steward.Run(project, os.Args[1:], steward.FromProcess()))
//	}
package steward

import (
	"context"
	"io"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/system-inc/steward-go/source/report"
)

// Project is everything a project declares about its steward: who it is, what it needs, what it reads,
// what it measures and prints, and the steps of each standard command it holds. Explain is always held and built in.
type Project struct {
	// Name is the project's own name for itself, as Begin carries it.
	Name string
	// Toolchains maps each toolchain the project needs to its version, for explain's declaration.
	Toolchains map[string]string
	// ToolchainVersions says how to ask a declared toolchain which version it is, for the report's Machine.
	// Go, declared and not named here, is asked by `go env GOVERSION`; any other toolchain not named here
	// isn't asked, and the Machine leaves it out.
	ToolchainVersions map[string]VersionCommand
	// Install derives what a box holds before the job starts (libraries/nexus/source/steward/contract/Commands.md,
	// explain, The install) from the project's own pins, through a function such as GoInstall. Explain calls it as it
	// runs, so no other command reads the pins, and an install it can't derive, or one the declaration can't hold,
	// refuses explain, naming why. Nil declares none, as does a derived install whose Install is nil.
	Install func(InstallSource) (DerivedInstall, error)
	// Inputs are the variables the project reads beyond the STEWARD_ ones and those the library's own helpers read,
	// such as a toolchain's root. A step reads one through Context.Variable, which reads no variable this list doesn't
	// name. The library names its own in every declaration, so a project that declares one of them is refused.
	Inputs []string
	// Metrics are every metric the project measures. A step's Metric must be one of them, with the same
	// unit and direction, so a number compared across runs always means the same thing.
	Metrics []report.DeclaredMetric
	// Events are the project's own events. A step's Event must match one, as a runner holding this
	// declaration would require.
	Events []report.DeclaredEvent
	// BuiltFromBase says the project's steward must be built from the base, so a change can't exempt itself: a run of
	// a command with steps whose STEWARD_BUILT_FROM isn't Base is refused before any step, and explain, which judges
	// nothing, runs and says so. False when either build will do.
	BuiltFromBase bool

	// Each standard command the project holds. A nil one isn't held, and running it is refused, naming it.
	Verify   *Command
	Measure  *Command
	Release  *Command
	Generate *Command
}

// Command is one standard command a project holds: its steps, its own flags and its deadline.
type Command struct {
	// Steps run in the contract's phase order; within a phase, in the order given here.
	Steps []Step
	// Flags are the project's own flags for this command. None of them may be needed to do the whole job, and
	// an argument no flag names is refused.
	Flags []Flag
	// Deadline is the command's whole time. Past it, every step's context is cancelled and the command ends
	// TimedOut, exit 124. Zero means no deadline.
	Deadline time.Duration
}

// Step is one step of a standard command, with the project's own name for it and the phase it belongs to.
type Step struct {
	// Name is unique within the command, since a report holds each step name once.
	Name  string
	Phase report.Phase
	// Description says in a line what the step checks or does, for --help and explain's declaration. Empty
	// says nothing, and the declaration leaves it out.
	Description string
	// Run does the step's work. Nil is Passed; Replayed(), Refuse(reason) and NotNow(reason) say the rest;
	// any other error is Failed. A step fails with a reason of its own by returning Context.Fail's answer.
	Run func(*Context) error
}

// Flag is one flag a project adds to a standard command.
type Flag struct {
	// Name is spelled without its dashes: "quick" is given as --quick.
	Name string
	// TakesValue is true for a flag given as --name <value> or --name=<value>, false for a switch.
	TakesValue bool
	// Help says in a line what the flag does, for --help.
	Help string
}

// Environment is everything Run reads from the process it runs in. FromProcess reads it from the real
// process; a test builds one by hand, so nothing in this package touches the real process's variables,
// streams or clock.
type Environment struct {
	StandardOutput io.Writer
	StandardError  io.Writer
	// Variables are the process's environment variables, each name to its value.
	Variables map[string]string
	// WorkingDirectory is the project's root, an absolute path: a report's path and every generated file
	// are read from it.
	WorkingDirectory string
	// StandardOutputIsTerminal decides where a report goes when no --report is given: kept back from a
	// person's terminal, framed onto anything else.
	StandardOutputIsTerminal bool
	// Now reads the clock, for each step's seconds and the command's.
	Now func() time.Time
	// Machine reads the machine the run is on, for the report's Machine object. Its zero value reads
	// nothing, and the report then holds no Machine.
	Machine MachineReader
	// Tools runs the outside programs a step runs through Context.RunTool. Its zero value runs nothing, and a
	// step that asks is refused, so a test's Environment never starts a real program unless it hands a fake.
	Tools ToolRunner
	// TemporaryDirectory is where the run makes its own scratch, such as the candidate's copied tree, outside the
	// project's root. Empty, a step that asks for the candidate's tree is refused, since the run has nowhere of its own
	// to copy it.
	TemporaryDirectory string
	// Executable is the path of the steward's own program, which a run built from the base reads to refuse a judge
	// built from a cache a step's code can write, as `go run` builds one. FromProcess hands os.Executable's answer;
	// empty reads none.
	Executable string
	// Deadline starts a command's deadline of length on parent: a context done once the deadline has passed, whose
	// cause is then context.DeadlineExceeded. Nil is context.WithTimeout's clock, as a real run's is. A test hands
	// one it ends itself, so the deadline passes when the test says, never when a busy machine's clock does.
	Deadline func(parent context.Context, length time.Duration) (context.Context, context.CancelFunc)
}

// variable reads one variable of the environment by its name, the one way the library reads a variable it names, so
// TestTheDeclarationNamesEveryVariableTheLibraryReads finds every such read and holds it to the declaration's inputs.
// Its name is a constant at every call but Context.Variable's, whose names the project declares.
func (environment Environment) variable(name string) (string, bool) {
	value, set := environment.Variables[name]
	return value, set
}

// FromProcess reads the Environment of the running process. It is the only place this package reads the
// real environment, streams or clock.
func FromProcess() Environment {
	variables := map[string]string{}
	for _, entry := range os.Environ() {
		if name, value, found := strings.Cut(entry, "="); found {
			variables[name] = value
		}
	}
	// A working directory that can't be read stays empty, and Run refuses rather than guess one.
	workingDirectory, _ := os.Getwd()
	// An executable that can't be read stays empty, and a run built from the base reads no program to refuse.
	executable, executableFailure := os.Executable()
	if executableFailure != nil {
		executable = ""
	}
	isTerminal := false
	if information, failure := os.Stdout.Stat(); failure == nil {
		isTerminal = information.Mode()&os.ModeCharDevice != 0
	}
	return Environment{
		StandardOutput:           os.Stdout,
		StandardError:            os.Stderr,
		Variables:                variables,
		WorkingDirectory:         workingDirectory,
		StandardOutputIsTerminal: isTerminal,
		Now:                      time.Now,
		TemporaryDirectory:       os.TempDir(),
		Machine: MachineReader{
			System:   runtime.GOOS,
			Command:  runMachineCommand,
			ReadFile: os.ReadFile,
			Cores:    runtime.NumCPU,
		},
		Tools:      ToolRunner{Find: exec.LookPath, Run: runToolCommand},
		Executable: executable,
	}
}

// runMachineCommand runs one of the machine's reads with its standard input empty, its standard error
// dropped and the process's own variables beside the read's, and stops it when bounded ends.
func runMachineCommand(bounded context.Context, name string, variables map[string]string, arguments ...string) ([]byte, error) {
	command := exec.CommandContext(bounded, name, arguments...)
	command.Env = slices.Clone(os.Environ())
	for variable, value := range variables {
		command.Env = append(command.Env, variable+"="+value)
	}
	// A child the program left holding its output would keep the read waiting past its bound once the
	// program is stopped.
	command.WaitDelay = time.Second
	return command.Output()
}
