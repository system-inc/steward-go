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

// The tests here hold a Cut run to libraries/nexus/source/steward/contract/Commands.md, A cut judges the commit a
// release is cut from: a runner names that commit as STEWARD_BASE with no candidate, so Begin names Cut, the tree
// judged is the base, and a steward built from it is built from the base. A candidate beside it is refused before any
// step, a measurement runs and never holds back the verdict, and a step the project doesn't run on a cut ends Skipped
// with its reason, a run of only such steps refused. That a Cut writes no Landing is held beside the other events in
// run_test.go's TestLanding, and that the FirstParent step isn't there in first_parent_test.go.

// notOnACut is why a step the project doesn't run on a cut skips itself, the reason its StepEnded holds.
const notOnACut = "a cut runs only the build and the tests"

// cutRun is what one run of a Cut test left: its exit, its Begin, its report in a word or two an object, the reason
// each skipped step and the End gave, and standard error.
type cutRun struct {
	exit    int
	begin   report.Begin
	objects []string
	reasons []string
	stderr  string
}

// runCut runs verify of a project holding steps, in the checkout at root with the variables given, and reads its
// report.
func runCut(test *testing.T, root string, variables map[string]string, steps ...Step) cutRun {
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
	ran := cutRun{exit: exit, stderr: standardError.String()}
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
		case report.Landing:
			ran.objects = append(ran.objects, "Landing")
		case report.End:
			ran.objects = append(ran.objects, "End "+string(typed.Outcome))
			if typed.Reason != nil {
				ran.reasons = append(ran.reasons, "End: "+*typed.Reason)
			}
		}
	}
	return ran
}

// cutOf is the variables a runner hands a cut of base, beside any others given in pairs.
func cutOf(base string, others ...string) map[string]string {
	variables := map[string]string{VariableEvent: string(report.RunEventCut), VariableBase: base}
	for index := 0; index+1 < len(others); index += 2 {
		variables[others[index]] = others[index+1]
	}
	return variables
}

func passes(*Context) error { return nil }

// skipsOnACut is a step the project runs on every event but a cut, where it skips itself, saying why. It reads the run
// event from the inputs its Context holds.
func skipsOnACut(stepContext *Context) error {
	if stepContext.Inputs.Event == report.RunEventCut {
		return Skip(notOnACut)
	}
	return nil
}

func expectCut(test *testing.T, ran cutRun, exit int, objects ...string) {
	test.Helper()
	if ran.exit != exit {
		test.Errorf("the cut exited %d, want %d:\n%s", ran.exit, exit, ran.stderr)
	}
	if !slices.Equal(ran.objects, objects) {
		test.Errorf("the report holds\n  %s\nwant\n  %s\nstandard error:\n%s", strings.Join(ran.objects, "\n  "),
			strings.Join(objects, "\n  "), ran.stderr)
	}
}

// TestACutJudgesTheBase passes a cut whose checkout holds the base: Begin names Cut, and the base as the commit judged,
// the base, and the commit the steward was built from, whether the runner built it from the base or from the commit
// itself, which is the base. A step's candidate is the base, its trees the checkout's. There is no FirstParent, since
// there is no merge to hold, and its Measure step runs, as on every verify but a Fill's.
func TestACutJudgesTheBase(test *testing.T) {
	test.Parallel()
	for _, given := range []struct {
		name      string
		variables map[string]string
	}{
		{name: "built from the base", variables: cutOf(baseCommit, VariableBuiltFrom, string(BuiltFromBase))},
		{name: "built from the commit itself", variables: cutOf(baseCommit)},
	} {
		test.Run(given.name, func(test *testing.T) {
			test.Parallel()
			root, _ := writeCheckout(test, baseCommit)
			seen := []string{}
			judges := func(stepContext *Context) error {
				candidate, found := stepContext.Candidate()
				seen = append(seen, "candidate "+candidate+" "+map[bool]string{true: "found", false: "missing"}[found])
				tree, failure := stepContext.CandidateTree()
				if failure != nil {
					return failure
				}
				isCheckout := map[bool]string{true: "yes", false: "no"}[tree.Name() == root]
				seen = append(seen, "tree is the checkout "+isCheckout)
				return tree.Close()
			}
			ran := runCut(test, root, given.variables,
				Step{Name: "Tests", Phase: report.PhaseTest, Run: judges},
				Step{Name: "Speed", Phase: report.PhaseMeasure, Run: passes},
			)
			expectCut(test, ran, 0,
				"Started Tests", "Ended Tests Passed", "Started Speed", "Ended Speed Passed", "End Passed")
			begin := ran.begin
			if begin.Event == nil || *begin.Event != report.RunEventCut {
				test.Errorf("Begin names the event %v, want Cut", begin.Event)
			}
			if begin.Commit == nil || *begin.Commit != baseCommit || begin.Base == nil || *begin.Base != baseCommit ||
				begin.BuiltFrom == nil || *begin.BuiltFrom != baseCommit {
				test.Errorf("Begin names the commit %v, the base %v and the build %v, want %s for each",
					begin.Commit, begin.Base, begin.BuiltFrom, baseCommit)
			}
			want := []string{"candidate " + baseCommit + " found", "tree is the checkout yes"}
			if !slices.Equal(seen, want) {
				test.Errorf("the step saw %v, want %v", seen, want)
			}
		})
	}
}

// TestACutWithACandidateIsRefused refuses a cut that names a candidate before any step, exit 2: a cut judges one
// commit, the base, so a candidate names a second. Begin names no event, as for any input that doesn't read.
func TestACutWithACandidateIsRefused(test *testing.T) {
	test.Parallel()
	root, _ := writeCheckout(test, baseCommit)
	ranSteps := false
	ran := runCut(test, root, cutOf(baseCommit, VariableCandidate, exampleBaseB),
		Step{Name: "Tests", Phase: report.PhaseTest, Run: func(*Context) error {
			ranSteps = true
			return nil
		}},
	)
	expectCut(test, ran, 2, "End Refused")
	if ranSteps {
		test.Error("a step ran on a cut that named a candidate")
	}
	if ran.begin.Event != nil {
		test.Errorf("Begin names the event %v on a refused input, want none", *ran.begin.Event)
	}
	says := "STEWARD_EVENT is Cut and STEWARD_CANDIDATE is set, and a cut judges only the commit STEWARD_BASE names, " +
		"never a candidate"
	if !slices.Contains(ran.reasons, "End: "+says) || !strings.Contains(ran.stderr, says) {
		test.Errorf("the refusal gave %v, want End and standard error to say %q:\n%s", ran.reasons, says, ran.stderr)
	}
}

// TestAnEventOutsideItsSetNamesCut refuses an event outside the set, naming every event, Cut among them.
func TestAnEventOutsideItsSetNamesCut(test *testing.T) {
	test.Parallel()
	ran := runCut(test, test.TempDir(), map[string]string{VariableEvent: "Merge"},
		Step{Name: "Tests", Phase: report.PhaseTest, Run: passes})
	expectCut(test, ran, 2, "End Refused")
	says := `STEWARD_EVENT is "Merge", and an event is Land, Proof, Fill, Cut, Push or Ask`
	if !strings.Contains(ran.stderr, says) {
		test.Errorf("standard error doesn't say %q:\n%s", says, ran.stderr)
	}
}

// TestACutRunsTheStepsItsProjectRunsOnACut skips a step that skips itself on a cut, with its reason, and runs the
// rest; the same project on a Land runs every step, so the step read the event and nothing else skipped it.
func TestACutRunsTheStepsItsProjectRunsOnACut(test *testing.T) {
	test.Parallel()
	steps := []Step{
		{Name: "Compile", Phase: report.PhaseBuild, Run: passes},
		{Name: "Lint", Phase: report.PhaseCheck, Run: skipsOnACut},
		{Name: "Tests", Phase: report.PhaseTest, Run: passes},
	}
	ran := runCut(test, test.TempDir(), cutOf(baseCommit), steps...)
	expectCut(test, ran, 0, "Started Compile", "Ended Compile Passed", "Started Lint", "Ended Lint Skipped",
		"Started Tests", "Ended Tests Passed", "End Passed")
	if want := []string{"Lint: " + notOnACut}; !slices.Equal(ran.reasons, want) {
		test.Errorf("the reasons are %v, want %v", ran.reasons, want)
	}
	landed := runCut(test, test.TempDir(), map[string]string{VariableEvent: string(report.RunEventLand)}, steps...)
	expectCut(test, landed, 0, "Started Compile", "Ended Compile Passed", "Started Lint", "Ended Lint Passed",
		"Started Tests", "Ended Tests Passed", "End Passed")
}

// TestACutWhoseEveryStepSkippedIsRefused refuses a cut whose every step skipped itself, exit 2: it judged nothing, so
// it never reads green.
func TestACutWhoseEveryStepSkippedIsRefused(test *testing.T) {
	test.Parallel()
	ran := runCut(test, test.TempDir(), cutOf(baseCommit),
		Step{Name: "Lint", Phase: report.PhaseCheck, Run: skipsOnACut},
		Step{Name: "Tests", Phase: report.PhaseTest, Run: skipsOnACut},
	)
	expectCut(test, ran, 2, "Started Lint", "Ended Lint Skipped", "Started Tests", "Ended Tests Skipped", "End Refused")
	if !slices.ContainsFunc(ran.reasons, func(reason string) bool {
		return strings.HasPrefix(reason, "End: ") && strings.Contains(reason, "the run judged nothing")
	}) {
		test.Errorf("the reasons are %v, want End to say the run judged nothing", ran.reasons)
	}
}

// TestACutWhoseMeasurementFailsPasses passes a cut whose measurement failed: on a verify a measurement is awareness
// and never a gate, so it is a MeasurementFailed Finding and a Skipped step, and the cut ends Passed.
func TestACutWhoseMeasurementFailsPasses(test *testing.T) {
	test.Parallel()
	ran := runCut(test, test.TempDir(), cutOf(baseCommit),
		Step{Name: "Tests", Phase: report.PhaseTest, Run: passes},
		Step{Name: "Speed", Phase: report.PhaseMeasure, Run: func(*Context) error {
			return errors.New("the benchmark harness exited 2")
		}},
	)
	expectCut(test, ran, 0, "Started Tests", "Ended Tests Passed",
		"Started Speed", "Finding Speed "+ruleMeasurementFailed, "Ended Speed Skipped", "End Passed")
	if want := []string{"Speed: measurement failed: the benchmark harness exited 2"}; !slices.Equal(ran.reasons, want) {
		test.Errorf("the reasons are %v, want %v", ran.reasons, want)
	}
}
