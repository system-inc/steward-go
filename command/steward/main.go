// Command steward is this repository's own steward, built on its own library from the checkout it judges, so
// the library's first user is the repository that holds it and a pull request here is judged the way every
// project's is. Run it from the repository's root:
//
//	go run ./command/steward verify
//	go run ./command/steward generate
//	go run ./command/steward explain
package main

import (
	"os"

	"github.com/system-inc/steward-go/gotest"
	"github.com/system-inc/steward-go/record"
	"github.com/system-inc/steward-go/steward"
)

// goVersion is the Go toolchain every module here is judged with, as `go env GOVERSION` reports it without
// its go prefix. gofmt's layout and vet's checks change between releases, so one version judges them all.
const goVersion = "1.27.4"

// nodeVersion is the Node runtime the TypeScript package is judged with, as `node --version` reports it without its v
// prefix, so its types and tests are judged the same on every machine.
const nodeVersion = "24.14.1"

// project is this repository as its steward declares it. Explain comes from the library.
var project = steward.Project{
	Name:       "steward",
	Toolchains: map[string]string{"go": goVersion, "node": nodeVersion},
	ToolchainVersions: map[string]steward.VersionCommand{
		"node": {Name: "node", Arguments: []string{"--version"}},
	},
	Verify: &steward.Command{Steps: []steward.Step{
		{Name: "Toolchain", Phase: record.PhasePreflight, Run: checkToolchain, Description: toolchainDescription},
		{Name: "Format", Phase: record.PhasePreflight, Run: checkFormat, Description: "every Go module is laid out as gofmt lays it out"},
		{Name: "Dashes", Phase: record.PhasePreflight, Run: checkDashes, Description: "no file outside the fixtures holds an em-dash or an en-dash"},
		{Name: "Node", Phase: record.PhasePreflight, Run: checkNode, Description: "the node on the path is the version the TypeScript package is judged with"},
		{Name: "Build", Phase: record.PhaseBuild, Run: buildModules, Description: "every Go module builds, so a compile error stops the run before the tests"},
		{Name: "Packages", Phase: record.PhaseBuild, Run: installPackages, Description: "the TypeScript package's dependencies are laid as its lockfile pins them"},
		{Name: "JavaScript", Phase: record.PhaseBuild, Run: buildJavaScript, Description: "the TypeScript package builds to JavaScript with a type declaration beside each file, as it is packed"},
		{Name: "Vet", Phase: record.PhaseCheck, Run: vetModules, Description: "go vet finds nothing in any module"},
		{Name: "Types", Phase: record.PhaseCheck, Run: checkTypes, Description: "tsc finds nothing in the TypeScript package, under its strict checks"},
		{Name: "Fixtures", Phase: record.PhaseCheck, Run: checkFixtures, Description: "every conformance fixture is what the case that writes it writes"},
		{Name: "Names", Phase: record.PhaseCheck, Run: checkNames, Description: "no file names a project that uses this library"},
		{Name: "Tests", Phase: record.PhaseTest, Run: runTests, Description: "the library's tests pass with the race detector"},
		{Name: "Vitest", Phase: record.PhaseTest, Run: runVitest, Description: "the TypeScript package's tests pass, its conformance cases and its sound subset among them"},
	}},
	Generate: &steward.Command{Steps: []steward.Step{
		{Name: "Toolchain", Phase: record.PhasePreflight, Run: checkToolchain, Description: toolchainDescription},
		{Name: "Fixtures", Phase: record.PhaseBuild, Run: generateFixtures, Description: "writes every conformance fixture again, and removes any no case writes"},
	}},
}

// buildModules builds every Go module of the workspace, writing nothing into the tree.
func buildModules(stepContext *steward.Context) error {
	return gotest.BuildModules(stepContext, gotest.ModulesPlan{})
}

// vetModules runs go vet over every Go module of the workspace.
func vetModules(stepContext *steward.Context) error {
	return gotest.VetModules(stepContext, gotest.ModulesPlan{})
}

// toolchainDescription says what the Toolchain step checks, the same on every standard command that runs it.
const toolchainDescription = "the go on the path is the version every module is judged with"

func main() {
	os.Exit(steward.Run(project, os.Args[1:], steward.FromProcess()))
}
