package gotest

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// TestLogCount opens the name of the Count JudgeLogSizes writes for each package that ran, before a space and the
// package's import path: `TestLogBytes example.com/module/check`.
const TestLogCount = "TestLogBytes"

// logBoundShown is how many packages past the plan's TestLogBound get a Failure of their own; the rest are named in
// one more, as failedTestsShown keeps a red package's tests.
const logBoundShown = 20

// ErrLogsJudged is answered by a JudgeLogSizes after the first, which writes nothing, since a Count's name repeated on
// one step makes a runner's framed reader drop every count of it.
var ErrLogsJudged = errors.New("gotest: the run's test logs are judged already, and a package's size is written once")

// JudgeLogSizes writes how large each package that ran left its test log, and holds each to the plan's TestLogBound.
// logs is TestLogs' answer for the folder the run's work directories were kept in, its zero value when the folder
// didn't read. A package that ran, Passed or Failed, is matched to its logs by its go test's work directory and its
// import path, as WriteUnits matches a Rerun; a package replayed from Go's test cache ran no binary and left no log.
//
// Each package's size is the largest of its logs as go wrote it (LogMeasure), across its shards and its race runs,
// since a bound holds each log a binary writes, written as a Count of its own named TestLogCount, a space and its
// import path, so a package's size can be read growing across runs before it bites and no name repeats on the step.
// A name past the report's bound on a text, 400 characters (report.TextBound), is cut as the writer cuts every text,
// its end replaced by how long it was; two import paths that long, alike up to the cut and of one length, would cut to
// one name.
//
// With a bound, a package whose size passes it fails, a Failure naming it, its size, the bound and its log's largest
// path prefixes with their lines, and so does every package that ran and whose log wasn't measured, in one Failure
// saying why each, since a size never read is never within a bound; JudgeLogSizes then answers an error saying it.
// With none, a log that wasn't measured is said on the step's standard output. A second call, of this TestsRan or a
// copy, writes nothing and answers ErrLogsJudged.
func (ran TestsRan) JudgeLogSizes(stepContext *steward.Context, logs TestLogsRead) error {
	if ran.logsJudged == nil || !ran.logsJudged.CompareAndSwap(false, true) {
		return ErrLogsJudged
	}
	largest, unmeasured := map[string]LogMeasure{}, map[string][]string{}
	for _, held := range ran.Units {
		if held.Unit.Outcome != report.StepPassed && held.Unit.Outcome != report.StepFailed {
			continue
		}
		// A unit that passed or failed was reported by a go test that started, so its run is one of ran.Runs.
		if held.Run < 0 || held.Run >= len(ran.Runs) {
			unmeasured[held.Package] = append(unmeasured[held.Package], "its go test isn't among the run's")
			continue
		}
		work := ran.Runs[held.Run].Work
		missing := logsMissing(logs.Reads, work)
		measures := logs.Measures[work][held.Package]
		if missing == "" && len(measures) == 0 {
			missing = "its work directory " + work + " holds none of it"
		}
		if missing != "" {
			unmeasured[held.Package] = append(unmeasured[held.Package], missing)
			continue
		}
		for _, measure := range measures {
			if measure.Unread != "" {
				unmeasured[held.Package] = append(unmeasured[held.Package], measure.Unread)
				continue
			}
			if kept, seen := largest[held.Package]; !seen || measure.Bytes > kept.Bytes {
				largest[held.Package] = measure
			}
		}
	}
	var unwritten error
	keep := func(written error) {
		if written != nil && unwritten == nil {
			unwritten = written
		}
	}
	past := []string{}
	for _, importPath := range slices.Sorted(maps.Keys(largest)) {
		measure := largest[importPath]
		keep(stepContext.Count(TestLogCount+" "+importPath, measure.Bytes))
		if ran.logBound > 0 && measure.Bytes > ran.logBound {
			past = append(past, importPath)
		}
	}
	for index, importPath := range past {
		measure := largest[importPath]
		if index == logBoundShown {
			keep(stepContext.Failure(report.Failure{Message: fmt.Sprintf("and %d more packages' test logs passed "+
				"the plan's bound of %d bytes: %s", len(past)-logBoundShown, ran.logBound,
				strings.Join(past[logBoundShown:], ", "))}))
			break
		}
		keep(stepContext.Failure(report.Failure{
			Where: new(importPath),
			Message: fmt.Sprintf("%s's test log is %d bytes as go wrote it, past the plan's bound of %d bytes; "+
				"of its %d lines, %s", importPath, measure.Bytes, ran.logBound, measure.Lines,
				prefixesSaid(measure.Prefixes)),
		}))
	}
	unread := slices.Sorted(maps.Keys(unmeasured))
	whys := []string{}
	for _, importPath := range unread {
		whys = append(whys, importPath+": "+strings.Join(slices.Compact(slices.Sorted(slices.Values(
			unmeasured[importPath]))), "; "))
	}
	switch {
	case len(unread) > 0 && ran.logBound > 0:
		keep(stepContext.Failure(report.Failure{Message: fmt.Sprintf("the test logs of %d packages that ran weren't "+
			"measured, so the plan's bound of %d bytes can't be held: %s", len(unread), ran.logBound,
			strings.Join(whys, ". "))}))
	case len(unread) > 0:
		for _, why := range whys {
			_, _ = fmt.Fprintf(stepContext.StandardOutput, "gotest: a test log wasn't measured, %s\n", why)
		}
	}
	var judged error
	switch {
	case len(past) > 0 && len(unread) > 0 && ran.logBound > 0:
		judged = fmt.Errorf("gotest: %d packages' test logs passed the plan's bound of %d bytes, and %d weren't "+
			"measured", len(past), ran.logBound, len(unread))
	case len(past) > 0:
		judged = fmt.Errorf("gotest: %d packages' test logs passed the plan's bound of %d bytes", len(past),
			ran.logBound)
	case len(unread) > 0 && ran.logBound > 0:
		judged = fmt.Errorf("gotest: %d packages' test logs weren't measured, so the plan's bound of %d bytes "+
			"can't be held", len(unread), ran.logBound)
	}
	return errors.Join(judged, unwritten)
}

// prefixesSaid is a log's largest path prefixes in words, each with its lines, the largest first.
func prefixesSaid(prefixes []LogPrefix) string {
	if len(prefixes) == 0 {
		return "none read under a path"
	}
	said := make([]string, len(prefixes))
	for index, prefix := range prefixes {
		said[index] = fmt.Sprintf("%d under %s", prefix.Lines, prefix.Prefix)
	}
	return "the most read " + strings.Join(said, ", ")
}
