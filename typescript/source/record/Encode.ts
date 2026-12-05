// The writer encodes each object itself rather than through JSON.stringify, so the fields come out in their
// table's order and every text is held to its bound on the way, shortened and saying so.

import { parseJson } from './Json.ts';
import type { RecordObject } from './Objects.ts';
import { relativeToRoots } from './Roots.ts';
import type { Problem } from './Shape.ts';
import {
    codePointCount,
    fieldProblem,
    joinPath,
    LinesBound,
    MaximumCount,
    MessageBound,
    NotOnALine,
    plainProblem,
    StewardRecordFormat,
    StewardRecordVersion,
    TextBound,
    WhyBound,
} from './Shape.ts';

// Gathers the first field that can't be written at all, such as a number no JSON holds, and takes the roots it is
// handed out of every free text it writes.
class Encoder {
    problem: Problem | undefined = undefined;
    readonly roots: ReadonlyArray<string>;

    constructor(roots: ReadonlyArray<string>) {
        this.roots = roots;
    }

    // Readies free text for its field: each root taken out first, so a path is never cut in the middle, then held
    // to its bound.
    free(value: string, bound: number): string {
        return shorten(relativeToRoots(value, this.roots), bound);
    }

    // Readies free text for a `line` field: the roots taken out, then put on one line, then held to its bound.
    line(value: string, bound: number): string {
        return shorten(oneLine(relativeToRoots(value, this.roots)), bound);
    }

    fail(problem: Problem): void {
        if(this.problem === undefined) {
            this.problem = problem;
        }
    }
}

class ObjectBuilder {
    readonly encoder: Encoder;
    readonly path: string;
    text = '{';
    members = 0;

    constructor(encoder: Encoder, path: string) {
        this.encoder = encoder;
        this.path = path;
    }

    close(): string {
        return this.text + '}';
    }

    key(name: string): void {
        if(this.members > 0) {
            this.text += ',';
        }
        this.members++;
        this.text += jsonString(name) + ':';
    }

    // Free text, with the roots taken out and shortened to its bound.
    freeText(name: string, value: string, bound: number): void {
        this.key(name);
        this.text += jsonString(this.encoder.free(value, bound));
    }

    optionalFreeText(name: string, value: string | undefined, bound: number): void {
        if(value !== undefined) {
            this.freeText(name, value, bound);
        }
    }

    // Free text on one line, with the roots taken out and shortened to its bound.
    optionalLine(name: string, value: string | undefined, bound: number): void {
        if(value !== undefined) {
            this.key(name);
            this.text += jsonString(this.encoder.line(value, bound));
        }
    }

    // Text held to a grammar or a closed set, such as a path or a phase, as it was given. Cutting it would make it
    // name something else, so the reader's check refuses it instead when it doesn't fit.
    exact(name: string, value: string): void {
        this.key(name);
        this.text += jsonString(value);
    }

    optionalExact(name: string, value: string | undefined): void {
        if(value !== undefined) {
            this.exact(name, value);
        }
    }

    count(name: string, value: number): void {
        this.key(name);
        const path = joinPath(this.path, name);
        if(!Number.isInteger(value)) {
            this.encoder.fail(fieldProblem('FieldWrongType', path));
            this.text += '0';
            return;
        }
        if(value < 0 || value > MaximumCount) {
            this.encoder.fail(fieldProblem('ValueNotInSet', path));
            this.text += '0';
            return;
        }
        this.text += String(value);
    }

    optionalCount(name: string, value: number | undefined): void {
        if(value !== undefined) {
            this.count(name, value);
        }
    }

    number(name: string, value: number): void {
        this.key(name);
        this.text += this.numberText(value, joinPath(this.path, name));
    }

    optionalNumber(name: string, value: number | undefined): void {
        if(value !== undefined) {
            this.number(name, value);
        }
    }

    // A finite number as JSON writes it, and a number JSON can't hold recorded as outside its field's set, the
    // reason a reader gives for one past what a 64-bit float holds.
    numberText(value: number, path: string): string {
        if(!Number.isFinite(value)) {
            this.encoder.fail(fieldProblem('ValueNotInSet', path));
            return '0';
        }
        return JSON.stringify(value);
    }

    child(name: string): ObjectBuilder {
        return new ObjectBuilder(this.encoder, joinPath(this.path, name));
    }

    nested(name: string, child: ObjectBuilder): void {
        this.key(name);
        this.text += child.close();
    }

    // An array of objects, each built by item at its own path.
    objects<Item>(name: string, items: ReadonlyArray<Item>, item: (value: Item, child: ObjectBuilder) => void): void {
        this.key(name);
        this.text += '[';
        for(const [index, value] of items.entries()) {
            if(index > 0) {
                this.text += ',';
            }
            const child = new ObjectBuilder(this.encoder, joinPath(joinPath(this.path, name), String(index)));
            item(value, child);
            this.text += child.close();
        }
        this.text += ']';
    }

    texts(name: string, values: ReadonlyArray<string>, bound: number): void {
        this.key(name);
        this.text += '[' + values.map((value) => jsonString(this.encoder.free(value, bound))).join(',') + ']';
    }

    // An object of text to text, keys in code point order so the same map is always the same text.
    textMap(name: string, values: ReadonlyMap<string, string>): void {
        const child = this.child(name);
        for(const key of [...values.keys()].sort(compareCodePoints)) {
            child.freeText(this.encoder.free(key, TextBound), values.get(key) ?? '', TextBound);
        }
        this.nested(name, child);
    }

    // JSON text written as it is, already compact.
    raw(name: string, json: string): void {
        this.key(name);
        this.text += json;
    }
}

// Orders text by its code points, as UTF-8's bytes order it, so every implementation sorts a map's keys alike.
export function compareCodePoints(first: string, second: string): number {
    const firstPoints = [...first];
    const secondPoints = [...second];
    const length = Math.min(firstPoints.length, secondPoints.length);
    for(let index = 0; index < length; index++) {
        const difference = (firstPoints[index]?.codePointAt(0) ?? 0) - (secondPoints[index]?.codePointAt(0) ?? 0);
        if(difference !== 0) {
            return difference;
        }
    }
    return firstPoints.length - secondPoints.length;
}

// Holds text to bound characters, Unicode code points. A longer text keeps its start and ends saying it was cut and
// from how long, within the bound. A lone surrogate, which no UTF-8 holds, is replaced first.
export function shorten(value: string, bound: number): string {
    const wellFormed = value.toWellFormed();
    const length = codePointCount(wellFormed);
    if(length <= bound) {
        return wellFormed;
    }
    const marker = ' [cut from ' + String(length) + ' characters]';
    const keep = bound - codePointCount(marker);
    return [...wellFormed].slice(0, keep).join('') + marker;
}

// Puts text on one line, as a writer does for a `line` field: one space in place of each run of the characters a line
// may not hold, and a run at either end dropped.
export function oneLine(value: string): string {
    const pieces = value.split(NotOnALine);
    if(pieces[0] === '') {
        pieces.shift();
    }
    if(pieces.at(-1) === '') {
        pieces.pop();
    }
    return pieces.join(' ');
}

// Holds a tool's lines to a Failure's bounds, as the writer does: its last lines, since they say most about a
// failure, at most 30, each at most 400 characters. Past 30, the first line kept says how many came before and from
// how many, and a longer line keeps its start and says it was cut.
export function failureLines(lines: ReadonlyArray<string>): string[] {
    let kept: ReadonlyArray<string> = lines;
    if(lines.length > LinesBound) {
        const last = lines.slice(lines.length - (LinesBound - 1));
        const marker = '[the first ' + String(lines.length - last.length) + ' lines cut, from ' + String(lines.length) + ']';
        kept = [marker, ...last];
    }
    return kept.map((line) => shorten(line, TextBound));
}

// A JSON string. Characters past ASCII are written as themselves, and the control characters JSON forbids raw are
// escaped, so the text never holds a newline that would split a line.
export function jsonString(value: string): string {
    let written = '"';
    for(const character of value.toWellFormed()) {
        const code = character.charCodeAt(0);
        if(character === '"') {
            written += '\\"';
        }
        else if(character === '\\') {
            written += '\\\\';
        }
        else if(character === '\n') {
            written += '\\n';
        }
        else if(character === '\r') {
            written += '\\r';
        }
        else if(character === '\t') {
            written += '\\t';
        }
        else if(code < 0x20) {
            written += '\\u' + code.toString(16).padStart(4, '0');
        }
        else {
            written += character;
        }
    }
    return written + '"';
}

// JSON text with the whitespace between its tokens taken out, so a value sits on one line, or undefined when the
// text isn't exactly one JSON value.
export function compactJson(text: string): string | undefined {
    if(parseJson(text) === undefined) {
        return undefined;
    }
    let compact = '';
    let inString = false;
    let escaped = false;
    for(const character of text) {
        if(inString) {
            compact += character;
            if(escaped) {
                escaped = false;
            }
            else if(character === '\\') {
                escaped = true;
            }
            else if(character === '"') {
                inString = false;
            }
            continue;
        }
        if(character === ' ' || character === '\t' || character === '\n' || character === '\r') {
            continue;
        }
        if(character === '"') {
            inString = true;
        }
        compact += character;
    }
    return compact;
}

// One object's JSON text, its type first and then its fields in its table's order, with each of roots taken out of
// every free text, or the first problem that kept it from being written.
export function encodeObject(object: RecordObject, roots: ReadonlyArray<string>): { readonly text: string; readonly problem: undefined } | { readonly text: undefined; readonly problem: Problem } {
    const encoder = new Encoder(roots);
    const builder = new ObjectBuilder(encoder, '');
    builder.exact('type', object.type);
    switch(object.type) {
        case 'Begin':
            builder.exact('format', StewardRecordFormat);
            builder.count('version', StewardRecordVersion);
            builder.exact('verb', object.verb);
            builder.freeText('project', object.project, TextBound);
            builder.optionalExact('commit', object.commit);
            break;
        case 'Machine':
            builder.optionalFreeText('model', object.model, TextBound);
            builder.optionalFreeText('chip', object.chip, TextBound);
            builder.optionalCount('cores', object.cores);
            builder.optionalCount('memoryBytes', object.memoryBytes);
            builder.optionalFreeText('os', object.operatingSystem, TextBound);
            builder.optionalFreeText('osVersion', object.operatingSystemVersion, TextBound);
            builder.optionalNumber('load', object.load);
            if(object.toolchains !== undefined) {
                builder.textMap('toolchains', object.toolchains);
            }
            break;
        case 'StepStarted':
            builder.freeText('name', object.name, TextBound);
            builder.exact('phase', object.phase);
            break;
        case 'StepEnded':
            builder.freeText('name', object.name, TextBound);
            builder.exact('phase', object.phase);
            builder.exact('outcome', object.outcome);
            builder.number('seconds', object.seconds);
            if(object.parts !== undefined) {
                builder.objects('parts', object.parts, function (part, child) {
                    child.freeText('name', part.name, TextBound);
                    child.number('seconds', part.seconds);
                    if(part.beside === true) {
                        child.raw('beside', 'true');
                    }
                });
            }
            builder.optionalLine('reason', object.reason, TextBound);
            break;
        case 'UnitEnded':
            builder.freeText('step', object.step, TextBound);
            builder.freeText('name', object.name, TextBound);
            builder.exact('outcome', object.outcome);
            builder.number('seconds', object.seconds);
            builder.optionalFreeText('why', object.why, WhyBound);
            if(object.shard !== undefined) {
                const shard = builder.child('shard');
                shard.count('index', object.shard.index);
                shard.count('of', object.shard.of);
                builder.nested('shard', shard);
            }
            if(object.slowest !== undefined) {
                const slowest = builder.child('slowest');
                slowest.freeText('name', object.slowest.name, TextBound);
                slowest.number('seconds', object.slowest.seconds);
                builder.nested('slowest', slowest);
            }
            break;
        case 'Count':
            builder.freeText('name', object.name, TextBound);
            builder.count('value', object.value);
            builder.optionalFreeText('step', object.step, TextBound);
            break;
        case 'Metric':
            builder.freeText('name', object.name, TextBound);
            builder.optionalNumber('value', object.value);
            builder.freeText('unit', object.unit, TextBound);
            builder.exact('better', object.better);
            builder.exact('measured', object.measured);
            break;
        case 'Finding':
            builder.freeText('step', object.step, TextBound);
            builder.exact('file', object.file);
            builder.optionalCount('line', object.line);
            builder.optionalCount('column', object.column);
            builder.freeText('rule', object.rule, TextBound);
            builder.freeText('message', object.message, MessageBound);
            break;
        case 'Failure':
            builder.freeText('step', object.step, TextBound);
            builder.optionalFreeText('where', object.where, TextBound);
            builder.optionalFreeText('test', object.test, TextBound);
            builder.optionalExact('file', object.file);
            builder.optionalCount('line', object.line);
            builder.freeText('message', object.message, MessageBound);
            if(object.lines !== undefined) {
                // The roots come out of each line before the lines are cut, so a cut never leaves half a root.
                builder.texts('lines', failureLines(object.lines.map((line) => relativeToRoots(line, encoder.roots))), TextBound);
            }
            builder.optionalFreeText('rerun', object.rerun, TextBound);
            break;
        case 'Artifact':
            builder.freeText('step', object.step, TextBound);
            builder.exact('name', object.name);
            builder.count('bytes', object.bytes);
            builder.exact('sha256', object.sha256);
            builder.optionalFreeText('where', object.where, TextBound);
            break;
        case 'Baseline': {
            if(object.value === '') {
                return { text: undefined, problem: fieldProblem('FieldMissing', 'value') };
            }
            // Compacting keeps the value on one line, as a file's one object a line needs, and refuses text that isn't
            // exactly one JSON value, so nothing can ride in beside it.
            const compact = compactJson(object.value);
            if(compact === undefined) {
                return { text: undefined, problem: plainProblem('NotJson') };
            }
            builder.raw('value', compact);
            break;
        }
        case 'Event': {
            builder.exact('name', object.name);
            const fields = builder.child('fields');
            for(const field of object.fields) {
                fields.key(field.name);
                if(typeof field.value === 'string') {
                    fields.text += jsonString(encoder.free(field.value, TextBound));
                }
                else if(typeof field.value === 'number') {
                    fields.text += fields.numberText(field.value, joinPath(fields.path, field.name));
                }
                else {
                    fields.text += field.value ? 'true' : 'false';
                }
            }
            builder.nested('fields', fields);
            break;
        }
        case 'Declaration': {
            const verbs = builder.child('verbs');
            for(const declared of object.verbs) {
                const verb = verbs.child(declared.verb);
                verb.objects('steps', declared.steps, function (step, child) {
                    child.freeText('name', step.name, TextBound);
                    child.exact('phase', step.phase);
                    child.optionalFreeText('description', step.description, TextBound);
                });
                verbs.nested(declared.verb, verb);
            }
            builder.nested('verbs', verbs);
            builder.textMap('toolchains', object.toolchains);
            builder.texts('inputs', object.inputs, TextBound);
            builder.objects('metrics', object.metrics, function (metric, child) {
                child.freeText('name', metric.name, TextBound);
                child.freeText('unit', metric.unit, TextBound);
                child.exact('better', metric.better);
            });
            const events = builder.child('events');
            for(const declared of object.events) {
                const fields = events.child(declared.name);
                for(const field of declared.fields) {
                    fields.exact(field.name, field.type);
                }
                events.nested(declared.name, fields);
            }
            builder.nested('events', events);
            break;
        }
        case 'Landing':
            builder.exact('tree', object.tree);
            builder.freeText('message', object.message, MessageBound);
            break;
        case 'End':
            builder.exact('outcome', object.outcome);
            builder.number('seconds', object.seconds);
            builder.optionalFreeText('reason', object.reason, MessageBound);
            break;
    }
    if(encoder.problem !== undefined) {
        return { text: undefined, problem: encoder.problem };
    }
    return { text: builder.close(), problem: undefined };
}
