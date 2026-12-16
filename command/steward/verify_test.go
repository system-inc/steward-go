package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// TestTheToolchainHoldsAGoOfAnotherVersion runs the Toolchain step alone against a go that reports a version: the
// version this steward judges with passes, and another is the box's gap, so the run is NotNow, 75, its step Skipped
// and saying both versions, never refused, since another box may hold the declared go. A box with no go on the path
// is NotNow too. A go that can't say its version is refused.
func TestTheToolchainHoldsAGoOfAnotherVersion(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		reports string
		exit    int
		found   bool
		outcome report.StepOutcome
		says    string
	}{
		{"the version judged with", "go" + goVersion, 0, true, report.StepPassed, ""},
		{"another version", "go1.26.0", 75, true, report.StepSkipped,
			"not now, said Toolchain: this steward judges with go " + goVersion + ", and the go on the path reports go1.26.0"},
		{"no go on the path", "", 75, false, report.StepSkipped, "not now, said Toolchain: go isn't on the path"},
		{"a go that can't say its version", "", 2, true, report.StepSkipped,
			"refused by Toolchain: go env GOVERSION failed"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			tools := steward.ToolRunner{
				Find: func(name string) (string, error) {
					if !row.found {
						return "", errors.New("not found")
					}
					return "/fake/bin/" + name, nil
				},
				Run: func(_ context.Context, command steward.ToolCommand) (steward.ToolExit, error) {
					if strings.Join(command.Arguments, " ") != "env GOVERSION" {
						return steward.ToolExit{Code: 2}, fmt.Errorf("go was asked %q", command.Arguments)
					}
					if row.reports == "" {
						return steward.ToolExit{Code: 1}, nil
					}
					_, _ = fmt.Fprintln(command.StandardOutput, row.reports)
					return steward.ToolExit{}, nil
				},
			}
			single := steward.Project{Name: "steward-go", Verify: &steward.Command{Steps: []steward.Step{
				{Name: "Toolchain", Phase: report.PhasePreflight, Run: checkToolchain},
			}}}
			var standardOutput, standardError bytes.Buffer
			exit := steward.Run(single, []string{"verify", "--report", "Log"}, steward.Environment{
				StandardOutput:     &standardOutput,
				StandardError:      &standardError,
				Variables:          map[string]string{},
				WorkingDirectory:   t.TempDir(),
				Now:                func() time.Time { return time.Date(2026, time.December, 16, 12, 0, 0, 0, time.UTC) },
				Tools:              tools,
				TemporaryDirectory: t.TempDir(),
			})
			read, failure := report.ReadLog(strings.NewReader(standardOutput.String()), report.ReadOptions{Exit: &exit})
			if failure != nil || read.Answer != report.AnswerRead {
				t.Fatalf("the report doesn't read: %v %v\n%s", failure, read.Refusal, standardError.String())
			}
			if exit != row.exit {
				t.Errorf("exited %d, want %d\n%s", exit, row.exit, standardError.String())
			}
			outcome := report.StepOutcome("")
			for _, object := range read.Objects {
				if ended, isEnded := object.Object.(report.StepEnded); isEnded && ended.Name == "Toolchain" {
					outcome = ended.Outcome
				}
			}
			if outcome != row.outcome {
				t.Errorf("the Toolchain step ended %q, want %s", outcome, row.outcome)
			}
			if !strings.Contains(standardError.String(), row.says) {
				t.Errorf("standard error doesn't say %q:\n%s", row.says, standardError.String())
			}
		})
	}
}
