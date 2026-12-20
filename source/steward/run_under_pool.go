package steward

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/system-inc/steward-go/source/pool"
	"github.com/system-inc/steward-go/source/report"
)

// runWord is the standard command that judges nothing (libraries/nexus/source/steward/contract/Commands.md, run):
//
//	steward run [--priority <Priority>] [--alone] [--deadline <duration>] -- <command> [arguments]
//
// waits its turn in the machine's pool (source/pool), runs the command at its rung's niceness with its output passed
// through as it comes, and answers the command's own exit code, untouched. It writes no report and no frames, and a
// project declares nothing for it. It signals only what it started: the one signal it sends is its deadline's, to the
// command it started, by the process its own start returned.
const runWord = "run"

// runDescription says what run does in a line, for --help.
const runDescription = "any command, under the machine's shared budget"

// Run's own flags, spelled without their dashes.
const (
	flagPriority = "priority"
	flagAlone    = "alone"
	flagDeadline = "deadline"
)

// What run answers where the command didn't answer for itself: as a shell answers for a command that is no program on
// the path, one that can't be started and one a signal stopped, 128 plus the signal's number, so the cause stays
// readable and never reads as the command's own failure.
const (
	runNotFoundExitCode    = 127
	runCouldNotStartCode   = 126
	runStoppedBySignalCode = 128
)

// poolVariables are the variables the pool's commands read beyond the runner's inputs: the rung, the pool's own two,
// which name where the machine's pool is and how many tokens it holds rather than anything about a run, the held mark,
// and the cores a parent's share is worth. No declaration names them, since only run, measure's pool and the project's
// own commands read them (libraries/nexus/source/steward/contract/Commands.md, Inputs).
var poolVariables = []string{
	pool.VariablePriority, pool.VariableDirectory, pool.VariableTokens, pool.VariableTokenHeld, pool.VariableCores,
}

// runInvocation is what run's arguments asked for.
type runInvocation struct {
	help bool
	// priority is --priority's rung, empty when it wasn't given.
	priority pool.Priority
	alone    bool
	// deadline is --deadline's, zero when it wasn't given.
	deadline time.Duration
	// command is the command after `--` and its arguments.
	command []string
}

// parseRunArguments reads run's own flags before a bare `--` and the command after it. A flag it doesn't take, one
// given twice or with no value, and a value that doesn't read are refused, naming them. --help needs no command.
func parseRunArguments(arguments []string) (runInvocation, error) {
	parsed := runInvocation{}
	given := map[string]bool{}
	commandAt := -1
	for index := 0; index < len(arguments); index++ {
		argument := arguments[index]
		if argument == "--" {
			commandAt = index + 1
			break
		}
		if !strings.HasPrefix(argument, "--") {
			return runInvocation{}, fmt.Errorf("run doesn't take the argument %q; the command to run comes after --, as steward run -- go test ./...", argument)
		}
		name, value, hasValue := strings.Cut(strings.TrimPrefix(argument, "--"), "=")
		switch name {
		case flagHelp, flagAlone:
			if hasValue {
				return runInvocation{}, fmt.Errorf("--%s takes no value, and was given %q", name, value)
			}
		case flagPriority, flagDeadline:
			if !hasValue {
				if index+1 >= len(arguments) || arguments[index+1] == "--" {
					return runInvocation{}, fmt.Errorf("--%s needs a value", name)
				}
				index++
				value = arguments[index]
			}
		case flagReport:
			return runInvocation{}, errors.New("run takes no --report, since it writes no report")
		default:
			return runInvocation{}, fmt.Errorf("run doesn't take the argument %q", argument)
		}
		if given[name] {
			return runInvocation{}, fmt.Errorf("--%s was given twice", name)
		}
		given[name] = true
		switch name {
		case flagHelp:
			parsed.help = true
		case flagAlone:
			parsed.alone = true
		case flagPriority:
			priority, readable := pool.ReadPriorityAnyCase(value)
			if !readable {
				return runInvocation{}, fmt.Errorf("--priority is %q, and names one of %s, or %s, which reads as %s", value, priorityList(), pool.UnsortedPriority, pool.DefaultPriority)
			}
			parsed.priority = priority
		case flagDeadline:
			deadline, readable := pool.ReadDeadline(value)
			if !readable {
				return runInvocation{}, fmt.Errorf("--deadline is %q, and names hours, minutes and seconds, as 90s, 15m or 1h30m, from a second to a day", value)
			}
			parsed.deadline = deadline
		}
	}
	if commandAt >= 0 {
		parsed.command = arguments[commandAt:]
	}
	if !parsed.help && len(parsed.command) == 0 {
		return runInvocation{}, errors.New("run needs a command after --, as steward run -- go test ./...")
	}
	return parsed, nil
}

// priorityList is the ladder as a person reads it.
func priorityList() string {
	words := make([]string, 0, len(pool.Priorities))
	for _, priority := range pool.Priorities {
		words = append(words, string(priority))
	}
	return strings.Join(words, ", ")
}

// readPriorityVariable reads STEWARD_PRIORITY exactly as a runner spells it, answering the rung it names, empty when
// it isn't set. A variable set to anything off the ladder is refused, even beside --priority, since a variable that
// can't be read is never read as unset.
func readPriorityVariable(environment Environment) (pool.Priority, error) {
	text, set := environment.variable(pool.VariablePriority)
	if !set {
		return "", nil
	}
	priority, readable := pool.ReadPriority(text)
	if !readable {
		return "", fmt.Errorf("%s is %q, and names one of %s, or %s, which reads as %s", pool.VariablePriority, text, priorityList(), pool.UnsortedPriority, pool.DefaultPriority)
	}
	return priority, nil
}

// readPoolRequest reads the pool's variables into a request for a share: where the pool is, how many tokens it holds,
// whether the run is inside a share another run holds, and whether that share names its cores. A pool variable set to
// anything its grammar doesn't read is refused, naming it.
func readPoolRequest(environment Environment) (pool.Request, error) {
	request := pool.Request{}
	if directory, set := environment.variable(pool.VariableDirectory); set {
		if !filepath.IsAbs(directory) {
			return pool.Request{}, fmt.Errorf("%s is %q, and the machine's pool is named by an absolute path", pool.VariableDirectory, directory)
		}
		request.Directory = directory
	}
	if text, set := environment.variable(pool.VariableTokens); set {
		tokens, readable := pool.ReadTokens(text)
		if !readable {
			return pool.Request{}, fmt.Errorf("%s is %q, and names a whole number of tokens from 1 to %d", pool.VariableTokens, text, pool.TokensMost)
		}
		request.Tokens = tokens
	}
	// Its readers ask only whether it is set.
	_, request.InsideShare = environment.variable(pool.VariableTokenHeld)
	// Set but unreadable still names the cores: the run sets none of its own and says nothing of its width, and a go it
	// starts runs at go's own (parentCores).
	_, request.CoresNamed = environment.variable(pool.VariableCores)
	return request, nil
}

// parentCores are the cores the share a run was started inside is worth, as STEWARD_POOL_CORES says them, 0 when it
// says none that reads, so a go command started inside a parent's share still runs at its width.
func parentCores(environment Environment) int {
	text, _ := environment.variable(pool.VariableCores)
	cores, failure := strconv.Atoi(text)
	if failure != nil || cores < 1 {
		return 0
	}
	return cores
}

// runUnderPool runs `steward run` with the arguments after its word, and answers the exit code. environment's writers
// are the process's own, unguarded, since run writes no frame for a line to hide. Run declares nothing of the project,
// and still refuses a project whose declaration doesn't read, as every run of its steward is refused.
func runUnderPool(project Project, arguments []string, environment Environment) int {
	refuse := func(problem error) int {
		fmt.Fprintf(environment.StandardError, "steward run: refused: %s\n", problem)
		return exitCodes[report.OutcomeRefused]
	}
	// A retired name refuses run before anything else, its help among it (retiredVariableProblem).
	if retired := retiredVariableProblem(environment); retired != nil {
		return refuse(retired)
	}
	if problem := validateProject(project); problem != nil {
		return refuse(problem)
	}
	parsed, failure := parseRunArguments(arguments)
	if failure != nil {
		return refuse(failure)
	}
	if parsed.help {
		writeRunHelp(environment.StandardOutput)
		return 0
	}
	fromVariable, failure := readPriorityVariable(environment)
	if failure != nil {
		return refuse(failure)
	}
	request, failure := readPoolRequest(environment)
	if failure != nil {
		return refuse(failure)
	}
	request.Subject, request.Alone, request.What = "steward run", parsed.alone, strings.Join(parsed.command, " ")
	request.Priority = pool.DefaultPriority
	switch {
	case parsed.priority != "":
		request.Priority = parsed.priority
	case fromVariable != "":
		request.Priority = fromVariable
	}
	notNow := func(problem string) int {
		fmt.Fprintf(environment.StandardError, "steward run: not now: %s\n", problem)
		return exitCodes[report.OutcomeNotNow]
	}
	if environment.Tools.Find == nil || environment.Tools.Run == nil {
		return notNow("this steward has no way to start a program here")
	}
	name := parsed.command[0]
	program, failure := environment.Tools.Find(name)
	switch {
	case errors.Is(failure, exec.ErrNotFound), errors.Is(failure, fs.ErrNotExist):
		fmt.Fprintf(environment.StandardError, "steward run: %s is no program on the path\n", plain(strconv.Quote(name)))
		return runNotFoundExitCode
	case failure != nil:
		fmt.Fprintf(environment.StandardError, "steward run: %s can't be started: %s\n", plain(strconv.Quote(name)), plain(failure.Error()))
		return runCouldNotStartCode
	}
	share, failure := pool.TakeShare(context.Background(), environment.Pool, request, environment.StandardError)
	if failure != nil {
		return notNow("the pool can't be used: " + failure.Error())
	}
	defer share.Release()
	return runCommandHeld(environment, share, program, parsed)
}

// runCommandHeld runs the command in share, from the working directory, with every variable the steward has, the
// share's beside them, and a go command's width, reading no standard input, its output passed through as it comes: the
// steward's own standard output and standard error, when they are files, a terminal among them, are the command's, so
// a person's command keeps its colours and its checks for a terminal, and only other writers, a test's, are copied
// through a pipe (runToolCommand). It answers the command's own exit code, 124 when its deadline stopped it, 126 when it couldn't be started, and 128 plus
// the signal's number when a signal stopped it.
func runCommandHeld(environment Environment, share *pool.Share, program string, parsed runInvocation) int {
	name := parsed.command[0]
	cores := share.Cores
	if cores == 0 {
		cores = parentCores(environment)
	}
	// A go named by its path runs at the share's width as one named by its word does.
	tool := sharedGoTool(Tool{Name: filepath.Base(name), Arguments: parsed.command[1:], Variables: share.Variables()}, cores, share.HoldsEveryToken)
	variables, failure := toolVariables(environment.Variables, tool)
	if failure != nil {
		fmt.Fprintf(environment.StandardError, "steward run: %s can't be started: %s\n", plain(strconv.Quote(name)), plain(failure.Error()))
		return runCouldNotStartCode
	}
	// The deadline counts from when the command starts, never from when the run joined the line, since waiting is not
	// running.
	commandContext, stop := context.WithCancel(context.Background())
	switch {
	case parsed.deadline > 0 && environment.Deadline != nil:
		commandContext, stop = environment.Deadline(context.Background(), parsed.deadline)
	case parsed.deadline > 0:
		commandContext, stop = context.WithTimeout(context.Background(), parsed.deadline)
	}
	defer stop()
	exit, failure := environment.Tools.Run(commandContext, ToolCommand{
		Path:           program,
		Arguments:      tool.Arguments,
		Directory:      environment.WorkingDirectory,
		Variables:      variables,
		StandardInput:  strings.NewReader(""),
		StandardOutput: environment.StandardOutput,
		StandardError:  environment.StandardError,
	})
	awaitOutput(exit, DefaultHeldOutputBound)
	switch {
	case errors.Is(context.Cause(commandContext), context.DeadlineExceeded):
		fmt.Fprintf(environment.StandardError, "steward run: the deadline of %s passed, so the command was stopped\n", parsed.deadline)
		return exitCodes[report.OutcomeTimedOut]
	case failure != nil:
		fmt.Fprintf(environment.StandardError, "steward run: %s can't be started: %s\n", plain(strconv.Quote(name)), plain(failure.Error()))
		return runCouldNotStartCode
	case exit.Code >= 0:
		return exit.Code
	}
	return runStoppedBySignalCode + exit.Signal
}

// writeRunHelp says what run does and every flag it takes.
func writeRunHelp(destination io.Writer) {
	fmt.Fprintf(destination, "steward run [--priority <priority>] [--alone] [--deadline <duration>] -- <command> [arguments]\n\n")
	fmt.Fprintf(destination, "Runs %s: it waits its turn in the machine's pool, runs the command at its\nrung's niceness with its output passed through, and answers the command's own exit code. It writes no report.\n", runDescription)
	fmt.Fprintf(destination, "\nFlags:\n")
	lines := [][2]string{
		{"--priority <priority>", fmt.Sprintf("the rung the command waits and runs on, one of %s, or %s; over %s, and %s when neither names one", priorityList(), pool.UnsortedPriority, pool.VariablePriority, pool.DefaultPriority)},
		{"--alone", "wait until the command can hold every token, since a number taken beside other work is noise"},
		{"--deadline <duration>", "stop the command once it has run this long, as 90s, 15m or 1h30m, and answer 124"},
		{"--help", "say this, and run nothing"},
	}
	for _, line := range lines {
		fmt.Fprintf(destination, "  %-26s  %s\n", line[0], line[1])
	}
}

// takesShare says whether the run takes a share of the machine's pool before its first step: a measure, which takes
// every token, and a test of the WebBrowser or Deployed tier, since a browser and a deployment are heavy
// (libraries/nexus/source/steward/contract/Commands.md, test). A bare test and a test of the Unit or Integration tier
// run what verify runs, and take none, as verify takes none.
func (run *commandRun) takesShare() bool {
	return run.command == report.CommandMeasure || (run.command == report.CommandTest && run.invocation.tier.runsOnlyWhenNamed())
}

// poolProblem refuses a run that takes a share of the machine's pool (takesShare) whose STEWARD_PRIORITY or pool
// variables don't read, and a measure that can't run alone on the pool (libraries/nexus/source/steward/contract/
// Commands.md, run, Alone): one started inside a share another run holds, where its numbers would be taken beside that
// run's work. A test started inside a share runs inside it, as any heavy work of a run already holding one does.
func (run *commandRun) poolProblem() error {
	if !run.takesShare() {
		return nil
	}
	request, failure := readPoolRequest(run.environment)
	if failure != nil {
		return failure
	}
	if request.InsideShare && run.command == report.CommandMeasure {
		return fmt.Errorf("measure runs alone on the machine's pool, and was started inside a share another run holds (%s is set), where its numbers would be taken beside that run's work", pool.VariableTokenHeld)
	}
	_, failure = readPriorityVariable(run.environment)
	return failure
}

// takeShare takes a share of the machine's pool for the run's steps, at STEWARD_PRIORITY's rung or Should: every token
// for a measure, and a share at its rung for a test, nothing more inside a parent's share. It sets the share's variables
// among the run's, so every tool a step runs runs inside it. A pool that can't be used holds the run, NotNow, answered
// with no share.
func (run *commandRun) takeShare() (*pool.Share, report.Outcome) {
	// Both were read before Begin, and a run whose either didn't read was refused there (poolProblem).
	request, _ := readPoolRequest(run.environment)
	priority, _ := readPriorityVariable(run.environment)
	if priority == "" {
		priority = pool.DefaultPriority
	}
	alone := run.command == report.CommandMeasure
	request.Subject, request.Priority, request.Alone, request.What = "steward "+run.invocation.word, priority, alone, run.project.Name+" "+run.invocation.word
	share, failure := pool.TakeShare(context.Background(), run.environment.Pool, request, run.environment.StandardError)
	if failure != nil {
		reason := "the pool can't be used: " + failure.Error()
		fmt.Fprintf(run.environment.StandardError, "steward %s: not now: %s\n", run.invocation.word, reason)
		run.because(reason)
		return nil, report.OutcomeNotNow
	}
	variables := maps.Clone(run.environment.Variables)
	if variables == nil {
		variables = map[string]string{}
	}
	maps.Copy(variables, share.Variables())
	run.environment.Variables = variables
	run.poolCores = share.Cores
	run.poolHoldsEveryToken = share.HoldsEveryToken
	return share, report.OutcomePassed
}
