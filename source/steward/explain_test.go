package steward_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// TestExplainRefusesWithNoReport refuses explain given no report, exit 2, saying that describe prints the project's
// declaration, and its own report holds Begin and End alone.
func TestExplainRefusesWithNoReport(t *testing.T) {
	t.Parallel()
	result := runCommand(t, declaredProject(), setup{arguments: []string{"explain"}})
	expectExit(t, result, 2)
	if !strings.Contains(result.stderr, "explain reads a report and was given none; steward describe prints this project's declaration") {
		t.Errorf("explain given no report said:\n%s", result.stderr)
	}
	expectReport(t, readLog(t, result), "Begin Explain", "End Refused")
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
			failed := runCommand(t, declaredProject(), setup{arguments: arguments, directory: directory})
			expectExit(t, failed, 1)
			if form == "Log" {
				// A runner's log holds the steward's other lines among the frames.
				if failure := os.WriteFile(filepath.Join(directory, "run.log"), []byte("runner: starting\n"+failed.stdout), 0o644); failure != nil {
					t.Fatal(failure)
				}
			}
			path := map[string]string{"File": "run.jsonl", "Log": "run.log"}[form]

			explained := runCommand(t, declaredProject(), setup{arguments: []string{"explain", path}, directory: directory})
			expectExit(t, explained, 0)
			expectReport(t, readLog(t, explained), "Begin Explain", "End Passed")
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

// TestExplainSaysAStepsScope says what part of the tree a step judged beside it, so a step that judged a part never
// reads as one that judged the whole.
func TestExplainSaysAStepsScope(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	project := verifyProject(step(&journal{}, "Tests", report.PhaseTest, func(stepContext *steward.Context) error {
		return stepContext.JudgesPart("3 of 40 packages: the 1 changed and its readers")
	}))
	expectExit(t, runCommand(t, project, setup{arguments: []string{"verify", "--report", "run.jsonl"}, directory: directory}), 0)
	explained := runCommand(t, project, setup{arguments: []string{"explain", "run.jsonl"}, directory: directory})
	expectExit(t, explained, 0)
	if !strings.Contains(explained.stdout, ", judging 3 of 40 packages: the 1 changed and its readers\n") {
		t.Errorf("explain doesn't say what Tests judged:\n%s", explained.stdout)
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
			result := runCommand(t, declaredProject(), setup{arguments: []string{"explain", refused.path}, directory: directory})
			expectExit(t, result, 2)
			if !strings.Contains(result.stdout, refused.says) {
				t.Errorf("explain doesn't say %q:\n%s", refused.says, result.stdout)
			}
			if strings.Contains(result.stdout, directory) {
				t.Errorf("explain printed the machine's own path:\n%s", result.stdout)
			}
			expectReport(t, readLog(t, result), "Begin Explain", "End Refused")
		})
	}
}

// TestExplainRefusedWritesBeginAndEnd writes Begin and End alone when explain is refused for its arguments, as every
// Explain report holds.
func TestExplainRefusedWritesBeginAndEnd(t *testing.T) {
	t.Parallel()
	result := runCommand(t, declaredProject(), setup{arguments: []string{"explain", "one", "two"}})
	expectExit(t, result, 2)
	expectReport(t, readLog(t, result), "Begin Explain", "End Refused")
}
