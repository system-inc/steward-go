// What a project checks and needs, as explain's record holds it, and a record said in plain words.

import * as NodeFileSystem from 'node:fs';
import * as NodePath from 'node:path';

import { compareCodePoints } from '../record/Encode.ts';
import type { Artifact, Begin, Declaration, DeclaredStep, DeclaredVerb, End, Failure, Finding, Landing, Metric, Phase, StepEnded } from '../record/Objects.ts';
import type { NoteKind, Reason, Refusal } from '../record/Reasons.ts';
import type { ReadResult } from '../record/Reader.ts';
import { readFile, readLog } from '../record/Reader.ts';
import { causeOf } from './Context.ts';
import { orderedSteps } from './FirstParent.ts';
import { StewardVariables } from './Inputs.ts';
import { plain } from './Output.ts';
import type { Project } from './Project.ts';

// The verbs a declaration may hold, in the order the contract lists them.
const declaredVerbs: ReadonlyArray<{ readonly verb: DeclaredVerb['verb']; readonly held: (project: Project) => Project['verify'] }> = [
    { verb: 'Verify', held: (project) => project.verify },
    { verb: 'Measure', held: (project) => project.measure },
    { verb: 'Release', held: (project) => project.release },
    { verb: 'Generate', held: (project) => project.generate },
];

// What the project checks and needs, as explain's record holds it. Its inputs name every STEWARD_ variable, since run
// reads each of them strictly before any step, and then the project's own. Each verb's steps hold the library's
// FirstParent, since any verb that runs steps may run on Land with a base, and a record that shows a step the
// declaration never named would leave a person asking where it came from; its description says it is the library's
// and when it runs.
export function declarationOf(project: Project): Declaration {
    const verbs: DeclaredVerb[] = [];
    for(const known of declaredVerbs) {
        const held = known.held(project);
        if(held === undefined) {
            continue;
        }
        const steps = orderedSteps(held, true);
        verbs.push({
            verb: known.verb,
            steps: steps.map((step) => ({ name: step.name, phase: step.phase, ...(step.description !== undefined && step.description !== '' ? { description: step.description } : {}) })),
        });
    }
    return {
        type: 'Declaration',
        verbs: verbs,
        toolchains: project.toolchains ?? new Map(),
        inputs: [...StewardVariables, ...(project.inputs ?? [])],
        metrics: project.metrics ?? [],
        events: project.events ?? [],
    };
}

// A declaration in plain words.
export function describeDeclaration(project: string, declaration: Declaration): string {
    const held = [...declaration.verbs.map((declared) => declared.verb.toLowerCase()), 'explain'];
    let words = plain(project) + ' holds ' + held.join(', ') + '.\n';
    for(const declared of declaration.verbs) {
        words += '\n' + declared.verb.toLowerCase() + ' runs, in order:\n';
        if(declared.steps.length === 0) {
            words += '  no steps\n';
        }
        words += describeSteps(declared.steps);
    }
    words += '\nToolchains it needs:\n';
    if(declaration.toolchains.size === 0) {
        words += '  none\n';
    }
    for(const name of [...declaration.toolchains.keys()].sort(compareCodePoints)) {
        words += '  ' + plain(name) + ' ' + plain(declaration.toolchains.get(name) ?? '') + '\n';
    }
    words += '\nInputs it reads:\n';
    for(const input of declaration.inputs) {
        words += '  ' + plain(input) + '\n';
    }
    words += '\nMetrics it measures:\n';
    if(declaration.metrics.length === 0) {
        words += '  none\n';
    }
    for(const metric of declaration.metrics) {
        words += '  ' + plain(metric.name) + ', in ' + plain(metric.unit) + ', ' + metric.better.toLowerCase() + ' is better\n';
    }
    words += '\nEvents it prints:\n';
    if(declaration.events.length === 0) {
        words += '  none\n';
    }
    for(const event of declaration.events) {
        words += '  ' + plain(event.name) + ': ' + event.fields.map((field) => plain(field.name) + ' ' + field.type).join(', ') + '\n';
    }
    return words;
}

// Each step in the order it runs, its phase, its name and, where the project gives one, what it does, the
// descriptions lined up after the longest name.
export function describeSteps(steps: ReadonlyArray<DeclaredStep>): string {
    let nameWidth = 0;
    for(const step of steps) {
        nameWidth = Math.max(nameWidth, [...plain(step.name)].length);
    }
    let words = '';
    for(const step of steps) {
        const phase = phaseColumn(step.phase);
        if(step.description === undefined) {
            words += '  ' + phase + ' ' + plain(step.name) + '\n';
            continue;
        }
        const name = plain(step.name);
        words += '  ' + phase + ' ' + name + ' '.repeat(Math.max(0, nameWidth - [...name].length)) + '  ' + plain(step.description) + '\n';
    }
    return words;
}

function phaseColumn(phase: Phase): string {
    return phase.padEnd(10);
}

// Reads the record at path, a file of plain lines or a log holding frames, and says it in plain words, readable false
// when it doesn't read, having said why. It is handed no exit code, so the outcome is the record's own End, and no
// event declaration, since it says what a record holds rather than judging it for a runner.
export function explainRecordAt(path: string, workingDirectory: string): { readonly words: string; readonly readable: boolean } {
    const full = NodePath.isAbsolute(path) ? path : NodePath.join(workingDirectory, path);
    let bytes: Uint8Array;
    try {
        bytes = NodeFileSystem.readFileSync(full);
    }
    catch(error) {
        return { words: 'The record ' + JSON.stringify(path) + " can't be read: " + causeOf(error) + '.\n', readable: false };
    }
    const result = isLog(bytes) ? readLog(bytes, {}) : readFile(bytes, {});
    if(result.answer === 'Refused') {
        return { words: describeRefusal(path, result.refusal), readable: false };
    }
    return { words: describeRead(result), readable: true };
}

// Tells a log from a file: a log holds frame lines, and a file's every line is a JSON object.
function isLog(bytes: Uint8Array): boolean {
    const text = new TextDecoder().decode(bytes);
    return text.split('\n').some((line) => line.startsWith('steward-record:') || line.startsWith('steward-record-end:'));
}

// Each reason a record is refused for in words, so a person learns why without the contract open beside them.
const refusalWords: ReadonlyMap<Reason, string> = new Map<Reason, string>([
    ['LineTooLong', 'a frame line is longer than any runner keeps'],
    ['FrameMalformed', "a frame line doesn't parse"],
    ['PieceMissing', "an object's pieces stopped before its last"],
    ['PieceOutOfOrder', 'a frame came out of order'],
    ['EndLineRepeated', 'the record ended twice'],
    ['ObjectTooLarge', 'an object is cut into more pieces than a record allows'],
    ['EndLineMissing', 'the log ended with no end line, so the record was cut off'],
    ['CountDisagrees', 'the end line counts another number of objects than arrived'],
    ['HashDisagrees', "the end line's sha256 isn't the record's"],
    ['NotJson', "an object isn't JSON"],
    ['TypeUnknown', "an object's type isn't one the contract knows"],
    ['VersionUnknown', "the record is of a format or version this reader doesn't know"],
    ['FieldMissing', 'an object lacks a field it needs'],
    ['FieldWrongType', 'a field holds another type than it takes'],
    ['ValueNotInSet', 'a field holds a value outside its set'],
    ['FieldPastBound', "a field, or a type's objects, is past its bound"],
    ['FieldUnknown', "an object holds a field its type doesn't list"],
    ['FirstNotBegin', "the record doesn't start with Begin, or starts twice"],
    ['ObjectMisplaced', 'an object is where its type may not be'],
    ['StepOverlaps', 'a step started while another was open'],
    ['StepNotStarted', 'a step ended that never started'],
    ['StepRepeated', 'a step started or ended twice'],
    ['StepUnknown', 'an object names a step the record never started'],
    ['EventUndeclared', "an event doesn't match its declaration"],
]);

function describeRefusal(path: string, refusal: Refusal): string {
    let words = 'The record ' + JSON.stringify(path) + " doesn't read, so it is no record: " + (refusalWords.get(refusal.reason) ?? refusal.reason) + ' (' + refusal.reason;
    if(refusal.line > 0) {
        words += ', line ' + String(refusal.line);
    }
    if(refusal.object > 0) {
        words += ', object ' + String(refusal.object);
    }
    if(refusal.field !== undefined) {
        words += ', field ' + plain(refusal.field);
    }
    return words + '). ' + String(refusal.early) + ' objects read before it.\n';
}

// Each note a reader adds, in words.
const noteWords: ReadonlyMap<NoteKind, string> = new Map<NoteKind, string>([
    ['EndMissing', 'the record has no End, so the steward stopped before it finished'],
    ['StepNeverEnded', 'a step started and never ended'],
    ['FailureNotSaid', 'a step failed and no Failure says why'],
    ['ExitUnknown', "the exit code is outside the contract's table"],
    ['RecordSaysFailed', 'the record says it failed, whatever the exit said'],
    ['EndDisagreesWithExit', "the record's End names another outcome than the exit"],
]);

// A record that read, in plain words: what ran, what failed and why, what was measured.
function describeRead(result: ReadResult): string {
    let begin: Begin | undefined;
    let end: End | undefined;
    const failures: Failure[] = [];
    const findings: Finding[] = [];
    const metrics: Metric[] = [];
    const artifacts: Artifact[] = [];
    let landing: Landing | undefined;
    const started = new Map<string, Phase>();
    const stepOrder: string[] = [];
    const ended = new Map<string, StepEnded>();
    for(const read of result.objects) {
        const object = read.object;
        switch(object.type) {
            case 'Begin':
                begin = object;
                break;
            case 'End':
                end = object;
                break;
            case 'StepStarted':
                started.set(object.name, object.phase);
                stepOrder.push(object.name);
                break;
            case 'StepEnded':
                if(!started.has(object.name)) {
                    stepOrder.push(object.name);
                }
                ended.set(object.name, object);
                break;
            case 'Failure':
                failures.push(object);
                break;
            case 'Finding':
                findings.push(object);
                break;
            case 'Metric':
                metrics.push(object);
                break;
            case 'Artifact':
                artifacts.push(object);
                break;
            case 'Landing':
                landing = object;
                break;
            default:
                break;
        }
    }

    let words = (begin?.verb ?? 'Verify') + ' of ' + plain(begin?.project ?? '');
    if(begin?.commit !== undefined) {
        words += ' at ' + begin.commit;
    }
    words += ': ' + result.outcome;
    if(end !== undefined) {
        words += ' in ' + end.seconds.toFixed(1) + 's';
    }
    words += '.\n';

    if(stepOrder.length > 0) {
        words += '\nSteps:\n';
    }
    for(const name of stepOrder) {
        const stepEnded = ended.get(name);
        if(stepEnded === undefined) {
            words += '  ' + plain(name) + ' (' + (started.get(name) ?? '') + '): started, never ended\n';
        }
        else if(stepEnded.outcome === 'Skipped') {
            words += '  ' + plain(name) + ' (' + stepEnded.phase + '): Skipped, not judged' + (stepEnded.reason !== undefined ? ': ' + plain(stepEnded.reason) : '') + '\n';
        }
        else {
            words += '  ' + plain(name) + ' (' + stepEnded.phase + '): ' + stepEnded.outcome + ' in ' + stepEnded.seconds.toFixed(1) + 's\n';
        }
    }

    if(failures.length > 0) {
        words += '\nWhat failed, and why:\n';
    }
    for(const failure of failures) {
        words += '  ' + plain(failure.step) + ': ' + plain(failure.message) + '\n';
        if(failure.where !== undefined) {
            words += '    in ' + plain(failure.where) + '\n';
        }
        if(failure.test !== undefined) {
            words += '    test ' + plain(failure.test) + '\n';
        }
        if(failure.file !== undefined) {
            words += '    at ' + plain(failure.file) + (failure.line !== undefined ? ':' + String(failure.line) : '') + '\n';
        }
        for(const line of failure.lines ?? []) {
            words += '    | ' + plain(line) + '\n';
        }
        if(failure.rerun !== undefined) {
            words += '    rerun it alone: ' + plain(failure.rerun) + '\n';
        }
    }

    if(findings.length > 0) {
        words += '\nFindings:\n';
    }
    for(const finding of findings) {
        let place = plain(finding.file);
        if(finding.line !== undefined) {
            place += ':' + String(finding.line);
            if(finding.column !== undefined) {
                place += ':' + String(finding.column);
            }
        }
        words += '  ' + place + ' ' + plain(finding.rule) + ': ' + plain(finding.message) + ' (' + plain(finding.step) + ')\n';
    }

    if(metrics.length > 0) {
        words += '\nMeasured:\n';
    }
    for(const metric of metrics) {
        if(metric.value !== undefined) {
            words += '  ' + plain(metric.name) + ': ' + String(metric.value) + ' ' + plain(metric.unit) + ', ' + metric.better.toLowerCase() + ' is better\n';
            continue;
        }
        words += '  ' + plain(metric.name) + ': not taken, ' + metric.measured + '\n';
    }

    if(artifacts.length > 0) {
        words += '\nMade:\n';
    }
    for(const artifact of artifacts) {
        words += '  ' + plain(artifact.name) + ', ' + String(artifact.bytes) + ' bytes, sha256 ' + artifact.sha256;
        if(artifact.where !== undefined) {
            words += ', published to ' + plain(artifact.where);
        }
        words += '\n';
    }
    if(landing !== undefined) {
        words += '\nIt lands the tree ' + landing.tree + ': ' + plain(landing.message) + '\n';
    }

    if(result.answer === 'Read' && result.notes.length > 0) {
        words += '\nNotes:\n';
        for(const note of result.notes) {
            words += '  ' + (noteWords.get(note.kind) ?? note.kind) + (note.step !== undefined ? ': ' + plain(note.step) : '') + '\n';
        }
    }
    return words;
}
