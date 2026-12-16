package gotest

import (
	"fmt"
	"os/exec"
	"path/filepath"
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

// TestAModuleTheBoxLacksIsNotNow runs the machine's own go offline, against an empty module cache, over a module that
// needs a module the cache lacks, and through each way this package runs go: go build, go vet, go list for
// ListPackages and for Importers' scope, and go test. A module go.mod requires, whether go.sum holds its lines or,
// under -mod=mod, which lets go add them, doesn't, and a module the module graph needs before any package loads, are
// the box's gap, so each go that needs it ends the run NotNow, 75, its step Skipped, writing no Failure, saying go's
// words. go list -e lists a package whose import the module provides, so its listing passes and its go test says why.
// An import no required module provides, a go.sum line go may not add, and a compile error are the change's own: each
// stays red, 1. Every go runs with only the variables offlineVariables names, and fetches nothing.
func TestAModuleTheBoxLacksIsNotNow(t *testing.T) {
	t.Parallel()
	tools := offlineTools(t)
	shared := t.TempDir()
	importsAbsent := "package consumer\n\nimport \"example.com/absent\"\n\nvar X = absent.Y\n"
	requiresAbsent := func(goLine string) string {
		return "module " + consumerModule + "\n\ngo " + goLine + "\n\nrequire " + absentModule + " v1.0.0\n"
	}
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
	}{
		{"a required module the cache lacks", requiresAbsent("1.27"), absentGoSum, importsAbsent, "-mod=mod",
			notNow, notNow, passed, passed, notNow},
		{"a required module the cache lacks, read only", requiresAbsent("1.27"), absentGoSum, importsAbsent, "",
			notNow, notNow, passed, passed, notNow},
		{"a required module go may add go.sum lines for", requiresAbsent("1.27"), "", importsAbsent, "-mod=mod",
			notNow, notNow, passed, passed, notNow},
		{"a module the module graph needs", requiresAbsent("1.16"), absentGoSum, importsAbsent, "-mod=mod",
			notNow, notNow, notNow, notNow, notNow},
		{"a missing go.sum line", requiresAbsent("1.27"), "", importsAbsent, "",
			red, red, passed, passed, red},
		{"an import no required module provides", "module " + consumerModule + "\n\ngo 1.27\n", "", importsAbsent,
			"-mod=mod", red, red, passed, passed, red},
		{"an import no required module provides, read only", "module " + consumerModule + "\n\ngo 1.27\n", "",
			importsAbsent, "", red, red, passed, passed, red},
		{"a compile error", "module " + consumerModule + "\n\ngo 1.27\n", "", "package consumer\n\nvar X = undefined\n",
			"-mod=mod", red, red, passed, passed, red},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			writeFixture(t, root, "go.mod", row.goMod)
			if row.goSum != "" {
				writeFixture(t, root, "go.sum", row.goSum)
			}
			writeFixture(t, root, "consumer.go", row.source)
			writeFixture(t, root, "consumer_test.go", "package consumer\n\nimport \"testing\"\n\nfunc TestX(t *testing.T) {}\n")
			variables := offlineVariables(t, shared, row.goFlags)
			plan := ModulesPlan{Variables: variables}
			for _, check := range []struct {
				name string
				want int
				run  func(stepContext *steward.Context) error
			}{
				{"go build", row.build, func(stepContext *steward.Context) error { return BuildModules(stepContext, plan) }},
				{"go vet", row.vet, func(stepContext *steward.Context) error { return VetModules(stepContext, plan) }},
				{"go list", row.list, func(stepContext *steward.Context) error {
					_, failure := ListPackages(stepContext, plan)
					return failure
				}},
				{"go list's scope", row.scope, func(stepContext *steward.Context) error {
					_, failure := Importers(stepContext, steward.ChangedPaths{Known: true, Paths: []string{"consumer.go"}},
						Scope{Plan: plan})
					return failure
				}},
			} {
				result := runChecksStepWith(t, root, tools, check.run)
				expectHeldOrRed(t, check.name, result.exit, result.answered, len(result.failures()), check.want)
			}
			tested := runPlanWith(t, Plan{Module: consumerModule, Packages: []string{consumerModule}, Variables: variables},
				&fakeTestGo{}, planOptions{tools: tools, root: root})
			expectHeldOrRed(t, "go test", tested.exit, tested.err, len(tested.failures()), row.test)
			if row.test == notNow {
				expectEqual(t, "go test's units", tested.units(), []string{consumerModule + " Skipped"})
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

// TestARedStandsBesideAModuleTheBoxLacks reads a package the box's module cache lacks a module for, in one go test
// beside beta's red. Read first, it ends the run NotNow, 75, and beta, read after, is judged no further: both are
// Skipped, and no Failure is written. Read after the red, it is Skipped and writes nothing, and the red stands, 1, with
// beta's Failures alone, so a red is never answered as NotNow.
func TestARedStandsBesideAModuleTheBoxLacks(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		stream   func() string
		exit     int
		units    []string
		failures int
	}{
		{"the box's gap first", func() string { return needsAbsent + streamOf(t, "plain.jsonl", betaPackage) }, 75,
			[]string{betaPackage + " Skipped", needsPackage + " Skipped"}, 0},
		{"the red first", func() string { return streamOf(t, "plain.jsonl", betaPackage) + needsAbsent }, 1,
			[]string{betaPackage + " Failed", needsPackage + " Skipped"}, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := &fakeTestGo{answer: func([]string) fakeAnswer { return fakeAnswer{stream: row.stream(), exit: 1} }}
			result := runPlan(t, Plan{Module: fixtureModule, Packages: []string{betaPackage, needsPackage}}, fake)
			if result.exit != row.exit || len(result.failures()) != row.failures {
				t.Errorf("the run exited %d with %d Failures, want %d with %d:\n%s", result.exit, len(result.failures()),
					row.exit, row.failures, result.stderr)
			}
			expectEqual(t, "the units", result.units(), row.units)
		})
	}
}

// expectHeldOrRed fails the test unless what, a verify of one step whose go needed a module, exited want: 75 answering
// the NotNow that says go's words with no Failure, 1 with at least one, or 0.
func expectHeldOrRed(t *testing.T, what string, exit int, answered error, failures int, want int) {
	t.Helper()
	if exit != want {
		t.Errorf("%s exited %d answering %v with %d Failures, want %d", what, exit, answered, failures, want)
		return
	}
	switch {
	case want == 75 && (answered == nil || !strings.Contains(answered.Error(), moduleLookupDisabled) || failures > 0):
		t.Errorf("%s answered %v with %d Failures, want go's words %q and none", what, answered, failures,
			moduleLookupDisabled)
	case want == 1 && failures == 0:
		t.Errorf("%s failed answering %v with no Failure", what, answered)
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
