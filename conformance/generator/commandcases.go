package main

import (
	"encoding/base64"
	"strings"
)

// exampleTree is a tree a landing names, exampleCandidate a commit a runner hands as its candidate, and exampleBase
// one it hands as the base the candidate was laid onto.
const (
	exampleTree      = "89abcdef0123456789abcdef0123456789abcdef"
	exampleCandidate = "0123456789abcdef0123456789abcdef01234567"
	exampleBase      = "fedcba9876543210fedcba9876543210fedcba98"
)

// stewardInputs are the runner's variables in the order contract/Commands.md's Inputs table lists them, the order a
// declaration names them in before the project's own.
const stewardInputs = `"STEWARD_EVENT","STEWARD_CANDIDATE","STEWARD_BASE","STEWARD_HISTORY","STEWARD_TASK","STEWARD_BASELINE","STEWARD_CACHE","STEWARD_REPLAY"`

// firstParentDeclared is the steward's own FirstParent step as a declaration names it, first in Preflight of every
// command that runs steps, in words the implementation chooses.
const firstParentDeclared = `{"name":"FirstParent","phase":"Preflight","description":"` + anyText + `"}`

// singleTestsProject holds verify with one step that passes: what a case that tests the command line runs.
var singleTestsProject = holding("verify", commandOf(stepOf("Tests", "Test")))

// singleTestsReport is the report singleTestsProject's verify writes when it passes.
var singleTestsReport = []string{beginOf("Verify"), startedOf("Tests", "Test"), endedOf("Tests", "Test", "Passed"), endOf("Passed")}

// singleTestsDeclaration is the Declaration explain writes for singleTestsProject.
const singleTestsDeclaration = `{"type":"Declaration","commands":{"Verify":{"steps":[` + firstParentDeclared + `,{"name":"Tests","phase":"Test"}]}},"toolchains":{},"inputs":[` + stewardInputs + `],"metrics":[],"events":{}}`

// flaggedProject holds verify with flags of its own: a switch and one that takes a value.
var flaggedProject = holding("verify", scriptedCommand{
	Steps: []scriptedStep{stepOf("Tests", "Test")},
	Flags: []scriptedFlag{
		{Name: "quick", Help: "the quick tier"},
		{Name: "shard", TakesValue: true, Help: "which shard to run"},
	},
})

// measuredProject declares a metric and an event, and holds measure with a quiet check and a measurement.
func measuredProject(measurement ...action) scriptedProject {
	project := holding("measure", commandOf(
		stepOf("Speed", "Measure", measurement...),
		stepOf("Quiet", "Preflight"),
	))
	project.Metrics = []scriptedMetric{{Name: "warm root", Unit: "s", Better: "Lower"}, {Name: "cold root", Unit: "s", Better: "Lower"}}
	project.Events = map[string]map[string]string{"BlockBuilt": {"block": "String", "units": "Number", "vouched": "Boolean"}}
	return project
}

// quietlessProject holds measure on a machine that isn't quiet: its quiet check says not now.
var quietlessProject = holding("measure", commandOf(
	stepOf("Speed", "Measure"),
	stepOf("Quiet", "Preflight", notNow("the machine isn't quiet")),
))

// The artifact a release packages, and where it publishes it.
const (
	releasedArtifact      = `{"type":"Artifact","step":"Package","name":"example-darwin-arm64.tar.gz","bytes":18874368,"sha256":"0000000000000000000000000000000000000000000000000000000000000001"}`
	publishedArtifact     = `{"type":"Artifact","step":"Publish","name":"example-darwin-arm64.tar.gz","bytes":18874368,"sha256":"0000000000000000000000000000000000000000000000000000000000000001","where":"https://example.com/releases/1.2.0/example-darwin-arm64.tar.gz"}`
	releasedArtifactBytes = 18874368
	releasedArtifactHash  = "0000000000000000000000000000000000000000000000000000000000000001"
)

// releasingProject holds release: the project's own check that the commit is the one the version names, then
// building, packaging and publishing an artifact. versionCheck is what that check does.
func releasingProject(versionCheck ...action) scriptedProject {
	artifact := map[string]any{"name": "example-darwin-arm64.tar.gz", "bytes": releasedArtifactBytes, "sha256": releasedArtifactHash}
	published := map[string]any{"name": "example-darwin-arm64.tar.gz", "bytes": releasedArtifactBytes, "sha256": releasedArtifactHash,
		"where": "https://example.com/releases/1.2.0/example-darwin-arm64.tar.gz"}
	return holding("release", commandOf(
		stepOf("Publish", "Publish", action{"Artifact": published}),
		stepOf("Package", "Package", action{"Artifact": artifact}),
		stepOf("Compile", "Build"),
		stepOf("Version", "Preflight", versionCheck...),
	))
}

// releaseProject is a release whose commit is the one its version names.
var releaseProject = releasingProject()

// landingProject holds verify: a step that asks to land a tree, then tests that do what they're given.
func landingProject(tests ...action) scriptedProject {
	return holding("verify", commandOf(
		stepOf("Stamp", "Build", landing(exampleTree, "Stamp the version")),
		stepOf("Tests", "Test", tests...),
	))
}

// generatingProject holds generate: two steps writing three generated files.
var generatingProject = holding("generate", commandOf(
	stepOf("Tables", "Build", generated("steady.txt", "steady\n"), generated("generated/table.txt", "new table\n")),
	stepOf("Index", "Build", generated("index.txt", "new index\n")),
))

// pruningProject holds generate: one step writing a generated file and removing one no generator makes any more.
var pruningProject = holding("generate", commandOf(
	stepOf("Tables", "Build", generated("steady.txt", "steady\n"), removingGenerated("retired/table.txt")),
))

// generatedTree is the tree generatingProject leaves, and staleTree one it changes two files of.
var (
	generatedTree = map[string]string{"steady.txt": "steady\n", "generated/table.txt": "new table\n", "index.txt": "new index\n"}
	staleTree     = map[string]string{"steady.txt": "steady\n", "generated/table.txt": "old table\n", "index.txt": "old index\n"}
)

// The reports explain is handed: a failed run's file, a green run's log among a runner's lines, and a log cut off
// before its end line.
var (
	redReportFile  = map[string]string{"run.jsonl": wholeReport(redVerify)}
	greenReportLog = map[string]string{"run.log": "runner: starting\n" + strings.Join(framedLog(greenVerify), "\n") + "\n"}
	cutReportLog   = map[string]string{"cut.log": strings.Join(framedLines(greenVerify), "\n") + "\n"}
)

// withFiles is expected with the working directory's files after the run.
func withFiles(expected commandExpected, files map[string]string) commandExpected {
	expected.Files = files
	return expected
}

func base64Of(text string) string {
	return base64.StdEncoding.EncodeToString([]byte(text))
}

// commandCases are every command fixture: each a rule of contract/Commands.md, with the answer the contract gives,
// stated by hand.
func commandCases() []commandCase {
	var cases []commandCase
	add := func(testCase commandCase) { cases = append(cases, testCase) }

	// Steps, their order, and the exit each outcome names.
	add(commandCase{
		name: "VerifyPasses", description: "A green verify: every step passes, each object a step adds is written under its name, exit 0.",
		project: holding("verify", commandOf(
			stepOf("Compile", "Build",
				unit(map[string]any{"name": "reader", "outcome": "Passed", "seconds": 1.5, "why": "its imports changed", "shard": map[string]any{"index": 1, "of": 2}, "slowest": map[string]any{"name": "TestFrames", "seconds": 0.5}}),
				count("packages", 3)),
			stepOf("Tests", "Test",
				finding(map[string]any{"file": "reader/frames.go", "line": 12, "column": 4, "rule": "no-shadow", "message": "lines shadows the outer lines"})),
		)),
		arguments: []string{"verify"},
		expected: ranFramed(0, "Passed",
			beginOf("Verify"),
			startedOf("Compile", "Build"),
			`{"type":"UnitEnded","step":"Compile","name":"reader","outcome":"Passed","why":"its imports changed","shard":{"index":1,"of":2},"slowest":{"name":"TestFrames"}}`,
			`{"type":"Count","name":"packages","value":3,"step":"Compile"}`,
			endedOf("Compile", "Build", "Passed"),
			startedOf("Tests", "Test"),
			`{"type":"Finding","step":"Tests","file":"reader/frames.go","line":12,"column":4,"rule":"no-shadow","message":"lines shadows the outer lines"}`,
			endedOf("Tests", "Test", "Passed"),
			endOf("Passed"),
		),
	})
	add(commandCase{
		name:        "FailsFast",
		description: "The first failed step ends the command with its Failure, every later step is Skipped unrun, and a Measure step declared first is never measured, exit 1.",
		project: holding("verify", commandOf(
			stepOf("Speed", "Measure"),
			stepOf("Tests", "Test"),
			stepOf("Compile", "Build", failing("source/main.go:3: undefined: reader")),
			stepOf("Format", "Preflight"),
		)),
		arguments: []string{"verify"},
		expected: ranFramed(1, "Failed",
			beginOf("Verify"),
			startedOf("Format", "Preflight"), endedOf("Format", "Preflight", "Passed"),
			startedOf("Compile", "Build"), failureOf("Compile", "source/main.go:3: undefined: reader"), endedOf("Compile", "Build", "Failed"),
			endedOf("Tests", "Test", "Skipped"),
			endedOf("Speed", "Measure", "Skipped"),
			endOf("Failed"),
		),
	})
	add(commandCase{
		name:        "RunsStepsInPhaseOrder",
		description: "Steps run in the contract's phase order whatever order they were declared in, the declared order kept within a phase, and Measure after every step that judges the change.",
		project: holding("verify", commandOf(
			stepOf("Speed", "Measure"),
			stepOf("Tests", "Test"),
			stepOf("Vet", "Check"),
			stepOf("Compile", "Build"),
			stepOf("Lint", "Check"),
			stepOf("Format", "Preflight"),
			stepOf("Toolchain", "Prepare"),
		)),
		arguments: []string{"verify"},
		expected: ranFramed(0, "Passed",
			beginOf("Verify"),
			startedOf("Toolchain", "Prepare"), endedOf("Toolchain", "Prepare", "Passed"),
			startedOf("Format", "Preflight"), endedOf("Format", "Preflight", "Passed"),
			startedOf("Compile", "Build"), endedOf("Compile", "Build", "Passed"),
			startedOf("Vet", "Check"), endedOf("Vet", "Check", "Passed"),
			startedOf("Lint", "Check"), endedOf("Lint", "Check", "Passed"),
			startedOf("Tests", "Test"), endedOf("Tests", "Test", "Passed"),
			startedOf("Speed", "Measure"), endedOf("Speed", "Measure", "Passed"),
			endOf("Passed"),
		),
	})
	add(commandCase{
		name: "EndsRefusedWhenAStepRefuses", description: "A step that refuses judged nothing: it and every later step are Skipped, and the run ends Refused with a reason, exit 2.",
		project: holding("verify", commandOf(
			stepOf("Toolchain", "Prepare", refusing("go 1.27 isn't installed")),
			stepOf("Tests", "Test"),
		)),
		arguments: []string{"verify"},
		expected: ranFramed(2, "Refused",
			beginOf("Verify"), startedOf("Toolchain", "Prepare"), endedOf("Toolchain", "Prepare", "Skipped"),
			endedOf("Tests", "Test", "Skipped"), endOf("Refused"),
		),
	})
	add(commandCase{
		name: "EndsNotNowWhenAStepSaysNotNow", description: "A step that says not now judged nothing: it and every later step are Skipped, and the run ends NotNow with a reason, exit 75.",
		project:   quietlessProject,
		arguments: []string{"measure"},
		expected: ranFramed(75, "NotNow",
			beginOf("Measure"), startedOf("Quiet", "Preflight"), endedOf("Quiet", "Preflight", "Skipped"),
			endedOf("Speed", "Measure", "Skipped"), endOf("NotNow"),
		),
	})
	add(commandCase{
		name: "GoesOnAfterAStepSkipsItself", description: "A step that skips itself is Skipped with its reason, the next step runs, and a run that judged other steps passes.",
		project: holding("verify", commandOf(
			stepOf("Build", "Build"),
			stepOf("Assemble", "Package", skipping("this run's stage is build")),
			stepOf("Upload", "Publish"),
		)),
		arguments: []string{"verify"},
		expected: ranFramed(0, "Passed",
			beginOf("Verify"), startedOf("Build", "Build"), endedOf("Build", "Build", "Passed"),
			startedOf("Assemble", "Package"), skippedBecause("Assemble", "Package", "this run's stage is build"),
			startedOf("Upload", "Publish"), endedOf("Upload", "Publish", "Passed"), endOf("Passed"),
		),
	})
	add(commandCase{
		name: "RefusesARunWhoseEveryStepSkipped", description: "A run in which every step skipped itself judged nothing, so it ends Refused with a reason, exit 2, never Passed.",
		project: holding("verify", commandOf(
			stepOf("Assemble", "Package", skipping("this run's stage is build")),
			stepOf("Upload", "Publish", skipping("this run's stage is build")),
		)),
		arguments: []string{"verify"},
		expected: ranFramed(2, "Refused",
			beginOf("Verify"),
			startedOf("Assemble", "Package"), skippedBecause("Assemble", "Package", "this run's stage is build"),
			startedOf("Upload", "Publish"), skippedBecause("Upload", "Publish", "this run's stage is build"),
			endOf("Refused"),
		),
	})
	add(commandCase{
		name: "RefusesARunThatJudgedNothingOnAFill", description: "Skips count whatever made them: a step that skipped itself and a Measure a Fill skips leave nothing judged, so the run ends Refused, exit 2.",
		project: holding("verify", commandOf(
			stepOf("Tests", "Test", skipping("this machine runs no tests")),
			stepOf("Speed", "Measure"),
		)),
		arguments: []string{"verify"}, variables: map[string]string{"STEWARD_EVENT": "Fill"},
		expected: ranFramed(2, "Refused",
			beginOf("Verify"), startedOf("Tests", "Test"), skippedBecause("Tests", "Test", "this machine runs no tests"),
			endedOf("Speed", "Measure", "Skipped"), endOf("Refused"),
		),
	})
	add(commandCase{
		name: "WritesASkipReasonOnOneLine", description: "A writer puts one space in place of each run of control and format characters in a reason, and drops a run at either end.",
		project: holding("verify", commandOf(
			stepOf("Build", "Build"),
			stepOf("Assemble", "Package", skipping("\nthis run's stage\r\n\tis\u200bbuild\u202e")),
		)),
		arguments: []string{"verify"},
		expected: ranFramed(0, "Passed",
			beginOf("Verify"), startedOf("Build", "Build"), endedOf("Build", "Build", "Passed"),
			startedOf("Assemble", "Package"), skippedBecause("Assemble", "Package", "this run's stage is build"),
			endOf("Passed"),
		),
	})
	add(commandCase{
		name: "FailsAStepThatPanics", description: "A step that crashes the steward's own code is Failed with a Failure holding what the crash said, later steps Skipped, and the report still ends, exit 1.",
		project: holding("verify", commandOf(
			stepOf("Tests", "Test", panicking("an index out of range")),
			stepOf("Speed", "Measure"),
		)),
		arguments: []string{"verify"},
		expected: ranFramed(1, "Failed",
			beginOf("Verify"), startedOf("Tests", "Test"), failureOf("Tests", anyText), endedOf("Tests", "Test", "Failed"),
			endedOf("Speed", "Measure", "Skipped"), endOf("Failed"),
		),
	})
	add(commandCase{
		name:        "TimesOutAtTheDeadline",
		description: "The step running when the command's deadline passes is Failed with a Failure naming the deadline, later steps Skipped, and the run ends TimedOut with a reason, exit 124.",
		project: holding("verify", scriptedCommand{
			Steps:                []scriptedStep{stepOf("Tests", "Test", waitingForDeadline()), stepOf("Speed", "Measure")},
			Flags:                []scriptedFlag{},
			DeadlineMilliseconds: 50,
		}),
		arguments: []string{"verify"},
		expected: ranFramed(124, "TimedOut",
			beginOf("Verify"), startedOf("Tests", "Test"), failureOf("Tests", anyText), endedOf("Tests", "Test", "Failed"),
			endedOf("Speed", "Measure", "Skipped"), endOf("TimedOut"),
		),
	})
	add(commandCase{
		name: "WritesReplayedSteps", description: "A step whose verdict was replayed from a kept one is Replayed, which counts as passed.",
		project:   holding("verify", commandOf(stepOf("Lint", "Check", replaying()), stepOf("Tests", "Test", replaying()))),
		arguments: []string{"verify"},
		expected: ranFramed(0, "Passed",
			beginOf("Verify"), startedOf("Lint", "Check"), endedOf("Lint", "Check", "Replayed"),
			startedOf("Tests", "Test"), endedOf("Tests", "Test", "Replayed"), endOf("Passed"),
		),
	})
	failureFields := map[string]any{
		"where": "reader", "test": "TestReader", "file": "reader/reader_test.go", "line": 40, "message": "a frame was misread",
		"lines": []string{"want 3 objects", "got 2"}, "rerun": "go test ./reader -run TestReader",
	}
	add(commandCase{
		name:        "FailsAStepThatWroteAFailure",
		description: "A Failure says why a step failed, so a step that wrote one is Failed though it went on to finish, with no second Failure, exit 1.",
		project: holding("verify", commandOf(
			stepOf("Tests", "Test", failure(failureFields)),
			stepOf("Speed", "Measure"),
		)),
		arguments: []string{"verify"},
		expected: ranFramed(1, "Failed",
			beginOf("Verify"), startedOf("Tests", "Test"),
			`{"type":"Failure","step":"Tests","where":"reader","test":"TestReader","file":"reader/reader_test.go","line":40,"message":"a frame was misread","lines":["want 3 objects","got 2"],"rerun":"go test ./reader -run TestReader"}`,
			endedOf("Tests", "Test", "Failed"), endedOf("Speed", "Measure", "Skipped"), endOf("Failed"),
		),
	})
	add(commandCase{
		name:        "MeasurePasses",
		description: "measure hands its step the baseline the runner gave, and writes each metric, taken or not, a declared event and the next baseline.",
		project: measuredProject(
			expectingBaseline(`{"warm root":0.5}`),
			metric(map[string]any{"name": "warm root", "value": 0.42, "unit": "s", "better": "Lower", "measured": "Measured"}),
			metric(map[string]any{"name": "cold root", "unit": "s", "better": "Lower", "measured": "NotQuiet"}),
			event("BlockBuilt", map[string]any{"block": "stage3", "units": 120, "vouched": true}),
			baseline(`{"warm root":0.42}`),
		),
		arguments: []string{"measure"},
		variables: map[string]string{"STEWARD_BASELINE": base64Of(`{"warm root":0.5}`)},
		expected: ranFramed(0, "Passed",
			beginOf("Measure"),
			startedOf("Quiet", "Preflight"), endedOf("Quiet", "Preflight", "Passed"),
			startedOf("Speed", "Measure"),
			`{"type":"Metric","name":"warm root","value":0.42,"unit":"s","better":"Lower","measured":"Measured"}`,
			`{"type":"Metric","name":"cold root","unit":"s","better":"Lower","measured":"NotQuiet"}`,
			`{"type":"Event","name":"BlockBuilt","fields":{"block":"stage3","units":120,"vouched":true}}`,
			`{"type":"Baseline","value":{"warm root":0.42}}`,
			endedOf("Speed", "Measure", "Passed"),
			endOf("Passed"),
		),
	})
	add(commandCase{
		name: "ReadsAnEmptyBaselineAsNone", description: "STEWARD_BASELINE set but empty means there is no baseline: the run isn't refused, and its step is handed none.",
		project:   measuredProject(expectingBaseline(`null`)),
		arguments: []string{"measure"},
		variables: map[string]string{"STEWARD_BASELINE": ""},
		expected: ranFramed(0, "Passed",
			beginOf("Measure"),
			startedOf("Quiet", "Preflight"), endedOf("Quiet", "Preflight", "Passed"),
			startedOf("Speed", "Measure"), endedOf("Speed", "Measure", "Passed"),
			endOf("Passed"),
		),
	})

	// Refused before any step: the report says Refused where a command is named, and none is written where none is.
	add(commandCase{
		name: "RefusesAnUnknownArgument", description: "An argument the command doesn't know is refused, never ignored, and no step runs, exit 2.",
		project: singleTestsProject, arguments: []string{"verify", "--fast"}, expected: refusedBeforeAnyStep("Verify"),
	})
	add(commandCase{
		name: "RefusesWithoutACommand", description: "A command line naming no command writes no report, since Begin needs a command, exit 2.",
		project: singleTestsProject, arguments: []string{}, expected: refusedWithoutAReport(),
	})
	add(commandCase{
		name: "RefusesAnUnknownCommand", description: "A command no steward has writes no report, exit 2.",
		project: singleTestsProject, arguments: []string{"deploy"}, expected: refusedWithoutAReport(),
	})
	add(commandCase{
		name: "RefusesACommandNotHeld", description: "A command the project doesn't hold is refused, and its report says so, exit 2.",
		project: singleTestsProject, arguments: []string{"measure"}, expected: refusedBeforeAnyStep("Measure"),
	})
	add(commandCase{
		name: "RefusesReportWithoutAValue", description: "--report alone is refused, never defaulted; with no destination named, the report goes where none sends it.",
		project: singleTestsProject, arguments: []string{"verify", "--report"}, expected: refusedBeforeAnyStep("Verify"),
	})
	add(commandCase{
		name: "RefusesAProjectFlagWithoutItsValue", description: "A project's own flag that takes a value, given none, is refused, exit 2.",
		project: flaggedProject, arguments: []string{"verify", "--shard"}, expected: refusedBeforeAnyStep("Verify"),
	})
	add(commandCase{
		name: "TakesTheProjectsOwnFlags", description: "A project's own flags, a switch and one with its value, are taken.",
		project: flaggedProject, arguments: []string{"verify", "--quick", "--shard", "2"},
		expected: ranFramed(0, "Passed", singleTestsReport...),
	})
	add(commandCase{
		name: "RefusesAnEventOutsideItsSet", description: "STEWARD_EVENT set to a word outside Land, Fill, Push and Ask is refused, never read as unset, exit 2.",
		project: singleTestsProject, arguments: []string{"verify"}, variables: map[string]string{"STEWARD_EVENT": "Merge"},
		expected: refusedBeforeAnyStep("Verify"),
	})
	add(commandCase{
		name: "RefusesACandidateThatIsNotACommit", description: "STEWARD_CANDIDATE that isn't 40 hex digits is refused, exit 2.",
		project: singleTestsProject, arguments: []string{"verify"}, variables: map[string]string{"STEWARD_CANDIDATE": "HEAD"},
		expected: refusedBeforeAnyStep("Verify"),
	})
	add(commandCase{
		name: "RefusesABaselineThatIsNotBase64", description: "STEWARD_BASELINE that isn't base64 is refused, exit 2.",
		project: measuredProject(), arguments: []string{"measure"}, variables: map[string]string{"STEWARD_BASELINE": "not base64!"},
		expected: refusedBeforeAnyStep("Measure"),
	})
	add(commandCase{
		name: "RefusesABaselineThatIsNotJson", description: "STEWARD_BASELINE that is base64 of something that isn't JSON is refused, exit 2.",
		project: measuredProject(), arguments: []string{"measure"}, variables: map[string]string{"STEWARD_BASELINE": base64Of("{nope")},
		expected: refusedBeforeAnyStep("Measure"),
	})
	add(commandCase{
		name: "RefusesABaselineWithADuplicateKey", description: "STEWARD_BASELINE holding an object with a key twice is refused, as Report.md reads JSON, exit 2.",
		project: measuredProject(), arguments: []string{"measure"}, variables: map[string]string{"STEWARD_BASELINE": base64Of(`{"warm root":1,"warm root":2}`)},
		expected: refusedBeforeAnyStep("Measure"),
	})
	add(commandCase{
		name: "RefusesABaselineWithALoneSurrogate", description: "STEWARD_BASELINE holding a string with a lone surrogate escaped is refused, as Report.md reads JSON, exit 2.",
		project: measuredProject(), arguments: []string{"measure"}, variables: map[string]string{"STEWARD_BASELINE": base64Of(`{"warm root":"\ud800"}`)},
		expected: refusedBeforeAnyStep("Measure"),
	})
	add(commandCase{
		name: "RefusesABaseThatIsNotACommit", description: "STEWARD_BASE that isn't 40 lowercase hex digits is refused, never read as unset or as a commit to find, exit 2.",
		project: singleTestsProject, arguments: []string{"verify"}, variables: map[string]string{"STEWARD_BASE": "HEAD^"},
		expected: refusedBeforeAnyStep("Verify"),
	})
	add(commandCase{
		name: "RefusesAReplayOutsideItsSet", description: "STEWARD_REPLAY set to a word outside Kept and None is refused, never read as unset, exit 2.",
		project: singleTestsProject, arguments: []string{"verify"}, variables: map[string]string{"STEWARD_REPLAY": "Sometimes"},
		expected: refusedBeforeAnyStep("Verify"),
	})
	add(commandCase{
		name: "RefusesAnEmptyReplay", description: "STEWARD_REPLAY set but empty is outside Kept and None, and is refused, exit 2.",
		project: singleTestsProject, arguments: []string{"verify"}, variables: map[string]string{"STEWARD_REPLAY": ""},
		expected: refusedBeforeAnyStep("Verify"),
	})
	add(commandCase{
		name: "RefusesAHistoryThatIsAFile", description: "STEWARD_HISTORY naming a file, not a directory, is refused, exit 2.",
		project: singleTestsProject, arguments: []string{"verify"}, variables: map[string]string{"STEWARD_HISTORY": "history"},
		files:    map[string]string{"history": "a file, not a repository\n"},
		expected: withFiles(refusedBeforeAnyStep("Verify"), map[string]string{"history": "a file, not a repository\n"}),
	})
	add(commandCase{
		name: "RefusesACacheThatIsNotThere", description: "STEWARD_CACHE naming nothing that exists is refused, exit 2.",
		project: singleTestsProject, arguments: []string{"verify"}, variables: map[string]string{"STEWARD_CACHE": "kept"},
		expected: refusedBeforeAnyStep("Verify"),
	})
	add(commandCase{
		name: "RefusesReleaseWithoutAVersion", description: "Publishing can't be taken back, so release without --version is refused before any step, exit 2.",
		project: releaseProject, arguments: []string{"release"}, expected: refusedBeforeAnyStep("Release"),
	})

	// Where the report goes.
	add(commandCase{
		name: "WritesTheReportToTheLog", description: "--report Log prints the report framed on standard output, even to a terminal.",
		project: singleTestsProject, arguments: []string{"verify", "--report", "Log"}, terminal: true,
		expected: ranFramed(0, "Passed", singleTestsReport...),
	})
	add(commandCase{
		name: "WritesTheReportToAFile", description: "--report with a path writes the report as plain lines to that file, and frames nothing.",
		project: singleTestsProject, arguments: []string{"verify", "--report", "run.jsonl"},
		expected: commandExpected{Exit: 0, Report: reportOf("Passed", singleTestsReport...), FramesOnStandardOutput: false},
	})
	add(commandCase{
		name: "KeepsTheReportFromATerminal", description: "With no --report and a terminal on standard output, the report is kept back, and written to no file.",
		project: singleTestsProject, arguments: []string{"verify"}, terminal: true,
		expected: commandExpected{Exit: 0, Report: nil, Files: map[string]string{}, FramesOnStandardOutput: false},
	})
	add(commandCase{
		name: "FramesTheReportOffATerminal", description: "With no --report and no terminal on standard output, the report is printed framed.",
		project: singleTestsProject, arguments: []string{"verify"},
		expected: ranFramed(0, "Passed", singleTestsReport...),
	})

	// Events.
	add(commandCase{
		name: "SkipsMeasureOnFill", description: "A Fill event judges the base and measures nothing: its Measure step is Skipped unrun, and the run passes.",
		project:   holding("verify", commandOf(stepOf("Speed", "Measure", failing("a fill measured")), stepOf("Tests", "Test"))),
		arguments: []string{"verify"}, variables: map[string]string{"STEWARD_EVENT": "Fill"},
		expected: ranFramed(0, "Passed",
			beginOf("Verify"), startedOf("Tests", "Test"), endedOf("Tests", "Test", "Passed"),
			endedOf("Speed", "Measure", "Skipped"), endOf("Passed"),
		),
	})
	add(commandCase{
		name: "LandsAfterEveryStepPassed", description: "On a Land event whose every step passed, the Landing a step asked for is written after the last step.",
		project: landingProject(), arguments: []string{"verify"}, variables: map[string]string{"STEWARD_EVENT": "Land"},
		expected: ranFramed(0, "Passed",
			beginOf("Verify"), startedOf("Stamp", "Build"), endedOf("Stamp", "Build", "Passed"),
			startedOf("Tests", "Test"), endedOf("Tests", "Test", "Passed"),
			`{"type":"Landing","tree":"`+exampleTree+`","message":"Stamp the version"}`,
			endOf("Passed"),
		),
	})
	add(commandCase{
		name: "LandsNothingAfterAFailure", description: "On a Land event, a step that fails after a landing was asked for leaves no Landing in the report.",
		project:   landingProject(failing("a test failed")),
		arguments: []string{"verify"}, variables: map[string]string{"STEWARD_EVENT": "Land"},
		expected: ranFramed(1, "Failed",
			beginOf("Verify"), startedOf("Stamp", "Build"), endedOf("Stamp", "Build", "Passed"),
			startedOf("Tests", "Test"), failureOf("Tests", "a test failed"), endedOf("Tests", "Test", "Failed"),
			endOf("Failed"),
		),
	})
	add(commandCase{
		name: "LandsNothingWhenAStepSkipped", description: "On a Land event, a step that skips itself after a landing was asked for leaves no Landing, and the run fails, since the candidate would land without the tree its project asked for.",
		project:   landingProject(skipping("this machine has no display")),
		arguments: []string{"verify"}, variables: map[string]string{"STEWARD_EVENT": "Land"},
		expected: ranFramed(1, "Failed",
			beginOf("Verify"), startedOf("Stamp", "Build"), endedOf("Stamp", "Build", "Passed"),
			startedOf("Tests", "Test"), skippedBecause("Tests", "Test", "this machine has no display"),
			endOf("Failed"),
		),
	})
	add(commandCase{
		name:        "RefusesALandingOnPush",
		description: "Only a Land event lands: asked for on a Push, the landing is refused to the step that asked, which fails with that refusal, and the report holds no Landing.",
		project:     landingProject(), arguments: []string{"verify"}, variables: map[string]string{"STEWARD_EVENT": "Push"},
		expected: ranFramed(1, "Failed",
			beginOf("Verify"), startedOf("Stamp", "Build"), failureOf("Stamp", anyText), endedOf("Stamp", "Build", "Failed"),
			endedOf("Tests", "Test", "Skipped"), endOf("Failed"),
		),
	})

	// generate.
	add(commandCase{
		name:        "GenerateFailsOnDrift",
		description: "generate writes every generated file in place, writes a Generated Finding for each whose bytes changed, fails no step, and ends Failed on its findings, exit 1.",
		project:     generatingProject, arguments: []string{"generate"}, files: staleTree,
		expected: commandExpected{
			Exit: 1,
			Report: reportOf("Failed",
				beginOf("Generate"),
				startedOf("Tables", "Build"),
				`{"type":"Finding","step":"Tables","file":"generated/table.txt","rule":"Generated","message":"`+anyText+`"}`,
				endedOf("Tables", "Build", "Passed"),
				startedOf("Index", "Build"),
				`{"type":"Finding","step":"Index","file":"index.txt","rule":"Generated","message":"`+anyText+`"}`,
				endedOf("Index", "Build", "Passed"),
				endOf("Failed"),
			),
			Files: generatedTree, FramesOnStandardOutput: true,
		},
	})
	add(commandCase{
		name: "GeneratePassesWithoutDrift", description: "generate on a tree already holding every generated file changes nothing, finds nothing and passes.",
		project: generatingProject, arguments: []string{"generate"}, files: generatedTree,
		expected: commandExpected{
			Exit: 0,
			Report: reportOf("Passed",
				beginOf("Generate"),
				startedOf("Tables", "Build"), endedOf("Tables", "Build", "Passed"),
				startedOf("Index", "Build"), endedOf("Index", "Build", "Passed"),
				endOf("Passed"),
			),
			Files: generatedTree, FramesOnStandardOutput: true,
		},
	})

	add(commandCase{
		name:        "GenerateRemovesAStaleFile",
		description: "generate removes a generated file no generator makes any more, writes a Generated Finding for it as for a changed file, fails no step, and ends Failed on its findings, exit 1.",
		project:     pruningProject, arguments: []string{"generate"},
		files: map[string]string{"steady.txt": "steady\n", "retired/table.txt": "old table\n"},
		expected: commandExpected{
			Exit: 1,
			Report: reportOf("Failed",
				beginOf("Generate"),
				startedOf("Tables", "Build"),
				`{"type":"Finding","step":"Tables","file":"retired/table.txt","rule":"Generated","message":"`+anyText+`"}`,
				endedOf("Tables", "Build", "Passed"),
				endOf("Failed"),
			),
			Files: map[string]string{"steady.txt": "steady\n"}, FramesOnStandardOutput: true,
		},
	})
	add(commandCase{
		name: "GeneratePassesWithNothingStale", description: "generate asked to remove a generated file that is already gone changes nothing, finds nothing and passes.",
		project: pruningProject, arguments: []string{"generate"},
		files: map[string]string{"steady.txt": "steady\n"},
		expected: commandExpected{
			Exit: 0,
			Report: reportOf("Passed",
				beginOf("Generate"), startedOf("Tables", "Build"), endedOf("Tables", "Build", "Passed"), endOf("Passed"),
			),
			Files: map[string]string{"steady.txt": "steady\n"}, FramesOnStandardOutput: true,
		},
	})

	// release.
	add(commandCase{
		name:        "ReleasesWithoutPublishingOnADryRun",
		description: "release --dry-run, its version named, does every step but Publish, which ends Skipped, and passes with the artifacts it packaged.",
		project:     releaseProject, arguments: []string{"release", "--version", "1.2.0", "--dry-run"},
		expected: ranFramed(0, "Passed",
			beginOf("Release"),
			startedOf("Version", "Preflight"), endedOf("Version", "Preflight", "Passed"),
			startedOf("Compile", "Build"), endedOf("Compile", "Build", "Passed"),
			startedOf("Package", "Package"), releasedArtifact, endedOf("Package", "Package", "Passed"),
			endedOf("Publish", "Publish", "Skipped"),
			endOf("Passed"),
		),
	})
	add(commandCase{
		name: "ReleasesAndPublishes", description: "release with its version named packages an artifact and publishes it, saying where.",
		project: releaseProject, arguments: []string{"release", "--version=1.2.0"},
		expected: ranFramed(0, "Passed",
			beginOf("Release"),
			startedOf("Version", "Preflight"), endedOf("Version", "Preflight", "Passed"),
			startedOf("Compile", "Build"), endedOf("Compile", "Build", "Passed"),
			startedOf("Package", "Package"), releasedArtifact, endedOf("Package", "Package", "Passed"),
			startedOf("Publish", "Publish"), publishedArtifact, endedOf("Publish", "Publish", "Passed"),
			endOf("Passed"),
		),
	})
	add(commandCase{
		name:        "StopsAReleaseWhoseCommitIsNotTheVersions",
		description: "How a version names its commit is the project's, so its own Preflight step checks it, and a failure there publishes nothing, exit 1.",
		project:     releasingProject(failing("1.2.0 names another commit")), arguments: []string{"release", "--version", "1.2.0"},
		expected: ranFramed(1, "Failed",
			beginOf("Release"),
			startedOf("Version", "Preflight"), failureOf("Version", "1.2.0 names another commit"), endedOf("Version", "Preflight", "Failed"),
			endedOf("Compile", "Build", "Skipped"), endedOf("Package", "Package", "Skipped"), endedOf("Publish", "Publish", "Skipped"),
			endOf("Failed"),
		),
	})
	add(commandCase{
		name: "RefusesADryRunWithoutAVersion", description: "What a dry run packages is named by its version, so release --dry-run without --version is refused, exit 2.",
		project: releaseProject, arguments: []string{"release", "--dry-run"}, expected: refusedBeforeAnyStep("Release"),
	})

	// The base and the replay.
	add(commandCase{
		name: "ReadsTheBaseAndTheReplay", description: "STEWARD_BASE and STEWARD_REPLAY, each read by its grammar, reach the step as the runner handed them.",
		project:   holding("verify", commandOf(stepOf("Tests", "Test", expectingBase(jsonText(exampleBase)), expectingReplay("None")))),
		arguments: []string{"verify"}, variables: map[string]string{"STEWARD_BASE": exampleBase, "STEWARD_REPLAY": "None"},
		expected: ranFramed(0, "Passed", singleTestsReport...),
	})
	add(commandCase{
		name: "ReadsNoBaseAndAKeptReplay", description: "With neither set, the step is handed no base, and the replay Kept.",
		project:   holding("verify", commandOf(stepOf("Tests", "Test", expectingBase(`null`), expectingReplay("Kept")))),
		arguments: []string{"verify"},
		expected:  ranFramed(0, "Passed", singleTestsReport...),
	})
	add(commandCase{
		name:        "ReadsTheInputsOnce",
		description: "The inputs are read once, as the run begins: a step that sets their variables later, even to values that wouldn't read, moves nothing a later step is handed.",
		project: holding("verify", commandOf(
			stepOf("Toolchain", "Prepare",
				settingVariable("STEWARD_BASE", "HEAD^"), settingVariable("STEWARD_REPLAY", "Sometimes"), settingVariable("STEWARD_EVENT", "Land")),
			stepOf("Tests", "Test", expectingBase(jsonText(exampleBase)), expectingReplay("None")),
		)),
		arguments: []string{"verify"}, variables: map[string]string{"STEWARD_BASE": exampleBase, "STEWARD_REPLAY": "None"},
		expected: ranFramed(0, "Passed",
			beginOf("Verify"), startedOf("Toolchain", "Prepare"), endedOf("Toolchain", "Prepare", "Passed"),
			startedOf("Tests", "Test"), endedOf("Tests", "Test", "Passed"), endOf("Passed"),
		),
	})
	add(commandCase{
		name:        "ReadsTheInputsOnceWhenUnset",
		description: "Inputs absent as the run begins stay absent: a step that sets their variables later hands a later step no base and the replay Kept.",
		project: holding("verify", commandOf(
			stepOf("Toolchain", "Prepare", settingVariable("STEWARD_BASE", exampleBase), settingVariable("STEWARD_REPLAY", "None")),
			stepOf("Tests", "Test", expectingBase(`null`), expectingReplay("Kept")),
		)),
		arguments: []string{"verify"},
		expected: ranFramed(0, "Passed",
			beginOf("Verify"), startedOf("Toolchain", "Prepare"), endedOf("Toolchain", "Prepare", "Passed"),
			startedOf("Tests", "Test"), endedOf("Tests", "Test", "Passed"), endOf("Passed"),
		),
	})
	add(commandCase{
		name:        "FailsAReplayWhenNothingKeptIsRead",
		description: "With STEWARD_REPLAY None nothing kept is read, so a step that says its verdict was replayed fails with a Failure, exit 1.",
		project:     holding("verify", commandOf(stepOf("Tests", "Test", replaying()))),
		arguments:   []string{"verify"}, variables: map[string]string{"STEWARD_REPLAY": "None"},
		expected: ranFramed(1, "Failed",
			beginOf("Verify"), startedOf("Tests", "Test"), failureOf("Tests", anyText), endedOf("Tests", "Test", "Failed"), endOf("Failed"),
		),
	})
	add(commandCase{
		name:        "RefusesALandWhoseCandidateCantBeRead",
		description: "On Land with STEWARD_BASE set, the steward's own FirstParent step runs first in Preflight, after any Prepare step, and refuses a candidate it can't read from git's own files, never passing it: every later step is Skipped, exit 2.",
		project: holding("verify", commandOf(
			stepOf("Tests", "Test"), stepOf("Format", "Preflight"), stepOf("Toolchain", "Prepare"),
		)),
		arguments: []string{"verify"},
		variables: map[string]string{"STEWARD_EVENT": "Land", "STEWARD_BASE": exampleBase, "STEWARD_CANDIDATE": exampleCandidate},
		files:     map[string]string{"README.md": "a checkout with no history\n"},
		expected: withFiles(ranFramed(2, "Refused",
			`{"type":"Begin","format":"StewardReport","version":1,"command":"Verify","project":"example","commit":"`+exampleCandidate+`"}`,
			startedOf("Toolchain", "Prepare"), endedOf("Toolchain", "Prepare", "Passed"),
			startedOf("FirstParent", "Preflight"), endedOf("FirstParent", "Preflight", "Skipped"),
			endedOf("Format", "Preflight", "Skipped"), endedOf("Tests", "Test", "Skipped"),
			endOf("Refused"),
		), map[string]string{"README.md": "a checkout with no history\n"}),
	})
	add(commandCase{
		name:        "RunsNoFirstParentOffLand",
		description: "FirstParent runs only on Land with a base: on Push with STEWARD_BASE set there is no such step, though the candidate couldn't be read.",
		project:     singleTestsProject, arguments: []string{"verify"},
		variables: map[string]string{"STEWARD_EVENT": "Push", "STEWARD_BASE": exampleBase},
		expected:  ranFramed(0, "Passed", singleTestsReport...),
	})
	add(commandCase{
		name:        "RunsNoFirstParentWithoutABase",
		description: "FirstParent runs only on Land with a base: on Land with no STEWARD_BASE there is no such step.",
		project:     singleTestsProject, arguments: []string{"verify"},
		variables: map[string]string{"STEWARD_EVENT": "Land", "STEWARD_CANDIDATE": exampleCandidate},
		expected: ranFramed(0, "Passed",
			`{"type":"Begin","format":"StewardReport","version":1,"command":"Verify","project":"example","commit":"`+exampleCandidate+`"}`,
			startedOf("Tests", "Test"), endedOf("Tests", "Test", "Passed"), endOf("Passed"),
		),
	})

	// Begin's commit.
	add(commandCase{
		name: "NamesTheCandidateInBegin", description: "Begin names the commit judged: STEWARD_CANDIDATE when the runner sets it.",
		project: singleTestsProject, arguments: []string{"verify"}, variables: map[string]string{"STEWARD_CANDIDATE": exampleCandidate},
		expected: ranFramed(0, "Passed",
			`{"type":"Begin","format":"StewardReport","version":1,"command":"Verify","project":"example","commit":"`+exampleCandidate+`"}`,
			startedOf("Tests", "Test"), endedOf("Tests", "Test", "Passed"), endOf("Passed"),
		),
	})

	// explain.
	explainedProject := exampleProject(map[string]scriptedCommand{
		"verify":  commandOf(stepOf("Tests", "Test"), stepOf("Compile", "Build"), stepOf("Speed", "Measure"), stepOf("Format", "Preflight")),
		"measure": commandOf(stepOf("Speed", "Measure"), stepOf("Quiet", "Preflight")),
	})
	explainedProject.Toolchains = map[string]string{"go": "1.27.4"}
	explainedProject.Inputs = []string{"EXAMPLE_ROOT"}
	explainedProject.Metrics = []scriptedMetric{{Name: "warm root", Unit: "s", Better: "Lower"}}
	explainedProject.Events = map[string]map[string]string{"BlockBuilt": {"block": "String", "units": "Number", "vouched": "Boolean"}}
	add(commandCase{
		name:        "ExplainsTheDeclaration",
		description: "explain with no argument writes one Declaration right after Begin: each command held with its steps in the order they run, the steward's own FirstParent first in Preflight, the toolchains, every input read, the metrics and the events.",
		project:     explainedProject, arguments: []string{"explain"},
		expected: ranFramed(0, "Passed",
			beginOf("Explain"),
			`{"type":"Declaration","commands":{"Verify":{"steps":[`+firstParentDeclared+`,{"name":"Format","phase":"Preflight"},{"name":"Compile","phase":"Build"},{"name":"Tests","phase":"Test"},{"name":"Speed","phase":"Measure"}]},"Measure":{"steps":[`+firstParentDeclared+`,{"name":"Quiet","phase":"Preflight"},{"name":"Speed","phase":"Measure"}]}},"toolchains":{"go":"1.27.4"},"inputs":[`+stewardInputs+`,"EXAMPLE_ROOT"],"metrics":[{"name":"warm root","unit":"s","better":"Lower"}],"events":{"BlockBuilt":{"block":"String","units":"Number","vouched":"Boolean"}}}`,
			endOf("Passed"),
		),
	})
	describedProject := holding("verify", commandOf(
		scriptedStep{Name: "Tests", Phase: "Test", Description: "runs every test with the race detector", Does: []action{}},
		stepOf("Format", "Preflight"),
	))
	add(commandCase{
		name:        "ExplainsStepDescriptions",
		description: "explain's Declaration gives each step the description the project wrote for it, and leaves it out of a step given none.",
		project:     describedProject, arguments: []string{"explain"},
		expected: ranFramed(0, "Passed",
			beginOf("Explain"),
			`{"type":"Declaration","commands":{"Verify":{"steps":[`+firstParentDeclared+`,{"name":"Format","phase":"Preflight"},{"name":"Tests","phase":"Test","description":"runs every test with the race detector"}]}},"toolchains":{},"inputs":[`+stewardInputs+`],"metrics":[],"events":{}}`,
			endOf("Passed"),
		),
	})
	add(commandCase{
		name: "ExplainsAReportInAFile", description: "explain reads a report file that reads whole, here of a failed run, and exits 0, since the report read.",
		project: singleTestsProject, arguments: []string{"explain", "run.jsonl"},
		files:    redReportFile,
		expected: withFiles(ranFramed(0, "Passed", beginOf("Explain"), singleTestsDeclaration, endOf("Passed")), redReportFile),
	})
	add(commandCase{
		name: "ExplainsAReportInALog", description: "explain reads a report framed on a log among a runner's other lines, and exits 0.",
		project: singleTestsProject, arguments: []string{"explain", "run.log"},
		files:    greenReportLog,
		expected: withFiles(ranFramed(0, "Passed", beginOf("Explain"), singleTestsDeclaration, endOf("Passed")), greenReportLog),
	})
	add(commandCase{
		name: "ExplainRefusesABrokenReport", description: "explain handed a log cut off before its end line says why it is no report, and is refused, exit 2.",
		project: singleTestsProject, arguments: []string{"explain", "cut.log"},
		files:    cutReportLog,
		expected: withFiles(ranFramed(2, "Refused", beginOf("Explain"), singleTestsDeclaration, endOf("Refused")), cutReportLog),
	})

	// --help.
	add(commandCase{
		name: "HelpRunsNothing", description: "--help says what the command takes and exits 0, running nothing and writing no report: no generated file changes.",
		project: generatingProject, arguments: []string{"generate", "--help"}, files: staleTree,
		expected: commandExpected{Exit: 0, Report: nil, Files: staleTree, FramesOnStandardOutput: false},
	})
	add(commandCase{
		name: "HelpWithoutACommand", description: "--help with no command says the commands the project holds and exits 0, writing no report.",
		project: singleTestsProject, arguments: []string{"--help"},
		expected: commandExpected{Exit: 0, Report: nil, FramesOnStandardOutput: false},
	})
	add(commandCase{
		name: "HelpForReleaseNeedsNoVersion", description: "--help runs nothing, so release --help needs no --version, and exits 0 writing no report.",
		project: releaseProject, arguments: []string{"release", "--help"},
		expected: commandExpected{Exit: 0, Report: nil, FramesOnStandardOutput: false},
	})
	add(commandCase{
		name: "RefusesAnUnknownArgumentBesideHelp", description: "An argument the command doesn't know is refused beside --help too, never ignored, and its report says so, exit 2.",
		project: singleTestsProject, arguments: []string{"verify", "--help", "--fast"}, expected: refusedBeforeAnyStep("Verify"),
	})
	add(commandCase{
		name: "RefusesAnArgumentBesideHelpWithoutACommand", description: "--help with no command beside another argument is refused, and with no command writes no report, exit 2.",
		project: singleTestsProject, arguments: []string{"--help", "--fast"}, expected: refusedWithoutAReport(),
	})
	add(commandCase{
		name: "RefusesHelpForACommandNotHeld", description: "--help for a command the project doesn't hold is refused like the command itself, and its report says so, exit 2.",
		project: singleTestsProject, arguments: []string{"measure", "--help"}, expected: refusedBeforeAnyStep("Measure"),
	})
	return cases
}
