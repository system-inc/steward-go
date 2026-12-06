package report

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// A report's size, held to libraries/nexus/source/steward/contract/Report.md's Bounds: how many objects of a type it
// holds, and, on a log, the bytes its frame lines and end line take in all, which a reader refuses past 4 MiB and a
// writer keeps within it, with room kept back for the largest End so the run's End always fits. These are the cases of
// nexus's source/steward/report/StewardReportBounds.test.ts.

const (
	boundsBegin        = `{"type":"Begin","format":"StewardReport","version":1,"command":"Verify","project":"example"}`
	boundsTestsStarted = `{"type":"StepStarted","name":"Tests","phase":"Test"}`
	boundsTestsEnded   = `{"type":"StepEnded","name":"Tests","phase":"Test","outcome":"Passed","seconds":1}`
	boundsCountOfTests = `{"type":"Count","step":"Tests","name":"t","value":1}`
	boundsEndPassed    = `{"type":"End","outcome":"Passed","seconds":2}`
	// eventTextMost is the most characters of text an event holds: 16 fields of 400 characters each.
	eventTextMost = 6400
	// fourMiB is the contract's bound on a log's frames, written here as the contract writes it rather than read from
	// reportFramesBound, so a bound moved in the code fails these tests.
	fourMiB = 4194304
)

// fullFinding is a Finding of the tests with the longest message one holds: what a large log is mostly built from.
var fullFinding = `{"type":"Finding","step":"Tests","rule":"Size","message":"` +
	strings.Repeat("m", messageBound) + `"}`

// eventOfLength is an event whose 16 fields hold length characters of text in all, so its JSON text grows a byte for
// each character.
func eventOfLength(length int) string {
	fields := make([]string, eventFieldsBound)
	for index := range fields {
		characters := min(max(length-index*TextBound, 0), TextBound)
		fields[index] = fmt.Sprintf(`"f%d":"%s"`, index, strings.Repeat("v", characters))
	}
	return `{"type":"Event","name":"Sized","fields":{` + strings.Join(fields, ",") + `}}`
}

// framesOf are an object's frame lines, without their newlines.
func framesOf(test *testing.T, number int, text string) []string {
	test.Helper()
	framed, fits := frameLines(number, []byte(text))
	if !fits {
		test.Fatalf("object %d doesn't frame", number)
	}
	return strings.Split(strings.TrimSuffix(string(framed), "\n"), "\n")
}

// framedLog is a whole log of objects' texts: each one's frames, then the end line with the count and the sha256.
func framedLog(test *testing.T, texts []string) []string {
	test.Helper()
	var lines []string
	digest := sha256.New()
	for index, text := range texts {
		lines = append(lines, framesOf(test, index+1, text)...)
		digest.Write([]byte(text + "\n"))
	}
	return append(lines, fmt.Sprintf("%s %d %s", endLinePrefix, len(texts), hex.EncodeToString(digest.Sum(nil))))
}

// sizeOf is the bytes a log's lines take, each with its newline. A log's frames are ASCII, so a line's characters are
// its bytes.
func sizeOf(lines []string) int {
	total := 0
	for _, line := range lines {
		total += len(line) + 1
	}
	return total
}

// endLineSize is the bytes the end line of a report of count objects takes, with its newline.
func endLineSize(count int) int {
	return len(endLinePrefix+" "+strconv.Itoa(count)+" "+strings.Repeat("0", 64)) + 1
}

// sizedLog is a whole green report on a log, its objects' texts and its lines.
type sizedLog struct {
	objects []string
	lines   []string
}

// logOfSize is a whole green report on a log whose frame lines and end line take exactly size bytes: Begin, the tests
// started, Findings of the longest message, an event whose text is tuned a character at a time, a few Counts so the
// size can land on any byte rather than every fourth, the tests ended and End.
func logOfSize(test *testing.T, size int) sizedLog {
	test.Helper()
	head := []string{boundsBegin, boundsTestsStarted}
	headSize := sizeOf(framedLog(test, head)) - endLineSize(len(head))
	// Each full Finding's frames, by its place among them, measured once since the Findings come before anything tuned.
	findingSizes := map[int]int{}
	findingSize := func(index int) int {
		if known, measured := findingSizes[index]; measured {
			return known
		}
		findingSizes[index] = sizeOf(framesOf(test, len(head)+index+1, fullFinding))
		return findingSizes[index]
	}
	for counts := range 8 {
		tailOf := func(length int) []string {
			tail := []string{eventOfLength(length)}
			for range counts {
				tail = append(tail, boundsCountOfTests)
			}
			return append(tail, boundsTestsEnded, boundsEndPassed)
		}
		tailSize := func(findings int, length int) int {
			tail := tailOf(length)
			first := len(head) + findings + 1
			total := endLineSize(len(head) + findings + len(tail))
			for index, text := range tail {
				total += sizeOf(framesOf(test, first+index, text))
			}
			return total
		}
		// As many full Findings as leave the tail room at its shortest, so what is left is less than one Finding more,
		// which the event's text spans.
		findings, filled := 0, headSize
		for filled+findingSize(findings)+tailSize(findings+1, 0) <= size {
			filled += findingSize(findings)
			findings++
		}
		// The shortest event that reaches the size, found by halving, since the tail only grows with the event's text.
		low, high := 0, eventTextMost
		for low < high {
			middle := (low + high) / 2
			if filled+tailSize(findings, middle) < size {
				low = middle + 1
			} else {
				high = middle
			}
		}
		if filled+tailSize(findings, low) != size {
			continue
		}
		objects := slicesOf(head, fullFinding, findings, tailOf(low))
		lines := framedLog(test, objects)
		if sizeOf(lines) != size {
			test.Fatalf("the log built is %d bytes, where %d was asked", sizeOf(lines), size)
		}
		return sizedLog{objects: objects, lines: lines}
	}
	test.Fatalf("no log of %d bytes was found", size)
	return sizedLog{}
}

// slicesOf is head, then count copies of repeated, then tail.
func slicesOf(head []string, repeated string, count int, tail []string) []string {
	objects := append([]string{}, head...)
	for range count {
		objects = append(objects, repeated)
	}
	return append(objects, tail...)
}

// readLogLines reads lines as a log, each ended by a newline.
func readLogLines(test *testing.T, lines []string, exit int) Result {
	test.Helper()
	result, failure := ReadLog(strings.NewReader(strings.Join(lines, "\n")+"\n"), ReadOptions{Exit: new(exit)})
	if failure != nil {
		test.Fatalf("reading: %v", failure)
	}
	return result
}

// expectRead fails unless the report read whole with the outcome and every object given.
func expectRead(test *testing.T, result Result, outcome Outcome, objects int) {
	test.Helper()
	if result.Answer != AnswerRead {
		test.Fatalf("the report was refused: %v", result.Refusal)
	}
	if result.Outcome != outcome || len(result.Objects) != objects {
		test.Errorf("read %s with %d objects, where %s with %d was expected",
			result.Outcome, len(result.Objects), outcome, objects)
	}
}

// expectRefused fails unless the report was refused for reason at line and object, naming no field, with early objects
// read before it.
func expectRefused(test *testing.T, result Result, reason Reason, line int, object int, early int) {
	test.Helper()
	if result.Answer != AnswerRefused {
		test.Fatalf("the report read, where %s was expected", reason)
	}
	got := *result.Refusal
	if got.Reason != reason || got.Line != line || got.Object != object || got.Field != nil || got.Early != early {
		test.Errorf("refused %v (early %d), where %s at line %d, object %d, early %d was expected",
			result.Refusal, got.Early, reason, line, object, early)
	}
}

// TestAReaderHoldsALogsFramesToFourMiB reads logs at the bound, a byte past it, and with lines that would pass it.
func TestAReaderHoldsALogsFramesToFourMiB(test *testing.T) {
	test.Parallel()
	atTheBound := logOfSize(test, fourMiB)
	pastTheBound := logOfSize(test, fourMiB+1)
	// The log at the bound without its end line, so a case can end it with a line of its own size.
	framesAtTheBound := atTheBound.lines[:len(atTheBound.lines)-1]
	endLineAtTheBound := atTheBound.lines[len(atTheBound.lines)-1]
	withLast := func(last ...string) []string {
		return append(append([]string{}, framesAtTheBound...), last...)
	}

	test.Run("ExactlyTheBoundReads", func(test *testing.T) {
		test.Parallel()
		expectRead(test, readLogLines(test, atTheBound.lines, 0), OutcomePassed, len(atTheBound.objects))
	})
	test.Run("AByteFurtherIsRefusedAtTheEndLine", func(test *testing.T) {
		test.Parallel()
		objects := len(pastTheBound.objects)
		result := readLogLines(test, pastTheBound.lines, 0)
		expectRefused(test, result, ReasonReportTooLarge, len(pastTheBound.lines), 0, objects)
	})
	test.Run("AFrameLinePastTheBoundIsRefusedForSizeBeforeGrammar", func(test *testing.T) {
		test.Parallel()
		pastByOne := framePrefix + strings.Repeat("x", len(endLineAtTheBound)+1-len(framePrefix))
		result := readLogLines(test, withLast(pastByOne), 0)
		expectRefused(test, result, ReasonReportTooLarge, len(framesAtTheBound)+1, 0, len(atTheBound.objects))
	})
	test.Run("AFrameLineReachingTheBoundIsRefusedForItsGrammarAlone", func(test *testing.T) {
		test.Parallel()
		atTheEdge := framePrefix + strings.Repeat("x", len(endLineAtTheBound)-len(framePrefix))
		result := readLogLines(test, withLast(atTheEdge), 0)
		expectRefused(test, result, ReasonFrameMalformed, len(framesAtTheBound)+1, 0, len(atTheBound.objects))
	})
	test.Run("ALineTooLongIsRefusedForItsLengthBeforeSize", func(test *testing.T) {
		test.Parallel()
		tooLong := framePrefix + strings.Repeat("x", frameLineBound)
		result := readLogLines(test, withLast(tooLong), 0)
		expectRefused(test, result, ReasonLineTooLong, len(framesAtTheBound)+1, 0, len(atTheBound.objects))
	})
	test.Run("TheStewardsOtherOutputTakesNothingOfTheBound", func(test *testing.T) {
		test.Parallel()
		said := strings.Repeat("o", 16000)
		lines := append([]string{said}, framesAtTheBound[:3]...)
		lines = append(append(lines, said), framesAtTheBound[3:]...)
		lines = append(lines, said, endLineAtTheBound)
		expectRead(test, readLogLines(test, lines, 0), OutcomePassed, len(atTheBound.objects))
	})
	test.Run("AReportInAFileHasNoBoundOfItsOwn", func(test *testing.T) {
		test.Parallel()
		objects := slicesOf([]string{boundsBegin, boundsTestsStarted}, fullFinding, 1000, nil)
		for range 100 {
			objects = append(objects, eventOfLength(eventTextMost))
		}
		objects = append(objects, boundsTestsEnded, boundsEndPassed)
		file := strings.Join(objects, "\n") + "\n"
		if len(file) < fourMiB {
			test.Fatalf("the file is %d bytes", len(file))
		}
		result, failure := ReadFile(strings.NewReader(file), ReadOptions{Exit: new(0)})
		if failure != nil {
			test.Fatalf("reading: %v", failure)
		}
		expectRead(test, result, OutcomePassed, len(objects))
	})
}

// TestTheRoomAWriterKeepsBackForEnd holds the reserve to the largest End framed at the largest object number and the
// longest end line, as writer.go states it by hand, and to every End a writer writes.
func TestTheRoomAWriterKeepsBackForEnd(test *testing.T) {
	test.Parallel()
	if largestObjectNumber != 155344 || largestEndFrameBytes != 32168 || largestEndLineBytes != 92 {
		test.Errorf("the reserve is object %d, %d bytes for End and %d for the end line, where 155344, 32168 and 92 "+
			"were expected",
			largestObjectNumber, largestEndFrameBytes, largestEndLineBytes)
	}
	control := strings.Repeat("\u0001", messageBound)
	// Go's strings hold no lone surrogate, and an invalid byte is written as U+FFFD, three bytes, so nexus's row of
	// lone surrogates has no counterpart here.
	cases := []struct {
		name    string
		reason  string
		seconds float64
	}{
		{name: "AReasonOfControlCharacters", reason: control, seconds: 1},
		{name: "AReasonPastItsBoundCut", reason: strings.Repeat("\u001f", messageBound*2), seconds: 1},
		{name: "AReasonOfQuotes", reason: strings.Repeat(`"`, messageBound), seconds: 1},
		{name: "AReasonOfEmoji", reason: strings.Repeat("😀", messageBound), seconds: 1},
		{name: "TheLargestSeconds", reason: control, seconds: math.MaxFloat64},
		{name: "TheSmallestSeconds", reason: control, seconds: math.SmallestNonzeroFloat64},
		{name: "SecondsOf17DigitsAfterFiveZeros", reason: control, seconds: 0.0000013114769896099458},
		{name: "SecondsOf21Digits", reason: control, seconds: 123456789012345680000},
	}
	for _, row := range cases {
		test.Run(row.name, func(test *testing.T) {
			test.Parallel()
			text, failed := encodeObject(End{Outcome: OutcomeTimedOut, Seconds: row.seconds, Reason: &row.reason}, nil)
			if failed != nil {
				test.Fatalf("the End did not encode: %s", failed.reason)
			}
			written, failure := json.Marshal(row.seconds)
			if failure != nil || len(written) > 24 {
				test.Errorf("seconds are written %s (%v)", written, failure)
			}
			framed, fits := frameLines(largestObjectNumber, text)
			if !fits || len(framed) > largestEndFrameBytes {
				test.Errorf("the End frames in %d bytes, past the %d kept back", len(framed), largestEndFrameBytes)
			}
		})
	}
}

// largestEnd is the largest End a writer writes.
func largestEnd() End {
	return End{Outcome: OutcomeTimedOut, Seconds: longestSeconds, Reason: new(strings.Repeat("\u0001", messageBound))}
}

// findingOf is a Finding of the ended tests whose message is length characters, with lines of the longest a Finding
// holds when withLines.
func findingOf(length int, withLines bool) Finding {
	finding := Finding{Step: "Tests", Rule: "Size", Message: strings.Repeat("m", length)}
	if withLines {
		finding.Lines = make([]string, linesBound)
		for index := range finding.Lines {
			finding.Lines[index] = strings.Repeat("l", TextBound)
		}
	}
	return finding
}

// redHead is the start of a report whose tests failed, ready for Findings of the ended tests.
func redHead() []Object {
	return []Object{
		Begin{Command: CommandVerify, Project: "example"},
		StepStarted{Name: "Tests", Phase: PhaseTest},
		StepEnded{Name: "Tests", Phase: PhaseTest, Outcome: StepFailed, Seconds: 1},
		Failure{Step: "Tests", Message: "a test failed"},
	}
}

// writeAll writes every object, failing the test on any refusal.
func writeAll(test *testing.T, writer *Writer, objects ...Object) {
	test.Helper()
	for _, object := range objects {
		if failure := writer.Write(object); failure != nil {
			test.Fatalf("writing %s: %v", object.Type(), failure)
		}
	}
}

// filled is the first refusal a writer gave, and how many objects it had written before it.
type filled struct {
	refusal       error
	writtenBefore int
}

// fillToTheBound writes Findings of each size in turn, largest first, each until the writer refuses one, so the room
// left past what is kept back for End is less than the smallest Finding's frames. It answers the first refusal and the
// objects written just before it, and fails the test when a refused Finding wrote anything.
func fillToTheBound(test *testing.T, writer *Writer, output *bytes.Buffer) filled {
	test.Helper()
	sizes := []Finding{findingOf(messageBound, true)}
	for _, length := range []int{messageBound, 1000, 300, 100, 30, 10, 3, 1} {
		sizes = append(sizes, findingOf(length, false))
	}
	var first *filled
	for _, finding := range sizes {
		for {
			writtenBefore, bytesBefore := writer.state.objectCount, output.Len()
			failure := writer.Write(finding)
			if failure == nil {
				continue
			}
			if first == nil {
				first = &filled{refusal: failure, writtenBefore: writtenBefore}
			}
			if output.Len() != bytesBefore {
				test.Fatalf("a refused Finding wrote %d bytes", output.Len()-bytesBefore)
			}
			break
		}
	}
	if first == nil {
		test.Fatalf("the writer refused no Finding")
	}
	return *first
}

// TestAWriterKeepsALogsFramesWithinFourMiB fills a log to the bound, refused before it passes, and the largest End
// still fits; a file is never refused for its size.
func TestAWriterKeepsALogsFramesWithinFourMiB(test *testing.T) {
	test.Parallel()
	test.Run("OnALog", func(test *testing.T) {
		test.Parallel()
		var output bytes.Buffer
		writer := NewLogWriter(&output)
		writeAll(test, writer, redHead()...)
		first := fillToTheBound(test, writer, &output)
		var refusal *Refusal
		if !errors.As(first.refusal, &refusal) {
			test.Fatalf("the writer answered %v", first.refusal)
		}
		if refusal.Reason != ReasonReportTooLarge || refusal.Line != 0 || refusal.Field != nil ||
			refusal.Object != first.writtenBefore+1 || refusal.Early != first.writtenBefore {
			test.Errorf("refused %v (early %d) after %d objects", refusal, refusal.Early, first.writtenBefore)
		}

		end := largestEnd()
		writeAll(test, writer, end)
		if failure := writer.Close(); failure != nil {
			test.Fatalf("closing: %v", failure)
		}
		if output.Len() > fourMiB {
			test.Errorf("the log is %d bytes, past the bound", output.Len())
		}
		// The Findings filled the log to within the smallest one's frames of the room kept back, so the End took nearly
		// all that room and a smaller reserve would have refused it.
		if output.Len() < fourMiB-256 {
			test.Errorf("the log is %d bytes, short of filling the bound", output.Len())
		}
		result := readReport(test, forms[0], output.Bytes(), 124)
		if result.Outcome != OutcomeTimedOut || len(result.Objects) != writer.state.objectCount {
			test.Errorf("read %s with %d objects, of %d written",
				result.Outcome, len(result.Objects), writer.state.objectCount)
		}
		if last := result.Objects[len(result.Objects)-1].Object; !reflect.DeepEqual(last, end) {
			test.Errorf("the last object read is %+v", last)
		}
	})
	test.Run("InAFile", func(test *testing.T) {
		test.Parallel()
		var output bytes.Buffer
		writer := NewFileWriter(&output)
		writeAll(test, writer, redHead()...)
		for range 300 {
			writeAll(test, writer, findingOf(messageBound, true))
		}
		writeAll(test, writer, largestEnd())
		if failure := writer.Close(); failure != nil {
			test.Fatalf("closing: %v", failure)
		}
		if output.Len() < fourMiB {
			test.Errorf("the file is %d bytes", output.Len())
		}
		if read := readReport(test, forms[1], output.Bytes(), 124); len(read.Objects) != 305 {
			test.Errorf("read %d objects of 305", len(read.Objects))
		}
	})
}

// TestAWriterRefusesAtTheBoundAndNoSooner sets the bytes a log already holds so that an object's frames and the room
// kept back after it reach the bound exactly, which is written, and one byte more, which is refused.
func TestAWriterRefusesAtTheBoundAndNoSooner(test *testing.T) {
	test.Parallel()
	started := StepStarted{Name: "Tests", Phase: PhaseTest}
	cases := []struct {
		name string
		// object is written second, after Begin, and keptBack is the room it leaves for what comes after it.
		object   Object
		keptBack int
	}{
		// Any object but End keeps back room for the largest End framed at the largest number and the longest end line.
		{name: "AnObjectBeforeEnd", object: started, keptBack: 32168 + 92},
		// End keeps back the end line alone.
		{name: "End", object: End{Outcome: OutcomePassed, Seconds: 1}, keptBack: 92},
	}
	for _, row := range cases {
		text, failed := encodeObject(row.object, nil)
		if failed != nil {
			test.Fatalf("the %s doesn't encode: %s", row.object.Type(), failed.reason)
		}
		framed, fits := frameLines(2, text)
		if !fits {
			test.Fatalf("the %s doesn't frame", row.object.Type())
		}
		for _, past := range []int{0, 1} {
			name := row.name + map[int]string{0: "AtTheBound", 1: "AByteFurther"}[past]
			test.Run(name, func(test *testing.T) {
				test.Parallel()
				var output bytes.Buffer
				writer := NewLogWriter(&output)
				writeAll(test, writer, Begin{Command: CommandVerify, Project: "example"})
				// What the log already holds, as though the frames before this object had taken it.
				writer.framedBytes = fourMiB - row.keptBack - len(framed) + past
				failure := writer.Write(row.object)
				var refusal *Refusal
				switch {
				case past == 0 && failure != nil:
					test.Errorf("the object reaching the bound was refused: %v", failure)
				case past == 1 && (!errors.As(failure, &refusal) || refusal.Reason != ReasonReportTooLarge):
					test.Errorf("the object a byte past the bound was answered %v", failure)
				}
			})
		}
	}
}

// countCase is a type a report holds a count of, as text a reader reads and as an object a writer writes.
type countCase struct {
	name   string
	text   string
	object Object
	bound  int
}

func countCases() []countCase {
	return []countCase{
		{
			name: "UnitEnded",
			text: `{"type":"UnitEnded","step":"Tests","name":"reader","outcome":"Passed","seconds":1.5,` +
				`"why":"its imports changed"}`,
			object: UnitEnded{
				Step: "Tests", Name: "reader", Outcome: StepPassed, Seconds: 1.5, Why: new("its imports changed"),
			},
			bound: 10000,
		},
		{
			name:   "Finding",
			text:   `{"type":"Finding","step":"Tests","rule":"Size","message":"a finding"}`,
			object: findingOf(9, false),
			bound:  1000,
		},
		{
			name:   "Failure",
			text:   `{"type":"Failure","step":"Tests","message":"a test failed"}`,
			object: Failure{Step: "Tests", Message: "a test failed"},
			bound:  100,
		},
	}
}

// TestAReaderHoldsEachTypeToItsCount reads as many objects of a type as a report holds, then one more, refused past
// every object before it.
func TestAReaderHoldsEachTypeToItsCount(test *testing.T) {
	test.Parallel()
	for _, row := range countCases() {
		test.Run(row.name, func(test *testing.T) {
			test.Parallel()
			atTheBound := slicesOf([]string{boundsBegin, boundsTestsStarted}, row.text, row.bound, nil)
			expectRead(test, readLogLines(test, framedLog(test, atTheBound), 1), OutcomeFailed, len(atTheBound))
			pastTheBound := append(atTheBound, row.text)
			result := readLogLines(test, framedLog(test, pastTheBound), 1)
			expectRefused(test, result, ReasonFieldPastBound, 0, len(pastTheBound), len(pastTheBound)-1)
		})
	}
}

// TestAWriterHoldsEachTypeToItsCount writes as many objects of a type as a report holds, then refuses the next as a
// reader would, naming no field, writing nothing of it, on a log and in a file.
func TestAWriterHoldsEachTypeToItsCount(test *testing.T) {
	test.Parallel()
	for _, row := range countCases() {
		for _, reportForm := range forms {
			test.Run(row.name+"In"+reportForm.name, func(test *testing.T) {
				test.Parallel()
				var output bytes.Buffer
				writer := reportForm.newWriter(&output)
				begin := Begin{Command: CommandVerify, Project: "example"}
				writeAll(test, writer, begin, StepStarted{Name: "Tests", Phase: PhaseTest})
				for range row.bound {
					writeAll(test, writer, row.object)
				}
				written := output.Len()
				var refusal *Refusal
				if failure := writer.Write(row.object); !errors.As(failure, &refusal) {
					test.Fatalf("the writer answered %v", failure)
				}
				if refusal.Reason != ReasonFieldPastBound || refusal.Field != nil || refusal.Object != row.bound+3 ||
					refusal.Early != row.bound+2 {
					test.Errorf("refused %v (early %d)", refusal, refusal.Early)
				}
				if output.Len() != written {
					test.Errorf("the refused object wrote %d bytes", output.Len()-written)
				}
			})
		}
	}
}
