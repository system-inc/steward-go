package gotest

import (
	"bytes"
	"context"
	"embed"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// recordedGeneratorTests are what `go test -json` printed, with go 1.27.4, for a package example.com/fixture/parser
// whose TestGolden writes testdata/golden/case.golden under -update-golden and checks it otherwise, beside TestCases
// with one subtest a, TestSkips that skips, and TestTagged in a file behind a build constraint the run leaves out:
//
//   - pass.jsonl: TestGolden passed, as it does when it writes and when the tree is what it writes
//   - cached.jsonl: the same pass, replayed from go's test cache
//   - drift.jsonl: TestGolden failed on a golden file that differs, and go test exited 1
//   - misspelled.jsonl: -run '^TestGoldne$', which matches no test
//   - tagged.jsonl: -run '^TestTagged$', whose file the build left out
//   - subtest.jsonl: -run '^TestCases$/^b$', a subtest TestCases never runs
//   - subtestpass.jsonl: -run '^TestCases$/^a$', the subtest that runs and passes
//   - skips.jsonl: -run '^TestSkips$'
//   - undeclared.jsonl: -args -update-goldens, a flag the test doesn't declare, which the test binary refuses and go
//     test exits 1; the flag usage the binary printed after its first line is left out
//
//go:embed testdata/test_generator
var recordedGeneratorTests embed.FS

// goldenFile is the one golden file the fake go test writes and checks, relative to the root.
const goldenFile = "parser/testdata/golden/case.golden"

// fakeGoldenGo is a ToolRunner that starts nothing: go is found under /fake/bin, and each go test says a recording
// of a real one on standard output. With replay unset it is the golden test: handed -update-golden it writes
// goldenFile as golden holds it and says pass.jsonl, and otherwise it says pass.jsonl when the file holds golden and
// drift.jsonl, exiting 1, when it doesn't. With replay set, every go test says that recording, exits replayExit and
// writes nothing. It notes the arguments of each go it was handed.
type fakeGoldenGo struct {
	golden     string
	replay     string
	replayExit int
	mutex      sync.Mutex
	asked      [][]string
}

func (fake *fakeGoldenGo) runner(t *testing.T) steward.ToolRunner {
	say := func(command steward.ToolCommand, recording string, exit int) (steward.ToolExit, error) {
		contents, failure := recordedGeneratorTests.ReadFile("testdata/test_generator/" + recording + ".jsonl")
		if failure != nil {
			t.Errorf("reading the recorded %s: %v", recording, failure)
			return steward.ToolExit{Code: -1}, failure
		}
		_, _ = command.StandardOutput.Write(contents)
		return steward.ToolExit{Code: exit}, nil
	}
	return steward.ToolRunner{
		Find: func(name string) (string, error) { return "/fake/bin/" + name, nil },
		Run: func(_ context.Context, command steward.ToolCommand) (steward.ToolExit, error) {
			// The generator's Check runs marked UnderTest, handed -trimpath, and its InPlace write runs unmarked, so the
			// fake reads the arguments the step asked for either way.
			if asked, untrimmed := askedOfGo(command.Arguments); untrimmed == nil {
				command.Arguments = asked
			}
			fake.mutex.Lock()
			fake.asked = append(fake.asked, slices.Clone(command.Arguments))
			fake.mutex.Unlock()
			if fake.replay != "" {
				return say(command, fake.replay, fake.replayExit)
			}
			file := filepath.Join(command.Directory, filepath.FromSlash(goldenFile))
			if slices.Contains(command.Arguments, "-update-golden") {
				if failure := os.MkdirAll(filepath.Dir(file), 0o755); failure != nil {
					return steward.ToolExit{Code: -1}, failure
				}
				if failure := os.WriteFile(file, []byte(fake.golden), 0o644); failure != nil {
					return steward.ToolExit{Code: -1}, failure
				}
				return say(command, "pass", 0)
			}
			if have, failure := os.ReadFile(file); failure != nil || string(have) != fake.golden {
				return say(command, "drift", 1)
			}
			return say(command, "pass", 0)
		},
	}
}

// commands are the go commands the fake was handed, each said as a line, and forgets them.
func (fake *fakeGoldenGo) commands() []string {
	fake.mutex.Lock()
	defer fake.mutex.Unlock()
	commands := []string{}
	for _, arguments := range fake.asked {
		commands = append(commands, "go "+strings.Join(arguments, " "))
	}
	fake.asked = nil
	return commands
}

// generatorsRan is what one generate or verify of the generators left: its exit, its report and its standard error.
type generatorsRan struct {
	exit   int
	log    []byte
	stderr string
}

// runGoldenGenerators runs command, generate or verify, of a project whose one step runs or checks generators in
// root, its go through fake.
func runGoldenGenerators(t *testing.T, root string, command string, fake *fakeGoldenGo, generators ...steward.Generator) generatorsRan {
	t.Helper()
	project := steward.Project{
		Name: "fixture",
		Generate: &steward.Command{Steps: []steward.Step{{Name: "Generators", Phase: report.PhaseBuild, Run: func(stepContext *steward.Context) error {
			return steward.RunGenerators(stepContext, generators)
		}}}},
		Verify: &steward.Command{Steps: []steward.Step{{Name: "Generated", Phase: report.PhaseCheck, Run: func(stepContext *steward.Context) error {
			return steward.CheckGenerators(stepContext, generators)
		}}}},
	}
	var ticks atomic.Int64
	start := time.Date(2026, time.December, 5, 12, 0, 0, 0, time.UTC)
	var standardOutput, standardError bytes.Buffer
	exit := steward.Run(project, []string{command}, steward.Environment{
		StandardOutput:   &standardOutput,
		StandardError:    &standardError,
		Variables:        map[string]string{},
		WorkingDirectory: root,
		Now:              func() time.Time { return start.Add(time.Duration(ticks.Add(1)) * time.Millisecond) },
		Tools:            fake.runner(t),
	})
	return generatorsRan{exit: exit, log: standardOutput.Bytes(), stderr: standardError.String()}
}

// objects are the report's objects, in the order written.
func (ran generatorsRan) objects(t *testing.T) []report.Object {
	t.Helper()
	read, failure := report.ReadLog(bytes.NewReader(ran.log), report.ReadOptions{Exit: new(ran.exit)})
	if failure != nil || read.Answer != report.AnswerRead {
		t.Fatalf("the report doesn't read: %v %v", failure, read.Refusal)
	}
	objects := []report.Object{}
	for _, object := range read.Objects {
		objects = append(objects, object.Object)
	}
	return objects
}

// said is the report's Findings and Failures, each said in a line, in the order written.
func (ran generatorsRan) said(t *testing.T) []string {
	t.Helper()
	said := []string{}
	for _, object := range ran.objects(t) {
		switch written := object.(type) {
		case report.Finding:
			said = append(said, "Finding "+*written.File+" "+written.Rule)
		case report.Failure:
			said = append(said, "Failure "+written.Message)
		}
	}
	return said
}

// failure is the report's one Failure, which the test fails without.
func (ran generatorsRan) failure(t *testing.T) report.Failure {
	t.Helper()
	failures := []report.Failure{}
	for _, object := range ran.objects(t) {
		if failure, isFailure := object.(report.Failure); isFailure {
			failures = append(failures, failure)
		}
	}
	if len(failures) != 1 {
		t.Fatalf("the report holds %d Failures, want 1: %+v", len(failures), failures)
	}
	return failures[0]
}

func expectLines(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s are\n%s\nwant\n%s", what, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// TestGoTestGeneratorRunsTheTestWithItsFlagAndChecksWithout writes in place with the test and its flag, uncached, and
// checks with the same test alone, each as go test -json in the root, read by the generator's own RunTool; a person
// reruns the check without -json.
func TestGoTestGeneratorRunsTheTestWithItsFlagAndChecksWithout(t *testing.T) {
	t.Parallel()
	owns := []string{"parser/testdata/golden"}
	generator := GoTestGenerator("parser golden files", "./parser", "TestGolden", "update-golden", owns)
	owns[0] = "elsewhere"

	if generator.Name != "parser golden files" || !slices.Equal(generator.Owns, []string{"parser/testdata/golden"}) {
		t.Errorf("the generator is named %q and owns %q, want what it was given, kept apart from the caller's slice", generator.Name, generator.Owns)
	}
	if generator.Write != nil || generator.InPlace == nil || generator.Check == nil || generator.RunTool == nil {
		t.Fatalf("the generator has Write %v, InPlace %v, Check %v and RunTool %v, want a tool in place with a check, run by its own RunTool",
			generator.Write != nil, generator.InPlace, generator.Check, generator.RunTool != nil)
	}
	for _, tool := range []struct {
		name      string
		tool      *steward.Tool
		arguments []string
	}{
		{"InPlace", generator.InPlace, []string{"test", "./parser", "-run", "^TestGolden$", "-json", "-count=1", "-args", "-update-golden"}},
		{"Check", generator.Check, []string{"test", "./parser", "-run", "^TestGolden$", "-json"}},
	} {
		if tool.tool.Name != "go" || !slices.Equal(tool.tool.Arguments, tool.arguments) || tool.tool.Directory != "" ||
			tool.tool.Variables != nil || tool.tool.Unset != nil {
			t.Errorf("%s is %+v, want go %q in the root with nothing set or unset", tool.name, *tool.tool, tool.arguments)
		}
	}
	if want := "go test ./parser -run '^TestGolden$'"; generator.Rerun != want {
		t.Errorf("the rerun is %s, want %s", generator.Rerun, want)
	}

	subtest := GoTestGenerator("cases", "./parser/cases", "TestGolden/n=1.5", "update", []string{"cases"})
	if want := []string{"test", "./parser/cases", "-run", `^TestGolden$/^n=1\.5$`, "-json", "-count=1", "-args", "-update"}; subtest.InPlace == nil || !slices.Equal(subtest.InPlace.Arguments, want) {
		t.Errorf("the subtest's InPlace is %+v, want go %q", subtest.InPlace, want)
	}
	if want := `go test ./parser/cases -run '^TestGolden$/^n=1\.5$'`; subtest.Rerun != want {
		t.Errorf("the subtest's rerun is %s, want %s", subtest.Rerun, want)
	}
}

// TestGoTestGeneratorRefusesWhatItCannotRun refuses, on generate and verify alike and before go runs, a generator with
// no name, one that owns nothing, a flag given with its dash or a value, and a test given as anything but its name.
func TestGoTestGeneratorRefusesWhatItCannotRun(t *testing.T) {
	t.Parallel()
	owns := []string{"parser/testdata/golden"}
	for _, declared := range []struct {
		name      string
		generator steward.Generator
		says      string
	}{
		{"Unnamed", GoTestGenerator("", "./parser", "TestGolden", "update-golden", owns), "the generator 1 has no name"},
		{"OwnsNothing", GoTestGenerator("golden", "./parser", "TestGolden", "update-golden", nil), "the generator golden owns nothing"},
		{"NoPackage", GoTestGenerator("golden", "", "TestGolden", "update-golden", owns), "it names no package"},
		{"PackageLikeAFlag", GoTestGenerator("golden", "-v", "TestGolden", "update-golden", owns), `its package "-v" begins with a dash`},
		{"NoFlag", GoTestGenerator("golden", "./parser", "TestGolden", "", owns), "it names no flag"},
		{"FlagWithItsDash", GoTestGenerator("golden", "./parser", "TestGolden", "-update-golden", owns), `its flag "-update-golden" is given with a dash`},
		{"FlagWithTwoDashes", GoTestGenerator("golden", "./parser", "TestGolden", "--update-golden", owns), `its flag "--update-golden" is given with a dash`},
		{"FlagWithAValue", GoTestGenerator("golden", "./parser", "TestGolden", "update-golden=true", owns), `its flag "update-golden=true" isn't a switch's name`},
		{"NoTest", GoTestGenerator("golden", "./parser", "", "update-golden", owns), `its test "" isn't a test's name`},
		{"TestWithASpace", GoTestGenerator("golden", "./parser", "TestGolden Cases", "update-golden", owns), `its test "TestGolden Cases" isn't a test's name`},
		{"TestAsAPattern", GoTestGenerator("golden", "./parser", "TestGolden.*", "update-golden", owns), `its test "TestGolden.*" isn't a test's name`},
		{"TestAnchored", GoTestGenerator("golden", "./parser", "^TestGolden$", "update-golden", owns), `its test "^TestGolden$" isn't a test's name`},
		{"SubtestWithASpace", GoTestGenerator("golden", "./parser", "TestGolden/a case", "update-golden", owns), "holds a subtest level that is empty or holds a space"},
		{"SubtestEmpty", GoTestGenerator("golden", "./parser", "TestGolden/", "update-golden", owns), "holds a subtest level that is empty"},
	} {
		t.Run(declared.name, func(t *testing.T) {
			t.Parallel()
			fake := &fakeGoldenGo{golden: "new\n"}
			for _, command := range []string{"generate", "verify"} {
				ran := runGoldenGenerators(t, t.TempDir(), command, fake, declared.generator)
				if ran.exit != 2 || !strings.Contains(ran.stderr, declared.says) {
					t.Errorf("%s exited %d saying\n%s\nwant 2 saying %q", command, ran.exit, ran.stderr, declared.says)
				}
			}
			expectLines(t, "the go commands run", fake.commands())
		})
	}
}

// TestGoTestGeneratorThroughGenerateAndVerify fails verify on a golden file that drifted with the check alone, with
// the test's own words and the rerun, writing nothing; has generate rewrite it with the test and its flag alone; and
// then passes both, a check go replays from its cache among them.
func TestGoTestGeneratorThroughGenerateAndVerify(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFixture(t, root, goldenFile, "old\n")
	fake := &fakeGoldenGo{golden: "new\n"}
	generator := GoTestGenerator("parser golden files", "./parser", "TestGolden", "update-golden", []string{"parser/testdata/golden"})
	written := "go test ./parser -run ^TestGolden$ -json -count=1 -args -update-golden"
	checked := "go test ./parser -run ^TestGolden$ -json"

	drifted := runGoldenGenerators(t, root, "verify", fake, generator)
	if drifted.exit != 1 {
		t.Errorf("verify on a drifted golden file exited %d, want 1:\n%s", drifted.exit, drifted.stderr)
	}
	expectLines(t, "verify's findings and failures", drifted.said(t),
		"Failure the check of the generator parser golden files exited 1, so the tree isn't what it makes; run generate to write its files again")
	failure := drifted.failure(t)
	expectLines(t, "the check's lines", failure.Lines,
		`    golden_test.go:21: testdata/golden/case.golden holds "old\n", want "new\n"`,
		"--- FAIL: TestGolden (0.00s)", "FAIL", "FAIL\texample.com/fixture/parser\t0.114s")
	if failure.Rerun == nil || *failure.Rerun != "go test ./parser -run '^TestGolden$'" {
		t.Errorf("the check's rerun is %v, want the generator's", failure.Rerun)
	}
	expectLines(t, "verify's go commands", fake.commands(), checked)
	expectGolden(t, root, "old\n")

	generated := runGoldenGenerators(t, root, "generate", fake, generator)
	if generated.exit != 1 {
		t.Errorf("generate on a drifted golden file exited %d, want 1:\n%s", generated.exit, generated.stderr)
	}
	expectLines(t, "generate's findings and failures", generated.said(t), "Finding "+goldenFile+" Generated")
	expectLines(t, "generate's go commands", fake.commands(), written)
	expectGolden(t, root, "new\n")

	for _, command := range []string{"verify", "generate"} {
		steady := runGoldenGenerators(t, root, command, fake, generator)
		if steady.exit != 0 {
			t.Errorf("%s on the golden file generate wrote exited %d, want 0:\n%s", command, steady.exit, steady.stderr)
		}
		expectLines(t, command+"'s findings and failures", steady.said(t))
	}
	expectLines(t, "the steady go commands", fake.commands(), checked, written)

	replayed := runGoldenGenerators(t, root, "verify", &fakeGoldenGo{replay: "cached"}, generator)
	if replayed.exit != 0 {
		t.Errorf("verify on a check go replayed exited %d, want 0:\n%s", replayed.exit, replayed.stderr)
	}
	expectGolden(t, root, "new\n")
}

// TestGoTestGeneratorFailsATestThatDidNotRun fails the generator, on generate and verify alike, when go test exits 0
// without the named test and each level of it running and passing: a test misspelled, one a build constraint left
// out, a subtest that never ran, a test that skipped. Each Failure names the level that didn't run, with the rerun,
// and the tree is left as it was. A subtest that ran and passed passes both.
func TestGoTestGeneratorFailsATestThatDidNotRun(t *testing.T) {
	t.Parallel()
	notRun := func(test string) string {
		return "go test ran no test named " + test + " in ./parser, and exited 0 having judged and written nothing; a test renamed, misspelled or left out by a build constraint isn't run"
	}
	for _, unran := range []struct {
		name   string
		test   string
		replay string
		says   string
	}{
		{"Misspelled", "TestGoldne", "misspelled", notRun("TestGoldne")},
		{"LeftOutByABuildConstraint", "TestTagged", "tagged", notRun("TestTagged")},
		{"SubtestNeverRan", "TestCases/b", "subtest", notRun("TestCases/b")},
		{"Skipped", "TestSkips", "skips", "TestSkips skipped in ./parser, and a test that skips judges and writes nothing"},
		{"SubtestThatRan", "TestCases/a", "subtestpass", ""},
	} {
		t.Run(unran.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			writeFixture(t, root, goldenFile, "kept\n")
			generator := GoTestGenerator("parser golden files", "./parser", unran.test, "update-golden", []string{"parser/testdata/golden"})
			for _, command := range []struct {
				name   string
				failed string
			}{
				{"generate", "Failure the generator parser golden files failed: "},
				{"verify", "Failure the check of the generator parser golden files failed: "},
			} {
				ran := runGoldenGenerators(t, root, command.name, &fakeGoldenGo{replay: unran.replay}, generator)
				if unran.says == "" {
					if ran.exit != 0 {
						t.Errorf("%s exited %d, want 0:\n%s", command.name, ran.exit, ran.stderr)
					}
					expectLines(t, command.name+"'s findings and failures", ran.said(t))
					continue
				}
				if ran.exit != 1 {
					t.Errorf("%s exited %d, want 1:\n%s", command.name, ran.exit, ran.stderr)
				}
				expectLines(t, command.name+"'s findings and failures", ran.said(t), command.failed+unran.says)
				if failure := ran.failure(t); failure.Rerun == nil || *failure.Rerun != "go test ./parser -run "+shellCommand(testRunPattern(unran.test)) {
					t.Errorf("%s's Failure has rerun %v, want the generator's", command.name, failure.Rerun)
				}
			}
			expectGolden(t, root, "kept\n")
		})
	}
}

// TestGoTestGeneratorFailsAFlagTheTestDoesNotDeclare fails generate when the test doesn't declare the flag, which the
// test binary refuses, with the binary's own words in the Failure's lines and the tree left as it was.
func TestGoTestGeneratorFailsAFlagTheTestDoesNotDeclare(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFixture(t, root, goldenFile, "kept\n")
	generator := GoTestGenerator("parser golden files", "./parser", "TestGolden", "update-goldens", []string{"parser/testdata/golden"})
	ran := runGoldenGenerators(t, root, "generate", &fakeGoldenGo{replay: "undeclared", replayExit: 1}, generator)
	if ran.exit != 1 {
		t.Errorf("generate exited %d, want 1:\n%s", ran.exit, ran.stderr)
	}
	expectLines(t, "generate's findings and failures", ran.said(t), "Failure the generator parser golden files failed: go exited 1")
	expectLines(t, "the Failure's lines", ran.failure(t).Lines,
		"flag provided but not defined: -update-goldens", "FAIL\texample.com/fixture/parser\t0.068s")
	expectGolden(t, root, "kept\n")
}

// expectGolden checks that the golden file holds want.
func expectGolden(t *testing.T, root string, want string) {
	t.Helper()
	if have, failure := os.ReadFile(filepath.Join(root, filepath.FromSlash(goldenFile))); failure != nil || string(have) != want {
		t.Errorf("the golden file holds %q, %v, want %q", have, failure, want)
	}
}
