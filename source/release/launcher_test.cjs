// Holds the npm launcher beside it, launcher.cjs, to its two rules by running it under this node on an install written
// out in a temporary directory: a binary that differs from the sums the dispatcher was released with is never run, and
// a missing binary or platform package exits other than 0 naming it. It also holds a binary's arguments, exit code and
// a signal that stopped it to be passed through as a shell says them. The platform binary is a node script, so nothing
// starts but this node. It needs no package, only node's own test runner:
//
//     node --test source/release/launcher_test.cjs
'use strict';

const assert = require('node:assert/strict');
const childProcess = require('node:child_process');
const crypto = require('node:crypto');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { after, describe, test } = require('node:test');

// Every install is written under one temporary directory, removed when the suite ends.
const scratchRoot = fs.mkdtempSync(path.join(os.tmpdir(), 'steward-launcher-'));

after(function () {
    fs.rmSync(scratchRoot, { recursive: true, force: true });
});

// The launcher with its placeholders filled as Launcher in launcher.go fills them, for a package @example/tool whose
// binary is tool.
function filledLauncher() {
    return fs.readFileSync(path.join(__dirname, 'launcher.cjs'), 'utf8')
        .replaceAll('__NAME__', 'tool')
        .replaceAll('__PACKAGE_SCOPE__', '@example')
        .replaceAll('__PLATFORM_PACKAGE_PREFIX__', '@example/tool-')
        .replaceAll('__OVERRIDE_VARIABLE__', 'TOOL_BINARY')
        .replaceAll('__SUMS_FILE_NAME__', 'SHA256SUMS')
        .replaceAll('__BINARY__', 'tool');
}

// A platform binary: a node script run through this node by its first line.
function binaryScript(body) {
    return '#!' + process.execPath + '\n' + body + '\n';
}

// Writes each file, by its path relative to directory with forward slashes, making the directories it needs.
function writeFiles(directory, files) {
    for (const [relative, content] of Object.entries(files)) {
        const full = path.join(directory, ...relative.split('/'));
        fs.mkdirSync(path.dirname(full), { recursive: true });
        fs.writeFileSync(full, content);
    }
}

// Writes out, in a fresh directory of its own, an install as node_modules arranges a scope, for the platform this node
// runs on: the dispatcher, holding the filled launcher and a SHA256SUMS of its platform package's binary, and that
// platform package, its binary the script given. preload is a script node requires before the launcher.
function install(script) {
    const root = fs.mkdtempSync(path.join(scratchRoot, 'case-'));
    // process.platform and process.arch are npm's spelling, the one the launcher looks for.
    const platformName = 'tool-' + process.platform + '-' + process.arch;
    const scope = 'node_modules/@example';
    const sum = crypto.createHash('sha256').update(script).digest('hex');
    writeFiles(root, {
        [scope + '/' + platformName + '/package.json']: JSON.stringify({ name: '@example/' + platformName, version: '1.2.3' }) + '\n',
        [scope + '/' + platformName + '/bin/tool']: script,
        [scope + '/tool/package.json']: JSON.stringify({ name: '@example/tool', version: '1.2.3' }) + '\n',
        [scope + '/tool/SHA256SUMS']: sum + '  ' + platformName + '/bin/tool\n',
        [scope + '/tool/bin/tool']: filledLauncher(),
        'preload.cjs': 'delete process.execve;\n',
    });
    const binary = path.join(root, scope, platformName, 'bin', 'tool');
    fs.chmodSync(binary, 0o755);
    return {
        root: root,
        launcher: path.join(root, scope, 'tool', 'bin', 'tool'),
        platformDirectory: path.join(root, scope, platformName),
        binary: binary,
        preload: path.join(root, 'preload.cjs'),
    };
}

// Runs this node with the arguments given, in the install's root, with a home and a cache of its own there, where the
// launcher keeps a verdict, so nothing of the machine's reaches it or is written. It answers what node printed and how
// it ended: its exit status, or null when a signal ended it.
function runNode(installed, nodeArguments) {
    const result = childProcess.spawnSync(process.execPath, nodeArguments, {
        cwd: installed.root,
        encoding: 'utf8',
        env: { HOME: path.join(installed.root, 'home'), XDG_CACHE_HOME: path.join(installed.root, 'cache') },
        timeout: 30_000,
    });
    if (result.error !== undefined) {
        throw result.error;
    }
    return { output: result.stdout, said: result.stderr, status: result.status };
}

describe('the launcher', function () {
    // A binary matching its sum runs with the arguments given, and its exit code is the launcher's.
    test('runs the binary its sum names', function () {
        const installed = install(binaryScript("process.stdout.write('ran ' + process.argv.slice(2).join(' ') + '\\n'); process.exit(3);"));
        const ran = runNode(installed, [installed.launcher, 'first', 'second']);
        assert.equal(ran.output, 'ran first second\n');
        assert.equal(ran.status, 3);
    });

    // A binary changed after its release is never run.
    test("refuses a binary that doesn't match its sum", function () {
        const installed = install(binaryScript("process.stdout.write('ran\\n');"));
        fs.writeFileSync(installed.binary, binaryScript("process.stdout.write('tampered\\n');"));
        const ran = runNode(installed, [installed.launcher]);
        assert.equal(ran.output, '');
        assert.equal(ran.status, 1);
        assert.ok(ran.said.includes("doesn't match the checksum tool was released with, so it was not run"), ran.said);
    });

    // A missing binary, and a missing platform package, each exit 1 naming what is missing, and run nothing.
    test('refuses a missing binary and a missing platform package', function () {
        const installed = install(binaryScript("process.stdout.write('ran\\n');"));
        fs.unlinkSync(installed.binary);
        const missingBinary = runNode(installed, [installed.launcher]);
        assert.equal(missingBinary.output, '');
        assert.equal(missingBinary.status, 1);
        assert.ok(missingBinary.said.includes('is installed, and its binary is missing at'), missingBinary.said);

        fs.rmdirSync(path.join(installed.platformDirectory, 'bin'));
        fs.unlinkSync(path.join(installed.platformDirectory, 'package.json'));
        fs.rmdirSync(installed.platformDirectory);
        const missingPackage = runNode(installed, [installed.launcher]);
        assert.equal(missingPackage.output, '');
        assert.equal(missingPackage.status, 1);
        assert.ok(missingPackage.said.includes('is not installed'), missingPackage.said);
    });

    // A binary a signal stopped exits 128 and the signal's number, as a shell says it, never 0. The binary stops
    // itself; where node can replace itself with the binary the caller would see the signal with nothing between, so
    // the preload takes that away and the launcher's own wait is the one seen.
    test('exits as a shell says a signal', function () {
        // The binary signals its own process, by its own pid, and nothing else.
        const installed = install(binaryScript("process.kill(process.pid, 'SIGTERM');"));
        const ran = runNode(installed, ['--require', installed.preload, installed.launcher]);
        assert.equal(ran.status, 128 + 15);
    });
});
