package gotest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/system-inc/steward-go/source/steward"
)

// A tier's tests, as RunTier finds them: in Go a test file's tier is its build tag (tags.go), so a package's tests of a
// tier with a tag are the top-level tests defined in the files that tag adds to its listing, read from the files
// themselves, since naming them builds nothing.

// listedTierPackage is what `go list -json` says of a package that a tier's listing reads.
type listedTierPackage struct {
	ImportPath string
	Dir        string
	Module     *struct {
		Path string
	}
	GoFiles      []string
	CgoFiles     []string
	TestGoFiles  []string
	XTestGoFiles []string
}

// testFiles are the package's test files, its own and its external package's.
func (listed listedTierPackage) testFiles() []string {
	return slices.Concat(listed.TestGoFiles, listed.XTestGoFiles)
}

// holdsGoFiles says whether the build listed holds any Go file of the package, a test file among them.
func (listed listedTierPackage) holdsGoFiles() bool {
	return len(listed.GoFiles)+len(listed.CgoFiles)+len(listed.TestGoFiles)+len(listed.XTestGoFiles) > 0
}

// listTierPackages lists the plan's packages in the plan's module, as `go list -e -json` lists them built with tags,
// none for the Unit tier, through stepContext.RunTool in the tree the step judges, with the plan's environment, by
// import path. -e lists a package no file of which the tags build too, with no files. A listing that fails answers an
// error holding go's own last lines, and one that failed only because go couldn't fetch a module is judged by go.sum
// (judgeModuleMissing), as ListPackages judges its own.
func listTierPackages(stepContext *steward.Context, plan Plan, tags []string) (map[string]listedTierPackage, error) {
	module := plan.Directory
	if module == "" {
		module = RootModule
	}
	var output bytes.Buffer
	arguments := slices.Concat([]string{"list", "-e", "-json=ImportPath,Dir,Module,GoFiles,CgoFiles,TestGoFiles,XTestGoFiles"},
		tagsArguments(tags), plan.Packages)
	result, failure := stepContext.RunTool(steward.Tool{
		Name:           "go",
		UnderTest:      true,
		Arguments:      arguments,
		Directory:      plan.Directory,
		StandardOutput: &output,
		Variables:      plan.Variables,
		Unset:          plan.Unset,
	})
	if failure != nil {
		return nil, failure
	}
	if missing := moduleMissingFrom(result); missing != "" {
		verdict, failure := judgeModuleMissing(stepContext, "go list in "+module, module, missing, outputLines(result))
		if failure != nil {
			return nil, failure
		}
		return nil, verdict
	}
	if result.Failed() {
		return nil, fmt.Errorf("go list couldn't list the packages of %s, exiting %d: %s", module, result.ExitCode,
			strings.Join(result.Lines(), "\n"))
	}
	listed := map[string]listedTierPackage{}
	decoder := json.NewDecoder(&output)
	for {
		var held listedTierPackage
		failure := decoder.Decode(&held)
		if errors.Is(failure, io.EOF) {
			return listed, nil
		}
		if failure != nil {
			return nil, fmt.Errorf("go list's listing of %s doesn't read: %w", module, failure)
		}
		listed[held.ImportPath] = held
	}
}

// tierPackage is one package a tier's run judges: its import path, its directory relative to the root as a person
// names it to `steward test`, and, for a tier with a tag, the top-level tests the tag's files define and those the
// files beside them define that the tag's build holds too.
type tierPackage struct {
	importPath string
	directory  string
	tierTests  []string
	plainTests []string
}

// packageDirectory is a package's directory relative to the root, as `./source/report`, or `.` for the root's own:
// its import path past its module's, under the module's directory.
func packageDirectory(moduleDirectory string, listed listedTierPackage) string {
	inside := listed.ImportPath
	if listed.Module != nil {
		if listed.ImportPath == listed.Module.Path {
			inside = ""
		} else {
			inside = strings.TrimPrefix(listed.ImportPath, listed.Module.Path+"/")
		}
	}
	joined := path.Join(moduleDirectory, inside)
	if joined == "" || joined == "." {
		return "."
	}
	return "./" + joined
}

// unitPackages are the plan's packages the Unit tier runs, built with no tag: each the untagged build holds a Go file
// of, so a package that holds files of a tagged tier alone is left out rather than failing to build. It answers
// whether any of them holds a test file.
func unitPackages(plan Plan, untagged map[string]listedTierPackage) ([]tierPackage, bool) {
	selected, tested := []tierPackage{}, false
	for _, importPath := range plan.Packages {
		listed, held := untagged[importPath]
		if !held || !listed.holdsGoFiles() {
			continue
		}
		tested = tested || len(listed.testFiles()) > 0
		selected = append(selected, tierPackage{importPath: importPath, directory: packageDirectory(plan.Directory, listed)})
	}
	return selected, tested
}

// taggedPackages are the plan's packages holding tests of a tier with a tag: in each, the top-level tests defined in the
// test files the tagged build lists and the untagged one doesn't, read from the files (definedTests), and those the
// files both list define. A package whose tagged files define no test, helpers alone, holds none.
func taggedPackages(plan Plan, untagged map[string]listedTierPackage, tagged map[string]listedTierPackage) ([]tierPackage, error) {
	selected := []tierPackage{}
	for _, importPath := range plan.Packages {
		listed, held := tagged[importPath]
		if !held {
			continue
		}
		plainFiles := untagged[importPath].testFiles()
		tierFiles, sharedFiles := []string{}, []string{}
		for _, file := range listed.testFiles() {
			if slices.Contains(plainFiles, file) {
				sharedFiles = append(sharedFiles, file)
			} else {
				tierFiles = append(tierFiles, file)
			}
		}
		tierTests, failure := definedTests(listed.Dir, tierFiles)
		if failure != nil {
			return nil, failure
		}
		if len(tierTests) == 0 {
			continue
		}
		plainTests, failure := definedTests(listed.Dir, sharedFiles)
		if failure != nil {
			return nil, failure
		}
		selected = append(selected, tierPackage{importPath: importPath, directory: packageDirectory(plan.Directory, listed),
			tierTests: tierTests, plainTests: plainTests})
	}
	return selected, nil
}

// sameNamedTests are the tests, each as `<import path> <name>`, that a package's tier files define and the untagged
// test files beside them define too, in the order selected holds the packages and each package's names sorted. go
// builds a package's internal and external test packages into one binary, so -run selects a name in both, and no
// pattern runs the tier's alone.
func sameNamedTests(selected []tierPackage) []string {
	clashes := []string{}
	for _, held := range selected {
		for _, test := range held.tierTests {
			if slices.Contains(held.plainTests, test) {
				clashes = append(clashes, held.importPath+" "+test)
			}
		}
	}
	return clashes
}

// testPrefixes are the prefixes go test runs a top-level function by under -run: a test, a fuzz target, whose seed
// corpus runs, and an example. A benchmark runs only under -bench, which a tier's run never gives.
var testPrefixes = []string{"Test", "Fuzz", "Example"}

// definedTests are the top-level tests the files of directory define, sorted, each once: every function with no
// receiver whose name go test runs by a prefix of testPrefixes, read as cmd/go reads one, the prefix then nothing or a
// rune that isn't a lowercase letter. A file that can't be read or parsed answers an error naming it.
func definedTests(directory string, files []string) ([]string, error) {
	tests := []string{}
	fileSet := token.NewFileSet()
	for _, file := range files {
		place := filepath.Join(directory, file)
		contents, failure := os.ReadFile(place)
		if failure != nil {
			return nil, fmt.Errorf("gotest: the test file %s can't be read: %w", file, failure)
		}
		parsed, failure := parser.ParseFile(fileSet, place, contents, parser.SkipObjectResolution)
		if failure != nil {
			return nil, fmt.Errorf("gotest: the test file %s doesn't parse: %w", file, failure)
		}
		for _, declaration := range parsed.Decls {
			function, isFunction := declaration.(*ast.FuncDecl)
			if !isFunction || function.Recv != nil {
				continue
			}
			if slices.ContainsFunc(testPrefixes, func(prefix string) bool { return isTestName(function.Name.Name, prefix) }) {
				tests = append(tests, function.Name.Name)
			}
		}
	}
	slices.Sort(tests)
	return slices.Compact(tests), nil
}

// isTestName says whether name is one go test runs by prefix: the prefix alone, or the prefix then a rune that isn't a
// lowercase letter, so `Testify` is no test and `Test_add` is one.
func isTestName(name string, prefix string) bool {
	rest, found := strings.CutPrefix(name, prefix)
	if !found {
		return false
	}
	if rest == "" {
		return true
	}
	first, _ := utf8.DecodeRuneInString(rest)
	return !unicode.IsLower(first)
}

// tierRunsOf are the go tests a tier with a tag runs its packages in, each with a -run naming exactly the tier's tests
// in them, so a test of a file without the tag never runs, though the tag's build holds it. As few as stay exact: the
// packages share one go test, under the union of their tier tests, but for a package a test of whose untagged files
// takes a name that union holds, or whose tier tests take a name a shared package's untagged test holds, which runs
// in a go test of its own under its own names. alone runs each package in a go test of its own, as the Deployed tier
// runs one package at a time.
func tierRunsOf(selected []tierPackage, alone bool) []tierRun {
	runs := []tierRun{}
	shared, sharedTests, sharedPlain := []string{}, []string{}, []string{}
	for _, held := range selected {
		union := slices.Concat(sharedTests, held.tierTests)
		collides := slices.ContainsFunc(held.plainTests, func(test string) bool { return slices.Contains(union, test) }) ||
			slices.ContainsFunc(held.tierTests, func(test string) bool { return slices.Contains(sharedPlain, test) })
		if alone || collides {
			runs = append(runs, tierRun{packages: []string{held.importPath}, run: shardRunPattern(held.tierTests)})
			continue
		}
		shared = append(shared, held.importPath)
		sharedTests = union
		sharedPlain = append(sharedPlain, held.plainTests...)
	}
	if len(shared) == 0 {
		return runs
	}
	slices.Sort(sharedTests)
	return append([]tierRun{{packages: shared, run: shardRunPattern(slices.Compact(sharedTests))}}, runs...)
}
