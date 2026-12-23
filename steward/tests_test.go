package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/system-inc/steward-go/source/gotest"
	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// library is this repository's module, whose packages the fake go below lists.
const library = "github.com/system-inc/steward-go"

// fakeGo is a ToolRunner that starts nothing. go lists this repository's three packages under root, and each go test
// says each package it was handed passed, but where failing names a test of it that failed, and leaves the log each
// test binary would in the folder go builds in; node says the launcher's tests passed. It keeps the arguments of each go
// test.
type fakeGo struct {
	root      string
	temporary string
	// failing are the packages a test fails in, each by its directory, with that test, and logs what the test log of a
	// package holds, by its directory.
	failing map[string]string
	logs    map[string]string
	mutex   sync.Mutex
	tested  [][]string
}

// stewardPackages are the directories of the packages the fake go lists.
var stewardPackages = []string{"source/release", "source/report", "source/steward"}

func (fake *fakeGo) runner() steward.ToolRunner {
	return steward.ToolRunner{
		Find: func(name string) (string, error) { return "/fake/bin/" + name, nil },
		Run: func(_ context.Context, command steward.ToolCommand) (steward.ToolExit, error) {
			if filepath.Base(command.Path) == "node" || command.Arguments[0] == "env" {
				return steward.ToolExit{}, nil
			}
			said, code := "", 0
			var failure error
			switch {
			case command.Arguments[0] == "list" && slices.Contains(command.Arguments, "./..."):
				for _, directory := range stewardPackages {
					said += library + "/" + directory + "\n"
				}
			case command.Arguments[0] == "list":
				for _, directory := range fake.asked(command.Arguments) {
					said += fmt.Sprintf(`{"ImportPath":%q,"Dir":%q,"Module":{"Path":%q,"GoMod":%q},"TestGoFiles":["a_test.go"]}`+"\n",
						library+"/"+directory, filepath.Join(fake.root, directory), library, filepath.Join(fake.root, "go.mod"))
				}
			case command.Arguments[0] == "test":
				said, code, failure = fake.test(command.Arguments)
			default:
				return steward.ToolExit{}, fmt.Errorf("the fake go was asked for %q", command.Arguments)
			}
			if failure == nil {
				_, failure = command.StandardOutput.Write([]byte(said))
			}
			return steward.ToolExit{Code: code}, failure
		},
	}
}

// asked are the directories of the packages a go command names, in the order it names them.
func (fake *fakeGo) asked(arguments []string) []string {
	directories := []string{}
	for _, argument := range arguments {
		if directory, ours := strings.CutPrefix(argument, library+"/"); ours {
			directories = append(directories, directory)
		}
	}
	return directories
}

// test is what one go test -json -work prints, and its exit, once the folder it builds in holds each package's log.
func (fake *fakeGo) test(arguments []string) (string, int, error) {
	fake.mutex.Lock()
	defer fake.mutex.Unlock()
	fake.tested = append(fake.tested, slices.Clone(arguments))
	folder := filepath.Join(fake.temporary, fmt.Sprintf("go-build%d", len(fake.tested)))
	said := fmt.Sprintf(`{"Action":"build-output","ImportPath":"","Output":"WORK=%s\n"}`+"\n", folder)
	code := 0
	for index, directory := range fake.asked(arguments) {
		importPath := library + "/" + directory
		binary := filepath.Join(folder, fmt.Sprintf("b%03d", index+1))
		if failure := os.MkdirAll(binary, 0o755); failure != nil {
			return "", 0, failure
		}
		for name, content := range map[string]string{
			"importcfg.link": "packagefile " + importPath + ".test=/cache/51-d\n",
			"testlog.txt":    "# test log\n" + fake.logs[directory],
		} {
			if failure := os.WriteFile(filepath.Join(binary, name), []byte(content), 0o644); failure != nil {
				return "", 0, failure
			}
		}
		action, test := "pass", "TestHolds"
		if failing, fails := fake.failing[directory]; fails {
			action, test, code = "fail", failing, 1
		}
		said += fmt.Sprintf(`{"Action":%q,"Package":%q,"Test":%q,"Elapsed":0.1}`+"\n", action, importPath, test)
		said += fmt.Sprintf(`{"Action":%q,"Package":%q,"Elapsed":0.2}`+"\n", action, importPath)
	}
	return said, code, nil
}

// stewardRan is one run of this steward's test steps: its exit, its report's objects as written, how each step ended and
// all it said.
type stewardRan struct {
	exit    int
	objects []string
	ended   map[string]report.StepOutcome
	said    string
}

// runTestSteps runs this steward's own steps of the unit tier, as main declares them, with the arguments given over a
// checkout of files, go and node the fake's.
func runTestSteps(t *testing.T, fake *fakeGo, files map[string]string, arguments ...string) stewardRan {
	t.Helper()
	fake.root, fake.temporary = t.TempDir(), t.TempDir()
	files["go.mod"] = "module " + library + "\n\ngo 1.27\n"
	for _, directory := range stewardPackages {
		files[directory+"/a_test.go"] = "package " + filepath.Base(directory) + "\n"
	}
	for name, content := range files {
		if failure := os.MkdirAll(filepath.Dir(filepath.Join(fake.root, name)), 0o755); failure != nil {
			t.Fatal(failure)
		}
		if failure := os.WriteFile(filepath.Join(fake.root, name), []byte(content), 0o644); failure != nil {
			t.Fatal(failure)
		}
	}
	steps := slices.DeleteFunc(slices.Clone(project.Verify.Steps), func(step steward.Step) bool { return step.Tier != steward.TierUnit })
	tiered := steward.Project{Name: project.Name, Verify: &steward.Command{Steps: steps}}
	var standardOutput, standardError bytes.Buffer
	ran := stewardRan{ended: map[string]report.StepOutcome{}}
	ran.exit = steward.Run(tiered, append(arguments, "--report", "Log"), steward.Environment{
		StandardOutput:     &standardOutput,
		StandardError:      &standardError,
		Variables:          map[string]string{},
		WorkingDirectory:   fake.root,
		Now:                func() time.Time { return time.Date(2026, time.December, 6, 12, 0, 0, 0, time.UTC) },
		Tools:              fake.runner(),
		TemporaryDirectory: t.TempDir(),
	})
	ran.said = standardOutput.String() + standardError.String()
	read, failure := report.ReadLog(strings.NewReader(standardOutput.String()), report.ReadOptions{Exit: &ran.exit})
	if failure != nil || read.Kind != report.ResultRead {
		t.Fatalf("the report doesn't read: %v %v\n%s", failure, read.Refusal, ran.said)
	}
	for _, object := range read.Objects {
		ran.objects = append(ran.objects, string(object.Text))
		if ended, isEnded := object.Object.(report.StepEnded); isEnded {
			ran.ended[ended.Name] = ended.Outcome
		}
	}
	return ran
}

// TestTheTestsStepRunsEveryPackageUnderTheRaceDetector runs verify's test steps: one go test of every package go lists,
// with -race, each package a unit and the tests counted.
func TestTheTestsStepRunsEveryPackageUnderTheRaceDetector(t *testing.T) {
	t.Parallel()
	fake := &fakeGo{}
	ran := runTestSteps(t, fake, map[string]string{}, "verify")
	if ran.exit != 0 || ran.ended["Tests"] != report.StepPassed || ran.ended["Launcher"] != report.StepPassed {
		t.Errorf("exited %d with Tests %s and Launcher %s, want 0 and both Passed\n%s", ran.exit, ran.ended["Tests"], ran.ended["Launcher"], ran.said)
	}
	if len(fake.tested) != 1 || !slices.Contains(fake.tested[0], "-race") || !slices.Equal(fake.asked(fake.tested[0]), stewardPackages) {
		t.Errorf("the go tests were %q, want one of %q with -race", fake.tested, stewardPackages)
	}
	for _, want := range []string{
		`{"type":"UnitEnded","step":"Tests","name":"` + library + `/source/steward","outcome":"Passed","seconds":0.2}`,
		`{"type":"Count","name":"TestsPassed","value":3,"step":"Tests"}`,
	} {
		if !slices.Contains(ran.objects, want) {
			t.Errorf("the report doesn't hold %s\n%s", want, strings.Join(ran.objects, "\n"))
		}
	}
}

// TestATestOfTheUnitTierRunsThePackagesNamed runs `go tool steward test unit <package>...`: go test runs those packages
// alone with -count=1, and a failing test's rerun is that command for its package. The launcher's tests run only when its
// directory is named, and the step skips otherwise, saying so. A package with no test here is refused, naming it.
func TestATestOfTheUnitTierRunsThePackagesNamed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		packages []string
		exit     int
		tested   []string
		says     []string
		launcher report.StepOutcome
	}{
		{name: "TwoPackages", packages: []string{"./source/report", "./source/steward"}, exit: 1,
			tested: []string{"source/report", "source/steward"},
			says: []string{"TestRed failed in " + library + "/source/steward", "rerun it alone: go tool steward test unit ./source/steward\n",
				"Launcher Skipped 0.0s, none of the packages named is ./source/release, which holds release's npm launcher tests"},
			launcher: report.StepSkipped},
		{name: "TheLaunchersDirectory", packages: []string{"./source/release"}, tested: []string{"source/release"}, launcher: report.StepPassed},
		{name: "APackageWithNoTest", packages: []string{"./example"}, exit: 2,
			says: []string{"the package ./example holds no unit test among the packages the step runs"}, launcher: report.StepSkipped},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := &fakeGo{failing: map[string]string{"source/steward": "TestRed"}}
			// --all runs Launcher past the failing test, so it says why it skips.
			ran := runTestSteps(t, fake, map[string]string{"example/e.go": "package example\n"}, append([]string{"test", "unit", "--all"}, row.packages...)...)
			if ran.exit != row.exit || ran.ended["Launcher"] != row.launcher {
				t.Errorf("exited %d with Launcher %s, want %d and %s\n%s", ran.exit, ran.ended["Launcher"], row.exit, row.launcher, ran.said)
			}
			tested := []string{}
			for _, arguments := range fake.tested {
				tested = append(tested, fake.asked(arguments)...)
				if !slices.Contains(arguments, "-count=1") {
					t.Errorf("go test ran without -count=1: %q", arguments)
				}
			}
			if !slices.Equal(tested, row.tested) {
				t.Errorf("go test was handed %q, want %q", tested, row.tested)
			}
			for _, says := range row.says {
				if !strings.Contains(ran.said, says) {
					t.Errorf("the run doesn't say %q:\n%s", says, ran.said)
				}
			}
		})
	}
}

// TestATestThatReadsTheRepositorysRootFailsTheStep runs verify with one package's test log holding a stat of the
// repository's root: the step fails, naming the package, since rootReaders names none.
func TestATestThatReadsTheRepositorysRootFailsTheStep(t *testing.T) {
	t.Parallel()
	fake := &fakeGo{logs: map[string]string{"source/report": "stat ../..\n", "source/steward": "open ../../go.mod\n"}}
	ran := runTestSteps(t, fake, map[string]string{}, "verify")
	if ran.exit != 1 || ran.ended["Tests"] != report.StepFailed {
		t.Errorf("exited %d with Tests %s, want 1 and Failed\n%s", ran.exit, ran.ended["Tests"], ran.said)
	}
	if !strings.Contains(ran.said, library+"/source/report's tests read their module's root folder (`stat ../..`)") ||
		strings.Contains(ran.said, "source/steward's tests read their module's root folder") {
		t.Errorf("the run doesn't name source/report alone, with the line it read the root by:\n%s", ran.said)
	}
}

// TestAModuleTheStepDoesntTestIsRefused runs verify over a go.work naming a second module, which Build and Vet would
// judge: the step refuses it, running no test, rather than leaving that module's tests unrun and unsaid.
func TestAModuleTheStepDoesntTestIsRefused(t *testing.T) {
	t.Parallel()
	fake := &fakeGo{}
	ran := runTestSteps(t, fake, map[string]string{
		"go.work":      "go 1.27\n\nuse (\n\t.\n\t./tools\n)\n",
		"tools/go.mod": "module " + library + "/tools\n\ngo 1.27\n",
	}, "verify")
	if ran.exit != 2 || len(fake.tested) != 0 || !strings.Contains(ran.said, "tests the root's module alone, and Build and Vet judge 2 modules") {
		t.Errorf("exited %d after %d go tests, want 2 after none, saying why\n%s", ran.exit, len(fake.tested), ran.said)
	}
}

// TestNoPackageHereReadsTheRootOnPurpose holds rootReaders to a list, an empty one, since nil would hold nothing.
func TestNoPackageHereReadsTheRootOnPurpose(t *testing.T) {
	t.Parallel()
	if rootReaders == nil || !slices.Equal(rootReaders, []gotest.RootReader{}) {
		t.Errorf("rootReaders are %v, want an empty list", rootReaders)
	}
}
