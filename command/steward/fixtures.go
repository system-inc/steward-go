package main

import (
	"bytes"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// nexusSteward holds what this repository reads from nexus, relative to nexusDirectory: the contract under contract/
// and the golden reports report's tests read, under report/tests/.
const nexusSteward = "source/steward"

// checkFixtures holds nexus to the commit this repository pins, its steward directory as that commit has it, so the
// golden reports the Tests step reads are the contract's own. Git tells a submodule that was never checked out by a `-`
// before its line, and one checked out at another commit by a `+`. The contract and the golden reports are nexus's to
// write and judge, so this step reads them and changes nothing.
func checkFixtures(stepContext *steward.Context) error {
	var standardOutput bytes.Buffer
	statusArguments := []string{"submodule", "status", "--", nexusDirectory}
	result, failure := stepContext.RunTool(steward.Tool{Name: "git", Arguments: statusArguments, StandardOutput: &standardOutput})
	if failure != nil {
		return failure
	}
	if result.Failed() {
		return stepContext.Fail(report.Failure{
			Where:   new(nexusDirectory),
			Message: "git couldn't say which commit " + nexusDirectory + " is checked out at",
			Lines:   result.Lines(),
			Rerun:   new(shellCommand(append([]string{"git"}, statusArguments...)...)),
		})
	}
	status := standardOutput.String()
	var message string
	switch {
	case status == "":
		message = "git names no submodule at " + nexusDirectory + ", so the golden reports can't be read"
	case status[0] == '-':
		message = nexusDirectory + " isn't checked out, so the golden reports can't be read; git submodule update --init checks it out"
	case status[0] == '+':
		message = nexusDirectory + " is checked out at a commit other than the one this repository pins; git submodule update checks out the pinned one"
	case status[0] == 'U':
		message = nexusDirectory + " is in a merge conflict, so the commit it pins can't be read"
	}
	if message != "" {
		return stepContext.Fail(report.Failure{
			Where:   new(nexusDirectory),
			Message: message,
			Lines:   linesOf(status),
			Rerun:   new(shellCommand(append([]string{"git"}, statusArguments...)...)),
		})
	}

	// A golden report or a line of the contract changed, added or removed in the checkout would be read by the tests
	// as nexus's, so the steward directory must be exactly what the pinned commit holds.
	standardOutput.Reset()
	changedArguments := []string{"-C", nexusDirectory, "status", "--porcelain", "--untracked-files=all", "--", nexusSteward}
	result, failure = stepContext.RunTool(steward.Tool{Name: "git", Arguments: changedArguments, StandardOutput: &standardOutput})
	if failure != nil {
		return failure
	}
	changed := linesOf(standardOutput.String())
	outcome := report.StepPassed
	if result.Failed() || len(changed) > 0 {
		outcome = report.StepFailed
	}
	if failure := stepContext.Unit(report.UnitEnded{Name: nexusDirectory + "/" + nexusSteward, Outcome: outcome, Seconds: result.Seconds}); failure != nil {
		return failure
	}
	switch {
	case result.Failed():
		return stepContext.Fail(report.Failure{
			Where:   new(nexusDirectory),
			Message: "git couldn't say whether " + nexusDirectory + "/" + nexusSteward + " is as pinned",
			Lines:   result.Lines(),
			Rerun:   new(shellCommand(append([]string{"git"}, changedArguments...)...)),
		})
	case len(changed) > 0:
		return stepContext.Fail(report.Failure{
			Where:   new(nexusDirectory),
			Message: nexusDirectory + "/" + nexusSteward + " differs from its pinned commit on " + counted(len(changed), "path", "paths") + "; it is nexus's to change",
			Lines:   changed,
			Rerun:   new(shellCommand(append([]string{"git"}, changedArguments...)...)),
		})
	}
	return nil
}
