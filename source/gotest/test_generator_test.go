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
			// The fake reads the arguments the generator asked for whether or not go was handed -trimpath.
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

// generatorsRan is what one generate or verify of the generators left: its exit, its standard output, which holds
// verify's report, and its standard error.
type generatorsRan struct {
	exit   int
	log    []byte
	stderr string
}

// runGoldenGenerators runs command, generate or verify, of a project holding generators and no step of its own in root,
// its go through fake. Verify judges the change a runner names, a commit of the golden file root holds, written into
// root's history first, so the generator's tool runs in a scratch tree copied from it.
func runGoldenGenerators(t *testing.T, root string, command string, fake *fakeGoldenGo, generators ...steward.Generator) generatorsRan {
	t.Helper()
	project := steward.Project{Name: "fixture", Generators: generators, Verify: &steward.Command{}}
	variables := map[string]string{}
	if command == "verify" {
		files := map[string]string{}
		if golden, failure := os.ReadFile(filepath.Join(root, filepath.FromSlash(goldenFile))); failure == nil {
			files[goldenFile] = string(golden)
		}
		variables[steward.VariableChangeCommit] = looseObjects{t: t, gitDirectory: filepath.Join(root, ".git")}.commit(files)
	}
	var ticks atomic.Int64
	start := time.Date(2026, time.December, 5, 12, 0, 0, 0, time.UTC)
	var standardOutput, standardError bytes.Buffer
	exit := steward.Run(project, []string{command}, steward.Environment{
		StandardOutput:     &standardOutput,
		StandardError:      &standardError,
		Variables:          variables,
		WorkingDirectory:   root,
		Now:                func() time.Time { return start.Add(time.Duration(ticks.Add(1)) * time.Millisecond) },
		Tools:              fake.runner(t),
		TemporaryDirectory: t.TempDir(),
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

// TestGoTestGeneratorRunsTheTestWithItsFlag writes in place with the test and its flag, uncached, as go test -json in
// the root, read by the generator's own RunTool.
func TestGoTestGeneratorRunsTheTestWithItsFlag(t *testing.T) {
	t.Parallel()
	owns := []string{"parser/testdata/golden"}
	generator := GoTestGenerator("parser-goldens", "the parser's golden files", "./parser", "TestGolden", "update-golden", owns)
	owns[0] = "elsewhere"

	if generator.Name != "parser-goldens" || generator.Description != "the parser's golden files" || !slices.Equal(generator.Owns, []string{"parser/testdata/golden"}) {
		t.Errorf("the generator is named %q, says %q and owns %q, want what it was given, kept apart from the caller's slice", generator.Name, generator.Description, generator.Owns)
	}
	if generator.Write != nil || generator.Generate != nil || generator.InPlace == nil || generator.RunTool == nil {
		t.Fatalf("the generator has Write %v, Generate %v, InPlace %v and RunTool %v, want a tool in place, run by its own RunTool",
			generator.Write != nil, generator.Generate != nil, generator.InPlace, generator.RunTool != nil)
	}
	want := []string{"test", "./parser", "-run", "^TestGolden$", "-json", "-count=1", "-args", "-update-golden"}
	if tool := generator.InPlace; tool.Name != "go" || !slices.Equal(tool.Arguments, want) || tool.Directory != "" || tool.Variables != nil || tool.Unset != nil {
		t.Errorf("InPlace is %+v, want go %q in the root with nothing set or unset", *tool, want)
	}

	subtest := GoTestGenerator("cases", "the cases", "./parser/cases", "TestGolden/n=1.5", "update", []string{"cases"})
	if want := []string{"test", "./parser/cases", "-run", `^TestGolden$/^n=1\.5$`, "-json", "-count=1", "-args", "-update"}; subtest.InPlace == nil || !slices.Equal(subtest.InPlace.Arguments, want) {
		t.Errorf("the subtest's InPlace is %+v, want go %q", subtest.InPlace, want)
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
		{"Unnamed", GoTestGenerator("", "x", "./parser", "TestGolden", "update-golden", owns), `the project's generator "" isn't named as a command is`},
		{"OwnsNothing", GoTestGenerator("golden", "x", "./parser", "TestGolden", "update-golden", nil), "the project's generator golden owns nothing"},
		{"NoPackage", GoTestGenerator("golden", "x", "", "TestGolden", "update-golden", owns), "it names no package"},
		{"PackageLikeAFlag", GoTestGenerator("golden", "x", "-v", "TestGolden", "update-golden", owns), `its package "-v" begins with a dash`},
		{"NoFlag", GoTestGenerator("golden", "x", "./parser", "TestGolden", "", owns), "it names no flag"},
		{"FlagWithItsDash", GoTestGenerator("golden", "x", "./parser", "TestGolden", "-update-golden", owns), `its flag "-update-golden" is given with a dash`},
		{"FlagWithTwoDashes", GoTestGenerator("golden", "x", "./parser", "TestGolden", "--update-golden", owns), `its flag "--update-golden" is given with a dash`},
		{"FlagWithAValue", GoTestGenerator("golden", "x", "./parser", "TestGolden", "update-golden=true", owns), `its flag "update-golden=true" isn't a switch's name`},
		{"NoTest", GoTestGenerator("golden", "x", "./parser", "", "update-golden", owns), `its test "" isn't a test's name`},
		{"TestWithASpace", GoTestGenerator("golden", "x", "./parser", "TestGolden Cases", "update-golden", owns), `its test "TestGolden Cases" isn't a test's name`},
		{"TestAsAPattern", GoTestGenerator("golden", "x", "./parser", "TestGolden.*", "update-golden", owns), `its test "TestGolden.*" isn't a test's name`},
		{"TestAnchored", GoTestGenerator("golden", "x", "./parser", "^TestGolden$", "update-golden", owns), `its test "^TestGolden$" isn't a test's name`},
		{"SubtestWithASpace", GoTestGenerator("golden", "x", "./parser", "TestGolden/a case", "update-golden", owns), "holds a subtest level that is empty or holds a space"},
		{"SubtestEmpty", GoTestGenerator("golden", "x", "./parser", "TestGolden/", "update-golden", owns), "holds a subtest level that is empty"},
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

// TestGoTestGeneratorThroughGenerateAndVerify fails verify on a golden file that drifted, running the test with its
// flag in a scratch tree copied from the change and naming the file, writing nothing in the root; has generate rewrite
// it with the same test in the root; and then passes both, a run go answered from its cache among them.
func TestGoTestGeneratorThroughGenerateAndVerify(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFixture(t, root, goldenFile, "old\n")
	fake := &fakeGoldenGo{golden: "new\n"}
	generator := GoTestGenerator("parser-goldens", "the parser's golden files", "./parser", "TestGolden", "update-golden", []string{"parser/testdata/golden"})
	written := "go test ./parser -run ^TestGolden$ -json -count=1 -args -update-golden"

	drifted := runGoldenGenerators(t, root, "verify", fake, generator)
	if drifted.exit != 1 {
		t.Errorf("verify on a drifted golden file exited %d, want 1:\n%s", drifted.exit, drifted.stderr)
	}
	expectLines(t, "verify's findings and failures", drifted.said(t),
		"Finding "+goldenFile+" Generated",
		"Failure 1 file drifted from what steward generate parser-goldens makes, named in a Generated finding: run steward generate parser-goldens, then commit what it writes")
	expectLines(t, "verify's go commands", fake.commands(), written)
	expectGolden(t, root, "old\n")

	generated := runGoldenGenerators(t, root, "generate", fake, generator)
	if generated.exit != 0 || !strings.Contains(string(generated.log), "parser-goldens: wrote "+goldenFile+"\n") {
		t.Errorf("generate on a drifted golden file exited %d, saying:\n%s\n%s", generated.exit, generated.log, generated.stderr)
	}
	expectLines(t, "generate's go commands", fake.commands(), written)
	expectGolden(t, root, "new\n")

	steady := runGoldenGenerators(t, root, "verify", fake, generator)
	if steady.exit != 0 {
		t.Errorf("verify on the golden file generate wrote exited %d, want 0:\n%s", steady.exit, steady.stderr)
	}
	expectLines(t, "verify's findings and failures", steady.said(t))
	unchanged := runGoldenGenerators(t, root, "generate", fake, generator)
	if unchanged.exit != 0 || !strings.Contains(string(unchanged.log), "every file was current, so nothing changed") {
		t.Errorf("generate on the golden file it wrote exited %d, saying:\n%s\n%s", unchanged.exit, unchanged.log, unchanged.stderr)
	}
	expectLines(t, "the steady go commands", fake.commands(), written, written)

	replayed := runGoldenGenerators(t, root, "verify", &fakeGoldenGo{replay: "cached"}, generator)
	if replayed.exit != 0 {
		t.Errorf("verify on a run go replayed exited %d, want 0:\n%s", replayed.exit, replayed.stderr)
	}
	expectGolden(t, root, "new\n")
}

// TestGoTestGeneratorFailsATestThatDidNotRun fails the generator, on generate and verify alike, when go test exits 0
// without the named test and each level of it running and passing: a test misspelled, one a build constraint left
// out, a subtest that never ran, a test that skipped. Each failure names the level that didn't run, verify's with the
// generate that reruns it, and the tree is left as it was. A subtest that ran and passed passes both.
func TestGoTestGeneratorFailsATestThatDidNotRun(t *testing.T) {
	t.Parallel()
	notRun := func(test string) string {
		return "go test ran no test named " + test + " in ./parser, and exited 0 having written nothing; a test renamed, misspelled or left out by a build constraint isn't run"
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
		{"Skipped", "TestSkips", "skips", "TestSkips skipped in ./parser, and a test that skips writes nothing"},
		{"SubtestThatRan", "TestCases/a", "subtestpass", ""},
	} {
		t.Run(unran.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			writeFixture(t, root, goldenFile, "kept\n")
			generator := GoTestGenerator("parser-goldens", "the parser's golden files", "./parser", unran.test, "update-golden", []string{"parser/testdata/golden"})
			generated := runGoldenGenerators(t, root, "generate", &fakeGoldenGo{replay: unran.replay}, generator)
			verified := runGoldenGenerators(t, root, "verify", &fakeGoldenGo{replay: unran.replay}, generator)
			if unran.says == "" {
				if generated.exit != 0 || verified.exit != 0 {
					t.Errorf("generate exited %d and verify %d, want 0:\n%s\n%s", generated.exit, verified.exit, generated.stderr, verified.stderr)
				}
				expectLines(t, "verify's findings and failures", verified.said(t))
				expectGolden(t, root, "kept\n")
				return
			}
			if generated.exit != 1 || !strings.Contains(generated.stderr, "steward generate: parser-goldens failed: "+unran.says) {
				t.Errorf("generate exited %d saying\n%s\nwant 1 saying %q", generated.exit, generated.stderr, unran.says)
			}
			if verified.exit != 1 {
				t.Errorf("verify exited %d, want 1:\n%s", verified.exit, verified.stderr)
			}
			expectLines(t, "verify's findings and failures", verified.said(t), "Failure the generator parser-goldens failed: "+unran.says)
			if failure := verified.failure(t); failure.Rerun == nil || *failure.Rerun != "steward generate parser-goldens" {
				t.Errorf("verify's Failure has rerun %v, want the generate that reruns it", failure.Rerun)
			}
			expectGolden(t, root, "kept\n")
		})
	}
}

// TestGoTestGeneratorFailsAFlagTheTestDoesNotDeclare fails generate when the test doesn't declare the flag, which the
// test binary refuses, with the binary's own words on standard error and the tree left as it was.
func TestGoTestGeneratorFailsAFlagTheTestDoesNotDeclare(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFixture(t, root, goldenFile, "kept\n")
	generator := GoTestGenerator("parser-goldens", "the parser's golden files", "./parser", "TestGolden", "update-goldens", []string{"parser/testdata/golden"})
	ran := runGoldenGenerators(t, root, "generate", &fakeGoldenGo{replay: "undeclared", replayExit: 1}, generator)
	// Standard error shows each tab the binary said rather than obeying it.
	says := `steward generate: parser-goldens failed: go exited 1` + "\n  flag provided but not defined: -update-goldens\n" +
		`  FAIL\u0009example.com/fixture/parser\u00090.068s` + "\n"
	if ran.exit != 1 || !strings.Contains(ran.stderr, says) {
		t.Errorf("generate exited %d saying\n%s\nwant 1 saying\n%s", ran.exit, ran.stderr, says)
	}
	expectGolden(t, root, "kept\n")
}

// expectGolden checks that the golden file holds want.
func expectGolden(t *testing.T, root string, want string) {
	t.Helper()
	if have, failure := os.ReadFile(filepath.Join(root, filepath.FromSlash(goldenFile))); failure != nil || string(have) != want {
		t.Errorf("the golden file holds %q, %v, want %q", have, failure, want)
	}
}
