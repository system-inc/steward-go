package pool

import (
	"errors"
	"os"
	"strconv"
	"syscall"
)

// SetNiceness makes this process, and so every command it starts next, at least niceness nice. A thread already nicer
// keeps its own, since a lower niceness takes privileges: a run never starts a command ahead of where it was started.
//
// On Linux a process's niceness is each thread's own, and setpriority on the process sets only the calling thread's, so
// a child Go started from another thread ran at nice 0. So every thread is niced, read from /proc/self/task, until a
// pass finds none it hadn't: a thread made later takes its maker's niceness.
func SetNiceness(niceness int) error {
	niced := map[int]bool{}
	for {
		tasks, failure := os.ReadDir("/proc/self/task")
		if failure != nil {
			return failure
		}
		added := false
		for _, task := range tasks {
			thread, failure := strconv.Atoi(task.Name())
			if failure != nil || niced[thread] {
				continue
			}
			niced[thread] = true
			added = true
			// The kernel answers 20 less the niceness, so the answer is never negative and never reads as an error.
			raw, failure := syscall.Getpriority(syscall.PRIO_PROCESS, thread)
			if errors.Is(failure, syscall.ESRCH) {
				// A thread that ended since the listing, which nothing starts from now.
				continue
			}
			if failure != nil {
				return failure
			}
			if 20-raw >= niceness {
				continue
			}
			failure = syscall.Setpriority(syscall.PRIO_PROCESS, thread, niceness)
			if failure != nil && !errors.Is(failure, syscall.ESRCH) {
				return failure
			}
		}
		if !added {
			return nil
		}
	}
}

// currentNiceness is the calling thread's niceness.
func currentNiceness() (int, error) {
	raw, failure := syscall.Getpriority(syscall.PRIO_PROCESS, 0)
	return 20 - raw, failure
}
