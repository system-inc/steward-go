package report

import (
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"sync"
)

// Writer prints a report as a steward builds it, one object at a time, each as soon as it is given, so a
// runner can read it early. It holds every text to its bound, and refuses with a *Refusal anything else a
// reader would refuse, leaving the report as it was, so a report it writes always reads back as Read.
// Its methods are safe to call from several goroutines, as steps running side by side may.
type Writer struct {
	mutex       sync.Mutex
	destination io.Writer
	// framed is true for a log, where objects travel as frames and the report closes with an end line.
	framed bool
	state  *reportState
	closed bool
	// roots are taken out of every free text written, so no path on the machine reaches the report.
	roots []string
	// broken is the destination's failure. Once an object was half written the report can't read whole,
	// so every later call answers it.
	broken error
}

// NewLogWriter writes a report framed onto a runner's log, among whatever else the steward prints there.
func NewLogWriter(destination io.Writer) *Writer {
	return &Writer{destination: destination, framed: true, state: newReportState(nil)}
}

// NewFileWriter writes a report as plain JSON lines, one object a line, as `--report <path>` asks.
func NewFileWriter(destination io.Writer) *Writer {
	return &Writer{destination: destination, state: newReportState(nil)}
}

// SetRoots has the writer take each of roots out of every free text it writes from here on, as RelativeToRoots does:
// the project's root, and any other spelling of it such as the path its links resolve to. A path under a root reads
// relative to it, as libraries/nexus/source/steward/contract/Report.md's Text asks of every text, whichever code built
// the text. Fields held to a grammar, such as a Finding's file, are written as given.
func (writer *Writer) SetRoots(roots ...string) {
	writer.mutex.Lock()
	defer writer.mutex.Unlock()
	writer.roots = slices.Clone(roots)
}

// ErrWriterClosed is answered by a writer asked to write after Close, since the report already ended.
var ErrWriterClosed = errors.New("report: the writer is closed")

// Write writes one object. A *Refusal says which reason a reader would have refused it for; the object is
// then not written, and the report goes on as it was.
func (writer *Writer) Write(object Object) error {
	writer.mutex.Lock()
	defer writer.mutex.Unlock()
	if writer.broken != nil {
		return writer.broken
	}
	if writer.closed {
		return ErrWriterClosed
	}
	object, isObject := objectValue(object)
	if !isObject {
		return errors.New("report: a nil object can't be written")
	}
	number := writer.state.objectCount + 1
	text, failed := encodeObject(object, writer.roots)
	if failed != nil {
		return writer.refusal(failed, number)
	}
	output := append(text, '\n')
	if writer.framed {
		var fits bool
		if output, fits = frameLines(number, text); !fits {
			return writer.refusal(&finding{reason: ReasonObjectTooLarge}, number)
		}
	}
	value, objectType, failed := writer.state.admit(text)
	if failed != nil {
		return writer.refusal(failed, number)
	}
	writer.state.accept(value, objectType, text)
	if _, failure := writer.destination.Write(output); failure != nil {
		writer.broken = fmt.Errorf("report: writing object %d: %w", number, failure)
		return writer.broken
	}
	return nil
}

// Close ends the report. On a log it prints the end line with the count and the sha256, without which a
// reader keeps nothing. It doesn't close the destination, which belongs to the caller. A report with no
// objects is refused, since it would read as none.
func (writer *Writer) Close() error {
	writer.mutex.Lock()
	defer writer.mutex.Unlock()
	if writer.broken != nil {
		return writer.broken
	}
	if writer.closed {
		return ErrWriterClosed
	}
	if writer.state.objectCount == 0 {
		return &Refusal{Reason: ReasonFirstNotBegin}
	}
	writer.closed = true
	if !writer.framed {
		return nil
	}
	endLine := fmt.Appendf(nil, "%s %d %s\n", endLinePrefix, writer.state.objectCount, hex.EncodeToString(writer.state.reportHash.Sum(nil)))
	if _, failure := writer.destination.Write(endLine); failure != nil {
		writer.broken = fmt.Errorf("report: writing the end line: %w", failure)
		return writer.broken
	}
	return nil
}

func (writer *Writer) refusal(failed *finding, number int) *Refusal {
	refusal := &Refusal{Reason: failed.reason, Object: number, Early: writer.state.objectCount, Words: failed.words}
	if failed.named {
		refusal.Field = new(failed.path)
	}
	return refusal
}

// frameLines cuts an object's text into pieces so every frame line, prefix to the end of its base64, is
// at most frameLineBound bytes, and answers false for an object that needs more than piecesBound pieces.
func frameLines(objectNumber int, text []byte) ([]byte, bool) {
	// The longest header this object's frames can have: the prefix, its number, and a piece and a count
	// of pieces each as long as the most pieces an object may have.
	headerLength := len(framePrefix) + len(" ") + len(strconv.Itoa(objectNumber)) + len(" ") +
		2*len(strconv.Itoa(piecesBound)) + len("/") + len(" ")
	// Base64 writes 4 characters for each 3 bytes, so whole groups of 3 bytes fit the room left.
	pieceBytes := (frameLineBound - headerLength) / 4 * 3
	pieces := (len(text) + pieceBytes - 1) / pieceBytes
	if pieces > piecesBound {
		return nil, false
	}
	var output []byte
	for piece := 1; piece <= pieces; piece++ {
		chunk := text[(piece-1)*pieceBytes : min(piece*pieceBytes, len(text))]
		output = fmt.Appendf(output, "%s %d %d/%d ", framePrefix, objectNumber, piece, pieces)
		output = base64.StdEncoding.AppendEncode(output, chunk)
		output = append(output, '\n')
	}
	return output, true
}
