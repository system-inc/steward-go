//go:build !unix

package steward

import "os/exec"

// exitSignal names no signal where a program's exit holds none a shell would number.
func exitSignal(*exec.ExitError) int {
	return 0
}
