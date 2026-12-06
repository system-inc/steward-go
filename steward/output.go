package steward

import (
	"io"
	"strings"
	"sync"
)

// lineGuard is standard output and standard error, as the steward writes them. A frame is found only at the start of
// a line, and a runner often reads both streams joined into one log, so a step, or a program a step ran, that left
// half a line on either stream would hide the next frame from every reader and lose the report. The guard remembers
// whether the last byte written to each stream ended a line, and its lineStart view ends any open line before it
// writes. Standard error is written through its standardErrorView, so the guard sees where its last line stands.
type lineGuard struct {
	mutex       sync.Mutex
	destination io.Writer
	midLine     bool
	// standardError is the stream standardErrorView writes to, and errorMidLine whether its last byte ended a line.
	standardError io.Writer
	errorMidLine  bool
}

func newLineGuard(destination io.Writer, standardError io.Writer) *lineGuard {
	return &lineGuard{destination: destination, standardError: standardError}
}

// Write writes the steps' own text as it is given.
func (guard *lineGuard) Write(text []byte) (int, error) {
	guard.mutex.Lock()
	defer guard.mutex.Unlock()
	return guard.write(text)
}

func (guard *lineGuard) write(text []byte) (int, error) {
	written, failure := guard.destination.Write(text)
	if written > 0 {
		guard.midLine = text[written-1] != '\n'
	}
	return written, failure
}

// lineStart is the view of standard output that always starts on a fresh line: the steps' lines and the
// report's frames are written through it, each in one call, so nothing lands inside them. Either stream left
// mid-line is ended by a newline on standard output, which ends the line in a joined log too.
type lineStart struct {
	guard *lineGuard
}

// Write ends any line left open on either stream, then writes text.
func (start lineStart) Write(text []byte) (int, error) {
	start.guard.mutex.Lock()
	defer start.guard.mutex.Unlock()
	if start.guard.midLine || start.guard.errorMidLine {
		if _, failure := start.guard.write([]byte{'\n'}); failure != nil {
			return 0, failure
		}
		start.guard.errorMidLine = false
	}
	return start.guard.write(text)
}

// plain readies text from a report or a step for a person's terminal: a control character, which could
// move the cursor or clear the screen, is shown as its escape rather than obeyed.
func plain(text string) string {
	var builder strings.Builder
	for _, character := range text {
		if character < 0x20 || (character >= 0x7f && character < 0xa0) {
			builder.WriteString(`\u00`)
			builder.WriteByte("0123456789abcdef"[character>>4])
			builder.WriteByte("0123456789abcdef"[character&0xf])
			continue
		}
		builder.WriteRune(character)
	}
	return builder.String()
}
