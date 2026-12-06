package report

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"
)

// The names a steward outside this contract writes in this one's place are each refused by name: the reason the
// contract gives, where it was found, and words naming what was refused, so a person reading the refusal hears that
// name rather than this contract's missing.

const (
	namedBegin       = `{"type":"Begin","format":"StewardReport","version":1,"command":"Verify","project":"example"}`
	namedStarted     = `{"type":"StepStarted","name":"Tests","phase":"Test"}`
	namedEnded       = `{"type":"StepEnded","name":"Tests","phase":"Test","outcome":"Passed","seconds":1}`
	namedEnd         = `{"type":"End","outcome":"Passed","seconds":1}`
	namedExplain     = `{"type":"Begin","format":"StewardReport","version":1,"command":"Explain","project":"example"}`
	namedDeclaration = `{"type":"Declaration","commands":{},"toolchains":{},"inputs":[],"metrics":[],"events":{}}`
)

// framedLines frames each object's text as its own frame line, then the end line, each line without its newline.
func framedLines(t *testing.T, texts ...string) []string {
	t.Helper()
	var lines []string
	hash := sha256.New()
	for index, text := range texts {
		framed, fits := frameLines(index+1, []byte(text))
		if !fits {
			t.Fatalf("object %d doesn't fit its frames", index+1)
		}
		lines = append(lines, strings.TrimSuffix(string(framed), "\n"))
		hash.Write([]byte(text + "\n"))
	}
	return append(lines, fmt.Sprintf("%s %d %s", endLinePrefix, len(texts), hex.EncodeToString(hash.Sum(nil))))
}

// expectRefusedByName reads lines as a log and holds its refusal to reason, line, object and field, its words to
// naming said.
func expectRefusedByName(t *testing.T, lines []string, reason Reason, line int, object int, field string, said string) {
	t.Helper()
	result, failure := ReadLog(bytes.NewReader([]byte(strings.Join(lines, "\n")+"\n")), ReadOptions{Exit: new(0)})
	if failure != nil {
		t.Fatal(failure)
	}
	refusal := result.Refusal
	if refusal == nil {
		t.Fatalf("the log read as %s, want refused %s", result.Answer, reason)
	}
	if refusal.Reason != reason || refusal.Line != line || refusal.Object != object {
		t.Errorf("refused %s at line %d object %d, want %s at line %d object %d", refusal.Reason, refusal.Line,
			refusal.Object, reason, line, object)
	}
	gotField := ""
	if refusal.Field != nil {
		gotField = *refusal.Field
	}
	if gotField != field {
		t.Errorf("refused naming field %q, want %q", gotField, field)
	}
	if !strings.Contains(refusal.Words, said) || !strings.Contains(refusal.Error(), said) {
		t.Errorf("the refusal's words %q and its error %q don't name %s", refusal.Words, refusal.Error(), said)
	}
}

// TestAFrameUnderTheRecordPrefixIsRefusedByName refuses a frame under steward-record: as FrameMalformed at its
// line, naming the prefix, rather than passing over it as ordinary output and reading a log with no frames.
func TestAFrameUnderTheRecordPrefixIsRefusedByName(t *testing.T) {
	t.Parallel()
	lines := framedLines(t, namedBegin, namedStarted, namedEnded, namedEnd)
	lines[0] = strings.Replace(lines[0], framePrefix, "steward-record:", 1)
	expectRefusedByName(t, lines, ReasonFrameMalformed, 1, 0, "", `"steward-record:"`)
}

// TestAnEndLineUnderTheRecordPrefixIsRefusedByName refuses an end line under steward-record-end: as
// FrameMalformed at its line, naming the prefix, rather than reading a log whose end line never came.
func TestAnEndLineUnderTheRecordPrefixIsRefusedByName(t *testing.T) {
	t.Parallel()
	lines := framedLines(t, namedBegin, namedStarted, namedEnded, namedEnd)
	lines[4] = strings.Replace(lines[4], endLinePrefix, "steward-record-end:", 1)
	expectRefusedByName(t, lines, ReasonFrameMalformed, 5, 0, "", `"steward-record-end:"`)
}

// TestTheFormatStewardRecordIsRefusedByName refuses Begin's format StewardRecord as VersionUnknown at format, as
// any other format's word is, and names it.
func TestTheFormatStewardRecordIsRefusedByName(t *testing.T) {
	t.Parallel()
	begin := strings.Replace(namedBegin, `"StewardReport"`, `"StewardRecord"`, 1)
	expectRefusedByName(t, framedLines(t, begin, namedEnd), ReasonVersionUnknown, 0, 1, "format", `"StewardRecord"`)
}

// TestABeginCarryingVerbIsRefusedByName refuses a Begin naming its command under verb as FieldUnknown at verb,
// checked right before command, so it hears verb rather than command missing.
func TestABeginCarryingVerbIsRefusedByName(t *testing.T) {
	t.Parallel()
	begin := strings.Replace(namedBegin, `"command":`, `"verb":`, 1)
	expectRefusedByName(t, framedLines(t, begin, namedEnd), ReasonFieldUnknown, 0, 1, "verb", `"verb"`)
}

// TestADeclarationCarryingVerbsIsRefusedByName refuses a Declaration holding its commands under verbs as
// FieldUnknown at verbs, checked right before commands, so it hears verbs rather than commands missing.
func TestADeclarationCarryingVerbsIsRefusedByName(t *testing.T) {
	t.Parallel()
	declaration := strings.Replace(namedDeclaration, `"commands":`, `"verbs":`, 1)
	expectRefusedByName(t, framedLines(t, namedExplain, declaration, namedEnd), ReasonFieldUnknown, 0, 2, "verbs",
		`"verbs"`)
}

// TestADeclarationCarryingLayIsRefusedByName refuses a Declaration holding what a box must hold under `lay` as
// FieldUnknown at `lay`, checked right before `install`, so it hears `lay` named and this contract's `install` beside
// it.
func TestADeclarationCarryingLayIsRefusedByName(t *testing.T) {
	t.Parallel()
	declaration := strings.Replace(namedDeclaration, `"events":{}`, `"events":{},"lay":{"paths":[],"modules":[]}`, 1)
	expectRefusedByName(t, framedLines(t, namedExplain, declaration, namedEnd), ReasonFieldUnknown, 0, 2, "lay",
		`"lay" is refused by name; this contract's is "install"`)
}
