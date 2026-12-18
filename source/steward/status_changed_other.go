//go:build !darwin && !freebsd && !netbsd && !linux && !openbsd

package steward

import (
	"io/fs"
	"time"
)

// statusChangedAt is zero where the steward reads no time the disk keeps of a path's last change, so a copied tree is
// held to its sizes and modification times alone.
func statusChangedAt(fs.FileInfo) time.Time {
	return time.Time{}
}
