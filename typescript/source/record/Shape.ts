// The shape of every object, as Record.md's tables give it. A reader checks each field in its table's order,
// missing, then wrong type, then outside its set, then past its bound, and stops at the first that fails, so every
// implementation names the same one.

import type { JsonNode, JsonObject } from './Json.ts';
import { isFiniteNumber, isIntegerLiteral, memberOf, numberValue } from './Json.ts';
import type { ObjectType } from './Objects.ts';
import type { Reason } from './Reasons.ts';

export const TextBound = 400;
export const MessageBound = 4000;
export const WhyBound = 200;
export const LinesBound = 30;
const eventFieldsBound = 16;
const declaredEventsBound = 32;
export const BaselineBound = 65536;
// The largest count a record holds, 2^53 - 1, the largest whole number a 64-bit float holds exactly.
export const MaximumCount = 9007199254740991;
export const StewardRecordFormat = 'StewardRecord';
export const StewardRecordVersion = 1;

// How many objects of a type a record may hold.
export const ObjectCountBounds: ReadonlyMap<ObjectType, number> = new Map<ObjectType, number>([
    ['Failure', 400],
    ['Finding', 10000],
    ['UnitEnded', 100000],
]);

// The first reason a reader or a writer met, and where. path is the field the reason is about, when it is about
// one; line is the log's line for a reason about frames, and objectNumber the object's for a reason about an
// object, zero naming none.
export interface Problem {
    readonly reason: Reason;
    readonly path?: string;
    line: number;
    objectNumber: number;
}

export function fieldProblem(reason: Reason, path: string): Problem {
    return { reason: reason, path: path, line: 0, objectNumber: 0 };
}

export function plainProblem(reason: Reason): Problem {
    return { reason: reason, line: 0, objectNumber: 0 };
}

// What a field may hold.
type Kind =
    | { readonly form: 'Text'; readonly bound: number; readonly valid?: (text: string) => boolean }
    | { readonly form: 'Seconds' }
    | { readonly form: 'FiniteNumber' }
    | { readonly form: 'Count'; readonly minimum: number }
    | { readonly form: 'Hex'; readonly length: number }
    | { readonly form: 'Enumeration'; readonly members: ReadonlyArray<string> }
    | { readonly form: 'TrueOnly' }
    | { readonly form: 'Format' }
    | { readonly form: 'Version' }
    | { readonly form: 'AnyJson' }
    | { readonly form: 'EventFieldValue' }
    | { readonly form: 'Array'; readonly item: Kind; readonly bound: number }
    | { readonly form: 'Map'; readonly key: Kind; readonly item: Kind; readonly bound: number }
    | ShapeKind;

interface ShapeKind {
    readonly form: 'Shape';
    // In the table's order.
    readonly fields: ReadonlyArray<Field>;
    // What lies between a shape's fields once each has passed alone.
    readonly relation?: (object: JsonObject, path: string) => Problem | undefined;
}

// Required, optional, or dependent: a field whose presence another field's value decides, checked by that
// field's after.
type Presence = 'Required' | 'Optional' | 'Dependent';

interface Field {
    readonly name: string;
    readonly kind: Kind;
    readonly presence: Presence;
    // Checks what depends on this field, right after it passes.
    readonly after?: (object: JsonObject, path: string) => Problem | undefined;
}

function required(name: string, kind: Kind): Field {
    return { name: name, kind: kind, presence: 'Required' };
}

function optional(name: string, kind: Kind): Field {
    return { name: name, kind: kind, presence: 'Optional' };
}

function textKind(bound: number): Kind {
    return { form: 'Text', bound: bound };
}

function grammarKind(valid: (text: string) => boolean): Kind {
    return { form: 'Text', bound: TextBound, valid: valid };
}

function enumerationKind(...members: string[]): Kind {
    return { form: 'Enumeration', members: members };
}

function arrayKind(item: Kind, bound: number): Kind {
    return { form: 'Array', item: item, bound: bound };
}

function mapKind(key: Kind, item: Kind, bound: number): Kind {
    return { form: 'Map', key: key, item: item, bound: bound };
}

function shapeKind(...fields: Field[]): ShapeKind {
    return { form: 'Shape', fields: fields };
}

const eventNamePattern = /^[A-Z][A-Za-z0-9]{0,63}$/u;
const eventFieldNamePattern = /^[a-z][A-Za-z0-9]{0,63}$/u;

const plainText = textKind(TextBound);
const messageText = textKind(MessageBound);
const lineKind = grammarKind(isLine);
const secondsKind: Kind = { form: 'Seconds' };
const countKind: Kind = { form: 'Count', minimum: 0 };
const countFromOneKind: Kind = { form: 'Count', minimum: 1 };
const commitKind: Kind = { form: 'Hex', length: 40 };
const sha256Kind: Kind = { form: 'Hex', length: 64 };
const relativePathKind = grammarKind(isRelativePath);
const fileNameKind = grammarKind(isFileName);
const eventNameKind = grammarKind(function (text) {
    return eventNamePattern.test(text);
});
const eventFieldKind = grammarKind(function (text) {
    return eventFieldNamePattern.test(text);
});
const phaseKind = enumerationKind('Prepare', 'Preflight', 'Build', 'Check', 'Test', 'Measure', 'Package', 'Publish', 'Deploy');
const stepOutcomeKind = enumerationKind('Passed', 'Failed', 'Skipped', 'Replayed');
const betterKind = enumerationKind('Lower', 'Higher');
const textToText = mapKind(plainText, plainText, 0);

// Every type's fields, in its table's order.
const objectShapes: ReadonlyMap<string, ShapeKind> = new Map<string, ShapeKind>([
    [
        'Begin',
        shapeKind(
            required('format', { form: 'Format' }),
            required('version', { form: 'Version' }),
            required('verb', enumerationKind('Verify', 'Measure', 'Release', 'Generate', 'Explain')),
            required('project', plainText),
            optional('commit', commitKind),
        ),
    ],
    [
        'Machine',
        shapeKind(
            optional('model', plainText),
            optional('chip', plainText),
            optional('cores', countKind),
            optional('memoryBytes', countKind),
            optional('os', plainText),
            optional('osVersion', plainText),
            optional('load', secondsKind),
            optional('toolchains', textToText),
        ),
    ],
    ['StepStarted', shapeKind(required('name', plainText), required('phase', phaseKind))],
    [
        'StepEnded',
        shapeKind(
            required('name', plainText),
            required('phase', phaseKind),
            { name: 'outcome', kind: stepOutcomeKind, presence: 'Required', after: stepReasonAsOutcome },
            required('seconds', secondsKind),
            optional(
                'parts',
                arrayKind(
                    shapeKind(required('name', plainText), required('seconds', secondsKind), optional('beside', { form: 'TrueOnly' })),
                    0,
                ),
            ),
            { name: 'reason', kind: lineKind, presence: 'Dependent' },
        ),
    ],
    [
        'UnitEnded',
        shapeKind(
            required('step', plainText),
            required('name', plainText),
            required('outcome', stepOutcomeKind),
            required('seconds', secondsKind),
            optional('why', textKind(WhyBound)),
            optional('shard', {
                form: 'Shape',
                fields: [required('index', countFromOneKind), required('of', countFromOneKind)],
                relation: shardIndexWithinItsCount,
            }),
            optional('slowest', shapeKind(required('name', plainText), required('seconds', secondsKind))),
        ),
    ],
    ['Count', shapeKind(required('name', plainText), required('value', countKind), optional('step', plainText))],
    [
        'Metric',
        shapeKind(
            required('name', plainText),
            { name: 'value', kind: { form: 'FiniteNumber' }, presence: 'Dependent' },
            required('unit', plainText),
            required('better', betterKind),
            { name: 'measured', kind: enumerationKind('Measured', 'Unchanged', 'NotQuiet'), presence: 'Required', after: metricValueAsMeasured },
        ),
    ],
    [
        'Finding',
        shapeKind(
            required('step', plainText),
            required('file', relativePathKind),
            optional('line', countFromOneKind),
            optional('column', countFromOneKind),
            required('rule', plainText),
            required('message', messageText),
        ),
    ],
    [
        'Failure',
        shapeKind(
            required('step', plainText),
            optional('where', plainText),
            optional('test', plainText),
            optional('file', relativePathKind),
            optional('line', countFromOneKind),
            required('message', messageText),
            optional('lines', arrayKind(plainText, LinesBound)),
            optional('rerun', plainText),
        ),
    ],
    [
        'Artifact',
        shapeKind(
            required('step', plainText),
            required('name', fileNameKind),
            required('bytes', countKind),
            required('sha256', sha256Kind),
            optional('where', plainText),
        ),
    ],
    // Baseline's bound is on the whole object's text, so checkObjectShape holds it, right after `value`.
    ['Baseline', shapeKind(required('value', { form: 'AnyJson' }))],
    [
        'Event',
        shapeKind(required('name', eventNameKind), required('fields', mapKind(eventFieldKind, { form: 'EventFieldValue' }, eventFieldsBound))),
    ],
    [
        'Declaration',
        shapeKind(
            required(
                'verbs',
                mapKind(
                    enumerationKind('Verify', 'Measure', 'Release', 'Generate'),
                    shapeKind(
                        required(
                            'steps',
                            arrayKind(
                                shapeKind(required('name', plainText), required('phase', phaseKind), optional('description', plainText)),
                                0,
                            ),
                        ),
                    ),
                    0,
                ),
            ),
            required('toolchains', textToText),
            required('inputs', arrayKind(plainText, 0)),
            required('metrics', arrayKind(shapeKind(required('name', plainText), required('unit', plainText), required('better', betterKind)), 0)),
            required(
                'events',
                mapKind(eventNameKind, mapKind(eventFieldKind, enumerationKind('String', 'Number', 'Boolean'), eventFieldsBound), declaredEventsBound),
            ),
        ),
    ],
    ['Landing', shapeKind(required('tree', commitKind), required('message', messageText))],
    [
        'End',
        shapeKind(
            { name: 'outcome', kind: enumerationKind('Passed', 'Failed', 'Refused', 'NotNow', 'TimedOut'), presence: 'Required', after: endReasonAsOutcome },
            required('seconds', secondsKind),
            { name: 'reason', kind: messageText, presence: 'Dependent' },
        ),
    ],
]);

// The object types, so a `type` read from text is known to be one only once it is found here.
const objectTypes: ReadonlyArray<ObjectType> = [
    'Begin',
    'Machine',
    'StepStarted',
    'StepEnded',
    'UnitEnded',
    'Count',
    'Metric',
    'Finding',
    'Failure',
    'Artifact',
    'Baseline',
    'Event',
    'Declaration',
    'Landing',
    'End',
];

// An object's type and the first reason its shape fails, if any. textLength is the object's text in bytes, since
// a Baseline's bound is on its whole text.
export function checkObjectShape(
    object: JsonObject,
    textLength: number,
): { readonly objectType: ObjectType; readonly problem: undefined } | { readonly objectType: undefined; readonly problem: Problem } {
    const typeNode = memberOf(object, 'type');
    const objectType = typeNode?.kind === 'String' ? objectTypes.find((known) => known === typeNode.value) : undefined;
    const shape = objectType === undefined ? undefined : objectShapes.get(objectType);
    if(objectType === undefined || shape === undefined) {
        return { objectType: undefined, problem: fieldProblem('TypeUnknown', 'type') };
    }
    if(objectType === 'Baseline' && memberOf(object, 'value') !== undefined && textLength > BaselineBound) {
        // Value is Baseline's only field and holds any JSON, so its bound is the first thing that can fail.
        return { objectType: undefined, problem: fieldProblem('FieldPastBound', 'value') };
    }
    const problem = checkShape(shape, object, '', true);
    if(problem !== undefined) {
        return { objectType: undefined, problem: problem };
    }
    return { objectType: objectType, problem: undefined };
}

// Checks an object's listed fields in their table's order, then what lies between them, then every field it
// doesn't list in the order the object's text holds them.
function checkShape(shape: ShapeKind, object: JsonObject, path: string, topLevel: boolean): Problem | undefined {
    for(const listed of shape.fields) {
        if(listed.presence === 'Dependent') {
            continue;
        }
        const fieldPath = joinPath(path, listed.name);
        const value = memberOf(object, listed.name);
        if(value === undefined) {
            if(listed.presence === 'Required') {
                return fieldProblem('FieldMissing', fieldPath);
            }
        }
        else {
            const problem = checkValue(listed.kind, value, fieldPath);
            if(problem !== undefined) {
                return problem;
            }
        }
        if(listed.after !== undefined) {
            const problem = listed.after(object, path);
            if(problem !== undefined) {
                return problem;
            }
        }
    }
    if(shape.relation !== undefined) {
        const problem = shape.relation(object, path);
        if(problem !== undefined) {
            return problem;
        }
    }
    for(const member of object.members) {
        if(topLevel && member.key === 'type') {
            continue;
        }
        if(!shape.fields.some((listed) => listed.name === member.key)) {
            return fieldProblem('FieldUnknown', joinPath(path, member.key));
        }
    }
    return undefined;
}

// Checks one value against its kind. A container's own type and bound come before the values it holds, and those
// are checked the same way in the order it holds them.
function checkValue(expected: Kind, value: JsonNode, path: string): Problem | undefined {
    switch(expected.form) {
        case 'Text':
            if(value.kind !== 'String') {
                return fieldProblem('FieldWrongType', path);
            }
            if(expected.valid !== undefined && !expected.valid(value.value)) {
                return fieldProblem('ValueNotInSet', path);
            }
            if(codePointCount(value.value) > expected.bound) {
                return fieldProblem('FieldPastBound', path);
            }
            return undefined;
        case 'Seconds':
            if(value.kind !== 'Number') {
                return fieldProblem('FieldWrongType', path);
            }
            if(!isFiniteNumber(value) || numberValue(value) < 0) {
                return fieldProblem('ValueNotInSet', path);
            }
            return undefined;
        case 'FiniteNumber':
            if(value.kind !== 'Number') {
                return fieldProblem('FieldWrongType', path);
            }
            if(!isFiniteNumber(value)) {
                return fieldProblem('ValueNotInSet', path);
            }
            return undefined;
        case 'Count':
            if(value.kind !== 'Number' || !isIntegerLiteral(value)) {
                return fieldProblem('FieldWrongType', path);
            }
            if(countValue(value.literal, expected.minimum) === undefined) {
                return fieldProblem('ValueNotInSet', path);
            }
            return undefined;
        case 'Hex':
            if(value.kind !== 'String') {
                return fieldProblem('FieldWrongType', path);
            }
            if(!isLowercaseHex(value.value, expected.length)) {
                return fieldProblem('ValueNotInSet', path);
            }
            return undefined;
        case 'Enumeration':
            if(value.kind !== 'String') {
                return fieldProblem('FieldWrongType', path);
            }
            if(!expected.members.includes(value.value)) {
                return fieldProblem('ValueNotInSet', path);
            }
            return undefined;
        case 'TrueOnly':
            if(value.kind !== 'Boolean') {
                return fieldProblem('FieldWrongType', path);
            }
            if(!value.value) {
                return fieldProblem('ValueNotInSet', path);
            }
            return undefined;
        case 'Format':
            if(value.kind !== 'String') {
                return fieldProblem('FieldWrongType', path);
            }
            if(value.value !== StewardRecordFormat) {
                return fieldProblem('VersionUnknown', path);
            }
            return undefined;
        case 'Version':
            if(value.kind !== 'Number' || !isIntegerLiteral(value)) {
                return fieldProblem('FieldWrongType', path);
            }
            if(value.literal !== String(StewardRecordVersion)) {
                return fieldProblem('VersionUnknown', path);
            }
            return undefined;
        case 'AnyJson':
            return undefined;
        case 'EventFieldValue':
            switch(value.kind) {
                case 'String':
                    if(codePointCount(value.value) > TextBound) {
                        return fieldProblem('FieldPastBound', path);
                    }
                    return undefined;
                case 'Number':
                    if(!isFiniteNumber(value)) {
                        return fieldProblem('ValueNotInSet', path);
                    }
                    return undefined;
                case 'Boolean':
                    return undefined;
                default:
                    return fieldProblem('FieldWrongType', path);
            }
        case 'Array': {
            if(value.kind !== 'Array') {
                return fieldProblem('FieldWrongType', path);
            }
            if(expected.bound > 0 && value.items.length > expected.bound) {
                return fieldProblem('FieldPastBound', path);
            }
            for(const [index, item] of value.items.entries()) {
                const problem = checkValue(expected.item, item, joinPath(path, String(index)));
                if(problem !== undefined) {
                    return problem;
                }
            }
            return undefined;
        }
        case 'Map': {
            if(value.kind !== 'Object') {
                return fieldProblem('FieldWrongType', path);
            }
            if(expected.bound > 0 && value.members.length > expected.bound) {
                return fieldProblem('FieldPastBound', path);
            }
            for(const member of value.members) {
                const memberPath = joinPath(path, member.key);
                // A key is text, checked as its key kind at its own path, before the value under it.
                const keyProblem = checkValue(expected.key, { kind: 'String', value: member.key, start: 0, end: 0 }, memberPath);
                if(keyProblem !== undefined) {
                    return keyProblem;
                }
                const valueProblem = checkValue(expected.item, member.value, memberPath);
                if(valueProblem !== undefined) {
                    return valueProblem;
                }
            }
            return undefined;
        }
        case 'Shape':
            if(value.kind !== 'Object') {
                return fieldProblem('FieldWrongType', path);
            }
            return checkShape(expected, value, path, false);
    }
}

// A count written as digits alone, or undefined for a minus sign, a value under minimum, or one past the largest
// count a 64-bit float holds exactly. The digits are compared as text before they become a number, so a literal
// past what a float holds is never rounded into range.
export function countValue(literal: string, minimum: number): number | undefined {
    if(!/^[0-9]+$/u.test(literal)) {
        return undefined;
    }
    const digits = literal.replace(/^0+(?=[0-9])/u, '');
    const largest = String(MaximumCount);
    if(digits.length > largest.length || (digits.length === largest.length && digits > largest)) {
        return undefined;
    }
    const value = Number(digits);
    if(value < minimum) {
        return undefined;
    }
    return value;
}

// Holds a shard's index to at most its count, once both have passed alone.
function shardIndexWithinItsCount(object: JsonObject, path: string): Problem | undefined {
    const index = memberOf(object, 'index');
    const of = memberOf(object, 'of');
    if(index?.kind !== 'Number' || of?.kind !== 'Number') {
        return undefined;
    }
    const indexValue = countValue(index.literal, 1);
    const ofValue = countValue(of.literal, 1);
    if(indexValue !== undefined && ofValue !== undefined && indexValue > ofValue) {
        return fieldProblem('ValueNotInSet', joinPath(path, 'index'));
    }
    return undefined;
}

// Checks a metric's value right after `measured`, which decides whether it is there.
function metricValueAsMeasured(object: JsonObject, path: string): Problem | undefined {
    const valuePath = joinPath(path, 'value');
    const value = memberOf(object, 'value');
    const measured = memberOf(object, 'measured');
    if(measured?.kind !== 'String' || measured.value !== 'Measured') {
        if(value !== undefined) {
            return fieldProblem('FieldUnknown', valuePath);
        }
        return undefined;
    }
    if(value === undefined) {
        return fieldProblem('FieldMissing', valuePath);
    }
    return checkValue({ form: 'FiniteNumber' }, value, valuePath);
}

// Checks an End's reason right after `outcome`, which decides whether it is there: a run that judged nothing
// (Refused, NotNow, TimedOut) says why, and one that judged has its Failures instead.
function endReasonAsOutcome(object: JsonObject, path: string): Problem | undefined {
    const reasonPath = joinPath(path, 'reason');
    const reason = memberOf(object, 'reason');
    const outcome = memberOf(object, 'outcome');
    const judgedNothing = outcome?.kind === 'String' && (outcome.value === 'Refused' || outcome.value === 'NotNow' || outcome.value === 'TimedOut');
    if(judgedNothing) {
        if(reason === undefined) {
            return fieldProblem('FieldMissing', reasonPath);
        }
        return checkValue(messageText, reason, reasonPath);
    }
    if(reason !== undefined) {
        return fieldProblem('FieldUnknown', reasonPath);
    }
    return undefined;
}

// Checks a step's reason right after `outcome`, which decides whether it may be there: only a Skipped step says why
// it didn't run.
function stepReasonAsOutcome(object: JsonObject, path: string): Problem | undefined {
    const reasonPath = joinPath(path, 'reason');
    const reason = memberOf(object, 'reason');
    if(reason === undefined) {
        return undefined;
    }
    const outcome = memberOf(object, 'outcome');
    if(outcome?.kind !== 'String' || outcome.value !== 'Skipped') {
        return fieldProblem('FieldUnknown', reasonPath);
    }
    return checkValue(lineKind, reason, reasonPath);
}

// A run of the characters a line may not hold: Unicode's control (Cc), format (Cf), line separator (Zl) and
// paragraph separator (Zp) characters, so no newline, tab, zero-width character or direction override.
export const NotOnALine = /[\p{Cc}\p{Cf}\p{Zl}\p{Zp}]+/u;

// Holds text to one line, as a `line` field is held.
export function isLine(text: string): boolean {
    return !NotOnALine.test(text);
}

// Names a field inside another, keys and array indices joined by dots.
export function joinPath(path: string, key: string): string {
    if(path === '') {
        return key;
    }
    return path + '.' + key;
}

// How many Unicode code points text holds, the unit every bound counts in.
export function codePointCount(text: string): number {
    let count = 0;
    for(let index = 0; index < text.length; index++) {
        const unit = text.charCodeAt(index);
        // A high surrogate followed by a low one is one code point, written as two units.
        if(unit >= 0xd800 && unit <= 0xdbff) {
            const next = text.charCodeAt(index + 1);
            if(next >= 0xdc00 && next <= 0xdfff) {
                index++;
            }
        }
        count++;
    }
    return count;
}

// Holds a path to naming a file under the project's root: no leading slash or drive letter, no backslash, and no
// segment that is empty, `.` or `..`.
export function isRelativePath(path: string): boolean {
    if(path.startsWith('/') || path.includes('\\') || hasDriveLetter(path)) {
        return false;
    }
    for(const segment of path.split('/')) {
        if(segment === '' || segment === '.' || segment === '..') {
            return false;
        }
    }
    return true;
}

function hasDriveLetter(path: string): boolean {
    return /^[A-Za-z]:/u.test(path);
}

// Holds a name to one file: no slash or backslash, and not `.` or `..`.
export function isFileName(name: string): boolean {
    return !name.includes('/') && !name.includes('\\') && name !== '.' && name !== '..';
}

export function isLowercaseHex(text: string, length: number): boolean {
    return text.length === length && /^[0-9a-f]*$/u.test(text);
}
