package steward

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/system-inc/steward-go/source/report"
)

// judgedSetFile is the file each tree names its set in, a JSON list of names, as a project's configuration would.
const judgedSetFile = "judged.json"

// readJudgedSet is the set a tree's configuration names, read from its set file.
func readJudgedSet(tree string) ([]string, error) {
	content, failure := os.ReadFile(filepath.Join(tree, judgedSetFile))
	if failure != nil {
		return nil, failure
	}
	names := []string{}
	if failure := json.Unmarshal(content, &names); failure != nil {
		return nil, failure
	}
	return names, nil
}

// TestJudgedSetIsTheBasesWidenedByTheChanges holds Context.JudgedSet to
// libraries/nexus/source/steward/contract/Commands.md's Inputs, wall 4: built from the base with a change, the set a
// step judges is the base's names still in the change's tree, then the names the change adds, none twice, so a
// change that drops a test from its own configuration while keeping the file is still judged on it; built from the
// change, or with no change, it is the set read from the tree judged, as read. Its rows are nexus's
// StewardCommandJudgedSet.test.ts's.
func TestJudgedSetIsTheBasesWidenedByTheChanges(test *testing.T) {
	test.Parallel()
	cases := []struct {
		name       string
		builtFrom  BuiltFrom
		withChange bool
		baseSet    []string
		changeSet  []string
		// files are the files the change's tree holds beside its set file.
		files  []string
		judged []string
	}{
		{
			name:      "judges a test the change's configuration drops while its file is still there",
			builtFrom: BuiltFromBase, withChange: true,
			baseSet: []string{"a.test.ts", "b.test.ts"}, changeSet: []string{"a.test.ts"},
			files: []string{"a.test.ts", "b.test.ts"}, judged: []string{"a.test.ts", "b.test.ts"},
		},
		{
			name: "leaves out a test the change deleted", builtFrom: BuiltFromBase, withChange: true,
			baseSet: []string{"a.test.ts", "b.test.ts"}, changeSet: []string{"a.test.ts"},
			files: []string{"a.test.ts"}, judged: []string{"a.test.ts"},
		},
		{
			name: "judges a test the change adds", builtFrom: BuiltFromBase, withChange: true,
			baseSet: []string{"a.test.ts"}, changeSet: []string{"a.test.ts", "c.test.ts"},
			files: []string{"a.test.ts", "c.test.ts"}, judged: []string{"a.test.ts", "c.test.ts"},
		},
		{
			name: "keeps the base's order, then the change's, and names nothing twice", builtFrom: BuiltFromBase,
			withChange: true, baseSet: []string{"b.test.ts", "a.test.ts", "b.test.ts"},
			changeSet: []string{"d.test.ts", "a.test.ts", "c.test.ts", "d.test.ts"},
			files:     []string{"a.test.ts", "b.test.ts", "c.test.ts", "d.test.ts"},
			judged:    []string{"b.test.ts", "a.test.ts", "d.test.ts", "c.test.ts"},
		},
		{
			name: "built from the change, judges the change's set alone", builtFrom: BuiltFromCandidate,
			withChange: true, baseSet: []string{"a.test.ts", "b.test.ts"}, changeSet: []string{"a.test.ts"},
			files: []string{"a.test.ts", "b.test.ts"}, judged: []string{"a.test.ts"},
		},
		{
			name: "built from the base with no change, judges the checkout's set as read", builtFrom: BuiltFromBase,
			baseSet: []string{"b.test.ts", "a.test.ts", "b.test.ts"}, changeSet: []string{"a.test.ts"},
			files: []string{"a.test.ts"}, judged: []string{"b.test.ts", "a.test.ts", "b.test.ts"},
		},
	}
	for _, given := range cases {
		test.Run(given.name, func(test *testing.T) {
			test.Parallel()
			root, gitDirectory := writeCheckout(test, "")
			baseSet, failure := json.Marshal(given.baseSet)
			if failure != nil {
				test.Fatal(failure)
			}
			if failure := os.WriteFile(filepath.Join(root, judgedSetFile), baseSet, 0o644); failure != nil {
				test.Fatal(failure)
			}
			changeSet, failure := json.Marshal(given.changeSet)
			if failure != nil {
				test.Fatal(failure)
			}
			files := map[string]committedFile{judgedSetFile: regular(string(changeSet))}
			for _, file := range given.files {
				files[file] = regular("// " + file + "\n")
			}
			// Built from the change, the checkout is the change's tree: its set file is the change's.
			if given.builtFrom == BuiltFromCandidate {
				if failure := os.WriteFile(filepath.Join(root, judgedSetFile), changeSet, 0o644); failure != nil {
					test.Fatal(failure)
				}
			}
			change := (&objectWriter{t: test, gitDirectory: gitDirectory}).commit("area: a change", files)
			variables := map[string]string{VariableBuiltFrom: string(given.builtFrom), VariableBaseCommit: baseCommit}
			if given.withChange {
				variables[VariableChangeCommit] = change
			}
			var judged []string
			judges := func(stepContext *Context) error {
				names, failure := stepContext.JudgedSet(readJudgedSet, nil)
				judged = names
				return failure
			}
			ran := runVerifyStepIn(test, "verify", root, variables, ToolRunner{}, test.TempDir(), Project{
				Name:   "example",
				Verify: &Command{Steps: []Step{{Name: "Tests", Phase: report.PhaseTest, Run: judges}}},
			})
			expectScratchRun(test, ran, 0, "Started Tests", "Ended Tests Passed", "End Passed")
			if !slices.Equal(judged, given.judged) {
				test.Errorf("judged %v, want %v", judged, given.judged)
			}
		})
	}
}
