package report

import (
	"crypto/sha256"
	"hash"
)

// reportState is what a reader knows of a report so far: enough to check each new object's place, and
// to give the answer once the report ends. The writer keeps one too and admits each object through it,
// so a report it writes reads back as Read by construction.
type reportState struct {
	declaration *EventDeclaration
	objectCount int
	command     string
	// runReason is the run reason Begin names, empty when it names none: its runReason, or the run reason its older
	// event became. An Integration follows only an Integrate's Begin, or one naming none, and a StepEnded says its scope
	// only after a Preview's, a Local's, or one naming none, which means Local.
	runReason     string
	typeCounts    map[ObjectType]int
	openStep      *stepKey
	started       map[string]bool
	endedOutcomes map[string]StepOutcome
	stepOrder     []string
	notedSteps    map[string]bool
	anyStep       bool
	// integrationHeld is true once a step ended Failed, or Skipped in a phase other than Measure, since an Integration
	// may follow neither: a measurement never holds back a verify, and every other skip does.
	integrationHeld bool
	seenMachine     bool
	seenBaseline    bool
	// seenIntegration is true once an Integration, or a Landing, its older type, was read.
	seenIntegration bool
	endOutcome      *Outcome
	failureSteps    map[string]bool
	// reportHash is the sha256 of every object's text, each followed by a newline, as the end line checks.
	reportHash hash.Hash
}

// runReasonOfEvent is the run reason each of Begin's older events became, so a report naming an event is read under
// the same rules as one naming its run reason.
var runReasonOfEvent = map[RunEvent]RunReason{
	RunEventLand:  RunReasonIntegrate,
	RunEventProof: RunReasonPreview,
	RunEventFill:  RunReasonWarm,
	RunEventCut:   RunReasonReleaseCandidate,
	RunEventPush:  RunReasonIntegrated,
	RunEventAsk:   RunReasonLocal,
}

type stepKey struct {
	name  string
	phase string
}

func newReportState(declaration *EventDeclaration) *reportState {
	return &reportState{
		declaration:   declaration,
		typeCounts:    map[ObjectType]int{},
		started:       map[string]bool{},
		endedOutcomes: map[string]StepOutcome{},
		failureSteps:  map[string]bool{},
		notedSteps:    map[string]bool{},
		reportHash:    sha256.New(),
	}
}

// admit checks the next object's text, its shape and then its place, changing nothing. The caller then
// accepts it, so a refused object leaves the state as it was.
func (state *reportState) admit(text []byte) (*jsonValue, ObjectType, *finding) {
	object, parsed := parseJSONObject(text)
	if !parsed {
		return nil, "", &finding{reason: ReasonNotJson}
	}
	objectType, failed := checkObjectShape(object, len(text), state.runReason)
	if failed != nil {
		return nil, "", failed
	}
	if bound, bounded := objectCountBounds[objectType]; bounded && state.typeCounts[objectType]+1 > bound {
		return nil, "", &finding{reason: ReasonFieldPastBound}
	}
	if failed := state.checkPlace(object, objectType); failed != nil {
		return nil, "", failed
	}
	return object, objectType, nil
}

// checkPlace checks an object's place, in the order of Report.md's reasons table.
func (state *reportState) checkPlace(object *jsonValue, objectType ObjectType) *finding {
	number := state.objectCount + 1
	if (number == 1) != (objectType == TypeBegin) {
		return &finding{reason: ReasonFirstNotBegin}
	}
	// A Declaration is a Describe report's second object. An Explain report holds Begin and End alone, and the reader
	// still accepts a Declaration second there from a steward older than the standard, which wrote one in every Explain
	// report.
	isDescribeSecond := number == 2 && state.command == string(CommandDescribe)
	isExplainSecond := number == 2 && state.command == string(CommandExplain)
	// A Landing is an Integration under its older type, held to the same place.
	isIntegration := objectType == TypeIntegration || objectType == TypeLanding
	misplaced := state.endOutcome != nil ||
		(state.seenIntegration && objectType != TypeEnd) ||
		(objectType == TypeMachine && (state.seenMachine || state.anyStep)) ||
		(objectType == TypeBaseline && state.seenBaseline) ||
		(isDescribeSecond && objectType != TypeDeclaration) ||
		(objectType == TypeDeclaration && !isDescribeSecond && !isExplainSecond) ||
		(isIntegration && (state.seenIntegration || state.command != string(CommandVerify) ||
			(state.runReason != "" && state.runReason != string(RunReasonIntegrate)) ||
			state.openStep != nil || state.integrationHeld))
	if misplaced {
		return &finding{reason: ReasonObjectMisplaced}
	}

	switch objectType {
	case TypeStepStarted:
		name := object.member("name").text
		if state.openStep != nil {
			return &finding{reason: ReasonStepOverlaps}
		}
		if state.started[name] || state.hasEnded(name) {
			return fieldFinding(ReasonStepRepeated, "name")
		}
	case TypeStepEnded:
		name := object.member("name").text
		outcome := StepOutcome(object.member("outcome").text)
		matchesOpen := state.matchesOpenStep(object)
		if (outcome == StepPassed || outcome == StepFailed) && !matchesOpen {
			return fieldFinding(ReasonStepNotStarted, "name")
		}
		// A step ends at most once, and a skipped or replayed end of a step started before closes it only
		// when it is the open step under the same phase.
		if state.hasEnded(name) || (state.started[name] && !matchesOpen) {
			return fieldFinding(ReasonStepRepeated, "name")
		}
	case TypeUnitEnded, TypeCount, TypeFinding, TypeFailure, TypeArtifact:
		if step := object.member("step"); step != nil && !state.started[step.text] && !state.hasEnded(step.text) {
			return fieldFinding(ReasonStepUnknown, "step")
		}
	case TypeEvent:
		if state.declaration != nil {
			return state.checkEventDeclared(object)
		}
	}
	return nil
}

// checkEventDeclared holds an event to the declaration the reader was handed: its name, then each of its
// fields in the order its text holds them, listed and of the type said, then each declared field it lacks.
func (state *reportState) checkEventDeclared(object *jsonValue) *finding {
	name := object.member("name").text
	var declared *DeclaredEvent
	for index := range state.declaration.Events {
		if state.declaration.Events[index].Name == name {
			declared = &state.declaration.Events[index]
			break
		}
	}
	if declared == nil {
		return fieldFinding(ReasonEventUndeclared, "name")
	}
	fields := object.member("fields")
	for _, member := range fields.members {
		fieldType, listed := declared.fieldType(member.key)
		if !listed || !valueHasType(member.value, fieldType) {
			return fieldFinding(ReasonEventUndeclared, joinPath("fields", member.key))
		}
	}
	for _, declaredField := range declared.Fields {
		if fields.member(declaredField.Name) == nil {
			return fieldFinding(ReasonEventUndeclared, joinPath("fields", declaredField.Name))
		}
	}
	return nil
}

func (declared *DeclaredEvent) fieldType(name string) (FieldType, bool) {
	for _, declaredField := range declared.Fields {
		if declaredField.Name == name {
			return declaredField.Type, true
		}
	}
	return "", false
}

func valueHasType(value *jsonValue, fieldType FieldType) bool {
	switch fieldType {
	case FieldString:
		return value.kind == jsonString
	case FieldNumber:
		return value.kind == jsonNumber
	case FieldBoolean:
		return value.kind == jsonBoolean
	}
	return false
}

func (state *reportState) hasEnded(name string) bool {
	_, ended := state.endedOutcomes[name]
	return ended
}

func (state *reportState) matchesOpenStep(object *jsonValue) bool {
	return state.openStep != nil &&
		state.openStep.name == object.member("name").text &&
		state.openStep.phase == object.member("phase").text
}

// accept takes an admitted object into the report.
func (state *reportState) accept(object *jsonValue, objectType ObjectType, text []byte) {
	state.objectCount++
	state.typeCounts[objectType]++
	state.reportHash.Write(text)
	state.reportHash.Write([]byte{'\n'})
	switch objectType {
	case TypeBegin:
		state.command = object.member("command").text
		if runReason := object.member("runReason"); runReason != nil {
			state.runReason = runReason.text
		}
		if event := object.member("event"); event != nil {
			state.runReason = string(runReasonOfEvent[RunEvent(event.text)])
		}
	case TypeMachine:
		state.seenMachine = true
	case TypeBaseline:
		state.seenBaseline = true
	case TypeIntegration, TypeLanding:
		state.seenIntegration = true
	case TypeEnd:
		outcome := Outcome(object.member("outcome").text)
		state.endOutcome = &outcome
	case TypeStepStarted:
		name := object.member("name").text
		state.openStep = &stepKey{name: name, phase: object.member("phase").text}
		state.started[name] = true
		state.noteStep(name)
	case TypeStepEnded:
		name := object.member("name").text
		outcome := StepOutcome(object.member("outcome").text)
		if state.matchesOpenStep(object) {
			state.openStep = nil
		}
		state.endedOutcomes[name] = outcome
		if outcome == StepFailed || (outcome == StepSkipped && object.member("phase").text != string(PhaseMeasure)) {
			state.integrationHeld = true
		}
		state.noteStep(name)
	case TypeFailure:
		state.failureSteps[object.member("step").text] = true
	}
	if objectType == TypeStepStarted || objectType == TypeStepEnded {
		state.anyStep = true
	}
}

// noteStep keeps the order steps first appeared in, the order a reader's notes name them.
func (state *reportState) noteStep(name string) {
	if state.notedSteps[name] {
		return
	}
	state.notedSteps[name] = true
	state.stepOrder = append(state.stepOrder, name)
}
