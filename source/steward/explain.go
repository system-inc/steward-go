package steward

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/system-inc/steward-go/source/report"
)

// explain says the report it was given in plain words. Its own report holds Begin and End alone; it is Refused when
// the report it was given doesn't read.
func (run *commandRun) explain() report.Outcome {
	var words strings.Builder
	readable := describeReportAt(&words, run.invocation.path, run.environment.WorkingDirectory)
	run.say("%s", strings.TrimSuffix(words.String(), "\n"))
	if !readable {
		run.because("the report named didn't read as a report")
		return report.OutcomeRefused
	}
	return report.OutcomePassed
}

// describeReportAt reads the report at path, a file of plain lines or a log holding frames, and says it in
// plain words. It answers false when the report doesn't read, having said why. It is handed no exit
// code, so the outcome is the report's own End, and no event declaration, since it says what a report
// holds rather than judging it for a runner.
func describeReportAt(words *strings.Builder, path string, workingDirectory string) bool {
	full := path
	if !filepath.IsAbs(full) {
		full = filepath.Join(workingDirectory, full)
	}
	text, failure := os.ReadFile(full)
	if failure != nil {
		fmt.Fprintf(words, "The report %q can't be read: %v.\n", path, unwrapPath(failure))
		return false
	}
	read := report.ReadFile
	if isLog(text) {
		read = report.ReadLog
	}
	// Reading from memory can't fail; a report that doesn't read is an answer, not an error.
	result, _ := read(bytes.NewReader(text), report.ReadOptions{})
	if result.Answer == report.AnswerRefused {
		describeRefusal(words, path, result.Refusal)
		return false
	}
	describeRead(words, result)
	return true
}

// isLog tells a log from a file: a log holds frame lines, and a file's every line is a JSON object.
func isLog(text []byte) bool {
	for line := range bytes.SplitSeq(text, []byte{'\n'}) {
		if bytes.HasPrefix(line, []byte("steward-report:")) || bytes.HasPrefix(line, []byte("steward-report-end:")) {
			return true
		}
	}
	return false
}

// refusalWords say each reason a report is refused for in words, so a person learns why without the
// contract open beside them.
var refusalWords = map[report.Reason]string{
	report.ReasonLineTooLong:     "a frame line is longer than any runner keeps",
	report.ReasonReportTooLarge:  "the report's frames on the log are larger than a runner holds",
	report.ReasonFrameMalformed:  "a frame line doesn't parse",
	report.ReasonPieceMissing:    "an object's pieces stopped before its last",
	report.ReasonPieceOutOfOrder: "a frame came out of order",
	report.ReasonEndLineRepeated: "the report ended twice",
	report.ReasonObjectTooLarge:  "an object is cut into more pieces than a report allows",
	report.ReasonEndLineMissing:  "the log ended with no end line, so the report was cut off",
	report.ReasonCountDisagrees:  "the end line counts another number of objects than arrived",
	report.ReasonHashDisagrees:   "the end line's sha256 isn't the report's",
	report.ReasonNotJson:         "an object isn't JSON",
	report.ReasonTypeUnknown:     "an object's type isn't one the contract knows",
	report.ReasonVersionUnknown:  "the report is of a format or version this reader doesn't know",
	report.ReasonFieldMissing:    "an object lacks a field it needs",
	report.ReasonFieldWrongType:  "a field holds another type than it takes",
	report.ReasonValueNotInSet:   "a field holds a value outside its set",
	report.ReasonFieldPastBound:  "a field, or a type's objects, is past its bound",
	report.ReasonFieldUnknown:    "an object holds a field its type doesn't list",
	report.ReasonFirstNotBegin:   "the report doesn't start with Begin, or starts twice",
	report.ReasonObjectMisplaced: "an object is where its type may not be",
	report.ReasonStepOverlaps:    "a step started while another was open",
	report.ReasonStepNotStarted:  "a step ended that never started",
	report.ReasonStepRepeated:    "a step started or ended twice",
	report.ReasonStepUnknown:     "an object names a step the report never started",
	report.ReasonEventUndeclared: "an event doesn't match its declaration",
}

func describeRefusal(words *strings.Builder, path string, refusal *report.Refusal) {
	fmt.Fprintf(words, "The report %q doesn't read, so it is no report: %s (%s", path, refusalWords[refusal.Reason], refusal.Reason)
	if refusal.Line > 0 {
		fmt.Fprintf(words, ", line %d", refusal.Line)
	}
	if refusal.Object > 0 {
		fmt.Fprintf(words, ", object %d", refusal.Object)
	}
	if refusal.Field != nil {
		fmt.Fprintf(words, ", field %s", plain(*refusal.Field))
	}
	fmt.Fprintf(words, "). %d objects read before it.\n", refusal.Early)
}

// noteWords say each note a reader adds, in words.
var noteWords = map[report.NoteKind]string{
	report.NoteEndMissing:           "the report has no End, so the steward stopped before it finished",
	report.NoteStepNeverEnded:       "a step started and never ended",
	report.NoteFailureNotSaid:       "a step failed and no Failure says why",
	report.NoteExitUnknown:          "the exit code is outside the contract's table",
	report.NoteReportSaysFailed:     "the report says it failed, whatever the exit said",
	report.NoteEndDisagreesWithExit: "the report's End names another outcome than the exit",
}

// describeRead says a report that read: what ran, what failed and why, what was measured.
func describeRead(words *strings.Builder, result report.Result) {
	var begin report.Begin
	var end *report.End
	var failures []report.Failure
	var findings []report.Finding
	var metrics []report.Metric
	var artifacts []report.Artifact
	var integration *report.Integration
	started := map[string]report.Phase{}
	stepOrder := []string{}
	ended := map[string]report.StepEnded{}
	for _, read := range result.Objects {
		switch object := read.Object.(type) {
		case report.Begin:
			begin = object
		case report.End:
			end = &object
		case report.StepStarted:
			started[object.Name] = object.Phase
			stepOrder = append(stepOrder, object.Name)
		case report.StepEnded:
			if _, wasStarted := started[object.Name]; !wasStarted {
				stepOrder = append(stepOrder, object.Name)
			}
			ended[object.Name] = object
		case report.Failure:
			failures = append(failures, object)
		case report.Finding:
			findings = append(findings, object)
		case report.Metric:
			metrics = append(metrics, object)
		case report.Artifact:
			artifacts = append(artifacts, object)
		case report.Integration:
			integration = &object
		}
	}

	fmt.Fprintf(words, "%s of %s", begin.Command, plain(begin.Project))
	// The run reason is said first, so a person never takes a preview for an integration.
	if begin.RunReason != nil {
		fmt.Fprintf(words, " on %s", *begin.RunReason)
	}
	// A replay-only verify ran nothing, so a person never takes its green for a run's.
	if begin.ReplayOnly {
		fmt.Fprintf(words, ", replaying only")
	}
	if begin.Commit != nil {
		fmt.Fprintf(words, " at %s", *begin.Commit)
	}
	fmt.Fprintf(words, ": %s", result.Outcome)
	if end != nil {
		fmt.Fprintf(words, " in %.1fs", end.Seconds)
	}
	fmt.Fprintf(words, ".\n")
	// End's reason says why a run that judged nothing ended as it did, or why a Failed run with no step to fail failed,
	// as a verify past its linesMost.
	if end != nil && end.Reason != nil {
		fmt.Fprintf(words, "Why it ended %s: %s\n", end.Outcome, plain(*end.Reason))
	}

	if len(stepOrder) > 0 {
		fmt.Fprintf(words, "\nSteps:\n")
	}
	for _, name := range stepOrder {
		stepEnded, didEnd := ended[name]
		switch {
		case !didEnd:
			fmt.Fprintf(words, "  %s (%s): started, never ended\n", plain(name), started[name])
		case stepEnded.Outcome == report.StepSkipped && stepEnded.Reason != nil:
			fmt.Fprintf(words, "  %s (%s): Skipped, not judged: %s\n", plain(name), stepEnded.Phase, plain(*stepEnded.Reason))
		case stepEnded.Outcome == report.StepSkipped:
			fmt.Fprintf(words, "  %s (%s): Skipped, not judged\n", plain(name), stepEnded.Phase)
		case stepEnded.Scope != nil:
			// What part of the tree the step judged, said beside it and never parsed, so a part is never read as the
			// whole.
			fmt.Fprintf(words, "  %s (%s): %s in %.1fs, judging %s\n", plain(name), stepEnded.Phase, stepEnded.Outcome,
				stepEnded.Seconds, plain(*stepEnded.Scope))
		default:
			fmt.Fprintf(words, "  %s (%s): %s in %.1fs\n", plain(name), stepEnded.Phase, stepEnded.Outcome, stepEnded.Seconds)
		}
	}

	if len(failures) > 0 {
		fmt.Fprintf(words, "\nWhat failed, and why:\n")
	}
	for _, failure := range failures {
		fmt.Fprintf(words, "  %s: %s\n", plain(failure.Step), plain(failure.Message))
		if failure.Where != nil {
			fmt.Fprintf(words, "    in %s\n", plain(*failure.Where))
		}
		if failure.Test != nil {
			fmt.Fprintf(words, "    test %s\n", plain(*failure.Test))
		}
		if failure.File != nil {
			place := plain(*failure.File)
			if failure.Line != nil {
				place += fmt.Sprintf(":%d", *failure.Line)
			}
			fmt.Fprintf(words, "    at %s\n", place)
		}
		for _, line := range failure.Lines {
			fmt.Fprintf(words, "    | %s\n", plain(line))
		}
		if failure.Rerun != nil {
			fmt.Fprintf(words, "    rerun it alone: %s\n", plain(*failure.Rerun))
		}
	}

	if len(findings) > 0 {
		fmt.Fprintf(words, "\nFindings:\n")
	}
	for _, finding := range findings {
		// A finding about no file, such as a measurement that failed, is said by its rule alone.
		place := ""
		if finding.File != nil {
			place = plain(*finding.File)
			if finding.Line != nil {
				place += fmt.Sprintf(":%d", *finding.Line)
				if finding.Column != nil {
					place += fmt.Sprintf(":%d", *finding.Column)
				}
			}
			place += " "
		}
		fmt.Fprintf(words, "  %s%s: %s (%s)\n", place, plain(finding.Rule), plain(finding.Message), plain(finding.Step))
		for _, line := range finding.Lines {
			fmt.Fprintf(words, "    | %s\n", plain(line))
		}
	}

	if len(metrics) > 0 {
		fmt.Fprintf(words, "\nMeasured:\n")
	}
	for _, metric := range metrics {
		if metric.Value != nil {
			fmt.Fprintf(words, "  %s: %g %s, %s is better\n", plain(metric.Name), *metric.Value, plain(metric.Unit), strings.ToLower(string(metric.Better)))
			continue
		}
		fmt.Fprintf(words, "  %s: not taken, %s\n", plain(metric.Name), metric.Measured)
	}

	if len(artifacts) > 0 {
		fmt.Fprintf(words, "\nMade:\n")
	}
	for _, artifact := range artifacts {
		fmt.Fprintf(words, "  %s, %d bytes, sha256 %s", plain(artifact.Name), artifact.Bytes, artifact.Sha256)
		if artifact.Where != nil {
			fmt.Fprintf(words, ", published to %s", plain(*artifact.Where))
		}
		fmt.Fprintf(words, "\n")
	}
	if integration != nil {
		fmt.Fprintf(words, "\nIt integrates the tree %s: %s\n", integration.Tree, plain(integration.Message))
		for _, skipped := range integration.MeasureSkipped {
			fmt.Fprintf(words, "  %s measured nothing: %s\n", plain(skipped.Step), plain(skipped.Reason))
		}
	}

	if len(result.Notes) > 0 {
		fmt.Fprintf(words, "\nNotes:\n")
	}
	for _, note := range result.Notes {
		fmt.Fprintf(words, "  %s", noteWords[note.Kind])
		if note.Step != nil {
			fmt.Fprintf(words, ": %s", plain(*note.Step))
		}
		fmt.Fprintf(words, "\n")
	}
}
