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

// refusal ends the command Refused, exit 2: it judged nothing, and says why.
type refusal struct {
	reason string
}

func (refused *refusal) Error() string {
	return refused.reason
}

// Refuse ends the command Refused, exit 2, saying why: an input it couldn't read, a toolchain that isn't
// there. The step and every one after it are recorded Skipped, since none of them judged anything.
func Refuse(reason string) error {
	return &refusal{reason: reason}
}

// IsRefusal says whether failure is, or wraps, a refusal Refuse made, as the run reads a step's answer, so work that
// stopped on one can say why what it never ran didn't run.
func IsRefusal(failure error) bool {
	var refused *refusal
	return errors.As(failure, &refused)
}

// IsNotNow says whether failure is, or wraps, a hold NotNow made, as the run reads a step's answer.
func IsNotNow(failure error) bool {
	var held *notNow
	return errors.As(failure, &held)
}

// notNow ends the command NotNow, exit 75: the machine can't run it now, and the same run may pass later.
type notNow struct {
	reason string
}

func (held *notNow) Error() string {
	return held.reason
}

// NotNow ends the command NotNow, exit 75, saying why: the machine isn't quiet, or it is held. The step and
// every one after it are recorded Skipped.
func NotNow(reason string) error {
	return &notNow{reason: reason}
}

// skipped ends the step Skipped, saying why, and the command goes on to the next step.
type skipped struct {
	reason string
}

func (skip *skipped) Error() string {
	return skip.reason
}

// Skip ends the step Skipped, saying why it doesn't belong to this run, such as a release's Assemble on a machine
// whose stage is the build, and the command goes on to the next step. The reason is a line of words for a person, and
// the report holds it on the step's end as one line within its bound. A skip judged nothing, so a run in which every
// step of the project's own was skipped ends Refused, exit 2, never Passed.
func Skip(reason string) error {
	return &skipped{reason: reason}
}
