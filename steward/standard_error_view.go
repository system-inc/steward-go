package steward

// standardErrorView is the view of standard error the steward and every program its steps run write through, so the
// line guard sees whether its last byte ended a line and the next frame on standard output starts a fresh one.
type standardErrorView struct {
	guard *lineGuard
}

// Write writes text to standard error as it is given, and keeps where its last line stands. An empty write leaves
// that as it was.
func (view standardErrorView) Write(text []byte) (int, error) {
	view.guard.mutex.Lock()
	defer view.guard.mutex.Unlock()
	written, failure := view.guard.standardError.Write(text)
	if written > 0 {
		view.guard.errorMidLine = text[written-1] != '\n'
	}
	return written, failure
}
