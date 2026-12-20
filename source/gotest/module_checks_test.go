package gotest

import (
	"bytes"
	"compress/zlib"
	"context"
	"crypto/sha1"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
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

// recordedChecks are what go vet and go build print for a small workspace, example.com/fixture at the root with
// example.com/fixture/tools beside it, a file each: vet_<module>.txt of go vet ./... and build_<module>.txt of
// go build ./... in that module's directory. They are written by hand to match go 1.27.4's format, read from its
// output for a module of the same shape: go vet's findings bare, go build's under a `# package` header, a type error's
// detail and a redeclaration's other place indented beneath it, a file of a workspace sibling or outside the root
// reached by `..`, and a dependency's in the module cache by its absolute path. vet_deployed.txt is go vet -tags=deployed
// at the root, where a test file of the Deployed tier doesn't compile: go vet says so under `vet: `, beneath the package
// and its test variant.
//
//go:embed testdata/module_checks
var recordedChecks embed.FS

// checkAnswer is what the fake go says and how it exits, for one subcommand in one module.
type checkAnswer struct {
	recording string
	exit      int
}

// fakeModulesGo is a ToolRunner that starts nothing: go is found under /fake/bin, and each go answers what answers
// holds for its subcommand and the module it runs in, relative to root, or for its subcommand, the tags it was handed
// and the module, `vet -tags=deployed .`, when answers holds one, noting each command it was handed.
type fakeModulesGo struct {
	root    string
	answers map[string]checkAnswer
	mutex   sync.Mutex
	asked   []steward.ToolCommand
}

func (fake *fakeModulesGo) runner(t *testing.T) steward.ToolRunner {
	return steward.ToolRunner{
		Find: func(name string) (string, error) { return "/fake/bin/" + name, nil },
		Run: func(cancel context.Context, command steward.ToolCommand) (steward.ToolExit, error) {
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
			// An answer for the tags a go was handed, `vet -tags=deployed .`, stands before the subcommand's own.
			answer, known := fake.answers[command.Arguments[0]+" "+filepath.ToSlash(module)]
			if tagged := slices.IndexFunc(command.Arguments, func(word string) bool {
				return strings.HasPrefix(word, "-tags=")
			}); tagged >= 0 {
				if taggedAnswer, given := fake.answers[command.Arguments[0]+" "+command.Arguments[tagged]+" "+
					filepath.ToSlash(module)]; given {
					answer, known = taggedAnswer, true
				}
			}
			if !known {
				return steward.ToolExit{}, nil
			}
			contents, failure := recordedChecks.ReadFile("testdata/module_checks/" + answer.recording)
			if failure != nil {
				t.Errorf("reading the recorded %s: %v", answer.recording, failure)
				return steward.ToolExit{Code: -1}, failure
			}
			_, _ = command.StandardError.Write(contents)
			return steward.ToolExit{Code: answer.exit}, nil
		},
	}
}

// commands are the go commands the fake was handed, each its directory relative to root and its arguments.
func (fake *fakeModulesGo) commands() []string {
	fake.mutex.Lock()
	defer fake.mutex.Unlock()
	commands := []string{}
	for _, command := range fake.asked {
		module, _ := filepath.Rel(fake.root, command.Directory)
		commands = append(commands, filepath.ToSlash(module)+": go "+strings.Join(command.Arguments, " "))
	}
	return commands
}

// fixtureWorkspace writes a root with a go.mod of its own and a go.work using it, tools and clean, and answers it.
func fixtureWorkspace(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	writeFixture(t, root, "go.mod", "module example.com/fixture\n\ngo 1.27\n")
	writeFixture(t, root, "go.work", "go 1.27\n\nuse (\n\t.\n\t./tools\n\t./clean\n)\n")
	return root
}

// writeFixture writes one file under root, its directories made first.
func writeFixture(t *testing.T, root string, name string, contents string) {
	t.Helper()
	file := filepath.Join(root, filepath.FromSlash(name))
	if failure := os.MkdirAll(filepath.Dir(file), 0o755); failure != nil {
		t.Fatal(failure)
	}
	if failure := os.WriteFile(file, []byte(contents), 0o644); failure != nil {
		t.Fatal(failure)
	}
}

// installSourceOf is the install source of the tree at root, beside a git directory written for it whose one commit
// is on an empty tree, so its install reads the pins of a commit that pins no submodule.
func installSourceOf(test *testing.T, root string) steward.InstallSource {
	test.Helper()
	gitDirectory := filepath.Join(test.TempDir(), "git")
	writeObject := func(kind string, content string) string {
		whole := fmt.Sprintf("%s %d\x00%s", kind, len(content), content)
		sum := sha1.Sum([]byte(whole))
		name := hex.EncodeToString(sum[:])
		var deflated bytes.Buffer
		writer := zlib.NewWriter(&deflated)
		if _, failure := writer.Write([]byte(whole)); failure != nil {
			test.Fatal(failure)
		}
		if failure := writer.Close(); failure != nil {
			test.Fatal(failure)
		}
		writeFixture(test, gitDirectory, path.Join("objects", name[:2], name[2:]), deflated.String())
		return name
	}
	tree := writeObject("tree", "")
	commit := writeObject("commit", "tree "+tree+"\nauthor A <a@example.com> 0 +0000\n"+
		"committer A <a@example.com> 0 +0000\n\nfixture\n")
	return steward.InstallSource{Root: root, Commit: &commit, GitDirectory: gitDirectory}
}

// checksRan is what one verify of a single step left: its exit, its report, and what the step's function answered.
type checksRan struct {
	exit     int
	report   report.Result
	answered error
}

// runChecksStep runs check as the one step of a verify in root, its go through fake, and reads the report it wrote.
func runChecksStep(t *testing.T, root string, fake *fakeModulesGo, check func(*steward.Context) error) checksRan {
	t.Helper()
	return runChecksStepWith(t, root, fake.runner(t), check)
}

// runChecksStepWith is runChecksStep with the tools runner given.
func runChecksStepWith(t *testing.T, root string, tools steward.ToolRunner, check func(*steward.Context) error) checksRan {
	t.Helper()
	result := checksRan{}
	project := steward.Project{Name: "fixture", Verify: &steward.Command{Steps: []steward.Step{{
		Name:  "Check",
		Phase: report.PhaseCheck,
		Run: func(stepContext *steward.Context) error {
			result.answered = check(stepContext)
			return result.answered
		},
	}}}}
	var ticks atomic.Int64
	start := time.Date(2026, time.December, 4, 12, 0, 0, 0, time.UTC)
	var standardOutput, standardError bytes.Buffer
	result.exit = steward.Run(project, []string{"verify"}, steward.Environment{
		StandardOutput:   &standardOutput,
		StandardError:    &standardError,
		Variables:        map[string]string{},
		WorkingDirectory: root,
		Now:              func() time.Time { return start.Add(time.Duration(ticks.Add(1)) * time.Millisecond) },
		Tools:            tools,
	})
	read, failure := report.ReadLog(&standardOutput, report.ReadOptions{Exit: new(result.exit)})
	if failure != nil || read.Answer != report.AnswerRead {
		t.Fatalf("the report doesn't read: %v %v", failure, read.Refusal)
	}
	result.report = read
	return result
}

// units are the report's units, each its name and its outcome, in the order written.
func (result checksRan) units() []string {
	units := []string{}
	for _, read := range result.report.Objects {
		if unit, isUnit := read.Object.(report.UnitEnded); isUnit {
			units = append(units, unit.Name+" "+string(unit.Outcome))
		}
	}
	return units
}

// skippedReasons are the report's Skipped units, each its name and its reason, `-` for none, in the order written.
func (result checksRan) skippedReasons() []string {
	skipped := []string{}
	for _, read := range result.report.Objects {
		if unit, isUnit := read.Object.(report.UnitEnded); isUnit && unit.Outcome == report.StepSkipped {
			reason := "-"
			if unit.Reason != nil {
				reason = *unit.Reason
			}
			skipped = append(skipped, unit.Name+": "+reason)
		}
	}
	return skipped
}

// findings are the report's Findings, each its file, line, column, rule and message, in the order written.
func (result checksRan) findings() []string {
	findings := []string{}
	for _, read := range result.report.Objects {
		if finding, isFinding := read.Object.(report.Finding); isFinding {
			findings = append(findings, fmt.Sprintf("%s:%d:%d %s %s", *finding.File, *finding.Line, *finding.Column,
				finding.Rule, finding.Message))
		}
	}
	return findings
}

// failures are the report's Failures, each said in a line, in the order written.
func (result checksRan) failures() []report.Failure {
	failures := []report.Failure{}
	for _, read := range result.report.Objects {
		if failure, isFailure := read.Object.(report.Failure); isFailure {
			failures = append(failures, failure)
		}
	}
	return failures
}

// TestModulesAreTheRootThenEachWorkspaceUse lists the root's own module first, then each go.work use in lexical
// order, bare or quoted, in a block or on its own line, an absolute one under the root read relative to it, and leaves
// out a use outside the root.
func TestModulesAreTheRootThenEachWorkspaceUse(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFixture(t, root, "go.mod", "module example.com/fixture\n")
	writeFixture(t, root, "go.work", strings.Join([]string{
		"// The workspace.",
		"go 1.27",
		"",
		"use ./zeta // the last, by name",
		"use (",
		"\t.",
		"\t./tools/",
		"\t\"./with space\"",
		"\t../elsewhere",
		"\t" + filepath.Join(root, "absolute"),
		")",
		"use `./alpha`",
		"use ./beta",
	}, "\n"))
	modules, failure := Modules(root)
	if failure != nil {
		t.Fatal(failure)
	}
	expectEqual(t, "the modules", modules, []string{".", "absolute", "alpha", "beta", "tools", "with space", "zeta"})
}

// TestModulesAreWhatTheGoCommandBuilds lists the root for its own go.mod with no go.work, and leaves it out when a
// go.work doesn't use it, since the go command at the root then builds the workspace alone. The install
// steward.GoInstall derives from the same root reads the same rule: the go.mod of each module listed, and none other.
func TestModulesAreWhatTheGoCommandBuilds(t *testing.T) {
	t.Parallel()
	alone := t.TempDir()
	writeFixture(t, alone, "go.mod", "module example.com/fixture\n")
	beside := t.TempDir()
	writeFixture(t, beside, "go.mod", "module example.com/fixture\n")
	writeFixture(t, beside, "go.work", "go 1.27\n\nuse ./tools\n")
	writeFixture(t, beside, "tools/go.mod", "module example.com/fixture/tools\n")
	for _, row := range []struct {
		root string
		want []string
	}{{alone, []string{"."}}, {beside, []string{"tools"}}} {
		modules, failure := Modules(row.root)
		if failure != nil {
			t.Fatal(failure)
		}
		expectEqual(t, "the modules", modules, row.want)
		derived, failure := steward.GoInstall(installSourceOf(t, row.root))
		if failure != nil {
			t.Fatal(failure)
		}
		modulesGoMods := []string{}
		for _, module := range modules {
			modulesGoMods = append(modulesGoMods, path.Join(module, "go.mod"))
		}
		installGoMods := []string{}
		for _, installPath := range derived.Install.Paths {
			if path.Base(installPath) == "go.mod" {
				installGoMods = append(installGoMods, installPath)
			}
		}
		expectEqual(t, "the go.mod files the install holds", installGoMods, modulesGoMods)
	}
}

// TestModulesRefuseAWorkspaceTheGoCommandRefuses refuses a go.work that uses one directory twice, or doesn't read by
// the go command's grammar, as the go command refuses it, naming the file and never the machine's path to it.
func TestModulesRefuseAWorkspaceTheGoCommandRefuses(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		workspace string
		says      string
	}{
		{"use (\n\t./tools\n\t./tools/\n)\n", "go.work line 3 uses \"./tools/\", a directory line 2 already uses"},
		{"use ( ./alpha ./beta )\n", "go.work line 1 is a use directive that doesn't name one directory"},
		{"use ./tools\nrequire example.com/other v1.0.0\n", "go.work line 2 holds the directive \"require\", which the go command doesn't know"},
	} {
		root := t.TempDir()
		writeFixture(t, root, "go.work", row.workspace)
		_, failure := Modules(root)
		if failure == nil || !strings.Contains(failure.Error(), row.says) || strings.Contains(failure.Error(), root) {
			t.Errorf("the modules of %q answered %v, want a refusal saying %q", row.workspace, failure, row.says)
		}
	}
}

// TestModulesWithoutARootModule lists a workspace's uses alone when the root holds no go.mod, and refuses a root with
// neither a go.mod nor a go.work.
func TestModulesWithoutARootModule(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFixture(t, root, "go.work", "go 1.27\n\nuse (\n\t./go\n\t./command/steward\n)\n")
	modules, failure := Modules(root)
	if failure != nil {
		t.Fatal(failure)
	}
	expectEqual(t, "the modules", modules, []string{"command/steward", "go"})
	if _, failure := Modules(t.TempDir()); failure == nil {
		t.Error("an empty root listed modules, and has none to judge")
	}
}

// TestVetRecordsEveryModuleAndGoesOnAfterAFailure vets each of the workspace's modules with the plan's flags, the
// root's and tools' failing and clean's passing: every module is vetted though the first fails, each finding is a
// Finding named from the root, and each failed module has a Failure with the command that reruns it. The step fails,
// and VetModules answers ErrStepFailed so a caller stops.
func TestVetRecordsEveryModuleAndGoesOnAfterAFailure(t *testing.T) {
	t.Parallel()
	root := fixtureWorkspace(t)
	fake := &fakeModulesGo{root: root, answers: map[string]checkAnswer{
		"vet .":     {recording: "vet_root.txt", exit: 1},
		"vet tools": {recording: "vet_tools.txt", exit: 1},
	}}
	result := runChecksStep(t, root, fake, func(stepContext *steward.Context) error {
		return VetModules(stepContext, ModulesPlan{Tags: []string{IntegrationTag}})
	})
	expectEqual(t, "the go commands", fake.commands(), []string{
		".: go vet -tags=integration ./...",
		"clean: go vet -tags=integration ./...",
		"tools: go vet -tags=integration ./...",
	})
	expectEqual(t, "the units", result.units(), []string{". Failed", "clean Passed", "tools Failed"})
	expectEqual(t, "the findings", result.findings(), []string{
		"root.go:6:14 Vet fmt.Printf format %s has arg count of wrong type int",
		"lib/vetted.go:6:14 Vet fmt.Printf format %d has arg name of wrong type string",
		"tools/linter/linter.go:7:19 Vet Copy passes lock by value: example.com/fixture/tools/linter.Guarded contains sync.Mutex",
		"tools/linter/linter.go:7:45 Vet return copies lock value: example.com/fixture/tools/linter.Guarded contains sync.Mutex",
	})
	saidFailures := []string{}
	for _, failure := range result.failures() {
		saidFailures = append(saidFailures, said(failure))
	}
	expectEqual(t, "the Failures", saidFailures, []string{
		". | - | go vet found problems in . | go vet -tags=integration ./...",
		"tools | - | go vet found problems in tools | go -C tools vet -tags=integration ./...",
	})
	if failures := result.failures(); len(failures) == 2 && !slices.Contains(failures[1].Lines,
		"linter/linter.go:7:19: Copy passes lock by value: example.com/fixture/tools/linter.Guarded contains sync.Mutex") {
		t.Errorf("tools' Failure doesn't carry go vet's own lines: %q", failures[1].Lines)
	}
	if result.exit != 1 || !errors.Is(result.answered, steward.ErrStepFailed) {
		t.Errorf("the run exited %d and VetModules answered %v, want 1 and ErrStepFailed", result.exit, result.answered)
	}
}

// TestBuildRecordsCompileErrorsAndWritesNothing builds each of the plan's modules with -o naming the null device, so
// no executable is written into the tree, with the plan's flags and variables. Only lines that name a place become
// Findings: never a `# package` header or an error's indented detail, though it names a place, nor a file outside the root or in the module
// cache, while a workspace sibling's file reached by `..` is named from the root. Each module that didn't build has a
// Failure whose rerun runs it as the step did.
func TestBuildRecordsCompileErrorsAndWritesNothing(t *testing.T) {
	t.Parallel()
	root := fixtureWorkspace(t)
	fake := &fakeModulesGo{root: root, answers: map[string]checkAnswer{
		"build .":     {recording: "build_root.txt", exit: 1},
		"build tools": {recording: "build_tools.txt", exit: 1},
	}}
	plan := ModulesPlan{
		Modules:   []string{".", "tools", "clean"},
		Tags:      []string{IntegrationTag},
		Variables: map[string]string{"CGO_ENABLED": "0", "GOFLAGS": "-mod=mod -trimpath"},
		Unset:     []string{"GOOS"},
	}
	result := runChecksStep(t, root, fake, func(stepContext *steward.Context) error {
		return BuildModules(stepContext, plan)
	})
	built := "go build -o " + os.DevNull + " -tags=integration ./..."
	expectEqual(t, "the go commands", fake.commands(), []string{".: " + built, "tools: " + built, "clean: " + built})
	for _, command := range fake.asked {
		if !slices.Contains(command.Variables, "CGO_ENABLED=0") || !slices.Contains(command.Variables, "GOFLAGS=-mod=mod -trimpath") {
			t.Errorf("a go build ran without the plan's variables: %q", command.Variables)
		}
	}
	expectEqual(t, "the units", result.units(), []string{". Failed", "tools Failed", "clean Passed"})
	typeError := "cannot use Square{} (value of struct type Square) as Shape value in variable declaration: " +
		"Square does not implement Shape (wrong type for method Area)"
	expectEqual(t, "the findings", result.findings(), []string{
		"root.go:7:2 Build undefined: undefinedHere",
		"root.go:11:6 Build Root redeclared in this block",
		"lib/types.go:9:15 Build " + typeError,
		"lib/types.go:9:15 Build " + typeError,
		"tools/linter/linter.go:9:42 Build cannot use len(items) (value of type int) as string value in return statement",
	})
	rerun := "env -u GOOS CGO_ENABLED=0 GOFLAGS='-mod=mod -trimpath' go "
	saidFailures := []string{}
	for _, failure := range result.failures() {
		saidFailures = append(saidFailures, said(failure))
	}
	expectEqual(t, "the Failures", saidFailures, []string{
		". | - | go build failed in . | " + rerun + "build -o " + os.DevNull + " -tags=integration ./...",
		"tools | - | go build failed in tools | " + rerun + "-C tools build -o " + os.DevNull + " -tags=integration ./...",
	})
	if result.exit != 1 || !errors.Is(result.answered, steward.ErrStepFailed) {
		t.Errorf("the run exited %d and BuildModules answered %v, want 1 and ErrStepFailed", result.exit, result.answered)
	}
}

// TestModulesThatPassRecordNothingElse builds every module of the workspace cleanly: a Passed unit each, no Finding
// and no Failure, and the step passes.
func TestModulesThatPassRecordNothingElse(t *testing.T) {
	t.Parallel()
	root := fixtureWorkspace(t)
	fake := &fakeModulesGo{root: root, answers: map[string]checkAnswer{}}
	result := runChecksStep(t, root, fake, func(stepContext *steward.Context) error {
		return BuildModules(stepContext, ModulesPlan{})
	})
	expectEqual(t, "the units", result.units(), []string{". Passed", "clean Passed", "tools Passed"})
	if result.exit != 0 || result.answered != nil || len(result.findings()) != 0 || len(result.failures()) != 0 {
		t.Errorf("the run exited %d, answered %v, with %d findings and %d Failures, want 0, nil, none and none",
			result.exit, result.answered, len(result.findings()), len(result.failures()))
	}
}

// TestAPositionGoNamesByItsWholePathIsTheRootsFile names a file go vet prints by its whole path as the project's own
// file relative to the root, never joined onto the module go ran in as well. go prints a file outside the directory it
// ran in by its whole path when that is shorter than the relative one, as on a short root with a deep module, and
// RunTool takes the root out of it, so what reaches the Finding is already relative to the root.
func TestAPositionGoNamesByItsWholePathIsTheRootsFile(t *testing.T) {
	t.Parallel()
	root := fixtureWorkspace(t)
	writeFixture(t, root, "pkg/broken.go", "package pkg\n")
	writeFixture(t, root, "tools/go.mod", "module example.com/fixture/tools\n\ngo 1.27\n")
	writeFixture(t, root, "tools/tools.go", "package tools\n")
	tools := steward.ToolRunner{
		Find: func(name string) (string, error) { return "/fake/bin/" + name, nil },
		Run: func(cancel context.Context, command steward.ToolCommand) (steward.ToolExit, error) {
			if filepath.Base(command.Directory) != "tools" {
				return steward.ToolExit{}, nil
			}
			_, _ = fmt.Fprintf(command.StandardError, "# example.com/fixture/pkg\n%s:3:28: a finding in the root's package\n", filepath.Join(root, "pkg", "broken.go"))
			return steward.ToolExit{Code: 1}, nil
		},
	}
	ran := runChecksStepWith(t, root, tools, func(stepContext *steward.Context) error {
		return VetModules(stepContext, ModulesPlan{Modules: []string{RootModule, "tools"}})
	})
	if findings := ran.findings(); !slices.Equal(findings, []string{"pkg/broken.go:3:28 Vet a finding in the root's package"}) {
		t.Errorf("the findings are %q, want the root's pkg/broken.go", findings)
	}
}

// packagesWorkspace writes a root whose go.work uses its own module, example.com/fixture, and tools nested in it,
// example.com/fixture/tools, whose path extends the root's, and answers it.
func packagesWorkspace(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	writeFixture(t, root, "go.mod", "module example.com/fixture\n\ngo 1.27\n")
	writeFixture(t, root, "go.work", "go 1.27\n\nuse (\n\t.\n\t./tools\n)\n")
	writeFixture(t, root, "tools/go.mod", "module example.com/fixture/tools // the tools\n\ngo 1.27\n")
	return root
}

// TestNamedPackagesRunOnlyInTheModuleThatHoldsThem vets two packages the root's module holds: go vet runs in the root
// alone, handed those import paths in place of `./...`, tools holding none of them doesn't run and has no Unit, each
// package has a Unit of its own, Failed since the root's go vet failed, and the Failure's rerun names the packages the
// root ran.
func TestNamedPackagesRunOnlyInTheModuleThatHoldsThem(t *testing.T) {
	t.Parallel()
	root := packagesWorkspace(t)
	fake := &fakeModulesGo{root: root, answers: map[string]checkAnswer{"vet .": {recording: "vet_root.txt", exit: 1}}}
	result := runChecksStep(t, root, fake, func(stepContext *steward.Context) error {
		return VetModules(stepContext, ModulesPlan{
			Tags:     []string{IntegrationTag},
			Packages: []string{"example.com/fixture/lib", "example.com/fixture", "example.com/fixture/lib"},
		})
	})
	expectEqual(t, "the go commands", fake.commands(), []string{
		".: go vet -tags=integration example.com/fixture/lib example.com/fixture",
	})
	expectEqual(t, "the units", result.units(), []string{"example.com/fixture/lib Failed", "example.com/fixture Failed"})
	saidFailures := []string{}
	for _, failure := range result.failures() {
		saidFailures = append(saidFailures, said(failure))
	}
	expectEqual(t, "the Failures", saidFailures, []string{
		". | - | go vet found problems in . | go vet -tags=integration example.com/fixture/lib example.com/fixture",
	})
	if result.exit != 1 || !errors.Is(result.answered, steward.ErrStepFailed) {
		t.Errorf("the run exited %d and VetModules answered %v, want 1 and ErrStepFailed", result.exit, result.answered)
	}
}

// TestNamedPackagesThatPassHaveAUnitEach vets two packages the root's module holds, and go vet passes there: each
// package has a Unit of its own, Passed, no Finding and no Failure, and the step passes.
func TestNamedPackagesThatPassHaveAUnitEach(t *testing.T) {
	t.Parallel()
	root := packagesWorkspace(t)
	fake := &fakeModulesGo{root: root, answers: map[string]checkAnswer{}}
	result := runChecksStep(t, root, fake, func(stepContext *steward.Context) error {
		return VetModules(stepContext, ModulesPlan{Packages: []string{"example.com/fixture", "example.com/fixture/lib"}})
	})
	expectEqual(t, "the go commands", fake.commands(), []string{".: go vet example.com/fixture example.com/fixture/lib"})
	expectEqual(t, "the units", result.units(), []string{"example.com/fixture Passed", "example.com/fixture/lib Passed"})
	if result.exit != 0 || result.answered != nil || len(result.findings()) != 0 || len(result.failures()) != 0 {
		t.Errorf("the run exited %d, answered %v, with %d findings and %d Failures, want 0, nil, none and none",
			result.exit, result.answered, len(result.findings()), len(result.failures()))
	}
}

// TestANamedPackageIsHeldByTheLongestModulePath builds packages of a workspace whose tools module nests in the root's
// and extends its path: a package under tools' path runs in tools, never the root, and one whose path only starts with
// tools' path's letters, example.com/fixture/toolsmith, is the root's, since a module's path holds a package only up to
// a slash. Each package's Unit carries its own module's outcome, and each module's rerun names its own packages.
func TestANamedPackageIsHeldByTheLongestModulePath(t *testing.T) {
	t.Parallel()
	root := packagesWorkspace(t)
	fake := &fakeModulesGo{root: root, answers: map[string]checkAnswer{"build tools": {recording: "build_tools.txt", exit: 1}}}
	result := runChecksStep(t, root, fake, func(stepContext *steward.Context) error {
		return BuildModules(stepContext, ModulesPlan{Packages: []string{
			"example.com/fixture/tools/linter", "example.com/fixture/toolsmith", "example.com/fixture/tools",
		}})
	})
	built := "go build -o " + os.DevNull + " "
	expectEqual(t, "the go commands", fake.commands(), []string{
		".: " + built + "example.com/fixture/toolsmith",
		"tools: " + built + "example.com/fixture/tools/linter example.com/fixture/tools",
	})
	expectEqual(t, "the units", result.units(), []string{"example.com/fixture/toolsmith Passed",
		"example.com/fixture/tools/linter Failed", "example.com/fixture/tools Failed"})
	saidFailures := []string{}
	for _, failure := range result.failures() {
		saidFailures = append(saidFailures, said(failure))
	}
	expectEqual(t, "the Failures", saidFailures, []string{"tools | - | go build failed in tools | go -C tools build -o " +
		os.DevNull + " example.com/fixture/tools/linter example.com/fixture/tools"})
}

// TestNamedPackagesThatCantBeRunAreRefused refuses, before any go runs, a package that is a pattern rather than an
// import path, one no judged module holds, and one held by a module the plan's Modules leave out, though the root's
// shorter path is a prefix of it, so the package is never run in a module that doesn't hold it.
func TestNamedPackagesThatCantBeRunAreRefused(t *testing.T) {
	t.Parallel()
	root := packagesWorkspace(t)
	for _, row := range []struct {
		plan ModulesPlan
		says string
	}{
		{ModulesPlan{Packages: []string{"./lib"}}, `the plan's package "./lib" is a pattern rather than an import path`},
		{ModulesPlan{Packages: []string{"../elsewhere"}}, `the plan's package "../elsewhere" is a pattern`},
		{ModulesPlan{Packages: []string{"example.com/fixture/..."}}, `the plan's package "example.com/fixture/..." is a pattern`},
		{ModulesPlan{Packages: []string{"/lib"}}, `the plan's package "/lib" is a pattern`},
		{ModulesPlan{Packages: []string{""}}, `the plan's package "" is a pattern`},
		{ModulesPlan{Packages: []string{"example.com/fixture", "example.org/elsewhere"}},
			"the plan's package example.org/elsewhere is held by no module judged, so it can't be run in any"},
		{ModulesPlan{Modules: []string{RootModule}, Packages: []string{"example.com/fixture/tools/linter"}},
			"the plan's package example.com/fixture/tools/linter is held by the module tools, which the plan's modules leave out"},
	} {
		fake := &fakeModulesGo{root: root, answers: map[string]checkAnswer{}}
		result := runChecksStep(t, root, fake, func(stepContext *steward.Context) error {
			return VetModules(stepContext, row.plan)
		})
		if result.exit != 2 || result.answered == nil || !strings.Contains(result.answered.Error(), row.says) {
			t.Errorf("the packages %q exited %d answering %v, want 2 and a refusal saying %q",
				row.plan.Packages, result.exit, result.answered, row.says)
		}
		expectEqual(t, "the go commands of a refused plan", fake.commands(), []string{})
	}
}

// TestNamedPackagesOfAModuleWhoseGoModDoesntReadAreRefused refuses, before any go runs, a plan naming packages when a
// module's go.mod is one the go command refuses or names no path, so which module holds a package is never guessed
// from a go.mod read in part.
func TestNamedPackagesOfAModuleWhoseGoModDoesntReadAreRefused(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		goMod string
		says  string
	}{
		{"module example.com/fixture/tools\n\nreplce example.com/a => ./a\n", `tools/go.mod line 3 holds the directive "replce", ` +
			"which the go command doesn't know, so which of the plan's packages the module tools holds can't be said"},
		{"module\n", "tools/go.mod line 1 is a module directive that doesn't name one module, so which of the plan's " +
			"packages the module tools holds can't be said"},
		{"go 1.27\n", "tools/go.mod names no module path, so which of the plan's packages the module tools holds can't be said"},
	} {
		root := packagesWorkspace(t)
		writeFixture(t, root, "tools/go.mod", row.goMod)
		fake := &fakeModulesGo{root: root, answers: map[string]checkAnswer{}}
		result := runChecksStep(t, root, fake, func(stepContext *steward.Context) error {
			return VetModules(stepContext, ModulesPlan{Packages: []string{"example.com/fixture"}})
		})
		if result.exit != 2 || result.answered == nil || !strings.Contains(result.answered.Error(), row.says) {
			t.Errorf("the go.mod %q exited %d answering %v, want 2 and a refusal saying %q", row.goMod, result.exit, result.answered, row.says)
		}
		expectEqual(t, "the go commands of a refused plan", fake.commands(), []string{})
	}
}

// TestEmptyPackagesRunEveryPackageOfEachModule vets with Packages empty but not nil, in a workspace whose tools and
// clean hold no go.mod: each module runs `./...` as a plan without Packages does, and no go.mod is read to run it.
func TestEmptyPackagesRunEveryPackageOfEachModule(t *testing.T) {
	t.Parallel()
	root := fixtureWorkspace(t)
	fake := &fakeModulesGo{root: root, answers: map[string]checkAnswer{}}
	result := runChecksStep(t, root, fake, func(stepContext *steward.Context) error {
		return VetModules(stepContext, ModulesPlan{Packages: []string{}})
	})
	expectEqual(t, "the go commands", fake.commands(), []string{".: go vet ./...", "clean: go vet ./...", "tools: go vet ./..."})
	expectEqual(t, "the units", result.units(), []string{". Passed", "clean Passed", "tools Passed"})
	if result.exit != 0 || result.answered != nil {
		t.Errorf("the run exited %d and VetModules answered %v, want 0 and nil", result.exit, result.answered)
	}
}

// TestATierVerifyNeverRunsIsStillVetted vets the root's module with verify's tag, then under each tier verify never
// runs, a go vet each, as `steward test` builds its tier alone. A test file of the Deployed tier that doesn't compile,
// which no go test of verify builds, fails the step: a Vet Finding at its line, a Failure of the module under the
// tier's tags, whose rerun builds with them, and units of each tag set, the plan's own bare and each further set's with
// its tags after the module's name.
func TestATierVerifyNeverRunsIsStillVetted(t *testing.T) {
	t.Parallel()
	root := fixtureWorkspace(t)
	writeFixture(t, root, "checkout_deployed_test.go", "//go:build deployed\n\npackage fixture\n\nimport \"testing\"\n\n"+
		"func TestCheckout(t *testing.T) {\n\t_ = t\n\t_ = deploymentAddress\n}\n")
	fake := &fakeModulesGo{root: root, answers: map[string]checkAnswer{
		"vet -tags=deployed .": {recording: "vet_deployed.txt", exit: 1},
	}}
	result := runChecksStep(t, root, fake, func(stepContext *steward.Context) error {
		return VetModules(stepContext, ModulesPlan{Modules: []string{"."}, Tags: []string{IntegrationTag},
			VetTags: [][]string{{WebBrowserTag}, {DeployedTag}}})
	})
	expectEqual(t, "the go commands", fake.commands(), []string{
		".: go vet -tags=integration ./...",
		".: go vet -tags=web_browser ./...",
		".: go vet -tags=deployed ./...",
	})
	expectEqual(t, "the units", result.units(), []string{
		". Passed", ". -tags=web_browser Passed", ". -tags=deployed Failed",
	})
	expectEqual(t, "the findings", result.findings(), []string{
		"checkout_deployed_test.go:9:9 Vet undefined: deploymentAddress",
	})
	saidFailures := []string{}
	for _, failure := range result.failures() {
		saidFailures = append(saidFailures, said(failure))
	}
	expectEqual(t, "the Failures", saidFailures, []string{
		". -tags=deployed | - | go vet found problems in . with -tags=deployed | go vet -tags=deployed ./...",
	})
	if result.exit != 1 || !errors.Is(result.answered, steward.ErrStepFailed) {
		t.Errorf("the run exited %d and VetModules answered %v, want 1 and ErrStepFailed", result.exit, result.answered)
	}
}

// TestATestFileNegatingATierTagIsAFinding reads each judged module's test files for a build constraint that negates a
// tier's tag, which would drop the file out of verify's build and vet and its tier's step, each built with it: each is a TierTag Finding at its
// constraint's line and its module a Failure, though go vet passes, so the step fails. A test file that names a tier's
// tag beside a platform, a file that isn't a test, and one under testdata are left alone, and a nested module's file is
// read once, as its own module's.
func TestATestFileNegatingATierTagIsAFinding(t *testing.T) {
	t.Parallel()
	root := packagesWorkspace(t)
	negating := "// The fast half, built only without the tag.\n\n//go:build !integration\n\npackage lib\n"
	writeFixture(t, root, "lib/fast_test.go", negating)
	writeFixture(t, root, "lib/mac_test.go", "//go:build darwin && integration\n\npackage lib\n")
	writeFixture(t, root, "lib/fast.go", "//go:build !integration\n\npackage lib\n")
	writeFixture(t, root, "lib/testdata/fixture_test.go", negating)
	writeFixture(t, root, "tools/linter/browser_test.go", "//go:build !(web_browser || deployed)\n\npackage linter\n")
	fake := &fakeModulesGo{root: root, answers: map[string]checkAnswer{}}
	result := runChecksStep(t, root, fake, func(stepContext *steward.Context) error {
		return VetModules(stepContext, ModulesPlan{Tags: []string{IntegrationTag}})
	})
	expectEqual(t, "the findings", result.findings(), []string{
		`lib/fast_test.go:3:1 TierTag the build constraint "//go:build !integration" negates the tier tag integration, ` +
			"so this test file drops out of every go built with the tag: verify's build and vet never see it, and the " +
			"tier's step never runs it; a test file of a tier names its tag, and a Unit test file names none",
		`tools/linter/browser_test.go:1:1 TierTag the build constraint "//go:build !(web_browser || deployed)" negates ` +
			"the tier tags web_browser and deployed, so this test file drops out of every go built with the tag: " +
			"verify's build and vet never see it, and the tier's step never runs it; a test file of a tier names its " +
			"tag, and a Unit test file names none",
	})
	saidFailures := []string{}
	for _, failure := range result.failures() {
		saidFailures = append(saidFailures, said(failure))
	}
	expectEqual(t, "the Failures", saidFailures, []string{
		". | - | . holds test files that negate a tier's tag, so verify's build and vet, built with it, leave them " +
			"out | -",
		"tools | - | tools holds test files that negate a tier's tag, so verify's build and vet, built with it, " +
			"leave them out | -",
	})
	expectEqual(t, "the units", result.units(), []string{". Passed", "tools Passed"})
	if result.exit != 1 || !errors.Is(result.answered, steward.ErrStepFailed) {
		t.Errorf("the run exited %d and VetModules answered %v, want 1 and ErrStepFailed", result.exit, result.answered)
	}
}

// TestAModulesPlanWhoseTagsGoCantBeHandedIsRefused refuses, before any go runs, a modules plan whose tags go can't be
// handed as one word, whose flags hand go tags of their own, which would replace its Tags, or whose VetTags name an
// empty set, the plan's own Tags, or one set twice, in any order.
func TestAModulesPlanWhoseTagsGoCantBeHandedIsRefused(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		plan ModulesPlan
		says string
	}{
		{"tags among the flags", ModulesPlan{Flags: []string{"-tags", IntegrationTag}}, "the plan's flags hand go -tags"},
		{"a tag with a dash", ModulesPlan{Tags: []string{"web-browser"}}, `the plan's tag "web-browser" isn't a build tag`},
		{"an empty set", ModulesPlan{VetTags: [][]string{{}}}, "the plan's VetTags name an empty set"},
		{"the plan's own tags", ModulesPlan{Tags: []string{IntegrationTag, "planted"},
			VetTags: [][]string{{"planted", IntegrationTag}}}, "the plan's VetTags name the set integration,planted, " +
			"which the plan vets with already"},
		{"a set twice", ModulesPlan{VetTags: [][]string{{DeployedTag}, {DeployedTag}}},
			"the plan's VetTags name the set deployed, which the plan vets with already"},
		{"a set's tag twice", ModulesPlan{VetTags: [][]string{{DeployedTag, DeployedTag}}},
			"a set of the plan's VetTags tags name deployed twice"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			root := fixtureWorkspace(t)
			fake := &fakeModulesGo{root: root, answers: map[string]checkAnswer{}}
			result := runChecksStep(t, root, fake, func(stepContext *steward.Context) error {
				return VetModules(stepContext, row.plan)
			})
			if result.answered == nil || !strings.Contains(result.answered.Error(), row.says) {
				t.Errorf("VetModules answered %v, want a refusal saying %q", result.answered, row.says)
			}
			if commands := fake.commands(); len(commands) > 0 {
				t.Errorf("a plan go can't be handed ran %q", commands)
			}
		})
	}
}

// TestAPlaceGoReplayedMapsOnlyToTheOneFileItCanMean reads places as go vet prints them in the module tools of a tree
// holding the files listed: a `vet: ` line, go vet's when a package's own files don't compile, is a place, and a place
// in another checkout's files, by a relative or a whole path, names the one file of the tree it can mean, among the
// packages named when there are some. A place stays unmapped when no file of the tree fits, when two do, or when the
// one that fits is in a nested module's package or a directory go ignores, and every place outside the tree stays
// unmapped when go's subcommand never replays, as go build's doesn't.
func TestAPlaceGoReplayedMapsOnlyToTheOneFileItCanMean(t *testing.T) {
	t.Parallel()
	tree := []string{
		"tools/thing/say.go", "tools/say.go", "tools/other/only.go", "tools/nested/go.mod", "tools/nested/inner.go",
		"tools/testdata/data.go", "tools/_hidden/hidden.go",
	}
	exists := func(file string) bool { return slices.Contains(tree, file) }
	for _, row := range []struct {
		line        string
		replays     bool
		directories []string
		want        []string
	}{
		{"vet: thing/say.go:6:19: cannot use \"x\" as int value", true, nil, []string{"tools/thing/say.go:6:19 cannot use \"x\" as int value"}},
		{"../../001/tools/other/only.go:5:2: self-assignment of value", true, nil, []string{"tools/other/only.go:5:2 self-assignment of value"}},
		{"/elsewhere/checkout/tools/other/only.go:5:2: self-assignment of value", true, nil, []string{"tools/other/only.go:5:2 self-assignment of value"}},
		{"../../001/tools/thing/say.go:5:2: self-assignment of value", true, nil, []string{}},
		{"../../001/tools/thing/say.go:5:2: self-assignment of value", true, []string{"tools/thing"}, []string{"tools/thing/say.go:5:2 self-assignment of value"}},
		{"../../001/tools/other/only.go:5:2: self-assignment of value", true, []string{"tools/thing"}, []string{}},
		{"../../001/tools/other/missing.go:5:2: self-assignment of value", true, nil, []string{}},
		{"../../001/tools/thing/missing.go:5:2: self-assignment of value", true, []string{"tools/thing"}, []string{}},
		{"../../001/tools/nested/inner.go:5:2: self-assignment of value", true, nil, []string{}},
		{"../../001/tools/testdata/data.go:5:2: self-assignment of value", true, nil, []string{}},
		{"../../001/tools/_hidden/hidden.go:5:2: self-assignment of value", true, nil, []string{}},
		{"../../001/tools/other/only.go:5:2: undefined: missing", false, nil, []string{}},
	} {
		replayed := func(named string) (string, bool) { return "", false }
		if row.replays {
			replayed = func(named string) (string, bool) { return replayedFile("tools", row.directories, named, exists) }
		}
		got := []string{}
		for _, finding := range positionsIn("tools", row.line, exists, replayed) {
			got = append(got, fmt.Sprintf("%s:%d:%d %s", *finding.File, *finding.Line, *finding.Column, finding.Message))
		}
		expectEqual(t, fmt.Sprintf("the findings of %q, packages %q", row.line, row.directories), got, row.want)
	}
}

// TestAPlaceGoReplayedIsReadAmongThePackagesNamed vets a package of tools, a module nested in the root's, whose place
// go replays from another checkout's file. tools holds a say.go of its own beside its package's, so among every package
// of tools the place could mean either, and the plan's package is what says which: the place names that package's
// file, from the root.
func TestAPlaceGoReplayedIsReadAmongThePackagesNamed(t *testing.T) {
	t.Parallel()
	root := packagesWorkspace(t)
	writeFixture(t, root, "tools/say.go", "package tools\n")
	writeFixture(t, root, "tools/thing/say.go", "package thing\n")
	tools := steward.ToolRunner{
		Find: func(name string) (string, error) { return "/fake/bin/" + name, nil },
		Run: func(cancel context.Context, command steward.ToolCommand) (steward.ToolExit, error) {
			_, _ = fmt.Fprint(command.StandardError, "../../001/tools/thing/say.go:5:2: self-assignment of value\n")
			return steward.ToolExit{Code: 1}, nil
		},
	}
	ran := runChecksStepWith(t, root, tools, func(stepContext *steward.Context) error {
		return VetModules(stepContext, ModulesPlan{Packages: []string{"example.com/fixture/tools/thing"}})
	})
	expectEqual(t, "the findings", ran.findings(), []string{"tools/thing/say.go:5:2 Vet self-assignment of value"})
}

// TestAVetFindingGoReplaysFromAnotherCheckoutNamesThisCheckoutsFile vets one module, with the machine's own go, from
// two checkouts sharing one `GOCACHE`, as a runner's checkouts do. go keys a vet result on the package's contents under
// -trimpath, which RunTool hands it, so the second checkout's go vet replays the first's, its place naming the first
// checkout's file, and the Finding still names the second checkout's own file at the same line and column. The second
// run's Failure is held to carry the first checkout's path, so the test fails rather than passing unproven if go stops
// replaying. Every go runs with only the variables given here, its caches, home and temporary files in the test's own
// directory, and the module imports nothing, so nothing is fetched.
func TestAVetFindingGoReplaysFromAnotherCheckoutNamesThisCheckoutsFile(t *testing.T) {
	t.Parallel()
	goProgram, failure := exec.LookPath("go")
	if failure != nil {
		t.Skipf("this test vets with the machine's own go, and it has none: %v", failure)
	}
	home := t.TempDir()
	variables := map[string]string{
		"CGO_ENABLED":     "0",
		"GOCACHE":         filepath.Join(home, "cache"),
		"GOENV":           "off",
		"GOFLAGS":         "",
		"GOMODCACHE":      filepath.Join(home, "modules"),
		"GOPATH":          filepath.Join(home, "path"),
		"GOPROXY":         "off",
		"GOTOOLCHAIN":     "local",
		"GOWORK":          "off",
		"HOME":            home,
		"TMPDIR":          home,
		"XDG_CONFIG_HOME": filepath.Join(home, "configuration"),
	}
	tools := steward.ToolRunner{
		Find: func(name string) (string, error) {
			if name != "go" {
				return "", fmt.Errorf("this test runs go alone, and was asked for %s", name)
			}
			return goProgram, nil
		},
		Run: steward.FromProcess().Tools.Run,
	}
	for checkout := range 2 {
		root := t.TempDir()
		writeFixture(t, root, "go.mod", "module example.com/fixture\n\ngo 1.22\n")
		writeFixture(t, root, "thing/same.go", "package thing\n\n// Same answers its argument.\nfunc Same(value int) int {\n"+
			"\tvalue = value\n\treturn value\n}\n")
		result := runChecksStepWith(t, root, tools, func(stepContext *steward.Context) error {
			return VetModules(stepContext, ModulesPlan{Variables: variables})
		})
		expectEqual(t, fmt.Sprintf("checkout %d's findings", checkout+1), result.findings(),
			[]string{"thing/same.go:5:2 Vet self-assignment of value"})
		failures := result.failures()
		if len(failures) != 1 {
			t.Fatalf("checkout %d has %d Failures, want 1", checkout+1, len(failures))
		}
		replayed := slices.ContainsFunc(failures[0].Lines, func(line string) bool { return strings.HasPrefix(line, "../") })
		if checkout == 1 && !replayed {
			t.Errorf("checkout 2's go vet named no other checkout's file, so it replayed nothing and proves nothing: %q",
				failures[0].Lines)
		}
	}
}
