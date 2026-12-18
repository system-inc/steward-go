package steward

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/system-inc/steward-go/source/pool"
	"github.com/system-inc/steward-go/source/report"
)

// ProjectCommand is one of the project's own commands, beside the seven standard ones, or a group of them
// (libraries/nexus/source/steward/contract/Commands.md, The project's own commands): an action a person runs, such as
// starting the development servers, reading live logs or sending a request. It gives no verdict and writes no report,
// and its exit says only whether it did what it was asked. A runner never runs one.
//
// A command is reached by its words, as `steward develop` or, through the groups that hold it,
// `steward orm migration lock`. A group holds Commands and runs nothing itself.
type ProjectCommand struct {
	// Name is the word a person types for it: small letters and digits joined by single dashes. A first word is never a
	// standard command's, and each is used once beside what stands with it.
	Name string
	// Description says in a line what the command does, or for a group what its commands are for, for --help and
	// describe's declaration.
	Description string
	// Commands, when not nil, make this a group: the commands and groups it holds, in the order --help and describe say
	// them, at least one. A group takes none of the fields below.
	Commands []ProjectCommand

	// Flags are the flags the command takes beside --help, each given as --name <value> or --name=<value>, or as
	// --name alone for a switch. An argument it doesn't declare is refused, naming it, before it does anything.
	Flags []Flag
	// Positionals are the arguments it takes that aren't flags, in the order a person gives them.
	Positionals []Positional
	// Run does the command's work and answers its exit code, a whole number from 0 to 255, which is the steward's.
	Run func(commandContext *ProjectCommandContext) int
}

// Positional is one argument a project's own command takes that isn't a flag, named for --help and for
// ProjectCommandContext.Positional.
type Positional struct {
	// Name is spelled as a flag's name is, and said as <name>.
	Name string
	// Help says in a line what the argument is, for --help.
	Help string
	// Optional lets a person leave it out. Every optional positional follows every required one, so leaving one out
	// never shifts what the others read.
	Optional bool
}

// ProjectCommandContext is what one of the project's own commands is handed as it runs: the words that reached it,
// the arguments it declared as they were given, and the Environment the steward runs in, whose streams, variables,
// root and tools are the command's own to use.
type ProjectCommandContext struct {
	// Words are the words a person typed for the command, as orm, migration and lock for `steward orm migration lock`.
	Words       []string
	Environment Environment
	flags       map[string]string
	positionals map[string]string
}

// Flag is the value of one of the command's flags: its value when it takes one, empty for a switch. given is false
// when the flag wasn't given.
func (commandContext *ProjectCommandContext) Flag(name string) (value string, given bool) {
	value, given = commandContext.flags[name]
	return value, given
}

// Positional is the value of one of the command's positionals, given false when a person left an optional one out.
func (commandContext *ProjectCommandContext) Positional(name string) (value string, given bool) {
	value, given = commandContext.positionals[name]
	return value, given
}

// WithPoolShare takes a share of the machine's pool (source/pool) for heavy work, such as a build or an install, at
// the person's rung: STEWARD_PRIORITY when a runner set it, or else Now at a terminal, since a person is waiting on it,
// and Should anywhere else. It runs work in the share, with the share's variables among the Environment's, so a
// command work starts runs inside it, gives the share back, and answers work's exit code. A STEWARD_PRIORITY or pool
// variable that doesn't read is refused, 2, and a pool that can't be used is NotNow, 75, each said on standard error
// under the command's words, work never run. what names the work for the pool's holder files.
func (commandContext *ProjectCommandContext) WithPoolShare(what string, work func(shared Environment) int) int {
	subject := typedWords(commandContext.Words)
	refuse := func(problem error) int {
		fmt.Fprintf(commandContext.Environment.StandardError, "%s: refused: %s\n", subject, plain(problem.Error()))
		return exitCodes[report.OutcomeRefused]
	}
	priority, failure := readPriorityVariable(commandContext.Environment)
	if failure != nil {
		return refuse(failure)
	}
	if priority == "" {
		priority = pool.DefaultPriority
		if commandContext.Environment.StandardOutputIsTerminal {
			priority = pool.PriorityNow
		}
	}
	request, failure := readPoolRequest(commandContext.Environment)
	if failure != nil {
		return refuse(failure)
	}
	request.Subject, request.Priority, request.What = subject, priority, what
	share, failure := pool.TakeShare(context.Background(), commandContext.Environment.Pool, request, commandContext.Environment.StandardError)
	if failure != nil {
		fmt.Fprintf(commandContext.Environment.StandardError, "%s: not now: the pool can't be used: %s\n", subject, plain(failure.Error()))
		return exitCodes[report.OutcomeNotNow]
	}
	defer share.Release()
	shared := commandContext.Environment
	shared.Variables = maps.Clone(commandContext.Environment.Variables)
	if shared.Variables == nil {
		shared.Variables = map[string]string{}
	}
	maps.Copy(shared.Variables, share.Variables())
	return work(shared)
}

// RunTool runs an outside program for the command in environment, the command's own or the one WithPoolShare hands
// its work, from the project's root, or tool.Directory under it, with environment's variables and the tool's set over
// them, as a step's tool runs. A go marked UnderTest is handed -trimpath, as a step's is, so it reads the caches a verify
// of the same code wrote, and a go that builds or tests runs as wide as the cores of the share it runs in. What the tool
// writes on standard output goes to tool.StandardOutput when set, for a command that reads it, and otherwise to
// environment's, and its standard error always to environment's, each as it comes, so a person reads the tool as
// though they had run it. It reads no standard input but tool.StandardInput.
//
// It answers the tool's exit code, and 128 plus the signal's number when a signal stopped it, as a shell says it. A
// tool it couldn't run is said on standard error under the command's words, and answers NotNow, 75, for a program not
// on the path, the box's gap, as a step's tool does; 126 for one that couldn't be started, as `steward run` answers;
// and Refused, 2, for a Directory that isn't relative or variables no program can be handed.
func (commandContext *ProjectCommandContext) RunTool(environment Environment, tool Tool) int {
	subject := typedWords(commandContext.Words)
	if environment.Tools.Find == nil || environment.Tools.Run == nil {
		fmt.Fprintf(environment.StandardError, "%s: not now: this steward has no way to start %s here\n", subject, plain(tool.Name))
		return exitCodes[report.OutcomeNotNow]
	}
	if tool.Directory != "" && !isRelativePath(tool.Directory) {
		fmt.Fprintf(environment.StandardError, "%s: refused: %s runs in a directory relative to the project's root, and was given %q\n", subject, plain(tool.Name), tool.Directory)
		return exitCodes[report.OutcomeRefused]
	}
	tool = sharedGoTool(tool, parentCores(environment), false)
	variables, failure := toolVariables(environment.Variables, tool)
	if failure != nil {
		fmt.Fprintf(environment.StandardError, "%s: refused: %s\n", subject, plain(failure.Error()))
		return exitCodes[report.OutcomeRefused]
	}
	program, failure := environment.Tools.Find(tool.Name)
	if failure != nil {
		fmt.Fprintf(environment.StandardError, "%s: not now: %s isn't on the path, and this command needs it: the box's gap\n", subject, plain(tool.Name))
		return exitCodes[report.OutcomeNotNow]
	}
	if tool.UnderTest {
		tool.Arguments = trimmedGoArguments(tool.Name, tool.Arguments)
	}
	directory := environment.WorkingDirectory
	if tool.Directory != "" {
		directory = filepath.Join(directory, filepath.FromSlash(tool.Directory))
	}
	command := ToolCommand{
		Path:           program,
		Arguments:      slices.Clone(tool.Arguments),
		Directory:      directory,
		Variables:      variables,
		StandardInput:  tool.StandardInput,
		StandardOutput: environment.StandardOutput,
		StandardError:  environment.StandardError,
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
	exit, failure := environment.Tools.Run(context.Background(), command)
	if awaitOutput(exit, bound) {
		fmt.Fprintf(environment.StandardError, "%s: %s\n", subject, plain(ToolResult{Tool: tool.Name, HeldOutput: true}.HeldOutputMessage()))
	}
	switch {
	case failure != nil:
		fmt.Fprintf(environment.StandardError, "%s: %s can't be started: %s\n", subject, plain(tool.Name), plain(failure.Error()))
		return runCouldNotStartCode
	case exit.Code >= 0:
		return exit.Code
	}
	return runStoppedBySignalCode + exit.Signal
}

// projectCommandGrammar is the grammar the project's own commands keep, the one its generators keep.
var projectCommandGrammar = wordGrammar[ProjectCommand]{
	kind:            "command",
	kinds:           "commands",
	name:            func(command ProjectCommand) string { return command.Name },
	description:     func(command ProjectCommand) string { return command.Description },
	held:            func(command ProjectCommand) []ProjectCommand { return command.Commands },
	firstWordReason: "and one of the project's own never stands where a runner expects a verdict",
	groupProblem: func(group ProjectCommand, words string) error {
		if group.Flags != nil || group.Positionals != nil || group.Run != nil {
			return fmt.Errorf("the project's group %s holds commands and runs nothing itself, so it takes no Flags, Positionals or Run", words)
		}
		return nil
	},
	entryProblem: projectCommandArgumentsProblem,
}

// projectCommandsProblem refuses the project's own commands when a person couldn't call one or a declaration couldn't
// hold them: a name outside the grammar, a standard command's word first, a name used twice beside itself, a
// description that says nothing, a group holding no command, more commands than a declaration holds, or a command
// with nothing to run or arguments no person could give. Nil when they read.
func projectCommandsProblem(commands []ProjectCommand) error {
	if count := len(projectCommandGrammar.listed(commands, nil)); count > report.ProjectCommandsBound {
		return fmt.Errorf("the project holds %d commands of its own, and a declaration holds at most %d", count, report.ProjectCommandsBound)
	}
	return projectCommandGrammar.problem(commands, nil)
}

// projectCommandArgumentsProblem holds one command to what a person can call: something to run, each flag and
// positional named as a flag is and once, no flag named help, which every command takes already, and no required
// positional after an optional one.
func projectCommandArgumentsProblem(command ProjectCommand, words string) error {
	if command.Run == nil {
		return fmt.Errorf("the project's command %s has nothing to run", words)
	}
	flagNames := map[string]bool{flagHelp: true}
	for _, flag := range command.Flags {
		switch {
		case !wordPattern.MatchString(flag.Name):
			return fmt.Errorf("the project's command %s flag %q isn't a flag's name: small letters and digits, joined by dashes, given without its leading dashes", words, flag.Name)
		case flagNames[flag.Name]:
			return fmt.Errorf("the project's command %s flag --%s is taken already, by --help or another of its flags", words, flag.Name)
		}
		flagNames[flag.Name] = true
	}
	positionalNames := map[string]bool{}
	optionalBefore := ""
	for _, positional := range command.Positionals {
		switch {
		case !wordPattern.MatchString(positional.Name):
			return fmt.Errorf("the project's command %s positional %q isn't named as a flag is: small letters and digits, joined by dashes", words, positional.Name)
		case positionalNames[positional.Name]:
			return fmt.Errorf("the project's command %s names two positionals <%s>, and each is read by its name", words, positional.Name)
		case !positional.Optional && optionalBefore != "":
			return fmt.Errorf("the project's command %s positional <%s> is required and follows the optional <%s>, so leaving that one out would shift what it reads", words, positional.Name, optionalBefore)
		}
		positionalNames[positional.Name] = true
		if positional.Optional && optionalBefore == "" {
			optionalBefore = positional.Name
		}
	}
	return nil
}

// typedWords is how a person types a command or group: steward, then its words.
func typedWords(words []string) string {
	return strings.Join(append([]string{"steward"}, words...), " ")
}

// findsProjectCommand says whether arguments name one of the project's own commands or groups by their first word. A
// standard command's word never does, since the standard command runs in its place and the project's declaration is
// refused.
func findsProjectCommand(project Project, arguments []string) bool {
	if len(arguments) == 0 || slices.Contains(standardWords(), arguments[0]) {
		return false
	}
	_, _, _, found := projectCommandGrammar.walk(project.Commands, arguments)
	return found
}

// runProjectCommand runs what the words at the front of arguments reach among the project's own commands, and answers
// the exit code: a command with the arguments after its words, answering its own code, or a group, which says what it
// holds or refuses. A retired variable and a project whose declaration doesn't read are refused first, 2, as every run
// of its steward is. It writes no report and takes no --report, so every refusal is said on standard error alone.
func runProjectCommand(project Project, arguments []string, environment Environment) int {
	entry, words, after, _ := projectCommandGrammar.walk(project.Commands, arguments)
	subject := typedWords(words)
	refuse := func(problem error) int {
		fmt.Fprintf(environment.StandardError, "%s: refused: %s\n", subject, plain(problem.Error()))
		return exitCodes[report.OutcomeRefused]
	}
	if retired := retiredVariableProblem(environment); retired != nil {
		return refuse(retired)
	}
	if problem := validateProject(project); problem != nil {
		return refuse(problem)
	}
	if entry.Commands != nil {
		return runProjectCommandGroup(*entry, subject, after, environment)
	}
	read, failure := readProjectCommandArguments(*entry, subject, after)
	if failure != nil {
		return refuse(failure)
	}
	if read.help {
		writeProjectCommandHelp(environment.StandardOutput, *entry, subject)
		return exitCodes[report.OutcomePassed]
	}
	code := entry.Run(&ProjectCommandContext{Words: words, Environment: environment, flags: read.flags, positionals: read.positionals})
	if code < 0 || code > 255 {
		fmt.Fprintf(environment.StandardError, "%s: the command answered %d, which is no exit code: it answers a whole number from 0 to 255\n", subject, code)
		return exitCodes[report.OutcomeFailed]
	}
	return code
}

// runProjectCommandGroup answers a group whose words ended the walk, so what follows them names none of its commands:
// --help alone says what it holds, exit 0, and anything else, nothing included, is refused, 2, naming what it was given
// and what it holds, since a group runs nothing and a word passed over would read as taken.
func runProjectCommandGroup(group ProjectCommand, subject string, after []string, environment Environment) int {
	if len(after) == 1 && after[0] == helpArgument {
		writeProjectCommandGroupHelp(environment.StandardOutput, group, subject)
		return exitCodes[report.OutcomePassed]
	}
	names := make([]string, len(group.Commands))
	for index, held := range group.Commands {
		names[index] = held.Name
	}
	held := "its subcommands are " + strings.Join(names, ", ")
	if len(names) == 1 {
		held = "its one subcommand is " + names[0]
	}
	var given string
	switch {
	case len(after) == 0:
		given = "was given no subcommand"
	case after[0] == helpArgument:
		given = fmt.Sprintf("--help takes nothing beside it, and was given %q", after[1])
	case strings.HasPrefix(after[0], "-"):
		flag, _, _ := strings.Cut(after[0], "=")
		given = fmt.Sprintf("doesn't take the flag %q", flag)
	default:
		given = fmt.Sprintf("has no subcommand %q", after[0])
	}
	fmt.Fprintf(environment.StandardError, "%s: refused: %s %s; %s. Usage: %s <subcommand>\n", subject, subject, plain(given), plain(held), subject)
	return exitCodes[report.OutcomeRefused]
}

// writeProjectCommandGroupHelp says what a group holds: each command and group in it by its word and what it does, the
// descriptions lined up after the longest word.
func writeProjectCommandGroupHelp(destination io.Writer, group ProjectCommand, subject string) {
	width := 10
	for _, held := range group.Commands {
		width = max(width, utf8.RuneCountInString(plain(held.Name)))
	}
	fmt.Fprintf(destination, "%s <subcommand>\n\n%s\n\nSubcommands:\n", subject, capitalized(plain(group.Description)))
	for _, held := range group.Commands {
		fmt.Fprintf(destination, "  %-*s %s\n", width, plain(held.Name), plain(held.Description))
	}
	fmt.Fprintf(destination, "\n%s <subcommand> --help says what each takes.\n", subject)
}

// projectCommandArguments are what a project's own command was given: whether it asked for help, and each flag and
// positional given, by its name.
type projectCommandArguments struct {
	help        bool
	flags       map[string]string
	positionals map[string]string
}

// readProjectCommandArguments reads the arguments after a command's words: --help, the flags it declares, each given
// once, as --name value or --name=value, or --name alone for a switch, and its positionals in order. An argument it
// doesn't declare, a flag's value missing or empty, a value given a switch, and, unless it asks for help, which needs
// nothing, a required positional left out, are refused, naming them.
func readProjectCommandArguments(command ProjectCommand, subject string, arguments []string) (projectCommandArguments, error) {
	read := projectCommandArguments{flags: map[string]string{}, positionals: map[string]string{}}
	positionalsGiven := 0
	for index := 0; index < len(arguments); index++ {
		argument := arguments[index]
		if !strings.HasPrefix(argument, "-") || argument == "-" {
			if positionalsGiven >= len(command.Positionals) {
				return projectCommandArguments{}, fmt.Errorf("%s doesn't take the argument %q", subject, argument)
			}
			read.positionals[command.Positionals[positionalsGiven].Name] = argument
			positionalsGiven++
			continue
		}
		name, value, hasValue := strings.Cut(strings.TrimPrefix(argument, "--"), "=")
		at := slices.IndexFunc(command.Flags, func(flag Flag) bool { return flag.Name == name })
		switch {
		case !strings.HasPrefix(argument, "--"):
			return projectCommandArguments{}, fmt.Errorf("%s doesn't take the argument %q", subject, argument)
		case name == flagHelp && hasValue:
			return projectCommandArguments{}, fmt.Errorf("--%s takes no value, and was given %q", name, value)
		case name == flagHelp:
			read.help = true
			continue
		case at < 0:
			return projectCommandArguments{}, fmt.Errorf("%s doesn't take the flag %q", subject, "--"+name)
		}
		takesValue := command.Flags[at].TakesValue
		switch {
		case !takesValue && hasValue:
			return projectCommandArguments{}, fmt.Errorf("--%s takes no value, and was given %q", name, value)
		case takesValue && !hasValue && index+1 >= len(arguments):
			return projectCommandArguments{}, fmt.Errorf("--%s needs a value", name)
		case takesValue && !hasValue:
			index++
			value = arguments[index]
		}
		if takesValue && value == "" {
			return projectCommandArguments{}, fmt.Errorf("--%s was given an empty value", name)
		}
		if _, given := read.flags[name]; given {
			return projectCommandArguments{}, fmt.Errorf("--%s was given twice", name)
		}
		read.flags[name] = value
	}
	if read.help {
		return read, nil
	}
	for _, positional := range command.Positionals[positionalsGiven:] {
		if !positional.Optional {
			return projectCommandArguments{}, errors.New(subject + " needs <" + positional.Name + ">: " + positional.Help)
		}
	}
	return read, nil
}

// writeProjectCommandHelp says what one of the project's own commands does and every argument it takes.
func writeProjectCommandHelp(destination io.Writer, command ProjectCommand, subject string) {
	usage := subject
	var lines [][2]string
	for _, positional := range command.Positionals {
		spelled := "<" + positional.Name + ">"
		if positional.Optional {
			usage += " [" + spelled + "]"
		} else {
			usage += " " + spelled
		}
		lines = append(lines, [2]string{spelled, positional.Help})
	}
	fmt.Fprintf(destination, "%s [flags]\n\n%s\n", usage, capitalized(plain(command.Description)))
	if len(lines) > 0 {
		fmt.Fprintf(destination, "\nArguments:\n")
		for _, line := range lines {
			fmt.Fprintf(destination, "  %-26s  %s\n", plain(line[0]), plain(line[1]))
		}
	}
	fmt.Fprintf(destination, "\nFlags:\n")
	for _, flag := range command.Flags {
		spelled := "--" + flag.Name
		if flag.TakesValue {
			spelled += " <value>"
		}
		fmt.Fprintf(destination, "  %-26s  %s\n", spelled, plain(flag.Help))
	}
	fmt.Fprintf(destination, "  %-26s  %s\n", "--help", "say this, and run nothing")
	fmt.Fprintf(destination, "\nOne of the project's own commands: it gives no verdict and writes no report.\n")
}
