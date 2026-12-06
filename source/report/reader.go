package report

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"slices"
)

// Reason is why a reader refused a report, one of Report.md's closed set, so every implementation names
// the same one for the same report.
type Reason string

// The reasons a report is refused, in the order Report.md's reasons table lists them.
const (
	ReasonLineTooLong     Reason = "LineTooLong"
	ReasonReportTooLarge  Reason = "ReportTooLarge"
	ReasonFrameMalformed  Reason = "FrameMalformed"
	ReasonPieceMissing    Reason = "PieceMissing"
	ReasonPieceOutOfOrder Reason = "PieceOutOfOrder"
	ReasonEndLineRepeated Reason = "EndLineRepeated"
	ReasonObjectTooLarge  Reason = "ObjectTooLarge"
	ReasonEndLineMissing  Reason = "EndLineMissing"
	ReasonCountDisagrees  Reason = "CountDisagrees"
	ReasonHashDisagrees   Reason = "HashDisagrees"
	ReasonNotJson         Reason = "NotJson"
	ReasonTypeUnknown     Reason = "TypeUnknown"
	ReasonVersionUnknown  Reason = "VersionUnknown"
	ReasonFieldMissing    Reason = "FieldMissing"
	ReasonFieldWrongType  Reason = "FieldWrongType"
	ReasonValueNotInSet   Reason = "ValueNotInSet"
	ReasonFieldPastBound  Reason = "FieldPastBound"
	ReasonFieldUnknown    Reason = "FieldUnknown"
	ReasonFirstNotBegin   Reason = "FirstNotBegin"
	ReasonObjectMisplaced Reason = "ObjectMisplaced"
	ReasonStepOverlaps    Reason = "StepOverlaps"
	ReasonStepNotStarted  Reason = "StepNotStarted"
	ReasonStepRepeated    Reason = "StepRepeated"
	ReasonStepUnknown     Reason = "StepUnknown"
	ReasonEventUndeclared Reason = "EventUndeclared"
)

// NoteKind is a note a reader adds to a report it read, saying what changed or explains the outcome.
type NoteKind string

// The notes, in the order a reader applies them.
const (
	NoteEndMissing           NoteKind = "EndMissing"
	NoteStepNeverEnded       NoteKind = "StepNeverEnded"
	NoteFailureNotSaid       NoteKind = "FailureNotSaid"
	NoteExitUnknown          NoteKind = "ExitUnknown"
	NoteReportSaysFailed     NoteKind = "ReportSaysFailed"
	NoteEndDisagreesWithExit NoteKind = "EndDisagreesWithExit"
)

// Answer is which of the contract's two answers a reader gave.
type Answer string

// The two answers.
const (
	// AnswerRead means the report read whole: its objects, its outcome and its notes are the answer.
	AnswerRead Answer = "Read"
	// AnswerRefused means there is no report, and the outcome is Failed.
	AnswerRefused Answer = "Refused"
)

// frameLineBound is the longest frame line, under every runner's line cut found so far.
const frameLineBound = 16384

// piecesBound is the most pieces an object may be cut into, so a reader never holds one without end.
const piecesBound = 64

// reportFramesBound is the most bytes a report's frame lines and end line take on a log, each with its newline: 4 MiB,
// the most a runner holds of one report. A file has no such bound.
const reportFramesBound = 4194304

const (
	framePrefix   = "steward-report:"
	endLinePrefix = "steward-report-end:"
)

// refusedLinePrefix is a prefix a steward outside this contract writes, and this contract's own in its place.
type refusedLinePrefix struct {
	refused  string
	contract string
}

// refusedLinePrefixes are the frame and end line prefixes of a steward outside this contract, each to this
// contract's own. A line starting with one is FrameMalformed at its line, its words naming the prefix, so such a log
// is refused by name rather than read as a log with no frames.
var refusedLinePrefixes = []refusedLinePrefix{
	{refused: "steward-record:", contract: framePrefix},
	{refused: "steward-record-end:", contract: endLinePrefix},
}

// exitOutcomes are the exit codes libraries/nexus/source/steward/contract/Commands.md names. Every other code reads as
// not good.
var exitOutcomes = map[int]Outcome{
	0:   OutcomePassed,
	1:   OutcomeFailed,
	2:   OutcomeRefused,
	75:  OutcomeNotNow,
	124: OutcomeTimedOut,
}

// Refusal says why there is no report: the reason, where it was found, and how many objects were read
// before it, which a runner may already have told people about.
type Refusal struct {
	Reason Reason
	// Line is the log's line, counting from 1, for a reason about frames; zero when none is named.
	Line int
	// Object is the object's number, counting from 1, for a reason about an object; zero when none is named.
	Object int
	// Field is the field the reason is about, keys and array indices joined by dots; nil when none is named.
	// It is a pointer because a key may be the empty string.
	Field *string
	// Early is how many objects were read before the refusal.
	Early int
	// Words name what was refused by name, a prefix, a format or a field this contract spells another way, empty
	// for any other refusal. They are for people, and no part of the answer an implementation is held to.
	Words string
}

// Error says the refusal in words, so a refusal can travel as an error.
func (refusal *Refusal) Error() string {
	text := "report refused: " + string(refusal.Reason)
	if refusal.Line > 0 {
		text += fmt.Sprintf(" at line %d", refusal.Line)
	}
	if refusal.Object > 0 {
		text += fmt.Sprintf(" at object %d", refusal.Object)
	}
	if refusal.Field != nil {
		text += fmt.Sprintf(" in field %q", *refusal.Field)
	}
	if refusal.Words != "" {
		text += ": " + refusal.Words
	}
	return text
}

// Note is one note on a report that read.
type Note struct {
	Kind NoteKind
	// Step names the step a note is about; nil for a note about the whole report. A pointer, since a step's
	// name may be the empty string.
	Step *string
}

// ReadObject is one object as a reader read it.
type ReadObject struct {
	// Number counts the report's objects from 1.
	Number int
	Object Object
	// Text is the object's JSON text exactly as it arrived.
	Text []byte
}

// EventDeclaration is the project's events, as a runner took them from a source it trusts, never from the
// Declaration the candidate's own steward prints.
type EventDeclaration struct {
	Events []DeclaredEvent
}

// ReadOptions is what a reader is handed besides the report.
type ReadOptions struct {
	// Exit is the steward's exit code, nil when the reader is handed none, as when a person hands a file to
	// explain.
	Exit *int
	// Declaration, when not nil, holds every event to what it declares.
	Declaration *EventDeclaration
	// OnObject, when not nil, receives each object as soon as it is read and checked, before the end line.
	// Until the whole report reads, nothing such an object holds is proven, so it may drive only what can be
	// taken back, such as a notice to people, and never a landing, a publish, a verdict or a kept report.
	OnObject func(ReadObject)
}

// Result is a reader's whole answer.
type Result struct {
	Answer Answer
	// Outcome is the report's outcome once every note is applied; Failed when the report was refused.
	Outcome Outcome
	// Notes are what changed or explain the outcome, in the order Report.md applies them.
	Notes []Note
	// Objects are every object in order when the report read, or the ones read early when it was refused.
	Objects []ReadObject
	// Refusal says why, when the report was refused.
	Refusal *Refusal
}

// ReadLog reads a report framed on a runner's log, passing over every line that isn't a frame. The error
// is only for a source that couldn't be read; a report that doesn't read is an answer, not an error.
func ReadLog(source io.Reader, options ReadOptions) (Result, error) {
	reading := newReading(options)
	lines := bufio.NewReaderSize(source, 64*1024)
	lineNumber := 0
	for {
		line, tooLong, ended, failure := readLine(lines, frameLineBound)
		if failure != nil {
			return Result{}, failure
		}
		if ended {
			break
		}
		lineNumber++
		if refusal := reading.logLine(lineNumber, line, tooLong); refusal != nil {
			return reading.refused(refusal), nil
		}
	}
	if !reading.endLineSeen {
		return reading.refused(&finding{reason: ReasonEndLineMissing}), nil
	}
	return reading.read(), nil
}

// ReadFile reads a report written to a file: its objects' JSON text, one a line, with no frames and no end
// line. A blank line is NotJson, and a last line without its newline is read as if it had one.
func ReadFile(source io.Reader, options ReadOptions) (Result, error) {
	reading := newReading(options)
	lines := bufio.NewReaderSize(source, 64*1024)
	for {
		line, _, ended, failure := readLine(lines, -1)
		if failure != nil {
			return Result{}, failure
		}
		if ended {
			break
		}
		if refusal := reading.object(line); refusal != nil {
			return reading.refused(refusal), nil
		}
	}
	if reading.state.objectCount == 0 {
		return reading.refused(&finding{reason: ReasonFirstNotBegin}), nil
	}
	return reading.read(), nil
}

// readLine reads one line without its newline. With a limit of zero or more, it keeps at most limit+1
// bytes and reports a longer line as too long, so a reader never holds an ordinary line of any length.
// ended is true when the source has no more lines.
func readLine(lines *bufio.Reader, limit int) (line []byte, tooLong bool, ended bool, failure error) {
	var kept []byte
	readAny := false
	for {
		slice, readFailure := lines.ReadSlice('\n')
		if len(slice) > 0 {
			readAny = true
		}
		content := bytes.TrimSuffix(slice, []byte{'\n'})
		if limit < 0 || len(kept) <= limit {
			room := len(content)
			if limit >= 0 {
				room = min(room, limit+1-len(kept))
			}
			kept = append(kept, content[:room]...)
		}
		if limit >= 0 && len(kept) > limit {
			tooLong = true
		}
		switch readFailure {
		case nil:
			return kept, tooLong, false, nil
		case bufio.ErrBufferFull:
			continue
		case io.EOF:
			if !readAny {
				return nil, false, true, nil
			}
			return kept, tooLong, false, nil
		default:
			return nil, false, false, readFailure
		}
	}
}

// reading is one reader's walk through one report.
type reading struct {
	options ReadOptions
	state   *reportState
	objects []ReadObject
	// The frames' order: the next object expected, and the object whose pieces are arriving, if any.
	expectedObject int
	pending        *pendingObject
	endLineSeen    bool
	// framedBytes are the bytes of every frame line and end line so far, each with its newline, held within
	// reportFramesBound.
	framedBytes int
}

type pendingObject struct {
	number    int
	pieces    int
	nextPiece int
	text      []byte
}

func newReading(options ReadOptions) *reading {
	return &reading{options: options, state: newReportState(options.Declaration), expectedObject: 1}
}

// lineFinding is a reason about frames, naming the log's line.
func lineFinding(reason Reason, line int) *finding {
	return &finding{reason: reason, line: line}
}

// logLine reads one line of a log: its length, the report's frames so far, its grammar, its order, then its pieces,
// then the object it completes, if any.
func (reading *reading) logLine(lineNumber int, line []byte, tooLong bool) *finding {
	isFrame := bytes.HasPrefix(line, []byte(framePrefix))
	isEndLine := bytes.HasPrefix(line, []byte(endLinePrefix))
	refusedIndex := slices.IndexFunc(refusedLinePrefixes, func(prefix refusedLinePrefix) bool {
		return bytes.HasPrefix(line, []byte(prefix.refused))
	})
	if !isFrame && !isEndLine && refusedIndex < 0 {
		return nil
	}
	if tooLong || len(line) > frameLineBound {
		return lineFinding(ReasonLineTooLong, lineNumber)
	}
	if isFrame || isEndLine {
		// Counted with its newline, as a last line without one is read as if it had one.
		reading.framedBytes += len(line) + 1
		if reading.framedBytes > reportFramesBound {
			return lineFinding(ReasonReportTooLarge, lineNumber)
		}
	}
	if refusedIndex >= 0 {
		refused := lineFinding(ReasonFrameMalformed, lineNumber)
		prefix := refusedLinePrefixes[refusedIndex]
		refused.words = refusedByName("prefix", prefix.refused, prefix.contract)
		return refused
	}
	if isEndLine {
		return reading.endLine(lineNumber, line)
	}
	return reading.frame(lineNumber, line)
}

func (reading *reading) endLine(lineNumber int, line []byte) *finding {
	count, digest, parsed := parseEndLine(line)
	if !parsed {
		return lineFinding(ReasonFrameMalformed, lineNumber)
	}
	if reading.pending != nil {
		return lineFinding(ReasonPieceMissing, lineNumber)
	}
	if reading.endLineSeen {
		return lineFinding(ReasonEndLineRepeated, lineNumber)
	}
	if count != reading.state.objectCount {
		return lineFinding(ReasonCountDisagrees, lineNumber)
	}
	if digest != hex.EncodeToString(reading.state.reportHash.Sum(nil)) {
		return lineFinding(ReasonHashDisagrees, lineNumber)
	}
	if reading.state.objectCount == 0 {
		// A report with no objects is refused as one whose first object isn't Begin, naming no object.
		return &finding{reason: ReasonFirstNotBegin}
	}
	reading.endLineSeen = true
	return nil
}

func (reading *reading) frame(lineNumber int, line []byte) *finding {
	objectNumber, piece, pieces, decoded, parsed := parseFrame(line)
	if !parsed {
		return lineFinding(ReasonFrameMalformed, lineNumber)
	}
	if reading.pending != nil && objectNumber == reading.pending.number && pieces != reading.pending.pieces {
		// Every frame of an object says the same number of pieces; one that changes it breaks the grammar.
		return lineFinding(ReasonFrameMalformed, lineNumber)
	}
	if reading.pending != nil {
		if objectNumber != reading.pending.number {
			return lineFinding(ReasonPieceMissing, lineNumber)
		}
		if piece != reading.pending.nextPiece {
			return lineFinding(ReasonPieceOutOfOrder, lineNumber)
		}
		reading.pending.nextPiece++
		reading.pending.text = append(reading.pending.text, decoded...)
	} else {
		// Once the end line has arrived, any later frame is a second end of the report, whatever it numbers.
		if reading.endLineSeen {
			return lineFinding(ReasonEndLineRepeated, lineNumber)
		}
		if objectNumber != reading.expectedObject || piece != 1 {
			return lineFinding(ReasonPieceOutOfOrder, lineNumber)
		}
		if pieces > piecesBound {
			return lineFinding(ReasonObjectTooLarge, lineNumber)
		}
		reading.pending = &pendingObject{number: objectNumber, pieces: pieces, nextPiece: 2, text: decoded}
	}
	if reading.pending.nextPiece > reading.pending.pieces {
		text := reading.pending.text
		reading.pending = nil
		reading.expectedObject++
		// An object is checked as soon as its last piece arrives, before any later line.
		return reading.object(text)
	}
	return nil
}

// object reads one object's text: its shape, then its place, then hands it early to the caller.
func (reading *reading) object(text []byte) *finding {
	object, objectType, failed := reading.state.admit(text)
	if failed != nil {
		failed.objectNumber = reading.state.objectCount + 1
		return failed
	}
	reading.state.accept(object, objectType, text)
	read := ReadObject{Number: reading.state.objectCount, Object: decodeObject(objectType, object, text), Text: text}
	reading.objects = append(reading.objects, read)
	if reading.options.OnObject != nil {
		reading.options.OnObject(read)
	}
	return nil
}

func (reading *reading) refused(failed *finding) Result {
	refusal := &Refusal{Reason: failed.reason, Early: len(reading.objects), Words: failed.words}
	refusal.Line = failed.line
	refusal.Object = failed.objectNumber
	if failed.named {
		refusal.Field = new(failed.path)
	}
	return Result{Answer: AnswerRefused, Outcome: OutcomeFailed, Objects: reading.objects, Refusal: refusal}
}

// read gives the answer for a report that read whole: the outcome the exit names, made only worse by
// each note in turn.
func (reading *reading) read() Result {
	state := reading.state
	exit := reading.options.Exit
	exitOutcome, exitInTable := Outcome(""), false
	if exit != nil {
		exitOutcome, exitInTable = exitOutcomes[*exit]
	}
	outcome := OutcomeFailed
	switch {
	case exitInTable:
		outcome = exitOutcome
	case exit == nil && state.endOutcome != nil:
		outcome = *state.endOutcome
	}
	notes := []Note{}
	worsen := func() {
		if outcome == OutcomePassed {
			outcome = OutcomeFailed
		}
	}

	if state.endOutcome == nil {
		notes = append(notes, Note{Kind: NoteEndMissing})
		worsen()
	}
	for _, name := range state.stepOrder {
		if state.started[name] && !state.hasEnded(name) {
			notes = append(notes, Note{Kind: NoteStepNeverEnded, Step: new(name)})
			worsen()
		}
	}
	anyStepFailed := false
	for _, name := range state.stepOrder {
		if state.endedOutcomes[name] == StepFailed {
			anyStepFailed = true
			if !state.failureSteps[name] {
				notes = append(notes, Note{Kind: NoteFailureNotSaid, Step: new(name)})
			}
		}
	}
	if exit != nil && !exitInTable {
		notes = append(notes, Note{Kind: NoteExitUnknown})
		worsen()
	}
	if outcome == OutcomePassed && (anyStepFailed || (state.endOutcome != nil && *state.endOutcome != OutcomePassed)) {
		notes = append(notes, Note{Kind: NoteReportSaysFailed})
		worsen()
	}
	if exitInTable && state.endOutcome != nil && *state.endOutcome != exitOutcome {
		notes = append(notes, Note{Kind: NoteEndDisagreesWithExit})
	}
	return Result{Answer: AnswerRead, Outcome: outcome, Notes: notes, Objects: reading.objects}
}

// parseFrame parses `steward-report: <object> <piece>/<pieces> <base64>`, with the base64 standard,
// padded, never empty and decoded strictly, and the piece at most the pieces.
func parseFrame(line []byte) (objectNumber int, piece int, pieces int, decoded []byte, parsed bool) {
	rest, found := bytes.CutPrefix(line, []byte(framePrefix+" "))
	if !found {
		return 0, 0, 0, nil, false
	}
	if objectNumber, rest, found = cutPositive(rest, ' '); !found {
		return 0, 0, 0, nil, false
	}
	if piece, rest, found = cutPositive(rest, '/'); !found {
		return 0, 0, 0, nil, false
	}
	if pieces, rest, found = cutPositive(rest, ' '); !found {
		return 0, 0, 0, nil, false
	}
	if piece > pieces || len(rest) == 0 {
		return 0, 0, 0, nil, false
	}
	for _, character := range rest {
		if !isBase64Character(character) {
			return 0, 0, 0, nil, false
		}
	}
	decoded, failure := base64.StdEncoding.Strict().DecodeString(string(rest))
	// Padding bits are zero exactly when the bytes encode back to the same text.
	if failure != nil || base64.StdEncoding.EncodeToString(decoded) != string(rest) {
		return 0, 0, 0, nil, false
	}
	return objectNumber, piece, pieces, decoded, true
}

// parseEndLine parses `steward-report-end: <objects> <sha256>`, the count in decimal with no leading zero
// and the sha256 in lowercase hex.
func parseEndLine(line []byte) (count int, digest string, parsed bool) {
	rest, found := bytes.CutPrefix(line, []byte(endLinePrefix+" "))
	if !found {
		return 0, "", false
	}
	countText, digestText, found := bytes.Cut(rest, []byte{' '})
	if !found || !isLowercaseHex(string(digestText), 64) {
		return 0, "", false
	}
	if string(countText) == "0" {
		return 0, string(digestText), true
	}
	if count, parsed = parsePositive(countText); !parsed {
		return 0, "", false
	}
	return count, string(digestText), true
}

// cutPositive reads a decimal of 1 or more with no leading zero, up to separator.
func cutPositive(text []byte, separator byte) (int, []byte, bool) {
	digits, rest, found := bytes.Cut(text, []byte{separator})
	if !found {
		return 0, nil, false
	}
	number, parsed := parsePositive(digits)
	return number, rest, parsed
}

// parsePositive reads a decimal of 1 or more with no leading zero. A number too large for an int is held
// at the largest, which is past any object, piece or count a reader expects and so never matches one.
func parsePositive(digits []byte) (int, bool) {
	if len(digits) == 0 || digits[0] < '1' || digits[0] > '9' {
		return 0, false
	}
	number := 0
	for _, digit := range digits {
		if digit < '0' || digit > '9' {
			return 0, false
		}
		if number > (maximumInt-9)/10 {
			number = maximumInt
		} else {
			number = number*10 + int(digit-'0')
		}
	}
	return number, true
}

const maximumInt = int(^uint(0) >> 1)

func isBase64Character(character byte) bool {
	return (character >= 'A' && character <= 'Z') || (character >= 'a' && character <= 'z') ||
		(character >= '0' && character <= '9') || character == '+' || character == '/' || character == '='
}
