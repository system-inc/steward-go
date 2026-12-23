package gotest

import (
	"fmt"
	"slices"
	"strings"
)

// testEvent is one line of `go test -json` (go doc test2json), with the fields RunTests reads.
type testEvent struct {
	Action  string
	Package string
	Test    string
	Output  string
	// Elapsed is a pass's or a fail's seconds: a package's is its test binary's run, its compile not counted.
	Elapsed float64
	// ImportPath names the package a build-output or build-fail line is about, and FailedBuild, on a package's fail,
	// the package whose build failed it, as ImportPath names it.
	ImportPath  string
	FailedBuild string
}

// timeoutPanic opens what a test binary prints when go test's -timeout ends it (testing's own words).
const timeoutPanic = "panic: test timed out after "

// The words Go's runtime opens a process's last output with: a panic nothing recovered, and an error none can, such as
// two goroutines writing one map.
const (
	panicOpening      = "panic: "
	fatalErrorOpening = "fatal error: "
)

// raceReportStart and raceReportRule are the race detector's words opening each report it prints, and the rule
// around it.
const (
	raceReportStart = "WARNING: DATA RACE"
	raceReportRule  = "=================="
)

// packageAccount is what one package has said in a stream so far, kept until it reports, for the Failures of a
// package that failed.
type packageAccount struct {
	// testOutput is each test's own lines, by its whole name, the frames that announce a test left out.
	testOutput map[string][]string
	// failedTests are the tests that failed, subtests among them, in the order they failed.
	failedTests []string
	// output is the package's lines said outside any test.
	output []string
	// replayed is whether the package's result was replayed from Go's test cache, as its own output says.
	replayed bool
	// timeout is everything the package printed from its timeout's panic on: the tests still running and every
	// goroutine's stack. test2json gives that text to whichever test it was framing, which then never ends, so it is
	// kept as the package's.
	timeout []string
	// running are the tests that started and haven't ended, in the order they started, one paused for its parallel turn
	// left out, so once the process has ended they are the ones that were running as it did.
	running []string
	// crash is what the process printed as it died of a panic or a fatal error, its first lines, crashLines how many it
	// printed, and crashTest the test test2json gave them to. A panic in a test's own goroutine fails that test, whose
	// lines hold it, and any other death leaves the test it was given to without an end. So these are dropped when that
	// test ends, as one that only printed such words does.
	crash      []string
	crashLines int
	crashTest  string
	// races counts the race reports the package printed, and firstRace is the first whole: test2json gives a report
	// to whichever test it was framing, often one that passed, so a report is read from the stream itself.
	races      int
	firstRace  []string
	insideRace bool
	// timed are the top-level tests with budgets that ended, kept until the package reports, when they are judged
	// only if it ran and passed.
	timed []timedUnit
	// ended are the package's tests that ended so far, counted into the run's once the package reports, its passes as
	// replayed when its result was replayed.
	ended testsEnded
}

// testsEnded counts tests by how each ended: every test that ends in go test's events, a subtest and the test holding
// it each one, as nexus's node:test kit counts every test of a file, the tests holding others among them.
type testsEnded struct {
	passed  uint64
	failed  uint64
	skipped uint64
}

// count counts one event: a test's pass, fail or skip, and nothing for a package's end or any other action.
func (ended *testsEnded) count(event testEvent) {
	if event.Test == "" {
		return
	}
	switch event.Action {
	case "pass":
		ended.passed++
	case "fail":
		ended.failed++
	case "skip":
		ended.skipped++
	}
}

// add counts other's tests among these.
func (ended *testsEnded) add(other testsEnded) {
	ended.passed += other.passed
	ended.failed += other.failed
	ended.skipped += other.skipped
}

// read takes one output event of the package into its account.
func (account *packageAccount) read(event testEvent) {
	line := strings.TrimRight(event.Output, "\n")
	text := strings.TrimSpace(line)
	if slices.Contains(strings.Fields(text), "(cached)") && event.Test == "" {
		account.replayed = true
	}
	switch {
	case text == raceReportStart:
		account.races++
		account.insideRace = true
		if account.races == 1 {
			account.firstRace = []string{raceReportRule, line}
		}
	case account.insideRace && text == raceReportRule:
		account.insideRace = false
		if account.races == 1 {
			account.firstRace = append(account.firstRace, line)
		}
	case account.insideRace && account.races == 1:
		account.firstRace = append(account.firstRace, line)
	}
	if len(account.timeout) > 0 || strings.HasPrefix(text, timeoutPanic) {
		account.timeout = append(account.timeout, line)
		return
	}
	if strings.HasPrefix(line, "=== ") {
		return
	}
	account.readCrash(event.Test, line)
	if event.Test == "" {
		account.output = append(account.output, line)
		return
	}
	if account.testOutput == nil {
		account.testOutput = map[string][]string{}
	}
	account.testOutput[event.Test] = append(account.testOutput[event.Test], line)
}

// readCrash keeps line, given to test, among the crash's when it opens one or one is open already.
func (account *packageAccount) readCrash(test string, line string) {
	if account.crashLines == 0 {
		if !strings.HasPrefix(line, panicOpening) && !strings.HasPrefix(line, fatalErrorOpening) {
			return
		}
		account.crashTest = test
	}
	account.crashLines++
	if len(account.crash) < failureLinesBound {
		account.crash = append(account.crash, line)
	}
}

// track keeps which tests are running by one event of the package's.
func (account *packageAccount) track(event testEvent) {
	if event.Test == "" {
		return
	}
	switch event.Action {
	case "run", "cont":
		if !slices.Contains(account.running, event.Test) {
			account.running = append(account.running, event.Test)
		}
	case "pause", "pass", "fail", "skip":
		account.running = slices.DeleteFunc(account.running, func(test string) bool { return test == event.Test })
		if account.crashTest == event.Test {
			account.crash, account.crashLines, account.crashTest = nil, 0, ""
		}
	}
}

// diedInAnotherTest says whether the process died in a test that never ended, so no failed test's lines say how.
func (account *packageAccount) diedInAnotherTest() bool {
	return account.crashLines > 0 && account.crashTest != ""
}

// diedSaid is the tests running as the process ended (runningSaid) and the line its crash opened with, when it crashed,
// for a Failure's message, since a person at a terminal is told that alone of a Failure that names no test.
func (account *packageAccount) diedSaid() string {
	if account.crashLines == 0 {
		return account.runningSaid()
	}
	return account.runningSaid() + ": " + account.crash[0]
}

// runningSaid names the tests that were running as the process ended, as `, while TestServes was running`, a test
// waiting on a subtest left out and at most packagesSaid of them named, and is empty when none was.
func (account *packageAccount) runningSaid() string {
	running := account.runningLeaves()
	verb := " was running"
	if len(running) > 1 {
		verb = " were running"
	}
	switch rest := len(running) - packagesSaid; {
	case len(running) == 0:
		return ""
	case rest > 0:
		return ", while " + strings.Join(running[:packagesSaid], ", ") + fmt.Sprintf(" and %d more", rest) + verb
	}
	return ", while " + strings.Join(running, ", ") + verb
}

// runningLeaves are the running tests none of whose subtests is running, since a test waits on its subtests.
func (account *packageAccount) runningLeaves() []string {
	return slices.DeleteFunc(slices.Clone(account.running), func(test string) bool {
		return slices.ContainsFunc(account.running, func(other string) bool { return strings.HasPrefix(other, test+"/") })
	})
}

// processLines are the lines of a Failure of a package whose process failed outside any test. A crash's first lines say
// what happened and where, so they are kept, and the first race report after them, since a race is often why. With no
// crash, as when a test calls os.Exit, they are what each test still running printed, then what the package did.
func (account *packageAccount) processLines() []string {
	if account.crashLines == 0 {
		lines := []string{}
		for _, test := range account.running {
			lines = append(lines, account.testOutput[test]...)
		}
		return slices.Concat(lines, account.output, account.firstRace)
	}
	race := firstLines(account.firstRace, len(account.firstRace), failureLinesBound-crashLinesBesideRace)
	return slices.Concat(firstLines(account.crash, account.crashLines, failureLinesBound-len(race)), race)
}

// firstLines are the first of lines, count when more came than lines holds, at most bound of them, the last kept saying
// how many were cut when there were more.
func firstLines(lines []string, count int, bound int) []string {
	if count <= bound {
		return lines
	}
	return append(slices.Clone(lines[:bound-1]), fmt.Sprintf("[the last %d lines cut, from %d]", count-(bound-1), count))
}

// failureLinesBound is how many lines a Failure holds, as report.FailureLines keeps them, and ownLinesShown how many
// of a failed test's own last lines its Failure keeps after the race reports it opens with under the race detector.
// crashLinesBesideRace is how many of a crash's first lines a Failure always has room for beside a race report.
const (
	failureLinesBound    = 30
	ownLinesShown        = 8
	crashLinesBesideRace = 12
)

// failureLines are a failed test's lines for its Failure: its own, as test2json framed them. In a package where the
// race detector reported a race, they open with the race reports said under the test, or the package's first when
// none was, since test2json gives a report to whichever test it was framing, often one that passed, and the one a test
// failed on reads as its own. The reports fill what of a Failure's lines the test's last ownLinesShown leave, cut at
// their end, so a test that printed a flood of reports shows its first ones whole, not the tail of its last.
func (account *packageAccount) failureLines(test string) []string {
	own := account.testOutput[test]
	if account.races == 0 {
		return own
	}
	reports, rest := splitRaceReports(own)
	if len(reports) == 0 {
		reports = account.firstRace
	}
	kept := lastLines(rest, ownLinesShown)
	room := failureLinesBound - len(kept)
	if len(reports) > room {
		reports = append(slices.Clone(reports[:room-1]), fmt.Sprintf("[the last %d lines of race reports cut, from %d]",
			len(reports)-(room-1), len(reports)))
	}
	return slices.Concat(reports, kept)
}

// splitRaceReports parts a test's lines into the race reports among them, each from its opening rule to its closing
// one, and the rest, each in its order.
func splitRaceReports(lines []string) ([]string, []string) {
	reports, rest := []string{}, []string{}
	inside := false
	for index, line := range lines {
		text := strings.TrimSpace(line)
		opens := text == raceReportStart ||
			(text == raceReportRule && index+1 < len(lines) && strings.TrimSpace(lines[index+1]) == raceReportStart)
		switch {
		case !inside && opens:
			inside = true
			reports = append(reports, line)
		case inside:
			reports = append(reports, line)
			inside = text != raceReportRule
		default:
			rest = append(rest, line)
		}
	}
	return reports, rest
}

// lastLines are the last count of lines, the first kept saying how many came before when there were more, as
// report.FailureLines says it.
func lastLines(lines []string, count int) []string {
	if len(lines) <= count {
		return lines
	}
	kept := lines[len(lines)-(count-1):]
	return append([]string{fmt.Sprintf("[the first %d lines cut, from %d]", len(lines)-len(kept), len(lines))}, kept...)
}

// failedLeaves are the failed tests none of whose subtests failed, the ones to rerun: a test fails when a subtest of
// it does, and the subtest is the one that says why.
func (account *packageAccount) failedLeaves() []string {
	leaves := []string{}
	for _, failed := range account.failedTests {
		if !slices.ContainsFunc(account.failedTests, func(other string) bool {
			return strings.HasPrefix(other, failed+"/")
		}) {
			leaves = append(leaves, failed)
		}
	}
	return leaves
}
