package steward

import (
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/system-inc/steward-go/source/report"
)

// The flags Run itself reads. A project's flag may not take one of their names.
const (
	flagReport  = "report"
	flagHelp    = "help"
	flagVersion = "version"
	flagDryRun  = "dry-run"
	// flagStep is verify's alone, naming one step to run, given once a step.
	flagStep = "step"
	// flagAll runs every step and every test in each past the first failure, saying every one, the run still ending
	// Failed. The commands that take it are those takesAll names.
	flagAll = "all"
)

// takesAll says whether command takes --all: verify, and test once it is a standard command of its own
// (libraries/nexus/source/steward/contract/Commands.md, Arguments).
func takesAll(command report.Command) bool {
	return command == report.CommandVerify
}

// reportToLog is the --report destination that prints the report framed on standard output.
const reportToLog = "Log"

// commandWords are the standard commands that print a report, as a person types them, in the order the contract lists
// them. Generate and run judge nothing and print none, and Run reaches each before these are read.
var commandWords = []struct {
	word        string
	command     report.Command
	description string
}{
	{word: "verify", command: report.CommandVerify, description: "is this change good?"},
	{word: "measure", command: report.CommandMeasure, description: "how fast is it, on the project's named reference?"},
	{word: "release", command: report.CommandRelease, description: "build, sign, package, publish"},
	{word: "describe", command: report.CommandDescribe, description: "what this project checks and needs"},
	{word: "explain", command: report.CommandExplain, description: "a report in plain words"},
}

// wordPattern is a flag's name and a generator's word: small letters and digits, words joined by single dashes.
var wordPattern = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)

// invocation is what the arguments asked for. Parsing reads as far as it can past a problem, so a refused
// run still knows its command and where its report goes, and can write a report that says Refused.
type invocation struct {
	// command is empty when the arguments name no command this package knows.
	command report.Command
	word    string
	// held is the project's command, nil for describe, explain and a command the project doesn't hold.
	held *Command
	help bool
	// reportDestination is nil when no --report was given.
	reportDestination *string
	// flags are the flags given, each name to its value, empty for a switch.
	flags map[string]string
	// steps are the steps a verify was asked to run alone, through --step, in the order given; nil runs every step.
	steps []string
	// all is true when --all was given. It is kept apart from flags, which a key names, since --all is no part of any
	// key: a green verdict means every test passed either way.
	all bool
	// path is explain's argument, the report to read; empty when none was given.
	path string
	// commandProblem is why the command can't run at all; argumentProblem is the first argument refused.
	commandProblem  error
	argumentProblem error
}

// commandFlags are every flag a command takes: its project's own and the ones release reads. --report and
// --help are taken by every command and handled apart.
func commandFlags(command report.Command, held *Command) []Flag {
	var flags []Flag
	if command == report.CommandRelease {
		flags = append(flags,
			Flag{Name: flagVersion, TakesValue: true, Help: "the version this release publishes, which it needs"},
			Flag{Name: flagDryRun, Help: "do every step but Publish, recording Publish Skipped"},
		)
	}
	if held != nil {
		flags = append(flags, held.Flags...)
	}
	return flags
}

// heldCommand is the project's own Command for a report's command, nil when it doesn't hold it.
func heldCommand(project Project, command report.Command) *Command {
	switch command {
	case report.CommandVerify:
		return project.Verify
	case report.CommandMeasure:
		return project.Measure
	case report.CommandRelease:
		return project.Release
	}
	return nil
}

// parseArguments reads a command and then its flags. Every flag takes --name value or --name=value, a switch
// takes --name alone, and an argument no flag names is refused, naming it, never ignored.
func parseArguments(project Project, arguments []string) invocation {
	parsed := invocation{flags: map[string]string{}}
	if len(arguments) == 0 {
		parsed.commandProblem = errors.New("no command was given; name one of " + commandList(project))
		return parsed
	}
	if arguments[0] == "--"+flagHelp {
		parsed.help = true
		// With no command there is nothing for another argument to belong to, and help that passed over it
		// would tell a person it was taken.
		if len(arguments) > 1 {
			parsed.commandProblem = fmt.Errorf("--help with no command takes nothing beside it, and was given %q; name the command first, as steward <command> --help", arguments[1])
		}
		return parsed
	}
	parsed.word = arguments[0]
	for _, known := range commandWords {
		if known.word == arguments[0] {
			parsed.command = known.command
		}
	}
	if parsed.command == "" {
		parsed.commandProblem = fmt.Errorf("%q is no command; name one of %s", arguments[0], commandList(project))
		return parsed
	}
	if parsed.command != report.CommandDescribe && parsed.command != report.CommandExplain {
		parsed.held = heldCommand(project, parsed.command)
		if parsed.held == nil {
			parsed.commandProblem = fmt.Errorf("this project doesn't hold %s", parsed.word)
		}
	}

	flags := commandFlags(parsed.command, parsed.held)
	refuse := func(problem error) {
		if parsed.argumentProblem == nil {
			parsed.argumentProblem = problem
		}
	}
	remaining := arguments[1:]
	for index := 0; index < len(remaining); index++ {
		argument := remaining[index]
		if !strings.HasPrefix(argument, "--") {
			// Explain alone takes an argument that isn't a flag: the report to read.
			if parsed.command == report.CommandExplain && parsed.path == "" && argument != "" && !strings.HasPrefix(argument, "-") {
				parsed.path = argument
				continue
			}
			refuse(fmt.Errorf("%s doesn't take the argument %q", parsed.word, argument))
			continue
		}
		name, value, hasValue := strings.Cut(strings.TrimPrefix(argument, "--"), "=")
		takesValue, known := false, false
		// Verify alone takes --step, so on another command it is an argument like any the command doesn't know.
		namesStep := name == flagStep && parsed.command == report.CommandVerify
		// --all is a switch of the commands that take it, and an argument like any other on the rest.
		namesAll := name == flagAll && takesAll(parsed.command)
		switch {
		case name == flagHelp, namesAll:
			known = true
		case name == flagReport, namesStep:
			known, takesValue = true, true
		default:
			for _, flag := range flags {
				if flag.Name == name {
					known, takesValue = true, flag.TakesValue
				}
			}
		}
		if !known {
			refuse(fmt.Errorf("%s doesn't take the argument %q", parsed.word, argument))
			continue
		}
		if !takesValue && hasValue {
			refuse(fmt.Errorf("--%s takes no value, and was given %q", name, value))
			continue
		}
		if takesValue && !hasValue {
			if index+1 >= len(remaining) {
				refuse(fmt.Errorf("--%s needs a value", name))
				continue
			}
			index++
			value = remaining[index]
		}
		if takesValue && value == "" {
			refuse(fmt.Errorf("--%s was given an empty value", name))
			continue
		}
		if name == flagHelp {
			parsed.help = true
			continue
		}
		if namesAll {
			if parsed.all {
				refuse(fmt.Errorf("--%s was given twice", name))
				continue
			}
			parsed.all = true
			continue
		}
		if name == flagReport {
			if parsed.reportDestination != nil {
				refuse(fmt.Errorf("--%s was given twice", name))
				continue
			}
			parsed.reportDestination = new(value)
			continue
		}
		if namesStep {
			if slices.Contains(parsed.steps, value) {
				refuse(fmt.Errorf("--%s %q was given twice", name, value))
				continue
			}
			parsed.steps = append(parsed.steps, value)
			continue
		}
		if _, given := parsed.flags[name]; given {
			refuse(fmt.Errorf("--%s was given twice", name))
			continue
		}
		parsed.flags[name] = value
	}
	// Explain reads a report, so one given none is refused, pointing at describe, which prints the project's declaration.
	// Asking for help reads no report, and needs none.
	if parsed.command == report.CommandExplain && !parsed.help && parsed.path == "" {
		refuse(errors.New("explain reads a report and was given none; steward describe prints this project's declaration"))
	}
	// Publishing can't be taken back, so release names the version it publishes before any step runs. Asking
	// for help runs no step, and needs no version.
	if parsed.command == report.CommandRelease && parsed.held != nil && !parsed.help {
		if _, given := parsed.flags[flagVersion]; !given {
			refuse(errors.New("release needs --version, naming the version it publishes"))
		}
	}
	return parsed
}

// commandList names every command a person may type first: the standard ones, then the project's own by their first
// words.
func commandList(project Project) string {
	list := strings.Join(standardWords(), ", ")
	if len(project.Commands) == 0 {
		return list
	}
	own := make([]string, len(project.Commands))
	for index, command := range project.Commands {
		own[index] = command.Name
	}
	return list + ", or one of the project's own: " + strings.Join(own, ", ")
}

// validateProject refuses a project whose declaration a report couldn't hold or a person couldn't call: an input the
// library reads itself, a step with no name, a name used twice or one of the library's own steps', a phase outside the
// contract's set, a step with nothing to run, a step whose declared reads stepReadsProblem refuses, a flag whose name is
// malformed, repeated or already taken, generators generatorsProblem refuses, the project's own commands
// projectCommandsProblem refuses, or caches or secret patterns a declaration couldn't hold (cachesProblem,
// secretsProblem).
func validateProject(project Project) error {
	for _, input := range project.Inputs {
		if slices.Contains(stewardVariables, input) || slices.Contains(libraryVariables, input) {
			return fmt.Errorf("the project declares the input %s, which the library reads itself and names in every declaration, so a project reads it through the library's helpers", input)
		}
	}
	for _, known := range commandWords {
		held := heldCommand(project, known.command)
		if held == nil {
			continue
		}
		names := map[string]bool{}
		for index, step := range held.Steps {
			switch {
			case step.Name == "":
				return fmt.Errorf("the project's %s step %d has no name", known.word, index+1)
			case step.Name == FirstParentStepName, step.Name == GeneratedStepName, step.Name == SecretsStepName:
				return fmt.Errorf("the project's %s names a step %s, which is the library's own step's name", known.word, step.Name)
			case names[step.Name]:
				return fmt.Errorf("the project's %s names two steps %q, and a report holds each name once", known.word, step.Name)
			case phaseIndex(step.Phase) < 0:
				return fmt.Errorf("the project's %s step %q has the phase %q, which isn't one of the contract's", known.word, step.Name, step.Phase)
			case step.Run == nil:
				return fmt.Errorf("the project's %s step %q has nothing to run", known.word, step.Name)
			case step.Alongside && step.Phase == report.PhaseMeasure:
				return fmt.Errorf("the project's %s step %q runs alongside others in the Measure phase, and a number taken while other steps share the cores is noise", known.word, step.Name)
			}
			if problem := stepReadsProblem(project, known.word, step); problem != nil {
				return problem
			}
			names[step.Name] = true
		}
		flagNames := map[string]bool{flagReport: true, flagHelp: true}
		if known.command == report.CommandVerify {
			flagNames[flagStep] = true
		}
		if takesAll(known.command) {
			flagNames[flagAll] = true
		}
		if known.command == report.CommandRelease {
			flagNames[flagVersion], flagNames[flagDryRun] = true, true
		}
		for _, flag := range held.Flags {
			switch {
			case !wordPattern.MatchString(flag.Name):
				return fmt.Errorf("the project's %s flag %q isn't a flag's name: small letters and digits, joined by dashes, given without its leading dashes", known.word, flag.Name)
			case flagNames[flag.Name]:
				return fmt.Errorf("the project's %s flag --%s is taken already, by %s itself or by another of the project's flags", known.word, flag.Name, known.word)
			}
			flagNames[flag.Name] = true
		}
	}
	if problem := generatorsProblem(project.Generators); problem != nil {
		return problem
	}
	if problem := projectCommandsProblem(project.Commands); problem != nil {
		return problem
	}
	if problem := cachesProblem(project.Caches); problem != nil {
		return problem
	}
	if problem := secretsProblem(project.Secrets); problem != nil {
		return problem
	}
	return checkToolchainVersions(project)
}

// writeHelp says what each standard command the project holds does and, in a list of their own, each of its own
// commands and groups by its first word, or what one command does and every flag it takes.
func writeHelp(destination io.Writer, project Project, parsed invocation) {
	if parsed.command == "" {
		// Both lists line up on one column, so the project's own commands read beside the standard ones and apart.
		width := 10
		for _, command := range project.Commands {
			width = max(width, utf8.RuneCountInString(plain(command.Name)))
		}
		fmt.Fprintf(destination, "steward <command> [flags]\n\n")
		for _, known := range commandWords {
			if known.command == report.CommandDescribe || known.command == report.CommandExplain || heldCommand(project, known.command) != nil {
				fmt.Fprintf(destination, "  %-*s %s\n", width, known.word, known.description)
			}
		}
		// Generate is held by a project holding a generator, and every steward gives run, for which a project declares
		// nothing.
		if len(project.Generators) > 0 {
			fmt.Fprintf(destination, "\nThe standard commands that judge nothing:\n  %-*s %s\n", width, generateWord, generateDescription)
		} else {
			fmt.Fprintf(destination, "\nThe standard command that judges nothing:\n")
		}
		fmt.Fprintf(destination, "  %-*s %s\n", width, runWord, runDescription)
		if len(project.Commands) > 0 {
			fmt.Fprintf(destination, "\nThe project's own commands, which give no verdict:\n")
			for _, command := range project.Commands {
				fmt.Fprintf(destination, "  %-*s %s\n", width, plain(command.Name), plain(command.Description))
			}
		}
		fmt.Fprintf(destination, "\nsteward <command> --help says what a command takes.\n")
		return
	}
	for _, known := range commandWords {
		if known.command != parsed.command {
			continue
		}
		usage := "steward " + known.word + " [flags]"
		if known.command == report.CommandExplain {
			usage = "steward explain <report> [flags]"
		}
		fmt.Fprintf(destination, "%s\n\n%s\n", usage, capitalized(known.description))
		if known.command == report.CommandExplain {
			fmt.Fprintf(destination, "\nReads a report, a file or a log holding frames, and says in plain words what ran, what failed and\nwhy, and what was measured.\n")
		}
	}
	// The steps are said as describe's declaration holds them, in the order they run, so help and describe
	// never tell a person two different things.
	for _, declared := range declarationOf(project).Commands {
		if declared.Command != parsed.command {
			continue
		}
		var steps strings.Builder
		describeSteps(&steps, declared.Steps)
		fmt.Fprintf(destination, "\nSteps, in order:\n%s", steps.String())
		if len(declared.Steps) == 0 {
			fmt.Fprintf(destination, "  none\n")
		}
	}
	fmt.Fprintf(destination, "\nFlags:\n")
	lines := [][2]string{{"--report <destination>", "where the report goes: Log prints it framed on standard output, a path writes\n" + strings.Repeat(" ", 30) + "it to that file; with none, framed when standard output isn't a terminal"}}
	if parsed.command == report.CommandVerify {
		lines = append(lines, [2]string{"--" + flagStep + " <name>", "run only the step named, given once a step; every other is Skipped, not asked"})
	}
	if takesAll(parsed.command) {
		lines = append(lines, [2]string{"--" + flagAll, "run every step and every test past the first failure, saying every one; the\n" + strings.Repeat(" ", 30) + "run still fails, and a measurement still measures only a run that passed"})
	}
	for _, flag := range commandFlags(parsed.command, parsed.held) {
		spelled := "--" + flag.Name
		if flag.TakesValue {
			spelled += " <value>"
		}
		lines = append(lines, [2]string{spelled, flag.Help})
	}
	lines = append(lines, [2]string{"--help", "say this, and run nothing"})
	for _, line := range lines {
		fmt.Fprintf(destination, "  %-26s  %s\n", line[0], line[1])
	}
}

func capitalized(text string) string {
	if text == "" {
		return text
	}
	return strings.ToUpper(text[:1]) + text[1:]
}
