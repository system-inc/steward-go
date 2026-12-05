#!/usr/bin/env node
'use strict';

// The __NAME__ launcher: it finds the binary for this platform, checks it against the checksums this package was
// released with, and hands the process to it.

const childProcess = require('node:child_process');
const crypto = require('node:crypto');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');

const name = '__NAME__';
const packageScope = '__PACKAGE_SCOPE__';
const platformPackagePrefix = '__PLATFORM_PACKAGE_PREFIX__';
const overrideVariable = '__OVERRIDE_VARIABLE__';
const sumsFileName = '__SUMS_FILE_NAME__';
const binaryStem = '__BINARY__';

// Node's process.platform and process.arch are npm's spelling, the one the platform packages publish under.
const platformPackage = platformPackagePrefix + process.platform + '-' + process.arch;
const binaryFileName = process.platform === 'win32' ? binaryStem + '.exe' : binaryStem;

function fail(message) {
    process.stderr.write(name + ': ' + message + '\n');
    process.exit(1);
}

// An override names the binary a person means to run, usually one they built, which no release checksum describes,
// so it isn't checked. Every way it fails is fatal rather than a fallback, since running a different binary would hand
// them results they'd read as their own build's.
function resolveOverride(requested) {
    const resolved = path.resolve(requested);
    let information;
    try {
        information = fs.statSync(resolved);
    } catch {
        fail(overrideVariable + ' points at ' + resolved + ', and there is nothing there.');
    }
    if (information.isDirectory()) {
        fail(overrideVariable + ' points at ' + resolved + ', which is a directory, not a binary.');
    }
    return resolved;
}

function resolvePlatformPackage() {
    try {
        return path.dirname(require.resolve(platformPackage + '/package.json'));
    } catch {
        return null;
    }
}

// The user cache directory Go's os.UserCacheDir names, where a passing verdict is kept, or null with none.
function cacheDirectory() {
    try {
        if (process.platform === 'win32') {
            return process.env.LOCALAPPDATA || null;
        }
        if (process.platform === 'darwin') {
            return path.join(os.homedir(), 'Library', 'Caches');
        }
        const configured = process.env.XDG_CACHE_HOME;
        return configured && path.isAbsolute(configured) ? configured : path.join(os.homedir(), '.cache');
    } catch {
        return null;
    }
}

function readQuietly(file) {
    try {
        return fs.readFileSync(file, 'utf8');
    } catch {
        return null;
    }
}

// A verdict is written beside its place and renamed in, so two runs never read half of one. One that can't be written
// costs the next run a hash and nothing else, since the binary was already checked.
function rememberQuietly(file, verdict) {
    const temporary = file + '.' + process.pid + '.tmp';
    try {
        fs.mkdirSync(path.dirname(file), { recursive: true });
        fs.writeFileSync(temporary, verdict);
        fs.renameSync(temporary, file);
    } catch {
        try {
            fs.unlinkSync(temporary);
        } catch {
            // Never written.
        }
    }
}

// Each file the platform package ships is checked against the checksums this dispatcher was published with, which
// pins its platform packages to its own version, so a file that differs changed after the release built it: a
// corrupted download or cache, a mirror serving something else, or tampering. Hashing costs every run tens of
// milliseconds, so a passing verdict is remembered with each file's device, inode, size, and modification and change
// times, and honored only while all of them still match: any write moves a change time, which no unprivileged process
// sets back, and a replaced file has a new inode.
function verifyPlatformPackage(packageDirectory) {
    const sumsPath = path.join(__dirname, '..', sumsFileName);
    const sums = readQuietly(sumsPath);
    if (sums === null) {
        fail(sumsPath + ' is missing, so ' + platformPackage + " can't be checked against the release. Reinstall " + name + '.');
    }
    // Lines name files from the directory holding the packages, the package's name without its scope, which is how
    // node_modules lays a scope out.
    const directoryName = platformPackage.slice(packageScope.length + 1);
    const expected = [];
    for (const line of sums.split('\n')) {
        const match = /^([0-9a-f]{64}) {2}(.+)$/.exec(line);
        if (match !== null && match[2].startsWith(directoryName + '/')) {
            expected.push({ hash: match[1], file: path.join(packageDirectory, match[2].slice(directoryName.length + 1)) });
        }
    }
    if (expected.length === 0) {
        fail(sumsPath + ' lists nothing of ' + platformPackage + ", so it can't be checked against the release. Reinstall " + name + '.');
    }
    const identities = expected.map((entry) => {
        let information;
        try {
            information = fs.statSync(entry.file, { bigint: true });
        } catch {
            fail(platformPackage + ' is installed, and ' + entry.file + ', which the release shipped, is missing. Reinstall it.');
        }
        return [entry.hash, information.dev, information.ino, information.size, information.mtimeNs, information.ctimeNs].join(' ');
    });
    const verdict = identities.join('\n');
    const cache = cacheDirectory();
    const verdictPath = cache === null ? null : path.join(cache, name, 'verified-binaries', crypto.createHash('sha256').update(packageDirectory).digest('hex'));
    if (verdictPath !== null && readQuietly(verdictPath) === verdict) {
        return;
    }
    for (const entry of expected) {
        let actual;
        try {
            actual = crypto.createHash('sha256').update(fs.readFileSync(entry.file)).digest('hex');
        } catch (error) {
            fail("couldn't read " + entry.file + ' to check it against the release: ' + error.message);
        }
        if (actual !== entry.hash) {
            fail(
                entry.file + " doesn't match the checksum " + name + ' was released with, so it was not run.\n' +
                '  expected ' + entry.hash + '\n' +
                '  found    ' + actual + '\n' +
                '  It changed after the release built it: a corrupted download or cache, or tampering.\n' +
                '  Reinstall ' + platformPackage + '. To run a build of your own on purpose, set ' + overrideVariable + '.',
            );
        }
    }
    if (verdictPath !== null) {
        rememberQuietly(verdictPath, verdict);
    }
}

function resolveBinary() {
    const requested = (process.env[overrideVariable] || '').trim();
    if (requested) {
        return resolveOverride(requested);
    }
    const packageDirectory = resolvePlatformPackage();
    if (packageDirectory === null) {
        fail(
            'no binary for ' + process.platform + '/' + process.arch + ': ' + platformPackage + ' is not installed.\n' +
            '  If your package manager skipped optional dependencies, reinstall without that flag.\n' +
            '  To run a build of your own, set ' + overrideVariable + '.',
        );
    }
    const binary = path.join(packageDirectory, 'bin', binaryFileName);
    if (!fs.existsSync(binary)) {
        // Named apart from an unsupported platform, since it is a packaging failure and the hunt is for another bug.
        fail(platformPackage + ' is installed, and its binary is missing at ' + binary + '. Reinstall it.');
    }
    verifyPlatformPackage(packageDirectory);
    return binary;
}

const binary = resolveBinary();
const forwarded = process.argv.slice(2);

// The binary replaces this process where the platform allows, so its exit status is the one the caller sees with no
// layer between that could lose it.
if (process.platform !== 'win32' && typeof process.execve === 'function') {
    try {
        process.execve(binary, [binary, ...forwarded], process.env);
    } catch {
        // An older Node, or a platform that won't: the spawn below runs it.
    }
}

const result = childProcess.spawnSync(binary, forwarded, { stdio: 'inherit' });
if (result.error) {
    fail("couldn't run " + binary + ': ' + result.error.message);
}
// A process a signal stopped reports a null status, which is falsy and would read as success, so it exits 128 and the
// signal's number, as a shell says it.
if (result.status === null) {
    const signalNumber = os.constants.signals[result.signal] || 0;
    process.exit(signalNumber ? 128 + signalNumber : 1);
}
process.exit(result.status);
