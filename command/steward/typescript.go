package main

import (
	"bytes"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/system-inc/steward-go/record"
	"github.com/system-inc/steward-go/steward"
)

// typescriptPackage is the TypeScript package's directory, relative to the project's root.
const typescriptPackage = "typescript"

// checkNode refuses the run unless the node on the path is the version the project declares, since the TypeScript
// side's verdict from another runtime would be a different judge's.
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
		return steward.Refuse(fmt.Sprintf("this steward judges the TypeScript package with node %s, and the node on the path reports %s", nodeVersion, reported))
	}
	return nil
}

// installPackages lays the TypeScript package's dependencies exactly as its lockfile pins them, taking them from the
// machine's store when it holds them, so the checks after it judge with the tools the lockfile names.
func installPackages(stepContext *steward.Context) error {
	result, failure := stepContext.RunTool(steward.Tool{
		Name:      "pnpm",
		Arguments: []string{"install", "--frozen-lockfile", "--prefer-offline"},
		Directory: typescriptPackage,
	})
	if failure != nil {
		return failure
	}
	if !result.Failed() {
		return nil
	}
	return stepContext.Failure(record.Failure{
		Where:   new(typescriptPackage),
		Message: "pnpm couldn't lay the TypeScript package's dependencies as its lockfile pins them",
		Lines:   result.Lines(),
		Rerun:   new(shellCommand("pnpm", "--dir", typescriptPackage, "install", "--frozen-lockfile")),
	})
}

// buildJavaScript builds the TypeScript package as it is packed, JavaScript with a declaration beside each file, so a
// change that can't be built fails here rather than in a project that installs it. The build is checked and never
// committed: it lands in the package's build directory, which git ignores.
func buildJavaScript(stepContext *steward.Context) error {
	result, failure := stepContext.RunTool(steward.Tool{Name: "pnpm", Arguments: []string{"run", "build"}, Directory: typescriptPackage})
	if failure != nil {
		return failure
	}
	outcome := record.StepPassed
	if result.Failed() {
		outcome = record.StepFailed
	}
	if failure := stepContext.Unit(record.UnitEnded{Name: typescriptPackage, Outcome: outcome, Seconds: result.Seconds}); failure != nil {
		return failure
	}
	if !result.Failed() {
		return nil
	}
	return stepContext.Fail(record.Failure{
		Where:   new(typescriptPackage),
		Message: "the TypeScript package doesn't build to JavaScript",
		Lines:   result.Lines(),
		Rerun:   new(shellCommand("pnpm", "--dir", typescriptPackage, "run", "build")),
	})
}

// typeFindingPattern is one error tsc prints: a file, its line and column, and what it found.
var typeFindingPattern = regexp.MustCompile(`^([^\s(]+\.ts)\((\d+),(\d+)\): (.+)$`)

// checkTypes holds the TypeScript package to its compiler's strict checks, each error a Finding on its file.
func checkTypes(stepContext *steward.Context) error {
	result, failure := stepContext.RunTool(steward.Tool{Name: "pnpm", Arguments: []string{"exec", "tsc", "--noEmit", "-p", "."}, Directory: typescriptPackage})
	if failure != nil {
		return failure
	}
	outcome := record.StepPassed
	if result.Failed() {
		outcome = record.StepFailed
	}
	if failure := stepContext.Unit(record.UnitEnded{Name: typescriptPackage, Outcome: outcome, Seconds: result.Seconds}); failure != nil {
		return failure
	}
	if !result.Failed() {
		return nil
	}
	for _, line := range linesOf(string(result.Output)) {
		parts := typeFindingPattern.FindStringSubmatch(line)
		if parts == nil {
			continue
		}
		lineNumber, _ := strconv.ParseUint(parts[2], 10, 64)
		columnNumber, _ := strconv.ParseUint(parts[3], 10, 64)
		if failure := stepContext.Finding(record.Finding{
			File: new(typescriptPackage + "/" + parts[1]), Line: new(lineNumber), Column: new(columnNumber), Rule: "Types", Message: parts[4],
		}); failure != nil {
			return failure
		}
	}
	return stepContext.Failure(record.Failure{
		Where:   new(typescriptPackage),
		Message: "tsc found type errors in the TypeScript package",
		Lines:   result.Lines(),
		Rerun:   new(shellCommand("pnpm", "--dir", typescriptPackage, "exec", "tsc", "--noEmit", "-p", ".")),
	})
}

// runVitest runs the TypeScript package's tests, the conformance cases among them, and fails with vitest's own last
// lines when any test fails.
func runVitest(stepContext *steward.Context) error {
	result, failure := stepContext.RunTool(steward.Tool{
		Name:      "pnpm",
		Arguments: []string{"exec", "vitest", "run"},
		Directory: typescriptPackage,
		// Vitest colors its words for a terminal unless told not to, and a record's lines are read as text.
		Variables: map[string]string{"NO_COLOR": "1"},
	})
	if failure != nil {
		return failure
	}
	outcome := record.StepPassed
	if result.Failed() {
		outcome = record.StepFailed
	}
	if failure := stepContext.Unit(record.UnitEnded{Name: typescriptPackage, Outcome: outcome, Seconds: result.Seconds}); failure != nil {
		return failure
	}
	if !result.Failed() {
		return nil
	}
	return stepContext.Failure(record.Failure{
		Where:   new(typescriptPackage),
		Message: "the TypeScript package's tests failed",
		Lines:   result.Lines(),
		Rerun:   new(shellCommand("pnpm", "--dir", typescriptPackage, "exec", "vitest", "run")),
	})
}
