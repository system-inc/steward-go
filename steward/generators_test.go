package steward_test

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/system-inc/steward-go/report"
	"github.com/system-inc/steward-go/steward"
)

// layFiles writes each file, relative to root with forward slashes, making the directories it needs.
func layFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for file, content := range files {
		full := filepath.Join(root, filepath.FromSlash(file))
		if failure := os.MkdirAll(filepath.Dir(full), 0o755); failure != nil {
			t.Fatal(failure)
		}
		if failure := os.WriteFile(full, []byte(content), 0o644); failure != nil {
			t.Fatal(failure)
		}
	}
}

// treeOf is every regular file under root, relative to it with forward slashes, with its content.
func treeOf(t *testing.T, root string) map[string]string {
	t.Helper()
	files := map[string]string{}
	failure := filepath.WalkDir(root, func(walked string, entry os.DirEntry, walkFailure error) error {
		if walkFailure != nil || !entry.Type().IsRegular() {
			return walkFailure
		}
		content, readFailure := os.ReadFile(walked)
		relative, _ := filepath.Rel(root, walked)
		files[filepath.ToSlash(relative)] = string(content)
		return readFailure
	})
	if failure != nil {
		t.Fatal(failure)
	}
	return files
}

func expectTree(t *testing.T, root string, want map[string]string) {
	t.Helper()
	if got := treeOf(t, root); !maps.Equal(got, want) {
		t.Errorf("the tree holds %v, want %v", got, want)
	}
}

// writing is a generator's Write that makes files under output, as a scratch-writing generator does.
func writing(files map[string]string) func(*steward.Context, string) error {
	return func(_ *steward.Context, output string) error {
		for file, content := range files {
			full := filepath.Join(output, filepath.FromSlash(file))
			if failure := os.MkdirAll(filepath.Dir(full), 0o755); failure != nil {
				return failure
			}
			if failure := os.WriteFile(full, []byte(content), 0o644); failure != nil {
				return failure
			}
		}
		return nil
	}
}

// generatorProject holds generate with a step that runs the generators, and verify with one that checks them.
func generatorProject(generators ...steward.Generator) steward.Project {
	return steward.Project{
		Name: "example",
		Generate: &steward.Command{Steps: []steward.Step{{Name: "Generators", Phase: report.PhaseBuild, Run: func(stepContext *steward.Context) error {
			return steward.RunGenerators(stepContext, generators)
		}}}},
		Verify: &steward.Command{Steps: []steward.Step{{Name: "Generated", Phase: report.PhaseCheck, Run: func(stepContext *steward.Context) error {
			return steward.CheckGenerators(stepContext, generators)
		}}}},
	}
}

// TestRunGenerators writes each file a generator made whose bytes differ, removes each under its Owns it no
// longer makes, with a Generated finding for each, and fails; run again on the tree it fixed, it passes.
func TestRunGenerators(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	layFiles(t, directory, map[string]string{
		"tables/table.txt":     "old\n",
		"tables/retired/a.txt": "retired\n",
		"golden.txt":           "golden\n",
		"source.go":            "package source\n",
	})
	project := generatorProject(
		steward.Generator{Name: "tables", Owns: []string{"tables"}, Write: writing(map[string]string{
			"tables/table.txt": "new\n",
			"tables/added.txt": "added\n",
		})},
		steward.Generator{Name: "golden", Owns: []string{"golden.txt"}, Write: writing(map[string]string{"golden.txt": "golden\n"})},
	)

	drifted := runCommand(t, project, setup{arguments: []string{"generate"}, directory: directory})
	expectExit(t, drifted, 1)
	expectReport(t, readLog(t, drifted),
		"Begin Generate", "Started Generators",
		"Finding Generators tables/added.txt Generated", "Finding Generators tables/table.txt Generated",
		"Finding Generators tables/retired/a.txt Generated",
		"Ended Generators Passed", "End Failed",
	)
	want := map[string]string{"tables/table.txt": "new\n", "tables/added.txt": "added\n", "golden.txt": "golden\n", "source.go": "package source\n"}
	expectTree(t, directory, want)

	steady := runCommand(t, project, setup{arguments: []string{"generate"}, directory: directory})
	expectExit(t, steady, 0)
	expectReport(t, readLog(t, steady), "Begin Generate", "Started Generators", "Ended Generators Passed", "End Passed")
	expectTree(t, directory, want)
}

// TestRunGeneratorsGoesOnAfterAFailure records a Failure naming a generator that failed, with its words and its
// rerun and the scratch directory named in words, changes nothing it owns, and still runs the rest.
func TestRunGeneratorsGoesOnAfterAFailure(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	layFiles(t, directory, map[string]string{"tables/table.txt": "old\n", "golden.txt": "old\n"})
	project := generatorProject(
		steward.Generator{Name: "tables", Owns: []string{"tables"}, Rerun: "make tables", Write: func(stepContext *steward.Context, output string) error {
			if failure := writing(map[string]string{"tables/table.txt": "half\n"})(stepContext, output); failure != nil {
				return failure
			}
			return &steward.GeneratorFailure{Message: "it couldn't read its source", Lines: []string{"open " + output + "/tables: no source"}}
		}},
		steward.Generator{Name: "golden", Owns: []string{"golden.txt"}, Write: writing(map[string]string{"golden.txt": "new\n"})},
	)

	result := runCommand(t, project, setup{arguments: []string{"generate"}, directory: directory})
	expectExit(t, result, 1)
	read := readLog(t, result)
	expectReport(t, read,
		"Begin Generate", "Started Generators",
		"Failure Generators: the generator tables failed: it couldn't read its source",
		"Finding Generators golden.txt Generated",
		"Ended Generators Failed", "End Failed",
	)
	failure := read.Objects[2].Object.(report.Failure)
	if !slices.Equal(failure.Lines, []string{"open <scratch>/tables: no source"}) || failure.Rerun == nil || *failure.Rerun != "make tables" {
		t.Errorf("the Failure holds lines %q and rerun %v", failure.Lines, failure.Rerun)
	}
	expectTree(t, directory, map[string]string{"tables/table.txt": "old\n", "golden.txt": "new\n"})
}

// TestRunGeneratorsRefusesAFileOutsideWhatItOwns fails a generator that made a file outside its Owns, since
// nothing would ever remove it, and writes nothing it made.
func TestRunGeneratorsRefusesAFileOutsideWhatItOwns(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	project := generatorProject(steward.Generator{Name: "tables", Owns: []string{"tables"}, Write: writing(map[string]string{
		"tables/table.txt": "new\n",
		"elsewhere.txt":    "stray\n",
	})})
	result := runCommand(t, project, setup{arguments: []string{"generate"}, directory: directory})
	expectExit(t, result, 1)
	expectReport(t, readLog(t, result),
		"Begin Generate", "Started Generators",
		"Failure Generators: the generator tables made 1 file outside what it owns, or that isn't a regular file, which nothing would ever write or remove",
		"Ended Generators Failed", "End Failed",
	)
	expectTree(t, directory, map[string]string{})
}

// TestGeneratorsDeclared refuses a list of generators a Generator doesn't allow before any runs, on generate and
// verify alike: an in-place generator with no Check above all, since verify could judge it only by rewriting the tree.
func TestGeneratorsDeclared(t *testing.T) {
	t.Parallel()
	inPlace := &steward.Tool{Name: "generate"}
	write := writing(nil)
	for _, declared := range []struct {
		name       string
		generators []steward.Generator
		says       string
	}{
		{"InPlaceWithoutCheck", []steward.Generator{{Name: "tables", Owns: []string{"tables"}, InPlace: inPlace}}, "writes only in place and has no Check"},
		{"Unnamed", []steward.Generator{{Owns: []string{"tables"}, Write: write}}, "the generator 1 has no name"},
		{"NamedTwice", []steward.Generator{{Name: "tables", Owns: []string{"a"}, Write: write}, {Name: "tables", Owns: []string{"b"}, Write: write}}, "two generators are named"},
		{"OwnsNothing", []steward.Generator{{Name: "tables", Write: write}}, "owns nothing"},
		{"NeitherWay", []steward.Generator{{Name: "tables", Owns: []string{"tables"}}}, "neither a Write nor an InPlace tool"},
		{"BothWays", []steward.Generator{{Name: "tables", Owns: []string{"tables"}, Write: write, InPlace: inPlace, Check: inPlace}}, "both a Write and an InPlace tool"},
		{"OwnsOutsideTheRoot", []steward.Generator{{Name: "tables", Owns: []string{"../tables"}, Write: write}}, "relative to the project's root"},
		{"RunToolWithoutInPlace", []steward.Generator{{Name: "tables", Owns: []string{"tables"}, Write: write, RunTool: (*steward.Context).RunTool}}, "has a RunTool and no InPlace tool"},
		{"OwnsWhatAnotherOwns", []steward.Generator{{Name: "tables", Owns: []string{"generated"}, Write: write}, {Name: "golden", Owns: []string{"generated/golden"}, Write: write}}, "both own generated"},
	} {
		t.Run(declared.name, func(t *testing.T) {
			t.Parallel()
			fake := &fakeTools{does: func(context.Context, steward.ToolCommand) (steward.ToolExit, error) {
				t.Error("a generator ran from a list that is refused")
				return steward.ToolExit{}, nil
			}}
			for _, command := range []string{"generate", "verify"} {
				result := runCommand(t, generatorProject(declared.generators...), setup{arguments: []string{command}, tools: fake.runner()})
				expectExit(t, result, 2)
				if !strings.Contains(result.stderr, declared.says) {
					t.Errorf("%s's standard error doesn't say %q:\n%s", command, declared.says, result.stderr)
				}
			}
		})
	}
}

// inPlaceTool is a fake that answers the in-place generator tool, writing in the tree it runs in as one that can
// write nowhere else does, and its check, which exits 1 when told the tree drifted.
func inPlaceTool(exit int, checkDrifted bool) *fakeTools {
	return &fakeTools{does: func(_ context.Context, command steward.ToolCommand) (steward.ToolExit, error) {
		if slices.Contains(command.Arguments, "-check") {
			if checkDrifted {
				return steward.ToolExit{Code: 1}, nil
			}
			return steward.ToolExit{}, nil
		}
		layFilesQuietly(command.Directory, map[string]string{"tables/table.txt": "new\n", "tables/deep/added.txt": "added\n"})
		_ = os.Remove(filepath.Join(command.Directory, "tables", "retired.txt"))
		_ = os.Chmod(filepath.Join(command.Directory, "tables", "kept.txt"), 0o600)
		return steward.ToolExit{Code: exit}, nil
	}}
}

// layFilesQuietly is layFiles for a fake tool, which has no test to fail.
func layFilesQuietly(root string, files map[string]string) {
	for file, content := range files {
		full := filepath.Join(root, filepath.FromSlash(file))
		_ = os.MkdirAll(filepath.Dir(full), 0o755)
		_ = os.WriteFile(full, []byte(content), 0o644)
	}
}

// inPlaceGenerator is a generator whose tool writes only in place, with a check.
func inPlaceGenerator() steward.Generator {
	return steward.Generator{
		Name:    "tables",
		Owns:    []string{"tables"},
		InPlace: &steward.Tool{Name: "generate"},
		Check:   &steward.Tool{Name: "generate", Arguments: []string{"-check"}},
	}
}

// TestInPlaceGenerator runs a generator that writes only in place and puts the tree back before comparing, so its
// drift is seen and written by Generated: a file it changed, one it added, one it no longer makes.
func TestInPlaceGenerator(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	layFiles(t, directory, map[string]string{"tables/table.txt": "old\n", "tables/retired.txt": "retired\n", "tables/kept.txt": "kept\n"})
	result := runCommand(t, generatorProject(inPlaceGenerator()), setup{arguments: []string{"generate"}, directory: directory, tools: inPlaceTool(0, false).runner()})
	expectExit(t, result, 1)
	expectReport(t, readLog(t, result),
		"Begin Generate", "Started Generators",
		"Finding Generators tables/deep/added.txt Generated", "Finding Generators tables/table.txt Generated",
		"Finding Generators tables/retired.txt Generated",
		"Ended Generators Passed", "End Failed",
	)
	expectTree(t, directory, map[string]string{"tables/table.txt": "new\n", "tables/deep/added.txt": "added\n", "tables/kept.txt": "kept\n"})
	// A file's bytes are what generate compares, so a file whose permissions the tool changed is put back as it was.
	if information, failure := os.Stat(filepath.Join(directory, "tables", "kept.txt")); failure != nil || information.Mode().Perm() != 0o644 {
		t.Errorf("kept.txt is %v, %v, want its permissions put back", information, failure)
	}
}

// TestInPlaceGeneratorThatFails puts the tree back exactly as it was when the tool fails, records the Failure with
// its exit, and checks the generator in verify with its Check alone, never running the tool that rewrites the tree.
func TestInPlaceGeneratorThatFails(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	before := map[string]string{"tables/table.txt": "old\n", "tables/retired.txt": "retired\n", "tables/kept.txt": "kept\n"}
	layFiles(t, directory, before)
	result := runCommand(t, generatorProject(inPlaceGenerator()), setup{arguments: []string{"generate"}, directory: directory, tools: inPlaceTool(3, false).runner()})
	expectExit(t, result, 1)
	expectReport(t, readLog(t, result),
		"Begin Generate", "Started Generators", "Failure Generators: the generator tables failed: generate exited 3",
		"Ended Generators Failed", "End Failed",
	)
	expectTree(t, directory, before)
	if _, failure := os.Stat(filepath.Join(directory, "tables", "deep")); !errors.Is(failure, os.ErrNotExist) {
		t.Errorf("the directory the tool made is still there: %v", failure)
	}

	checked := inPlaceTool(0, true)
	rerun := inPlaceGenerator()
	rerun.Rerun = "generate -check"
	verified := runCommand(t, generatorProject(rerun), setup{arguments: []string{"verify"}, directory: directory, tools: checked.runner()})
	expectExit(t, verified, 1)
	read := readLog(t, verified)
	expectReport(t, read,
		"Begin Verify", "Started Generated",
		"Failure Generated: the check of the generator tables exited 1, so the tree isn't what it makes; run generate to write its files again",
		"Ended Generated Failed", "End Failed",
	)
	// A failed check is what a person reruns, so its Failure carries the generator's rerun.
	if failure := read.Objects[2].Object.(report.Failure); failure.Rerun == nil || *failure.Rerun != "generate -check" {
		t.Errorf("the check's Failure has rerun %v, want the generator's", failure.Rerun)
	}
	if commands := checked.commands(); len(commands) != 1 || !slices.Equal(commands[0].Arguments, []string{"-check"}) {
		t.Errorf("verify ran %+v, want the check alone", commands)
	}
	expectTree(t, directory, before)
}

// TestCheckGenerators compares what each generator makes against the tree without writing: a Generated finding
// for a file that differs, one missing and one stale, a Failure for the generator, and every generator checked
// after one fails. On a tree generate fixed, it passes.
func TestCheckGenerators(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	before := map[string]string{"tables/table.txt": "old\n", "tables/stale.txt": "stale\n", "golden.txt": "old\n"}
	layFiles(t, directory, before)
	project := generatorProject(
		steward.Generator{Name: "tables", Owns: []string{"tables"}, Write: writing(map[string]string{
			"tables/table.txt":   "new\n",
			"tables/missing.txt": "missing\n",
		})},
		steward.Generator{Name: "golden", Owns: []string{"golden.txt"}, Write: writing(map[string]string{"golden.txt": "new\n"})},
	)

	result := runCommand(t, project, setup{arguments: []string{"verify"}, directory: directory})
	expectExit(t, result, 1)
	read := readLog(t, result)
	expectReport(t, read,
		"Begin Verify", "Started Generated",
		"Finding Generated tables/missing.txt Generated", "Finding Generated tables/table.txt Generated",
		"Finding Generated tables/stale.txt Generated",
		"Failure Generated: the tree differs from what the generator tables makes, in 3 files; run generate to write it as the generator makes it",
		"Finding Generated golden.txt Generated",
		"Failure Generated: the tree differs from what the generator golden makes, in 1 file; run generate to write it as the generator makes it",
		"Ended Generated Failed", "End Failed",
	)
	if failure := read.Objects[5].Object.(report.Failure); !slices.Equal(failure.Lines, []string{"tables/missing.txt", "tables/stale.txt", "tables/table.txt"}) {
		t.Errorf("the Failure lists %q", failure.Lines)
	}
	expectTree(t, directory, before)

	expectExit(t, runCommand(t, project, setup{arguments: []string{"generate"}, directory: directory}), 1)
	clean := runCommand(t, project, setup{arguments: []string{"verify"}, directory: directory})
	expectExit(t, clean, 0)
	expectReport(t, readLog(t, clean), "Begin Verify", "Started Generated", "Ended Generated Passed", "End Passed")
}

// judgedGenerator is inPlaceGenerator with a RunTool that runs each tool and then says it did no work, as a go test
// that ran no test does, with a rerun.
func judgedGenerator() steward.Generator {
	generator := inPlaceGenerator()
	generator.Rerun = "generate -check"
	generator.RunTool = func(stepContext *steward.Context, tool steward.Tool) (steward.ToolResult, error) {
		result, failure := stepContext.RunTool(tool)
		if failure != nil || result.Failed() {
			return result, failure
		}
		return result, &steward.GeneratorFailure{Message: "it ran nothing", Lines: []string{"no work to do"}}
	}
	return generator
}

// TestInPlaceGeneratorRunTool fails a generator whose RunTool says its tool did no work though it exited 0: generate
// puts the tree back and says so with the generator's rerun, and verify fails the check with its words and rerun.
func TestInPlaceGeneratorRunTool(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	before := map[string]string{"tables/table.txt": "old\n", "tables/retired.txt": "retired\n", "tables/kept.txt": "kept\n"}
	layFiles(t, directory, before)
	for _, command := range []struct {
		name   string
		step   string
		says   string
		before []string
	}{
		{"generate", "Generators", "Failure Generators: the generator tables failed: it ran nothing", []string{"Begin Generate", "Started Generators"}},
		{"verify", "Generated", "Failure Generated: the check of the generator tables failed: it ran nothing", []string{"Begin Verify", "Started Generated"}},
	} {
		result := runCommand(t, generatorProject(judgedGenerator()), setup{arguments: []string{command.name}, directory: directory, tools: inPlaceTool(0, false).runner()})
		expectExit(t, result, 1)
		read := readLog(t, result)
		expectReport(t, read, append(command.before, command.says, "Ended "+command.step+" Failed", "End Failed")...)
		if failure := read.Objects[2].Object.(report.Failure); !slices.Equal(failure.Lines, []string{"no work to do"}) || failure.Rerun == nil || *failure.Rerun != "generate -check" {
			t.Errorf("%s's Failure holds lines %q and rerun %v", command.name, failure.Lines, failure.Rerun)
		}
		expectTree(t, directory, before)
	}
}
