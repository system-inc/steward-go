package report

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The shape of every object, as Report.md's tables give it. A reader checks each field in its table's
// order, missing, then wrong type, then outside its set, then past its bound, and stops at the first that
// fails, so every implementation names the same one.

const (
	// TextBound is how many characters a text field holds when the contract gives it no bound of its own, an
	// install module's name and version among them.
	TextBound            = 400
	messageBound         = 4000
	whyBound             = 200
	linesBound           = 30
	eventFieldsBound     = 16
	declaredEventsBound  = 32
	baselineBound        = 65536
	maximumCount         = 9007199254740991
	stewardReportFormat  = "StewardReport"
	stewardReportVersion = 1
	// stepsAskedBound is how many steps a run of named steps may ask, as Begin's steps names them.
	stepsAskedBound = 256
	// InstallPathsBound and InstallModulesBound are how many paths and modules an install holds, so a steward deriving
	// one holds it to the bounds a reader does.
	InstallPathsBound   = 512
	InstallModulesBound = 8192
	// ProjectCommandsBound is how many of the project's own commands a declaration names, so a steward declaring them
	// holds them to the bound a reader does.
	ProjectCommandsBound = 64
	// installPathBytes and installPathParts bound an install path's grammar, the one a runner copies a path by.
	installPathBytes = 128
	installPathParts = 12
)

// objectCountBounds are how many objects of a type a report may hold.
var objectCountBounds = map[ObjectType]int{
	TypeFailure:   100,
	TypeFinding:   1000,
	TypeUnitEnded: 10000,
}

// ObjectCountBound is how many objects of objectType a report may hold, bounded false for a type it holds any number
// of, so a steward keeping what it writes within the bound holds the one a reader does.
func ObjectCountBound(objectType ObjectType) (bound int, bounded bool) {
	bound, bounded = objectCountBounds[objectType]
	return bound, bounded
}

type kindForm int

const (
	formText kindForm = iota
	formSeconds
	formFiniteNumber
	formCount
	formHex
	formEnumeration
	formTrueOnly
	formFormat
	formVersion
	formAnyJSON
	formEventFieldValue
	formArray
	formMap
	formShape
)

// kind is what a field may hold.
type kind struct {
	form kindForm
	// bound is a text's characters, an array's items or a map's members; zero means none.
	bound int
	// least is an array's fewest items; fewer is outside its set.
	least int
	// follows says whether an array's item at index may follow the items before it, checked right after that item
	// passes alone, so an array that must be sorted or hold nothing twice names the first item that breaks it.
	follows func(items []*jsonValue, index int) bool
	// minimum is a count's least value.
	minimum uint64
	// valid holds a text to its grammar, such as a relative path's.
	valid func(string) bool
	// length is a hex field's digits.
	length int
	// members is an enumeration's closed set.
	members []string
	// key is a map's key, and item an array's item or a map's value.
	key  *kind
	item *kind
	// fields are a shape's, in its table's order.
	fields []field
	// relation checks what lies between a shape's fields once each has passed alone.
	relation func(object *jsonValue, path string) *finding
}

type presence int

const (
	required presence = iota
	optional
	// dependent is a field whose presence another field's value decides; that field's after checks it.
	dependent
)

type field struct {
	name     string
	kind     *kind
	presence presence
	// after checks what depends on this field, right after it passes.
	after func(object *jsonValue, path string) *finding
}

// finding is the first reason a reader met, and where.
type finding struct {
	reason Reason
	// path is the field the reason is about, when named reports that it is about one.
	path  string
	named bool
	// line is the log's line for a reason about frames, and objectNumber the object's for a reason about
	// an object; zero names none.
	line         int
	objectNumber int
}

func fieldFinding(reason Reason, path string) *finding {
	return &finding{reason: reason, path: path, named: true}
}

func textKind(bound int) *kind {
	return &kind{form: formText, bound: bound}
}

func grammarKind(valid func(string) bool) *kind {
	return &kind{form: formText, bound: TextBound, valid: valid}
}

func enumerationKind(members ...string) *kind {
	return &kind{form: formEnumeration, members: members}
}

func arrayKind(item *kind, bound int) *kind {
	return &kind{form: formArray, item: item, bound: bound}
}

func mapKind(key *kind, item *kind, bound int) *kind {
	return &kind{form: formMap, key: key, item: item, bound: bound}
}

func shapeKind(fields ...field) *kind {
	return &kind{form: formShape, fields: fields}
}

var (
	eventNamePattern      = regexp.MustCompile(`^[A-Z][A-Za-z0-9]{0,63}$`)
	eventFieldNamePattern = regexp.MustCompile(`^[a-z][A-Za-z0-9]{0,63}$`)
	// installPathPartPattern is one part of an install path: 1 to 64 bytes of letters, digits, `.`, `_` and `-`.
	installPathPartPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	// projectCommandWordPattern is one word of a project's own command's name, the one word a person types for a
	// command or a group: small letters and digits, joined by single dashes, as a flag's name is spelled.
	projectCommandWordPattern = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)
	// standardCommandWords are the standard commands as a person types them, run among them though it judges nothing.
	// A project's own command never takes one's word first, so it can't stand where a runner expects a verdict or the
	// machine's pool.
	standardCommandWords = []string{"verify", "measure", "release", "generate", "describe", "explain", "run"}

	plainText        = textKind(TextBound)
	messageText      = textKind(messageBound)
	secondsKind      = &kind{form: formSeconds}
	countKind        = &kind{form: formCount}
	countFromOneKind = &kind{form: formCount, minimum: 1}
	commitKind       = &kind{form: formHex, length: 40}
	sha256Kind       = &kind{form: formHex, length: 64}
	lineKind         = grammarKind(isLine)
	relativePathKind = grammarKind(isRelativePath)
	artifactNameKind = grammarKind(isArtifactName)
	eventNameKind    = grammarKind(eventNamePattern.MatchString)
	eventFieldKind   = grammarKind(eventFieldNamePattern.MatchString)
	phaseKind        = enumerationKind("Prepare", "Preflight", "Build", "Check", "Test", "Measure", "Package", "Publish", "Deploy")
	stepOutcomeKind  = enumerationKind("Passed", "Failed", "Skipped", "Replayed")
	betterKind       = enumerationKind("Lower", "Higher")
	textToText       = mapKind(plainText, plainText, 0)
	installPathKind  = grammarKind(IsInstallPath)
	// runReasonKind is Begin's runReason, the run reasons in the order Commands.md lists them.
	runReasonKind = enumerationKind("Integrate", "Preview", "Warm", "ReleaseCandidate", "Integrated", "Local")
	// projectCommandNameKind is a declared project command's name: its full words as a person types them after
	// steward, joined by single spaces, the first never a standard command's word.
	projectCommandNameKind = grammarKind(isProjectCommandName)

	// projectCommandsKind is a declaration's own commands of the project: at least one, since a project holding none
	// names none, and no name twice.
	projectCommandsKind = &kind{
		form: formArray,
		item: shapeKind(
			field{name: "name", kind: projectCommandNameKind},
			field{name: "description", kind: plainText},
		),
		bound: ProjectCommandsBound,
		least: 1,
		follows: func(items []*jsonValue, index int) bool {
			return !slices.ContainsFunc(items[:index], func(earlier *jsonValue) bool {
				return earlier.member("name").text == items[index].member("name").text
			})
		},
	}

	// integrationKind is an Integration's fields, and a Landing's, the older type the reader still accepts from a
	// steward older than the standard.
	integrationKind = shapeKind(
		field{name: "tree", kind: commitKind},
		field{name: "message", kind: messageText},
		// Present only when a Measure step skipped, so an empty list is outside its set.
		field{name: "measureSkipped", presence: optional, kind: &kind{
			form: formArray,
			item: shapeKind(
				field{name: "step", kind: plainText},
				field{name: "reason", kind: lineKind},
			),
			least: 1,
		}},
	)

	// stepsAskedKind is Begin's steps: the steps a run of named steps was asked, at least one and none twice.
	stepsAskedKind = &kind{
		form:  formArray,
		item:  plainText,
		bound: stepsAskedBound,
		least: 1,
		follows: func(items []*jsonValue, index int) bool {
			return !slices.ContainsFunc(items[:index], func(earlier *jsonValue) bool { return earlier.text == items[index].text })
		},
	}

	// installPathsKind is an install's paths, each greater by code points than the one before it, so they are sorted
	// with none repeated. Go compares strings byte by byte, which for UTF-8 is code point order.
	installPathsKind = &kind{
		form:  formArray,
		item:  installPathKind,
		bound: InstallPathsBound,
		follows: func(items []*jsonValue, index int) bool {
			return index == 0 || items[index-1].text < items[index].text
		},
	}

	// installModulesKind is an install's modules, each greater than the one before it by system, then name, then
	// version, so they are sorted with none repeated.
	installModulesKind = &kind{
		form: formArray,
		item: shapeKind(
			field{name: "system", kind: enumerationKind("Go", "Npm", "Git"), after: moduleNameAndVersionAsSystem},
			field{name: "name", kind: plainText, presence: dependent},
			field{name: "version", kind: plainText, presence: dependent},
		),
		bound: InstallModulesBound,
		follows: func(items []*jsonValue, index int) bool {
			return index == 0 || compareModules(items[index-1], items[index]) < 0
		},
	}
)

// objectShapes are every type's fields, in its table's order.
var objectShapes = map[ObjectType]*kind{
	TypeBegin: shapeKind(
		field{name: "format", kind: &kind{form: formFormat}},
		field{name: "version", kind: &kind{form: formVersion}},
		field{name: "command", kind: enumerationKind("Verify", "Measure", "Release", "Generate", "Describe", "Explain")},
		field{name: "project", kind: plainText},
		field{name: "commit", kind: commitKind, presence: optional},
		field{name: "base", kind: commitKind, presence: optional},
		// builtFrom and event are older fields the standard holds neither of, which the reader still accepts from a
		// steward older than the standard. steward-go's own writer writes neither.
		field{name: "builtFrom", kind: commitKind, presence: optional},
		field{name: "steps", kind: stepsAskedKind, presence: optional},
		field{name: "runReason", kind: runReasonKind, presence: optional},
		field{
			name:     "event",
			kind:     enumerationKind("Land", "Proof", "Fill", "Cut", "Push", "Ask"),
			presence: optional,
			after:    eventBesideRunReason,
		},
	),
	TypeMachine: shapeKind(
		field{name: "model", kind: plainText, presence: optional},
		field{name: "chip", kind: plainText, presence: optional},
		field{name: "cores", kind: countKind, presence: optional},
		field{name: "memoryBytes", kind: countKind, presence: optional},
		field{name: "os", kind: plainText, presence: optional},
		field{name: "osVersion", kind: plainText, presence: optional},
		field{name: "load", kind: secondsKind, presence: optional},
		field{name: "toolchains", kind: textToText, presence: optional},
	),
	TypeStepStarted: shapeKind(
		field{name: "name", kind: plainText},
		field{name: "phase", kind: phaseKind},
	),
	// StepEnded in a report whose Begin names a run reason other than Preview or Local, where no step says its scope.
	// checkObjectShape takes stepEndedScopedShape in its place in any other.
	TypeStepEnded: stepEndedShape(false),
	TypeUnitEnded: shapeKind(
		field{name: "step", kind: plainText},
		field{name: "name", kind: plainText},
		field{name: "outcome", kind: stepOutcomeKind},
		field{name: "seconds", kind: secondsKind},
		field{name: "why", kind: textKind(whyBound), presence: optional},
		field{name: "shard", presence: optional, kind: &kind{
			form: formShape,
			fields: []field{
				{name: "index", kind: countFromOneKind},
				{name: "of", kind: countFromOneKind},
			},
			relation: shardIndexWithinItsCount,
		}},
		field{name: "slowest", presence: optional, kind: shapeKind(
			field{name: "name", kind: plainText},
			field{name: "seconds", kind: secondsKind},
		)},
	),
	TypeCount: shapeKind(
		field{name: "name", kind: plainText},
		field{name: "value", kind: countKind},
		field{name: "step", kind: plainText, presence: optional},
	),
	TypeMetric: shapeKind(
		field{name: "name", kind: plainText},
		field{name: "value", kind: &kind{form: formFiniteNumber}, presence: dependent},
		field{name: "unit", kind: plainText},
		field{name: "better", kind: betterKind},
		field{name: "measured", kind: enumerationKind("Measured", "Unchanged", "NotQuiet"), after: metricValueAsMeasured},
	),
	TypeFinding: shapeKind(
		field{name: "step", kind: plainText},
		field{name: "file", kind: relativePathKind, presence: optional, after: findingPlaceAsFile},
		field{name: "line", kind: countFromOneKind, presence: dependent},
		field{name: "column", kind: countFromOneKind, presence: dependent},
		field{name: "rule", kind: plainText},
		field{name: "message", kind: messageText},
		field{name: "lines", kind: arrayKind(plainText, linesBound), presence: optional},
	),
	TypeFailure: shapeKind(
		field{name: "step", kind: plainText},
		field{name: "where", kind: plainText, presence: optional},
		field{name: "test", kind: plainText, presence: optional},
		field{name: "file", kind: relativePathKind, presence: optional},
		field{name: "line", kind: countFromOneKind, presence: optional},
		field{name: "message", kind: messageText},
		field{name: "lines", kind: arrayKind(plainText, linesBound), presence: optional},
		field{name: "rerun", kind: plainText, presence: optional},
	),
	TypeArtifact: shapeKind(
		field{name: "step", kind: plainText},
		field{name: "name", kind: artifactNameKind},
		field{name: "bytes", kind: countKind},
		field{name: "sha256", kind: sha256Kind},
		field{name: "where", kind: plainText, presence: optional},
	),
	// Baseline's bound is on the whole object's text, so checkObjectShape holds it, right after `value`.
	TypeBaseline: shapeKind(
		field{name: "value", kind: &kind{form: formAnyJSON}},
	),
	TypeEvent: shapeKind(
		field{name: "name", kind: eventNameKind},
		field{name: "fields", kind: mapKind(eventFieldKind, &kind{form: formEventFieldValue}, eventFieldsBound)},
	),
	TypeDeclaration: shapeKind(
		field{name: "commands", kind: mapKind(
			enumerationKind("Verify", "Measure", "Release", "Generate"),
			shapeKind(field{name: "steps", kind: arrayKind(shapeKind(
				field{name: "name", kind: plainText},
				field{name: "phase", kind: phaseKind},
				field{name: "description", kind: plainText, presence: optional},
			), 0)}),
			0,
		)},
		field{name: "projectCommands", kind: projectCommandsKind, presence: optional},
		field{name: "toolchains", kind: textToText},
		field{name: "inputs", kind: arrayKind(plainText, 0)},
		field{name: "metrics", kind: arrayKind(shapeKind(
			field{name: "name", kind: plainText},
			field{name: "unit", kind: plainText},
			field{name: "better", kind: betterKind},
		), 0)},
		field{name: "events", kind: mapKind(
			eventNameKind,
			mapKind(eventFieldKind, enumerationKind("String", "Number", "Boolean"), eventFieldsBound),
			declaredEventsBound,
		)},
		// The older field the reader still accepts from a steward older than the standard. steward-go's own writer
		// writes none.
		field{name: "builtFrom", kind: enumerationKind("Base"), presence: optional},
		field{name: "install", presence: optional, kind: shapeKind(
			field{name: "paths", kind: installPathsKind},
			field{name: "modules", kind: installModulesKind},
		)},
	),
	TypeIntegration: integrationKind,
	TypeLanding:     integrationKind,
	TypeEnd: shapeKind(
		field{name: "outcome", kind: enumerationKind("Passed", "Failed", "Refused", "NotNow", "TimedOut"), after: endReasonAsOutcome},
		field{name: "seconds", kind: secondsKind},
		field{name: "reason", kind: messageText, presence: dependent},
	),
}

// stepEndedShape is StepEnded's fields, in its table's order, with its scope allowed or not by the run reason Begin
// names.
func stepEndedShape(scopeAllowed bool) *kind {
	return shapeKind(
		field{name: "name", kind: plainText},
		field{name: "phase", kind: phaseKind},
		field{name: "outcome", kind: stepOutcomeKind, after: stepReasonAndScopeAsOutcome(scopeAllowed)},
		field{name: "seconds", kind: secondsKind},
		field{name: "parts", presence: optional, kind: arrayKind(shapeKind(
			field{name: "name", kind: plainText},
			field{name: "seconds", kind: secondsKind},
			field{name: "beside", kind: &kind{form: formTrueOnly}, presence: optional},
		), 0)},
		field{name: "reason", kind: lineKind, presence: dependent},
		field{name: "scope", kind: lineKind, presence: dependent},
	)
}

// stepEndedScopedShape is StepEnded's shape in a report whose Begin names Preview or Local, or no run reason, where a
// step may say its scope.
var stepEndedScopedShape = stepEndedShape(true)

// scopedRunReasons are the run reasons whose steps may say their scope: Preview, Local, and none, which means Local.
var scopedRunReasons = []string{string(RunReasonPreview), string(RunReasonLocal), ""}

// checkObjectShape checks one object's type and fields, answering the first reason it meets. runReason is the run
// reason the report's Begin names, empty when it names none, which means Local, or no Begin has been read, since a
// StepEnded may say its scope only in a Preview or a Local run.
func checkObjectShape(object *jsonValue, textLength int, runReason string) (ObjectType, *finding) {
	typeValue := object.member("type")
	if typeValue == nil || typeValue.kind != jsonString {
		return "", fieldFinding(ReasonTypeUnknown, "type")
	}
	objectType := ObjectType(typeValue.text)
	shape, known := objectShapes[objectType]
	if !known {
		return "", fieldFinding(ReasonTypeUnknown, "type")
	}
	if objectType == TypeStepEnded && slices.Contains(scopedRunReasons, runReason) {
		shape = stepEndedScopedShape
	}
	if objectType == TypeBaseline && object.member("value") != nil && textLength > baselineBound {
		// Value is Baseline's only field and holds any JSON, so its bound is the first thing that can fail.
		return objectType, fieldFinding(ReasonFieldPastBound, "value")
	}
	return objectType, checkShape(shape, object, "", true)
}

// checkShape checks an object's listed fields in their table's order, then what lies between them, then
// every field it doesn't list in the order the object's text holds them.
func checkShape(shape *kind, object *jsonValue, path string, topLevel bool) *finding {
	for _, listed := range shape.fields {
		if listed.presence == dependent {
			continue
		}
		fieldPath := joinPath(path, listed.name)
		value := object.member(listed.name)
		if value == nil {
			if listed.presence == required {
				return fieldFinding(ReasonFieldMissing, fieldPath)
			}
		} else if failed := checkValue(listed.kind, value, fieldPath); failed != nil {
			return failed
		}
		if listed.after != nil {
			if failed := listed.after(object, path); failed != nil {
				return failed
			}
		}
	}
	if shape.relation != nil {
		if failed := shape.relation(object, path); failed != nil {
			return failed
		}
	}
	for _, member := range object.members {
		if topLevel && member.key == "type" {
			continue
		}
		if !shapeLists(shape, member.key) {
			return fieldFinding(ReasonFieldUnknown, joinPath(path, member.key))
		}
	}
	return nil
}

func shapeLists(shape *kind, name string) bool {
	for _, listed := range shape.fields {
		if listed.name == name {
			return true
		}
	}
	return false
}

// checkValue checks one value against its kind. A container's own type and bound come before the values
// it holds, and those are checked the same way in the order it holds them.
func checkValue(expected *kind, value *jsonValue, path string) *finding {
	switch expected.form {
	case formText:
		if value.kind != jsonString {
			return fieldFinding(ReasonFieldWrongType, path)
		}
		if expected.valid != nil && !expected.valid(value.text) {
			return fieldFinding(ReasonValueNotInSet, path)
		}
		if utf8.RuneCountInString(value.text) > expected.bound {
			return fieldFinding(ReasonFieldPastBound, path)
		}
	case formSeconds:
		if value.kind != jsonNumber {
			return fieldFinding(ReasonFieldWrongType, path)
		}
		if !value.isFinite() || value.float() < 0 {
			return fieldFinding(ReasonValueNotInSet, path)
		}
	case formFiniteNumber:
		if value.kind != jsonNumber {
			return fieldFinding(ReasonFieldWrongType, path)
		}
		if !value.isFinite() {
			return fieldFinding(ReasonValueNotInSet, path)
		}
	case formCount:
		if value.kind != jsonNumber || !value.isIntegerLiteral() {
			return fieldFinding(ReasonFieldWrongType, path)
		}
		if _, inRange := countValue(value, expected.minimum); !inRange {
			return fieldFinding(ReasonValueNotInSet, path)
		}
	case formHex:
		if value.kind != jsonString {
			return fieldFinding(ReasonFieldWrongType, path)
		}
		if !isLowercaseHex(value.text, expected.length) {
			return fieldFinding(ReasonValueNotInSet, path)
		}
	case formEnumeration:
		if value.kind != jsonString {
			return fieldFinding(ReasonFieldWrongType, path)
		}
		if !slices.Contains(expected.members, value.text) {
			return fieldFinding(ReasonValueNotInSet, path)
		}
	case formTrueOnly:
		if value.kind != jsonBoolean {
			return fieldFinding(ReasonFieldWrongType, path)
		}
		if !value.boolean {
			return fieldFinding(ReasonValueNotInSet, path)
		}
	case formFormat:
		if value.kind != jsonString {
			return fieldFinding(ReasonFieldWrongType, path)
		}
		if value.text != stewardReportFormat {
			return fieldFinding(ReasonVersionUnknown, path)
		}
	case formVersion:
		if value.kind != jsonNumber || !value.isIntegerLiteral() {
			return fieldFinding(ReasonFieldWrongType, path)
		}
		if value.text != strconv.Itoa(stewardReportVersion) {
			return fieldFinding(ReasonVersionUnknown, path)
		}
	case formAnyJSON:
	case formEventFieldValue:
		switch value.kind {
		case jsonString:
			if utf8.RuneCountInString(value.text) > TextBound {
				return fieldFinding(ReasonFieldPastBound, path)
			}
		case jsonNumber:
			if !value.isFinite() {
				return fieldFinding(ReasonValueNotInSet, path)
			}
		case jsonBoolean:
		default:
			return fieldFinding(ReasonFieldWrongType, path)
		}
	case formArray:
		if value.kind != jsonArray {
			return fieldFinding(ReasonFieldWrongType, path)
		}
		if len(value.items) < expected.least {
			return fieldFinding(ReasonValueNotInSet, path)
		}
		if expected.bound > 0 && len(value.items) > expected.bound {
			return fieldFinding(ReasonFieldPastBound, path)
		}
		for index, item := range value.items {
			itemPath := joinPath(path, strconv.Itoa(index))
			if failed := checkValue(expected.item, item, itemPath); failed != nil {
				return failed
			}
			if expected.follows != nil && !expected.follows(value.items, index) {
				return fieldFinding(ReasonValueNotInSet, itemPath)
			}
		}
	case formMap:
		if value.kind != jsonObject {
			return fieldFinding(ReasonFieldWrongType, path)
		}
		if expected.bound > 0 && len(value.members) > expected.bound {
			return fieldFinding(ReasonFieldPastBound, path)
		}
		for _, member := range value.members {
			memberPath := joinPath(path, member.key)
			// A key is text, checked as its key kind at its own path, before the value under it.
			if failed := checkValue(expected.key, &jsonValue{kind: jsonString, text: member.key}, memberPath); failed != nil {
				return failed
			}
			if failed := checkValue(expected.item, member.value, memberPath); failed != nil {
				return failed
			}
		}
	case formShape:
		if value.kind != jsonObject {
			return fieldFinding(ReasonFieldWrongType, path)
		}
		return checkShape(expected, value, path, false)
	}
	return nil
}

// countValue reads a count written as digits alone, answering false for a minus sign, a value under
// minimum, or one past the largest count a 64-bit float holds exactly.
func countValue(value *jsonValue, minimum uint64) (uint64, bool) {
	if strings.HasPrefix(value.text, "-") {
		return 0, false
	}
	number, failure := strconv.ParseUint(value.text, 10, 64)
	if failure != nil || number < minimum || number > maximumCount {
		return 0, false
	}
	return number, true
}

// shardIndexWithinItsCount holds a shard's index to at most its count, once both have passed alone.
func shardIndexWithinItsCount(object *jsonValue, path string) *finding {
	index, _ := countValue(object.member("index"), 1)
	of, _ := countValue(object.member("of"), 1)
	if index > of {
		return fieldFinding(ReasonValueNotInSet, joinPath(path, "index"))
	}
	return nil
}

// metricValueAsMeasured checks a metric's value right after `measured`, which decides whether it is there.
func metricValueAsMeasured(object *jsonValue, path string) *finding {
	valuePath := joinPath(path, "value")
	value := object.member("value")
	if object.member("measured").text != string(MeasurementMeasured) {
		if value != nil {
			return fieldFinding(ReasonFieldUnknown, valuePath)
		}
		return nil
	}
	if value == nil {
		return fieldFinding(ReasonFieldMissing, valuePath)
	}
	return checkValue(&kind{form: formFiniteNumber}, value, valuePath)
}

// findingPlaceAsFile checks a Finding's line and then its column right after `file`, since a line is there only with
// a file and a column only with a line: a finding about no file, such as a measurement that failed, names no place.
func findingPlaceAsFile(object *jsonValue, path string) *finding {
	for _, place := range []struct{ name, dependsOn string }{{"line", "file"}, {"column", "line"}} {
		placePath := joinPath(path, place.name)
		value := object.member(place.name)
		if value == nil {
			continue
		}
		if object.member(place.dependsOn) == nil {
			return fieldFinding(ReasonFieldUnknown, placePath)
		}
		if failed := checkValue(countFromOneKind, value, placePath); failed != nil {
			return failed
		}
	}
	return nil
}

// endReasonAsOutcome checks an End's reason right after `outcome`, which decides whether it is there: a run that
// judged nothing (Refused, NotNow, TimedOut) says why, and one that judged has its Failures instead.
func endReasonAsOutcome(object *jsonValue, path string) *finding {
	reasonPath := joinPath(path, "reason")
	reason := object.member("reason")
	switch Outcome(object.member("outcome").text) {
	case OutcomeRefused, OutcomeNotNow, OutcomeTimedOut:
		if reason == nil {
			return fieldFinding(ReasonFieldMissing, reasonPath)
		}
		return checkValue(messageText, reason, reasonPath)
	}
	if reason != nil {
		return fieldFinding(ReasonFieldUnknown, reasonPath)
	}
	return nil
}

// stepReasonAsOutcome checks a StepEnded's reason right after `outcome`, which decides whether it may be there: only a
// Skipped step says why it didn't run, and saying so is optional.
func stepReasonAsOutcome(object *jsonValue, path string) *finding {
	reasonPath := joinPath(path, "reason")
	reason := object.member("reason")
	if reason == nil {
		return nil
	}
	if StepOutcome(object.member("outcome").text) != StepSkipped {
		return fieldFinding(ReasonFieldUnknown, reasonPath)
	}
	return checkValue(lineKind, reason, reasonPath)
}

// stepReasonAndScopeAsOutcome checks a StepEnded's reason and then its scope right after `outcome`, which decides
// whether each may be there, the scope by the event Begin names too: a step says what part of the tree it judged only
// when it judged less than the whole, which only a Proof or an Ask may, and a Skipped step judged nothing. scopeAllowed
// says whether the report's Begin names Proof or Ask, or no event.
func stepReasonAndScopeAsOutcome(scopeAllowed bool) func(object *jsonValue, path string) *finding {
	return func(object *jsonValue, path string) *finding {
		if failed := stepReasonAsOutcome(object, path); failed != nil {
			return failed
		}
		scopePath := joinPath(path, "scope")
		scope := object.member("scope")
		if scope == nil {
			return nil
		}
		if !scopeAllowed || StepOutcome(object.member("outcome").text) == StepSkipped {
			return fieldFinding(ReasonFieldUnknown, scopePath)
		}
		return checkValue(lineKind, scope, scopePath)
	}
}

// eventBesideRunReason refuses a Begin's older event beside its runReason, right after `event`, since a report has one
// run reason and a Begin naming two could be read as either.
func eventBesideRunReason(object *jsonValue, path string) *finding {
	if object.member("event") != nil && object.member("runReason") != nil {
		return fieldFinding(ReasonFieldUnknown, joinPath(path, "event"))
	}
	return nil
}

// moduleNameAndVersionAsSystem checks an install module's name and then its version right after `system`, which decides
// their grammar: a Git module's name is its path in the tree, in an install path's grammar, and its version the commit
// it is pinned at, and any other module's are text.
func moduleNameAndVersionAsSystem(object *jsonValue, path string) *finding {
	isGit := ModuleSystem(object.member("system").text) == ModuleSystemGit
	nameKind, versionKind := plainText, plainText
	if isGit {
		nameKind, versionKind = installPathKind, commitKind
	}
	for _, checked := range []struct {
		name string
		kind *kind
	}{{"name", nameKind}, {"version", versionKind}} {
		fieldPath := joinPath(path, checked.name)
		value := object.member(checked.name)
		if value == nil {
			return fieldFinding(ReasonFieldMissing, fieldPath)
		}
		if failed := checkValue(checked.kind, value, fieldPath); failed != nil {
			return failed
		}
	}
	return nil
}

// compareModules orders two install modules, already passed as objects holding text, by system, then name, then
// version, each by code points.
func compareModules(first *jsonValue, second *jsonValue) int {
	for _, key := range []string{"system", "name", "version"} {
		if difference := strings.Compare(first.member(key).text, second.member(key).text); difference != 0 {
			return difference
		}
	}
	return 0
}

// joinPath names a field inside another, keys and array indices joined by dots.
func joinPath(path string, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

// isRelativePath holds a path to naming a file under the project's root: no leading slash or drive letter,
// no backslash, and no segment that is empty, `.` or `..`.
func isRelativePath(path string) bool {
	if strings.HasPrefix(path, "/") || strings.Contains(path, "\\") || hasDriveLetter(path) {
		return false
	}
	for segment := range strings.SplitSeq(path, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return false
		}
	}
	return true
}

func hasDriveLetter(path string) bool {
	if len(path) < 2 || path[1] != ':' {
		return false
	}
	letter := path[0]
	return (letter >= 'A' && letter <= 'Z') || (letter >= 'a' && letter <= 'z')
}

// IsInstallPath holds a path to the grammar a runner copies a path by: at most 128 bytes in at most 12 parts split on
// `/`, each part 1 to 64 bytes of letters, digits, `.`, `_` and `-`, and never `.` or `..`.
func IsInstallPath(path string) bool {
	if len(path) > installPathBytes {
		return false
	}
	parts := strings.Split(path, "/")
	if len(parts) > installPathParts {
		return false
	}
	for _, part := range parts {
		if !installPathPartPattern.MatchString(part) || part == "." || part == ".." {
			return false
		}
	}
	return true
}

// isLine holds a text to one line: no control character, format character, line separator or paragraph separator.
func isLine(text string) bool {
	return !strings.ContainsFunc(text, breaksLine)
}

// breaksLine is a character a line may not hold: Unicode's Cc, Cf, Zl and Zp, so no newline, tab, zero-width
// character or direction override.
func breaksLine(character rune) bool {
	return unicode.In(character, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp)
}

// isArtifactName holds an Artifact's name to one file that never starts with a dot: no slash or backslash, and no
// leading `.`, so neither `.` nor `..`. A dot-name is hidden where it lands, and a runner keeping what a release wrote
// in STEWARD_ARTIFACTS_DIRECTORY passes it over, as a temporary file a killed write left behind is.
func isArtifactName(name string) bool {
	return !strings.ContainsAny(name, "/\\") && !strings.HasPrefix(name, ".")
}

// isProjectCommandName holds a declared project command's name to its grammar: words joined by single spaces, each a
// command's or a group's word, the first never a standard command's.
func isProjectCommandName(name string) bool {
	words := strings.Split(name, " ")
	return !slices.ContainsFunc(words, func(word string) bool { return !projectCommandWordPattern.MatchString(word) }) &&
		!slices.Contains(standardCommandWords, words[0])
}

func isLowercaseHex(text string, length int) bool {
	if len(text) != length {
		return false
	}
	for index := range len(text) {
		character := text[index]
		if !((character >= '0' && character <= '9') || (character >= 'a' && character <= 'f')) {
			return false
		}
	}
	return true
}
