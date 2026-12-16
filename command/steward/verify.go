package main

import (
	"bytes"
	"fmt"
	"path"
	"regexp"
	"strings"

	"github.com/system-inc/steward-go/source/gotest"
	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// checkToolchain holds the run unless the go on the path is the version the project declares, since a verdict from
// another toolchain would be a different judge's. A go of another version is the box's gap, since another box may hold
// the declared one, so the run is NotNow rather than refused (libraries/nexus/source/steward/contract/Commands.md,
// describe, The install). gofmt comes with go, and the Format step that runs it is held, naming it, when it isn't on
// the path.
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
		return steward.NotNow(fmt.Sprintf("this steward judges with go %s, and the go on the path reports %s: the box's gap", goVersion, reported))
	}
	return nil
}

// checkFormat holds every Go file of each module to gofmt, the files projectFiles lists, so what it sets aside is
// judged by its own repository and not here. gofmt is run from the root with the files as its arguments, so the files
// it lists are already relative to the root.
func checkFormat(stepContext *steward.Context) error {
	root, failure := changeTree(stepContext)
	if failure != nil {
		return failure
	}
	modules, failure := gotest.Modules(root)
	if failure != nil {
		return failure
	}
	files, failure := projectFiles(root)
	if failure != nil {
		return failure
	}
	var unformatted []string
	for _, module := range modules {
		moduleFiles := goFilesOf(files, module)
		// gofmt handed no file reads standard input, so a module with no Go file of its own is left out.
		if len(moduleFiles) == 0 {
			continue
		}
		var standardOutput bytes.Buffer
		result, failure := stepContext.RunTool(steward.Tool{Name: "gofmt", UnderTest: true, Arguments: append([]string{"-l"}, moduleFiles...), StandardOutput: &standardOutput})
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
			if failure := stepContext.Finding(report.Finding{File: new(file), Rule: "Gofmt", Message: "isn't formatted as gofmt formats it"}); failure != nil {
				return failure
			}
		}
		// gofmt exits other than 0 only when it couldn't read a file, which lists nothing, so its own words say why.
		if result.Failed() {
			if failure := stepContext.Failure(report.Failure{
				Where:   new(module),
				Message: "gofmt couldn't read every file of " + module,
				Lines:   result.Lines(),
				Rerun:   new(shellCommand(append([]string{"gofmt", "-l"}, moduleFiles...)...)),
			}); failure != nil {
				return failure
			}
		}
	}
	if len(unformatted) == 0 {
		return nil
	}
	return stepContext.Fail(report.Failure{
		Message: "gofmt would format " + counted(len(unformatted), "file", "files") + " differently; gofmt -w fixes each",
		Lines:   unformatted,
		Rerun:   new(shellCommand(append([]string{"gofmt", "-d"}, unformatted...)...)),
	})
}

// goFilesOf are the Go files among files, relative to the root, that lie in the module directory given.
func goFilesOf(files []string, module string) []string {
	var goFiles []string
	for _, file := range files {
		if path.Ext(file) == ".go" && (module == gotest.RootModule || strings.HasPrefix(file, module+"/")) {
			goFiles = append(goFiles, file)
		}
	}
	return goFiles
}

// dashPattern is an em-dash or an en-dash, spelled by code point so this file holds neither.
var dashPattern = regexp.MustCompile(`[\x{2013}\x{2014}]`)

// dashesRerun finds every dash in the project's own files from the root, in bash or zsh, spelling each dash in its
// UTF-8 bytes so the command holds neither.
const dashesRerun = `grep -rn -e $'\xe2\x80\x93' -e $'\xe2\x80\x94' --exclude-dir=.git . | grep -v '^./` + nexusDirectory + `/'`

// checkDashes refuses an em-dash or an en-dash in any of the project's own files. Readers clock them as written by a
// machine and stop reading, so this repository writes with commas and periods instead. Nexus's golden reports hold
// dashes on purpose, since a reader must read every character a report may carry, and nexus is set aside.
func checkDashes(stepContext *steward.Context) error {
	root, failure := changeTree(stepContext)
	if failure != nil {
		return failure
	}
	files, failure := projectFiles(root)
	if failure != nil {
		return failure
	}
	var found []string
	for _, file := range files {
		content, failure := readFile(root, file)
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
		Message: "found an em-dash or an en-dash on " + counted(len(found), "line", "lines"),
		Lines:   found,
		Rerun:   new(dashesRerun),
	})
}

// projectWords are the projects that use this library, which this repository never names. Each is built
// from two pieces so this file doesn't name them either, and the rule can't flag its own list.
var projectWords = []string{"co" + "here", "lo" + "om", "ada" + "mic", "za" + "ch", "shack" + "ler"}

// projectWordsPattern finds any of projectWords as a whole word, in any case.
var projectWordsPattern = regexp.MustCompile(`(?i)\b(?:` + strings.Join(projectWords, "|") + `)\b`)

// checkNames refuses a file of the project's own that names a project using the library, since a library that knows
// its users grows rules for them that no other project can read. Nexus is set aside: its contract lists the readers
// of the format by name, and nexus's own rules judge it.
func checkNames(stepContext *steward.Context) error {
	root, failure := changeTree(stepContext)
	if failure != nil {
		return failure
	}
	files, failure := projectFiles(root)
	if failure != nil {
		return failure
	}
	var found []string
	for _, file := range files {
		content, failure := readFile(root, file)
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
		Rerun:   new(shellCommand("grep", "-rniwE", strings.Join(projectWords, "|"), "--exclude-dir=.git", ".") + " | grep -v '^./" + nexusDirectory + "/'"),
	})
}
