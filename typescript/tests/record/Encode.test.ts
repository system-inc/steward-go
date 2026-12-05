// Holds the writer's pieces to their rules on their own: text cut to its bound in code points, a Failure's last
// lines kept, JSON written on one line with its fields in their table's order, and an object framed in pieces that
// each fit a line.

import { Buffer } from 'node:buffer';

import { describe, expect, test } from 'vitest';

import { compactJson, compareCodePoints, encodeObject, failureLines, jsonString, oneLine, shorten } from '../../source/record/Encode.ts';
import { FrameLineBound, frameLines, PiecesBound } from '../../source/record/Writer.ts';
import { expectCut } from './Examples.ts';

// A text at its bound is kept whole; a longer one keeps its start and ends saying how long it was, the whole within
// the bound, counted in code points so a character past the Basic Multilingual Plane counts once.
describe('shorten', function () {
    test('a text at its bound is kept whole', function () {
        expect(shorten('a'.repeat(400), 400)).toBe('a'.repeat(400));
        expect(shorten('😀'.repeat(400), 400)).toBe('😀'.repeat(400));
    });

    test('a text past its bound is cut with the marker', function () {
        const cut = shorten('a'.repeat(401), 400);
        expectCut('cut', cut, 400, 401);
        expect(cut).toBe('a'.repeat(400 - ' [cut from 401 characters]'.length) + ' [cut from 401 characters]');
    });

    test('code points are counted, never halved', function () {
        const cut = shorten('😀'.repeat(5000), 4000);
        expectCut('cut', cut, 4000, 5000);
        expect(cut.toWellFormed()).toBe(cut);
        expect(cut).toBe('😀'.repeat(4000 - ' [cut from 5000 characters]'.length) + ' [cut from 5000 characters]');
    });

    test('a lone surrogate is replaced', function () {
        expect(shorten('a\uD800b', 400)).toBe('a�b');
    });
});

// A Failure keeps its tool's last 30 lines, since they say most; past 30 the first kept says how many came before
// and from how many, and every line is held to 400 characters.
describe('failureLines', function () {
    const numbered = function (count: number): string[] {
        return Array.from({ length: count }, (_, index) => 'line ' + String(index + 1));
    };

    test('30 lines are kept whole', function () {
        expect(failureLines(numbered(30))).toEqual(numbered(30));
    });

    test('past 30 the last 29 are kept after the marker line', function () {
        const kept = failureLines(numbered(31));
        expect(kept.length).toBe(30);
        expect(kept[0]).toBe('[the first 2 lines cut, from 31]');
        expect(kept.slice(1)).toEqual(numbered(31).slice(2));
        expect(failureLines(numbered(1000))[0]).toBe('[the first 971 lines cut, from 1000]');
    });

    test('each line is held to its bound', function () {
        const kept = failureLines(['short', '€'.repeat(401)]);
        expect(kept[0]).toBe('short');
        expectCut('long line', kept[1], 400, 401);
    });
});

// A line holds no control, format, line or paragraph separator character: each run of them becomes one space, and a
// run at either end is dropped, before the line is held to its bound with the roots taken out first.
describe('oneLine', function () {
    test('each run becomes one space, and a run at either end is dropped', function () {
        expect(oneLine("\nthis run's stage\r\n\tis\u200bbuild\u202e")).toBe("this run's stage is build");
        expect(oneLine('a\u2028b\u2029c\u0085d')).toBe('a b c d');
        expect(oneLine('  spaces stay  ')).toBe('  spaces stay  ');
        expect(oneLine('\n\t\u200b')).toBe('');
        expect(oneLine('')).toBe('');
    });

    test("a step's reason is written on one line, its root out and held to its bound", function () {
        const encoded = encodeObject({ type: 'StepEnded', name: 'Assemble', phase: 'Package', outcome: 'Skipped', seconds: 0, reason: 'in /work/project\n' + 'é'.repeat(500) }, [
            '/work/project',
        ]);
        const written: unknown = JSON.parse(encoded.text ?? '');
        const reason = typeof written === 'object' && written !== null && 'reason' in written ? written.reason : undefined;
        if(typeof reason !== 'string') {
            throw new Error('the StepEnded holds no reason: ' + String(encoded.text));
        }
        expectCut('reason', reason, 400, 505);
        expect(reason.startsWith('in . éé')).toBe(true);
    });
});

// A JSON string any parser reads back as the same text, on one line: quotes, backslashes and every control character
// escaped, characters past ASCII written as themselves.
test('jsonString', function () {
    const text = 'a "quoted" \\ line\nand\r\ttab \u0000\u001f é 😀';
    const written = jsonString(text);
    expect(written).toBe('"a \\"quoted\\" \\\\ line\\nand\\r\\ttab \\u0000\\u001f é 😀"');
    expect(JSON.parse(written)).toBe(text);
    expect(written).not.toMatch(/[\u0000-\u001f]/u);
});

// Keys sort by code point, the order UTF-8's bytes give, which is not UTF-16's: U+FFFF comes before an emoji,
// though its UTF-16 unit is larger than the emoji's first.
test('compareCodePoints', function () {
    expect(compareCodePoints('￿', '😀')).toBeLessThan(0);
    expect(compareCodePoints('😀', '￿')).toBeGreaterThan(0);
    expect(compareCodePoints('ab', 'abc')).toBeLessThan(0);
    expect(compareCodePoints('same', 'same')).toBe(0);
    const encoded = encodeObject(
        {
            type: 'Machine',
            toolchains: new Map([
                ['😀', '1'],
                ['￿', '2'],
                ['b', '3'],
            ]),
        },
        [],
    );
    expect(encoded.text).toBe('{"type":"Machine","toolchains":{"b":"3","￿":"2","😀":"1"}}');
});

// Compacting takes out the whitespace between tokens and only there, and refuses text that isn't exactly one value.
test('compactJson', function () {
    expect(compactJson(' { "a" : [ 1 , 2 ] ,\n "b" : " x \\" y " } ')).toBe('{"a":[1,2],"b":" x \\" y "}');
    expect(compactJson('{"a":1} {"b":2}')).toBeUndefined();
    expect(compactJson('')).toBeUndefined();
    expect(compactJson('null')).toBe('null');
});

// Each object's fields come out in their table's order, type first, with Begin's format and version written for
// the caller; a value no record holds is named with the reader's reason and field.
describe('encodeObject', function () {
    test('fields in their table order', function () {
        expect(encodeObject({ type: 'Begin', verb: 'Verify', project: 'example' }, []).text).toBe(
            '{"type":"Begin","format":"StewardRecord","version":1,"verb":"Verify","project":"example"}',
        );
        expect(encodeObject({ type: 'Machine', operatingSystem: 'macOS', operatingSystemVersion: '27.2', cores: 16 }, []).text).toBe(
            '{"type":"Machine","cores":16,"os":"macOS","osVersion":"27.2"}',
        );
    });

    test('a count that is not whole', function () {
        expect(encodeObject({ type: 'Count', name: 'c', value: 1.5 }, []).problem).toEqual({ reason: 'FieldWrongType', path: 'value', line: 0, objectNumber: 0 });
    });

    test('an empty baseline', function () {
        expect(encodeObject({ type: 'Baseline', value: '' }, []).problem?.reason).toBe('FieldMissing');
    });

    test('a baseline spread over lines is written on one', function () {
        expect(encodeObject({ type: 'Baseline', value: '{\n  "a": 1\n}' }, []).text).toBe('{"type":"Baseline","value":{"a":1}}');
    });
});

// The longest object that fits: 64 pieces each as long as a line allows. One byte more needs a 65th piece and is
// refused. For object 1 the longest header is `steward-record: 1 64/64 `, 24 bytes, leaving room for 16360
// characters of base64, which is 12270 bytes.
describe('frameLines', function () {
    const pieceBytes = 12270;

    test('64 full pieces fit, each line within the bound', function () {
        const framed = frameLines(1, new Uint8Array(pieceBytes * PiecesBound).fill(0x61));
        if(framed === undefined) {
            throw new Error('an object of 64 full pieces was refused');
        }
        const lines = Buffer.from(framed).toString('latin1').split('\n');
        expect(lines.pop()).toBe('');
        expect(lines.length).toBe(PiecesBound);
        for(const [index, line] of lines.entries()) {
            expect(line.startsWith('steward-record: 1 ' + String(index + 1) + '/64 ')).toBe(true);
            expect(line.length).toBeLessThanOrEqual(FrameLineBound);
        }
        // The last piece fills its line exactly.
        expect(lines[63]?.length).toBe(FrameLineBound);
    });

    test('one byte more is refused', function () {
        expect(frameLines(1, new Uint8Array(pieceBytes * PiecesBound + 1))).toBeUndefined();
    });

    test('a small object is one piece', function () {
        expect(Buffer.from(frameLines(7, new Uint8Array([0x7b, 0x7d])) ?? new Uint8Array()).toString('latin1')).toBe('steward-record: 7 1/1 e30=\n');
    });

    test('a long object number still keeps every line within the bound', function () {
        const framed = frameLines(1234567, new Uint8Array(700000));
        if(framed === undefined) {
            throw new Error('an object of 700000 bytes was refused');
        }
        for(const line of Buffer.from(framed).toString('latin1').split('\n')) {
            expect(line.length).toBeLessThanOrEqual(FrameLineBound);
        }
    });
});
