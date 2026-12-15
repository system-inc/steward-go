package steward_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// writeFiles writes each file, relative to root with forward slashes, making the directories it needs.
func writeFiles(t *testing.T, root string, files map[string]string) {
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

// answering is a generator that answers files and the files it no longer makes through Generate, noting in kept, by
// name, that it ran.
func answering(kept *journal, name string, files map[string]string, retired ...string) steward.Generator {
	return steward.Generator{Name: name, Description: "the " + name + " files", Generate: func(*steward.Context) (steward.Generated, error) {
		kept.add(name)
		made := steward.Generated{Files: map[string][]byte{}, Retired: retired}
		for file, content := range files {
			made.Files[file] = []byte(content)
		}
		return made, nil
	}}
}

// failing is a generator whose Generate fails with its own words and lines, noting in kept that it ran.
func failing(kept *journal, name string) steward.Generator {
	return steward.Generator{Name: name, Description: "the " + name + " files", Generate: func(*steward.Context) (steward.Generated, error) {
		kept.add(name)
		return steward.Generated{}, &steward.GeneratorFailure{Message: "it couldn't read its source", Lines: []string{"open source.txt: no such file"}}
	}}
}

// generatorsProject holds generators, and a verify of a Build step and a Check step of the project's own, so the
// library's Generated step is seen to stand first in Check.
func generatorsProject(generators ...steward.Generator) steward.Project {
	return steward.Project{
		Name:       "example",
		Generators: generators,
		Verify: &steward.Command{Steps: []steward.Step{
			step(&journal{}, "Vet", report.PhaseCheck, nil),
			step(&journal{}, "Compile", report.PhaseBuild, nil),
		}},
	}
}

// TestGenerateWritesWhatItsGeneratorsAnswer writes each file a generator makes whose bytes the tree doesn't hold, a
// file already there keeping its mode, and removes each file a generator no longer makes, by its answer or as a file
// under its Owns it didn't make, with each directory the removal leaves empty. It writes no report, says each file and
// how many on standard output, and exits 0; run again, it changes nothing, says so, and exits 0.
func TestGenerateWritesWhatItsGeneratorsAnswer(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	writeFiles(t, directory, map[string]string{
		"tables/table.txt":     "old\n",
		"tables/stale.txt":     "stale\n",
		"retired/deep/old.txt": "old\n",
		"golden.txt":           "golden\n",
		"notes.txt":            "notes\n",
	})
	if failure := os.Chmod(filepath.Join(directory, "tables", "table.txt"), 0o755); failure != nil {
		t.Fatal(failure)
	}
	project := generatorsProject(
		steward.Generator{Name: "tables", Description: "the tables", Owns: []string{"tables"}, Write: writing(map[string]string{
			"tables/table.txt": "new\n",
			"tables/added.txt": "added\n",
		})},
		answering(&journal{}, "index", map[string]string{"index.txt": "index\n", "golden.txt": "golden\n"}, "retired/deep/old.txt", "absent.txt"),
	)
	want := map[string]string{
		"tables/table.txt": "new\n",
		"tables/added.txt": "added\n",
		"index.txt":        "index\n",
		"golden.txt":       "golden\n",
		"notes.txt":        "notes\n",
	}

	wrote := runCommand(t, project, setup{arguments: []string{"generate"}, directory: directory})
	expectExit(t, wrote, 0)
	said := strings.Join([]string{
		"tables: wrote tables/added.txt",
		"tables: wrote tables/table.txt",
		"tables: removed tables/stale.txt",
		"index: wrote index.txt",
		"index: removed retired/deep/old.txt",
		"steward generate: wrote 3 files and removed 2; commit what changed",
	}, "\n") + "\n"
	if wrote.stdout != said || strings.Contains(wrote.stdout, "steward-report") {
		t.Errorf("standard output said\n%s\nwant\n%s", wrote.stdout, said)
	}
	expectTree(t, directory, want)
	if information, failure := os.Stat(filepath.Join(directory, "tables", "table.txt")); failure != nil || information.Mode().Perm() != 0o755 {
		t.Errorf("tables/table.txt is %v, %v, want its mode 0755 kept", information, failure)
	}
	if _, failure := os.Stat(filepath.Join(directory, "retired")); !errors.Is(failure, os.ErrNotExist) {
		t.Errorf("the directories the removal left empty are still there: %v", failure)
	}

	steady := runCommand(t, project, setup{arguments: []string{"generate"}, directory: directory})
	expectExit(t, steady, 0)
	if steady.stdout != "steward generate: every file was current, so nothing changed\n" {
		t.Errorf("run again, standard output said\n%s", steady.stdout)
	}
	expectTree(t, directory, want)
}

// TestGenerateIsRefusedOffLocal refuses generate under any run reason but Local, a reason outside the set among them,
// before any generator runs or anything is written, since a runner that ran it would rewrite the tree it judges; Local
// and no run reason run it.
func TestGenerateIsRefusedOffLocal(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{"Integrate", "Preview", "Warm", "ReleaseCandidate", "Integrated", "Nonsense"} {
		t.Run(reason, func(t *testing.T) {
			t.Parallel()
			kept := &journal{}
			directory := t.TempDir()
			writeFiles(t, directory, map[string]string{"index.txt": "old\n"})
			result := runCommand(t, generatorsProject(answering(kept, "index", map[string]string{"index.txt": "new\n"})), setup{
				arguments: []string{"generate"}, directory: directory, variables: map[string]string{"STEWARD_RUN_REASON": reason},
			})
			expectExit(t, result, 2)
			if !strings.Contains(result.stderr, "STEWARD_RUN_REASON is \""+reason+"\"") || !strings.Contains(result.stderr, "verify's Generated step") {
				t.Errorf("standard error doesn't say why:\n%s", result.stderr)
			}
			if ran := kept.list(); len(ran) != 0 {
				t.Errorf("the generators %v ran", ran)
			}
			expectTree(t, directory, map[string]string{"index.txt": "old\n"})
		})
	}
	for _, variables := range []map[string]string{{"STEWARD_RUN_REASON": "Local"}, {}} {
		directory := t.TempDir()
		result := runCommand(t, generatorsProject(answering(&journal{}, "index", map[string]string{"index.txt": "new\n"})), setup{
			arguments: []string{"generate"}, directory: directory, variables: variables,
		})
		expectExit(t, result, 0)
		expectTree(t, directory, map[string]string{"index.txt": "new\n"})
	}
}

// wordsProject holds generators in a group, each reading one declared before it, every one noting in kept that it ran.
func wordsProject(kept *journal) steward.Project {
	return generatorsProject(
		answering(kept, "schema", nil),
		steward.Generator{Name: "graphql", Description: "what the schema's queries make", Generators: []steward.Generator{
			withReads(answering(kept, "types", nil), "schema"),
			withReads(answering(kept, "client", nil), "graphql types"),
		}},
		answering(kept, "docs", nil),
	)
}

// withReads is generator reading the generators read names.
func withReads(generator steward.Generator, read ...string) steward.Generator {
	generator.Reads = read
	return generator
}

// TestGenerateRunsWhatItsWordsReachAndWhatTheyRead runs every generator for no words, every one a group holds for the
// group's word, one for its full words, and before them each generator they read, however deep, in the order declared.
func TestGenerateRunsWhatItsWordsReachAndWhatTheyRead(t *testing.T) {
	t.Parallel()
	for _, given := range []struct {
		words []string
		ran   []string
	}{
		{words: nil, ran: []string{"schema", "types", "client", "docs"}},
		{words: []string{"graphql"}, ran: []string{"schema", "types", "client"}},
		{words: []string{"graphql", "client"}, ran: []string{"schema", "types", "client"}},
		{words: []string{"graphql", "types"}, ran: []string{"schema", "types"}},
		{words: []string{"docs"}, ran: []string{"docs"}},
	} {
		t.Run(strings.Join(append([]string{"generate"}, given.words...), " "), func(t *testing.T) {
			t.Parallel()
			kept := &journal{}
			result := runCommand(t, wordsProject(kept), setup{arguments: append([]string{"generate"}, given.words...)})
			expectExit(t, result, 0)
			if ran := kept.list(); !slices.Equal(ran, given.ran) {
				t.Errorf("ran %v, want %v", ran, given.ran)
			}
		})
	}
}

// TestGenerateStopsAtTheGeneratorThatFailed exits 1, naming the generator that failed with its words and lines on
// standard error, leaves what earlier generators wrote written, and runs no later generator.
func TestGenerateStopsAtTheGeneratorThatFailed(t *testing.T) {
	t.Parallel()
	kept := &journal{}
	directory := t.TempDir()
	project := generatorsProject(
		answering(kept, "first", map[string]string{"first.txt": "first\n"}),
		failing(kept, "broken"),
		answering(kept, "last", map[string]string{"last.txt": "last\n"}),
	)
	result := runCommand(t, project, setup{arguments: []string{"generate"}, directory: directory})
	expectExit(t, result, 1)
	if !strings.Contains(result.stderr, "steward generate: broken failed: it couldn't read its source\n  open source.txt: no such file\n") {
		t.Errorf("standard error doesn't name the generator that failed:\n%s", result.stderr)
	}
	if ran := kept.list(); !slices.Equal(ran, []string{"first", "broken"}) {
		t.Errorf("ran %v, want first and broken alone", ran)
	}
	expectTree(t, directory, map[string]string{"first.txt": "first\n"})
}

// TestGenerateTakesWordsAndHelpAlone says what generate does and what its words reach to --help, writing nothing, and
// refuses a word that reaches no generator, a flag, and anything after one generator's words or beside --help, naming
// what it was given and listing the generators there are, or those a group holds.
func TestGenerateTakesWordsAndHelpAlone(t *testing.T) {
	t.Parallel()
	for _, given := range []struct {
		name      string
		arguments []string
		exit      int
		says      []string
	}{
		{name: "Help", arguments: []string{"--help"}, exit: 0, says: []string{"steward generate [<words>]", "Generators:", "  schema ", "  graphql types ", "  graphql client ", "  docs "}},
		{name: "AGroupsHelp", arguments: []string{"graphql", "--help"}, exit: 0, says: []string{"steward generate graphql [<words>]", "What the schema's queries make", "  graphql types ", "  graphql client "}},
		{name: "AGeneratorsHelp", arguments: []string{"graphql", "client", "--help"}, exit: 0, says: []string{"steward generate graphql client\n", "The client files", "Runs first the generators it reads: graphql types"}},
		{name: "AWordNamingNothing", arguments: []string{"nothing"}, exit: 2, says: []string{`steward generate holds no generator "nothing"; the generators there are: schema, graphql types, graphql client, docs`}},
		{name: "AGroupsWordNamingNothing", arguments: []string{"graphql", "nothing"}, exit: 2, says: []string{`steward generate graphql holds no generator "nothing"; the generators it holds: graphql types, graphql client`}},
		{name: "AFlag", arguments: []string{"--report", "Log"}, exit: 2, says: []string{`steward generate takes no flag but --help, and was given "--report"`}},
		{name: "AFlagAfterWords", arguments: []string{"docs", "--report=Log"}, exit: 2, says: []string{`steward generate docs takes no flag but --help, and was given "--report"`}},
		{name: "AfterOneGenerator", arguments: []string{"docs", "more"}, exit: 2, says: []string{`steward generate docs is one generator and takes nothing after its words, and was given "more"; the generators there are`}},
		{name: "BesideHelp", arguments: []string{"--help", "docs"}, exit: 2, says: []string{`steward generate --help takes nothing beside it, and was given "docs"`}},
	} {
		t.Run(given.name, func(t *testing.T) {
			t.Parallel()
			kept := &journal{}
			directory := t.TempDir()
			result := runCommand(t, wordsProject(kept), setup{arguments: append([]string{"generate"}, given.arguments...), directory: directory})
			expectExit(t, result, given.exit)
			said := result.stdout
			if given.exit != 0 {
				said = result.stderr
			}
			for _, words := range given.says {
				if !strings.Contains(said, words) {
					t.Errorf("it doesn't say %q:\n%s", words, said)
				}
			}
			if ran := kept.list(); len(ran) != 0 {
				t.Errorf("the generators %v ran", ran)
			}
			expectTree(t, directory, map[string]string{})
		})
	}
}

// TestAProjectWithoutAGeneratorHoldsNoGenerate refuses generate for a project holding no generator, leaves generate out
// of --help, and names no generator in describe's declaration; a project holding one names generate in --help.
func TestAProjectWithoutAGeneratorHoldsNoGenerate(t *testing.T) {
	t.Parallel()
	project := verifyProject(step(&journal{}, "Tests", report.PhaseTest, nil))
	refused := runCommand(t, project, setup{arguments: []string{"generate"}})
	expectExit(t, refused, 2)
	if !strings.Contains(refused.stderr, "this project holds no generator") {
		t.Errorf("standard error doesn't say why:\n%s", refused.stderr)
	}
	help := runCommand(t, project, setup{arguments: []string{"--help"}})
	expectExit(t, help, 0)
	if strings.Contains(help.stdout, "generate") {
		t.Errorf("--help names generate:\n%s", help.stdout)
	}
	held := runCommand(t, generatorsProject(answering(&journal{}, "index", nil)), setup{arguments: []string{"--help"}})
	if !strings.Contains(held.stdout, "The standard commands that judge nothing:\n  generate   write every derived file from its sources\n  run ") {
		t.Errorf("--help of a project holding a generator doesn't name generate:\n%s", held.stdout)
	}
	described := runCommand(t, project, setup{arguments: []string{"describe", "--report", "Log"}})
	expectExit(t, described, 0)
	if declaration := readLog(t, described).Objects[1].Object.(report.Declaration); declaration.Generators != nil {
		t.Errorf("the declaration names the generators %v", declaration.Generators)
	}
}

// TestDescribeNamesTheGenerators names each generator in describe's declaration by its full words with what it
// derives, in the order generate runs them, verify's steps holding the library's Generated first in Check, and no
// command the declaration names is generate.
func TestDescribeNamesTheGenerators(t *testing.T) {
	t.Parallel()
	result := runCommand(t, wordsProject(&journal{}), setup{arguments: []string{"describe", "--report", "Log"}})
	expectExit(t, result, 0)
	declaration := readLog(t, result).Objects[1].Object.(report.Declaration)
	want := []report.DeclaredGenerator{
		{Name: "schema", Description: "the schema files"},
		{Name: "graphql types", Description: "the types files"},
		{Name: "graphql client", Description: "the client files"},
		{Name: "docs", Description: "the docs files"},
	}
	if !slices.Equal(declaration.Generators, want) {
		t.Errorf("the declaration names the generators %v, want %v", declaration.Generators, want)
	}
	var steps []string
	for _, command := range declaration.Commands {
		if command.Command != report.CommandVerify {
			t.Errorf("the declaration names the command %s", command.Command)
			continue
		}
		for _, declared := range command.Steps {
			steps = append(steps, string(declared.Phase)+" "+declared.Name)
		}
	}
	if !slices.Equal(steps, []string{"Preflight FirstParent", "Build Compile", "Check Generated", "Check Vet"}) {
		t.Errorf("verify declares the steps %v", steps)
	}
	if !strings.Contains(result.stdout, "generate runs, in order:\n  schema          the schema files\n  graphql types   the types files\n") {
		t.Errorf("describe's words don't name the generators:\n%s", result.stdout)
	}
}

// TestGeneratorsThatDontReadAreRefused refuses, exit 2 and before any generator or step runs, a project whose
// generators break the grammar or the ways a generator makes its files, on every run of its steward: generate, verify,
// describe and run.
func TestGeneratorsThatDontReadAreRefused(t *testing.T) {
	t.Parallel()
	answer := func(*steward.Context) (steward.Generated, error) { return steward.Generated{}, nil }
	generator := func(name string) steward.Generator {
		return steward.Generator{Name: name, Description: "x", Generate: answer}
	}
	write := writing(nil)
	sixtyFive := make([]steward.Generator, report.GeneratorsBound+1)
	for index := range sixtyFive {
		sixtyFive[index] = generator(fmt.Sprintf("table%d", index))
	}
	for _, declared := range []struct {
		name       string
		generators []steward.Generator
		says       string
	}{
		{"Unnamed", []steward.Generator{generator("")}, `the project's generator "" isn't named as a command is`},
		{"NamedOutsideTheGrammar", []steward.Generator{generator("Tables")}, `the project's generator "Tables" isn't named as a command is`},
		{"AStandardCommandsWord", []steward.Generator{generator("verify")}, "the project's generator verify has a standard command's name"},
		{"GenerateFirst", []steward.Generator{generator("generate")}, "the project's generator generate has a standard command's name"},
		{"NamedTwice", []steward.Generator{generator("tables"), generator("tables")}, "the project names two generators tables"},
		{"NamedTwiceInAGroup", []steward.Generator{{Name: "graphql", Description: "x", Generators: []steward.Generator{generator("types"), generator("types")}}}, "the project's group graphql names two generators types"},
		{"NoDescription", []steward.Generator{{Name: "tables", Generate: answer}}, "the project's generator tables has no description"},
		{"AGroupHoldingNone", []steward.Generator{{Name: "graphql", Description: "x", Generators: []steward.Generator{}}}, "the project's group graphql holds no generator"},
		{"AGroupThatMakes", []steward.Generator{{Name: "graphql", Description: "x", Owns: []string{"graphql"}, Generators: []steward.Generator{generator("types")}}}, "the project's group graphql holds generators and makes nothing itself"},
		{"SixtyFive", sixtyFive, "the project holds 65 generators, and a declaration holds at most 64"},
		{"ReadingOneDeclaredAfter", []steward.Generator{withReads(generator("types"), "schema"), generator("schema")}, "the project's generator types reads schema, which is declared after it"},
		{"ReadingItself", []steward.Generator{withReads(generator("types"), "types")}, "the project's generator types reads types, which is declared after it"},
		{"ReadingNone", []steward.Generator{withReads(generator("types"), "schema")}, `the project's generator types reads "schema", which names no generator`},
		{"NoWay", []steward.Generator{{Name: "tables", Description: "x"}}, "has no Generate, Write or InPlace tool"},
		{"TwoWays", []steward.Generator{{Name: "tables", Description: "x", Owns: []string{"tables"}, Generate: answer, Write: write}}, "makes its files one way"},
		{"OwnsNothing", []steward.Generator{{Name: "tables", Description: "x", Write: write}}, "the project's generator tables owns nothing"},
		{"OwnsOutsideTheRoot", []steward.Generator{{Name: "tables", Description: "x", Owns: []string{"../tables"}, Write: write}}, "relative to the project's root"},
		{"SubmodulesWithoutInPlace", []steward.Generator{{Name: "tables", Description: "x", Owns: []string{"tables"}, Write: write, Submodules: true}}, "asks for Submodules and has no InPlace tool"},
		{"AGroupAskingForSubmodules", []steward.Generator{{Name: "graphql", Description: "x", Submodules: true, Generators: []steward.Generator{generator("types")}}}, "the project's group graphql holds generators and makes nothing itself"},
		{"RunToolWithoutInPlace", []steward.Generator{{Name: "tables", Description: "x", Owns: []string{"tables"}, Write: write, RunTool: (*steward.Context).RunTool}}, "has a RunTool and no InPlace tool"},
		{"OwnsWhatAnotherOwns", []steward.Generator{{Name: "tables", Description: "x", Owns: []string{"generated"}, Write: write}, {Name: "golden", Description: "x", Owns: []string{"generated/golden"}, Write: write}}, "the generators tables and golden both own generated"},
	} {
		t.Run(declared.name, func(t *testing.T) {
			t.Parallel()
			fake := &fakeTools{does: func(context.Context, steward.ToolCommand) (steward.ToolExit, error) {
				t.Error("a tool ran for a project that is refused")
				return steward.ToolExit{}, nil
			}}
			for _, arguments := range [][]string{{"generate"}, {"verify"}, {"describe"}, {"run", "--", "true"}} {
				result := runCommand(t, generatorsProject(declared.generators...), setup{arguments: arguments, tools: fake.runner()})
				expectExit(t, result, 2)
				if !strings.Contains(result.stderr, declared.says) {
					t.Errorf("%s's standard error doesn't say %q:\n%s", arguments[0], declared.says, result.stderr)
				}
			}
		})
	}
}

// TestAGroupsWordMayBeAStandardCommands reads a standard command's word inside a group, since only a first word stands
// where a standard command is reached.
func TestAGroupsWordMayBeAStandardCommands(t *testing.T) {
	t.Parallel()
	kept := &journal{}
	project := generatorsProject(steward.Generator{Name: "orm", Description: "x", Generators: []steward.Generator{answering(kept, "verify", nil)}})
	expectExit(t, runCommand(t, project, setup{arguments: []string{"generate", "orm", "verify"}}), 0)
	if ran := kept.list(); !slices.Equal(ran, []string{"verify"}) {
		t.Errorf("ran %v", ran)
	}
}

// TestNoProjectStepIsNamedGenerated refuses a project naming a step of its own Generated, the library's own step's
// name, on any command.
func TestNoProjectStepIsNamedGenerated(t *testing.T) {
	t.Parallel()
	for _, project := range []steward.Project{
		verifyProject(step(&journal{}, "Generated", report.PhaseCheck, nil)),
		{Name: "example", Release: &steward.Command{Steps: []steward.Step{step(&journal{}, "Generated", report.PhaseBuild, nil)}}},
	} {
		result := runCommand(t, project, setup{arguments: []string{"describe"}})
		expectExit(t, result, 2)
		if !strings.Contains(result.stderr, "names a step Generated, which is the library's own step's name") {
			t.Errorf("standard error doesn't say why:\n%s", result.stderr)
		}
	}
}

// TestTheGeneratedStepHoldsTheTreeToItsGenerators runs every generator in verify's Generated step, first in Check, and
// writes nothing: each file that differs, that the tree lacks, or that the tree holds though its generator no longer
// makes it is a Generated Finding naming `steward generate <words>`, each generator with any is one Failure naming that
// command, and a generator that fails is a Failure naming it while the next still runs. Once generate has written the
// tree, verify passes.
func TestTheGeneratedStepHoldsTheTreeToItsGenerators(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	before := map[string]string{"tables/table.txt": "old\n", "tables/stale.txt": "stale\n", "golden.txt": "old\n", "index.txt": "index\n"}
	writeFiles(t, directory, before)
	generators := []steward.Generator{
		{Name: "tables", Description: "the tables", Owns: []string{"tables"}, Write: writing(map[string]string{
			"tables/table.txt":   "new\n",
			"tables/missing.txt": "missing\n",
		})},
		failing(&journal{}, "broken"),
		answering(&journal{}, "golden", map[string]string{"golden.txt": "new\n"}),
		answering(&journal{}, "index", map[string]string{"index.txt": "index\n"}),
	}

	result := runCommand(t, generatorsProject(generators...), setup{arguments: []string{"verify", "--report", "Log"}, directory: directory})
	expectExit(t, result, 1)
	read := readLog(t, result)
	expectReport(t, read,
		"Begin Verify", "Started Compile", "Ended Compile Passed", "Started Generated",
		"Finding Generated tables/missing.txt Generated", "Finding Generated tables/table.txt Generated",
		"Finding Generated tables/stale.txt Generated",
		"Failure Generated: 3 files drifted from what steward generate tables makes, each named in a Generated finding: run steward generate tables, then commit what it writes",
		"Failure Generated: the generator broken failed: it couldn't read its source",
		"Finding Generated golden.txt Generated",
		"Failure Generated: 1 file drifted from what steward generate golden makes, named in a Generated finding: run steward generate golden, then commit what it writes",
		"Ended Generated Failed", "Ended Vet Skipped", "End Failed",
	)
	messages := map[string]string{}
	for _, object := range read.Objects {
		if finding, isFinding := object.Object.(report.Finding); isFinding {
			messages[*finding.File] = finding.Message
		}
		if failure, isFailure := object.Object.(report.Failure); isFailure && strings.Contains(failure.Message, "broken") {
			if failure.Rerun == nil || *failure.Rerun != "steward generate broken" || !slices.Equal(failure.Lines, []string{"open source.txt: no such file"}) {
				t.Errorf("the broken generator's Failure holds rerun %v and lines %q", failure.Rerun, failure.Lines)
			}
		}
	}
	for file, says := range map[string]string{
		"tables/table.txt":   "its bytes aren't what steward generate tables makes: run it, then commit what it writes",
		"tables/missing.txt": "steward generate tables makes it and the tree lacks it: run it, then commit what it writes",
		"tables/stale.txt":   "no generator makes it any more: run steward generate tables, then commit its removal",
		"golden.txt":         "its bytes aren't what steward generate golden makes: run it, then commit what it writes",
	} {
		if messages[file] != says {
			t.Errorf("the Finding for %s says %q, want %q", file, messages[file], says)
		}
	}
	expectTree(t, directory, before)

	working := slices.Delete(slices.Clone(generators), 1, 2)
	expectExit(t, runCommand(t, generatorsProject(working...), setup{arguments: []string{"generate"}, directory: directory}), 0)
	clean := runCommand(t, generatorsProject(working...), setup{arguments: []string{"verify", "--report", "Log"}, directory: directory})
	expectExit(t, clean, 0)
	expectReport(t, readLog(t, clean),
		"Begin Verify", "Started Compile", "Ended Compile Passed", "Started Generated", "Ended Generated Passed",
		"Started Vet", "Ended Vet Passed", "End Passed",
	)
}

// TestAGeneratorsAnswerStaysUnderTheRoot fails a generator, on generate and verify alike, that answers a path outside
// the project's root, one both made and no longer made, or a directory as no longer made, writing nothing it answered.
func TestAGeneratorsAnswerStaysUnderTheRoot(t *testing.T) {
	t.Parallel()
	for _, given := range []struct {
		name    string
		files   map[string]string
		retired []string
		says    string
	}{
		{name: "Outside", files: map[string]string{"../outside.txt": "x\n"}, says: `and it answered "../outside.txt"`},
		{name: "Absolute", files: map[string]string{"/outside.txt": "x\n"}, says: `and it answered "/outside.txt"`},
		{name: "RetiredOutside", retired: []string{"../outside.txt"}, says: `and it answered "../outside.txt" as no longer made`},
		{name: "Both", files: map[string]string{"index.txt": "x\n"}, retired: []string{"index.txt"}, says: "index.txt is answered as both made and no longer made"},
		{name: "ADirectory", retired: []string{"kept"}, says: "kept is a directory"},
	} {
		t.Run(given.name, func(t *testing.T) {
			t.Parallel()
			directory := t.TempDir()
			before := map[string]string{"kept/a.txt": "a\n"}
			writeFiles(t, directory, before)
			project := generatorsProject(answering(&journal{}, "index", given.files, given.retired...))
			generated := runCommand(t, project, setup{arguments: []string{"generate"}, directory: directory})
			expectExit(t, generated, 1)
			if !strings.Contains(generated.stderr, "steward generate: index failed: ") || !strings.Contains(generated.stderr, given.says) {
				t.Errorf("generate's standard error doesn't say %q:\n%s", given.says, generated.stderr)
			}
			verified := runCommand(t, project, setup{arguments: []string{"verify"}, directory: directory})
			expectExit(t, verified, 1)
			if !strings.Contains(verified.stderr, "the generator index failed: ") || !strings.Contains(verified.stderr, given.says) {
				t.Errorf("verify's standard error doesn't say %q:\n%s", given.says, verified.stderr)
			}
			expectTree(t, directory, before)
		})
	}
}

// inPlaceTool is a fake that answers an in-place generator's tool, writing in the tree it runs in as one that can
// write nowhere else does, and exiting exit.
func inPlaceTool(exit int) *fakeTools {
	return &fakeTools{does: func(_ context.Context, command steward.ToolCommand) (steward.ToolExit, error) {
		writeFilesQuietly(command.Directory, map[string]string{"tables/table.txt": "new\n", "tables/deep/added.txt": "added\n"})
		_ = os.Remove(filepath.Join(command.Directory, "tables", "retired.txt"))
		_ = os.Chmod(filepath.Join(command.Directory, "tables", "kept.txt"), 0o600)
		return steward.ToolExit{Code: exit}, nil
	}}
}

// writeFilesQuietly is writeFiles for a fake tool, which has no test to fail.
func writeFilesQuietly(root string, files map[string]string) {
	for file, content := range files {
		full := filepath.Join(root, filepath.FromSlash(file))
		_ = os.MkdirAll(filepath.Dir(full), 0o755)
		_ = os.WriteFile(full, []byte(content), 0o644)
	}
}

// inPlaceGenerator is a generator whose tool writes only in place.
func inPlaceGenerator() steward.Generator {
	return steward.Generator{Name: "tables", Description: "the tables", Owns: []string{"tables"}, InPlace: &steward.Tool{Name: "generate"}}
}

// TestGenerateRunsAnInPlaceToolInTheRoot runs a generator whose tool writes only in place in the project's root, puts
// what it owns back as it was, and writes what the tool left as any generator's answer: a file it changed, one it
// added, and the removal of one it no longer makes. A file's bytes are what generate writes, so a file whose
// permissions the tool changed is left as it was.
func TestGenerateRunsAnInPlaceToolInTheRoot(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	writeFiles(t, directory, map[string]string{"tables/table.txt": "old\n", "tables/retired.txt": "retired\n", "tables/kept.txt": "kept\n"})
	fake := inPlaceTool(0)
	result := runCommand(t, generatorsProject(inPlaceGenerator()), setup{arguments: []string{"generate"}, directory: directory, tools: fake.runner()})
	expectExit(t, result, 0)
	for _, line := range []string{"tables: wrote tables/deep/added.txt\n", "tables: wrote tables/table.txt\n", "tables: removed tables/retired.txt\n"} {
		if !strings.Contains(result.stdout, line) {
			t.Errorf("standard output doesn't say %q:\n%s", line, result.stdout)
		}
	}
	expectTree(t, directory, map[string]string{"tables/table.txt": "new\n", "tables/deep/added.txt": "added\n", "tables/kept.txt": "kept\n"})
	if information, failure := os.Stat(filepath.Join(directory, "tables", "kept.txt")); failure != nil || information.Mode().Perm() != 0o644 {
		t.Errorf("kept.txt is %v, %v, want its permissions put back", information, failure)
	}
	if commands := fake.commands(); len(commands) != 1 || commands[0].Directory != directory {
		t.Errorf("the tool ran %+v, want once in the root", commands)
	}
}

// TestGenerateLeavesTheTreeWhenAnInPlaceToolFails puts the tree back exactly as it was when the tool fails, a directory
// the tool made taken away, and exits 1 naming the generator and the tool's exit.
func TestGenerateLeavesTheTreeWhenAnInPlaceToolFails(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	before := map[string]string{"tables/table.txt": "old\n", "tables/retired.txt": "retired\n", "tables/kept.txt": "kept\n"}
	writeFiles(t, directory, before)
	result := runCommand(t, generatorsProject(inPlaceGenerator()), setup{arguments: []string{"generate"}, directory: directory, tools: inPlaceTool(3).runner()})
	expectExit(t, result, 1)
	if !strings.Contains(result.stderr, "steward generate: tables failed: generate exited 3") {
		t.Errorf("standard error doesn't say the tool failed:\n%s", result.stderr)
	}
	expectTree(t, directory, before)
	if _, failure := os.Stat(filepath.Join(directory, "tables", "deep")); !errors.Is(failure, os.ErrNotExist) {
		t.Errorf("the directory the tool made is still there: %v", failure)
	}
}

// TestGenerateFailsAnInPlaceToolThatDidNoWork fails a generator whose RunTool says its tool did no work though it
// exited 0, with the hook's words and lines, and puts the tree back.
func TestGenerateFailsAnInPlaceToolThatDidNoWork(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	before := map[string]string{"tables/table.txt": "old\n", "tables/retired.txt": "retired\n", "tables/kept.txt": "kept\n"}
	writeFiles(t, directory, before)
	generator := inPlaceGenerator()
	generator.RunTool = func(stepContext *steward.Context, tool steward.Tool) (steward.ToolResult, error) {
		result, failure := stepContext.RunTool(tool)
		if failure != nil || result.Failed() {
			return result, failure
		}
		return result, &steward.GeneratorFailure{Message: "it ran nothing", Lines: []string{"no work to do"}}
	}
	result := runCommand(t, generatorsProject(generator), setup{arguments: []string{"generate"}, directory: directory, tools: inPlaceTool(0).runner()})
	expectExit(t, result, 1)
	if !strings.Contains(result.stderr, "steward generate: tables failed: it ran nothing\n  no work to do\n") {
		t.Errorf("standard error doesn't hold the hook's words:\n%s", result.stderr)
	}
	expectTree(t, directory, before)
}

// TestGenerateFailsAFileOutsideWhatItOwns fails a generator that made a file outside its Owns, since nothing would ever
// remove it, and writes nothing it made.
func TestGenerateFailsAFileOutsideWhatItOwns(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	project := generatorsProject(steward.Generator{Name: "tables", Description: "the tables", Owns: []string{"tables"}, Write: writing(map[string]string{
		"tables/table.txt": "new\n",
		"elsewhere.txt":    "stray\n",
	})})
	result := runCommand(t, project, setup{arguments: []string{"generate"}, directory: directory})
	expectExit(t, result, 1)
	if !strings.Contains(result.stderr, "steward generate: tables failed: it made 1 file outside what it owns, which nothing would ever write or remove\n  elsewhere.txt\n") {
		t.Errorf("standard error doesn't say why:\n%s", result.stderr)
	}
	expectTree(t, directory, map[string]string{})
}
