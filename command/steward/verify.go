package main

import (
	"bytes"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/system-inc/steward-go/gotest"
	"github.com/system-inc/steward-go/report"
	"github.com/system-inc/steward-go/steward"
)

// generatorDirectory is the conformance generator's module, relative to the project's root.
const generatorDirectory = "conformance/generator"

// checkToolchain refuses the run unless the go on the path is the version the project declares, since a verdict
// from another toolchain would be a different judge's. gofmt comes with go, and the Format step that runs it is
// refused, naming it, when it isn't on the path.
func checkToolchain(stepContext *steward.Context) error {
	var standardOutput bytes.Buffer
	result, failure := stepContext.RunTool(steward.Tool{Name: "go", Arguments: []string{"env", "GOVERSION"}, StandardOutput: &standardOutput})
	if failure != nil {
		return failure
	}
	if result.Failed() {
		return steward.Refuse("go env GOVERSION failed, so the toolchain's version can't be read")
	}
	reported := strings.TrimSpace(standardOutput.String())
	if reported != "go"+goVersion {
		return steward.Refuse(fmt.Sprintf("this steward judges with go %s, and the go on the path reports %s", goVersion, reported))
	}
	return nil
}

// checkFormat holds every Go module to gofmt. gofmt is run from the root with the module as its argument, so
// the files it lists are already relative to the root.
func checkFormat(stepContext *steward.Context) error {
	modules, failure := gotest.Modules(stepContext.WorkingDirectory)
	if failure != nil {
		return failure
	}
	var unformatted []string
	for _, module := range modules {
		var standardOutput bytes.Buffer
		result, failure := stepContext.RunTool(steward.Tool{Name: "gofmt", Arguments: []string{"-l", module}, StandardOutput: &standardOutput})
		if failure != nil {
			return failure
		}
		listed := linesOf(standardOutput.String())
		outcome := report.StepPassed
		if result.Failed() || len(listed) > 0 {
			outcome = report.StepFailed
		}
		if failure := stepContext.Unit(report.UnitEnded{Name: module, Outcome: outcome, Seconds: result.Seconds}); failure != nil {
			return failure
		}
		for _, file := range listed {
			unformatted = append(unformatted, file)
			if failure := stepContext.Finding(report.Finding{File: new(file), Rule: "Gofmt", Message: "isn't laid out as gofmt lays it out"}); failure != nil {
				return failure
			}
		}
		// gofmt exits other than 0 only when it couldn't read a file, which lists nothing, so its own words say why.
		if result.Failed() {
			if failure := stepContext.Failure(report.Failure{
				Where:   new(module),
				Message: "gofmt couldn't read every file of " + module,
				Lines:   result.Lines(),
				Rerun:   new(shellCommand("gofmt", "-l", module)),
			}); failure != nil {
				return failure
			}
		}
	}
	if len(unformatted) == 0 {
		return nil
	}
	return stepContext.Fail(report.Failure{
		Message: "gofmt would lay out " + counted(len(unformatted), "file", "files") + " differently; gofmt -w fixes each",
		Lines:   unformatted,
		Rerun:   new(shellCommand(append([]string{"gofmt", "-d"}, unformatted...)...)),
	})
}

// dashPattern is an em-dash or an en-dash, spelled by code point so this file holds neither.
var dashPattern = regexp.MustCompile(`[\x{2013}\x{2014}]`)

// dashesKeptIn are where dashes belong: the conformance fixtures hold them on purpose, since a reader must
// read every character a report may carry.
var dashesKeptIn = []string{"conformance/report/", "conformance/commands/"}

// dashesRerun finds every dash outside the fixtures from the root, in bash or zsh, spelling each dash in its
// UTF-8 bytes so the command holds neither.
const dashesRerun = `grep -rn -e $'\xe2\x80\x93' -e $'\xe2\x80\x94' --exclude-dir=.git . | grep -v -e '^./conformance/report/' -e '^./conformance/commands/'`

// checkDashes refuses an em-dash or an en-dash in any file outside the fixtures. Readers clock them as written
// by a machine and stop reading, so this repository writes with commas and periods instead.
func checkDashes(stepContext *steward.Context) error {
	files, failure := projectFiles(stepContext.WorkingDirectory)
	if failure != nil {
		return failure
	}
	var found []string
	for _, file := range files {
		if slices.ContainsFunc(dashesKeptIn, func(kept string) bool { return strings.HasPrefix(file, kept) }) {
			continue
		}
		content, failure := readFile(stepContext.WorkingDirectory, file)
		if failure != nil {
			return failure
		}
		for _, match := range matchLines(content, dashPattern) {
			found = append(found, fmt.Sprintf("%s:%d", file, match.line))
			if failure := stepContext.Finding(report.Finding{
				File:    new(file),
				Line:    new(match.line),
				Column:  new(match.column),
				Rule:    "Dash",
				Message: "holds an em-dash or an en-dash; use a comma or a period, or say it another way",
			}); failure != nil {
				return failure
			}
		}
	}
	if len(found) == 0 {
		return nil
	}
	return stepContext.Fail(report.Failure{
		Message: "found an em-dash or an en-dash on " + counted(len(found), "line", "lines") + " outside the conformance fixtures",
		Lines:   found,
		Rerun:   new(dashesRerun),
	})
}

// projectWords are the projects that use this library, which this repository never names. Each is built
// from two pieces so this file doesn't name them either, and the rule can't flag its own list.
var projectWords = []string{"co" + "here", "lo" + "om", "ada" + "mic", "za" + "ch", "shack" + "ler"}

// projectWordsPattern finds any of projectWords as a whole word, in any case.
var projectWordsPattern = regexp.MustCompile(`(?i)\b(?:` + strings.Join(projectWords, "|") + `)\b`)

// checkNames refuses a file that names a project using the library, since a library that knows its users
// grows rules for them that no other project can read.
func checkNames(stepContext *steward.Context) error {
	files, failure := projectFiles(stepContext.WorkingDirectory)
	if failure != nil {
		return failure
	}
	var found []string
	for _, file := range files {
		content, failure := readFile(stepContext.WorkingDirectory, file)
		if failure != nil {
			return failure
		}
		for _, match := range matchLines(content, projectWordsPattern) {
			found = append(found, fmt.Sprintf("%s:%d %s", file, match.line, match.text))
			if failure := stepContext.Finding(report.Finding{
				File:    new(file),
				Line:    new(match.line),
				Column:  new(match.column),
				Rule:    "ProjectName",
				Message: "names " + match.text + ", a project that uses this library, and this repository names none",
			}); failure != nil {
				return failure
			}
		}
	}
	if len(found) == 0 {
		return nil
	}
	return stepContext.Fail(report.Failure{
		Message: "found a project that uses this library named on " + counted(len(found), "line", "lines"),
		Lines:   found,
		Rerun:   new(shellCommand("grep", "-rniwE", strings.Join(projectWords, "|"), "--exclude-dir=.git", ".")),
	})
}
