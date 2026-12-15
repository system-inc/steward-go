package steward_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// explainedProject holds verify and measure, and declares a toolchain, an input, a metric and an event.
func explainedProject() steward.Project {
	return steward.Project{
		Name:       "example",
		Toolchains: map[string]string{"go": "1.27.4"},
		Inputs:     []string{"EXAMPLE_ROOT"},
		Metrics:    []report.DeclaredMetric{{Name: "build", Unit: "s", Better: report.BetterLower}},
		Events:     []report.DeclaredEvent{{Name: "BlockBuilt", Fields: []report.DeclaredField{{Name: "block", Type: report.FieldString}}}},
		Verify: &steward.Command{Steps: []steward.Step{
			step(&journal{}, "Tests", report.PhaseTest, nil),
			described(step(&journal{}, "Compile", report.PhaseBuild, nil), "builds every package"),
			step(&journal{}, "Reader", report.PhaseTest, func(stepContext *steward.Context) error {
				if failure := stepContext.Failure(report.Failure{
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
		Measure: &steward.Command{Steps: []steward.Step{step(&journal{}, "Speed", report.PhaseMeasure, nil)}},
	}
}

// described is a step with its description.
func described(step steward.Step, description string) steward.Step {
	step.Description = description
	return step
}

// firstParentDeclared is the library's FirstParent as a declaration names it in every command that runs steps.
var firstParentDeclared = report.DeclaredStep{
	Name:        steward.FirstParentStepName,
	Phase:       report.PhasePreflight,
	Description: new("the library's own step, run on Integrate or Preview with STEWARD_BASE_COMMIT set and on no other run: the change's first parent is that base"),
}

// TestHelpSaysTheSteps lists a command's steps in the order they run under --help, each with its description, as
// explain says them, the library's FirstParent among them.
func TestHelpSaysTheSteps(t *testing.T) {
	t.Parallel()
	result := runCommand(t, explainedProject(), setup{arguments: []string{"verify", "--help"}})
	expectExit(t, result, 0)
	for _, words := range []string{"Steps, in order:\n  Preflight  FirstParent  the library's own step, run on Integrate or Preview with STEWARD_BASE_COMMIT set and on no other run: the change's first parent is that base\n" +
		"  Build      Compile      builds every package\n  Test       Tests\n  Test       Reader\n"} {
		if !strings.Contains(result.stdout, words) {
			t.Errorf("verify --help doesn't say %q:\n%s", words, result.stdout)
		}
	}
}

// TestHelpSaysStepOnVerifyAlone says --step under verify's --help, given a step's name, and under no other
// command's, since verify alone takes it.
func TestHelpSaysStepOnVerifyAlone(t *testing.T) {
	t.Parallel()
	verified := runCommand(t, explainedProject(), setup{arguments: []string{"verify", "--help"}})
	expectExit(t, verified, 0)
	if !strings.Contains(verified.stdout, "  --step <name>               run only the step named, given once a step; every other is Skipped, not asked\n") {
		t.Errorf("verify --help doesn't say --step:\n%s", verified.stdout)
	}
	measured := runCommand(t, explainedProject(), setup{arguments: []string{"measure", "--help"}})
	expectExit(t, measured, 0)
	if strings.Contains(measured.stdout, "--step") {
		t.Errorf("measure --help says --step:\n%s", measured.stdout)
	}
}

// TestExplainDeclaration writes Begin, the project's Declaration and End, and says the declaration in
// plain words, its steps in the order they run.
func TestExplainDeclaration(t *testing.T) {
	t.Parallel()
	result := runCommand(t, explainedProject(), setup{arguments: []string{"explain"}})
	expectExit(t, result, 0)
	read := readLog(t, result)
	expectReport(t, read, "Begin Explain", "Declaration", "End Passed")
	declaration := read.Objects[1].Object.(report.Declaration)
	wantCommands := []report.DeclaredCommand{
		{Command: report.CommandVerify, Steps: []report.DeclaredStep{
			firstParentDeclared,
			{Name: "Compile", Phase: report.PhaseBuild, Description: new("builds every package")},
			{Name: "Tests", Phase: report.PhaseTest},
			{Name: "Reader", Phase: report.PhaseTest},
		}},
		{Command: report.CommandMeasure, Steps: []report.DeclaredStep{firstParentDeclared, {Name: "Speed", Phase: report.PhaseMeasure}}},
	}
	if !reflect.DeepEqual(declaration.Commands, wantCommands) {
		t.Errorf("declared commands %+v", declaration.Commands)
	}
	wantInputs := []string{"STEWARD_RUN_REASON", "STEWARD_CHANGE_COMMIT", "STEWARD_BASE_COMMIT", "STEWARD_GIT_REPOSITORY", "STEWARD_TASK",
		"STEWARD_PREVIOUS_BASELINE", "STEWARD_CACHE_DIRECTORY", "STEWARD_ARTIFACTS_DIRECTORY", "STEWARD_REPLAY", "STEWARD_BUILT_FROM",
		"CGO_ENABLED", "GO111MODULE", "GOAMD64", "GOARCH", "GOARM64", "GOEXPERIMENT", "GOFLAGS", "GOOS", "GOTOOLCHAIN", "GOWORK", "EXAMPLE_ROOT"}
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

// TestExplainBuiltFromBase declares builtFrom Base for a project whose steward must be built from the base and says
// so in words, and is never refused for its build: explain judges nothing and is how a runner learns the project
// needs a base build. A project that needs no particular build declares none.
func TestExplainBuiltFromBase(t *testing.T) {
	t.Parallel()
	builds := []struct {
		name      string
		variables map[string]string
	}{
		{name: "Unset"},
		{name: "Candidate", variables: map[string]string{"STEWARD_BUILT_FROM": "Candidate"}},
		{name: "Base", variables: map[string]string{"STEWARD_BUILT_FROM": "Base", "STEWARD_BASE_COMMIT": exampleBase}},
	}
	for _, build := range builds {
		for _, needsBase := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/%t", build.name, needsBase), func(t *testing.T) {
				t.Parallel()
				project := explainedProject()
				project.BuiltFromBase = needsBase
				result := runCommand(t, project, setup{arguments: []string{"explain"}, variables: build.variables})
				expectExit(t, result, 0)
				read := readLog(t, result)
				expectReport(t, read, "Begin Explain", "Declaration", "End Passed")
				declaration := read.Objects[1].Object.(report.Declaration)
				says := strings.Contains(result.stdout, "Its steward must be built from the base, so a change can't exempt itself.\n")
				if declaration.BuiltFromBase != needsBase || says != needsBase {
					t.Errorf("declares built from the base %t and says it %t, want %t:\n%s", declaration.BuiltFromBase, says, needsBase, result.stdout)
				}
			})
		}
	}
}

// TestExplainReadsAReport says a report in plain words, from a file or from a log: what ran, what failed
// and why with the command that reruns it, and what wasn't judged.
func TestExplainReadsAReport(t *testing.T) {
	t.Parallel()
	for _, form := range []string{"File", "Log"} {
		t.Run(form, func(t *testing.T) {
			t.Parallel()
			directory := t.TempDir()
			arguments := []string{"verify", "--report", "run.jsonl"}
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
			expectReport(t, readLog(t, explained), "Begin Explain", "Declaration", "End Passed")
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
		step(&journal{}, "Build", report.PhaseBuild, nil),
		step(&journal{}, "Assemble", report.PhasePackage, func(*steward.Context) error {
			return steward.Skip("this run's stage is build")
		}),
	)
	expectExit(t, runCommand(t, project, setup{arguments: []string{"verify", "--report", "run.jsonl"}, directory: directory}), 0)
	explained := runCommand(t, project, setup{arguments: []string{"explain", "run.jsonl"}, directory: directory})
	expectExit(t, explained, 0)
	if !strings.Contains(explained.stdout, "Assemble (Package): Skipped, not judged: this run's stage is build\n") {
		t.Errorf("explain doesn't say why Assemble was skipped:\n%s", explained.stdout)
	}
}

// TestExplainSaysTheRunReason says the run reason a report's Begin names first, so a preview is never read as an
// integration, and says none for a report whose Begin names none.
func TestExplainSaysTheRunReason(t *testing.T) {
	t.Parallel()
	project := verifyProject(step(&journal{}, "Tests", report.PhaseTest, nil))
	for _, row := range []struct {
		variables map[string]string
		says      string
	}{
		{map[string]string{"STEWARD_RUN_REASON": "Preview"}, "Verify of example on Preview: Passed"},
		{map[string]string{}, "Verify of example: Passed"},
	} {
		directory := t.TempDir()
		expectExit(t, runCommand(t, project, setup{arguments: []string{"verify", "--report", "run.jsonl"}, variables: row.variables, directory: directory}), 0)
		explained := runCommand(t, project, setup{arguments: []string{"explain", "run.jsonl"}, directory: directory})
		expectExit(t, explained, 0)
		if !strings.Contains(explained.stdout, row.says) {
			t.Errorf("explain doesn't say %q:\n%s", row.says, explained.stdout)
		}
	}
}

// TestExplainRefusesAReportThatDoesntRead exits 2 for a report that doesn't read, or can't be read,
// saying why, and its own report says Refused.
func TestExplainRefusesAReportThatDoesntRead(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	cutOff := "steward-report: 1 1/1 eyJ0eXBlIjoiQmVnaW4iLCJmb3JtYXQiOiJTdGV3YXJkUmVwb3J0IiwidmVyc2lvbiI6MSwiY29tbWFuZCI6IlZlcmlmeSIsInByb2plY3QiOiJleGFtcGxlIn0=\n"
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
		{path: "absent.jsonl", says: `The report "absent.jsonl" can't be read`},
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
			expectReport(t, readLog(t, result), "Begin Explain", "Declaration", "End Refused")
		})
	}
}

// TestExplainRefusedStillDeclares keeps an Explain report's Declaration second even when the run is
// refused, as every Explain report must.
func TestExplainRefusedStillDeclares(t *testing.T) {
	t.Parallel()
	result := runCommand(t, explainedProject(), setup{arguments: []string{"explain", "one", "two"}})
	expectExit(t, result, 2)
	expectReport(t, readLog(t, result), "Begin Explain", "Declaration", "End Refused")
}
