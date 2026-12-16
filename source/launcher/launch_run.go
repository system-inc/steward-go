package launcher

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// heldOutputBound is how long to wait for output a program the launch started holds open after the launched program
// itself has exited.
const heldOutputBound = 2 * time.Second

// launchRun is how one launch ended: with an exit and what it printed, or not at all, saying why.
type launchRun struct {
	// ended is false when the run didn't end within its bound or couldn't start, and saying says which.
	ended  bool
	saying string
	// exitCode is the code it exited with, or -1 when a signal ended it, which signal names.
	exitCode       int
	signal         string
	standardOutput []byte
	standardError  string
}

// programOnPath is the program named name in the first directory of environment's `PATH` that holds it as an
// executable file, as a runner launched with environment finds it. A directory that isn't absolute is passed over, as
// os/exec passes over a program found through one, so the tree under judgment never answers for the go a launch runs.
func programOnPath(name string, environment []string) (string, error) {
	path := ""
	for _, variable := range environment {
		if value, isPath := strings.CutPrefix(variable, "PATH="); isPath {
			path = value
		}
	}
	for _, directory := range filepath.SplitList(path) {
		if !filepath.IsAbs(directory) {
			continue
		}
		candidate := filepath.Join(directory, name)
		if information, failure := os.Stat(candidate); failure == nil && information.Mode().IsRegular() &&
			information.Mode().Perm()&0o111 != 0 {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("no %s on the PATH the launch is given, %q", name, path)
}

// runLaunch launches the steward from the root as `go tool steward` with the arguments, the go the environment's
// `PATH` finds started directly with no shell between, its input empty and its variables environment. Once the bound
// passes it is stopped by the process its own start made, with `SIGKILL`, so a launch that ignores a gentler signal
// still ends within the bound.
func runLaunch(root string, environment []string, arguments []string, bound time.Duration) launchRun {
	program, failure := programOnPath(launchProgram, environment)
	if failure != nil {
		return launchRun{saying: fmt.Sprintf("%s couldn't start: %v", commandLine(arguments), failure)}
	}
	deadline, cancel := context.WithTimeout(context.Background(), bound)
	defer cancel()
	command := exec.CommandContext(deadline, program, append(append([]string{}, launchArguments...), arguments...)...)
	command.Dir = root
	command.Env = environment
	command.Stdin = bytes.NewReader(nil)
	var standardOutput bytes.Buffer
	var standardError bytes.Buffer
	command.Stdout, command.Stderr = &standardOutput, &standardError
	command.WaitDelay = heldOutputBound
	failure = command.Run()
	if errors.Is(deadline.Err(), context.DeadlineExceeded) {
		return launchRun{saying: fmt.Sprintf("%s didn't end within %s seconds, and was stopped",
			commandLine(arguments), strconv.FormatFloat(bound.Seconds(), 'f', -1, 64))}
	}
	state := command.ProcessState
	var exitError *exec.ExitError
	// A run that exited is read from its state, whatever else Run said: an exit other than 0, or output a program it
	// started held open past the wait.
	if state == nil || (failure != nil && !errors.As(failure, &exitError) && !errors.Is(failure, exec.ErrWaitDelay)) {
		return launchRun{saying: fmt.Sprintf("%s couldn't start: %v", commandLine(arguments), failure)}
	}
	ran := launchRun{ended: true, exitCode: state.ExitCode(), standardOutput: standardOutput.Bytes(),
		standardError: standardError.String()}
	if status, isStatus := state.Sys().(syscall.WaitStatus); isStatus && status.Signaled() {
		ran.signal = status.Signal().String()
	}
	return ran
}

// exitSaid is how a run exited, in words.
func (ran launchRun) exitSaid() string {
	if ran.exitCode < 0 {
		return "was ended by the signal " + ran.signal
	}
	return "exited " + strconv.Itoa(ran.exitCode)
}
