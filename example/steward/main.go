// Command steward is this project's steward, as small as a Go project's can be: it mounts steward-go's library and
// declares three steps of verify, the build, go vet and the tests. Everyone, a person or a runner, launches it from the
// project's root through the `tool` line in go.mod, which go passes every argument and the exit code through:
//
//	go tool steward verify
//	go tool steward describe
package main

import (
	"os"

	"github.com/system-inc/steward-go/source/gotest"
	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// goVersion is the Go toolchain this project is judged with, as `go env GOVERSION` reports it without its go prefix.
const goVersion = "1.27.4"

// verifyTags are the build tags every go verify runs is handed: the Integration tier's, so verify builds, vets and runs
// the Unit and Integration tiers both, and never the tiers it leaves out.
var verifyTags = []string{gotest.IntegrationTag}

// project is this project as its steward declares it. Describe and explain come from the library.
var project = steward.Project{
	Name:       "steward-example",
	Toolchains: map[string]string{"go": goVersion},
	Install:    steward.GoInstall,
	Verify: &steward.Command{Steps: []steward.Step{
		{Name: "Build", Phase: report.PhaseBuild, Run: buildModule, Description: "the module builds, so a compile error stops the run before the tests"},
		{Name: "Vet", Phase: report.PhaseCheck, Run: vetModule, Description: "go vet finds nothing in the module"},
		{Name: "Tests", Phase: report.PhaseTest, Run: runTests, Description: "every test of the module passes"},
	}},
}

// buildModule builds every package of the module, writing nothing into the tree.
func buildModule(stepContext *steward.Context) error {
	return gotest.BuildModules(stepContext, gotest.ModulesPlan{Tags: verifyTags})
}

// vetModule runs go vet over every package of the module.
func vetModule(stepContext *steward.Context) error {
	return gotest.VetModules(stepContext, gotest.ModulesPlan{Tags: verifyTags})
}

// runTests runs the tests of every package of the module, as go list lists them, and writes a unit for each package.
func runTests(stepContext *steward.Context) error {
	listed, failure := gotest.ListPackages(stepContext, gotest.ModulesPlan{Modules: []string{gotest.RootModule}, Tags: verifyTags})
	if failure != nil {
		return failure
	}
	var packages []string
	for _, module := range listed {
		packages = append(packages, module.Packages...)
	}
	ran, testsFailure := gotest.RunTests(stepContext, gotest.Plan{Packages: packages, Tags: verifyTags})
	// RunTests holds each package's unit unwritten, so they are written here, whether the tests passed or not.
	if failure := ran.WriteUnits(stepContext, nil); failure != nil && testsFailure == nil {
		return failure
	}
	return testsFailure
}

func main() {
	os.Exit(steward.Run(project, os.Args[1:], steward.FromProcess()))
}
