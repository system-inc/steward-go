package steward

import (
	"bytes"
	"io"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/system-inc/steward-go/source/report"
)

// The line guard holds what a frame needs: a frame always starts its own line, whether standard output, standard error
// or both were left mid-line before it, so a log that joins the two streams still reads whole.

// joinedGuard is a guard over one joined log, as a runner that reads both streams as one sees it.
func joinedGuard() (*bytes.Buffer, *lineGuard) {
	log := &bytes.Buffer{}
	return log, newLineGuard(log, log)
}

// writeTo writes text to a stream, failing the test when it can'test.
func writeTo(test *testing.T, stream io.Writer, text string) {
	test.Helper()
	if _, failure := stream.Write([]byte(text)); failure != nil {
		test.Fatalf("writing %q: %v", text, failure)
	}
}

// TestALineThroughLineStartStartsItsOwnLine writes a frame after each way the two streams can be left, and reads the
// joined log.
func TestALineThroughLineStartStartsItsOwnLine(test *testing.T) {
	test.Parallel()
	cases := []struct {
		name   string
		output string
		error  string
		joined string
	}{
		{name: "AfterNothing", joined: "frame\n"},
		{name: "AfterWholeLinesOnBothStreams", output: "out\n", error: "error\n", joined: "out\nerror\nframe\n"},
		{name: "AfterHalfALineOnStandardOutput", output: "out", joined: "out\nframe\n"},
		{name: "AfterHalfALineOnStandardError", error: "error", joined: "error\nframe\n"},
		{name: "AfterHalfALineOnEachStream", output: "out", error: "error", joined: "outerror\nframe\n"},
		{
			name:   "AfterHalfALineOnStandardErrorThatCameAfterAWholeOneOnStandardOutput",
			output: "out\n",
			error:  "error",
			joined: "out\nerror\nframe\n",
		},
	}
	for _, row := range cases {
		test.Run(row.name, func(test *testing.T) {
			test.Parallel()
			log, guard := joinedGuard()
			writeTo(test, guard, row.output)
			writeTo(test, standardErrorView{guard: guard}, row.error)
			writeTo(test, lineStart{guard: guard}, "frame\n")
			if log.String() != row.joined {
				test.Errorf("the joined log is %q, where %q was expected", log.String(), row.joined)
			}
		})
	}
}

// TestStandardErrorMidLineAgainGetsAnotherNewline leaves standard error mid-line again after a frame, and the next
// frame still starts its own line.
func TestStandardErrorMidLineAgainGetsAnotherNewline(test *testing.T) {
	test.Parallel()
	log, guard := joinedGuard()
	errorView := standardErrorView{guard: guard}
	writeTo(test, errorView, "one")
	writeTo(test, lineStart{guard: guard}, "frame 1\n")
	writeTo(test, errorView, "two")
	writeTo(test, lineStart{guard: guard}, "frame 2\n")
	writeTo(test, errorView, "three\n")
	writeTo(test, lineStart{guard: guard}, "frame 3\n")
	if want := "one\nframe 1\ntwo\nframe 2\nthree\nframe 3\n"; log.String() != want {
		test.Errorf("the joined log is %q, where %q was expected", log.String(), want)
	}
}

// TestAnEmptyWriteLeavesTheLineAsItWas writes nothing to standard error after half a line, and the frame still starts
// its own line.
func TestAnEmptyWriteLeavesTheLineAsItWas(test *testing.T) {
	test.Parallel()
	log, guard := joinedGuard()
	writeTo(test, standardErrorView{guard: guard}, "half")
	writeTo(test, standardErrorView{guard: guard}, "")
	writeTo(test, lineStart{guard: guard}, "frame\n")
	if want := "half\nframe\n"; log.String() != want {
		test.Errorf("the joined log is %q, where %q was expected", log.String(), want)
	}
}

// TestAProgramLeavingHalfALineOnEachStreamLeavesALogThatReadsWhole runs a real program that leaves half a line on
// standard output and half on standard error, with both streams joined into one log, and reads the log back.
func TestAProgramLeavingHalfALineOnEachStreamLeavesALogThatReadsWhole(test *testing.T) {
	test.Parallel()
	if runtime.GOOS == "windows" {
		test.Skip("runs /bin/sh, which Windows lacks")
	}
	project := Project{Name: "example", Verify: &Command{Steps: []Step{{
		Name:  "Tests",
		Phase: report.PhaseTest,
		Run: func(stepContext *Context) error {
			_, failure := stepContext.RunTool(Tool{
				Name:      "/bin/sh",
				Arguments: []string{"-c", `printf 'half out'; printf 'half error' >&2`},
			})
			return failure
		},
	}}}}
	var log bytes.Buffer
	start := time.Date(2026, time.December, 3, 12, 0, 0, 0, time.UTC)
	exit := Run(project, []string{"verify", "--report", "Log"}, Environment{
		StandardOutput:   &log,
		StandardError:    &log,
		Variables:        map[string]string{},
		WorkingDirectory: test.TempDir(),
		Now:              func() time.Time { return start },
		Tools:            ToolRunner{Find: exec.LookPath, Run: runToolCommand},
	})
	if exit != 0 {
		test.Fatalf("the run exited %d:\n%s", exit, log.String())
	}
	if !strings.Contains(log.String(), "half error\n") {
		test.Errorf("the program's half line wasn't ended before the next frame:\n%s", log.String())
	}
	read, failure := report.ReadLog(bytes.NewReader(log.Bytes()), report.ReadOptions{Exit: new(exit)})
	if failure != nil {
		test.Fatalf("reading the log: %v", failure)
	}
	if read.Answer != report.AnswerRead {
		test.Fatalf("the joined log doesn't read: %v\n%s", read.Refusal, log.String())
	}
	if read.Outcome != report.OutcomePassed {
		test.Errorf("the joined log reads %s", read.Outcome)
	}
}
