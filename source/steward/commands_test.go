package steward_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// anyText in an expected answer matches any text that isn't empty: wording the contract leaves to the
// implementation, such as an End's reason.
const anyText = "<any>"

// deadlineGuard bounds how long WaitForDeadline waits, so a skeleton that never cancels a step fails its case
// rather than hanging the suite.
const deadlineGuard = time.Minute

// commandCasesDirectory holds the command cases, relative to this package's directory: one directory each.
const commandCasesDirectory = "testdata/commands"

// TestCommandCases holds Run to every case under testdata/commands: a project built from the case's script, run with
// its command line and environment, must leave the exit, the report, the files and the frames the case expects. These
// are Go's own cases, kept as data and maintained by hand, each a rule of
// libraries/nexus/source/steward/contract/Commands.md as this implementation keeps it. It also checks that it ran as
// many cases as there are directories, since a directory it didn't read is a test that passes too easily.
//
// A case directory holds case.json, what the steward is run with, and expected.json, what the run must leave, in the
// shapes commandCaseFile and commandExpected read, each field refused when it isn't theirs. Two things belong to the
// machine rather than the case and are taken out of both sides first: every Machine object and every seconds field.
// In expected.json the text <any> matches any text that isn't empty, for wording the contract leaves to the
// implementation.
func TestCommandCases(t *testing.T) {
	t.Parallel()
	entries, failure := os.ReadDir(commandCasesDirectory)
	if failure != nil {
		t.Fatalf("reading %s: %v", commandCasesDirectory, failure)
	}
	var caseNames []string
	for _, entry := range entries {
		if entry.IsDir() {
			caseNames = append(caseNames, entry.Name())
		}
	}
	if len(caseNames) == 0 {
		t.Fatalf("no cases under %s", commandCasesDirectory)
	}

	var ran atomic.Int64
	var differing []string
	var differingMutex sync.Mutex
	t.Run("cases", func(t *testing.T) {
		for _, caseName := range caseNames {
			t.Run(caseName, func(t *testing.T) {
				t.Parallel()
				if !commandCaseAgrees(t, filepath.Join(commandCasesDirectory, caseName)) {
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

// commandCaseFile is what a case's case.json holds.
type commandCaseFile struct {
	Description string            `json:"description"`
	Project     scriptedProject   `json:"project"`
	Arguments   []string          `json:"arguments"`
	Variables   map[string]string `json:"variables"`
	Terminal    bool              `json:"terminal"`
	Files       map[string]string `json:"files"`
	Git         *scriptedGit      `json:"git"`
}

// scriptedGit, when a case gives it, makes the working directory a repository of the machine's own git, sealed from
// the machine's configuration: every file of the case but those Staged names is committed, then those are written and
// staged alone. The steward is handed the process's own tools and the variables that seal git beside the case's, so a
// step it runs git in reads the case's repository and nothing of the machine's.
type scriptedGit struct {
	Staged []string `json:"staged"`
}

// sealedGitVariables are the variables a case's git runs with, beside the path, so it reads none of the machine's
// configuration and every commit it makes is the same.
func sealedGitVariables(home string) map[string]string {
	return map[string]string{
		"HOME":                home,
		"GIT_CONFIG_NOSYSTEM": "1",
		"GIT_CONFIG_GLOBAL":   os.DevNull,
		"GIT_TERMINAL_PROMPT": "0",
		"GIT_AUTHOR_NAME":     "Example", "GIT_AUTHOR_EMAIL": "example@example.com", "GIT_AUTHOR_DATE": "1764763200 +0000",
		"GIT_COMMITTER_NAME": "Example", "GIT_COMMITTER_EMAIL": "example@example.com", "GIT_COMMITTER_DATE": "1764763200 +0000",
	}
}

// makeCaseRepository makes directory, holding the case's files already, a repository as given says: every file but
// those it stages committed, then those written and staged. variables seal git from the machine's configuration.
func makeCaseRepository(t *testing.T, directory string, given scriptedGit, staged map[string]string, variables map[string]string) {
	t.Helper()
	program, failure := exec.LookPath("git")
	if failure != nil {
		t.Skipf("a case holding a repository runs the machine's own git, and it has none: %v", failure)
	}
	git := func(arguments ...string) {
		t.Helper()
		command := exec.Command(program, arguments...)
		command.Dir = directory
		command.Env = []string{"PATH=" + os.Getenv("PATH")}
		for name, value := range variables {
			command.Env = append(command.Env, name+"="+value)
		}
		var standardError bytes.Buffer
		command.Stderr = &standardError
		if failure := command.Run(); failure != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(arguments, " "), failure, standardError.String())
		}
	}
	git("init", "--quiet", "--initial-branch=main")
	git("add", "--all")
	git("commit", "--quiet", "--allow-empty", "--message", "example")
	writeCaseFiles(t, directory, staged)
	if len(given.Staged) > 0 {
		git(append([]string{"add", "--"}, given.Staged...)...)
	}
}

// writeCaseFiles writes each file below directory by its path, making its directories.
func writeCaseFiles(t *testing.T, directory string, files map[string]string) {
	t.Helper()
	for path, content := range files {
		full := filepath.Join(directory, filepath.FromSlash(path))
		if failure := os.MkdirAll(filepath.Dir(full), 0o755); failure != nil {
			t.Fatal(failure)
		}
		if failure := os.WriteFile(full, []byte(content), 0o644); failure != nil {
			t.Fatal(failure)
		}
	}
}

// scriptedProject is a case's project.
type scriptedProject struct {
	Name       string                       `json:"name"`
	Toolchains map[string]string            `json:"toolchains"`
	Inputs     []string                     `json:"inputs"`
	Metrics    []report.DeclaredMetric      `json:"metrics"`
	Events     map[string]map[string]string `json:"events"`
	Commands   map[string]scriptedCommand   `json:"commands"`
	Generators []scriptedGenerator          `json:"generators"`
	Caches     []string                     `json:"caches"`
	Secrets    []string                     `json:"secrets"`
	Gates      []steward.Tier               `json:"gates"`
	LinesMost  uint64                       `json:"linesMost"`
}

// scriptedGenerator is one of a case's generators, or a group of them when it holds generators: what it answers, the
// files it makes by path to content and the files it no longer makes, or, when fails is given, its failure's words.
type scriptedGenerator struct {
	Name        string              `json:"name"`
	Description string              `json:"description"`
	Reads       []string            `json:"reads"`
	Generators  []scriptedGenerator `json:"generators"`
	Files       map[string]string   `json:"files"`
	Retired     []string            `json:"retired"`
	Fails       string              `json:"fails"`
}

// buildGenerators builds the Generators a case's script declares.
func buildGenerators(scripted []scriptedGenerator) []steward.Generator {
	var generators []steward.Generator
	for _, each := range scripted {
		generator := steward.Generator{Name: each.Name, Description: each.Description, Reads: each.Reads}
		if each.Generators != nil {
			generator.Generators = buildGenerators(each.Generators)
			if generator.Generators == nil {
				generator.Generators = []steward.Generator{}
			}
			generators = append(generators, generator)
			continue
		}
		generator.Generate = func(*steward.Context) (steward.Generated, error) {
			if each.Fails != "" {
				return steward.Generated{}, &steward.GeneratorFailure{Message: each.Fails}
			}
			made := steward.Generated{Files: map[string][]byte{}, Retired: each.Retired}
			for path, content := range each.Files {
				made.Files[path] = []byte(content)
			}
			return made, nil
		}
		generators = append(generators, generator)
	}
	return generators
}

type scriptedCommand struct {
	Steps                []scriptedStep `json:"steps"`
	Flags                []steward.Flag `json:"flags"`
	DeadlineMilliseconds int            `json:"deadlineMilliseconds"`
}

type scriptedStep struct {
	Name        string                       `json:"name"`
	Phase       report.Phase                 `json:"phase"`
	Description string                       `json:"description"`
	Tier        steward.Tier                 `json:"tier"`
	Does        []map[string]json.RawMessage `json:"does"`
}

// commandExpected is what a case's expected.json holds. Report and Files are kept as JSON values, compared after
// masking; Files is nil when the case doesn't compare the working directory.
type commandExpected struct {
	Exit                   int             `json:"exit"`
	Report                 json.RawMessage `json:"report"`
	Files                  map[string]any  `json:"files"`
	FramesOnStandardOutput bool            `json:"framesOnStandardOutput"`
}

// commandCaseAgrees runs one case and reports whether the run left what the case expects, saying each difference.
func commandCaseAgrees(t *testing.T, caseDirectory string) bool {
	t.Helper()
	var given commandCaseFile
	if failure := decodeStrictly(filepath.Join(caseDirectory, "case.json"), &given); failure != nil {
		t.Errorf("reading case.json: %v", failure)
		return false
	}
	var expected commandExpected
	if failure := decodeStrictly(filepath.Join(caseDirectory, "expected.json"), &expected); failure != nil {
		t.Errorf("reading expected.json: %v", failure)
		return false
	}
	variables := given.Variables
	if variables == nil {
		variables = map[string]string{}
	}
	project, failure := buildProject(given.Project, variables)
	if failure != nil {
		t.Errorf("building the project: %v", failure)
		return false
	}

	workingDirectory := t.TempDir()
	var tools steward.ToolRunner
	if given.Git == nil {
		writeCaseFiles(t, workingDirectory, given.Files)
	} else {
		committed, staged := maps.Clone(given.Files), map[string]string{}
		for _, path := range given.Git.Staged {
			content, held := given.Files[path]
			if !held {
				t.Errorf("the case stages %s, which isn't among its files", path)
				return false
			}
			staged[path] = content
			delete(committed, path)
		}
		writeCaseFiles(t, workingDirectory, committed)
		maps.Copy(variables, sealedGitVariables(t.TempDir()))
		makeCaseRepository(t, workingDirectory, *given.Git, staged, variables)
		tools = steward.FromProcess().Tools
	}
	standardOutput, standardError := &lockedBuffer{}, &lockedBuffer{}
	exit := steward.Run(project, given.Arguments, steward.Environment{
		StandardOutput:           standardOutput,
		StandardError:            standardError,
		Variables:                variables,
		WorkingDirectory:         workingDirectory,
		StandardOutputIsTerminal: given.Terminal,
		Now:                      fakeClock(),
		Pool:                     testPool(t, nil),
		Tools:                    tools,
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
	actualReport, failure := readRunReport(given.Arguments, workingDirectory, output, exit)
	if failure != nil {
		differs("reading the run's report: %v", failure)
	} else if wantReport, gotReport := masked(decodeValue(t, expected.Report)), masked(actualReport); !matches(wantReport, gotReport) {
		differs("report differs\n got: %s\nwant: %s", encodeForMessage(gotReport), encodeForMessage(wantReport))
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

// decodeStrictly reads a JSON file into value, refusing a field value doesn't name, so a misspelled case fails
// rather than reading as absent.
func decodeStrictly(path string, value any) error {
	text, failure := os.ReadFile(path)
	if failure != nil {
		return failure
	}
	decoder := json.NewDecoder(bytes.NewReader(text))
	decoder.DisallowUnknownFields()
	return decoder.Decode(value)
}

// commandsByWord maps each command a person types to where the project holds it.
var commandsByWord = map[string]func(*steward.Project) **steward.Command{
	"verify":  func(project *steward.Project) **steward.Command { return &project.Verify },
	"measure": func(project *steward.Project) **steward.Command { return &project.Measure },
	"release": func(project *steward.Project) **steward.Command { return &project.Release },
}

// buildProject builds the Project a case's script declares, each step doing its actions in order. variables are
// the ones the steward is handed, which a SetVariable action sets as a step setting a process variable would.
func buildProject(script scriptedProject, variables map[string]string) (steward.Project, error) {
	project := steward.Project{
		Name:       script.Name,
		Toolchains: script.Toolchains,
		Inputs:     script.Inputs,
		Metrics:    script.Metrics,
		Generators: buildGenerators(script.Generators),
		Caches:     script.Caches,
		Secrets:    script.Secrets,
		Gates:      script.Gates,
		LinesMost:  script.LinesMost,
	}
	// A declaration's events are kept in order, so the script's map is read in its names' order.
	for _, name := range slices.Sorted(maps.Keys(script.Events)) {
		declared := report.DeclaredEvent{Name: name}
		for _, fieldName := range slices.Sorted(maps.Keys(script.Events[name])) {
			declared.Fields = append(declared.Fields, report.DeclaredField{Name: fieldName, Type: report.FieldType(script.Events[name][fieldName])})
		}
		project.Events = append(project.Events, declared)
	}
	for word, scripted := range script.Commands {
		place, known := commandsByWord[word]
		if !known && word != testStepsWord {
			return steward.Project{}, fmt.Errorf("the script holds %q, which is no command a project holds", word)
		}
		command := &steward.Command{Flags: scripted.Flags, Deadline: time.Duration(scripted.DeadlineMilliseconds) * time.Millisecond}
		for _, scriptedStep := range scripted.Steps {
			actions, failure := buildActions(scriptedStep.Does, variables)
			if failure != nil {
				return steward.Project{}, fmt.Errorf("%s step %s: %w", word, scriptedStep.Name, failure)
			}
			command.Steps = append(command.Steps, steward.Step{Name: scriptedStep.Name, Phase: scriptedStep.Phase, Description: scriptedStep.Description, Tier: scriptedStep.Tier, Run: func(stepContext *steward.Context) error {
				for _, action := range actions {
					if failure := action(stepContext); failure != nil {
						return failure
					}
				}
				return nil
			}})
		}
		// Test holds verify's tiered steps and the project's own, which take verify's flags and deadline, so a script's
		// test names steps alone.
		if word == testStepsWord {
			if len(scripted.Flags) > 0 || scripted.DeadlineMilliseconds != 0 {
				return steward.Project{}, errors.New("the script's test names flags or a deadline, and test takes verify's")
			}
			project.TestSteps = command.Steps
			continue
		}
		*place(&project) = command
	}
	return project, nil
}

// testStepsWord is the word under which a script names the project's TestSteps, the steps only test runs.
const testStepsWord = "test"

// stepAction is one action a scripted step does, answering an error that ends the step with it.
type stepAction func(*steward.Context) error

// buildActions reads each action of a step, an object of one key naming it, into what it does.
func buildActions(does []map[string]json.RawMessage, variables map[string]string) ([]stepAction, error) {
	actions := make([]stepAction, 0, len(does))
	for index, scripted := range does {
		if len(scripted) != 1 {
			return nil, fmt.Errorf("action %d names %d actions, and an action is an object of one key", index+1, len(scripted))
		}
		for name, fields := range scripted {
			action, failure := buildAction(name, fields, variables)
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
// SetVariable sets.
func buildAction(name string, fields json.RawMessage, variables map[string]string) (stepAction, error) {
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
			if replay := stepContext.Replay(); replay != given.Value {
				return fmt.Errorf("the step was handed the replay %s, and expected %s", replay, given.Value)
			}
			return nil
		}, decodeFields(fields, &given)
	case "ExpectBase":
		var given struct {
			Value *string `json:"value"`
		}
		return func(stepContext *steward.Context) error {
			handed := stepContext.BaseCommit()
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
			return stepContext.Failure(report.Failure{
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
			Outcome report.StepOutcome `json:"outcome"`
			Seconds float64            `json:"seconds"`
			Why     *string            `json:"why"`
			Shard   *report.Shard      `json:"shard"`
			Slowest *report.Slowest    `json:"slowest"`
		}
		return func(stepContext *steward.Context) error {
			return stepContext.Unit(report.UnitEnded{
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
			File    *string `json:"file"`
			Line    *uint64 `json:"line"`
			Column  *uint64 `json:"column"`
			Rule    string  `json:"rule"`
			Message string  `json:"message"`
		}
		return func(stepContext *steward.Context) error {
			return stepContext.Finding(report.Finding{File: given.File, Line: given.Line, Column: given.Column, Rule: given.Rule, Message: given.Message})
		}, decodeFields(fields, &given)
	case "Metric":
		var given struct {
			Name     string             `json:"name"`
			Value    *float64           `json:"value"`
			Unit     string             `json:"unit"`
			Better   report.Better      `json:"better"`
			Measured report.Measurement `json:"measured"`
		}
		return func(stepContext *steward.Context) error {
			return stepContext.Metric(report.Metric{Name: given.Name, Value: given.Value, Unit: given.Unit, Better: given.Better, Measured: given.Measured})
		}, decodeFields(fields, &given)
	case "Event":
		var given struct {
			Name   string         `json:"name"`
			Fields map[string]any `json:"fields"`
		}
		if failure := decodeFields(fields, &given); failure != nil {
			return nil, failure
		}
		event := report.Event{Name: given.Name, Fields: []report.EventField{}}
		for _, fieldName := range slices.Sorted(maps.Keys(given.Fields)) {
			var value report.EventValue
			switch typed := given.Fields[fieldName].(type) {
			case string:
				value = report.EventString(typed)
			case float64:
				value = report.EventNumber(typed)
			case bool:
				value = report.EventBoolean(typed)
			default:
				return nil, fmt.Errorf("the field %s holds %v, and an event's field is a string, a number or a boolean", fieldName, typed)
			}
			event.Fields = append(event.Fields, report.EventField{Name: fieldName, Value: value})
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
			return stepContext.Artifact(report.Artifact{Name: given.Name, Bytes: given.Bytes, Sha256: given.Sha256, Where: given.Where})
		}, decodeFields(fields, &given)
	case "Baseline":
		var given struct {
			Value json.RawMessage `json:"value"`
		}
		return func(stepContext *steward.Context) error { return stepContext.Baseline(given.Value) }, decodeFields(fields, &given)
	case "Integration":
		var given struct {
			Tree    string `json:"tree"`
			Message string `json:"message"`
		}
		return func(stepContext *steward.Context) error { return stepContext.Integration(given.Tree, given.Message) }, decodeFields(fields, &given)
	case "ExpectBaseline":
		var given struct {
			Value json.RawMessage `json:"value"`
		}
		return func(stepContext *steward.Context) error {
			baseline := stepContext.PreviousBaseline()
			if len(given.Value) == 0 || string(given.Value) == "null" {
				if baseline != nil {
					return fmt.Errorf("the step was handed the baseline %s, and expected none", baseline)
				}
				return nil
			}
			var handed, wanted any
			if baseline == nil || json.Unmarshal(baseline, &handed) != nil ||
				json.Unmarshal(given.Value, &wanted) != nil || !reflect.DeepEqual(handed, wanted) {
				return fmt.Errorf("the step was handed the baseline %s, and expected %s", baseline, given.Value)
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

// readRunReport reads the report the run wrote, as the reader's answer in expected.json's shape: from the file
// --report names, or framed on standard output, handed the run's exit. It answers nil when the run wrote none.
func readRunReport(arguments []string, workingDirectory string, output string, exit int) (any, error) {
	var result report.Result
	var failure error
	if path, toFile := reportFile(arguments); toFile {
		text, readFailure := os.ReadFile(filepath.Join(workingDirectory, filepath.FromSlash(path)))
		if errors.Is(readFailure, fs.ErrNotExist) {
			return nil, nil
		}
		if readFailure != nil {
			return nil, readFailure
		}
		result, failure = report.ReadFile(bytes.NewReader(text), report.ReadOptions{Exit: &exit})
	} else {
		if !hasFrames(output) {
			return nil, nil
		}
		result, failure = report.ReadLog(strings.NewReader(output), report.ReadOptions{Exit: &exit})
	}
	if failure != nil {
		return nil, failure
	}
	return answerAsValue(result)
}

// reportFile is the file --report names, when it names one rather than the log.
func reportFile(arguments []string) (string, bool) {
	for index, argument := range arguments {
		destination := ""
		switch {
		case argument == "--report" && index+1 < len(arguments):
			destination = arguments[index+1]
		case strings.HasPrefix(argument, "--report="):
			destination = strings.TrimPrefix(argument, "--report=")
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
		if strings.HasPrefix(line, "steward-report:") || strings.HasPrefix(line, "steward-report-end:") {
			return true
		}
	}
	return false
}

// answerAsValue gives a reader's result as a case's expected report holds it, as a JSON value.
func answerAsValue(result report.Result) (any, error) {
	answer := map[string]any{"answer": string(result.Answer)}
	if result.Answer == report.AnswerRefused {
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
