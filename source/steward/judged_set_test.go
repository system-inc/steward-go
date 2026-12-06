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

// TestJudgedSetIsTheBasesWidenedByTheCandidates holds Context.JudgedSet to
// libraries/nexus/source/steward/contract/Commands.md's Inputs, wall 4: built from the base with a candidate, the set a
// step judges is the base's names still in the candidate's tree, then the names the candidate adds, none twice, so a
// candidate that drops a test from its own configuration while keeping the file is still judged on it; built from the
// candidate, or with no candidate, it is the set read from the tree judged, as read. Its rows are nexus's
// StewardCommandJudgedSet.test.ts's.
func TestJudgedSetIsTheBasesWidenedByTheCandidates(test *testing.T) {
	test.Parallel()
	cases := []struct {
		name          string
		builtFrom     BuiltFrom
		withCandidate bool
		baseSet       []string
		candidateSet  []string
		// files are the files the candidate's tree holds beside its set file.
		files  []string
		judged []string
	}{
		{
			name:      "judges a test the candidate's configuration drops while its file is still there",
			builtFrom: BuiltFromBase, withCandidate: true,
			baseSet: []string{"a.test.ts", "b.test.ts"}, candidateSet: []string{"a.test.ts"},
			files: []string{"a.test.ts", "b.test.ts"}, judged: []string{"a.test.ts", "b.test.ts"},
		},
		{
			name: "leaves out a test the candidate deleted", builtFrom: BuiltFromBase, withCandidate: true,
			baseSet: []string{"a.test.ts", "b.test.ts"}, candidateSet: []string{"a.test.ts"},
			files: []string{"a.test.ts"}, judged: []string{"a.test.ts"},
		},
		{
			name: "judges a test the candidate adds", builtFrom: BuiltFromBase, withCandidate: true,
			baseSet: []string{"a.test.ts"}, candidateSet: []string{"a.test.ts", "c.test.ts"},
			files: []string{"a.test.ts", "c.test.ts"}, judged: []string{"a.test.ts", "c.test.ts"},
		},
		{
			name: "keeps the base's order, then the candidate's, and names nothing twice", builtFrom: BuiltFromBase,
			withCandidate: true, baseSet: []string{"b.test.ts", "a.test.ts", "b.test.ts"},
			candidateSet: []string{"d.test.ts", "a.test.ts", "c.test.ts", "d.test.ts"},
			files:        []string{"a.test.ts", "b.test.ts", "c.test.ts", "d.test.ts"},
			judged:       []string{"b.test.ts", "a.test.ts", "d.test.ts", "c.test.ts"},
		},
		{
			name: "built from the candidate, judges the candidate's set alone", builtFrom: BuiltFromCandidate,
			withCandidate: true, baseSet: []string{"a.test.ts", "b.test.ts"}, candidateSet: []string{"a.test.ts"},
			files: []string{"a.test.ts", "b.test.ts"}, judged: []string{"a.test.ts"},
		},
		{
			name: "built from the base with no candidate, judges the checkout's set as read", builtFrom: BuiltFromBase,
			baseSet: []string{"b.test.ts", "a.test.ts", "b.test.ts"}, candidateSet: []string{"a.test.ts"},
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
			candidateSet, failure := json.Marshal(given.candidateSet)
			if failure != nil {
				test.Fatal(failure)
			}
			files := map[string]committedFile{judgedSetFile: regular(string(candidateSet))}
			for _, file := range given.files {
				files[file] = regular("// " + file + "\n")
			}
			// Built from the candidate, the checkout is the candidate's tree: its set file is the candidate's.
			if given.builtFrom == BuiltFromCandidate {
				if failure := os.WriteFile(filepath.Join(root, judgedSetFile), candidateSet, 0o644); failure != nil {
					test.Fatal(failure)
				}
			}
			candidate := (&objectWriter{t: test, gitDirectory: gitDirectory}).commit("area: a change", files)
			variables := map[string]string{VariableBuiltFrom: string(given.builtFrom), VariableBase: baseCommit}
			if given.withCandidate {
				variables[VariableCandidate] = candidate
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
