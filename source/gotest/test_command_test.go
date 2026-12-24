//go:build unix

package gotest

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// answerScript ends each stand-in: it answers a call with the stream the test laid for its arguments (answerKey), and
// exits with the code laid beside it, or fails a call the test laid none for, naming it, so a call the test didn't
// expect is red.
const answerScript = `key=$(printf '%s' "$*" | tr -c 'A-Za-z0-9.-' '_')
[ -f "$ANSWERS/$key" ] || { echo "no answer for $*" >&2; exit 3; }
cat "$ANSWERS/$key"
exit "$(cat "$ANSWERS/$key.exit" 2>/dev/null || echo 0)"
`

// commandRunnerScript stands in for a runner's go-test command's program: it notes each call in CALLS, refuses one
// made while another runs, as a runner running one go test at a time does, and refuses every call in the word REFUSES
// names, when it names one, saying it as the program says a runner's refusal. Otherwise it writes its arguments to the
// end at the descriptor RUNNER_END names, which it reaches only when it is handed the end there, and answers.
//
// Each stand-in asks /dev/fd whether it holds the end before writing to it: bash keeps a builtin's redirected streams
// on the lowest free descriptor from 10, so a write to an end it doesn't hold, numbered 10 or more, may reach the copy
// it kept and read as held.
const commandRunnerScript = `echo "runner $*" >> "$CALLS"
if ! mkdir "$LOCK" 2>/dev/null; then
  echo "runner overlapped $*" >> "$CALLS"
  echo "runner: go-test: GoTestBusy one go test runs at a time" >&2
  exit 1
fi
trap 'rmdir "$LOCK"' EXIT
if [ -n "${REFUSES:-}" ]; then echo "runner: go-test: $REFUSES the runner refuses it" >&2; exit 1; fi
{ [ -e "/dev/fd/$RUNNER_END" ] && printf '%s\n' "$*" 2>/dev/null >&"$RUNNER_END"; } ||
  { echo "the runner was handed no end at $RUNNER_END" >&2; exit 1; }
sleep 0.05
` + answerScript

// accountGoScript stands in for the account's own go: it notes each call in CALLS, and, when it holds the end at the
// descriptor RUNNER_END names, which no program but the command's should, writes to it and notes that too. Then it
// answers.
const accountGoScript = `echo "go $*" >> "$CALLS"
if [ -e "/dev/fd/$RUNNER_END" ] && printf 'go held the end: %s\n' "$*" 2>/dev/null >&"$RUNNER_END"; then
  echo "go held the end: $*" >> "$CALLS"
fi
` + answerScript

// commandStand is a runner's go-test command's program and the account's own go, stand-ins of the test's own that run
// for real, sharing a folder of the answers each call gets, a record of their calls, and the runner's lock.
type commandStand struct {
	runner    string
	goProgram string
	answers   string
	calls     string
	lock      string
}

// standCommand lays the stand-ins in the test's own directory, written as bash scripts, skipping the test, saying why,
// on a machine with no bash.
func standCommand(t *testing.T) *commandStand {
	t.Helper()
	bash, lookError := exec.LookPath("bash")
	if lookError != nil {
		t.Skipf("the stand-ins are bash scripts, and this machine has no bash: %v", lookError)
	}
	directory := t.TempDir()
	stand := &commandStand{runner: filepath.Join(directory, "runner"), goProgram: filepath.Join(directory, "go"),
		answers: filepath.Join(directory, "answers"), calls: filepath.Join(directory, "calls"),
		lock: filepath.Join(directory, "lock")}
	if makeError := os.Mkdir(stand.answers, 0o755); makeError != nil {
		t.Fatal(makeError)
	}
	writeExecutable(t, stand.runner, "#!"+bash+"\n"+commandRunnerScript)
	writeExecutable(t, stand.goProgram, "#!"+bash+"\n"+accountGoScript)
	return stand
}

// writeExecutable writes an executable file with no program starting meanwhile, so none inherits the file open for
// writing and the file is never busy when it is run.
func writeExecutable(t *testing.T, path string, contents string) {
	t.Helper()
	syscall.ForkLock.Lock()
	writeError := os.WriteFile(path, []byte(contents), 0o755)
	syscall.ForkLock.Unlock()
	if writeError != nil {
		t.Fatal(writeError)
	}
}

// answerKey is the name the stand-ins read a call's answer by: its arguments joined by spaces, every byte but a
// letter, a digit, a dot or a dash written as an underscore, as answerScript's tr writes them.
func answerKey(arguments []string) string {
	return strings.Map(func(character rune) rune {
		switch {
		case character >= 'A' && character <= 'Z', character >= 'a' && character <= 'z',
			character >= '0' && character <= '9', character == '.', character == '-':
			return character
		}
		return '_'
	}, strings.Join(arguments, " "))
}

// answer lays the stream a call of arguments gets, and its exit.
func (stand *commandStand) answer(t *testing.T, arguments []string, stream string, exit int) {
	t.Helper()
	key := filepath.Join(stand.answers, answerKey(arguments))
	if writeError := os.WriteFile(key, []byte(stream), 0o644); writeError != nil {
		t.Fatal(writeError)
	}
	if exit == 0 {
		return
	}
	if writeError := os.WriteFile(key+".exit", []byte(strconv.Itoa(exit)), 0o644); writeError != nil {
		t.Fatal(writeError)
	}
}

// tools runs the stand-ins for real: go is the account's own, and the runner's program is found where it lies.
func (stand *commandStand) tools() steward.ToolRunner {
	return steward.ToolRunner{
		Find: func(name string) (string, error) {
			switch name {
			case "go":
				return stand.goProgram, nil
			case stand.runner:
				return stand.runner, nil
			}
			return "", errors.New("the stand runs go and the runner's program alone")
		},
		Run: steward.FromProcess().Tools.Run,
	}
}

// variables are the run's environment: the stand-ins' places, and the end's descriptor under the name the stand-in
// runner reads it by, as a runner names it in a job's environment.
func (stand *commandStand) variables(end int, more map[string]string) map[string]string {
	variables := map[string]string{"PATH": "/usr/bin:/bin", "CALLS": stand.calls, "LOCK": stand.lock,
		"ANSWERS": stand.answers, "RUNNER_END": strconv.Itoa(end)}
	for name, value := range more {
		variables[name] = value
	}
	return variables
}

// callsMade are the stand-ins' calls, each a line, in the order they were made.
func (stand *commandStand) callsMade(t *testing.T) []string {
	t.Helper()
	contents, readError := os.ReadFile(stand.calls)
	if errors.Is(readError, os.ErrNotExist) {
		return []string{}
	}
	if readError != nil {
		t.Fatal(readError)
	}
	return strings.Split(strings.TrimSuffix(string(contents), "\n"), "\n")
}

// commandEnd is a pipe standing in for the runner's end, its writing end at number, and a reading of what reached it
// once every writer has closed it. duplicate is whether number is a descriptor of the test's own beside the pipe's
// file, open until reached or the test's cleanup closes it, whichever comes first.
type commandEnd struct {
	reader    *os.File
	writer    *os.File
	number    int
	duplicate bool
}

// openCommandEnd opens the end. unmarked leaves the descriptor's close-on-exec clear, as a runner hands its end, which
// only a test no other runs beside may hold, since any program started meanwhile would inherit it.
func openCommandEnd(t *testing.T, unmarked bool) *commandEnd {
	t.Helper()
	reader, writer, pipeError := os.Pipe()
	if pipeError != nil {
		t.Fatal(pipeError)
	}
	end := &commandEnd{reader: reader, writer: writer, number: int(writer.Fd())}
	t.Cleanup(func() {
		// Ignored: a file closed already once the test read it answers its close as an error, and changes nothing.
		_ = reader.Close()
		_ = writer.Close()
		end.closeDuplicate(t)
	})
	if unmarked {
		number, duplicateError := syscall.Dup(end.number)
		if duplicateError != nil {
			t.Fatal(duplicateError)
		}
		end.number, end.duplicate = number, true
	}
	return end
}

// closeDuplicate closes the test's own descriptor at number once, so a number some other file has opened since is never
// closed.
func (end *commandEnd) closeDuplicate(t *testing.T) {
	t.Helper()
	if !end.duplicate {
		return
	}
	end.duplicate = false
	if closeError := syscall.Close(end.number); closeError != nil {
		t.Error(closeError)
	}
}

// reached closes the test's writing ends and reads every line that reached the end.
func (end *commandEnd) reached(t *testing.T) []string {
	t.Helper()
	end.closeDuplicate(t)
	if closeError := end.writer.Close(); closeError != nil {
		t.Fatal(closeError)
	}
	contents, readError := io.ReadAll(end.reader)
	if readError != nil {
		t.Fatal(readError)
	}
	if len(contents) == 0 {
		return []string{}
	}
	return strings.Split(strings.TrimSuffix(string(contents), "\n"), "\n")
}

// Through a runner's go-test command every go test of the plan runs through it, one after another though the plan asks
// its jobs side by side, each a call of the command's word with only -race and a joined -run=, and its stream read as
// go's own: the units and counts read exactly as the same plan's do on the account's own go. The packages it can't
// carry and a sharded package's listing run on the account's own go, with the plan's flags. The command's program is
// handed the end at the descriptor the project named, and no other program holds it, though the runner handed it with
// close-on-exec clear.
func TestTheCommandRunsEachGoTestThroughItOneAtATime(t *testing.T) {
	// Not parallel: the end is held with close-on-exec clear until RunTests marks it, and no other test starts a
	// program while one that isn't parallel runs.
	stand := standCommand(t)
	end := openCommandEnd(t, true)
	listing, listingError := recordedStreams.ReadFile("testdata/test_streams/shards/listing.txt")
	if listingError != nil {
		t.Fatal(listingError)
	}
	plan := Plan{
		Module:    fixtureModule,
		Packages:  []string{alphaPackage, emptyPackage, manyPackage},
		Races:     []RaceToken{{Package: alphaPackage, Run: "^TestAdd$"}},
		Shards:    []ShardRow{manyRow},
		Beside:    true,
		Timeout:   2 * time.Minute,
		CountOnce: true,
	}
	alpha := streamOf(t, "plain.jsonl", alphaPackage)
	flags := []string{"-timeout", "2m", "-count=1"}
	for _, answer := range []struct {
		arguments []string
		stream    string
	}{
		{[]string{"go-test", alphaPackage}, alpha},
		{slices.Concat([]string{"test", "-trimpath", "-json"}, flags, []string{emptyPackage}),
			streamOf(t, "plain.jsonl", emptyPackage)},
		{slices.Concat([]string{"test", "-trimpath"}, flags, []string{"-list", ".*", manyPackage}), string(listing)},
		{[]string{"go-test", "-run=" + pinnedRun, manyPackage}, streamOf(t, "shards/pinned.jsonl", manyPackage)},
		{[]string{"go-test", "-run=" + secondRun, manyPackage}, streamOf(t, "shards/second.jsonl", manyPackage)},
		{[]string{"go-test", "-run=" + thirdRun, manyPackage}, streamOf(t, "shards/third.jsonl", manyPackage)},
		{[]string{"go-test", "-race", "-run=^TestAdd$", alphaPackage}, alpha},
	} {
		stand.answer(t, answer.arguments, answer.stream, 0)
	}
	commandPlan := plan
	commandPlan.TestCommand = &TestCommand{Program: stand.runner, Descriptor: strconv.Itoa(end.number),
		Uncarried: []UncarriedTests{{Package: emptyPackage}}}
	through := runPlanWith(t, commandPlan, nil, planOptions{tools: stand.tools(),
		variables: stand.variables(end.number, nil)})
	if through.exit != 0 || through.stepOutcome() != report.StepPassed {
		t.Errorf("through the command the run exited %d with its step %s, want 0 and Passed (%v):\n%s", through.exit,
			through.stepOutcome(), through.err, through.stderr)
	}
	expectEqual(t, "the calls, one after another", stand.callsMade(t), []string{
		"runner go-test " + alphaPackage,
		"go test -trimpath -json -timeout 2m -count=1 " + emptyPackage,
		"go test -trimpath -timeout 2m -count=1 -list .* " + manyPackage,
		"runner go-test -run=" + pinnedRun + " " + manyPackage,
		"runner go-test -run=" + secondRun + " " + manyPackage,
		"runner go-test -run=" + thirdRun + " " + manyPackage,
		"runner go-test -race -run=^TestAdd$ " + alphaPackage,
	})
	expectEqual(t, "what reached the end, the runner's calls alone", end.reached(t), []string{
		"go-test " + alphaPackage,
		"go-test -run=" + pinnedRun + " " + manyPackage,
		"go-test -run=" + secondRun + " " + manyPackage,
		"go-test -run=" + thirdRun + " " + manyPackage,
		"go-test -race -run=^TestAdd$ " + alphaPackage,
	})

	// The same plan on the account's own go, its go tests answered with the same streams.
	own := runPlan(t, plan, &fakeTestGo{answer: func(arguments []string) fakeAnswer {
		switch {
		case isListing(arguments):
			return fakeAnswer{stream: string(listing)}
		case runOf(arguments) != "" && strings.HasSuffix(runOf(arguments), ")$"):
			return fakeAnswer{stream: streamOf(t, "shards/"+map[string]string{pinnedRun: "pinned.jsonl",
				secondRun: "second.jsonl", thirdRun: "third.jsonl"}[runOf(arguments)], manyPackage)}
		case isRace(arguments):
			return fakeAnswer{stream: alpha}
		}
		return fakeAnswer{stream: streamOf(t, "plain.jsonl", alphaPackage, emptyPackage)}
	}})
	if own.exit != 0 {
		t.Fatalf("on the account's own go the run exited %d (%v)", own.exit, own.err)
	}
	expectEqual(t, "the units through the command, against the account's own go's", through.units(), own.units())
	expectEqual(t, "the counts through the command, against the account's own go's", through.counts(), own.counts())
}

// A test that fails through the command reads red exactly as it does on the account's own go: the same units, counts
// and Failures, each naming its test and the go test that reruns it.
func TestARedThroughTheCommandReadsAsGosOwn(t *testing.T) {
	t.Parallel()
	stand := standCommand(t)
	end := openCommandEnd(t, false)
	stream := streamOf(t, "plain.jsonl", alphaPackage, betaPackage)
	stand.answer(t, []string{"go-test", alphaPackage, betaPackage}, stream, 1)
	plan := Plan{Module: fixtureModule, Packages: []string{alphaPackage, betaPackage}}
	commandPlan := plan
	commandPlan.TestCommand = &TestCommand{Program: stand.runner, Descriptor: strconv.Itoa(end.number)}
	through := runPlanWith(t, commandPlan, nil, planOptions{tools: stand.tools(),
		variables: stand.variables(end.number, nil)})
	own := runPlan(t, plan, &fakeTestGo{answer: func([]string) fakeAnswer { return fakeAnswer{stream: stream, exit: 1} }})
	if through.exit != 1 || own.exit != 1 {
		t.Errorf("the red exited %d through the command and %d on the account's own go, want 1 and 1", through.exit,
			own.exit)
	}
	saidFailures := func(result planRan) []string {
		saidWhole := []string{}
		for _, failure := range result.failures() {
			saidWhole = append(saidWhole, said(failure)+" | "+strings.Join(failure.Lines, " / "))
		}
		return saidWhole
	}
	if len(through.failures()) == 0 {
		t.Errorf("the red through the command wrote no Failure")
	}
	expectEqual(t, "the Failures through the command, against the account's own go's", saidFailures(through),
		saidFailures(own))
	expectEqual(t, "the units through the command, against the account's own go's", through.units(), own.units())
	expectEqual(t, "the counts through the command, against the account's own go's", through.counts(), own.counts())
}

// A go test the runner refuses ran no test, so the step is refused, quoting the program's line, and never read red:
// no Failure, and every unit Skipped. The run stops there, so no go test after it is asked.
func TestARefusalOfTheCommandRefusesTheStepAndIsNoRed(t *testing.T) {
	t.Parallel()
	stand := standCommand(t)
	end := openCommandEnd(t, false)
	plan := Plan{Module: fixtureModule, Packages: []string{alphaPackage, betaPackage},
		Races:       []RaceToken{{Package: racyPackage}},
		TestCommand: &TestCommand{Program: stand.runner, Descriptor: strconv.Itoa(end.number)}}
	result := runPlanWith(t, plan, nil, planOptions{tools: stand.tools(),
		variables: stand.variables(end.number, map[string]string{"REFUSES": "GoTestPackagesRefused"})})
	if result.exit != 2 {
		t.Errorf("a refused go test exited %d, want 2, refused (%v)", result.exit, result.err)
	}
	if want := "runner: go-test: GoTestPackagesRefused the runner refuses it"; result.err == nil ||
		!strings.Contains(result.err.Error(), want) || !strings.Contains(result.output+result.stderr, want) {
		t.Errorf("the refusal answered %v, and the run doesn't quote %q:\n%s\n%s", result.err, want, result.output,
			result.stderr)
	}
	if failures := result.failures(); len(failures) > 0 {
		t.Errorf("a refused go test wrote Failures, as if a test were red: %v", failures)
	}
	expectEqual(t, "the units", result.units(), []string{alphaPackage + " Skipped", betaPackage + " Skipped",
		racyPackage + " -race Skipped"})
	expectEqual(t, "the Skipped units", result.skippedReasons(), []string{alphaPackage + ": " + NotRunRefused,
		betaPackage + ": " + NotRunRefused, racyPackage + " -race: " + NotRunRefused})
	expectEqual(t, "the calls", stand.callsMade(t), []string{"runner go-test " + alphaPackage + " " + betaPackage})
}

// A command whose program or end can't be used refuses the step before any go test runs, saying why: a program named
// by a relative path, or one that isn't an executable file, and an end that isn't a descriptor's number of 3 or more,
// or one the steward doesn't hold open.
func TestACommandThatCantBeUsedRefusesTheStepBeforeAnyTest(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	program := filepath.Join(directory, "runner")
	writeExecutable(t, program, "#!/bin/sh\nexit 0\n")
	unexecutable := filepath.Join(directory, "unexecutable")
	if writeError := os.WriteFile(unexecutable, []byte("#!/bin/sh\n"), 0o644); writeError != nil {
		t.Fatal(writeError)
	}
	end := openCommandEnd(t, false)
	open := strconv.Itoa(end.number)
	for _, row := range []struct {
		name       string
		program    string
		descriptor string
		says       string
	}{
		{"a relative program", "runner", open, `"runner", and it is named by an absolute path`},
		{"no program there", filepath.Join(directory, "missing"), open, "program isn't at"},
		{"a directory", directory, open, "is no executable file"},
		{"a file no one may run", unexecutable, open, "is no executable file"},
		{"an end that isn't a number", program, "seven", `"seven", and an end is a descriptor's number`},
		{"a standard stream's number", program, "2", `"2", and an end is a descriptor's number`},
		{"no end", program, "", `"", and an end is a descriptor's number`},
		{"an end the steward doesn't hold", program, "1048576", "descriptor 1048576, can't be taken"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := &fakeTestGo{answer: func([]string) fakeAnswer { return fakeAnswer{} }}
			result := runPlan(t, Plan{Module: fixtureModule, Packages: []string{alphaPackage},
				TestCommand: &TestCommand{Program: row.program, Descriptor: row.descriptor}}, fake)
			if result.exit != 2 || result.err == nil || !strings.Contains(result.err.Error(), row.says) {
				t.Errorf("the run exited %d answering %v, want 2, refused saying %q", result.exit, result.err, row.says)
			}
			if notes := fake.notes(); len(notes) > 0 {
				t.Errorf("a refused step ran %q", notes)
			}
		})
	}
}

// A plan that asks what the command can't carry answers an error before any go test runs, naming it: a directory to
// run in, tags, flags of its own, a pass's -skip, a bound on test logs the command keeps no work directory for, an
// uncarried package that names none, a package told twice, or an empty test. So does a plan naming tests the command
// can't carry that can't be told apart from the rest: of a package with no shard row, whose listing names nothing,
// or of one a race token's own run or a pass selects tests of.
func TestAPlanTheCommandCantCarryRunsNothing(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	program := filepath.Join(directory, "runner")
	writeExecutable(t, program, "#!/bin/sh\nexit 0\n")
	end := openCommandEnd(t, false)
	command := TestCommand{Program: program, Descriptor: strconv.Itoa(end.number)}
	plain := Plan{Module: fixtureModule, Packages: []string{alphaPackage}, TestCommand: &command}
	// uncarrying is the command told it can't carry uncarried.
	uncarrying := func(uncarried ...UncarriedTests) *TestCommand {
		return &TestCommand{Program: command.Program, Descriptor: command.Descriptor, Uncarried: uncarried}
	}
	for _, row := range []struct {
		name   string
		change func(plan *Plan)
		exit   int
		says   string
	}{
		{"a directory", func(plan *Plan) { plan.Directory = "module" }, 1, "run in module"},
		{"flags", func(plan *Plan) { plan.Flags = []string{"-work"} }, 1, "the flags -work"},
		{"tags", func(plan *Plan) { plan.Tags = []string{"planted", IntegrationTag} }, 1,
			"builds with the tags integration,planted, and a runner's go-test command carries -race and -run alone"},
		{"a pass's skip", func(plan *Plan) {
			plan.Passes = []Pass{{Name: "wave 1", Packages: []string{betaPackage}, Skip: "TestHalf"}}
		}, 1, `"wave 1" skips TestHalf`},
		{"a bound on test logs", func(plan *Plan) { plan.TestLogBound = 1 << 20 }, 1, "bounds its test logs"},
		{"an empty uncarried package", func(plan *Plan) {
			plan.TestCommand = uncarrying(UncarriedTests{})
		}, 1, "one is empty"},
		{"a package told twice", func(plan *Plan) {
			plan.TestCommand = uncarrying(UncarriedTests{Package: alphaPackage},
				UncarriedTests{Package: alphaPackage, Platform: "darwin", Tests: []string{"TestAdd"}})
		}, 1, "told twice what of " + alphaPackage},
		{"an empty uncarried test", func(plan *Plan) {
			plan.Shards = []ShardRow{{Package: alphaPackage}}
			plan.TestCommand = uncarrying(UncarriedTests{Package: alphaPackage, Tests: []string{"TestAdd", ""}})
		}, 1, "an empty test of " + alphaPackage},
		{"tests of an unsharded package", func(plan *Plan) {
			plan.TestCommand = uncarrying(UncarriedTests{Package: alphaPackage, Tests: []string{"TestAdd"}})
		}, 1, "TestAdd of " + alphaPackage + ", which has no shard row"},
		{"a race token's own run over them", func(plan *Plan) {
			plan.Packages, plan.Shards = []string{manyPackage}, []ShardRow{manyRow}
			plan.Races = []RaceToken{{Package: manyPackage, Run: "^TestAlpha$"}}
			plan.TestCommand = uncarrying(UncarriedTests{Package: manyPackage, Tests: []string{"TestDelta"}})
		}, 1, "the race token " + manyPackage + "@^TestAlpha$ selects tests of"},
		{"a pass's named test of them", func(plan *Plan) {
			plan.Shards = []ShardRow{manyRow}
			plan.Passes = []Pass{{Name: "wave 1", Tests: []NamedTest{{Package: manyPackage, Test: "TestDelta"}}}}
			plan.TestCommand = uncarrying(UncarriedTests{Package: manyPackage, Tests: []string{"TestDelta"}})
		}, 1, `the pass "wave 1" runs tests of ` + manyPackage},
		{"a pass's packages over them", func(plan *Plan) {
			plan.Shards = []ShardRow{manyRow}
			plan.Passes = []Pass{{Name: "wave 1", Packages: []string{manyPackage}, Run: "^TestA"}}
			plan.TestCommand = uncarrying(UncarriedTests{Package: manyPackage, Tests: []string{"TestDelta"}})
		}, 1, `the pass "wave 1" runs tests of ` + manyPackage},
		{"a test job's flags", func(plan *Plan) {
			plan.Jobs = []TestJob{{Name: "under exec", Packages: []string{betaPackage}, Flags: []string{"-exec", "/wrap/run"}}}
		}, 1, `the test job "under exec" hands go test the flags -exec /wrap/run`},
		{"a test job's tags", func(plan *Plan) {
			plan.Jobs = []TestJob{{Name: "ruled", Packages: []string{betaPackage}, Tags: []string{"every_rule"}}}
		}, 1, `the test job "ruled" builds with the tags every_rule`},
		{"a test job's variables", func(plan *Plan) {
			plan.Jobs = []TestJob{{Name: "seen", Packages: []string{betaPackage},
				Variables: map[string]string{"EXTRA_ONLY": "1"}}}
		}, 1, `the test job "seen" sets EXTRA_ONLY for its go test`},
		{"a test job over them", func(plan *Plan) {
			plan.Shards = []ShardRow{manyRow}
			plan.Jobs = []TestJob{{Name: "again", Packages: []string{manyPackage}, Race: true}}
			plan.TestCommand = uncarrying(UncarriedTests{Package: manyPackage, Tests: []string{"TestDelta"}})
		}, 1, `the test job "again" runs tests of ` + manyPackage},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			plan := plain
			row.change(&plan)
			fake := &fakeTestGo{answer: func([]string) fakeAnswer { return fakeAnswer{} }}
			result := runPlanWith(t, plan, fake, planOptions{})
			if result.exit != row.exit || result.err == nil || !strings.Contains(result.err.Error(), row.says) {
				t.Errorf("the run exited %d answering %v, want %d saying %q", result.exit, result.err, row.exit,
					row.says)
			}
			if notes := fake.notes(); len(notes) > 0 {
				t.Errorf("a plan the command can't carry ran %q", notes)
			}
		})
	}
}

// Tests of a sharded package the command can't carry run on the account's own go, as the shard they were pinned, its
// -run naming them exactly, and every other shard through the command, so the command never runs them: the units and
// counts read as the same plan's on the account's own go. On a platform their entry doesn't hold, the command carries
// the package whole, though its listing lacks them, as tests compiled elsewhere alone.
func TestTestsTheCommandCantCarryRunAsAShardOnTheAccountsOwnGo(t *testing.T) {
	t.Parallel()
	listing, listingError := recordedStreams.ReadFile("testdata/test_streams/shards/listing.txt")
	if listingError != nil {
		t.Fatal(listingError)
	}
	listingCall := []string{"test", "-trimpath", "-list", ".*", manyPackage}
	for _, row := range []struct {
		name      string
		uncarried UncarriedTests
		calls     []string
	}{
		{"held", UncarriedTests{Package: manyPackage, Platform: "linux", Tests: []string{"TestEcho", "TestDelta"}},
			[]string{
				"go " + strings.Join(listingCall, " "),
				"go test -trimpath -work -json -run " + pinnedRun + " " + manyPackage,
				"runner go-test -run=" + secondRun + " " + manyPackage,
				"runner go-test -run=" + thirdRun + " " + manyPackage,
			}},
		{"set aside", UncarriedTests{Package: manyPackage, Platform: "darwin", Tests: []string{"TestOnDarwin"}},
			[]string{
				"go " + strings.Join(listingCall, " "),
				"runner go-test -run=" + pinnedRun + " " + manyPackage,
				"runner go-test -run=" + secondRun + " " + manyPackage,
				"runner go-test -run=" + thirdRun + " " + manyPackage,
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			stand := standCommand(t)
			end := openCommandEnd(t, false)
			stand.answer(t, listingCall, string(listing), 0)
			stand.answer(t, []string{"test", "-trimpath", "-work", "-json", "-run", pinnedRun, manyPackage},
				streamOf(t, "shards/pinned.jsonl", manyPackage), 0)
			for run, file := range map[string]string{pinnedRun: "pinned.jsonl", secondRun: "second.jsonl",
				thirdRun: "third.jsonl"} {
				stand.answer(t, []string{"go-test", "-run=" + run, manyPackage}, streamOf(t, "shards/"+file,
					manyPackage), 0)
			}
			plan := Plan{Module: fixtureModule, Packages: []string{manyPackage}, Shards: []ShardRow{manyRow},
				Platform: "linux"}
			commandPlan := plan
			commandPlan.TestCommand = &TestCommand{Program: stand.runner, Descriptor: strconv.Itoa(end.number),
				Uncarried: []UncarriedTests{row.uncarried}}
			through := runPlanWith(t, commandPlan, nil, planOptions{tools: stand.tools(),
				variables: stand.variables(end.number, nil)})
			if through.exit != 0 || through.stepOutcome() != report.StepPassed {
				t.Errorf("the run exited %d with its step %s, want 0 and Passed (%v):\n%s", through.exit,
					through.stepOutcome(), through.err, through.stderr)
			}
			expectEqual(t, "the calls", stand.callsMade(t), row.calls)
			own := runPlan(t, plan, shardFake(t, map[string]string{pinnedRun: "pinned.jsonl",
				secondRun: "second.jsonl", thirdRun: "third.jsonl"}, nil))
			if own.exit != 0 {
				t.Fatalf("on the account's own go the run exited %d (%v)", own.exit, own.err)
			}
			expectEqual(t, "the units, against the account's own go's", through.units(), own.units())
			expectEqual(t, "the counts, against the account's own go's", through.counts(), own.counts())
		})
	}
}

// An Uncarried test job runs on the account's own go under the command, its flags and variables kept, its sharded
// package's listing and shards among them, while the plan's own packages go through the command; without Uncarried the
// same job is refused before any test, since the command carries neither its flags nor its variables.
func TestAnUncarriedJobRunsOnTheAccountsOwnGoBesideTheCommand(t *testing.T) {
	t.Parallel()
	listing, listingError := recordedStreams.ReadFile("testdata/test_streams/shards/listing.txt")
	if listingError != nil {
		t.Fatal(listingError)
	}
	stand := standCommand(t)
	end := openCommandEnd(t, false)
	stand.answer(t, []string{"go-test", alphaPackage}, streamOf(t, "plain.jsonl", alphaPackage), 0)
	stand.answer(t, []string{"test", "-trimpath", "-work", "-json", "-exec", "/wrapper", emptyPackage},
		streamOf(t, "plain.jsonl", emptyPackage), 0)
	stand.answer(t, []string{"test", "-trimpath", "-list", ".*", manyPackage}, string(listing), 0)
	for run, file := range map[string]string{pinnedRun: "pinned.jsonl", secondRun: "second.jsonl",
		thirdRun: "third.jsonl"} {
		stand.answer(t, []string{"test", "-trimpath", "-work", "-json", "-run", run, manyPackage},
			streamOf(t, "shards/"+file, manyPackage), 0)
	}
	jobs := []TestJob{
		{Name: "wrapped", Packages: []string{emptyPackage}, Flags: []string{"-exec", "/wrapper"}, Uncarried: true},
		{Name: "gated", Packages: []string{manyPackage}, Variables: map[string]string{"FIXTURE_GATE": "1"},
			Uncarried: true},
	}
	plan := Plan{Module: fixtureModule, Packages: []string{alphaPackage}, Shards: []ShardRow{manyRow}, Jobs: jobs,
		TestCommand: &TestCommand{Program: stand.runner, Descriptor: strconv.Itoa(end.number)}}
	through := runPlanWith(t, plan, nil, planOptions{tools: stand.tools(), variables: stand.variables(end.number, nil)})
	if through.exit != 0 || through.stepOutcome() != report.StepPassed {
		t.Fatalf("the run exited %d with its step %s, want 0 and Passed (%v):\n%s", through.exit,
			through.stepOutcome(), through.err, through.stderr)
	}
	calls := stand.callsMade(t)
	slices.Sort(calls)
	want := []string{
		"go test -trimpath -work -json -exec /wrapper " + emptyPackage,
		"go test -trimpath -work -json -run " + pinnedRun + " " + manyPackage,
		"go test -trimpath -work -json -run " + secondRun + " " + manyPackage,
		"go test -trimpath -work -json -run " + thirdRun + " " + manyPackage,
		"go test -trimpath -list .* " + manyPackage,
		"runner go-test " + alphaPackage,
	}
	slices.Sort(want)
	expectEqual(t, "the calls", calls, want)
	expectEqual(t, "what reached the end, the plan's own packages alone", end.reached(t),
		[]string{"go-test " + alphaPackage})

	for index := range jobs {
		jobs[index].Uncarried = false
	}
	refused := runPlanWith(t, plan, nil, planOptions{tools: stand.tools(), variables: stand.variables(end.number, nil)})
	if refused.exit == 0 || !strings.Contains(refused.stderr, `the test job "wrapped" hands go test the flags`) {
		t.Errorf("without Uncarried the jobs ran, exit %d:\n%s", refused.exit, refused.stderr)
	}
}

// Tests the command can't carry that can't be told apart from the rest of their package fail it before any of its
// tests runs, naming why, so none runs through the command: a named test its listing lacks, as a renamed one is, a
// shard dealt tests of both sides, and a listing that failed.
func TestTestsTheCommandCantCarryThatCantBeToldApartFailThePackage(t *testing.T) {
	t.Parallel()
	listing, listingError := recordedStreams.ReadFile("testdata/test_streams/shards/listing.txt")
	if listingError != nil {
		t.Fatal(listingError)
	}
	listingCall := []string{"test", "-trimpath", "-list", ".*", manyPackage}
	for _, row := range []struct {
		name    string
		tests   []string
		listing string
		exit    int
		says    string
	}{
		{"a test the listing lacks", []string{"TestDelta", "TestEcho", "TestRenamed"}, string(listing), 0,
			"can't carry TestRenamed of " + manyPackage + ", whose listing holds no such test"},
		{"a shard dealt both sides", []string{"TestAlpha"}, string(listing), 0,
			"shard 2 of 3 of " + manyPackage + " is dealt TestAlpha, which the go-test command can't carry, beside " +
				"TestCharlie, which it can"},
		{"a listing that failed", []string{"TestDelta"}, "# " + manyPackage + "\nmany_test.go:3:1: syntax error\n", 1,
			"the listing of " + manyPackage + " failed, so its tests the go-test command can't carry, TestDelta, " +
				"can't be told apart"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			stand := standCommand(t)
			end := openCommandEnd(t, false)
			stand.answer(t, listingCall, row.listing, row.exit)
			plan := Plan{Module: fixtureModule, Packages: []string{manyPackage}, Shards: []ShardRow{manyRow},
				TestCommand: &TestCommand{Program: stand.runner, Descriptor: strconv.Itoa(end.number),
					Uncarried: []UncarriedTests{{Package: manyPackage, Tests: row.tests}}}}
			result := runPlanWith(t, plan, nil, planOptions{tools: stand.tools(),
				variables: stand.variables(end.number, nil)})
			if result.exit != 1 {
				t.Errorf("the run exited %d, want 1 (%v)", result.exit, result.err)
			}
			failures := result.failures()
			if len(failures) != 1 || !strings.Contains(failures[0].Message, row.says) {
				t.Errorf("the Failures are %q, want one saying %q", result.saidFailures(), row.says)
			}
			expectEqual(t, "the calls, the listing alone", stand.callsMade(t), []string{
				"go " + strings.Join(listingCall, " ")})
		})
	}
}

// The command's refusal is the program's own line on its standard error, its name, the command's word and why, read
// whatever the program is named; go's own words, and a line that merely mentions the word, are none.
func TestTheCommandsRefusalIsReadFromItsProgramsLine(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		output string
		want   string
	}{
		{"any-runner: go-test: GoTestBusy one runs at a time\n", "any-runner: go-test: GoTestBusy one runs at a time"},
		{"go: downloading\nrunner: go-test: the answer ended before go's exit: EOF\n",
			"runner: go-test: the answer ended before go's exit: EOF"},
		{"runner: go-test runs in a script whose environment names its end; it reads \"\"\n",
			"runner: go-test runs in a script whose environment names its end; it reads \"\""},
		{"# example.com/fixture/beta\nbeta_test.go:3:1: syntax error\n", ""},
		{"the go-test command: GoTestBusy\n", ""},
		{"runner: go-testing: GoTestBusy\n", ""},
		{"", ""},
	} {
		if got := commandRefusal([]byte(row.output)); got != row.want {
			t.Errorf("commandRefusal(%q) is %q, want %q", row.output, got, row.want)
		}
	}
}
