package entry

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// Holds Problems to the entry the contract names, on small repositories written here whose `steward` is a `/bin/sh`
// script running a fake steward, the toolchain it needs, from a minimal `PATH`: a whole entry finds nothing, and each
// fault planted in one is found and named by the check it breaks.

// fakeStewardSource is a fake steward as a shell script: it says its help, refuses a command it doesn't hold or an
// argument explain doesn't take with 2, naming it as a real steward does, and answers explain with the framed report
// in reportFile. It fails every run whose variables hold a runner's own or whose `TMPDIR` isn't a directory in
// scratchParent, so a check that let either through finds every run broken.
func fakeStewardSource(reportFile string, scratchParent string) string {
	return `#!/bin/sh
if env | grep -q '^STEWARD_' || [ "$(dirname -- "${TMPDIR:-}")" != '` + scratchParent + `' ]; then
	echo "steward: run with a runner's variables, or a TMPDIR outside the scratch" >&2
	exit 1
fi
case "${1-}" in
--help)
	echo 'steward <command> [flags]'
	exit 0
	;;
explain) ;;
*)
	echo "steward: refused: \"${1-}\" is no command" >&2
	exit 2
	;;
esac
shift
while [ "$#" -gt 0 ]; do
	if [ "$1" = --report ] && [ "${2-}" = Log ]; then
		shift 2
		continue
	fi
	echo "steward: refused: steward explain doesn't take the argument \"$1\"" >&2
	exit 2
done
cat '` + reportFile + `'
`
}

// explainReport is the framed report a steward's explain prints on the log, from the library's own steward.
func explainReport(test *testing.T) []byte {
	test.Helper()
	var standardOutput bytes.Buffer
	var standardError bytes.Buffer
	project := steward.Project{Name: "example", Verify: &steward.Command{Steps: []steward.Step{
		{Name: "Tests", Phase: report.PhaseTest, Run: func(*steward.Context) error { return nil }},
	}}}
	exit := steward.Run(project, []string{"explain", "--report", "Log"}, steward.Environment{
		StandardOutput:   &standardOutput,
		StandardError:    &standardError,
		Variables:        map[string]string{},
		WorkingDirectory: test.TempDir(),
		Now:              func() time.Time { return time.Date(2026, time.December, 6, 12, 0, 0, 0, time.UTC) },
	})
	if exit != 0 {
		test.Fatalf("the library's explain exits %d:\n%s", exit, standardError.String())
	}
	return standardOutput.Bytes()
}

// fakeRepository is a repository written for one test: its root, where the check makes its scratch, beside the tree
// and never in it, and the variables each run starts from.
type fakeRepository struct {
	root          string
	scratchParent string
	environment   []string
}

// toolchainGuard is the line a whole entry opens with: a toolchain the box lacks is NotNow, said on standard error.
const toolchainGuard = `command -v fake-steward > /dev/null 2>&1 ||
	{ echo "steward: no fake-steward on PATH, the box's gap" >&2; exit 75; }`

// writeFakeRepository writes a repository whose root holds the entry body after `#!/bin/sh`, or no entry when body
// is nil, with the mode given. The fake steward, its toolchain, lives beside the tree on a `PATH` of its own, before
// links to the shell's tools it and the entries run, so the tree holds only the entry and a file of its own.
func writeFakeRepository(test *testing.T, body *string, permissions os.FileMode) fakeRepository {
	test.Helper()
	directory := test.TempDir()
	repository := fakeRepository{
		root:          filepath.Join(directory, "repository"),
		scratchParent: filepath.Join(directory, "scratch"),
	}
	toolchain, tools := filepath.Join(directory, "toolchain"), filepath.Join(directory, "tools")
	reportFile := filepath.Join(directory, "explain.log")
	for _, made := range []string{repository.root, repository.scratchParent, toolchain, tools} {
		if failure := os.Mkdir(made, 0o755); failure != nil {
			test.Fatal(failure)
		}
	}
	for _, program := range []string{"sh", "cat", "dirname", "env", "grep", "mkdir"} {
		found, failure := exec.LookPath(program)
		if failure != nil {
			test.Fatalf("%s isn't on this machine's PATH: %v", program, failure)
		}
		if failure := os.Symlink(found, filepath.Join(tools, program)); failure != nil {
			test.Fatal(failure)
		}
	}
	if failure := os.WriteFile(reportFile, explainReport(test), 0o644); failure != nil {
		test.Fatal(failure)
	}
	source := fakeStewardSource(reportFile, repository.scratchParent)
	if failure := os.WriteFile(filepath.Join(toolchain, "fake-steward"), []byte(source), 0o755); failure != nil {
		test.Fatal(failure)
	}
	readme := filepath.Join(repository.root, "README.md")
	if failure := os.WriteFile(readme, []byte("# A repository\n"), 0o644); failure != nil {
		test.Fatal(failure)
	}
	if body != nil {
		entry := filepath.Join(repository.root, "steward")
		if failure := os.WriteFile(entry, []byte("#!/bin/sh\n"+*body+"\n"), permissions); failure != nil {
			test.Fatal(failure)
		}
		// Written with the mode asked for whatever the process's umask, so a row's mode is the one it names.
		if failure := os.Chmod(entry, permissions); failure != nil {
			test.Fatal(failure)
		}
	}
	repository.environment = []string{"PATH=" + toolchain + string(os.PathListSeparator) + tools}
	return repository
}

// check runs Problems on the repository with the options given, its scratch and environment the repository's.
func (repository fakeRepository) check(test *testing.T, options Options) []Problem {
	test.Helper()
	options.TemporaryDirectory = repository.scratchParent
	if options.Environment == nil {
		options.Environment = repository.environment
	}
	problems, failure := Problems(repository.root, options)
	if failure != nil {
		test.Fatal(failure)
	}
	return problems
}

// wholeEntry is an entry that holds: it says its toolchain is missing when it is, and execs the steward with every
// argument as given.
var wholeEntry = toolchainGuard + "\nexec fake-steward \"$@\""

func TestAWholeEntryHoldsAndTheCheckLeavesNoScratchBehind(test *testing.T) {
	test.Parallel()
	repository := writeFakeRepository(test, &wholeEntry, 0o755)
	if problems := repository.check(test, Options{}); len(problems) > 0 {
		test.Errorf("a whole entry has problems: %+v", problems)
	}
	left, failure := os.ReadDir(repository.scratchParent)
	if failure != nil {
		test.Fatal(failure)
	}
	if len(left) > 0 {
		test.Errorf("the check left %v in its scratch", left)
	}
}

func TestARunnersVariablesNeverReachTheEntry(test *testing.T) {
	test.Parallel()
	repository := writeFakeRepository(test, &wholeEntry, 0o755)
	environment := append(slices.Clone(repository.environment), "STEWARD_EVENT=Land", "TMPDIR=/nowhere")
	if problems := repository.check(test, Options{Environment: environment}); len(problems) > 0 {
		test.Errorf("an entry run with a runner's variables has problems: %+v", problems)
	}
}

// faultRow is one fault planted in an entry: the checks that find it, in the order the check runs them, and words
// one of their messages holds.
type faultRow struct {
	name        string
	body        *string
	permissions os.FileMode
	checks      []Check
	part        string
}

// guarded is an entry body after the toolchain guard, so the fault planted is the one the row names.
func guarded(body string) *string {
	return new(toolchainGuard + "\n" + body)
}

var faultRows = []faultRow{
	{name: "NoEntry", permissions: 0o755, checks: []Check{CheckPresent}, part: "there is no steward at the root"},
	{
		name: "NotExecutable", body: &wholeEntry, permissions: 0o644,
		checks: []Check{CheckExecutable}, part: "its mode is 644",
	},
	{
		name: "EveryFailingExitTurnedInto1", body: guarded(`fake-steward "$@" || exit 1`), permissions: 0o755,
		checks: []Check{CheckUnknownCommand, CheckArguments},
		part:   "exited 1, where the steward refuses an unknown command with 2",
	},
	{
		name: "StandardOutputSwallowed", body: guarded(`exec fake-steward "$@" > /dev/null`), permissions: 0o755,
		checks: []Check{CheckHelp, CheckExplain}, part: "printed no report that reads on standard output",
	},
	{
		name: "StandardErrorSwallowed", body: guarded(`exec fake-steward "$@" 2> /dev/null`), permissions: 0o755,
		checks: []Check{CheckUnknownCommand, CheckArguments},
		part:   "didn't name steward-entry-check-unknown on standard error",
	},
	{
		name: "ArgumentsSplit", body: guarded(`exec fake-steward $*`), permissions: 0o755,
		checks: []Check{CheckArguments}, part: "didn't name the flag whole on standard error",
	},
	{
		name: "AnExitOfItsOwn", body: guarded("fake-steward \"$@\"\nexit 3"), permissions: 0o755,
		checks: []Check{CheckHelp, CheckUnknownCommand, CheckExplain, CheckExplain, CheckArguments},
		part:   "./steward --help exited 3, where help exits 0; standard error said nothing",
	},
	{
		name: "NoToolchainHeld", body: new(`exec fake-steward "$@"`), permissions: 0o755,
		checks: []Check{CheckToolchain},
		part:   "with no toolchain on PATH, exited 127, where a toolchain the box lacks is NotNow, 75",
	},
	{
		name: "NoToolchainSaidNothing", body: new("command -v fake-steward > /dev/null 2>&1 || exit 75\n" +
			`exec fake-steward "$@"`), permissions: 0o755,
		checks: []Check{CheckToolchain}, part: "said nothing on standard error, where it says what the box lacks",
	},
	{
		name: "WritesIntoTheTree", body: new("echo built > steward-built\n" + wholeEntry), permissions: 0o755,
		checks: []Check{CheckTree}, part: "the runs changed the tree: changed ., added steward-built",
	},
}

func TestEachFaultInAnEntryIsFoundByTheCheckItBreaks(test *testing.T) {
	test.Parallel()
	for _, row := range faultRows {
		test.Run(row.name, func(test *testing.T) {
			test.Parallel()
			problems := writeFakeRepository(test, row.body, row.permissions).check(test, Options{})
			checks, messages := []Check{}, []string{}
			for _, problem := range problems {
				checks = append(checks, problem.Check)
				messages = append(messages, problem.Message)
			}
			if !slices.Equal(checks, row.checks) || !strings.Contains(strings.Join(messages, "\n"), row.part) {
				test.Errorf("found %v, want %v with a message saying %q:\n%s", checks, row.checks, row.part,
					strings.Join(messages, "\n"))
			}
		})
	}
}

func TestAnEntryThatNeverEndsIsStoppedAtTheBound(test *testing.T) {
	test.Parallel()
	repository := writeFakeRepository(test, new("while :; do :; done"), 0o755)
	problems := repository.check(test, Options{RunBound: 300 * time.Millisecond})
	checks := []Check{}
	for _, problem := range problems {
		checks = append(checks, problem.Check)
	}
	want := []Check{CheckHelp, CheckUnknownCommand, CheckExplain, CheckArguments, CheckToolchain}
	if !slices.Equal(checks, want) {
		test.Errorf("found %v, want %v: %+v", checks, want, problems)
	}
	stopped := "./steward --help didn't end within 0.3 seconds, and was stopped"
	if len(problems) == 0 || !strings.Contains(problems[0].Message, stopped) {
		test.Errorf("the first problem says %+v", problems)
	}
}

func TestAPathSkippedIsPassedOverAndGitAlwaysIs(test *testing.T) {
	test.Parallel()
	writes := "mkdir -p .git cache\necho built > .git/written\necho built > cache/written\n"
	repository := writeFakeRepository(test, new(writes+wholeEntry), 0o755)
	for _, directory := range []string{".git", "cache"} {
		if failure := os.Mkdir(filepath.Join(repository.root, directory), 0o755); failure != nil {
			test.Fatal(failure)
		}
	}
	if problems := repository.check(test, Options{SkipPaths: []string{"cache"}}); len(problems) > 0 {
		test.Errorf("writes under .git and a path skipped are problems: %+v", problems)
	}
}
