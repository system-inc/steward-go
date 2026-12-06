package gotest

import (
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
	// races counts the race reports the package printed, and firstRace is the first whole: test2json gives a report
	// to whichever test it was framing, often one that passed, so a report is read from the stream itself.
	races      int
	firstRace  []string
	insideRace bool
	// timed are the top-level tests with budgets that ended, kept until the package reports, when they are judged
	// only if it ran and passed.
	timed []timedUnit
	// ended are the package's tests that ended so far, counted into the run's once the package reports, unless its
	// result was replayed.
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
	if event.Test == "" {
		account.output = append(account.output, line)
		return
	}
	if account.testOutput == nil {
		account.testOutput = map[string][]string{}
	}
	account.testOutput[event.Test] = append(account.testOutput[event.Test], line)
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
