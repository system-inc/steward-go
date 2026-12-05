// Holds run to what the conformance fixtures don't reach: help that says the steps in the order they run, a step's
// half line that can't hide the next frame, a project whose declaration can't be told apart refused, the variables
// and flags a step reads, a failure said on standard error with its rerun and the root taken out, a step that skips
// itself, a step cut off by the deadline that writes nothing more, and explain saying a record in plain words.

import * as NodeFileSystem from 'node:fs';
import * as NodePath from 'node:path';

import { afterAll, describe, expect, test } from 'vitest';

import type { Context } from '../../source/steward/Context.ts';
import { Skip, StepEnded } from '../../source/steward/Outcomes.ts';
import type { Project, Step } from '../../source/steward/Project.ts';
import { bytesOf, Deferred, readRunFile, readRunLog, recordOf, runVerb, Scratch, stepOf, verifyProject, within } from './Support.ts';

const scratch = new Scratch('steward-run-');

afterAll(function () {
    scratch.remove();
});

// A project holding verify and measure that declares a toolchain, an input, a metric and an event; its Reader step
// records a Failure with every field a person reads, then throws.
function explainedProject(): Project {
    return {
        name: 'example',
        toolchains: new Map([['node', '24.14.1']]),
        inputs: ['EXAMPLE_ROOT'],
        metrics: [{ name: 'build', unit: 's', better: 'Lower' }],
        events: [{ name: 'BlockBuilt', fields: [{ name: 'block', type: 'String' }] }],
        verify: {
            steps: [
                stepOf('Tests', 'Test'),
                { ...stepOf('Compile', 'Build'), description: 'builds every package' },
                stepOf('Reader', 'Test', async function (context: Context) {
                    context.failure({
                        test: 'reads a frame',
                        file: 'reader/Reader.test.ts',
                        line: 40,
                        message: 'a frame was misread',
                        lines: ['want 3 objects', 'got 2'],
                        rerun: 'vitest run reader/Reader.test.ts -t "reads a frame"',
                    });
                    throw new Error('a test failed');
                }),
            ],
        },
        measure: { steps: [stepOf('Speed', 'Measure')] },
    };
}

describe('help', function () {
    // A verb's help lists its steps in the order they run, each with its description lined up, as explain says them,
    // the library's FirstParent among them, and runs nothing and writes no record.
    test('says the steps in the order they run', async function () {
        const journal: string[] = [];
        const project = explainedProject();
        const watched: Project = { ...project, verify: { steps: (project.verify?.steps ?? []).map((step: Step) => ({ ...step, run: stepOf(step.name, step.phase, step.run, journal).run })) } };
        const ran = await runVerb(watched, { arguments: ['verify', '--help'], directory: scratch.directory() });
        expect(ran.exit).toBe(0);
        expect(ran.standardOutput).toContain(
            "Steps, in order:\n  Preflight  FirstParent  the library's own step, run on Land with STEWARD_BASE set and on no other run: the candidate's first parent is that base\n" +
                '  Build      Compile      builds every package\n  Test       Tests\n  Test       Reader\n',
        );
        expect(ran.standardOutput).not.toContain('steward-record');
        expect(journal).toEqual([]);
    });
});

describe('standard output', function () {
    // A frame is found only at the start of a line, so a step's half line is ended before the next frame rather than
    // hiding it.
    test("a step's half line doesn't hide the next frame", async function () {
        const project = verifyProject(
            stepOf('Tests', 'Test', async function (context: Context) {
                context.standardOutput.write(bytesOf('running, no newline yet'));
                context.count('tests', 12);
                return undefined;
            }),
        );
        const ran = await runVerb(project, { arguments: ['verify'], directory: scratch.directory() });
        expect(ran.exit).toBe(0);
        expect(recordOf(ran)).toEqual(['Begin Verify', 'Started Tests', 'Count tests 12', 'Ended Tests Passed', 'End Passed']);
        expect(ran.standardOutput).toContain('running, no newline yet\n');
    });
});

describe('a project refused for its declaration', function () {
    // A project whose steps a record couldn't tell apart, or whose flags a person couldn't call, is refused before any
    // step runs, saying why.
    const journal: string[] = [];
    const tests = (): Step => stepOf('Tests', 'Test', undefined, journal);
    test.each<{ readonly saying: string; readonly project: Project; readonly says: string }>([
        { saying: 'two steps of one name', project: verifyProject(tests(), stepOf('Tests', 'Build', undefined, journal)), says: 'two steps "Tests"' },
        { saying: 'a step with no name', project: verifyProject(stepOf('', 'Test', undefined, journal)), says: 'step 1 has no name' },
        {
            saying: 'a flag every verb takes',
            project: { name: 'example', verify: { steps: [tests()], flags: [{ name: 'record', takesValue: true, help: 'mine' }] } },
            says: '--record is taken',
        },
        {
            saying: 'a malformed flag',
            project: { name: 'example', verify: { steps: [tests()], flags: [{ name: '--Quick', takesValue: false, help: 'quick' }] } },
            says: "isn't a flag's name",
        },
        {
            saying: 'a flag named twice',
            project: {
                name: 'example',
                verify: {
                    steps: [tests()],
                    flags: [
                        { name: 'quick', takesValue: false, help: 'quick' },
                        { name: 'quick', takesValue: true, help: 'again' },
                    ],
                },
            },
            says: '--quick is taken',
        },
    ])('$saying', async function (refused) {
        const ran = await runVerb(refused.project, { arguments: ['verify'], directory: scratch.directory() });
        expect(ran.exit).toBe(2);
        expect(ran.standardError).toContain(refused.says);
        expect(recordOf(ran)).toEqual(['Begin Verify', 'End Refused']);
        expect(journal).toEqual([]);
    });

    // Release's own flags are taken on release, so a project's release flag can't reuse them.
    test("a release flag named as release's own", async function () {
        const project: Project = { name: 'example', release: { steps: [stepOf('Package', 'Package')], flags: [{ name: 'dry-run', takesValue: false, help: 'mine' }] } };
        const ran = await runVerb(project, { arguments: ['release', '--version', '1.2.0'], directory: scratch.directory() });
        expect(ran.exit).toBe(2);
        expect(ran.standardError).toContain('--dry-run is taken');
    });
});

describe('what a step reads', function () {
    // A step reads its verb's flags and the variables the project declares, one declared and unset as undefined; a
    // variable the project doesn't declare throws, failing the step, since the declaration would mislead.
    test('flags and declared variables', async function () {
        const seen = new Deferred<string>();
        const project: Project = {
            name: 'example',
            inputs: ['EXAMPLE_ROOT', 'EXAMPLE_UNSET'],
            verify: {
                flags: [
                    { name: 'quick', takesValue: false, help: 'the quick tier' },
                    { name: 'shard', takesValue: true, help: 'which shard to run' },
                    { name: 'slow', takesValue: false, help: 'the slow tier' },
                ],
                steps: [
                    stepOf('Tests', 'Test', async function (context: Context) {
                        seen.resolve(
                            [context.flag('shard'), context.flag('quick'), context.flag('slow'), context.variable('EXAMPLE_ROOT'), context.variable('EXAMPLE_UNSET')]
                                .map((value) => (value === undefined ? 'undefined' : JSON.stringify(value)))
                                .join(' '),
                        );
                        return undefined;
                    }),
                    stepOf('Undeclared', 'Test', async function (context: Context) {
                        context.variable('HOME');
                        return undefined;
                    }),
                ],
            },
        };
        const ran = await runVerb(project, {
            arguments: ['verify', '--shard', '3', '--quick'],
            directory: scratch.directory(),
            variables: new Map([
                ['EXAMPLE_ROOT', 'toolchains/example'],
                ['HOME', 'elsewhere'],
            ]),
        });
        expect(ran.exit).toBe(1);
        expect(await seen.promise).toBe('"3" "" undefined "toolchains/example" undefined');
        expect(recordOf(ran)).toEqual([
            'Begin Verify',
            'Started Tests',
            'Ended Tests Passed',
            'Started Undeclared',
            "Failure Undeclared: the step reads the variable HOME, which the project doesn't declare in its inputs",
            'Ended Undeclared Failed',
            'End Failed',
        ]);
    });
});

describe('a failure', function () {
    // A Failure is said on standard error too, with the command that reruns it, since a terminal keeps the record
    // back; a step that records one fails even when it returns, and gets no second Failure.
    test('is said on standard error with its rerun', async function () {
        const project = verifyProject(
            stepOf('Tests', 'Test', async function (context: Context) {
                context.failure({ message: 'reads a frame failed', rerun: 'vitest run reader -t "reads a frame"' });
                return undefined;
            }),
        );
        const ran = await runVerb(project, { arguments: ['verify'], directory: scratch.directory() });
        expect(ran.exit).toBe(1);
        expect(recordOf(ran)).toEqual(['Begin Verify', 'Started Tests', 'Failure Tests: reads a frame failed', 'Ended Tests Failed', 'End Failed']);
        expect(ran.standardError).toContain('steward verify: Tests failed: reads a frame failed\n  rerun it alone: vitest run reader -t "reads a frame"\n');
    });

    // The project's root is taken out of every text a step builds itself, in the record and on standard error alike,
    // not only out of an error it throws.
    test("holds no path of the project's root", async function () {
        const directory = scratch.directory();
        const project = verifyProject(
            stepOf('Tests', 'Test', async function (context: Context) {
                const root = context.workingDirectory;
                context.unit({ name: root + '/reader', outcome: 'Failed', seconds: 1 });
                context.failure({
                    where: root + '/reader',
                    message: 'reads a frame failed in ' + root + '/reader/Reader.test.ts',
                    lines: [root + '/reader/Reader.test.ts:40: misread', 'cd ' + root],
                    rerun: 'vitest run --root ' + root + '/reader',
                });
                return undefined;
            }),
        );
        const ran = await runVerb(project, { arguments: ['verify'], directory: directory });
        expect(ran.exit).toBe(1);
        const objects = readRunLog(ran).objects.map((read) => read.object);
        const unit = objects[2];
        const failure = objects[3];
        if(unit?.type !== 'UnitEnded' || failure?.type !== 'Failure') {
            throw new Error('the record holds ' + String(unit?.type) + ' and ' + String(failure?.type));
        }
        expect(unit.name).toBe('reader');
        expect(failure.where).toBe('reader');
        expect(failure.message).toBe('reads a frame failed in reader/Reader.test.ts');
        expect(failure.lines).toEqual(['reader/Reader.test.ts:40: misread', 'cd .']);
        expect(failure.rerun).toBe('vitest run --root reader');
        expect(ran.standardError).toContain('Tests failed: reads a frame failed in reader/Reader.test.ts');
        expect(ran.standardError).toContain('rerun it alone: vitest run --root reader');
        expect(ran.standardError).not.toContain(directory);
    });

    // A step that throws with nothing to say still has its Failure say something, and a thrown value that isn't an
    // Error is said as text.
    test.each([
        ['an Error with no message', new Error(''), 'the step failed and gave no reason'],
        ['a thrown text', 'an index out of range', 'an index out of range'],
    ])('from %s', async function (_saying: string, thrown: unknown, message: string) {
        const project = verifyProject(
            stepOf('Tests', 'Test', async function () {
                throw thrown;
            }),
            stepOf('Speed', 'Measure'),
        );
        const ran = await runVerb(project, { arguments: ['verify'], directory: scratch.directory() });
        expect(ran.exit).toBe(1);
        expect(recordOf(ran)).toEqual(['Begin Verify', 'Started Tests', 'Failure Tests: ' + message, 'Ended Tests Failed', 'Ended Speed Skipped', 'End Failed']);
    });
});

describe('a step that skips itself', function () {
    // A step that doesn't belong to this run ends Skipped with its reason, said on its line too, and the next step
    // runs; a run that judged other steps passes.
    test('the run goes on and passes', async function () {
        const journal: string[] = [];
        const project = verifyProject(
            stepOf('Build', 'Build', undefined, journal),
            stepOf(
                'Assemble',
                'Package',
                async function () {
                    throw new Skip("this run's stage is build");
                },
                journal,
            ),
            stepOf('Upload', 'Publish', undefined, journal),
        );
        const ran = await runVerb(project, { arguments: ['verify'], directory: scratch.directory() });
        expect(ran.exit).toBe(0);
        expect(journal).toEqual(['Build', 'Assemble', 'Upload']);
        expect(recordOf(ran)).toEqual(['Begin Verify', 'Started Build', 'Ended Build Passed', 'Started Assemble', 'Ended Assemble Skipped', 'Started Upload', 'Ended Upload Passed', 'End Passed']);
        const assemble = readRunLog(ran).objects.map((read) => read.object).find((object) => object.type === 'StepEnded' && object.name === 'Assemble');
        expect(assemble?.type === 'StepEnded' ? assemble.reason : undefined).toBe("this run's stage is build");
        expect(ran.standardOutput).toMatch(/\nAssemble Skipped [0-9.]+s, this run's stage is build\n/u);
    });

    // A run whose every step skipped judged nothing, and a run that judged nothing never reads green: it is Refused,
    // exit 2, its End saying why.
    test('a run whose every step skipped is refused', async function () {
        const skipping = async function (): Promise<undefined> {
            throw new Skip("this run's stage is build");
        };
        const project = verifyProject(stepOf('Assemble', 'Package', skipping), stepOf('Upload', 'Publish', skipping));
        const ran = await runVerb(project, { arguments: ['verify'], directory: scratch.directory() });
        expect(ran.exit).toBe(2);
        expect(recordOf(ran)).toEqual(['Begin Verify', 'Started Assemble', 'Ended Assemble Skipped', 'Started Upload', 'Ended Upload Skipped', 'End Refused']);
        const end = readRunLog(ran).objects.at(-1)?.object;
        expect(end?.type === 'End' ? end.reason : undefined).toContain('nothing was judged');
        expect(ran.standardError).toContain('steward verify: refused: nothing was judged');
    });

    // A step that recorded a Failure and then skips still failed: the Failure already says why.
    test('after a recorded Failure the step still fails', async function () {
        const project = verifyProject(
            stepOf('Tests', 'Test', async function (context: Context) {
                context.failure({ message: 'reads a frame failed' });
                throw new Skip('this machine has no display');
            }),
            stepOf('Speed', 'Measure'),
        );
        const ran = await runVerb(project, { arguments: ['verify'], directory: scratch.directory() });
        expect(ran.exit).toBe(1);
        expect(recordOf(ran)).toEqual(['Begin Verify', 'Started Tests', 'Failure Tests: reads a frame failed', 'Ended Tests Failed', 'Ended Speed Skipped', 'End Failed']);
    });

    // A reason the writer would leave empty is no reason, so the record says the step gave none; explain says it.
    test('with no reason says it gave none', async function () {
        const directory = scratch.directory();
        const project = verifyProject(
            stepOf('Build', 'Build'),
            stepOf('Assemble', 'Package', async function () {
                throw new Skip('\n\t');
            }),
        );
        const ran = await runVerb(project, { arguments: ['verify', '--record', 'run.jsonl'], directory: directory });
        expect(ran.exit).toBe(0);
        const assemble = readRunFile(NodePath.join(directory, 'run.jsonl'), ran.exit).objects.at(-2)?.object;
        expect(assemble?.type === 'StepEnded' ? assemble.reason : undefined).toBe('the step skipped itself and gave no reason');
        const explained = await runVerb(project, { arguments: ['explain', 'run.jsonl'], directory: directory });
        expect(explained.standardOutput).toContain('Assemble (Package): Skipped, not judged: the step skipped itself and gave no reason\n');
    });
});

describe('the deadline', function () {
    // A step that never listens to its signal is cut off at the deadline, which the run doesn't wait for; a write it
    // makes afterwards throws StepEnded, since it would belong to no open step.
    test('closes a step that ignores it to writing', async function () {
        const released = new Deferred<undefined>();
        const lateWrite = new Deferred<unknown>();
        const project: Project = {
            name: 'example',
            verify: {
                deadlineMilliseconds: 20,
                steps: [
                    stepOf('Tests', 'Test', async function (context: Context) {
                        await released.promise;
                        try {
                            context.count('late', 1);
                            lateWrite.resolve(undefined);
                        }
                        catch(error) {
                            lateWrite.resolve(error);
                        }
                        return undefined;
                    }),
                    stepOf('Speed', 'Measure'),
                ],
            },
        };
        const ran = await within(runVerb(project, { arguments: ['verify'], directory: scratch.directory() }), 'the run ended');
        released.resolve(undefined);
        expect(ran.exit).toBe(124);
        expect(recordOf(ran)).toEqual([
            'Begin Verify',
            'Started Tests',
            "Failure Tests: the verb's deadline of 20ms passed while this step ran",
            'Ended Tests Failed',
            'Ended Speed Skipped',
            'End TimedOut',
        ]);
        expect(await within(lateWrite.promise, 'the late write answered')).toBeInstanceOf(StepEnded);
    });
});

describe('declarations a step writes against', function () {
    // A metric or an event is taken only as the project declares it: its name, its unit and direction, its fields and
    // their types. One that doesn't match throws and is never written.
    test('metrics and events', async function () {
        const answers: string[] = [];
        const attempt = function (write: () => void): void {
            try {
                write();
                answers.push('taken');
            }
            catch(error) {
                answers.push(error instanceof Error ? error.message : String(error));
            }
        };
        const project: Project = {
            name: 'example',
            metrics: [{ name: 'build', unit: 's', better: 'Lower' }],
            events: [{ name: 'BlockBuilt', fields: [{ name: 'block', type: 'String' }] }],
            measure: {
                steps: [
                    stepOf('Speed', 'Measure', async function (context: Context) {
                        attempt(() => context.metric({ name: 'build', value: 41.2, unit: 's', better: 'Lower', measured: 'Measured' }));
                        attempt(() => context.metric({ name: 'tests', unit: 's', better: 'Lower', measured: 'Unchanged' }));
                        attempt(() => context.metric({ name: 'build', unit: 'ms', better: 'Lower', measured: 'NotQuiet' }));
                        attempt(() => context.event({ name: 'BlockBuilt', fields: [{ name: 'block', value: 'stage3' }] }));
                        attempt(() => context.event({ name: 'BlockBuilt', fields: [{ name: 'block', value: 3 }] }));
                        attempt(() => context.event({ name: 'BlockLost', fields: [] }));
                        return undefined;
                    }),
                ],
            },
        };
        const ran = await runVerb(project, { arguments: ['measure'], directory: scratch.directory() });
        expect(ran.exit).toBe(0);
        expect(answers).toEqual([
            'taken',
            'steward: the metric "tests" isn\'t one the project declares',
            'steward: the metric "build" is declared in s, Lower is better, and was given in ms, Lower is better',
            'taken',
            "steward: the event BlockBuilt's field block is declared String",
            'steward: the event "BlockLost" isn\'t one the project declares',
        ]);
        expect(recordOf(ran)).toEqual(['Begin Measure', 'Started Speed', 'Metric build', 'Event BlockBuilt', 'Ended Speed Passed', 'End Passed']);
    });

    // A generated file is written only by generate, and only under the project's root.
    test('generated files stay under the root and on generate', async function () {
        const answers: string[] = [];
        const attempt = function (write: () => void): void {
            try {
                write();
                answers.push('taken');
            }
            catch(error) {
                answers.push(error instanceof Error ? error.message : String(error));
            }
        };
        const directory = scratch.directory();
        const project: Project = {
            name: 'example',
            generate: {
                steps: [
                    stepOf('Tables', 'Build', async function (context: Context) {
                        attempt(() => context.generated('../outside.txt', 'x'));
                        attempt(() => context.generated('/outside.txt', 'x'));
                        return undefined;
                    }),
                ],
            },
            verify: {
                steps: [
                    stepOf('Tests', 'Test', async function (context: Context) {
                        attempt(() => context.generated('inside.txt', 'x'));
                        return undefined;
                    }),
                ],
            },
        };
        expect((await runVerb(project, { arguments: ['generate'], directory: directory })).exit).toBe(0);
        expect((await runVerb(project, { arguments: ['verify'], directory: directory })).exit).toBe(0);
        expect(answers.map((answer) => answer.slice(0, 40))).toEqual([
            "steward: a generated file's path is rela",
            "steward: a generated file's path is rela",
            'steward: only generate writes generated ',
        ]);
        expect(NodeFileSystem.readdirSync(directory)).toEqual([]);
    });
});

describe('explain of a record', function () {
    // Explain says a record in plain words, from a file or from a log among a runner's other lines: what ran, what
    // failed and why with the command that reruns it, and what wasn't judged. Its own record holds the declaration.
    test.each(['File', 'Log'])('in a %s', async function (form: string) {
        const directory = scratch.directory();
        const failed = await runVerb(explainedProject(), { arguments: form === 'File' ? ['verify', '--record', 'run.jsonl'] : ['verify'], directory: directory });
        expect(failed.exit).toBe(1);
        if(form === 'File') {
            expect(failed.standardOutput).not.toContain('steward-record');
            readRunFile(NodePath.join(directory, 'run.jsonl'), failed.exit);
        }
        else {
            NodeFileSystem.writeFileSync(NodePath.join(directory, 'run.log'), 'runner: starting\n' + failed.standardOutput);
        }
        const explained = await runVerb(explainedProject(), { arguments: ['explain', form === 'File' ? 'run.jsonl' : 'run.log'], directory: directory });
        expect(explained.exit).toBe(0);
        expect(recordOf(explained)).toEqual(['Begin Explain', 'Declaration', 'End Passed']);
        for(const words of [
            'Verify of example: Failed',
            'Compile (Build): Passed in 0.5s',
            'Tests (Test): Passed in 0.5s',
            'Reader (Test): Failed',
            '  Reader: a frame was misread\n',
            '    test reads a frame\n',
            '    at reader/Reader.test.ts:40\n',
            '    | want 3 objects\n    | got 2\n',
            '    rerun it alone: vitest run reader/Reader.test.ts -t "reads a frame"\n',
        ]) {
            expect(explained.standardOutput).toContain(words);
        }
    });

    // A record that doesn't read, or can't be read, is refused, exit 2, saying why in plain words and naming it by the
    // path given, never by the machine's own path; explain's own record still declares the project.
    test.each([
        ['cut.log', 'the log ended with no end line, so the record was cut off (EndLineMissing'],
        ['garbage.json', 'FieldMissing, object 1, field format'],
        ['absent.jsonl', 'The record "absent.jsonl" can\'t be read'],
    ])('%s is refused', async function (path: string, says: string) {
        const directory = scratch.directory();
        NodeFileSystem.writeFileSync(
            NodePath.join(directory, 'cut.log'),
            'steward-record: 1 1/1 eyJ0eXBlIjoiQmVnaW4iLCJmb3JtYXQiOiJTdGV3YXJkUmVjb3JkIiwidmVyc2lvbiI6MSwidmVyYiI6IlZlcmlmeSIsInByb2plY3QiOiJleGFtcGxlIn0=\n',
        );
        NodeFileSystem.writeFileSync(NodePath.join(directory, 'garbage.json'), '{"type":"Begin"}\n');
        const ran = await runVerb(explainedProject(), { arguments: ['explain', path], directory: directory });
        expect(ran.exit).toBe(2);
        expect(ran.standardOutput).toContain(says);
        expect(ran.standardOutput).not.toContain(directory);
        expect(recordOf(ran)).toEqual(['Begin Explain', 'Declaration', 'End Refused']);
    });
});
