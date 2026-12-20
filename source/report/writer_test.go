package report

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

const exampleCommit = "0123456789abcdef0123456789abcdef01234567"

// form is one of a report's two destinations, so each test can hold both to the same rule.
type form struct {
	name      string
	newWriter func(io.Writer) *Writer
	read      func(io.Reader, ReadOptions) (Result, error)
}

var forms = []form{
	{name: "Log", newWriter: NewLogWriter, read: ReadLog},
	{name: "File", newWriter: NewFileWriter, read: ReadFile},
}

// writeReport writes objects through a writer of the form and closes it, failing on any refusal.
func writeReport(t *testing.T, reportForm form, objects []Object) []byte {
	t.Helper()
	var output bytes.Buffer
	writer := reportForm.newWriter(&output)
	for index, object := range objects {
		if failure := writer.Write(object); failure != nil {
			t.Fatalf("writing object %d (%s): %v", index+1, object.Type(), failure)
		}
	}
	if failure := writer.Close(); failure != nil {
		t.Fatalf("closing: %v", failure)
	}
	return output.Bytes()
}

func readReport(t *testing.T, reportForm form, output []byte, exit int) Result {
	t.Helper()
	result, failure := reportForm.read(bytes.NewReader(output), ReadOptions{Exit: new(exit)})
	if failure != nil {
		t.Fatalf("reading: %v", failure)
	}
	if result.Answer != AnswerRead {
		t.Fatalf("the report written was refused: %v", result.Refusal)
	}
	return result
}

func typedObjects(result Result) []Object {
	objects := make([]Object, 0, len(result.Objects))
	for _, read := range result.Objects {
		objects = append(objects, read.Object)
	}
	return objects
}

func greenVerifyReport() []Object {
	return []Object{
		Begin{Command: CommandVerify, Project: "example", Commit: new(exampleCommit), RunReason: new(RunReasonIntegrate)},
		Machine{
			Model:                  new("Mac16,9"),
			Chip:                   new("Apple M4 Max"),
			Cores:                  new(uint64(16)),
			MemoryBytes:            new(uint64(68719476736)),
			OperatingSystem:        new("macOS"),
			OperatingSystemVersion: new("27.2"),
			Load:                   new(2.4),
			Toolchains:             map[string]string{"go": "1.27.4", "node": "26.1.0"},
		},
		StepStarted{Name: "Build", Phase: PhaseBuild},
		UnitEnded{
			Step: "Build", Name: "reader", Outcome: StepPassed, Seconds: 1.5,
			Why:     new("its sources changed"),
			Shard:   &Shard{Index: 2, Of: 3},
			Slowest: &Slowest{Name: "parse", Seconds: 0.25},
		},
		StepEnded{Name: "Build", Phase: PhaseBuild, Outcome: StepPassed, Seconds: 41.2},
		StepEnded{Name: "Lint", Phase: PhaseCheck, Outcome: StepReplayed, Seconds: 0.01, ReplayedFrom: &ReplayedFrom{
			Commit: strings.Repeat("cd", 20), RunReason: RunReasonIntegrated, RecordedAtInMilliseconds: 1797307112341,
		}},
		StepStarted{Name: "Tests", Phase: PhaseTest},
		Count{Name: "tests", Value: 1204, Step: new("Tests")},
		Count{Name: CountTestsReplayed, Value: 96, Step: new("Tests")},
		Finding{Step: "Tests", File: new("source/reader.go"), Line: new(uint64(12)), Column: new(uint64(3)), Rule: "Unused", Message: "a value is never read"},
		Event{Name: "BlockBuilt", Fields: []EventField{
			{Name: "block", Value: EventString("stage3")},
			{Name: "units", Value: EventNumber(120)},
			{Name: "vouched", Value: EventBoolean(true)},
		}},
		StepEnded{Name: "Tests", Phase: PhaseTest, Outcome: StepPassed, Seconds: 778.3, Parts: []Part{
			{Name: "plain", Seconds: 512},
			{Name: "race", Seconds: 266.3, Beside: true},
		}},
		StepStarted{Name: "Speed", Phase: PhaseMeasure},
		Metric{Name: "build", Value: new(41.2), Unit: "s", Better: BetterLower, Measured: MeasurementMeasured},
		Metric{Name: "tests", Unit: "s", Better: BetterLower, Measured: MeasurementUnchanged},
		StepEnded{Name: "Speed", Phase: PhaseMeasure, Outcome: StepPassed, Seconds: 60},
		Baseline{Value: json.RawMessage(`{"build":41.2,"names":["a","b"]}`)},
		Integration{Tree: strings.Repeat("ab", 20), Message: "Stamp the version"},
		End{Outcome: OutcomePassed, Seconds: 830.1},
	}
}

func redReleaseReport() []Object {
	return []Object{
		Begin{Command: CommandRelease, Project: "example"},
		StepStarted{Name: "Build", Phase: PhaseBuild},
		StepEnded{Name: "Build", Phase: PhaseBuild, Outcome: StepPassed, Seconds: 12},
		StepStarted{Name: "Package", Phase: PhasePackage},
		Artifact{Step: "Package", Name: "example.tar.gz", Bytes: 1048576, Sha256: strings.Repeat("0f", 32)},
		Failure{
			Step: "Package", Where: new("archive"), Test: new("TestArchive"), File: new("package/archive.go"), Line: new(uint64(40)),
			Message: "the archive is missing its manifest",
			Lines:   []string{"archive: writing", "archive: no manifest"},
			Rerun:   new("go test ./package -run TestArchive"),
		},
		StepEnded{Name: "Package", Phase: PhasePackage, Outcome: StepFailed, Seconds: 3},
		StepEnded{Name: "Publish", Phase: PhasePublish, Outcome: StepSkipped, Seconds: 0},
		End{Outcome: OutcomeFailed, Seconds: 15.5},
	}
}

func describeReport() []Object {
	return []Object{
		Begin{Command: CommandDescribe, Project: "example", Commit: new(exampleCommit)},
		Declaration{
			Commands: []DeclaredCommand{
				{Command: CommandVerify, Steps: []DeclaredStep{
					{Name: "Build", Phase: PhaseBuild, Description: new("compile every package")},
					{Name: "Tests", Phase: PhaseTest},
				}},
				{Command: CommandTest, Steps: []DeclaredStep{
					{Name: "Tests", Phase: PhaseTest},
					{Name: "WebBrowser", Phase: PhaseTest, Description: new("runs the web browser tests"), Gates: true},
				}},
				{Command: CommandMeasure, Steps: []DeclaredStep{{Name: "Speed", Phase: PhaseMeasure}}},
			},
			Generators: []DeclaredGenerator{
				{Name: "graphql schema", Description: "the GraphQL schema each worker serves"},
				{Name: "orm schema", Description: "each database's schema, as its entities make it"},
			},
			Toolchains: map[string]string{"go": "1.27.4"},
			Inputs:     []string{"STEWARD_RUN_REASON", "STEWARD_CACHE_DIRECTORY", "EXAMPLE_ROOT"},
			Metrics:    []DeclaredMetric{{Name: "build", Unit: "s", Better: BetterLower}},
			Events: []DeclaredEvent{{Name: "BlockBuilt", Fields: []DeclaredField{
				{Name: "block", Type: FieldString},
				{Name: "units", Type: FieldNumber},
				{Name: "vouched", Type: FieldBoolean},
			}}},
			Install: &Install{
				Paths:   []string{"pnpm-lock.yaml"},
				Modules: []InstallModule{{System: ModuleSystemNpm, Name: "typescript", Version: "5.7.2"}},
				Command: []string{"pnpm", "install", "--offline", "--frozen-lockfile"},
			},
			Caches:  []string{".cache", "node_modules/.cache"},
			Secrets: []string{"**/*.pem", ".env", "secrets/**"},
		},
		End{Outcome: OutcomePassed, Seconds: 0.2},
	}
}

// redTestReport is a test run of one tier that failed, its unit after the failed one Skipped with a reason, and the
// tier not asked Skipped saying so.
func redTestReport() []Object {
	return []Object{
		Begin{Command: CommandTest, Project: "example", Commit: new(exampleCommit), Steps: []string{"WebBrowser"}},
		StepStarted{Name: "WebBrowser", Phase: PhaseTest},
		UnitEnded{Step: "WebBrowser", Name: "./menus", Outcome: StepFailed, Seconds: 4.1},
		UnitEnded{Step: "WebBrowser", Name: "./dialogs", Outcome: StepSkipped, Reason: new("not run: the run stopped at its first failure")},
		Failure{Step: "WebBrowser", Where: new("./menus"), Message: "the menu item Copy isn't visible"},
		StepEnded{Name: "WebBrowser", Phase: PhaseTest, Outcome: StepFailed, Seconds: 4.3},
		StepEnded{Name: "Deployed", Phase: PhaseTest, Outcome: StepSkipped, Reason: new("not asked")},
		End{Outcome: OutcomeFailed, Seconds: 4.5},
	}
}

// replayOnlyVerifyReport is a verify --replay-only that found a kept verdict for every step asked.
func replayOnlyVerifyReport() []Object {
	return []Object{
		Begin{Command: CommandVerify, Project: "example", Commit: new(exampleCommit), Steps: []string{"Lint"}, RunReason: new(RunReasonLocal), ReplayOnly: true},
		StepEnded{Name: "Lint", Phase: PhaseCheck, Outcome: StepReplayed, Seconds: 0.1},
		End{Outcome: OutcomePassed, Seconds: 0.2},
	}
}

// linesPastTheirMostReport is a verify whose every step passed and which printed more lines than its project allows,
// so it ends Failed with a reason and no Failure.
func linesPastTheirMostReport() []Object {
	return []Object{
		Begin{Command: CommandVerify, Project: "example", Commit: new(exampleCommit)},
		StepStarted{Name: "Tests", Phase: PhaseTest},
		StepEnded{Name: "Tests", Phase: PhaseTest, Outcome: StepPassed, Seconds: 3},
		Count{Name: "LinesPrinted", Value: 241},
		End{Outcome: OutcomeFailed, Seconds: 3.2, Reason: new("the run printed 241 lines, past its linesMost of 200")},
	}
}

// explainReport is explain's own report: Begin and End, with nothing between.
func explainReport() []Object {
	return []Object{
		Begin{Command: CommandExplain, Project: "example", Commit: new(exampleCommit)},
		End{Outcome: OutcomePassed, Seconds: 0.2},
	}
}

// TestRoundTrip holds the writer to its promise: what it writes reads back as Read, with the same
// objects, on a log and in a file.
func TestRoundTrip(t *testing.T) {
	t.Parallel()
	reports := []struct {
		name    string
		objects []Object
		exit    int
		outcome Outcome
		notes   []Note
	}{
		{name: "GreenVerify", objects: greenVerifyReport(), exit: 0, outcome: OutcomePassed, notes: []Note{}},
		{name: "RedRelease", objects: redReleaseReport(), exit: 1, outcome: OutcomeFailed, notes: []Note{}},
		{name: "Describe", objects: describeReport(), exit: 0, outcome: OutcomePassed, notes: []Note{}},
		{name: "Explain", objects: explainReport(), exit: 0, outcome: OutcomePassed, notes: []Note{}},
		{name: "RedTest", objects: redTestReport(), exit: 1, outcome: OutcomeFailed, notes: []Note{}},
		{name: "ReplayOnlyVerify", objects: replayOnlyVerifyReport(), exit: 0, outcome: OutcomePassed, notes: []Note{}},
		{name: "LinesPastTheirMost", objects: linesPastTheirMostReport(), exit: 1, outcome: OutcomeFailed, notes: []Note{}},
	}
	for _, report := range reports {
		for _, reportForm := range forms {
			t.Run(report.name+reportForm.name, func(t *testing.T) {
				t.Parallel()
				result := readReport(t, reportForm, writeReport(t, reportForm, report.objects), report.exit)
				if !reflect.DeepEqual(typedObjects(result), report.objects) {
					t.Errorf("objects differ\n got: %#v\nwant: %#v", typedObjects(result), report.objects)
				}
				if result.Outcome != report.outcome || !reflect.DeepEqual(result.Notes, report.notes) {
					t.Errorf("outcome %s with notes %v, want %s with %v", result.Outcome, result.Notes, report.outcome, report.notes)
				}
			})
		}
	}
}

// TestWriterNamesARunByItsRunReason holds Begin to this standard's name: each run reason is written as runReason,
// never as the earlier standard's event it maps to, which the reader still takes from a report an older writer wrote.
func TestWriterNamesARunByItsRunReason(t *testing.T) {
	t.Parallel()
	for _, mapping := range runReasonsByEvent {
		t.Run(string(mapping.runReason), func(t *testing.T) {
			t.Parallel()
			encoded, failed := encodeObject(Begin{Command: CommandVerify, Project: "example", RunReason: new(mapping.runReason)}, nil)
			if failed != nil {
				t.Fatal(failed.reason)
			}
			want := `{"type":"Begin","format":"StewardReport","version":1,"command":"Verify","project":"example",` +
				`"runReason":"` + string(mapping.runReason) + `"}`
			if string(encoded) != want {
				t.Errorf("wrote %s, want %s", encoded, want)
			}
		})
	}
}

// TestWriterTakesPointersToObjects lets a steward hand the writer a pointer, as it may keep one to fill in.
func TestWriterTakesPointersToObjects(t *testing.T) {
	t.Parallel()
	for _, reportForm := range forms {
		output := writeReport(t, reportForm, []Object{&Begin{Command: CommandVerify, Project: "example"}, &End{Outcome: OutcomePassed, Seconds: 1}})
		result := readReport(t, reportForm, output, 0)
		want := []Object{Begin{Command: CommandVerify, Project: "example"}, End{Outcome: OutcomePassed, Seconds: 1}}
		if !reflect.DeepEqual(typedObjects(result), want) {
			t.Errorf("%s: objects %#v", reportForm.name, typedObjects(result))
		}
	}
}

// TestWriterWritesEachObjectAsItIsGiven checks that an object is on the log before the next is given, so
// a runner can tell people about it while the steward still runs.
func TestWriterWritesEachObjectAsItIsGiven(t *testing.T) {
	t.Parallel()
	var output bytes.Buffer
	writer := NewLogWriter(&output)
	if failure := writer.Write(Begin{Command: CommandVerify, Project: "example"}); failure != nil {
		t.Fatal(failure)
	}
	if !strings.HasPrefix(output.String(), "steward-report: 1 1/1 ") || strings.Contains(output.String(), endLinePrefix) {
		t.Fatalf("after one object the log holds %q", output.String())
	}
	if failure := writer.Write(StepStarted{Name: "Tests", Phase: PhaseTest}); failure != nil {
		t.Fatal(failure)
	}
	if lines := strings.Count(output.String(), "\n"); lines != 2 {
		t.Fatalf("after two objects the log holds %d lines", lines)
	}
}

// TestReaderHandsObjectsEarly streams a report through a pipe and checks the reader hands each object to
// the caller before the steward has written the rest, and then reads the whole report.
func TestReaderHandsObjectsEarly(t *testing.T) {
	t.Parallel()
	pipeReader, pipeWriter := io.Pipe()
	handed := make(chan ReadObject, 16)
	type answer struct {
		result  Result
		failure error
	}
	answers := make(chan answer, 1)
	go func() {
		result, failure := ReadLog(pipeReader, ReadOptions{Exit: new(1), OnObject: func(read ReadObject) { handed <- read }})
		answers <- answer{result: result, failure: failure}
	}()

	writer := NewLogWriter(pipeWriter)
	failure := Failure{Step: "Tests", Message: "a test failed"}
	for _, object := range []Object{Begin{Command: CommandVerify, Project: "example"}, StepStarted{Name: "Tests", Phase: PhaseTest}, failure} {
		if writeFailure := writer.Write(object); writeFailure != nil {
			t.Fatal(writeFailure)
		}
	}
	// The Failure reaches the caller while the steward is still running: nothing after it is written yet.
	for want := 1; want <= 3; want++ {
		if read := <-handed; read.Number != want {
			t.Fatalf("handed object %d, want %d", read.Number, want)
		}
	}
	for _, object := range []Object{StepEnded{Name: "Tests", Phase: PhaseTest, Outcome: StepFailed, Seconds: 2}, End{Outcome: OutcomeFailed, Seconds: 3}} {
		if writeFailure := writer.Write(object); writeFailure != nil {
			t.Fatal(writeFailure)
		}
	}
	if closeFailure := writer.Close(); closeFailure != nil {
		t.Fatal(closeFailure)
	}
	pipeWriter.Close()
	got := <-answers
	if got.failure != nil || got.result.Answer != AnswerRead || got.result.Outcome != OutcomeFailed || len(got.result.Objects) != 5 {
		t.Fatalf("answer %+v, failure %v", got.result, got.failure)
	}
}

// TestWriterShortensTextAtItsBounds checks each bound: a text at its bound is kept whole, and a longer one
// is cut to it, counted in code points, ending with how long it was.
func TestWriterShortensTextAtItsBounds(t *testing.T) {
	t.Parallel()
	manyLines := make([]string, 45)
	for index := range manyLines {
		manyLines[index] = strings.Repeat("l", 10) + string(rune('a'+index%26))
	}
	manyLines[44] = strings.Repeat("ü", 500)
	objects := []Object{
		Begin{Command: CommandVerify, Project: strings.Repeat("p", 401)},
		StepStarted{Name: "Tests", Phase: PhaseTest},
		UnitEnded{Step: "Tests", Name: "unit", Outcome: StepPassed, Seconds: 1, Why: new(strings.Repeat("w", 201))},
		Finding{Step: "Tests", File: new("a.go"), Rule: "Rule", Message: strings.Repeat("é", 4000)},
		Failure{Step: "Tests", Message: strings.Repeat("é", 5000), Lines: manyLines},
		Event{Name: "Said", Fields: []EventField{{Name: "text", Value: EventString(strings.Repeat("😀", 401))}}},
		StepEnded{Name: "Tests", Phase: PhaseTest, Outcome: StepFailed, Seconds: 1},
		End{Outcome: OutcomeFailed, Seconds: 2},
	}
	for _, reportForm := range forms {
		t.Run(reportForm.name, func(t *testing.T) {
			t.Parallel()
			read := typedObjects(readReport(t, reportForm, writeReport(t, reportForm, objects), 1))
			expectCut(t, "project", read[0].(Begin).Project, 400, 401)
			expectCut(t, "why", *read[2].(UnitEnded).Why, 200, 201)
			if message := read[3].(Finding).Message; message != strings.Repeat("é", 4000) {
				t.Errorf("a message at its bound was changed, now %d characters", utf8.RuneCountInString(message))
			}
			failure := read[4].(Failure)
			expectCut(t, "message", failure.Message, 4000, 5000)
			if len(failure.Lines) != 30 {
				t.Fatalf("%d lines kept, want 30", len(failure.Lines))
			}
			if failure.Lines[0] != "[the first 16 lines cut, from 45]" || failure.Lines[1] != manyLines[16] {
				t.Errorf("lines start %q, %q", failure.Lines[0], failure.Lines[1])
			}
			expectCut(t, "last line", failure.Lines[29], 400, 500)
			expectCut(t, "event text", string(read[5].(Event).Fields[0].Value.(EventString)), 400, 401)
		})
	}
}

// TestWriterTakesOutTheRoot writes every free text with the roots it was handed taken out, a path under a
// root relative to it and the root alone as `.`, before the text is cut to its bound, and leaves a field held
// to a grammar as it was given.
func TestWriterTakesOutTheRoot(t *testing.T) {
	t.Parallel()
	const root = "/work/project"
	const resolved = "/private/work/project"
	lines := make([]string, 40)
	for index := range lines {
		lines[index] = root + "/reader/frames.go:" + strconv.Itoa(index+1) + ": misread"
	}
	// A line whose root would straddle the 400th character is taken out first, so the cut never halves it.
	lines[39] = strings.Repeat("x", 380) + " " + root + "/reader/frames.go"
	objects := []Object{
		Begin{Command: CommandVerify, Project: "example"},
		StepStarted{Name: "Tests", Phase: PhaseTest},
		UnitEnded{Step: "Tests", Name: root + "/reader", Outcome: StepPassed, Seconds: 1, Why: new("its files under " + resolved + "/reader changed")},
		Finding{Step: "Tests", File: new("reader/frames.go"), Rule: "Vet", Message: "see " + root + "/reader/frames.go, and " + root + "."},
		Failure{Step: "Tests", Where: new(root), File: new("reader/frames.go"), Message: "in " + root + "-old and /elsewhere" + root + ", not ours", Lines: lines, Rerun: new("cd " + root + " && go test ./reader")},
		Event{Name: "Said", Fields: []EventField{{Name: "text", Value: EventString(resolved + "/out.txt")}}},
		StepEnded{Name: "Tests", Phase: PhaseTest, Outcome: StepFailed, Seconds: 1},
		End{Outcome: OutcomeFailed, Seconds: 2},
	}
	for _, reportForm := range forms {
		t.Run(reportForm.name, func(t *testing.T) {
			t.Parallel()
			var output bytes.Buffer
			writer := reportForm.newWriter(&output)
			writer.SetRoots(root, resolved)
			for index, object := range objects {
				if failure := writer.Write(object); failure != nil {
					t.Fatalf("writing object %d: %v", index+1, failure)
				}
			}
			if failure := writer.Close(); failure != nil {
				t.Fatal(failure)
			}
			read := typedObjects(readReport(t, reportForm, output.Bytes(), 1))
			unit := read[2].(UnitEnded)
			finding := read[3].(Finding)
			failure := read[4].(Failure)
			checks := []struct{ name, got, want string }{
				{name: "unit name", got: unit.Name, want: "reader"},
				{name: "why", got: *unit.Why, want: "its files under reader changed"},
				{name: "finding file", got: *finding.File, want: "reader/frames.go"},
				{name: "finding message", got: finding.Message, want: "see reader/frames.go, and .."},
				{name: "where", got: *failure.Where, want: "."},
				{name: "message", got: failure.Message, want: "in " + root + "-old and /elsewhere" + root + ", not ours"},
				{name: "line 30", got: failure.Lines[28], want: "reader/frames.go:39: misread"},
				{name: "last line", got: failure.Lines[29], want: strings.Repeat("x", 380) + " reader/frames.go"},
				{name: "rerun", got: *failure.Rerun, want: "cd . && go test ./reader"},
				{name: "event text", got: string(read[5].(Event).Fields[0].Value.(EventString)), want: "out.txt"},
			}
			for _, check := range checks {
				if check.got != check.want {
					t.Errorf("%s is %q, want %q", check.name, check.got, check.want)
				}
			}
			// A file's text is the objects themselves, so no path under the root may be left anywhere in it.
			if reportForm.name == "File" && strings.Contains(output.String(), root+"/") {
				t.Errorf("the report still holds a path under the root:\n%s", output.String())
			}
		})
	}
}

// TestRelativeToRoots takes a root out only where it stands as a whole path.
func TestRelativeToRoots(t *testing.T) {
	t.Parallel()
	cases := []struct{ text, root, want string }{
		{text: "/work/project/a/b.go:3: x", root: "/work/project", want: "a/b.go:3: x"},
		{text: "cd /work/project", root: "/work/project", want: "cd ."},
		{text: "cd /work/project/", root: "/work/project/", want: "cd "},
		{text: "\"/work/project\" is the root", root: "/work/project", want: "\".\" is the root"},
		{text: "/work/project.old/a and /work/project-old/a", root: "/work/project", want: "/work/project.old/a and /work/project-old/a"},
		{text: "/mirror/work/project/a", root: "/work/project", want: "/mirror/work/project/a"},
		{text: "no root here", root: "/work/project", want: "no root here"},
		{text: "/a/b", root: "/", want: "/a/b"},
		{text: "/a/b", root: "", want: "/a/b"},
		{text: `C:\work\project\a.go`, root: `C:\work\project`, want: "a.go"},
	}
	for _, given := range cases {
		if got := RelativeToRoots(given.text, given.root); got != given.want {
			t.Errorf("RelativeToRoots(%q, %q) is %q, want %q", given.text, given.root, got, given.want)
		}
	}
}

func expectCut(t *testing.T, name string, text string, bound int, from int) {
	t.Helper()
	if length := utf8.RuneCountInString(text); length != bound {
		t.Errorf("%s is %d characters, want %d", name, length, bound)
	}
	if want := " [cut from " + strconv.Itoa(from) + " characters]"; !strings.HasSuffix(text, want) {
		t.Errorf("%s ends %q, want it to end %q", name, text[max(0, len(text)-40):], want)
	}
}

// TestWriterCutsALargeObjectIntoFrames writes an object too long for one frame line and checks it travels
// as several, each within the line bound, and reads back whole.
// TestOneLine puts one space in place of each run of control characters, format characters and line or paragraph
// separators, and drops a run at either end, so a step's reason always reads as one line.
func TestOneLine(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"this run's stage is build":                   "this run's stage is build",
		"\nthis run's stage\r\n\tis\u200bbuild\u202e": "this run's stage is build",
		"stage\u2028is\u2029build":                    "stage is build",
		"  spaces stay\x00":                           "  spaces stay",
		"\n\t\r":                                      "",
		"":                                            "",
		"\ufeffwith a byte order mark and an \u00e9 accent": "with a byte order mark and an \u00e9 accent",
	}
	for given, want := range cases {
		if got := OneLine(given); got != want {
			t.Errorf("OneLine(%q) = %q, want %q", given, got, want)
		}
		if got := OneLine(given); !isLine(got) {
			t.Errorf("OneLine(%q) = %q, which isn't one line", given, got)
		}
	}
}

// TestWriterWritesAReasonAsOneLine has the writer make a skipped step's reason one line, take the root out of it,
// and shorten it to its bound, so the report it writes reads back.
func TestWriterWritesAReasonAsOneLine(t *testing.T) {
	t.Parallel()
	for _, reportForm := range forms {
		t.Run(reportForm.name, func(t *testing.T) {
			t.Parallel()
			var output bytes.Buffer
			writer := reportForm.newWriter(&output)
			writer.SetRoots("/work/example")
			for _, object := range []Object{
				Begin{Command: CommandVerify, Project: "example"},
				StepStarted{Name: "Assemble", Phase: PhasePackage},
				StepEnded{Name: "Assemble", Phase: PhasePackage, Outcome: StepSkipped, Reason: new("stage\nbuild, see /work/example/stage.txt")},
				StepEnded{Name: "Upload", Phase: PhasePublish, Outcome: StepSkipped, Reason: new(strings.Repeat("r", 500))},
				End{Outcome: OutcomePassed},
			} {
				if failure := writer.Write(object); failure != nil {
					t.Fatalf("writing %s: %v", object.Type(), failure)
				}
			}
			if failure := writer.Close(); failure != nil {
				t.Fatal(failure)
			}
			read, failure := reportForm.read(&output, ReadOptions{})
			if failure != nil || read.Answer != AnswerRead {
				t.Fatalf("the report doesn't read: %v %v", failure, read.Refusal)
			}
			assembled := read.Objects[2].Object.(StepEnded)
			if assembled.Reason == nil || *assembled.Reason != "stage build, see stage.txt" {
				t.Errorf("Assemble's reason is %v, want one line with the root taken out", assembled.Reason)
			}
			uploaded := read.Objects[3].Object.(StepEnded)
			if uploaded.Reason == nil || utf8.RuneCountInString(*uploaded.Reason) != TextBound || !strings.HasSuffix(*uploaded.Reason, "[cut from 500 characters]") {
				t.Errorf("Upload's reason is %v, want it cut to %d characters, saying so", uploaded.Reason, TextBound)
			}
		})
	}
}

func TestWriterCutsALargeObjectIntoFrames(t *testing.T) {
	t.Parallel()
	lines := make([]string, 30)
	for index := range lines {
		lines[index] = strings.Repeat("😀", 400)
	}
	failure := Failure{Step: "Tests", Message: strings.Repeat("😀", 4000), Lines: lines}
	objects := []Object{
		Begin{Command: CommandVerify, Project: "example"},
		StepStarted{Name: "Tests", Phase: PhaseTest},
		failure,
		StepEnded{Name: "Tests", Phase: PhaseTest, Outcome: StepFailed, Seconds: 1},
		End{Outcome: OutcomeFailed, Seconds: 2},
	}
	output := writeReport(t, forms[0], objects)
	pieces := 0
	scanner := bufio.NewScanner(bytes.NewReader(output))
	scanner.Buffer(nil, 1<<20)
	for scanner.Scan() {
		line := scanner.Text()
		if len(line) > frameLineBound {
			t.Errorf("a frame line of %d bytes", len(line))
		}
		if strings.HasPrefix(line, "steward-report: 3 ") {
			pieces++
		}
	}
	if pieces < 5 {
		t.Fatalf("the failure traveled in %d pieces, want several", pieces)
	}
	read := typedObjects(readReport(t, forms[0], output, 1))
	if !reflect.DeepEqual(read[2], failure) {
		t.Errorf("the failure read back differs")
	}
}

// TestWriterRefusesAnObjectPastItsPieces checks an object needing more than 64 pieces is refused on a log,
// where a reader couldn't hold it, and written in a file, where nothing bounds a line.
func TestWriterRefusesAnObjectPastItsPieces(t *testing.T) {
	t.Parallel()
	inputs := make([]string, 2400)
	for index := range inputs {
		inputs[index] = strings.Repeat("i", 400)
	}
	objects := []Object{
		Begin{Command: CommandDescribe, Project: "example"},
		Declaration{Inputs: inputs},
	}
	var output bytes.Buffer
	writer := NewLogWriter(&output)
	if failure := writer.Write(objects[0]); failure != nil {
		t.Fatal(failure)
	}
	var refusal *Refusal
	if failure := writer.Write(objects[1]); !errors.As(failure, &refusal) || refusal.Reason != ReasonObjectTooLarge || refusal.Object != 2 {
		t.Fatalf("writing an object past its pieces answered %v", failure)
	}
	read := typedObjects(readReport(t, forms[1], writeReport(t, forms[1], objects), 0))
	if len(read[1].(Declaration).Inputs) != 2400 {
		t.Errorf("the file's declaration lost inputs")
	}
}

// TestWriterRefusesWhatAReaderWould checks the writer refuses, with the reader's own reason and field,
// what a reader would refuse, and that the report goes on unharmed after.
// TestWriterWritesAScopeAsOneLine holds a step's scope to what its reason is held to: one line, the root taken out, and
// past its bound cut to it and saying so, never refused, so a step's end is never lost for the words that say what it
// judged.
func TestWriterWritesAScopeAsOneLine(t *testing.T) {
	t.Parallel()
	for _, reportForm := range forms {
		t.Run(reportForm.name, func(t *testing.T) {
			t.Parallel()
			var output bytes.Buffer
			writer := reportForm.newWriter(&output)
			writer.SetRoots("/work/example")
			for _, object := range []Object{
				Begin{Command: CommandVerify, Project: "example", RunReason: new(RunReasonLocal)},
				StepStarted{Name: "Vet", Phase: PhaseCheck},
				StepEnded{Name: "Vet", Phase: PhaseCheck, Outcome: StepPassed, Scope: new("3 of 9 packages:\nthe 1 changed under /work/example/wire")},
				StepStarted{Name: "Tests", Phase: PhaseTest},
				StepEnded{Name: "Tests", Phase: PhaseTest, Outcome: StepFailed, Scope: new(strings.Repeat("s", 500))},
				End{Outcome: OutcomeFailed},
			} {
				if failure := writer.Write(object); failure != nil {
					t.Fatalf("writing %s: %v", object.Type(), failure)
				}
			}
			if failure := writer.Close(); failure != nil {
				t.Fatal(failure)
			}
			read, failure := reportForm.read(&output, ReadOptions{})
			if failure != nil || read.Answer != AnswerRead {
				t.Fatalf("the report doesn't read: %v %v", failure, read.Refusal)
			}
			vetted := read.Objects[2].Object.(StepEnded)
			if vetted.Scope == nil || *vetted.Scope != "3 of 9 packages: the 1 changed under wire" {
				t.Errorf("Vet's scope is %v, want one line with the root taken out", vetted.Scope)
			}
			tested := read.Objects[4].Object.(StepEnded)
			if tested.Scope == nil || utf8.RuneCountInString(*tested.Scope) != TextBound || !strings.HasSuffix(*tested.Scope, "[cut from 500 characters]") {
				t.Errorf("Tests' scope is %v, want it cut to %d characters, saying so", tested.Scope, TextBound)
			}
		})
	}
}

func TestWriterRefusesWhatAReaderWould(t *testing.T) {
	t.Parallel()
	begin := Begin{Command: CommandVerify, Project: "example"}
	started := StepStarted{Name: "Tests", Phase: PhaseTest}
	cases := []struct {
		name   string
		before []Object
		object Object
		reason Reason
		field  string
	}{
		{name: "FirstNotBegin", object: started, reason: ReasonFirstNotBegin},
		{name: "SecondBegin", before: []Object{begin}, object: begin, reason: ReasonFirstNotBegin},
		{name: "PhaseNotInTheSet", before: []Object{begin}, object: StepStarted{Name: "Tests", Phase: "Tests"}, reason: ReasonValueNotInSet, field: "phase"},
		{name: "CommitNotWhole", object: Begin{Command: CommandVerify, Project: "example", Commit: new("0123ABC")}, reason: ReasonValueNotInSet, field: "commit"},
		{name: "PathOutsideTheProject", before: []Object{begin, started}, object: Finding{Step: "Tests", File: new("../secret"), Rule: "R", Message: "m"}, reason: ReasonValueNotInSet, field: "file"},
		{name: "PathOnTheMachine", before: []Object{begin, started}, object: Finding{Step: "Tests", File: new("/home/a.go"), Rule: "R", Message: "m"}, reason: ReasonValueNotInSet, field: "file"},
		{name: "ArtifactNamedByAPath", before: []Object{begin, started}, object: Artifact{Step: "Tests", Name: "a/b", Sha256: strings.Repeat("0", 64)}, reason: ReasonValueNotInSet, field: "name"},
		{name: "ArtifactNamedWithALeadingDot", before: []Object{begin, started},
			object: Artifact{Step: "Tests", Name: ".example.tar.gz", Sha256: strings.Repeat("0", 64)},
			reason: ReasonValueNotInSet, field: "name"},
		{name: "NegativeSeconds", before: []Object{begin, started}, object: StepEnded{Name: "Tests", Phase: PhaseTest, Outcome: StepPassed, Seconds: -1}, reason: ReasonValueNotInSet, field: "seconds"},
		{name: "SecondsNotFinite", before: []Object{begin, started}, object: StepEnded{Name: "Tests", Phase: PhaseTest, Outcome: StepPassed, Seconds: math.Inf(1)}, reason: ReasonValueNotInSet, field: "seconds"},
		{name: "PartNotANumber", before: []Object{begin, started}, object: StepEnded{Name: "Tests", Phase: PhaseTest, Outcome: StepPassed, Seconds: 1, Parts: []Part{{Name: "a", Seconds: math.NaN()}}}, reason: ReasonValueNotInSet, field: "parts.0.seconds"},
		{name: "ReasonOnAStepThatPassed", before: []Object{begin, started}, object: StepEnded{Name: "Tests", Phase: PhaseTest, Outcome: StepPassed, Seconds: 1, Reason: new("skipped")}, reason: ReasonFieldUnknown, field: "reason"},
		{name: "ScopeInAnIntegrate",
			before: []Object{Begin{Command: CommandVerify, Project: "example", RunReason: new(RunReasonIntegrate)}, started},
			object: StepEnded{Name: "Tests", Phase: PhaseTest, Outcome: StepPassed, Seconds: 1, Scope: new("3 of 9 packages")},
			reason: ReasonFieldUnknown, field: "scope"},
		{name: "ScopeInAWarm",
			before: []Object{Begin{Command: CommandVerify, Project: "example", RunReason: new(RunReasonWarm)}, started},
			object: StepEnded{Name: "Tests", Phase: PhaseTest, Outcome: StepPassed, Seconds: 1, Scope: new("3 of 9 packages")},
			reason: ReasonFieldUnknown, field: "scope"},
		{name: "ScopeOnASkippedStep",
			before: []Object{Begin{Command: CommandVerify, Project: "example", RunReason: new(RunReasonPreview)}},
			object: StepEnded{Name: "Tests", Phase: PhaseTest, Outcome: StepSkipped, Scope: new("3 of 9 packages")},
			reason: ReasonFieldUnknown, field: "scope"},
		{name: "MeasuredWithoutAValue", before: []Object{begin}, object: Metric{Name: "m", Unit: "s", Better: BetterLower, Measured: MeasurementMeasured}, reason: ReasonFieldMissing, field: "value"},
		{name: "UnchangedWithAValue", before: []Object{begin}, object: Metric{Name: "m", Value: new(1.0), Unit: "s", Better: BetterLower, Measured: MeasurementUnchanged}, reason: ReasonFieldUnknown, field: "value"},
		{name: "CountPastWhatAFloatHolds", before: []Object{begin}, object: Count{Name: "c", Value: maximumCount + 1}, reason: ReasonValueNotInSet, field: "value"},
		{name: "ShardPastItsCount", before: []Object{begin, started}, object: UnitEnded{Step: "Tests", Name: "u", Outcome: StepPassed, Shard: &Shard{Index: 4, Of: 3}}, reason: ReasonValueNotInSet, field: "shard.index"},
		{name: "EventNameNotPascalCase", before: []Object{begin}, object: Event{Name: "built"}, reason: ReasonValueNotInSet, field: "name"},
		{name: "EventFieldWithoutAValue", before: []Object{begin}, object: Event{Name: "Built", Fields: []EventField{{Name: "units"}}}, reason: ReasonFieldWrongType, field: "fields.units"},
		{name: "TooManyEventFields", before: []Object{begin}, object: Event{Name: "Built", Fields: manyEventFields(17)}, reason: ReasonFieldPastBound, field: "fields"},
		{name: "BaselineNotJson", before: []Object{begin}, object: Baseline{Value: json.RawMessage(`{"a":1} {"b":2}`)}, reason: ReasonNotJson},
		{name: "BaselinePastItsBound", before: []Object{begin}, object: Baseline{Value: json.RawMessage(`"` + strings.Repeat("b", baselineBound) + `"`)}, reason: ReasonFieldPastBound, field: "value"},
		{name: "StepUnknown", before: []Object{begin}, object: Count{Name: "c", Step: new("Nowhere")}, reason: ReasonStepUnknown, field: "step"},
		{name: "StepsThatOverlap", before: []Object{begin, started}, object: StepStarted{Name: "Build", Phase: PhaseBuild}, reason: ReasonStepOverlaps},
		{name: "IntegrationOutsideVerify", before: []Object{Begin{Command: CommandMeasure, Project: "example"}}, object: Integration{Tree: exampleCommit, Message: "m"}, reason: ReasonObjectMisplaced},
		{name: "IntegrationInAPreview", before: []Object{Begin{Command: CommandVerify, Project: "example", RunReason: new(RunReasonPreview)}}, object: Integration{Tree: exampleCommit, Message: "m"}, reason: ReasonObjectMisplaced},
		{name: "IntegrationInAReleaseCandidate",
			before: []Object{Begin{Command: CommandVerify, Project: "example", RunReason: new(RunReasonReleaseCandidate)}},
			object: Integration{Tree: exampleCommit, Message: "m"}, reason: ReasonObjectMisplaced},
		{name: "RunReasonOutsideItsSet", object: Begin{Command: CommandVerify, Project: "example", RunReason: new(RunReason("Merge"))}, reason: ReasonValueNotInSet, field: "runReason"},
		{name: "DeclarationOutsideDescribe", before: []Object{begin}, object: Declaration{}, reason: ReasonObjectMisplaced},
		{name: "ReasonOnAUnitThatPassed", before: []Object{begin, started},
			object: UnitEnded{Step: "Tests", Name: "u", Outcome: StepPassed, Reason: new("not run")},
			reason: ReasonFieldUnknown, field: "reason"},
		{name: "GatesOnAVerifyStep", before: []Object{Begin{Command: CommandDescribe, Project: "example"}},
			object: Declaration{Commands: []DeclaredCommand{{Command: CommandVerify, Steps: []DeclaredStep{{Name: "Tests", Phase: PhaseTest, Gates: true}}}}},
			reason: ReasonFieldUnknown, field: "commands.Verify.steps.0.gates"},
		{name: "ObjectAfterEnd", before: []Object{begin, End{Outcome: OutcomePassed, Seconds: 1}}, object: Count{Name: "c"}, reason: ReasonObjectMisplaced},
	}
	for _, refused := range cases {
		for _, reportForm := range forms {
			t.Run(refused.name+reportForm.name, func(t *testing.T) {
				t.Parallel()
				var output bytes.Buffer
				writer := reportForm.newWriter(&output)
				for _, object := range refused.before {
					if failure := writer.Write(object); failure != nil {
						t.Fatalf("writing %s: %v", object.Type(), failure)
					}
				}
				var refusal *Refusal
				failure := writer.Write(refused.object)
				if !errors.As(failure, &refusal) {
					t.Fatalf("answered %v, want a refusal", failure)
				}
				field := ""
				if refusal.Field != nil {
					field = *refusal.Field
				}
				if refusal.Reason != refused.reason || field != refused.field || refusal.Object != len(refused.before)+1 {
					t.Errorf("refused %s at object %d field %q, want %s at %d field %q", refusal.Reason, refusal.Object, field, refused.reason, len(refused.before)+1, refused.field)
				}
				// The refused object left no trace, so a report holding only what came before reads whole.
				if len(refused.before) == 0 {
					return
				}
				if closeFailure := writer.Close(); closeFailure != nil {
					t.Fatal(closeFailure)
				}
				result, readFailure := reportForm.read(&output, ReadOptions{})
				if readFailure != nil || result.Answer != AnswerRead || len(result.Objects) != len(refused.before) {
					t.Errorf("after the refusal the report answered %+v, %v", result, readFailure)
				}
			})
		}
	}
}

func manyEventFields(count int) []EventField {
	fields := make([]EventField, count)
	for index := range fields {
		fields[index] = EventField{Name: "field" + strconv.Itoa(index), Value: EventBoolean(true)}
	}
	return fields
}

// TestWriterClosing checks a report with no objects is refused, since it would read as none, and that a
// closed writer writes nothing more.
func TestWriterClosing(t *testing.T) {
	t.Parallel()
	for _, reportForm := range forms {
		var output bytes.Buffer
		writer := reportForm.newWriter(&output)
		var refusal *Refusal
		if failure := writer.Close(); !errors.As(failure, &refusal) || refusal.Reason != ReasonFirstNotBegin {
			t.Errorf("%s: closing an empty report answered %v", reportForm.name, failure)
		}
		if failure := writer.Write(Begin{Command: CommandVerify, Project: "example"}); failure != nil {
			t.Fatal(failure)
		}
		if failure := writer.Close(); failure != nil {
			t.Fatal(failure)
		}
		if failure := writer.Write(End{Outcome: OutcomePassed}); !errors.Is(failure, ErrWriterClosed) {
			t.Errorf("%s: writing after close answered %v", reportForm.name, failure)
		}
		// A report without End still reads, and says so.
		result, failure := reportForm.read(&output, ReadOptions{Exit: new(0)})
		if failure != nil || result.Answer != AnswerRead || result.Outcome != OutcomeFailed || len(result.Notes) != 1 || result.Notes[0].Kind != NoteEndMissing {
			t.Errorf("%s: a report without End answered %+v", reportForm.name, result)
		}
	}
}

// TestReaderPassesOverLongOrdinaryLines checks only frames are held to the line bound: a person's output
// of any length is passed over.
func TestReaderPassesOverLongOrdinaryLines(t *testing.T) {
	t.Parallel()
	report := writeReport(t, forms[0], []Object{Begin{Command: CommandVerify, Project: "example"}, End{Outcome: OutcomePassed, Seconds: 1}})
	log := append([]byte(strings.Repeat("x", 200000)+"\n"), report...)
	result := readReport(t, forms[0], log, 0)
	if len(result.Objects) != 2 {
		t.Errorf("read %d objects", len(result.Objects))
	}
	tooLong := append(append([]byte(nil), report...), []byte("steward-report: 3 1/1 "+strings.Repeat("A", frameLineBound)+"\n")...)
	refused, failure := ReadLog(bytes.NewReader(tooLong), ReadOptions{})
	if failure != nil || refused.Refusal == nil || refused.Refusal.Reason != ReasonLineTooLong || refused.Refusal.Line != 4 {
		t.Errorf("a frame past its bound answered %+v", refused.Refusal)
	}
}
