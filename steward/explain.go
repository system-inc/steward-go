package steward

import (
	"bytes"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/system-inc/steward-go/record"
)

// declarationOf is what the project checks and needs, as explain's record holds it. Its inputs name every
// STEWARD_ variable, since Run reads each of them strictly before any step, and then the project's own. Each
// command's steps hold the library's FirstParent, since any command that runs steps may run on Land with a base, and
// a record that shows a step the declaration never named would leave a person asking where it came from; its
// description says it is the library's and when it runs.
func declarationOf(project Project) record.Declaration {
	declaration := record.Declaration{
		Toolchains: project.Toolchains,
		Inputs:     append(slices.Clone(stewardVariables), project.Inputs...),
		Metrics:    project.Metrics,
		Events:     project.Events,
	}
	for _, known := range commandWords {
		held := heldCommand(project, known.command)
		if held == nil {
			continue
		}
		steps := orderedSteps(held, true)
		declared := record.DeclaredCommand{Command: known.command, Steps: []record.DeclaredStep{}}
		for _, step := range steps {
			declaredStep := record.DeclaredStep{Name: step.Name, Phase: step.Phase}
			if step.Description != "" {
				declaredStep.Description = new(step.Description)
			}
			declared.Steps = append(declared.Steps, declaredStep)
		}
		declaration.Commands = append(declaration.Commands, declared)
	}
	return declaration
}

// explain says the project's declaration in plain words, or, given a record, says that record in plain
// words. Its own record holds the declaration either way, as every Explain record does; it is Refused
// when the record it was given doesn't read.
func (run *commandRun) explain() record.Outcome {
	var words strings.Builder
	if run.invocation.path == "" {
		describeDeclaration(&words, run.project.Name, declarationOf(run.project))
		run.say("%s", strings.TrimSuffix(words.String(), "\n"))
		return record.OutcomePassed
	}
	readable := describeRecordAt(&words, run.invocation.path, run.environment.WorkingDirectory)
	run.say("%s", strings.TrimSuffix(words.String(), "\n"))
	if !readable {
		run.because("the record named didn't read as a record")
		return record.OutcomeRefused
	}
	return record.OutcomePassed
}

// describeDeclaration says a declaration in plain words.
func describeDeclaration(words *strings.Builder, project string, declaration record.Declaration) {
	held := []string{}
	for _, declared := range declaration.Commands {
		held = append(held, strings.ToLower(string(declared.Command)))
	}
	held = append(held, "explain")
	fmt.Fprintf(words, "%s holds %s.\n", plain(project), strings.Join(held, ", "))
	for _, declared := range declaration.Commands {
		fmt.Fprintf(words, "\n%s runs, in order:\n", strings.ToLower(string(declared.Command)))
		if len(declared.Steps) == 0 {
			fmt.Fprintf(words, "  no steps\n")
		}
		describeSteps(words, declared.Steps)
	}
	fmt.Fprintf(words, "\nToolchains it needs:\n")
	if len(declaration.Toolchains) == 0 {
		fmt.Fprintf(words, "  none\n")
	}
	for _, name := range slices.Sorted(maps.Keys(declaration.Toolchains)) {
		fmt.Fprintf(words, "  %s %s\n", plain(name), plain(declaration.Toolchains[name]))
	}
	fmt.Fprintf(words, "\nInputs it reads:\n")
	for _, input := range declaration.Inputs {
		fmt.Fprintf(words, "  %s\n", plain(input))
	}
	fmt.Fprintf(words, "\nMetrics it measures:\n")
	if len(declaration.Metrics) == 0 {
		fmt.Fprintf(words, "  none\n")
	}
	for _, metric := range declaration.Metrics {
		fmt.Fprintf(words, "  %s, in %s, %s is better\n", plain(metric.Name), plain(metric.Unit), strings.ToLower(string(metric.Better)))
	}
	fmt.Fprintf(words, "\nEvents it prints:\n")
	if len(declaration.Events) == 0 {
		fmt.Fprintf(words, "  none\n")
	}
	for _, event := range declaration.Events {
		fields := []string{}
		for _, declaredField := range event.Fields {
			fields = append(fields, plain(declaredField.Name)+" "+string(declaredField.Type))
		}
		fmt.Fprintf(words, "  %s: %s\n", plain(event.Name), strings.Join(fields, ", "))
	}
}

// describeSteps says each step in the order it runs, its phase, its name and, where the project gives one,
// what it does, the descriptions lined up after the longest name.
func describeSteps(words *strings.Builder, steps []record.DeclaredStep) {
	nameWidth := 0
	for _, step := range steps {
		nameWidth = max(nameWidth, utf8.RuneCountInString(plain(step.Name)))
	}
	for _, step := range steps {
		if step.Description == nil {
			fmt.Fprintf(words, "  %-10s %s\n", step.Phase, plain(step.Name))
			continue
		}
		fmt.Fprintf(words, "  %-10s %-*s  %s\n", step.Phase, nameWidth, plain(step.Name), plain(*step.Description))
	}
}

// describeRecordAt reads the record at path, a file of plain lines or a log holding frames, and says it in
// plain words. It answers false when the record doesn't read, having said why. It is handed no exit
// code, so the outcome is the record's own End, and no event declaration, since it says what a record
// holds rather than judging it for a runner.
func describeRecordAt(words *strings.Builder, path string, workingDirectory string) bool {
	full := path
	if !filepath.IsAbs(full) {
		full = filepath.Join(workingDirectory, full)
	}
	text, failure := os.ReadFile(full)
	if failure != nil {
		fmt.Fprintf(words, "The record %q can't be read: %v.\n", path, unwrapPath(failure))
		return false
	}
	read := record.ReadFile
	if isLog(text) {
		read = record.ReadLog
	}
	// Reading from memory can't fail; a record that doesn't read is an answer, not an error.
	result, _ := read(bytes.NewReader(text), record.ReadOptions{})
	if result.Answer == record.AnswerRefused {
		describeRefusal(words, path, result.Refusal)
		return false
	}
	describeRead(words, result)
	return true
}

// isLog tells a log from a file: a log holds frame lines, and a file's every line is a JSON object.
func isLog(text []byte) bool {
	for line := range bytes.SplitSeq(text, []byte{'\n'}) {
		if bytes.HasPrefix(line, []byte("steward-record:")) || bytes.HasPrefix(line, []byte("steward-record-end:")) {
			return true
		}
	}
	return false
}

// refusalWords say each reason a record is refused for in words, so a person learns why without the
// contract open beside them.
var refusalWords = map[record.Reason]string{
	record.ReasonLineTooLong:     "a frame line is longer than any runner keeps",
	record.ReasonFrameMalformed:  "a frame line doesn't parse",
	record.ReasonPieceMissing:    "an object's pieces stopped before its last",
	record.ReasonPieceOutOfOrder: "a frame came out of order",
	record.ReasonEndLineRepeated: "the record ended twice",
	record.ReasonObjectTooLarge:  "an object is cut into more pieces than a record allows",
	record.ReasonEndLineMissing:  "the log ended with no end line, so the record was cut off",
	record.ReasonCountDisagrees:  "the end line counts another number of objects than arrived",
	record.ReasonHashDisagrees:   "the end line's sha256 isn't the record's",
	record.ReasonNotJson:         "an object isn't JSON",
	record.ReasonTypeUnknown:     "an object's type isn't one the contract knows",
	record.ReasonVersionUnknown:  "the record is of a format or version this reader doesn't know",
	record.ReasonFieldMissing:    "an object lacks a field it needs",
	record.ReasonFieldWrongType:  "a field holds another type than it takes",
	record.ReasonValueNotInSet:   "a field holds a value outside its set",
	record.ReasonFieldPastBound:  "a field, or a type's objects, is past its bound",
	record.ReasonFieldUnknown:    "an object holds a field its type doesn't list",
	record.ReasonFirstNotBegin:   "the record doesn't start with Begin, or starts twice",
	record.ReasonObjectMisplaced: "an object is where its type may not be",
	record.ReasonStepOverlaps:    "a step started while another was open",
	record.ReasonStepNotStarted:  "a step ended that never started",
	record.ReasonStepRepeated:    "a step started or ended twice",
	record.ReasonStepUnknown:     "an object names a step the record never started",
	record.ReasonEventUndeclared: "an event doesn't match its declaration",
}

func describeRefusal(words *strings.Builder, path string, refusal *record.Refusal) {
	fmt.Fprintf(words, "The record %q doesn't read, so it is no record: %s (%s", path, refusalWords[refusal.Reason], refusal.Reason)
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
var noteWords = map[record.NoteKind]string{
	record.NoteEndMissing:           "the record has no End, so the steward stopped before it finished",
	record.NoteStepNeverEnded:       "a step started and never ended",
	record.NoteFailureNotSaid:       "a step failed and no Failure says why",
	record.NoteExitUnknown:          "the exit code is outside the contract's table",
	record.NoteRecordSaysFailed:     "the record says it failed, whatever the exit said",
	record.NoteEndDisagreesWithExit: "the record's End names another outcome than the exit",
}

// describeRead says a record that read: what ran, what failed and why, what was measured.
func describeRead(words *strings.Builder, result record.Result) {
	var begin record.Begin
	var end *record.End
	var failures []record.Failure
	var findings []record.Finding
	var metrics []record.Metric
	var artifacts []record.Artifact
	var landing *record.Landing
	started := map[string]record.Phase{}
	stepOrder := []string{}
	ended := map[string]record.StepEnded{}
	for _, read := range result.Objects {
		switch object := read.Object.(type) {
		case record.Begin:
			begin = object
		case record.End:
			end = &object
		case record.StepStarted:
			started[object.Name] = object.Phase
			stepOrder = append(stepOrder, object.Name)
		case record.StepEnded:
			if _, wasStarted := started[object.Name]; !wasStarted {
				stepOrder = append(stepOrder, object.Name)
			}
			ended[object.Name] = object
		case record.Failure:
			failures = append(failures, object)
		case record.Finding:
			findings = append(findings, object)
		case record.Metric:
			metrics = append(metrics, object)
		case record.Artifact:
			artifacts = append(artifacts, object)
		case record.Landing:
			landing = &object
		}
	}

	fmt.Fprintf(words, "%s of %s", begin.Command, plain(begin.Project))
	if begin.Commit != nil {
		fmt.Fprintf(words, " at %s", *begin.Commit)
	}
	fmt.Fprintf(words, ": %s", result.Outcome)
	if end != nil {
		fmt.Fprintf(words, " in %.1fs", end.Seconds)
	}
	fmt.Fprintf(words, ".\n")

	if len(stepOrder) > 0 {
		fmt.Fprintf(words, "\nSteps:\n")
	}
	for _, name := range stepOrder {
		stepEnded, didEnd := ended[name]
		switch {
		case !didEnd:
			fmt.Fprintf(words, "  %s (%s): started, never ended\n", plain(name), started[name])
		case stepEnded.Outcome == record.StepSkipped && stepEnded.Reason != nil:
			fmt.Fprintf(words, "  %s (%s): Skipped, not judged: %s\n", plain(name), stepEnded.Phase, plain(*stepEnded.Reason))
		case stepEnded.Outcome == record.StepSkipped:
			fmt.Fprintf(words, "  %s (%s): Skipped, not judged\n", plain(name), stepEnded.Phase)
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
	if landing != nil {
		fmt.Fprintf(words, "\nIt lands the tree %s: %s\n", landing.Tree, plain(landing.Message))
		for _, skipped := range landing.MeasureSkipped {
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
