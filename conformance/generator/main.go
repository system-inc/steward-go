// Command generator writes the conformance suite's fixtures: the report's from the cases in cases.go, so that the
// frames' base64 and every end line's sha256 are computed rather than typed, and the commands' from the cases in
// commandcases.go, each a scripted project run with a command line. Each case states its expected answer by hand,
// never by running a reader or a steward, so an implementation's mistake can't confirm itself.
//
//	go run . -write   writes every case under ../report and ../commands
//	go run .          reads every case under ../report and ../commands and fails on any byte that differs, or any case
//	                  missing or extra
//
// -output <directory> names the directory holding report and commands in place of `..`, the conformance directory
// beside this program, so a steward can write every case into a scratch directory and compare them itself.
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// The directories the cases live in, under the output directory, which is this program's own `..` unless
// -output names another.
const (
	defaultOutput   = ".."
	reportDirectory = "report"
)

// framePrefix and endPrefix open a frame line and the end line (contract/Report.md, On a log: frames).
const (
	framePrefix = "steward-report: "
	endPrefix   = "steward-report-end: "
)

// pieceBytesMost is how many of an object's bytes one frame carries when a case doesn't choose: base64 of it, with
// the prefix and three numbers, stays under the contract's 16,384-byte line.
const pieceBytesMost = 12000

// testCase is one fixture: its input, in a log's frames or a file's plain lines, the exit code and declaration a
// reader is handed, and the answer it must give.
type testCase struct {
	name        string
	description string
	// lines is a log's whole text, one entry a line, for a case read as a log. Exactly one of lines, fileObjects and
	// fileText.
	lines []string
	// fileObjects is a file's objects, one JSON text each, for a case read as a file.
	fileObjects []string
	// fileText is a file's whole text, for a case read as a file whose text isn't its objects each followed by a
	// newline.
	fileText string
	// exit is the exit code the reader is handed, or nil when it's handed none.
	exit *int
	// declaration is the events declaration the reader is handed, or nil when it's handed none.
	declaration map[string]map[string]string
	expected    any
}

// caseFile is what case.json holds: what a reader is handed besides the input.
type caseFile struct {
	Description string                       `json:"description"`
	Form        string                       `json:"form"`
	Exit        *int                         `json:"exit,omitempty"`
	Declaration map[string]map[string]string `json:"declaration,omitempty"`
}

// readAnswer is a reader's answer when the report reads (contract/Report.md, Reading).
type readAnswer struct {
	Answer  string            `json:"answer"`
	Outcome string            `json:"outcome"`
	Notes   []note            `json:"notes"`
	Objects []json.RawMessage `json:"objects"`
}

// note is one note of a read report, with the step it names when it names one.
type note struct {
	Note string `json:"note"`
	Step string `json:"step,omitempty"`
}

// refusedAnswer is a reader's answer when there is no report: the reason, where it was found, and how many objects
// were read before it.
type refusedAnswer struct {
	Answer string `json:"answer"`
	Reason string `json:"reason"`
	Line   int    `json:"line,omitempty"`
	Object int    `json:"object,omitempty"`
	Field  string `json:"field,omitempty"`
	Early  int    `json:"early"`
}

// read is the answer for a report that reads, its objects the case's own texts.
func read(outcome string, objects []string, notes ...note) readAnswer {
	raw := make([]json.RawMessage, len(objects))
	for index, text := range objects {
		raw[index] = json.RawMessage(text)
	}
	if notes == nil {
		notes = []note{}
	}
	return readAnswer{Answer: "Read", Outcome: outcome, Notes: notes, Objects: raw}
}

// refusedAtLine is the answer for a refusal about frames, found on a log's line.
func refusedAtLine(reason string, line int, early int) refusedAnswer {
	return refusedAnswer{Answer: "Refused", Reason: reason, Line: line, Early: early}
}

// refusedAtObject is the answer for a refusal about an object and, where it names one, its field.
func refusedAtObject(reason string, object int, field string) refusedAnswer {
	return refusedAnswer{Answer: "Refused", Reason: reason, Object: object, Field: field, Early: object - 1}
}

// exitCode is a case's exit, as a pointer so that a case without one says nil.
func exitCode(code int) *int {
	return &code
}

// frames cuts one object's text into pieces of at most pieceBytes bytes and prints each as a frame line.
func frames(object int, text string, pieceBytes int) []string {
	data := []byte(text)
	pieces := (len(data) + pieceBytes - 1) / pieceBytes
	lines := make([]string, 0, pieces)
	for piece := range pieces {
		start := piece * pieceBytes
		end := min(start+pieceBytes, len(data))
		lines = append(lines, fmt.Sprintf("%s%d %d/%d %s", framePrefix, object, piece+1, pieces,
			base64.StdEncoding.EncodeToString(data[start:end])))
	}
	return lines
}

// wholeReport is every object's text, each followed by a newline: what the end line's sha256 is of.
func wholeReport(objects []string) string {
	var builder strings.Builder
	for _, text := range objects {
		builder.WriteString(text)
		builder.WriteString("\n")
	}
	return builder.String()
}

// endLine closes objects with their count and the sha256 of the whole report.
func endLine(objects []string) string {
	sum := sha256.Sum256([]byte(wholeReport(objects)))
	return fmt.Sprintf("%s%d %s", endPrefix, len(objects), hex.EncodeToString(sum[:]))
}

// framedLines prints every object in frames of the default size, without the end line.
func framedLines(objects []string) []string {
	var lines []string
	for index, text := range objects {
		lines = append(lines, frames(index+1, text, pieceBytesMost)...)
	}
	return lines
}

// framedLog is a whole log for objects: every frame, then the end line.
func framedLog(objects []string) []string {
	return append(framedLines(objects), endLine(objects))
}

// render is a case's files, by name, as the generator writes them.
func render(testCase testCase) (map[string][]byte, error) {
	files := map[string][]byte{}
	form := "Log"
	switch {
	case testCase.fileObjects != nil:
		form = "File"
		files["input.jsonl"] = []byte(wholeReport(testCase.fileObjects))
	case testCase.fileText != "":
		form = "File"
		files["input.jsonl"] = []byte(testCase.fileText)
	default:
		files["input.log"] = []byte(strings.Join(testCase.lines, "\n") + "\n")
	}
	caseJson, caseError := indentedJson(caseFile{
		Description: testCase.description, Form: form, Exit: testCase.exit, Declaration: testCase.declaration,
	})
	if caseError != nil {
		return nil, caseError
	}
	files["case.json"] = caseJson
	expectedJson, expectedError := indentedJson(testCase.expected)
	if expectedError != nil {
		return nil, expectedError
	}
	files["expected.json"] = expectedJson
	return files, nil
}

// indentedJson is value as JSON indented by four spaces, ending with a newline, with no HTML escaping, so the
// fixtures read as their texts do.
func indentedJson(value any) ([]byte, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "    ")
	if encodeError := encoder.Encode(value); encodeError != nil {
		return nil, encodeError
	}
	return buffer.Bytes(), nil
}

func main() {
	write := flag.Bool("write", false, "write every case rather than check them")
	output := flag.String("output", defaultOutput, "the `directory` holding report and commands, read from where this program runs")
	flag.Parse()
	// The program writes into one directory and reads nothing else, so an argument beside its flags is a
	// mistake to say, never one to pass over.
	if flag.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "generator: %q isn't a flag this program takes\n", flag.Arg(0))
		os.Exit(2)
	}
	if *output == "" {
		fmt.Fprintln(os.Stderr, "generator: -output names no directory")
		os.Exit(2)
	}
	if checkError := run(*output, *write); checkError != nil {
		fmt.Fprintln(os.Stderr, "generator:", checkError)
		os.Exit(1)
	}
}

// renderedCase is one case's files, by name, as the generator writes them into its own directory.
type renderedCase struct {
	name  string
	files map[string][]byte
}

// run writes or checks every case of both suites under output, and returns what differed.
func run(output string, write bool) error {
	var rendered []renderedCase
	for _, testCase := range reportCases() {
		files, renderError := render(testCase)
		if renderError != nil {
			return fmt.Errorf("case %s: %w", testCase.name, renderError)
		}
		rendered = append(rendered, renderedCase{name: testCase.name, files: files})
	}
	drifted, reportError := writeOrCheck(filepath.Join(output, reportDirectory), rendered, write)
	if reportError != nil {
		return reportError
	}

	rendered = nil
	for _, testCase := range commandCases() {
		files, renderError := renderCommandCase(testCase)
		if renderError != nil {
			return fmt.Errorf("case %s: %w", testCase.name, renderError)
		}
		rendered = append(rendered, renderedCase{name: testCase.name, files: files})
	}
	commandsDrifted, commandsError := writeOrCheck(filepath.Join(output, commandsDirectory), rendered, write)
	if commandsError != nil {
		return commandsError
	}
	drifted = append(drifted, commandsDrifted...)

	if len(drifted) > 0 {
		slices.Sort(drifted)
		return fmt.Errorf("%d fixture files differ from the cases; run `go run . -write`:\n  %s", len(drifted),
			strings.Join(drifted, "\n  "))
	}
	return nil
}

// writeOrCheck writes every case under directory, or reads each back and answers every file that differs or is
// missing, and every directory no case names.
func writeOrCheck(directory string, cases []renderedCase, write bool) ([]string, error) {
	names := make([]string, 0, len(cases))
	var drifted []string
	for _, testCase := range cases {
		if slices.Contains(names, testCase.name) {
			return nil, fmt.Errorf("case %s is named twice", testCase.name)
		}
		names = append(names, testCase.name)
		caseDirectory := filepath.Join(directory, testCase.name)
		for fileName, content := range testCase.files {
			path := filepath.Join(caseDirectory, fileName)
			if write {
				if makeError := os.MkdirAll(caseDirectory, 0o755); makeError != nil {
					return nil, makeError
				}
				if writeError := os.WriteFile(path, content, 0o644); writeError != nil {
					return nil, writeError
				}
				continue
			}
			onDisk, readError := os.ReadFile(path)
			if readError != nil || !bytes.Equal(onDisk, content) {
				drifted = append(drifted, path)
			}
		}
	}
	entries, listError := os.ReadDir(directory)
	if listError != nil {
		return nil, listError
	}
	for _, entry := range entries {
		if !slices.Contains(names, entry.Name()) {
			drifted = append(drifted, filepath.Join(directory, entry.Name())+" (no case names it)")
		}
	}
	return drifted, nil
}
