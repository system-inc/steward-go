package steward

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/system-inc/steward-go/source/report"
)

// The tests here hold a ReleaseCandidate run to libraries/nexus/source/steward/contract/Commands.md, A ReleaseCandidate
// run judges the commit a release is cut from: a runner names that commit as STEWARD_BASE_COMMIT with no change
// commit, so Begin names ReleaseCandidate, the tree judged is the base, and a steward built from it is built from the
// base. A change commit beside it is refused before any step, a measurement runs and never holds back the verdict, and
// a step the project doesn't run on a release candidate ends Skipped with its reason, a run of only such steps refused.
// That a ReleaseCandidate run writes no Integration is held beside the other run reasons in run_test.go's
// TestIntegration, and that the FirstParent step isn't there in first_parent_test.go.

// notOnAReleaseCandidate is why a step the project doesn't run on a release candidate skips itself, the reason its
// StepEnded holds.
const notOnAReleaseCandidate = "a release candidate runs only the build and the tests"

// releaseCandidateRun is what one run of a ReleaseCandidate test left: its exit, its Begin, its report in a word or two
// an object, the reason each skipped step and the End gave, and standard error.
type releaseCandidateRun struct {
	exit    int
	begin   report.Begin
	objects []string
	reasons []string
	stderr  string
}

// runReleaseCandidate runs verify of a project holding steps, in the checkout at root with the variables given, and
// reads its report.
func runReleaseCandidate(test *testing.T, root string, variables map[string]string, steps ...Step) releaseCandidateRun {
	test.Helper()
	var standardOutput, standardError bytes.Buffer
	start := time.Date(2026, time.December, 7, 12, 0, 0, 0, time.UTC)
	exit := Run(Project{Name: "example", Verify: &Command{Steps: steps}}, []string{"verify", "--report", "Log"},
		Environment{
			StandardOutput:     &standardOutput,
			StandardError:      &standardError,
			Variables:          variables,
			WorkingDirectory:   root,
			Now:                func() time.Time { return start },
			TemporaryDirectory: test.TempDir(),
		})
	read, failure := report.ReadLog(&standardOutput, report.ReadOptions{Exit: &exit})
	if failure != nil || read.Answer != report.AnswerRead {
		test.Fatalf("the report doesn't read: %v %v\n%s", failure, read.Refusal, standardError.String())
	}
	ran := releaseCandidateRun{exit: exit, stderr: standardError.String()}
	for _, object := range read.Objects {
		switch typed := object.Object.(type) {
		case report.Begin:
			ran.begin = typed
		case report.StepStarted:
			ran.objects = append(ran.objects, "Started "+typed.Name)
		case report.StepEnded:
			ran.objects = append(ran.objects, "Ended "+typed.Name+" "+string(typed.Outcome))
			if typed.Reason != nil {
				ran.reasons = append(ran.reasons, typed.Name+": "+*typed.Reason)
			}
		case report.Finding:
			ran.objects = append(ran.objects, "Finding "+typed.Step+" "+typed.Rule)
		case report.Failure:
			ran.objects = append(ran.objects, "Failure "+typed.Step)
		case report.Integration:
			ran.objects = append(ran.objects, "Integration")
		case report.End:
			ran.objects = append(ran.objects, "End "+string(typed.Outcome))
			if typed.Reason != nil {
				ran.reasons = append(ran.reasons, "End: "+*typed.Reason)
			}
		}
	}
	return ran
}

// releaseCandidateOf is the variables a runner hands a ReleaseCandidate run of base, beside any others given in pairs.
func releaseCandidateOf(base string, others ...string) map[string]string {
	variables := map[string]string{VariableRunReason: string(report.RunReasonReleaseCandidate), VariableBaseCommit: base}
	for index := 0; index+1 < len(others); index += 2 {
		variables[others[index]] = others[index+1]
	}
	return variables
}

func passes(*Context) error { return nil }

// skipsOnAReleaseCandidate is a step the project runs on every run reason but ReleaseCandidate, where it skips itself,
// saying why. It reads the run reason from the inputs its Context holds.
func skipsOnAReleaseCandidate(stepContext *Context) error {
	if stepContext.Inputs.RunReason == report.RunReasonReleaseCandidate {
		return Skip(notOnAReleaseCandidate)
	}
	return nil
}

func expectReleaseCandidate(test *testing.T, ran releaseCandidateRun, exit int, objects ...string) {
	test.Helper()
	if ran.exit != exit {
		test.Errorf("the release candidate exited %d, want %d:\n%s", ran.exit, exit, ran.stderr)
	}
	if !slices.Equal(ran.objects, objects) {
		test.Errorf("the report holds\n  %s\nwant\n  %s\nstandard error:\n%s", strings.Join(ran.objects, "\n  "),
			strings.Join(objects, "\n  "), ran.stderr)
	}
}

// TestAReleaseCandidateJudgesTheBase passes a ReleaseCandidate run whose checkout holds the base: Begin names
// ReleaseCandidate, and the base as the commit judged, the base, and the commit the steward was built from, whether the
// runner built it from the base or from the commit itself, which is the base. A step's change commit is the base, its
// trees the checkout's. There is no FirstParent, since
// there is no merge to hold, and its Measure step runs, as on every verify but a Warm run's.
func TestAReleaseCandidateJudgesTheBase(test *testing.T) {
	test.Parallel()
	for _, given := range []struct {
		name      string
		variables map[string]string
	}{
		{name: "built from the base", variables: releaseCandidateOf(baseCommit, VariableBuiltFrom, string(BuiltFromBase))},
		{name: "built from the commit itself", variables: releaseCandidateOf(baseCommit)},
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
				isCheckout := map[bool]string{true: "yes", false: "no"}[tree.Name() == root]
				seen = append(seen, "tree is the checkout "+isCheckout)
				return tree.Close()
			}
			ran := runReleaseCandidate(test, root, given.variables,
				Step{Name: "Tests", Phase: report.PhaseTest, Run: judges},
				Step{Name: "Speed", Phase: report.PhaseMeasure, Run: passes},
			)
			expectReleaseCandidate(test, ran, 0,
				"Started Tests", "Ended Tests Passed", "Started Speed", "Ended Speed Passed", "End Passed")
			begin := ran.begin
			if begin.RunReason == nil || *begin.RunReason != report.RunReasonReleaseCandidate || begin.Event != nil {
				test.Errorf("Begin names the run reason %v and the event %v, want ReleaseCandidate and no event",
					begin.RunReason, begin.Event)
			}
			if begin.Commit == nil || *begin.Commit != baseCommit || begin.Base == nil || *begin.Base != baseCommit ||
				begin.BuiltFrom == nil || *begin.BuiltFrom != baseCommit {
				test.Errorf("Begin names the commit %v, the base %v and the build %v, want %s for each",
					begin.Commit, begin.Base, begin.BuiltFrom, baseCommit)
			}
			want := []string{"change " + baseCommit + " found", "tree is the checkout yes"}
			if !slices.Equal(seen, want) {
				test.Errorf("the step saw %v, want %v", seen, want)
			}
		})
	}
}

// TestAReleaseCandidateWithAChangeCommitIsRefused refuses a ReleaseCandidate run that names a change commit before any
// step, exit 2: a release candidate is judged at one commit, the base, so a change commit names a second. Begin names
// no run reason, as for any input that doesn't read.
func TestAReleaseCandidateWithAChangeCommitIsRefused(test *testing.T) {
	test.Parallel()
	root, _ := writeCheckout(test, baseCommit)
	ranSteps := false
	ran := runReleaseCandidate(test, root, releaseCandidateOf(baseCommit, VariableChangeCommit, exampleBaseB),
		Step{Name: "Tests", Phase: report.PhaseTest, Run: func(*Context) error {
			ranSteps = true
			return nil
		}},
	)
	expectReleaseCandidate(test, ran, 2, "End Refused")
	if ranSteps {
		test.Error("a step ran on a release candidate that named a change commit")
	}
	if ran.begin.RunReason != nil || ran.begin.Event != nil {
		test.Errorf("Begin names the run reason %v and the event %v on a refused input, want neither",
			ran.begin.RunReason, ran.begin.Event)
	}
	says := "STEWARD_RUN_REASON is ReleaseCandidate and STEWARD_CHANGE_COMMIT is set, and a release candidate is " +
		"judged only at the commit STEWARD_BASE_COMMIT names, never a change"
	if !slices.Contains(ran.reasons, "End: "+says) || !strings.Contains(ran.stderr, says) {
		test.Errorf("the refusal gave %v, want End and standard error to say %q:\n%s", ran.reasons, says, ran.stderr)
	}
}

// TestARunReasonOutsideItsSetNamesReleaseCandidate refuses a run reason outside the set, naming every run reason,
// ReleaseCandidate among them.
func TestARunReasonOutsideItsSetNamesReleaseCandidate(test *testing.T) {
	test.Parallel()
	ran := runReleaseCandidate(test, test.TempDir(), map[string]string{VariableRunReason: "Merge"},
		Step{Name: "Tests", Phase: report.PhaseTest, Run: passes})
	expectReleaseCandidate(test, ran, 2, "End Refused")
	says := `STEWARD_RUN_REASON is "Merge", and a run reason is Integrate, Preview, Warm, ReleaseCandidate, ` +
		`Integrated or Local`
	if !strings.Contains(ran.stderr, says) {
		test.Errorf("standard error doesn't say %q:\n%s", says, ran.stderr)
	}
}

// TestAReleaseCandidateRunsTheStepsItsProjectRunsOnIt skips a step that skips itself on a ReleaseCandidate run, with
// its reason, and runs the rest; the same project on an Integrate run runs every step, so the step read the run reason
// and nothing else skipped it.
func TestAReleaseCandidateRunsTheStepsItsProjectRunsOnIt(test *testing.T) {
	test.Parallel()
	steps := []Step{
		{Name: "Compile", Phase: report.PhaseBuild, Run: passes},
		{Name: "Lint", Phase: report.PhaseCheck, Run: skipsOnAReleaseCandidate},
		{Name: "Tests", Phase: report.PhaseTest, Run: passes},
	}
	ran := runReleaseCandidate(test, test.TempDir(), releaseCandidateOf(baseCommit), steps...)
	expectReleaseCandidate(test, ran, 0, "Started Compile", "Ended Compile Passed", "Started Lint", "Ended Lint Skipped",
		"Started Tests", "Ended Tests Passed", "End Passed")
	if want := []string{"Lint: " + notOnAReleaseCandidate}; !slices.Equal(ran.reasons, want) {
		test.Errorf("the reasons are %v, want %v", ran.reasons, want)
	}
	integrated := runReleaseCandidate(test, test.TempDir(), map[string]string{VariableRunReason: string(report.RunReasonIntegrate)}, steps...)
	expectReleaseCandidate(test, integrated, 0, "Started Compile", "Ended Compile Passed", "Started Lint", "Ended Lint Passed",
		"Started Tests", "Ended Tests Passed", "End Passed")
}

// TestAReleaseCandidateWhoseEveryStepSkippedIsRefused refuses a ReleaseCandidate run whose every step skipped itself,
// exit 2: it judged nothing, so it never reads green.
func TestAReleaseCandidateWhoseEveryStepSkippedIsRefused(test *testing.T) {
	test.Parallel()
	ran := runReleaseCandidate(test, test.TempDir(), releaseCandidateOf(baseCommit),
		Step{Name: "Lint", Phase: report.PhaseCheck, Run: skipsOnAReleaseCandidate},
		Step{Name: "Tests", Phase: report.PhaseTest, Run: skipsOnAReleaseCandidate},
	)
	expectReleaseCandidate(test, ran, 2, "Started Lint", "Ended Lint Skipped", "Started Tests", "Ended Tests Skipped", "End Refused")
	if !slices.ContainsFunc(ran.reasons, func(reason string) bool {
		return strings.HasPrefix(reason, "End: ") && strings.Contains(reason, "the run judged nothing")
	}) {
		test.Errorf("the reasons are %v, want End to say the run judged nothing", ran.reasons)
	}
}

// TestAReleaseCandidateWhoseMeasurementFailsPasses passes a ReleaseCandidate run whose measurement failed: on a verify
// a measurement is awareness and never a gate, so it is a MeasurementFailed Finding and a Skipped step, and the run
// ends Passed.
func TestAReleaseCandidateWhoseMeasurementFailsPasses(test *testing.T) {
	test.Parallel()
	ran := runReleaseCandidate(test, test.TempDir(), releaseCandidateOf(baseCommit),
		Step{Name: "Tests", Phase: report.PhaseTest, Run: passes},
		Step{Name: "Speed", Phase: report.PhaseMeasure, Run: func(*Context) error {
			return errors.New("the benchmark harness exited 2")
		}},
	)
	expectReleaseCandidate(test, ran, 0, "Started Tests", "Ended Tests Passed",
		"Started Speed", "Finding Speed "+ruleMeasurementFailed, "Ended Speed Skipped", "End Passed")
	if want := []string{"Speed: measurement failed: the benchmark harness exited 2"}; !slices.Equal(ran.reasons, want) {
		test.Errorf("the reasons are %v, want %v", ran.reasons, want)
	}
}
