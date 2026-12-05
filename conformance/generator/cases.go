package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// The objects most cases are built from, each one JSON text as a steward prints it.
const (
	beginVerify      = `{"type":"Begin","format":"StewardReport","version":1,"command":"Verify","project":"example","commit":"0123456789abcdef0123456789abcdef01234567"}`
	machine          = `{"type":"Machine","model":"Mac16,9","chip":"Apple M4 Max","cores":16,"memoryBytes":68719476736,"os":"macOS","osVersion":"27.2","load":2.4,"toolchains":{"go":"1.27.4"}}`
	buildStarted     = `{"type":"StepStarted","name":"Build","phase":"Build"}`
	buildPassed      = `{"type":"StepEnded","name":"Build","phase":"Build","outcome":"Passed","seconds":41.2}`
	testsStarted     = `{"type":"StepStarted","name":"Tests","phase":"Test"}`
	testsPassed      = `{"type":"StepEnded","name":"Tests","phase":"Test","outcome":"Passed","seconds":778.3,"parts":[{"name":"plain","seconds":512},{"name":"race","seconds":266.3,"beside":true}]}`
	testsFailed      = `{"type":"StepEnded","name":"Tests","phase":"Test","outcome":"Failed","seconds":96.4}`
	testsFailure     = `{"type":"Failure","step":"Tests","where":"reader","test":"TestFrames","file":"reader/frames_test.go","line":88,"message":"a frame out of order was read","lines":["frames_test.go:88: got Read, want Refused"],"rerun":"go test ./reader -run '^TestFrames$'"}`
	unitPassed       = `{"type":"UnitEnded","step":"Tests","name":"reader","outcome":"Passed","seconds":12.5,"shard":{"index":2,"of":3},"why":"its imports changed","slowest":{"name":"TestFrames","seconds":4.1}}`
	countReplayed    = `{"type":"Count","step":"Tests","name":"packages replayed","value":441}`
	endPassed        = `{"type":"End","outcome":"Passed","seconds":830.1}`
	endFailed        = `{"type":"End","outcome":"Failed","seconds":148.0}`
	verifyLanding    = `{"type":"Landing","tree":"89abcdef0123456789abcdef0123456789abcdef","message":"Integrate the reader's frames\n\nTask: #example"}`
	measureNotQuiet  = `{"type":"Metric","name":"cold root","unit":"s","better":"Lower","measured":"NotQuiet"}`
	measureMeasured  = `{"type":"Metric","name":"warm root","value":0.42,"unit":"s","better":"Lower","measured":"Measured"}`
	baselineSmall    = `{"type":"Baseline","value":{"schema":3,"checks":{"warm root":0.42}}}`
	blockBuiltEvent  = `{"type":"Event","name":"BlockBuilt","fields":{"block":"stage3","units":120,"replayed":118,"vouched":true}}`
	measureStarted   = `{"type":"StepStarted","name":"Measure","phase":"Measure"}`
	measurePassed    = `{"type":"StepEnded","name":"Measure","phase":"Measure","outcome":"Passed","seconds":202.6}`
	beginMeasure     = `{"type":"Begin","format":"StewardReport","version":1,"command":"Measure","project":"example"}`
	beginExplain     = `{"type":"Begin","format":"StewardReport","version":1,"command":"Explain","project":"example"}`
	explainDeclared  = `{"type":"Declaration","commands":{"Verify":{"steps":[{"name":"Build","phase":"Build"},{"name":"Tests","phase":"Test"}]}},"toolchains":{"go":"1.27.4"},"inputs":["STEWARD_EVENT","STEWARD_CACHE"],"metrics":[{"name":"warm root","unit":"s","better":"Lower"}],"events":{"BlockBuilt":{"block":"String","units":"Number","replayed":"Number","vouched":"Boolean"}}}`
	endExplainPassed = `{"type":"End","outcome":"Passed","seconds":0.2}`
)

// greenVerify is a whole green verify report: what most refusals are cut from.
var greenVerify = []string{beginVerify, machine, buildStarted, buildPassed, testsStarted, testsPassed, endPassed}

// redVerify is a verify report whose tests failed and said why.
var redVerify = []string{beginVerify, buildStarted, buildPassed, testsStarted, testsFailure, testsFailed, endFailed}

// blockBuiltDeclaration declares the one event the event cases print.
var blockBuiltDeclaration = map[string]map[string]string{
	"BlockBuilt": {"block": "String", "units": "Number", "replayed": "Number", "vouched": "Boolean"},
}

// with is objects with the object at index (from 0) replaced by text.
func with(objects []string, index int, text string) []string {
	changed := slices.Clone(objects)
	changed[index] = text
	return changed
}

// inserted is objects with texts inserted before index (from 0).
func inserted(objects []string, index int, texts ...string) []string {
	return slices.Insert(slices.Clone(objects), index, texts...)
}

// framesInPieces cuts one object's text into exactly pieces pieces, as near equal as bytes allow, and prints each as
// a frame line.
func framesInPieces(object int, text string, pieces int) []string {
	data := []byte(text)
	lines := make([]string, 0, pieces)
	for piece := range pieces {
		start := piece * len(data) / pieces
		end := (piece + 1) * len(data) / pieces
		lines = append(lines, fmt.Sprintf("%s%d %d/%d %s", framePrefix, object, piece+1, pieces,
			base64.StdEncoding.EncodeToString(data[start:end])))
	}
	return lines
}

// failureWithMessage is a failure of the tests whose message is length characters long.
func failureWithMessage(length int) string {
	return fmt.Sprintf(`{"type":"Failure","step":"Tests","message":"%s"}`, strings.Repeat("m", length))
}

// reportCases are every report fixture: each a rule of contract/Report.md, with the answer the contract gives.
func reportCases() []testCase {
	var cases []testCase
	add := func(testCase testCase) { cases = append(cases, testCase) }

	// Reports that read.
	add(testCase{
		name: "ReadsWholeGreen", description: "A whole green verify report on a log, exit 0.",
		lines: framedLog(greenVerify), exit: exitCode(0), expected: read("Passed", greenVerify),
	})
	add(testCase{
		name:        "ReadsAroundOrdinaryOutput",
		description: "Lines for people between frames are passed over, and a frame only counts at the start of a line.",
		lines: func() []string {
			lines := framedLines(greenVerify)
			lines = slices.Insert(lines, 3, "Build passed in 41.2s", "  note: steward-report: 9 1/1 e30= is not at a line's start")
			lines = slices.Insert(lines, 0, "steward verify")
			return append(lines, "", endLine(greenVerify))
		}(),
		exit: exitCode(0), expected: read("Passed", greenVerify),
	})
	add(testCase{
		name:        "ReadsAnObjectInManyPieces",
		description: "An object cut into several pieces reads whole when they come in order.",
		lines: func() []string {
			objects := with(redVerify, 4, failureWithMessage(4000))
			var lines []string
			for index, text := range objects {
				pieceBytes := pieceBytesMost
				if index == 4 {
					pieceBytes = 1500
				}
				lines = append(lines, frames(index+1, text, pieceBytes)...)
			}
			return append(lines, endLine(objects))
		}(),
		exit: exitCode(1), expected: read("Failed", with(redVerify, 4, failureWithMessage(4000))),
	})
	add(testCase{
		name: "ReadsWholeRed", description: "A red verify report whose failed step says why, exit 1.",
		lines: framedLog(redVerify), exit: exitCode(1), expected: read("Failed", redVerify),
	})
	add(testCase{
		name: "ReadsAFile", description: "The same green report as plain lines in a file.",
		fileObjects: greenVerify, exit: exitCode(0), expected: read("Passed", greenVerify),
	})
	add(testCase{
		name: "ReadsWithoutAnExit", description: "Handed no exit code, the outcome starts as End's.",
		fileObjects: greenVerify, expected: read("Passed", greenVerify),
	})
	readsEveryKind := []string{
		beginVerify, machine,
		`{"type":"StepEnded","name":"Preflight","phase":"Preflight","outcome":"Replayed","seconds":0.3}`,
		buildStarted, buildPassed, testsStarted, unitPassed, countReplayed,
		`{"type":"Finding","step":"Tests","file":"reader/frames.go","line":12,"column":4,"rule":"no-shadow","message":"lines shadows the outer lines"}`,
		blockBuiltEvent, testsPassed, measureStarted, measureMeasured, measureNotQuiet, baselineSmall, measurePassed,
		verifyLanding, endPassed,
	}
	add(testCase{
		name:        "ReadsEveryKindOfObject",
		description: "A replayed step standing alone, units, counts, a finding, a declared event, metrics measured and not, a baseline and a landing after every step passed.",
		lines:       framedLog(readsEveryKind), exit: exitCode(0), declaration: blockBuiltDeclaration,
		expected: read("Passed", readsEveryKind),
	})
	skipped := []string{beginVerify, testsStarted, testsFailure, testsFailed,
		`{"type":"StepEnded","name":"Measure","phase":"Measure","outcome":"Skipped","seconds":0}`, endFailed}
	add(testCase{
		name: "ReadsAStepSkippedAfterAFailure", description: "Fail fast: the step after the failed one ends Skipped, standing alone.",
		lines: framedLog(skipped), exit: exitCode(1), expected: read("Failed", skipped),
	})
	explain := []string{beginExplain, explainDeclared, endExplainPassed}
	add(testCase{
		name: "ReadsAnExplainReport", description: "explain's report holds its one Declaration.",
		lines: framedLog(explain), exit: exitCode(0), expected: read("Passed", explain),
	})
	artifacts := []string{
		`{"type":"Begin","format":"StewardReport","version":1,"command":"Release","project":"example","commit":"0123456789abcdef0123456789abcdef01234567"}`,
		`{"type":"StepStarted","name":"Package","phase":"Package"}`,
		`{"type":"Artifact","step":"Package","name":"example-darwin-arm64.tar.gz","bytes":18874368,"sha256":"0000000000000000000000000000000000000000000000000000000000000001"}`,
		`{"type":"StepEnded","name":"Package","phase":"Package","outcome":"Passed","seconds":12}`,
		`{"type":"StepStarted","name":"Publish","phase":"Publish"}`,
		`{"type":"Artifact","step":"Publish","name":"example-darwin-arm64.tar.gz","bytes":18874368,"sha256":"0000000000000000000000000000000000000000000000000000000000000001","where":"https://example.com/releases/1.0.0/example-darwin-arm64.tar.gz"}`,
		`{"type":"StepEnded","name":"Publish","phase":"Publish","outcome":"Passed","seconds":3.5}`,
		`{"type":"End","outcome":"Passed","seconds":15.5}`,
	}
	add(testCase{
		name: "ReadsAReleaseReport", description: "A release packages and publishes an artifact.",
		lines: framedLog(artifacts), exit: exitCode(0), expected: read("Passed", artifacts),
	})

	// Notes: the report reads, and what it says changes or explains the outcome.
	noEnd := greenVerify[:len(greenVerify)-1]
	add(testCase{
		name: "NotesEndMissing", description: "A file whose steward died before End reads as failed, whatever the exit.",
		fileObjects: noEnd, exit: exitCode(0),
		expected: read("Failed", noEnd, note{Note: "EndMissing"}),
	})
	neverEnded := []string{beginVerify, buildStarted, buildPassed, testsStarted, endPassed}
	add(testCase{
		name: "NotesStepNeverEnded", description: "A step started and never ended reads as failed, though the exit was 0.",
		lines: framedLog(neverEnded), exit: exitCode(0),
		expected: read("Failed", neverEnded, note{Note: "StepNeverEnded", Step: "Tests"}),
	})
	unsaid := []string{beginVerify, testsStarted, testsFailed, endFailed}
	add(testCase{
		name: "NotesFailureNotSaid", description: "A failed step with no Failure naming it.",
		lines: framedLog(unsaid), exit: exitCode(1),
		expected: read("Failed", unsaid, note{Note: "FailureNotSaid", Step: "Tests"}),
	})
	saysFailed := with(redVerify, 6, endPassed)
	add(testCase{
		name: "NotesReportSaysFailed", description: "Exit 0, but a step ended Failed: the report makes it worse.",
		lines: framedLog(saysFailed), exit: exitCode(0),
		expected: read("Failed", saysFailed, note{Note: "ReportSaysFailed"}),
	})
	add(testCase{
		name: "NotesEndDisagreesWithExit", description: "Exit 1 with a report that passed: the exit wins.",
		lines: framedLog(greenVerify), exit: exitCode(1),
		expected: read("Failed", greenVerify, note{Note: "EndDisagreesWithExit"}),
	})
	add(testCase{
		name: "NotesGreenReportUnderFailingExitIsNeverAPass", description: "Exit 75 with a green report reads NotNow.",
		lines: framedLog(greenVerify), exit: exitCode(75),
		expected: read("NotNow", greenVerify, note{Note: "EndDisagreesWithExit"}),
	})
	add(testCase{
		name: "NotesExitUnknown", description: "An exit code outside the table reads as failed.",
		lines: framedLog(redVerify), exit: exitCode(3),
		expected: read("Failed", redVerify, note{Note: "ExitUnknown"}),
	})

	// Refusals about frames.
	green := framedLog(greenVerify)
	add(testCase{
		name: "RefusesAMalformedFrame", description: "A frame whose numbers don't parse.",
		lines: with(green, 2, framePrefix+"three 1/1 e30="), exit: exitCode(0),
		expected: refusedAtLine("FrameMalformed", 3, 2),
	})
	add(testCase{
		name: "RefusesBase64ThatDoesNotDecode", description: "A frame whose base64 doesn't decode.",
		lines: with(green, 2, framePrefix+"3 1/1 not*base64"), exit: exitCode(0),
		expected: refusedAtLine("FrameMalformed", 3, 2),
	})
	add(testCase{
		name: "RefusesALineTooLong", description: "A frame line of 16,385 bytes, one past the bound.",
		lines: func() []string {
			lines := slices.Clone(green)
			prefix := framePrefix + "3 1/1 "
			// Base64 of (16385 - prefix) / 4 * 3 bytes, padded to land on exactly 16,385.
			body := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("x", (16385-len(prefix))/4*3)))
			for len(prefix)+len(body) < 16385 {
				body += "A"
			}
			lines[2] = prefix + body
			return lines
		}(),
		exit: exitCode(0), expected: refusedAtLine("LineTooLong", 3, 2),
	})
	add(testCase{
		name: "RefusesAnObjectSkipped", description: "Objects 1, 2 and then 4: a piece out of order.",
		lines: slices.Delete(slices.Clone(green), 2, 3), exit: exitCode(0),
		expected: refusedAtLine("PieceOutOfOrder", 3, 2),
	})
	add(testCase{
		name:        "RefusesAStrayFrameBetweenObjects",
		description: "A test printed a frame of its own between objects 4 and 5: a forged frame fails closed.",
		lines:       inserted(green, 4, frames(1, beginVerify, pieceBytesMost)[0]), exit: exitCode(0),
		expected: refusedAtLine("PieceOutOfOrder", 5, 4),
	})
	add(testCase{
		name:        "RefusesAStrayFrameWithTheNextNumber",
		description: "A stray frame numbered as the next object, after End, is an object after End.",
		lines: func() []string {
			lines := slices.Clone(green[:len(green)-1])
			stray := frames(len(greenVerify)+1, endPassed, pieceBytesMost)[0]
			return append(lines, stray, endLine(greenVerify))
		}(),
		exit: exitCode(0), expected: refusedAnswer{Answer: "Refused", Reason: "ObjectMisplaced", Object: 8, Early: 7},
	})
	add(testCase{
		name:        "RefusesAPieceMissing",
		description: "Object 3 in two pieces, the second never printed, then object 4.",
		lines: func() []string {
			var lines []string
			for index, text := range greenVerify {
				pieces := frames(index+1, text, pieceBytesMost)
				if index == 2 {
					pieces = frames(index+1, text, 30)[:1]
				}
				lines = append(lines, pieces...)
			}
			return append(lines, endLine(greenVerify))
		}(),
		exit: exitCode(0), expected: refusedAtLine("PieceMissing", 4, 2),
	})
	add(testCase{
		name: "RefusesAnObjectTooLarge", description: "An object in 65 pieces, one past the bound.",
		lines: func() []string {
			objects := with(redVerify, 4, failureWithMessage(3900))
			var lines []string
			for index, text := range objects {
				if index == 4 {
					lines = append(lines, framesInPieces(index+1, text, 65)...)
					continue
				}
				lines = append(lines, frames(index+1, text, pieceBytesMost)...)
			}
			return append(lines, endLine(objects))
		}(),
		exit: exitCode(1), expected: refusedAtLine("ObjectTooLarge", 5, 4),
	})
	add(testCase{
		name: "RefusesNoEndLine", description: "The log ended with every object and no end line.",
		lines: green[:len(green)-1], exit: exitCode(0),
		expected: refusedAnswer{Answer: "Refused", Reason: "EndLineMissing", Early: 7},
	})
	add(testCase{
		name: "RefusesASecondEndLine", description: "Two end lines.",
		lines: append(slices.Clone(green), endLine(greenVerify)), exit: exitCode(0),
		expected: refusedAtLine("EndLineRepeated", 9, 7),
	})
	add(testCase{
		name: "RefusesAFrameAfterTheEndLine", description: "A frame printed after the end line.",
		lines: append(slices.Clone(green), frames(8, endPassed, pieceBytesMost)...), exit: exitCode(0),
		expected: refusedAtLine("EndLineRepeated", 9, 7),
	})
	add(testCase{
		name: "RefusesACountThatDisagrees", description: "The end line counts 6 objects where 7 came.",
		lines: with(green, 7, strings.Replace(endLine(greenVerify), endPrefix+"7 ", endPrefix+"6 ", 1)), exit: exitCode(0),
		expected: refusedAtLine("CountDisagrees", 8, 7),
	})
	add(testCase{
		name: "RefusesAHashThatDisagrees", description: "The end line's sha256 is of another report.",
		lines: with(green, 7, endLine(redVerify)), exit: exitCode(0),
		expected: refusedAtLine("HashDisagrees", 8, 7),
	})
	add(testCase{
		name:        "RefusesAnEarlyFailureWhoseReportNeverReads",
		description: "A Failure in object 5 is read early, then the end line's sha256 disagrees: there is no report, and a notice the Failure drove must be revised.",
		lines:       with(framedLog(redVerify), 7, endLine(greenVerify)), exit: exitCode(1),
		expected: refusedAtLine("HashDisagrees", 8, 7),
	})

	// Refusals about objects, each cut from the green report.
	objectRefusal := func(name, description string, index int, text, reason, field string) {
		objects := with(greenVerify, index, text)
		add(testCase{name: name, description: description, lines: framedLog(objects), exit: exitCode(0),
			expected: refusedAtObject(reason, index+1, field)})
	}
	objectRefusal("RefusesTextThatIsNotJson", "Object 3 isn't JSON.", 2, `{"type":"StepStarted","name":"Build",`, "NotJson", "")
	objectRefusal("RefusesAnArray", "Object 3 is JSON, but not an object.", 2, `["StepStarted"]`, "NotJson", "")
	objectRefusal("RefusesATypeUnknown", "A type outside the closed set.", 2, `{"type":"StepBegan","name":"Build","phase":"Build"}`, "TypeUnknown", "type")
	objectRefusal("RefusesAFieldMissing", "A StepStarted with no phase.", 2, `{"type":"StepStarted","name":"Build"}`, "FieldMissing", "phase")
	objectRefusal("RefusesAFieldUnknown", "A field its type doesn't list.", 2, `{"type":"StepStarted","name":"Build","phase":"Build","owner":"someone"}`, "FieldUnknown", "owner")
	objectRefusal("RefusesAFieldOfTheWrongType", "seconds as a string.", 3, `{"type":"StepEnded","name":"Build","phase":"Build","outcome":"Passed","seconds":"41.2"}`, "FieldWrongType", "seconds")
	objectRefusal("RefusesAPhaseNotInTheSet", "A phase outside the closed set.", 2, `{"type":"StepStarted","name":"Build","phase":"Compile"}`, "ValueNotInSet", "phase")
	objectRefusal("RefusesANestedFieldOfTheWrongType", "A part whose seconds is a string.", 5, `{"type":"StepEnded","name":"Tests","phase":"Test","outcome":"Passed","seconds":778.3,"parts":[{"name":"plain","seconds":"512"}]}`, "FieldWrongType", "parts.0.seconds")
	objectRefusal("RefusesNegativeSeconds", "Seconds below zero.", 3, `{"type":"StepEnded","name":"Build","phase":"Build","outcome":"Passed","seconds":-1}`, "ValueNotInSet", "seconds")
	objectRefusal("RefusesACommitThatIsNotWhole", "A commit of 7 hex digits.", 0, `{"type":"Begin","format":"StewardReport","version":1,"command":"Verify","project":"example","commit":"0123456"}`, "ValueNotInSet", "commit")
	objectRefusal("RefusesAVersionUnknown", "Version 2, which a version 1 reader doesn't know.", 0, `{"type":"Begin","format":"StewardReport","version":2,"command":"Verify","project":"example"}`, "VersionUnknown", "version")
	objectRefusal("RefusesAFormatUnknown", "Another format's word.", 0, `{"type":"Begin","format":"OtherReport","version":1,"command":"Verify","project":"example"}`, "VersionUnknown", "format")
	objectRefusal("RefusesAFirstObjectThatIsNotBegin", "The report opens with Machine.", 0, machine, "FirstNotBegin", "")
	objectRefusal("RefusesASecondBegin", "A forged Begin in the middle.", 4, beginVerify, "FirstNotBegin", "")
	objectRefusal("RefusesAMachineAfterAStep", "Machine after the first step.", 4, machine, "ObjectMisplaced", "")
	objectRefusal("RefusesADeclarationOutsideExplain", "A Declaration in a verify report.", 1, explainDeclared, "ObjectMisplaced", "")
	add(testCase{
		name: "RefusesAnObjectAfterEnd", description: "A Count after End.",
		lines: framedLog(append(slices.Clone(greenVerify), countReplayed)), exit: exitCode(0),
		expected: refusedAtObject("ObjectMisplaced", 8, ""),
	})
	add(testCase{
		name: "RefusesALandingAfterAFailure", description: "A Landing in a verify report whose tests failed.",
		lines: framedLog(inserted(redVerify, 6, verifyLanding)), exit: exitCode(1),
		expected: refusedAtObject("ObjectMisplaced", 7, ""),
	})
	add(testCase{
		name: "RefusesALandingOutsideVerify", description: "A Landing in a measure report.",
		lines: framedLog([]string{beginMeasure, measureStarted, measurePassed, verifyLanding, endPassed}), exit: exitCode(0),
		expected: refusedAtObject("ObjectMisplaced", 4, ""),
	})
	add(testCase{
		name: "RefusesASecondBaseline", description: "Two Baselines.",
		lines: framedLog([]string{beginMeasure, measureStarted, baselineSmall, baselineSmall, measurePassed, endPassed}), exit: exitCode(0),
		expected: refusedAtObject("ObjectMisplaced", 4, ""),
	})
	objectRefusal("RefusesStepsThatOverlap", "Tests started while Build is open.", 3, testsStarted, "StepOverlaps", "")
	add(testCase{
		name: "RefusesAStepEndedNeverStarted", description: "Build ended Passed while only Lint was open.",
		lines: framedLog(with(greenVerify, 2, `{"type":"StepStarted","name":"Lint","phase":"Check"}`)), exit: exitCode(0),
		expected: refusedAtObject("StepNotStarted", 4, "name"),
	})
	add(testCase{
		name: "RefusesAStepRepeated", description: "Build started a second time.",
		lines: framedLog(inserted(greenVerify, 4, buildStarted)), exit: exitCode(0),
		expected: refusedAtObject("StepRepeated", 5, "name"),
	})
	objectRefusal("RefusesAStepUnknown", "A Count naming a step not yet started.", 3, `{"type":"Count","step":"Tests","name":"packages run","value":10}`, "StepUnknown", "step")
	add(testCase{
		name: "RefusesAMessagePastItsBound", description: "A message of 4,001 characters.",
		lines: framedLog(with(redVerify, 4, failureWithMessage(4001))), exit: exitCode(1),
		expected: refusedAtObject("FieldPastBound", 5, "message"),
	})
	add(testCase{
		name: "ReadsAMessageAtItsBound", description: "A message of 4,000 characters, multi-byte, is within its bound: characters, not bytes.",
		lines: framedLog(with(redVerify, 4, fmt.Sprintf(`{"type":"Failure","step":"Tests","message":"%s"}`, strings.Repeat("é", 4000)))), exit: exitCode(1),
		expected: read("Failed", with(redVerify, 4, fmt.Sprintf(`{"type":"Failure","step":"Tests","message":"%s"}`, strings.Repeat("é", 4000)))),
	})
	add(testCase{
		name: "RefusesTooManyLines", description: "A Failure with 31 lines.",
		lines: framedLog(with(redVerify, 4, fmt.Sprintf(`{"type":"Failure","step":"Tests","message":"m","lines":[%s]}`, strings.TrimSuffix(strings.Repeat(`"l",`, 31), ",")))), exit: exitCode(1),
		expected: refusedAtObject("FieldPastBound", 5, "lines"),
	})
	add(testCase{
		name: "RefusesAnObjectPastItsBoundBeforeItsPlace", description: "An object's own shape is checked before its place: a message past its bound, naming a step never started.",
		lines: framedLog(with(greenVerify, 3, failureWithMessage(4001))), exit: exitCode(0),
		expected: refusedAtObject("FieldPastBound", 4, "message"),
	})
	add(testCase{
		name: "RefusesABaselinePastItsBound", description: "A Baseline whose JSON text is 65,537 bytes.",
		lines: func() []string {
			text := `{"type":"Baseline","value":"` + strings.Repeat("b", 65537-len(`{"type":"Baseline","value":""}`)) + `"}`
			return framedLog([]string{beginMeasure, measureStarted, text, measurePassed, endPassed})
		}(),
		exit: exitCode(0), expected: refusedAtObject("FieldPastBound", 3, "value"),
	})
	add(testCase{
		name: "RefusesAnEventUndeclared", description: "Handed a declaration, an event it doesn't name.",
		lines: framedLog(inserted(greenVerify, 6, `{"type":"Event","name":"BlockLost","fields":{"block":"stage3"}}`)), exit: exitCode(0),
		declaration: blockBuiltDeclaration, expected: refusedAtObject("EventUndeclared", 7, "name"),
	})
	add(testCase{
		name: "RefusesAnEventFieldOfAnotherType", description: "Handed a declaration, a field of another type than it says.",
		lines: framedLog(inserted(greenVerify, 6, `{"type":"Event","name":"BlockBuilt","fields":{"block":"stage3","units":"120"}}`)), exit: exitCode(0),
		declaration: blockBuiltDeclaration, expected: refusedAtObject("EventUndeclared", 7, "fields.units"),
	})
	add(testCase{
		name: "ReadsAnEventWithoutADeclaration", description: "Handed no declaration, an event is held only to its bounds.",
		lines: framedLog(inserted(greenVerify, 6, `{"type":"Event","name":"BlockLost","fields":{"block":"stage3"}}`)), exit: exitCode(0),
		expected: read("Passed", inserted(greenVerify, 6, `{"type":"Event","name":"BlockLost","fields":{"block":"stage3"}}`)),
	})
	objectRefusal("RefusesAnEventFieldPastItsBound", "An event's String of 401 characters.", 5, fmt.Sprintf(`{"type":"Event","name":"BlockBuilt","fields":{"block":"%s"}}`, strings.Repeat("s", 401)), "FieldPastBound", "fields.block")
	objectRefusal("RefusesAMetricMeasuredWithoutAValue", "measured is Measured, and there's no value.", 5, `{"type":"Metric","name":"warm root","unit":"s","better":"Lower","measured":"Measured"}`, "FieldMissing", "value")
	objectRefusal("RefusesAMetricNotMeasuredWithAValue", "measured is NotQuiet, and there's a value.", 5, `{"type":"Metric","name":"warm root","value":0.42,"unit":"s","better":"Lower","measured":"NotQuiet"}`, "FieldUnknown", "value")
	// The readings settled when an independent reader, written from the contract alone, found them open.
	add(testCase{
		name: "RefusesAnEmptyFile", description: "A file with no objects at all.",
		fileObjects: []string{}, exit: exitCode(0),
		expected: refusedAnswer{Answer: "Refused", Reason: "FirstNotBegin", Early: 0},
	})
	add(testCase{
		name: "RefusesAnEmptyLog", description: "A log whose end line counts no objects.",
		lines: []string{endLine([]string{})}, exit: exitCode(0),
		expected: refusedAnswer{Answer: "Refused", Reason: "FirstNotBegin", Early: 0},
	})
	add(testCase{
		name: "ReadsAFileWithoutItsLastNewline", description: "A file's last line without its newline reads as if it had one.",
		fileText: strings.TrimSuffix(wholeReport(greenVerify), "\n"), exit: exitCode(0), expected: read("Passed", greenVerify),
	})
	add(testCase{
		name: "RefusesABlankLineInAFile", description: "A blank line in a file isn't an object.",
		fileText: strings.Replace(wholeReport(greenVerify), "\n", "\n\n", 1), exit: exitCode(0),
		expected: refusedAtObject("NotJson", 2, ""),
	})
	add(testCase{
		name: "RefusesAnExplainReportWithoutADeclaration", description: "An Explain report whose second object isn't its Declaration.",
		lines: framedLog([]string{beginExplain, endExplainPassed}), exit: exitCode(0),
		expected: refusedAtObject("ObjectMisplaced", 2, ""),
	})
	add(testCase{
		name: "RefusesAStepAfterALanding", description: "After a Landing, nothing but End.",
		lines: framedLog(inserted(greenVerify, 6, verifyLanding, measureStarted)), exit: exitCode(0),
		expected: refusedAtObject("ObjectMisplaced", 8, ""),
	})
	objectRefusal("RefusesACountWithAFraction", "A count written 441.0.", 6, `{"type":"Count","name":"packages replayed","value":441.0}`, "FieldWrongType", "value")
	objectRefusal("RefusesSecondsThatAreNotFinite", "Seconds of 1e400, past what a 64-bit float holds.", 3, `{"type":"StepEnded","name":"Build","phase":"Build","outcome":"Passed","seconds":1e400}`, "ValueNotInSet", "seconds")
	objectRefusal("RefusesDuplicateKeys", "An object naming phase twice.", 2, `{"type":"StepStarted","name":"Build","phase":"Build","phase":"Test"}`, "NotJson", "")
	objectRefusal("RefusesMissingBeforeUnknown", "A field missing and a field unknown: missing is met first.", 2, `{"type":"StepStarted","name":"Build","owner":"someone"}`, "FieldMissing", "phase")
	objectRefusal("RefusesFieldsInTheirTablesOrder", "outcome and seconds both missing: outcome comes first in StepEnded's table.", 3, `{"type":"StepEnded","name":"Build","phase":"Build"}`, "FieldMissing", "outcome")
	objectRefusal("RefusesAShardPastItsCount", "Shard 4 of 3.", 5, `{"type":"UnitEnded","step":"Build","name":"reader","outcome":"Passed","seconds":1,"shard":{"index":4,"of":3}}`, "ValueNotInSet", "shard.index")
	objectRefusal("RefusesAFindingOutsideTheProject", "A finding's file climbing out of the project's root.", 4, `{"type":"Finding","step":"Build","file":"../elsewhere/x.go","rule":"r","message":"m"}`, "ValueNotInSet", "file")
	add(testCase{
		name: "RefusesAnArtifactNamedByAPath", description: "An artifact's name is a file name, never a path.",
		lines: framedLog(with(artifacts, 2, `{"type":"Artifact","step":"Package","name":"dist/example.tar.gz","bytes":1,"sha256":"0000000000000000000000000000000000000000000000000000000000000001"}`)), exit: exitCode(0),
		expected: refusedAtObject("ValueNotInSet", 3, "name"),
	})
	add(testCase{
		name: "RefusesAnEventLackingADeclaredField", description: "Handed a declaration, an event without a field it lists.",
		lines: framedLog(inserted(greenVerify, 6, `{"type":"Event","name":"BlockBuilt","fields":{"block":"stage3","units":120,"replayed":118}}`)), exit: exitCode(0),
		declaration: blockBuiltDeclaration, expected: refusedAtObject("EventUndeclared", 7, "fields.vouched"),
	})
	replayedOpen := []string{beginVerify, testsStarted, `{"type":"StepEnded","name":"Tests","phase":"Test","outcome":"Replayed","seconds":0.4}`, endPassed}
	add(testCase{
		name: "ReadsAReplayedEndClosingTheOpenStep", description: "A step started, then found replayable, ends Replayed and is closed.",
		lines: framedLog(replayedOpen), exit: exitCode(0), expected: read("Passed", replayedOpen),
	})
	add(testCase{
		name: "RefusesASkippedEndForAStepAlreadyEnded", description: "Build ended Passed, then Skipped.",
		lines: framedLog(inserted(greenVerify, 4, `{"type":"StepEnded","name":"Build","phase":"Build","outcome":"Skipped","seconds":0}`)), exit: exitCode(0),
		expected: refusedAtObject("StepRepeated", 5, "name"),
	})
	add(testCase{
		name: "NotesReportSaysFailedWithoutAnExit", description: "Handed no exit, a failed step under an End that says Passed still reads failed.",
		fileObjects: saysFailed, expected: read("Failed", saysFailed, note{Note: "ReportSaysFailed"}),
	})
	notNowNeverEnded := []string{beginVerify, testsStarted, `{"type":"End","outcome":"NotNow","seconds":0.1,"reason":"not now, said Tests: the machine isn't quiet"}`}
	add(testCase{
		name: "NotesLeaveNotNowAsItIs", description: "A note that fails a report leaves an exit's NotNow as it is.",
		lines: framedLog(notNowNeverEnded), exit: exitCode(75),
		expected: read("NotNow", notNowNeverEnded, note{Note: "StepNeverEnded", Step: "Tests"}),
	})
	frameLines := framedLog(greenVerify)
	add(testCase{
		name: "RefusesAPieceNumberedZero", description: "Pieces count from 1.",
		lines: with(frameLines, 2, strings.Replace(frameLines[2], " 1/1 ", " 0/1 ", 1)), exit: exitCode(0),
		expected: refusedAtLine("FrameMalformed", 3, 2),
	})
	add(testCase{
		name: "RefusesAPieceBeyondItsPieces", description: "Piece 2 of 1.",
		lines: with(frameLines, 2, strings.Replace(frameLines[2], " 1/1 ", " 2/1 ", 1)), exit: exitCode(0),
		expected: refusedAtLine("FrameMalformed", 3, 2),
	})
	add(testCase{
		name: "RefusesPiecesThatChangeTheirCount", description: "An object's first frame says 2 pieces, its second says 3.",
		lines: func() []string {
			pieces := frames(3, buildStarted, 30)
			pieces[1] = strings.Replace(pieces[1], " 2/2 ", " 2/3 ", 1)
			lines := slices.Concat(frameLines[:2], pieces, frameLines[3:])
			return lines
		}(),
		exit: exitCode(0), expected: refusedAtLine("FrameMalformed", 4, 2),
	})
	add(testCase{
		name: "RefusesACarriageReturn", description: "A frame line ending in a carriage return doesn't parse.",
		lines: with(frameLines, 2, frameLines[2]+"\r"), exit: exitCode(0),
		expected: refusedAtLine("FrameMalformed", 3, 2),
	})
	// The readings the Go reader and the Python reader each made where no fixture yet held them together.
	add(testCase{
		name: "RefusesAnyFrameAfterTheEndLine", description: "After the end line, a frame of any number is EndLineRepeated, never PieceOutOfOrder.",
		lines: append(slices.Clone(green), frames(1, beginVerify, pieceBytesMost)...), exit: exitCode(0),
		expected: refusedAtLine("EndLineRepeated", 9, 7),
	})
	objectRefusal("RefusesTheFirstFailingValueInAField", "Within a field, values are checked in the order it holds them: a toolchain past its bound before a later one of the wrong type.", 1,
		fmt.Sprintf(`{"type":"Machine","toolchains":{"go":"%s","swift":6}}`, strings.Repeat("v", 401)), "FieldPastBound", "toolchains.go")
	objectRefusal("RefusesANegativeZeroCount", "A count is written with no minus sign, so -0 isn't one.", 6, `{"type":"Count","name":"packages run","value":-0}`, "ValueNotInSet", "value")
	objectRefusal("RefusesACountPastWhatAFloatHoldsExactly", "A count above 9,007,199,254,740,991.", 6, `{"type":"Count","name":"packages run","value":9007199254740992}`, "ValueNotInSet", "value")
	objectRefusal("RefusesAPathWithAnEmptySegment", "A relative path's segments are never empty.", 4, `{"type":"Finding","step":"Build","file":"reader//frames.go","rule":"r","message":"m"}`, "ValueNotInSet", "file")
	objectRefusal("RefusesAPathWithADotSegment", "A relative path's segments are never `.`.", 4, `{"type":"Finding","step":"Build","file":"./reader/frames.go","rule":"r","message":"m"}`, "ValueNotInSet", "file")
	// A run that judged nothing says why in End's reason.
	refusedRun := []string{beginVerify, `{"type":"End","outcome":"Refused","seconds":0.01,"reason":"STEWARD_EVENT holds Merge, which isn't Land, Fill, Push or Ask"}`}
	add(testCase{
		name: "ReadsARefusedRunWithItsReason", description: "A run refused before any step, saying why in End's reason.",
		lines: framedLog(refusedRun), exit: exitCode(2), expected: read("Refused", refusedRun),
	})
	objectRefusal("RefusesAnEndThatJudgedNothingWithoutAReason", "A TimedOut End with no reason.", 6, `{"type":"End","outcome":"TimedOut","seconds":90}`, "FieldMissing", "reason")
	objectRefusal("RefusesAReasonOnAnEndThatJudged", "A Passed End has its report to speak for it, and no reason.", 6, `{"type":"End","outcome":"Passed","seconds":830.1,"reason":"all good"}`, "FieldUnknown", "reason")
	// A step's description, for --help and explain.
	describedDeclaration := `{"type":"Declaration","commands":{"Verify":{"steps":[{"name":"Build","phase":"Build","description":"compiles every package"},{"name":"Tests","phase":"Test"}]}},"toolchains":{},"inputs":[],"metrics":[],"events":{}}`
	described := []string{beginExplain, describedDeclaration, endExplainPassed}
	add(testCase{
		name: "ReadsStepDescriptions", description: "A Declaration's steps may each say in words what they do, and a step may say nothing.",
		lines: framedLog(described), exit: exitCode(0), expected: read("Passed", described),
	})
	add(testCase{
		name: "RefusesAStepDescriptionPastItsBound", description: "A step's description is text, at most 400 characters.",
		lines: framedLog([]string{beginExplain, strings.Replace(describedDeclaration, "compiles every package", strings.Repeat("d", 401), 1), endExplainPassed}), exit: exitCode(0),
		expected: refusedAtObject("FieldPastBound", 2, "commands.Verify.steps.0.description"),
	})
	objectRefusal("RefusesAReasonBeforeTheSecondsItFollows", "reason is checked right after outcome, so a missing reason is met before missing seconds.", 6, `{"type":"End","outcome":"NotNow"}`, "FieldMissing", "reason")

	// A step that skipped itself says why on its StepEnded, a line of words for a person.
	skippedWithReason := []string{beginVerify, buildStarted, buildPassed, assembleStarted, assembleSkipped, endPassed}
	add(testCase{
		name: "ReadsAStepSkippedWithItsReason", description: "A step that skipped itself ends Skipped with its reason, and the run that judged Build still passes.",
		lines: framedLog(skippedWithReason), exit: exitCode(0), expected: read("Passed", skippedWithReason),
	})
	// Each of 400 é is one character and two bytes of UTF-8, so a reader that counted bytes would refuse it.
	reasonAtItsBound := with(skippedWithReason, 4, assembleSkippedBecause(strings.Repeat("é", 400)))
	add(testCase{
		name: "ReadsAReasonAtItsBound", description: "A reason of 400 characters, 800 bytes, is within its bound, which counts characters.",
		lines: framedLog(reasonAtItsBound), exit: exitCode(0), expected: read("Passed", reasonAtItsBound),
	})
	reasonRefusal := func(name, description, text, reason, field string) {
		add(testCase{name: name, description: description, lines: framedLog(with(skippedWithReason, 4, text)), exit: exitCode(0),
			expected: refusedAtObject(reason, 5, field)})
	}
	reasonRefusal("RefusesAReasonOnAStepThatWasNotSkipped", "A reason belongs to a Skipped step alone.",
		`{"type":"StepEnded","name":"Assemble","phase":"Package","outcome":"Passed","seconds":0.01,"reason":"this run's stage is build"}`, "FieldUnknown", "reason")
	reasonRefusal("RefusesAStepReasonRightAfterTheOutcome", "A step's reason is checked right after outcome, so a reason on a passed step is met before seconds below zero.",
		`{"type":"StepEnded","name":"Assemble","phase":"Package","outcome":"Passed","seconds":-1,"reason":"this run's stage is build"}`, "FieldUnknown", "reason")
	reasonRefusal("RefusesAReasonThatIsNotText", "A reason is text.", assembleSkippedBecause(3), "FieldWrongType", "reason")
	reasonRefusal("RefusesAReasonOnTwoLines", "A reason is one line: a newline is a control character.", assembleSkippedBecause("this run's stage\nis build"), "ValueNotInSet", "reason")
	reasonRefusal("RefusesAReasonWithAFormatCharacter", "A reason holds no format character, such as a right-to-left override.", assembleSkippedBecause("this run's stage is \u202ebuild"), "ValueNotInSet", "reason")
	reasonRefusal("RefusesAReasonWithALineSeparator", "A reason holds no line separator, U+2028.", assembleSkippedBecause("this run's stage\u2028is build"), "ValueNotInSet", "reason")
	reasonRefusal("RefusesAReasonPastItsBound", "A reason of 401 characters is past its bound.", assembleSkippedBecause(strings.Repeat("r", 401)), "FieldPastBound", "reason")

	// The names a steward outside this contract writes in this one's place, each refused by name: the reason the
	// contract gives it, where it was found, and words naming it that no fixture holds an implementation to.
	add(testCase{
		name: "RefusesAFrameUnderTheRecordPrefix", description: "A frame under steward-record: is FrameMalformed at its line, never passed over as ordinary output.",
		lines: with(green, 0, strings.Replace(green[0], framePrefix, "steward-record: ", 1)), exit: exitCode(0),
		expected: refusedAtLine("FrameMalformed", 1, 0),
	})
	add(testCase{
		name: "RefusesAnEndLineUnderTheRecordPrefix", description: "An end line under steward-record-end: is FrameMalformed at its line, never read as a log whose end line never came.",
		lines: with(green, 7, strings.Replace(green[7], endPrefix, "steward-record-end: ", 1)), exit: exitCode(0),
		expected: refusedAtLine("FrameMalformed", 8, 7),
	})
	objectRefusal("RefusesTheFormatStewardRecord", "Begin's format StewardRecord is VersionUnknown, as any other format's word is.", 0, `{"type":"Begin","format":"StewardRecord","version":1,"command":"Verify","project":"example"}`, "VersionUnknown", "format")
	objectRefusal("RefusesABeginCarryingVerb", "A Begin naming its command under verb is FieldUnknown at verb, checked right before command, so it hears verb rather than command missing.", 0, `{"type":"Begin","format":"StewardReport","version":1,"verb":"Verify","project":"example"}`, "FieldUnknown", "verb")
	add(testCase{
		name: "RefusesADeclarationCarryingVerbs", description: "A Declaration holding its commands under verbs is FieldUnknown at verbs, checked right before commands, so it hears verbs rather than commands missing.",
		lines: framedLog([]string{beginExplain, strings.Replace(explainDeclared, `"commands":`, `"verbs":`, 1), endExplainPassed}), exit: exitCode(0),
		expected: refusedAtObject("FieldUnknown", 2, "verbs"),
	})
	return cases
}

const (
	assembleStarted = `{"type":"StepStarted","name":"Assemble","phase":"Package"}`
	assembleSkipped = `{"type":"StepEnded","name":"Assemble","phase":"Package","outcome":"Skipped","seconds":0.01,"reason":"this run's stage is build"}`
)

// assembleSkippedBecause is Assemble's skipped StepEnded holding reason as its reason, whatever JSON value it is.
func assembleSkippedBecause(reason any) string {
	text, failure := json.Marshal(reason)
	if failure != nil {
		panic(failure)
	}
	return `{"type":"StepEnded","name":"Assemble","phase":"Package","outcome":"Skipped","seconds":0.01,"reason":` + string(text) + `}`
}
