//go:build unix

package pool

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"syscall"
	"testing"
	"time"
)

// helperVariable, set in a helper process's environment, makes the test binary act as one of the processes a case
// needs beside its own: one holding a token or a ticket, or setting its own niceness. It is the only variable a helper
// gets, so no helper reads the machine's configuration.
const helperVariable = "STEWARD_POOL_TEST_HELPER"

// helper is a process a case started, the test binary acting as helperProcess says or the machine's sqlite3, and
// stopped by ending its input as the case ends; only one that doesn't end then is stopped by a signal, its own.
type helper struct {
	t *testing.T
	// name says the process in a failure, as the helper's action or the program's.
	name    string
	command *exec.Cmd
	input   io.WriteCloser
	lines   *bufio.Scanner
}

// startHelper starts the test binary acting as the helper action with arguments, and stops it as the case ends: its
// input is closed, and it is waited for.
func startHelper(t *testing.T, action string, arguments ...string) *helper {
	t.Helper()
	command := exec.Command(os.Args[0], append([]string{"-test.run=^TestHelperProcess$", "--", action}, arguments...)...)
	command.Env = []string{helperVariable + "=1"}
	command.Stderr = os.Stderr
	return startProcess(t, "the helper "+action, command)
}

// startProcess starts command, named name, with its input a pipe and its output read line by line, and stops it as the
// case ends by closing its input and waiting for it.
func startProcess(t *testing.T, name string, command *exec.Cmd) *helper {
	t.Helper()
	input, failure := command.StdinPipe()
	if failure != nil {
		t.Fatal(failure)
	}
	output, failure := command.StdoutPipe()
	if failure != nil {
		t.Fatal(failure)
	}
	if failure := command.Start(); failure != nil {
		t.Fatal(failure)
	}
	started := &helper{t: t, name: name, command: command, input: input, lines: bufio.NewScanner(output)}
	t.Cleanup(started.stop)
	return started
}

// line is the next line the helper said, empty once it has said all it will, failing the case past waitLongest. A read
// still waiting then ends as the case's cleanup stops the helper.
func (started *helper) line() string {
	started.t.Helper()
	said := make(chan string, 1)
	go func() {
		if !started.lines.Scan() {
			said <- ""
			return
		}
		said <- started.lines.Text()
	}()
	return within(started.t, "a line from "+started.name, said)
}

// stop ends the helper's input and waits for it to end, which it does once its input ends, whatever it holds. One that
// hasn't ended past waitLongest fails the case and is killed, by the process its own start returned, so no case leaves
// a child running.
func (started *helper) stop() {
	// Ignored: an input closed already, by an earlier stop, has nothing left to close.
	_ = started.input.Close()
	ended := make(chan struct{})
	go func() {
		// Ignored: a helper's exit is what it said, read already, and a second stop's Wait answers only that it waited.
		_ = started.command.Wait()
		close(ended)
	}()
	timer := time.NewTimer(waitLongest)
	defer timer.Stop()
	select {
	case <-ended:
	case <-timer.C:
		started.t.Errorf("waited %s for %s to end once its input ended, and killed it", waitLongest, started.name)
		// Ignored: a process that ended between the timer and the kill has nothing left to kill.
		_ = started.command.Process.Kill()
		<-ended
	}
}

// TestHelperProcess is a helper process when helperVariable is set, and passes at once otherwise. Its action and
// arguments follow `--`: it says what it did on standard output, a line each, and holds what it took until its input
// ends.
func TestHelperProcess(t *testing.T) {
	if os.Getenv(helperVariable) == "" {
		return
	}
	at := slices.Index(os.Args, "--")
	if at < 0 || at+1 >= len(os.Args) {
		fmt.Fprintln(os.Stderr, "the helper was given no action")
		os.Exit(2)
	}
	os.Exit(helperProcess(os.Args[at+1], os.Args[at+2:]))
}

// helperProcess acts as one of the processes a case needs, answering its exit code:
//   - HoldByte <path>: takes a token's lock on the file at path with fcntl, says Taken or Refused, and holds it.
//   - TryByte <path>: says whether the lock can be taken, Taken or Refused, and lets go.
//   - HoldToken <directory> <tokens>: takes a token of the pool, says Held and its number or Free, and holds it.
//   - JoinLine <directory>: joins the pool's line as Should, says its ticket's name, and once its input ends, exits
//     without leaving, as a waiter killed outright does.
//   - Niceness: asks for 10, then 0, then 15, saying its niceness after each.
func helperProcess(action string, arguments []string) int {
	holdUntilInputEnds := func() {
		// Ignored: the input only says when to stop.
		_, _ = io.Copy(io.Discard, os.Stdin)
	}
	switch action {
	case "HoldByte", "TryByte":
		file, failure := os.OpenFile(arguments[0], os.O_RDWR|os.O_CREATE, 0o644)
		if failure != nil {
			fmt.Fprintln(os.Stderr, failure)
			return 1
		}
		taken, failure := tryLock(file)
		if failure != nil {
			fmt.Fprintln(os.Stderr, failure)
			return 1
		}
		if !taken {
			fmt.Println("Refused")
			return 0
		}
		fmt.Println("Taken")
		if action == "HoldByte" {
			holdUntilInputEnds()
		}
		return 0
	case "HoldToken":
		tokens, _ := strconv.Atoi(arguments[1])
		pool := &Pool{Directory: arguments[0], Tokens: tokens}
		if failure := pool.Open(); failure != nil {
			fmt.Fprintln(os.Stderr, failure)
			return 1
		}
		token, failure := pool.TakeToken("a run in another process")
		if failure != nil {
			fmt.Fprintln(os.Stderr, failure)
			return 1
		}
		if token == nil {
			fmt.Println("Free")
			return 0
		}
		fmt.Printf("Held %d\n", token.Token)
		holdUntilInputEnds()
		return 0
	case "JoinLine":
		pool := &Pool{Directory: arguments[0], Tokens: 1}
		ticket, failure := pool.JoinLine(PriorityShould, false, os.Getpid(), time.Now())
		if failure != nil {
			fmt.Fprintln(os.Stderr, failure)
			return 1
		}
		fmt.Println(ticket.Name)
		holdUntilInputEnds()
		return 0
	case "Niceness":
		for _, niceness := range []int{10, 0, 15} {
			if failure := SetNiceness(niceness); failure != nil {
				fmt.Fprintln(os.Stderr, failure)
				return 1
			}
			current, failure := currentNiceness()
			if failure != nil {
				fmt.Fprintln(os.Stderr, failure)
				return 1
			}
			fmt.Println(current)
		}
		return 0
	}
	fmt.Fprintf(os.Stderr, "the helper doesn't know the action %q\n", action)
	return 2
}

// TestTheLock takes a token as the file spells its lock: F_SETLK of F_WRLCK, from the file's start, on LockByte, one
// byte long.
func TestTheLock(t *testing.T) {
	t.Parallel()
	spelled := readPoolCases(t).Lock
	request := lockRequest(syscall.F_WRLCK)
	// The lock is set without waiting, by F_SETLK, which on Linux is spelled F_SETLK64 for its 64-bit offset (setLock).
	if spelled.Operation != "F_SETLK" {
		t.Errorf("the file sets the lock by %s, and this package by F_SETLK", spelled.Operation)
	}
	if spelled.Type != "F_WRLCK" || request.Type != syscall.F_WRLCK {
		t.Errorf("the lock's type is %d, and the file says %s", request.Type, spelled.Type)
	}
	if spelled.Whence != "SEEK_SET" || request.Whence != io.SeekStart {
		t.Errorf("the lock counts from %d, and the file says %s", request.Whence, spelled.Whence)
	}
	if request.Start != spelled.Start || LockByte != spelled.Start || request.Len != spelled.Length {
		t.Errorf("the lock covers %d bytes from %d, and the file says %d from %d", request.Len, request.Start, spelled.Length, spelled.Start)
	}
}
