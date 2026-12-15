package steward_test

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// declaredProject holds verify and measure, and declares a toolchain, an input, a metric and an event.
func declaredProject() steward.Project {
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
// describe says them, the library's FirstParent among them.
func TestHelpSaysTheSteps(t *testing.T) {
	t.Parallel()
	result := runCommand(t, declaredProject(), setup{arguments: []string{"verify", "--help"}})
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
	verified := runCommand(t, declaredProject(), setup{arguments: []string{"verify", "--help"}})
	expectExit(t, verified, 0)
	if !strings.Contains(verified.stdout, "  --step <name>               run only the step named, given once a step; every other is Skipped, not asked\n") {
		t.Errorf("verify --help doesn't say --step:\n%s", verified.stdout)
	}
	measured := runCommand(t, declaredProject(), setup{arguments: []string{"measure", "--help"}})
	expectExit(t, measured, 0)
	if strings.Contains(measured.stdout, "--step") {
		t.Errorf("measure --help says --step:\n%s", measured.stdout)
	}
}

// TestHelpNamesDescribeAndExplain lists describe and explain among the standard commands in the standard's order, and
// says what each takes: describe its flags alone, explain the report it reads.
func TestHelpNamesDescribeAndExplain(t *testing.T) {
	t.Parallel()
	general := runCommand(t, declaredProject(), setup{arguments: []string{"--help"}})
	expectExit(t, general, 0)
	want := "  verify     is this change good?\n" +
		"  measure    how fast is it, on the project's named reference?\n" +
		"  describe   what this project checks and needs\n" +
		"  explain    a report in plain words\n"
	if !strings.Contains(general.stdout, want) {
		t.Errorf("--help doesn't list %q:\n%s", want, general.stdout)
	}
	describing := runCommand(t, declaredProject(), setup{arguments: []string{"describe", "--help"}})
	expectExit(t, describing, 0)
	if !strings.HasPrefix(describing.stdout, "steward describe [flags]\n\nWhat this project checks and needs\n") {
		t.Errorf("describe --help says:\n%s", describing.stdout)
	}
	explaining := runCommand(t, declaredProject(), setup{arguments: []string{"explain", "--help"}})
	expectExit(t, explaining, 0)
	if !strings.HasPrefix(explaining.stdout, "steward explain <report> [flags]\n\nA report in plain words\n") {
		t.Errorf("explain --help says:\n%s", explaining.stdout)
	}
}

// TestDescribeDeclaration writes Begin, the project's Declaration and End, and says the declaration in plain words, its
// steps in the order they run.
func TestDescribeDeclaration(t *testing.T) {
	t.Parallel()
	result := runCommand(t, declaredProject(), setup{arguments: []string{"describe"}})
	expectExit(t, result, 0)
	read := readLog(t, result)
	expectReport(t, read, "Begin Describe", "Declaration", "End Passed")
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
	for _, words := range []string{"example holds verify, measure, describe, explain.", "verify runs, in order:", "Preflight  FirstParent  the library's own step", "Build      Compile      builds every package\n", "Test       Tests\n", "go 1.27.4", "EXAMPLE_ROOT", "build, in s, lower is better", "BlockBuilt: block String"} {
		if !strings.Contains(result.stdout, words) {
			t.Errorf("describe doesn't say %q:\n%s", words, result.stdout)
		}
	}
}

// TestDescribeBuiltFromBase declares builtFrom Base for a project whose steward must be built from the base and says
// so in words, and is never refused for its build: describe judges nothing and is how a runner learns the project
// needs a base build. A project that needs no particular build declares none.
func TestDescribeBuiltFromBase(t *testing.T) {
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
				project := declaredProject()
				project.BuiltFromBase = needsBase
				result := runCommand(t, project, setup{arguments: []string{"describe"}, variables: build.variables})
				expectExit(t, result, 0)
				read := readLog(t, result)
				expectReport(t, read, "Begin Describe", "Declaration", "End Passed")
				declaration := read.Objects[1].Object.(report.Declaration)
				says := strings.Contains(result.stdout, "Its steward must be built from the base, so a change can't exempt itself.\n")
				if declaration.BuiltFromBase != needsBase || says != needsBase {
					t.Errorf("declares built from the base %t and says it %t, want %t:\n%s", declaration.BuiltFromBase, says, needsBase, result.stdout)
				}
			})
		}
	}
}

// TestDescribeRefusedStillDeclares keeps a Describe report's Declaration second even when the run is refused, as every
// Describe report must.
func TestDescribeRefusedStillDeclares(t *testing.T) {
	t.Parallel()
	result := runCommand(t, declaredProject(), setup{arguments: []string{"describe", "one"}})
	expectExit(t, result, 2)
	expectReport(t, readLog(t, result), "Begin Describe", "Declaration", "End Refused")
}
