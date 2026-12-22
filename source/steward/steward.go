// Package steward is the skeleton every project's steward runs on: the standard commands of
// libraries/nexus/source/steward/contract/Commands.md, their arguments, inputs, exit codes, step order and report, so a
// project's own steward/main.go holds only its own steps and calls Run.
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

	"github.com/system-inc/steward-go/source/pool"
	"github.com/system-inc/steward-go/source/report"
)

// Project is everything a project declares about its steward: who it is, what it needs, what it reads,
// what it measures and prints, the steps of each standard command it holds, its generators, and its own commands.
// Describe, explain and run are always held and built in.
type Project struct {
	// Name is the project's own name for itself, as Begin carries it.
	Name string
	// Toolchains maps each toolchain the project needs to its version, for describe's declaration.
	Toolchains map[string]string
	// ToolchainVersions says how to ask a declared toolchain which version it is, for the report's Machine.
	// Go, declared and not named here, is asked by `go env GOVERSION`; any other toolchain not named here
	// isn't asked, and the Machine leaves it out.
	ToolchainVersions map[string]VersionCommand
	// Install derives what a box holds before the job starts (libraries/nexus/source/steward/contract/Commands.md,
	// describe, The install) from the project's own pins, through a function such as GoInstall. Describe calls it as it
	// runs, so no other command reads the pins, and an install it can't derive, or one the declaration can't hold,
	// refuses describe, naming why. Nil declares none, as does a derived install whose Install is nil.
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
	// Caches are the directories git ignores that hold only what the project's tools derive and can rebuild, such as a
	// linter's, each relative to the root in the install's path grammar (report.IsInstallPath;
	// libraries/nexus/source/steward/contract/Commands.md, describe, Caches). A runner may carry one into another
	// working copy of the same repository, and a run is as correct with each empty as with each warm. Describe names
	// them sorted, and refuses one the commit it describes tracks. One named twice, outside the grammar, `.git` or inside
	// it, or more than report.CachesBound refuse every run. Nil declares none.
	Caches []string
	// Secrets are patterns naming the files that hold the project's secrets, such as `.env` or `**/*.pem`: install paths
	// whose parts may also hold `*`, any run of characters within the part, or be `**` alone, any number of whole parts
	// (report.IsSecretPattern; Commands.md, describe, Secrets). A runner never copies, reports or commits a matching
	// file, and verify holds the library's Secrets step, which fails on each one the tree tracks. Describe names them
	// sorted. One named twice, outside the grammar, or more than report.SecretsBound refuse every run. Nil declares none.
	Secrets []string

	// Each standard command the project holds. A nil one isn't held, and running it is refused, naming it. Verify holds
	// the library's Generated step beside its own when the project holds a generator, and its Secrets step when the
	// project declares a secret pattern.
	Verify  *Command
	Measure *Command
	Release *Command
	// TestSteps are the steps only `steward test` runs, each of the Test phase and declaring TierWebBrowser or
	// TierDeployed, which run only when named, as `steward test web-browser`. Test runs too every step of Verify that
	// declares a tier, first, in verify's order, so a bare `steward test` runs what verify runs of the tests
	// (libraries/nexus/source/steward/contract/Commands.md, test). Test takes verify's flags and its deadline, so a step
	// both run is run the same way by each. The project holds test while Verify holds a step with a tier or TestSteps
	// holds one; nil holds none of test's own.
	TestSteps []Step
	// Gates are the tiers whose red run at a gate refuses a change rather than only reporting on it, as a project's
	// steward/Verify.jsonc names them in `gates` (libraries/nexus/source/steward/contract/Commands.md, verify, Test
	// settings, and test, A gate's run of a tier), and describe's declaration marks each step of test declaring one with
	// `gates`. TierWebBrowser is the one tier it may name, and a step of TestSteps must declare it. Unit and Integration
	// are refused, since verify gates them already, and so are Deployed, which never runs at a gate, a tier named twice
	// and one outside the contract's set: each refuses every run, saying why (exit 2). Nil, or empty, gates nothing.
	Gates []Tier
	// LinesMost is the most lines a verify of the project may print for a person, its report's frames left out and the
	// line it ends with counted, as steward/Verify.jsonc's `linesMost` (libraries/nexus/source/steward/contract/
	// Commands.md, Output). A verify that would end Passed having printed more ends Failed instead, on every run reason,
	// through End alone, with no Failure, and keeps no verdict of its whole. Zero sets no budget, and a verify may print
	// any number of lines.
	LinesMost uint64
	// Launch are the words a person types at the project's root to start this steward, as a test's rerun line says them
	// (Context.TestRerun). Nil is `go tool steward`, the way every Go project's steward is launched.
	Launch []string
	// Generators are the project's generators and groups of them, in the order --help says them and generate runs
	// them. A project holding none doesn't hold generate.
	Generators []Generator
	// Commands are the project's own commands and groups of them, beside the standard ones, in the order --help and
	// describe say them. A preset's come first, then the project's, appended after them. Nil holds none.
	Commands []ProjectCommand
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
	// Description says in a line what the step checks or does, for --help and describe's declaration. Empty
	// says nothing, and the declaration leaves it out.
	Description string
	// Run does the step's work. Nil is Passed; Replayed(), Refuse(reason) and NotNow(reason) say the rest;
	// any other error is Failed. A step fails with a reason of its own by returning Context.Fail's answer.
	Run func(*Context) error
	// Alongside says the step may run at the same time as the steps beside it that say so too: consecutive steps of
	// one phase that set it start together under the command's deadline (libraries/nexus/source/steward/contract/
	// Commands.md, Fail fast). The report still holds them one after another in the order declared, each step's
	// objects and what it said held until it has ended and every step before it has been written, so only their
	// seconds add up to more than the time the run took. When one fails, those already running end on their own and
	// keep their outcomes, so every finding of the group is said, and every step after the group is Skipped.
	//
	// The steps of a group share the machine and the checkout, so each runs its tools with its own scratch and its own
	// variables, and anything they share must be safe to share: go's build cache is, a fixed path in the checkout
	// isn't. A step of the Measure phase never runs alongside, since siblings sharing the cores would make its numbers
	// noise, and is refused before the run.
	Alongside bool
	// Reads declares the inputs the step reads on a verify, so a green run of it is kept and a later verify whose step
	// reads the same replays it (libraries/nexus/source/steward/contract/Commands.md, verify, Verdicts kept step by
	// step). Nil declares nothing, and the step never replays. A step of the Measure phase declares nothing, since a
	// measurement is taken fresh each time, and a declaration outside the contract's rules refuses every run.
	Reads *StepReads
	// Tier says the step runs the project's tests of this tier, so `steward test <tier>` runs it, and its verdict's key
	// holds no command line, so verify's run of it and test's replay each other (libraries/nexus/source/steward/
	// contract/Commands.md, verify, The key). A step is a tier's by the tier it declares, never by its name, and a tier
	// may hold more than one step, as a plain and a race detector pass. Empty runs no tests by tier. A step with a tier
	// is of the Test phase, a Unit or Integration step is verify's, and a WebBrowser or Deployed one is in TestSteps.
	Tier Tier
	// generators are the project's generators on the library's Generated step, which keeps and replays each apart
	// (generator_verdicts.go), nil on every other step.
	generators []Generator
}

// Tier is the tier a test step's tests belong to, told apart by where the code under test runs
// (libraries/nexus/source/steward/contract/Commands.md, test). Its values are the contract's kinds; Word spells one as a
// person types it after `steward test`.
type Tier string

// The four tiers, in the order a test runs them.
const (
	// TierUnit runs in the test's own process, with fakes around it. Verify runs it on every change.
	TierUnit Tier = "Unit"
	// TierIntegration runs the project's pieces together, still sealed. Verify runs it on every change.
	TierIntegration Tier = "Integration"
	// TierWebBrowser runs a page in a real browser on this machine. Only `steward test web-browser` runs it.
	TierWebBrowser Tier = "WebBrowser"
	// TierDeployed reaches a real deployment over the real network. Only `steward test deployed` runs it.
	TierDeployed Tier = "Deployed"
)

// tiers are every tier, in the order a test runs them.
var tiers = []Tier{TierUnit, TierIntegration, TierWebBrowser, TierDeployed}

// Word is the tier as a person types it after `steward test`, in small letters joined by dashes: unit, integration,
// web-browser, deployed. A tier outside the set has no word, and answers empty.
func (tier Tier) Word() string {
	switch tier {
	case TierUnit:
		return "unit"
	case TierIntegration:
		return "integration"
	case TierWebBrowser:
		return "web-browser"
	case TierDeployed:
		return "deployed"
	}
	return ""
}

// runsOnlyWhenNamed says whether a tier is test's alone, run only when `steward test` names it, never by verify or a
// bare test: a browser and a deployment are too heavy or too open for every commit.
func (tier Tier) runsOnlyWhenNamed() bool {
	return tier == TierWebBrowser || tier == TierDeployed
}

// StepReads are the inputs a step declares it reads, each keyed by what it holds on the run, so the step replays only
// while every one reads the same. Everything else a step reads of the run, a STEWARD_ variable, the commit judged or one
// of the project's variables read as it runs, is noted through its Context as it reads it.
type StepReads struct {
	// Files are globs of the tree's files, relative to the root with forward slashes, each over whole folders, since a
	// step isn't watched as it runs and a file it reads beside one named alone would go unkeyed: every part but the last
	// a folder's name or `**`, and the last `**`, `*` and an ending (`*.go`, `*.{json,jsonc}`), or `.*`. A glob matches
	// as Node's path.matchesGlob does, so `*` and `**` pass over a name starting with a dot, which only `.*` names.
	Files []string
	// Variables are the project's own variables the step reads, each one Project.Inputs names, keyed by its value.
	Variables []string
	// Programs are the programs the step runs from the path, each a name with no slash, keyed by the digest of the file
	// the path finds.
	Programs []string
	// Lines names, as the step's root is, the inputs no glob over whole folders names short of the whole tree: lines
	// the step makes before it runs, such as a tool's version, each written as the key's other lines are. A step whose
	// lines can't be named before it runs answers an error saying why: it runs, and is asked again once it has run green,
	// to key what it keeps. Nil names none.
	Lines func(root string) ([]string, error)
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
	// TemporaryDirectory is where the run makes its own scratch, such as the change's copied tree, outside the
	// project's root. Empty, a step that asks for the change's tree is refused, since the run has nowhere of its own
	// to copy it.
	TemporaryDirectory string
	// Deadline starts a command's deadline of length on parent: a context done once the deadline has passed, whose
	// cause is then context.DeadlineExceeded. Nil is context.WithTimeout's clock, as a real run's is. A test hands
	// one it ends itself, so the deadline passes when the test says, never when a busy machine's clock does.
	Deadline func(parent context.Context, length time.Duration) (context.Context, context.CancelFunc)
	// Pool is what run and measure read of the machine and the process to take a share of the machine's pool
	// (source/pool). Its zero value is no pool, and a run that needs one is NotNow, so a test's Environment never sets
	// its own process's niceness or reads the account's home unless it hands a host of its own.
	Pool pool.Host
	// Verdicts names the exact inputs of a person's own verify, so a green one is kept and the next of the same inputs
	// replays it (verdicts.go). Its zero value names none, and a test's Environment keeps and replays no verdict
	// unless it hands a keeper of its own.
	Verdicts VerdictKeeper
	// StepVerdicts reads what a verify's step verdicts are keyed and kept by outside the run itself, so a green step is
	// kept and a later verify whose step reads the same replays it (step_verdicts.go). Its zero value reads nothing,
	// and a test's Environment keeps and replays no step verdict unless it hands a keeper of its own.
	StepVerdicts StepVerdictKeeper
	// CountLines says the run writes LinesPrinted as it ends, the lines it printed for a person on its two streams, its
	// report's frames left out (libraries/nexus/source/steward/contract/Report.md, Count), on a run whose Begin names the
	// run reason Local or none. FromProcess sets it. False writes no such count, so a test's report holds none unless it
	// asks, as it holds no Machine unless it hands a reader; a verify's LinesMost counts the lines either way.
	CountLines bool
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
		Tools:        ToolRunner{Find: exec.LookPath, Run: runToolCommand},
		Pool:         pool.FromProcess(),
		Verdicts:     VerdictKeeper{Inputs: ReadCheckoutInputs},
		StepVerdicts: StepVerdictKeeper{Read: ReadStepVerdictSources},
		CountLines:   true,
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
