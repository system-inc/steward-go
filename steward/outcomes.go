package steward

import "errors"

// A step says how it ended by what it returns: nil is Passed, and these say the rest. Any other error is
// Failed. Each is matched with errors.Is or errors.As, so a step may wrap one and it still reads.

// errorReplayed is the one value Replayed returns.
var errorReplayed = errors.New("steward: the step's verdict was replayed from a kept one")

// Replayed says the step's verdict was read from a kept one whose every input matches, rather than run
// again. It counts as passed.
func Replayed() error {
	return errorReplayed
}

// refusal ends the verb Refused, exit 2: it judged nothing, and says why.
type refusal struct {
	reason string
}

func (refused *refusal) Error() string {
	return refused.reason
}

// Refuse ends the verb Refused, exit 2, saying why: an input it couldn't read, a toolchain that isn't
// there. The step and every one after it are recorded Skipped, since none of them judged anything.
func Refuse(reason string) error {
	return &refusal{reason: reason}
}

// notNow ends the verb NotNow, exit 75: the machine can't run it now, and the same run may pass later.
type notNow struct {
	reason string
}

func (held *notNow) Error() string {
	return held.reason
}

// NotNow ends the verb NotNow, exit 75, saying why: the machine isn't quiet, or it is held. The step and
// every one after it are recorded Skipped.
func NotNow(reason string) error {
	return &notNow{reason: reason}
}
