package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// moduleTools is a ToolRunner that starts nothing: go list answers the packages of the module whose directory it runs
// in, and go test answers the events of that module's packages, a test failing where failing names one, a package's
// result replayed from go's test cache where replayed names it, and a package skipped for holding no test file where
// withoutTests names it, and node's test runner answers that the launcher's tests passed. It notes each go test's
// directory, relative to the root, and the arguments it was handed.
type moduleTools struct {
	root         string
	packages     map[string][]string
	failing      map[string]string
	replayed     map[string]bool
	withoutTests map[string]bool
	// timedOut names the packages whose process timed out with TestHolds still running, as go test says it.
	timedOut  map[string]bool
	mutex     sync.Mutex
	tested    []string
	arguments [][]string
}

func (tools *moduleTools) runner() steward.ToolRunner {
	return steward.ToolRunner{
		Find: func(name string) (string, error) { return "/fake/bin/" + name, nil },
		Run: func(cancel context.Context, command steward.ToolCommand) (steward.ToolExit, error) {
			module, failure := filepath.Rel(tools.root, command.Directory)
			if failure != nil {
				return steward.ToolExit{}, failure
			}
			module = filepath.ToSlash(module)
			switch command.Arguments[0] {
			case "list":
				for _, importPath := range tools.packages[module] {
					_, _ = fmt.Fprintln(command.StandardOutput, importPath)
				}
				return steward.ToolExit{}, nil
			case "test":
				tools.mutex.Lock()
				tools.tested = append(tools.tested, module)
				tools.arguments = append(tools.arguments, slices.Clone(command.Arguments))
				tools.mutex.Unlock()
				return tools.test(module, command.Arguments, command.StandardOutput), nil
			case "--test":
				return steward.ToolExit{}, nil
			}
			return steward.ToolExit{Code: 2}, nil
		},
	}
}

// test writes go test -json's events for the packages of one module go test was handed among its arguments, and
// answers how go test would exit. Each package runs one test, which passes with a subtest that passes or fails where
// failing names it, and skips another.
func (tools *moduleTools) test(module string, arguments []string, output io.Writer) steward.ToolExit {
	exit := steward.ToolExit{}
	for _, importPath := range tools.packages[module] {
		if !slices.Contains(arguments, importPath) {
			continue
		}
		if tools.withoutTests[importPath] {
			_, _ = fmt.Fprintf(output, `{"Action":"skip","Package":%q,"Elapsed":0}`+"\n", importPath)
			continue
		}
		if tools.timedOut[importPath] {
			_, _ = fmt.Fprintf(output, `{"Action":"run","Package":%q,"Test":"TestHolds"}`+"\n", importPath)
			for _, line := range append([]string{"panic: test timed out after 10m0s", "\trunning tests:", "\t\tTestHolds (9m58s)"}, make([]string, 40)...) {
				_, _ = fmt.Fprintf(output, `{"Action":"output","Package":%q,"Test":"TestHolds","Output":%q}`+"\n", importPath, line+"\n")
			}
			_, _ = fmt.Fprintf(output, `{"Action":"fail","Package":%q,"Elapsed":600}`+"\n", importPath)
			exit.Code = 1
			continue
		}
		action := "pass"
		test := "TestHolds"
		if failing, found := tools.failing[importPath]; found {
			action = "fail"
			test = failing
			exit.Code = 1
		}
		_, _ = fmt.Fprintf(output, `{"Action":"run","Package":%q,"Test":%q}`+"\n", importPath, test)
		if action == "pass" {
			_, _ = fmt.Fprintf(output, `{"Action":"pass","Package":%q,"Test":%q,"Elapsed":0}`+"\n", importPath,
				test+"/inner")
		}
		_, _ = fmt.Fprintf(output, `{"Action":%q,"Package":%q,"Test":%q,"Elapsed":0.1}`+"\n", action, importPath, test)
		_, _ = fmt.Fprintf(output, `{"Action":"skip","Package":%q,"Test":"TestWaits","Elapsed":0}`+"\n", importPath)
		if tools.replayed[importPath] {
			_, _ = fmt.Fprintf(output, `{"Action":"output","Package":%q,"Output":"ok  \t%s\t(cached)\n"}`+"\n",
				importPath, importPath)
		}
		_, _ = fmt.Fprintf(output, `{"Action":%q,"Package":%q,"Elapsed":0.2}`+"\n", action, importPath)
	}
	return exit
}

// TestATimedOutPackageSaysWhichTestWasRunning runs the Tests step over a module whose test binary times out: go files the
// panic under a test still running, which never ends, and the package's Failure says it, naming that test.
func TestATimedOutPackageSaysWhichTestWasRunning(t *testing.T) {
	t.Parallel()
	const library = "github.com/system-inc/steward-go"
	root := t.TempDir()
	if failure := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module "+library+"\n\ngo 1.27\n"), 0o644); failure != nil {
		t.Fatal(failure)
	}
	tools := &moduleTools{root: root, packages: map[string][]string{".": {library + "/source/steward"}},
		timedOut: map[string]bool{library + "/source/steward": true}}
	single := steward.Project{Name: "steward-go", Verify: &steward.Command{Steps: []steward.Step{{Name: "Tests", Phase: report.PhaseTest, Run: runTests}}}}
	var standardOutput, standardError bytes.Buffer
	exit := steward.Run(single, []string{"verify", "--report", "Log"}, steward.Environment{
		StandardOutput: &standardOutput, StandardError: &standardError, Variables: map[string]string{}, WorkingDirectory: root,
		Now:   func() time.Time { return time.Date(2026, time.December, 22, 12, 0, 0, 0, time.UTC) },
		Tools: tools.runner(), TemporaryDirectory: t.TempDir(),
	})
	read, failure := report.ReadLog(strings.NewReader(standardOutput.String()), report.ReadOptions{Exit: &exit})
	if failure != nil || read.Kind != report.ResultRead || exit != 1 {
		t.Fatalf("exited %d, and the report reads %v %v\n%s", exit, failure, read.Refusal, standardError.String())
	}
	for _, each := range read.Objects {
		if failed, isFailure := each.Object.(report.Failure); isFailure {
			if len(failed.Lines) < 3 || failed.Lines[0] != "panic: test timed out after 10m0s" || !strings.Contains(failed.Lines[2], "TestHolds (9m58s)") {
				t.Errorf("the Failure doesn't say which test was running: %q", failed.Lines)
			}
			return
		}
	}
	t.Error("the report holds no Failure")
}

// TestTheTestsOfEveryModuleRun runs the Tests step over a workspace of two modules, the library's at the root and one
// under tools, where a test of the second's fails: go test runs in both modules' directories, and the second's failing
// test fails the step, named by its package and rerun from the root in its own module. The
// step counts every test of the packages that ran under the standard counts, a subtest and the test holding it each
// one, and of source/report, whose result go's test cache replayed, each test its kept run passed as replayed and
// none as passed or skipped.
func TestTheTestsOfEveryModuleRun(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	files := map[string]string{
		"go.work":      "go 1.27\n\nuse (\n\t.\n\t./tools\n)\n",
		"go.mod":       "module github.com/system-inc/steward-go\n\ngo 1.27\n",
		"tools/go.mod": "module github.com/system-inc/steward-go/tools\n\ngo 1.27\n",
	}
	for name, content := range files {
		if failure := os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o755); failure != nil {
			t.Fatal(failure)
		}
		if failure := os.WriteFile(filepath.Join(root, name), []byte(content), 0o644); failure != nil {
			t.Fatal(failure)
		}
	}
	tools := &moduleTools{
		root: root,
		packages: map[string][]string{
			".":     {"github.com/system-inc/steward-go/source/steward", "github.com/system-inc/steward-go/source/report"},
			"tools": {"github.com/system-inc/steward-go/tools"},
		},
		failing:  map[string]string{"github.com/system-inc/steward-go/tools": "TestRed"},
		replayed: map[string]bool{"github.com/system-inc/steward-go/source/report": true},
	}
	single := steward.Project{Name: "steward-go", Verify: &steward.Command{Steps: []steward.Step{{Name: "Tests", Phase: report.PhaseTest, Run: runTests}}}}
	var standardOutput, standardError bytes.Buffer
	exit := steward.Run(single, []string{"verify", "--report", "Log"}, steward.Environment{
		StandardOutput:     &standardOutput,
		StandardError:      &standardError,
		Variables:          map[string]string{},
		WorkingDirectory:   root,
		Now:                func() time.Time { return time.Date(2026, time.December, 6, 12, 0, 0, 0, time.UTC) },
		Tools:              tools.runner(),
		TemporaryDirectory: t.TempDir(),
	})
	read, failure := report.ReadLog(strings.NewReader(standardOutput.String()), report.ReadOptions{Exit: &exit})
	if failure != nil || read.Kind != report.ResultRead {
		t.Fatalf("the report doesn't read: %v %v\n%s", failure, read.Refusal, standardError.String())
	}
	if exit != 1 {
		t.Errorf("exited %d, want 1 for the failing test under tools\n%s", exit, standardError.String())
	}
	if !slices.Equal(tools.tested, []string{".", "tools"}) {
		t.Errorf("go test ran in %q, want both modules", tools.tested)
	}
	var objects []string
	for _, object := range read.Objects {
		objects = append(objects, string(object.Text))
	}
	for _, want := range []string{
		`{"type":"UnitEnded","step":"Tests","name":"source/steward","outcome":"Passed","seconds":0.2}`,
		`{"type":"UnitEnded","step":"Tests","name":"source/report","outcome":"Replayed","seconds":0.2}`,
		`{"type":"UnitEnded","step":"Tests","name":"tools","outcome":"Failed","seconds":0.2}`,
		// The second module's test, said by its package relative to the root and rerun from the root in its module.
		`{"type":"Failure","step":"Tests","where":"tools","test":"TestRed","message":"TestRed failed",` +
			`"rerun":"go -C tools test -race -run '^TestRed$' ."}`,
		`{"type":"Count","name":"TestsPassed","value":2,"step":"Tests"}`,
		`{"type":"Count","name":"TestsFailed","value":1,"step":"Tests"}`,
		`{"type":"Count","name":"TestsSkipped","value":2,"step":"Tests"}`,
		`{"type":"Count","name":"TestsReplayed","value":2,"step":"Tests"}`,
	} {
		if !slices.Contains(objects, want) {
			t.Errorf("the report doesn't hold %s\n%s", want, strings.Join(objects, "\n"))
		}
	}
}

// TestAWholeRunReplaysNoTest runs the Tests step of a module under each run reason with STEWARD_REPLAY Kept: Warm and
// ReleaseCandidate judge everything whole, so their go test is given -count=1 and go's test cache replays nothing,
// while Local and Integrate leave go its cache.
func TestAWholeRunReplaysNoTest(t *testing.T) {
	t.Parallel()
	for _, given := range []struct {
		runReason report.RunReason
		countOnce bool
	}{
		{report.RunReasonWarm, true},
		{report.RunReasonReleaseCandidate, true},
		{report.RunReasonLocal, false},
		{report.RunReasonIntegrate, false},
	} {
		t.Run(string(given.runReason), func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			if failure := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module github.com/system-inc/steward-go\n\ngo 1.27\n"), 0o644); failure != nil {
				t.Fatal(failure)
			}
			tools := &moduleTools{root: root, packages: map[string][]string{".": {"github.com/system-inc/steward-go/source/report"}}}
			single := steward.Project{Name: "steward-go", Verify: &steward.Command{Steps: []steward.Step{{Name: "Tests", Phase: report.PhaseTest, Run: runTests}}}}
			var standardOutput, standardError bytes.Buffer
			exit := steward.Run(single, []string{"verify", "--report", "Log"}, steward.Environment{
				StandardOutput:     &standardOutput,
				StandardError:      &standardError,
				Variables:          map[string]string{"STEWARD_RUN_REASON": string(given.runReason), "STEWARD_REPLAY": "Kept"},
				WorkingDirectory:   root,
				Now:                func() time.Time { return time.Date(2026, time.December, 6, 12, 0, 0, 0, time.UTC) },
				Tools:              tools.runner(),
				TemporaryDirectory: t.TempDir(),
			})
			if exit != 0 || len(tools.arguments) != 1 {
				t.Fatalf("exited %d after %d go tests, want 0 after 1\n%s", exit, len(tools.arguments), standardError.String())
			}
			if counted := slices.Contains(tools.arguments[0], "-count=1"); counted != given.countOnce {
				t.Errorf("go test ran with -count=1 %t, want %t: %q", counted, given.countOnce, tools.arguments[0])
			}
		})
	}
}

// TestATestOfTheUnitTierRunsThePackagesNamed runs this steward's Tests and Launcher steps, both of the unit tier, as
// `go tool steward test unit <package>...` does: go test runs only the packages named, each in the module whose directory is
// its longest prefix, with -count=1, a failing test's rerun is that command for its package, and the step's end says
// each package that ran with its seconds. The launcher's tests run only when its directory is named, and the step skips
// otherwise, saying so. A package no module lists is refused, naming it.
func TestATestOfTheUnitTierRunsThePackagesNamed(t *testing.T) {
	t.Parallel()
	const (
		library     = "github.com/system-inc/steward-go"
		toolsModule = "github.com/system-inc/steward-go/tools"
	)
	for _, row := range []struct {
		name     string
		packages []string
		exit     int
		// tested are the packages each go test was handed, by its module's directory.
		tested   map[string][]string
		says     []string
		launcher report.StepOutcome
	}{
		{name: "APackageOfEachModule", packages: []string{"./source/report", "./tools"}, exit: 1,
			tested: map[string][]string{".": {library + "/source/report"}, "tools": {toolsModule}},
			says: []string{"Tests: 2 passed, 1 failed, 2 skipped, 0 replayed in ", "     0.20s source/report\n", "     0.20s tools\n",
				"rerun it alone: go tool steward test unit ./tools\n",
				"Launcher Skipped 0.0s, none of the packages named is ./source/release, which holds release's npm launcher tests"},
			launcher: report.StepSkipped},
		{name: "TheLaunchersDirectory", packages: []string{"./source/release"},
			tested: map[string][]string{".": {library + "/source/release"}}, launcher: report.StepPassed},
		{name: "APackageNoModuleLists", packages: []string{"./example"}, exit: 2,
			says:     []string{"the package ./example holds no Go package of module . that this step tests"},
			launcher: report.StepSkipped},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			files := map[string]string{
				"go.work":             "go 1.27\n\nuse (\n\t.\n\t./tools\n)\n",
				"go.mod":              "module " + library + "\n\ngo 1.27\n",
				"tools/go.mod":        "module " + toolsModule + "\n\ngo 1.27\n",
				"source/report/r.go":  "package report\n",
				"source/release/r.go": "package release\n",
				"example/e.go":        "package example\n",
			}
			for name, content := range files {
				if failure := os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o755); failure != nil {
					t.Fatal(failure)
				}
				if failure := os.WriteFile(filepath.Join(root, name), []byte(content), 0o644); failure != nil {
					t.Fatal(failure)
				}
			}
			tools := &moduleTools{
				root: root,
				packages: map[string][]string{
					".":     {library + "/source/release", library + "/source/report", library + "/source/steward"},
					"tools": {toolsModule},
				},
				failing: map[string]string{toolsModule: "TestRed"},
			}
			tiered := steward.Project{Name: "steward-go", Verify: &steward.Command{Steps: []steward.Step{
				{Name: "Tests", Phase: report.PhaseTest, Tier: steward.TierUnit, Run: runTests},
				{Name: "Launcher", Phase: report.PhaseTest, Tier: steward.TierUnit, Run: runLauncherTests},
			}}}
			var standardOutput, standardError bytes.Buffer
			// --all runs Launcher past the failing test, so it says why it skips.
			exit := steward.Run(tiered, append([]string{"test", "unit", "--all", "--report", "Log"}, row.packages...), steward.Environment{
				StandardOutput:     &standardOutput,
				StandardError:      &standardError,
				Variables:          map[string]string{},
				WorkingDirectory:   root,
				Now:                func() time.Time { return time.Date(2026, time.December, 6, 12, 0, 0, 0, time.UTC) },
				Tools:              tools.runner(),
				TemporaryDirectory: t.TempDir(),
			})
			read, failure := report.ReadLog(strings.NewReader(standardOutput.String()), report.ReadOptions{Exit: &exit})
			if failure != nil || read.Kind != report.ResultRead {
				t.Fatalf("the report doesn't read: %v %v\n%s", failure, read.Refusal, standardError.String())
			}
			if exit != row.exit {
				t.Errorf("exited %d, want %d\n%s", exit, row.exit, standardError.String())
			}
			tested := map[string][]string{}
			for index, module := range tools.tested {
				arguments := tools.arguments[index]
				if !slices.Contains(arguments, "-count=1") {
					t.Errorf("go test in %s ran without -count=1: %q", module, arguments)
				}
				tested[module] = arguments[slices.Index(arguments, "-count=1")+1:]
			}
			if fmt.Sprint(tested) != fmt.Sprint(row.tested) && !(len(tested) == 0 && row.tested == nil) {
				t.Errorf("go test was handed %v, want %v", tested, row.tested)
			}
			said := standardOutput.String() + standardError.String()
			for _, says := range row.says {
				if !strings.Contains(said, says) {
					t.Errorf("the run doesn't say %q:\n%s", says, said)
				}
			}
			for _, object := range read.Objects {
				if ended, isEnded := object.Object.(report.StepEnded); isEnded && ended.Name == "Launcher" && ended.Outcome != row.launcher {
					t.Errorf("Launcher ended %s, want %s", ended.Outcome, row.launcher)
				}
			}
		})
	}
}
