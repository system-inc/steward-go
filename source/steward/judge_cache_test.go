package steward_test

import (
	"strings"
	"testing"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// runStarted runs verify of a project with one step, built from builtFrom, its own program at executable.
func runStarted(test *testing.T, executable string, builtFrom steward.BuiltFrom, arguments ...string) ran {
	test.Helper()
	command := arguments
	if len(command) == 0 {
		command = []string{"verify"}
	}
	return runCommand(test, verifyProject(step(&journal{}, "Tests", report.PhaseTest, nil)), setup{
		arguments:  command,
		executable: executable,
		variables:  map[string]string{steward.VariableBuiltFrom: string(builtFrom), steward.VariableBaseCommit: exampleBase},
	})
}

// TestAJudgeStartedByGoRunIsRefusedWhenBuiltFromTheBase holds the run to libraries/nexus/source/steward/contract/
// Commands.md's entry: a steward built from the base whose own program `go run` built, from go's build cache, which a
// step's code can write, refuses before any step, describe included, exit 2, its report holding no step, its reason
// naming go run; built from the change, a person's run, it runs.
func TestAJudgeStartedByGoRunIsRefusedWhenBuiltFromTheBase(test *testing.T) {
	test.Parallel()
	for _, executable := range []string{
		"/tmp/go-build1422259703/b001/exe/steward",
		"/private/var/folders/xy/T/go-build640813726/b001/exe/steward",
	} {
		for _, arguments := range [][]string{{"verify"}, {"describe"}} {
			fromBase := runStarted(test, executable, steward.BuiltFromBase, arguments...)
			expectExit(test, fromBase, 2)
			read := readLog(test, fromBase)
			// Describe says its declaration before the refusal, as on every refused describe, and judges nothing.
			want := map[string]string{
				"verify":   "Begin Verify End Refused",
				"describe": "Begin Describe Declaration End Refused",
			}
			if said := strings.Join(describe(read), " "); said != want[arguments[0]] {
				test.Errorf("%s started at %s wrote %s, want %s", arguments[0], executable, said, want[arguments[0]])
			}
			end, isEnd := read.Objects[len(read.Objects)-1].Object.(report.End)
			if !isEnd || end.Reason == nil || !strings.Contains(*end.Reason, "go run") {
				test.Errorf("the refusal's reason is %v, want it to name go run", end.Reason)
			}
			if !strings.Contains(fromBase.stderr, "go run") {
				test.Errorf("standard error doesn't name go run:\n%s", fromBase.stderr)
			}
			fromCandidate := runStarted(test, executable, steward.BuiltFromCandidate, arguments...)
			expectExit(test, fromCandidate, 0)
		}
	}
}

// TestAJudgeBuiltColdRuns runs a steward built from the base whose program lies anywhere `go run` doesn't build one:
// the entry's scratch, a path that only looks like go run's, and none read.
func TestAJudgeBuiltColdRuns(test *testing.T) {
	test.Parallel()
	for _, executable := range []string{
		"",
		"/tmp/steward-go-steward.Ab12Cd/steward",
		"/tmp/go-build/b001/exe/steward",
		"/tmp/go-buildings1/b001/exe/steward",
		"/tmp/go-build1422259703/b001/steward",
		"/tmp/exe/go-build1422259703/steward",
		"/tmp/go-build1422259703/b001/exe/steward/inner",
	} {
		expectExit(test, runStarted(test, executable, steward.BuiltFromBase), 0)
	}
}

// TestAReleaseCandidateBuiltFromTheBaseRefusesAJudgeStartedByGoRun holds a ReleaseCandidate run to the same entry: the
// base it judges built the steward, which the entry builds cold, so a program `go run` built from go's build cache,
// which a step's code can write, is refused before any step, exit 2, and one built cold runs.
func TestAReleaseCandidateBuiltFromTheBaseRefusesAJudgeStartedByGoRun(test *testing.T) {
	test.Parallel()
	releaseCandidate := map[string]string{
		steward.VariableRunReason: string(report.RunReasonReleaseCandidate), steward.VariableBaseCommit: exampleBase,
		steward.VariableBuiltFrom: string(steward.BuiltFromBase),
	}
	project := verifyProject(step(&journal{}, "Tests", report.PhaseTest, nil))
	byGoRun := runCommand(test, project, setup{
		arguments: []string{"verify"}, executable: "/tmp/go-build1422259703/b001/exe/steward", variables: releaseCandidate,
	})
	expectExit(test, byGoRun, 2)
	expectReport(test, readLog(test, byGoRun), "Begin Verify", "End Refused")
	if !strings.Contains(byGoRun.stderr, "go run") {
		test.Errorf("standard error doesn't name go run:\n%s", byGoRun.stderr)
	}
	cold := runCommand(test, project, setup{
		arguments: []string{"verify"}, executable: "/tmp/steward-go-steward.Ab12Cd/steward", variables: releaseCandidate,
	})
	expectExit(test, cold, 0)
}
