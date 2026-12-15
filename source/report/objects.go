// Package report holds a steward's report, version 1 of libraries/nexus/source/steward/contract/Report.md: the typed
// objects every standard command prints, a writer that frames them onto a log or lines them into a file, and a reader
// that answers every report the way the contract says, Read or Refused, so a terminal, a continuous integration service
// and a merge queue all read the same lines the same way.
package report

import "encoding/json"

// ObjectType names one of the report's objects, as its `type` field spells it.
type ObjectType string

// The closed set of object types. A reader refuses any other, since one that skipped what it didn't know
// could miss a failure.
const (
	TypeBegin       ObjectType = "Begin"
	TypeMachine     ObjectType = "Machine"
	TypeStepStarted ObjectType = "StepStarted"
	TypeStepEnded   ObjectType = "StepEnded"
	TypeUnitEnded   ObjectType = "UnitEnded"
	TypeCount       ObjectType = "Count"
	TypeMetric      ObjectType = "Metric"
	TypeFinding     ObjectType = "Finding"
	TypeFailure     ObjectType = "Failure"
	TypeArtifact    ObjectType = "Artifact"
	TypeBaseline    ObjectType = "Baseline"
	TypeEvent       ObjectType = "Event"
	TypeDeclaration ObjectType = "Declaration"
	TypeIntegration ObjectType = "Integration"
	TypeEnd         ObjectType = "End"
	// TypeLanding is Integration's older name, which the reader still accepts from a steward older than the standard.
	// steward-go's own writer writes Integration.
	TypeLanding ObjectType = "Landing"
)

// Object is one object of a report. The set is closed to this package's types, so a steward can only
// build a report the contract knows how to read.
type Object interface {
	// Type is the object's `type`, the word a reader dispatches on.
	Type() ObjectType
	// reportObject seals the set: only this package's types are objects.
	reportObject()
}

// Command is the standard command a report was printed by.
type Command string

// The standard commands of libraries/nexus/source/steward/contract/Commands.md that print a report.
const (
	CommandVerify   Command = "Verify"
	CommandMeasure  Command = "Measure"
	CommandRelease  Command = "Release"
	CommandGenerate Command = "Generate"
	CommandDescribe Command = "Describe"
	CommandExplain  Command = "Explain"
)

// Phase is what kind of work a step does. Steps line up across projects by phase, never by name.
type Phase string

// The phases, in the order a command runs them.
const (
	PhasePrepare   Phase = "Prepare"
	PhasePreflight Phase = "Preflight"
	PhaseBuild     Phase = "Build"
	PhaseCheck     Phase = "Check"
	PhaseTest      Phase = "Test"
	PhaseMeasure   Phase = "Measure"
	PhasePackage   Phase = "Package"
	PhasePublish   Phase = "Publish"
	PhaseDeploy    Phase = "Deploy"
)

// StepOutcome is how a step or one unit of its work ended.
type StepOutcome string

// The outcomes of a step or a unit.
const (
	// StepPassed closes the open step of its name and phase.
	StepPassed StepOutcome = "Passed"
	// StepFailed closes the open step of its name and phase, and turns a passing report's outcome to Failed.
	StepFailed StepOutcome = "Failed"
	// StepSkipped means the step didn't run. It is never counted as passed.
	StepSkipped StepOutcome = "Skipped"
	// StepReplayed means the verdict was read from a kept one whose inputs all match. It counts as passed.
	StepReplayed StepOutcome = "Replayed"
)

// Outcome is a command's whole outcome, the one its exit code names.
type Outcome string

// The outcomes of a command, each with its exit code in libraries/nexus/source/steward/contract/Commands.md.
const (
	OutcomePassed   Outcome = "Passed"
	OutcomeFailed   Outcome = "Failed"
	OutcomeRefused  Outcome = "Refused"
	OutcomeNotNow   Outcome = "NotNow"
	OutcomeTimedOut Outcome = "TimedOut"
)

// Better says which way a metric improves, so a runner can tell a regression from a gain.
type Better string

// The directions a metric improves in.
const (
	BetterLower  Better = "Lower"
	BetterHigher Better = "Higher"
)

// Measurement says whether a metric was taken this run, and if not, why not, so a number not taken is
// never read as last time's.
type Measurement string

// The states of a metric.
const (
	// MeasurementMeasured means the metric was taken this run, and its Value is present.
	MeasurementMeasured Measurement = "Measured"
	// MeasurementUnchanged means it wasn't taken, since nothing it depends on changed against the baseline.
	MeasurementUnchanged Measurement = "Unchanged"
	// MeasurementNotQuiet means it wasn't taken, since the machine wasn't quiet enough to trust a number.
	MeasurementNotQuiet Measurement = "NotQuiet"
)

// RunReason is why a steward ran, as a runner says it in STEWARD_RUN_REASON and Begin's runReason names it.
type RunReason string

// The run reasons of libraries/nexus/source/steward/contract/Commands.md, Inputs, in the order it lists them.
const (
	// RunReasonIntegrate judges a change before it is integrated.
	RunReasonIntegrate RunReason = "Integrate"
	// RunReasonPreview judges a change for a merge that may never be integrated: it keeps only the verdicts, and
	// integrates, pushes and ships nothing.
	RunReasonPreview RunReason = "Preview"
	// RunReasonWarm judges the base itself, to warm what's kept. It measures nothing and integrates nothing.
	RunReasonWarm RunReason = "Warm"
	// RunReasonReleaseCandidate judges the base itself as the commit a release will be cut from, named as the base with
	// no change. It integrates nothing, and a project's steward may run only some of verify's steps on it.
	RunReasonReleaseCandidate RunReason = "ReleaseCandidate"
	// RunReasonIntegrated runs after a change was integrated.
	RunReasonIntegrated RunReason = "Integrated"
	// RunReasonLocal is a run a person started, and the run reason when none is given.
	RunReasonLocal RunReason = "Local"
)

// RunReasons are every run reason, in the order Commands.md lists them, the order a refusal names them in.
var RunReasons = []RunReason{
	RunReasonIntegrate, RunReasonPreview, RunReasonWarm, RunReasonReleaseCandidate, RunReasonIntegrated, RunReasonLocal,
}

// RunEvent is Begin's older `event`, which the reader still accepts from a steward older than the standard. Each
// event reads as the run reason it became: Land as Integrate, Proof as Preview, Fill as Warm, Cut as ReleaseCandidate,
// Push as Integrated and Ask as Local.
type RunEvent string

// The older events, which the reader still accepts from a steward older than the standard.
const (
	// RunEventLand judges a candidate before it lands.
	RunEventLand RunEvent = "Land"
	// RunEventProof judges a candidate for a merge that may never land: it keeps only the verdicts, and lands, pushes
	// and ships nothing.
	RunEventProof RunEvent = "Proof"
	// RunEventFill judges the base itself, to warm what's kept. It measures nothing and lands nothing.
	RunEventFill RunEvent = "Fill"
	// RunEventCut judges the base itself as the commit a release will be cut from, named as the base with no
	// candidate. It lands nothing, and a project's steward may run only some of verify's steps on it.
	RunEventCut RunEvent = "Cut"
	// RunEventPush runs after a change landed.
	RunEventPush RunEvent = "Push"
	// RunEventAsk is a run asked for by hand, and the event when none is given.
	RunEventAsk RunEvent = "Ask"
)

// RunEvents are every older event, in the order RunReasons lists what each became.
var RunEvents = []RunEvent{RunEventLand, RunEventProof, RunEventFill, RunEventCut, RunEventPush, RunEventAsk}

// FieldType is the type a declaration says one of an event's fields holds.
type FieldType string

// The types an event's field may hold.
const (
	FieldString  FieldType = "String"
	FieldNumber  FieldType = "Number"
	FieldBoolean FieldType = "Boolean"
)

// Begin is the first object of every report, and appears only there. Its format and version are this
// package's, StewardReport version 1, so they are written for the caller and never set by hand.
type Begin struct {
	Command Command
	// Project is the project's own name for itself.
	Project string
	// Commit is what the steward judged, read from the checkout, as 40 lowercase hex digits. Nil when the
	// steward couldn't read one.
	Commit *string
	// Base is STEWARD_BASE_COMMIT, the commit the change is judged against, as 40 lowercase hex digits. Nil when the
	// runner set none.
	Base *string
	// BuiltFrom is the commit the steward itself was built from, as 40 lowercase hex digits: the base when
	// STEWARD_BUILT_FROM is Base, otherwise the commit, as a steward older than the standard writes it, which the reader
	// still accepts. The standard no longer holds it, and steward-go's own writer leaves it nil.
	BuiltFrom *string
	// Steps are, on a Verify run of named steps, the steps asked in the order they ran: at least one, at most 256, none
	// twice. Nil on a run of every step, so a report of some steps never reads as a whole verify. The reader and the
	// writer hold them to their shape; a steward's run doesn't name steps yet.
	Steps []string
	// RunReason is STEWARD_RUN_REASON, why the steward ran. Nil when the runner set none, or when the run was refused
	// for an input it couldn't read. A Preview and a ReleaseCandidate name themselves here, so no reader mistakes either
	// for an integration's green.
	RunReason *RunReason
	// Event is the older field RunReason took the place of, as a steward older than the standard writes it, which the
	// reader still accepts. steward-go's own writer writes RunReason. A Begin holds one or the other, never both.
	Event *RunEvent
}

// Machine is what the steward read from the machine it ran on, never what it was told. A fact it
// couldn't read is nil, never guessed.
type Machine struct {
	Model                  *string
	Chip                   *string
	Cores                  *uint64
	MemoryBytes            *uint64
	OperatingSystem        *string
	OperatingSystemVersion *string
	// Load is the one-minute load average when the command began.
	Load *float64
	// Toolchains maps each toolchain's name to the version it reported. Nil when none was read; an empty,
	// non-nil map is written as an empty object.
	Toolchains map[string]string
}

// StepStarted opens a step. Steps don't nest.
type StepStarted struct {
	// Name is the project's own word for the step, unique within the report.
	Name  string
	Phase Phase
}

// StepEnded closes a step, or stands alone for a step skipped or replayed without starting.
type StepEnded struct {
	Name    string
	Phase   Phase
	Outcome StepOutcome
	// Seconds is how long the step took, or for a skipped or replayed step, what deciding took.
	Seconds float64
	// Parts are the step's own pieces. Nil when the step names none.
	Parts []Part
	// Reason is why a Skipped step didn't run, in words for a person, one line. Nil on any other outcome, and on a
	// skip that gives none.
	Reason *string
	// Scope is what part of the tree the step judged, and why, in words for a person, one line, such as `12 of 140
	// packages: the 3 changed and their readers`. Nil when the step judged the whole tree, so nil never means less. A
	// reader refuses it on a Skipped step, which judged nothing, and in a report whose Begin names a run reason other
	// than Preview or Local, since every other run judges the whole tree. A Begin naming no run reason is a Local's.
	Scope *string
}

// Part is one piece of a step's work.
type Part struct {
	Name    string
	Seconds float64
	// Beside is true when the part ran beside the one before it rather than after.
	Beside bool
}

// UnitEnded says one unit of a step's work finished: a package's tests, a target's build, a generated file.
type UnitEnded struct {
	// Step names a step this report started or ended before this object.
	Step    string
	Name    string
	Outcome StepOutcome
	Seconds float64
	// Why says in words why the unit ran rather than replayed.
	Why     *string
	Shard   *Shard
	Slowest *Slowest
}

// Shard says which shard of how many a unit ran as, Index counting from 1 up to Of.
type Shard struct {
	Index uint64
	Of    uint64
}

// Slowest names a unit's slowest piece.
type Slowest struct {
	Name    string
	Seconds float64
}

// Count is a number the project counted, such as tests run.
type Count struct {
	Name  string
	Value uint64
	// Step names the step it was counted in, when it was counted in one.
	Step *string
}

// The three count names every project means the same by, so a runner reads them knowing nothing of the project: the
// tests a step ran that passed, that failed and that were skipped, one of each per step that runs tests, written as it
// ends (libraries/nexus/source/steward/contract/Report.md, Count). Every other count's name is the project's own.
const (
	CountTestsPassed  = "TestsPassed"
	CountTestsFailed  = "TestsFailed"
	CountTestsSkipped = "TestsSkipped"
)

// Metric is one measurement, compared by name across runs.
type Metric struct {
	Name string
	// Value is present exactly when Measured is MeasurementMeasured.
	Value    *float64
	Unit     string
	Better   Better
	Measured Measurement
}

// Finding is something a check reported about the project's own files, or a measurement that failed on a verify,
// which is reported and never fails the run.
type Finding struct {
	Step string
	// File is a path relative to the project's root. Nil when the finding is about no file, as a measurement that
	// failed is.
	File *string
	// Line and Column count from 1. Line is there only with File, and Column only with Line.
	Line   *uint64
	Column *uint64
	// Rule is the check's own word for it, MeasurementFailed for a measurement that failed.
	Rule    string
	Message string
	// Lines are the tool's own last lines about it, kept by the writer to a Failure's bounds.
	Lines []string
}

// Failure says why a step failed, in the steward's words or the tool's.
type Failure struct {
	Step string
	// Where is the unit it failed in.
	Where *string
	Test  *string
	// File is a path relative to the project's root.
	File *string
	Line *uint64
	// Message is the failure in words, cut by the writer past 4,000 characters.
	Message string
	// Lines are the tool's own last lines about it, kept by the writer to the last 30.
	Lines []string
	// Rerun is the command a person runs from the project's root to see this failure alone.
	Rerun *string
}

// Artifact is something the command produced to keep or publish.
type Artifact struct {
	Step string
	// Name is a file name: no slash, and not `.` or `..`.
	Name   string
	Bytes  uint64
	Sha256 string
	// Where is the public address it was published to, when it was.
	Where *string
}

// Baseline is JSON the project wants handed back on its next run. A reader keeps it and never reads
// inside it, so it holds the value's JSON text rather than a decoded value.
type Baseline struct {
	Value json.RawMessage
}

// Event is an event of the project's own.
type Event struct {
	// Name is PascalCase: a capital letter, then up to 63 letters and digits.
	Name string
	// Fields are kept in the order given, since a reader handed a declaration names the first that fails.
	Fields []EventField
}

// EventField is one field of an event.
type EventField struct {
	// Name starts with a small letter, then up to 63 letters and digits.
	Name  string
	Value EventValue
}

// EventValue is what an event's field holds: an EventString, an EventNumber or an EventBoolean.
type EventValue interface {
	// FieldType is the type a declaration would say this value is.
	FieldType() FieldType
	// eventValue seals the set to the three types an event's field may hold.
	eventValue()
}

// EventString is a text field of an event, at most 400 characters.
type EventString string

// EventNumber is a number field of an event, held finite by a 64-bit float.
type EventNumber float64

// EventBoolean is a true or false field of an event.
type EventBoolean bool

// Declaration is what the project checks and needs, for people and for runners. It is the second object of a Describe
// report and appears in no other, except an Explain report's second object from a steward older than the standard,
// which the reader still accepts.
type Declaration struct {
	// Commands are the standard commands the project holds, each with its steps in order. A command it doesn't
	// hold is absent.
	Commands []DeclaredCommand
	// ProjectCommands are the project's own commands, in the project's order, at least one and at most 64. Nil when it
	// holds none.
	ProjectCommands []DeclaredProjectCommand
	// Toolchains maps each toolchain it needs to the version.
	Toolchains map[string]string
	// Inputs are the variables it reads, the STEWARD_ ones and its own.
	Inputs  []string
	Metrics []DeclaredMetric
	// Events are the project's own events, at most 32.
	Events []DeclaredEvent
	// BuiltFromBase says the project's steward must be built from the base, so a change can't exempt itself, written
	// as `builtFrom` `Base`, as a steward older than the standard writes it, which the reader still accepts. False when
	// either build will do. The standard no longer holds it, and steward-go's own writer leaves it false.
	BuiltFromBase bool
	// Install is what a box holds before the job starts, so the steward builds and runs offline. Nil when the project
	// declares none.
	Install *Install
}

// Install is what a box holds before the job starts. Both lists are sorted by code points with none repeated, the
// modules by system, then name, then version, so the same install is always the same text; the writer writes them as
// given, never cut, and refuses an install a reader would.
type Install struct {
	// Paths are the files the install was derived from, such as go.mod, go.sum and a lockfile, each in the grammar a
	// runner copies a path by: at most 128 bytes in at most 12 parts of letters, digits, `.`, `_` and `-`. At most 512.
	Paths []string
	// Modules are every module the closure holds. At most 8,192.
	Modules []InstallModule
}

// InstallModule is one module of an install's closure, with its exact version.
type InstallModule struct {
	System ModuleSystem
	// Name is the module as its system names it; a Git module's is its path in the tree, in an install path's grammar.
	Name string
	// Version is the module's exact version; a Git module's is the commit it is pinned at.
	Version string
}

// ModuleSystem is the system an install names a module from.
type ModuleSystem string

// The module systems of an install.
const (
	// ModuleSystemGo is a module as go.sum names it, its version as Go writes it.
	ModuleSystemGo ModuleSystem = "Go"
	// ModuleSystemNpm is a package as the lockfile names it, at its exact version.
	ModuleSystemNpm ModuleSystem = "Npm"
	// ModuleSystemGit is a submodule, named by its path in the tree, at the commit it is pinned at.
	ModuleSystemGit ModuleSystem = "Git"
)

// DeclaredCommand is one standard command a project holds, with its steps in the order they run.
type DeclaredCommand struct {
	Command Command
	Steps   []DeclaredStep
}

// DeclaredStep is one step a command runs.
type DeclaredStep struct {
	Name  string
	Phase Phase
	// Description says in words what the step checks or does, for --help and describe. Nil when the project
	// gives none.
	Description *string
}

// DeclaredProjectCommand is one of the project's own commands, which gives no verdict
// (libraries/nexus/source/steward/contract/Commands.md, The project's own commands).
type DeclaredProjectCommand struct {
	// Name is its full words as a person types them after steward, joined by single spaces, as `orm migration lock`:
	// each word small letters and digits joined by single dashes, the first never a standard command's word.
	Name string
	// Description says in words what the command does.
	Description string
}

// DeclaredMetric is one metric a project measures.
type DeclaredMetric struct {
	Name   string
	Unit   string
	Better Better
}

// DeclaredEvent is one event a project prints, with its fields' types. A reader handed declared events
// refuses an event that doesn't match one.
type DeclaredEvent struct {
	Name   string
	Fields []DeclaredField
}

// DeclaredField is one field of a declared event.
type DeclaredField struct {
	Name string
	Type FieldType
}

// Integration is, on a Verify run of an Integrate whose every step that judges the change passed, the tree to integrate
// in place of the change and its message. A report whose Begin names another run reason, a Preview or a
// ReleaseCandidate among them, holds none.
type Integration struct {
	// Tree is 40 lowercase hex digits.
	Tree    string
	Message string
	// MeasureSkipped names each step of the Measure phase that ended Skipped, in the order they ended, with its
	// reason, since a measurement never holds back a verify and a runner sees what it integrates without. Nil when none
	// did; a non-nil empty list is outside the field's set.
	MeasureSkipped []MeasureSkip
}

// Landing is Integration under its older type, which the reader still accepts from a steward older than the standard.
// It holds the same fields and is held to the same place.
type Landing Integration

// MeasureSkip is one Measure step an Integration was printed without, and why it skipped.
type MeasureSkip struct {
	Step string
	// Reason is the step's StepEnded reason, one line.
	Reason string
}

// End is the last object of a report, and appears only there.
type End struct {
	// Outcome is the one the exit code names.
	Outcome Outcome
	// Seconds is the command's whole time.
	Seconds float64
	// Reason says why in words, and is there exactly when Outcome is Refused, NotNow or TimedOut, since those runs
	// judged nothing and have no Failure to say it.
	Reason *string
}

// Type is Begin's object type.
func (Begin) Type() ObjectType { return TypeBegin }

// Type is Machine's object type.
func (Machine) Type() ObjectType { return TypeMachine }

// Type is StepStarted's object type.
func (StepStarted) Type() ObjectType { return TypeStepStarted }

// Type is StepEnded's object type.
func (StepEnded) Type() ObjectType { return TypeStepEnded }

// Type is UnitEnded's object type.
func (UnitEnded) Type() ObjectType { return TypeUnitEnded }

// Type is Count's object type.
func (Count) Type() ObjectType { return TypeCount }

// Type is Metric's object type.
func (Metric) Type() ObjectType { return TypeMetric }

// Type is Finding's object type.
func (Finding) Type() ObjectType { return TypeFinding }

// Type is Failure's object type.
func (Failure) Type() ObjectType { return TypeFailure }

// Type is Artifact's object type.
func (Artifact) Type() ObjectType { return TypeArtifact }

// Type is Baseline's object type.
func (Baseline) Type() ObjectType { return TypeBaseline }

// Type is Event's object type.
func (Event) Type() ObjectType { return TypeEvent }

// Type is Declaration's object type.
func (Declaration) Type() ObjectType { return TypeDeclaration }

// Type is Integration's object type.
func (Integration) Type() ObjectType { return TypeIntegration }

// Type is Landing's object type.
func (Landing) Type() ObjectType { return TypeLanding }

// Type is End's object type.
func (End) Type() ObjectType { return TypeEnd }

func (Begin) reportObject()       {}
func (Machine) reportObject()     {}
func (StepStarted) reportObject() {}
func (StepEnded) reportObject()   {}
func (UnitEnded) reportObject()   {}
func (Count) reportObject()       {}
func (Metric) reportObject()      {}
func (Finding) reportObject()     {}
func (Failure) reportObject()     {}
func (Artifact) reportObject()    {}
func (Baseline) reportObject()    {}
func (Event) reportObject()       {}
func (Declaration) reportObject() {}
func (Integration) reportObject() {}
func (Landing) reportObject()     {}
func (End) reportObject()         {}

// FieldType is String, for an event's text field.
func (EventString) FieldType() FieldType { return FieldString }

// FieldType is Number, for an event's number field.
func (EventNumber) FieldType() FieldType { return FieldNumber }

// FieldType is Boolean, for an event's true or false field.
func (EventBoolean) FieldType() FieldType { return FieldBoolean }

func (EventString) eventValue()  {}
func (EventNumber) eventValue()  {}
func (EventBoolean) eventValue() {}
