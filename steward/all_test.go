package main

import (
	"bytes"
	"context"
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

// TestTheTestsStopAtTheFirstFailingModule runs the Tests step over a workspace of two modules whose root module's test
// fails. Without --all the step stops there: go test never runs in tools, the second, whose package is a Skipped unit
// saying the run stopped at its first failure. With --all, or with the packages named, both modules are tested. The root's
// package with no test file
// is Skipped saying so.
func TestTheTestsStopAtTheFirstFailingModule(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		arguments []string
		tested    []string
		unit      string
	}{
		{
			name:      "FailFast",
			arguments: []string{"verify", "--report", "Log"},
			tested:    []string{"."},
			unit:      `{"type":"UnitEnded","step":"Tests","name":"tools","outcome":"Skipped","seconds":0,"reason":"not run: the run stopped at its first failure"}`,
		},
		{
			name:      "All",
			arguments: []string{"verify", "--all", "--report", "Log"},
			tested:    []string{".", "tools"},
			unit:      `{"type":"UnitEnded","step":"Tests","name":"tools","outcome":"Passed","seconds":0.2}`,
		},
		{
			name:      "PackagesNamed",
			arguments: []string{"test", "unit", "--report", "Log", "./source/steward", "./source/empty", "./tools"},
			tested:    []string{".", "tools"},
			unit:      `{"type":"UnitEnded","step":"Tests","name":"tools","outcome":"Passed","seconds":0.2}`,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			files := map[string]string{
				"source/steward/s.go": "package steward\n",
				"source/empty/e.go":   "package empty\n",
				"go.work":             "go 1.27\n\nuse (\n\t.\n\t./tools\n)\n",
				"go.mod":              "module github.com/system-inc/steward-go\n\ngo 1.27\n",
				"tools/go.mod":        "module github.com/system-inc/steward-go/tools\n\ngo 1.27\n",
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
					".":     {"github.com/system-inc/steward-go/source/steward", "github.com/system-inc/steward-go/source/empty"},
					"tools": {"github.com/system-inc/steward-go/tools"},
				},
				failing:      map[string]string{"github.com/system-inc/steward-go/source/steward": "TestRed"},
				withoutTests: map[string]bool{"github.com/system-inc/steward-go/source/empty": true},
			}
			single := steward.Project{Name: "steward-go", Verify: &steward.Command{Steps: []steward.Step{{Name: "Tests", Phase: report.PhaseTest, Tier: steward.TierUnit, Run: runTests}}}}
			var standardOutput, standardError bytes.Buffer
			exit := steward.Run(single, row.arguments, steward.Environment{
				StandardOutput:     &standardOutput,
				StandardError:      &standardError,
				Variables:          map[string]string{},
				WorkingDirectory:   root,
				Now:                func() time.Time { return time.Date(2026, time.December, 20, 12, 0, 0, 0, time.UTC) },
				Tools:              tools.runner(),
				TemporaryDirectory: t.TempDir(),
			})
			read, failure := report.ReadLog(strings.NewReader(standardOutput.String()), report.ReadOptions{Exit: &exit})
			if failure != nil || read.Kind != report.ResultRead {
				t.Fatalf("the report doesn't read: %v %v\n%s", failure, read.Refusal, standardError.String())
			}
			if exit != 1 {
				t.Errorf("exited %d, want 1 for the root module's failing test\n%s", exit, standardError.String())
			}
			if !slices.Equal(tools.tested, row.tested) {
				t.Errorf("go test ran in %q, want %q", tools.tested, row.tested)
			}
			var objects []string
			for _, object := range read.Objects {
				objects = append(objects, string(object.Text))
			}
			// A package with no test file says so either way.
			empty := `{"type":"UnitEnded","step":"Tests","name":"source/empty","outcome":"Skipped","seconds":0,"reason":"not run: the package has no test files"}`
			for _, want := range []string{row.unit, empty} {
				if !slices.Contains(objects, want) {
					t.Errorf("the report doesn't hold %s\n%s", want, strings.Join(objects, "\n"))
				}
			}
		})
	}
}

// TestTheExampleStepHandsAllOn launches the example's verify with --all when this run was given it, and the rerun of
// its failure carries it too.
func TestTheExampleStepHandsAllOn(t *testing.T) {
	t.Parallel()
	const wantRerun = `GOWORK="$PWD/example.go.work" go -C example tool steward verify --all`
	var launched []steward.ToolCommand
	tools := steward.ToolRunner{
		Find: func(name string) (string, error) { return "/fake/bin/" + name, nil },
		Run: func(_ context.Context, command steward.ToolCommand) (steward.ToolExit, error) {
			launched = append(launched, command)
			_, _ = fmt.Fprintln(command.StandardError, exampleSays)
			return steward.ToolExit{Code: 1}, nil
		},
	}
	single := steward.Project{Name: "steward-go", Verify: &steward.Command{Steps: []steward.Step{
		{Name: "Example", Phase: report.PhaseTest, Run: verifyExample},
	}}}
	var standardOutput, standardError bytes.Buffer
	exit := steward.Run(single, []string{"verify", "--all", "--report", "Log"}, steward.Environment{
		StandardOutput:     &standardOutput,
		StandardError:      &standardError,
		Variables:          map[string]string{},
		WorkingDirectory:   t.TempDir(),
		Now:                func() time.Time { return time.Date(2026, time.December, 20, 12, 0, 0, 0, time.UTC) },
		Tools:              tools,
		TemporaryDirectory: t.TempDir(),
	})
	if exit != 1 || len(launched) != 1 {
		t.Fatalf("exited %d after launching %d programs, want 1 after the one go\n%s", exit, len(launched), standardError.String())
	}
	if got := strings.Join(launched[0].Arguments, " "); got != "tool steward verify --all --report Log" {
		t.Errorf("launched go %s, want go tool steward verify --all --report Log", got)
	}
	read, failure := report.ReadLog(strings.NewReader(standardOutput.String()), report.ReadOptions{Exit: &exit})
	if failure != nil || read.Kind != report.ResultRead {
		t.Fatalf("the report doesn't read: %v %v", failure, read.Refusal)
	}
	for _, object := range read.Objects {
		if said, isFailure := object.Object.(report.Failure); isFailure && (said.Rerun == nil || *said.Rerun != wantRerun) {
			t.Errorf("the Failure's rerun is %v, want %s", said.Rerun, wantRerun)
		}
	}
}
