package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// commandsDirectory is where the command cases live, under the output directory.
const commandsDirectory = "commands"

// anyText in an expected answer matches any text that isn't empty. A case uses it only for wording the contract
// leaves to the implementation: an End's reason, a generated file's Finding message, a Failure the
// implementation writes in its own words, or the description of the steward's own FirstParent step.
const anyText = "<any>"

// commandCase is one fixture of the commands: a scripted project, the command line and environment a steward runs it
// with, and what the run must leave.
type commandCase struct {
	name        string
	description string
	project     scriptedProject
	// arguments follow the program's name.
	arguments []string
	// variables are the whole environment the steward sees.
	variables map[string]string
	// terminal says whether standard output is a terminal.
	terminal bool
	// files are laid in a fresh working directory before the run, each relative path to its content.
	files    map[string]string
	expected commandExpected
}

// scriptedProject is a project declared as data, so every implementation builds the same one from case.json.
type scriptedProject struct {
	Name       string                       `json:"name"`
	Toolchains map[string]string            `json:"toolchains"`
	Inputs     []string                     `json:"inputs"`
	Metrics    []scriptedMetric             `json:"metrics"`
	Events     map[string]map[string]string `json:"events"`
	// Commands maps a command as a person types it (verify, measure, release, generate) to the project's own.
	Commands map[string]scriptedCommand `json:"commands"`
}

type scriptedMetric struct {
	Name   string `json:"name"`
	Unit   string `json:"unit"`
	Better string `json:"better"`
}

type scriptedCommand struct {
	Steps []scriptedStep `json:"steps"`
	Flags []scriptedFlag `json:"flags"`
	// DeadlineMilliseconds is the command's whole time; absent means none.
	DeadlineMilliseconds int `json:"deadlineMilliseconds,omitempty"`
}

type scriptedFlag struct {
	Name       string `json:"name"`
	TakesValue bool   `json:"takesValue"`
	Help       string `json:"help"`
}

// scriptedStep does its actions in order. The first action that answers an error ends the step with it.
type scriptedStep struct {
	Name  string `json:"name"`
	Phase string `json:"phase"`
	// Description says what the step does, for the declaration; absent when the step gives none.
	Description string   `json:"description,omitempty"`
	Does        []action `json:"does"`
}

// action is one thing a scripted step does: an object of one key, the action's name, holding its fields.
type action map[string]any

// commandCaseFile is what a command case's case.json holds.
type commandCaseFile struct {
	Description string            `json:"description"`
	Project     scriptedProject   `json:"project"`
	Arguments   []string          `json:"arguments"`
	Variables   map[string]string `json:"variables"`
	Terminal    bool              `json:"terminal"`
	Files       map[string]string `json:"files"`
}

// commandExpected is what expected.json holds: the exit, the reader's answer for the report the run wrote (nil when
// it wrote none), the working directory's files after the run, and whether any frame reached standard output.
// Files is written whenever it isn't nil, so an empty map says the directory is empty after the run; a case that
// lays files always states them.
type commandExpected struct {
	Exit                   int               `json:"exit"`
	Report                 *readAnswer       `json:"report"`
	Files                  map[string]string `json:"files,omitzero"`
	FramesOnStandardOutput bool              `json:"framesOnStandardOutput"`
}

// renderCommandCase is a command case's files, by name, as the generator writes them.
func renderCommandCase(testCase commandCase) (map[string][]byte, error) {
	if len(testCase.files) > 0 && testCase.expected.Files == nil {
		return nil, fmt.Errorf("the case lays files and doesn't say the files after the run")
	}
	caseFile := commandCaseFile{
		Description: testCase.description,
		Project:     testCase.project,
		Arguments:   testCase.arguments,
		Variables:   testCase.variables,
		Terminal:    testCase.terminal,
		Files:       testCase.files,
	}
	// Absent and empty read the same to a case, so every list and map is written, empty when it holds nothing.
	if caseFile.Arguments == nil {
		caseFile.Arguments = []string{}
	}
	if caseFile.Variables == nil {
		caseFile.Variables = map[string]string{}
	}
	if caseFile.Files == nil {
		caseFile.Files = map[string]string{}
	}
	caseJson, caseError := indentedJson(caseFile)
	if caseError != nil {
		return nil, caseError
	}
	expectedJson, expectedError := indentedJson(testCase.expected)
	if expectedError != nil {
		return nil, expectedError
	}
	return map[string][]byte{"case.json": caseJson, "expected.json": expectedJson}, nil
}

// The project every case builds on: named example, needing and declaring nothing until a case says so.

func exampleProject(commands map[string]scriptedCommand) scriptedProject {
	return scriptedProject{
		Name: "example", Toolchains: map[string]string{}, Inputs: []string{}, Metrics: []scriptedMetric{},
		Events: map[string]map[string]string{}, Commands: commands,
	}
}

func holding(word string, command scriptedCommand) scriptedProject {
	return exampleProject(map[string]scriptedCommand{word: command})
}

func commandOf(steps ...scriptedStep) scriptedCommand {
	return scriptedCommand{Steps: steps, Flags: []scriptedFlag{}}
}

func stepOf(name string, phase string, does ...action) scriptedStep {
	if does == nil {
		does = []action{}
	}
	return scriptedStep{Name: name, Phase: phase, Does: does}
}

// The actions, a closed set, each mapped by an implementation's harness onto what its steps are handed.

// passing does nothing; a step whose actions all finish passes.
func passing() action { return action{"Pass": map[string]any{}} }

// failing answers an error holding message.
func failing(message string) action { return action{"Fail": map[string]any{"message": message}} }

// failure writes a Failure with fields, its step filled in, and goes on.
func failure(fields map[string]any) action { return action{"Failure": fields} }

// panicking crashes the step's own code with message.
func panicking(message string) action { return action{"Panic": map[string]any{"message": message}} }

// refusing ends the command Refused, saying reason.
func refusing(reason string) action { return action{"Refuse": map[string]any{"reason": reason}} }

// notNow ends the command NotNow, saying reason.
func notNow(reason string) action { return action{"NotNow": map[string]any{"reason": reason}} }

// skipping ends the step Skipped, saying reason, and the command goes on to the next step.
func skipping(reason string) action { return action{"Skip": map[string]any{"reason": reason}} }

// waitingForDeadline waits until the command's deadline passes, then answers that it did.
func waitingForDeadline() action { return action{"WaitForDeadline": map[string]any{}} }

// replaying says the step's verdict was replayed from a kept one.
func replaying() action { return action{"Replay": map[string]any{}} }

func unit(fields map[string]any) action { return action{"Unit": fields} }

func count(name string, value int) action {
	return action{"Count": map[string]any{"name": name, "value": value}}
}

func finding(fields map[string]any) action { return action{"Finding": fields} }

func metric(fields map[string]any) action { return action{"Metric": fields} }

func event(name string, fields map[string]any) action {
	return action{"Event": map[string]any{"name": name, "fields": fields}}
}

func baseline(value string) action {
	return action{"Baseline": map[string]any{"value": json.RawMessage(value)}}
}

func landing(tree string, message string) action {
	return action{"Landing": map[string]any{"tree": tree, "message": message}}
}

func generated(path string, content string) action {
	return action{"Generated": map[string]any{"path": path, "content": content}}
}

// removingGenerated removes a generated file no generator makes any more, when it is there.
func removingGenerated(path string) action {
	return action{"RemoveGenerated": map[string]any{"path": path}}
}

// settingVariable sets name to value among the variables the steward sees, as a step that sets a process variable
// would, so a later step shows whether its inputs moved.
func settingVariable(name string, value string) action {
	return action{"SetVariable": map[string]any{"name": name, "value": value}}
}

// expectingReplay answers an error unless the step was handed value, Kept or None, as its replay.
func expectingReplay(value string) action {
	return action{"ExpectReplay": map[string]any{"value": value}}
}

// expectingBase answers an error unless the step was handed value as its base; null says it was handed none.
func expectingBase(value string) action {
	return action{"ExpectBase": map[string]any{"value": json.RawMessage(value)}}
}

// expectingBaseline answers an error unless the step was handed value as its baseline, compared as JSON values;
// null says it was handed none.
func expectingBaseline(value string) action {
	return action{"ExpectBaseline": map[string]any{"value": json.RawMessage(value)}}
}

// The objects expected reports are built from, each without its seconds, which a harness takes out of both
// sides before comparing.

// jsonText is text as a JSON string, with no HTML escaping, so the fixtures read as their texts do.
func jsonText(text string) string {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	// Encoding a string can't fail.
	_ = encoder.Encode(text)
	return strings.TrimSuffix(buffer.String(), "\n")
}

func beginOf(command string) string {
	return fmt.Sprintf(`{"type":"Begin","format":"StewardReport","version":1,"command":%s,"project":"example"}`, jsonText(command))
}

func startedOf(name string, phase string) string {
	return fmt.Sprintf(`{"type":"StepStarted","name":%s,"phase":%s}`, jsonText(name), jsonText(phase))
}

func endedOf(name string, phase string, outcome string) string {
	return fmt.Sprintf(`{"type":"StepEnded","name":%s,"phase":%s,"outcome":%s}`, jsonText(name), jsonText(phase), jsonText(outcome))
}

// skippedBecause is a step's end when it skipped itself, saying reason.
func skippedBecause(name string, phase string, reason string) string {
	return fmt.Sprintf(`{"type":"StepEnded","name":%s,"phase":%s,"outcome":"Skipped","reason":%s}`, jsonText(name), jsonText(phase), jsonText(reason))
}

func failureOf(step string, message string) string {
	return fmt.Sprintf(`{"type":"Failure","step":%s,"message":%s}`, jsonText(step), jsonText(message))
}

// endOf is the report's End. A run that judged nothing says why in words the contract leaves to the
// implementation.
func endOf(outcome string) string {
	switch outcome {
	case "Refused", "NotNow", "TimedOut":
		return fmt.Sprintf(`{"type":"End","outcome":%s,"reason":%s}`, jsonText(outcome), jsonText(anyText))
	}
	return fmt.Sprintf(`{"type":"End","outcome":%s}`, jsonText(outcome))
}

// reportOf is the reader's answer for a report that reads with no notes.
func reportOf(outcome string, objects ...string) *readAnswer {
	answer := read(outcome, objects)
	return &answer
}

// ranFramed is what a run whose report went framed onto standard output must leave.
func ranFramed(exit int, outcome string, objects ...string) commandExpected {
	return commandExpected{Exit: exit, Report: reportOf(outcome, objects...), FramesOnStandardOutput: true}
}

// refusedBeforeAnyStep is a run refused before any step: Begin and End, saying why.
func refusedBeforeAnyStep(command string) commandExpected {
	return ranFramed(2, "Refused", beginOf(command), endOf("Refused"))
}

// refusedWithoutAReport is a command line naming no command a steward has: no Begin can be written, so no report.
func refusedWithoutAReport() commandExpected {
	return commandExpected{Exit: 2, Report: nil, FramesOnStandardOutput: false}
}
