package gotest

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/system-inc/steward-go/source/steward"
)

// listingAnswer is what the fake go list prints on its standard output in one module, and how it exits.
type listingAnswer struct {
	listed string
	said   string
	exit   int
}

// fakeListingGo is a ToolRunner that starts nothing: each go list answers what answers holds for the module it runs
// in, relative to root, noting each command it was handed. Its answers are written by hand to match what
// `go list -e -f {{.ImportPath}} ./...` prints in go 1.27.4: one import path a line. `go env GOOS GOARCH` answers
// the GOOS the command runs with, darwin when it sets none, and amd64, a line each, as go env prints them.
type fakeListingGo struct {
	root    string
	answers map[string]listingAnswer
	mutex   sync.Mutex
	asked   []steward.ToolCommand
}

func (fake *fakeListingGo) runner() steward.ToolRunner {
	return steward.ToolRunner{
		Find: func(name string) (string, error) { return "/fake/bin/" + name, nil },
		Run: func(_ context.Context, command steward.ToolCommand) (steward.ToolExit, error) {
			asked, untrimmed := askedOfGo(command.Arguments)
			if untrimmed != nil {
				return steward.ToolExit{Code: -1}, untrimmed
			}
			command.Arguments = asked
			fake.mutex.Lock()
			fake.asked = append(fake.asked, command)
			fake.mutex.Unlock()
			module, failure := filepath.Rel(fake.root, command.Directory)
			if failure != nil {
				return steward.ToolExit{Code: -1}, failure
			}
			if command.Arguments[0] == "env" {
				// go env answers the platform the command runs with: GOOS as its variables say, on an amd64 darwin.
				platform := "darwin"
				for _, variable := range command.Variables {
					if value, isGOOS := strings.CutPrefix(variable, "GOOS="); isGOOS {
						platform = value
					}
				}
				_, _ = command.StandardOutput.Write([]byte(platform + "\namd64\n"))
				return steward.ToolExit{}, nil
			}
			answer := fake.answers[filepath.ToSlash(module)]
			_, _ = command.StandardOutput.Write([]byte(answer.listed))
			_, _ = command.StandardError.Write([]byte(answer.said))
			return steward.ToolExit{Code: answer.exit}, nil
		},
	}
}

// listPackagesIn runs ListPackages with plan as a verify step's work in the workspace at root, and answers what it
// listed, the commands the fake was handed, and the error ListPackages answered.
func listPackagesIn(t *testing.T, root string, fake *fakeListingGo, plan ModulesPlan) ([]ModulePackages, []steward.ToolCommand, error) {
	t.Helper()
	var listed []ModulePackages
	var answered error
	ran := runChecksStepWith(t, root, fake.runner(), func(stepContext *steward.Context) error {
		listed, answered = ListPackages(stepContext, plan)
		return nil
	})
	if ran.exit != 0 {
		t.Fatalf("the step's run exited %d", ran.exit)
	}
	fake.mutex.Lock()
	defer fake.mutex.Unlock()
	return listed, slices.Clone(fake.asked), answered
}

// TestListPackagesListsEveryModulesPackages lists each module's packages with `go list -e -f {{.ImportPath}} ./...`
// from the module's own directory, the plan's flags before `./...` and its variables over the run's own, so GOOS
// reaches go list, and answers each module's import paths sorted and once, in Modules' order.
func TestListPackagesListsEveryModulesPackages(t *testing.T) {
	t.Parallel()
	root := fixtureWorkspace(t)
	fake := &fakeListingGo{root: root, answers: map[string]listingAnswer{
		".":     {listed: "example.com/fixture\nexample.com/fixture/reader\n"},
		"tools": {listed: "example.com/fixture/tools/linter\nexample.com/fixture/tools\n\n", said: "go: warning: \"./...\" matched only test files\n"},
		"clean": {listed: "example.com/fixture/clean\n"},
	}}
	listed, asked, failure := listPackagesIn(t, root, fake, ModulesPlan{
		Tags:      []string{IntegrationTag},
		Variables: map[string]string{"GOOS": "linux"},
		Unset:     []string{"GOFLAGS"},
	})
	if failure != nil {
		t.Fatal(failure)
	}
	want := []ModulePackages{
		{Module: ".", Packages: []string{"example.com/fixture", "example.com/fixture/reader"}},
		{Module: "clean", Packages: []string{"example.com/fixture/clean"}},
		{Module: "tools", Packages: []string{"example.com/fixture/tools", "example.com/fixture/tools/linter"}},
	}
	if !slices.EqualFunc(listed, want, func(got ModulePackages, wanted ModulePackages) bool {
		return got.Module == wanted.Module && slices.Equal(got.Packages, wanted.Packages)
	}) {
		t.Errorf("listed %+v, want %+v", listed, want)
	}
	for _, command := range asked {
		if strings.Join(command.Arguments, " ") != "list -e -f {{.ImportPath}} -tags=integration ./..." {
			t.Errorf("go was handed %q", command.Arguments)
		}
		if !slices.Contains(command.Variables, "GOOS=linux") || slices.ContainsFunc(command.Variables, func(variable string) bool { return strings.HasPrefix(variable, "GOFLAGS=") }) {
			t.Errorf("go list ran with %q, want GOOS=linux and no GOFLAGS", command.Variables)
		}
	}
}

// TestListPackagesAnswersAListingThatFailed answers an error naming the module and holding go's own words when a go
// list fails, and lists nothing, and lists only the modules a plan names when it names some.
func TestListPackagesAnswersAListingThatFailed(t *testing.T) {
	t.Parallel()
	root := fixtureWorkspace(t)
	fake := &fakeListingGo{root: root, answers: map[string]listingAnswer{
		".":     {listed: "example.com/fixture\n"},
		"clean": {listed: "example.com/fixture/clean\n"},
		"tools": {said: "go: errors parsing go.mod:\ngo.mod:3: unknown directive: requir\n", exit: 1},
	}}
	listed, _, failure := listPackagesIn(t, root, fake, ModulesPlan{})
	if listed != nil || failure == nil || !strings.Contains(failure.Error(), "go list couldn't list the packages of tools, exiting 1") ||
		!strings.Contains(failure.Error(), "unknown directive: requir") {
		t.Errorf("a failed listing answered %+v, %v", listed, failure)
	}

	listed, asked, failure := listPackagesIn(t, root, &fakeListingGo{root: root, answers: fake.answers}, ModulesPlan{Modules: []string{RootModule}})
	if failure != nil || len(listed) != 1 || listed[0].Module != RootModule || len(asked) != 1 || asked[0].Directory != root {
		t.Errorf("listing the root's module alone answered %+v, %v, asking %d", listed, failure, len(asked))
	}
}

// TestListPackagesRefusesAModuleWithNoPackage refuses a module whose listing holds no package, as go's warning that
// `./...` matched none leaves it, naming the module, the platform go env says the listing ran for, and the flags, since
// its tests would pass having judged nothing.
func TestListPackagesRefusesAModuleWithNoPackage(t *testing.T) {
	t.Parallel()
	root := fixtureWorkspace(t)
	fake := &fakeListingGo{root: root, answers: map[string]listingAnswer{
		".":     {listed: "example.com/fixture\n"},
		"clean": {said: "go: warning: \"./...\" matched no packages\n"},
		"tools": {listed: "example.com/fixture/tools\n"},
	}}
	for _, row := range []struct {
		plan ModulesPlan
		says string
	}{
		{ModulesPlan{Variables: map[string]string{"GOOS": "plan9"}, Tags: []string{IntegrationTag}, Flags: []string{"-mod=mod"}},
			"go list found no package in clean under GOOS=plan9 GOARCH=amd64 with the flags -tags=integration -mod=mod, so its tests would judge nothing"},
		{ModulesPlan{}, "go list found no package in clean under GOOS=darwin GOARCH=amd64 with no flags"},
	} {
		listed, _, failure := listPackagesIn(t, root, &fakeListingGo{root: root, answers: fake.answers}, row.plan)
		if listed != nil || failure == nil || !strings.Contains(failure.Error(), row.says) {
			t.Errorf("a module with no package answered %+v, %v, want a refusal saying %q", listed, failure, row.says)
		}
	}
	// It is a refusal: a step that returns it ends the run Refused, exit 2.
	ran := runChecksStepWith(t, root, (&fakeListingGo{root: root, answers: fake.answers}).runner(), func(stepContext *steward.Context) error {
		_, failure := ListPackages(stepContext, ModulesPlan{})
		return failure
	})
	if ran.exit != 2 {
		t.Errorf("a step returning the refusal exited %d, want 2", ran.exit)
	}
}

// TestListPackagesRefusesAPatternEchoedForAPackage refuses a module whose listing answers the pattern it was handed
// rather than an import path, naming the module, as go 1.27.4's `go list -e ./...` does in a directory its go.work
// uses no module of: it prints `./...` and exits 0, saying why only on its standard error, and tests run over the
// pattern would judge nothing of the module.
func TestListPackagesRefusesAPatternEchoedForAPackage(test *testing.T) {
	test.Parallel()
	root := fixtureWorkspace(test)
	said := "pattern ./...: directory prefix . does not contain modules listed in go.work or their selected dependencies\n"
	fake := &fakeListingGo{root: root, answers: map[string]listingAnswer{
		".":     {listed: "./...\n", said: said},
		"clean": {listed: "example.com/fixture/clean\n"},
		"tools": {listed: "example.com/fixture/tools\n"},
	}}
	listed, _, failure := listPackagesIn(test, root, fake, ModulesPlan{})
	want := "go list answered the pattern ./... in . rather than an import path"
	if listed != nil || failure == nil || !strings.Contains(failure.Error(), want) ||
		!strings.Contains(failure.Error(), "directory prefix . does not contain modules listed in go.work") {
		test.Errorf("a listing of the pattern answered %+v, %v, want a refusal saying %q and go's words",
			listed, failure, want)
	}
	ran := runChecksStepWith(test, root, (&fakeListingGo{root: root, answers: fake.answers}).runner(),
		func(stepContext *steward.Context) error {
			_, failure := ListPackages(stepContext, ModulesPlan{})
			return failure
		})
	if ran.exit != 2 {
		test.Errorf("a step returning the refusal exited %d, want 2", ran.exit)
	}
}
