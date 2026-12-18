package gotest

import (
	"bytes"
	"fmt"
	"slices"
	"strings"

	"github.com/system-inc/steward-go/source/steward"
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
// module judged, as VetModules reads them. Each go list runs through stepContext.RunTool, in that tree,
// with the plan's Tags and Flags before `./...` and its Variables and Unset over the run's own environment, as
// VetModules and BuildModules run theirs, so the packages are
// those the tests will build: GOOS among Variables chooses the platform whose build constraints decide them, and Tags
// the tags, so a package whose only test files are a tier's is listed when the tier's tag is among them, and never
// when it isn't. Each is listed by `-f {{.ImportPath}}`, one a line, and -e keeps a package that doesn't
// load among them, so the go test that runs it reports why rather than a listing leaving it out unseen. A directory
// with test files alone is a package go test runs, and is listed; testdata, vendor and a directory whose every file
// another platform's constraints leave out are none, as `./...` matches none of them.
//
// A go list that fails answers an error naming the module and holding go's own last lines, as does one that couldn't be
// run, and nothing is listed, but one that failed only because go couldn't fetch a module, as moduleMissing reads go's
// words, such as one its module graph requires, is judged by go.sum (judgeModuleMissing): a module no line names
// answers an error naming it, and one whose line is there, which the box's module cache lacks, answers steward.NotNow,
// the box's gap. go list -e lists a package whose import such a module provides, so its go test says why. A listing that answers a pattern in place of an import path, as `./...` in a directory
// its go.work uses no module of, is refused, naming the pattern and the module and holding go's own last lines. A
// module whose listing holds no package, as a GOOS or a tag that leaves every file out, or a module that isn't one,
// leaves it, is refused, naming the module, the platform and the flags, since go only warns that `./...` matched
// nothing and its tests would pass having judged nothing.
func ListPackages(stepContext *steward.Context, plan ModulesPlan) ([]ModulePackages, error) {
	modules := plan.Modules
	if len(modules) == 0 {
		listed, failure := modulesUnderTest(stepContext)
		if failure != nil {
			return nil, failure
		}
		modules = listed
	}
	if planError := checkModulesPlan(plan); planError != nil {
		return nil, planError
	}
	arguments := slices.Concat([]string{"list", "-e", "-f", "{{.ImportPath}}"}, tagsArguments(plan.Tags), plan.Flags,
		[]string{"./..."})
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
			UnderTest:      true,
			Arguments:      arguments,
			Directory:      directory,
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
			return nil, fmt.Errorf("go list couldn't list the packages of %s, exiting %d: %s", module, result.ExitCode, strings.Join(result.Lines(), "\n"))
		}
		packages := []string{}
		for line := range strings.SplitSeq(output.String(), "\n") {
			importPath := strings.TrimSpace(line)
			if importPath == "" {
				continue
			}
			if isPackagePattern(importPath) {
				return nil, steward.Refuse(fmt.Sprintf("go list answered the pattern %s in %s rather than an import path, "+
					"so it found no package there to judge: %s", importPath, module, strings.Join(result.Lines(), "\n")))
			}
			packages = append(packages, importPath)
		}
		if len(packages) == 0 {
			return nil, refuseEmptyModule(stepContext, plan, module, directory)
		}
		slices.Sort(packages)
		listed = append(listed, ModulePackages{Module: module, Packages: slices.Compact(packages)})
	}
	return listed, nil
}

// isPackagePattern says whether a line go list answered is a pattern rather than an import path: one that starts with
// a dot, as a relative pattern such as `./...` does, or holds `...`. go list -e prints a pattern it handed nothing for
// as though it were a package, as it does run in a directory its go.work uses no module of, and no import path a
// module's package has starts with a dot or holds `...`.
func isPackagePattern(line string) bool {
	return strings.HasPrefix(line, ".") || strings.Contains(line, "...")
}

// refuseEmptyModule is the refusal for a module whose listing found no package, since go only warns that `./...`
// matched none and exits 0, and tests run over nothing would pass having judged nothing. It names the module, the
// platform as go reads it under the plan's environment, asked of `go env GOOS GOARCH` the way the listing ran, and the
// plan's tags and flags, the three that decide which packages there are.
func refuseEmptyModule(stepContext *steward.Context, plan ModulesPlan, module string, directory string) error {
	platform := "a platform go env couldn't say"
	var output bytes.Buffer
	result, failure := stepContext.RunTool(steward.Tool{
		Name:           "go",
		UnderTest:      true,
		Arguments:      []string{"env", "GOOS", "GOARCH"},
		Directory:      directory,
		StandardOutput: &output,
		Variables:      plan.Variables,
		Unset:          plan.Unset,
	})
	if failure == nil && !result.Failed() {
		if words := strings.Fields(output.String()); len(words) == 2 {
			platform = "GOOS=" + words[0] + " GOARCH=" + words[1]
		}
	}
	given := slices.Concat(tagsArguments(plan.Tags), plan.Flags)
	flags := "no flags"
	if len(given) > 0 {
		flags = "the flags " + strings.Join(given, " ")
	}
	return steward.Refuse(fmt.Sprintf("go list found no package in %s under %s with %s, so its tests would judge nothing", module, platform, flags))
}
