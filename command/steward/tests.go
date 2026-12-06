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

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// testedModule is the module whose tests verify runs: the library itself, at the repository's root.
const testedModule = "."

// testedDirectory is testedModule as a tool's directory, which names the root by naming none.
const testedDirectory = ""

// goInTestedModule is a go command a person runs from the root to rerun part of the tests, the root being the
// tested module, so it needs no -C.
func goInTestedModule(arguments ...string) string {
	return shellCommand(append([]string{"go"}, arguments...)...)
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

// testKey names one test of one package.
type testKey struct {
	importPath string
	test       string
}

// runTests runs the library's tests with the race detector, and records a Unit for each package and a
// Failure for each test that failed, with the command that runs that test alone.
func runTests(stepContext *steward.Context) error {
	root, failure := treeUnderTest(stepContext)
	if failure != nil {
		return failure
	}
	modulePath, failure := modulePathOf(root, testedModule)
	if failure != nil {
		return failure
	}
	// go test writes its events on standard output, taken whole here to be parsed, however long; what it says
	// outside them goes to standard error, which the result keeps.
	var events bytes.Buffer
	arguments := []string{"test", "-race", "-json"}
	// Go's test cache is a kept verdict, and a run whose STEWARD_REPLAY is None reads nothing kept: -count=1 so go
	// replays no result, and an empty `GOCACHEPROG`, which go reads as no program, so no cache program the runner
	// hands the job answers from what another run kept.
	var variables map[string]string
	if stepContext.Inputs.Replay == steward.ReplayNone {
		arguments = append(arguments, "-count=1")
		variables = map[string]string{"GOCACHEPROG": ""}
	}
	result, failure := stepContext.RunTool(steward.Tool{Name: "go", UnderTest: true, Arguments: append(arguments, "./..."), Directory: testedDirectory, Variables: variables, StandardOutput: &events})
	if failure != nil {
		return failure
	}

	var packages []packageResult
	packageOutput := map[string][]string{}
	testOutput := map[testKey][]string{}
	var failedTests []testKey
	testsRun := uint64(0)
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
		switch {
		case event.Action == "build-output":
			packageOutput[event.ImportPath] = append(packageOutput[event.ImportPath], output)
		case event.Action == "output" && event.Test != "":
			key := testKey{importPath: event.Package, test: event.Test}
			testOutput[key] = append(testOutput[key], output)
		case event.Action == "output":
			packageOutput[event.Package] = append(packageOutput[event.Package], output)
		case event.Action == "run" && event.Test != "":
			testsRun++
		case event.Action == "fail" && event.Test != "":
			failedTests = append(failedTests, testKey{importPath: event.Package, test: event.Test})
		case (event.Action == "pass" || event.Action == "fail" || event.Action == "skip") && event.Test == "":
			packages = append(packages, packageResult{name: event.Package, action: event.Action, seconds: event.Elapsed})
		}
	}
	if failure := scanner.Err(); failure != nil {
		return fmt.Errorf("go test's output couldn't be read: %v", failure)
	}

	for _, tested := range packages {
		outcome := report.StepPassed
		switch {
		case tested.action == "fail":
			outcome = report.StepFailed
		case tested.action == "skip":
			// A package with no test files is skipped: it ran nothing, and says so.
			outcome = report.StepSkipped
		case slices.ContainsFunc(packageOutput[tested.name], func(line string) bool { return strings.Contains(line, "(cached)") }):
			// go's test cache replays a verdict only when every input it depends on is the same.
			outcome = report.StepReplayed
		}
		unit := report.UnitEnded{Name: rootRelative(modulePath, tested.name), Outcome: outcome, Seconds: tested.seconds}
		if failure := stepContext.Unit(unit); failure != nil {
			return failure
		}
	}
	if failure := stepContext.Count("tests", testsRun); failure != nil {
		return failure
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
		if failure := stepContext.Failure(report.Failure{
			Where:   new(rootRelative(modulePath, failed.importPath)),
			Test:    new(failed.test),
			Message: failed.test + " failed",
			Lines:   testOutput[failed],
			Rerun:   new(goInTestedModule("test", "-race", "-run", runPattern(failed.test), packageArgument(modulePath, failed.importPath))),
		}); failure != nil {
			return failure
		}
	}
	for _, tested := range packages {
		// A package that failed with no test failing failed outside any test: its build, or its process.
		if tested.action != "fail" || slices.ContainsFunc(failedTests, func(failed testKey) bool { return failed.importPath == tested.name }) {
			continue
		}
		recorded = true
		if failure := stepContext.Failure(report.Failure{
			Where:   new(rootRelative(modulePath, tested.name)),
			Message: rootRelative(modulePath, tested.name) + " failed outside any test, in its build or its process",
			Lines:   packageOutput[tested.name],
			Rerun:   new(goInTestedModule("test", "-race", packageArgument(modulePath, tested.name))),
		}); failure != nil {
			return failure
		}
	}
	// go test failed and named nothing that did, so its own words are all there is.
	if result.Failed() && !recorded {
		return stepContext.Fail(report.Failure{
			Message: "go test failed without naming a package or a test that did",
			Lines:   result.Lines(),
			Rerun:   new(goInTestedModule("test", "-race", "./...")),
		})
	}
	return nil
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

// rootRelative is a package's directory relative to the project's root, such as source/steward or source/release.
func rootRelative(modulePath string, importPath string) string {
	if importPath == modulePath {
		return testedModule
	}
	if inside, found := strings.CutPrefix(importPath, modulePath+"/"); found {
		return path.Join(testedModule, inside)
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
