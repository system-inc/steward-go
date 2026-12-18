//go:build darwin || freebsd || netbsd

package steward

import (
	"io/fs"
	"syscall"
	"time"
)

// statusChangedAt is when the disk last changed information's path, its bytes or its mode, which no process can set
// back, zero when the system's own record of the path isn't there to read.
func statusChangedAt(information fs.FileInfo) time.Time {
	status, isStatus := information.Sys().(*syscall.Stat_t)
	if !isStatus {
		return time.Time{}
	}
	return time.Unix(status.Ctimespec.Unix())
}
