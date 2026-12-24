package gotest

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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

// workFolder is the folder a go test says it builds in, by line, one of its `go test -json -work` output, or empty when
// the line names none that go would. Only go writes a build-output event, so no test's own output can name one.
func workFolder(line []byte) string {
	if !bytes.Contains(line, []byte(workDirectoryPrefix)) {
		return ""
	}
	var event struct{ Action, Output string }
	if json.Unmarshal(line, &event) != nil || event.Action != "build-output" {
		return ""
	}
	folder, isWork := strings.CutPrefix(strings.TrimSpace(event.Output), workDirectoryPrefix)
	if !isWork || !filepath.IsAbs(folder) || !workFolderName.MatchString(filepath.Base(folder)) {
		return ""
	}
	return filepath.Clean(folder)
}

// keptWork is the folder one go test keeps under -work, and what RunTests takes from it.
type keptWork struct {
	// folder is the folder go named, empty until it does.
	folder string
	// removes is whether RunTests had go keep it, and so removes it: never for one the plan's own Flags keep, nor for
	// one that isn't a real folder in the temporary folder go was given.
	removes bool
	// binaries are the folders of the test binaries found in it so far, by the import path of the package each tests.
	binaries map[string]string
	// logs are the lines of each package's test log that can say it read its module's root (rootLogLines), once the go
	// test has ended, and problem why they couldn't be read.
	logs    map[string][]string
	problem string
}

// noteWork keeps the folder a line of the go test's stream says it builds in. The runner's mutex is held.
func (stream *invocationStream) noteWork(line []byte) {
	if stream.work.folder != "" || stream.invocation.throughCommand {
		return
	}
	folder := workFolder(line)
	if folder == "" {
		return
	}
	stream.work.folder = folder
	variables, unset := stream.runner.environmentOf(stream.invocation)
	// A link by such a name is no folder of go's.
	information, failure := os.Lstat(folder)
	stream.work.removes = stream.runner.plan.keepsWork() && failure == nil && information.IsDir() && stream.runner.inTemporary(folder, variables, unset)
}

// inTemporary is whether folder lies in the temporary folder a go run with variables and unset builds in: the TMPDIR
// it is handed, or this process's, or the GOTMPDIR go says it uses, which the environment or go's own settings may
// name. go is asked only of a folder in neither of the first two. The runner's mutex is held.
func (runner *testsRunner) inTemporary(folder string, variables map[string]string, unset []string) bool {
	if variables["TMPDIR"] != "" && liesIn(folder, variables["TMPDIR"]) || liesIn(folder, os.TempDir()) {
		return true
	}
	var said bytes.Buffer
	result, failure := runner.stepContext.RunTool(steward.Tool{Name: "go", UnderTest: true, Arguments: []string{"env", "GOTMPDIR"},
		Directory: runner.plan.Directory, StandardOutput: &said, Variables: variables, Unset: unset})
	named := strings.TrimSpace(said.String())
	return failure == nil && !result.Failed() && named != "" && liesIn(folder, named)
}

// liesIn is whether folder is somewhere below parent, each as named or with its links followed, since macOS's /tmp and
// /var are links and go may name a folder either way.
func liesIn(folder string, parent string) bool {
	within := func(parent string, child string) bool {
		relative, failure := filepath.Rel(parent, child)
		return failure == nil && relative != "." && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
	}
	if within(parent, folder) {
		return true
	}
	resolvedParent, parentError := filepath.EvalSymlinks(parent)
	resolvedFolder, folderError := filepath.EvalSymlinks(folder)
	return parentError == nil && folderError == nil && within(resolvedParent, resolvedFolder)
}

/*
 * removeBinary removes the test binary of importPath, whose go test just said it ended, and keeps its log. Without
 * -work go removes each binary as its package ends, and with it go keeps every one until the run is over, which on a
 * project of hundreds of packages is more than a nearly full disk holds. go has no more use for it: what it saves of a
 * result is its output and its log. The runner's mutex is held.
 */
func (stream *invocationStream) removeBinary(importPath string) {
	if !stream.work.removes {
		return
	}
	directory, found := stream.work.binaries[importPath]
	if !found {
		// Those linked since the last look are found together, so a run looks far fewer times than it has packages.
		stream.work.binaries = testBinaries(stream.work.folder)
		if directory, found = stream.work.binaries[importPath]; !found {
			return
		}
	}
	entries, failure := os.ReadDir(directory)
	if failure != nil {
		return
	}
	for _, entry := range entries {
		if entry.Type().IsRegular() && (strings.HasSuffix(entry.Name(), ".test") || strings.HasSuffix(entry.Name(), ".test.exe")) {
			// Ignored: one left behind goes with its folder as the go test ends.
			_ = os.Remove(filepath.Join(directory, entry.Name()))
		}
	}
}

// testBinaries are the folders in folder, a go test's work directory, that a test binary was linked in, by the import
// path of the package it tests.
func testBinaries(folder string) map[string]string {
	binaries := map[string]string{}
	// The pattern is well formed, since go's name for the folder holds nothing a pattern reads, so only a bad path fails it.
	configurations, _ := filepath.Glob(filepath.Join(folder, "b*", linkConfigurationName))
	for _, configuration := range configurations {
		if tested, failure := testedPackage(configuration); failure == nil && tested != "" {
			binaries[tested] = filepath.Dir(configuration)
		}
	}
	return binaries
}

// takeLogs reads the logs the go test left once it has ended, or was stopped, and removes its folder, so a run of many
// go tests holds one's folder at a time and not all of them.
func (stream *invocationStream) takeLogs() {
	stream.runner.mutex.Lock()
	defer stream.runner.mutex.Unlock()
	work := &stream.work
	switch {
	case stream.invocation.throughCommand:
		work.problem = "the runner's go-test command keeps no test log"
	case stream.runner.plan.CountOnce:
		work.problem = "go keeps no test log under -count=1"
	case work.folder == "":
		work.problem = "go named no folder it built in"
	default:
		work.problem = "go kept no log of them"
		logs, failure := workLogs(work.folder)
		if failure != nil {
			work.problem = "a test log can't be read: " + failure.Error()
		}
		work.logs = logs
	}
	stream.removeWork()
}

// removeWork removes the folder the go test built in, when RunTests had go keep it. One a program the stop left running
// still writes to may not go at once, so the run asks again as it ends. The runner's mutex is held.
func (stream *invocationStream) removeWork() {
	// What can't be removed is left where go leaves it when it is killed, in its temporary folder.
	if stream.work.removes && os.RemoveAll(stream.work.folder) == nil {
		stream.work.removes = false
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
		work := runner.streams[held.invocation].work
		log := work.logs[held.importPath]
		if log == nil {
			read.unlogged = true
			if why == "" {
				why = work.problem
			}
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
				"module's root folder (`" + reads[0] + "`), so go runs them again whenever a file is added there. Find what made these lines, often a " +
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

// workLogs are the lines of each test log in folder, one go test's work directory, that can say its test read its
// module's root (rootLogLines), by the import path of the package each tested.
func workLogs(folder string) (map[string][]string, error) {
	logs := map[string][]string{}
	for importPath, directory := range testBinaries(folder) {
		log, failure := os.Open(filepath.Join(directory, testLogName))
		if errors.Is(failure, fs.ErrNotExist) {
			continue
		}
		if failure == nil {
			logs[importPath], failure = rootLogLines(log)
			_ = log.Close()
		}
		if failure != nil {
			// The folder is the machine's own, and says nothing to a reader of the report.
			var pathError *fs.PathError
			if errors.As(failure, &pathError) {
				failure = pathError.Err
			}
			return nil, failure
		}
	}
	return logs, nil
}

// rootLogLines are the lines of a test log that can say its test read its module's root: a LogHeaderLine, then each
// chdir, and each stat and open the first time since. A log can name one file thousands of times and run to hundreds of
// megabytes, and is read a line at a time, so what is kept is only what it names.
func rootLogLines(log io.Reader) ([]string, error) {
	lines := []string{LogHeaderLine}
	said := map[string]bool{}
	scanner := bufio.NewScanner(log)
	scanner.Buffer(make([]byte, 0, 64*1024), outputLineBound)
	for scanner.Scan() {
		kind, _, _ := bytes.Cut(scanner.Bytes(), []byte(" "))
		switch string(kind) {
		case "chdir":
			clear(said)
		case "open", "stat":
			if said[string(scanner.Bytes())] {
				continue
			}
			said[scanner.Text()] = true
		default:
			continue
		}
		lines = append(lines, scanner.Text())
	}
	return lines, scanner.Err()
}

// packagePlace is where a package is on disk, as go list names it: its directory, and its module's root folder.
type packagePlace struct {
	directory string
	root      string
}

// packagePlaces is each of importPaths' place, asked of go list with the plan's own environment and every tag
// of the plan and its jobs, so a relative path in a log is read from where its test ran, a package only a job's tag
// builds among them. None asks nothing.
func (runner *testsRunner) packagePlaces(importPaths []string) (map[string]packagePlace, error) {
	if len(importPaths) == 0 {
		return nil, nil
	}
	var listing bytes.Buffer
	result, failure := runner.stepContext.RunTool(steward.Tool{
		Name:           "go",
		UnderTest:      true,
		Arguments:      slices.Concat([]string{"list", "-json=ImportPath,Dir,Module"}, tagsArguments(everyTag(runner.plan)), importPaths),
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
