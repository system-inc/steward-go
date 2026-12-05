// Holds run to every case under conformance/verbs: a project built from the case's script, run with its command line
// and environment, must leave the exit, the record, the files and the frames the case expects. It also checks that it
// ran as many cases as there are directories, since a directory it didn't read is a test that passes too easily.

import * as NodeFileSystem from 'node:fs';
import * as NodeOperatingSystem from 'node:os';
import * as NodePath from 'node:path';

import { afterAll, describe as describeSuite, expect, test } from 'vitest';

import type { JsonNode, JsonObject } from '../../source/record/Json.ts';
import { memberOf, numberValue, parseJson } from '../../source/record/Json.ts';
import type { Better, DeclaredEvent, DeclaredMetric, EventField, FieldType, Measurement, Phase, StepOutcome } from '../../source/record/Objects.ts';
import { PhaseOrder } from '../../source/record/Objects.ts';
import type { ReadResult } from '../../source/record/Reader.ts';
import { readFile, readLog } from '../../source/record/Reader.ts';
import type { Context } from '../../source/steward/Context.ts';
import { NotNow, Refuse, Skip } from '../../source/steward/Outcomes.ts';
import type { Flag, Project, Step, StepVerdict, Verb } from '../../source/steward/Project.ts';
import { run } from '../../source/steward/Run.ts';
import { answerAsValue } from '../support/Answers.ts';
import { fakeClock, MemorySink } from '../support/Harness.ts';
import type { Value } from '../support/Values.ts';
import { caseNames, conformanceDirectory, describe, matches, member, valueOf, ValueList, ValueObject } from '../support/Values.ts';

// The keys whose value a fixture may leave to the implementation's own wording with `<any>`: an End's reason, a
// Finding's or a Failure's message, and a declared step's description, as conformance/README.md allows.
const wildcardKeys: ReadonlySet<string> = new Set(['reason', 'message', 'description']);

// Bounds how long WaitForDeadline waits, so a skeleton that never aborts a step fails its case rather than hanging the
// suite.
const deadlineGuardMilliseconds = 60000;

const casesDirectory = conformanceDirectory('verbs');
const cases = caseNames(casesDirectory);
const scratch = NodeFileSystem.mkdtempSync(NodePath.join(NodeOperatingSystem.tmpdir(), 'steward-verbs-'));

afterAll(function () {
    NodeFileSystem.rmSync(scratch, { recursive: true, force: true });
});

describeSuite('the verbs conformance cases', function () {
    test('there are cases to run', function () {
        expect(cases.length).toBeGreaterThan(0);
    });

    let ran = 0;
    for(const caseName of cases) {
        test(caseName, async function () {
            const caseDirectory = NodePath.join(casesDirectory, caseName);
            const caseText = NodeFileSystem.readFileSync(NodePath.join(caseDirectory, 'case.json'), 'utf8');
            const given = objectNode(parseJson(caseText), 'case.json');
            const expected = valueOf(objectNode(parseJson(NodeFileSystem.readFileSync(NodePath.join(caseDirectory, 'expected.json'), 'utf8')), 'expected.json'));
            const variables = new Map<string, string>();
            const variablesNode = memberOf(given, 'variables');
            if(variablesNode?.kind === 'Object') {
                for(const entry of variablesNode.members) {
                    variables.set(entry.key, textNode(entry.value));
                }
            }

            const project = buildProject(objectNode(memberOf(given, 'project'), 'project'), caseText, variables);
            const argumentsGiven = texts(memberOf(given, 'arguments'));
            const workingDirectory = NodeFileSystem.mkdtempSync(NodePath.join(scratch, 'case-'));
            const filesNode = memberOf(given, 'files');
            if(filesNode?.kind === 'Object') {
                for(const entry of filesNode.members) {
                    const full = NodePath.join(workingDirectory, ...entry.key.split('/'));
                    NodeFileSystem.mkdirSync(NodePath.dirname(full), { recursive: true });
                    NodeFileSystem.writeFileSync(full, textNode(entry.value));
                }
            }
            const standardOutput = new MemorySink();
            const standardError = new MemorySink();
            const exit = await run(project, argumentsGiven, {
                standardOutput: standardOutput,
                standardError: standardError,
                variables: variables,
                workingDirectory: workingDirectory,
                standardOutputIsTerminal: memberOf(given, 'terminal')?.kind === 'Boolean' && textOrBoolean(memberOf(given, 'terminal')),
                now: fakeClock(),
            });
            const output = standardOutput.text();
            const saying = '\nstandard output:\n' + output + '\nstandard error:\n' + standardError.text();

            expect(exit, 'exit' + saying).toBe(member(expected, 'exit'));
            expect(hasFrames(output), 'frames on standard output' + saying).toBe(member(expected, 'framesOnStandardOutput'));
            const actualRecord = readRunRecord(argumentsGiven, workingDirectory, output, exit);
            const wantRecord = masked(member(expected, 'record') ?? null);
            const gotRecord = masked(actualRecord);
            expect(matches(wantRecord, gotRecord, wildcardKeys), 'record differs\n got: ' + describe(gotRecord) + '\nwant: ' + describe(wantRecord) + saying).toBe(true);
            const expectedFiles = member(expected, 'files');
            if(expectedFiles !== undefined) {
                const actualFiles = filesUnder(workingDirectory);
                expect(matches(expectedFiles, actualFiles), 'files differ\n got: ' + describe(actualFiles) + '\nwant: ' + describe(expectedFiles)).toBe(true);
            }
            ran++;
        });
    }

    test('every case directory was run', function () {
        expect(ran).toBe(cases.length);
    });
});

// The verbs a script may hold, as a person types them.
const verbWords = new Set(['verify', 'measure', 'release', 'generate']);

// Builds the Project a case's script declares, each step doing its actions in order. variables are the ones the
// steward is handed, which a SetVariable action sets as a step setting a process variable would.
function buildProject(script: JsonObject, caseText: string, variables: Map<string, string>): Project {
    const toolchains = new Map<string, string>();
    const toolchainsNode = memberOf(script, 'toolchains');
    if(toolchainsNode?.kind === 'Object') {
        for(const entry of toolchainsNode.members) {
            toolchains.set(entry.key, textNode(entry.value));
        }
    }
    const metrics: DeclaredMetric[] = [];
    const metricsNode = memberOf(script, 'metrics');
    if(metricsNode?.kind === 'Array') {
        for(const item of metricsNode.items) {
            const metric = objectNode(item, 'a metric');
            metrics.push({ name: text(metric, 'name'), unit: text(metric, 'unit'), better: oneOf<Better>(['Lower', 'Higher'], text(metric, 'better')) });
        }
    }
    // A declaration's events are kept in order, so the script's map is read in its names' order.
    const events: DeclaredEvent[] = [];
    const eventsNode = memberOf(script, 'events');
    if(eventsNode?.kind === 'Object') {
        for(const entry of [...eventsNode.members].sort((first, second) => compareText(first.key, second.key))) {
            const fields = objectNode(entry.value, 'an event').members;
            events.push({
                name: entry.key,
                fields: [...fields]
                    .sort((first, second) => compareText(first.key, second.key))
                    .map((field) => ({ name: field.key, type: oneOf<FieldType>(['String', 'Number', 'Boolean'], textNode(field.value)) })),
            });
        }
    }
    const verbs = new Map<string, Verb>();
    const verbsNode = objectNode(memberOf(script, 'verbs'), 'verbs');
    for(const entry of verbsNode.members) {
        if(!verbWords.has(entry.key)) {
            throw new Error('the script holds ' + JSON.stringify(entry.key) + ', which is no verb a project holds');
        }
        const scripted = objectNode(entry.value, entry.key);
        const deadline = memberOf(scripted, 'deadlineMilliseconds');
        const flags: Flag[] = [];
        const flagsNode = memberOf(scripted, 'flags');
        if(flagsNode?.kind === 'Array') {
            for(const item of flagsNode.items) {
                const flag = objectNode(item, 'a flag');
                flags.push({ name: text(flag, 'name'), takesValue: textOrBoolean(memberOf(flag, 'takesValue')), help: text(flag, 'help') });
            }
        }
        const steps: Step[] = [];
        const stepsNode = memberOf(scripted, 'steps');
        if(stepsNode?.kind === 'Array') {
            for(const item of stepsNode.items) {
                steps.push(buildStep(objectNode(item, 'a step'), caseText, variables));
            }
        }
        verbs.set(entry.key, {
            steps: steps,
            flags: flags,
            ...(deadline?.kind === 'Number' && numberValue(deadline) > 0 ? { deadlineMilliseconds: numberValue(deadline) } : {}),
        });
    }
    const inputs = texts(memberOf(script, 'inputs'));
    const verify = verbs.get('verify');
    const measure = verbs.get('measure');
    const release = verbs.get('release');
    const generate = verbs.get('generate');
    return {
        name: text(script, 'name'),
        toolchains: toolchains,
        inputs: inputs,
        metrics: metrics,
        events: events,
        ...(verify !== undefined ? { verify: verify } : {}),
        ...(measure !== undefined ? { measure: measure } : {}),
        ...(release !== undefined ? { release: release } : {}),
        ...(generate !== undefined ? { generate: generate } : {}),
    };
}

// One action a scripted step does, answering a verdict, or throwing to end the step with it.
type StepAction = (context: Context) => Promise<StepVerdict | undefined>;

function buildStep(scripted: JsonObject, caseText: string, variables: Map<string, string>): Step {
    const actions: StepAction[] = [];
    const does = memberOf(scripted, 'does');
    if(does?.kind === 'Array') {
        for(const [index, item] of does.items.entries()) {
            const action = objectNode(item, 'an action');
            const only = action.members[0];
            if(action.members.length !== 1 || only === undefined) {
                throw new Error('action ' + String(index + 1) + ' names ' + String(action.members.length) + ' actions, and an action is an object of one key');
            }
            actions.push(buildAction(only.key, objectNode(only.value, only.key), caseText, variables));
        }
    }
    const description = memberOf(scripted, 'description');
    return {
        name: text(scripted, 'name'),
        phase: oneOf<Phase>(PhaseOrder, text(scripted, 'phase')),
        ...(description?.kind === 'String' ? { description: description.value } : {}),
        run: async function (context: Context): Promise<StepVerdict | undefined> {
            let verdict: StepVerdict | undefined = undefined;
            for(const action of actions) {
                verdict = await action(context);
            }
            return verdict;
        },
    };
}

// The fields each action takes, so a misspelled field fails the case rather than reading as absent.
const actionFields: ReadonlyMap<string, ReadonlyArray<string>> = new Map<string, ReadonlyArray<string>>([
    ['SetVariable', ['name', 'value']],
    ['ExpectReplay', ['value']],
    ['ExpectBase', ['value']],
    ['Pass', []],
    ['Fail', ['message']],
    ['Failure', ['where', 'test', 'file', 'line', 'message', 'lines', 'rerun']],
    ['Panic', ['message']],
    ['Refuse', ['reason']],
    ['NotNow', ['reason']],
    ['Skip', ['reason']],
    ['WaitForDeadline', []],
    ['Replay', []],
    ['Unit', ['name', 'outcome', 'seconds', 'why', 'shard', 'slowest']],
    ['Count', ['name', 'value']],
    ['Finding', ['file', 'line', 'column', 'rule', 'message']],
    ['Metric', ['name', 'value', 'unit', 'better', 'measured']],
    ['Event', ['name', 'fields']],
    ['Artifact', ['name', 'bytes', 'sha256', 'where']],
    ['Baseline', ['value']],
    ['Landing', ['tree', 'message']],
    ['Generated', ['path', 'content']],
    ['RemoveGenerated', ['path']],
    ['ExpectBaseline', ['value']],
]);

// Maps one action of the closed set onto what a step is handed. variables are the steward's, which SetVariable sets.
function buildAction(name: string, fields: JsonObject, caseText: string, variables: Map<string, string>): StepAction {
    const allowed = actionFields.get(name);
    if(allowed === undefined) {
        throw new Error('no action is named ' + name);
    }
    for(const field of fields.members) {
        if(!allowed.includes(field.key)) {
            throw new Error('the action ' + name + " takes no field " + field.key);
        }
    }
    switch(name) {
        case 'SetVariable':
            // Steps run one after another, each finished before the next begins, so a later step's read of the map
            // follows this write.
            return async function () {
                variables.set(text(fields, 'name'), text(fields, 'value'));
                return undefined;
            };
        case 'ExpectReplay':
            return async function (context) {
                if(context.inputs.replay !== text(fields, 'value')) {
                    throw new Error('the step was handed the replay ' + context.inputs.replay + ', and expected ' + text(fields, 'value'));
                }
                return undefined;
            };
        case 'ExpectBase': {
            const value = memberOf(fields, 'value');
            const expected = value?.kind === 'String' ? value.value : undefined;
            return async function (context) {
                if(context.inputs.base !== expected) {
                    throw new Error('the step was handed the base ' + (context.inputs.base ?? 'none') + ', and expected ' + (expected ?? 'none'));
                }
                return undefined;
            };
        }
        case 'Pass':
            return async () => undefined;
        case 'Fail':
        case 'Panic': {
            const message = text(fields, 'message');
            return async function () {
                throw new Error(message);
            };
        }
        case 'Failure': {
            const givenWhere = maybeText(fields, 'where');
            const givenTest = maybeText(fields, 'test');
            const givenFile = maybeText(fields, 'file');
            const givenLine = maybeNumber(fields, 'line');
            const givenRerun = maybeText(fields, 'rerun');
            const lines = memberOf(fields, 'lines');
            return async function (context) {
                context.failure({
                    ...(givenWhere === undefined ? {} : { where: givenWhere }),
                    ...(givenTest === undefined ? {} : { test: givenTest }),
                    ...(givenFile === undefined ? {} : { file: givenFile }),
                    ...(givenLine === undefined ? {} : { line: givenLine }),
                    message: text(fields, 'message'),
                    ...(lines?.kind === 'Array' ? { lines: texts(lines) } : {}),
                    ...(givenRerun === undefined ? {} : { rerun: givenRerun }),
                });
                return undefined;
            };
        }
        case 'Refuse': {
            const reason = text(fields, 'reason');
            return async function () {
                throw new Refuse(reason);
            };
        }
        case 'NotNow': {
            const reason = text(fields, 'reason');
            return async function () {
                throw new NotNow(reason);
            };
        }
        case 'Skip': {
            const reason = text(fields, 'reason');
            return async function () {
                throw new Skip(reason);
            };
        }
        case 'WaitForDeadline':
            return function (context) {
                return new Promise<StepVerdict | undefined>(function (resolve, reject) {
                    const guard = setTimeout(() => reject(new Error("the deadline didn't pass within a minute")), deadlineGuardMilliseconds);
                    context.signal.addEventListener(
                        'abort',
                        function () {
                            clearTimeout(guard);
                            reject(new Error('the deadline passed'));
                        },
                        { once: true },
                    );
                });
            };
        case 'Replay':
            return async (): Promise<StepVerdict> => 'Replayed';
        case 'Unit': {
            const givenWhy = maybeText(fields, 'why');
            const shard = memberOf(fields, 'shard');
            const slowest = memberOf(fields, 'slowest');
            return async function (context) {
                context.unit({
                    name: text(fields, 'name'),
                    outcome: oneOf<StepOutcome>(['Passed', 'Failed', 'Skipped', 'Replayed'], text(fields, 'outcome')),
                    seconds: number(fields, 'seconds'),
                    ...(givenWhy === undefined ? {} : { why: givenWhy }),
                    ...(shard?.kind === 'Object' ? { shard: { index: number(shard, 'index'), of: number(shard, 'of') } } : {}),
                    ...(slowest?.kind === 'Object' ? { slowest: { name: text(slowest, 'name'), seconds: number(slowest, 'seconds') } } : {}),
                });
                return undefined;
            };
        }
        case 'Count':
            return async function (context) {
                context.count(text(fields, 'name'), number(fields, 'value'));
                return undefined;
            };
        case 'Finding': {
            const givenLine = maybeNumber(fields, 'line');
            const givenColumn = maybeNumber(fields, 'column');
            return async function (context) {
                context.finding({
                    file: text(fields, 'file'),
                    ...(givenLine === undefined ? {} : { line: givenLine }),
                    ...(givenColumn === undefined ? {} : { column: givenColumn }),
                    rule: text(fields, 'rule'),
                    message: text(fields, 'message'),
                });
                return undefined;
            };
        }

        case 'Metric': {
            const givenValue = maybeNumber(fields, 'value');
            return async function (context) {
                context.metric({
                    name: text(fields, 'name'),
                    ...(givenValue === undefined ? {} : { value: givenValue }),
                    unit: text(fields, 'unit'),
                    better: oneOf<Better>(['Lower', 'Higher'], text(fields, 'better')),
                    measured: oneOf<Measurement>(['Measured', 'Unchanged', 'NotQuiet'], text(fields, 'measured')),
                });
                return undefined;
            };
        }

        case 'Event': {
            const eventFields: EventField[] = [];
            const fieldsNode = objectNode(memberOf(fields, 'fields'), 'an event\'s fields');
            for(const entry of [...fieldsNode.members].sort((first, second) => compareText(first.key, second.key))) {
                const value = entry.value;
                if(value.kind === 'String' || value.kind === 'Boolean') {
                    eventFields.push({ name: entry.key, value: value.value });
                }
                else if(value.kind === 'Number') {
                    eventFields.push({ name: entry.key, value: numberValue(value) });
                }
                else {
                    throw new Error("the field " + entry.key + " is no string, number or boolean");
                }
            }
            return async function (context) {
                context.event({ name: text(fields, 'name'), fields: eventFields });
                return undefined;
            };
        }
        case 'Artifact': {
            const givenWhere = maybeText(fields, 'where');
            return async function (context) {
                context.artifact({
                    name: text(fields, 'name'),
                    bytes: number(fields, 'bytes'),
                    sha256: text(fields, 'sha256'),
                    ...(givenWhere === undefined ? {} : { where: givenWhere }),
                });
                return undefined;
            };
        }

        case 'Baseline': {
            const value = memberOf(fields, 'value');
            const json = value === undefined ? '' : caseText.slice(value.start, value.end);
            return async function (context) {
                context.baseline(json);
                return undefined;
            };
        }
        case 'Landing':
            return async function (context) {
                context.landing(text(fields, 'tree'), text(fields, 'message'));
                return undefined;
            };
        case 'Generated':
            return async function (context) {
                context.generated(text(fields, 'path'), text(fields, 'content'));
                return undefined;
            };
        case 'RemoveGenerated':
            return async function (context) {
                context.removeGenerated(text(fields, 'path'));
                return undefined;
            };
        case 'ExpectBaseline': {
            const value = memberOf(fields, 'value');
            return async function (context) {
                const handed = context.inputs.baseline;
                if(value === undefined || value.kind === 'Null') {
                    if(handed !== undefined) {
                        throw new Error('the step was handed the baseline ' + handed + ', and expected none');
                    }
                    return undefined;
                }
                const handedNode = handed === undefined ? undefined : parseJson(handed);
                if(handedNode === undefined || !matches(valueOf(value), valueOf(handedNode))) {
                    throw new Error('the step was handed the baseline ' + (handed ?? 'none') + ', and expected ' + caseText.slice(value.start, value.end));
                }
                return undefined;
            };
        }
    }
    throw new Error('no action is named ' + name);
}

// The record the run wrote, as the reader's answer in expected.json's shape: from the file --record names, or framed
// on standard output, handed the run's exit. Null when the run wrote none.
function readRunRecord(argumentsGiven: ReadonlyArray<string>, workingDirectory: string, output: string, exit: number): Value {
    let result: ReadResult;
    const path = recordFile(argumentsGiven);
    if(path !== undefined) {
        const full = NodePath.join(workingDirectory, ...path.split('/'));
        if(!NodeFileSystem.existsSync(full)) {
            return null;
        }
        result = readFile(NodeFileSystem.readFileSync(full), { exit: exit });
    }
    else {
        if(!hasFrames(output)) {
            return null;
        }
        result = readLog(new TextEncoder().encode(output), { exit: exit });
    }
    return answerAsValue(result);
}

// The file --record names, when it names one rather than the log.
function recordFile(argumentsGiven: ReadonlyArray<string>): string | undefined {
    for(const [index, argument] of argumentsGiven.entries()) {
        let destination = '';
        if(argument === '--record') {
            destination = argumentsGiven[index + 1] ?? '';
        }
        else if(argument.startsWith('--record=')) {
            destination = argument.slice('--record='.length);
        }
        if(destination !== '' && destination !== 'Log') {
            return destination;
        }
    }
    return undefined;
}

// Whether any line of standard output is a frame or an end line.
function hasFrames(output: string): boolean {
    return output.split('\n').some((line) => line.startsWith('steward-record:') || line.startsWith('steward-record-end:'));
}

// A reader's answer with what belongs to the machine rather than the contract taken out: every Machine object, whose
// values are the machine's own, and every seconds field, at any depth.
function masked(answer: Value): Value {
    return withoutSeconds(withoutMachine(answer));
}

function withoutMachine(answer: Value): Value {
    if(!(answer instanceof ValueObject)) {
        return answer;
    }
    const objects = answer.members.get('objects');
    if(!(objects instanceof ValueList)) {
        return answer;
    }
    const kept = new Map(answer.members);
    kept.set('objects', new ValueList(objects.items.filter((object) => member(object, 'type') !== 'Machine')));
    return new ValueObject(kept);
}

function withoutSeconds(value: Value): Value {
    if(value instanceof ValueObject) {
        const kept = new Map<string, Value>();
        for(const [key, entry] of value.members) {
            if(key !== 'seconds') {
                kept.set(key, withoutSeconds(entry));
            }
        }
        return new ValueObject(kept);
    }
    if(value instanceof ValueList) {
        return new ValueList(value.items.map(withoutSeconds));
    }
    return value;
}

// Every file under directory, by its path relative to it with forward slashes, to its content.
function filesUnder(directory: string): Value {
    const files = new Map<string, Value>();
    const walk = function (current: string): void {
        for(const entry of NodeFileSystem.readdirSync(current, { withFileTypes: true })) {
            const full = NodePath.join(current, entry.name);
            if(entry.isDirectory()) {
                walk(full);
            }
            else {
                files.set(NodePath.relative(directory, full).split(NodePath.sep).join('/'), NodeFileSystem.readFileSync(full, 'utf8'));
            }
        }
    };
    walk(directory);
    return new ValueObject(files);
}

function objectNode(node: JsonNode | undefined, saying: string): JsonObject {
    if(node?.kind !== 'Object') {
        throw new Error(saying + " isn't a JSON object");
    }
    return node;
}

function textNode(node: JsonNode): string {
    if(node.kind !== 'String') {
        throw new Error('expected text');
    }
    return node.value;
}

function textOrBoolean(node: JsonNode | undefined): boolean {
    return node?.kind === 'Boolean' && node.value;
}

function text(object: JsonObject, key: string): string {
    const node = memberOf(object, key);
    return node?.kind === 'String' ? node.value : '';
}

function number(object: JsonObject, key: string): number {
    const node = memberOf(object, key);
    return node?.kind === 'Number' ? numberValue(node) : 0;
}

function texts(node: JsonNode | undefined): string[] {
    return node?.kind === 'Array' ? node.items.map(textNode) : [];
}

// An optional field's value, or undefined when the action doesn't give it.
function maybeText(object: JsonObject, key: string): string | undefined {
    const node = memberOf(object, key);
    return node?.kind === 'String' ? node.value : undefined;
}

function maybeNumber(object: JsonObject, key: string): number | undefined {
    const node = memberOf(object, key);
    return node?.kind === 'Number' ? numberValue(node) : undefined;
}

function oneOf<Member extends string>(members: ReadonlyArray<Member>, given: string): Member {
    const found = members.find((candidate) => candidate === given);
    if(found === undefined) {
        throw new Error(JSON.stringify(given) + ' is none of ' + members.join(', '));
    }
    return found;
}

function compareText(first: string, second: string): number {
    return first < second ? -1 : first > second ? 1 : 0;
}
