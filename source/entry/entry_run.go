package entry

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"syscall"
	"time"
)

// heldOutputBound is how long to wait for output a program the entry started holds open after the entry itself has
// exited.
const heldOutputBound = 2 * time.Second

// entryRun is how one run of the entry ended: with an exit and what it printed, or not at all, saying why.
type entryRun struct {
	// ended is false when the run didn't end within its bound or couldn't start, and saying says which.
	ended  bool
	saying string
	// exitCode is the code it exited with, or -1 when a signal ended it, which signal names.
	exitCode       int
	signal         string
	standardOutput []byte
	standardError  string
}

// runEntry runs the entry at its path from the root, `./steward` unless the repository names another, with the
// arguments, started directly with no shell between, its input empty and its variables environment. Once the bound
// passes it is stopped by the process its own start made, with `SIGKILL`, so an entry that ignores a gentler signal
// still ends within the bound.
func runEntry(root string, entry string, environment []string, arguments []string, bound time.Duration) entryRun {
	deadline, cancel := context.WithTimeout(context.Background(), bound)
	defer cancel()
	command := exec.CommandContext(deadline, "./"+entry, arguments...)
	command.Dir = root
	command.Env = environment
	command.Stdin = bytes.NewReader(nil)
	var standardOutput bytes.Buffer
	var standardError bytes.Buffer
	command.Stdout, command.Stderr = &standardOutput, &standardError
	command.WaitDelay = heldOutputBound
	failure := command.Run()
	if errors.Is(deadline.Err(), context.DeadlineExceeded) {
		return entryRun{saying: fmt.Sprintf("%s didn't end within %s seconds, and was stopped",
			commandLine(entry, arguments), strconv.FormatFloat(bound.Seconds(), 'f', -1, 64))}
	}
	state := command.ProcessState
	var exitError *exec.ExitError
	// A run that exited is read from its state, whatever else Run said: an exit other than 0, or output a program it
	// started held open past the wait.
	if state == nil || (failure != nil && !errors.As(failure, &exitError) && !errors.Is(failure, exec.ErrWaitDelay)) {
		return entryRun{saying: fmt.Sprintf("%s couldn't start: %v", commandLine(entry, arguments), failure)}
	}
	ran := entryRun{ended: true, exitCode: state.ExitCode(), standardOutput: standardOutput.Bytes(),
		standardError: standardError.String()}
	if status, isStatus := state.Sys().(syscall.WaitStatus); isStatus && status.Signaled() {
		ran.signal = status.Signal().String()
	}
	return ran
}

// exitSaid is how a run exited, in words.
func (ran entryRun) exitSaid() string {
	if ran.exitCode < 0 {
		return "was ended by the signal " + ran.signal
	}
	return "exited " + strconv.Itoa(ran.exitCode)
}
