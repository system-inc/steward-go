//go:build !unix

package launcher

import "os/exec"

// stoppedGently leaves command's stop as os/exec makes it, a kill of the process its start made, since a system with
// no Unix signals has no gentler one to send.
func stoppedGently(*exec.Cmd) {
	// The default stop, a kill, is the only one here.
}
