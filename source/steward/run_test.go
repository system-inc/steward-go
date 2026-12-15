package steward_test

import (
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// TestGreenRun runs every step, records what each added under its own name, prints a line per step, and
// passes.
func TestGreenRun(t *testing.T) {
	t.Parallel()
	kept := &journal{}
	project := verifyProject(
		step(kept, "Compile", report.PhaseBuild, func(stepContext *steward.Context) error {
			if failure := stepContext.Unit(report.UnitEnded{Name: "reader", Outcome: report.StepPassed, Seconds: 1}); failure != nil {
				return failure
			}
			return stepContext.Count("packages", 3)
		}),
		step(kept, "Tests", report.PhaseTest, func(stepContext *steward.Context) error {
			return stepContext.Finding(report.Finding{File: new("source/reader.go"), Rule: "Unused", Message: "a value is never read"})
		}),
	)
	result := runCommand(t, project, setup{arguments: []string{"verify"}})
	expectExit(t, result, 0)
	read := readLog(t, result)
	expectReport(t, read,
		"Begin Verify",
		"Started Compile", "Unit Compile reader", "Count packages 3", "Ended Compile Passed",
		"Started Tests", "Finding Tests source/reader.go Unused", "Ended Tests Passed",
		"End Passed",
	)
	if read.Outcome != report.OutcomePassed || len(read.Notes) != 0 {
		t.Errorf("outcome %s with notes %v", read.Outcome, read.Notes)
	}
	for _, line := range []string{"Compile Passed 0.5s\n", "Tests Passed 0.5s\n", "verify Passed in "} {
		if !strings.Contains(result.stdout, line) {
			t.Errorf("standard output lacks %q:\n%s", line, result.stdout)
		}
	}
}

// TestFailFast ends the command at its first failed step, writes the step's error as its Failure with the
// project's root taken out, and records every later step Skipped without running it.
func TestFailFast(t *testing.T) {
	t.Parallel()
	kept := &journal{}
	directory := t.TempDir()
	project := verifyProject(
		step(kept, "Format", report.PhasePreflight, nil),
		step(kept, "Compile", report.PhaseBuild, func(*steward.Context) error {
			return fmt.Errorf("%s/source/main.go:3: undefined: reader", directory)
		}),
		step(kept, "Tests", report.PhaseTest, nil),
		step(kept, "Speed", report.PhaseMeasure, nil),
	)
	result := runCommand(t, project, setup{arguments: []string{"verify"}, directory: directory})
	expectExit(t, result, 1)
	expectReport(t, readLog(t, result),
		"Begin Verify",
		"Started Format", "Ended Format Passed",
		"Started Compile", "Failure Compile: source/main.go:3: undefined: reader", "Ended Compile Failed",
		"Ended Tests Skipped",
		"Ended Speed Skipped",
		"End Failed",
	)
	if got := kept.list(); !slices.Equal(got, []string{"Format", "Compile"}) {
		t.Errorf("ran %v; nothing after the failed step may run", got)
	}
	// A terminal keeps the report back, so the reason is said on standard error too.
	if !strings.Contains(result.stderr, "Compile failed: source/main.go:3: undefined: reader") {
		t.Errorf("standard error doesn't say why Compile failed:\n%s", result.stderr)
	}
}

// TestPhaseOrder runs steps in the contract's phase order whatever order they were declared in, keeping
// the declared order within a phase.
func TestPhaseOrder(t *testing.T) {
	t.Parallel()
	kept := &journal{}
	project := verifyProject(
		step(kept, "Tests", report.PhaseTest, nil),
		step(kept, "Vet", report.PhaseCheck, nil),
		step(kept, "Compile", report.PhaseBuild, nil),
		step(kept, "Lint", report.PhaseCheck, nil),
		step(kept, "Format", report.PhasePreflight, nil),
		step(kept, "Toolchain", report.PhasePrepare, nil),
	)
	result := runCommand(t, project, setup{arguments: []string{"verify"}})
	expectExit(t, result, 0)
	want := []string{"Toolchain", "Format", "Compile", "Vet", "Lint", "Tests"}
	if got := kept.list(); !slices.Equal(got, want) {
		t.Errorf("ran %v, want %v", got, want)
	}
}

// TestMeasureLast runs a Measure step after every other step of verify, even declared first.
func TestMeasureLast(t *testing.T) {
	t.Parallel()
	kept := &journal{}
	project := verifyProject(
		step(kept, "Speed", report.PhaseMeasure, nil),
		step(kept, "Tests", report.PhaseTest, nil),
		step(kept, "Compile", report.PhaseBuild, nil),
		step(kept, "Lint", report.PhaseCheck, nil),
	)
	result := runCommand(t, project, setup{arguments: []string{"verify"}})
	expectExit(t, result, 0)
	if got := kept.list(); got[len(got)-1] != "Speed" {
		t.Errorf("ran %v; Speed must be last", got)
	}
}

// refusalProject holds verify, with flags of its own, and release, so each refusal has something to
// refuse; a step notes if it ever runs.
func refusalProject(kept *journal) steward.Project {
	return steward.Project{
		Name:   "example",
		Inputs: []string{"EXAMPLE_ROOT"},
		Verify: &steward.Command{
			Steps: []steward.Step{step(kept, "Tests", report.PhaseTest, nil)},
			Flags: []steward.Flag{
				{Name: "quick", Help: "the quick tier"},
				{Name: "shard", TakesValue: true, Help: "which shard to run"},
			},
		},
		Release: &steward.Command{Steps: []steward.Step{step(kept, "Package", report.PhasePackage, nil)}},
	}
}

// TestRefusals refuses, exit 2 and naming the problem, every argument and input it can't read, before
// any step runs. Where the command and the report's destination are known, the report says Refused.
func TestRefusals(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		arguments []string
		variables map[string]string
		prepare   func(t *testing.T, directory string)
		says      string
		// report is true when the run knows its command and destination, and so writes a report.
		report bool
	}{
		{name: "NoCommand", arguments: []string{}, says: "no command was given"},
		{name: "UnknownCommand", arguments: []string{"deploy"}, says: `"deploy" is no command`},
		{name: "FlagBeforeCommand", arguments: []string{"--report", "Log"}, says: `"--report" is no command`},
		{name: "UnheldCommand", arguments: []string{"measure"}, says: "doesn't hold measure", report: true},
		{name: "UnknownFlag", arguments: []string{"verify", "--fast"}, says: `"--fast"`, report: true},
		{name: "UnknownArgument", arguments: []string{"verify", "everything"}, says: `"everything"`, report: true},
		{name: "FlagWithoutItsValue", arguments: []string{"verify", "--shard"}, says: "--shard needs a value", report: true},
		{name: "SwitchGivenAValue", arguments: []string{"verify", "--quick=yes"}, says: "--quick takes no value", report: true},
		{name: "FlagTwice", arguments: []string{"verify", "--shard", "1", "--shard=2"}, says: "--shard was given twice", report: true},
		{name: "ReportWithoutItsValue", arguments: []string{"verify", "--report"}, says: "--report needs a value", report: true},
		{name: "ReleaseWithoutVersion", arguments: []string{"release"}, says: "release needs --version", report: true},
		{name: "EventOutsideItsSet", arguments: []string{"verify"}, variables: map[string]string{"STEWARD_RUN_REASON": "Merge"}, says: "STEWARD_RUN_REASON", report: true},
		{name: "EventEmpty", arguments: []string{"verify"}, variables: map[string]string{"STEWARD_RUN_REASON": ""}, says: "STEWARD_RUN_REASON", report: true},
		{name: "ChangeNotACommit", arguments: []string{"verify"}, variables: map[string]string{"STEWARD_CHANGE_COMMIT": "HEAD"}, says: "STEWARD_CHANGE_COMMIT", report: true},
		{name: "ChangeInCapitals", arguments: []string{"verify"}, variables: map[string]string{"STEWARD_CHANGE_COMMIT": strings.ToUpper(exampleCommit)}, says: "STEWARD_CHANGE_COMMIT", report: true},
		{name: "BaselineNotBase64", arguments: []string{"verify"}, variables: map[string]string{"STEWARD_PREVIOUS_BASELINE": "not base64!"}, says: "STEWARD_PREVIOUS_BASELINE", report: true},
		{name: "BaselineNotJson", arguments: []string{"verify"}, variables: map[string]string{"STEWARD_PREVIOUS_BASELINE": base64.StdEncoding.EncodeToString([]byte("{nope"))}, says: "STEWARD_PREVIOUS_BASELINE", report: true},
		{name: "BaseNotACommit", arguments: []string{"verify"}, variables: map[string]string{"STEWARD_BASE_COMMIT": "HEAD^"}, says: "STEWARD_BASE_COMMIT", report: true},
		{name: "BaseEmpty", arguments: []string{"verify"}, variables: map[string]string{"STEWARD_BASE_COMMIT": ""}, says: "STEWARD_BASE_COMMIT", report: true},
		{name: "ReplayOutsideItsSet", arguments: []string{"verify"}, variables: map[string]string{"STEWARD_REPLAY": "Sometimes"}, says: "STEWARD_REPLAY", report: true},
		{name: "ReplayEmpty", arguments: []string{"verify"}, variables: map[string]string{"STEWARD_REPLAY": ""}, says: "STEWARD_REPLAY", report: true},
		{name: "CacheMissing", arguments: []string{"verify"}, variables: map[string]string{"STEWARD_CACHE_DIRECTORY": "kept"}, says: "STEWARD_CACHE_DIRECTORY", report: true},
		{name: "ArtifactsMissing", arguments: []string{"verify"},
			variables: map[string]string{"STEWARD_ARTIFACTS_DIRECTORY": "missing"},
			says:      "STEWARD_ARTIFACTS_DIRECTORY names no directory that can be read", report: true},
		{name: "ArtifactsEmpty", arguments: []string{"verify"}, variables: map[string]string{"STEWARD_ARTIFACTS_DIRECTORY": ""},
			says: "STEWARD_ARTIFACTS_DIRECTORY is set but empty", report: true},
		{
			name: "ArtifactsAFile", arguments: []string{"verify"},
			variables: map[string]string{"STEWARD_ARTIFACTS_DIRECTORY": "kept"},
			says:      "STEWARD_ARTIFACTS_DIRECTORY names a file, and it must name a directory", report: true,
			prepare: func(test *testing.T, directory string) {
				if failure := os.WriteFile(filepath.Join(directory, "kept"), []byte("a file"), 0o644); failure != nil {
					test.Fatal(failure)
				}
			},
		},
		{name: "TaskEmpty", arguments: []string{"verify"}, variables: map[string]string{"STEWARD_TASK": ""}, says: "STEWARD_TASK", report: true},
		{name: "StepNotHeld", arguments: []string{"verify", "--step", "Bench"}, says: `--step "Bench" names no step verify holds`, report: true},
		{name: "StepTwice", arguments: []string{"verify", "--step", "Tests", "--step=Tests"}, says: `--step "Tests" was given twice`, report: true},
		{name: "StepWithoutItsValue", arguments: []string{"verify", "--step"}, says: "--step needs a value", report: true},
		{name: "StepEmpty", arguments: []string{"verify", "--step="}, says: "--step was given an empty value", report: true},
		{name: "StepOutsideVerify", arguments: []string{"release", "--version", "1.0.0", "--step", "Package"}, says: `release doesn't take the argument "--step"`, report: true},
		{name: "StepTwiceBesideHelp", arguments: []string{"verify", "--step", "Tests", "--step", "Tests", "--help"}, says: `--step "Tests" was given twice`, report: true},
		{name: "FirstParentStepOffLand", arguments: []string{"verify", "--step", "FirstParent"}, variables: map[string]string{"STEWARD_RUN_REASON": "Integrate"}, says: "--step FirstParent names the library's own step, which runs only on Integrate or Preview with STEWARD_BASE_COMMIT set", report: true},
		{name: "BuiltFromOutsideItsSet", arguments: []string{"verify"}, variables: map[string]string{"STEWARD_BUILT_FROM": "Head"}, says: `STEWARD_BUILT_FROM is "Head", and a build is Candidate or Base`, report: true},
		{name: "BuiltFromEmpty", arguments: []string{"verify"}, variables: map[string]string{"STEWARD_BUILT_FROM": ""}, says: "STEWARD_BUILT_FROM", report: true},
		{name: "BuiltFromBaseWithoutABase", arguments: []string{"verify"}, variables: map[string]string{"STEWARD_BUILT_FROM": "Base", "STEWARD_CHANGE_COMMIT": exampleCommit}, says: "STEWARD_BUILT_FROM is Base and STEWARD_BASE_COMMIT is unset", report: true},
		{
			name: "HistoryAFile", arguments: []string{"verify"}, variables: map[string]string{"STEWARD_GIT_REPOSITORY": "history"}, says: "STEWARD_GIT_REPOSITORY", report: true,
			prepare: func(t *testing.T, directory string) {
				if failure := os.WriteFile(filepath.Join(directory, "history"), []byte("a file"), 0o644); failure != nil {
					t.Fatal(failure)
				}
			},
		},
	}
	for _, refused := range cases {
		t.Run(refused.name, func(t *testing.T) {
			t.Parallel()
			kept := &journal{}
			directory := t.TempDir()
			if refused.prepare != nil {
				refused.prepare(t, directory)
			}
			result := runCommand(t, refusalProject(kept), setup{arguments: refused.arguments, variables: refused.variables, directory: directory})
			expectExit(t, result, 2)
			if !strings.Contains(result.stderr, refused.says) {
				t.Errorf("standard error doesn't say %q:\n%s", refused.says, result.stderr)
			}
			if len(kept.list()) > 0 {
				t.Errorf("ran %v before refusing", kept.list())
			}
			if !refused.report {
				if strings.Contains(result.stdout, "steward-report") {
					t.Errorf("wrote a report with no command or destination to name:\n%s", result.stdout)
				}
				return
			}
			read := readLog(t, result)
			if read.Outcome != report.OutcomeRefused || len(read.Objects) != 2 {
				t.Errorf("report %v, outcome %s; want Begin and End, Refused", describe(read), read.Outcome)
			}
		})
	}
}

// TestProjectRefusedForItsDeclaration refuses a project whose steps or flags a report or a person
// couldn't tell apart, before any step runs.
func TestProjectRefusedForItsDeclaration(t *testing.T) {
	t.Parallel()
	kept := &journal{}
	cases := []struct {
		name    string
		project steward.Project
		says    string
	}{
		{name: "StepNamedTwice", project: verifyProject(step(kept, "Tests", report.PhaseTest, nil), step(kept, "Tests", report.PhaseBuild, nil)), says: `two steps "Tests"`},
		{name: "PhaseUnknown", project: verifyProject(step(kept, "Tests", report.Phase("Lint"), nil)), says: `the phase "Lint"`},
		{name: "StepNamedAsTheLibrarys", project: verifyProject(step(kept, "FirstParent", report.PhasePreflight, nil)), says: "the library's own step's name"},
		{name: "StepWithoutRun", project: verifyProject(steward.Step{Name: "Tests", Phase: report.PhaseTest}), says: "nothing to run"},
		{name: "FlagTakenByEveryCommand", project: steward.Project{Name: "example", Verify: &steward.Command{
			Steps: []steward.Step{step(kept, "Tests", report.PhaseTest, nil)},
			Flags: []steward.Flag{{Name: "report"}},
		}}, says: "--report is taken"},
		{name: "FlagTakenByVerifysStep", project: steward.Project{Name: "example", Verify: &steward.Command{
			Steps: []steward.Step{step(kept, "Tests", report.PhaseTest, nil)},
			Flags: []steward.Flag{{Name: "step", TakesValue: true}},
		}}, says: "--step is taken"},
		{name: "FlagMalformed", project: steward.Project{Name: "example", Verify: &steward.Command{
			Steps: []steward.Step{step(kept, "Tests", report.PhaseTest, nil)},
			Flags: []steward.Flag{{Name: "--Quick"}},
		}}, says: "isn't a flag's name"},
	}
	for _, refused := range cases {
		t.Run(refused.name, func(t *testing.T) {
			t.Parallel()
			result := runCommand(t, refused.project, setup{arguments: []string{"verify"}})
			expectExit(t, result, 2)
			if !strings.Contains(result.stderr, refused.says) {
				t.Errorf("standard error doesn't say %q:\n%s", refused.says, result.stderr)
			}
		})
	}
	if len(kept.list()) > 0 {
		t.Errorf("ran %v", kept.list())
	}
}

// baseBuiltProject holds every command that runs steps, each with one step that notes it ran, and says its steward
// must be built from the base.
func baseBuiltProject(kept *journal) steward.Project {
	return steward.Project{
		Name:          "example",
		BuiltFromBase: true,
		Verify:        &steward.Command{Steps: []steward.Step{step(kept, "Tests", report.PhaseTest, nil)}},
		Measure:       &steward.Command{Steps: []steward.Step{step(kept, "Speed", report.PhaseMeasure, nil)}},
		Release:       &steward.Command{Steps: []steward.Step{step(kept, "Package", report.PhasePackage, nil)}},
		Generate:      &steward.Command{Steps: []steward.Step{step(kept, "Generators", report.PhaseBuild, nil)}},
	}
}

// TestBuiltFromBase refuses, exit 2 and before any step, every command with steps of a project whose steward must be
// built from the base when STEWARD_BUILT_FROM isn't Base, absent or Candidate, its Begin naming the commit judged as
// the build; built from the base, each runs, its Begin naming the base as the build.
func TestBuiltFromBase(t *testing.T) {
	t.Parallel()
	commands := [][]string{{"verify"}, {"measure"}, {"release", "--version", "1.0.0"}, {"generate"}}
	builds := []struct {
		name      string
		variables map[string]string
		exit      int
		builtFrom string
	}{
		{name: "Unset", variables: map[string]string{"STEWARD_BASE_COMMIT": exampleBase, "STEWARD_CHANGE_COMMIT": exampleCommit}, exit: 2, builtFrom: exampleCommit},
		{name: "Candidate", variables: map[string]string{"STEWARD_BUILT_FROM": "Candidate", "STEWARD_BASE_COMMIT": exampleBase, "STEWARD_CHANGE_COMMIT": exampleCommit}, exit: 2, builtFrom: exampleCommit},
		{name: "Base", variables: map[string]string{"STEWARD_BUILT_FROM": "Base", "STEWARD_BASE_COMMIT": exampleBase, "STEWARD_CHANGE_COMMIT": exampleCommit}, exit: 0, builtFrom: exampleBase},
	}
	for _, arguments := range commands {
		for _, build := range builds {
			t.Run(arguments[0]+"/"+build.name, func(t *testing.T) {
				t.Parallel()
				kept := &journal{}
				result := runCommand(t, baseBuiltProject(kept), setup{arguments: arguments, variables: build.variables})
				expectExit(t, result, build.exit)
				read := readLog(t, result)
				begin := read.Objects[0].Object.(report.Begin)
				if describedCommit(begin.Commit) != exampleCommit || describedCommit(begin.Base) != exampleBase || describedCommit(begin.BuiltFrom) != build.builtFrom {
					t.Errorf("Begin names commit %s, base %s, built from %s", describedCommit(begin.Commit), describedCommit(begin.Base), describedCommit(begin.BuiltFrom))
				}
				refused := strings.Contains(result.stderr, "this project's steward must be built from the base, and STEWARD_BUILT_FROM isn't Base")
				if build.exit == 2 && (!refused || len(kept.list()) > 0 || len(read.Objects) != 2) {
					t.Errorf("refused %t, ran %v, report %v; want refused before any step\nstderr:\n%s", refused, kept.list(), describe(read), result.stderr)
				}
				if build.exit == 0 && (refused || len(kept.list()) != 1) {
					t.Errorf("refused %t, ran %v; want the step run\nstderr:\n%s", refused, kept.list(), result.stderr)
				}
			})
		}
	}
}

// TestBuiltFromBaseRefusedAfterTheRest refuses a run for an argument, the project's own declaration or an input
// before it refuses the run for its build, the order every steward of the contract refuses in, so a run refused for
// several things gives the same first reason whichever language its steward is in.
func TestBuiltFromBaseRefusedAfterTheRest(t *testing.T) {
	t.Parallel()
	kept := &journal{}
	malformed := baseBuiltProject(kept)
	malformed.Verify = &steward.Command{Steps: []steward.Step{step(kept, "Tests", report.PhaseTest, nil), step(kept, "Tests", report.PhaseTest, nil)}}
	cases := []struct {
		name      string
		project   steward.Project
		arguments []string
		variables map[string]string
		says      string
	}{
		{name: "Argument", project: baseBuiltProject(kept), arguments: []string{"verify", "--fast"}, says: `"--fast"`},
		{name: "Declaration", project: malformed, arguments: []string{"verify"}, says: `two steps "Tests"`},
		{name: "Input", project: baseBuiltProject(kept), arguments: []string{"verify"}, variables: map[string]string{"STEWARD_REPLAY": "Sometimes"}, says: "STEWARD_REPLAY"},
	}
	for _, refused := range cases {
		t.Run(refused.name, func(t *testing.T) {
			t.Parallel()
			result := runCommand(t, refused.project, setup{arguments: refused.arguments, variables: refused.variables})
			expectExit(t, result, 2)
			if !strings.Contains(result.stderr, refused.says) || strings.Contains(result.stderr, "must be built from the base") {
				t.Errorf("standard error doesn't give %q alone as the reason:\n%s", refused.says, result.stderr)
			}
		})
	}
	if len(kept.list()) > 0 {
		t.Errorf("ran %v", kept.list())
	}
}

// TestNamedSteps runs only the steps --step names, in phase order whatever order they were given in, records every
// other step Skipped, not asked, and names the steps asked in Begin, in the order they ran. A run of every step, and a
// named run refused before any step, name none.
func TestNamedSteps(t *testing.T) {
	t.Parallel()
	kept := &journal{}
	project := verifyProject(
		step(kept, "Tests", report.PhaseTest, nil),
		step(kept, "Speed", report.PhaseMeasure, nil),
		step(kept, "Compile", report.PhaseBuild, nil),
		step(kept, "Format", report.PhasePreflight, nil),
	)
	result := runCommand(t, project, setup{arguments: []string{"verify", "--step", "Tests", "--step", "Format"}})
	expectExit(t, result, 0)
	if got := kept.list(); !slices.Equal(got, []string{"Format", "Tests"}) {
		t.Errorf("ran %v, want Format then Tests", got)
	}
	read := readLog(t, result)
	expectReport(t, read, "Begin Verify", "Started Format", "Ended Format Passed", "Ended Compile Skipped", "Started Tests", "Ended Tests Passed", "Ended Speed Skipped", "End Passed")
	if steps := read.Objects[0].Object.(report.Begin).Steps; !slices.Equal(steps, []string{"Format", "Tests"}) {
		t.Errorf("Begin names the steps %v, want Format and Tests", steps)
	}
	for _, read := range read.Objects {
		if ended, isEnded := read.Object.(report.StepEnded); isEnded && ended.Outcome == report.StepSkipped && (ended.Reason == nil || *ended.Reason != "not asked") {
			t.Errorf("%s was skipped for %s, want not asked", ended.Name, describedCommit(ended.Reason))
		}
	}
	for _, arguments := range [][]string{{"verify"}, {"verify", "--step", "Tests", "--step", "Bench"}} {
		unnamed := readLog(t, runCommand(t, project, setup{arguments: arguments}))
		if steps := unnamed.Objects[0].Object.(report.Begin).Steps; steps != nil {
			t.Errorf("%v: Begin names the steps %v, want none", arguments, steps)
		}
	}
}

// TestFailFastReasons records every step skipped after the first that failed with the reason after the run failed at
// it, a step cut off by the deadline included, and a step skipped after a refusal, a hold or a deadline that passed
// between steps with none, since nothing failed.
func TestFailFastReasons(t *testing.T) {
	t.Parallel()
	failing := func(*steward.Context) error { return errors.New("main.go:3: undefined: reader") }
	waiting := func(stepContext *steward.Context) error {
		<-stepContext.Done()
		return stepContext.Err()
	}
	cases := []struct {
		name     string
		first    func(*steward.Context) error
		deadline *testDeadline
		reason   string
	}{
		{name: "Failed", first: failing, reason: "after the run failed at Compile"},
		// The deadline passes while Compile waits on it, so Compile ends Failed.
		{name: "TimedOutDuring", deadline: &testDeadline{}, reason: "after the run failed at Compile"},
		{name: "TimedOutBefore", deadline: &testDeadline{passedAtStart: true}},
		{name: "Refused", first: func(*steward.Context) error { return steward.Refuse("no toolchain") }},
		{name: "NotNow", first: func(*steward.Context) error { return steward.NotNow("the box is busy") }},
	}
	for _, ended := range cases {
		t.Run(ended.name, func(t *testing.T) {
			t.Parallel()
			kept := &journal{}
			project := verifyProject(step(kept, "Compile", report.PhaseBuild, ended.first), step(kept, "Tests", report.PhaseTest, nil))
			project.Verify.Deadline = time.Hour
			if ended.deadline != nil && !ended.deadline.passedAtStart {
				project.Verify.Steps[0] = step(kept, "Compile", report.PhaseBuild, func(stepContext *steward.Context) error {
					ended.deadline.pass()
					return waiting(stepContext)
				})
			}
			result := runCommand(t, project, setup{arguments: []string{"verify"}, deadline: ended.deadline})
			var reason *string
			for _, read := range readLog(t, result).Objects {
				if stepEnded, isEnded := read.Object.(report.StepEnded); isEnded && stepEnded.Name == "Tests" {
					reason = stepEnded.Reason
				}
			}
			if (reason == nil) != (ended.reason == "") || (reason != nil && *reason != ended.reason) {
				t.Errorf("Tests was skipped for %s, want %q\nstdout:\n%s", describedCommit(reason), ended.reason, result.stdout)
			}
		})
	}
}

// TestStepRefuses ends the command Refused, exit 2, when a step refuses: it and every later step are
// Skipped, since none of them judged anything.
func TestStepRefuses(t *testing.T) {
	t.Parallel()
	kept := &journal{}
	project := verifyProject(
		step(kept, "Toolchain", report.PhasePrepare, func(*steward.Context) error {
			return fmt.Errorf("checking: %w", steward.Refuse("go 1.27 isn't installed"))
		}),
		step(kept, "Tests", report.PhaseTest, nil),
	)
	result := runCommand(t, project, setup{arguments: []string{"verify"}})
	expectExit(t, result, 2)
	expectReport(t, readLog(t, result),
		"Begin Verify", "Started Toolchain", "Ended Toolchain Skipped", "Ended Tests Skipped", "End Refused",
	)
	if !strings.Contains(result.stderr, "go 1.27 isn't installed") {
		t.Errorf("standard error doesn't say why:\n%s", result.stderr)
	}
}

// TestStepNotNow ends the command NotNow, exit 75, when a step says the machine can't run it now.
func TestStepNotNow(t *testing.T) {
	t.Parallel()
	kept := &journal{}
	project := steward.Project{Name: "example", Measure: &steward.Command{Steps: []steward.Step{
		step(kept, "Quiet", report.PhasePreflight, func(*steward.Context) error { return steward.NotNow("the machine isn't quiet") }),
		step(kept, "Speed", report.PhaseMeasure, nil),
	}}}
	result := runCommand(t, project, setup{arguments: []string{"measure"}})
	expectExit(t, result, 75)
	expectReport(t, readLog(t, result),
		"Begin Measure", "Started Quiet", "Ended Quiet Skipped", "Ended Speed Skipped", "End NotNow",
	)
}

// TestStepSkips ends a step that skips itself Skipped, with its reason on its StepEnded and its line, and runs the
// next step, so a run that judged other steps passes. A Skip wrapped in another error still reads.
func TestStepSkips(t *testing.T) {
	t.Parallel()
	kept := &journal{}
	project := verifyProject(
		step(kept, "Build", report.PhaseBuild, nil),
		step(kept, "Assemble", report.PhasePackage, func(*steward.Context) error {
			return fmt.Errorf("staging: %w", steward.Skip("this run's stage is build"))
		}),
		step(kept, "Upload", report.PhasePublish, nil),
	)
	result := runCommand(t, project, setup{arguments: []string{"verify"}})
	expectExit(t, result, 0)
	read := readLog(t, result)
	expectReport(t, read,
		"Begin Verify", "Started Build", "Ended Build Passed", "Started Assemble", "Ended Assemble Skipped",
		"Started Upload", "Ended Upload Passed", "End Passed",
	)
	if got := kept.list(); !slices.Equal(got, []string{"Build", "Assemble", "Upload"}) {
		t.Errorf("ran %v, want every step", got)
	}
	for _, object := range read.Objects {
		if ended, isEnded := object.Object.(report.StepEnded); isEnded {
			switch {
			case ended.Name == "Assemble" && (ended.Reason == nil || *ended.Reason != "this run's stage is build"):
				t.Errorf("Assemble's reason is %v, want the step's own", ended.Reason)
			case ended.Name != "Assemble" && ended.Reason != nil:
				t.Errorf("%s holds a reason, %q, and only a skipped step says one", ended.Name, *ended.Reason)
			}
		}
	}
	if !strings.Contains(result.stdout, "Assemble Skipped 0.5s, this run's stage is build\n") {
		t.Errorf("standard output doesn't say why Assemble was skipped:\n%s", result.stdout)
	}
}

// TestNothingJudgedIsRefused ends a run in which no step of the project's own passed or replayed Refused, exit 2,
// with a reason, never Passed: every step skipped itself, the command holds no step, or a skip of the run's own (a
// Warm run's Measure) left the rest. A step that recorded a Failure and then skips is Failed, as a Failure always is.
func TestNothingJudgedIsRefused(t *testing.T) {
	t.Parallel()
	skipping := func(*steward.Context) error { return steward.Skip("this run's stage is build") }
	cases := []struct {
		name      string
		project   steward.Project
		variables map[string]string
		exit      int
		want      []string
	}{
		{
			name:    "EveryStepSkipped",
			project: verifyProject(step(&journal{}, "Assemble", report.PhasePackage, skipping), step(&journal{}, "Upload", report.PhasePublish, skipping)),
			exit:    2,
			want:    []string{"Begin Verify", "Started Assemble", "Ended Assemble Skipped", "Started Upload", "Ended Upload Skipped", "End Refused"},
		},
		{
			name:    "NoSteps",
			project: verifyProject(),
			exit:    2,
			want:    []string{"Begin Verify", "End Refused"},
		},
		{
			name:      "SkippedAndAWarmRunsMeasure",
			project:   verifyProject(step(&journal{}, "Tests", report.PhaseTest, skipping), step(&journal{}, "Speed", report.PhaseMeasure, nil)),
			variables: map[string]string{steward.VariableRunReason: "Warm"},
			exit:      2,
			want:      []string{"Begin Verify", "Started Tests", "Ended Tests Skipped", "Ended Speed Skipped", "End Refused"},
		},
		{
			name: "SkippedAfterAFailure",
			project: verifyProject(step(&journal{}, "Tests", report.PhaseTest, func(stepContext *steward.Context) error {
				_ = stepContext.Failure(report.Failure{Message: "TestReader failed"})
				return steward.Skip("this run's stage is build")
			})),
			exit: 1,
			want: []string{"Begin Verify", "Started Tests", "Failure Tests: TestReader failed", "Ended Tests Failed", "End Failed"},
		},
	}
	for _, judged := range cases {
		t.Run(judged.name, func(t *testing.T) {
			t.Parallel()
			result := runCommand(t, judged.project, setup{arguments: []string{"verify"}, variables: judged.variables})
			expectExit(t, result, judged.exit)
			read := readLog(t, result)
			expectReport(t, read, judged.want...)
			end := read.Objects[len(read.Objects)-1].Object.(report.End)
			if judged.exit == 2 && (end.Reason == nil || !strings.Contains(*end.Reason, "judged nothing")) {
				t.Errorf("End's reason is %v, want one saying nothing was judged", end.Reason)
			}
		})
	}
}

// TestIntegrationNeedsEveryStepPassed fails an Integrate run that asked for an integration in which a later step
// skipped itself: the report holds no Integration, and standard error says which step was skipped.
func TestIntegrationNeedsEveryStepPassed(t *testing.T) {
	t.Parallel()
	project := verifyProject(
		steward.Step{Name: "Stamp", Phase: report.PhaseBuild, Run: func(stepContext *steward.Context) error {
			return stepContext.Integration(strings.Repeat("ab", 20), "Stamp the version")
		}},
		steward.Step{Name: "Tests", Phase: report.PhaseTest, Run: func(*steward.Context) error {
			return steward.Skip("this machine has no display")
		}},
	)
	result := runCommand(t, project, setup{arguments: []string{"verify"}, variables: map[string]string{steward.VariableRunReason: "Integrate"}})
	expectExit(t, result, 1)
	expectReport(t, readLog(t, result),
		"Begin Verify", "Started Stamp", "Ended Stamp Passed", "Started Tests", "Ended Tests Skipped", "End Failed",
	)
	if !strings.Contains(result.stderr, "Tests was skipped, so nothing can be integrated") {
		t.Errorf("standard error doesn't say why nothing integrated:\n%s", result.stderr)
	}
}

// TestDeadline ends the command TimedOut, exit 124, when its deadline passes: a step that waits on its
// context fails with the deadline's words, and so does one that never listens, which the run doesn't
// wait for.
func TestDeadline(t *testing.T) {
	t.Parallel()
	never := make(chan struct{})
	t.Cleanup(func() { close(never) })
	steps := map[string]func(*steward.Context) error{
		"Listens": func(stepContext *steward.Context) error {
			<-stepContext.Done()
			return stepContext.Err()
		},
		"Ignores": func(stepContext *steward.Context) error {
			<-never
			// ReleaseCandidate off by the deadline, the step's Context writes nothing more.
			if failure := stepContext.Count("late", 1); !errors.Is(failure, steward.ErrStepEnded) {
				return fmt.Errorf("a late write answered %v", failure)
			}
			return nil
		},
	}
	for name, run := range steps {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			kept := &journal{}
			// The deadline passes only once the step has begun, when the test says, so a busy machine can't spend it
			// before the step starts and report a different run.
			deadline := &testDeadline{}
			started := make(chan struct{})
			go func() {
				<-started
				deadline.pass()
			}()
			project := steward.Project{Name: "example", Verify: &steward.Command{
				Deadline: 20 * time.Millisecond,
				Steps: []steward.Step{
					step(kept, "Tests", report.PhaseTest, func(stepContext *steward.Context) error {
						close(started)
						return run(stepContext)
					}),
					step(kept, "Speed", report.PhaseMeasure, nil),
				},
			}}
			result := runCommand(t, project, setup{arguments: []string{"verify"}, deadline: deadline})
			expectExit(t, result, 124)
			expectReport(t, readLog(t, result),
				"Begin Verify", "Started Tests", "Failure Tests: the command's deadline of 20ms passed while this step ran",
				"Ended Tests Failed", "Ended Speed Skipped", "End TimedOut",
			)
		})
	}
}

// TestDeadlineBeforeAnyStep ends the command TimedOut with every step Skipped unstarted when the deadline passes
// before the first step begins, as a machine too busy to start one would.
func TestDeadlineBeforeAnyStep(t *testing.T) {
	t.Parallel()
	kept := &journal{}
	project := steward.Project{Name: "example", Verify: &steward.Command{
		Deadline: 20 * time.Millisecond,
		Steps:    []steward.Step{step(kept, "Tests", report.PhaseTest, nil), step(kept, "Speed", report.PhaseMeasure, nil)},
	}}
	result := runCommand(t, project, setup{arguments: []string{"verify"}, deadline: &testDeadline{passedAtStart: true}})
	expectExit(t, result, 124)
	expectReport(t, readLog(t, result), "Begin Verify", "Ended Tests Skipped", "Ended Speed Skipped", "End TimedOut")
	if ran := kept.list(); len(ran) != 0 {
		t.Errorf("ran %v, and no step should run once the deadline passed", ran)
	}
	if !strings.Contains(result.stderr, "the deadline of 20ms passed before Tests began") {
		t.Errorf("standard error doesn't say the deadline passed before Tests began:\n%s", result.stderr)
	}
}

// TestPanic records a panicking step as Failed with the panic's words, and still ends the report.
func TestPanic(t *testing.T) {
	t.Parallel()
	kept := &journal{}
	project := verifyProject(
		step(kept, "Tests", report.PhaseTest, func(*steward.Context) error { panic("an index out of range") }),
		step(kept, "Speed", report.PhaseMeasure, nil),
	)
	result := runCommand(t, project, setup{arguments: []string{"verify"}})
	expectExit(t, result, 1)
	expectReport(t, readLog(t, result),
		"Begin Verify", "Started Tests", "Failure Tests: the step panicked: an index out of range", "Ended Tests Failed",
		"Ended Speed Skipped", "End Failed",
	)
}

// TestReplayed records a step that replayed its kept verdict as Replayed, which passes, even wrapped.
func TestReplayed(t *testing.T) {
	t.Parallel()
	kept := &journal{}
	project := verifyProject(
		step(kept, "Lint", report.PhaseCheck, func(*steward.Context) error { return steward.Replayed() }),
		step(kept, "Tests", report.PhaseTest, func(*steward.Context) error { return fmt.Errorf("kept: %w", steward.Replayed()) }),
	)
	result := runCommand(t, project, setup{arguments: []string{"verify"}})
	expectExit(t, result, 0)
	expectReport(t, readLog(t, result),
		"Begin Verify", "Started Lint", "Ended Lint Replayed", "Started Tests", "Ended Tests Replayed", "End Passed",
	)
}

// TestReplayNoneReplaysNothing fails a step that says it replayed its verdict, and refuses a Replayed unit, when
// STEWARD_REPLAY is None, since that run reads nothing kept; with Kept, the same steps replay.
func TestReplayNoneReplaysNothing(t *testing.T) {
	t.Parallel()
	unitAnswers := make(chan error, 2)
	project := verifyProject(
		step(&journal{}, "Lint", report.PhaseCheck, func(stepContext *steward.Context) error {
			unitAnswers <- stepContext.Unit(report.UnitEnded{Name: "reader", Outcome: report.StepReplayed})
			return nil
		}),
		step(&journal{}, "Tests", report.PhaseTest, func(*steward.Context) error { return steward.Replayed() }),
	)
	none := runCommand(t, project, setup{arguments: []string{"verify"}, variables: map[string]string{"STEWARD_REPLAY": "None"}})
	expectExit(t, none, 1)
	if answer := <-unitAnswers; answer == nil || !strings.Contains(answer.Error(), "STEWARD_REPLAY is None") {
		t.Errorf("a Replayed unit under None was answered %v", answer)
	}
	expectReport(t, readLog(t, none),
		"Begin Verify", "Started Lint", "Ended Lint Passed", "Started Tests",
		"Failure Tests: the step says its verdict was replayed, and STEWARD_REPLAY is None, so nothing kept may be replayed",
		"Ended Tests Failed", "End Failed",
	)
	kept := runCommand(t, project, setup{arguments: []string{"verify"}, variables: map[string]string{"STEWARD_REPLAY": "Kept"}})
	expectExit(t, kept, 0)
	if answer := <-unitAnswers; answer != nil {
		t.Errorf("a Replayed unit under Kept was answered %v", answer)
	}
	expectReport(t, readLog(t, kept),
		"Begin Verify", "Started Lint", "Unit Lint reader", "Ended Lint Passed", "Started Tests", "Ended Tests Replayed", "End Passed",
	)
}

// TestFailureSaidFailsTheStep fails a step that recorded a Failure even when it returned nil, and adds no
// second Failure for it.
func TestFailureSaidFailsTheStep(t *testing.T) {
	t.Parallel()
	kept := &journal{}
	project := verifyProject(step(kept, "Tests", report.PhaseTest, func(stepContext *steward.Context) error {
		return stepContext.Failure(report.Failure{Message: "TestReader failed", Rerun: new("go test ./reader -run TestReader")})
	}))
	result := runCommand(t, project, setup{arguments: []string{"verify"}})
	expectExit(t, result, 1)
	expectReport(t, readLog(t, result),
		"Begin Verify", "Started Tests", "Failure Tests: TestReader failed", "Ended Tests Failed", "End Failed",
	)
	if !strings.Contains(result.stderr, "rerun it alone: go test ./reader -run TestReader") {
		t.Errorf("standard error doesn't say how to rerun the failure:\n%s", result.stderr)
	}
}

// TestFailStopsTheCaller has a helper report its Failure through Fail and hand the answer back: the caller
// stops there, since the answer is ErrStepFailed rather than nil, and the step ends Failed with that one
// Failure and no second one for the error it returned. Fail on a step that has ended answers ErrStepEnded.
func TestFailStopsTheCaller(t *testing.T) {
	t.Parallel()
	// The step has ended by the time runCommand returns, so reading what it kept here races with nothing.
	var late *steward.Context
	var answer error
	project := verifyProject(
		step(&journal{}, "Publish", report.PhaseTest, func(stepContext *steward.Context) error {
			late = stepContext
			check := func() error {
				return stepContext.Fail(report.Failure{Message: "the registry didn't answer", Rerun: new("npm view example")})
			}
			answer = check()
			if answer != nil {
				return answer
			}
			return stepContext.Count("published", 1)
		}),
	)
	result := runCommand(t, project, setup{arguments: []string{"verify"}})
	expectExit(t, result, 1)
	expectReport(t, readLog(t, result),
		"Begin Verify", "Started Publish", "Failure Publish: the registry didn't answer", "Ended Publish Failed", "End Failed",
	)
	if !errors.Is(answer, steward.ErrStepFailed) {
		t.Errorf("Fail answered %v, and the caller would go on", answer)
	}
	if answer := late.Fail(report.Failure{Message: "too late"}); !errors.Is(answer, steward.ErrStepEnded) {
		t.Errorf("Fail on an ended step answered %v", answer)
	}
}

// TestReportDestinations sends the report where --report says, and with none, framed onto anything but a
// terminal and kept back from a terminal.
func TestReportDestinations(t *testing.T) {
	t.Parallel()
	project := func() steward.Project {
		return verifyProject(step(&journal{}, "Tests", report.PhaseTest, nil))
	}
	t.Run("LogOnATerminal", func(t *testing.T) {
		t.Parallel()
		result := runCommand(t, project(), setup{arguments: []string{"verify", "--report", "Log"}, terminal: true})
		expectExit(t, result, 0)
		expectReport(t, readLog(t, result), "Begin Verify", "Started Tests", "Ended Tests Passed", "End Passed")
	})
	t.Run("File", func(t *testing.T) {
		t.Parallel()
		result := runCommand(t, project(), setup{arguments: []string{"verify", "--report=run.jsonl"}})
		expectExit(t, result, 0)
		if strings.Contains(result.stdout, "steward-report") {
			t.Errorf("a report sent to a file was framed on standard output too:\n%s", result.stdout)
		}
		file, failure := os.Open(filepath.Join(result.directory, "run.jsonl"))
		if failure != nil {
			t.Fatal(failure)
		}
		defer file.Close()
		read, failure := report.ReadFile(file, report.ReadOptions{Exit: new(0)})
		if failure != nil || read.Answer != report.AnswerRead {
			t.Fatalf("the file doesn't read: %v %v", failure, read.Refusal)
		}
		expectReport(t, read, "Begin Verify", "Started Tests", "Ended Tests Passed", "End Passed")
	})
	t.Run("TerminalByDefault", func(t *testing.T) {
		t.Parallel()
		result := runCommand(t, project(), setup{arguments: []string{"verify"}, terminal: true})
		expectExit(t, result, 0)
		if strings.Contains(result.stdout, "steward-report") || !strings.Contains(result.stdout, "Tests Passed") {
			t.Errorf("a terminal got frames, or no step line:\n%s", result.stdout)
		}
	})
	t.Run("NotATerminalByDefault", func(t *testing.T) {
		t.Parallel()
		result := runCommand(t, project(), setup{arguments: []string{"verify"}})
		expectExit(t, result, 0)
		expectReport(t, readLog(t, result), "Begin Verify", "Started Tests", "Ended Tests Passed", "End Passed")
	})
	t.Run("FileThatCantBeWritten", func(t *testing.T) {
		t.Parallel()
		result := runCommand(t, project(), setup{arguments: []string{"verify", "--report", "missing/run.jsonl"}})
		expectExit(t, result, 2)
		if !strings.Contains(result.stderr, `"missing/run.jsonl"`) || strings.Contains(result.stderr, result.directory) {
			t.Errorf("standard error doesn't name the file by the path given:\n%s", result.stderr)
		}
	})
}

// TestHalfALineDoesNotHideAFrame lets a step print half a line on standard output without losing the
// frame written after it, since a frame is found only at the start of a line.
func TestHalfALineDoesNotHideAFrame(t *testing.T) {
	t.Parallel()
	project := verifyProject(step(&journal{}, "Tests", report.PhaseTest, func(stepContext *steward.Context) error {
		fmt.Fprint(stepContext.StandardOutput, "running, no newline yet")
		return stepContext.Count("tests", 12)
	}))
	result := runCommand(t, project, setup{arguments: []string{"verify"}})
	expectExit(t, result, 0)
	expectReport(t, readLog(t, result), "Begin Verify", "Started Tests", "Count tests 12", "Ended Tests Passed", "End Passed")
	if !strings.Contains(result.stdout, "running, no newline yet\n") {
		t.Errorf("the step's text wasn't ended before the next frame:\n%s", result.stdout)
	}
}

// TestWarmSkipsMeasure measures nothing on a Warm run: every Measure step is Skipped, unrun.
func TestWarmSkipsMeasure(t *testing.T) {
	t.Parallel()
	kept := &journal{}
	project := verifyProject(step(kept, "Tests", report.PhaseTest, nil), step(kept, "Speed", report.PhaseMeasure, nil))
	result := runCommand(t, project, setup{arguments: []string{"verify"}, variables: map[string]string{"STEWARD_RUN_REASON": "Warm"}})
	expectExit(t, result, 0)
	expectReport(t, readLog(t, result), "Begin Verify", "Started Tests", "Ended Tests Passed", "Ended Speed Skipped", "End Passed")
	if got := kept.list(); !slices.Equal(got, []string{"Tests"}) {
		t.Errorf("ran %v on a Warm run", got)
	}
}

// TestIntegration writes an integration only on an Integrate run, after the last step, once every step passed. On any
// other run reason, Preview and ReleaseCandidate among them, the step that asks for one is answered an error.
func TestIntegration(t *testing.T) {
	t.Parallel()
	tree := strings.Repeat("ab", 20)
	integrationProject := func(answers chan<- error, laterFails bool) steward.Project {
		return verifyProject(
			step(&journal{}, "Stamp", report.PhaseBuild, func(stepContext *steward.Context) error {
				answers <- stepContext.Integration(tree, "Stamp the version")
				return nil
			}),
			step(&journal{}, "Tests", report.PhaseTest, func(*steward.Context) error {
				if laterFails {
					return errors.New("a test failed")
				}
				return nil
			}),
		)
	}
	t.Run("OnIntegrate", func(t *testing.T) {
		t.Parallel()
		answers := make(chan error, 1)
		result := runCommand(t, integrationProject(answers, false), setup{arguments: []string{"verify"}, variables: map[string]string{"STEWARD_RUN_REASON": "Integrate"}})
		expectExit(t, result, 0)
		if failure := answered(t, answers, result); failure != nil {
			t.Fatalf("an integration on Integrate answered %v", failure)
		}
		expectReport(t, readLog(t, result),
			"Begin Verify", "Started Stamp", "Ended Stamp Passed", "Started Tests", "Ended Tests Passed", "Integration "+tree, "End Passed",
		)
	})
	t.Run("OnIntegrateWithALaterFailure", func(t *testing.T) {
		t.Parallel()
		answers := make(chan error, 1)
		result := runCommand(t, integrationProject(answers, true), setup{arguments: []string{"verify"}, variables: map[string]string{"STEWARD_RUN_REASON": "Integrate"}})
		expectExit(t, result, 1)
		answered(t, answers, result)
		for _, line := range describe(readLog(t, result)) {
			if strings.HasPrefix(line, "Integration") {
				t.Errorf("a failed run integrated: %v", describe(readLog(t, result)))
			}
		}
	})
	for _, runReason := range []string{"Local", "Integrated", "Warm", "ReleaseCandidate", "Preview"} {
		t.Run("On"+runReason, func(t *testing.T) {
			t.Parallel()
			answers := make(chan error, 1)
			result := runCommand(t, integrationProject(answers, false), setup{arguments: []string{"verify"}, variables: map[string]string{"STEWARD_RUN_REASON": runReason}})
			expectExit(t, result, 0)
			if failure := answered(t, answers, result); failure == nil || !strings.Contains(failure.Error(), "only an Integrate run integrates") {
				t.Errorf("an integration on %s answered %v", runReason, failure)
			}
			expectReport(t, readLog(t, result), "Begin Verify", "Started Stamp", "Ended Stamp Passed", "Started Tests", "Ended Tests Passed", "End Passed")
		})
	}
}

// TestPreviewShipsNothing refuses a Preview, exit 2 and naming the step, before any step runs, when the run would run a
// step of the Publish or Deploy phase, and refuses nothing for such a step the run won't run: one a verify of named
// steps didn't ask, or a dry run's Publish. Another run reason with the same steps is no refusal.
func TestPreviewShipsNothing(t *testing.T) {
	t.Parallel()
	preview := map[string]string{"STEWARD_RUN_REASON": "Preview"}
	shippingProject := func(kept *journal) steward.Project {
		project := releaseProject(kept)
		project.Verify = &steward.Command{Steps: []steward.Step{step(kept, "Tests", report.PhaseTest, nil), step(kept, "Ship", report.PhaseDeploy, nil)}}
		return project
	}
	for _, refused := range []struct {
		name      string
		arguments []string
		says      string
	}{
		{"Deploy", []string{"verify"}, "STEWARD_RUN_REASON is Preview, which never pushes or releases, and Ship is a step of the Deploy phase, which ships"},
		{"Publish", []string{"release", "--version", "1.0.0"}, "STEWARD_RUN_REASON is Preview, which never pushes or releases, and Publish is a step of the Publish phase, which ships"},
	} {
		t.Run(refused.name, func(t *testing.T) {
			t.Parallel()
			kept := &journal{}
			result := runCommand(t, shippingProject(kept), setup{arguments: refused.arguments, variables: preview})
			expectExit(t, result, 2)
			if !strings.Contains(result.stderr, refused.says) {
				t.Errorf("standard error doesn't say %q:\n%s", refused.says, result.stderr)
			}
			if len(kept.list()) > 0 {
				t.Errorf("ran %v before refusing", kept.list())
			}
		})
	}
	for _, accepted := range []struct {
		name      string
		arguments []string
		variables map[string]string
		ran       []string
	}{
		{"DeployNotAsked", []string{"verify", "--step", "Tests"}, preview, []string{"Tests"}},
		{"PublishOfADryRun", []string{"release", "--version", "1.0.0", "--dry-run"}, preview, []string{"Compile", "Package"}},
		{"DeployOnLand", []string{"verify"}, map[string]string{"STEWARD_RUN_REASON": "Integrate"}, []string{"Tests", "Ship"}},
	} {
		t.Run(accepted.name, func(t *testing.T) {
			t.Parallel()
			kept := &journal{}
			result := runCommand(t, shippingProject(kept), setup{arguments: accepted.arguments, variables: accepted.variables})
			expectExit(t, result, 0)
			if !slices.Equal(kept.list(), accepted.ran) {
				t.Errorf("ran %v, want %v", kept.list(), accepted.ran)
			}
		})
	}
}

// releaseProject builds, packages and publishes, noting the version each step was handed.
func releaseProject(kept *journal) steward.Project {
	return steward.Project{Name: "example", Release: &steward.Command{Steps: []steward.Step{
		step(kept, "Publish", report.PhasePublish, nil),
		step(kept, "Package", report.PhasePackage, func(stepContext *steward.Context) error {
			version, _ := stepContext.Flag("version")
			return stepContext.Artifact(report.Artifact{Name: "example-" + version + ".tar.gz", Bytes: 10, Sha256: strings.Repeat("0f", 32)})
		}),
		step(kept, "Compile", report.PhaseBuild, nil),
	}}}
}

// TestReleaseDryRun does every step of a dry run but Publish, recorded Skipped, and passes; without the
// dry run, Publish runs.
func TestReleaseDryRun(t *testing.T) {
	t.Parallel()
	kept := &journal{}
	result := runCommand(t, releaseProject(kept), setup{arguments: []string{"release", "--version", "1.2.0", "--dry-run"}})
	expectExit(t, result, 0)
	expectReport(t, readLog(t, result),
		"Begin Release", "Started Compile", "Ended Compile Passed",
		"Started Package", "Artifact Package example-1.2.0.tar.gz", "Ended Package Passed",
		"Ended Publish Skipped", "End Passed",
	)
	if got := kept.list(); !slices.Equal(got, []string{"Compile", "Package"}) {
		t.Errorf("a dry run ran %v", got)
	}

	published := &journal{}
	result = runCommand(t, releaseProject(published), setup{arguments: []string{"release", "--version=1.2.0"}})
	expectExit(t, result, 0)
	if got := published.list(); !slices.Equal(got, []string{"Compile", "Package", "Publish"}) {
		t.Errorf("a release ran %v", got)
	}
}

// TestGenerate writes generated files whose bytes changed, records a Generated finding for each and fails;
// run again on the tree it fixed, it changes nothing and passes.
func TestGenerate(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	if failure := os.WriteFile(filepath.Join(directory, "steady.txt"), []byte("steady\n"), 0o644); failure != nil {
		t.Fatal(failure)
	}
	project := steward.Project{Name: "example", Generate: &steward.Command{Steps: []steward.Step{
		step(&journal{}, "Tables", report.PhaseBuild, func(stepContext *steward.Context) error {
			if failure := stepContext.Generated("steady.txt", []byte("steady\n")); failure != nil {
				return failure
			}
			return stepContext.Generated("generated/table.go", []byte("package generated\n"))
		}),
		step(&journal{}, "Index", report.PhaseBuild, func(stepContext *steward.Context) error {
			return stepContext.Generated("index.txt", []byte("table.go\n"))
		}),
	}}}

	drifted := runCommand(t, project, setup{arguments: []string{"generate"}, directory: directory})
	expectExit(t, drifted, 1)
	expectReport(t, readLog(t, drifted),
		"Begin Generate",
		"Started Tables", "Finding Tables generated/table.go Generated", "Ended Tables Passed",
		"Started Index", "Finding Index index.txt Generated", "Ended Index Passed",
		"End Failed",
	)
	if written, failure := os.ReadFile(filepath.Join(directory, "generated", "table.go")); failure != nil || string(written) != "package generated\n" {
		t.Errorf("the generated file holds %q, %v", written, failure)
	}

	steady := runCommand(t, project, setup{arguments: []string{"generate"}, directory: directory})
	expectExit(t, steady, 0)
	expectReport(t, readLog(t, steady),
		"Begin Generate", "Started Tables", "Ended Tables Passed", "Started Index", "Ended Index Passed", "End Passed",
	)
}

// TestRemoveGenerated removes a generated file no generator makes any more, with a Generated finding, along
// with any directory it leaves empty, and fails generate; a file already gone changes nothing, and run again on
// the tree it fixed, generate passes.
func TestRemoveGenerated(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	for _, path := range []string{"retired/old/table.txt", "kept/a.txt", "kept/b.txt"} {
		full := filepath.Join(directory, filepath.FromSlash(path))
		if failure := os.MkdirAll(filepath.Dir(full), 0o755); failure != nil {
			t.Fatal(failure)
		}
		if failure := os.WriteFile(full, []byte(path+"\n"), 0o644); failure != nil {
			t.Fatal(failure)
		}
	}
	answers := make(chan error, 8)
	project := steward.Project{Name: "example", Generate: &steward.Command{Steps: []steward.Step{
		step(&journal{}, "Tables", report.PhaseBuild, func(stepContext *steward.Context) error {
			for _, path := range []string{"retired/old/table.txt", "kept/a.txt", "absent.txt"} {
				if failure := stepContext.RemoveGenerated(path); failure != nil {
					return failure
				}
			}
			// A directory is refused, and one outside the root too: generate removes files one at a time, by name.
			answers <- stepContext.RemoveGenerated("kept")
			answers <- stepContext.RemoveGenerated("../outside.txt")
			return nil
		}),
	}}}

	drifted := runCommand(t, project, setup{arguments: []string{"generate"}, directory: directory})
	expectExit(t, drifted, 1)
	expectReport(t, readLog(t, drifted),
		"Begin Generate", "Started Tables",
		"Finding Tables retired/old/table.txt Generated", "Finding Tables kept/a.txt Generated",
		"Ended Tables Passed", "End Failed",
	)
	for range 2 {
		if failure := answered(t, answers, drifted); failure == nil {
			t.Error("a directory, or a path outside the root, was taken as a generated file to remove")
		}
	}
	if _, failure := os.Stat(filepath.Join(directory, "retired")); !errors.Is(failure, os.ErrNotExist) {
		t.Errorf("the directory the removal left empty is still there: %v", failure)
	}
	if content, failure := os.ReadFile(filepath.Join(directory, "kept", "b.txt")); failure != nil || string(content) != "kept/b.txt\n" {
		t.Errorf("a file beside the one removed holds %q, %v", content, failure)
	}

	steady := runCommand(t, project, setup{arguments: []string{"generate"}, directory: directory})
	expectExit(t, steady, 0)
	expectReport(t, readLog(t, steady), "Begin Generate", "Started Tables", "Ended Tables Passed", "End Passed")
	for range 2 {
		answered(t, answers, steady)
	}

	verifying := steward.Project{Name: "example", Verify: &steward.Command{Steps: []steward.Step{step(&journal{}, "Tests", report.PhaseTest, func(stepContext *steward.Context) error {
		answers <- stepContext.RemoveGenerated("kept/b.txt")
		return nil
	})}}}
	verified := runCommand(t, verifying, setup{arguments: []string{"verify"}, directory: directory})
	expectExit(t, verified, 0)
	if failure := answered(t, answers, verified); failure == nil || !strings.Contains(failure.Error(), "only generate removes") {
		t.Errorf("verify removing a generated file answered %v", failure)
	}
}

// TestStepTextIsRelativeToTheRoot takes the project's root out of every text a step builds itself, in the
// report and on standard error alike, not only out of an error it returns.
func TestStepTextIsRelativeToTheRoot(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	project := verifyProject(step(&journal{}, "Tests", report.PhaseTest, func(stepContext *steward.Context) error {
		root := stepContext.WorkingDirectory
		if failure := stepContext.Unit(report.UnitEnded{Name: root + "/reader", Outcome: report.StepFailed, Seconds: 1}); failure != nil {
			return failure
		}
		return stepContext.Failure(report.Failure{
			Where:   new(root + "/reader"),
			Message: "TestReader failed in " + root + "/reader/reader_test.go",
			Lines:   []string{root + "/reader/reader_test.go:40: misread", "cd " + root},
			Rerun:   new("go -C " + root + "/reader test -run TestReader"),
		})
	}))
	result := runCommand(t, project, setup{arguments: []string{"verify"}, directory: directory})
	expectExit(t, result, 1)
	read := readLog(t, result)
	unit := read.Objects[2].Object.(report.UnitEnded)
	failure := read.Objects[3].Object.(report.Failure)
	if unit.Name != "reader" || *failure.Where != "reader" || failure.Message != "TestReader failed in reader/reader_test.go" ||
		!slices.Equal(failure.Lines, []string{"reader/reader_test.go:40: misread", "cd ."}) || *failure.Rerun != "go -C reader test -run TestReader" {
		t.Errorf("the report holds %+v and %+v", unit, failure)
	}
	if strings.Contains(result.stderr, directory) || !strings.Contains(result.stderr, "Tests failed: TestReader failed in reader/reader_test.go") {
		t.Errorf("standard error holds the root, or not the failure:\n%s", result.stderr)
	}
}

// TestGeneratedStaysUnderTheRoot refuses a generated path that would leave the project's root, and a
// generated file on any command but generate.
func TestGeneratedStaysUnderTheRoot(t *testing.T) {
	t.Parallel()
	answers := make(chan error, 3)
	project := steward.Project{
		Name: "example",
		Generate: &steward.Command{Steps: []steward.Step{step(&journal{}, "Tables", report.PhaseBuild, func(stepContext *steward.Context) error {
			answers <- stepContext.Generated("../outside.txt", []byte("x"))
			answers <- stepContext.Generated("/outside.txt", []byte("x"))
			return nil
		})}},
		Verify: &steward.Command{Steps: []steward.Step{step(&journal{}, "Tests", report.PhaseTest, func(stepContext *steward.Context) error {
			answers <- stepContext.Generated("inside.txt", []byte("x"))
			return nil
		})}},
	}
	generated := runCommand(t, project, setup{arguments: []string{"generate"}})
	expectExit(t, generated, 0)
	for range 2 {
		if failure := answered(t, answers, generated); failure == nil {
			t.Error("a generated file outside the root was written")
		}
	}
	verified := runCommand(t, project, setup{arguments: []string{"verify"}})
	expectExit(t, verified, 0)
	if failure := answered(t, answers, verified); failure == nil {
		t.Error("a generated file was written on verify")
	}
}

// TestFlagsAndVariables hands a step its command's flags and the variables the project declares, and fails a
// step that reads a variable the project doesn't declare.
func TestFlagsAndVariables(t *testing.T) {
	t.Parallel()
	seen := make(chan string, 4)
	kept := &journal{}
	project := refusalProject(kept)
	project.Verify.Steps = []steward.Step{
		step(kept, "Tests", report.PhaseTest, func(stepContext *steward.Context) error {
			shard, _ := stepContext.Flag("shard")
			_, quick := stepContext.Flag("quick")
			root, _ := stepContext.Variable("EXAMPLE_ROOT")
			seen <- fmt.Sprintf("shard %s, quick %t, root %s", shard, quick, root)
			return nil
		}),
		step(kept, "Undeclared", report.PhaseTest, func(stepContext *steward.Context) error {
			stepContext.Variable("HOME")
			return nil
		}),
	}
	result := runCommand(t, project, setup{
		arguments: []string{"verify", "--shard", "3", "--quick"},
		variables: map[string]string{"EXAMPLE_ROOT": "toolchains/example", "HOME": "elsewhere"},
	})
	expectExit(t, result, 1)
	if got := <-seen; got != "shard 3, quick true, root toolchains/example" {
		t.Errorf("the step saw %s", got)
	}
	expectReport(t, readLog(t, result),
		"Begin Verify", "Started Tests", "Ended Tests Passed",
		"Started Undeclared", "Failure Undeclared: the step panicked: the step reads the variable HOME, which the project doesn't declare in its inputs",
		"Ended Undeclared Failed", "End Failed",
	)
}

// TestInputsReachTheStep hands a step the runner's inputs, read by their grammar, and names the change
// as the commit judged.
func TestInputsReachTheStep(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	for _, made := range []string{"cache", "artifacts"} {
		if failure := os.Mkdir(filepath.Join(directory, made), 0o755); failure != nil {
			t.Fatal(failure)
		}
	}
	seen := make(chan steward.Inputs, 1)
	project := verifyProject(step(&journal{}, "Tests", report.PhaseTest, func(stepContext *steward.Context) error {
		seen <- stepContext.Inputs
		return stepContext.Baseline(map[string]float64{"build": 40.5})
	}))
	result := runCommand(t, project, setup{arguments: []string{"verify"}, directory: directory, variables: map[string]string{
		"STEWARD_RUN_REASON":          "Integrated",
		"STEWARD_CHANGE_COMMIT":       exampleCommit,
		"STEWARD_TASK":                "finish the reader",
		"STEWARD_PREVIOUS_BASELINE":   base64.StdEncoding.EncodeToString([]byte(`{"build":41.2}`)),
		"STEWARD_CACHE_DIRECTORY":     "cache",
		"STEWARD_ARTIFACTS_DIRECTORY": "artifacts",
		"STEWARD_BASE_COMMIT":         exampleBase,
		"STEWARD_REPLAY":              "None",
	}})
	expectExit(t, result, 0)
	inputs := <-seen
	if inputs.RunReason != report.RunReasonIntegrated || *inputs.ChangeCommit != exampleCommit || *inputs.Task != "finish the reader" ||
		string(inputs.PreviousBaseline) != `{"build":41.2}` || *inputs.CacheDirectory != "cache" || inputs.GitRepository != nil ||
		inputs.ArtifactsDirectory == nil || *inputs.ArtifactsDirectory != "artifacts" ||
		inputs.BaseCommit == nil || *inputs.BaseCommit != exampleBase || inputs.Replay != steward.ReplayNone {
		t.Errorf("the step saw %+v", inputs)
	}
	read := readLog(t, result)
	expectReport(t, read, "Begin Verify", "Started Tests", `Baseline {"build":40.5}`, "Ended Tests Passed", "End Passed")
	if begin := read.Objects[0].Object.(report.Begin); begin.Commit == nil || *begin.Commit != exampleCommit {
		t.Errorf("Begin names the commit %v", begin.Commit)
	}

	// With no run reason given, the run reason is Local; an empty baseline is none.
	project = verifyProject(step(&journal{}, "Tests", report.PhaseTest, func(stepContext *steward.Context) error {
		seen <- stepContext.Inputs
		return nil
	}))
	expectExit(t, runCommand(t, project, setup{arguments: []string{"verify"}, variables: map[string]string{"STEWARD_PREVIOUS_BASELINE": ""}}), 0)
	if inputs := <-seen; inputs.RunReason != report.RunReasonLocal || inputs.PreviousBaseline != nil || inputs.ChangeCommit != nil ||
		inputs.BaseCommit != nil || inputs.Replay != steward.ReplayKept {
		t.Errorf("with nothing given the step saw %+v", inputs)
	}
}

// TestInputsAreReadOnce hands every step the inputs as the run began, though an earlier step set their variables
// to other values, some of them unreadable: nothing a step does moves what the runner handed.
func TestInputsAreReadOnce(t *testing.T) {
	t.Parallel()
	seen := make(chan steward.Inputs, 1)
	variables := map[string]string{"STEWARD_BASE_COMMIT": exampleBase}
	project := verifyProject(
		step(&journal{}, "Toolchain", report.PhasePrepare, func(*steward.Context) error {
			variables["STEWARD_BASE_COMMIT"] = "HEAD^"
			variables["STEWARD_REPLAY"] = "None"
			variables["STEWARD_RUN_REASON"] = "Integrate"
			return nil
		}),
		step(&journal{}, "Tests", report.PhaseTest, func(stepContext *steward.Context) error {
			seen <- stepContext.Inputs
			return nil
		}),
	)
	result := runCommand(t, project, setup{arguments: []string{"verify"}, variables: variables})
	expectExit(t, result, 0)
	if inputs := <-seen; inputs.BaseCommit == nil || *inputs.BaseCommit != exampleBase || inputs.Replay != steward.ReplayKept || inputs.RunReason != report.RunReasonLocal {
		t.Errorf("a later step saw %+v, want the base, the replay and the run reason as the run began", inputs)
	}
}

// TestMetricsAndEventsMatchTheirDeclaration takes a metric or an event only as the project declares it.
func TestMetricsAndEventsMatchTheirDeclaration(t *testing.T) {
	t.Parallel()
	answers := make(chan error, 6)
	project := steward.Project{
		Name:    "example",
		Metrics: []report.DeclaredMetric{{Name: "build", Unit: "s", Better: report.BetterLower}},
		Events:  []report.DeclaredEvent{{Name: "BlockBuilt", Fields: []report.DeclaredField{{Name: "block", Type: report.FieldString}}}},
		Measure: &steward.Command{Steps: []steward.Step{step(&journal{}, "Speed", report.PhaseMeasure, func(stepContext *steward.Context) error {
			answers <- stepContext.Metric(report.Metric{Name: "build", Value: new(41.2), Unit: "s", Better: report.BetterLower, Measured: report.MeasurementMeasured})
			answers <- stepContext.Metric(report.Metric{Name: "tests", Unit: "s", Better: report.BetterLower, Measured: report.MeasurementUnchanged})
			answers <- stepContext.Metric(report.Metric{Name: "build", Unit: "ms", Better: report.BetterLower, Measured: report.MeasurementNotQuiet})
			answers <- stepContext.Event(report.Event{Name: "BlockBuilt", Fields: []report.EventField{{Name: "block", Value: report.EventString("stage3")}}})
			answers <- stepContext.Event(report.Event{Name: "BlockBuilt", Fields: []report.EventField{{Name: "block", Value: report.EventNumber(3)}}})
			answers <- stepContext.Event(report.Event{Name: "BlockLost", Fields: []report.EventField{}})
			return nil
		})}},
	}
	result := runCommand(t, project, setup{arguments: []string{"measure"}})
	expectExit(t, result, 0)
	for index, wantTaken := range []bool{true, false, false, true, false, false} {
		if failure := answered(t, answers, result); (failure == nil) != wantTaken {
			t.Errorf("answer %d was %v", index+1, failure)
		}
	}
	expectReport(t, readLog(t, result), "Begin Measure", "Started Speed", "Metric build", "Event BlockBuilt", "Ended Speed Passed", "End Passed")
}

// TestHelp says what the steward and each command take, exits 0 and runs nothing.
func TestHelp(t *testing.T) {
	t.Parallel()
	kept := &journal{}
	project := refusalProject(kept)

	general := runCommand(t, project, setup{arguments: []string{"--help"}})
	expectExit(t, general, 0)
	for _, word := range []string{"verify", "release", "describe", "explain"} {
		if !strings.Contains(general.stdout, word) {
			t.Errorf("--help doesn't list %s:\n%s", word, general.stdout)
		}
	}
	if strings.Contains(general.stdout, "measure ") {
		t.Errorf("--help lists a command the project doesn't hold:\n%s", general.stdout)
	}

	verify := runCommand(t, project, setup{arguments: []string{"verify", "--help", "--shard", "2"}})
	expectExit(t, verify, 0)
	for _, line := range []string{"--quick", "the quick tier", "--shard <value>", "--report <destination>", "--help"} {
		if !strings.Contains(verify.stdout, line) {
			t.Errorf("verify --help lacks %q:\n%s", line, verify.stdout)
		}
	}
	release := runCommand(t, project, setup{arguments: []string{"release", "--help"}})
	expectExit(t, release, 0)
	if !strings.Contains(release.stdout, "--version <value>") || !strings.Contains(release.stdout, "--dry-run") {
		t.Errorf("release --help lacks its flags:\n%s", release.stdout)
	}
	for _, result := range []ran{general, verify, release} {
		if strings.Contains(result.stdout, "steward-report") {
			t.Errorf("--help wrote a report:\n%s", result.stdout)
		}
	}
	expectExit(t, runCommand(t, project, setup{arguments: []string{"measure", "--help"}}), 2)
	if len(kept.list()) > 0 {
		t.Errorf("--help ran %v", kept.list())
	}
}

// TestBaselineMustBeJSON refuses a baseline encoding/json can't write, leaving the report whole.
func TestBaselineMustBeJSON(t *testing.T) {
	t.Parallel()
	answers := make(chan error, 1)
	project := verifyProject(step(&journal{}, "Tests", report.PhaseTest, func(stepContext *steward.Context) error {
		answers <- stepContext.Baseline(func() {})
		return nil
	}))
	result := runCommand(t, project, setup{arguments: []string{"verify"}})
	expectExit(t, result, 0)
	if failure := answered(t, answers, result); failure == nil {
		t.Error("a function was taken as a baseline")
	}
	readLog(t, result)
}

// TestBeginNamesTheCommit names the runner's change as the commit judged when it sets one, and otherwise
// the checkout's HEAD, read from git's own files, written here by hand; absent when neither can be read.
func TestBeginNamesTheCommit(t *testing.T) {
	t.Parallel()
	headCommit := strings.Repeat("ab", 20)
	cases := []struct {
		name      string
		files     map[string]string
		variables map[string]string
		want      *string
	}{
		{name: "LooseBranch", files: map[string]string{".git/HEAD": "ref: refs/heads/main\n", ".git/refs/heads/main": headCommit + "\n"}, want: new(headCommit)},
		{name: "PackedBranch", files: map[string]string{
			".git/HEAD":        "ref: refs/heads/main\n",
			".git/packed-refs": "# pack-refs with: peeled fully-peeled sorted\n" + strings.Repeat("cd", 20) + " refs/heads/other\n" + headCommit + " refs/heads/main\n",
		}, want: new(headCommit)},
		{name: "Detached", files: map[string]string{".git/HEAD": headCommit + "\n"}, want: new(headCommit)},
		{name: "LinkedWorktree", files: map[string]string{
			".git":                                "gitdir: repository/worktrees/side\n",
			"repository/worktrees/side/HEAD":      "ref: refs/heads/side\n",
			"repository/worktrees/side/commondir": "../..\n",
			"repository/refs/heads/side":          headCommit + "\n",
		}, want: new(headCommit)},
		{name: "BranchWithoutACommit", files: map[string]string{".git/HEAD": "ref: refs/heads/main\n"}},
		{name: "NotACheckout"},
		{name: "ChangeOverHead", files: map[string]string{".git/HEAD": headCommit + "\n"}, variables: map[string]string{"STEWARD_CHANGE_COMMIT": exampleCommit}, want: new(exampleCommit)},
	}
	for _, given := range cases {
		t.Run(given.name, func(t *testing.T) {
			t.Parallel()
			directory := t.TempDir()
			for path, content := range given.files {
				full := filepath.Join(directory, filepath.FromSlash(path))
				if failure := os.MkdirAll(filepath.Dir(full), 0o755); failure != nil {
					t.Fatal(failure)
				}
				if failure := os.WriteFile(full, []byte(content), 0o644); failure != nil {
					t.Fatal(failure)
				}
			}
			result := runCommand(t, verifyProject(step(&journal{}, "Tests", report.PhaseTest, nil)), setup{arguments: []string{"verify"}, directory: directory, variables: given.variables})
			expectExit(t, result, 0)
			begin := readLog(t, result).Objects[0].Object.(report.Begin)
			if (begin.Commit == nil) != (given.want == nil) || (begin.Commit != nil && *begin.Commit != *given.want) {
				t.Errorf("Begin names the commit %v, want %v", begin.Commit, given.want)
			}
		})
	}
}

// TestAProjectDeclaresNoVariableTheLibraryReads refuses, exit 2 and naming it, a project that declares among its inputs
// a variable the library reads itself, a STEWARD_ one or one its helpers read, since every declaration names those and
// a project reads them through the library.
func TestAProjectDeclaresNoVariableTheLibraryReads(t *testing.T) {
	t.Parallel()
	for _, input := range []string{"GOFLAGS", "STEWARD_RUN_REASON"} {
		project := verifyProject(step(&journal{}, "Tests", report.PhaseTest, nil))
		project.Inputs = []string{"EXAMPLE_ROOT", input}
		result := runCommand(t, project, setup{arguments: []string{"verify"}})
		expectExit(t, result, 2)
		if !strings.Contains(result.stderr, "the project declares the input "+input+", which the library reads itself") {
			t.Errorf("declaring %s was answered:\n%s", input, result.stderr)
		}
	}
}
