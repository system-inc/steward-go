package steward

import (
	"io"
	"strings"
	"sync"
)

// lineGuard is standard output, shared by the steps' own text, each step's line and the record's frames.
// A frame is found only at the start of a line, so a step that printed half a line would hide the next
// frame from every reader and lose the record. The guard remembers whether the last byte written ended
// a line, and its lineStart view ends any open line before it writes.
type lineGuard struct {
	mutex       sync.Mutex
	destination io.Writer
	midLine     bool
}

func newLineGuard(destination io.Writer) *lineGuard {
	return &lineGuard{destination: destination}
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
// record's frames are written through it, each in one call, so nothing lands inside them.
type lineStart struct {
	guard *lineGuard
}

// Write ends any line the steps left open, then writes text.
func (start lineStart) Write(text []byte) (int, error) {
	start.guard.mutex.Lock()
	defer start.guard.mutex.Unlock()
	if start.guard.midLine {
		if _, failure := start.guard.write([]byte{'\n'}); failure != nil {
			return 0, failure
		}
	}
	return start.guard.write(text)
}

// plain readies text from a record or a step for a person's terminal: a control character, which could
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
