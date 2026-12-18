package gotest

import (
	"bytes"
	"compress/zlib"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// scopeFixture is go list -e -json -test ./... of a module, example.com/fixture, written by hand in go 1.27.4's shape,
// each object's Dir under the module's root. Its graph:
//
//   - core holds core.go, core_windows.go and core_windows.s a build constraint leaves out on darwin, schema.json it
//     embeds, core_test.go, whose tests embed testdata/golden.txt, and core_external_test.go, which imports mock;
//   - mock imports core and has no tests, so core's test binary builds it again beside core's tests;
//   - helper imports core and has no tests, and only service's tests import it;
//   - service imports nothing of the module's, and its tests import helper;
//   - api imports core, and has tests;
//   - tool imports api, and has no tests;
//   - client imports service, and has tests.
var scopeFixture = []map[string]any{
	{"ImportPath": "example.com/fixture/core", "Dir": "core", "GoFiles": []string{"core.go"},
		"IgnoredGoFiles": []string{"core_windows.go"}, "IgnoredOtherFiles": []string{"core_windows.s"},
		"EmbedFiles":  []string{"schema.json"},
		"TestGoFiles": []string{"core_test.go"}, "TestEmbedFiles": []string{"testdata/golden.txt"},
		"XTestGoFiles": []string{"core_external_test.go"}, "Imports": []string{"embed"},
		"TestImports": []string{"testing"}, "XTestImports": []string{"example.com/fixture/mock", "testing"},
		"Deps": []string{"embed"}},
	{"ImportPath": "example.com/fixture/mock", "Dir": "mock", "GoFiles": []string{"mock.go"},
		"Imports": []string{"example.com/fixture/core"}, "Deps": []string{"embed", "example.com/fixture/core"}},
	{"ImportPath": "example.com/fixture/helper", "Dir": "helper", "GoFiles": []string{"helper.go"},
		"Imports": []string{"example.com/fixture/core"}, "Deps": []string{"embed", "example.com/fixture/core"}},
	{"ImportPath": "example.com/fixture/service", "Dir": "service", "GoFiles": []string{"service.go"},
		"TestGoFiles": []string{"service_test.go"}, "Imports": []string{"strings"},
		"TestImports": []string{"example.com/fixture/helper", "testing"}, "Deps": []string{"strings"}},
	{"ImportPath": "example.com/fixture/api", "Dir": "api", "GoFiles": []string{"api.go"},
		"XTestGoFiles": []string{"api_test.go"}, "Imports": []string{"example.com/fixture/core"},
		"XTestImports": []string{"example.com/fixture/api", "testing"},
		"Deps":         []string{"embed", "example.com/fixture/core"}},
	{"ImportPath": "example.com/fixture/tool", "Dir": "tool", "GoFiles": []string{"main.go"},
		"Imports": []string{"example.com/fixture/api"},
		"Deps":    []string{"embed", "example.com/fixture/api", "example.com/fixture/core"}},
	{"ImportPath": "example.com/fixture/client", "Dir": "client", "GoFiles": []string{"client.go"},
		"TestGoFiles": []string{"client_test.go"}, "Imports": []string{"example.com/fixture/service"},
		"TestImports": []string{"testing"}, "Deps": []string{"example.com/fixture/service", "strings"}},
	{"ImportPath": "example.com/fixture/core [example.com/fixture/core.test]", "ForTest": "example.com/fixture/core",
		"Dir": "core", "GoFiles": []string{"core.go", "core_test.go"}},
	{"ImportPath": "example.com/fixture/core.test", "Dir": "core",
		"Deps": []string{"embed", "example.com/fixture/core [example.com/fixture/core.test]",
			"example.com/fixture/core_test [example.com/fixture/core.test]",
			"example.com/fixture/mock [example.com/fixture/core.test]", "testing"}},
	{"ImportPath": "example.com/fixture/core_test [example.com/fixture/core.test]", "ForTest": "example.com/fixture/core",
		"Dir": "core", "GoFiles": []string{"core_external_test.go"}},
	{"ImportPath": "example.com/fixture/mock [example.com/fixture/core.test]", "ForTest": "example.com/fixture/core",
		"Dir": "mock", "GoFiles": []string{"mock.go"}},
	{"ImportPath": "example.com/fixture/service [example.com/fixture/service.test]",
		"ForTest": "example.com/fixture/service", "Dir": "service", "GoFiles": []string{"service.go", "service_test.go"}},
	{"ImportPath": "example.com/fixture/service.test", "Dir": "service", "Deps": []string{"embed",
		"example.com/fixture/core", "example.com/fixture/helper",
		"example.com/fixture/service [example.com/fixture/service.test]", "strings", "testing"}},
	{"ImportPath": "example.com/fixture/api_test [example.com/fixture/api.test]", "ForTest": "example.com/fixture/api",
		"Dir": "api", "GoFiles": []string{"api_test.go"}},
	{"ImportPath": "example.com/fixture/api.test", "Dir": "api", "Deps": []string{"embed", "example.com/fixture/api",
		"example.com/fixture/api_test [example.com/fixture/api.test]", "example.com/fixture/core", "testing"}},
	{"ImportPath": "example.com/fixture/client [example.com/fixture/client.test]",
		"ForTest": "example.com/fixture/client", "Dir": "client", "GoFiles": []string{"client.go", "client_test.go"}},
	{"ImportPath": "example.com/fixture/client.test", "Dir": "client", "Deps": []string{
		"example.com/fixture/client [example.com/fixture/client.test]", "example.com/fixture/service", "strings", "testing"}},
}

// scopeGo is a ToolRunner that starts nothing: go is found under /fake/bin, and each go list answers listing, each
// object's Dir joined to the directory go ran in, noting the arguments the step asked for (askedOfGo).
func scopeGo(t *testing.T, listing []map[string]any, asked *[][]string) steward.ToolRunner {
	return steward.ToolRunner{
		Find: func(name string) (string, error) { return "/fake/bin/" + name, nil },
		Run: func(cancel context.Context, command steward.ToolCommand) (steward.ToolExit, error) {
			arguments, untrimmed := askedOfGo(command.Arguments)
			if untrimmed != nil {
				return steward.ToolExit{Code: -1}, untrimmed
			}
			*asked = append(*asked, arguments)
			for _, listed := range listing {
				placed := map[string]any{}
				for field, value := range listed {
					placed[field] = value
				}
				placed["Dir"] = filepath.Join(command.Directory, filepath.FromSlash(listed["Dir"].(string)))
				written, failure := json.MarshalIndent(placed, "", "\t")
				if failure != nil {
					t.Errorf("writing the listing: %v", failure)
					return steward.ToolExit{Code: -1}, failure
				}
				if _, failure := command.StandardOutput.Write(append(written, '\n')); failure != nil {
					return steward.ToolExit{Code: -1}, failure
				}
			}
			return steward.ToolExit{}, nil
		},
	}
}

// runScopedStep runs check as the one step of a verify in root under variables, its go through tools and its scratch,
// where the change's tree is copied, in a temporary directory of the test's own, and reads the report it wrote,
// answering beside it all the run said on standard output, the report among it, then on standard error.
func runScopedStep(t *testing.T, root string, variables map[string]string, tools steward.ToolRunner, check func(*steward.Context) error) (checksRan, string) {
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
	start := time.Date(2026, time.December, 7, 12, 0, 0, 0, time.UTC)
	var standardOutput, standardError bytes.Buffer
	result.exit = steward.Run(project, []string{"verify", "--report", "Log"}, steward.Environment{
		StandardOutput:     &standardOutput,
		StandardError:      &standardError,
		Variables:          variables,
		WorkingDirectory:   root,
		Now:                func() time.Time { return start.Add(time.Duration(ticks.Add(1)) * time.Millisecond) },
		Tools:              tools,
		TemporaryDirectory: t.TempDir(),
	})
	read, failure := report.ReadLog(strings.NewReader(standardOutput.String()), report.ReadOptions{Exit: new(result.exit)})
	if failure != nil || read.Answer != report.AnswerRead {
		t.Fatalf("the report doesn't read: %v %v\n%s", failure, read.Refusal, standardError.String())
	}
	result.report = read
	return result, standardOutput.String() + standardError.String()
}

// anyFindings are the report's Findings of any rule, each its rule and message, since a selection reports nothing it
// found: a Finding is a problem a check reported.
func (result checksRan) anyFindings() []string {
	findings := []string{}
	for _, read := range result.report.Objects {
		if finding, isFinding := read.Object.(report.Finding); isFinding {
			findings = append(findings, finding.Rule+" "+finding.Message)
		}
	}
	return findings
}

// selected runs Importers or Readers over changed in a module holding scopeFixture's listing, or listing when one is
// given, answering the selection, and the report and standard error the step left.
func selected(t *testing.T, selecting func(*steward.Context, steward.ChangedPaths, Scope) (Selection, error),
	changed steward.ChangedPaths, scope Scope, listing []map[string]any) (Selection, error, checksRan, string) {
	t.Helper()
	root := t.TempDir()
	writeFixture(t, root, "go.mod", "module example.com/fixture\n\ngo 1.27\n")
	if listing == nil {
		listing = scopeFixture
	}
	asked := [][]string{}
	selection, answered := Selection{}, error(nil)
	ran, said := runScopedStep(t, root, map[string]string{}, scopeGo(t, listing, &asked), func(stepContext *steward.Context) error {
		selection, answered = selecting(stepContext, changed, scope)
		return answered
	})
	want := slices.Concat([]string{"list", "-e", "-json=" + strings.Join(scopeListedFields, ","), "-test"},
		tagsArguments(scope.Plan.Tags), []string{"./..."})
	for _, arguments := range asked {
		if len(arguments) < len(want) || !slices.Equal(arguments[:len(want)], want) {
			t.Errorf("go was asked %v, want a listing of every package with its tests, built with the scope's tags", arguments)
		}
	}
	return selection, answered, ran, said
}

// known is a change read whole, of paths.
func known(paths ...string) steward.ChangedPaths {
	return steward.ChangedPaths{Known: true, Paths: paths}
}

// fixturePackages are scopeFixture's packages named, each by its last name.
func fixturePackages(names ...string) []ModulePackages {
	packages := []string{}
	for _, name := range names {
		packages = append(packages, "example.com/fixture/"+name)
	}
	return []ModulePackages{{Module: RootModule, Packages: packages}}
}

// endScope is the scope the step's end carries in ran, empty for none.
func endScope(ran checksRan) string {
	for _, read := range ran.report.Objects {
		if ended, isEnd := read.Object.(report.StepEnded); isEnd && ended.Scope != nil {
			return *ended.Scope
		}
	}
	return ""
}

// expectSelection holds a selection to one scoped over the packages named, each by its last name.
func expectSelection(t *testing.T, what string, selection Selection, answered error, names ...string) {
	t.Helper()
	want := fixturePackages(names...)
	if answered != nil || !selection.Scoped || selection.Whole != "" || fmt.Sprint(selection.Packages) != fmt.Sprint(want) {
		t.Errorf("%s answered %+v, %v, want the packages %v", what, selection, answered, want)
	}
}

// TestImportersAndReadersFollowTheGraph selects, for a change to core, its importers and its readers, each through two
// packages: helper, imported only by service's tests, is an importer and no reader, since it has no tests, as is mock;
// tool, which imports api, which imports core, is an importer and no reader; service, whose tests import helper, is
// both, and client, which imports service, is neither, since service's tests change nothing service hands it. A change
// to mock reaches core, whose test binary builds mock again for its tests.
func TestImportersAndReadersFollowTheGraph(t *testing.T) {
	t.Parallel()
	importers, answered, ran, said := selected(t, Importers, known("core/core.go"), Scope{}, nil)
	expectSelection(t, "Importers", importers, answered, "api", "core", "helper", "mock", "service", "tool")
	if got := ran.anyFindings(); len(got) > 0 {
		t.Errorf("Importers wrote the Findings %q, want none, since a scope is no problem found", got)
	}
	if !strings.Contains(said, "judging 6 of 7 packages, the packages it changes and every package that imports one:\n"+
		"  example.com/fixture/api\n  example.com/fixture/core\n  example.com/fixture/helper\n  example.com/fixture/mock\n"+
		"  example.com/fixture/service\n  example.com/fixture/tool\n") {
		t.Errorf("Importers said %q, want it to name the packages it judges", said)
	}
	if got := endScope(ran); got != "6 of 7 packages: the 1 changed and their importers" {
		t.Errorf("Importers' step ended with the scope %q, want how many of how many packages it judged, and why", got)
	}
	readers, answered, ran, said := selected(t, Readers, known("core/core.go"), Scope{}, nil)
	expectSelection(t, "Readers", readers, answered, "api", "core", "service")
	if got := ran.anyFindings(); len(got) > 0 {
		t.Errorf("Readers wrote the Findings %q, want none, since a scope is no problem found", got)
	}
	if !strings.Contains(said, "judging 3 of 7 packages, the packages it changes and every package whose tests read one:\n") {
		t.Errorf("Readers said %q, want it to name the packages it judges", said)
	}
	if got := endScope(ran); got != "3 of 7 packages: the 1 changed and their readers" {
		t.Errorf("Readers' step ended with the scope %q, want how many of how many packages it judged, and why", got)
	}
	if got := readers.ImportPaths(); strings.Join(got, " ") != "example.com/fixture/api example.com/fixture/core example.com/fixture/service" {
		t.Errorf("ImportPaths answered %v", got)
	}
	readers, answered, _, _ = selected(t, Readers, known("mock/mock.go"), Scope{}, nil)
	expectSelection(t, "Readers of mock", readers, answered, "core", "mock")
	importers, answered, _, _ = selected(t, Importers, known("mock/mock.go"), Scope{}, nil)
	expectSelection(t, "Importers of mock", importers, answered, "core", "mock")
	// A change to core and service reaches every package, so the step judged the whole and its end says no scope.
	importers, answered, ran, _ = selected(t, Importers, known("core/core.go", "service/service.go"), Scope{}, nil)
	expectSelection(t, "Importers of core and service", importers, answered, "api", "client", "core", "helper", "mock", "service", "tool")
	if got := endScope(ran); got != "" {
		t.Errorf("a selection of every package ended with the scope %q, want none, since it judged the whole", got)
	}
}

// TestAChangedFileReachesItsPackage reaches core from each of its files beyond what it compiles: a Go file and an
// assembly file a build constraint leaves out here, a file it embeds, one its tests embed, its test file, and a Go
// file deleted from its directory, which no list names; reaches api from a path the scope names as api's read; and
// reaches core from its test file under a scope built with the Integration tier's tag, whose listing is handed it.
func TestAChangedFileReachesItsPackage(t *testing.T) {
	t.Parallel()
	for _, changedPath := range []string{"core/core_windows.go", "core/core_windows.s", "core/schema.json", "core/testdata/golden.txt",
		"core/core_test.go", "core/removed.go"} {
		selection, answered, _, _ := selected(t, Readers, known(changedPath), Scope{}, nil)
		expectSelection(t, changedPath, selection, answered, "api", "core", "service")
	}
	reads := []PackageReads{{Pattern: "fixtures/", Packages: []string{"example.com/fixture/api"}}}
	selection, answered, _, _ := selected(t, Importers, known("fixtures/answer.json"), Scope{Reads: reads}, nil)
	expectSelection(t, "a named read", selection, answered, "api", "tool")
	// A scope built with the Integration tier's tag lists with it, so the tier's test files are listed as its package's.
	tagged := Scope{Plan: ModulesPlan{Tags: []string{IntegrationTag}}}
	selection, answered, _, _ = selected(t, Readers, known("core/core_test.go"), tagged, nil)
	expectSelection(t, "a scope with tags", selection, answered, "api", "core", "service")
}

// TestASelectionIsWholeWhenItCantBeSure judges the whole tree, saying why, for a change read whole, a change of no
// path, a path no package names, a test file outside any package's directory, and a listing go reports an error in,
// and writes no Finding for any.
func TestASelectionIsWholeWhenItCantBeSure(t *testing.T) {
	t.Parallel()
	broken := slices.Clone(scopeFixture)
	helper := slices.IndexFunc(broken, func(listed map[string]any) bool { return listed["ImportPath"] == "example.com/fixture/helper" })
	broken[helper] = map[string]any{"ImportPath": "example.com/fixture/helper", "Dir": "helper", "GoFiles": []string{"helper.go"},
		"Error": map[string]any{"Err": "helper.go:3:1: expected declaration"}}
	for _, test := range []struct {
		name    string
		changed steward.ChangedPaths
		listing []map[string]any
		saying  string
	}{
		{"Unread", steward.ChangedPaths{Whole: "an Integrate run judges the whole tree"}, nil, "an Integrate run judges the whole tree"},
		{"NoPath", known(), nil, "the change touches no path"},
		{"Unmapped", known("core/core.go", "README.md"), nil, "the change touches README.md, which no package's files name"},
		{"GoFileOutsideAPackage", known("scripts/generate.go"), nil, "the change touches scripts/generate.go"},
		{"Unloaded", known("core/core.go"), broken, "go list reports an error in example.com/fixture/helper"},
	} {
		for _, selecting := range []func(*steward.Context, steward.ChangedPaths, Scope) (Selection, error){Importers, Readers} {
			selection, answered, ran, said := selected(t, selecting, test.changed, Scope{}, test.listing)
			if answered != nil || selection.Scoped || len(selection.Packages) > 0 || !strings.Contains(selection.Whole, test.saying) {
				t.Errorf("%s answered %+v, %v, want the whole tree, saying %q", test.name, selection, answered, test.saying)
			}
			if !strings.Contains(said, "judging every package: "+test.saying) {
				t.Errorf("%s said %q, want why it judges every package", test.name, said)
			}
			if got := ran.anyFindings(); len(got) > 0 {
				t.Errorf("%s wrote the Findings %q, want none for the whole tree", test.name, got)
			}
			if got := endScope(ran); got != "" {
				t.Errorf("%s ended with the scope %q, want none for the whole tree", test.name, got)
			}
		}
	}
	if (Selection{}).Scoped {
		t.Error("a Selection no one made is Scoped, and would let a step judge less than the tree")
	}
}

// TestASelectionRefusesAReadNamingNoListedPackage refuses a scope naming a path as read by a package go list doesn't
// list, and fails one naming no package or a pattern that names no path, so a misspelt read never goes unjudged.
func TestASelectionRefusesAReadNamingNoListedPackage(t *testing.T) {
	t.Parallel()
	for _, reads := range [][]PackageReads{
		{{Pattern: "fixtures/", Packages: []string{"example.com/fixture/apu"}}},
		{{Pattern: "fixtures/"}},
		{{Pattern: "../fixtures/", Packages: []string{"example.com/fixture/api"}}},
	} {
		selection, answered, ran, _ := selected(t, Importers, known("fixtures/answer.json"), Scope{Reads: reads}, nil)
		if answered == nil || selection.Scoped || ran.exit == 0 {
			t.Errorf("the reads %+v answered %+v, %v, exiting %d, want the step stopped", reads, selection, answered, ran.exit)
		}
	}
}

// changeHistory writes a checkout at root holding go.mod, whose history holds a base and a change made on it, the
// change's first parent the base, the change changing each of changed.
func changeHistory(t *testing.T, root string, changed ...string) (base string, change string) {
	t.Helper()
	gitDirectory := filepath.Join(root, ".git")
	writeObject := func(kind string, content string) string {
		whole := fmt.Sprintf("%s %d\x00%s", kind, len(content), content)
		sum := sha1.Sum([]byte(whole))
		name := hex.EncodeToString(sum[:])
		var deflated bytes.Buffer
		writer := zlib.NewWriter(&deflated)
		if _, failure := writer.Write([]byte(whole)); failure != nil {
			t.Fatal(failure)
		}
		if failure := writer.Close(); failure != nil {
			t.Fatal(failure)
		}
		writeFixture(t, gitDirectory, path.Join("objects", name[:2], name[2:]), deflated.String())
		return name
	}
	// writeTree writes the tree of files under prefix, empty for the root or ending in a slash, sorted as git sorts a
	// tree, a directory's name as though it ended in a slash.
	var writeTree func(files map[string]string, prefix string) string
	writeTree = func(files map[string]string, prefix string) string {
		entries := map[string]string{}
		for name, content := range files {
			rest, under := strings.CutPrefix(name, prefix)
			if !under {
				continue
			}
			if directory, _, nested := strings.Cut(rest, "/"); nested {
				entries[directory+"/"] = "40000 " + directory + "\x00" + writeTree(files, prefix+directory+"/")
				continue
			}
			entries[rest] = "100644 " + rest + "\x00" + writeObject("blob", content)
		}
		var text strings.Builder
		for _, key := range slices.Sorted(func(yield func(string) bool) {
			for key := range entries {
				if !yield(key) {
					return
				}
			}
		}) {
			mode, object := entries[key][:len(entries[key])-40], entries[key][len(entries[key])-40:]
			binary, failure := hex.DecodeString(object)
			if failure != nil {
				t.Fatal(failure)
			}
			text.WriteString(mode)
			text.Write(binary)
		}
		return writeObject("tree", text.String())
	}
	commit := func(files map[string]string, message string, parents ...string) string {
		text := "tree " + writeTree(files, "") + "\n"
		for _, parent := range parents {
			text += "parent " + parent + "\n"
		}
		return writeObject("commit", text+"author A <a@example.com> 0 +0000\ncommitter A <a@example.com> 0 +0000\n\n"+message+"\n")
	}
	files := map[string]string{"go.mod": "module example.com/fixture\n\ngo 1.27\n", "core/core.go": "package core\n"}
	writeFixture(t, root, "go.mod", files["go.mod"])
	base = commit(files, "base")
	changedFiles := map[string]string{}
	for name, content := range files {
		changedFiles[name] = content
	}
	for _, name := range changed {
		changedFiles[name] += "// changed\n"
	}
	return base, commit(changedFiles, "change", base)
}

// TestASelectionOfAReadChangeSaysItsScope ends a Preview's step that read the change through Changed and selected part
// of the tree with that part as its scope, and one whose selection went whole, for a path no package names, with none:
// the selection said it judged the whole, so the steward doesn't write that it may have judged less.
func TestASelectionOfAReadChangeSaysItsScope(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		changed string
		scope   string
	}{
		{"core/core.go", "3 of 7 packages: the 1 changed and their readers"},
		{"README.md", ""},
	} {
		root := t.TempDir()
		base, change := changeHistory(t, root, test.changed)
		asked := [][]string{}
		ran, said := runScopedStep(t, root, map[string]string{"STEWARD_RUN_REASON": "Preview", "STEWARD_BASE_COMMIT": base, "STEWARD_CHANGE_COMMIT": change},
			scopeGo(t, scopeFixture, &asked), func(stepContext *steward.Context) error {
				_, failure := Readers(stepContext, Changed(stepContext), Scope{})
				return failure
			})
		if ran.exit != 0 || endScope(ran) != test.scope {
			t.Errorf("a change to %s exited %d and ended with the scope %q, want %q:\n%s", test.changed, ran.exit,
				endScope(ran), test.scope, said)
		}
	}
}

// TestChangedIsWholeWhereItCantBeSure reads a Preview's change to a Go file as its path, and answers whole, saying why,
// for a change to go.mod, go.sum, go.work or go.work.sum at any depth, and on Integrate, Warm, ReleaseCandidate and
// Integrated, whose change is never read.
func TestChangedIsWholeWhereItCantBeSure(t *testing.T) {
	t.Parallel()
	readChanged := func(t *testing.T, root string, variables map[string]string) steward.ChangedPaths {
		t.Helper()
		read := steward.ChangedPaths{}
		ran, said := runScopedStep(t, root, variables, steward.ToolRunner{}, func(stepContext *steward.Context) error {
			read = Changed(stepContext)
			return nil
		})
		if ran.exit != 0 {
			t.Fatalf("the run exited %d:\n%s", ran.exit, said)
		}
		return read
	}
	root := t.TempDir()
	base, change := changeHistory(t, root, "core/core.go")
	preview := map[string]string{"STEWARD_RUN_REASON": "Preview", "STEWARD_BASE_COMMIT": base, "STEWARD_CHANGE_COMMIT": change}
	if read := readChanged(t, root, preview); !read.Known || strings.Join(read.Paths, " ") != "core/core.go" {
		t.Errorf("a Preview's change to core/core.go read %+v", read)
	}
	for _, changedFile := range []string{"go.mod", "go.sum", "tools/go.work", "go.work.sum"} {
		root := t.TempDir()
		base, change := changeHistory(t, root, "core/core.go", changedFile)
		read := readChanged(t, root, map[string]string{"STEWARD_RUN_REASON": "Preview", "STEWARD_BASE_COMMIT": base, "STEWARD_CHANGE_COMMIT": change})
		if read.Known || len(read.Paths) > 0 || !strings.Contains(read.Whole, "the change touches "+changedFile) {
			t.Errorf("a change to %s read %+v, want the whole tree, naming it", changedFile, read)
		}
	}
	for _, runReason := range []string{"Integrate", "Warm", "ReleaseCandidate", "Integrated"} {
		variables := map[string]string{"STEWARD_RUN_REASON": runReason, "STEWARD_BASE_COMMIT": base, "STEWARD_CHANGE_COMMIT": change}
		if runReason == "ReleaseCandidate" {
			delete(variables, "STEWARD_CHANGE_COMMIT")
		}
		if read := readChanged(t, root, variables); read.Known || !strings.Contains(read.Whole, "a run whose reason is "+runReason+" judges the whole tree") {
			t.Errorf("a run whose reason is %s read %+v, want the whole tree, naming the run reason", runReason, read)
		}
	}
}
