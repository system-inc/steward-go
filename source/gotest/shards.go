package gotest

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// A package whose test binary is slow alone runs as several go tests, each a shard of its top-level tests, side by
// side. One process that starts many children of its own pays for every fork in proportion to its heap and to the
// threads faulting on it at once, so several small processes on two threads each run the same tests in a fraction of
// one large process's wall and system time. The shards' one result is read from them all, and only once every test
// the package's listing holds is proved to have ended exactly once across them: a test no shard ran, or one two
// shards ran, would otherwise pass unseen.

// ShardPinPlatformSeparator divides a pin's platform from its tests, `<goos>:<test>`, and ShardPinTestSeparator joins
// the tests of one pin, `<test>+<test>`. No test's name holds either.
const (
	ShardPinPlatformSeparator = ":"
	ShardPinTestSeparator     = "+"
)

// shardThreads is the fewest threads a shard's test binary runs on, as its GOMAXPROCS, when the plan's
// ShardGoMaxProcs says none (shardGoMaxProcs), and how many cores a shard is counted to take when a row asks for one
// shard per core pair.
const shardThreads = 2

// ShardRow is one package whose tests run in shards: how many, and which tests are dealt a shard of their own.
type ShardRow struct {
	// Package is the package's import path, as Plan.Packages names it. A row runs only when its package is among the
	// plan's Packages, is a race token's package with no run, or is a test job's.
	Package string
	// Shards is how many shards its tests are dealt into, the pins' among them; 0 is one shard per two of the plan's
	// Cores. Either way the rest of the listing is dealt over at least one shard and never more than it holds tests.
	Shards int
	// Pins are tests dealt a shard of their own before the rest are dealt, so a test slow alone, or tests that share a
	// costly setup, don't hold up the others.
	Pins []ShardPin
}

// ShardPin is one or more top-level tests dealt one shard together, on every platform or on one alone.
type ShardPin struct {
	// Platform is the operating system the pin holds on alone, as GOOS names it, for tests compiled only there; on any
	// other the pin is set aside, and said. Empty holds on every platform.
	Platform string
	// Tests are the top-level tests the pin deals into its shard. Each must be in the package's listing wherever the
	// pin holds, or the run fails, since the plan names a test that isn't there.
	Tests []string
}

// ParseShardRow reads a row written as one line, `<import path> <shards> <pin>...`, each pin as ParseShardPin reads
// it.
func ParseShardRow(line string) (ShardRow, error) {
	fields := strings.Fields(line)
	if len(fields) < 2 {
		return ShardRow{}, fmt.Errorf("gotest: the shard row %q names no package and shard count", line)
	}
	shards, shardsError := strconv.Atoi(fields[1])
	if shardsError != nil || shards < 0 {
		return ShardRow{}, fmt.Errorf("gotest: the shard row %q asks for %q shards, not a count", line, fields[1])
	}
	row := ShardRow{Package: fields[0], Shards: shards}
	for _, word := range fields[2:] {
		pin, pinError := ParseShardPin(word)
		if pinError != nil {
			return ShardRow{}, pinError
		}
		row.Pins = append(row.Pins, pin)
	}
	return row, nil
}

// String writes the row as one line, as ParseShardRow reads it.
func (row ShardRow) String() string {
	words := []string{row.Package, strconv.Itoa(row.Shards)}
	for _, pin := range row.Pins {
		words = append(words, pin.String())
	}
	return strings.Join(words, " ")
}

// ParseShardPin reads a pin written as one word: the platform and the separator when it holds on one alone, then its
// tests joined by ShardPinTestSeparator.
func ParseShardPin(word string) (ShardPin, error) {
	pin := ShardPin{}
	tests := word
	if platform, rest, found := strings.Cut(word, ShardPinPlatformSeparator); found {
		pin.Platform, tests = platform, rest
		if platform == "" {
			return ShardPin{}, fmt.Errorf("gotest: the shard pin %q names no platform before its separator", word)
		}
	}
	pin.Tests = strings.Split(tests, ShardPinTestSeparator)
	if slices.Contains(pin.Tests, "") {
		return ShardPin{}, fmt.Errorf("gotest: the shard pin %q names an empty test", word)
	}
	return pin, nil
}

// String writes the pin as one word, as ParseShardPin reads it.
func (pin ShardPin) String() string {
	tests := strings.Join(pin.Tests, ShardPinTestSeparator)
	if pin.Platform == "" {
		return tests
	}
	return pin.Platform + ShardPinPlatformSeparator + tests
}

// checkShardRows holds a plan's rows to their grammar: each names a package once, asks for no fewer than 0 shards,
// and pins only named tests.
func checkShardRows(rows []ShardRow) error {
	seen := map[string]bool{}
	for _, row := range rows {
		switch {
		case row.Package == "":
			return errors.New("gotest: a shard row names no package")
		case seen[row.Package]:
			return fmt.Errorf("gotest: %s has two shard rows", row.Package)
		case row.Shards < 0:
			return fmt.Errorf("gotest: the shard row of %s asks for %d shards", row.Package, row.Shards)
		}
		seen[row.Package] = true
		for _, pin := range row.Pins {
			if len(pin.Tests) == 0 || slices.Contains(pin.Tests, "") ||
				strings.Contains(pin.Platform, ShardPinPlatformSeparator) {
				return fmt.Errorf("gotest: the shard row of %s has the pin %q, which doesn't read", row.Package,
					pin.String())
			}
		}
	}
	return nil
}

// shardRowOf is the plan's shard row of importPath, nil when it has none.
func (plan Plan) shardRowOf(importPath string) *ShardRow {
	index := slices.IndexFunc(plan.Shards, func(row ShardRow) bool { return row.Package == importPath })
	if index < 0 {
		return nil
	}
	return &plan.Shards[index]
}

// listedTestPattern is a line of `go test -list` naming a top-level test go test runs: a test, an example or a fuzz
// target's seeds. A benchmark runs only under -bench, so none is dealt.
var listedTestPattern = regexp.MustCompile(`^(Test|Example|Fuzz)\S*$`)

// listedTests are the top-level tests a `go test -list` printed, in its order.
func listedTests(listing string) []string {
	listed := []string{}
	for line := range strings.SplitSeq(listing, "\n") {
		if name := strings.TrimRight(line, "\r"); listedTestPattern.MatchString(name) {
			listed = append(listed, name)
		}
	}
	return listed
}

// shardDeal is how a row deals its package's listing on one platform: each shard's tests, the pins set aside as
// another platform's, and the names the pins that hold here give which the listing lacks or another pin gives too.
type shardDeal struct {
	shards      [][]string
	setAside    []ShardPin
	unlisted    []string
	pinnedTwice []string
}

// dealShards deals listed, a package's top-level tests in its listing's order, into shards by row on platform, with
// cores for a row asking for one shard per two. The pins that hold on platform come first, a shard each, their tests
// together; the rest of the listing is dealt round-robin, in its order, over the shards the row's count leaves, at
// least one and never more than there are tests left. A pin naming a test the listing lacks, or one another pin names,
// deals nothing, since the plan is wrong; so does an empty listing, a package that didn't build or holds no tests,
// which runs as one go test that reports it.
func dealShards(row ShardRow, listed []string, platform string, cores int) shardDeal {
	deal := shardDeal{}
	pins := []ShardPin{}
	for _, pin := range row.Pins {
		if pin.Platform != "" && pin.Platform != platform {
			deal.setAside = append(deal.setAside, pin)
			continue
		}
		pins = append(pins, pin)
	}
	pinned := map[string]bool{}
	for _, pin := range pins {
		for _, test := range pin.Tests {
			if pinned[test] && !slices.Contains(deal.pinnedTwice, test) {
				deal.pinnedTwice = append(deal.pinnedTwice, test)
			}
			pinned[test] = true
			if len(listed) > 0 && !slices.Contains(listed, test) && !slices.Contains(deal.unlisted, test) {
				deal.unlisted = append(deal.unlisted, test)
			}
		}
	}
	if len(listed) == 0 || len(deal.unlisted) > 0 || len(deal.pinnedTwice) > 0 {
		return deal
	}
	shardCount := row.Shards
	if shardCount == 0 {
		shardCount = cores / shardThreads
	}
	restCount := len(listed) - len(pinned)
	restShards := max(min(shardCount-len(pins), restCount), 1)
	if restCount <= 0 {
		restShards = 0
	}
	for _, pin := range pins {
		deal.shards = append(deal.shards, slices.Clone(pin.Tests))
	}
	deal.shards = append(deal.shards, make([][]string, restShards)...)
	index := 0
	for _, test := range listed {
		if pinned[test] {
			continue
		}
		shard := len(pins) + index%restShards
		deal.shards[shard] = append(deal.shards[shard], test)
		index++
	}
	return deal
}

// shardRunPattern is the -run pattern that selects exactly a shard's top-level tests, and every subtest of each.
func shardRunPattern(tests []string) string {
	quoted := make([]string, len(tests))
	for index, test := range tests {
		quoted[index] = regexp.QuoteMeta(test)
	}
	return "^(" + strings.Join(quoted, "|") + ")$"
}

// shardEnd is what one shard's stream said of its test binary: how many times it reported its package, which is
// once, and its slowest top-level test so far, the first of the slowest when several tie.
type shardEnd struct {
	ends    int
	slowest *report.Slowest
}

// shardedPackage is one sharded job's package, under -race or not, and what its shards have said. A test job's names
// the job, whose flags and variables its listing and every shard carry. Its fields past job are set as the job runs,
// behind the runner's mutex.
type shardedPackage struct {
	row  ShardRow
	race bool
	job  *TestJob

	// invocations are the go tests the job started: one per shard, or the one go test of a package whose listing held
	// no test. dealt is each shard's tests, by its index from 0.
	invocations []testInvocation
	dealt       [][]string
	listed      []string
	// ends is how each shard's test binary ended, by its index from 0, and testEnds each top-level test's shards, by
	// their index from 1, once for each time it ended in one.
	ends     []shardEnd
	testEnds map[string][]int
	// red is whether one of its shards went red, the run's first or one read after its stop.
	red bool
}

// unitName is the name of each of the package's units, one a shard, as testInvocation.unitName names a plain, a
// whole-package race or a test job's run, so a reader folds a package's shards by its name.
func (sharded *shardedPackage) unitName() string {
	return testInvocation{race: sharded.race, job: sharded.job}.unitName(sharded.row.Package)
}

// shardName is one shard as a person says it, `shard 2 of 3`.
func (sharded *shardedPackage) shardName(index int) string {
	return fmt.Sprintf("shard %d of %d", index, len(sharded.dealt))
}

// readEnd takes an end event of the package said by the shard at index, from 1, into what its shards said, and
// answers the shard's unit when the event was its test binary ending: the shard as which it ran, its own outcome and
// seconds, and its slowest top-level test.
func (sharded *shardedPackage) readEnd(event testEvent, index int, account *packageAccount) (report.UnitEnded, bool) {
	end := &sharded.ends[index-1]
	if event.Test != "" {
		// A subtest stays with its parent, which ended in the same shard.
		if !strings.Contains(event.Test, "/") {
			sharded.testEnds[event.Test] = append(sharded.testEnds[event.Test], index)
			if end.slowest == nil || event.Elapsed > end.slowest.Seconds {
				end.slowest = &report.Slowest{Name: event.Test, Seconds: event.Elapsed}
			}
		}
		return report.UnitEnded{}, false
	}
	end.ends++
	unit := report.UnitEnded{
		Name:    sharded.unitName(),
		Seconds: event.Elapsed,
		Shard:   sharded.shard(index),
		Slowest: end.slowest,
	}
	switch {
	case event.Action == "fail":
		unit.Outcome = report.StepFailed
	case event.Action == "skip":
		unit.Outcome = report.StepSkipped
	case account.replayed:
		unit.Outcome = report.StepReplayed
	default:
		unit.Outcome = report.StepPassed
	}
	return unit, true
}

// shard is the shard at index, from 1, as a unit says it ran as one.
func (sharded *shardedPackage) shard(index int) *report.Shard {
	return &report.Shard{Index: uint64(index), Of: uint64(len(sharded.dealt))}
}

// holdSkipped holds every unit of the package no shard reported as Skipped, never judged: each shard's, or the
// package's one when it was never dealt, since its listing never ran or the plan was wrong, each with the reason the
// run stopped (cutReason). The mutex is held.
func (runner *testsRunner) holdSkipped(sharded *shardedPackage) {
	importPath := sharded.row.Package
	if len(sharded.dealt) == 0 {
		// A package whose listing dealt nothing is handed to one go test, when the listing ran at all.
		var invocation *testInvocation
		if len(sharded.invocations) > 0 {
			invocation = &sharded.invocations[0]
		}
		runner.holdUnit(report.UnitEnded{Name: sharded.unitName(), Outcome: report.StepSkipped,
			Reason: runner.cutReason()}, importPath, invocation)
		return
	}
	for index := range sharded.dealt {
		runner.holdUnit(report.UnitEnded{Name: sharded.unitName(), Outcome: report.StepSkipped,
			Shard: sharded.shard(index + 1), Reason: runner.cutReason()}, importPath, &sharded.invocations[index])
	}
}

// coverageGap is one way the shards failed to run each listed test exactly once: its words, and the test it names,
// empty when it names a shard.
type coverageGap struct {
	test    string
	shard   int
	message string
}

// coverageGaps is every way the package's shards failed to run its listing exactly once: a shard whose test binary
// ended more than once, a listed test that ended in no shard, in several, or in another than it was dealt, and a test
// that ended though the listing doesn't hold it.
func (sharded *shardedPackage) coverageGaps() []coverageGap {
	importPath := sharded.row.Package
	gaps := []coverageGap{}
	for index, end := range sharded.ends {
		if end.ends > 1 {
			gaps = append(gaps, coverageGap{shard: index + 1, message: fmt.Sprintf("%s of %s ended its test binary %d times",
				sharded.shardName(index+1), importPath, end.ends)})
		}
	}
	dealtTo := map[string]int{}
	for index, tests := range sharded.dealt {
		for _, test := range tests {
			dealtTo[test] = index + 1
		}
	}
	for _, test := range sharded.listed {
		ends := sharded.testEnds[test]
		switch {
		case len(ends) == 0:
			gaps = append(gaps, coverageGap{test: test, message: fmt.Sprintf("%s in %s ran in no shard", test,
				importPath)})
		case len(ends) > 1:
			gaps = append(gaps, coverageGap{test: test, message: fmt.Sprintf("%s in %s ran in shards %s", test,
				importPath, shardIndexes(slices.Sorted(slices.Values(ends))))})
		case ends[0] != dealtTo[test]:
			gaps = append(gaps, coverageGap{test: test, message: fmt.Sprintf(
				"%s in %s ran in shard %d, though it was dealt shard %d", test, importPath, ends[0], dealtTo[test])})
		}
	}
	for _, test := range slices.Sorted(maps.Keys(sharded.testEnds)) {
		if !slices.Contains(sharded.listed, test) {
			gaps = append(gaps, coverageGap{test: test, message: fmt.Sprintf(
				"%s in %s ran in shard %s, though its listing doesn't hold it", test, importPath,
				shardIndexes(slices.Sorted(slices.Values(sharded.testEnds[test]))))})
		}
	}
	return gaps
}

// shardIndexes is shard indexes as a sentence says them: `2`, `1 and 3`, `1, 2 and 3`.
func shardIndexes(indexes []int) string {
	said := []string{}
	for _, index := range indexes {
		said = append(said, strconv.Itoa(index))
	}
	if len(said) < 2 {
		return strings.Join(said, "")
	}
	return strings.Join(said[:len(said)-1], ", ") + " and " + said[len(said)-1]
}

// planFlags are the flags every go test of the plan gets after its subcommand: its timeout, its count, its tags as one
// word (goTestTags), and its own, then a test job's own flags for a go test of job's, nil for any other. Every go test
// the plan runs starts from these, so its tags reach each one.
func planFlags(plan Plan, job *TestJob) []string {
	flags := []string{}
	if plan.Timeout > 0 {
		flags = append(flags, "-timeout", durationWritten(plan.Timeout))
	}
	if plan.CountOnce {
		flags = append(flags, "-count=1")
	}
	flags = append(flags, tagsArguments(goTestTags(plan, job))...)
	flags = append(flags, plan.Flags...)
	if job != nil {
		flags = append(flags, job.Flags...)
	}
	return flags
}

// durationWritten is a duration as a person writes it, which time.ParseDuration reads back as the same duration:
// Duration.String's form without its zero minutes after hours or its zero seconds after minutes, `30m` for `30m0s`
// and `1h` for `1h0m0s`. go test keys a cached result by its flags as written, so a project that wrote `-timeout 30m`
// keeps its cache when its tests move onto RunTests.
func durationWritten(duration time.Duration) string {
	written := duration.String()
	if minutes, found := strings.CutSuffix(written, "m0s"); found {
		written = minutes + "m"
	}
	// String writes minutes unpadded, so `h0m` is only ever zero minutes.
	return strings.Replace(written, "h0m", "h", 1)
}

// platform is the operating system the plan's tests are built for: the plan's own word, else the GOOS its go tests
// run with, else the steward's own.
func (plan Plan) platform() string {
	switch {
	case plan.Platform != "":
		return plan.Platform
	case plan.Variables["GOOS"] != "":
		return plan.Variables["GOOS"]
	}
	return runtime.GOOS
}

// cores is how many cores the plan's go tests may take: the plan's own word, else every core Go's runtime knows of.
func (plan Plan) cores() int {
	if plan.Cores > 0 {
		return plan.Cores
	}
	return runtime.NumCPU()
}

// shardVariables are the plan's variables, with a test job's set over them for a job's shard (jobVariables), with
// each of a package's shards, shards of them dealt, held to shardGoMaxProcs threads, unless those variables set
// GOMAXPROCS themselves, and the unset names without it, since a name both set and unset is refused.
func shardVariables(plan Plan, job *TestJob, shards int) (map[string]string, []string) {
	given, unset := jobVariables(plan, job)
	if _, set := given["GOMAXPROCS"]; set {
		return given, unset
	}
	variables := maps.Clone(given)
	if variables == nil {
		variables = map[string]string{}
	}
	variables["GOMAXPROCS"] = strconv.Itoa(shardGoMaxProcs(plan, shards))
	return variables, slices.DeleteFunc(slices.Clone(unset), func(name string) bool { return name == "GOMAXPROCS" })
}

// shardGoMaxProcs is how many threads each of a package's shards, shards of them dealt, runs on: the plan's
// ShardGoMaxProcs when it says one; else, with the plan's jobs one after another, the plan's cores shared among the
// shards, at least shardThreads each, since nothing else runs beside them; and beside other jobs, shardThreads.
func shardGoMaxProcs(plan Plan, shards int) int {
	switch {
	case plan.ShardGoMaxProcs > 0:
		return plan.ShardGoMaxProcs
	case plan.Beside || shards < 1:
		return shardThreads
	}
	return max(plan.cores()/shards, shardThreads)
}

// runShardedJob lists a sharded package's top-level tests, deals them, and runs every shard side by side under the
// run's one stop, or one after another through the plan's go-test command, the listing and a shard of tests the
// command can't carry (uncarriedShards) on the account's own go, then reads the package's one unit from them all and
// proves they ran its listing exactly once. A test job's listing and shards get the plan's flags and tags, the job's
// tags among them, then the job's flags, then -race, and the job's variables over the plan's, as its plain go test does.
func (runner *testsRunner) runShardedJob(job testJob) {
	sharded := job.sharded
	if runner.isStopped() {
		return
	}
	plan := runner.plan
	flags := planFlags(plan, sharded.job)
	if sharded.race {
		flags = append(flags, "-race")
	}
	listArguments := slices.Concat([]string{"test"}, flags, []string{"-list", ".*", sharded.row.Package})
	listVariables, listUnset := jobVariables(plan, sharded.job)
	var listing bytes.Buffer
	result, runError := runner.stepContext.RunTool(steward.Tool{
		Name:           "go",
		UnderTest:      true,
		Arguments:      listArguments,
		Directory:      plan.Directory,
		StandardOutput: &listing,
		Variables:      listVariables,
		Unset:          listUnset,
		Stop:           runner.stop,
	})

	runner.mutex.Lock()
	if runner.isStoppedHeld() {
		runner.mutex.Unlock()
		return
	}
	if runError != nil {
		runner.cutBy(haltedReason(runError))
		runner.halted = runError
		runner.stopAll(runError)
		runner.mutex.Unlock()
		return
	}
	jsonFlags := slices.Concat([]string{"test", "-json"}, flags)
	command := plan.TestCommand
	through := command != nil && !slices.Contains(command.uncarriedPackages(plan.platform()), sharded.row.Package) &&
		(sharded.job == nil || !sharded.job.Uncarried)
	uncarried := []string{}
	if through {
		uncarried = command.uncarriedTestsOf(sharded.row.Package, plan.platform())
	}
	// A listing that failed is a package that didn't build, and one that lists no test has nothing to deal: either
	// runs as one go test, which reports it as any package's, unless the command can't carry tests of it, which
	// uncarriedShards then says can't be told apart.
	if !result.Failed() {
		sharded.listed = listedTests(listing.String())
	}
	deal := dealShards(sharded.row, sharded.listed, plan.platform(), plan.cores())
	for _, pin := range deal.setAside {
		_, _ = fmt.Fprintf(runner.stepContext.StandardOutput,
			"gotest: %s's pin %s holds on %s alone, so it is set aside on %s\n", sharded.row.Package, pin.String(),
			pin.Platform, plan.platform())
	}
	own, message := uncarriedShards(sharded.row.Package, result.Failed(), sharded.listed, deal.shards, uncarried)
	switch {
	case len(deal.unlisted) > 0:
		message = fmt.Sprintf("the plan pins %s to %s, whose listing holds no such test",
			strings.Join(deal.unlisted, ", "), sharded.row.Package)
	case len(deal.pinnedTwice) > 0:
		message = fmt.Sprintf("the plan pins %s to %s twice", strings.Join(deal.pinnedTwice, ", "),
			sharded.row.Package)
	}
	if message != "" {
		runner.writeFailure(report.Failure{
			Where:   new(sharded.unitName()),
			Message: message,
			Lines:   result.Lines(),
			Rerun: new(jobAssignments(&testInvocation{job: sharded.job}) + runner.command(slices.Concat(
				[]string{"test"}, flags, []string{"-list", ".*", runner.packageArgument(sharded.row.Package)}))),
		})
		runner.stopAtRed(message)
		runner.mutex.Unlock()
		return
	}
	if len(deal.shards) == 0 {
		sharded.invocations = []testInvocation{{
			arguments:      slices.Concat(jsonFlags, []string{sharded.row.Package}),
			packages:       []string{sharded.row.Package},
			race:           sharded.race,
			throughCommand: through,
			job:            sharded.job,
		}}
		runner.mutex.Unlock()
		runner.runInvocation(job, &sharded.invocations[0])
		return
	}
	sharded.dealt = deal.shards
	sharded.ends = make([]shardEnd, len(deal.shards))
	sharded.testEnds = map[string][]int{}
	for index, tests := range deal.shards {
		run := shardRunPattern(tests)
		sharded.invocations = append(sharded.invocations, testInvocation{
			arguments:      slices.Concat(jsonFlags, []string{"-run", run, sharded.row.Package}),
			packages:       []string{sharded.row.Package},
			race:           sharded.race,
			run:            run,
			sharded:        sharded,
			shard:          index + 1,
			throughCommand: through && !own[index],
			job:            sharded.job,
		})
	}
	runner.mutex.Unlock()

	var shards sync.WaitGroup
	for index := range sharded.invocations {
		shardJob := testJob{name: sharded.shardName(index+1) + " of " + sharded.unitName()}
		// The runner runs one go test at a time, so under its command each shard waits for the one before it.
		if command != nil {
			runner.runInvocation(shardJob, &sharded.invocations[index])
			continue
		}
		shards.Go(func() { runner.runInvocation(shardJob, &sharded.invocations[index]) })
	}
	shards.Wait()

	runner.mutex.Lock()
	defer runner.mutex.Unlock()
	runner.finishSharded(sharded)
}

// finishSharded proves, once every shard has ended, that the shards ran the package's listing exactly once, and
// writes a Failure for each way they didn't, after any failing test's, failing the package. A package one of whose
// shards never reported is judged no further: a stopped shard ran part of its listing, and the run's red already says
// why. Nor is one another job's red stopped, since a job the red stopped writes no Failure. The mutex is held.
func (runner *testsRunner) finishSharded(sharded *shardedPackage) {
	if slices.ContainsFunc(sharded.ends, func(end shardEnd) bool { return end.ends == 0 }) {
		return
	}
	if runner.isStoppedHeld() && !sharded.red {
		return
	}
	gaps := sharded.coverageGaps()
	if len(gaps) == 0 {
		return
	}
	unit := report.UnitEnded{Name: sharded.unitName()}
	said := []string{}
	for _, gap := range gaps[:min(len(gaps), failedTestsShown)] {
		said = append(said, gap.message)
		failure := report.Failure{
			Where:   new(unit.Name),
			Message: gap.message + ", so its shards didn't run each listed test exactly once",
			Rerun:   new(runner.shardRerun(sharded, gap)),
		}
		if gap.test != "" {
			failure.Test = new(gap.test)
		}
		runner.writeRedFailure(failure)
	}
	if rest := len(gaps) - failedTestsShown; rest > 0 {
		runner.writeRedFailure(report.Failure{
			Where:   new(unit.Name),
			Message: fmt.Sprintf("and %d more ways %s's shards didn't run each listed test exactly once", rest, unit.Name),
		})
	}
	if !sharded.red {
		runner.stopAtRed(unit.Name + "'s shards didn't run each listed test exactly once: " + strings.Join(said, "; "))
	}
}

// shardRerun is the command that runs what a gap names alone: its test, or its shard's tests, with a test job's flags
// and variables for a job's shards.
func (runner *testsRunner) shardRerun(sharded *shardedPackage, gap coverageGap) string {
	run := testRunPattern(gap.test)
	if gap.test == "" {
		run = sharded.invocations[gap.shard-1].run
	}
	return runner.rerun(&testInvocation{race: sharded.race, job: sharded.job}, sharded.row.Package, run)
}
