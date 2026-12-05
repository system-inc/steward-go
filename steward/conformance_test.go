package steward_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/system-inc/steward-go/record"
	"github.com/system-inc/steward-go/steward"
)

// anyText in an expected answer matches any text that isn't empty: wording the contract leaves to the
// implementation, such as an End's reason.
const anyText = "<any>"

// deadlineGuard bounds how long WaitForDeadline waits, so a skeleton that never cancels a step fails its case
// rather than hanging the suite.
const deadlineGuard = time.Minute

// TestVerbConformance holds Run to every case under conformance/verbs: a project built from the case's script,
// run with its command line and environment, must leave the exit, the record, the files and the frames the case
// expects. It also checks that it ran as many cases as there are directories, since a directory it didn't read
// is a test that passes too easily.
func TestVerbConformance(t *testing.T) {
	t.Parallel()
	casesDirectory := findVerbCases(t)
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
				if !verbCaseAgrees(t, filepath.Join(casesDirectory, caseName)) {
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

// findVerbCases walks up from the package's directory to the repository holding the contract, so the test finds
// the cases wherever the repository sits.
func findVerbCases(t *testing.T) string {
	t.Helper()
	directory, failure := os.Getwd()
	if failure != nil {
		t.Fatalf("finding the working directory: %v", failure)
	}
	for {
		cases := filepath.Join(directory, "conformance", "verbs")
		if information, statFailure := os.Stat(cases); statFailure == nil && information.IsDir() {
			if _, contractFailure := os.Stat(filepath.Join(directory, "contract", "Verbs.md")); contractFailure == nil {
				return cases
			}
		}
		parent := filepath.Dir(directory)
		if parent == directory {
			t.Fatal("no conformance/verbs beside contract/Verbs.md above the package's directory")
		}
		directory = parent
	}
}

// verbCaseFile is what a case's case.json holds.
type verbCaseFile struct {
	Description string            `json:"description"`
	Project     scriptedProject   `json:"project"`
	Arguments   []string          `json:"arguments"`
	Variables   map[string]string `json:"variables"`
	Terminal    bool              `json:"terminal"`
	Files       map[string]string `json:"files"`
}

type scriptedProject struct {
	Name       string                       `json:"name"`
	Toolchains map[string]string            `json:"toolchains"`
	Inputs     []string                     `json:"inputs"`
	Metrics    []record.DeclaredMetric      `json:"metrics"`
	Events     map[string]map[string]string `json:"events"`
	Verbs      map[string]scriptedVerb      `json:"verbs"`
}

type scriptedVerb struct {
	Steps                []scriptedStep `json:"steps"`
	Flags                []steward.Flag `json:"flags"`
	DeadlineMilliseconds int            `json:"deadlineMilliseconds"`
}

type scriptedStep struct {
	Name        string                       `json:"name"`
	Phase       record.Phase                 `json:"phase"`
	Description string                       `json:"description"`
	Does        []map[string]json.RawMessage `json:"does"`
}

// verbExpected is what a case's expected.json holds. Record and Files are kept as JSON values, compared after
// masking; Files is nil when the case doesn't compare the working directory.
type verbExpected struct {
	Exit                   int             `json:"exit"`
	Record                 json.RawMessage `json:"record"`
	Files                  map[string]any  `json:"files"`
	FramesOnStandardOutput bool            `json:"framesOnStandardOutput"`
}

// verbCaseAgrees runs one case and reports whether the run left what the case expects, saying each difference.
func verbCaseAgrees(t *testing.T, caseDirectory string) bool {
	t.Helper()
	var given verbCaseFile
	if failure := decodeStrictly(filepath.Join(caseDirectory, "case.json"), &given); failure != nil {
		t.Errorf("reading case.json: %v", failure)
		return false
	}
	var expected verbExpected
	if failure := decodeStrictly(filepath.Join(caseDirectory, "expected.json"), &expected); failure != nil {
		t.Errorf("reading expected.json: %v", failure)
		return false
	}
	variables := given.Variables
	if variables == nil {
		variables = map[string]string{}
	}
	// The verb's deadline passes when a WaitForDeadline action begins, never on a clock that started before the run,
	// so a busy box can't spend it before the step the case times.
	deadline := &testDeadline{}
	project, failure := buildProject(given.Project, variables, deadline)
	if failure != nil {
		t.Errorf("building the project: %v", failure)
		return false
	}

	workingDirectory := t.TempDir()
	for path, content := range given.Files {
		full := filepath.Join(workingDirectory, filepath.FromSlash(path))
		if failure := os.MkdirAll(filepath.Dir(full), 0o755); failure != nil {
			t.Fatal(failure)
		}
		if failure := os.WriteFile(full, []byte(content), 0o644); failure != nil {
			t.Fatal(failure)
		}
	}
	standardOutput, standardError := &lockedBuffer{}, &lockedBuffer{}
	exit := steward.Run(project, given.Arguments, steward.Environment{
		StandardOutput:           standardOutput,
		StandardError:            standardError,
		Variables:                variables,
		WorkingDirectory:         workingDirectory,
		StandardOutputIsTerminal: given.Terminal,
		Now:                      fakeClock(),
		Deadline:                 deadline.start,
	})
	output := standardOutput.String()

	agrees := true
	differs := func(format string, arguments ...any) {
		t.Errorf(format, arguments...)
		agrees = false
	}
	if exit != expected.Exit {
		differs("exit %d, want %d", exit, expected.Exit)
	}
	if framed := hasFrames(output); framed != expected.FramesOnStandardOutput {
		differs("frames on standard output: %t, want %t", framed, expected.FramesOnStandardOutput)
	}
	actualRecord, failure := readRunRecord(given.Arguments, workingDirectory, output, exit)
	if failure != nil {
		differs("reading the run's record: %v", failure)
	} else if wantRecord, gotRecord := masked(decodeValue(t, expected.Record)), masked(actualRecord); !matches(wantRecord, gotRecord) {
		differs("record differs\n got: %s\nwant: %s", encodeForMessage(gotRecord), encodeForMessage(wantRecord))
	}
	if expected.Files != nil {
		actualFiles := filesUnder(t, workingDirectory)
		if !matches(any(expected.Files), any(actualFiles)) {
			differs("files differ\n got: %s\nwant: %s", encodeForMessage(actualFiles), encodeForMessage(expected.Files))
		}
	}
	if !agrees {
		t.Logf("standard output:\n%s\nstandard error:\n%s", output, standardError.String())
	}
	return agrees
}

// decodeStrictly reads a JSON file into value, refusing a field value doesn't name, so a misspelled fixture
// fails rather than reading as absent.
func decodeStrictly(path string, value any) error {
	text, failure := os.ReadFile(path)
	if failure != nil {
		return failure
	}
	decoder := json.NewDecoder(bytes.NewReader(text))
	decoder.DisallowUnknownFields()
	return decoder.Decode(value)
}

// verbsByWord maps each verb a person types to where the project holds it.
var verbsByWord = map[string]func(*steward.Project) **steward.Verb{
	"verify":   func(project *steward.Project) **steward.Verb { return &project.Verify },
	"measure":  func(project *steward.Project) **steward.Verb { return &project.Measure },
	"release":  func(project *steward.Project) **steward.Verb { return &project.Release },
	"generate": func(project *steward.Project) **steward.Verb { return &project.Generate },
}

// buildProject builds the Project a case's script declares, each step doing its actions in order. variables are
// the ones the steward is handed, which a SetVariable action sets as a step setting a process variable would, and
// deadline is the verb's, which a WaitForDeadline action passes.
func buildProject(script scriptedProject, variables map[string]string, deadline *testDeadline) (steward.Project, error) {
	project := steward.Project{
		Name:       script.Name,
		Toolchains: script.Toolchains,
		Inputs:     script.Inputs,
		Metrics:    script.Metrics,
	}
	// A declaration's events are kept in order, so the script's map is read in its names' order.
	for _, name := range slices.Sorted(maps.Keys(script.Events)) {
		declared := record.DeclaredEvent{Name: name}
		for _, fieldName := range slices.Sorted(maps.Keys(script.Events[name])) {
			declared.Fields = append(declared.Fields, record.DeclaredField{Name: fieldName, Type: record.FieldType(script.Events[name][fieldName])})
		}
		project.Events = append(project.Events, declared)
	}
	for word, scripted := range script.Verbs {
		place, known := verbsByWord[word]
		if !known {
			return steward.Project{}, fmt.Errorf("the script holds %q, which is no verb a project holds", word)
		}
		verb := &steward.Verb{Flags: scripted.Flags, Deadline: time.Duration(scripted.DeadlineMilliseconds) * time.Millisecond}
		for _, scriptedStep := range scripted.Steps {
			actions, failure := buildActions(scriptedStep.Does, variables, deadline)
			if failure != nil {
				return steward.Project{}, fmt.Errorf("%s step %s: %w", word, scriptedStep.Name, failure)
			}
			verb.Steps = append(verb.Steps, steward.Step{Name: scriptedStep.Name, Phase: scriptedStep.Phase, Description: scriptedStep.Description, Run: func(stepContext *steward.Context) error {
				for _, action := range actions {
					if failure := action(stepContext); failure != nil {
						return failure
					}
				}
				return nil
			}})
		}
		*place(&project) = verb
	}
	return project, nil
}

// stepAction is one action a scripted step does, answering an error that ends the step with it.
type stepAction func(*steward.Context) error

// buildActions reads each action of a step, an object of one key naming it, into what it does.
func buildActions(does []map[string]json.RawMessage, variables map[string]string, deadline *testDeadline) ([]stepAction, error) {
	actions := make([]stepAction, 0, len(does))
	for index, scripted := range does {
		if len(scripted) != 1 {
			return nil, fmt.Errorf("action %d names %d actions, and an action is an object of one key", index+1, len(scripted))
		}
		for name, fields := range scripted {
			action, failure := buildAction(name, fields, variables, deadline)
			if failure != nil {
				return nil, fmt.Errorf("action %d, %s: %w", index+1, name, failure)
			}
			actions = append(actions, action)
		}
	}
	return actions, nil
}

// decodeFields reads an action's fields strictly, so a misspelled field fails the case rather than reading as
// absent.
func decodeFields(fields json.RawMessage, value any) error {
	decoder := json.NewDecoder(bytes.NewReader(fields))
	decoder.DisallowUnknownFields()
	return decoder.Decode(value)
}

// buildAction maps one action of the closed set onto what a step is handed. variables are the steward's, which
// SetVariable sets, and deadline the verb's, which WaitForDeadline passes as it begins.
func buildAction(name string, fields json.RawMessage, variables map[string]string, deadline *testDeadline) (stepAction, error) {
	switch name {
	case "SetVariable":
		var given struct {
			Name  string `json:"name"`
			Value string `json:"value"`
		}
		// Steps run one after another, each finished before the next begins, so a later step's read of the map
		// follows this write.
		return func(*steward.Context) error {
			variables[given.Name] = given.Value
			return nil
		}, decodeFields(fields, &given)
	case "ExpectReplay":
		var given struct {
			Value steward.Replay `json:"value"`
		}
		return func(stepContext *steward.Context) error {
			if stepContext.Inputs.Replay != given.Value {
				return fmt.Errorf("the step was handed the replay %s, and expected %s", stepContext.Inputs.Replay, given.Value)
			}
			return nil
		}, decodeFields(fields, &given)
	case "ExpectBase":
		var given struct {
			Value *string `json:"value"`
		}
		return func(stepContext *steward.Context) error {
			handed := stepContext.Inputs.Base
			if (handed == nil) != (given.Value == nil) || (handed != nil && *handed != *given.Value) {
				return fmt.Errorf("the step was handed the base %v, and expected %v", describedCommit(handed), describedCommit(given.Value))
			}
			return nil
		}, decodeFields(fields, &given)
	case "Pass":
		return func(*steward.Context) error { return nil }, decodeFields(fields, &struct{}{})
	case "Fail":
		var given struct {
			Message string `json:"message"`
		}
		return func(*steward.Context) error { return errors.New(given.Message) }, decodeFields(fields, &given)
	case "Failure":
		var given struct {
			Where   *string  `json:"where"`
			Test    *string  `json:"test"`
			File    *string  `json:"file"`
			Line    *uint64  `json:"line"`
			Message string   `json:"message"`
			Lines   []string `json:"lines"`
			Rerun   *string  `json:"rerun"`
		}
		return func(stepContext *steward.Context) error {
			return stepContext.Failure(record.Failure{
				Where: given.Where, Test: given.Test, File: given.File, Line: given.Line,
				Message: given.Message, Lines: given.Lines, Rerun: given.Rerun,
			})
		}, decodeFields(fields, &given)
	case "Panic":
		var given struct {
			Message string `json:"message"`
		}
		return func(*steward.Context) error { panic(given.Message) }, decodeFields(fields, &given)
	case "Refuse":
		var given struct {
			Reason string `json:"reason"`
		}
		return func(*steward.Context) error { return steward.Refuse(given.Reason) }, decodeFields(fields, &given)
	case "NotNow":
		var given struct {
			Reason string `json:"reason"`
		}
		return func(*steward.Context) error { return steward.NotNow(given.Reason) }, decodeFields(fields, &given)
	case "Skip":
		var given struct {
			Reason string `json:"reason"`
		}
		return func(*steward.Context) error { return steward.Skip(given.Reason) }, decodeFields(fields, &given)
	case "WaitForDeadline":
		return func(stepContext *steward.Context) error {
			// The step has begun, so the deadline the case gives the verb passes now: a deadline that times a step is
			// never spent before that step starts.
			deadline.pass()
			select {
			case <-stepContext.Done():
				return stepContext.Err()
			case <-time.After(deadlineGuard):
				return fmt.Errorf("the deadline didn't pass within %s", deadlineGuard)
			}
		}, decodeFields(fields, &struct{}{})
	case "Replay":
		return func(*steward.Context) error { return steward.Replayed() }, decodeFields(fields, &struct{}{})
	case "Unit":
		var given struct {
			Name    string             `json:"name"`
			Outcome record.StepOutcome `json:"outcome"`
			Seconds float64            `json:"seconds"`
			Why     *string            `json:"why"`
			Shard   *record.Shard      `json:"shard"`
			Slowest *record.Slowest    `json:"slowest"`
		}
		return func(stepContext *steward.Context) error {
			return stepContext.Unit(record.UnitEnded{
				Name: given.Name, Outcome: given.Outcome, Seconds: given.Seconds, Why: given.Why, Shard: given.Shard, Slowest: given.Slowest,
			})
		}, decodeFields(fields, &given)
	case "Count":
		var given struct {
			Name  string `json:"name"`
			Value uint64 `json:"value"`
		}
		return func(stepContext *steward.Context) error { return stepContext.Count(given.Name, given.Value) }, decodeFields(fields, &given)
	case "Finding":
		var given struct {
			File    string  `json:"file"`
			Line    *uint64 `json:"line"`
			Column  *uint64 `json:"column"`
			Rule    string  `json:"rule"`
			Message string  `json:"message"`
		}
		return func(stepContext *steward.Context) error {
			return stepContext.Finding(record.Finding{File: given.File, Line: given.Line, Column: given.Column, Rule: given.Rule, Message: given.Message})
		}, decodeFields(fields, &given)
	case "Metric":
		var given struct {
			Name     string             `json:"name"`
			Value    *float64           `json:"value"`
			Unit     string             `json:"unit"`
			Better   record.Better      `json:"better"`
			Measured record.Measurement `json:"measured"`
		}
		return func(stepContext *steward.Context) error {
			return stepContext.Metric(record.Metric{Name: given.Name, Value: given.Value, Unit: given.Unit, Better: given.Better, Measured: given.Measured})
		}, decodeFields(fields, &given)
	case "Event":
		var given struct {
			Name   string         `json:"name"`
			Fields map[string]any `json:"fields"`
		}
		if failure := decodeFields(fields, &given); failure != nil {
			return nil, failure
		}
		event := record.Event{Name: given.Name, Fields: []record.EventField{}}
		for _, fieldName := range slices.Sorted(maps.Keys(given.Fields)) {
			var value record.EventValue
			switch typed := given.Fields[fieldName].(type) {
			case string:
				value = record.EventString(typed)
			case float64:
				value = record.EventNumber(typed)
			case bool:
				value = record.EventBoolean(typed)
			default:
				return nil, fmt.Errorf("the field %s holds %v, and an event's field is a string, a number or a boolean", fieldName, typed)
			}
			event.Fields = append(event.Fields, record.EventField{Name: fieldName, Value: value})
		}
		return func(stepContext *steward.Context) error { return stepContext.Event(event) }, nil
	case "Artifact":
		var given struct {
			Name   string  `json:"name"`
			Bytes  uint64  `json:"bytes"`
			Sha256 string  `json:"sha256"`
			Where  *string `json:"where"`
		}
		return func(stepContext *steward.Context) error {
			return stepContext.Artifact(record.Artifact{Name: given.Name, Bytes: given.Bytes, Sha256: given.Sha256, Where: given.Where})
		}, decodeFields(fields, &given)
	case "Baseline":
		var given struct {
			Value json.RawMessage `json:"value"`
		}
		return func(stepContext *steward.Context) error { return stepContext.Baseline(given.Value) }, decodeFields(fields, &given)
	case "Landing":
		var given struct {
			Tree    string `json:"tree"`
			Message string `json:"message"`
		}
		return func(stepContext *steward.Context) error { return stepContext.Landing(given.Tree, given.Message) }, decodeFields(fields, &given)
	case "Generated":
		var given struct {
			Path    string `json:"path"`
			Content string `json:"content"`
		}
		return func(stepContext *steward.Context) error {
			return stepContext.Generated(given.Path, []byte(given.Content))
		}, decodeFields(fields, &given)
	case "RemoveGenerated":
		var given struct {
			Path string `json:"path"`
		}
		return func(stepContext *steward.Context) error { return stepContext.RemoveGenerated(given.Path) }, decodeFields(fields, &given)
	case "ExpectBaseline":
		var given struct {
			Value json.RawMessage `json:"value"`
		}
		return func(stepContext *steward.Context) error {
			if len(given.Value) == 0 || string(given.Value) == "null" {
				if stepContext.Inputs.Baseline != nil {
					return fmt.Errorf("the step was handed the baseline %s, and expected none", stepContext.Inputs.Baseline)
				}
				return nil
			}
			var handed, wanted any
			if stepContext.Inputs.Baseline == nil || json.Unmarshal(stepContext.Inputs.Baseline, &handed) != nil ||
				json.Unmarshal(given.Value, &wanted) != nil || !reflect.DeepEqual(handed, wanted) {
				return fmt.Errorf("the step was handed the baseline %s, and expected %s", stepContext.Inputs.Baseline, given.Value)
			}
			return nil
		}, decodeFields(fields, &given)
	}
	return nil, errors.New("no action has this name")
}

// describedCommit is a commit in words, none when it is nil.
func describedCommit(commit *string) string {
	if commit == nil {
		return "none"
	}
	return *commit
}

// readRunRecord reads the record the run wrote, as the reader's answer in expected.json's shape: from the file
// --record names, or framed on standard output, handed the run's exit. It answers nil when the run wrote none.
func readRunRecord(arguments []string, workingDirectory string, output string, exit int) (any, error) {
	var result record.Result
	var failure error
	if path, toFile := recordFile(arguments); toFile {
		text, readFailure := os.ReadFile(filepath.Join(workingDirectory, filepath.FromSlash(path)))
		if errors.Is(readFailure, fs.ErrNotExist) {
			return nil, nil
		}
		if readFailure != nil {
			return nil, readFailure
		}
		result, failure = record.ReadFile(bytes.NewReader(text), record.ReadOptions{Exit: &exit})
	} else {
		if !hasFrames(output) {
			return nil, nil
		}
		result, failure = record.ReadLog(strings.NewReader(output), record.ReadOptions{Exit: &exit})
	}
	if failure != nil {
		return nil, failure
	}
	return answerAsValue(result)
}

// recordFile is the file --record names, when it names one rather than the log.
func recordFile(arguments []string) (string, bool) {
	for index, argument := range arguments {
		destination := ""
		switch {
		case argument == "--record" && index+1 < len(arguments):
			destination = arguments[index+1]
		case strings.HasPrefix(argument, "--record="):
			destination = strings.TrimPrefix(argument, "--record=")
		}
		if destination != "" && destination != "Log" {
			return destination, true
		}
	}
	return "", false
}

// hasFrames says whether any line of standard output is a frame or an end line.
func hasFrames(output string) bool {
	for line := range strings.SplitSeq(output, "\n") {
		if strings.HasPrefix(line, "steward-record:") || strings.HasPrefix(line, "steward-record-end:") {
			return true
		}
	}
	return false
}

// answerAsValue gives a reader's result in the record fixtures' expected.json shape, as a JSON value.
func answerAsValue(result record.Result) (any, error) {
	answer := map[string]any{"answer": string(result.Answer)}
	if result.Answer == record.AnswerRefused {
		answer["reason"] = string(result.Refusal.Reason)
		if result.Refusal.Line > 0 {
			answer["line"] = result.Refusal.Line
		}
		if result.Refusal.Object > 0 {
			answer["object"] = result.Refusal.Object
		}
		if result.Refusal.Field != nil {
			answer["field"] = *result.Refusal.Field
		}
		answer["early"] = result.Refusal.Early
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
		return nil, failure
	}
	var value any
	return value, json.Unmarshal(text, &value)
}

// masked is a reader's answer with what belongs to the machine rather than the contract taken out: every
// Machine object, whose values are the machine's own, and every seconds field.
func masked(answer any) any {
	return withoutSeconds(withoutMachine(answer))
}

// withoutMachine is a reader's answer with every Machine object taken out of its objects.
func withoutMachine(answer any) any {
	object, isObject := answer.(map[string]any)
	if !isObject {
		return answer
	}
	objects, hasObjects := object["objects"].([]any)
	if !hasObjects {
		return answer
	}
	kept := map[string]any{}
	maps.Copy(kept, object)
	others := []any{}
	for _, read := range objects {
		if readObject, isReadObject := read.(map[string]any); isReadObject && readObject["type"] == "Machine" {
			continue
		}
		others = append(others, read)
	}
	kept["objects"] = others
	return kept
}

// withoutSeconds is value with every field named seconds taken out, at any depth, since a run's times differ
// from machine to machine.
func withoutSeconds(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		kept := map[string]any{}
		for key, member := range typed {
			if key != "seconds" {
				kept[key] = withoutSeconds(member)
			}
		}
		return kept
	case []any:
		kept := make([]any, len(typed))
		for index, member := range typed {
			kept[index] = withoutSeconds(member)
		}
		return kept
	}
	return value
}

// matches compares an expected JSON value with an actual one exactly, except that the expected text anyText
// matches any text that isn't empty.
func matches(expected any, actual any) bool {
	switch typed := expected.(type) {
	case string:
		if typed == anyText {
			text, isText := actual.(string)
			return isText && text != ""
		}
	case map[string]any:
		other, isObject := actual.(map[string]any)
		if !isObject || len(other) != len(typed) {
			return false
		}
		for key, member := range typed {
			otherMember, present := other[key]
			if !present || !matches(member, otherMember) {
				return false
			}
		}
		return true
	case []any:
		other, isArray := actual.([]any)
		if !isArray || len(other) != len(typed) {
			return false
		}
		for index := range typed {
			if !matches(typed[index], other[index]) {
				return false
			}
		}
		return true
	}
	return reflect.DeepEqual(expected, actual)
}

// filesUnder is every file under directory, by its path relative to it with forward slashes, to its content.
func filesUnder(t *testing.T, directory string) map[string]any {
	t.Helper()
	files := map[string]any{}
	failure := filepath.WalkDir(directory, func(path string, entry fs.DirEntry, walkFailure error) error {
		if walkFailure != nil || entry.IsDir() {
			return walkFailure
		}
		content, readFailure := os.ReadFile(path)
		if readFailure != nil {
			return readFailure
		}
		relative, relativeFailure := filepath.Rel(directory, path)
		if relativeFailure != nil {
			return relativeFailure
		}
		files[filepath.ToSlash(relative)] = string(content)
		return nil
	})
	if failure != nil {
		t.Fatalf("reading the working directory's files: %v", failure)
	}
	return files
}

func decodeValue(t *testing.T, text json.RawMessage) any {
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

// lockedBuffer is a stream a run writes to from its steps' goroutines as well as its own.
type lockedBuffer struct {
	mutex  sync.Mutex
	buffer bytes.Buffer
}

func (locked *lockedBuffer) Write(text []byte) (int, error) {
	locked.mutex.Lock()
	defer locked.mutex.Unlock()
	return locked.buffer.Write(text)
}

func (locked *lockedBuffer) String() string {
	locked.mutex.Lock()
	defer locked.mutex.Unlock()
	return locked.buffer.String()
}
