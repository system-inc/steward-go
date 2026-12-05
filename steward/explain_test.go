package steward_test

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/system-inc/steward-go/record"
	"github.com/system-inc/steward-go/steward"
)

// explainedProject holds verify and measure, and declares a toolchain, an input, a metric and an event.
func explainedProject() steward.Project {
	return steward.Project{
		Name:       "example",
		Toolchains: map[string]string{"go": "1.27.4"},
		Inputs:     []string{"EXAMPLE_ROOT"},
		Metrics:    []record.DeclaredMetric{{Name: "build", Unit: "s", Better: record.BetterLower}},
		Events:     []record.DeclaredEvent{{Name: "BlockBuilt", Fields: []record.DeclaredField{{Name: "block", Type: record.FieldString}}}},
		Verify: &steward.Command{Steps: []steward.Step{
			step(&journal{}, "Tests", record.PhaseTest, nil),
			described(step(&journal{}, "Compile", record.PhaseBuild, nil), "builds every package"),
			step(&journal{}, "Reader", record.PhaseTest, func(stepContext *steward.Context) error {
				if failure := stepContext.Failure(record.Failure{
					Test:    new("TestReader"),
					File:    new("reader/reader_test.go"),
					Line:    new(uint64(40)),
					Message: "a frame was misread",
					Lines:   []string{"want 3 objects", "got 2"},
					Rerun:   new("go test ./reader -run TestReader"),
				}); failure != nil {
					return failure
				}
				return errors.New("a test failed")
			}),
		}},
		Measure: &steward.Command{Steps: []steward.Step{step(&journal{}, "Speed", record.PhaseMeasure, nil)}},
	}
}

// described is a step with its description.
func described(step steward.Step, description string) steward.Step {
	step.Description = description
	return step
}

// firstParentDeclared is the library's FirstParent as a declaration names it in every command that runs steps.
var firstParentDeclared = record.DeclaredStep{
	Name:        steward.FirstParentStepName,
	Phase:       record.PhasePreflight,
	Description: new("the library's own step, run on Land with STEWARD_BASE set and on no other run: the candidate's first parent is that base"),
}

// TestHelpSaysTheSteps lists a command's steps in the order they run under --help, each with its description, as
// explain says them, the library's FirstParent among them.
func TestHelpSaysTheSteps(t *testing.T) {
	t.Parallel()
	result := runCommand(t, explainedProject(), setup{arguments: []string{"verify", "--help"}})
	expectExit(t, result, 0)
	for _, words := range []string{"Steps, in order:\n  Preflight  FirstParent  the library's own step, run on Land with STEWARD_BASE set and on no other run: the candidate's first parent is that base\n" +
		"  Build      Compile      builds every package\n  Test       Tests\n  Test       Reader\n"} {
		if !strings.Contains(result.stdout, words) {
			t.Errorf("verify --help doesn't say %q:\n%s", words, result.stdout)
		}
	}
}

// TestExplainDeclaration writes Begin, the project's Declaration and End, and says the declaration in
// plain words, its steps in the order they run.
func TestExplainDeclaration(t *testing.T) {
	t.Parallel()
	result := runCommand(t, explainedProject(), setup{arguments: []string{"explain"}})
	expectExit(t, result, 0)
	read := readLog(t, result)
	expectRecord(t, read, "Begin Explain", "Declaration", "End Passed")
	declaration := read.Objects[1].Object.(record.Declaration)
	wantCommands := []record.DeclaredCommand{
		{Command: record.CommandVerify, Steps: []record.DeclaredStep{
			firstParentDeclared,
			{Name: "Compile", Phase: record.PhaseBuild, Description: new("builds every package")},
			{Name: "Tests", Phase: record.PhaseTest},
			{Name: "Reader", Phase: record.PhaseTest},
		}},
		{Command: record.CommandMeasure, Steps: []record.DeclaredStep{firstParentDeclared, {Name: "Speed", Phase: record.PhaseMeasure}}},
	}
	if !reflect.DeepEqual(declaration.Commands, wantCommands) {
		t.Errorf("declared commands %+v", declaration.Commands)
	}
	wantInputs := []string{"STEWARD_EVENT", "STEWARD_CANDIDATE", "STEWARD_BASE", "STEWARD_HISTORY", "STEWARD_TASK", "STEWARD_BASELINE", "STEWARD_CACHE", "STEWARD_REPLAY", "EXAMPLE_ROOT"}
	if !reflect.DeepEqual(declaration.Inputs, wantInputs) || declaration.Toolchains["go"] != "1.27.4" ||
		len(declaration.Metrics) != 1 || len(declaration.Events) != 1 {
		t.Errorf("declared %+v", declaration)
	}
	for _, words := range []string{"example holds verify, measure, explain.", "verify runs, in order:", "Preflight  FirstParent  the library's own step", "Build      Compile      builds every package\n", "Test       Tests\n", "go 1.27.4", "EXAMPLE_ROOT", "build, in s, lower is better", "BlockBuilt: block String"} {
		if !strings.Contains(result.stdout, words) {
			t.Errorf("explain doesn't say %q:\n%s", words, result.stdout)
		}
	}
}

// TestExplainReadsARecord says a record in plain words, from a file or from a log: what ran, what failed
// and why with the command that reruns it, and what wasn't judged.
func TestExplainReadsARecord(t *testing.T) {
	t.Parallel()
	for _, form := range []string{"File", "Log"} {
		t.Run(form, func(t *testing.T) {
			t.Parallel()
			directory := t.TempDir()
			arguments := []string{"verify", "--record", "run.jsonl"}
			if form == "Log" {
				arguments = []string{"verify"}
			}
			failed := runCommand(t, explainedProject(), setup{arguments: arguments, directory: directory})
			expectExit(t, failed, 1)
			if form == "Log" {
				// A runner's log holds the steward's other lines among the frames.
				if failure := os.WriteFile(filepath.Join(directory, "run.log"), []byte("runner: starting\n"+failed.stdout), 0o644); failure != nil {
					t.Fatal(failure)
				}
			}
			path := map[string]string{"File": "run.jsonl", "Log": "run.log"}[form]

			explained := runCommand(t, explainedProject(), setup{arguments: []string{"explain", path}, directory: directory})
			expectExit(t, explained, 0)
			expectRecord(t, readLog(t, explained), "Begin Explain", "Declaration", "End Passed")
			for _, words := range []string{
				"Verify of example: Failed",
				"Compile (Build): Passed",
				"Reader (Test): Failed",
				"a frame was misread",
				"test TestReader",
				"at reader/reader_test.go:40",
				"| got 2",
				"rerun it alone: go test ./reader -run TestReader",
			} {
				if !strings.Contains(explained.stdout, words) {
					t.Errorf("explain doesn't say %q:\n%s", words, explained.stdout)
				}
			}
		})
	}
}

// TestExplainSaysWhyAStepWasSkipped says a skipped step's reason beside it, when the step gave one.
func TestExplainSaysWhyAStepWasSkipped(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	project := verifyProject(
		step(&journal{}, "Build", record.PhaseBuild, nil),
		step(&journal{}, "Assemble", record.PhasePackage, func(*steward.Context) error {
			return steward.Skip("this run's stage is build")
		}),
	)
	expectExit(t, runCommand(t, project, setup{arguments: []string{"verify", "--record", "run.jsonl"}, directory: directory}), 0)
	explained := runCommand(t, project, setup{arguments: []string{"explain", "run.jsonl"}, directory: directory})
	expectExit(t, explained, 0)
	if !strings.Contains(explained.stdout, "Assemble (Package): Skipped, not judged: this run's stage is build\n") {
		t.Errorf("explain doesn't say why Assemble was skipped:\n%s", explained.stdout)
	}
}

// TestExplainRefusesARecordThatDoesntRead exits 2 for a record that doesn't read, or can't be read,
// saying why, and its own record says Refused.
func TestExplainRefusesARecordThatDoesntRead(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	cutOff := "steward-record: 1 1/1 eyJ0eXBlIjoiQmVnaW4iLCJmb3JtYXQiOiJTdGV3YXJkUmVjb3JkIiwidmVyc2lvbiI6MSwidmVyYiI6IlZlcmlmeSIsInByb2plY3QiOiJleGFtcGxlIn0=\n"
	files := map[string]string{
		"cut.log":      cutOff,
		"garbage.json": "{\"type\":\"Begin\"}\n",
	}
	for name, text := range files {
		if failure := os.WriteFile(filepath.Join(directory, name), []byte(text), 0o644); failure != nil {
			t.Fatal(failure)
		}
	}
	cases := []struct {
		path string
		says string
	}{
		{path: "cut.log", says: "EndLineMissing"},
		{path: "garbage.json", says: "FieldMissing, object 1, field format"},
		{path: "absent.jsonl", says: `The record "absent.jsonl" can't be read`},
	}
	for _, refused := range cases {
		t.Run(refused.path, func(t *testing.T) {
			t.Parallel()
			result := runCommand(t, explainedProject(), setup{arguments: []string{"explain", refused.path}, directory: directory})
			expectExit(t, result, 2)
			if !strings.Contains(result.stdout, refused.says) {
				t.Errorf("explain doesn't say %q:\n%s", refused.says, result.stdout)
			}
			if strings.Contains(result.stdout, directory) {
				t.Errorf("explain printed the machine's own path:\n%s", result.stdout)
			}
			expectRecord(t, readLog(t, result), "Begin Explain", "Declaration", "End Refused")
		})
	}
}

// TestExplainRefusedStillDeclares keeps an Explain record's Declaration second even when the run is
// refused, as every Explain record must.
func TestExplainRefusedStillDeclares(t *testing.T) {
	t.Parallel()
	result := runCommand(t, explainedProject(), setup{arguments: []string{"explain", "one", "two"}})
	expectExit(t, result, 2)
	expectRecord(t, readLog(t, result), "Begin Explain", "Declaration", "End Refused")
}
