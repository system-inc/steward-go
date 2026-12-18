package gotest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/system-inc/steward-go/source/steward"
)

// `steward test` is the project's own command group for a tier of tests verify leaves out (tags.go), as nexus mounts
// its own beside the standard commands (libraries/nexus/source/steward/proctor/StewardTestCommand.ts at a440e50), so
// it adds nothing to the steward contract. It gives no verdict and writes no report: it runs the tier's tests with
// go's own output passed through and answers go's exit, for a person, or a runner's job that asks for it by name.

// TierSettings are what TierCommands lists and runs a tier's tests with, the environment and timeout the project's
// verify gives its own go tests, so a tier's packages are listed and built as verify's are.
type TierSettings struct {
	// Modules are the module directories whose tests run, relative to the root with forward slashes, as Modules names
	// them. Empty is every module Modules reads at the project's root.
	Modules []string
	// Variables and Unset are every go's environment over the steward's own, as a Plan's are, such as the project's Go
	// cache and its GOFLAGS.
	Variables map[string]string
	Unset     []string
	// Timeout is go test's -timeout for each package's test binary; zero leaves go's own default.
	Timeout time.Duration
}

// The exits a tier's command answers for itself, as the contract's Failed and Refused: a listing go wrote that doesn't
// read, and modules that can't be read, which judged nothing.
const (
	failedExit  = 1
	refusedExit = 2
)

// commandTier is one tier `steward test` runs: the word a person types for it, its build tag, and how a line says its
// tests.
type commandTier struct {
	word string
	tag  string
	said string
}

// commandTiers are the tiers verify never runs, each a command of the group. Unit and Integration have none, since
// verify runs them on every change, so `steward test integration` is refused as a word the group doesn't hold.
var commandTiers = []commandTier{
	{word: "web-browser", tag: WebBrowserTag, said: "web browser"},
	{word: "deployed", tag: DeployedTag, said: "deployed"},
}

// TierCommands is `steward test`, the group of the project's own commands that runs a tier of the tests verify leaves
// out, which a project mounts among its Commands in one line:
//
//	Commands: []steward.ProjectCommand{gotest.TierCommands(gotest.TierSettings{Variables: variables})},
//
// It holds `steward test web-browser` and `steward test deployed`. Each runs only its tier's tests: in each module,
// the packages a file built with the tier's tag adds test files to, as `go list` lists them with the tag and without
// it, and in each, the top-level tests, examples and fuzz targets the tag adds to the package's `go test -list`. The
// tests beside them in those packages, which verify has run already, never run. Each package's tier tests run as one
// go test, `go test -count=1 -tags=<tag> -run '^(<test>|<test>)$' <package>`, with go's output passed through as it
// comes, one package after another, every one run though another failed, and the command answers the first exit that
// isn't 0, naming the packages that failed, or 0. -count=1 keeps go from replaying a tier's result from its test
// cache, which can't see the browser or the deployment a tier's tests read.
//
// The whole run holds a share of the machine's pool, as any heavy command of the project's own does
// (steward.ProjectCommandContext.WithPoolShare). A project that holds no file of the tier says so and answers 0. A
// listing that fails answers go's exit, its words passed through, and modules that can't be read are refused, 2.
func TierCommands(settings TierSettings) steward.ProjectCommand {
	commands := []steward.ProjectCommand{}
	for _, tier := range commandTiers {
		commands = append(commands, steward.ProjectCommand{
			Name: tier.word,
			Description: fmt.Sprintf("runs the project's %s tests, built with the %s tag, and none of the tests "+
				"beside them", tier.said, tier.tag),
			Run: func(commandContext *steward.ProjectCommandContext) int {
				return commandContext.WithPoolShare("running the "+tier.said+" tests", func(shared steward.Environment) int {
					return runTier(commandContext, shared, settings, tier)
				})
			},
		})
	}
	return steward.ProjectCommand{Name: "test", Description: "runs a tier of the tests verify leaves out", Commands: commands}
}

// tierPackage is one package holding tests of a tier: the module it is in, its import path, and the tier's top-level
// tests in it, in its listing's order.
type tierPackage struct {
	module     string
	importPath string
	tests      []string
}

// runTier runs tier's tests in shared, the environment of the command's share, as TierCommands says.
func runTier(commandContext *steward.ProjectCommandContext, shared steward.Environment, settings TierSettings, tier commandTier) int {
	subject := "steward test " + tier.word
	modules := settings.Modules
	if len(modules) == 0 {
		read, failure := Modules(shared.WorkingDirectory)
		if failure != nil {
			_, _ = fmt.Fprintf(shared.StandardError, "%s: refused: %v\n", subject, failure)
			return refusedExit
		}
		modules = read
	}
	selected := []tierPackage{}
	for _, module := range modules {
		found, code := tierPackagesIn(commandContext, shared, settings, tier, module)
		if code != 0 {
			_, _ = fmt.Fprintf(shared.StandardError, "%s: listing the %s tests of %s failed\n", subject, tier.said,
				module)
			return code
		}
		selected = append(selected, found...)
	}
	if len(selected) == 0 {
		_, _ = fmt.Fprintf(shared.StandardOutput, "%s: the project holds no %s test file\n", subject, tier.said)
		return 0
	}
	failed, firstExit := []string{}, 0
	for _, held := range selected {
		arguments := []string{"test", "-count=1"}
		if settings.Timeout > 0 {
			arguments = append(arguments, "-timeout", durationWritten(settings.Timeout))
		}
		arguments = slices.Concat(arguments, tagsArguments([]string{tier.tag}),
			[]string{"-run", shardRunPattern(held.tests), held.importPath})
		exit := commandContext.RunTool(shared, tierTool(settings, held.module, arguments, nil))
		if exit != 0 {
			failed = append(failed, held.importPath)
			if firstExit == 0 {
				firstExit = exit
			}
		}
	}
	if len(failed) > 0 {
		_, _ = fmt.Fprintf(shared.StandardError, "%s: failed in %s\n", subject, strings.Join(failed, ", "))
		return firstExit
	}
	passed := []string{}
	for _, held := range selected {
		passed = append(passed, held.importPath)
	}
	_, _ = fmt.Fprintf(shared.StandardOutput, "%s: passed in %s\n", subject, strings.Join(passed, ", "))
	return 0
}

// listedTestFiles is what `go list -json` says of a package that tierPackagesIn reads.
type listedTestFiles struct {
	ImportPath   string
	TestGoFiles  []string
	XTestGoFiles []string
}

// tierPackagesIn are module's packages holding tests of tier, sorted by import path, and the exit of the first go that
// failed listing them, 0 when none did: each package `go list` lists with the tier's tag whose test files the tag adds
// to, and in it the top-level tests the tag adds to `go test -list`. A package whose tier files hold no test, only
// helpers, holds none.
func tierPackagesIn(commandContext *steward.ProjectCommandContext, shared steward.Environment, settings TierSettings, tier commandTier, module string) ([]tierPackage, int) {
	tagged, code := listTestFiles(commandContext, shared, settings, module, tagsArguments([]string{tier.tag}))
	if code != 0 {
		return nil, code
	}
	untagged, code := listTestFiles(commandContext, shared, settings, module, nil)
	if code != 0 {
		return nil, code
	}
	found := []tierPackage{}
	for _, importPath := range slices.Sorted(maps.Keys(tagged)) {
		files := tagged[importPath]
		before := untagged[importPath]
		if !slices.ContainsFunc(files, func(file string) bool { return !slices.Contains(before, file) }) {
			continue
		}
		taggedTests, code := listTests(commandContext, shared, settings, module, importPath,
			tagsArguments([]string{tier.tag}))
		if code != 0 {
			return nil, code
		}
		untaggedTests := []string{}
		if len(before) > 0 {
			if untaggedTests, code = listTests(commandContext, shared, settings, module, importPath, nil); code != 0 {
				return nil, code
			}
		}
		tests := slices.DeleteFunc(taggedTests, func(test string) bool { return slices.Contains(untaggedTests, test) })
		if len(tests) > 0 {
			found = append(found, tierPackage{module: module, importPath: importPath, tests: tests})
		}
	}
	return found, 0
}

// listTestFiles are the test files of each package of module, its own and its external package's, by import path, as
// `go list -e` lists them with tags, and the exit of a go list that failed, 0 when it didn't.
func listTestFiles(commandContext *steward.ProjectCommandContext, shared steward.Environment, settings TierSettings, module string, tags []string) (map[string][]string, int) {
	var output bytes.Buffer
	arguments := slices.Concat([]string{"list", "-e", "-json=ImportPath,TestGoFiles,XTestGoFiles"}, tags,
		[]string{"./..."})
	if code := commandContext.RunTool(shared, tierTool(settings, module, arguments, &output)); code != 0 {
		return nil, code
	}
	listed := map[string][]string{}
	decoder := json.NewDecoder(&output)
	for {
		var held listedTestFiles
		failure := decoder.Decode(&held)
		if errors.Is(failure, io.EOF) {
			return listed, 0
		}
		if failure != nil {
			_, _ = fmt.Fprintf(shared.StandardError, "go list's listing of %s doesn't read: %v\n", module, failure)
			return nil, failedExit
		}
		listed[held.ImportPath] = slices.Concat(held.TestGoFiles, held.XTestGoFiles)
	}
}

// listTests are the top-level tests go test runs of importPath, in module, as `go test -list` names them with tags
// (listedTests), and the exit of a listing that failed, 0 when it didn't.
func listTests(commandContext *steward.ProjectCommandContext, shared steward.Environment, settings TierSettings, module string, importPath string, tags []string) ([]string, int) {
	var output bytes.Buffer
	arguments := slices.Concat([]string{"test"}, tags, []string{"-list", ".*", importPath})
	if code := commandContext.RunTool(shared, tierTool(settings, module, arguments, &output)); code != 0 {
		return nil, code
	}
	return listedTests(output.String()), 0
}

// tierTool is one go of a tier's run in module with arguments, marked UnderTest so it is built as verify's go is and
// reads the caches verify's wrote, with the settings' environment, its standard output to output when set and passed
// through otherwise.
func tierTool(settings TierSettings, module string, arguments []string, output io.Writer) steward.Tool {
	// A tool's directory is relative to the root with no `.` segment, so the root's own module runs in the root.
	directory := module
	if module == RootModule {
		directory = ""
	}
	return steward.Tool{Name: "go", UnderTest: true, Arguments: arguments, Directory: directory,
		Variables: settings.Variables, Unset: settings.Unset, StandardOutput: output}
}
