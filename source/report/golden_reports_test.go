package report

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
)

// goldenReportsFile holds the golden reports, relative to the repository's root: one JSON array, each entry a report
// every reader of the format reads, in nexus, which this repository pins as a submodule at libraries/nexus.
const goldenReportsFile = "libraries/nexus/source/steward/report/tests/GoldenReports.json"

// goldenReportKeys are the keys an entry may hold. A key outside them fails the entry, so a misspelled one isn't read
// as absent.
var goldenReportKeys = []string{"name", "description", "form", "input", "exit", "declaration", "expected"}

// reportCasesDirectory holds Go's own report cases, relative to this package's directory: one directory each.
const reportCasesDirectory = "testdata/cases"

// TestReportCases holds the reader and the writer to every case under testdata/cases as TestGoldenReports holds them to
// the golden reports. These are Go's own cases, kept as data and maintained by hand, holding rules of
// libraries/nexus/source/steward/contract/Report.md the golden reports don't. A case directory holds case.json (its
// description, its form, Log or File, the exit the reader is handed when it is handed one, and the events declaration
// when there is one), its input as input.log or input.jsonl, and expected.json, the answer in the golden reports'
// shape. It also checks that it ran as many cases as there are directories, since a directory it didn't read is a test
// that passes too easily.
func TestReportCases(t *testing.T) {
	t.Parallel()
	entries, failure := os.ReadDir(reportCasesDirectory)
	if failure != nil {
		t.Fatalf("reading %s: %v", reportCasesDirectory, failure)
	}
	var caseNames []string
	for _, entry := range entries {
		if entry.IsDir() {
			caseNames = append(caseNames, entry.Name())
		}
	}
	if len(caseNames) == 0 {
		t.Fatalf("no cases under %s", reportCasesDirectory)
	}

	var ran atomic.Int64
	var differing []string
	var differingMutex sync.Mutex
	t.Run("cases", func(t *testing.T) {
		for _, caseName := range caseNames {
			t.Run(caseName, func(t *testing.T) {
				t.Parallel()
				if !reportCaseAgrees(t, filepath.Join(reportCasesDirectory, caseName)) {
					differingMutex.Lock()
					differing = append(differing, caseName)
					differingMutex.Unlock()
				}
				ran.Add(1)
			})
		}
	})

	if int(ran.Load()) != len(caseNames) {
		t.Errorf("ran %d cases of %d directories", ran.Load(), len(caseNames))
	}
	if len(differing) > 0 {
		slices.Sort(differing)
		t.Errorf("%d of %d cases differ: %v", len(differing), len(caseNames), differing)
	}
}

// reportCaseAgrees reads one of Go's own cases and reports whether the reader's answer is the expected one.
func reportCaseAgrees(t *testing.T, caseDirectory string) bool {
	t.Helper()
	caseText, failure := os.ReadFile(filepath.Join(caseDirectory, "case.json"))
	if failure != nil {
		t.Errorf("reading case.json: %v", failure)
		return false
	}
	caseObject, parsed := parseJSONObject(caseText)
	if !parsed {
		t.Errorf("case.json isn't one JSON object")
		return false
	}
	options, valid := readOptionsOf(t, caseObject)
	if !valid {
		return false
	}
	inputFile := map[string]string{"Log": "input.log", "File": "input.jsonl"}
	form := caseObject.member("form")
	if form == nil || inputFile[form.text] == "" {
		t.Errorf("the case's form is neither Log nor File")
		return false
	}
	input, failure := os.ReadFile(filepath.Join(caseDirectory, inputFile[form.text]))
	if failure != nil {
		t.Errorf("reading %s: %v", inputFile[form.text], failure)
		return false
	}
	expected := decodeJSONFile(t, filepath.Join(caseDirectory, "expected.json"))
	return readingAgrees(t, form.text, input, options, expected)
}

// TestGoldenReports holds the reader to every golden report (libraries/nexus/source/steward/contract/Report.md): the
// same input in, the same answer out, compared as JSON values with the entry's expected answer, and the writer to
// writing each object it read again as the same JSON value. It checks that it ran as many cases as the file holds,
// since an entry it didn't read is a test that passes too easily, and it fails naming the submodule when nexus isn't
// checked out, never passing with no cases.
func TestGoldenReports(t *testing.T) {
	t.Parallel()
	text, entries := readGoldenReports(t)

	var ran atomic.Int64
	var differing []string
	var differingMutex sync.Mutex
	t.Run("cases", func(t *testing.T) {
		for _, entry := range entries {
			name := entry.member("name").text
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				if !goldenReportAgrees(t, text, entry) {
					differingMutex.Lock()
					differing = append(differing, name)
					differingMutex.Unlock()
				}
				ran.Add(1)
			})
		}
	})

	if int(ran.Load()) != len(entries) {
		t.Errorf("ran %d cases of the %d golden reports", ran.Load(), len(entries))
	}
	if len(differing) > 0 {
		slices.Sort(differing)
		t.Errorf("%d of %d golden reports differ: %v", len(differing), len(entries), differing)
	}
}

// TestGoldenReportsHandAStewardGoVerifysCallerTheRunReasonItsEventMapsTo reads the two real reports of steward-go's
// earlier standard among the golden reports, whose Begin names its run by event and its steward's commit by builtFrom,
// and holds the reader to handing their caller the run reason each event maps to. Begin holds no field for either, so
// neither reaches a caller.
func TestGoldenReportsHandAStewardGoVerifysCallerTheRunReasonItsEventMapsTo(t *testing.T) {
	t.Parallel()
	_, entries := readGoldenReports(t)
	for _, row := range []struct {
		name      string
		runReason RunReason
	}{
		{name: "ReadsAStewardGoVerifyThatNamesItsRunByEvent", runReason: RunReasonPreview},
		{name: "ReadsAStewardGoIntegrateNamedLand", runReason: RunReasonIntegrate},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			index := slices.IndexFunc(entries, func(entry *jsonValue) bool { return entry.member("name").text == row.name })
			if index < 0 {
				t.Fatalf("no golden report is named %s", row.name)
			}
			entry := entries[index]
			options, valid := readOptionsOf(t, entry)
			if !valid {
				return
			}
			read := ReadFile
			if entry.member("form").text == "Log" {
				read = ReadLog
			}
			result, failure := read(bytes.NewReader([]byte(entry.member("input").text)), options)
			if failure != nil {
				t.Fatalf("reading the input: %v", failure)
			}
			if result.Answer != AnswerRead || result.Outcome != OutcomePassed {
				t.Fatalf("answered %s, %s, where it reads Passed; refusal %v", result.Answer, result.Outcome, result.Refusal)
			}
			begin, isBegin := result.Objects[0].Object.(Begin)
			if !isBegin || begin.RunReason == nil || *begin.RunReason != row.runReason {
				t.Errorf("the caller is handed %#v, where its run reason is %s", result.Objects[0].Object, row.runReason)
			}
		})
	}
}

// readGoldenReports reads the golden reports with the reader's own parser, which keeps a declaration's order and each
// value's span in the text, and answers the text with its entries, each an object with a name no other entry has.
func readGoldenReports(t *testing.T) ([]byte, []*jsonValue) {
	t.Helper()
	path := filepath.Join(repositoryRoot(t), filepath.FromSlash(goldenReportsFile))
	text, failure := os.ReadFile(path)
	if errors.Is(failure, fs.ErrNotExist) {
		t.Fatalf("%s isn't there, so the golden reports can't be read: libraries/nexus is a git submodule, "+
			"and `git submodule update --init libraries/nexus` checks it out at the commit this repository pins", goldenReportsFile)
	}
	if failure != nil {
		t.Fatalf("reading %s: %v", goldenReportsFile, failure)
	}
	root, parsed := parseJSON(text)
	if !parsed || root.kind != jsonArray {
		t.Fatalf("%s isn't one JSON array", goldenReportsFile)
	}
	if len(root.items) == 0 {
		t.Fatalf("%s holds no golden report", goldenReportsFile)
	}
	var names []string
	for index, entry := range root.items {
		if entry.kind != jsonObject {
			t.Fatalf("%s: entry %d isn't an object", goldenReportsFile, index+1)
		}
		for _, member := range entry.members {
			if !slices.Contains(goldenReportKeys, member.key) {
				t.Fatalf("%s: entry %d holds %q, which no golden report holds", goldenReportsFile, index+1, member.key)
			}
		}
		name := entry.member("name")
		if name == nil || name.kind != jsonString || name.text == "" {
			t.Fatalf("%s: entry %d has no name", goldenReportsFile, index+1)
		}
		if slices.Contains(names, name.text) {
			t.Fatalf("%s: two entries are named %s", goldenReportsFile, name.text)
		}
		names = append(names, name.text)
	}
	return text, root.items
}

// repositoryRoot walks up from the package's directory to the first directory holding a go.mod, the module's root,
// which is the repository's.
func repositoryRoot(t *testing.T) string {
	t.Helper()
	directory, failure := os.Getwd()
	if failure != nil {
		t.Fatalf("finding the working directory: %v", failure)
	}
	for {
		if _, statFailure := os.Stat(filepath.Join(directory, "go.mod")); statFailure == nil {
			return directory
		}
		parent := filepath.Dir(directory)
		if parent == directory {
			t.Fatal("no go.mod above the package's directory")
		}
		directory = parent
	}
}

// goldenReportAgrees reads one golden report and reports whether the reader's answer is the expected one. text is
// the whole file, which the entry's expected answer is a span of.
func goldenReportAgrees(t *testing.T, text []byte, entry *jsonValue) bool {
	t.Helper()
	options, valid := readOptionsOf(t, entry)
	if !valid {
		return false
	}
	input := entry.member("input")
	if input == nil || input.kind != jsonString {
		t.Errorf("the entry holds no input as text")
		return false
	}
	expected := entry.member("expected")
	if expected == nil || expected.kind != jsonObject {
		t.Errorf("the entry holds no expected answer as an object")
		return false
	}
	form := entry.member("form")
	if form == nil {
		t.Errorf("the entry has no form")
		return false
	}
	return readingAgrees(t, form.text, []byte(input.text), options, decodeJSON(t, text[expected.start:expected.end]))
}

// readOptionsOf reads what a case hands its reader besides the input: the exit, when it hands one, and the events
// declaration, in the case's own order, which the reader's own parser keeps.
func readOptionsOf(t *testing.T, given *jsonValue) (ReadOptions, bool) {
	t.Helper()
	var options ReadOptions
	if exit := given.member("exit"); exit != nil {
		code, parseFailure := strconv.Atoi(exit.text)
		if exit.kind != jsonNumber || parseFailure != nil {
			t.Errorf("exit %s isn't an integer", exit.text)
			return ReadOptions{}, false
		}
		options.Exit = new(code)
	}
	if declaration := given.member("declaration"); declaration != nil {
		options.Declaration = &EventDeclaration{}
		for _, event := range declaration.members {
			declared := DeclaredEvent{Name: event.key}
			for _, declaredField := range event.value.members {
				declared.Fields = append(declared.Fields, DeclaredField{Name: declaredField.key, Type: FieldType(declaredField.value.text)})
			}
			options.Declaration.Events = append(options.Declaration.Events, declared)
		}
	}
	return options, true
}

// readingAgrees reads input in form, Log or File, with options, and reports whether the answer is expected, as a JSON
// value, saying each difference: the answer itself, every object handed to the caller early, and every object the
// writer writes again as the same JSON value.
func readingAgrees(t *testing.T, form string, input []byte, options ReadOptions, expected any) bool {
	t.Helper()
	var early []ReadObject
	options.OnObject = func(read ReadObject) {
		early = append(early, read)
	}
	var result Result
	var failure error
	switch form {
	case "Log":
		result, failure = ReadLog(bytes.NewReader(input), options)
	case "File":
		result, failure = ReadFile(bytes.NewReader(input), options)
	default:
		t.Errorf("form %q is neither Log nor File", form)
		return false
	}
	if failure != nil {
		t.Errorf("reading the input: %v", failure)
		return false
	}

	agrees := true
	if actual := answerAsJSON(t, result); !reflect.DeepEqual(actual, expected) {
		t.Errorf("answer differs\n got: %s\nwant: %s", encodeForMessage(actual), encodeForMessage(expected))
		agrees = false
	}
	// Every object read was handed to the caller early, in order, the same object the answer holds.
	if !reflect.DeepEqual(early, result.Objects) {
		t.Errorf("handed %d objects early, and the answer holds %d", len(early), len(result.Objects))
		agrees = false
	}
	// The typed objects carry everything the text did: written again, each is the same JSON value, a Begin of the
	// earlier standard as this standard writes it.
	for _, read := range result.Objects {
		encoded, failed := encodeObject(read.Object, nil)
		if failed != nil {
			t.Errorf("object %d doesn't encode again: %s", read.Number, failed.reason)
			agrees = false
			continue
		}
		if !reflect.DeepEqual(decodeJSON(t, encoded), asThisStandardWrites(decodeJSON(t, read.Text))) {
			t.Errorf("object %d encodes again as %s, from %s", read.Number, encoded, read.Text)
			agrees = false
		}
	}
	return agrees
}

// asThisStandardWrites gives an object's JSON value as steward-go's writer writes it: a Begin names its run by the
// earlier standard's event, the one its runReason maps to, and holds no builtFrom, which a reader hands no caller. A
// run reason that maps to no event stays as it is, so the comparison names it.
func asThisStandardWrites(value any) any {
	object, isObject := value.(map[string]any)
	if !isObject || object["type"] != string(TypeBegin) {
		return value
	}
	written := map[string]any{}
	for key, member := range object {
		switch key {
		case "builtFrom":
		case "runReason":
			runReason, isText := member.(string)
			index := slices.IndexFunc(runReasonsByEvent, func(mapping earlierEvent) bool {
				return string(mapping.runReason) == runReason
			})
			if !isText || index < 0 {
				written[key] = member
				continue
			}
			written["event"] = runReasonsByEvent[index].event
		default:
			written[key] = member
		}
	}
	return written
}

// answerAsJSON gives a result in the expected answer's shape, as a JSON value.
func answerAsJSON(t *testing.T, result Result) any {
	t.Helper()
	answer := map[string]any{"answer": string(result.Answer)}
	if result.Answer == AnswerRefused {
		refusal := result.Refusal
		answer["reason"] = string(refusal.Reason)
		if refusal.Line > 0 {
			answer["line"] = refusal.Line
		}
		if refusal.Object > 0 {
			answer["object"] = refusal.Object
		}
		if refusal.Field != nil {
			answer["field"] = *refusal.Field
		}
		answer["early"] = refusal.Early
	} else {
		answer["outcome"] = string(result.Outcome)
		notes := []any{}
		for _, note := range result.Notes {
			written := map[string]any{"note": string(note.Kind)}
			if note.Step != nil {
				written["step"] = *note.Step
			}
			notes = append(notes, written)
		}
		answer["notes"] = notes
		objects := []any{}
		for _, read := range result.Objects {
			objects = append(objects, json.RawMessage(read.Text))
		}
		answer["objects"] = objects
	}
	text, failure := json.Marshal(answer)
	if failure != nil {
		t.Fatalf("encoding the answer: %v", failure)
	}
	return decodeJSON(t, text)
}

func decodeJSONFile(t *testing.T, path string) any {
	t.Helper()
	text, failure := os.ReadFile(path)
	if failure != nil {
		t.Fatalf("reading %s: %v", path, failure)
	}
	return decodeJSON(t, text)
}

func decodeJSON(t *testing.T, text []byte) any {
	t.Helper()
	var value any
	if failure := json.Unmarshal(text, &value); failure != nil {
		t.Fatalf("decoding %s: %v", text, failure)
	}
	return value
}

func encodeForMessage(value any) string {
	text, _ := json.Marshal(value)
	return string(text)
}
