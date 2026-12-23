//go:build unix

package launcher

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// forwardingLaunch is a launch that runs as `go tool` runs a module's tool: it starts the steward, here a sleep, as a
// child, passes `SIGTERM` on to it, and ends once the child has. On a `SIGTERM` it writes `forwarded` to the file
// forwarded beside the fake go's own folder, only after the child it signalled has ended.
const forwardingLaunch = `trap 'kill -TERM "$child"; wait "$child"; echo forwarded >> "$(dirname "$0")/../forwarded"; exit 143' TERM
	sleep 120 &
	child=$!
	wait "$child"`

// A launch stopped at the bound is sent `SIGTERM` first, which `go tool` passes on to the steward it runs, so the
// steward ends with go rather than outliving it as go's orphan. Each of the check's four launches, stopped at the
// bound, leaves `forwarded` once: its child had ended before the launch did. The bound is on the machine's own clock, and
// long enough that a busy machine has the launch's shell running and its trap set before the stop comes.
func TestALaunchStoppedAtTheBoundEndsWhatItStarted(test *testing.T) {
	test.Parallel()
	repository := writeFakeRepository(test, forwardingLaunch, toolGoMod)
	problems := repository.check(test, Options{RunBound: 2 * time.Second})
	if len(problems) != 4 || !strings.Contains(problems[0].Message, "didn't end within 2 seconds, and was stopped") {
		test.Errorf("want each of the 4 launches stopped at the bound: %+v", problems)
	}
	forwarded, failure := os.ReadFile(filepath.Join(filepath.Dir(repository.launched), "forwarded"))
	if failure != nil {
		test.Fatalf("no launch was sent a signal it could pass on to its child: %v", failure)
	}
	if got := strings.Count(string(forwarded), "forwarded\n"); got != 4 {
		test.Errorf("%d launches passed the stop on to their child, want 4:\n%s", got, forwarded)
	}
}

// A launch that ignores `SIGTERM` is still stopped: it is killed once heldOutputBound passes after the bound, so the
// check ends whatever the launch does. Its sleep ends on its own a second later.
func TestALaunchThatIgnoresTheStopIsKilled(test *testing.T) {
	test.Parallel()
	repository := writeFakeRepository(test, "trap '' TERM\n\twhile :; do sleep 1; done", toolGoMod)
	began := time.Now()
	problems := repository.check(test, Options{RunBound: 300 * time.Millisecond})
	if len(problems) != 4 || !strings.Contains(problems[0].Message, "didn't end within 0.3 seconds, and was stopped") {
		test.Errorf("want each of the 4 launches stopped at the bound: %+v", problems)
	}
	// Four launches, each its bound and then heldOutputBound before the kill, with room for a loaded machine.
	if took := time.Since(began); took > 4*(300*time.Millisecond+heldOutputBound)+20*time.Second {
		test.Errorf("the check took %s, so a launch that ignored the stop wasn't killed", took)
	}
}
