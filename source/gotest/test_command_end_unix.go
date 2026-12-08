//go:build unix

package gotest

import (
	"os"
	"syscall"
)

// takeCommandEnd marks the go-test command's end, the descriptor at number, close-on-exec, so no program the steward
// starts from here on holds it, the code under test among them, but the command's own program, which is handed a copy
// (handCommandEnd); or answers why number is no descriptor the steward holds open. The runner hands the end with
// close-on-exec clear, and Go marks only the descriptors it opens itself.
func takeCommandEnd(number int) error {
	var status syscall.Stat_t
	if statError := syscall.Fstat(number, &status); statError != nil {
		return statError
	}
	syscall.CloseOnExec(number)
	return nil
}

// handCommandEnd is a copy of the go-test command's end at number, a descriptor of its own marked close-on-exec, for
// one run of the command's program to be handed and closed after it. The end itself is never wrapped in a file, since a
// file's finalizer would close it for every run after.
func handCommandEnd(number int) (*os.File, error) {
	// Held against a fork, so no program another goroutine starts inherits the copy before it is marked.
	syscall.ForkLock.RLock()
	copied, duplicateError := syscall.Dup(number)
	if duplicateError == nil {
		syscall.CloseOnExec(copied)
	}
	syscall.ForkLock.RUnlock()
	if duplicateError != nil {
		return nil, duplicateError
	}
	return os.NewFile(uintptr(copied), "the go-test command's end"), nil
}
