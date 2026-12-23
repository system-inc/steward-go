package steward_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// Holds verify's Generated step and generate to libraries/nexus/source/steward/contract/Commands.md's words on a
// generator's kept verdict: each generator that says what it reads is kept and replayed apart, by verify and generate
// alike under one key, and keeps nothing its key couldn't see change. Each tree is a stepVerdictTree, so nothing reads
// the machine's git or go; generators judged on a commit are in generator_verdicts_commit_test.go, on git's own objects.

// generate runs generate of project in the tree with its keeper, its clock started as verify's is.
func (tree *stepVerdictTree) generate(project steward.Project, arguments ...string) ran {
	tree.t.Helper()
	clock := fakeClockStart.Add(time.Duration(tree.runs) * time.Minute)
	tree.runs++
	return runCommand(tree.t, project, setup{
		arguments:    append([]string{"generate"}, arguments...),
		directory:    tree.root,
		stepVerdicts: tree.keeper(),
		clock:        fakeClockFrom(clock),
	})
}

// reading is generator saying it reads the files globs match.
func reading(generator steward.Generator, globs ...string) steward.Generator {
	generator.Inputs = &steward.GeneratorInputs{Files: globs}
	return generator
}

// twoGenerators is a project holding a generator of tables/ from source/ and one of index/ from other/, each noting in
// kept that it ran, and a tree that holds what both make.
func twoGenerators(tree *stepVerdictTree, kept *journal) steward.Project {
	tree.write("tables/table.txt", "table\n")
	tree.write("index/index.txt", "index\n")
	return steward.Project{Name: "example", Inputs: []string{"EXAMPLE_TIER"}, Verify: &steward.Command{}, Generators: []steward.Generator{
		reading(answering(kept, "tables", map[string]string{"tables/table.txt": "table\n"}), "source/**", "tables/**"),
		reading(answering(kept, "index", map[string]string{"index/index.txt": "index\n"}), "other/**", "index/**"),
	}}
}

// generatorUnits are the Generated step's units in a report: each one's name, outcome and why it ran.
func generatorUnits(t *testing.T, result ran) []string {
	t.Helper()
	units := []string{}
	for _, read := range readLog(t, result).Objects {
		if unit, isUnit := read.Object.(report.UnitEnded); isUnit && unit.Step == "Generated" {
			said := unit.Name + " " + string(unit.Outcome)
			if unit.Outcome == report.StepReplayed && unit.Seconds != 0 {
				t.Errorf("the replayed unit %s took %v seconds, want 0", unit.Name, unit.Seconds)
			}
			if unit.Why != nil {
				said += ": " + *unit.Why
			}
			units = append(units, said)
		}
	}
	return units
}

func expectUnits(t *testing.T, result ran, want ...string) {
	t.Helper()
	if got := generatorUnits(t, result); !slices.Equal(got, want) {
		t.Errorf("the units are\n  %s\nwant\n  %s\nstandard error:\n%s", strings.Join(got, "\n  "), strings.Join(want, "\n  "), result.stderr)
	}
}

func expectGeneratorsRan(t *testing.T, kept *journal, want ...string) {
	t.Helper()
	if got := kept.list(); !slices.Equal(got, want) {
		t.Errorf("the generators ran %v, want %v", got, want)
	}
}

const noKeptRun = "no kept green run of these inputs"

func TestEachGeneratorIsKeptAndReplayedApart(t *testing.T) {
	t.Parallel()
	tree, kept := newStepVerdictTree(t), &journal{}
	project := twoGenerators(tree, kept)
	first := tree.verify(project, nil, time.Time{})
	expectExit(t, first, 0)
	expectUnits(t, first, "tables Passed: "+noKeptRun, "index Passed: "+noKeptRun)
	if !strings.Contains(first.stdout, "Generated runs tables: "+noKeptRun+"\n") {
		t.Errorf("standard output doesn't say why tables runs:\n%s", first.stdout)
	}
	verdicts := keptStepVerdicts(t, tree.store())
	if len(verdicts) != 2 {
		t.Fatalf("%d verdicts kept, want one a generator: %v", len(verdicts), verdicts)
	}
	want := []string{
		"contract 1", "keying 1", `project "example"`, "command Verify",
		"runtime go go1.27.4", `variable CGO_ENABLED "0"`, `variable GOEXPERIMENT ""`, `variable GOFLAGS ""`, `variable GOARM64 "v8.0"`,
		`variable GO111MODULE ""`, `variable GOWORK ""`, "platform darwin arm64 25.2.0",
		`build "go.mod" ` + digestOf(stewardGoMod), `build "go.sum" missing`,
		`build "steward/main.go" ` + digestOf("package main\n\nfunc main() {}\n"),
		`settings "steward/main.go" ` + digestOf("package main\n\nfunc main() {}\n"),
		`step Check "Generated"`, `unit "tables"`,
		`file "source/lint.go" ` + digestOf("package source\n"),
		`file "source/rules/quotes.go" ` + digestOf("package rules\n"),
		`file "tables/table.txt" ` + digestOf("table\n"),
	}
	named := false
	for _, verdict := range verdicts {
		if verdict.Subject == "example verify Generated tables" {
			named = true
			if !slices.Equal(verdict.Inputs, want) || len(verdict.Reads) != 0 {
				t.Errorf("the key's lines are\n  %s\nwant\n  %s\nreads %v", strings.Join(verdict.Inputs, "\n  "), strings.Join(want, "\n  "), verdict.Reads)
			}
		}
	}
	if !named {
		t.Errorf("no verdict is the tables generator's: %v", verdicts)
	}

	// A replay marks each verdict's file as used, so the prune counts from it.
	long := fakeClockStart.Add(-20 * 24 * time.Hour)
	for key := range verdicts {
		if failure := os.Chtimes(filepath.Join(tree.store(), key+".json"), long, long); failure != nil {
			t.Fatal(failure)
		}
	}
	second := tree.verify(project, nil, time.Time{})
	expectExit(t, second, 0)
	for key := range verdicts {
		if used := lastUsed(t, tree.store(), key); used.Before(fakeClockStart) {
			t.Errorf("the replayed verdict %s was last used %v, want this run's time", key, used)
		}
	}
	expectUnits(t, second, "tables Replayed", "index Replayed")
	expectReport(t, readLog(t, second), "Begin Verify", "Started Generated", "Unit Generated tables", "Unit Generated index", "Ended Generated Replayed", "End Passed")
	if !strings.Contains(second.stdout, "from the Local run of "+exampleCommit[:12]+"\n") {
		t.Errorf("standard output doesn't say what Generated replays:\n%s", second.stdout)
	}
	expectGeneratorsRan(t, kept, "tables", "index")

	// A change to one generator's inputs runs that generator alone, and the step then passes.
	tree.write("source/lint.go", "package source // changed\n")
	third := tree.verify(project, nil, time.Time{})
	expectExit(t, third, 0)
	expectUnits(t, third, "tables Passed: "+noKeptRun, "index Replayed")
	expectGeneratorsRan(t, kept, "tables", "index", "tables")

	// The step that replays both names the earlier of the two runs.
	fourth := tree.verify(project, nil, time.Time{})
	from := replayedFrom(t, fourth, "Generated")
	earliest := fakeClockStart.Add(time.Minute).UnixMilli()
	if from == nil || from.Commit != exampleCommit || int64(from.RecordedAtInMilliseconds) >= earliest {
		t.Errorf("Generated replays from %+v, want the first run's verdict, kept before %d", from, earliest)
	}

	// A file it makes, edited by hand, moves its key, so the edit is found.
	tree.write("tables/table.txt", "edited\n")
	fifth := tree.verify(project, nil, time.Time{})
	expectExit(t, fifth, 1)
	expectUnits(t, fifth, "tables Failed: "+noKeptRun, "index Replayed")
}

func TestAGeneratorThatSaysNothingOfItsReadsKeepsNoneOfThem(t *testing.T) {
	t.Parallel()
	tree, kept := newStepVerdictTree(t), &journal{}
	project := twoGenerators(tree, kept)
	project.Generators[1].Inputs = nil
	for range 2 {
		result := tree.verify(project, nil, time.Time{})
		expectExit(t, result, 0)
		expectReport(t, readLog(t, result), "Begin Verify", "Started Generated", "Ended Generated Passed", "End Passed")
	}
	expectExit(t, tree.generate(project), 0)
	expectGeneratorsRan(t, kept, "tables", "index", "tables", "index", "tables", "index")
	if verdicts := keptStepVerdicts(t, tree.store()); len(verdicts) != 0 {
		t.Errorf("a project with a generator that says nothing kept %v", verdicts)
	}
}

func TestAGeneratedStepThatFailedKeepsNothing(t *testing.T) {
	t.Parallel()
	tree, kept := newStepVerdictTree(t), &journal{}
	project := twoGenerators(tree, kept)
	tree.write("index/index.txt", "old\n")
	result := tree.verify(project, nil, time.Time{})
	expectExit(t, result, 1)
	expectUnits(t, result, "tables Passed: "+noKeptRun, "index Failed: "+noKeptRun)
	if verdicts := keptStepVerdicts(t, tree.store()); len(verdicts) != 0 {
		t.Errorf("a failed step kept %v", verdicts)
	}
}

// TestAGeneratorKeepsNothingItsKeyCouldntSeeChange keeps nothing of a generator one of whose files its key holds no
// line for, on verify and generate alike, since an edit of that file by hand would replay green.
func TestAGeneratorKeepsNothingItsKeyCouldntSeeChange(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		globs   []string
		retired []string
		ignored bool
		says    string
	}{
		{name: "MadeOutsideItsGlobs", globs: []string{"source/**"}, says: "writes tables/table.txt, which no glob it reads matches, so its verdict isn't kept"},
		{name: "RetiredOutsideItsGlobs", globs: []string{"tables/**"}, retired: []string{"old/table.txt"}, says: "writes old/table.txt, which no glob it reads matches, so its verdict isn't kept"},
		{name: "IgnoredByGit", globs: []string{"tables/**"}, ignored: true, says: "writes tables/table.txt, which git doesn't list among the tree's files, so its verdict isn't kept"},
	} {
		for _, command := range []string{"verify", "generate"} {
			t.Run(row.name+"/"+command, func(t *testing.T) {
				t.Parallel()
				tree := newStepVerdictTree(t)
				tree.write("tables/table.txt", "table\n")
				keeper := tree.keeper()
				if row.ignored {
					keeper = withoutTables(keeper)
				}
				project := steward.Project{Name: "example", Verify: &steward.Command{}, Generators: []steward.Generator{
					reading(answering(&journal{}, "tables", map[string]string{"tables/table.txt": "table\n"}, row.retired...), row.globs...),
				}}
				result := runCommand(t, project, setup{arguments: []string{command}, directory: tree.root, stepVerdicts: keeper})
				expectExit(t, result, 0)
				if said := "steward " + command + ": the generator tables " + row.says + "\n"; !strings.Contains(result.stderr, said) {
					t.Errorf("standard error doesn't say %q:\n%s", said, result.stderr)
				}
				if verdicts := keptStepVerdicts(t, tree.store()); len(verdicts) != 0 {
					t.Errorf("it kept %v", verdicts)
				}
			})
		}
	}
}

// withoutTables is keeper listing no file under tables/, as git lists none it ignores.
func withoutTables(keeper steward.StepVerdictKeeper) steward.StepVerdictKeeper {
	unlisted := func(files []string) []string {
		return slices.DeleteFunc(files, func(file string) bool { return strings.HasPrefix(file, "tables/") })
	}
	return steward.StepVerdictKeeper{Read: func(bounded context.Context, root string, variables map[string]string, history steward.TreeHistory) (steward.StepVerdictSources, error) {
		sources, failure := keeper.Read(bounded, root, variables, history)
		sources.Files = unlisted(sources.Files)
		list := sources.ListFiles
		sources.ListFiles = func(bounded context.Context) (steward.TreeFiles, error) {
			again, failure := list(bounded)
			again.Files = unlisted(again.Files)
			return again, failure
		}
		return sources, failure
	}}
}

func TestAGeneratorThatChangesAFileItReadsKeepsNoVerdict(t *testing.T) {
	t.Parallel()
	tree, kept := newStepVerdictTree(t), &journal{}
	project := twoGenerators(tree, kept)
	made := project.Generators[0].Generate
	project.Generators[0].Generate = func(stepContext *steward.Context) (steward.Generated, error) {
		if failure := os.WriteFile(filepath.Join(stepContext.WorkingDirectory, "source", "added.go"), []byte("package source\n"), 0o644); failure != nil {
			return steward.Generated{}, failure
		}
		return made(stepContext)
	}
	result := tree.verify(project, nil, time.Time{})
	expectExit(t, result, 0)
	if !strings.Contains(result.stdout, "Generated tables's green verdict isn't kept: the files its globs match changed since its key read them: source/added.go added\n") {
		t.Errorf("standard output doesn't say why tables isn't kept:\n%s", result.stdout)
	}
	verdicts := keptStepVerdicts(t, tree.store())
	if len(verdicts) != 1 {
		t.Errorf("%d verdicts kept, want index's alone: %v", len(verdicts), verdicts)
	}
}

func TestWhichRunsReplayAGenerator(t *testing.T) {
	t.Parallel()
	commit := map[string]string{"STEWARD_BASE_COMMIT": exampleCommit}
	with := func(name string, value string) map[string]string {
		variables := map[string]string{name: value}
		for key, each := range commit {
			variables[key] = each
		}
		return variables
	}
	for _, row := range []struct {
		name      string
		variables map[string]string
		replays   bool
		why       string
	}{
		{"Integrated", map[string]string{"STEWARD_RUN_REASON": "Integrated"}, true, ""},
		{"Warm", with("STEWARD_RUN_REASON", "Warm"), false, "a Warm run runs every step, and compares what replay would have answered"},
		{"ReleaseCandidate", with("STEWARD_RUN_REASON", "ReleaseCandidate"), false, "a ReleaseCandidate run runs every step"},
		{"ReplayNone", map[string]string{"STEWARD_REPLAY": "None"}, false, "STEWARD_REPLAY is None, so nothing kept is read"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			tree, kept := newStepVerdictTree(t), &journal{}
			project := twoGenerators(tree, kept)
			expectExit(t, tree.verify(project, nil, time.Time{}), 0)
			result := tree.verify(project, row.variables, time.Time{})
			expectExit(t, result, 0)
			if row.replays {
				expectUnits(t, result, "tables Replayed", "index Replayed")
				expectGeneratorsRan(t, kept, "tables", "index")
				return
			}
			expectUnits(t, result, "tables Passed: "+row.why, "index Passed: "+row.why)
			expectGeneratorsRan(t, kept, "tables", "index", "tables", "index")
		})
	}
}

func TestAWarmRunNamesAGeneratorsKeyTooSmall(t *testing.T) {
	t.Parallel()
	tree, kept := newStepVerdictTree(t), &journal{}
	project := twoGenerators(tree, kept)
	expectExit(t, tree.verify(project, nil, time.Time{}), 0)
	// It answers something else though nothing its key holds moved, as one reading what it doesn't declare would.
	project.Generators[0] = reading(answering(kept, "tables", map[string]string{"tables/table.txt": "other\n"}), "source/**", "tables/**")
	result := tree.verify(project, map[string]string{"STEWARD_RUN_REASON": "Warm"}, time.Time{})
	expectExit(t, result, 1)
	want := "tables failed, and replay would have answered it green from the Local run of " + exampleCommit[:12] + ": its key is too small to see what changed"
	found := false
	for _, read := range readLog(t, result).Objects {
		if failure, isFailure := read.Object.(report.Failure); isFailure && failure.Message == want {
			found = failure.Where != nil && *failure.Where == "tables"
		}
	}
	if !found {
		t.Errorf("no Failure in tables says %q:\n%s", want, result.stderr)
	}
}

func TestAGeneratorsOwnLinesAreInItsKey(t *testing.T) {
	t.Parallel()
	tree, kept := newStepVerdictTree(t), &journal{}
	project := twoGenerators(tree, kept)
	version, unnamed := "1", error(nil)
	project.Generators[0].Inputs.Lines = func(root string) ([]string, error) {
		if root != tree.root {
			t.Errorf("its lines were asked at %s, want the root", root)
		}
		return []string{"tool protoc " + version}, unnamed
	}
	expectExit(t, tree.verify(project, nil, time.Time{}), 0)
	expectUnits(t, tree.verify(project, nil, time.Time{}), "tables Replayed", "index Replayed")
	version = "2"
	expectUnits(t, tree.verify(project, nil, time.Time{}), "tables Passed: "+noKeptRun, "index Replayed")
	unnamed = errors.New("protoc isn't installed")
	before := len(keptStepVerdicts(t, tree.store()))
	expectUnits(t, tree.verify(project, nil, time.Time{}), "tables Passed: its inputs can't be named: protoc isn't installed", "index Replayed")
	if after := len(keptStepVerdicts(t, tree.store())); after != before {
		t.Errorf("a generator whose inputs can't be named was kept: %d verdicts, %d before", after, before)
	}
}

// TestWhatEachGeneratorReadsOfTheRunMustReadTheSame notes a value of the run against each generator that reads it, a
// later one that reads what an earlier one read among them, so a run where it reads otherwise runs both.
func TestWhatEachGeneratorReadsOfTheRunMustReadTheSame(t *testing.T) {
	t.Parallel()
	tree, kept := newStepVerdictTree(t), &journal{}
	project := twoGenerators(tree, kept)
	for index := range project.Generators {
		made := project.Generators[index].Generate
		project.Generators[index].Generate = func(stepContext *steward.Context) (steward.Generated, error) {
			stepContext.Variable("EXAMPLE_TIER")
			return made(stepContext)
		}
	}
	expectExit(t, tree.verify(project, map[string]string{"EXAMPLE_TIER": "one"}, time.Time{}), 0)
	expectUnits(t, tree.verify(project, map[string]string{"EXAMPLE_TIER": "one"}, time.Time{}), "tables Replayed", "index Replayed")
	why := "the kept run read EXAMPLE_TIER as one, and this run reads two"
	expectUnits(t, tree.verify(project, map[string]string{"EXAMPLE_TIER": "two"}, time.Time{}), "tables Passed: "+why, "index Passed: "+why)

	// What one generator reads is never held against the next, which didn't read it.
	apart := newStepVerdictTree(t)
	alone := twoGenerators(apart, kept)
	alone.Generators[0] = project.Generators[0]
	expectExit(t, apart.verify(alone, map[string]string{"EXAMPLE_TIER": "one"}, time.Time{}), 0)
	expectUnits(t, apart.verify(alone, map[string]string{"EXAMPLE_TIER": "two"}, time.Time{}), "tables Passed: "+why, "index Replayed")
}

func TestGenerateAndVerifyReplayWhatTheOtherKept(t *testing.T) {
	t.Parallel()
	const current = "steward generate: every file was current, so nothing changed\n"
	t.Run("GenerateThenVerify", func(t *testing.T) {
		t.Parallel()
		tree, kept := newStepVerdictTree(t), &journal{}
		project := twoGenerators(tree, kept)
		first := tree.generate(project)
		expectExit(t, first, 0)
		if first.stdout != current {
			t.Errorf("standard output says\n%s", first.stdout)
		}
		if verdicts := keptStepVerdicts(t, tree.store()); len(verdicts) != 2 {
			t.Errorf("generate kept %v, want one a generator", verdicts)
		}
		expectUnits(t, tree.verify(project, nil, time.Time{}), "tables Replayed", "index Replayed")
		expectGeneratorsRan(t, kept, "tables", "index")
	})
	t.Run("VerifyThenGenerate", func(t *testing.T) {
		t.Parallel()
		tree, kept := newStepVerdictTree(t), &journal{}
		project := twoGenerators(tree, kept)
		expectExit(t, tree.verify(project, nil, time.Time{}), 0)
		second := tree.generate(project)
		expectExit(t, second, 0)
		if second.stdout != current {
			t.Errorf("standard output says\n%s", second.stdout)
		}
		expectGeneratorsRan(t, kept, "tables", "index")
	})
}

// TestGenerateReplaysAndKeepsNothingOnceItWrote runs every generator after the first that writes, its verdict neither
// found nor kept, since its key would come of digests read before the write, and keeps what ran green before it.
func TestGenerateReplaysAndKeepsNothingOnceItWrote(t *testing.T) {
	t.Parallel()
	tree, kept := newStepVerdictTree(t), &journal{}
	project := twoGenerators(tree, kept)
	tree.write("last/last.txt", "last\n")
	project.Generators = append(project.Generators, reading(answering(kept, "last", map[string]string{"last/last.txt": "last\n"}), "last/**", "index/**"))
	// The first reads what the second writes too, so it is kept only by being kept before that write.
	project.Generators[0].Inputs = &steward.GeneratorInputs{Files: []string{"source/**", "tables/**", "index/**"}}
	expectExit(t, tree.generate(project), 0)
	// The second writes, and the third's own inputs are as they were when it was kept.
	tree.write("other/notes.md", "changed\n")
	project.Generators[1] = reading(answering(kept, "index", map[string]string{"index/index.txt": "new\n"}), "other/**", "index/**")
	// The first runs green before the write.
	tree.write("source/lint.go", "package source // changed\n")
	before := keptStepVerdicts(t, tree.store())
	result := tree.generate(project)
	expectExit(t, result, 0)
	expectGeneratorsRan(t, kept, "tables", "index", "last", "tables", "index", "last")
	after := keptStepVerdicts(t, tree.store())
	var added []string
	for key, verdict := range after {
		if _, found := before[key]; !found {
			added = append(added, verdict.Subject)
		}
	}
	if !slices.Equal(added, []string{"example generate Generated tables"}) {
		t.Errorf("generate kept %v, want tables alone, which ran green before anything was written", added)
	}
}

func TestGenerateKeepsWhatRanGreenBeforeAFailure(t *testing.T) {
	t.Parallel()
	tree, kept := newStepVerdictTree(t), &journal{}
	project := twoGenerators(tree, kept)
	project.Generators[1] = reading(failing(kept, "index"), "other/**")
	expectExit(t, tree.generate(project), 1)
	expectExit(t, tree.generate(project), 1)
	expectGeneratorsRan(t, kept, "tables", "index", "index")
}

func TestAGeneratorsInputsOutsideTheRulesAreRefused(t *testing.T) {
	t.Parallel()
	group := steward.Generator{Name: "graphql", Description: "x", Inputs: &steward.GeneratorInputs{}, Generators: []steward.Generator{answering(&journal{}, "types", nil)}}
	for _, row := range []struct {
		name      string
		generator steward.Generator
		says      string
	}{
		{"AFileAlone", reading(answering(&journal{}, "tables", nil), "go.mod"), `the project's generator tables declares the files it reads, and "go.mod" names files by "go.mod"`},
		{"AGroup", group, "the project's group graphql holds generators and makes nothing itself"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			for _, command := range []string{"generate", "verify", "describe"} {
				result := runCommand(t, generatorsProject(row.generator), setup{arguments: []string{command}})
				expectExit(t, result, 2)
				if !strings.Contains(result.stderr, row.says) {
					t.Errorf("%s doesn't say %q:\n%s", command, row.says, result.stderr)
				}
			}
		})
	}
}
