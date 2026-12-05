// Holds readMachine to what the record's Machine may say: every fact read from the machine's own commands or files,
// never told, each held to its pattern and bounded in time, and a fact that can't be read left out rather than
// guessed. Every read here is a fake; none runs sysctl or reads /proc.

import { afterAll, describe, expect, test } from 'vitest';

import type { Machine } from '../../source/record/Objects.ts';
import type { MachineReader, VersionCommand } from '../../source/steward/Machine.ts';
import { readMachine, versionIn } from '../../source/steward/Machine.ts';
import type { Project } from '../../source/steward/Project.ts';
import { VariableEvent } from '../../source/steward/Inputs.ts';
import { readRunLog, recordOf, runVerb, Scratch, stepOf, untilAborted, verifyProject } from './Support.ts';

const scratch = new Scratch('steward-machine-');

afterAll(function () {
    scratch.remove();
});

// What a fake machine is given: each command, its name and arguments joined by spaces, to what it prints, and each
// file to its text. A command or file it isn't given fails, as one the machine doesn't have would.
interface MachineGiven {
    readonly system: string;
    readonly commands?: Readonly<Record<string, string>>;
    readonly files?: Readonly<Record<string, string>>;
    readonly cores?: number;
    readonly boundMilliseconds?: number;
    // Commands that wait for their signal to be aborted before they fail.
    readonly hang?: ReadonlyArray<string>;
    // Commands that never listen to their signal, and answer only once the test lets them go.
    readonly ignoring?: ReadonlyArray<string>;
}

// Answers a run's reads of the machine from what it is given, never from the machine the test runs on, keeping each
// command it ran with the variables it was handed, and each file it read.
class FakeMachine {
    readonly given: MachineGiven;
    readonly asked = new Map<string, string[]>();
    readonly filesRead: string[] = [];
    readonly released: Promise<void>;
    release: () => void = function () {};

    constructor(given: MachineGiven) {
        this.given = given;
        this.released = new Promise<void>((resolve) => {
            this.release = resolve;
        });
    }

    reader(): MachineReader {
        const given = this.given;
        const cores = given.cores;
        return {
            system: given.system,
            command: async (signal: AbortSignal, name: string, variables: ReadonlyMap<string, string>, argumentsGiven: ReadonlyArray<string>): Promise<string> => {
                const command = [name, ...argumentsGiven].join(' ');
                this.asked.set(
                    command,
                    [...variables].map(([variable, value]) => variable + '=' + value),
                );
                if(given.ignoring?.includes(command) === true) {
                    await this.released;
                    throw new Error('not on this machine');
                }
                if(given.hang?.includes(command) === true) {
                    await untilAborted(signal);
                    throw new Error('stopped');
                }
                const output = given.commands?.[command];
                if(output === undefined) {
                    throw new Error('not on this machine');
                }
                return output;
            },
            readFile: async (path: string): Promise<string> => {
                this.filesRead.push(path);
                const text = given.files?.[path];
                if(text === undefined) {
                    throw new Error('not on this machine');
                }
                return text;
            },
            ...(cores !== undefined ? { cores: (): number => cores } : {}),
            ...(given.boundMilliseconds !== undefined ? { boundMilliseconds: given.boundMilliseconds } : {}),
        };
    }
}

// What a Mac's reads print.
const macCommands: Readonly<Record<string, string>> = {
    '/usr/sbin/sysctl -n hw.model': 'Mac16,9\n',
    '/usr/sbin/sysctl -n machdep.cpu.brand_string': 'Apple M4 Max\n',
    '/usr/sbin/sysctl -n hw.ncpu': '16\n',
    '/usr/sbin/sysctl -n hw.memsize': '68719476736\n',
    '/usr/sbin/sysctl -n vm.loadavg': '{ 2.438 2.90 2.71 }\n',
    '/usr/bin/sw_vers -productVersion': '27.2\n',
    'node --version': 'v24.14.1\n',
    'swift --version': 'Apple Swift version 6.1 (swiftlang-6.1.0.110.21 clang-1700.0.13.3)\nTarget: arm64-apple-macosx27.0\n',
};

// A project that declares toolchains and names ways to ask their versions, and holds verify with one passing step.
function machineProject(toolchains: Readonly<Record<string, string>>, versions: Readonly<Record<string, VersionCommand>> = {}): Project {
    return {
        name: 'example',
        toolchains: new Map(Object.entries(toolchains)),
        toolchainVersions: new Map(Object.entries(versions)),
        verify: { steps: [stepOf('Tests', 'Test')] },
    };
}

function readOnce(fake: FakeMachine, project: Project): Promise<Machine | undefined> {
    return readMachine(new AbortController().signal, fake.reader(), project);
}

describe('reading the machine', function () {
    // A Mac's fields come from sysctl and sw_vers by their whole paths; node, declared and named no way, is asked by
    // `node --version`; swift is asked the way the project names; go, declared and named no way, isn't asked.
    test('on a Mac', async function () {
        const fake = new FakeMachine({ system: 'darwin', commands: macCommands });
        const project = machineProject({ go: '1.27.4', swift: '6.1', node: '24.14.1' }, { swift: { name: 'swift', arguments: ['--version'] } });
        const machine = await readOnce(fake, project);
        expect(machine).toStrictEqual({
            type: 'Machine',
            model: 'Mac16,9',
            chip: 'Apple M4 Max',
            cores: 16,
            memoryBytes: 68719476736,
            operatingSystem: 'macOS',
            operatingSystemVersion: '27.2',
            load: 2.44,
            toolchains: new Map([
                ['node', '24.14.1'],
                ['swift', '6.1'],
            ]),
        });
        expect([...(machine?.toolchains?.keys() ?? [])]).toEqual(['node', 'swift']);
        expect([...fake.asked.keys()].filter((command) => command.startsWith('go'))).toEqual([]);
        expect(fake.filesRead).toEqual([]);
    });

    // A Linux machine's fields come from /proc and /etc/os-release, and no command runs but the toolchains'.
    test('on Linux', async function () {
        const fake = new FakeMachine({
            system: 'linux',
            commands: { 'node --version': 'v22.3.0\n' },
            files: {
                '/proc/cpuinfo':
                    'processor\t: 0\nvendor_id\t: AuthenticAMD\nmodel\t\t: 1\nmodel name\t: AMD EPYC 7763 64-Core Processor\n\n' +
                    'processor\t: 1\nmodel name\t: AMD EPYC 7763 64-Core Processor\n\nprocessor\t: 2\n\nprocessor\t: 3\n',
                '/proc/meminfo': 'MemTotal:       16303428 kB\nMemFree:         1234 kB\n',
                '/proc/loadavg': '0.52 0.58 0.59 1/389 12345\n',
                '/etc/os-release': 'PRETTY_NAME="Debian GNU/Linux 12 (bookworm)"\nNAME="Debian GNU/Linux"\nVERSION_ID="12"\nID=debian\n',
            },
        });
        const machine = await readOnce(fake, machineProject({ node: '22.3.0' }));
        expect(machine).toStrictEqual({
            type: 'Machine',
            chip: 'AMD EPYC 7763 64-Core Processor',
            cores: 4,
            memoryBytes: 16303428 * 1024,
            operatingSystem: 'Debian GNU/Linux',
            operatingSystemVersion: '12',
            load: 0.52,
            toolchains: new Map([['node', '22.3.0']]),
        });
        expect([...fake.asked.keys()]).toEqual(['node --version']);
    });

    // A board names itself in cpuinfo's Model; memory in another unit than kB, and an os-release value holding an
    // escape, are left out rather than misread.
    test('on a Linux board', async function () {
        const fake = new FakeMachine({
            system: 'linux',
            files: {
                '/proc/cpuinfo': 'processor\t: 0\nprocessor\t: 1\nHardware\t: BCM2835\nModel\t\t: Raspberry Pi 4 Model B Rev 1.4\n',
                '/proc/meminfo': 'MemTotal:       3884 MB\n',
                '/etc/os-release': "NAME='Fedora Linux'\nVERSION_ID=\"4\\\"0\"\n",
            },
        });
        expect(await readOnce(fake, machineProject({}))).toStrictEqual({
            type: 'Machine',
            model: 'Raspberry Pi 4 Model B Rev 1.4',
            cores: 2,
            operatingSystem: 'Fedora Linux',
        });
    });

    // A system with no read of its own says only the processors Node knows of, and runs no command.
    test('elsewhere', async function () {
        const fake = new FakeMachine({ system: 'win32', commands: macCommands, cores: 8 });
        expect(await readOnce(fake, machineProject({}))).toStrictEqual({ type: 'Machine', cores: 8 });
        expect([...fake.asked.keys()]).toEqual([]);
    });

    // A reader that reads nothing answers no Machine at all, since an object with no fields would say only that
    // nothing was read.
    test('nothing read answers undefined', async function () {
        expect(await readOnce(new FakeMachine({ system: 'linux' }), machineProject({ node: '24.14.1' }))).toBeUndefined();
        expect(await readOnce(new FakeMachine({ system: 'win32' }), machineProject({}))).toBeUndefined();
        expect(await readMachine(new AbortController().signal, { system: 'darwin' }, machineProject({}))).toStrictEqual({ type: 'Machine', operatingSystem: 'macOS' });
    });

    // Each value that doesn't fit its pattern, a path, an address and a line break among them, is left out rather
    // than written or guessed.
    test('values outside their patterns are left out', async function () {
        const fake = new FakeMachine({
            system: 'darwin',
            commands: {
                '/usr/sbin/sysctl -n hw.model': '/Users/someone/model\n',
                '/usr/sbin/sysctl -n machdep.cpu.brand_string': 'someone@example.com\n',
                '/usr/sbin/sysctl -n hw.ncpu': '-3\n',
                '/usr/sbin/sysctl -n hw.memsize': '99999999999999999\n',
                '/usr/sbin/sysctl -n vm.loadavg': '{ lots }\n',
                '/usr/bin/sw_vers -productVersion': '27.2 beta\nsecond line\n',
                'node --version': 'devel +4f2a1c9 /home/someone/node\n',
                'zig version': '/opt/zig/0.13.0\n',
            },
        });
        const project = machineProject({ node: '24.14.1', zig: '0.13.0' }, { zig: { name: 'zig', arguments: ['version'] } });
        // The system is the platform's own word, read from no command, so it is the one field left.
        expect(await readOnce(fake, project)).toStrictEqual({ type: 'Machine', operatingSystem: 'macOS' });
    });

    // A read that runs out its bound is left out, whether it listens to its signal or not, and the reads beside it
    // are kept; the whole read takes about the bound, not the read's own time.
    test('a read past its bound is left out', async function () {
        const fake = new FakeMachine({
            system: 'darwin',
            commands: macCommands,
            boundMilliseconds: 30,
            hang: ['/usr/sbin/sysctl -n hw.model'],
            ignoring: ['node --version'],
        });
        const began = Date.now();
        const machine = await readOnce(fake, machineProject({ node: '24.14.1' }));
        const took = Date.now() - began;
        fake.release();
        expect(took).toBeLessThan(1000);
        expect(machine?.model).toBeUndefined();
        expect(machine?.toolchains).toBeUndefined();
        expect(machine?.chip).toBe('Apple M4 Max');
    });

    // Aborting the signal stops every read still running, long before their bound.
    test('an aborted signal stops every read', async function () {
        const fake = new FakeMachine({ system: 'darwin', hang: Object.keys(macCommands) });
        const stop = new AbortController();
        const began = Date.now();
        const reading = readMachine(stop.signal, fake.reader(), machineProject({ node: '24.14.1' }));
        setTimeout(() => stop.abort(), 10);
        expect(await reading).toStrictEqual({ type: 'Machine', operatingSystem: 'macOS' });
        expect(Date.now() - began).toBeLessThan(1000);
    });

    // A toolchain is asked the way the project names, with the variables it names; node by its default when the
    // project names none; and one with no way to ask is left out.
    test('toolchain versions', async function () {
        const fake = new FakeMachine({
            system: 'linux',
            commands: {
                '/opt/toolchains/go/bin/go env GOVERSION': 'go1.26.2\n',
                'node --version': 'v22.3.0\n',
                'make --version': 'GNU Make 4.4.1\n',
            },
        });
        const project = machineProject(
            { go: '1.26.2', node: '22.3.0', make: '4.4.1' },
            { go: { name: '/opt/toolchains/go/bin/go', arguments: ['env', 'GOVERSION'], variables: new Map([['GOTOOLCHAIN', 'local']]) } },
        );
        const machine = await readOnce(fake, project);
        expect(machine?.toolchains).toStrictEqual(
            new Map([
                ['go', '1.26.2'],
                ['node', '22.3.0'],
            ]),
        );
        expect(fake.asked.get('/opt/toolchains/go/bin/go env GOVERSION')).toEqual(['GOTOOLCHAIN=local']);
        expect(fake.asked.get('node --version')).toEqual([]);
        expect(fake.asked.has('make --version')).toBe(false);
    });
});

describe('versionIn', function () {
    // The version is the first field of the first line that reads as one once a leading word is taken off.
    test.each([
        ['v24.14.1\n', '24.14.1'],
        ['Apple Swift version 6.1 (swiftlang-6.1.0.110.21)\nTarget: arm64\n', '6.1'],
        ['go1.28rc1', '1.28rc1'],
        ['v22.3.0-nightly', '22.3.0-nightly'],
        ['GNU Make 4.4.1', '4.4.1'],
        ['no version here', ''],
        ['nothing on the first line\nv1.2.3', ''],
        ['24', ''],
        ['', ''],
    ])('%j reads as %j', function (output: string, version: string) {
        expect(versionIn(output)).toBe(version);
    });
});

describe('the Machine in a run', function () {
    // The Machine is written before the first step object, even a step that ends Skipped with no StepStarted, as the
    // first step of a fill that measures nothing does. That fill judged nothing, so it is Refused.
    test('comes before a skipped first step', async function () {
        const fake = new FakeMachine({ system: 'darwin', commands: macCommands });
        const project = verifyProject(stepOf('Speed', 'Measure'));
        const ran = await runVerb(project, { arguments: ['verify'], directory: scratch.directory(), variables: new Map([[VariableEvent, 'Fill']]), machine: fake.reader() });
        expect(ran.exit).toBe(2);
        expect(recordOf(ran)).toEqual(['Begin Verify', 'Machine', 'Ended Speed Skipped', 'End Refused']);
    });

    // A run refused before any step writes no Machine, and explain, which runs no step, reads none.
    test('is not written when nothing runs', async function () {
        const refused = await runVerb(machineProject({}), {
            arguments: ['verify'],
            directory: scratch.directory(),
            variables: new Map([[VariableEvent, 'Sometime']]),
            machine: new FakeMachine({ system: 'darwin', commands: macCommands }).reader(),
        });
        expect(refused.exit).toBe(2);
        expect(recordOf(refused)).toEqual(['Begin Verify', 'End Refused']);

        const fake = new FakeMachine({ system: 'darwin', commands: macCommands });
        const explained = await runVerb(machineProject({}), { arguments: ['explain', '--record', 'Log'], directory: scratch.directory(), machine: fake.reader() });
        expect(explained.exit).toBe(0);
        expect(recordOf(explained)).toEqual(['Begin Explain', 'Declaration', 'End Passed']);
        expect([...fake.asked.keys()]).toEqual([]);
        expect(fake.filesRead).toEqual([]);
    });

    // An Environment handed no MachineReader writes no Machine, even for a project that declares node.
    test('is not written without a reader', async function () {
        const ran = await runVerb(machineProject({ node: '24.14.1' }), { arguments: ['verify'], directory: scratch.directory() });
        expect(ran.exit).toBe(0);
        expect(recordOf(ran)).toEqual(['Begin Verify', 'Started Tests', 'Ended Tests Passed', 'End Passed']);
    });

    // The Machine a run writes is the one its reader read.
    test('holds what was read', async function () {
        const fake = new FakeMachine({ system: 'win32', cores: 8 });
        const ran = await runVerb(machineProject({}), { arguments: ['verify'], directory: scratch.directory(), machine: fake.reader() });
        const machine = readRunLog(ran).objects.find((read) => read.object.type === 'Machine');
        expect(machine?.text).toBe('{"type":"Machine","cores":8}');
    });

    // A way to ask a toolchain the project doesn't declare, or one that names no program, refuses the run, since the
    // declaration and the record would say different things.
    test.each([
        [{ rust: { name: 'rustc', arguments: ['--version'] } }, '"rust"'],
        [{ node: { name: '', arguments: ['--version'] } }, 'names no program'],
    ])('a version way %j is refused', async function (versions: Readonly<Record<string, VersionCommand>>, says: string) {
        const ran = await runVerb(machineProject({ node: '24.14.1' }, versions), { arguments: ['verify'], directory: scratch.directory() });
        expect(ran.exit).toBe(2);
        expect(ran.standardError).toContain(says);
    });
});
