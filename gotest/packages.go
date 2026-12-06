package gotest

import (
	"bytes"
	"fmt"
	"slices"
	"strings"

	"github.com/system-inc/steward-go/steward"
)

// ModulePackages are one module's packages, as ListPackages lists them.
type ModulePackages struct {
	// Module is the module's directory, as Modules names it, and a Plan's Directory takes it with RootModule as empty.
	Module string
	// Packages are the import paths of the module's packages, sorted, as a Plan's Packages takes them.
	Packages []string
}

// ListPackages lists every package of the plan's modules, each module's as `go list -e ./...` finds them run from the
// module's own directory, so a step hands RunTests import paths without listing them itself. Empty Modules is every
// module Modules lists. Each go list runs through stepContext.RunTool with the plan's Flags before `./...` and its
// Variables and Unset over the run's own environment, as VetModules and BuildModules run theirs, so the packages are
// those the tests will build: GOOS among Variables chooses the platform whose build constraints decide them, and a
// -tags among Flags the tags. Each is listed by `-f {{.ImportPath}}`, one a line, and -e keeps a package that doesn't
// load among them, so the go test that runs it reports why rather than a listing leaving it out unseen. A directory
// with test files alone is a package go test runs, and is listed; testdata, vendor and a directory whose every file
// another platform's constraints leave out are none, as `./...` matches none of them.
//
// A go list that fails answers an error naming the module and holding go's own last lines, as does one that couldn't be
// run, and nothing is listed.
func ListPackages(stepContext *steward.Context, plan ModulesPlan) ([]ModulePackages, error) {
	modules := plan.Modules
	if len(modules) == 0 {
		listed, failure := Modules(stepContext.WorkingDirectory)
		if failure != nil {
			return nil, failure
		}
		modules = listed
	}
	arguments := slices.Concat([]string{"list", "-e", "-f", "{{.ImportPath}}"}, plan.Flags, []string{"./..."})
	listed := []ModulePackages{}
	for _, module := range modules {
		// A tool's directory is relative to the root with no `.` segment, so the root's own module runs in the root.
		directory := module
		if module == RootModule {
			directory = ""
		}
		var output bytes.Buffer
		result, failure := stepContext.RunTool(steward.Tool{
			Name:           "go",
			Arguments:      arguments,
			Directory:      directory,
			StandardOutput: &output,
			Variables:      plan.Variables,
			Unset:          plan.Unset,
		})
		if failure != nil {
			return nil, failure
		}
		if result.Failed() {
			return nil, fmt.Errorf("go list couldn't list the packages of %s, exiting %d: %s", module, result.ExitCode, strings.Join(result.Lines(), "\n"))
		}
		packages := []string{}
		for line := range strings.SplitSeq(output.String(), "\n") {
			if importPath := strings.TrimSpace(line); importPath != "" {
				packages = append(packages, importPath)
			}
		}
		slices.Sort(packages)
		listed = append(listed, ModulePackages{Module: module, Packages: slices.Compact(packages)})
	}
	return listed, nil
}
