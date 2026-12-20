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
// withoutTests names it. It notes each go test's directory, relative to the root, and the arguments it was handed.
type moduleTools struct {
	root         string
	packages     map[string][]string
	failing      map[string]string
	replayed     map[string]bool
	withoutTests map[string]bool
	mutex        sync.Mutex
	tested       []string
	arguments    [][]string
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
				return tools.test(module, command.StandardOutput), nil
			}
			return steward.ToolExit{Code: 2}, nil
		},
	}
}

// test writes go test -json's events for one module's packages, and answers how go test would exit. Each package
// runs one test, which passes with a subtest that passes or fails where failing names it, and skips another.
func (tools *moduleTools) test(module string, output io.Writer) steward.ToolExit {
	exit := steward.ToolExit{}
	for _, importPath := range tools.packages[module] {
		if tools.withoutTests[importPath] {
			_, _ = fmt.Fprintf(output, `{"Action":"skip","Package":%q,"Elapsed":0}`+"\n", importPath)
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

// TestTheTestsOfEveryModuleRun runs the Tests step over a workspace of two modules, the library's at the root and the
// steward's own under command/steward, where a test of the steward's fails: go test runs in both modules' directories,
// and the steward's failing test fails the step, named by its package and rerun from the root in its own module. The
// step counts every test of the packages that ran under the standard counts, a subtest and the test holding it each
// one, and of source/report, whose result go's test cache replayed, each test its kept run passed as replayed and
// none as passed or skipped.
func TestTheTestsOfEveryModuleRun(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	files := map[string]string{
		"go.work":                "go 1.27\n\nuse (\n\t.\n\t./command/steward\n)\n",
		"go.mod":                 "module github.com/system-inc/steward-go\n\ngo 1.27\n",
		"command/steward/go.mod": "module github.com/system-inc/steward-go/command/steward\n\ngo 1.27\n",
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
			".":               {"github.com/system-inc/steward-go/source/steward", "github.com/system-inc/steward-go/source/report"},
			"command/steward": {"github.com/system-inc/steward-go/command/steward"},
		},
		failing:  map[string]string{"github.com/system-inc/steward-go/command/steward": "TestRed"},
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
	if failure != nil || read.Answer != report.AnswerRead {
		t.Fatalf("the report doesn't read: %v %v\n%s", failure, read.Refusal, standardError.String())
	}
	if exit != 1 {
		t.Errorf("exited %d, want 1 for the steward's failing test\n%s", exit, standardError.String())
	}
	if !slices.Equal(tools.tested, []string{".", "command/steward"}) {
		t.Errorf("go test ran in %q, want both modules", tools.tested)
	}
	var objects []string
	for _, object := range read.Objects {
		objects = append(objects, string(object.Text))
	}
	for _, want := range []string{
		`{"type":"UnitEnded","step":"Tests","name":"source/steward","outcome":"Passed","seconds":0.2}`,
		`{"type":"UnitEnded","step":"Tests","name":"source/report","outcome":"Replayed","seconds":0.2}`,
		`{"type":"UnitEnded","step":"Tests","name":"command/steward","outcome":"Failed","seconds":0.2}`,
		// The steward's own test, said by its package relative to the root and rerun from the root in its module.
		`{"type":"Failure","step":"Tests","where":"command/steward","test":"TestRed","message":"TestRed failed",` +
			`"rerun":"go -C command/steward test -race -run '^TestRed$' ."}`,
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
