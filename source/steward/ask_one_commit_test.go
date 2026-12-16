package steward

import (
	"bytes"
	"slices"
	"testing"
	"time"

	"github.com/system-inc/steward-go/source/report"
)

// TestALocalRunOfOneCommitJudgesTheBase holds a Local run of one commit to
// libraries/nexus/source/steward/contract/Commands.md's STEWARD_RUN_REASON: it names the commit as STEWARD_BASE_COMMIT
// with no STEWARD_CHANGE_COMMIT, so the tree judged is the base itself, the checkout, as on Warm, copied from nowhere.
// The run passes with no FirstParent, since there is no merge to hold, Begin names the base as the commit judged and as
// the base, and the tree a step reads is the checkout's.
func TestALocalRunOfOneCommitJudgesTheBase(test *testing.T) {
	test.Parallel()
	for _, given := range []struct {
		name      string
		variables map[string]string
	}{
		{name: "no run reason named", variables: map[string]string{VariableBaseCommit: baseCommit}},
		{name: "named Local",
			variables: map[string]string{VariableBaseCommit: baseCommit, VariableRunReason: string(report.RunReasonLocal)}},
	} {
		test.Run(given.name, func(test *testing.T) {
			test.Parallel()
			root, _ := writeCheckout(test, baseCommit)
			seen := []string{}
			judges := func(stepContext *Context) error {
				change, found := stepContext.ChangeCommit()
				seen = append(seen, "change "+change+" "+map[bool]string{true: "found", false: "missing"}[found])
				tree, failure := stepContext.ChangeTree()
				if failure != nil {
					return failure
				}
				if tree.Name() != root {
					test.Errorf("ChangeTree opened %s, want the checkout %s", tree.Name(), root)
				}
				return tree.Close()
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
					if begin.Commit == nil || *begin.Commit != baseCommit || begin.Base == nil || *begin.Base != baseCommit {
						test.Errorf("Begin names the commit %v and the base %v, want %s for each", begin.Commit, begin.Base,
							baseCommit)
					}
				}
				if ended, isEnded := object.Object.(report.StepEnded); isEnded {
					steps = append(steps, ended.Name+" "+string(ended.Outcome))
				}
			}
			if want := []string{"Format Passed", "Tests Passed"}; !slices.Equal(steps, want) {
				test.Errorf("the steps ended %v, want %v", steps, want)
			}
			want := []string{"change " + baseCommit + " found"}
			if !slices.Equal(seen, want) {
				test.Errorf("the step saw %v, want %v", seen, want)
			}
		})
	}
}
