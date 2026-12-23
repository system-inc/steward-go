package main

import (
	"fmt"
	"io"
	"path/filepath"

	"github.com/system-inc/steward-go/source/gotest"
	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// exampleDirectory is the smallest Go project built on this library, relative to the project's root: a module of its
// own, with its steward at steward/main.go and its door the `tool` line of its own go.mod, laid out
// as the standard lays out every Go project, so it can be copied out whole.
const exampleDirectory = "example"

// exampleWorkspace is the example's own workspace file, relative to the project's root, which uses the example and
// replaces the library it requires with this tree's. It replaces the library rather than using it, since go gives every
// used module's tool lines to the whole workspace, so this repository's `steward` tool would stand beside the
// example's. go reads it only when GOWORK names it.
const exampleWorkspace = "example.go.work"

// exampleNotNowExit is the exit the example's steward answers for the box's gap
// (libraries/nexus/source/steward/contract/Commands.md, Exit codes), which `go tool` passes through unchanged.
const exampleNotNowExit = 75

// exampleHeld is why the example's Unit is Skipped when its verify answers NotNow: it judged nothing, and holds this run.
const exampleHeld = "not run: the example's verify was held"

// exampleRunnerVariables are the runner's variables this run was handed that the example's verify runs without. Each
// names this repository's run: its commits, its task, its caches and where its artifacts go. Without them the example's
// steward judges the checkout as a person's Local run does, which is the change's tree, since a step's tools run in
// the checkout, and it writes nothing where this run's runner keeps what is this run's own. STEWARD_VERDICTS_DIRECTORY
// reaches no tool at all, and STEWARD_REPLAY is set apart (verifyExample).
var exampleRunnerVariables = []string{
	steward.VariableRunReason, steward.VariableChangeCommit, steward.VariableBaseCommit, steward.VariableGitRepository,
	steward.VariableTask, steward.VariablePreviousBaseline, steward.VariableCacheDirectory,
	steward.VariableArtifactsDirectory,
}

// verifyExample runs the example's own verify as a runner launches a Go project's steward, `go tool steward verify`
// from the example's root (libraries/nexus/source/steward/contract/Commands.md, Launching a steward), so every change
// to the library is proven against the smallest project built on it, through the door a runner uses. go builds the
// example's steward from the example's own workspace, exampleWorkspace at the project's root, so it is built on the
// library in this same tree, offline: `GOPROXY` is off, `GOWORK` names that workspace whatever the box's environment
// names, and `GOFLAGS` is unset.
//
// It hands --all on to the example's verify when this run was given it, and the command that reruns it carries it too,
// with the `GOWORK` that builds the example on this tree's library, without which go would build it on the published
// one the example requires.
//
// The example's verify replays only what this run may: under STEWARD_REPLAY None, and on Warm and ReleaseCandidate,
// which judge everything whole (gotest.RunsEveryTest), its STEWARD_REPLAY is None, and Kept otherwise. Its report is
// written to its standard output and dropped, so its frames never stand beside this run's own report, and what it says
// on standard error, each failure and the command that reruns it, passes on as this step's words.
//
// The example is one Unit. Its verify failing, or go failing to build its steward, fails the step with the example's
// last lines and the command that reruns it; its steward answering NotNow, the box's gap, holds the run NotNow.
func verifyExample(stepContext *steward.Context) error {
	replay := steward.ReplayKept
	if stepContext.Replay() == steward.ReplayNone || gotest.RunsEveryTest(stepContext.RunReason()) {
		replay = steward.ReplayNone
	}
	// go takes only a whole path in GOWORK.
	workspace := filepath.Join(stepContext.WorkingDirectory, exampleWorkspace)
	arguments := []string{"tool", "steward", "verify"}
	// A library's verify is launched with --all when its project's run was given it
	// (libraries/nexus/source/steward/contract/Commands.md, Arguments).
	if stepContext.All() {
		arguments = append(arguments, "--all")
	}
	result, failure := stepContext.RunTool(steward.Tool{
		Name:           "go",
		UnderTest:      true,
		Arguments:      append(arguments, "--report", "Log"),
		Directory:      exampleDirectory,
		StandardOutput: io.Discard,
		Variables:      map[string]string{"GOPROXY": "off", "GOWORK": workspace, steward.VariableReplay: string(replay)},
		Unset:          append([]string{"GOFLAGS"}, exampleRunnerVariables...),
	})
	if failure != nil {
		return failure
	}
	outcome := report.StepPassed
	var reason *string
	if result.Failed() {
		outcome = report.StepFailed
	}
	if result.ExitCode == exampleNotNowExit {
		outcome = report.StepSkipped
		reason = new(exampleHeld)
	}
	if failure := stepContext.Unit(report.UnitEnded{Name: exampleDirectory, Outcome: outcome, Seconds: result.Seconds, Reason: reason}); failure != nil {
		return failure
	}
	switch {
	case result.ExitCode == exampleNotNowExit:
		return steward.NotNow("the example's own verify said not now, the box's gap")
	case result.Failed():
		return stepContext.Fail(report.Failure{
			Where:   new(exampleDirectory),
			Message: fmt.Sprintf("the example's own verify failed, exiting %d", result.ExitCode),
			Lines:   result.Lines(),
			Rerun:   new(`GOWORK="$PWD/` + exampleWorkspace + `" ` + shellCommand(append([]string{"go", "-C", exampleDirectory}, arguments...)...)),
		})
	}
	return nil
}
