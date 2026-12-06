package release

import (
	"bytes"
	"errors"
	"fmt"
	"os/exec"
	"strings"

	"github.com/system-inc/steward-go/source/steward"
)

// Git runs git in the project's root with arguments, handing it input on its standard input, and answers what it
// printed and how it exited. A git that ran and exited with another code than 0 is no error: the result says so, and
// the caller decides, since some of git's answers are a code (`merge-base --is-ancestor` says no with 1). Only a git
// that couldn't be run answers an error. A release step wires it to RunTool through GitThrough; a test hands a fake,
// so no test starts git.
type Git func(input string, arguments ...string) (GitResult, error)

// GitResult is how one git ended.
type GitResult struct {
	// Output is what git printed on standard output, whole.
	Output string
	// ExitCode is the code it exited with.
	ExitCode int
	// Lines are the end of what it said on standard error, held to a Failure's bounds, for a reason that quotes it.
	Lines []string
}

// GitThrough is a Git that runs git through the step's RunTool, so what git says reaches the step's log and the
// standard command's deadline stops it.
func GitThrough(stepContext *steward.Context) Git {
	return func(input string, arguments ...string) (GitResult, error) {
		var output bytes.Buffer
		tool := steward.Tool{Name: "git", Arguments: arguments, StandardOutput: &output}
		if input != "" {
			tool.StandardInput = strings.NewReader(input)
		}
		result, failure := stepContext.RunTool(tool)
		if failure != nil {
			return GitResult{}, failure
		}
		return GitResult{Output: output.String(), ExitCode: result.ExitCode, Lines: result.Lines()}, nil
	}
}

// GitIn is a Git that runs the git on the path in directory, for a project's own command outside the five standard
// commands, such as the release plan a runner asks for before it runs release (PlanCommand). It hands git the
// process's variables.
func GitIn(directory string) Git {
	return func(input string, arguments ...string) (GitResult, error) {
		command := exec.Command("git", arguments...)
		command.Dir = directory
		command.Stdin = strings.NewReader(input)
		var output, said bytes.Buffer
		command.Stdout = &output
		command.Stderr = &said
		failure := command.Run()
		var exited *exec.ExitError
		switch {
		case errors.As(failure, &exited):
			return GitResult{Output: output.String(), ExitCode: exited.ExitCode(), Lines: saidLines(said.String())}, nil
		case failure != nil:
			return GitResult{}, failure
		}
		return GitResult{Output: output.String(), Lines: saidLines(said.String())}, nil
	}
}

// saidLines are text's lines, its last empty one left out.
func saidLines(text string) []string {
	text = strings.TrimRight(text, "\n")
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

// gitOutput is what git printed with arguments and no input, or an error naming the command and quoting what git
// said when it exited with another code than 0.
func gitOutput(git Git, arguments ...string) (string, error) {
	return gitOutputWith(git, "", arguments...)
}

// gitOutputWith is gitOutput handing git input.
func gitOutputWith(git Git, input string, arguments ...string) (string, error) {
	result, failure := git(input, arguments...)
	if failure != nil {
		return "", failure
	}
	if result.ExitCode != 0 {
		said := ""
		if len(result.Lines) > 0 {
			said = ": " + strings.Join(result.Lines, "; ")
		}
		return "", fmt.Errorf("git %s exited %d%s", strings.Join(arguments, " "), result.ExitCode, said)
	}
	return result.Output, nil
}

// headCommit is the commit the checkout has checked out, 40 lowercase hex digits.
func headCommit(git Git) (string, error) {
	output, failure := gitOutput(git, "rev-parse", "--verify", "HEAD^{commit}")
	if failure != nil {
		return "", failure
	}
	commit := strings.TrimSpace(output)
	if !isCommit(commit) {
		return "", fmt.Errorf("git rev-parse names HEAD as %q, which isn't 40 lowercase hex digits", commit)
	}
	return commit, nil
}

// workingTreeChanges are the paths the working tree holds and HEAD doesn't, a line each as `git status --porcelain`
// says it: changed, staged, deleted, and untracked files one by one, since go build compiles an untracked file in a
// package's directory. Ignored files aren't said, so a build's own output left from a run before is no change.
func workingTreeChanges(git Git) ([]string, error) {
	output, failure := gitOutput(git, "status", "--porcelain", "--untracked-files=all")
	if failure != nil {
		return nil, failure
	}
	return saidLines(output), nil
}

// isCommit says whether text is a full commit as git names one in a SHA-1 repository: 40 lowercase hex digits.
func isCommit(text string) bool {
	if len(text) != 40 {
		return false
	}
	for _, character := range text {
		if (character < '0' || character > '9') && (character < 'a' || character > 'f') {
			return false
		}
	}
	return true
}
