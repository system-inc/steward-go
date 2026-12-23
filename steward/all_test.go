package main

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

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
