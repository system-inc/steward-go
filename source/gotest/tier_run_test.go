package gotest

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/system-inc/steward-go/source/pool"
	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// tiersModule is the module the tier fixtures hold.
const tiersModule = "example.com/tiers"

// tiersFixture are the files of a module whose packages hold each tier's tests, which the machine's own go builds and
// runs offline:
//
//   - greet: a unit test that fails when built with the integration tag, and an integration test beside it, whose file
//     sets what the unit test reads, so a unit test run in the integration build is red;
//   - only: an integration test alone, no file built without the tag;
//   - a: an integration test named TestShared;
//   - b: a unit test also named TestShared, red in the integration build as greet's is, and an integration test, so a
//     run of a's TestShared beside it would run b's too;
//   - helpers: an integration file that defines a helper and no test;
//   - reach: a deployed test, red unless STEWARD_DEPLOYED_ENVIRONMENT names Staging.
//
// greet's integration test is red when TIERS_FAIL is 1.
var tiersFixture = map[string]string{
	"go.mod":         "module " + tiersModule + "\n\ngo 1.27\n",
	"greet/greet.go": "package greet\n\n// Hello greets.\nfunc Hello() string { return \"hello\" }\n",
	"greet/greet_test.go": "package greet\n\nimport \"testing\"\n\nvar tagged bool\n\n" +
		"func TestUnit(t *testing.T) {\n\tif tagged {\n\t\tt.Fatal(\"a test of an untagged file ran in the integration build\")\n\t}\n}\n",
	"greet/greet_integration_test.go": "//go:build integration\n\npackage greet\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\n" +
		"func init() { tagged = true }\n\nfunc TestIntegration(t *testing.T) {\n\tif os.Getenv(\"TIERS_FAIL\") == \"1\" {\n" +
		"\t\tt.Fatal(\"asked to fail\")\n\t}\n}\n",
	"only/only_integration_test.go": "//go:build integration\n\npackage only\n\nimport \"testing\"\n\nfunc TestOnly(t *testing.T) {}\n",
	"a/a_integration_test.go":       "//go:build integration\n\npackage a\n\nimport \"testing\"\n\nfunc TestShared(t *testing.T) {}\n",
	"b/b.go":                        "package b\n",
	"b/b_test.go": "package b\n\nimport \"testing\"\n\nvar tagged bool\n\n" +
		"func TestShared(t *testing.T) {\n\tif tagged {\n\t\tt.Fatal(\"a test of an untagged file ran in the integration build\")\n\t}\n}\n",
	"b/b_integration_test.go":             "//go:build integration\n\npackage b\n\nimport \"testing\"\n\nfunc init() { tagged = true }\n\nfunc TestB(t *testing.T) {}\n",
	"helpers/helpers.go":                  "package helpers\n",
	"helpers/helpers_integration_test.go": "//go:build integration\n\npackage helpers\n\nfunc helper() int { return 1 }\n",
	"reach/reach_deployed_test.go": "//go:build deployed\n\npackage reach\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\n" +
		"func TestReach(t *testing.T) {\n\tif os.Getenv(\"STEWARD_DEPLOYED_ENVIRONMENT\") != \"Staging\" {\n" +
		"\t\tt.Fatal(\"reached \" + os.Getenv(\"STEWARD_DEPLOYED_ENVIRONMENT\"))\n\t}\n}\n",
}

// tiersProject holds verify's UnitTests and IntegrationTests and test's WebBrowser and Deployed, each listing the
// module's packages with every tier's tag, so each step is handed packages of other tiers too, and running them through
// RunTier with planVariables.
func tiersProject(planVariables map[string]string) steward.Project {
	runTier := func(stepContext *steward.Context) error {
		listed, failure := ListPackages(stepContext, ModulesPlan{Modules: []string{RootModule}, Tags: tierTags})
		if failure != nil {
			return failure
		}
		ran, testsFailure := RunTier(stepContext, Plan{Packages: listed[0].Packages, Variables: planVariables})
		if failure := ran.WriteUnits(stepContext, nil); failure != nil && testsFailure == nil {
			return failure
		}
		return testsFailure
	}
	tiered := func(name string, tier steward.Tier) steward.Step {
		return steward.Step{Name: name, Phase: report.PhaseTest, Tier: tier, Run: runTier}
	}
	return steward.Project{
		Name: "tiers",
		Verify: &steward.Command{Steps: []steward.Step{
			tiered("UnitTests", steward.TierUnit), tiered("IntegrationTests", steward.TierIntegration),
		}},
		TestSteps: []steward.Step{tiered("WebBrowser", steward.TierWebBrowser), tiered("Deployed", steward.TierDeployed)},
	}
}

// tiersRan is one run of the tiers fixture: its exit, its report and its standard error.
type tiersRan struct {
	exit   int
	report report.Result
	stderr string
}

// runTiers runs project's steward with arguments over root with the machine's own go, offline and sealed, failing the
// test when the report doesn't read.
func runTiers(t *testing.T, root string, shared string, project steward.Project, arguments ...string) tiersRan {
	t.Helper()
	var standardOutput, standardError bytes.Buffer
	exit := steward.Run(project, append(arguments, "--report", "Log"), steward.Environment{
		StandardOutput:     &standardOutput,
		StandardError:      &standardError,
		Variables:          offlineVariables(t, shared, ""),
		WorkingDirectory:   root,
		Now:                time.Now,
		Tools:              offlineTools(t),
		TemporaryDirectory: t.TempDir(),
		Pool: pool.Host{System: runtime.GOOS, ProcessIdentifier: os.Getpid(), Cores: func() int { return 4 },
			SetNiceness: func(int) error { return nil }, Now: time.Now, LookInterval: 5 * time.Millisecond,
			WaitLongest: 5 * time.Second, Directory: filepath.Join(t.TempDir(), "pool")},
	})
	read, failure := report.ReadLog(&standardOutput, report.ReadOptions{Exit: new(exit)})
	if failure != nil || read.Kind != report.ResultRead {
		t.Fatalf("the report doesn't read: %v %v\n%s", failure, read.Refusal, standardError.String())
	}
	return tiersRan{exit: exit, report: read, stderr: standardError.String()}
}

// stepSaid is each of the report's units, counts, Failures and skipped steps, a line each, by the step it belongs to,
// sorted, since the packages of one go test report in the order they end.
func (ran tiersRan) stepSaid() map[string][]string {
	said := ran.stepLines()
	for _, lines := range said {
		slices.Sort(lines)
	}
	return said
}

// stepLines are stepSaid's lines in the order the report holds them.
func (ran tiersRan) stepLines() map[string][]string {
	said := map[string][]string{}
	for _, read := range ran.report.Objects {
		switch object := read.Object.(type) {
		case report.UnitEnded:
			said[object.Step] = append(said[object.Step], "unit "+object.Name+" "+string(object.Outcome))
		case report.Count:
			if object.Name == report.CountTestsPassed || object.Name == report.CountTestsFailed {
				said[*object.Step] = append(said[*object.Step], "count "+object.Name+" "+strconv.FormatUint(object.Value, 10))
			}
		case report.Failure:
			rerun := ""
			if object.Rerun != nil {
				rerun = *object.Rerun
			}
			said[object.Step] = append(said[object.Step], "failure "+object.Message+" | "+rerun)
		case report.StepEnded:
			if object.Outcome == report.StepSkipped && object.Reason != nil {
				said[object.Name] = append(said[object.Name], "skipped "+*object.Reason)
			}
		}
	}
	return said
}

// writeFixtures writes each file below root by its path, making its directories.
func writeFixtures(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, contents := range files {
		writeFixture(t, root, name, contents)
	}
}

// TestEachTierRunsItsOwnFilesTestsAlone runs the tiers fixture's verify, its UnitTests and IntegrationTests steps, on
// the machine's own go: UnitTests builds with no tag, so a test of a tagged file never runs in it and a package of
// tagged files alone is left out rather than failing to build, and IntegrationTests runs only the tests its tagged
// files define, so a test of an untagged file never runs in it, though its build holds it: greet's and b's unit tests,
// red in the integration build, pass. b, whose unit test shares its name with a's integration test, runs in a go test
// of its own, and helpers, whose tagged file defines no test, is no package of the tier.
func TestEachTierRunsItsOwnFilesTestsAlone(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFixtures(t, root, tiersFixture)
	shared := t.TempDir()
	verified := runTiers(t, root, shared, tiersProject(nil), "verify")
	if verified.exit != 0 {
		t.Fatalf("the verify exited %d, want 0\n%s", verified.exit, verified.stderr)
	}
	said := verified.stepSaid()
	expectEqual(t, "UnitTests", said["UnitTests"], []string{
		"count TestsFailed 0", "count TestsPassed 2",
		"unit " + tiersModule + "/b Passed", "unit " + tiersModule + "/greet Passed", "unit " + tiersModule + "/helpers Skipped",
	})
	expectEqual(t, "IntegrationTests", said["IntegrationTests"], []string{
		"count TestsFailed 0", "count TestsPassed 4",
		"unit " + tiersModule + "/a Passed", "unit " + tiersModule + "/b Passed", "unit " + tiersModule + "/greet Passed",
		"unit " + tiersModule + "/only Passed",
	})
	// b's untagged TestShared shares a name with a's tagged one, so b's go test is its own, after the one the rest share.
	if units := verified.stepLines()["IntegrationTests"]; len(units) == 0 || units[len(units)-1] != "unit "+tiersModule+"/b Passed" {
		t.Errorf("b isn't judged in a go test of its own, after the shared one: %v", units)
	}
}

// TestATiersFailureRerunsAsTheStewardsTest reruns a red package of a tier as `go tool steward test <tier> <package>`,
// and a test of one tier naming a package runs it alone, and naming two runs each past the other's failure, while one naming a package that holds none of the tier's
// tests is refused, naming it.
func TestATiersFailureRerunsAsTheStewardsTest(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFixtures(t, root, tiersFixture)
	shared := t.TempDir()
	failing := runTiers(t, root, shared, tiersProject(map[string]string{"TIERS_FAIL": "1"}), "test", "integration")
	if failing.exit != 1 {
		t.Fatalf("the test exited %d, want 1\n%s", failing.exit, failing.stderr)
	}
	failures := slices.DeleteFunc(slices.Clone(failing.stepSaid()["IntegrationTests"]), func(line string) bool {
		return !strings.HasPrefix(line, "failure ")
	})
	expectEqual(t, "the Failures", failures, []string{
		"failure TestIntegration failed in " + tiersModule + "/greet | go tool steward test integration ./greet",
	})
	if !strings.Contains(failing.stderr, "rerun it alone: go tool steward test integration ./greet") {
		t.Errorf("standard error doesn't say the rerun:\n%s", failing.stderr)
	}

	named := runTiers(t, root, shared, tiersProject(nil), "test", "integration", "./b")
	if named.exit != 0 {
		t.Fatalf("the test of ./b exited %d, want 0\n%s", named.exit, named.stderr)
	}
	expectEqual(t, "a test of ./b alone", named.stepSaid()["IntegrationTests"], []string{
		"count TestsFailed 0", "count TestsPassed 1", "unit " + tiersModule + "/b Passed",
	})

	// Naming packages asks for each one's verdict, so b, judged in a go test after greet's, runs past greet's failure.
	both := runTiers(t, root, shared, tiersProject(map[string]string{"TIERS_FAIL": "1"}), "test", "integration", "./greet", "./b")
	if both.exit != 1 {
		t.Fatalf("the test of ./greet and ./b exited %d, want 1\n%s", both.exit, both.stderr)
	}
	for _, unit := range []string{"unit " + tiersModule + "/greet Failed", "unit " + tiersModule + "/b Passed"} {
		if said := both.stepSaid()["IntegrationTests"]; !slices.Contains(said, unit) {
			t.Errorf("a test of ./greet and ./b says %v, want %q among them", said, unit)
		}
	}

	for _, arguments := range [][]string{{"test", "unit", "./only"}, {"test", "integration", "./helpers"}} {
		refused := runTiers(t, root, shared, tiersProject(nil), arguments...)
		if refused.exit != 2 {
			t.Errorf("%v exited %d, want 2\n%s", arguments, refused.exit, refused.stderr)
		}
		if says := "the package " + arguments[2] + " holds no " + arguments[1] + " test among the packages the step runs"; !strings.Contains(refused.stderr, says) {
			t.Errorf("%v doesn't say %q:\n%s", arguments, says, refused.stderr)
		}
	}
}

// TestATierWithNoFileOfItsOwnIsSkipped records a tier whose packages hold no test file of it Skipped, saying so, and a
// deployed tier's test reads the deployment --environment named.
func TestATierWithNoFileOfItsOwnIsSkipped(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFixtures(t, root, tiersFixture)
	shared := t.TempDir()
	browser := runTiers(t, root, shared, tiersProject(nil), "test", "web-browser")
	if browser.exit != 2 {
		t.Errorf("the web browser tier exited %d, want 2, since it judged nothing\n%s", browser.exit, browser.stderr)
	}
	expectEqual(t, "WebBrowser", browser.stepSaid()["WebBrowser"], []string{
		"skipped the plan's packages hold no web-browser test file",
	})
	deployed := runTiers(t, root, shared, tiersProject(nil), "test", "deployed", "--environment", "Staging")
	if deployed.exit != 0 {
		t.Fatalf("the deployed tier exited %d, want 0\n%s", deployed.exit, deployed.stderr)
	}
	expectEqual(t, "Deployed", deployed.stepSaid()["Deployed"], []string{
		"count TestsFailed 0", "count TestsPassed 1", "unit " + tiersModule + "/reach Passed",
	})
}

// TestTierRunsShareAGoTestWhereTheirNamesAllow runs a tier's packages in one go test under the union of their tier
// tests, and a package in a go test of its own where its untagged tests take a name the union holds, or its tier tests
// take a name a shared package's untagged test holds; the deployed tier runs each package alone.
func TestTierRunsShareAGoTestWhereTheirNamesAllow(t *testing.T) {
	t.Parallel()
	selected := []tierPackage{
		{importPath: "x/a", tierTests: []string{"TestShared"}},
		{importPath: "x/b", tierTests: []string{"TestB"}, plainTests: []string{"TestShared"}},
		{importPath: "x/c", tierTests: []string{"TestC"}},
		{importPath: "x/d", tierTests: []string{"TestPlain"}},
		{importPath: "x/e", tierTests: []string{"TestE"}, plainTests: []string{"TestOther"}},
		{importPath: "x/f", tierTests: []string{"TestF"}, plainTests: []string{"TestPlain"}},
	}
	said := func(runs []tierRun) []string {
		lines := []string{}
		for _, each := range runs {
			lines = append(lines, strings.Join(each.packages, " ")+" "+each.run)
		}
		return lines
	}
	expectEqual(t, "the shared runs", said(tierRunsOf(selected, false)), []string{
		"x/a x/c x/d x/e ^(TestC|TestE|TestPlain|TestShared)$",
		"x/b ^(TestB)$",
		"x/f ^(TestF)$",
	})
	expectEqual(t, "the runs alone", said(tierRunsOf([]tierPackage{selected[0], selected[2]}, true)), []string{
		"x/a ^(TestShared)$",
		"x/c ^(TestC)$",
	})
}

// TestATiersPlanIsBuiltAsTheTierSays builds Unit's plan as its packages with no tag, every other tier's as its exact
// runs under its tag, keeps each package's directory for its rerun and only the budgets of units it runs, gives -count=1
// to WebBrowser, Deployed and a run of named packages, and runs Deployed's go tests one after another.
func TestATiersPlanIsBuiltAsTheTierSays(t *testing.T) {
	t.Parallel()
	selected := []tierPackage{{importPath: "x/a", directory: "./a", tierTests: []string{"TestA"}}}
	given := Plan{Packages: []string{"x/a", "x/b"}, Beside: true, Budgets: []UnitBudget{
		{Unit: "x/a", Seconds: 1}, {Unit: "x/a -race", Seconds: 1}, {Unit: "x/b", Seconds: 1},
	}}
	for _, row := range []struct {
		tier      steward.Tier
		named     bool
		tags      []string
		packages  []string
		runs      int
		countOnce bool
		beside    bool
	}{
		{tier: steward.TierUnit, packages: []string{"x/a"}, beside: true},
		{tier: steward.TierUnit, named: true, packages: []string{"x/a"}, countOnce: true, beside: true},
		{tier: steward.TierIntegration, tags: []string{IntegrationTag}, runs: 1, beside: true},
		{tier: steward.TierWebBrowser, tags: []string{WebBrowserTag}, runs: 1, countOnce: true, beside: true},
		{tier: steward.TierDeployed, tags: []string{DeployedTag}, runs: 1, countOnce: true},
	} {
		built := tierPlan(given, row.tier, selected, row.named)
		if !slices.Equal(built.Tags, row.tags) || !slices.Equal(built.Packages, row.packages) || len(built.tierRuns) != row.runs ||
			built.CountOnce != row.countOnce || built.Beside != row.beside {
			t.Errorf("%s, named %t: tags %v, packages %v, %d runs, count once %t, beside %t", row.tier, row.named,
				built.Tags, built.Packages, len(built.tierRuns), built.CountOnce, built.Beside)
		}
		if built.packageDirectories["x/a"] != "./a" || len(built.Budgets) != 2 || built.Budgets[1].Unit != "x/a -race" {
			t.Errorf("%s keeps the directories %v and the budgets %v", row.tier, built.packageDirectories, built.Budgets)
		}
	}
}

// TestDefinedTestsAreWhatGoTestRuns reads the top-level tests, fuzz targets and examples a test file defines, as go
// test names them, and none of its helpers, methods or benchmarks.
func TestDefinedTestsAreWhatGoTestRuns(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	writeFixtures(t, directory, map[string]string{
		"x_test.go": "package x\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {}\nfunc Test(t *testing.T) {}\n" +
			"func Test_lower(t *testing.T) {}\nfunc Testify(t *testing.T) {}\nfunc FuzzParse(f *testing.F) {}\n" +
			"func ExampleHello() {}\nfunc BenchmarkAdd(b *testing.B) {}\nfunc helper() {}\n" +
			"type kind struct{}\n\nfunc (kind) TestMethod(t *testing.T) {}\n",
		"broken_test.go": "package x\n\nfunc {\n",
	})
	tests, failure := definedTests(directory, []string{"x_test.go"})
	if failure != nil {
		t.Fatal(failure)
	}
	expectEqual(t, "the tests", tests, []string{"ExampleHello", "FuzzParse", "Test", "TestAdd", "Test_lower"})
	if _, failure := definedTests(directory, []string{"broken_test.go"}); failure == nil || !strings.Contains(failure.Error(), "broken_test.go doesn't parse") {
		t.Errorf("a file that doesn't parse answered %v", failure)
	}
}

// TestRunTierRefusesAPlanItCantRunAsTheTierSays answers an error and runs nothing for a step with no tier, a plan with
// tags of its own, a Unit plan's job built with another tier's tag, and a tagged tier's plan holding what
// selects tests by a -run of its own.
func TestRunTierRefusesAPlanItCantRunAsTheTierSays(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		tier steward.Tier
		plan Plan
		says string
	}{
		{tier: "", plan: Plan{}, says: "the step declares none"},
		{tier: steward.TierUnit, plan: Plan{Tags: []string{IntegrationTag}}, says: "the Unit tier decides its own build's tags"},
		{tier: steward.TierUnit, plan: Plan{Jobs: []TestJob{{Name: "ruled", Tags: []string{"every_rule", DeployedTag}}}},
			says: `the test job "ruled" builds with the tag deployed, another tier's`},
		{tier: steward.TierIntegration, plan: Plan{Races: []RaceToken{{Package: "x"}}}, says: "the plan of the Integration tier holds races"},
		{tier: steward.TierWebBrowser, plan: Plan{First: []string{"x"}}, says: "the plan of the WebBrowser tier holds races"},
	} {
		failure := checkTierPlan(row.tier, row.plan)
		if failure == nil || !strings.Contains(failure.Error(), row.says) {
			t.Errorf("%s with %+v answered %v, want %q", row.tier, row.plan, failure, row.says)
		}
	}
	if failure := checkTierPlan(steward.TierUnit, Plan{Races: []RaceToken{{Package: "x"}},
		Jobs: []TestJob{{Name: "ruled", Tags: []string{"every_rule"}}}}); failure != nil {
		t.Errorf("the Unit tier refused races or a job's own tag: %v", failure)
	}
}

// TestATierTestNamedInAnUntaggedFileBesideItIsRefused holds the case the review reproduced: an untagged `a_test.go` of
// package dup and a tagged `b_integration_test.go` of package dup_test both define TestX. They are two test packages
// but one test binary, so -run ^(TestX)$ would run the untagged TestX as the Integration tier's, red in the integration
// build here. IntegrationTests fails instead, naming the package and the test, and runs neither.
func TestATierTestNamedInAnUntaggedFileBesideItIsRefused(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFixtures(t, root, map[string]string{
		"go.mod":     "module " + tiersModule + "\n\ngo 1.27\n",
		"dup/dup.go": "package dup\n\n// Tagged says the integration build holds the tagged file.\nvar Tagged bool\n",
		"dup/a_test.go": "package dup\n\nimport \"testing\"\n\n" +
			"func TestX(t *testing.T) {\n\tif Tagged {\n\t\tt.Fatal(\"the untagged TestX ran in the integration build\")\n\t}\n}\n",
		"dup/b_integration_test.go": "//go:build integration\n\npackage dup_test\n\nimport (\n\t\"testing\"\n\n\t\"" +
			tiersModule + "/dup\"\n)\n\nfunc init() { dup.Tagged = true }\n\nfunc TestX(t *testing.T) {}\n",
	})
	ran := runTiers(t, root, t.TempDir(), tiersProject(nil), "test", "integration")
	if ran.exit != 1 {
		t.Fatalf("the test exited %d, want 1\n%s", ran.exit, ran.stderr)
	}
	said := ran.stepSaid()["IntegrationTests"]
	if !slices.ContainsFunc(said, func(line string) bool {
		return strings.HasPrefix(line, "failure "+tiersModule+"/dup TestX can't run exactly")
	}) {
		t.Errorf("IntegrationTests doesn't fail naming dup's TestX: %v", said)
	}
	if slices.ContainsFunc(said, func(line string) bool { return strings.HasPrefix(line, "unit ") }) {
		t.Errorf("IntegrationTests ran a package: %v", said)
	}
}
