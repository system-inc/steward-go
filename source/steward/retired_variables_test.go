package steward

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/system-inc/steward-go/source/report"
)

// inputCasesFile is the file every steward reads to refuse the retired input names the same way, whatever its
// language (libraries/nexus/source/steward/contract/Commands.md, Inputs). It is nexus's, which this repository pins as a
// submodule.
const inputCasesFile = "../../libraries/nexus/source/steward/commands/tests/InputCases.json"

// inputCases are the file's cases, every member it holds, read with every member refused that this type doesn't name,
// so a member added to the file fails here until a test reads it.
type inputCases struct {
	// RetiredVariables are each retired name and the name that holds it now, nil for one nothing replaces.
	RetiredVariables []struct {
		Variable    string  `json:"variable"`
		Replacement *string `json:"replacement"`
	} `json:"retiredVariables"`
	// RetiredRefusals are the refusals of a retired name set.
	RetiredRefusals []inputRefusal `json:"retiredRefusals"`
	// InputRefusals are the refusals of an input that is no retired name but holds what the contract refuses, as a
	// verdict store inside the tree.
	InputRefusals []inputRefusal `json:"inputRefusals"`
}

// inputRefusal is a steward started with the arguments and variables given, and what it answers: its exit, whether it
// writes a report, and the words its refusal says, on standard error and, where it writes a report, in its End's reason.
type inputRefusal struct {
	Name        string            `json:"name"`
	Description string            `json:"description"`
	Arguments   []string          `json:"arguments"`
	Variables   map[string]string `json:"variables"`
	Exit        int               `json:"exit"`
	Report      bool              `json:"report"`
	Says        []string          `json:"says"`
}

// readInputCases reads the file whole, refusing a member inputCases doesn't name, and fails the test on a list the file
// holds empty, since a list read as empty would hold nothing.
func readInputCases(test *testing.T) inputCases {
	test.Helper()
	text, failure := os.ReadFile(filepath.FromSlash(inputCasesFile))
	if failure != nil {
		test.Fatalf("reading %s: %v", inputCasesFile, failure)
	}
	decoder := json.NewDecoder(bytes.NewReader(text))
	decoder.DisallowUnknownFields()
	var cases inputCases
	if failure := decoder.Decode(&cases); failure != nil {
		test.Fatalf("reading %s: %v", inputCasesFile, failure)
	}
	if len(cases.RetiredVariables) == 0 || len(cases.RetiredRefusals) == 0 || len(cases.InputRefusals) == 0 {
		test.Fatalf("%s holds no retired names, no retired refusals or no input refusals", inputCasesFile)
	}
	return cases
}

// TestTheRetiredNamesAreTheInputCases names each retired variable and what holds it now as the file does, in its order.
func TestTheRetiredNamesAreTheInputCases(test *testing.T) {
	test.Parallel()
	cases := readInputCases(test)
	var want []string
	for _, entry := range cases.RetiredVariables {
		replacement := "nothing"
		if entry.Replacement != nil {
			replacement = *entry.Replacement
		}
		want = append(want, entry.Variable+" for "+replacement)
	}
	var got []string
	for _, name := range retiredVariables {
		replacement, renamed := retiredVariableSuccessors[name]
		if !renamed {
			replacement = "nothing"
		}
		got = append(got, name+" for "+replacement)
	}
	if !slices.Equal(got, want) {
		test.Errorf("the retired names are %v, want %v", got, want)
	}
}

// TestTheInputCasesRefusals refuses a steward started with a retired name set, or an input the contract refuses,
// before anything runs, whatever it was asked, as each of the file's refusals says: its exit, whether it writes a report, and the words it says, on standard
// error and in its End's reason. A report of a refusal names no run reason and holds no step. The steward under test
// holds verify, measure and release, each one step that passes, and one generator, which writes schema.txt; it holds no
// command of its own, so develop is a command it doesn't hold, refused for the retired name before it is refused for
// that. The tree holds schema.txt as the generator writes it, so verify's Generated step passes, and no refusal runs
// the generator.
func TestTheInputCasesRefusals(test *testing.T) {
	test.Parallel()
	passes := func(name string, phase report.Phase) *Command {
		return &Command{Steps: []Step{{Name: name, Phase: phase, Run: func(*Context) error { return nil }}}}
	}
	cases := readInputCases(test)
	for _, refusal := range slices.Concat(cases.RetiredRefusals, cases.InputRefusals) {
		test.Run(refusal.Name, func(test *testing.T) {
			test.Parallel()
			var generated atomic.Bool
			project := Project{
				Name:    "example",
				Verify:  passes("Tests", report.PhaseTest),
				Measure: passes("Speed", report.PhaseMeasure),
				Release: passes("Package", report.PhasePackage),
				Generators: []Generator{{Name: "schemas", Description: "schema.txt", Generate: func(*Context) (Generated, error) {
					generated.Store(true)
					return Generated{Files: map[string][]byte{"schema.txt": []byte("schema\n")}}, nil
				}}},
			}
			directory := test.TempDir()
			if failure := os.WriteFile(filepath.Join(directory, "schema.txt"), []byte("schema\n"), 0o644); failure != nil {
				test.Fatal(failure)
			}
			var standardOutput, standardError bytes.Buffer
			exit := Run(project, refusal.Arguments, Environment{
				StandardOutput:   &standardOutput,
				StandardError:    &standardError,
				Variables:        refusal.Variables,
				WorkingDirectory: directory,
				Now:              func() time.Time { return time.Date(2026, time.December, 14, 12, 0, 0, 0, time.UTC) },
			})
			if exit != refusal.Exit {
				test.Fatalf("exited %d, want %d:\n%s", exit, refusal.Exit, standardError.String())
			}
			if refusal.Exit != 0 && generated.Load() {
				test.Error("the generator ran on a refusal")
			}
			for _, word := range refusal.Says {
				if !strings.Contains(standardError.String(), word) {
					test.Errorf("standard error doesn't name %s:\n%s", word, standardError.String())
				}
			}
			if !refusal.Report {
				if strings.Contains(standardOutput.String(), "steward-report") {
					test.Errorf("it wrote a report:\n%s", standardOutput.String())
				}
				return
			}
			read, failure := report.ReadLog(&standardOutput, report.ReadOptions{Exit: &exit})
			if failure != nil || read.Answer != report.AnswerRead {
				test.Fatalf("the report doesn't read: %v %v\n%s", failure, read.Refusal, standardError.String())
			}
			reason := ""
			for _, object := range read.Objects {
				switch object := object.Object.(type) {
				case report.End:
					if object.Reason != nil {
						reason = *object.Reason
					}
				case report.Begin:
					if refusal.Exit != 0 && object.RunReason != nil {
						test.Errorf("Begin names the run reason %s", *object.RunReason)
					}
				case report.StepStarted, report.StepEnded:
					if refusal.Exit != 0 {
						test.Errorf("it ran a step: %s", object)
					}
				}
			}
			for _, word := range refusal.Says {
				if !strings.Contains(reason, word) {
					test.Errorf("End's reason %q doesn't name %s", reason, word)
				}
			}
		})
	}
}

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
			says := given.retired + " is set, a name the contract retired for " + given.successor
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
			says := "STEWARD_BUILT_FROM is set, a name the contract retired with nothing in its place, since every " +
				"steward is the steward of the code it sits in"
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
		"STEWARD_EVENT is set, a name the contract retired for STEWARD_RUN_REASON",
		"STEWARD_CANDIDATE is set, a name the contract retired for STEWARD_CHANGE_COMMIT",
		"STEWARD_BASE is set, a name the contract retired for STEWARD_BASE_COMMIT",
	} {
		if ran.exit != 2 || ran.stepRan || !strings.Contains(ran.reason, says) {
			test.Errorf("exited %d, the step ran %t, End said %q, want 2, no step, and End saying %q", ran.exit, ran.stepRan,
				ran.reason, says)
		}
	}
}
