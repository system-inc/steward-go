package gotest

import (
	"bytes"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// TestAReportSaysHowManyPatternsAReaderTakesOnTrust writes, for each reader a step keys, how many of its patterns
// Uncontrolled names, zero for one that names none, and never counts a name that isn't one of its patterns.
func TestAReportSaysHowManyPatternsAReaderTakesOnTrust(t *testing.T) {
	t.Parallel()
	census := NamesJudged{Patterns: []string{"**/*.go", "**/go.sum", "**/go.work.sum"}, Reason: "a fixture",
		Uncontrolled: map[string]string{"**/go.work.sum": "go rewrites it", "**/vendor": "not one of its patterns"}}
	loader := NamesJudged{Patterns: []string{"**/*.go"}, Reason: "a fixture"}
	project := steward.Project{Name: "fixture", Verify: &steward.Command{Steps: []steward.Step{{
		Name: "Tests", Phase: report.PhaseTest,
		Run: func(stepContext *steward.Context) error {
			if failure := census.CountUncontrolled(stepContext, "example.com/census"); failure != nil {
				return failure
			}
			return loader.CountUncontrolled(stepContext, "example.com/loader")
		},
	}}}}
	var standardOutput, standardError bytes.Buffer
	start := time.Date(2026, time.December, 14, 12, 0, 0, 0, time.UTC)
	exit := steward.Run(project, []string{"verify"}, steward.Environment{
		StandardOutput: &standardOutput, StandardError: &standardError, Variables: map[string]string{},
		WorkingDirectory: t.TempDir(), Now: func() time.Time { return start },
	})
	read, readError := report.ReadLog(strings.NewReader(standardOutput.String()), report.ReadOptions{Exit: new(exit)})
	if exit != 0 || readError != nil || read.Answer != report.AnswerRead {
		t.Fatalf("exit %d, the report reads %v %v:\n%s", exit, readError, read.Refusal, standardError.String())
	}
	counts := []string{}
	for _, object := range read.Objects {
		if count, isCount := object.Object.(report.Count); isCount {
			counts = append(counts, count.Name+" "+strings.Repeat("|", int(count.Value)))
		}
	}
	if want := []string{"UncontrolledPatterns example.com/census |", "UncontrolledPatterns example.com/loader "}; !slices.Equal(counts, want) {
		t.Errorf("counted %q, want %q", counts, want)
	}
}
