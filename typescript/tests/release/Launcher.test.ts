// Holds the release package's npm launcher to its two rules by running it under this suite's node on an install laid
// out in a temporary directory: a binary that differs from the sums the dispatcher was released with is never run,
// and a missing binary or platform package exits other than 0 naming it. It also holds a binary's arguments, exit
// code and a signal that stopped it to be passed through as a shell says them. The platform binary is a node script,
// so nothing starts but this node.

import * as NodeChildProcess from 'node:child_process';
import * as NodeCrypto from 'node:crypto';
import * as NodeFileSystem from 'node:fs';
import * as NodePath from 'node:path';

import { afterAll, describe, expect, test } from 'vitest';

import { layFiles, Scratch } from '../steward/Support.ts';

const scratch = new Scratch('steward-launcher-');

afterAll(function () {
    scratch.remove();
});

// The launcher's source, found by walking up from this file to the repository that holds release/launcher.cjs, so
// the test finds it wherever the repository sits.
function launcherSource(): string {
    let directory = import.meta.dirname;
    for(;;) {
        const source = NodePath.join(directory, 'release', 'launcher.cjs');
        if(NodeFileSystem.existsSync(source)) {
            return NodeFileSystem.readFileSync(source, 'utf8');
        }
        const parent = NodePath.dirname(directory);
        if(parent === directory) {
            throw new Error('no release/launcher.cjs above ' + import.meta.dirname);
        }
        directory = parent;
    }
}

// The launcher with its placeholders filled as the release package's Launcher fills them, for a package
// @example/tool whose binary is tool.
function filledLauncher(): string {
    return launcherSource()
        .replaceAll('__NAME__', 'tool')
        .replaceAll('__PACKAGE_SCOPE__', '@example')
        .replaceAll('__PLATFORM_PACKAGE_PREFIX__', '@example/tool-')
        .replaceAll('__OVERRIDE_VARIABLE__', 'TOOL_BINARY')
        .replaceAll('__SUMS_FILE_NAME__', 'SHA256SUMS')
        .replaceAll('__BINARY__', 'tool');
}

// A platform binary: a node script run through this suite's node by its first line.
function binaryScript(body: string): string {
    return '#!' + process.execPath + '\n' + body + '\n';
}

// An install laid out as node_modules lays out a scope, for the platform this node runs on.
interface Installed {
    readonly root: string;
    readonly launcher: string;
    readonly platformDirectory: string;
    readonly binary: string;
    // A script node requires before the launcher.
    readonly preload: string;
}

// Lays out the dispatcher, holding the filled launcher and a SHA256SUMS of its platform package's binary, and that
// platform package, its binary the script given.
function install(script: string): Installed {
    const root = scratch.directory();
    // process.platform and process.arch are npm's spelling, the one the launcher looks for.
    const platformName = 'tool-' + process.platform + '-' + process.arch;
    const scope = 'node_modules/@example';
    const sum = NodeCrypto.createHash('sha256').update(script).digest('hex');
    layFiles(root, {
        [scope + '/' + platformName + '/package.json']: JSON.stringify({ name: '@example/' + platformName, version: '1.2.3' }) + '\n',
        [scope + '/' + platformName + '/bin/tool']: script,
        [scope + '/tool/package.json']: JSON.stringify({ name: '@example/tool', version: '1.2.3' }) + '\n',
        [scope + '/tool/SHA256SUMS']: sum + '  ' + platformName + '/bin/tool\n',
        [scope + '/tool/bin/tool']: filledLauncher(),
        'preload.cjs': 'delete process.execve;\n',
    });
    const binary = NodePath.join(root, scope, platformName, 'bin', 'tool');
    NodeFileSystem.chmodSync(binary, 0o755);
    return {
        root: root,
        launcher: NodePath.join(root, scope, 'tool', 'bin', 'tool'),
        platformDirectory: NodePath.join(root, scope, platformName),
        binary: binary,
        preload: NodePath.join(root, 'preload.cjs'),
    };
}

// What one run of node printed and how it ended: its exit status, or null when a signal ended it.
interface Ran {
    readonly output: string;
    readonly said: string;
    readonly status: number | null;
}

// Runs this suite's node with the arguments given, in the install's root, with a home and a cache of its own there,
// where the launcher keeps a verdict, so nothing of the machine's reaches it or is written.
function runNode(installed: Installed, nodeArguments: ReadonlyArray<string>): Ran {
    const result = NodeChildProcess.spawnSync(process.execPath, nodeArguments, {
        cwd: installed.root,
        encoding: 'utf8',
        env: { HOME: NodePath.join(installed.root, 'home'), XDG_CACHE_HOME: NodePath.join(installed.root, 'cache') },
        timeout: 30_000,
    });
    if(result.error !== undefined) {
        throw result.error;
    }
    return { output: result.stdout, said: result.stderr, status: result.status };
}

describe('the launcher', function () {
    // A binary matching its sum runs with the arguments given, and its exit code is the launcher's.
    test('runs the binary its sum names', function () {
        const installed = install(binaryScript("process.stdout.write('ran ' + process.argv.slice(2).join(' ') + '\\n'); process.exit(3);"));
        const ran = runNode(installed, [installed.launcher, 'first', 'second']);
        expect(ran.output).toBe('ran first second\n');
        expect(ran.status).toBe(3);
    });

    // A binary changed after its release is never run.
    test("refuses a binary that doesn't match its sum", function () {
        const installed = install(binaryScript("process.stdout.write('ran\\n');"));
        NodeFileSystem.writeFileSync(installed.binary, binaryScript("process.stdout.write('tampered\\n');"));
        const ran = runNode(installed, [installed.launcher]);
        expect(ran.output).toBe('');
        expect(ran.status).toBe(1);
        expect(ran.said).toContain("doesn't match the checksum tool was released with, so it was not run");
    });

    // A missing binary, and a missing platform package, each exit 1 naming what is missing, and run nothing.
    test('refuses a missing binary and a missing platform package', function () {
        const installed = install(binaryScript("process.stdout.write('ran\\n');"));
        NodeFileSystem.unlinkSync(installed.binary);
        const missingBinary = runNode(installed, [installed.launcher]);
        expect(missingBinary.output).toBe('');
        expect(missingBinary.status).toBe(1);
        expect(missingBinary.said).toContain('is installed, and its binary is missing at');

        NodeFileSystem.rmdirSync(NodePath.join(installed.platformDirectory, 'bin'));
        NodeFileSystem.unlinkSync(NodePath.join(installed.platformDirectory, 'package.json'));
        NodeFileSystem.rmdirSync(installed.platformDirectory);
        const missingPackage = runNode(installed, [installed.launcher]);
        expect(missingPackage.output).toBe('');
        expect(missingPackage.status).toBe(1);
        expect(missingPackage.said).toContain('is not installed');
    });

    // A binary a signal stopped exits 128 and the signal's number, as a shell says it, never 0. The binary stops
    // itself; where node can replace itself with the binary the caller would see the signal with nothing between, so
    // the preload takes that away and the launcher's own wait is the one seen.
    test('exits as a shell says a signal', function () {
        const installed = install(binaryScript("process.kill(process.pid, 'SIGTERM');"));
        const ran = runNode(installed, ['--require', installed.preload, installed.launcher]);
        expect(ran.status).toBe(128 + 15);
    });
});
