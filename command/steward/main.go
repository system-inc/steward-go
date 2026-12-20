// Command steward is this repository's own steward, built on its own library from the checkout it judges, so
// the library's first user is the repository that holds it and a pull request here is judged the way every
// project's is. Run it from the repository's root:
//
//	go run ./command/steward verify
//	go run ./command/steward describe
//
// Its Tests and Launcher steps run the unit tier, so `./steward test unit` runs them alone, and `./steward test unit
// ./source/report` runs one package's tests. It holds no other tier: no test file here carries a tier's build tag.
package main

import (
	"os"

	"github.com/system-inc/steward-go/source/gotest"
	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// goVersion is the Go toolchain every module here is judged with, as `go env GOVERSION` reports it without
// its go prefix. gofmt's layout and vet's checks change between releases, so one version judges them all.
const goVersion = "1.27.4"

// nodeVersion is the Node runtime release's npm launcher is tested with, as `node --version` reports it without its v
// prefix, so the launcher is judged the same on every machine.
const nodeVersion = "24.14.1"

// project is this repository as its steward declares it. Describe and explain come from the library.
var project = steward.Project{
	Name:       "steward-go",
	Toolchains: map[string]string{"go": goVersion, "node": nodeVersion},
	ToolchainVersions: map[string]steward.VersionCommand{
		"node": {Name: "node", Arguments: []string{"--version"}},
	},
	Install: steward.GoInstall,
	Verify: &steward.Command{Steps: []steward.Step{
		{Name: "Toolchain", Phase: report.PhasePreflight, Run: checkToolchain, Description: "the go on the path is the version every module is judged with"},
		{Name: "Format", Phase: report.PhasePreflight, Run: checkFormat, Description: "every Go file of this repository's own is formatted as gofmt formats it"},
		{Name: "Dashes", Phase: report.PhasePreflight, Run: checkDashes, Description: "no file of this repository's own holds an em-dash or an en-dash"},
		{Name: "Node", Phase: report.PhasePreflight, Run: checkNode, Description: "the node on the path is the version release's npm launcher is tested with"},
		{Name: "Build", Phase: report.PhaseBuild, Run: buildModules, Description: "every Go module builds, so a compile error stops the run before the tests"},
		{Name: "Vet", Phase: report.PhaseCheck, Run: vetModules, Description: "go vet finds nothing in any module"},
		{Name: "Fixtures", Phase: report.PhaseCheck, Run: checkFixtures, Description: "libraries/nexus is checked out at the commit this repository pins, the contract and the golden reports as that commit holds them"},
		{Name: "Names", Phase: report.PhaseCheck, Run: checkNames, Description: "no file of this repository's own names a project that uses this library"},
		{Name: "Tests", Phase: report.PhaseTest, Tier: steward.TierUnit, Run: runTests, Description: "every module's tests pass with the race detector, the library's and this steward's own, nexus's golden reports among them"},
		{Name: "Launcher", Phase: report.PhaseTest, Tier: steward.TierUnit, Run: runLauncherTests, Description: "release's npm launcher passes its tests under the pinned node"},
		{Name: "Example", Phase: report.PhaseTest, Run: verifyExample, Description: "the smallest Go project built on this library, example/, passes its own verify, launched as go tool steward verify on this checkout's library"},
	}},
	// Every runner and person starts this steward as ./steward from the root, which builds it from the tree, since it
	// isn't on the module's tool line, so a test's rerun line says ./steward test unit <package>.
	Launch: []string{"./steward"},
}

// buildModules builds every Go module of the workspace, writing nothing into the tree.
func buildModules(stepContext *steward.Context) error {
	return gotest.BuildModules(stepContext, gotest.ModulesPlan{})
}

// vetModules runs go vet over every Go module of the workspace.
func vetModules(stepContext *steward.Context) error {
	return gotest.VetModules(stepContext, gotest.ModulesPlan{})
}

func main() {
	os.Exit(steward.Run(project, os.Args[1:], steward.FromProcess()))
}
