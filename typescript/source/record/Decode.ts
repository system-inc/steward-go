// Builds the typed value of an object that already passed its shape, so every field it reads is there and of its
// type. The reads below still narrow each field rather than assume it, since the compiler can't see the shape
// check, and a field the shape would have refused reads as its type's emptiest value, never as anything else.

import type { JsonNode, JsonObject } from './Json.ts';
import { memberOf, numberValue } from './Json.ts';
import type {
    Better,
    DeclaredEvent,
    DeclaredMetric,
    DeclaredStep,
    DeclaredVerb,
    EventField,
    FieldType,
    Measurement,
    ObjectType,
    Part,
    Phase,
    RecordObject,
    Verb,
} from './Objects.ts';
import { PhaseOrder } from './Objects.ts';
import { countValue } from './Shape.ts';
import { outcomeOf, stepOutcomeOf, textOf } from './State.ts';

export function decodeObject(objectType: ObjectType, object: JsonObject, text: string): RecordObject {
    switch(objectType) {
        case 'Begin': {
            const commit = optionalText(object, 'commit');
            return {
                type: 'Begin',
                verb: oneOf(verbs, textOf(object, 'verb'), 'Verify'),
                project: textOf(object, 'project'),
                ...(commit === undefined ? {} : { commit: commit }),
            };
        }
        case 'Machine': {
            const model = optionalText(object, 'model');
            const chip = optionalText(object, 'chip');
            const cores = optionalCount(object, 'cores');
            const memoryBytes = optionalCount(object, 'memoryBytes');
            const operatingSystem = optionalText(object, 'os');
            const operatingSystemVersion = optionalText(object, 'osVersion');
            const load = optionalNumber(object, 'load');
            const toolchains = memberOf(object, 'toolchains');
            return {
                type: 'Machine',
                ...(model === undefined ? {} : { model: model }),
                ...(chip === undefined ? {} : { chip: chip }),
                ...(cores === undefined ? {} : { cores: cores }),
                ...(memoryBytes === undefined ? {} : { memoryBytes: memoryBytes }),
                ...(operatingSystem === undefined ? {} : { operatingSystem: operatingSystem }),
                ...(operatingSystemVersion === undefined ? {} : { operatingSystemVersion: operatingSystemVersion }),
                ...(load === undefined ? {} : { load: load }),
                ...(toolchains?.kind === 'Object' ? { toolchains: textMap(toolchains) } : {}),
            };
        }
        case 'StepStarted':
            return { type: 'StepStarted', name: textOf(object, 'name'), phase: phaseOf(textOf(object, 'phase')) };
        case 'StepEnded': {
            const parts = memberOf(object, 'parts');
            const reason = optionalText(object, 'reason');
            return {
                type: 'StepEnded',
                name: textOf(object, 'name'),
                phase: phaseOf(textOf(object, 'phase')),
                outcome: stepOutcomeOf(textOf(object, 'outcome')),
                seconds: numberOf(object, 'seconds'),
                ...(parts?.kind === 'Array' ? { parts: objectsOf(parts).map(decodePart) } : {}),
                ...(reason === undefined ? {} : { reason: reason }),
            };
        }
        case 'UnitEnded': {
            const why = optionalText(object, 'why');
            const shard = memberOf(object, 'shard');
            const slowest = memberOf(object, 'slowest');
            return {
                type: 'UnitEnded',
                step: textOf(object, 'step'),
                name: textOf(object, 'name'),
                outcome: stepOutcomeOf(textOf(object, 'outcome')),
                seconds: numberOf(object, 'seconds'),
                ...(why === undefined ? {} : { why: why }),
                ...(shard?.kind === 'Object' ? { shard: { index: countOf(shard, 'index'), of: countOf(shard, 'of') } } : {}),
                ...(slowest?.kind === 'Object' ? { slowest: { name: textOf(slowest, 'name'), seconds: numberOf(slowest, 'seconds') } } : {}),
            };
        }
        case 'Count': {
            const step = optionalText(object, 'step');
            return { type: 'Count', name: textOf(object, 'name'), value: countOf(object, 'value'), ...(step === undefined ? {} : { step: step }) };
        }
        case 'Metric': {
            const value = optionalNumber(object, 'value');
            return {
                type: 'Metric',
                name: textOf(object, 'name'),
                ...(value === undefined ? {} : { value: value }),
                unit: textOf(object, 'unit'),
                better: oneOf(betters, textOf(object, 'better'), 'Lower'),
                measured: oneOf(measurements, textOf(object, 'measured'), 'NotQuiet'),
            };
        }
        case 'Finding': {
            const line = optionalCount(object, 'line');
            const column = optionalCount(object, 'column');
            return {
                type: 'Finding',
                step: textOf(object, 'step'),
                file: textOf(object, 'file'),
                ...(line === undefined ? {} : { line: line }),
                ...(column === undefined ? {} : { column: column }),
                rule: textOf(object, 'rule'),
                message: textOf(object, 'message'),
            };
        }
        case 'Failure': {
            const where = optionalText(object, 'where');
            const test = optionalText(object, 'test');
            const file = optionalText(object, 'file');
            const line = optionalCount(object, 'line');
            const lines = memberOf(object, 'lines');
            const rerun = optionalText(object, 'rerun');
            return {
                type: 'Failure',
                step: textOf(object, 'step'),
                ...(where === undefined ? {} : { where: where }),
                ...(test === undefined ? {} : { test: test }),
                ...(file === undefined ? {} : { file: file }),
                ...(line === undefined ? {} : { line: line }),
                message: textOf(object, 'message'),
                ...(lines?.kind === 'Array' ? { lines: textsOf(lines) } : {}),
                ...(rerun === undefined ? {} : { rerun: rerun }),
            };
        }
        case 'Artifact': {
            const where = optionalText(object, 'where');
            return {
                type: 'Artifact',
                step: textOf(object, 'step'),
                name: textOf(object, 'name'),
                bytes: countOf(object, 'bytes'),
                sha256: textOf(object, 'sha256'),
                ...(where === undefined ? {} : { where: where }),
            };
        }
        case 'Baseline': {
            const value = memberOf(object, 'value');
            return { type: 'Baseline', value: value === undefined ? 'null' : text.slice(value.start, value.end) };
        }
        case 'Event': {
            const fields = memberOf(object, 'fields');
            const eventFields: EventField[] = [];
            if(fields?.kind === 'Object') {
                for(const member of fields.members) {
                    eventFields.push({ name: member.key, value: eventValue(member.value) });
                }
            }
            return { type: 'Event', name: textOf(object, 'name'), fields: eventFields };
        }
        case 'Declaration':
            return decodeDeclaration(object);
        case 'Landing':
            return { type: 'Landing', tree: textOf(object, 'tree'), message: textOf(object, 'message') };
        case 'End': {
            const reason = optionalText(object, 'reason');
            return {
                type: 'End',
                outcome: outcomeOf(textOf(object, 'outcome')),
                seconds: numberOf(object, 'seconds'),
                ...(reason === undefined ? {} : { reason: reason }),
            };
        }
    }
}

function decodeDeclaration(object: JsonObject): RecordObject {
    const declaredVerbs: DeclaredVerb[] = [];
    const verbsNode = memberOf(object, 'verbs');
    if(verbsNode?.kind === 'Object') {
        for(const member of verbsNode.members) {
            const steps: DeclaredStep[] = [];
            const stepsNode = member.value.kind === 'Object' ? memberOf(member.value, 'steps') : undefined;
            if(stepsNode?.kind === 'Array') {
                for(const step of objectsOf(stepsNode)) {
                    const description = optionalText(step, 'description');
                    steps.push({ name: textOf(step, 'name'), phase: phaseOf(textOf(step, 'phase')), ...(description === undefined ? {} : { description: description }) });
                }
            }
            declaredVerbs.push({ verb: oneOf(declaredVerbWords, member.key, 'Verify'), steps: steps });
        }
    }
    const metrics: DeclaredMetric[] = [];
    const metricsNode = memberOf(object, 'metrics');
    if(metricsNode?.kind === 'Array') {
        for(const metric of objectsOf(metricsNode)) {
            metrics.push({ name: textOf(metric, 'name'), unit: textOf(metric, 'unit'), better: oneOf(betters, textOf(metric, 'better'), 'Lower') });
        }
    }
    const events: DeclaredEvent[] = [];
    const eventsNode = memberOf(object, 'events');
    if(eventsNode?.kind === 'Object') {
        for(const member of eventsNode.members) {
            const fields = member.value.kind === 'Object' ? member.value.members : [];
            events.push({
                name: member.key,
                fields: fields.map((field) => ({ name: field.key, type: oneOf(fieldTypes, field.value.kind === 'String' ? field.value.value : '', 'String') })),
            });
        }
    }
    const toolchains = memberOf(object, 'toolchains');
    const inputs = memberOf(object, 'inputs');
    return {
        type: 'Declaration',
        verbs: declaredVerbs,
        toolchains: toolchains?.kind === 'Object' ? textMap(toolchains) : new Map(),
        inputs: inputs?.kind === 'Array' ? textsOf(inputs) : [],
        metrics: metrics,
        events: events,
    };
}

const verbs: ReadonlyArray<Verb> = ['Verify', 'Measure', 'Release', 'Generate', 'Explain'];
const declaredVerbWords: ReadonlyArray<Exclude<Verb, 'Explain'>> = ['Verify', 'Measure', 'Release', 'Generate'];
const betters: ReadonlyArray<Better> = ['Lower', 'Higher'];
const measurements: ReadonlyArray<Measurement> = ['Measured', 'Unchanged', 'NotQuiet'];
const fieldTypes: ReadonlyArray<FieldType> = ['String', 'Number', 'Boolean'];

// The member of a closed set text names, or fallback for text outside it, which the shape refuses before this.
export function oneOf<Member extends string>(members: ReadonlyArray<Member>, text: string, fallback: Member): Member {
    return members.find((member) => member === text) ?? fallback;
}

export function phaseOf(text: string): Phase {
    return oneOf(PhaseOrder, text, 'Prepare');
}

function decodePart(part: JsonObject): Part {
    const beside = memberOf(part, 'beside');
    return {
        name: textOf(part, 'name'),
        seconds: numberOf(part, 'seconds'),
        ...(beside?.kind === 'Boolean' && beside.value ? { beside: true } : {}),
    };
}

function eventValue(node: JsonNode): string | number | boolean {
    switch(node.kind) {
        case 'String':
            return node.value;
        case 'Number':
            return numberValue(node);
        case 'Boolean':
            return node.value;
        default:
            return false;
    }
}

function numberOf(object: JsonObject, key: string): number {
    const node = memberOf(object, key);
    return node?.kind === 'Number' ? numberValue(node) : 0;
}

function countOf(object: JsonObject, key: string): number {
    const node = memberOf(object, key);
    return node?.kind === 'Number' ? (countValue(node.literal, 0) ?? 0) : 0;
}

// An optional field's value, or undefined when the object doesn't hold it.
function optionalText(object: JsonObject, key: string): string | undefined {
    const node = memberOf(object, key);
    return node?.kind === 'String' ? node.value : undefined;
}

function optionalCount(object: JsonObject, key: string): number | undefined {
    const node = memberOf(object, key);
    return node?.kind === 'Number' ? (countValue(node.literal, 0) ?? 0) : undefined;
}

function optionalNumber(object: JsonObject, key: string): number | undefined {
    const node = memberOf(object, key);
    return node?.kind === 'Number' ? numberValue(node) : undefined;
}

function textMap(object: JsonObject): ReadonlyMap<string, string> {
    const texts = new Map<string, string>();
    for(const member of object.members) {
        texts.set(member.key, member.value.kind === 'String' ? member.value.value : '');
    }
    return texts;
}

function textsOf(array: JsonNode & { readonly kind: 'Array' }): ReadonlyArray<string> {
    return array.items.map((item) => (item.kind === 'String' ? item.value : ''));
}

function objectsOf(array: JsonNode & { readonly kind: 'Array' }): ReadonlyArray<JsonObject> {
    const objects: JsonObject[] = [];
    for(const item of array.items) {
        if(item.kind === 'Object') {
            objects.push(item);
        }
    }
    return objects;
}
