package steward

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/system-inc/steward-go/source/report"
)

// firstParentRun is what one run of the FirstParent tests left: its exit, its report in a word or two an object,
// its Failures' messages, and the scope each step's end carries, by the step's name.
type firstParentRun struct {
	exit     int
	objects  []string
	failures []string
	scopes   map[string]*string
	stdout   string
	stderr   string
}

// runWithFirstParent runs verify of a project holding a Prepare step, a Preflight step and a Test step, in the
// checkout at root with the variables given, and reads its report.
func runWithFirstParent(t *testing.T, root string, variables map[string]string) firstParentRun {
	t.Helper()
	passing := func(*Context) error { return nil }
	return runStepsWithFirstParent(t, root, variables, []Step{
		{Name: "Tests", Phase: report.PhaseTest, Run: passing},
		{Name: "Format", Phase: report.PhasePreflight, Run: passing},
		{Name: "Toolchain", Phase: report.PhasePrepare, Run: passing},
	})
}

// runStepsWithFirstParent runs verify of a project holding steps, in the checkout at root with the variables given and
// any flags beside, and reads its report.
func runStepsWithFirstParent(t *testing.T, root string, variables map[string]string, steps []Step, flags ...string) firstParentRun {
	t.Helper()
	project := Project{Name: "example", Verify: &Command{Steps: steps}}
	var standardOutput, standardError bytes.Buffer
	var ticks atomic.Int64
	start := time.Date(2026, time.December, 3, 12, 0, 0, 0, time.UTC)
	exit := Run(project, append([]string{"verify", "--report", "Log"}, flags...), Environment{
		StandardOutput:   &standardOutput,
		StandardError:    &standardError,
		Variables:        variables,
		WorkingDirectory: root,
		Now:              func() time.Time { return start.Add(time.Duration(ticks.Add(1)) * time.Millisecond) },
	})
	read, failure := report.ReadLog(strings.NewReader(standardOutput.String()), report.ReadOptions{Exit: &exit})
	if failure != nil || read.Answer != report.AnswerRead {
		t.Fatalf("the report doesn't read: %v %v\n%s", failure, read.Refusal, standardOutput.String())
	}
	ran := firstParentRun{exit: exit, scopes: map[string]*string{}, stdout: standardOutput.String(), stderr: standardError.String()}
	for _, object := range read.Objects {
		switch typed := object.Object.(type) {
		case report.StepStarted:
			ran.objects = append(ran.objects, "Started "+typed.Name)
		case report.StepEnded:
			ran.objects = append(ran.objects, "Ended "+typed.Name+" "+string(typed.Outcome))
			ran.scopes[typed.Name] = typed.Scope
		case report.Failure:
			ran.objects = append(ran.objects, "Failure "+typed.Step)
			ran.failures = append(ran.failures, typed.Message)
		case report.End:
			ran.objects = append(ran.objects, "End "+string(typed.Outcome))
		}
	}
	return ran
}

// writeCheckout is a checkout whose .git holds HEAD at head, when head isn't empty, and an objects directory a test
// writes commits in.
func writeCheckout(t *testing.T, head string) (root string, gitDirectory string) {
	t.Helper()
	root = t.TempDir()
	gitDirectory = filepath.Join(root, ".git")
	if failure := os.MkdirAll(filepath.Join(gitDirectory, "objects"), 0o755); failure != nil {
		t.Fatal(failure)
	}
	if head != "" {
		if failure := os.WriteFile(filepath.Join(gitDirectory, "HEAD"), []byte(head+"\n"), 0o644); failure != nil {
			t.Fatal(failure)
		}
	}
	return root, gitDirectory
}

func expectObjects(t *testing.T, ran firstParentRun, want ...string) {
	t.Helper()
	if strings.Join(ran.objects, "\n") != strings.Join(want, "\n") {
		t.Errorf("the report holds\n  %s\nwant\n  %s\nstandard error:\n%s", strings.Join(ran.objects, "\n  "), strings.Join(want, "\n  "), ran.stderr)
	}
}

// The reports a run with FirstParent leaves, with the project's Prepare step before it, since steps run in phase
// order whoever wrote them, and the project's own Preflight after it.
var (
	firstParentPassed = []string{
		"Started Toolchain", "Ended Toolchain Passed", "Started FirstParent", "Ended FirstParent Passed",
		"Started Format", "Ended Format Passed", "Started Tests", "Ended Tests Passed", "End Passed",
	}
	firstParentFailed = []string{
		"Started Toolchain", "Ended Toolchain Passed", "Started FirstParent", "Failure FirstParent", "Ended FirstParent Failed",
		"Ended Format Skipped", "Ended Tests Skipped", "End Failed",
	}
	firstParentRefused = []string{
		"Started Toolchain", "Ended Toolchain Passed", "Started FirstParent", "Ended FirstParent Skipped",
		"Ended Format Skipped", "Ended Tests Skipped", "End Refused",
	}
	withoutFirstParent = []string{
		"Started Toolchain", "Ended Toolchain Passed", "Started Format", "Ended Format Passed",
		"Started Tests", "Ended Tests Passed", "End Passed",
	}
)

// TestFirstParentPassesOnTheMerge passes a Land whose candidate's first parent is STEWARD_BASE, the candidate named
// by STEWARD_CANDIDATE or read from the checkout's HEAD, its history the checkout's or STEWARD_HISTORY's.
func TestFirstParentPassesOnTheMerge(t *testing.T) {
	t.Parallel()
	merge := commitText("Merge", exampleBaseA, exampleBaseB)
	t.Run("Candidate", func(t *testing.T) {
		t.Parallel()
		root, gitDirectory := writeCheckout(t, "")
		candidate := writeLoose(t, gitDirectory, objectCommit, merge)
		ran := runWithFirstParent(t, root, map[string]string{"STEWARD_EVENT": "Land", "STEWARD_BASE": exampleBaseA, "STEWARD_CANDIDATE": candidate})
		expectObjects(t, ran, firstParentPassed...)
	})
	t.Run("CheckoutsHead", func(t *testing.T) {
		t.Parallel()
		root, gitDirectory := writeCheckout(t, objectName(objectCommit, merge))
		writeLoose(t, gitDirectory, objectCommit, merge)
		ran := runWithFirstParent(t, root, map[string]string{"STEWARD_EVENT": "Land", "STEWARD_BASE": exampleBaseA})
		expectObjects(t, ran, firstParentPassed...)
	})
	t.Run("BareHistory", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		candidate := writeLoose(t, filepath.Join(root, "history"), objectCommit, merge)
		ran := runWithFirstParent(t, root, map[string]string{
			"STEWARD_EVENT": "Land", "STEWARD_BASE": exampleBaseA, "STEWARD_CANDIDATE": candidate, "STEWARD_HISTORY": "history",
		})
		expectObjects(t, ran, firstParentPassed...)
	})
	t.Run("CheckoutAsHistory", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		candidate := writeLoose(t, filepath.Join(root, "history", ".git"), objectCommit, merge)
		ran := runWithFirstParent(t, root, map[string]string{
			"STEWARD_EVENT": "Land", "STEWARD_BASE": exampleBaseA, "STEWARD_CANDIDATE": candidate, "STEWARD_HISTORY": "history",
		})
		expectObjects(t, ran, firstParentPassed...)
	})
}

// TestFirstParentJudgesNoProject refuses a Land whose FirstParent passed and whose own steps all skipped
// themselves, since FirstParent judges where the candidate sits and never the project, so the run judged nothing.
func TestFirstParentJudgesNoProject(t *testing.T) {
	t.Parallel()
	root, gitDirectory := writeCheckout(t, "")
	candidate := writeLoose(t, gitDirectory, objectCommit, commitText("Merge", exampleBaseA, exampleBaseB))
	skipping := func(*Context) error { return Skip("this run's stage is build") }
	ran := runStepsWithFirstParent(t, root, map[string]string{"STEWARD_EVENT": "Land", "STEWARD_BASE": exampleBaseA, "STEWARD_CANDIDATE": candidate}, []Step{
		{Name: "Assemble", Phase: report.PhasePackage, Run: skipping},
		{Name: "Upload", Phase: report.PhasePublish, Run: skipping},
	})
	expectObjects(t, ran,
		"Started FirstParent", "Ended FirstParent Passed", "Started Assemble", "Ended Assemble Skipped",
		"Started Upload", "Ended Upload Skipped", "End Refused",
	)
	if ran.exit != 2 {
		t.Errorf("exit %d, want 2", ran.exit)
	}
}

// TestFirstParentAloneJudgesNothing refuses a verify of named steps that asked FirstParent alone, though it passed,
// since FirstParent judges where the candidate sits and never the project, so the part judged nothing.
func TestFirstParentAloneJudgesNothing(t *testing.T) {
	t.Parallel()
	root, gitDirectory := writeCheckout(t, "")
	candidate := writeLoose(t, gitDirectory, objectCommit, commitText("Merge", exampleBaseA, exampleBaseB))
	passing := func(*Context) error { return nil }
	ran := runStepsWithFirstParent(t, root, map[string]string{"STEWARD_EVENT": "Land", "STEWARD_BASE": exampleBaseA, "STEWARD_CANDIDATE": candidate}, []Step{
		{Name: "Tests", Phase: report.PhaseTest, Run: passing},
	}, "--step", FirstParentStepName)
	expectObjects(t, ran, "Started FirstParent", "Ended FirstParent Passed", "Ended Tests Skipped", "End Refused")
	if ran.exit != 2 {
		t.Errorf("exit %d, want 2", ran.exit)
	}
}

// TestFirstParentFailsACandidateMadeOffTheBase fails a Land whose candidate's first parent isn't STEWARD_BASE, a second
// parent that is the base included, and one whose candidate has no parent, with a Failure naming both commits.
func TestFirstParentFailsACandidateMadeOffTheBase(t *testing.T) {
	t.Parallel()
	for _, given := range []struct {
		name   string
		commit []byte
		saying string
	}{
		{name: "BaseIsTheSecondParent", commit: commitText("Merge", exampleBaseB, exampleBaseA), saying: "has the first parent " + exampleBaseB},
		{name: "NoParent", commit: commitText("The first commit"), saying: "has no parent"},
	} {
		t.Run(given.name, func(t *testing.T) {
			t.Parallel()
			root, gitDirectory := writeCheckout(t, "")
			candidate := writeLoose(t, gitDirectory, objectCommit, given.commit)
			ran := runWithFirstParent(t, root, map[string]string{"STEWARD_EVENT": "Land", "STEWARD_BASE": exampleBaseA, "STEWARD_CANDIDATE": candidate})
			expectObjects(t, ran, firstParentFailed...)
			if ran.exit != 1 || len(ran.failures) != 1 || !strings.Contains(ran.failures[0], given.saying) ||
				!strings.Contains(ran.failures[0], candidate) || !strings.Contains(ran.failures[0], exampleBaseA) {
				t.Errorf("exit %d with Failures %q, want 1 with one naming the candidate %s, the base and saying %q",
					ran.exit, ran.failures, candidate, given.saying)
			}
		})
	}
}

// TestFirstParentRefusesWhatItCantRead refuses a Land whose candidate it can't read, never passing it: a candidate
// the history doesn't hold, a checkout with no git directory, and no candidate with no HEAD to read.
func TestFirstParentRefusesWhatItCantRead(t *testing.T) {
	t.Parallel()
	for _, given := range []struct {
		name      string
		head      string
		withGit   bool
		candidate string
		saying    string
	}{
		{name: "NotInTheHistory", withGit: true, candidate: exampleBaseB, saying: "no loose object and no pack holds it"},
		{name: "NoGitDirectory", candidate: exampleBaseB, saying: "holds no git directory"},
		{name: "NoHead", withGit: true, saying: "HEAD can't be read"},
	} {
		t.Run(given.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			if given.withGit {
				root, _ = writeCheckout(t, given.head)
			}
			variables := map[string]string{"STEWARD_EVENT": "Land", "STEWARD_BASE": exampleBaseA}
			if given.candidate != "" {
				variables["STEWARD_CANDIDATE"] = given.candidate
			}
			ran := runWithFirstParent(t, root, variables)
			expectObjects(t, ran, firstParentRefused...)
			if ran.exit != 2 || !strings.Contains(ran.stderr, given.saying) {
				t.Errorf("exit %d, want 2 saying %q:\n%s", ran.exit, given.saying, ran.stderr)
			}
		})
	}
}

// TestFirstParentRunsOnlyOnLandWithABase runs no FirstParent step on a Land with no base, or on any other event
// with one, though the candidate couldn't be read: there is no merge to hold it to. A Cut judges the base itself and
// names no candidate, so there is no merge, and no HEAD to read.
func TestFirstParentRunsOnlyOnLandWithABase(t *testing.T) {
	t.Parallel()
	for _, variables := range []map[string]string{
		{"STEWARD_EVENT": "Land", "STEWARD_CANDIDATE": exampleBaseB},
		{"STEWARD_EVENT": "Push", "STEWARD_BASE": exampleBaseA, "STEWARD_CANDIDATE": exampleBaseB},
		{"STEWARD_EVENT": "Fill", "STEWARD_BASE": exampleBaseA, "STEWARD_CANDIDATE": exampleBaseB},
		{"STEWARD_EVENT": "Cut", "STEWARD_BASE": exampleBaseA},
		{"STEWARD_BASE": exampleBaseA, "STEWARD_CANDIDATE": exampleBaseB},
	} {
		ran := runWithFirstParent(t, t.TempDir(), variables)
		if ran.exit != 0 {
			t.Errorf("with %v the run exited %d, want 0", variables, ran.exit)
		}
		expectObjects(t, ran, withoutFirstParent...)
	}
}
