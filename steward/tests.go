package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/system-inc/steward-go/source/gotest"
	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// goInModule is a go command a person runs from the root to rerun part of one module's tests, reaching a module other
// than the root's own with -C, as the library's Build and Vet reruns do.
func goInModule(module string, arguments ...string) string {
	words := []string{"go"}
	if module != gotest.RootModule {
		words = append(words, "-C", module)
	}
	return shellCommand(append(words, arguments...)...)
}

// testEvent is one line of go test -json (go doc test2json), with the fields this steward reads.
type testEvent struct {
	Action  string
	Package string
	Test    string
	Output  string
	Elapsed float64
	// ImportPath names the package a build-output line is about.
	ImportPath string
}

// packageResult is how one package's tests ended.
type packageResult struct {
	name    string
	action  string
	seconds float64
}

// panicLinesKept is how many of a panicked process's first lines its Failure holds, as many lines as a report keeps.
const panicLinesKept = 30

// testKey names one test of one package.
type testKey struct {
	importPath string
	test       string
}

// testsEnded counts tests by how each ended, and replayed the tests go's test cache replayed that its kept run passed.
type testsEnded struct {
	passed   uint64
	failed   uint64
	skipped  uint64
	replayed uint64
}

// add counts other's tests among these.
func (ended *testsEnded) add(other testsEnded) {
	ended.passed += other.passed
	ended.failed += other.failed
	ended.skipped += other.skipped
	ended.replayed += other.replayed
}

// runTests runs the tests of every module the run judges with the race detector, the library's and this steward's own
// in the one module at the root, and records a Unit for each package and a Failure for each test that failed, with the
// command that runs its package's tests again alone (rerunLine). The modules and their packages are those
// gotest.ListPackages lists, the modules Build and Vet judge, so one a go.work adds is tested too, and each module's
// tests run from its own directory, as theirs do. The run stops at the first
// module whose tests failed, each package of every module after it a Skipped Unit saying so, unless it was given --all or
// names its packages, when it tests every module it was asked for, so one run says all there is to fix. Its tests are counted under the four standard counts
// (steward.Context.TestsEnded) as gotest.RunTests counts them: every test that passed, failed or was skipped, a subtest
// and the test holding it each one, of every package that ran, and of every package go's test cache replayed each test
// its kept run passed as replayed, and each package that ran is said with its seconds. A test of the unit tier naming
// packages, as `go tool steward test unit ./source/report`, runs those alone (namedPackages).
func runTests(stepContext *steward.Context) error {
	root, failure := changeTree(stepContext)
	if failure != nil {
		return failure
	}
	listed, failure := gotest.ListPackages(stepContext, gotest.ModulesPlan{})
	if failure != nil {
		return failure
	}
	listed, failure = namedPackages(root, listed, stepContext.Packages())
	if failure != nil {
		return failure
	}
	ran := testsEnded{}
	var units []steward.TimedUnit
	stopped := false
	for _, module := range listed {
		if stopped {
			if failure := skipModule(stepContext, root, module); failure != nil {
				return failure
			}
			continue
		}
		moduleRan, moduleUnits, failed, failure := testModule(stepContext, root, module)
		if failure != nil {
			return failure
		}
		ran.add(moduleRan)
		units = append(units, moduleUnits...)
		stopped = failed && !stepContext.RunsPastFailure()
	}
	return stepContext.TestsEnded(steward.TestsEnded{Passed: ran.passed, Failed: ran.failed, Skipped: ran.skipped, Replayed: ran.replayed, Units: units})
}

// namedPackages is listed narrowed to the packages a test of the unit tier named, each a directory relative to the
// root as steward.Context.Packages names it, held by the module whose directory is its longest prefix, in the order the
// modules are listed; with none named it is listed whole. A package its module doesn't list is refused, naming it, since
// it holds none of this step's tests.
func namedPackages(root string, listed []gotest.ModulePackages, named []string) ([]gotest.ModulePackages, error) {
	if named == nil {
		return listed, nil
	}
	selected := make([]gotest.ModulePackages, len(listed))
	for index, module := range listed {
		selected[index].Module = module.Module
	}
	for _, directory := range named {
		relative := strings.TrimPrefix(directory, "./")
		holder := -1
		for index, module := range listed {
			holds := module.Module == gotest.RootModule || relative == module.Module || strings.HasPrefix(relative, module.Module+"/")
			if holds && (holder < 0 || len(module.Module) > len(listed[holder].Module)) {
				holder = index
			}
		}
		if holder < 0 {
			return nil, steward.Refuse(fmt.Sprintf("the package %s is in none of the modules this step tests", directory))
		}
		modulePath, failure := modulePathOf(root, listed[holder].Module)
		if failure != nil {
			return nil, failure
		}
		importPath := modulePath
		inside := relative
		if listed[holder].Module != gotest.RootModule {
			inside = strings.TrimPrefix(strings.TrimPrefix(relative, listed[holder].Module), "/")
		}
		if inside != "" && inside != "." {
			importPath = modulePath + "/" + inside
		}
		if !slices.Contains(listed[holder].Packages, importPath) {
			return nil, steward.Refuse(fmt.Sprintf("the package %s holds no Go package of module %s that this step tests", directory, listed[holder].Module))
		}
		selected[holder].Packages = append(selected[holder].Packages, importPath)
	}
	return slices.DeleteFunc(selected, func(module gotest.ModulePackages) bool { return len(module.Packages) == 0 }), nil
}

// rerunLine is the line that runs one package's tests again alone, as a Failure's rerun says it: `go tool steward
// test unit ./source/report` for a step of a tier, or goLine, go's own, for one with none.
func rerunLine(stepContext *steward.Context, directory string, goLine string) string {
	if directory != gotest.RootModule {
		directory = "./" + directory
	}
	if line := stepContext.TestRerun(directory); line != "" {
		return line
	}
	return goLine
}

// skipModule records each package of a module the run stopped before as a Skipped Unit, saying the run stopped at its
// first failure.
func skipModule(stepContext *steward.Context, root string, module gotest.ModulePackages) error {
	modulePath, failure := modulePathOf(root, module.Module)
	if failure != nil {
		return failure
	}
	for _, importPath := range module.Packages {
		if failure := stepContext.Unit(report.UnitEnded{Name: rootRelative(module.Module, modulePath, importPath),
			Outcome: report.StepSkipped, Reason: new(gotest.NotRunAtFirstFailure)}); failure != nil {
			return failure
		}
	}
	return nil
}

// testModule runs one module's tests from the module's own directory and records what runTests says it does for them,
// answering the tests of its packages that ran, by how each ended, each package that ran with its seconds, and whether
// its go test failed.
func testModule(stepContext *steward.Context, root string, module gotest.ModulePackages) (testsEnded, []steward.TimedUnit, bool, error) {
	modulePath, failure := modulePathOf(root, module.Module)
	if failure != nil {
		return testsEnded{}, nil, false, failure
	}
	// A tool's directory is relative to the root with no `.` segment, so the root's own module runs in the root.
	directory := module.Module
	if module.Module == gotest.RootModule {
		directory = ""
	}
	// go test writes its events on standard output, taken whole here to be parsed, however long; what it says
	// outside them goes to standard error, which the result keeps.
	var events bytes.Buffer
	arguments := []string{"test", "-race", "-json"}
	// Go's test cache is a kept verdict, and a run whose STEWARD_REPLAY is None reads nothing kept: -count=1 so go
	// replays no result, and an empty `GOCACHEPROG`, which go reads as no program, so no cache program the runner
	// hands the job answers from what another run kept. A Warm or ReleaseCandidate run judges everything whole, so it
	// runs -count=1 too, and keeps the cache program, since it keeps what it warms, and so does a test naming packages,
	// since a person who names one asked for it to run.
	var variables map[string]string
	switch {
	case stepContext.Replay() == steward.ReplayNone:
		arguments = append(arguments, "-count=1")
		variables = map[string]string{"GOCACHEPROG": ""}
	case gotest.RunsEveryTest(stepContext.RunReason()), stepContext.Packages() != nil:
		arguments = append(arguments, "-count=1")
	}
	result, failure := stepContext.RunTool(steward.Tool{Name: "go", UnderTest: true, Arguments: append(arguments, module.Packages...), Directory: directory, Variables: variables, StandardOutput: &events})
	if failure != nil {
		return testsEnded{}, nil, false, failure
	}

	var packages []packageResult
	packageOutput := map[string][]string{}
	testOutput := map[testKey][]string{}
	var failedTests []testKey
	// panics are each package's lines from the first that says its process panicked, whichever test go files them under: a
	// test binary past its timeout panics naming the tests still running, and no test then ends as failed.
	panics := map[string][]string{}
	// ended are each package's tests by how each ended, counted once the package is known to have run.
	ended := map[string]*testsEnded{}
	scanner := bufio.NewScanner(&events)
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		var event testEvent
		// With -json go writes only events here, and what it says outside them goes to standard error, which
		// the result keeps.
		if json.Unmarshal(scanner.Bytes(), &event) != nil {
			continue
		}
		// The report's writer takes the project's root out of each line, as it does of every text.
		output := strings.TrimRight(event.Output, "\n")
		if event.Action == "output" && (len(panics[event.Package]) > 0 || strings.HasPrefix(output, "panic: ")) {
			panics[event.Package] = append(panics[event.Package], output)
		}
		switch {
		case event.Action == "build-output":
			packageOutput[event.ImportPath] = append(packageOutput[event.ImportPath], output)
		case event.Action == "output" && event.Test != "":
			key := testKey{importPath: event.Package, test: event.Test}
			testOutput[key] = append(testOutput[key], output)
		case event.Action == "output":
			packageOutput[event.Package] = append(packageOutput[event.Package], output)
		case event.Action == "pass" && event.Test != "":
			packageEnded(ended, event.Package).passed++
		case event.Action == "skip" && event.Test != "":
			packageEnded(ended, event.Package).skipped++
		case event.Action == "fail" && event.Test != "":
			packageEnded(ended, event.Package).failed++
			failedTests = append(failedTests, testKey{importPath: event.Package, test: event.Test})
		case (event.Action == "pass" || event.Action == "fail" || event.Action == "skip") && event.Test == "":
			packages = append(packages, packageResult{name: event.Package, action: event.Action, seconds: event.Elapsed})
		}
	}
	if failure := scanner.Err(); failure != nil {
		return testsEnded{}, nil, false, fmt.Errorf("go test's output in %s couldn't be read: %v", module.Module, failure)
	}

	ran := testsEnded{}
	var units []steward.TimedUnit
	for _, tested := range packages {
		outcome := report.StepPassed
		var reason *string
		switch {
		case tested.action == "fail":
			outcome = report.StepFailed
		case tested.action == "skip":
			// A package with no test files is skipped: it ran nothing, and says so.
			outcome = report.StepSkipped
			reason = new(gotest.NotRunWithoutTestFiles)
		case slices.ContainsFunc(packageOutput[tested.name], func(line string) bool { return strings.Contains(line, "(cached)") }):
			// go's test cache replays a verdict only when every input it depends on is the same.
			outcome = report.StepReplayed
		}
		unit := report.UnitEnded{Name: rootRelative(module.Module, modulePath, tested.name), Outcome: outcome, Seconds: tested.seconds, Reason: reason}
		if failure := stepContext.Unit(unit); failure != nil {
			return testsEnded{}, nil, false, failure
		}
		// A package replayed or skipped ran nothing, so only one that passed or failed is among the slowest said.
		if outcome == report.StepPassed || outcome == report.StepFailed {
			units = append(units, steward.TimedUnit{Name: unit.Name, Seconds: unit.Seconds})
		}
		if packageRan, found := ended[tested.name]; found {
			if outcome == report.StepReplayed {
				// A package replayed from go's test cache ran none of its tests: go's stream says each test's end as
				// its kept run said it, so each that passed there counts as replayed, and its skips count nowhere.
				ran.replayed += packageRan.passed
			} else {
				ran.add(*packageRan)
			}
		}
	}

	recorded := false
	for _, failed := range failedTests {
		// A test fails when a subtest of it does, and the subtest is the one to rerun.
		if slices.ContainsFunc(failedTests, func(other testKey) bool {
			return other.importPath == failed.importPath && strings.HasPrefix(other.test, failed.test+"/")
		}) {
			continue
		}
		recorded = true
		where := rootRelative(module.Module, modulePath, failed.importPath)
		if failure := stepContext.Failure(report.Failure{
			Where:   new(where),
			Test:    new(failed.test),
			Message: failed.test + " failed",
			Lines:   testOutput[failed],
			Rerun: new(rerunLine(stepContext, where,
				goInModule(module.Module, "test", "-race", "-run", runPattern(failed.test), packageArgument(modulePath, failed.importPath)))),
		}); failure != nil {
			return testsEnded{}, nil, false, failure
		}
	}
	for _, tested := range packages {
		// A package that failed with no test failing failed outside any test: its build, or its process.
		if tested.action != "fail" || slices.ContainsFunc(failedTests, func(failed testKey) bool { return failed.importPath == tested.name }) {
			continue
		}
		recorded = true
		where := rootRelative(module.Module, modulePath, tested.name)
		lines := packageOutput[tested.name]
		// A panic says what happened in its first lines, and a report keeps a Failure's last.
		if panicked := panics[tested.name]; len(panicked) > 0 {
			lines = panicked[:min(len(panicked), panicLinesKept)]
		}
		if failure := stepContext.Failure(report.Failure{
			Where:   new(where),
			Message: where + " failed outside any test, in its build or its process",
			Lines:   lines,
			Rerun:   new(rerunLine(stepContext, where, goInModule(module.Module, "test", "-race", packageArgument(modulePath, tested.name)))),
		}); failure != nil {
			return testsEnded{}, nil, false, failure
		}
	}
	// go test failed and named nothing that did, so its own words are all there is. It is recorded rather than
	// answered, so the step ends Failed as for any red module, and under --all the next module's tests still run. No one
	// package failed, so its rerun is go's own over the whole module.
	if result.Failed() && !recorded {
		if failure := stepContext.Failure(report.Failure{
			Where:   new(module.Module),
			Message: "go test failed in " + module.Module + " without naming a package or a test that did",
			Lines:   result.Lines(),
			Rerun:   new(goInModule(module.Module, "test", "-race", "./...")),
		}); failure != nil {
			return testsEnded{}, nil, false, failure
		}
	}
	return ran, units, result.Failed(), nil
}

// packageEnded is the count of a package's tests in ended, made the first time the package is named.
func packageEnded(ended map[string]*testsEnded, importPath string) *testsEnded {
	if ended[importPath] == nil {
		ended[importPath] = &testsEnded{}
	}
	return ended[importPath]
}

// modulePathOf reads the module path a go.mod declares, so a package's import path can be said relative to
// the project's root.
func modulePathOf(root string, module string) (string, error) {
	content, failure := readFile(root, path.Join(module, "go.mod"))
	if failure != nil {
		return "", failure
	}
	for line := range strings.SplitSeq(string(content), "\n") {
		if declared, found := strings.CutPrefix(strings.TrimSpace(line), "module "); found {
			return strings.Trim(strings.TrimSpace(declared), `"`), nil
		}
	}
	return "", fmt.Errorf("%s/go.mod declares no module path", module)
}

// rootRelative is a package's directory relative to the project's root, such as source/steward or steward,
// read from its import path and the module it lies in, the module's directory and its path.
func rootRelative(module string, modulePath string, importPath string) string {
	if importPath == modulePath {
		return module
	}
	if inside, found := strings.CutPrefix(importPath, modulePath+"/"); found {
		return path.Join(module, inside)
	}
	return importPath
}

// packageArgument is a package as go test takes it from the module's own directory, such as ./source/steward.
func packageArgument(modulePath string, importPath string) string {
	if importPath == modulePath {
		return "."
	}
	if inside, found := strings.CutPrefix(importPath, modulePath+"/"); found {
		return "./" + inside
	}
	return importPath
}

// runPattern is the -run pattern that matches exactly one test, each level of a subtest matched whole.
func runPattern(test string) string {
	levels := strings.Split(test, "/")
	for index, level := range levels {
		levels[index] = "^" + regexp.QuoteMeta(level) + "$"
	}
	return strings.Join(levels, "/")
}
