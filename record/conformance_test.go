package record

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
)

// TestConformance holds the reader to every case under conformance/record: the same input in, the same
// answer out, compared as JSON values with the case's expected.json. It also checks that it ran as many
// cases as there are directories, since a directory it didn't read is a test that passes too easily.
func TestConformance(t *testing.T) {
	t.Parallel()
	casesDirectory := findConformanceCases(t)
	entries, failure := os.ReadDir(casesDirectory)
	if failure != nil {
		t.Fatalf("reading %s: %v", casesDirectory, failure)
	}
	var caseNames []string
	for _, entry := range entries {
		if entry.IsDir() {
			caseNames = append(caseNames, entry.Name())
		}
	}
	if len(caseNames) == 0 {
		t.Fatalf("no cases under %s", casesDirectory)
	}

	var ran atomic.Int64
	var differing []string
	var differingMutex sync.Mutex
	t.Run("cases", func(t *testing.T) {
		for _, caseName := range caseNames {
			t.Run(caseName, func(t *testing.T) {
				t.Parallel()
				if !conformanceCaseAgrees(t, filepath.Join(casesDirectory, caseName)) {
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

// findConformanceCases walks up from the package's directory to the repository holding the contract, so
// the test finds the cases wherever the repository sits.
func findConformanceCases(t *testing.T) string {
	t.Helper()
	directory, failure := os.Getwd()
	if failure != nil {
		t.Fatalf("finding the working directory: %v", failure)
	}
	for {
		cases := filepath.Join(directory, "conformance", "record")
		if information, statFailure := os.Stat(cases); statFailure == nil && information.IsDir() {
			if _, contractFailure := os.Stat(filepath.Join(directory, "contract", "Record.md")); contractFailure == nil {
				return cases
			}
		}
		parent := filepath.Dir(directory)
		if parent == directory {
			t.Fatal("no conformance/record beside contract/Record.md above the package's directory")
		}
		directory = parent
	}
}

// conformanceCaseAgrees reads one case and reports whether the reader's answer is the expected one.
func conformanceCaseAgrees(t *testing.T, caseDirectory string) bool {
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

	var options ReadOptions
	if exit := caseObject.member("exit"); exit != nil {
		code, parseFailure := strconv.Atoi(exit.text)
		if parseFailure != nil {
			t.Errorf("exit %s isn't an integer", exit.text)
			return false
		}
		options.Exit = new(code)
	}
	if declaration := caseObject.member("declaration"); declaration != nil {
		// The declaration's order is the case's, kept by parsing it with the reader's own parser.
		options.Declaration = &EventDeclaration{}
		for _, event := range declaration.members {
			declared := DeclaredEvent{Name: event.key}
			for _, declaredField := range event.value.members {
				declared.Fields = append(declared.Fields, DeclaredField{Name: declaredField.key, Type: FieldType(declaredField.value.text)})
			}
			options.Declaration.Events = append(options.Declaration.Events, declared)
		}
	}
	var early []ReadObject
	options.OnObject = func(read ReadObject) {
		early = append(early, read)
	}

	var result Result
	switch form := caseObject.member("form"); form.text {
	case "Log":
		input, readFailure := os.ReadFile(filepath.Join(caseDirectory, "input.log"))
		if readFailure != nil {
			t.Errorf("reading input.log: %v", readFailure)
			return false
		}
		result, failure = ReadLog(bytes.NewReader(input), options)
	case "File":
		input, readFailure := os.ReadFile(filepath.Join(caseDirectory, "input.jsonl"))
		if readFailure != nil {
			t.Errorf("reading input.jsonl: %v", readFailure)
			return false
		}
		result, failure = ReadFile(bytes.NewReader(input), options)
	default:
		t.Errorf("form %q is neither Log nor File", form.text)
		return false
	}
	if failure != nil {
		t.Errorf("reading the input: %v", failure)
		return false
	}

	agrees := true
	expected := decodeJSONFile(t, filepath.Join(caseDirectory, "expected.json"))
	if actual := answerAsJSON(t, result); !reflect.DeepEqual(actual, expected) {
		t.Errorf("answer differs\n got: %s\nwant: %s", encodeForMessage(actual), encodeForMessage(expected))
		agrees = false
	}
	// Every object read was handed to the caller early, in order, the same object the answer holds.
	if !reflect.DeepEqual(early, result.Objects) {
		t.Errorf("handed %d objects early, and the answer holds %d", len(early), len(result.Objects))
		agrees = false
	}
	// The typed objects carry everything the text did: written again, each is the same JSON value.
	for _, read := range result.Objects {
		text, failed := encodeObject(read.Object, nil)
		if failed != nil {
			t.Errorf("object %d doesn't encode again: %s", read.Number, failed.reason)
			agrees = false
			continue
		}
		if !reflect.DeepEqual(decodeJSON(t, text), decodeJSON(t, read.Text)) {
			t.Errorf("object %d encodes again as %s, from %s", read.Number, text, read.Text)
			agrees = false
		}
	}
	return agrees
}

// answerAsJSON gives a result in expected.json's shape, as a JSON value.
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
