// The record's objects, version 1 of contract/Record.md: every type a verb prints, each a plain object whose
// `type` names it, so a steward can only build a record the contract knows how to read. Field names are spelled
// out here (operatingSystem, not os); the writer and the reader map them to the record's own spelling.

// The verb a record was printed by.
export type Verb = 'Verify' | 'Measure' | 'Release' | 'Generate' | 'Explain';

// What kind of work a step does. Steps line up across projects by phase, never by name.
export type Phase = 'Prepare' | 'Preflight' | 'Build' | 'Check' | 'Test' | 'Measure' | 'Package' | 'Publish' | 'Deploy';

// The phases in the order a verb runs them.
export const PhaseOrder: ReadonlyArray<Phase> = [
    'Prepare',
    'Preflight',
    'Build',
    'Check',
    'Test',
    'Measure',
    'Package',
    'Publish',
    'Deploy',
];

// How a step or one unit of its work ended. Passed and Failed close the open step of the same name and phase,
// Skipped means it didn't run and is never counted as passed, and Replayed means its verdict was read from a
// kept one whose inputs all match, which counts as passed.
export type StepOutcome = 'Passed' | 'Failed' | 'Skipped' | 'Replayed';

// A verb's whole outcome, the one its exit code names.
export type Outcome = 'Passed' | 'Failed' | 'Refused' | 'NotNow' | 'TimedOut';

// Which way a metric improves, so a runner can tell a regression from a gain.
export type Better = 'Lower' | 'Higher';

// Whether a metric was taken this run, and if not, why not, so a number not taken is never read as last time's.
export type Measurement = 'Measured' | 'Unchanged' | 'NotQuiet';

// The type a declaration says one of an event's fields holds.
export type FieldType = 'String' | 'Number' | 'Boolean';

// The first object of every record, and only there. Its format and version are this library's, StewardRecord
// version 1, so they are written for the caller and never set by hand.
export interface Begin {
    readonly type: 'Begin';
    readonly verb: Verb;
    // The project's own name for itself.
    readonly project: string;
    // What the steward judged, as 40 lowercase hex digits. Absent when the steward couldn't read one.
    readonly commit?: string;
}

// What the steward read from the machine it ran on, never what it was told. A fact it couldn't read is absent,
// never guessed.
export interface Machine {
    readonly type: 'Machine';
    readonly model?: string;
    readonly chip?: string;
    readonly cores?: number;
    readonly memoryBytes?: number;
    readonly operatingSystem?: string;
    readonly operatingSystemVersion?: string;
    // The one-minute load average when the verb began.
    readonly load?: number;
    // Each toolchain's name to the version it reported.
    readonly toolchains?: ReadonlyMap<string, string>;
}

// Opens a step. Steps don't nest.
export interface StepStarted {
    readonly type: 'StepStarted';
    // The project's own word for the step, unique within the record.
    readonly name: string;
    readonly phase: Phase;
}

// Closes a step, or stands alone for a step skipped or replayed without starting.
export interface StepEnded {
    readonly type: 'StepEnded';
    readonly name: string;
    readonly phase: Phase;
    readonly outcome: StepOutcome;
    // How long the step took, or for a skipped or replayed step, what deciding took.
    readonly seconds: number;
    // The step's own pieces, when it names any.
    readonly parts?: ReadonlyArray<Part>;
    // Why a Skipped step didn't run, in words for a person, on one line: the writer puts a space in place of each run
    // of control and format characters. Only a Skipped step holds one.
    readonly reason?: string;
}

// One piece of a step's work.
export interface Part {
    readonly name: string;
    readonly seconds: number;
    // True when the part ran beside the one before it rather than after.
    readonly beside?: boolean;
}

// One unit of a step's work finished: a test file, a target's build, a generated file.
export interface UnitEnded {
    readonly type: 'UnitEnded';
    // A step this record started or ended before this object.
    readonly step: string;
    readonly name: string;
    readonly outcome: StepOutcome;
    readonly seconds: number;
    // Why the unit ran rather than replayed, in words.
    readonly why?: string;
    readonly shard?: Shard;
    readonly slowest?: Slowest;
}

// Which shard of how many a unit ran as, index counting from 1 up to of.
export interface Shard {
    readonly index: number;
    readonly of: number;
}

// A unit's slowest piece.
export interface Slowest {
    readonly name: string;
    readonly seconds: number;
}

// A number the project counted, such as tests run.
export interface Count {
    readonly type: 'Count';
    readonly name: string;
    readonly value: number;
    // The step it was counted in, when it was counted in one.
    readonly step?: string;
}

// One measurement, compared by name across runs.
export interface Metric {
    readonly type: 'Metric';
    readonly name: string;
    // Present exactly when measured is Measured.
    readonly value?: number;
    readonly unit: string;
    readonly better: Better;
    readonly measured: Measurement;
}

// Something a check reported about the project's own files.
export interface Finding {
    readonly type: 'Finding';
    readonly step: string;
    // A path relative to the project's root.
    readonly file: string;
    // Line and column count from 1.
    readonly line?: number;
    readonly column?: number;
    readonly rule: string;
    readonly message: string;
}

// Why a step failed, in the steward's words or the tool's.
export interface Failure {
    readonly type: 'Failure';
    readonly step: string;
    // The unit it failed in.
    readonly where?: string;
    readonly test?: string;
    // A path relative to the project's root.
    readonly file?: string;
    readonly line?: number;
    // The failure in words, cut by the writer past 4,000 characters.
    readonly message: string;
    // The tool's own last lines about it, kept by the writer to the last 30.
    readonly lines?: ReadonlyArray<string>;
    // The command a person runs from the project's root to see this failure alone.
    readonly rerun?: string;
}

// Something the verb produced to keep or publish.
export interface Artifact {
    readonly type: 'Artifact';
    readonly step: string;
    // A file name: no slash, and not `.` or `..`.
    readonly name: string;
    readonly bytes: number;
    readonly sha256: string;
    // The public address it was published to, when it was.
    readonly where?: string;
}

// JSON the project wants handed back on its next run. A reader keeps it and never reads inside it, so it holds
// the value's JSON text rather than a decoded value.
export interface Baseline {
    readonly type: 'Baseline';
    readonly value: string;
}

// An event of the project's own.
export interface Event {
    readonly type: 'Event';
    // PascalCase: a capital letter, then up to 63 letters and digits.
    readonly name: string;
    // Kept in the order given, since a reader handed a declaration names the first that fails.
    readonly fields: ReadonlyArray<EventField>;
}

// One field of an event: a string of at most 400 characters, a number a 64-bit float holds finite, or a boolean.
export interface EventField {
    // A small letter, then up to 63 letters and digits.
    readonly name: string;
    readonly value: string | number | boolean;
}

// What the project checks and needs, for people and for explain. The second object of an Explain record, and in
// no other.
export interface Declaration {
    readonly type: 'Declaration';
    // The verbs the project holds, each with its steps in order. A verb it doesn't hold is absent.
    readonly verbs: ReadonlyArray<DeclaredVerb>;
    // Each toolchain it needs to the version.
    readonly toolchains: ReadonlyMap<string, string>;
    // The variables it reads, the STEWARD_ ones and its own.
    readonly inputs: ReadonlyArray<string>;
    readonly metrics: ReadonlyArray<DeclaredMetric>;
    // The project's own events, at most 32.
    readonly events: ReadonlyArray<DeclaredEvent>;
}

// One verb a project holds, with its steps in the order they run.
export interface DeclaredVerb {
    readonly verb: Exclude<Verb, 'Explain'>;
    readonly steps: ReadonlyArray<DeclaredStep>;
}

// One step a verb runs.
export interface DeclaredStep {
    readonly name: string;
    readonly phase: Phase;
    // What the step checks or does, in words, for --help and explain. Absent when the project gives none.
    readonly description?: string;
}

// One metric a project measures.
export interface DeclaredMetric {
    readonly name: string;
    readonly unit: string;
    readonly better: Better;
}

// One event a project prints, with its fields' types. A reader handed declared events refuses an event that
// doesn't match one.
export interface DeclaredEvent {
    readonly name: string;
    readonly fields: ReadonlyArray<DeclaredField>;
}

// One field of a declared event.
export interface DeclaredField {
    readonly name: string;
    readonly type: FieldType;
}

// On a Verify run of a Land event whose every step passed, the tree to land in place of the candidate and its
// message.
export interface Landing {
    readonly type: 'Landing';
    // 40 lowercase hex digits.
    readonly tree: string;
    readonly message: string;
}

// The last object of a record, and only there.
export interface End {
    readonly type: 'End';
    // The one the exit code names.
    readonly outcome: Outcome;
    // The verb's whole time.
    readonly seconds: number;
    // Why, in words: present exactly when outcome is Refused, NotNow or TimedOut, since those runs judged nothing
    // and have no Failure to say it.
    readonly reason?: string;
}

// One object of a record. The set is closed, so a reader that dispatches on `type` covers every one.
export type RecordObject =
    | Begin
    | Machine
    | StepStarted
    | StepEnded
    | UnitEnded
    | Count
    | Metric
    | Finding
    | Failure
    | Artifact
    | Baseline
    | Event
    | Declaration
    | Landing
    | End;

// The type of one of the record's objects, as its `type` field spells it.
export type ObjectType = RecordObject['type'];
