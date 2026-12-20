package gotest

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// The modules the offline fixtures name: the consumer the step judges, and the module it requires that no box's
// cache holds, since no proxy can be reached to fetch it.
const (
	consumerModule = "example.com/consumer"
	absentModule   = "example.com/absent"
)

// absentGoSum are go.sum's lines for absentModule. Their hashes are never checked, since go can't fetch the module
// they would be checked against.
const absentGoSum = absentModule + " v1.0.0 h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=\n" +
	absentModule + " v1.0.0/go.mod h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=\n"

// offlineTools runs the machine's own go alone, found on the path, and skips the test when there is none.
func offlineTools(t *testing.T) steward.ToolRunner {
	t.Helper()
	goProgram, failure := exec.LookPath("go")
	if failure != nil {
		t.Skipf("this test runs the machine's own go, and it has none: %v", failure)
	}
	return steward.ToolRunner{
		Find: func(name string) (string, error) {
			if name != "go" {
				return "", fmt.Errorf("this test runs go alone, and was asked for %s", name)
			}
			return goProgram, nil
		},
		Run: steward.FromProcess().Tools.Run,
	}
}

// offlineVariables are the only variables a go of the offline fixtures runs with, sealed from the machine's setup:
// its module cache empty and its own, every lookup of a module disabled, no workspace and no other toolchain, its
// build cache, home and temporary files under shared, and the -mod in goFlags.
func offlineVariables(t *testing.T, shared string, goFlags string) map[string]string {
	t.Helper()
	return map[string]string{
		"CGO_ENABLED":     "0",
		"GOCACHE":         filepath.Join(shared, "cache"),
		"GOENV":           "off",
		"GOFLAGS":         goFlags,
		"GOMODCACHE":      t.TempDir(),
		"GOPATH":          filepath.Join(shared, "path"),
		"GOPROXY":         "off",
		"GOSUMDB":         "off",
		"GOTOOLCHAIN":     "local",
		"GOWORK":          "off",
		"HOME":            shared,
		"TMPDIR":          shared,
		"XDG_CONFIG_HOME": filepath.Join(shared, "configuration"),
	}
}

// secondModule is a second module the offline fixtures may require, which no box's cache holds either.
const secondModule = "example.com/second"

// TestAModuleTheBoxLacksIsNotNow runs the machine's own go offline, against an empty module cache, over a module that
// needs a module the cache lacks, and through each way this package runs go: go build, go vet, go list for
// ListPackages and for Importers' scope, and go test. A module go.mod requires and go.sum holds the line go checks it
// against, its zip's for an import and its go.mod's for the module graph, read only or under -mod=mod, is the box's
// gap, so each go that needs it ends the run NotNow, 75, its step Skipped, writing no Failure, saying go's words. go
// list -e lists a package whose import the module provides, so its listing passes and its go test says why. A module
// go needs whose line go.sum lacks is the change's own, red, 1, under -mod=mod too, where go says the words it says of
// the box's gap, and its Failure or its answer names the module and version; so is one of two, one with a line and one
// without. In a workspace, where go says the same words whether or not a line names the module, the go.work.sum
// beside the go.work decides it the same way. An import no required module provides, a missing go.sum line read only,
// and a compile error are the change's own as well, red by go's words alone. Every go runs with only the variables
// offlineVariables names, and fetches nothing.
func TestAModuleTheBoxLacksIsNotNow(t *testing.T) {
	t.Parallel()
	tools := offlineTools(t)
	shared := t.TempDir()
	importsAbsent := "package consumer\n\nimport \"example.com/absent\"\n\nvar X = absent.Y\n"
	requiresAbsent := func(goLine string) string {
		return "module " + consumerModule + "\n\ngo " + goLine + "\n\nrequire " + absentModule + " v1.0.0\n"
	}
	requiresBoth := "module " + consumerModule + "\n\ngo 1.27\n\nrequire (\n\t" + absentModule + " v1.0.0\n\t" +
		secondModule + " v1.0.0\n)\n"
	importsBoth := "package consumer\n\nimport (\n\t\"example.com/absent\"\n\t\"example.com/second\"\n)\n\n" +
		"var X = absent.Y + second.Z\n"
	// absentZipOnly holds absentModule's zip line alone, and no line for its go.mod.
	absentZipOnly := absentModule + " v1.0.0 h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=\n"
	// Each outcome is the exit of a verify whose one step ran go that way: 75 NotNow, 1 red, 0 passed.
	const (
		notNow = 75
		red    = 1
		passed = 0
	)
	for _, row := range []struct {
		name    string
		goMod   string
		goSum   string
		source  string
		goFlags string
		// build, vet, list, scope and test are the exits of the verify each go ran in.
		build, vet, list, scope, test int
		// names is the module version a red's Failure or answer names, when go.sum's lines decided it.
		names string
		// workspace, when set, puts the module in a go.work at the root that uses it, go finding it with GOWORK unset,
		// and goSum in the go.work.sum beside it.
		workspace bool
	}{
		{name: "a workspace whose go.work.sum holds the module's lines", goMod: requiresAbsent("1.27"),
			goSum: absentGoSum, source: importsAbsent, build: notNow, vet: notNow, list: passed, scope: passed,
			test: notNow, workspace: true},
		{name: "a workspace whose go.work.sum lacks the module's lines", goMod: requiresAbsent("1.27"),
			source: importsAbsent, build: red, vet: red, list: passed, scope: passed, test: red,
			names: absentModule + " v1.0.0", workspace: true},
		{"a required module the cache lacks", requiresAbsent("1.27"), absentGoSum, importsAbsent, "-mod=mod",
			notNow, notNow, passed, passed, notNow, "", false},
		{"a required module the cache lacks, read only", requiresAbsent("1.27"), absentGoSum, importsAbsent, "",
			notNow, notNow, passed, passed, notNow, "", false},
		{"a required module whose go.sum lines are missing", requiresAbsent("1.27"), "", importsAbsent, "-mod=mod",
			red, red, passed, passed, red, absentModule + " v1.0.0", false},
		{"two required modules, one whose go.sum lines are missing", requiresBoth, absentGoSum, importsBoth,
			"-mod=mod", red, red, passed, passed, red, secondModule + " v1.0.0", false},
		{"a module the module graph needs", requiresAbsent("1.16"), absentGoSum, importsAbsent, "-mod=mod",
			notNow, notNow, notNow, notNow, notNow, "", false},
		{"a module the module graph needs without its go.mod line", requiresAbsent("1.16"), absentZipOnly,
			importsAbsent, "-mod=mod", red, red, red, red, red, absentModule + " v1.0.0/go.mod", false},
		{"a missing go.sum line", requiresAbsent("1.27"), "", importsAbsent, "",
			red, red, passed, passed, red, "", false},
		{"an import no required module provides", "module " + consumerModule + "\n\ngo 1.27\n", "", importsAbsent,
			"-mod=mod", red, red, passed, passed, red, "", false},
		{"an import no required module provides, read only", "module " + consumerModule + "\n\ngo 1.27\n", "",
			importsAbsent, "", red, red, passed, passed, red, "", false},
		{"a compile error", "module " + consumerModule + "\n\ngo 1.27\n", "", "package consumer\n\nvar X = undefined\n",
			"-mod=mod", red, red, passed, passed, red, "", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			writeFixture(t, root, "go.mod", row.goMod)
			sumFile := "go.sum"
			if row.workspace {
				writeFixture(t, root, "go.work", "go 1.27\n\nuse .\n")
				sumFile = "go.work.sum"
			}
			if row.goSum != "" {
				writeFixture(t, root, sumFile, row.goSum)
			}
			writeFixture(t, root, "consumer.go", row.source)
			writeFixture(t, root, "consumer_test.go", "package consumer\n\nimport \"testing\"\n\nfunc TestX(t *testing.T) {}\n")
			variables := offlineVariables(t, shared, row.goFlags)
			if row.workspace {
				delete(variables, "GOWORK")
			}
			plan := ModulesPlan{Variables: variables}
			// The module's one Unit, as go build and go vet write it, by the exit of the verify they ran in.
			moduleUnits := map[int][]string{notNow: {". Skipped"}, red: {". Failed"}, passed: {". Passed"}}
			for _, check := range []struct {
				name string
				want int
				// units says whether the check writes the module's Unit, as go build and go vet do.
				units bool
				run   func(stepContext *steward.Context) error
			}{
				{"go build", row.build, true, func(stepContext *steward.Context) error { return BuildModules(stepContext, plan) }},
				{"go vet", row.vet, true, func(stepContext *steward.Context) error { return VetModules(stepContext, plan) }},
				{"go list", row.list, false, func(stepContext *steward.Context) error {
					_, failure := ListPackages(stepContext, plan)
					return failure
				}},
				{"go list's scope", row.scope, false, func(stepContext *steward.Context) error {
					_, failure := Importers(stepContext, steward.ChangedPaths{Known: true, Paths: []string{"consumer.go"}},
						Scope{Plan: plan})
					return failure
				}},
			} {
				result := runChecksStepWith(t, root, tools, check.run)
				expectHeldOrRed(t, check.name, result.exit, result.answered, result.failures(), check.want, row.names)
				if check.units {
					expectEqual(t, check.name+"'s units", result.units(), moduleUnits[check.want])
				}
				if check.units && check.want == notNow {
					expectEqual(t, check.name+"'s reasons", result.skippedReasons(), []string{".: " + NotRunModuleMissing})
				}
			}
			tested := runPlanWith(t, Plan{Module: consumerModule, Packages: []string{consumerModule}, Variables: variables},
				&fakeTestGo{}, planOptions{tools: tools, root: root})
			expectHeldOrRed(t, "go test", tested.exit, tested.err, tested.failures(), row.test, row.names)
			if row.test == notNow {
				expectEqual(t, "go test's units", tested.units(), []string{consumerModule + " Skipped"})
				expectEqual(t, "go test's reasons", tested.skippedReasons(), []string{consumerModule + ": " + NotRunModuleMissing})
				if tested.stepOutcome() != report.StepSkipped {
					t.Errorf("go test's step ended %s, want Skipped", tested.stepOutcome())
				}
			}
		})
	}
}

// needsPackage is a fixture package that imports a package of absentModule, and needsAbsent what go test -json
// prints of it when the box's module cache lacks that module, as go 1.27.4 prints it of the offline fixtures.
const (
	needsPackage = fixtureModule + "/needs"
	needsAbsent  = `{"ImportPath":"` + absentModule + `","Action":"build-output","Output":"# ` + needsPackage + `\n"}` + "\n" +
		`{"ImportPath":"` + absentModule + `","Action":"build-output","Output":"needs.go:3:8: ` + moduleLookupDisabled +
		`\n"}` + "\n" +
		`{"ImportPath":"` + absentModule + `","Action":"build-fail"}` + "\n" +
		`{"Action":"start","Package":"` + needsPackage + `"}` + "\n" +
		`{"Action":"output","Package":"` + needsPackage + `","Output":"FAIL\t` + needsPackage + ` [setup failed]\n"}` +
		"\n" +
		`{"Action":"fail","Package":"` + needsPackage + `","Elapsed":0,"FailedBuild":"` + absentModule + `"}` + "\n"
)

// TestARedStandsBesideAModuleTheBoxLacks reads a package go couldn't fetch a module for, needs, in one go test, alone or
// beside beta's red, the tree holding no go.sum. Alone, with go naming no module on standard error, as a runner's
// go-test command may not, it is the box's gap as go's words alone say: the run is NotNow, 75, needs Skipped, and no
// Failure is written. Alone, with go naming absentModule, which no go.sum line names, it is red, 1, needs Failed, and
// its one Failure names the module. Beside beta's red, read before it or after, it is Skipped and writes nothing, and
// the red stands, 1, with beta's Failures alone, so a red is never answered as NotNow.
func TestARedStandsBesideAModuleTheBoxLacks(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		stream        func() string
		standardError string
		packages      []string
		exit          int
		units         []string
		failures      int
	}{
		{"the box's gap alone", func() string { return needsAbsent }, "", []string{needsPackage}, 75,
			[]string{needsPackage + " Skipped"}, 0},
		{"a module go.sum lacks", func() string { return needsAbsent }, "go: downloading " + absentModule + " v1.0.0\n",
			[]string{needsPackage}, 1, []string{needsPackage + " Failed"}, 1},
		{"the box's gap before a red", func() string { return needsAbsent + streamOf(t, "plain.jsonl", betaPackage) },
			"", []string{betaPackage, needsPackage}, 1, []string{betaPackage + " Failed", needsPackage + " Skipped"}, 2},
		{"the red first", func() string { return streamOf(t, "plain.jsonl", betaPackage) + needsAbsent }, "",
			[]string{betaPackage, needsPackage}, 1, []string{betaPackage + " Failed", needsPackage + " Skipped"}, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := &fakeTestGo{answer: func([]string) fakeAnswer {
				return fakeAnswer{stream: row.stream(), exit: 1, standardError: row.standardError}
			}}
			result := runPlan(t, Plan{Module: fixtureModule, Packages: row.packages}, fake)
			if row.failures == 1 {
				if failures := result.failures(); len(failures) == 1 &&
					!strings.Contains(failures[0].Message, "needs "+absentModule+" v1.0.0, which no go.sum") {
					t.Errorf("the Failure doesn't name the module go.sum lacks: %q", failures[0].Message)
				}
			}
			if result.exit != row.exit || len(result.failures()) != row.failures {
				t.Errorf("the run exited %d with %d Failures, want %d with %d:\n%s", result.exit, len(result.failures()),
					row.exit, row.failures, result.stderr)
			}
			expectEqual(t, "the units", result.units(), row.units)
		})
	}
}

// expectHeldOrRed fails the test unless what, a verify of one step whose go needed a module, exited want: 75 answering
// the NotNow that says go's words with no Failure, 1 with at least one Failure, its answer or a Failure saying it
// needs names alone when it is set, or 0.
func expectHeldOrRed(t *testing.T, what string, exit int, answered error, failures []report.Failure, want int,
	names string,
) {
	t.Helper()
	said := []string{}
	if answered != nil {
		said = append(said, answered.Error())
	}
	for _, failure := range failures {
		said = append(said, failure.Message)
	}
	if exit != want {
		t.Errorf("%s exited %d with %d Failures, want %d: %q", what, exit, len(failures), want, said)
		return
	}
	switch {
	case want == 75 && (answered == nil || !strings.Contains(answered.Error(), moduleLookupDisabled) || len(failures) > 0):
		t.Errorf("%s answered %q with %d Failures, want go's words %q and none", what, said, len(failures),
			moduleLookupDisabled)
	case want == 1 && len(failures) == 0:
		t.Errorf("%s failed with no Failure: %q", what, said)
	case want == 1 && names != "" && !slices.ContainsFunc(said, func(text string) bool {
		return strings.Contains(text, "needs "+names+", which no go.sum")
	}):
		t.Errorf("%s doesn't name %s alone as a module go.sum lacks a line for: %q", what, names, said)
	}
}

// TestModuleMissingReadsOnlyGoWordsForAMissingModule reads lines go said as it failed: a module the cache lacks,
// alone or under a package's header and go's progress, is missing, and so is the first of two; one beside any other
// problem, an import no required module provides under -mod=mod, and a compile error are not.
func TestModuleMissingReadsOnlyGoWordsForAMissingModule(t *testing.T) {
	t.Parallel()
	lookup := "consumer.go:3:8: module lookup disabled by GOPROXY=off"
	graph := "go: example.com/absent@v1.0.0: module lookup disabled by GOPROXY=off"
	for _, row := range []struct {
		name  string
		lines []string
		want  string
	}{
		{"an import's module", []string{"go: downloading example.com/absent v1.0.0", lookup}, lookup},
		{"under a header", []string{"# example.com/consumer", lookup, ""}, lookup},
		{"the module graph's", []string{graph}, graph},
		{"two", []string{graph, lookup}, graph},
		{"beside a compile error", []string{lookup, "./other.go:3:9: undefined: undefined"}, ""},
		{"an import no required module provides", []string{"go: finding module for package example.com/absent",
			"consumer.go:3:8: cannot find module providing package example.com/absent: module lookup disabled by GOPROXY=off"},
			""},
		{"nothing said", []string{""}, ""},
	} {
		if got := moduleMissing(row.lines); got != row.want {
			t.Errorf("%s: moduleMissing answered %q, want %q", row.name, got, row.want)
		}
	}
	cut := steward.ToolResult{ExitCode: 1, Output: []byte(lookup + "\n"), OutputCut: 10}
	if got := moduleMissingFrom(cut); got != "" {
		t.Errorf("output cut short answered %q, want nothing, since a line before the cut may say another problem", got)
	}
	if got := moduleMissingFrom(steward.ToolResult{Output: []byte(lookup + "\n")}); got != "" {
		t.Errorf("a go that passed answered %q, want nothing", got)
	}
}

// TestModulesNamedAreThoseGoTriedToFetch reads the modules go names as it tries to fetch them: a downloading line's
// module and version and a workspace import's, whose zip go needs, and a module graph's requirement, whose go.mod
// alone it needs, each once, in the order named. An import's bare place, a line naming no module, and a requirement go
// found no module for name none.
func TestModulesNamedAreThoseGoTriedToFetch(t *testing.T) {
	t.Parallel()
	named := []string{}
	for _, fetched := range modulesNamed([]string{
		"go: downloading example.com/second v1.0.0",
		"go: downloading example.com/absent v1.2.0\r",
		"consumer.go:4:2: module lookup disabled by GOPROXY=off",
		"go: example.com/graph@v0.3.0: module lookup disabled by GOPROXY=off",
		"go: downloading example.com/second v1.0.0",
		"go: downloading example.com/torn",
		"go: finding module for package example.com/absent",
		"go: example.com/consumer imports example.com/x: module lookup disabled by GOPROXY=off",
		"consumer.go:3:8: example.com/worked@v0.1.0: module lookup disabled by GOPROXY=off",
	}) {
		named = append(named, fetched.String())
	}
	expectEqual(t, "the modules named", named, []string{
		"example.com/second v1.0.0", "example.com/absent v1.2.0", "example.com/graph v0.3.0/go.mod",
		"example.com/worked v0.1.0",
	})
}
