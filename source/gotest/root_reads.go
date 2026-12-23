package gotest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// Go's test cache keys a stat of a directory on its size and time, and an open of one on its entries, for every
// directory inside the tested package's module. So a test that reads its module's root folder runs again whenever a file
// is added or removed there: on one project a README in a new folder reran 52 packages for almost twelve minutes. Nearly
// every such read is an accident, a path resolved down from `/` or a program started at the root, and nothing says so but
// a slow integration later. RunTests reads each test's own log and says which packages do it.
//
// It is about speed and never about whether a test is right, so it fails nothing by itself: each package is a Finding. A
// project that keeps the list of those that read the root on purpose (Plan.RootReaders) is held to its list.

// RuleReadsModuleRoot is the rule of the Finding RunTests writes for a package whose tests read their module's root
// folder, in a plan with no RootReaders.
const RuleReadsModuleRoot = "ReadsModuleRoot"

// RootReader is one package whose tests read their module's root folder on purpose, such as one that checks every file
// of the project.
type RootReader struct {
	// Package is its import path, as in Plan.Packages.
	Package string
	// Tier is the tier whose tests read it, since a package's tests of each tier run apart. Empty is Unit, and the tests
	// of a step that declares no tier.
	Tier steward.Tier
	// Reason is why they do, for a person reading the list.
	Reason string
}

// rootReadsShown is how many packages get a Finding or a Failure of their own; the rest are named in one more.
const rootReadsShown = 20

// packagesSaid is how many packages one line of the step's names before it counts the rest.
const packagesSaid = 5

// workFlag has go test keep the folder it builds in, where each test binary leaves its log, and say its name.
const workFlag = "-work"

// workFolderName is the name go gives the folder it builds in, so nothing else is ever removed as one.
var workFolderName = regexp.MustCompile(`^go-build[0-9]+$`)

// RootReads is each read of root, a module's root folder, in log, a package's test log (TestReads) started from
// directory, the package's own: every stat and open of it, by any path that names it, each of the log's own lines once,
// in order. A chdir there only moves where the paths after it are read from, and go's key reads nothing of it.
func RootReads(log []string, directory string, root string) []string {
	said := []string{}
	for _, read := range TreeReads(log, directory, root) {
		if read.Path == "." && !slices.Contains(said, read.Line) {
			said = append(said, read.Line)
		}
	}
	return said
}

// checkRootReaders refuses a list that can't be held: an entry with no package or no reason, a tier outside the
// contract's set, or one package named twice for a tier.
func checkRootReaders(readers []RootReader) error {
	type entry struct {
		importPath string
		tier       steward.Tier
	}
	named := map[entry]bool{}
	for _, reader := range readers {
		tier := unitWhenNone(reader.Tier)
		switch {
		case reader.Package == "":
			return errors.New("gotest: an entry of the plan's RootReaders names no package")
		case strings.TrimSpace(reader.Reason) == "":
			return fmt.Errorf("gotest: the plan's RootReaders name %s with no reason it reads its module's root", reader.Package)
		case tier.Word() == "":
			return fmt.Errorf("gotest: the plan's RootReaders name %s for the tier %q, which isn't one of the contract's", reader.Package, reader.Tier)
		case named[entry{reader.Package, tier}]:
			return fmt.Errorf("gotest: the plan's RootReaders name %s twice for the %s tier", reader.Package, tier)
		}
		named[entry{reader.Package, tier}] = true
	}
	return nil
}

// unitWhenNone is tier, or Unit for a step or an entry that names none.
func unitWhenNone(tier steward.Tier) steward.Tier {
	if tier == "" {
		return steward.TierUnit
	}
	return tier
}

// keepsWork says whether RunTests asks a go test on the account's own go to keep the folder it builds in, and so
// removes it: not when the plan asks for that itself, since the caller then reads the folder after the run, and not when
// go keeps no test log to read there, under -count=1.
func (plan Plan) keepsWork() bool {
	return !plan.CountOnce && !slices.Contains(plan.Flags, workFlag) && !slices.Contains(plan.Flags, "-"+workFlag)
}

// withWork is a go test's arguments with -work after its subcommand. It changes no test's key.
func withWork(arguments []string) []string {
	return slices.Insert(slices.Clone(arguments), 1, workFlag)
}

// workFolder is the folder a go test said it builds in, in stream, its `go test -json -work` output, or empty when it
// named none that go would. Only go writes a build-output event, so no test's own output can name one.
func workFolder(stream []byte) string {
	for line := range bytes.Lines(stream) {
		if !bytes.Contains(line, []byte(workDirectoryPrefix)) {
			continue
		}
		var event struct{ Action, Output string }
		if json.Unmarshal(line, &event) != nil || event.Action != "build-output" {
			continue
		}
		folder, isWork := strings.CutPrefix(strings.TrimSpace(event.Output), workDirectoryPrefix)
		if isWork && filepath.IsAbs(folder) && workFolderName.MatchString(filepath.Base(folder)) {
			return filepath.Clean(folder)
		}
	}
	return ""
}

// removeWork removes the folders the run's go tests built in, those RunTests had go keep. One that can't be removed is
// left where go would have left it had it been killed, in the temporary directory. The mutex is held.
func (runner *testsRunner) removeWork() {
	if !runner.plan.keepsWork() {
		return
	}
	for invocation, stream := range runner.streams {
		folder := workFolder(stream.kept.Bytes())
		if invocation.throughCommand || folder == "" {
			continue
		}
		// A link by such a name is no folder of go's.
		if information, failure := os.Lstat(folder); failure == nil && information.IsDir() {
			_ = os.RemoveAll(folder)
		}
	}
}

// packageRootReads is what a run's logs say of one package.
type packageRootReads struct {
	// logs are the logs of each go test that ran it, joined.
	logs []string
	// whole is set once a plain go test ran every test of it and left its log, all of its shards together.
	whole bool
	// unlogged is set when a go test of it left no log, replayed or not, so what that one reads isn't known.
	unlogged bool
}

/*
 * judgeRootReads says which packages' tests read their module's root folder, by the logs go kept of those that ran, and
 * answers an error when the plan keeps a list and they don't agree with it (Plan.RootReaders). Without a list each is a
 * Finding (RuleReadsModuleRoot), one line of the step names them, and the run passes. With one, a package that reads the root and isn't on it for the
 * step's tier is a Failure, and so is one on it that no longer does, which is said only of a package whose every go test
 * left a log, one of them a plain run of all its tests, since a race run or a replayed one may be where it reads it.
 *
 * A package whose result Go's test cache replayed isn't judged, since a change that adds such a read runs it again. One
 * that ran and left no log can't be: under -count=1, which Warm, ReleaseCandidate, STEWARD_REPLAY None and a test of
 * named packages run with, and through a runner's go-test command. That is said in one line of the step's standard
 * output, so silence never reads as clean. The mutex is held, and the run is green.
 */
func (runner *testsRunner) judgeRootReads() error {
	ran := []string{}
	packages := map[string]*packageRootReads{}
	folders := map[*testInvocation]map[string][]string{}
	why := ""
	for _, held := range runner.units {
		if held.unit.Outcome != report.StepPassed && held.unit.Outcome != report.StepReplayed {
			continue
		}
		read := packages[held.importPath]
		if read == nil {
			read = &packageRootReads{}
			packages[held.importPath] = read
		}
		if held.unit.Outcome == report.StepReplayed {
			read.unlogged = true
			continue
		}
		logs, known := folders[held.invocation]
		if !known {
			var problem string
			logs, problem = runner.logsOf(held.invocation)
			folders[held.invocation] = logs
			if why == "" {
				why = problem
			}
		}
		log := logs[held.importPath]
		if log == nil {
			read.unlogged = true
			if !slices.Contains(ran, held.importPath) {
				ran = append(ran, held.importPath)
			}
			continue
		}
		read.logs = append(read.logs, log...)
		read.whole = read.whole || held.invocation.runsWhole()
	}
	logged := slices.DeleteFunc(slices.Sorted(maps.Keys(packages)), func(importPath string) bool { return len(packages[importPath].logs) == 0 })
	places, placesError := runner.packagePlaces(logged)
	if placesError != nil {
		why = "they can't be placed in their module: " + placesError.Error()
		ran, logged = slices.Concat(ran, logged), nil
	}
	runner.sayUnchecked(ran, why)

	tier := unitWhenNone(runner.stepContext.Tier())
	listed := func(importPath string) bool {
		return slices.ContainsFunc(runner.plan.RootReaders, func(reader RootReader) bool {
			return reader.Package == importPath && unitWhenNone(reader.Tier) == tier
		})
	}
	unlisted, stale := []report.Failure{}, []report.Failure{}
	for _, importPath := range logged {
		place, placed := places[importPath]
		if !placed {
			continue
		}
		reads := RootReads(packages[importPath].logs, place.directory, place.root)
		switch {
		case len(reads) > 0 && !listed(importPath):
			unlisted = append(unlisted, report.Failure{Where: new(importPath), Lines: reads, Message: importPath + "'s tests read their " +
				"module's root folder, so go runs them again whenever a file is added there. Find what made these lines, often a " +
				"path resolved from `/` or a program started at the root, and read a copy or one file by name. If they read it on " +
				"purpose, name the package in the plan's RootReaders with the reason"})
		case len(reads) == 0 && listed(importPath) && packages[importPath].whole && !packages[importPath].unlogged:
			stale = append(stale, report.Failure{Where: new(importPath), Message: importPath + " is on the plan's RootReaders, and its " +
				"tests no longer read their module's root folder: take it off the list"})
		}
	}
	if runner.plan.RootReaders == nil {
		runner.sayRootReads(unlisted)
		for _, each := range atMost(unlisted, "tests read their module's root folder") {
			runner.keepUnwritten(runner.stepContext.Finding(report.Finding{Rule: RuleReadsModuleRoot, Message: each.Message, Lines: each.Lines}))
		}
		return nil
	}
	for _, each := range slices.Concat(atMost(unlisted, "tests read their module's root folder and aren't on the plan's RootReaders"),
		atMost(stale, "are on the plan's RootReaders and no longer read their module's root folder")) {
		runner.writeFailure(each)
	}
	switch {
	case len(unlisted) > 0:
		return fmt.Errorf("gotest: the tests of %d packages read their module's root folder and aren't on the plan's RootReaders", len(unlisted))
	case len(stale) > 0:
		return fmt.Errorf("gotest: %d packages on the plan's RootReaders no longer read their module's root folder", len(stale))
	}
	return nil
}

// runsWhole says whether the go test, or its shards together, runs every test of its packages plainly: with no -run, no
// -skip and no race detector, or the exact run of a tier.
func (invocation *testInvocation) runsWhole() bool {
	if invocation.tiered {
		return true
	}
	return !invocation.race && invocation.job == nil && invocation.named == "" && invocation.skip == "" && (invocation.run == "" || invocation.shard > 0)
}

// logsOf are the test logs invocation's go test left, by the import path of the package each tested, or none and why.
func (runner *testsRunner) logsOf(invocation *testInvocation) (map[string][]string, string) {
	switch {
	case invocation.throughCommand:
		return nil, "the runner's go-test command keeps no test log"
	case runner.plan.CountOnce:
		return nil, "go keeps no test log under -count=1"
	}
	folder := workFolder(runner.streams[invocation].kept.Bytes())
	if folder == "" {
		return nil, "go named no folder it built in"
	}
	logs, failure := workLogs(folder)
	if failure != nil {
		return nil, "a test log can't be read: " + failure.Error()
	}
	return logs, "go kept no log of them"
}

// workLogs are the test logs in folder, one go test's work directory, by the import path of the package each tested, as
// TestReads reads them.
func workLogs(folder string) (map[string][]string, error) {
	named, failure := filepath.Glob(filepath.Join(folder, "b*", testLogName))
	if failure != nil {
		return nil, failure
	}
	logs := map[string][]string{}
	for _, log := range named {
		tested, lines, _, failure := readTestLog(log)
		var pathError *fs.PathError
		if errors.As(failure, &pathError) {
			// The folder is the machine's own, and says nothing to a reader of the report.
			return nil, pathError.Err
		}
		if failure != nil {
			return nil, failure
		}
		if tested != "" {
			logs[tested] = append(logs[tested], lines...)
		}
	}
	return logs, nil
}

// packagePlace is where a package is on disk, as go list names it: its directory, and its module's root folder.
type packagePlace struct {
	directory string
	root      string
}

// packagePlaces is each of importPaths' place, asked of go list with the plan's own environment and tags, so a relative
// path in a log is read from where its test ran. None asks nothing.
func (runner *testsRunner) packagePlaces(importPaths []string) (map[string]packagePlace, error) {
	if len(importPaths) == 0 {
		return nil, nil
	}
	var listing bytes.Buffer
	result, failure := runner.stepContext.RunTool(steward.Tool{
		Name:           "go",
		UnderTest:      true,
		Arguments:      slices.Concat([]string{"list", "-json=ImportPath,Dir,Module"}, tagsArguments(runner.plan.Tags), importPaths),
		Directory:      runner.plan.Directory,
		StandardOutput: &listing,
		Variables:      runner.plan.Variables,
		Unset:          runner.plan.Unset,
	})
	if failure != nil {
		return nil, failure
	}
	if result.Failed() {
		return nil, fmt.Errorf("go list exited %d: %s", result.ExitCode, strings.Join(result.Lines(), "; "))
	}
	packages, failure := decodeListing(listing.String())
	if failure != nil {
		return nil, failure
	}
	places := map[string]packagePlace{}
	for _, listed := range packages {
		if listed.Module != nil && listed.Module.GoMod != "" {
			places[listed.ImportPath] = packagePlace{directory: listed.Directory, root: filepath.Dir(listed.Module.GoMod)}
		}
	}
	return places, nil
}

// sayUnchecked says, in one line of the step's standard output, which packages ran and weren't checked for reading
// their module's root folder, and why; nothing when every one was.
func (runner *testsRunner) sayUnchecked(importPaths []string, why string) {
	if len(importPaths) == 0 {
		return
	}
	slices.Sort(importPaths)
	_, _ = fmt.Fprintf(runner.stepContext.StandardOutput, "not checked for tests that read their module's root folder, since %s: %s\n",
		report.OneLine(why), firstSaid(importPaths))
}

// sayRootReads says, in one line of the step's standard output, which packages' tests read their module's root folder,
// each with the first of its log's lines, since a person at a terminal reads no report; nothing when none does.
func (runner *testsRunner) sayRootReads(reading []report.Failure) {
	if len(reading) == 0 {
		return
	}
	named := []string{}
	for _, each := range reading {
		named = append(named, *each.Where+" (`"+report.OneLine(each.Lines[0])+"`)")
	}
	_, _ = fmt.Fprintf(runner.stepContext.StandardOutput, "tests that read their module's root folder run again whenever a file is added there: %s\n",
		firstSaid(named))
}

// firstSaid is the first packagesSaid of named in a line, and how many more there are.
func firstSaid(named []string) string {
	said := strings.Join(named[:min(len(named), packagesSaid)], ", ")
	if rest := len(named) - packagesSaid; rest > 0 {
		said += fmt.Sprintf(" and %d more", rest)
	}
	return said
}

// atMost is failures, those past rootReadsShown named in one more, which says what they have in common.
func atMost(failures []report.Failure, common string) []report.Failure {
	if len(failures) <= rootReadsShown {
		return failures
	}
	rest := []string{}
	for _, each := range failures[rootReadsShown:] {
		rest = append(rest, *each.Where)
	}
	return append(slices.Clone(failures[:rootReadsShown]), report.Failure{
		Message: fmt.Sprintf("and %d more packages' %s: %s", len(rest), common, strings.Join(rest, ", ")),
	})
}
