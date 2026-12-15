package steward

import (
	"bytes"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/system-inc/steward-go/source/report"
)

// retiredRun is what a verify run with variables set left: its exit, End's reason, standard error, and whether its one
// step ran.
type retiredRun struct {
	exit    int
	reason  string
	stderr  string
	stepRan bool
}

// runWithRetired runs verify of a project with one step, with variables set, and reads its report.
func runWithRetired(test *testing.T, variables map[string]string) retiredRun {
	test.Helper()
	var standardOutput, standardError bytes.Buffer
	var stepRan atomic.Bool
	project := Project{Name: "example", Verify: &Command{Steps: []Step{{Name: "Tests", Phase: report.PhaseTest, Run: func(*Context) error {
		stepRan.Store(true)
		return nil
	}}}}}
	start := time.Date(2026, time.December, 14, 12, 0, 0, 0, time.UTC)
	exit := Run(project, []string{"verify", "--report", "Log"}, Environment{
		StandardOutput:   &standardOutput,
		StandardError:    &standardError,
		Variables:        variables,
		WorkingDirectory: test.TempDir(),
		Now:              func() time.Time { return start },
	})
	read, failure := report.ReadLog(&standardOutput, report.ReadOptions{Exit: &exit})
	if failure != nil || read.Answer != report.AnswerRead {
		test.Fatalf("the report doesn't read: %v %v\n%s", failure, read.Refusal, standardError.String())
	}
	ran := retiredRun{exit: exit, stderr: standardError.String(), stepRan: stepRan.Load()}
	for _, object := range read.Objects {
		if end, isEnd := object.Object.(report.End); isEnd && end.Reason != nil {
			ran.reason = *end.Reason
		}
	}
	return ran
}

// TestARetiredVariableIsRefusedByName refuses, exit 2 and before any step, a run whose environment sets a variable the
// steward standard renamed, its End and standard error naming it and the name that took its place, so a runner older
// than the standard is told so rather than having its change commit, base and run reason ignored. Each is set alone,
// with a value its runner would have given it.
func TestARetiredVariableIsRefusedByName(test *testing.T) {
	test.Parallel()
	for _, given := range []struct {
		retired   string
		value     string
		successor string
	}{
		{retired: "STEWARD_EVENT", value: "Land", successor: "STEWARD_RUN_REASON"},
		{retired: "STEWARD_CANDIDATE", value: exampleBaseB, successor: "STEWARD_CHANGE_COMMIT"},
		{retired: "STEWARD_BASE", value: exampleBaseA, successor: "STEWARD_BASE_COMMIT"},
		{retired: "STEWARD_HISTORY", value: ".", successor: "STEWARD_GIT_REPOSITORY"},
		{retired: "STEWARD_BASELINE", value: "", successor: "STEWARD_PREVIOUS_BASELINE"},
		{retired: "STEWARD_CACHE", value: ".", successor: "STEWARD_CACHE_DIRECTORY"},
		{retired: "STEWARD_ARTIFACTS", value: ".", successor: "STEWARD_ARTIFACTS_DIRECTORY"},
	} {
		test.Run(given.retired, func(test *testing.T) {
			test.Parallel()
			ran := runWithRetired(test, map[string]string{given.retired: given.value})
			says := given.retired + " is set, and the steward standard renamed it " + given.successor
			if ran.exit != 2 || ran.stepRan || !strings.Contains(ran.reason, says) || !strings.Contains(ran.stderr, says) {
				test.Errorf("exited %d, the step ran %t, End said %q, want 2, no step, and End and standard error saying %q:\n%s",
					ran.exit, ran.stepRan, ran.reason, says, ran.stderr)
			}
		})
	}
}

// TestARetiredBuildIsRefused refuses, exit 2 and before any step, a run whose runner names the commit the steward was
// built from, which no name took over: the standard builds every steward from the commit it judges, so a runner that
// still builds one from the base and lays the base in the checkout is told so rather than seeing the base judged.
func TestARetiredBuildIsRefused(test *testing.T) {
	test.Parallel()
	for _, value := range []string{"Base", "Candidate"} {
		test.Run(value, func(test *testing.T) {
			test.Parallel()
			ran := runWithRetired(test, map[string]string{"STEWARD_BUILT_FROM": value})
			says := "STEWARD_BUILT_FROM is set, and the steward standard builds every steward from the commit it judges, " +
				"and a runner sets nothing for that"
			if ran.exit != 2 || ran.stepRan || !strings.Contains(ran.reason, says) || !strings.Contains(ran.stderr, says) {
				test.Errorf("exited %d, the step ran %t, End said %q, want 2, no step, and End and standard error saying %q:\n%s",
					ran.exit, ran.stepRan, ran.reason, says, ran.stderr)
			}
		})
	}
}

// TestEveryRetiredVariableSetIsNamed names each retired variable an old runner sets together, in one refusal, and is
// refused beside the new names, which an old runner never sets alone.
func TestEveryRetiredVariableSetIsNamed(test *testing.T) {
	test.Parallel()
	ran := runWithRetired(test, map[string]string{
		"STEWARD_EVENT": "Land", "STEWARD_CANDIDATE": exampleBaseB, "STEWARD_BASE": exampleBaseA,
		VariableRunReason: string(report.RunReasonIntegrate),
	})
	for _, says := range []string{
		"STEWARD_EVENT is set, and the steward standard renamed it STEWARD_RUN_REASON",
		"STEWARD_CANDIDATE is set, and the steward standard renamed it STEWARD_CHANGE_COMMIT",
		"STEWARD_BASE is set, and the steward standard renamed it STEWARD_BASE_COMMIT",
	} {
		if ran.exit != 2 || ran.stepRan || !strings.Contains(ran.reason, says) {
			test.Errorf("exited %d, the step ran %t, End said %q, want 2, no step, and End saying %q", ran.exit, ran.stepRan,
				ran.reason, says)
		}
	}
}
