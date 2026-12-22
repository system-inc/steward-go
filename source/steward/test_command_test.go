package steward_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// Holds `steward test` to libraries/nexus/source/steward/contract/Commands.md's test: a standard command writing its
// report under Test, holding verify's tiered steps and the project's own WebBrowser and Deployed ones, running a bare
// test as verify runs the tests and a named tier alone, refusing what it doesn't hold, and keying a tiered step's
// verdict with no command line, so verify's run of it and test's answer each other.

// tieredStep is a scripted step of the Test phase declaring tier.
func tieredStep(kept *journal, name string, tier steward.Tier, run func(*steward.Context) error) steward.Step {
	tiered := step(kept, name, report.PhaseTest, run)
	tiered.Tier = tier
	return tiered
}

// testProject holds verify's Build, which runs no tests by tier, its UnitTests and IntegrationTests, and test's own
// WebBrowser and Deployed, each noting in kept that it ran.
func testProject(kept *journal) steward.Project {
	return steward.Project{
		Name: "example",
		Verify: &steward.Command{Steps: []steward.Step{
			step(kept, "Build", report.PhaseBuild, nil),
			tieredStep(kept, "UnitTests", steward.TierUnit, nil),
			tieredStep(kept, "IntegrationTests", steward.TierIntegration, nil),
		}},
		TestSteps: []steward.Step{
			tieredStep(kept, "WebBrowser", steward.TierWebBrowser, nil),
			tieredStep(kept, "Deployed", steward.TierDeployed, nil),
		},
	}
}

// TestABareTestRunsWhatVerifyRunsOfTheTests runs the Unit and Integration steps verify holds, and never verify's other
// steps, and records WebBrowser and Deployed Skipped, each saying it runs only when named, under the command word Test,
// naming no steps in Begin, with no share of the machine's pool taken.
func TestABareTestRunsWhatVerifyRunsOfTheTests(t *testing.T) {
	t.Parallel()
	kept := &journal{}
	result := runCommand(t, testProject(kept), setup{arguments: []string{"test", "--report", "Log"}})
	expectExit(t, result, 0)
	if got := kept.list(); !slices.Equal(got, []string{"UnitTests", "IntegrationTests"}) {
		t.Errorf("ran %v, want UnitTests then IntegrationTests", got)
	}
	read := readLog(t, result)
	expectReport(t, read, "Begin Test", "Started UnitTests", "Ended UnitTests Passed", "Started IntegrationTests",
		"Ended IntegrationTests Passed", "Ended WebBrowser Skipped", "Ended Deployed Skipped", "End Passed")
	if begin := read.Objects[0].Object.(report.Begin); begin.Steps != nil {
		t.Errorf("a bare test's Begin names the steps %v, want none", begin.Steps)
	}
	want := []string{"WebBrowser: runs only when named, as steward test web-browser", "Deployed: runs only when named, as steward test deployed"}
	if got := skippedReasons(read); !slices.Equal(got, want) {
		t.Errorf("the skipped steps say %v, want %v", got, want)
	}
}

// TestATestOfOneTierRunsEveryStepDeclaringIt runs every step declaring the tier named, a tier of two steps among them,
// names them in Begin in the order they ran, and records every other step Skipped, not asked; test takes --all, as
// verify does.
func TestATestOfOneTierRunsEveryStepDeclaringIt(t *testing.T) {
	t.Parallel()
	kept := &journal{}
	project := testProject(kept)
	project.Verify.Steps = append(project.Verify.Steps, tieredStep(kept, "UnitRaceTests", steward.TierUnit, nil))
	result := runCommand(t, project, setup{arguments: []string{"test", "unit", "--all", "--report", "Log"}})
	expectExit(t, result, 0)
	if got := kept.list(); !slices.Equal(got, []string{"UnitTests", "UnitRaceTests"}) {
		t.Errorf("ran %v, want UnitTests then UnitRaceTests", got)
	}
	read := readLog(t, result)
	if steps := read.Objects[0].Object.(report.Begin).Steps; !slices.Equal(steps, []string{"UnitTests", "UnitRaceTests"}) {
		t.Errorf("Begin names the steps %v, want UnitTests and UnitRaceTests", steps)
	}
	want := []string{"IntegrationTests: not asked", "WebBrowser: not asked", "Deployed: not asked"}
	if got := skippedReasons(read); !slices.Equal(got, want) {
		t.Errorf("the skipped steps say %v, want %v", got, want)
	}
}

// TestOnlyAHeavyTierTakesAShareOfThePool takes a share of the machine's pool, at Should's niceness, before a test of the
// WebBrowser or Deployed tier, and none for a bare test or a test of the Unit or Integration tier, which run what verify
// runs, and verify takes none.
func TestOnlyAHeavyTierTakesAShareOfThePool(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		arguments []string
		niceness  []int
	}{
		{arguments: []string{"test"}},
		{arguments: []string{"test", "integration"}},
		{arguments: []string{"test", "web-browser"}, niceness: []int{10}},
		{arguments: []string{"test", "deployed"}, niceness: []int{10}},
	} {
		t.Run(strings.Join(row.arguments, " "), func(t *testing.T) {
			t.Parallel()
			niceness := &nicenessKept{}
			var stdout, stderr bytes.Buffer
			exit := steward.Run(testProject(&journal{}), row.arguments, steward.Environment{
				StandardOutput: &stdout, StandardError: &stderr, Variables: map[string]string{},
				WorkingDirectory: t.TempDir(), Now: fakeClock(), Pool: testPool(t, niceness),
			})
			if exit != 0 {
				t.Fatalf("exit %d, want 0\n%s", exit, stderr.String())
			}
			if got := niceness.list(); !slices.Equal(got, row.niceness) {
				t.Errorf("its niceness was asked for as %v, want %v", got, row.niceness)
			}
		})
	}
}

// TestTestRefusesWhatItDoesntHold refuses, exit 2 before any step runs, a word naming no tier the project holds, naming
// those it holds; --watch and verify's --replay-only, which this steward doesn't hold, by name; --environment beside any
// tier but deployed, or naming Production or any deployment but Test, Staging and Local; verify's --step; a package that is no
// directory under the root, one outside it, and one given twice; and test on a project holding no tiered step.
func TestTestRefusesWhatItDoesntHold(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		arguments []string
		says      string
	}{
		{arguments: []string{"test", "browser"}, says: `"browser" names no tier; test holds unit, integration, web-browser, deployed`},
		{arguments: []string{"test", "unit", "--watch"}, says: "this steward doesn't hold --watch, which runs the tests again each time a save settles"},
		{arguments: []string{"verify", "--replay-only"}, says: "this steward doesn't hold --replay-only, which runs nothing and answers from kept verdicts alone"},
		{arguments: []string{"test", "unit", "--environment", "Staging"}, says: "--environment names the deployment the deployed tier reaches, and only steward test deployed takes it"},
		{arguments: []string{"test", "--environment=Test"}, says: "only steward test deployed takes it"},
		{arguments: []string{"test", "deployed", "--environment", "Production"}, says: "--environment Production names no deployment a deployed test may reach: Test, Staging on purpose, or Local, one a person runs on this machine, never Production"},
		{arguments: []string{"test", "deployed", "--environment", "Test", "--environment", "Staging"}, says: "--environment was given twice"},
		{arguments: []string{"test", "--step", "UnitTests"}, says: `test doesn't take the argument "--step"`},
		{arguments: []string{"test", "unit", "source/absent"}, says: "the package ./source/absent is no directory under the project's root"},
		{arguments: []string{"test", "unit", "../outside"}, says: `the package "../outside" is outside the project's root`},
		{arguments: []string{"test", "unit", "/source"}, says: `the package "/source" is named by its path relative to the project's root`},
		{arguments: []string{"test", "unit", "source", "./source/"}, says: "the package ./source was given twice"},
	} {
		t.Run(strings.Join(row.arguments, " "), func(t *testing.T) {
			t.Parallel()
			kept := &journal{}
			directory := t.TempDir()
			if failure := os.Mkdir(filepath.Join(directory, "source"), 0o755); failure != nil {
				t.Fatal(failure)
			}
			result := runCommand(t, testProject(kept), setup{arguments: row.arguments, directory: directory})
			expectExit(t, result, 2)
			if !strings.Contains(result.stderr, row.says) {
				t.Errorf("standard error doesn't say %q:\n%s", row.says, result.stderr)
			}
			if got := kept.list(); len(got) != 0 {
				t.Errorf("a refused run ran %v", got)
			}
		})
	}
	untiered := runCommand(t, verifyProject(step(&journal{}, "Build", report.PhaseBuild, nil)), setup{arguments: []string{"test"}})
	expectExit(t, untiered, 2)
	if !strings.Contains(untiered.stderr, "this project doesn't hold test") {
		t.Errorf("a project with no tiered step says:\n%s", untiered.stderr)
	}
}

// TestTiersAreDeclaredWhereTestRunsThem refuses every run of a project declaring a tier where test couldn't run it as
// the contract says, and one whose verify flag takes test's --environment, each saying why.
func TestTiersAreDeclaredWhereTestRunsThem(t *testing.T) {
	t.Parallel()
	kept := &journal{}
	for _, row := range []struct {
		name   string
		change func(project *steward.Project)
		says   string
	}{
		{name: "AnUnknownTier", change: func(project *steward.Project) { project.Verify.Steps[1].Tier = "Smoke" },
			says: `the project's verify step "UnitTests" declares the tier "Smoke", which isn't one of the contract's`},
		{name: "AHeavyTierInVerify", change: func(project *steward.Project) { project.Verify.Steps[1].Tier = steward.TierWebBrowser },
			says: `the project's verify step "UnitTests" declares the tier WebBrowser, which verify never runs`},
		{name: "ATierOutsideTheTestPhase", change: func(project *steward.Project) { project.Verify.Steps[0].Tier = steward.TierUnit },
			says: `the project's verify step "Build" declares the tier Unit in the Build phase`},
		{name: "ATierOnMeasure", change: func(project *steward.Project) {
			project.Measure = &steward.Command{Steps: []steward.Step{tieredStep(kept, "Speed", steward.TierUnit, nil)}}
		}, says: `the project's measure step "Speed" declares the tier Unit, and only verify's steps and test's run tests by tier`},
		{name: "ATestStepWithNoTier", change: func(project *steward.Project) { project.TestSteps[0].Tier = "" },
			says: `the project's test step "WebBrowser" declares no tier of the contract's`},
		{name: "AUnitStepInTestSteps", change: func(project *steward.Project) { project.TestSteps[0].Tier = steward.TierUnit },
			says: `the project's test step "WebBrowser" declares the tier Unit, which verify runs on every change`},
		{name: "ATestStepOutsideTheTestPhase", change: func(project *steward.Project) { project.TestSteps[0].Phase = report.PhaseCheck },
			says: `the project's test step "WebBrowser" declares the tier WebBrowser in the Check phase`},
		{name: "ADeployedStepThatReads", change: func(project *steward.Project) {
			project.TestSteps[1].Reads = &steward.StepReads{Files: []string{"source/**"}}
		}, says: `the project's test step "Deployed" declares what it reads, and a deployed step keeps and replays nothing`},
		{name: "ATestStepNamedAsVerifysTiered", change: func(project *steward.Project) { project.TestSteps[0].Name = "UnitTests" },
			says: `the project's test names two steps "UnitTests"`},
		{name: "AVerifyFlagNamedEnvironment", change: func(project *steward.Project) {
			project.Verify.Flags = []steward.Flag{{Name: "environment", TakesValue: true, Help: "the environment"}}
		}, says: "the project's test flag --environment is taken already"},
		{name: "AProjectCommandNamedTest", change: func(project *steward.Project) {
			project.Commands = []steward.ProjectCommand{{Name: "test", Description: "runs a tier", Run: func(*steward.ProjectCommandContext) int { return 0 }}}
		}, says: "the project's command test has a standard command's name"},
		{name: "AVerifyFlagNamedReplayOnly", change: func(project *steward.Project) {
			project.Verify.Flags = []steward.Flag{{Name: "replay-only", Help: "replay"}}
		}, says: "the project's verify flag --replay-only is taken already"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			project := testProject(kept)
			row.change(&project)
			result := runCommand(t, project, setup{arguments: []string{"verify"}})
			expectExit(t, result, 2)
			if !strings.Contains(result.stderr, row.says) {
				t.Errorf("standard error doesn't say %q:\n%s", row.says, result.stderr)
			}
		})
	}
}

// TestDescribeDeclaresTestsTiers declares test's steps under Test, after Verify, in the order a test runs them: the
// library's FirstParent, which every command that runs steps holds, then verify's tiered steps, then the project's own,
// and says them in words under test.
func TestDescribeDeclaresTestsTiers(t *testing.T) {
	t.Parallel()
	result := runCommand(t, testProject(&journal{}), setup{arguments: []string{"describe", "--report", "Log"}})
	expectExit(t, result, 0)
	declaration := readLog(t, result).Objects[1].Object.(report.Declaration)
	commands := []report.Command{}
	for _, declared := range declaration.Commands {
		commands = append(commands, declared.Command)
		if declared.Command != report.CommandTest {
			continue
		}
		names := []string{}
		for _, declaredStep := range declared.Steps {
			names = append(names, declaredStep.Name)
		}
		if want := []string{steward.FirstParentStepName, "UnitTests", "IntegrationTests", "WebBrowser", "Deployed"}; !slices.Equal(names, want) {
			t.Errorf("test declares the steps %v, want %v", names, want)
		}
	}
	if want := []report.Command{report.CommandVerify, report.CommandTest}; !slices.Equal(commands, want) {
		t.Errorf("the declaration holds the commands %v, want %v", commands, want)
	}
	if !strings.Contains(result.stdout, "example holds verify, test, describe, explain.") || !strings.Contains(result.stdout, "\n  Test       IntegrationTests\n  Test       WebBrowser\n  Test       Deployed\n") {
		t.Errorf("describe's words don't say test:\n%s", result.stdout)
	}
	help := runCommand(t, testProject(&journal{}), setup{arguments: []string{"test", "--help"}})
	expectExit(t, help, 0)
	for _, says := range []string{"steward test [<tier> [<package>...]] [flags]", "Tiers it holds: unit, integration, web-browser, deployed.", "--environment <name>", "--all"} {
		if !strings.Contains(help.stdout, says) {
			t.Errorf("test's help doesn't say %q:\n%s", says, help.stdout)
		}
	}
}

// TestADeployedStepReachesTheDeploymentNamed hands every program a Deployed step runs the deployment --environment
// named in STEWARD_DEPLOYED_ENVIRONMENT, Test when none was named, over one the box set, and the program of any other
// tier's step none, even the one the box set.
func TestADeployedStepReachesTheDeploymentNamed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		arguments []string
		said      string
		variable  string
	}{
		{arguments: []string{"test", "deployed"}, said: "Test", variable: "STEWARD_DEPLOYED_ENVIRONMENT=Test"},
		{arguments: []string{"test", "deployed", "--environment", "Staging"}, said: "Staging", variable: "STEWARD_DEPLOYED_ENVIRONMENT=Staging"},
		{arguments: []string{"test", "deployed", "--environment", "Local"}, said: "Local", variable: "STEWARD_DEPLOYED_ENVIRONMENT=Local"},
		{arguments: []string{"test", "unit"}},
	} {
		t.Run(strings.Join(row.arguments, " "), func(t *testing.T) {
			t.Parallel()
			fake := &fakeTools{does: func(context.Context, steward.ToolCommand) (steward.ToolExit, error) { return steward.ToolExit{}, nil }}
			said := make(chan string, 2)
			runsTool := func(stepContext *steward.Context) error {
				said <- stepContext.DeployedEnvironment()
				_, failure := stepContext.RunTool(steward.Tool{Name: "reach"})
				return failure
			}
			project := testProject(&journal{})
			project.Verify.Steps[1].Run = runsTool
			project.TestSteps[1].Run = runsTool
			result := runCommand(t, project, setup{arguments: row.arguments, tools: fake.runner(),
				variables: map[string]string{"STEWARD_DEPLOYED_ENVIRONMENT": "Production"}})
			expectExit(t, result, 0)
			select {
			case got := <-said:
				if got != row.said {
					t.Errorf("the step reaches %q, want %q", got, row.said)
				}
			default:
				t.Fatalf("the step never ran:\n%s", result.stderr)
			}
			commands := fake.commands()
			if len(commands) != 1 {
				t.Fatalf("ran %d programs, want 1", len(commands))
			}
			reached := slices.DeleteFunc(slices.Clone(commands[0].Variables), func(variable string) bool {
				return !strings.HasPrefix(variable, "STEWARD_DEPLOYED_ENVIRONMENT=")
			})
			want := []string{}
			if row.variable != "" {
				want = []string{row.variable}
			}
			if !slices.Equal(reached, want) {
				t.Errorf("the program was handed %v, want %v", reached, want)
			}
		})
	}
}

// TestATestOfOneTierTakesPackages hands a step of the tier named the packages after it, each read as a directory
// relative to the root, a `_test.go` file read as its own, and says each one's rerun line through the project's launch
// words, `go tool steward` when it names none, quoting a word a shell would split.
func TestATestOfOneTierTakesPackages(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		launch   []string
		packages []string
		reruns   []string
	}{
		{name: "TheGoTool", packages: []string{"./source/report", "./source/odd name", "."},
			reruns: []string{"go tool steward test unit ./source/report", "go tool steward test unit './source/odd name'", "go tool steward test unit ."}},
		{name: "ItsOwnLaunch", launch: []string{"./steward"}, packages: []string{"./source/report", "./source/odd name", "."},
			reruns: []string{"./steward test unit ./source/report", "./steward test unit './source/odd name'", "./steward test unit ."}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			directory := t.TempDir()
			for _, made := range []string{"source/report", "source/odd name"} {
				if failure := os.MkdirAll(filepath.Join(directory, made), 0o755); failure != nil {
					t.Fatal(failure)
				}
			}
			seen := make(chan []string, 1)
			reruns := make(chan []string, 1)
			project := testProject(&journal{})
			project.Launch = row.launch
			project.Verify.Steps[1].Run = func(stepContext *steward.Context) error {
				seen <- stepContext.Packages()
				lines := []string{}
				for _, named := range stepContext.Packages() {
					lines = append(lines, stepContext.TestRerun(named))
				}
				reruns <- lines
				return nil
			}
			result := runCommand(t, project, setup{directory: directory,
				arguments: []string{"test", "unit", "source/report/report_test.go", "./source/odd name/", "."}})
			expectExit(t, result, 0)
			if got := answeredPackages(t, seen, result); !slices.Equal(got, row.packages) {
				t.Errorf("the step was handed %q, want %q", got, row.packages)
			}
			if got := answeredPackages(t, reruns, result); !slices.Equal(got, row.reruns) {
				t.Errorf("the reruns are %q, want %q", got, row.reruns)
			}
		})
	}
	bare := make(chan []string, 1)
	project := testProject(&journal{})
	project.Verify.Steps[1].Run = func(stepContext *steward.Context) error {
		bare <- stepContext.Packages()
		return nil
	}
	result := runCommand(t, project, setup{arguments: []string{"test"}})
	if got := answeredPackages(t, bare, result); got != nil {
		t.Errorf("a bare test hands the step the packages %q, want none", got)
	}
}

// answeredPackages is what a step handed on, read once its run has ended, failing the test when the step never ran.
func answeredPackages(t *testing.T, answers <-chan []string, result ran) []string {
	t.Helper()
	select {
	case answer := <-answers:
		return answer
	default:
		t.Fatalf("the step never answered; the run exited %d saying:\n%s", result.exit, result.stderr)
		return nil
	}
}

// TestATestStepsVerdictAnswersVerifyAndTest keeps the green verdict of a tiered step a verify ran, under a key holding
// no command line, which the same step's run under `steward test unit` replays, while a step that runs no tests by tier
// keeps its command line; a test asked for a package alone replays nothing.
func TestATestStepsVerdictAnswersVerifyAndTest(t *testing.T) {
	t.Parallel()
	tree := newStepVerdictTree(t)
	kept := &journal{}
	lint := step(kept, "Lint", report.PhaseCheck, nil)
	lint.Reads = &steward.StepReads{Files: []string{"source/**"}}
	unit := tieredStep(kept, "UnitTests", steward.TierUnit, nil)
	unit.Reads = &steward.StepReads{Files: []string{"source/**"}}
	project := steward.Project{Name: "example", Verify: &steward.Command{Steps: []steward.Step{lint, unit}}}
	expectExit(t, tree.verify(project, nil, fakeClockStart), 0)
	verdicts := keptStepVerdicts(t, tree.store())
	if len(verdicts) != 2 {
		t.Fatalf("verify kept %d step verdicts, want 2", len(verdicts))
	}
	for _, verdict := range verdicts {
		holdsCommand := slices.Contains(verdict.Inputs, "command Verify")
		if tiered := strings.Contains(verdict.Subject, "UnitTests"); holdsCommand == tiered {
			t.Errorf("%s's key holds a command line: %t\n  %s", verdict.Subject, holdsCommand, strings.Join(verdict.Inputs, "\n  "))
		}
	}

	tested := runCommand(t, project, setup{arguments: []string{"test", "unit", "--report", "Log"}, directory: tree.root,
		stepVerdicts: tree.keeper(), clock: fakeClockFrom(fakeClockStart.Add(time.Minute))})
	expectExit(t, tested, 0)
	expectReport(t, readLog(t, tested), "Begin Test", "Ended UnitTests Replayed", "End Passed")

	named := runCommand(t, project, setup{arguments: []string{"test", "unit", "source", "--report", "Log"}, directory: tree.root,
		stepVerdicts: tree.keeper(), clock: fakeClockFrom(fakeClockStart.Add(2 * time.Minute))})
	expectExit(t, named, 0)
	expectReport(t, readLog(t, named), "Begin Test", "Started UnitTests", "Ended UnitTests Passed", "End Passed")
	if got := kept.list(); !slices.Equal(got, []string{"Lint", "UnitTests", "UnitTests"}) {
		t.Errorf("ran %v, want Lint and UnitTests under verify, and UnitTests again under a test of a package alone", got)
	}
}

// TestATestStepSaysItsEnd writes the step's four counts and says one line of them, then its ten slowest units, slowest
// first, colored by their seconds on a terminal and plain off one.
func TestATestStepSaysItsEnd(t *testing.T) {
	t.Parallel()
	units := []steward.TimedUnit{}
	for index, seconds := range []float64{1, 40, 2, 6, 3, 4, 0.5, 7, 8, 9, 10, 0.25} {
		units = append(units, steward.TimedUnit{Name: "./package/" + string(rune('a'+index)), Seconds: seconds})
	}
	endsTests := func(stepContext *steward.Context) error {
		return stepContext.TestsEnded(steward.TestsEnded{Passed: 12, Failed: 1, Skipped: 2, Replayed: 30, Units: units})
	}
	project := testProject(&journal{})
	project.Verify.Steps[1].Run = endsTests
	plain := runCommand(t, project, setup{arguments: []string{"test", "unit", "--report", "Log"}})
	expectExit(t, plain, 0)
	expectReport(t, readLog(t, plain), "Begin Test", "Started UnitTests", "Count TestsPassed 12", "Count TestsFailed 1",
		"Count TestsSkipped 2", "Count TestsReplayed 30", "Ended UnitTests Passed", "Ended IntegrationTests Skipped",
		"Ended WebBrowser Skipped", "Ended Deployed Skipped", "End Passed")
	said := "UnitTests: 12 passed, 1 failed, 2 skipped, 30 replayed in 0.5s\n" +
		"    40.00s ./package/b\n    10.00s ./package/k\n     9.00s ./package/j\n     8.00s ./package/i\n" +
		"     7.00s ./package/h\n     6.00s ./package/d\n     4.00s ./package/f\n     3.00s ./package/e\n" +
		"     2.00s ./package/c\n     1.00s ./package/a\n"
	if !strings.Contains(plain.stdout, said) || strings.Contains(plain.stdout, "./package/g") {
		t.Errorf("standard output doesn't say, and only say of the units:\n%s\nit says:\n%s", said, plain.stdout)
	}
	terminal := runCommand(t, project, setup{arguments: []string{"test", "unit"}, terminal: true})
	expectExit(t, terminal, 0)
	for _, colored := range []string{"\x1b[31m    40.00s ./package/b\x1b[0m\n", "\x1b[33m     6.00s ./package/d\x1b[0m\n", "\x1b[90m     4.00s ./package/f\x1b[0m\n"} {
		if !strings.Contains(terminal.stdout, colored) {
			t.Errorf("a terminal isn't told %q:\n%s", colored, terminal.stdout)
		}
	}
}

// TestAFailedTestIsSaidInFull says a Failure naming its test on standard error with where it failed, what the case
// printed and its rerun line, while a Failure naming no test says its message and rerun alone.
func TestAFailedTestIsSaidInFull(t *testing.T) {
	t.Parallel()
	project := testProject(&journal{})
	project.Verify.Steps[1].Run = func(stepContext *steward.Context) error {
		return stepContext.Fail(report.Failure{Test: new("TestGreets"), File: new("greeting/greeting_test.go"), Line: new(uint64(12)),
			Message: "TestGreets failed in ./greeting", Lines: []string{"want hello, got goodbye", "--- FAIL: TestGreets"},
			Rerun: new(stepContext.TestRerun("./greeting"))})
	}
	result := runCommand(t, project, setup{arguments: []string{"test", "unit"}})
	expectExit(t, result, 1)
	said := "steward test: UnitTests failed: TestGreets failed in ./greeting\n  at greeting/greeting_test.go:12\n" +
		"    want hello, got goodbye\n    --- FAIL: TestGreets\n  rerun it alone: go tool steward test unit ./greeting\n"
	if !strings.Contains(result.stderr, said) {
		t.Errorf("standard error doesn't say:\n%s\nit says:\n%s", said, result.stderr)
	}
	project.Verify.Steps[1].Run = func(stepContext *steward.Context) error {
		return stepContext.Fail(report.Failure{Message: "the build failed", Lines: []string{"main.go:3: undefined: reader"}})
	}
	untested := runCommand(t, project, setup{arguments: []string{"test", "unit"}})
	expectExit(t, untested, 1)
	if strings.Contains(untested.stderr, "undefined: reader") {
		t.Errorf("a Failure naming no test says its lines on standard error:\n%s", untested.stderr)
	}
}
