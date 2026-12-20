package steward_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/system-inc/steward-go/source/pool"
	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// keptCommand is one of the project's own commands that keeps what it was handed each time it ran, from whatever
// goroutine ran it.
type keptCommand struct {
	command steward.ProjectCommand
	mutex   sync.Mutex
	seen    []commandSeen
}

// commandSeen is what one run of a kept command was handed.
type commandSeen struct {
	words       []string
	flags       map[string]string
	positionals map[string]string
	variables   map[string]string
}

// keeping is a command named name that keeps what it was handed and answers code, declared as declared says beside.
func keeping(name string, code int, declared steward.ProjectCommand) *keptCommand {
	kept := &keptCommand{}
	declared.Name = name
	if declared.Description == "" {
		declared.Description = "the " + name + " command"
	}
	declared.Run = func(commandContext *steward.ProjectCommandContext) int {
		seen := commandSeen{words: commandContext.Words, flags: map[string]string{}, positionals: map[string]string{}, variables: commandContext.Environment.Variables}
		for _, flag := range declared.Flags {
			if value, given := commandContext.Flag(flag.Name); given {
				seen.flags[flag.Name] = value
			}
		}
		for _, positional := range declared.Positionals {
			if value, given := commandContext.Positional(positional.Name); given {
				seen.positionals[positional.Name] = value
			}
		}
		kept.mutex.Lock()
		kept.seen = append(kept.seen, seen)
		kept.mutex.Unlock()
		return code
	}
	kept.command = declared
	return kept
}

// runs are what the kept command was handed, each time it ran, in order.
func (kept *keptCommand) runs() []commandSeen {
	kept.mutex.Lock()
	defer kept.mutex.Unlock()
	return slices.Clone(kept.seen)
}

// logsCommand is the command most cases run: --environment, which takes a value, --follow, a switch, the service to
// read, and the lines to read, which a person may leave out.
func logsCommand(code int) *keptCommand {
	return keeping("logs", code, steward.ProjectCommand{
		Flags: []steward.Flag{
			{Name: "environment", TakesValue: true, Help: "the environment to read"},
			{Name: "follow", Help: "keep reading as lines arrive"},
		},
		Positionals: []steward.Positional{
			{Name: "service", Help: "the service whose logs to read"},
			{Name: "lines", Help: "how many lines to read", Optional: true},
		},
	})
}

// group is a group named name holding commands, described as its word says. It holds an empty list rather than nil
// when given none, since nil Commands make a command and not a group.
func group(name string, commands ...steward.ProjectCommand) steward.ProjectCommand {
	return steward.ProjectCommand{Name: name, Description: "the " + name + " group", Commands: append([]steward.ProjectCommand{}, commands...)}
}

// ormGroup is the group most grouped cases run: migration, holding lock, which takes the database to lock, and
// generate, a standard command's word inside a group; and studio, a command orm holds itself.
func ormGroup(lock *keptCommand, generate *keptCommand) steward.ProjectCommand {
	return group("orm", group("migration", lock.command, generate.command), keeping("studio", 0, steward.ProjectCommand{}).command)
}

func lockCommand(code int) *keptCommand {
	return keeping("lock", code, steward.ProjectCommand{Positionals: []steward.Positional{{Name: "database", Help: "the database whose migrations to lock"}}})
}

// holding is a project holding verify and the commands given.
func holding(commands ...steward.ProjectCommand) steward.Project {
	project := verifyProject(step(&journal{}, "Tests", report.PhaseTest, nil))
	project.Commands = commands
	return project
}

// TestAProjectCommandRunsWithItsArguments runs one of the project's own commands by its word with the flags and
// positionals it declares, each spelling of a flag read the same, writes no report, and answers its own exit code.
func TestAProjectCommandRunsWithItsArguments(t *testing.T) {
	t.Parallel()
	for _, arguments := range [][]string{
		{"logs", "--environment", "staging", "--follow", "api"},
		{"logs", "api", "--environment=staging", "--follow"},
	} {
		logs := logsCommand(3)
		result := runCommand(t, holding(logs.command), setup{arguments: arguments})
		expectExit(t, result, 3)
		if result.stdout != "" || result.stderr != "" {
			t.Errorf("%v said\nstdout %q\nstderr %q", arguments, result.stdout, result.stderr)
		}
		runs := logs.runs()
		if len(runs) != 1 {
			t.Fatalf("%v ran the command %d times", arguments, len(runs))
		}
		if !slices.Equal(runs[0].words, []string{"logs"}) ||
			!maps.Equal(runs[0].flags, map[string]string{"environment": "staging", "follow": ""}) ||
			!maps.Equal(runs[0].positionals, map[string]string{"service": "api"}) {
			t.Errorf("%v handed the command %+v", arguments, runs[0])
		}
	}
	// The optional positional, given, is read by its name.
	logs := logsCommand(0)
	expectExit(t, runCommand(t, holding(logs.command), setup{arguments: []string{"logs", "api", "40"}}), 0)
	if runs := logs.runs(); len(runs) != 1 || !maps.Equal(runs[0].positionals, map[string]string{"service": "api", "lines": "40"}) {
		t.Errorf("handed the command %+v", runs)
	}
}

// TestAProjectCommandRunsWhateverRunsIt runs the project's own command under a runner's variables, since it gives no
// verdict for a run reason to change.
func TestAProjectCommandRunsWhateverRunsIt(t *testing.T) {
	t.Parallel()
	develop := keeping("develop", 0, steward.ProjectCommand{})
	result := runCommand(t, holding(develop.command), setup{arguments: []string{"develop"}, variables: map[string]string{"STEWARD_RUN_REASON": "Integrate"}})
	expectExit(t, result, 0)
	if len(develop.runs()) != 1 {
		t.Errorf("ran %d times", len(develop.runs()))
	}
}

// TestAProjectCommandsExitIsItsOwn passes the command's code through, and fails a code that is no exit code, saying
// so.
func TestAProjectCommandsExitIsItsOwn(t *testing.T) {
	t.Parallel()
	for _, code := range []int{0, 1, 2, 75, 255} {
		expectExit(t, runCommand(t, holding(keeping("develop", code, steward.ProjectCommand{}).command), setup{arguments: []string{"develop"}}), code)
	}
	for _, code := range []int{-1, 256} {
		result := runCommand(t, holding(keeping("develop", code, steward.ProjectCommand{}).command), setup{arguments: []string{"develop"}})
		expectExit(t, result, 1)
		if want := fmt.Sprintf("steward develop: the command answered %d, which is no exit code", code); !strings.Contains(result.stderr, want) {
			t.Errorf("standard error doesn't say %q:\n%s", want, result.stderr)
		}
	}
}

// TestAProjectCommandSaysItsHelp says what the command does and every argument it takes under --help, wherever it
// stands, needing none of the positionals it requires, and runs nothing.
func TestAProjectCommandSaysItsHelp(t *testing.T) {
	t.Parallel()
	for _, arguments := range [][]string{{"logs", "--help"}, {"logs", "api", "--help"}} {
		logs := logsCommand(0)
		result := runCommand(t, holding(logs.command), setup{arguments: arguments})
		expectExit(t, result, 0)
		want := "steward logs <service> [<lines>] [flags]\n\nThe logs command\n\nArguments:\n" +
			"  <service>                   the service whose logs to read\n" +
			"  <lines>                     how many lines to read\n\nFlags:\n" +
			"  --environment <value>       the environment to read\n" +
			"  --follow                    keep reading as lines arrive\n" +
			"  --help                      say this, and run nothing\n\n" +
			"One of the project's own commands: it gives no verdict and writes no report.\n"
		if result.stdout != want {
			t.Errorf("%v said:\n%s\nwant:\n%s", arguments, result.stdout, want)
		}
		if len(logs.runs()) != 0 {
			t.Errorf("%v ran the command", arguments)
		}
	}
}

// TestAProjectCommandRefusesWhatItDoesNotDeclare refuses, exit 2 and running nothing, an argument the command doesn't
// declare, --report among them, since it writes no report, a flag whose value is missing, empty or not taken, a flag
// given twice, and a required positional left out, naming each, beside --help too.
func TestAProjectCommandRefusesWhatItDoesNotDeclare(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		arguments []string
		says      string
	}{
		{"AFlagItDoesNotDeclare", []string{"api", "--verbose"}, `steward logs doesn't take the flag "--verbose"`},
		{"TheReport", []string{"api", "--report", "Log"}, `steward logs doesn't take the flag "--report"`},
		{"AShortFlag", []string{"api", "-f"}, `steward logs doesn't take the argument "-f"`},
		{"APositionalPastItsOwn", []string{"api", "40", "more"}, `steward logs doesn't take the argument "more"`},
		{"ARequiredPositionalLeftOut", []string{"--follow"}, "steward logs needs <service>: the service whose logs to read"},
		{"AValueMissing", []string{"api", "--environment"}, "--environment needs a value"},
		{"AValueEmpty", []string{"api", "--environment="}, "--environment was given an empty value"},
		{"AValueGivenASwitch", []string{"api", "--follow=yes"}, `--follow takes no value, and was given "yes"`},
		{"AFlagTwice", []string{"api", "--follow", "--follow"}, "--follow was given twice"},
		{"AnUndeclaredFlagBesideHelp", []string{"--help", "--verbose"}, `steward logs doesn't take the flag "--verbose"`},
		{"AValueGivenHelp", []string{"--help=yes"}, `--help takes no value, and was given "yes"`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			logs := logsCommand(0)
			result := runCommand(t, holding(logs.command), setup{arguments: append([]string{"logs"}, row.arguments...)})
			expectExit(t, result, 2)
			if want := "steward logs: refused: " + row.says; !strings.Contains(result.stderr, want) {
				t.Errorf("standard error doesn't say %q:\n%s", want, result.stderr)
			}
			if result.stdout != "" || len(logs.runs()) != 0 {
				t.Errorf("a refusal said %q and ran %d times", result.stdout, len(logs.runs()))
			}
		})
	}
}

// TestAGroupRunsACommandByItsWords reaches a command through the groups that hold it, handing it the arguments after
// its words, and a word inside a group may be a standard command's, since only a first word stands where a runner
// expects a verdict.
func TestAGroupRunsACommandByItsWords(t *testing.T) {
	t.Parallel()
	lock, generate := lockCommand(4), keeping("generate", 0, steward.ProjectCommand{})
	project := holding(ormGroup(lock, generate))
	result := runCommand(t, project, setup{arguments: []string{"orm", "migration", "lock", "main"}})
	expectExit(t, result, 4)
	if runs := lock.runs(); len(runs) != 1 || !slices.Equal(runs[0].words, []string{"orm", "migration", "lock"}) || !maps.Equal(runs[0].positionals, map[string]string{"database": "main"}) {
		t.Errorf("lock was handed %+v", runs)
	}
	if result.stdout != "" {
		t.Errorf("standard output holds %q", result.stdout)
	}
	expectExit(t, runCommand(t, project, setup{arguments: []string{"orm", "migration", "generate"}}), 0)
	if len(generate.runs()) != 1 {
		t.Errorf("generate inside the group ran %d times", len(generate.runs()))
	}
	refused := runCommand(t, project, setup{arguments: []string{"orm", "migration", "lock", "main", "--follow"}})
	expectExit(t, refused, 2)
	if !strings.Contains(refused.stderr, `steward orm migration lock: refused: steward orm migration lock doesn't take the flag "--follow"`) {
		t.Errorf("standard error doesn't name the command by its words:\n%s", refused.stderr)
	}
}

// TestAGroupSaysWhatItHolds lists what a group holds under --help, each by its word with what it does, at every level,
// and a command's --help under its full words, running nothing.
func TestAGroupSaysWhatItHolds(t *testing.T) {
	t.Parallel()
	lock := lockCommand(0)
	project := holding(ormGroup(lock, keeping("generate", 0, steward.ProjectCommand{})))
	orm := runCommand(t, project, setup{arguments: []string{"orm", "--help"}})
	expectExit(t, orm, 0)
	if want := "steward orm <subcommand>\n\nThe orm group\n\nSubcommands:\n" +
		"  migration  the migration group\n  studio     the studio command\n\n" +
		"steward orm <subcommand> --help says what each takes.\n"; orm.stdout != want {
		t.Errorf("orm --help said:\n%s\nwant:\n%s", orm.stdout, want)
	}
	migration := runCommand(t, project, setup{arguments: []string{"orm", "migration", "--help"}})
	expectExit(t, migration, 0)
	if want := "Subcommands:\n  lock       the lock command\n  generate   the generate command\n"; !strings.Contains(migration.stdout, want) {
		t.Errorf("orm migration --help doesn't say %q:\n%s", want, migration.stdout)
	}
	command := runCommand(t, project, setup{arguments: []string{"orm", "migration", "lock", "--help"}})
	expectExit(t, command, 0)
	if !strings.HasPrefix(command.stdout, "steward orm migration lock <database> [flags]\n") || !strings.Contains(command.stdout, "gives no verdict and writes no report") {
		t.Errorf("orm migration lock --help said:\n%s", command.stdout)
	}
	if len(lock.runs()) != 0 {
		t.Errorf("help ran lock")
	}
}

// TestAGroupRefusesWhatItDoesNotHold refuses, exit 2 and running nothing, a group given a word it doesn't hold, a flag,
// nothing, or --help with anything beside it, naming what it was given and what it holds.
func TestAGroupRefusesWhatItDoesNotHold(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		arguments []string
		says      string
	}{
		{"AWordItDoesNotHold", []string{"orm", "nope"}, `steward orm: refused: steward orm has no subcommand "nope"; its subcommands are migration, studio. Usage: steward orm <subcommand>` + "\n"},
		{"Nothing", []string{"orm"}, "steward orm: refused: steward orm was given no subcommand; its subcommands are migration, studio. Usage: steward orm <subcommand>\n"},
		{"AFlag", []string{"orm", "migration", "--follow=yes"}, `steward orm migration: refused: steward orm migration doesn't take the flag "--follow"; its subcommands are lock, generate. Usage: steward orm migration <subcommand>` + "\n"},
		{"HelpWithAWordBesideIt", []string{"orm", "--help", "migration"}, `steward orm: refused: steward orm --help takes nothing beside it, and was given "migration"; its subcommands are migration, studio. Usage: steward orm <subcommand>` + "\n"},
		{"OneSubcommand", []string{"solo"}, "steward solo: refused: steward solo was given no subcommand; its one subcommand is only. Usage: steward solo <subcommand>\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			lock := lockCommand(0)
			project := holding(ormGroup(lock, keeping("generate", 0, steward.ProjectCommand{})), group("solo", keeping("only", 0, steward.ProjectCommand{}).command))
			result := runCommand(t, project, setup{arguments: row.arguments})
			expectExit(t, result, 2)
			if result.stderr != row.says || result.stdout != "" {
				t.Errorf("said\nstdout %q\nstderr %q\nwant stderr %q", result.stdout, result.stderr, row.says)
			}
			if len(lock.runs()) != 0 {
				t.Errorf("lock ran")
			}
		})
	}
}

// TestHelpListsTheProjectsOwnCommandsApart lists the project's own commands and groups by their first words under
// --help with no command, in a list of their own after the standard commands, lined up with them.
func TestHelpListsTheProjectsOwnCommandsApart(t *testing.T) {
	t.Parallel()
	project := holding(keeping("develop", 0, steward.ProjectCommand{}).command, ormGroup(lockCommand(0), keeping("generate", 0, steward.ProjectCommand{})))
	result := runCommand(t, project, setup{arguments: []string{"--help"}})
	expectExit(t, result, 0)
	want := "  run        any command, under the machine's shared budget\n\n" +
		"The project's own commands, which give no verdict:\n  develop    the develop command\n  orm        the orm group\n\n" +
		"steward <command> --help says what a command takes.\n"
	if !strings.HasSuffix(result.stdout, want) {
		t.Errorf("--help said:\n%s\nwant it to end:\n%s", result.stdout, want)
	}
	none := runCommand(t, holding(), setup{arguments: []string{"--help"}})
	if strings.Contains(none.stdout, "The project's own commands") {
		t.Errorf("--help of a project holding none lists them:\n%s", none.stdout)
	}
	unknown := runCommand(t, project, setup{arguments: []string{"nope"}})
	expectExit(t, unknown, 2)
	if want := `"nope" is no command; name one of verify, test, measure, release, describe, explain, generate, run, or one of the project's own: develop, orm`; !strings.Contains(unknown.stderr, want) {
		t.Errorf("standard error doesn't say %q:\n%s", want, unknown.stderr)
	}
}

// TestDescribeNamesTheProjectsOwnCommands names each of the project's own commands in describe's declaration by its
// full words, joined by single spaces, with what it does, in the order help says them, and in its words; a project
// holding none names none.
func TestDescribeNamesTheProjectsOwnCommands(t *testing.T) {
	t.Parallel()
	project := holding(keeping("develop", 0, steward.ProjectCommand{}).command, ormGroup(lockCommand(0), keeping("generate", 0, steward.ProjectCommand{})))
	result := runCommand(t, project, setup{arguments: []string{"describe", "--report", "Log"}})
	expectExit(t, result, 0)
	declaration := readLog(t, result).Objects[1].Object.(report.Declaration)
	want := []report.DeclaredProjectCommand{
		{Name: "develop", Description: "the develop command"},
		{Name: "orm migration lock", Description: "the lock command"},
		{Name: "orm migration generate", Description: "the generate command"},
		{Name: "orm studio", Description: "the studio command"},
	}
	if !slices.Equal(declaration.ProjectCommands, want) {
		t.Errorf("the declaration names %v, want %v", declaration.ProjectCommands, want)
	}
	if words := "The project's own commands, which give no verdict:\n  develop                 the develop command\n  orm migration lock      the lock command\n"; !strings.Contains(result.stdout, words) {
		t.Errorf("describe's words don't say %q:\n%s", words, result.stdout)
	}
	none := runCommand(t, holding(), setup{arguments: []string{"describe", "--report", "Log"}})
	expectExit(t, none, 0)
	if declared := readLog(t, none).Objects[1].Object.(report.Declaration); declared.ProjectCommands != nil {
		t.Errorf("a project holding none declares %v", declared.ProjectCommands)
	}
}

// runCommandOnPool runs a project through Run with its pool on host, the variables given and standard output a
// terminal or not.
func runCommandOnPool(t *testing.T, project steward.Project, arguments []string, variables map[string]string, terminal bool, host pool.Host) ran {
	t.Helper()
	var stdout, stderr bytes.Buffer
	exit := steward.Run(project, arguments, steward.Environment{
		StandardOutput:           &stdout,
		StandardError:            &stderr,
		Variables:                variables,
		WorkingDirectory:         t.TempDir(),
		StandardOutputIsTerminal: terminal,
		Now:                      fakeClock(),
		Pool:                     host,
	})
	return ran{exit: exit, stdout: stdout.String(), stderr: stderr.String()}
}

// TestAProjectCommandTakesThePoolAtThePersonsRung takes the machine's pool for a command's heavy work at
// STEWARD_PRIORITY's rung when a runner set it, or else Now at a terminal and Should elsewhere: the work runs at that
// rung's niceness inside the share, its variables holding the held mark and the cores, and every token is given back
// as it ends. Inside a parent's share it takes nothing, and a STEWARD_PRIORITY off the ladder refuses it, the work
// never run.
func TestAProjectCommandTakesThePoolAtThePersonsRung(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		variables map[string]string
		terminal  bool
		exit      int
		niceness  []int
		held      bool
		says      string
	}{
		{name: "AtATerminal", terminal: true, exit: 5, niceness: []int{0}, held: true},
		{name: "Elsewhere", exit: 5, niceness: []int{10}, held: true},
		{name: "TheVariableOverATerminal", variables: map[string]string{pool.VariablePriority: "Want"}, terminal: true, exit: 5, niceness: []int{15}, held: true},
		{name: "SortReadsAsShould", variables: map[string]string{pool.VariablePriority: "Sort"}, terminal: true, exit: 5, niceness: []int{10}, held: true},
		{name: "InsideAParentsShare", variables: map[string]string{pool.VariableTokenHeld: "Held", pool.VariableCores: "2"}, exit: 5},
		{name: "APriorityOffTheLadder", variables: map[string]string{pool.VariablePriority: "Soon"}, terminal: true, exit: 2, says: `steward build: refused: STEWARD_PRIORITY is "Soon"`},
		{name: "APoolVariableThatDoesNotRead", variables: map[string]string{pool.VariableTokens: "none"}, exit: 2, says: `steward build: refused: STEWARD_POOL_TOKENS is "none"`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			shared := newPoolRun(t)
			var handed map[string]string
			freeWhileWorking := -1
			build := steward.ProjectCommand{Name: "build", Description: "builds everything", Run: func(commandContext *steward.ProjectCommandContext) int {
				return commandContext.WithPoolShare("go build ./...", func(environment steward.Environment) int {
					handed = environment.Variables
					// Inside a parent's share no pool is opened, so there is none to look at.
					if row.held {
						freeWhileWorking = freeOf(t, shared.onDisk(1))
					}
					return 5
				})
			}}
			variables := map[string]string{}
			maps.Copy(variables, row.variables)
			result := runCommandOnPool(t, holding(build), []string{"build"}, variables, row.terminal, shared.host)
			expectExit(t, result, row.exit)
			if row.says != "" && !strings.Contains(result.stderr, row.says) {
				t.Errorf("standard error doesn't say %q:\n%s", row.says, result.stderr)
			}
			if got := shared.niceness.list(); !slices.Equal(got, row.niceness) {
				t.Errorf("its niceness was asked for as %v, want %v", got, row.niceness)
			}
			switch {
			case row.exit == 2 && handed != nil:
				t.Errorf("refused work ran with %v", handed)
			case row.held && (handed[pool.VariableTokenHeld] != "Held" || handed[pool.VariableCores] != "4" || freeWhileWorking != 0):
				t.Errorf("the work ran with %v and %d tokens free", handed, freeWhileWorking)
			case row.held && freeOf(t, shared.onDisk(1)) != 1:
				t.Errorf("the token wasn't given back")
			case !row.held && row.exit != 2 && handed[pool.VariableCores] != "2":
				t.Errorf("inside a parent's share the work ran with %v", handed)
			}
		})
	}
}

// TestAProjectCommandInsideAShareThatNamesNoCoresTakesItsProcessors hands a command's heavy work, inside a parent's
// share that names no cores, the processors the steward is given as its cores beside the parent's held mark, for each
// share it takes, and says so once on standard error, taking nothing of the pool.
func TestAProjectCommandInsideAShareThatNamesNoCoresTakesItsProcessors(t *testing.T) {
	t.Parallel()
	shared := newPoolRun(t)
	var handed []map[string]string
	build := steward.ProjectCommand{Name: "build", Description: "builds everything", Run: func(commandContext *steward.ProjectCommandContext) int {
		for _, what := range []string{"go build ./...", "go install ./..."} {
			if code := commandContext.WithPoolShare(what, func(environment steward.Environment) int {
				handed = append(handed, environment.Variables)
				return 0
			}); code != 0 {
				return code
			}
		}
		return 0
	}}
	result := runCommandOnPool(t, holding(build), []string{"build"}, map[string]string{pool.VariableTokenHeld: "Held"}, false, shared.host)
	expectExit(t, result, 0)
	want := map[string]string{pool.VariableTokenHeld: "Held", pool.VariableCores: "4"}
	if len(handed) != 2 || !maps.Equal(handed[0], want) || !maps.Equal(handed[1], want) {
		t.Errorf("the work ran with %v, want %v twice", handed, want)
	}
	if says := "steward build: runs inside a share another run holds, which names no cores (STEWARD_POOL_CORES is unset), so as wide as the 4 processors it is given\n"; result.stderr != says {
		t.Errorf("it said %q, want %q", result.stderr, says)
	}
	if _, failure := os.Stat(shared.host.Directory); !os.IsNotExist(failure) || len(shared.niceness.list()) != 0 {
		t.Errorf("the pool was made (%v) or niceness asked for (%v)", failure, shared.niceness.list())
	}
}

// TestTheRetiredNameRefusalComesFirstForProjectCommands refuses a steward started with a retired variable before
// anything else, for the project's own commands and groups and their help as for an unknown word, running nothing.
func TestTheRetiredNameRefusalComesFirstForProjectCommands(t *testing.T) {
	t.Parallel()
	for _, arguments := range [][]string{{"logs", "api"}, {"logs", "--help"}, {"logs"}, {"orm", "--help"}, {"orm", "nope"}, {"nope"}, {"--help"}} {
		logs, lock := logsCommand(0), lockCommand(0)
		project := holding(logs.command, ormGroup(lock, keeping("generate", 0, steward.ProjectCommand{})))
		result := runCommand(t, project, setup{arguments: arguments, variables: map[string]string{"STEWARD_EVENT": "Land"}})
		expectExit(t, result, 2)
		if !strings.Contains(result.stderr, "refused: STEWARD_EVENT is set, a name the contract retired for STEWARD_RUN_REASON") {
			t.Errorf("%v didn't refuse the retired name first:\n%s", arguments, result.stderr)
		}
		if result.stdout != "" || len(logs.runs()) != 0 || len(lock.runs()) != 0 {
			t.Errorf("%v said %q and ran a command", arguments, result.stdout)
		}
	}
}

// TestProjectCommandsThatDontReadAreRefused refuses, exit 2 and running nothing, a project whose own commands a person
// couldn't call or a declaration couldn't hold, on every run of its steward: a standard command, its help, and the
// project's own command.
func TestProjectCommandsThatDontReadAreRefused(t *testing.T) {
	t.Parallel()
	command := func(name string) steward.ProjectCommand { return keeping(name, 0, steward.ProjectCommand{}).command }
	withFlags := func(flags ...steward.Flag) steward.ProjectCommand {
		declared := command("logs")
		declared.Flags = flags
		return declared
	}
	withPositionals := func(positionals ...steward.Positional) steward.ProjectCommand {
		declared := command("logs")
		declared.Positionals = positionals
		return declared
	}
	sixtyFive := make([]steward.ProjectCommand, report.ProjectCommandsBound+1)
	for index := range sixtyFive {
		sixtyFive[index] = command(fmt.Sprintf("command-%d", index))
	}
	runningGroup := group("orm", command("studio"))
	runningGroup.Run = func(*steward.ProjectCommandContext) int { return 0 }
	for _, row := range []struct {
		name     string
		commands []steward.ProjectCommand
		says     string
	}{
		{"ANameOutsideTheGrammar", []steward.ProjectCommand{command("Deploy")}, `the project's command "Deploy" isn't named as a command is`},
		{"AWordOutsideTheGrammarInAGroup", []steward.ProjectCommand{group("orm", command("migration lock"))}, `the project's command "orm migration lock" isn't named as a command is`},
		{"AStandardCommandsWord", []steward.ProjectCommand{command("describe")}, "the project's command describe has a standard command's name, and one of the project's own never stands where a runner expects a verdict"},
		{"Run", []steward.ProjectCommand{command("run")}, "the project's command run has a standard command's name"},
		{"Generate", []steward.ProjectCommand{command("generate")}, "the project's command generate has a standard command's name"},
		{"AGroupNamedAsAStandardCommand", []steward.ProjectCommand{group("verify", command("again"))}, "the project's group verify has a standard command's name"},
		{"AGroupNamedRun", []steward.ProjectCommand{group("run", command("tests"))}, "the project's group run has a standard command's name"},
		{"ANameUsedTwice", []steward.ProjectCommand{command("logs"), command("logs")}, "the project names two commands logs"},
		{"ANameUsedTwiceInAGroup", []steward.ProjectCommand{group("orm", command("lock"), command("lock"))}, "the project's group orm names two commands lock"},
		{"AGroupHoldingNone", []steward.ProjectCommand{group("orm")}, "the project's group orm holds no command"},
		{"AGroupWhoseDescriptionSaysNothing", []steward.ProjectCommand{{Name: "orm", Commands: []steward.ProjectCommand{command("studio")}}}, "the project's group orm has no description"},
		{"ADescriptionThatSaysNothing", []steward.ProjectCommand{{Name: "logs", Description: " ", Run: func(*steward.ProjectCommandContext) int { return 0 }}}, "the project's command logs has no description"},
		{"AGroupThatRuns", []steward.ProjectCommand{runningGroup}, "the project's group orm holds commands and runs nothing itself"},
		{"NothingToRun", []steward.ProjectCommand{{Name: "logs", Description: "x"}}, "the project's command logs has nothing to run"},
		{"MoreThanADeclarationHolds", []steward.ProjectCommand{group("many", sixtyFive...)}, "the project holds 65 commands of its own, and a declaration holds at most 64"},
		{"AFlagNamedHelp", []steward.ProjectCommand{withFlags(steward.Flag{Name: "help", Help: "a second help"})}, "the project's command logs flag --help is taken already"},
		{"AFlagNamedTwice", []steward.ProjectCommand{withFlags(steward.Flag{Name: "follow"}, steward.Flag{Name: "follow"})}, "the project's command logs flag --follow is taken already"},
		{"AFlagOutsideTheGrammar", []steward.ProjectCommand{withFlags(steward.Flag{Name: "--follow"})}, `the project's command logs flag "--follow" isn't a flag's name`},
		{"APositionalOutsideTheGrammar", []steward.ProjectCommand{withPositionals(steward.Positional{Name: "Service"})}, `the project's command logs positional "Service" isn't named as a flag is`},
		{"APositionalNamedTwice", []steward.ProjectCommand{withPositionals(steward.Positional{Name: "service"}, steward.Positional{Name: "service"})}, "the project's command logs names two positionals <service>"},
		{"ARequiredPositionalAfterAnOptionalOne", []steward.ProjectCommand{withPositionals(steward.Positional{Name: "lines", Optional: true}, steward.Positional{Name: "service"})}, "the project's command logs positional <service> is required and follows the optional <lines>"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			for _, arguments := range [][]string{{"verify"}, {"describe"}, {"--help"}, {"verify", "--help"}, {"run", "--", "true"}, {row.commands[0].Name}} {
				result := runCommand(t, holding(row.commands...), setup{arguments: arguments})
				expectExit(t, result, 2)
				if !strings.Contains(result.stderr, row.says) {
					t.Errorf("%v's standard error doesn't say %q:\n%s", arguments, row.says, result.stderr)
				}
			}
		})
	}
}

// TestAProjectCommandRunsAToolPassedThrough runs a program for one of the project's own commands through
// ProjectCommandContext.RunTool: from the directory under the root it names, with the steward's variables and its own
// set over them, its words on the steward's streams as it wrote them, or its standard output to the writer the tool
// names, and its own exit answered. A signal's stop answers 128 and the signal, a program not on the path is NotNow,
// one that can't be started 126, and a directory outside the root is refused, each said under the command's words.
func TestAProjectCommandRunsAToolPassedThrough(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		tool      steward.Tool
		exit      steward.ToolExit
		startFail error
		notFound  bool
		want      int
		stdout    string
		stderr    string
		kept      string
	}{
		{name: "ItsOwnExit", tool: steward.Tool{Name: "go", Arguments: []string{"version"}, Directory: "tools", Variables: map[string]string{"EXTRA": "1"}}, exit: steward.ToolExit{Code: 3}, want: 3, stdout: "said on standard output\n", stderr: "said on standard error\n"},
		{name: "ItsStandardOutputKept", tool: steward.Tool{Name: "go", Arguments: []string{"version"}, Directory: "tools", Variables: map[string]string{"EXTRA": "1"}}, want: 0, stderr: "said on standard error\n", kept: "said on standard output\n"},
		{name: "StoppedByASignal", tool: steward.Tool{Name: "go", Arguments: []string{"version"}}, exit: steward.ToolExit{Code: -1, Signal: 9}, want: 137, stdout: "said on standard output\n", stderr: "said on standard error\n"},
		{name: "NotOnThePath", tool: steward.Tool{Name: "go"}, notFound: true, want: 75, stderr: "steward tool: not now: go isn't on the path, and this command needs it: the box's gap\n"},
		{name: "NotStarted", tool: steward.Tool{Name: "go"}, startFail: errors.New("exec format error"), want: 126, stderr: "steward tool: go can't be started: exec format error\n"},
		{name: "OutsideTheRoot", tool: steward.Tool{Name: "go", Directory: "../elsewhere"}, want: 2, stderr: "steward tool: refused: go runs in a directory relative to the project's root, and was given \"../elsewhere\"\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			directory := t.TempDir()
			var handed steward.ToolCommand
			tools := steward.ToolRunner{
				Find: func(name string) (string, error) {
					if row.notFound {
						return "", exec.ErrNotFound
					}
					return "/fake/bin/" + name, nil
				},
				Run: func(cancel context.Context, command steward.ToolCommand) (steward.ToolExit, error) {
					handed = command
					if row.startFail != nil {
						return steward.ToolExit{Code: -1}, row.startFail
					}
					_, _ = command.StandardOutput.Write([]byte("said on standard output\n"))
					_, _ = command.StandardError.Write([]byte("said on standard error\n"))
					return row.exit, nil
				},
			}
			var kept bytes.Buffer
			tool := row.tool
			if row.kept != "" {
				tool.StandardOutput = &kept
			}
			command := steward.ProjectCommand{Name: "tool", Description: "runs a tool", Run: func(commandContext *steward.ProjectCommandContext) int {
				return commandContext.RunTool(commandContext.Environment, tool)
			}}
			result := runCommand(t, holding(command), setup{arguments: []string{"tool"}, directory: directory, tools: tools, variables: map[string]string{"FROM_STEWARD": "yes"}})
			expectExit(t, result, row.want)
			if result.stdout != row.stdout || result.stderr != row.stderr || kept.String() != row.kept {
				t.Errorf("said\nstdout %q\nstderr %q\nkept %q\nwant\nstdout %q\nstderr %q\nkept %q", result.stdout, result.stderr, kept.String(), row.stdout, row.stderr, row.kept)
			}
			if row.tool.Directory == "tools" {
				if want := filepath.Join(directory, "tools"); handed.Directory != want {
					t.Errorf("it ran in %s, want %s", handed.Directory, want)
				}
				if !slices.Contains(handed.Variables, "EXTRA=1") || !slices.Contains(handed.Variables, "FROM_STEWARD=yes") {
					t.Errorf("it ran with %q, want the steward's variables and its own", handed.Variables)
				}
			}
		})
	}
}
