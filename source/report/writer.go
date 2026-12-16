package report

import (
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// smallestFrameLineBytes are the fewest bytes a frame line takes, with its newline: the prefix, a one-digit number, a
// piece of one, and the four characters of base64 a piece is written in at the least. It is 27.
var smallestFrameLineBytes = len(framePrefix + " 1 1/1 AA==\n")

// largestObjectNumber is the largest number an object of a report within reportFramesBound can have, since every
// object takes a frame line: 4,194,304 / 27, 155,344.
var largestObjectNumber = reportFramesBound / smallestFrameLineBytes

// longestSeconds is seconds written in 24 characters, "0.00000" and 17 significant digits, the most JSON writes for a
// number at least zero: one written whole takes at most 21 digits, one with an exponent at most 23 characters.
const longestSeconds = 0.0000013114769896099458

// largestEndFrameBytes is the room a writer keeps back on a log so the run's End always fits within reportFramesBound:
// the largest End framed at the largest object number. That End is outcome TimedOut, the longest seconds, and a reason
// of messageBound characters each escaped to the most bytes JSON writes for one, the six of `\u0001`: 45 bytes up to
// the seconds, 24, then 11 up to the reason's text, 24,000, and 2 closing it, 24,082 bytes. Framed as object 155,344, a
// header takes 29 bytes at its longest, so a piece carries (16,384 - 29) / 4 * 3 = 12,264 bytes: two pieces, of 12,264
// and 11,818 bytes, written as 16,352 and 15,760 characters of base64, each line with its 27-byte header and its
// newline, 16,380 and 15,788 bytes, 32,168 in all.
var largestEndFrameBytes = largestEndFrameLength()

// largestEndLineBytes is the longest end line, with its newline: the 19-byte prefix, a space, the 6-digit count, a
// space, the 64-digit sha256 and its newline, 92 bytes.
var largestEndLineBytes = len(
	endLinePrefix + " " + strconv.Itoa(largestObjectNumber) + " " + strings.Repeat("0", 64) + "\n",
)

// largestEndFrameLength frames the largest End at the largest object number, and answers the bytes its frames take.
func largestEndFrameLength() int {
	reason := strings.Repeat("\u0001", messageBound)
	text, failed := encodeObject(End{Outcome: OutcomeTimedOut, Seconds: longestSeconds, Reason: &reason}, nil)
	if failed != nil {
		// Invariant: the End is within every bound and holds only numbers JSON holds, so it always encodes; a writer
		// without its reserve couldn't promise the End fits.
		panic("report: the largest End does not encode: " + string(failed.reason))
	}
	framed, fits := frameLines(largestObjectNumber, text)
	if !fits {
		// Invariant: the End takes two pieces of the 64 an object may have, so it always frames.
		panic("report: the largest End does not frame")
	}
	return len(framed)
}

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
	// framedBytes are the bytes of every frame line and end line written so far on a log, each with its newline,
	// held within reportFramesBound.
	framedBytes int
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

// Write writes one object. A *Refusal says which reason a reader would have refused it for, or ReportTooLarge for
// one whose frames would leave a log no room for the largest End; the object is then not written, and the report
// goes on as it was.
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
		// Room is kept back for the largest End and the end line, so the step writing this object fails rather than
		// the report being cut, and the run's End always fits. End itself keeps back the end line alone.
		keptBack := largestEndFrameBytes + largestEndLineBytes
		if object.Type() == TypeEnd {
			keptBack = largestEndLineBytes
		}
		if writer.framedBytes+len(output)+keptBack > reportFramesBound {
			return writer.refusal(&finding{reason: ReasonReportTooLarge}, number)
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
	if writer.framed {
		writer.framedBytes += len(output)
	}
	return nil
}

// CheckShape answers the refusal Write would give object for its own shape alone, as the next object written: a field
// missing, of the wrong type, past its bound or outside its set, or an object too large to frame. What the objects
// written before it decide, such as a step's object with no step open or a second Baseline, isn't read, since it
// depends on the report so far. It writes nothing. A step that runs alongside others has its objects held until its
// turn in the report, and is told here, as it writes each, what Write would refuse of the object itself.
func (writer *Writer) CheckShape(object Object) error {
	writer.mutex.Lock()
	defer writer.mutex.Unlock()
	object, isObject := objectValue(object)
	if !isObject {
		return errors.New("report: a nil object can't be written")
	}
	number := writer.state.objectCount + 1
	text, failed := encodeObject(object, writer.roots)
	if failed != nil {
		return writer.refusal(failed, number)
	}
	// Framed under the largest number a report's object can have, the longest header, since the object may be written
	// later than now, under a larger number than the next: one that fits there fits under any.
	if writer.framed {
		if _, fits := frameLines(largestObjectNumber, text); !fits {
			return writer.refusal(&finding{reason: ReasonObjectTooLarge}, number)
		}
	}
	// The fields' grammar is read from the text as a reader reads it, under the run reason Begin named, which every
	// object after Begin is read under.
	value, parsed := parseJSONObject(text)
	if !parsed {
		return writer.refusal(&finding{reason: ReasonNotJson}, number)
	}
	if _, failed := checkObjectShape(value, len(text), writer.state.runReason); failed != nil {
		return writer.refusal(failed, number)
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
	writer.framedBytes += len(endLine)
	return nil
}

func (writer *Writer) refusal(failed *finding, number int) *Refusal {
	refusal := &Refusal{Reason: failed.reason, Object: number, Early: writer.state.objectCount}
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
