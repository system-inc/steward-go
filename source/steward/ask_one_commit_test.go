package steward

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/system-inc/steward-go/source/report"
)

// TestALocalRunOfOneCommitJudgesTheBase holds a Local run of one commit to
// libraries/nexus/source/steward/contract/Commands.md's STEWARD_RUN_REASON: it names the commit as STEWARD_BASE_COMMIT
// with no STEWARD_CHANGE_COMMIT, so the tree judged is the base itself, the checkout, as on Warm, copied from nowhere,
// and a steward built from it is built from the base. The run passes with no FirstParent, since there is no merge to
// hold, Begin names the base as the commit judged, the base, and the commit the steward was built from, and every tree
// a step reads is the checkout's.
func TestALocalRunOfOneCommitJudgesTheBase(test *testing.T) {
	test.Parallel()
	for _, given := range []struct {
		name      string
		variables map[string]string
		builtFrom string
	}{
		{name: "built from the base, no run reason named", builtFrom: baseCommit,
			variables: map[string]string{VariableBaseCommit: baseCommit, VariableBuiltFrom: string(BuiltFromBase)}},
		{name: "built from the base, named Local", builtFrom: baseCommit, variables: map[string]string{
			VariableBaseCommit: baseCommit, VariableBuiltFrom: string(BuiltFromBase),
			VariableRunReason: string(report.RunReasonLocal)}},
		{name: "built from the commit itself", builtFrom: baseCommit,
			variables: map[string]string{VariableBaseCommit: baseCommit, VariableRunReason: string(report.RunReasonLocal)}},
	} {
		test.Run(given.name, func(test *testing.T) {
			test.Parallel()
			root, _ := writeCheckout(test, baseCommit)
			set := []byte(`["b.test.ts","a.test.ts","b.test.ts"]`)
			if failure := os.WriteFile(filepath.Join(root, judgedSetFile), set, 0o644); failure != nil {
				test.Fatal(failure)
			}
			seen := []string{}
			judges := func(stepContext *Context) error {
				change, found := stepContext.ChangeCommit()
				seen = append(seen, "change "+change+" "+map[bool]string{true: "found", false: "missing"}[found])
				for name, open := range map[string]func() (*os.Root, error){
					"ChangeTree": stepContext.ChangeTree, "TreeUnderTest": stepContext.TreeUnderTest,
				} {
					tree, failure := open()
					if failure != nil {
						return failure
					}
					if tree.Name() != root {
						test.Errorf("%s opened %s, want the checkout %s", name, tree.Name(), root)
					}
					if failure := tree.Close(); failure != nil {
						return failure
					}
				}
				judged, failure := stepContext.JudgedSet(readJudgedSet, nil)
				if failure != nil {
					return failure
				}
				seen = append(seen, "judged "+strings.Join(judged, ","))
				return nil
			}
			project := Project{Name: "example", Verify: &Command{Steps: []Step{
				{Name: "Format", Phase: report.PhasePreflight, Run: func(*Context) error { return nil }},
				{Name: "Tests", Phase: report.PhaseTest, Run: judges},
			}}}
			var standardOutput bytes.Buffer
			var standardError bytes.Buffer
			start := time.Date(2026, time.December, 6, 12, 0, 0, 0, time.UTC)
			exit := Run(project, []string{"verify", "--report", "Log"}, Environment{
				StandardOutput:     &standardOutput,
				StandardError:      &standardError,
				Variables:          given.variables,
				WorkingDirectory:   root,
				Now:                func() time.Time { return start },
				TemporaryDirectory: test.TempDir(),
			})
			if exit != 0 {
				test.Fatalf("a Local run of one commit exits %d, want 0:\n%s", exit, standardError.String())
			}
			read, failure := report.ReadLog(&standardOutput, report.ReadOptions{Exit: &exit})
			if failure != nil || read.Answer != report.AnswerRead {
				test.Fatalf("the report doesn't read: %v %v", failure, read.Refusal)
			}
			steps := []string{}
			for _, object := range read.Objects {
				if begin, isBegin := object.Object.(report.Begin); isBegin {
					if begin.Commit == nil || *begin.Commit != baseCommit ||
						begin.Base == nil || *begin.Base != baseCommit ||
						begin.BuiltFrom == nil || *begin.BuiltFrom != given.builtFrom {
						test.Errorf("Begin names the commit %v, the base %v and the build %v, want %s for each",
							begin.Commit, begin.Base, begin.BuiltFrom, baseCommit)
					}
				}
				if ended, isEnded := object.Object.(report.StepEnded); isEnded {
					steps = append(steps, ended.Name+" "+string(ended.Outcome))
				}
			}
			if want := []string{"Format Passed", "Tests Passed"}; !slices.Equal(steps, want) {
				test.Errorf("the steps ended %v, want %v", steps, want)
			}
			want := []string{"change " + baseCommit + " found", "judged b.test.ts,a.test.ts,b.test.ts"}
			if !slices.Equal(seen, want) {
				test.Errorf("the step saw %v, want %v", seen, want)
			}
		})
	}
}
