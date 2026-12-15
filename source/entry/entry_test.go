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
// script running a fake steward from a minimal `PATH`: a whole entry finds nothing, and each fault planted in one is
// found and named by the check it breaks.

// fakeStewardSource is a fake steward as a shell script: it says its help, refuses a command it doesn't hold or an
// argument describe doesn't take with 2, naming it as a real steward does, and answers describe with the framed report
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
describe) ;;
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
	echo "steward: refused: steward describe doesn't take the argument \"$1\"" >&2
	exit 2
done
cat '` + reportFile + `'
`
}

// describeReport is the framed report a steward's describe prints on the log, from the library's own steward.
func describeReport(test *testing.T) []byte {
	test.Helper()
	var standardOutput bytes.Buffer
	var standardError bytes.Buffer
	project := steward.Project{Name: "example", Verify: &steward.Command{Steps: []steward.Step{
		{Name: "Tests", Phase: report.PhaseTest, Run: func(*steward.Context) error { return nil }},
	}}}
	exit := steward.Run(project, []string{"describe", "--report", "Log"}, steward.Environment{
		StandardOutput:   &standardOutput,
		StandardError:    &standardError,
		Variables:        map[string]string{},
		WorkingDirectory: test.TempDir(),
		Now:              func() time.Time { return time.Date(2026, time.December, 6, 12, 0, 0, 0, time.UTC) },
	})
	if exit != 0 {
		test.Fatalf("the library's describe exits %d:\n%s", exit, standardError.String())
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

// writeFakeRepository writes a repository whose root holds the entry body after `#!/bin/sh`, or no entry when body
// is nil, with the mode given. The fake steward lives beside the tree on a `PATH` of its own, before
// links to the shell's tools it and the entries run, so the tree holds only the entry and a file of its own.
func writeFakeRepository(test *testing.T, body *string, permissions os.FileMode) fakeRepository {
	test.Helper()
	directory := test.TempDir()
	repository := fakeRepository{
		root:          filepath.Join(directory, "repository"),
		scratchParent: filepath.Join(directory, "scratch"),
	}
	stewardDirectory, tools := filepath.Join(directory, "steward"), filepath.Join(directory, "tools")
	reportFile := filepath.Join(directory, "describe.log")
	for _, made := range []string{repository.root, repository.scratchParent, stewardDirectory, tools} {
		if failure := os.Mkdir(made, 0o755); failure != nil {
			test.Fatal(failure)
		}
	}
	for _, program := range []string{"sh", "bash", "cat", "dirname", "env", "grep", "mkdir"} {
		found, failure := exec.LookPath(program)
		if failure != nil {
			test.Fatalf("%s isn't on this machine's PATH: %v", program, failure)
		}
		if failure := os.Symlink(found, filepath.Join(tools, program)); failure != nil {
			test.Fatal(failure)
		}
	}
	if failure := os.WriteFile(reportFile, describeReport(test), 0o644); failure != nil {
		test.Fatal(failure)
	}
	source := fakeStewardSource(reportFile, repository.scratchParent)
	if failure := os.WriteFile(filepath.Join(stewardDirectory, "fake-steward"), []byte(source), 0o755); failure != nil {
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
	repository.environment = []string{"PATH=" + stewardDirectory + string(os.PathListSeparator) + tools}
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

// wholeEntry is an entry that holds: it execs the steward with every argument as given.
var wholeEntry = `exec fake-steward "$@"`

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
	environment := append(slices.Clone(repository.environment), "STEWARD_RUN_REASON=Integrate", "TMPDIR=/nowhere")
	if problems := repository.check(test, Options{Environment: environment}); len(problems) > 0 {
		test.Errorf("an entry run with a runner's variables has problems: %+v", problems)
	}
}

// The inputs the check is handed reach every run, and the runner's own variables still don't: the entry exits 3 unless
// it is handed STEWARD_GIT_REPOSITORY, then runs the fake steward, which fails a run holding any `STEWARD_` variable,
// without it.
func TestTheInputsHandedReachTheEntry(test *testing.T) {
	test.Parallel()
	body := "[ \"${STEWARD_GIT_REPOSITORY-}\" = /history ] || exit 3\nunset STEWARD_GIT_REPOSITORY\n" + wholeEntry
	repository := writeFakeRepository(test, &body, 0o755)
	environment := append(slices.Clone(repository.environment), "STEWARD_RUN_REASON=Integrate")
	options := Options{Environment: environment, Inputs: []string{"STEWARD_GIT_REPOSITORY=/history"}}
	if problems := repository.check(test, options); len(problems) > 0 {
		test.Errorf("an entry run with the inputs handed has problems: %+v", problems)
	}
	if problems := repository.check(test, Options{Environment: environment}); len(problems) == 0 {
		test.Error("an entry run with no inputs, and so no STEWARD_GIT_REPOSITORY, has no problems")
	}
}

// An entry whose shell is found on the `PATH` through `/usr/bin/env`, and that runs the shell's tools before anything
// else, holds, since the check runs every entry on the `PATH` it is given and never on one of its own.
func TestAnEntryThatFindsItsShellOnThePathAndRunsToolsFirstHolds(test *testing.T) {
	test.Parallel()
	repository := writeFakeRepository(test, &wholeEntry, 0o755)
	source := "#!/usr/bin/env bash\ngrep -q . README.md\nexec fake-steward \"$@\"\n"
	if failure := os.WriteFile(filepath.Join(repository.root, "steward"), []byte(source), 0o755); failure != nil {
		test.Fatal(failure)
	}
	if problems := repository.check(test, Options{}); len(problems) > 0 {
		test.Errorf("an entry that finds its shell on the PATH has problems: %+v", problems)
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

var faultRows = []faultRow{
	{name: "NoEntry", permissions: 0o755, checks: []Check{CheckPresent}, part: "there is no steward at the root"},
	{
		name: "NotExecutable", body: &wholeEntry, permissions: 0o644,
		checks: []Check{CheckExecutable}, part: "its mode is 644",
	},
	{
		name: "EveryFailingExitTurnedInto1", body: new(`fake-steward "$@" || exit 1`), permissions: 0o755,
		checks: []Check{CheckUnknownCommand, CheckArguments},
		part:   "exited 1, where the steward refuses an unknown command with 2",
	},
	{
		name: "StandardOutputSwallowed", body: new(`exec fake-steward "$@" > /dev/null`), permissions: 0o755,
		checks: []Check{CheckHelp, CheckDescribe}, part: "printed no report that reads on standard output",
	},
	{
		name: "StandardErrorSwallowed", body: new(`exec fake-steward "$@" 2> /dev/null`), permissions: 0o755,
		checks: []Check{CheckUnknownCommand, CheckArguments},
		part:   "didn't name steward-entry-check-unknown on standard error",
	},
	{
		name: "ArgumentsSplit", body: new(`exec fake-steward $*`), permissions: 0o755,
		checks: []Check{CheckArguments}, part: "didn't name the flag whole on standard error",
	},
	{
		name: "AnExitOfItsOwn", body: new("fake-steward \"$@\"\nexit 3"), permissions: 0o755,
		checks: []Check{CheckHelp, CheckUnknownCommand, CheckDescribe, CheckDescribe, CheckArguments},
		part:   "./steward --help exited 3, where help exits 0; standard error said nothing",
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
	want := []Check{CheckHelp, CheckUnknownCommand, CheckDescribe, CheckArguments}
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

// A root reached through a link is the directory it points to, as /tmp is on a Mac: a whole entry reached that way
// holds, and a write the entry makes inside the tree still shows in the Tree check, never hidden behind the link
// judged as itself.
func TestARootThatIsALinkIsSnapshottedAsTheDirectoryItPointsTo(test *testing.T) {
	test.Parallel()
	for _, row := range []struct {
		name   string
		body   *string
		checks []Check
		part   string
	}{
		{name: "WholeEntry", body: &wholeEntry, checks: []Check{}},
		{
			name: "WritesIntoTheTree", body: new("echo built > steward-built\n" + wholeEntry),
			checks: []Check{CheckTree}, part: "the runs changed the tree: changed ., added steward-built",
		},
	} {
		test.Run(row.name, func(test *testing.T) {
			test.Parallel()
			repository := writeFakeRepository(test, row.body, 0o755)
			linked := filepath.Join(filepath.Dir(repository.root), "linked")
			if failure := os.Symlink(repository.root, linked); failure != nil {
				test.Fatal(failure)
			}
			repository.root = linked
			problems := repository.check(test, Options{})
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
