//go:build unix

package steward

import (
	"os/exec"
	"syscall"
)

// exitSignal is the number of the signal that stopped a program, 0 when none did.
func exitSignal(exited *exec.ExitError) int {
	status, isStatus := exited.Sys().(syscall.WaitStatus)
	if !isStatus || !status.Signaled() {
		return 0
	}
	return int(status.Signal())
}
