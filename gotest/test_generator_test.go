package gotest

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/system-inc/steward-go/report"
	"github.com/system-inc/steward-go/steward"
)

// goldenFile is the one golden file the fake go test writes and checks, relative to the root.
const goldenFile = "parser/testdata/golden/case.golden"

// fakeGoldenGo is a ToolRunner that starts nothing: go is found under /fake/bin, and each go test is the golden test,
// which writes goldenFile as golden holds it when handed -update-golden, and otherwise exits 1 when the file differs.
// It notes the arguments of each go it was handed.
type fakeGoldenGo struct {
	golden string
	mutex  sync.Mutex
	asked  [][]string
}

func (fake *fakeGoldenGo) runner() steward.ToolRunner {
	return steward.ToolRunner{
		Find: func(name string) (string, error) { return "/fake/bin/" + name, nil },
		Run: func(_ context.Context, command steward.ToolCommand) (steward.ToolExit, error) {
			fake.mutex.Lock()
			fake.asked = append(fake.asked, slices.Clone(command.Arguments))
			fake.mutex.Unlock()
			file := filepath.Join(command.Directory, filepath.FromSlash(goldenFile))
			if slices.Contains(command.Arguments, "-update-golden") {
				if failure := os.MkdirAll(filepath.Dir(file), 0o755); failure != nil {
					return steward.ToolExit{Code: -1}, failure
				}
				return steward.ToolExit{}, os.WriteFile(file, []byte(fake.golden), 0o644)
			}
			if have, failure := os.ReadFile(file); failure != nil || string(have) != fake.golden {
				_, _ = command.StandardOutput.Write([]byte("--- FAIL: TestGolden\n"))
				return steward.ToolExit{Code: 1}, nil
			}
			return steward.ToolExit{}, nil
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
		Tools:            fake.runner(),
	})
	return generatorsRan{exit: exit, log: standardOutput.Bytes(), stderr: standardError.String()}
}

// said is the report's Findings and Failures, each said in a line, in the order written.
func (ran generatorsRan) said(t *testing.T) []string {
	t.Helper()
	read, failure := report.ReadLog(bytes.NewReader(ran.log), report.ReadOptions{Exit: new(ran.exit)})
	if failure != nil || read.Answer != report.AnswerRead {
		t.Fatalf("the report doesn't read: %v %v", failure, read.Refusal)
	}
	said := []string{}
	for _, object := range read.Objects {
		switch written := object.Object.(type) {
		case report.Finding:
			said = append(said, "Finding "+*written.File+" "+written.Rule)
		case report.Failure:
			said = append(said, "Failure "+written.Message)
		}
	}
	return said
}

func expectLines(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s are\n%s\nwant\n%s", what, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// TestGoTestGeneratorRunsTheTestWithItsFlagAndChecksWithout writes in place with the test and its flag, uncached, and
// checks with the same test alone, which a person reruns as it stands, each in the root.
func TestGoTestGeneratorRunsTheTestWithItsFlagAndChecksWithout(t *testing.T) {
	t.Parallel()
	owns := []string{"parser/testdata/golden"}
	generator := GoTestGenerator("parser golden files", "./parser", "TestGolden", "update-golden", owns)
	owns[0] = "elsewhere"

	if generator.Name != "parser golden files" || !slices.Equal(generator.Owns, []string{"parser/testdata/golden"}) {
		t.Errorf("the generator is named %q and owns %q, want what it was given, kept apart from the caller's slice", generator.Name, generator.Owns)
	}
	if generator.Write != nil || generator.InPlace == nil || generator.Check == nil {
		t.Fatalf("the generator has Write %v, InPlace %v and Check %v, want a tool in place with a check", generator.Write != nil, generator.InPlace, generator.Check)
	}
	for _, tool := range []struct {
		name      string
		tool      *steward.Tool
		arguments []string
	}{
		{"InPlace", generator.InPlace, []string{"test", "./parser", "-run", "^TestGolden$", "-count=1", "-args", "-update-golden"}},
		{"Check", generator.Check, []string{"test", "./parser", "-run", "^TestGolden$"}},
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
	if want := []string{"test", "./parser/cases", "-run", `^TestGolden$/^n=1\.5$`, "-count=1", "-args", "-update"}; subtest.InPlace == nil || !slices.Equal(subtest.InPlace.Arguments, want) {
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

// TestGoTestGeneratorThroughGenerateAndVerify fails verify on a golden file that drifted with the check alone,
// writing nothing, has generate rewrite it with the test and its flag alone, and then passes both.
func TestGoTestGeneratorThroughGenerateAndVerify(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFixture(t, root, goldenFile, "old\n")
	fake := &fakeGoldenGo{golden: "new\n"}
	generator := GoTestGenerator("parser golden files", "./parser", "TestGolden", "update-golden", []string{"parser/testdata/golden"})
	written := "go test ./parser -run ^TestGolden$ -count=1 -args -update-golden"
	checked := "go test ./parser -run ^TestGolden$"

	drifted := runGoldenGenerators(t, root, "verify", fake, generator)
	if drifted.exit != 1 {
		t.Errorf("verify on a drifted golden file exited %d, want 1:\n%s", drifted.exit, drifted.stderr)
	}
	expectLines(t, "verify's findings and failures", drifted.said(t),
		"Failure the check of the generator parser golden files exited 1, so the tree isn't what it makes; run generate to write its files again")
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
	expectGolden(t, root, "new\n")
}

// expectGolden checks that the golden file holds want.
func expectGolden(t *testing.T, root string, want string) {
	t.Helper()
	if have, failure := os.ReadFile(filepath.Join(root, filepath.FromSlash(goldenFile))); failure != nil || string(have) != want {
		t.Errorf("the golden file holds %q, %v, want %q", have, failure, want)
	}
}
