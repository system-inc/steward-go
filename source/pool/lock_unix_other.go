//go:build unix && !linux

package pool

import "syscall"

// setLock is fcntl's command that sets a lock without waiting.
const setLock = syscall.F_SETLK
