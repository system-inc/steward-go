package main

import (
	"bytes"
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// exampleSays is what the example's steward says on standard error when its verify fails, as a fake go answers it.
const exampleSays = "steward verify: UnitTests failed: TestHelloGreetsByName failed in example.com/steward-example/greeting"

// TestTheExampleStepLaunchesTheExamplesOwnVerify runs the Example step alone against a go that starts nothing and
// answers as the example's steward would. It launches `go tool steward verify` in example/, the example's report dropped
// so it never stands beside this run's own, offline on the example's own workspace, with no `GOFLAGS` and none of this
// run's runner variables but STEWARD_REPLAY, which reads None when this run's does and Kept otherwise. The example's exit decides the step: 0
// passes, 75 holds the run NotNow, its unit Skipped saying the example's verify was held, and any other fails it with
// the example's own last lines and a rerun.
func TestTheExampleStepLaunchesTheExamplesOwnVerify(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		replay  string
		answers int
		exit    int
		outcome report.StepOutcome
		says    string
	}{
		{"a verify that passes", "", 0, 0, report.StepPassed, ""},
		{"a run that replays nothing", "None", 0, 0, report.StepPassed, ""},
		{"a verify that fails", "", 1, 1, report.StepFailed, "the example's own verify failed, exiting 1"},
		{"the box's gap", "", 75, 75, report.StepSkipped, "the example's own verify said not now"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			variables := map[string]string{"GOFLAGS": "-trimpath", "STEWARD_TASK": "a-task", "KEPT": "kept"}
			wantReplay := "Kept"
			if row.replay != "" {
				variables["STEWARD_REPLAY"] = row.replay
				wantReplay = row.replay
			}
			var launched []steward.ToolCommand
			tools := steward.ToolRunner{
				Find: func(name string) (string, error) { return "/fake/bin/" + name, nil },
				Run: func(_ context.Context, command steward.ToolCommand) (steward.ToolExit, error) {
					launched = append(launched, command)
					_, _ = fmt.Fprintln(command.StandardOutput, "the example's report")
					_, _ = fmt.Fprintln(command.StandardError, exampleSays)
					return steward.ToolExit{Code: row.answers}, nil
				},
			}
			single := steward.Project{Name: "steward-go", Verify: &steward.Command{Steps: []steward.Step{
				{Name: "Example", Phase: report.PhaseTest, Run: verifyExample},
			}}}
			var standardOutput, standardError bytes.Buffer
			exit := steward.Run(single, []string{"verify", "--report", "Log"}, steward.Environment{
				StandardOutput:     &standardOutput,
				StandardError:      &standardError,
				Variables:          variables,
				WorkingDirectory:   root,
				Now:                func() time.Time { return time.Date(2026, time.December, 17, 12, 0, 0, 0, time.UTC) },
				Tools:              tools,
				TemporaryDirectory: t.TempDir(),
			})
			read, failure := report.ReadLog(strings.NewReader(standardOutput.String()), report.ReadOptions{Exit: &exit})
			if failure != nil || read.Kind != report.ResultRead {
				t.Fatalf("the report doesn't read: %v %v\n%s", failure, read.Refusal, standardError.String())
			}
			if exit != row.exit {
				t.Errorf("exited %d, want %d\n%s", exit, row.exit, standardError.String())
			}
			if strings.Contains(standardOutput.String()+standardError.String(), "the example's report") {
				t.Errorf("the example's report stands beside this run's own:\n%s\n%s", standardOutput.String(), standardError.String())
			}

			if len(launched) != 1 {
				t.Fatalf("launched %d programs, want the one go", len(launched))
			}
			command := launched[0]
			if command.Path != "/fake/bin/go" || strings.Join(command.Arguments, " ") != "tool steward verify --report Log" {
				t.Errorf("launched %s %q, want go tool steward verify --report Log", command.Path, command.Arguments)
			}
			if command.Directory != filepath.Join(root, exampleDirectory) {
				t.Errorf("launched in %s, want %s", command.Directory, filepath.Join(root, exampleDirectory))
			}
			for _, want := range []string{"GOPROXY=off", "GOWORK=" + filepath.Join(root, exampleWorkspace),
				"STEWARD_REPLAY=" + wantReplay, "KEPT=kept"} {
				if !slices.Contains(command.Variables, want) {
					t.Errorf("launched without %s: %q", want, command.Variables)
				}
			}
			for _, variable := range command.Variables {
				if strings.HasPrefix(variable, "GOFLAGS=") || strings.HasPrefix(variable, "STEWARD_TASK=") {
					t.Errorf("launched with %s, which is this run's own", variable)
				}
			}

			var outcome, unit report.StepOutcome
			var unitReason *string
			var failures []report.Failure
			for _, object := range read.Objects {
				switch typed := object.Object.(type) {
				case report.StepEnded:
					outcome = typed.Outcome
				case report.UnitEnded:
					if typed.Name == exampleDirectory {
						unit, unitReason = typed.Outcome, typed.Reason
					}
				case report.Failure:
					failures = append(failures, typed)
				}
			}
			if outcome != row.outcome || unit != row.outcome {
				t.Errorf("the step ended %q and its unit %q, want %s", outcome, unit, row.outcome)
			}
			// A held example's unit says so, and no other carries a reason.
			if wantHeld := row.outcome == report.StepSkipped; (unitReason != nil) != wantHeld ||
				(wantHeld && *unitReason != "not run: the example's verify was held") {
				t.Errorf("the example's unit gives the reason %v", unitReason)
			}
			if row.outcome == report.StepFailed {
				if len(failures) != 1 {
					t.Fatalf("wrote %d Failures, want 1", len(failures))
				}
				said := failures[0]
				if !slices.Contains(said.Lines, exampleSays) {
					t.Errorf("the Failure's lines are %q, want the example's own", said.Lines)
				}
				if want := `GOWORK="$PWD/example.go.work" go -C example tool steward verify`; said.Rerun == nil || *said.Rerun != want {
					t.Errorf("the Failure's rerun is %v, want %s", said.Rerun, want)
				}
			}
			if !strings.Contains(standardError.String(), row.says) {
				t.Errorf("standard error doesn't say %q:\n%s", row.says, standardError.String())
			}
		})
	}
}
