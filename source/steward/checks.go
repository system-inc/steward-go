package steward

import (
	"errors"
	"fmt"
	"strings"

	"github.com/system-inc/steward-go/source/report"
)

// Check is one check a step runs among several through RunChecks, so a step holding a project's checks says every
// one that fails in one run rather than the first.
type Check struct {
	// Name says which check it is. A Failure the check records with no Where of its own is written with this name as
	// its Where, the unit of the step's work it failed in, so a reader tells the step's Failures apart by check.
	Name string
	// Run does the check's work against the step's Context, as a step's Run does: nil passes, a Failure recorded
	// through Context or Fail's answer fails it, and any other answer is read by RunChecks.
	Run func(stepContext *Context) error
}

// Check is the step as one check, named and run as the step is, so the steps of the preflight kit run side by side
// in a project's one step through RunChecks. The step's phase and description belong to the step, and the check
// leaves them.
func (step Step) Check() Check {
	return Check{Name: step.Name, Run: step.Run}
}

// RunChecks runs every check in order, each recording its Failures through the step's Context, and once all have run
// answers ErrStepFailed when any failed, or when the step recorded a Failure before them, and nil otherwise. The step
// returns that answer, so it ends Failed with every check's Failures in one run, and fail fast stays between steps.
//
// A check fails as a step does: by recording a Failure, whether it then returns nil or Fail's ErrStepFailed, or by
// returning an error the library reads as nothing else. RunChecks records such an error as the check's Failure, in
// the error's words, and goes on, since a step returning it would have failed on it and the checks after it still
// judge. A Failure written with no Where carries the check's Name as its Where, which explain shows as the unit the
// Failure was in. On a verify a Measure step's Failures are MeasurementFailed Findings, which have no Where, so there
// the check's own message says which check it was, and the step ends Skipped, as any measurement that failed does.
//
// An answer that says the step judged nothing stops RunChecks there, returned as it is: Refuse and NotNow, which end
// the run Refused or NotNow whatever the step recorded; Skip, saying the step doesn't belong to this run; and
// ErrStepEnded, or any error once the step's context is done, since the step is over or cut off by the deadline and
// nothing it adds is read. The Failures of the checks before it are in the report already, written as they came, so
// stopping loses none. Replayed is a check's failure: a kept verdict is a whole step's, and a check that answered one
// in place of its work would pass the step on nothing judged, so RunChecks records it as the check's Failure.
//
// A check that panics ends the step as a step that panics does, Failed, and no check after it runs. RunChecks
// records the panic as the check's Failure, since a step that recorded a Failure ends on its Failures alone and a
// panic after an earlier check failed would otherwise leave no word in the report.
func RunChecks(stepContext *Context, checks []Check) error {
	checkBefore := stepContext.enterCheck("")
	defer stepContext.enterCheck(checkBefore)
	failed := false
	for _, check := range checks {
		if stepContext.Err() != nil {
			return stepContext.Err()
		}
		stepContext.enterCheck(check.Name)
		answer, panicked := runCheck(stepContext, check)
		var refused *refusal
		var held *notNow
		var skip *skipped
		switch {
		case panicked != nil:
			if written := stepContext.Failure(report.Failure{Message: fmt.Sprintf("the check %s panicked: %v", check.Name, panicked)}); written != nil {
				return written
			}
			return ErrStepFailed
		case answer == nil:
			continue
		case errors.Is(answer, ErrStepFailed):
			failed = true
			continue
		case errors.As(answer, &refused), errors.As(answer, &held), errors.As(answer, &skip), errors.Is(answer, ErrStepEnded), stepContext.Err() != nil:
			return answer
		}
		message := answer.Error()
		switch {
		case errors.Is(answer, errorReplayed):
			message = fmt.Sprintf("the check %s says its verdict was replayed, and only a whole step's verdict is kept, so the check judged nothing", check.Name)
		case strings.TrimSpace(message) == "":
			message = fmt.Sprintf("the check %s failed and gave no reason", check.Name)
		}
		// The writer takes the project's root out of the message, as it does of every text.
		if written := stepContext.Failure(report.Failure{Message: message}); written != nil {
			return written
		}
	}
	if failed || stepContext.hasFailed() {
		return ErrStepFailed
	}
	return nil
}

// runCheck runs one check, answering what it returned, or the value it panicked with. A check that leaves by
// runtime.Goexit, as a test's FailNow does, leaves RunChecks with it, as it leaves a step.
func runCheck(stepContext *Context, check Check) (answer error, panicked any) {
	defer func() {
		panicked = recover()
	}()
	return check.Run(stepContext), nil
}
