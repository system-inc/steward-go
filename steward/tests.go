package main

import (
	"fmt"

	"github.com/system-inc/steward-go/source/gotest"
	"github.com/system-inc/steward-go/source/steward"
)

// rootReaders are the packages here whose tests read the repository's root folder on purpose, and none does. go runs
// such a package again whenever a file is added at the root, so a test that starts to fails the Tests step.
var rootReaders = []gotest.RootReader{}

// runTests runs every test of this repository's one module with the race detector, through the library as every project
// does, the library's own tests and this steward's among them, and writes a unit for each package.
func runTests(stepContext *steward.Context) error {
	listed, failure := gotest.ListPackages(stepContext, gotest.ModulesPlan{})
	if failure != nil {
		return failure
	}
	// Build and Vet judge every module a go.work names, so one added there and not tested here would pass unseen.
	if len(listed) != 1 || listed[0].Module != gotest.RootModule {
		return steward.Refuse(fmt.Sprintf("this step tests the root's module alone, and Build and Vet judge %s: test each module here too",
			counted(len(listed), "module", "modules")))
	}
	ran, testsFailure := gotest.RunTier(stepContext, gotest.Plan{
		Packages:    listed[0].Packages,
		Flags:       []string{"-race"},
		RootReaders: rootReaders,
	})
	// The units are held unwritten, so they are written here whether the tests passed or not.
	if failure := ran.WriteUnits(stepContext, nil); failure != nil && testsFailure == nil {
		return failure
	}
	return testsFailure
}
