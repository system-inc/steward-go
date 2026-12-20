package main

import (
	"bytes"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// launcherTests are release's npm launcher's tests, relative to the project's root, run by node's own test runner.
const launcherTests = "source/release/launcher_test.cjs"

// checkNode refuses the run unless the node on the path is the version the project declares, since the launcher's
// verdict from another runtime would be a different judge's.
func checkNode(stepContext *steward.Context) error {
	var standardOutput bytes.Buffer
	result, failure := stepContext.RunTool(steward.Tool{Name: "node", Arguments: []string{"--version"}, StandardOutput: &standardOutput})
	if failure != nil {
		return failure
	}
	if result.Failed() {
		return steward.Refuse("node --version failed, so the runtime's version can't be read")
	}
	reported := strings.TrimSpace(standardOutput.String())
	if reported != "v"+nodeVersion {
		return steward.Refuse(fmt.Sprintf("this steward tests release's npm launcher with node %s, and the node on the path reports %s", nodeVersion, reported))
	}
	return nil
}

// runLauncherTests runs release's npm launcher's tests under the pinned node, with node's own test runner and nothing
// installed, and fails with the runner's own last lines when any test fails. A test of the unit tier naming packages
// runs them only when one names the launcher's directory, and otherwise skips, saying so.
func runLauncherTests(stepContext *steward.Context) error {
	if named := stepContext.Packages(); named != nil && !slices.Contains(named, "./"+path.Dir(launcherTests)) {
		return steward.Skip("none of the packages named is ./" + path.Dir(launcherTests) + ", which holds release's npm launcher tests")
	}
	result, failure := stepContext.RunTool(steward.Tool{
		Name:      "node",
		UnderTest: true,
		Arguments: []string{"--test", launcherTests},
		// Node's test runner colors its words for a terminal unless told not to, and a report's lines are read as text.
		Variables: map[string]string{"NO_COLOR": "1"},
	})
	if failure != nil {
		return failure
	}
	outcome := report.StepPassed
	if result.Failed() {
		outcome = report.StepFailed
	}
	if failure := stepContext.Unit(report.UnitEnded{Name: launcherTests, Outcome: outcome, Seconds: result.Seconds}); failure != nil {
		return failure
	}
	if !result.Failed() {
		return nil
	}
	return stepContext.Fail(report.Failure{
		Where:   new(launcherTests),
		Message: "release's npm launcher failed its tests",
		Lines:   result.Lines(),
		Rerun:   new(shellCommand("node", "--test", launcherTests)),
	})
}
