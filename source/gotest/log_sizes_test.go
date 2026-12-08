package gotest

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// passingStream is what a go test that kept the work directory work prints when each of packages ran one test that
// passed.
func passingStream(work string, packages ...string) string {
	stream := workLine(work)
	for _, importPath := range packages {
		stream += `{"Action":"start","Package":"` + importPath + `"}` + "\n" +
			`{"Action":"run","Package":"` + importPath + `","Test":"TestIt"}` + "\n" +
			`{"Action":"pass","Package":"` + importPath + `","Test":"TestIt","Elapsed":0}` + "\n" +
			`{"Action":"pass","Package":"` + importPath + `","Elapsed":0.1}` + "\n"
	}
	return stream
}

// replayedStream is what a go test that kept the work directory work prints when importPath replayed.
func replayedStream(work string, importPath string) string {
	return workLine(work) +
		`{"Action":"output","Package":"` + importPath + `","Output":"ok  \t` + importPath + `\t(cached)\n"}` + "\n" +
		`{"Action":"pass","Package":"` + importPath + `","Elapsed":0}` + "\n"
}

// judgedRun is what one step that ran a plan and judged its logs left: what JudgeLogSizes answered first and again,
// and the report and standard output the run wrote.
type judgedRun struct {
	judged      error
	judgedAgain error
	result      planRan
}

// judgeRun runs plan as the one Test step of a verify, its go tests through answer, then judges the logs logsFor
// answers for what it ran, twice, and reads the report.
func judgeRun(t *testing.T, plan Plan, answer func(arguments []string) fakeAnswer,
	logsFor func(ran TestsRan) TestLogsRead,
) judgedRun {
	t.Helper()
	judged := judgedRun{}
	fake := &fakeTestGo{answer: answer}
	standardOutput := &lockedBuffer{}
	project := steward.Project{Name: "fixture", Verify: &steward.Command{Steps: []steward.Step{{
		Name:  "Tests",
		Phase: report.PhaseTest,
		Run: func(stepContext *steward.Context) error {
			judged.result.ran, judged.result.err = RunTests(stepContext, plan)
			logs := logsFor(judged.result.ran)
			judged.judged = judged.result.ran.JudgeLogSizes(stepContext, logs)
			judged.judgedAgain = judged.result.ran.JudgeLogSizes(stepContext, logs)
			return errors.Join(judged.result.err, judged.result.ran.WriteUnits(stepContext, nil), judged.judged)
		},
	}}}}
	start := time.Date(2026, time.December, 7, 12, 0, 0, 0, time.UTC)
	var standardError bytes.Buffer
	judged.result.exit = steward.Run(project, []string{"verify"}, steward.Environment{
		StandardOutput:   standardOutput,
		StandardError:    &standardError,
		Variables:        map[string]string{},
		WorkingDirectory: t.TempDir(),
		Now:              func() time.Time { return start },
		Tools:            fake.runner(),
	})
	judged.result.output = standardOutput.String()
	read, readError := report.ReadLog(strings.NewReader(judged.result.output),
		report.ReadOptions{Exit: new(judged.result.exit)})
	if readError != nil || read.Answer != report.AnswerRead {
		t.Fatalf("the report doesn't read: %v %v\n%s", readError, read.Refusal, judged.result.output)
	}
	judged.result.report = read
	judged.result.stderr = standardError.String()
	return judged
}

// logCounts are a run's counts less the three standard ones.
func logCounts(result planRan) []string {
	counts := []string{}
	for _, count := range result.counts() {
		if !strings.HasPrefix(count, "Tests Tests") {
			counts = append(counts, count)
		}
	}
	return counts
}

// failuresSaid are a run's Failures, each where and its message.
func failuresSaid(result planRan) []string {
	failures := []string{}
	for _, failure := range result.failures() {
		where := "-"
		if failure.Where != nil {
			where = *failure.Where
		}
		failures = append(failures, where+" | "+failure.Message)
	}
	return failures
}

// sizedLogs are logs holding measures by work directory and then by package, each read.
func sizedLogs(measures map[string]map[string][]LogMeasure) TestLogsRead {
	reads := map[string]map[string][]string{}
	for work, packages := range measures {
		reads[work] = map[string][]string{}
		for importPath := range packages {
			reads[work][importPath] = []string{LogHeaderLine}
		}
	}
	return TestLogsRead{Reads: reads, Measures: measures}
}

// runtimeHeavy is a measure of a log that read the Go installation over and over.
var runtimeHeavy = LogMeasure{Bytes: 5000, Lines: 90, Prefixes: []LogPrefix{
	{Prefix: "GOROOT/src/runtime", Lines: 60}, {Prefix: "TMPDIR/TestLoads7/001", Lines: 20}, {Prefix: "getenv", Lines: 9},
}}

// TestEachPackageThatRanSaysItsLogSize writes a Count of its own for each package that ran, Passed or Failed, holding
// the largest of its logs across its runs, a race run's among them, under TestLogCount and its import path: a package
// that replayed left no log and writes none, nothing fails with no bound, and a second judgment writes nothing.
func TestEachPackageThatRanSaysItsLogSize(t *testing.T) {
	t.Parallel()
	plan := Plan{Packages: []string{alphaPackage, betaPackage, emptyPackage}, Races: []RaceToken{{Package: alphaPackage}}}
	judged := judgeRun(t, plan, func(arguments []string) fakeAnswer {
		if isRace(arguments) {
			return fakeAnswer{stream: passingStream("/tmp/go-build2", alphaPackage)}
		}
		return fakeAnswer{stream: passingStream("/tmp/go-build1", alphaPackage, betaPackage) +
			strings.TrimPrefix(replayedStream("/tmp/go-build1", emptyPackage), workLine("/tmp/go-build1"))}
	}, func(TestsRan) TestLogsRead {
		return sizedLogs(map[string]map[string][]LogMeasure{
			"go-build1": {alphaPackage: {{Bytes: 300, Lines: 4}}, betaPackage: {{Bytes: 120, Lines: 2}}},
			"go-build2": {alphaPackage: {{Bytes: 700, Lines: 9}}},
		})
	})
	expectEqual(t, "the log counts", logCounts(judged.result), []string{
		"Tests TestLogBytes " + alphaPackage + " 700",
		"Tests TestLogBytes " + betaPackage + " 120",
	})
	if judged.judged != nil || judged.result.stepOutcome() != report.StepPassed {
		t.Errorf("with no bound the judgment answered %v and the step %s, want nil and Passed", judged.judged,
			judged.result.stepOutcome())
	}
	if !errors.Is(judged.judgedAgain, ErrLogsJudged) {
		t.Errorf("a second judgment answered %v, want ErrLogsJudged", judged.judgedAgain)
	}
}

// TestALogPastThePlansBoundFailsItsPackage fails each package whose log passes the plan's bound, and only past it, a
// Failure naming the package, its size, the bound, and its log's largest path prefixes with their lines; a log at the
// bound is within it.
func TestALogPastThePlansBoundFailsItsPackage(t *testing.T) {
	t.Parallel()
	plan := Plan{Packages: []string{alphaPackage, betaPackage}, TestLogBound: 4999}
	judged := judgeRun(t, plan, func([]string) fakeAnswer {
		return fakeAnswer{stream: passingStream("/tmp/go-build1", alphaPackage, betaPackage)}
	}, func(TestsRan) TestLogsRead {
		return sizedLogs(map[string]map[string][]LogMeasure{
			"go-build1": {alphaPackage: {runtimeHeavy}, betaPackage: {{Bytes: 4999, Lines: 70}}},
		})
	})
	expectEqual(t, "the failures", failuresSaid(judged.result), []string{
		alphaPackage + " | " + alphaPackage + "'s test log is 5000 bytes as go wrote it, past the plan's bound of " +
			"4999 bytes; of its 90 lines, the most read 60 under GOROOT/src/runtime, 20 under TMPDIR/TestLoads7/001, " +
			"9 under getenv",
	})
	expectEqual(t, "the log counts", logCounts(judged.result), []string{
		"Tests TestLogBytes " + alphaPackage + " 5000",
		"Tests TestLogBytes " + betaPackage + " 4999",
	})
	if judged.judged == nil || judged.result.stepOutcome() != report.StepFailed {
		t.Errorf("a log past the bound answered %v and the step %s, want an error and Failed", judged.judged,
			judged.result.stepOutcome())
	}
}

// TestALogNotMeasuredIsNeverSizeZero says each package that ran whose log wasn't measured, and why: a folder that
// wasn't read, a work directory holding none of its logs, and a measure that isn't one. With a bound they fail the
// step in one Failure, since a size never read is never within it; with none they are said on the step's standard
// output, and no Count of zero is written for any.
func TestALogNotMeasuredIsNeverSizeZero(t *testing.T) {
	t.Parallel()
	answer := func([]string) fakeAnswer {
		return fakeAnswer{stream: passingStream("/tmp/go-build1", alphaPackage, betaPackage)}
	}
	someMeasured := func(TestsRan) TestLogsRead {
		return sizedLogs(map[string]map[string][]LogMeasure{
			"go-build1": {betaPackage: {{Unread: "its measure testlog.txt.measure.json isn't one: it counts no lines"}}},
		})
	}
	unreadFolder := func(TestsRan) TestLogsRead { return TestLogsRead{} }
	for _, row := range []struct {
		name    string
		bound   uint64
		logs    func(TestsRan) TestLogsRead
		failure string
		output  []string
	}{
		{"a folder unread, with a bound", 100, unreadFolder, " | the test logs of 2 packages that ran weren't measured, " +
			"so the plan's bound of 100 bytes can't be held: " + alphaPackage + ": the tests' work folder wasn't read. " +
			betaPackage + ": the tests' work folder wasn't read", nil},
		{"some unmeasured, with a bound", 100, someMeasured, " | the test logs of 2 packages that ran weren't " +
			"measured, so the plan's bound of 100 bytes can't be held: " + alphaPackage + ": its work directory " +
			"go-build1 holds none of it. " + betaPackage + ": its measure testlog.txt.measure.json isn't one: it " +
			"counts no lines", nil},
		{"some unmeasured, with no bound", 0, someMeasured, "", []string{
			"gotest: a test log wasn't measured, " + alphaPackage + ": its work directory go-build1 holds none of it",
			"gotest: a test log wasn't measured, " + betaPackage + ": its measure testlog.txt.measure.json isn't " +
				"one: it counts no lines",
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			judged := judgeRun(t, Plan{Packages: []string{alphaPackage, betaPackage}, TestLogBound: row.bound}, answer,
				row.logs)
			expectEqual(t, "the log counts", logCounts(judged.result), []string{})
			if row.failure == "" {
				expectEqual(t, "the failures", failuresSaid(judged.result), []string{})
				if judged.judged != nil || judged.result.stepOutcome() != report.StepPassed {
					t.Errorf("the judgment answered %v and the step %s, want nil and Passed", judged.judged,
						judged.result.stepOutcome())
				}
			} else {
				expectEqual(t, "the failures", failuresSaid(judged.result), []string{"-" + row.failure})
				if judged.judged == nil || judged.result.stepOutcome() != report.StepFailed {
					t.Errorf("the judgment answered %v and the step %s, want an error and Failed", judged.judged,
						judged.result.stepOutcome())
				}
			}
			said := []string{}
			for line := range strings.SplitSeq(judged.result.output, "\n") {
				if strings.HasPrefix(line, "gotest: a test log") {
					said = append(said, line)
				}
			}
			expectEqual(t, "the lines said", said, append([]string{}, row.output...))
		})
	}
}

// TestALogCountsNamePastTheBoundIsCut writes the size of a package whose count's name would pass the report's bound on
// a text under that name cut as the writer cuts every text, its end replaced by how long it was, beside a package's
// whose name fits.
func TestALogCountsNamePastTheBoundIsCut(t *testing.T) {
	t.Parallel()
	long := fixtureModule + "/" + strings.Repeat("deep/", 80) + "leaf"
	judged := judgeRun(t, Plan{Packages: []string{long, alphaPackage}}, func([]string) fakeAnswer {
		return fakeAnswer{stream: passingStream("/tmp/go-build1", long, alphaPackage)}
	}, func(TestsRan) TestLogsRead {
		return sizedLogs(map[string]map[string][]LogMeasure{
			"go-build1": {long: {{Bytes: 64, Lines: 2}}, alphaPackage: {{Bytes: 32, Lines: 1}}},
		})
	})
	name := TestLogCount + " " + long
	marker := fmt.Sprintf(" [cut from %d characters]", len(name))
	cut := name[:report.TextBound-len(marker)] + marker
	expectEqual(t, "the log counts", logCounts(judged.result), []string{
		"Tests TestLogBytes " + alphaPackage + " 32",
		"Tests " + cut + " 64",
	})
}
