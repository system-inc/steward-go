package submit

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/system-inc/steward-go/source/steward"
)

// session is one submit's run: what starts its programs, the variables they run with, and where they run.
type session struct {
	cancel context.Context
	tools  steward.ToolRunner
	// variables are the process's, as the Environment read them, every program's starting set.
	variables map[string]string
	// root is where each program runs: the directory submit was started in, then the worktree's root once git names
	// it.
	root          string
	standardError io.Writer
}

// runAsked is one program for the session to run.
type runAsked struct {
	name      string
	arguments []string
	// variables are set for this program over the session's.
	variables map[string]string
	// said, when set, takes all the program says on both its streams, as it says it, and the ran keeps none of it.
	said io.Writer
}

// ran is how one program ended: the code it exited with, and what it printed on standard output and said on
// standard error, when it wasn't passed on as it came.
type ran struct {
	code   int
	output string
	said   string
}

// run runs a program at the session's root through its ToolRunner, and answers how it ended. A program that exited
// with another code than 0 is no error: the ran says so, and the caller decides. Only a program that couldn't be
// found or run answers an error.
func (session *session) run(asked runAsked) (ran, error) {
	if session.tools.Find == nil || session.tools.Run == nil {
		return ran{}, fmt.Errorf("submit was handed no way to run outside programs, so it can't run %s", asked.name)
	}
	program, failure := session.tools.Find(asked.name)
	if failure != nil {
		return ran{}, fmt.Errorf("%s isn't on the path, and submit needs it", asked.name)
	}
	merged := maps.Clone(session.variables)
	if merged == nil {
		merged = map[string]string{}
	}
	maps.Copy(merged, asked.variables)
	variables := make([]string, 0, len(merged))
	for _, name := range slices.Sorted(maps.Keys(merged)) {
		variables = append(variables, name+"="+merged[name])
	}
	var output, said bytes.Buffer
	command := steward.ToolCommand{
		Path:           program,
		Arguments:      slices.Clone(asked.arguments),
		Directory:      session.root,
		Variables:      variables,
		StandardInput:  strings.NewReader(""),
		StandardOutput: &output,
		StandardError:  &said,
	}
	if asked.said != nil {
		command.StandardOutput, command.StandardError = asked.said, asked.said
	}
	exit, failure := session.tools.Run(session.cancel, command)
	awaitOutput(exit)
	if failure != nil {
		return ran{}, fmt.Errorf("%s couldn't be run: %v", asked.name, failure)
	}
	return ran{code: exit.Code, output: output.String(), said: said.String()}, nil
}

// awaitOutput waits for a program's output to end once it has exited, for at most steward.DefaultHeldOutputBound,
// since something the program started and left running may hold it open without end. Past the bound it stops the
// reading and waits only for the readers to return, which they do promptly, so what was kept is never read while a
// reader may still write to it.
func awaitOutput(exit steward.ToolExit) {
	if exit.OutputEnded == nil {
		return
	}
	timer := time.NewTimer(steward.DefaultHeldOutputBound)
	defer timer.Stop()
	select {
	case <-exit.OutputEnded:
		return
	case <-timer.C:
	}
	if exit.StopReading != nil {
		exit.StopReading()
	}
	<-exit.OutputEnded
}

// git runs git with arguments at the session's root and answers what it printed, or an error in git's own words when
// it exited with another code than 0.
func (session *session) git(arguments ...string) (string, error) {
	return session.gitWith(nil, arguments...)
}

// gitWith is git with variables set over the session's.
func (session *session) gitWith(variables map[string]string, arguments ...string) (string, error) {
	result, failure := session.run(runAsked{name: "git", arguments: arguments, variables: variables})
	if failure != nil {
		return "", failure
	}
	if result.code != 0 {
		return "", fmt.Errorf("git %s exited %d: %s", strings.Join(arguments, " "), result.code, strings.TrimSpace(result.said))
	}
	return result.output, nil
}

// dirtyPaths are the paths of the worktree that hold a change, staged or not, or that the head doesn't track and git
// doesn't ignore, as `git status --porcelain` names them, and any submodule whose pin is staged. The status leaves
// submodules out, since git's status refuses a submodule whose checkout is a link to another; the staged pins are read
// apart, from the index alone, which never reads a submodule's checkout.
func (session *session) dirtyPaths() ([]string, error) {
	status, failure := session.git("status", "--porcelain", "-z", "--untracked-files=all", "--ignore-submodules=all")
	if failure != nil {
		return nil, fmt.Errorf("reading the worktree's status: %w", failure)
	}
	dirty := []string{}
	entries := strings.Split(strings.TrimRight(status, "\x00"), "\x00")
	for index := 0; index < len(entries); index++ {
		entry := entries[index]
		if len(entry) < 4 {
			continue
		}
		dirty = append(dirty, entry[3:])
		// A rename or a copy names its source in the entry after its own, which is no change of its own to name.
		if entry[0] == 'R' || entry[0] == 'C' {
			index++
		}
	}
	staged, failure := session.git("diff-index", "--cached", "--name-only", "-z", "HEAD")
	if failure != nil {
		return nil, fmt.Errorf("reading the worktree's staged changes: %w", failure)
	}
	for _, stagedPath := range strings.Split(strings.TrimRight(staged, "\x00"), "\x00") {
		if stagedPath != "" && !slices.Contains(dirty, stagedPath) {
			dirty = append(dirty, stagedPath)
		}
	}
	return dirty, nil
}

// changedFiles are where head leaves baseRef, the ref submit fetched origin's base into, and the files head changes
// against it, as `git diff --name-only --no-renames` names them, deleted ones among them.
func (session *session) changedFiles(baseRef string, head string) (string, []string, error) {
	forkPoint, failure := session.git("merge-base", baseRef, head)
	if failure != nil {
		return "", nil, fmt.Errorf("reading where %s leaves %s: %w", short(head), strings.TrimPrefix(baseRef, "refs/remotes/"), failure)
	}
	forkPoint = strings.TrimSpace(forkPoint)
	names, failure := session.git("diff", "--name-only", "--no-renames", "-z", forkPoint, head)
	if failure != nil {
		return "", nil, fmt.Errorf("reading what %s changes: %w", short(head), failure)
	}
	changed := []string{}
	for _, name := range strings.Split(strings.TrimRight(names, "\x00"), "\x00") {
		if name != "" {
			changed = append(changed, name)
		}
	}
	return forkPoint, changed, nil
}
