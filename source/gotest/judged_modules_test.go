package gotest

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/system-inc/steward-go/source/steward"
)

// TestBuiltFromTheBaseTheModulesJudgedAreTheBasesWidenedByTheCandidates holds the modules a step judges, built from the
// base, to libraries/nexus/source/steward/contract/Commands.md's wall 4: every module the base names, through its
// go.work or as the root's own with none, that still holds its go.mod in the candidate's tree, then each module the
// candidate's go.work adds. A candidate whose go.work uses only a decoy is still judged on the root's own module, a
// module it deletes is left out, and built from the candidate the candidate's tree is read as it is.
func TestBuiltFromTheBaseTheModulesJudgedAreTheBasesWidenedByTheCandidates(test *testing.T) {
	test.Parallel()
	const goMod = "module example.com/fixture\n\ngo 1.27\n"
	decoyFiles := map[string]string{
		"go.mod":          goMod,
		"go.work":         "go 1.27\n\nuse ./decoy\n",
		"which.txt":       "candidate\n",
		"decoy/go.mod":    "module example.com/fixture/decoy\n\ngo 1.27\n",
		"decoy/which.txt": "decoy\n",
	}
	cases := []struct {
		name string
		// base is the checkout's files, the base's tree; candidate the candidate commit's.
		base      map[string]string
		candidate map[string]string
		builtFrom steward.BuiltFrom
		judged    []string
		// ran are what each go of BuildModules read, in the directory it ran in.
		ran []string
	}{
		{
			name:      "a decoy go.work drops the root's module the base's go.work uses",
			base:      map[string]string{"go.mod": goMod, "go.work": "go 1.27\n\nuse .\n", "which.txt": "base\n"},
			candidate: decoyFiles,
			builtFrom: steward.BuiltFromBase,
			judged:    []string{RootModule, "decoy"},
			ran:       []string{"build read candidate", "build read decoy"},
		},
		{
			name:      "a decoy go.work drops the root's module the base judges with no go.work",
			base:      map[string]string{"go.mod": goMod, "which.txt": "base\n"},
			candidate: decoyFiles,
			builtFrom: steward.BuiltFromBase,
			judged:    []string{RootModule, "decoy"},
			ran:       []string{"build read candidate", "build read decoy"},
		},
		{
			name: "a module the candidate deletes is left out",
			base: map[string]string{"go.mod": goMod, "go.work": "go 1.27\n\nuse (\n\t.\n\t./gone\n)\n",
				"gone/go.mod": "module example.com/fixture/gone\n\ngo 1.27\n", "which.txt": "base\n"},
			candidate: map[string]string{"go.mod": goMod, "go.work": "go 1.27\n\nuse .\n", "which.txt": "candidate\n"},
			builtFrom: steward.BuiltFromBase,
			judged:    []string{RootModule},
			ran:       []string{"build read candidate"},
		},
		{
			name:      "built from the candidate, the tree under test is read as it is",
			base:      map[string]string{"go.mod": goMod, "go.work": "go 1.27\n\nuse ./decoy\n", "which.txt": "base\n"},
			candidate: decoyFiles,
			builtFrom: steward.BuiltFromCandidate,
			judged:    []string{"decoy"},
			ran:       []string{"build read "},
		},
	}
	for _, given := range cases {
		test.Run(given.name, func(test *testing.T) {
			test.Parallel()
			root := test.TempDir()
			for name, content := range given.base {
				writeFixture(test, root, name, content)
			}
			if given.builtFrom == steward.BuiltFromCandidate {
				// Built from the candidate the checkout is the candidate's tree, with its decoy.
				writeFixture(test, root, "decoy/go.mod", "module example.com/fixture/decoy\n\ngo 1.27\n")
			}
			candidate := looseObjects{t: test, gitDirectory: filepath.Join(root, ".git")}.commit(given.candidate)
			variables := map[string]string{
				steward.VariableCandidate: candidate,
				steward.VariableBuiltFrom: string(given.builtFrom),
			}
			if given.builtFrom == steward.BuiltFromBase {
				variables[steward.VariableBase] = "1111111111111111111111111111111111111111"
			}
			var judged []string
			fake := &directoryGo{}
			runTreeStep(test, root, variables, fake.runner(), func(stepContext *steward.Context) error {
				modules, failure := modulesUnderTest(stepContext)
				if failure != nil {
					return failure
				}
				judged = modules
				return BuildModules(stepContext, ModulesPlan{})
			})
			if !slices.Equal(judged, given.judged) {
				test.Errorf("the modules judged are %v, want %v", judged, given.judged)
			}
			if ran := fake.commands(); !slices.Equal(ran, given.ran) {
				test.Errorf("go ran\n  %s\nwant\n  %s", strings.Join(ran, "\n  "), strings.Join(given.ran, "\n  "))
			}
		})
	}
}
