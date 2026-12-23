package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// nexusSteward holds what this repository reads from nexus, relative to nexusDirectory: the contract under contract/
// and the golden reports report's tests read, under report/tests/.
const nexusSteward = "source/steward"

// checkFixtures holds nexus to the commit this repository pins, its steward directory as that commit has it, so the
// golden reports the Tests step reads are the contract's own. Git tells a submodule that was never checked out by a `-`
// before its line, and one checked out at another commit by a `+`. The contract and the golden reports are nexus's to
// write and judge, so this step reads them and changes nothing. A runner may lay
// nexus as plain files with no .git of its own, whether or not the root has one, and git then calls it never checked out.
// For a change the runner names it is held to the change's own copy instead (checkLaidFixtures).
func checkFixtures(stepContext *steward.Context) error {
	if _, failure := os.Lstat(filepath.Join(stepContext.WorkingDirectory, filepath.FromSlash(nexusDirectory), ".git")); errors.Is(failure, fs.ErrNotExist) {
		pinned, failure := stepContext.ChangeFiles()
		if !errors.Is(failure, steward.ErrChangeIsCheckout) {
			if failure != nil {
				return failure
			}
			return checkLaidFixtures(stepContext, pinned)
		}
	}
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

// checkLaidFixtures holds nexus's steward directory, as it was laid with no .git of its own, to the change's own copy,
// which the library lays from git's objects at the commit this repository pins: pinned are the change's files. The tests
// read the golden reports from the tree they run in, so a file laid otherwise, missing or added there would be read as
// nexus's.
func checkLaidFixtures(stepContext *steward.Context, pinned []string) error {
	root, failure := changeTree(stepContext)
	if failure != nil {
		return failure
	}
	directory := nexusDirectory + "/" + nexusSteward
	laid, failure := filesBelow(stepContext.WorkingDirectory, directory)
	if failure != nil {
		return failure
	}
	pinned = slices.DeleteFunc(pinned, func(file string) bool { return !strings.HasPrefix(file, directory+"/") })
	if len(pinned) == 0 {
		return stepContext.Fail(report.Failure{
			Where:   new(nexusDirectory),
			Message: "the change holds no file under " + directory + ", so the golden reports can't be read",
		})
	}
	var changed []string
	for _, file := range pinned {
		if !slices.Contains(laid, file) {
			changed = append(changed, file+" is missing")
			continue
		}
		want, failure := readFile(root, file)
		if failure != nil {
			return failure
		}
		have, failure := readFile(stepContext.WorkingDirectory, file)
		if failure != nil {
			return failure
		}
		if !bytes.Equal(have, want) {
			changed = append(changed, file+" differs")
		}
	}
	for _, file := range laid {
		if !slices.Contains(pinned, file) {
			changed = append(changed, file+" is added")
		}
	}
	outcome := report.StepPassed
	if len(changed) > 0 {
		outcome = report.StepFailed
	}
	if failure := stepContext.Unit(report.UnitEnded{Name: directory, Outcome: outcome}); failure != nil {
		return failure
	}
	if len(changed) == 0 {
		return nil
	}
	return stepContext.Fail(report.Failure{
		Where:   new(nexusDirectory),
		Message: directory + " was laid otherwise than the commit this repository pins on " + counted(len(changed), "path", "paths"),
		Lines:   changed,
	})
}

// filesBelow are every file and link under directory in root, relative to root with forward slashes, in lexical order,
// none when the directory isn't there.
func filesBelow(root string, directory string) ([]string, error) {
	var files []string
	failure := filepath.WalkDir(filepath.Join(root, filepath.FromSlash(directory)), func(walked string, entry fs.DirEntry, walkFailure error) error {
		if walkFailure != nil || entry.IsDir() {
			return walkFailure
		}
		relative, failure := filepath.Rel(root, walked)
		files = append(files, filepath.ToSlash(relative))
		return failure
	})
	if failure != nil && !errors.Is(failure, fs.ErrNotExist) {
		return nil, fmt.Errorf("%s couldn't be listed: %v", directory, causeOf(failure))
	}
	return files, nil
}
