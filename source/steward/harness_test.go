package steward_test

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/system-inc/steward-go/source/pool"
	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// exampleCommit is a commit a runner might hand as its change, and exampleBase one it might hand as its base.
const (
	exampleCommit = "0123456789abcdef0123456789abcdef01234567"
	exampleBase   = "fedcba9876543210fedcba9876543210fedcba98"
)

// setup is how one test runs a command: its arguments, the variables a runner hands it, whether standard
// output is a terminal, the project's root, a fresh temporary directory when empty, the fake that runs
// its outside tools, none when zero, the command's deadline, the clock's when nil, the keepers of a verify's verdicts
// and its step verdicts, none when zero, and the clock, fakeClock's when nil.
type setup struct {
	arguments []string
	variables map[string]string
	terminal  bool
	directory string
	tools     steward.ToolRunner
	deadline  *testDeadline
	verdicts  steward.VerdictKeeper
	// stepVerdicts reads what step verdicts are keyed and kept by, none when zero.
	stepVerdicts steward.StepVerdictKeeper
	clock        func() time.Time
	// countLines writes the LinesPrinted count where a run writes one, as a real process's run does.
	countLines bool
}

// testDeadline is a command's deadline that passes when the test calls pass, never on the clock, so a busy machine
// can't end the command before or after the moment the test means.
type testDeadline struct {
	mutex  sync.Mutex
	cancel context.CancelCauseFunc
	length time.Duration
	// passedAtStart passes the deadline as it starts, as a deadline spent before the first step would be.
	passedAtStart bool
}

// start is the Environment's Deadline: a context the test ends with pass, its cause then the deadline's.
func (deadline *testDeadline) start(parent context.Context, length time.Duration) (context.Context, context.CancelFunc) {
	commandContext, cancel := context.WithCancelCause(parent)
	deadline.mutex.Lock()
	deadline.cancel, deadline.length = cancel, length
	deadline.mutex.Unlock()
	if deadline.passedAtStart {
		deadline.pass()
	}
	return commandContext, func() { cancel(context.Canceled) }
}

// pass ends the command's deadline as the clock would once its length had passed, answering the length the command
// asked for, or zero when no deadline was started.
func (deadline *testDeadline) pass() time.Duration {
	deadline.mutex.Lock()
	defer deadline.mutex.Unlock()
	if deadline.cancel == nil {
		return 0
	}
	deadline.cancel(context.DeadlineExceeded)
	return deadline.length
}

// ran is what one run left: its exit code, both streams, and its root.
type ran struct {
	exit      int
	stdout    string
	stderr    string
	directory string
}

// answered is the next answer a step handed on answers, read once its run has ended. A step hands its answer before it
// returns, so a run that never reached the step, refused before it ran, fails the test at once, saying what the run
// said, rather than waiting on an answer that will never come.
func answered[Answer any](t *testing.T, answers <-chan Answer, result ran) Answer {
	t.Helper()
	select {
	case answer := <-answers:
		return answer
	default:
		t.Fatalf("the step never answered; the run exited %d saying:\n%s", result.exit, result.stderr)
		panic("unreachable: Fatalf ends the test")
	}
}

// fakeClockStart is the moment fakeClock starts from.
var fakeClockStart = time.Date(2026, time.December, 3, 12, 0, 0, 0, time.UTC)

// fakeClock moves half a second each time it is read, so every run's seconds are the same on any machine.
func fakeClock() func() time.Time {
	return fakeClockFrom(fakeClockStart)
}

// fakeClockFrom is fakeClock started at start, for a run that comes a set time after another.
func fakeClockFrom(start time.Time) func() time.Time {
	var ticks atomic.Int64
	return func() time.Time {
		return start.Add(time.Duration(ticks.Add(1)) * 500 * time.Millisecond)
	}
}

// runCommand runs a project through Run with an Environment built by hand, never the real process's.
func runCommand(t *testing.T, project steward.Project, given setup) ran {
	t.Helper()
	if given.directory == "" {
		given.directory = t.TempDir()
	}
	if given.variables == nil {
		given.variables = map[string]string{}
	}
	if given.clock == nil {
		given.clock = fakeClock()
	}
	var stdout, stderr bytes.Buffer
	exit := steward.Run(project, given.arguments, steward.Environment{
		StandardOutput:           &stdout,
		StandardError:            &stderr,
		Variables:                given.variables,
		WorkingDirectory:         given.directory,
		StandardOutputIsTerminal: given.terminal,
		Now:                      given.clock,
		Tools:                    given.tools,
		Deadline:                 deadlineOf(given.deadline),
		Pool:                     testPool(t, nil),
		Verdicts:                 given.verdicts,
		StepVerdicts:             given.stepVerdicts,
		CountLines:               given.countLines,
	})
	return ran{exit: exit, stdout: stdout.String(), stderr: stderr.String(), directory: given.directory}
}

// testPool is a pool host that reads nothing of the machine: four cores, a pool directory of the test's own in place
// of the account's, each niceness it is asked for kept in niceness, when not nil, rather than set, and a wait in its line
// of at most poolWaitLongest.
func testPool(t *testing.T, niceness *nicenessKept) pool.Host {
	t.Helper()
	return pool.Host{
		System:            runtime.GOOS,
		ProcessIdentifier: os.Getpid(),
		Cores:             func() int { return 4 },
		SetNiceness: func(value int) error {
			if niceness != nil {
				niceness.add(value)
			}
			return nil
		},
		Now:          time.Now,
		LookInterval: 5 * time.Millisecond,
		WaitLongest:  poolWaitLongest,
		Directory:    filepath.Join(t.TempDir(), "pool"),
	}
}

// poolWaitLongest is how long a test waits on the pool for anything, a run's share, its command or the deadline it
// passes, before it fails naming what it waited for: far past what a pool that moves takes, and far short of go test's
// own timeout, which names nothing.
const poolWaitLongest = 5 * time.Second

// nicenessKept is every niceness a test's pool host was asked for, in order.
type nicenessKept struct {
	mutex  sync.Mutex
	values []int
}

func (kept *nicenessKept) add(value int) {
	kept.mutex.Lock()
	defer kept.mutex.Unlock()
	kept.values = append(kept.values, value)
}

func (kept *nicenessKept) list() []int {
	kept.mutex.Lock()
	defer kept.mutex.Unlock()
	return slices.Clone(kept.values)
}

// deadlineOf is the Environment's Deadline for a test's deadline, nil for none, so the clock keeps it.
func deadlineOf(deadline *testDeadline) func(context.Context, time.Duration) (context.Context, context.CancelFunc) {
	if deadline == nil {
		return nil
	}
	return deadline.start
}

// readLog reads the report framed on a run's standard output, failing unless it reads whole.
func readLog(t *testing.T, result ran) report.Result {
	t.Helper()
	read, failure := report.ReadLog(strings.NewReader(result.stdout), report.ReadOptions{Exit: new(result.exit)})
	if failure != nil {
		t.Fatalf("reading the log: %v", failure)
	}
	if read.Kind != report.ResultRead {
		t.Fatalf("the report on standard output doesn't read: %v\nstdout:\n%s", read.Refusal, result.stdout)
	}
	return read
}

// describe says each object in a word or two, so a test compares a whole report at a glance.
func describe(result report.Result) []string {
	lines := []string{}
	for _, read := range result.Objects {
		switch object := read.Object.(type) {
		case report.Begin:
			lines = append(lines, "Begin "+string(object.Command))
		case report.Declaration:
			lines = append(lines, "Declaration")
		case report.StepStarted:
			lines = append(lines, "Started "+object.Name)
		case report.StepEnded:
			lines = append(lines, "Ended "+object.Name+" "+string(object.Outcome))
		case report.UnitEnded:
			lines = append(lines, "Unit "+object.Step+" "+object.Name)
		case report.Count:
			lines = append(lines, fmt.Sprintf("Count %s %d", object.Name, object.Value))
		case report.Finding:
			// A finding about no file, such as a measurement that failed, is said by its rule alone.
			place := ""
			if object.File != nil {
				place = *object.File + " "
			}
			lines = append(lines, "Finding "+object.Step+" "+place+object.Rule)
		case report.Failure:
			lines = append(lines, "Failure "+object.Step+": "+object.Message)
		case report.Metric:
			lines = append(lines, "Metric "+object.Name)
		case report.Event:
			lines = append(lines, "Event "+object.Name)
		case report.Artifact:
			lines = append(lines, "Artifact "+object.Step+" "+object.Name)
		case report.Baseline:
			lines = append(lines, "Baseline "+string(object.Value))
		case report.Integration:
			lines = append(lines, "Integration "+object.Tree)
		case report.End:
			lines = append(lines, "End "+string(object.Outcome))
		default:
			lines = append(lines, string(read.Object.Type()))
		}
	}
	return lines
}

func expectReport(t *testing.T, result report.Result, want ...string) {
	t.Helper()
	got := describe(result)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("report differs\n got:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

func expectExit(t *testing.T, result ran, want int) {
	t.Helper()
	if result.exit != want {
		t.Errorf("exit %d, want %d\nstdout:\n%s\nstderr:\n%s", result.exit, want, result.stdout, result.stderr)
	}
}

// journal keeps the order steps ran in, from whatever goroutine each ran on.
type journal struct {
	mutex sync.Mutex
	names []string
}

func (kept *journal) add(name string) {
	kept.mutex.Lock()
	defer kept.mutex.Unlock()
	kept.names = append(kept.names, name)
}

func (kept *journal) list() []string {
	kept.mutex.Lock()
	defer kept.mutex.Unlock()
	return append([]string(nil), kept.names...)
}

// step is a scripted step: it notes that it ran, then does what it's given.
func step(kept *journal, name string, phase report.Phase, run func(*steward.Context) error) steward.Step {
	return steward.Step{Name: name, Phase: phase, Run: func(stepContext *steward.Context) error {
		kept.add(name)
		if run == nil {
			return nil
		}
		return run(stepContext)
	}}
}

// verifyProject holds one command, verify, with the steps given.
func verifyProject(steps ...steward.Step) steward.Project {
	return steward.Project{Name: "example", Verify: &steward.Command{Steps: steps}}
}
