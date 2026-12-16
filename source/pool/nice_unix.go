//go:build unix && !linux

package pool

import "syscall"

// SetNiceness makes this process, and so every command it starts next, at least niceness nice. A process already nicer
// keeps its own, since a lower niceness takes privileges: a run never starts a command ahead of where it was started.
func SetNiceness(niceness int) error {
	current, failure := currentNiceness()
	if failure != nil {
		return failure
	}
	if current >= niceness {
		return nil
	}
	return syscall.Setpriority(syscall.PRIO_PROCESS, 0, niceness)
}

// currentNiceness is this process's niceness. getpriority answers a C int, which may come back in a register wider than
// it, so it is read as one.
func currentNiceness() (int, error) {
	raw, failure := syscall.Getpriority(syscall.PRIO_PROCESS, 0)
	return int(int32(raw)), failure
}
