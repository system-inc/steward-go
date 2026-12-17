package launcher

import (
	"bytes"
	"errors"
	"io/fs"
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

// Holds Problems to how the contract says a runner launches a Go project's steward, on small repositories written here
// whose go.mod names a steward on a tool line, launched through a fake `go`, a `/bin/sh` script first on a minimal
// `PATH` that runs a fake steward for `go tool steward` as a runner's go runs the tool: a whole launch finds nothing,
// a root that gives a runner no one way to launch it is refused before anything runs, and each fault planted in a
// launch is found and named by the check it breaks.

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
// and never in it, the file the fake `go` writes each launch's arguments to, beside the tree, and the variables each
// run starts from.
type fakeRepository struct {
	root          string
	scratchParent string
	launched      string
	environment   []string
}

// toolGoMod is a go.mod naming the project's steward on a tool line.
const toolGoMod = "module example.com/project\n\ngo 1.27\n\ntool example.com/project/steward\n"

// fakeGoSource is a fake `go` as a shell script: for `go tool steward` it writes the steward's arguments as one line to
// launched and runs launch, the shell a runner's go is to the tool, exiting as launch's last command did, and it refuses
// anything else with 9, naming it.
func fakeGoSource(launched string, launch string) string {
	return `#!/bin/sh
if [ "${1-}" = tool ] && [ "${2-}" = steward ]; then
	shift 2
	printf '%s\n' "$*" >> '` + launched + `'
	` + launch + `
	exit "$?"
fi
echo "go: $*" >&2
exit 9
`
}

// writeFakeRepository writes a repository whose root holds a README and goMod as its go.mod, or no go.mod when goMod is
// empty, launched through a fake `go` that runs launch for `go tool steward`. The fake go and the fake steward live
// beside the tree on a `PATH` of their own, before links to the shell's tools they run, so the tree holds only what
// the test writes.
func writeFakeRepository(test *testing.T, launch string, goMod string) fakeRepository {
	test.Helper()
	directory := test.TempDir()
	repository := fakeRepository{
		root:          filepath.Join(directory, "repository"),
		scratchParent: filepath.Join(directory, "scratch"),
		launched:      filepath.Join(directory, "launched"),
	}
	programs, tools := filepath.Join(directory, "programs"), filepath.Join(directory, "tools")
	reportFile := filepath.Join(directory, "describe.log")
	for _, made := range []string{repository.root, repository.scratchParent, programs, tools} {
		if failure := os.Mkdir(made, 0o755); failure != nil {
			test.Fatal(failure)
		}
	}
	for _, program := range []string{"sh", "cat", "dirname", "env", "grep", "mkdir", "sleep"} {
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
	for name, source := range map[string]string{
		"fake-steward": fakeStewardSource(reportFile, repository.scratchParent),
		"go":           fakeGoSource(repository.launched, launch),
	} {
		program := filepath.Join(programs, name)
		if failure := os.WriteFile(program, []byte(source), 0o755); failure != nil {
			test.Fatal(failure)
		}
		// Made executable whatever the process's umask, so the launch finds both.
		if failure := os.Chmod(program, 0o755); failure != nil {
			test.Fatal(failure)
		}
	}
	repository.write(test, "README.md", "# A repository\n")
	if goMod != "" {
		repository.write(test, "go.mod", goMod)
	}
	repository.environment = []string{"PATH=" + programs + string(os.PathListSeparator) + tools}
	return repository
}

// write writes content to the file at relative under the repository's root, making the directories it lies in.
func (repository fakeRepository) write(test *testing.T, relative string, content string) {
	test.Helper()
	file := filepath.Join(repository.root, filepath.FromSlash(relative))
	if failure := os.MkdirAll(filepath.Dir(file), 0o755); failure != nil {
		test.Fatal(failure)
	}
	if failure := os.WriteFile(file, []byte(content), 0o644); failure != nil {
		test.Fatal(failure)
	}
}

// launches are the arguments of each launch the fake go ran, one line to a launch, none when it ran none.
func (repository fakeRepository) launches(test *testing.T) []string {
	test.Helper()
	content, failure := os.ReadFile(repository.launched)
	if errors.Is(failure, fs.ErrNotExist) {
		return []string{}
	}
	if failure != nil {
		test.Fatal(failure)
	}
	return strings.Split(strings.TrimSuffix(string(content), "\n"), "\n")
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

// wholeLaunch is a launch that holds: it execs the steward with every argument as given.
const wholeLaunch = `exec fake-steward "$@"`

// expectProblems fails the test unless problems are found by checks, in order, with a message holding part.
func expectProblems(test *testing.T, problems []Problem, checks []Check, part string) {
	test.Helper()
	found, messages := []Check{}, []string{}
	for _, problem := range problems {
		found = append(found, problem.Check)
		messages = append(messages, problem.Message)
	}
	if !slices.Equal(found, checks) || !strings.Contains(strings.Join(messages, "\n"), part) {
		test.Errorf("found %v, want %v with a message saying %q:\n%s", found, checks, part, strings.Join(messages, "\n"))
	}
}

func TestAWholeLaunchHoldsAndTheCheckLeavesNoScratchBehind(test *testing.T) {
	test.Parallel()
	repository := writeFakeRepository(test, wholeLaunch, toolGoMod)
	if problems := repository.check(test, Options{}); len(problems) > 0 {
		test.Errorf("a whole launch has problems: %+v", problems)
	}
	left, failure := os.ReadDir(repository.scratchParent)
	if failure != nil {
		test.Fatal(failure)
	}
	if len(left) > 0 {
		test.Errorf("the check left %v in its scratch", left)
	}
}

// The check asks the steward only for its help, a command no steward holds, describe, and describe with a flag it
// doesn't take, so a verify that checks its own launch never launches a verify, a measure, a release or a run.
func TestTheCheckAsksForHelpAnUnknownCommandAndDescribeAlone(test *testing.T) {
	test.Parallel()
	repository := writeFakeRepository(test, wholeLaunch, toolGoMod)
	if problems := repository.check(test, Options{}); len(problems) > 0 {
		test.Errorf("a whole launch has problems: %+v", problems)
	}
	want := []string{
		"--help", "steward-launch-check-unknown --report Log", "describe --report Log",
		"describe --report Log " + quotedFlag,
	}
	if launched := repository.launches(test); !slices.Equal(launched, want) {
		test.Errorf("the check launched the steward with %q, want %q", launched, want)
	}
}

// A steward named on a tool line alone, in a tool block beside another tool, or quoted, launches whole, and so does
// one whose package ends in a major version element, `/v2` or above, which go passes over when it names the tool.
func TestAStewardGoToolLaunchesHolds(test *testing.T) {
	test.Parallel()
	for name, goMod := range map[string]string{
		"OnAToolLine": toolGoMod,
		"InAToolBlock": "module example.com/project\n\ntool (\n\texample.com/project/other // a tool\n" +
			"\texample.com/project/steward\n)\n",
		"Quoted":                  "module example.com/project\n\ntool \"example.com/project/steward\"\n",
		"AtMajorVersionTwo":       "module example.com/project/v2\n\ntool example.com/project/v2/steward/v2\n",
		"AtATwoDigitMajorVersion": "module example.com/project\n\ntool example.com/project/steward/v10\n",
		"ABareSteward":            "module steward\n\ntool steward\n",
		// One package on two tool lines, one quoted, is one tool, as go runs it.
		"OneToolWrittenTwice": "module example.com/project\n\ntool (\n\texample.com/project/steward\n" +
			"\texample.com/project/steward\n)\n\ntool \"example.com/project/steward\"\n",
	} {
		test.Run(name, func(test *testing.T) {
			test.Parallel()
			if problems := writeFakeRepository(test, wholeLaunch, goMod).check(test, Options{}); len(problems) > 0 {
				test.Errorf("a steward on a tool line has problems: %+v", problems)
			}
		})
	}
}

// The steward folder holds a Go project's steward package and its settings and checks, so it launches nothing of its
// own, and a package.json that names no steward and sits beside no Steward.ts holds no TypeScript steward.
func TestAStewardFolderAndAPackageJsonWithNoStewardStillLaunchThroughTheToolLine(test *testing.T) {
	test.Parallel()
	repository := writeFakeRepository(test, wholeLaunch, toolGoMod)
	repository.write(test, "steward/main.go", "package main\n\nfunc main() {}\n")
	repository.write(test, "steward/Verify.jsonc", "{ \"tests\": [] }\n")
	repository.write(test, "package.json", `{ "name": "project", "scripts": { "test": "node --test" } }`)
	if problems := repository.check(test, Options{}); len(problems) > 0 {
		test.Errorf("a root with a steward folder and a package.json naming no steward has problems: %+v", problems)
	}
}

func TestARunnersVariablesNeverReachTheLaunch(test *testing.T) {
	test.Parallel()
	repository := writeFakeRepository(test, wholeLaunch, toolGoMod)
	environment := append(slices.Clone(repository.environment), "STEWARD_RUN_REASON=Integrate", "TMPDIR=/nowhere")
	if problems := repository.check(test, Options{Environment: environment}); len(problems) > 0 {
		test.Errorf("a launch with a runner's variables has problems: %+v", problems)
	}
}

// The inputs the check is handed reach every run, and the runner's own variables still don't: the launch exits 3
// unless it is handed STEWARD_GIT_REPOSITORY, then runs the fake steward, which fails a run holding any `STEWARD_`
// variable, without it.
func TestTheInputsHandedReachTheLaunch(test *testing.T) {
	test.Parallel()
	launch := "[ \"${STEWARD_GIT_REPOSITORY-}\" = /history ] || exit 3\n\tunset STEWARD_GIT_REPOSITORY\n\t" + wholeLaunch
	repository := writeFakeRepository(test, launch, toolGoMod)
	environment := append(slices.Clone(repository.environment), "STEWARD_RUN_REASON=Integrate")
	options := Options{Environment: environment, Inputs: []string{"STEWARD_GIT_REPOSITORY=/history"}}
	if problems := repository.check(test, options); len(problems) > 0 {
		test.Errorf("a launch with the inputs handed has problems: %+v", problems)
	}
	if problems := repository.check(test, Options{Environment: environment}); len(problems) == 0 {
		test.Error("a launch with no inputs, and so no STEWARD_GIT_REPOSITORY, has no problems")
	}
}

// A `PATH` holding no go launches nothing, and each run says so.
func TestALaunchWithNoGoOnThePathCouldntStart(test *testing.T) {
	test.Parallel()
	repository := writeFakeRepository(test, wholeLaunch, toolGoMod)
	problems := repository.check(test, Options{Environment: []string{"PATH=" + filepath.Join(repository.root, "..", "tools")}})
	expectProblems(test, problems, []Check{CheckHelp, CheckUnknownCommand, CheckDescribe, CheckArguments},
		"go tool steward --help couldn't start: no go on the PATH the launch is given")
}

// A go found through a `PATH` directory that isn't absolute is never the one launched, since such a directory is read
// from wherever the check stands. Not parallel: it stands in a directory of its own that holds such a go.
func TestAGoOnARelativePathDirectoryIsPassedOver(test *testing.T) {
	directory := test.TempDir()
	test.Chdir(directory)
	program := filepath.Join(directory, "programs", "go")
	if failure := os.MkdirAll(filepath.Dir(program), 0o755); failure != nil {
		test.Fatal(failure)
	}
	if failure := os.WriteFile(program, []byte("#!/bin/sh\n"), 0o755); failure != nil {
		test.Fatal(failure)
	}
	if found, failure := programOnPath("go", []string{"PATH=programs"}); failure == nil {
		test.Errorf("a go on the relative PATH directory programs was found, at %s", found)
	}
	if found, failure := programOnPath("go", []string{"PATH=" + filepath.Dir(program)}); failure != nil || found != program {
		test.Errorf("the go on an absolute PATH directory is %q, %v, want %s", found, failure, program)
	}
}

// refusedRow is one root that gives a runner no one way to launch its steward: its go.mod, the files written beside
// it, the check that refuses it, and words its message holds.
type refusedRow struct {
	name  string
	goMod string
	files map[string]string
	check Check
	part  string
}

var refusedRows = []refusedRow{
	{name: "NoGoMod", check: CheckPresent, part: "nothing at the root launches a steward, neither a package.json"},
	{
		name: "AToolThatIsNoSteward", goMod: "module example.com/project\n\ntool example.com/project/understeward\n",
		check: CheckPresent, part: "nothing at the root launches a steward",
	},
	{
		name: "AToolInsideAStewardFolder", goMod: "module example.com/project\n\ntool example.com/project/steward/lint\n",
		check: CheckPresent, part: "nothing at the root launches a steward",
	},
	// go refuses `go tool steward` when two tool lines both name the tool `steward`, so the root gives a runner no one
	// way to launch it.
	{
		name:  "TwoToolsBothNamedSteward",
		goMod: "module example.com/project\n\ntool (\n\texample.com/project/steward\n\texample.com/project/steward/v2\n)\n",
		check: CheckPresent, part: "example.com/project/steward and example.com/project/steward/v2 both name the tool steward",
	},
	// nexus's own case: two packages in different folders, one past a major version, refused as ambiguous, naming both.
	{
		name: "TwoToolsBothNamedStewardInDifferentFolders",
		goMod: "module example.com/project\n\ntool (\n\texample.com/project/steward\n" +
			"\texample.com/project/tools/steward/v2\n)\n",
		check: CheckPresent, part: "example.com/project/steward and example.com/project/tools/steward/v2 both name " +
			"the tool steward, which go refuses as ambiguous",
	},
	// go names a tool by a version element only from v2 up, so a steward at `/v1`, `/v0` or `/v02` is the tool `v1`,
	// `v0` or `v02`, and `go tool steward` runs none of them.
	{
		name: "AStewardAtVersionOne", goMod: "module example.com/project\n\ntool example.com/project/steward/v1\n",
		check: CheckPresent, part: "nothing at the root launches a steward",
	},
	{
		name: "AStewardAtVersionZero", goMod: "module example.com/project\n\ntool example.com/project/steward/v0\n",
		check: CheckPresent, part: "nothing at the root launches a steward",
	},
	{
		name: "AStewardAtAVersionWithALeadingZero", goMod: "module example.com/project\n\ntool example.com/project/steward/v02\n",
		check: CheckPresent, part: "nothing at the root launches a steward",
	},
	{
		name: "AStewardAtAVersionThatIsNoNumber", goMod: "module example.com/project\n\ntool example.com/project/steward/v2a\n",
		check: CheckPresent, part: "nothing at the root launches a steward",
	},
	{
		name: "TwoVersionElements", goMod: "module example.com/project\n\ntool example.com/project/steward/v2/v3\n",
		check: CheckPresent, part: "nothing at the root launches a steward",
	},
	{
		name: "AGoModThatDoesntRead", goMod: toolGoMod + "replce example.com/a => ./a\n", check: CheckPresent,
		part: `the go.mod at the root doesn't read: go.mod line 6 holds the directive "replce"`,
	},
	{
		name: "AToolLineThatNamesNoPackage", goMod: toolGoMod + "tool\n", check: CheckPresent,
		part: "the go.mod at the root doesn't read: go.mod line 6 is a tool directive that doesn't name one package",
	},
	{
		name: "AStewardAtTheRootThatIsNoFolder", goMod: toolGoMod, files: map[string]string{"steward": "#!/bin/sh\nexec go tool steward \"$@\"\n"},
		check: CheckPresent, part: "the root holds a `steward` that is no folder, and no root holds one",
	},
	{
		name: "BothKinds", goMod: toolGoMod, files: map[string]string{
			"package.json": `{ "scripts": { "steward": "node Steward.ts" } }`, "Steward.ts": "",
		},
		check: CheckPresent, part: "so a runner has no one way to launch the steward",
	},
	{
		name: "TypeScriptAlone", files: map[string]string{"package.json": `{ "scripts": { "steward": "node Steward.ts" } }`},
		check: CheckPresent, part: "the root's steward is a TypeScript one, launched by package.json's steward script as `node Steward.ts`",
	},
	{
		name: "APackageJsonThatDoesntRead", goMod: toolGoMod, files: map[string]string{"package.json": "{"},
		check: CheckPresent, part: "the package.json at the root can't be read",
	},
	{
		name: "AStewardField", goMod: toolGoMod,
		files: map[string]string{"package.json": `{ "steward": "Steward.ts", "scripts": { "steward": "node Steward.ts" } }`},
		check: CheckScript, part: "package.json holds a top-level steward field",
	},
	{
		name: "AScriptThatIsNoNodeLaunch", goMod: toolGoMod,
		files: map[string]string{"package.json": `{ "scripts": { "steward": "sh steward.sh" } }`},
		check: CheckScript, part: "the steward script \"sh steward.sh\" isn't `node <steward file>`",
	},
	{
		name: "AScriptThatIsNoCommand", goMod: toolGoMod, files: map[string]string{"package.json": `{ "scripts": { "steward": 3 } }`},
		check: CheckScript, part: "package.json's steward script holds 3, which is no command",
	},
	{
		name: "AScriptGivingALoader", goMod: toolGoMod,
		files: map[string]string{"package.json": `{ "scripts": { "steward": "node --import=./preload.ts Steward.ts" } }`},
		check: CheckScript, part: "gives node a loader with --import",
	},
	{
		name: "AStewardFileOutsideTheRoot", goMod: toolGoMod,
		files: map[string]string{"package.json": `{ "scripts": { "steward": "node ../Steward.ts" } }`},
		check: CheckScript, part: `the steward script's steward file "../Steward.ts" isn't a path relative to the root`,
	},
	{
		name: "AStewardFileThatIsNoTypeScript", goMod: toolGoMod,
		files: map[string]string{"package.json": `{ "scripts": { "steward": "node Steward.js" } }`},
		check: CheckScript, part: `the steward script's steward file "Steward.js" doesn't end .ts`,
	},
	{
		name: "AStewardFileUnderNodeModules", goMod: toolGoMod,
		files: map[string]string{"package.json": `{ "scripts": { "steward": "node node_modules/kit/Steward.ts" } }`},
		check: CheckScript, part: "lies under node_modules",
	},
	{
		name: "AStewardTsNoScriptLaunches", goMod: toolGoMod, files: map[string]string{"package.json": "{}", "Steward.ts": ""},
		check: CheckScript, part: "the root holds Steward.ts beside a package.json with no steward script",
	},
}

// Each root that gives a runner no one way to launch its steward is refused by the check named, before any launch runs.
func TestEachRootWithNoOneWayToLaunchIsRefusedRunningNothing(test *testing.T) {
	test.Parallel()
	for _, row := range refusedRows {
		test.Run(row.name, func(test *testing.T) {
			test.Parallel()
			repository := writeFakeRepository(test, wholeLaunch, row.goMod)
			for relative, content := range row.files {
				repository.write(test, relative, content)
			}
			expectProblems(test, repository.check(test, Options{}), []Check{row.check}, row.part)
			if launched := repository.launches(test); len(launched) > 0 {
				test.Errorf("a root refused still launched the steward with %q", launched)
			}
		})
	}
}

// faultRow is one fault planted in a launch: the checks that find it, in the order the check runs them, and words one
// of their messages holds.
type faultRow struct {
	name   string
	launch string
	checks []Check
	part   string
}

var faultRows = []faultRow{
	{
		name: "EveryFailingExitTurnedInto1", launch: `fake-steward "$@" || exit 1`,
		checks: []Check{CheckUnknownCommand, CheckArguments},
		part:   "exited 1, where the steward refuses an unknown command with 2",
	},
	{
		name: "StandardOutputSwallowed", launch: `exec fake-steward "$@" > /dev/null`,
		checks: []Check{CheckHelp, CheckDescribe}, part: "printed no report that reads on standard output",
	},
	{
		name: "StandardErrorSwallowed", launch: `exec fake-steward "$@" 2> /dev/null`,
		checks: []Check{CheckUnknownCommand, CheckArguments},
		part:   "didn't name steward-launch-check-unknown on standard error",
	},
	{
		name: "ArgumentsSplit", launch: `exec fake-steward $*`,
		checks: []Check{CheckArguments}, part: "didn't name the flag whole on standard error",
	},
	{
		name: "AnExitOfItsOwn", launch: "fake-steward \"$@\"\n\texit 3",
		checks: []Check{CheckHelp, CheckUnknownCommand, CheckDescribe, CheckDescribe, CheckArguments},
		part:   "go tool steward --help exited 3, where help exits 0; standard error said nothing",
	},
	{
		name: "WritesIntoTheTree", launch: "echo built > steward-built\n\t" + wholeLaunch,
		checks: []Check{CheckTree}, part: "the runs changed the tree: changed ., added steward-built",
	},
	{
		name: "WritesIntoTheTreeBesideTheCache", launch: "mkdir -p .cache\n\techo built > steward-built\n\t" + wholeLaunch,
		checks: []Check{CheckTree}, part: "the runs changed the tree: changed ., added steward-built",
	},
}

func TestEachFaultInALaunchIsFoundByTheCheckItBreaks(test *testing.T) {
	test.Parallel()
	for _, row := range faultRows {
		test.Run(row.name, func(test *testing.T) {
			test.Parallel()
			problems := writeFakeRepository(test, row.launch, toolGoMod).check(test, Options{})
			expectProblems(test, problems, row.checks, row.part)
		})
	}
}

// What a steward keeps in the root's `.cache` is no change to the tree, whether the launch makes the folder or finds it
// there, while a `.cache` deeper in the tree is as any other folder.
func TestAStewardKeepsItsCachesInTheRootsCache(test *testing.T) {
	test.Parallel()
	keeps := "mkdir -p .cache/steward\n\techo kept > .cache/steward/$$\n\t" + wholeLaunch
	for _, row := range []struct {
		name      string
		launch    string
		cacheMade bool
		checks    []Check
		part      string
	}{
		{name: "MadeByTheLaunch", launch: keeps, checks: []Check{}},
		{name: "ThereBefore", launch: keeps, cacheMade: true, checks: []Check{}},
		{
			name: "DeeperInTheTree", launch: "mkdir -p source/.cache\n\t" + wholeLaunch,
			checks: []Check{CheckTree}, part: "the runs changed the tree: changed ., added source, added source/.cache",
		},
	} {
		test.Run(row.name, func(test *testing.T) {
			test.Parallel()
			repository := writeFakeRepository(test, row.launch, toolGoMod)
			if row.cacheMade {
				repository.write(test, ".cache/steward/earlier", "kept\n")
			}
			expectProblems(test, repository.check(test, Options{}), row.checks, row.part)
		})
	}
}

// A launch that doesn't end within the bound is stopped and said to be. It sleeps rather than spins, so a launch left
// running, if the test binary itself were killed mid-launch, ends on its own and holds no core meanwhile.
func TestALaunchThatNeverEndsIsStoppedAtTheBound(test *testing.T) {
	test.Parallel()
	repository := writeFakeRepository(test, "exec sleep 120", toolGoMod)
	problems := repository.check(test, Options{RunBound: 300 * time.Millisecond})
	checks := []Check{}
	for _, problem := range problems {
		checks = append(checks, problem.Check)
	}
	want := []Check{CheckHelp, CheckUnknownCommand, CheckDescribe, CheckArguments}
	if !slices.Equal(checks, want) {
		test.Errorf("found %v, want %v: %+v", checks, want, problems)
	}
	stopped := "go tool steward --help didn't end within 0.3 seconds, and was stopped"
	if len(problems) == 0 || !strings.Contains(problems[0].Message, stopped) {
		test.Errorf("the first problem says %+v", problems)
	}
}

func TestAPathSkippedIsPassedOverAndGitAlwaysIs(test *testing.T) {
	test.Parallel()
	writes := "mkdir -p .git cache\n\techo built > .git/written\n\techo built > cache/written\n\t"
	repository := writeFakeRepository(test, writes+wholeLaunch, toolGoMod)
	for _, directory := range []string{".git", "cache"} {
		if failure := os.Mkdir(filepath.Join(repository.root, directory), 0o755); failure != nil {
			test.Fatal(failure)
		}
	}
	if problems := repository.check(test, Options{SkipPaths: []string{"cache"}}); len(problems) > 0 {
		test.Errorf("writes under .git and a path skipped are problems: %+v", problems)
	}
}

// A root reached through a link is the directory it points to, as /tmp is on a Mac: a whole launch reached that way
// holds, and a write the launch makes inside the tree still shows in the Tree check, never hidden behind the link
// judged as itself.
func TestARootThatIsALinkIsSnapshottedAsTheDirectoryItPointsTo(test *testing.T) {
	test.Parallel()
	for _, row := range []struct {
		name   string
		launch string
		checks []Check
		part   string
	}{
		{name: "WholeLaunch", launch: wholeLaunch, checks: []Check{}},
		{
			name: "WritesIntoTheTree", launch: "echo built > steward-built\n\t" + wholeLaunch,
			checks: []Check{CheckTree}, part: "the runs changed the tree: changed ., added steward-built",
		},
	} {
		test.Run(row.name, func(test *testing.T) {
			test.Parallel()
			repository := writeFakeRepository(test, row.launch, toolGoMod)
			linked := filepath.Join(filepath.Dir(repository.root), "linked")
			if failure := os.Symlink(repository.root, linked); failure != nil {
				test.Fatal(failure)
			}
			repository.root = linked
			expectProblems(test, repository.check(test, Options{}), row.checks, row.part)
		})
	}
}
