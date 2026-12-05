package main

import (
	"path/filepath"

	"github.com/system-inc/steward-go/steward"
)

// conformanceDirectory holds the fixtures, relative to the project's root.
const conformanceDirectory = "conformance"

// generators are this repository's generators, which generate writes and verify's Fixtures step checks.
var generators = []steward.Generator{{
	Name:  "conformance",
	Owns:  []string{conformanceDirectory + "/report", conformanceDirectory + "/commands"},
	Write: writeFixtures,
	Rerun: shellCommand("go", "-C", generatorDirectory, "run", ".", "-write"),
}}

// writeFixtures runs the conformance generator with -write, its -output the conformance directory of the scratch
// directory it is handed, so it writes every fixture there and nothing into the tree.
func writeFixtures(stepContext *steward.Context, output string) error {
	written, failure := stepContext.RunTool(steward.Tool{
		Name:      "go",
		Arguments: []string{"run", ".", "-write", "-output", filepath.Join(output, conformanceDirectory)},
		Directory: generatorDirectory,
	})
	if failure != nil {
		return failure
	}
	if written.Failed() {
		return &steward.GeneratorFailure{Message: "it couldn't write its cases", Lines: written.Lines()}
	}
	return nil
}

// generateFixtures writes every conformance fixture again, and removes any no case writes. A fixture no case
// writes any more is removed, since a case that tests nothing would still be read by every implementation's
// suite and counted as passing.
func generateFixtures(stepContext *steward.Context) error {
	return steward.RunGenerators(stepContext, generators)
}

// checkFixtures finds every conformance fixture that differs from the case that writes it, is missing, or is
// written by no case, writing nothing.
func checkFixtures(stepContext *steward.Context) error {
	return steward.CheckGenerators(stepContext, generators)
}
