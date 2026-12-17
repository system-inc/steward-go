//go:build unix

package launcher

import (
	"os/exec"
	"syscall"
)

// stoppedGently has command, once its bound passes, sent `SIGTERM` rather than killed at once. `go tool` passes
// `SIGTERM` on to the tool it runs and ends when the tool does, so the steward a launch started ends with it; a kill of
// go alone would leave the steward running, since go runs it as a child. The signal goes to the process command's own
// start made, and Wait kills that same process once WaitDelay passes if it is still running.
func stoppedGently(command *exec.Cmd) {
	command.Cancel = func() error {
		return command.Process.Signal(syscall.SIGTERM)
	}
}
