package steward

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/system-inc/steward-go/report"
)

// layGoFiles writes each file under root, by its path with forward slashes, making the directories it needs.
func layGoFiles(t *testing.T, root string, files map[string]string) {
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

// twoPins is a .gitmodules naming two submodules, one under a directory, as git writes one.
const twoPins = "[submodule \"structure\"]\n\tpath = libraries/structure\n\turl = https://example.com/structure.git\n[submodule \"vendor\"]\n\tpath = vendor\n\turl = https://example.com/vendor.git\n"

// layGoProject lays a checkout whose HEAD is a commit whose tree pins libraries/structure at exampleBaseA and vendor
// at exampleBaseB, with files written at its root, and answers its root.
func layGoProject(t *testing.T, files map[string]string) string {
	t.Helper()
	root := pinnedCheckout(t, func(gitDirectory string) []gitTreeEntry {
		return withGitmodules(t, gitDirectory, twoPins,
			directoryOf(t, gitDirectory, "libraries", gitTreeEntry{mode: gitlinkMode, name: "structure", object: exampleBaseA}),
			gitTreeEntry{mode: gitlinkMode, name: "vendor", object: exampleBaseB},
		)
	})
	layGoFiles(t, root, files)
	return root
}

// sourceOf is the lay source of the checkout at root, its commit and git directory read as explain reads them.
func sourceOf(root string) LaySource {
	gitDirectory, _ := gitDirectoryOf(root)
	return LaySource{Root: root, Commit: readHead(root), GitDirectory: gitDirectory}
}

// goModules are Go lay modules, each given as `name version`.
func goModules(namedVersions ...string) []report.LayModule {
	modules := []report.LayModule{}
	for _, namedVersion := range namedVersions {
		name, version, _ := strings.Cut(namedVersion, " ")
		modules = append(modules, report.LayModule{System: report.ModuleSystemGo, Name: name, Version: version})
	}
	return modules
}

// expectLay derives the lay of the project at root and holds it to the paths and modules wanted.
func expectLay(t *testing.T, root string, paths []string, modules []report.LayModule) {
	t.Helper()
	lay, failure := GoLay(sourceOf(root))
	if failure != nil {
		t.Fatalf("deriving refused: %v", failure)
	}
	if !reflect.DeepEqual(lay.Paths, paths) {
		t.Errorf("the lay's paths are\n  %v\nwant\n  %v", lay.Paths, paths)
	}
	if !reflect.DeepEqual(lay.Modules, modules) {
		t.Errorf("the lay's modules are\n  %v\nwant\n  %v", lay.Modules, modules)
	}
}

// expectLayRefused derives the lay of the project at root and holds it to a refusal saying words, never the
// machine's path to the root.
func expectLayRefused(t *testing.T, root string, words string) {
	t.Helper()
	lay, failure := GoLay(sourceOf(root))
	if failure == nil {
		t.Fatalf("deriving didn't refuse, and answered %+v", lay)
	}
	if !strings.Contains(failure.Error(), words) {
		t.Errorf("deriving refused saying %q, want %q", failure, words)
	}
	if strings.Contains(failure.Error(), root) {
		t.Errorf("the refusal names the machine's path: %q", failure)
	}
}

// singleGoMod is a module that requires two others, one of which pins a third whose go.mod alone go.sum names.
const singleGoMod = "module example.com/project\n\ngo 1.27\n\ntoolchain go1.27.4\n\nrequire (\n\texample.com/alpha v1.2.0\n\texample.com/beta v0.3.1 // indirect\n)\n"

const singleGoSum = "example.com/alpha v1.2.0 h1:one=\nexample.com/alpha v1.2.0/go.mod h1:two=\n\nexample.com/beta v0.3.1 h1:three=\r\nexample.com/beta v0.3.1/go.mod h1:four=\nexample.com/gamma v0.0.0-20251201000000-abcdefabcdef/go.mod h1:five=\n"

// TestGoLayOfOneModule lays every module version go.sum names once, whether by its zip line or its go.mod line alone,
// sorted, beside the submodules each at the commit the judged commit pins it at; the go and toolchain directives lay
// nothing.
func TestGoLayOfOneModule(t *testing.T) {
	t.Parallel()
	root := layGoProject(t, map[string]string{"go.mod": singleGoMod, "go.sum": singleGoSum, ".gitmodules": twoPins})
	expectLay(t, root, []string{".gitmodules", "go.mod", "go.sum"}, append([]report.LayModule{
		{System: report.ModuleSystemGit, Name: "libraries/structure", Version: exampleBaseA},
		{System: report.ModuleSystemGit, Name: "vendor", Version: exampleBaseB},
	}, goModules("example.com/alpha v1.2.0", "example.com/beta v0.3.1", "example.com/gamma v0.0.0-20251201000000-abcdefabcdef")...))
}

// TestGoLayNamesOnlyTheFilesItRead lays nothing for a root with no go.mod, and a module with no go.sum lays no
// module.
func TestGoLayNamesOnlyTheFilesItRead(t *testing.T) {
	t.Parallel()
	expectLay(t, t.TempDir(), []string{}, []report.LayModule{})
	expectLay(t, layGoFilesAt(t, map[string]string{"go.mod": "module example.com/project\n"}), []string{"go.mod"}, []report.LayModule{})
}

// layGoFilesAt lays files at a fresh root with no checkout, and answers it.
func layGoFilesAt(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	layGoFiles(t, root, files)
	return root
}

// TestGoLayOfAWorkspace reads the go.work, its go.work.sum, and each module it uses, and lays no module the
// workspace builds from its directory, though another's go.sum names it.
func TestGoLayOfAWorkspace(t *testing.T) {
	t.Parallel()
	root := layGoFilesAt(t, map[string]string{
		"go.work":               "go 1.27\n\nuse (\n\t.\n\t\"./tools/generate\" // the generators\n)\n",
		"go.work.sum":           "example.com/delta v1.0.0/go.mod h1:six=\n",
		"go.mod":                singleGoMod,
		"go.sum":                singleGoSum,
		"tools/generate/go.mod": "module example.com/project/tools/generate\n\nrequire example.com/project v1.0.0\n\n// The project at the root, read from this go.mod's directory.\nreplace example.com/project => ../..\n",
		"tools/generate/go.sum": "example.com/project v1.0.0 h1:seven=\nexample.com/project v1.0.0/go.mod h1:eight=\nexample.com/alpha v1.2.0/go.mod h1:two=\n",
		// A module beside the workspace it doesn't use is no part of it.
		"unused/go.mod": "module example.com/unused\n",
		"unused/go.sum": "example.com/epsilon v1.0.0 h1:nine=\n",
	})
	expectLay(t, root,
		[]string{"go.mod", "go.sum", "go.work", "go.work.sum", "tools/generate/go.mod", "tools/generate/go.sum"},
		goModules("example.com/alpha v1.2.0", "example.com/beta v0.3.1", "example.com/delta v1.0.0", "example.com/gamma v0.0.0-20251201000000-abcdefabcdef"))
}

// TestGoLayOfAWorkspaceWithoutTheRoot leaves out the root's go.mod and go.sum when the go.work doesn't use the root,
// since the go command at the root builds the workspace and never reads them.
func TestGoLayOfAWorkspaceWithoutTheRoot(t *testing.T) {
	t.Parallel()
	root := layGoFilesAt(t, map[string]string{
		"go.work":      "use ./tools\n",
		"go.mod":       singleGoMod,
		"go.sum":       singleGoSum,
		"tools/go.mod": "module example.com/project/tools\n",
		"tools/go.sum": "example.com/delta v1.0.0 h1:six=\n",
	})
	expectLay(t, root, []string{"go.work", "tools/go.mod", "tools/go.sum"}, goModules("example.com/delta v1.0.0"))
}

// TestGoLayOfReplacedModules lays no module a directory replaces, nor one another module's version replaces, and lays
// that version as go.sum names it, whether the go.mod or the go.work replaces it, one version or every one.
func TestGoLayOfReplacedModules(t *testing.T) {
	t.Parallel()
	goMod := "module example.com/project\n\nreplace example.com/old v1.0.0 => example.com/new v1.2.0\n\nreplace example.com/local => ./local\n\nreplace (\n\texample.com/every => example.com/every v2.0.0\n\t\"example.com/kept\" v1.0.0 => example.com/kept v1.1.0\n)\n"
	goSum := strings.Join([]string{
		"example.com/old v1.0.0/go.mod h1:a=",
		"example.com/old v1.1.0/go.mod h1:b=",
		"example.com/new v1.2.0 h1:c=",
		"example.com/new v1.2.0/go.mod h1:d=",
		"example.com/local v0.1.0/go.mod h1:e=",
		"example.com/every v1.0.0/go.mod h1:f=",
		"example.com/every v2.0.0 h1:g=",
		"example.com/kept v1.0.0/go.mod h1:h=",
		"example.com/kept v1.1.0 h1:i=",
		"example.com/held v1.0.0 h1:j=",
	}, "\n")
	expectLay(t, layGoFilesAt(t, map[string]string{"go.mod": goMod, "go.sum": goSum}), []string{"go.mod", "go.sum"},
		goModules("example.com/every v2.0.0", "example.com/held v1.0.0", "example.com/kept v1.1.0", "example.com/new v1.2.0", "example.com/old v1.1.0"))
	workspace := layGoFilesAt(t, map[string]string{
		"go.work": "use .\nreplace example.com/held => ./held\n",
		"go.mod":  "module example.com/project\n",
		"go.sum":  "example.com/held v1.0.0 h1:j=\nexample.com/other v1.0.0 h1:k=\n",
	})
	expectLay(t, workspace, []string{"go.mod", "go.sum", "go.work"}, goModules("example.com/other v1.0.0"))
}

// TestGoLayReadsThePinsFromTheCommit lays each submodule at the commit the judged commit's tree pins, never at what
// its checkout holds, and refuses a submodule its tree pins nothing at, and submodules when the commit can't be read.
func TestGoLayReadsThePinsFromTheCommit(t *testing.T) {
	t.Parallel()
	// The submodule's own checkout is at another commit, which the lay never reads.
	root := layGoProject(t, map[string]string{".gitmodules": twoPins, "vendor/.git": "gitdir: ../.git/modules/vendor\n"})
	layGoFiles(t, root, map[string]string{".git/modules/vendor/HEAD": strings.Repeat("d4", 20) + "\n"})
	expectLay(t, root, []string{".gitmodules"}, []report.LayModule{
		{System: report.ModuleSystemGit, Name: "libraries/structure", Version: exampleBaseA},
		{System: report.ModuleSystemGit, Name: "vendor", Version: exampleBaseB},
	})

	missing := layGoProject(t, map[string]string{".gitmodules": twoPins + "[submodule \"missing\"]\n\tpath = libraries/missing\n"})
	expectLayRefused(t, missing, ".gitmodules names the submodule libraries/missing, and the commit "+*readHead(missing)+" pins none there")
	file := layGoProject(t, map[string]string{".gitmodules": twoPins + "[submodule \"readme\"]\n\tpath = README.md\n"})
	expectLayRefused(t, file, ".gitmodules names the submodule README.md, and the commit "+*readHead(file)+" pins none there")

	unread := layGoProject(t, map[string]string{".gitmodules": twoPins})
	lay, failure := GoLay(LaySource{Root: unread, Commit: nil, GitDirectory: filepath.Join(unread, ".git")})
	if failure == nil || !strings.Contains(failure.Error(), "the judged commit can't be read") {
		t.Errorf("deriving with no commit answered %+v, %v", lay, failure)
	}
}

// TestGoLayRefusesWhatItCantDeriveWhole refuses, naming the file and never the machine's path, a file it can't read,
// one that doesn't parse, a lay past its bounds, and a path outside the grammar a runner lays a path by.
func TestGoLayRefusesWhatItCantDeriveWhole(t *testing.T) {
	t.Parallel()
	pastBound := strings.Builder{}
	for index := range report.LayModulesBound + 1 {
		fmt.Fprintf(&pastBound, "example.com/module%d v1.0.0 h1:x=\n", index)
	}
	module := "module example.com/project\n"
	cases := []struct {
		name  string
		files map[string]string
		says  string
	}{
		{"UnreadableSum", map[string]string{"go.mod": module, "go.sum/inside": ""}, "go.sum can't be read: is a directory"},
		{"SumLineOfTwoFields", map[string]string{"go.mod": module, "go.sum": "example.com/alpha v1.2.0 h1:one=\nexample.com/beta v0.3.1\n"}, "go.sum line 2 holds 2 fields"},
		{"SumLineOfNoVersion", map[string]string{"go.mod": module, "go.sum": "example.com/alpha /go.mod h1:one=\n"}, "go.sum line 1 names a module whose version is empty"},
		{"SumNamePastBound", map[string]string{"go.mod": module, "go.sum": "example.com/" + strings.Repeat("a", report.TextBound) + " v1.0.0 h1:one=\n"}, "go.sum line 1 names a module whose name is empty, holds a control character, or is past 400 characters"},
		{"ModulesPastBound", map[string]string{"go.mod": module, "go.sum": pastBound.String()}, "the lay holds 8193 modules, past the 8192 it may"},
		{"ModNamesNoModule", map[string]string{"go.mod": "go 1.27\n"}, "go.mod names no module"},
		{"ModBlockLeftOpen", map[string]string{"go.mod": module + "require (\n\texample.com/alpha v1.2.0\n"}, "go.mod line 2 opens a require block that is never closed"},
		{"ModQuoteLeftOpen", map[string]string{"go.mod": "module \"example.com/project\n"}, "go.mod line 1: a quoted word isn't closed on its line"},
		{"ModReplaceWithNoArrow", map[string]string{"go.mod": module + "replace example.com/alpha example.com/beta\n"}, "go.mod line 2 is a replace directive that isn't"},
		{"WorkUsesAboveTheRoot", map[string]string{"go.work": "use ../outside\n"}, "go.work line 1 uses the module \"../outside\", outside the project's root"},
		{"WorkUsesARootedPath", map[string]string{"go.work": "use /elsewhere\n"}, "go.work line 1 uses the module \"/elsewhere\""},
		{"WorkUsesADirectoryTwice", map[string]string{"go.work": "use ./tools\nuse tools\n", "tools/go.mod": module}, "go.work line 2 uses \"tools\", a directory line 1 already uses"},
		{"WorkUsesNoModule", map[string]string{"go.work": "use ./tools\n"}, "go.work uses the module tools, which holds no go.mod"},
		{"WorkModNamesNoModule", map[string]string{"go.work": "use ./tools\n", "tools/go.mod": "go 1.27\n"}, "tools/go.mod names no module"},
		{"ReplaceDirectoryAboveTheRoot", map[string]string{"go.mod": module + "replace example.com/a => ../../elsewhere\n"}, "go.mod line 2 replaces example.com/a with the directory \"../../elsewhere\", outside the project's root"},
		{"ReplaceDirectoryAboveTheRootFromAModule", map[string]string{"go.work": "use ./tools\n", "tools/go.mod": module + "replace example.com/a => ../../elsewhere\n"}, "tools/go.mod line 2 replaces example.com/a with the directory \"../../elsewhere\", outside the project's root"},
		{"ReplaceRootedDirectory", map[string]string{"go.mod": module + "replace example.com/a => /elsewhere\n"}, "go.mod line 2 replaces example.com/a with the directory \"/elsewhere\", outside the project's root"},
		{"ReplaceModuleWithNoVersion", map[string]string{"go.mod": module + "replace example.com/a => example.com/b\n"}, "go.mod line 2 replaces example.com/a with \"example.com/b\", which has no version and isn't a directory"},
		{"ReplaceDirectoryAtAVersion", map[string]string{"go.mod": module + "replace example.com/a => ./local v1.0.0\n"}, "go.mod line 2 replaces example.com/a with the directory \"./local\" at a version"},
		{"ModUnknownVerb", map[string]string{"go.mod": module + "replce example.com/a => ./local\n"}, "go.mod line 2 holds the directive \"replce\", which the go command doesn't know"},
		{"ModUnknownBlock", map[string]string{"go.mod": module + "go (\n\t1.27\n)\n"}, "go.mod line 2 opens a go block, and the go command reads none"},
		{"WorkUnknownVerb", map[string]string{"go.work": "use .\nrequire example.com/a v1.0.0\n", "go.mod": module}, "go.work line 2 holds the directive \"require\", which the go command doesn't know"},
		{"ModSpaceOtherThanASCII", map[string]string{"go.mod": "module\u00a0example.com/project\n"}, "go.mod line 1: it holds the character"},
		{"SumGoModTwice", map[string]string{"go.mod": module, "go.sum": "example.com/alpha v1.2.0/go.mod/go.mod h1:one=\n"}, "go.sum line 1 names the version \"v1.2.0/go.mod/go.mod\", which isn't a module version"},
		{"SumVersionWithNoV", map[string]string{"go.mod": module, "go.sum": "example.com/alpha 1.2.0 h1:one=\n"}, "go.sum line 1 names the version \"1.2.0\", which isn't a module version"},
		{"SubmoduleAboveTheRoot", map[string]string{".gitmodules": "[submodule \"up\"]\n\tpath = ../outside\n"}, ".gitmodules names the submodule \"../outside\", a path outside the grammar"},
		{"GitmodulesThatDoesntRead", map[string]string{".gitmodules": "[submodule \"up\"]\n\tpath = \"vendor\n"}, ".gitmodules doesn't read as git reads it"},
	}
	for _, refused := range cases {
		t.Run(refused.name, func(t *testing.T) {
			t.Parallel()
			expectLayRefused(t, layGoProject(t, refused.files), refused.says)
		})
	}
}

// TestFinishedLayHoldsItsBounds sorts a lay's paths and modules with none repeated, and refuses one past its bound
// of paths.
func TestFinishedLayHoldsItsBounds(t *testing.T) {
	t.Parallel()
	lay, failure := finishedLay([]string{"go.sum", "go.mod", "go.sum"}, goModules("example.com/b v1.0.0", "example.com/a v2.0.0", "example.com/a v1.0.0", "example.com/b v1.0.0"))
	if failure != nil || !reflect.DeepEqual(lay.Paths, []string{"go.mod", "go.sum"}) ||
		!reflect.DeepEqual(lay.Modules, goModules("example.com/a v1.0.0", "example.com/a v2.0.0", "example.com/b v1.0.0")) {
		t.Errorf("finished %+v, %v", lay, failure)
	}
	paths := []string{}
	for index := range report.LayPathsBound + 1 {
		paths = append(paths, fmt.Sprintf("module%d/go.mod", index))
	}
	if _, failure := finishedLay(paths, nil); failure == nil || !strings.Contains(failure.Error(), "the lay names 513 paths, past the 512 it may") {
		t.Errorf("finishing a lay past its paths answered %v", failure)
	}
}

// explainRun is what one explain run left: its exit, its report, and what it said.
type explainRun struct {
	exit   int
	read   report.Result
	stdout string
	stderr string
}

// runExplain runs explain, with the arguments given after it, of a project whose lay is derived by lay, in the
// checkout at root with the variables given, and reads its report.
func runExplain(t *testing.T, root string, variables map[string]string, lay func(LaySource) (*report.Lay, error), arguments ...string) explainRun {
	t.Helper()
	project := Project{Name: "example", Lay: lay, Verify: &Command{Steps: []Step{{Name: "Tests", Phase: report.PhaseTest, Run: func(*Context) error { return nil }}}}}
	var standardOutput, standardError bytes.Buffer
	var ticks atomic.Int64
	start := time.Date(2026, time.December, 5, 12, 0, 0, 0, time.UTC)
	exit := Run(project, append([]string{"explain", "--report", "Log"}, arguments...), Environment{
		StandardOutput:   &standardOutput,
		StandardError:    &standardError,
		Variables:        variables,
		WorkingDirectory: root,
		Now:              func() time.Time { return start.Add(time.Duration(ticks.Add(1)) * time.Millisecond) },
	})
	read, failure := report.ReadLog(strings.NewReader(standardOutput.String()), report.ReadOptions{Exit: &exit})
	if failure != nil || read.Answer != report.AnswerRead {
		t.Fatalf("the report doesn't read: %v %v\n%s", failure, read.Refusal, standardOutput.String())
	}
	return explainRun{exit: exit, read: read, stdout: standardOutput.String(), stderr: standardError.String()}
}

// declaredLay is the lay an explain run's Declaration holds, nil when it holds none.
func declaredLay(t *testing.T, ran explainRun) *report.Lay {
	t.Helper()
	if len(ran.read.Objects) < 2 {
		t.Fatalf("the report holds %d objects", len(ran.read.Objects))
	}
	declaration, isDeclaration := ran.read.Objects[1].Object.(report.Declaration)
	if !isDeclaration {
		t.Fatalf("the report's second object is a %s", ran.read.Objects[1].Object.Type())
	}
	return declaration.Lay
}

// TestExplainWritesTheLay derives the lay as explain runs, from the checkout's root and its HEAD, writes it in the
// Declaration, and says it in words.
func TestExplainWritesTheLay(t *testing.T) {
	t.Parallel()
	root := layGoProject(t, map[string]string{"go.mod": singleGoMod, "go.sum": singleGoSum, ".gitmodules": twoPins})
	ran := runExplain(t, root, nil, GoLay)
	if ran.exit != 0 {
		t.Fatalf("explain exited %d:\n%s", ran.exit, ran.stderr)
	}
	want, _ := GoLay(sourceOf(root))
	if lay := declaredLay(t, ran); !reflect.DeepEqual(lay, want) {
		t.Errorf("the Declaration's lay is %+v, want %+v", lay, want)
	}
	if !strings.Contains(ran.stdout, "\nIts lay: 2 Git, 3 Go modules, derived from .gitmodules, go.mod, go.sum.\n") {
		t.Errorf("explain doesn't say the lay:\n%s", ran.stdout)
	}
}

// TestExplainRefusesALayItCantDerive refuses explain, naming why, for a lay that can't be derived or that the
// Declaration can't hold, and its Declaration holds no lay rather than a guess or a cut one. A run refused for its
// arguments derives nothing.
func TestExplainRefusesALayItCantDerive(t *testing.T) {
	t.Parallel()
	unsorted := func(LaySource) (*report.Lay, error) {
		return &report.Lay{Paths: []string{"go.sum", "go.mod"}, Modules: []report.LayModule{}}, nil
	}
	cases := []struct {
		name string
		lay  func(LaySource) (*report.Lay, error)
		says string
	}{
		{"Underived", GoLay, "steward explain: refused: the lay can't be derived: go.sum line 1 holds 2 fields"},
		{"Unheld", unsorted, "steward explain: refused: the declaration can't hold the lay: report refused: ValueNotInSet"},
	}
	for _, refused := range cases {
		t.Run(refused.name, func(t *testing.T) {
			t.Parallel()
			root := layGoProject(t, map[string]string{"go.mod": "module example.com/project\n", "go.sum": "example.com/alpha v1.2.0\n"})
			ran := runExplain(t, root, nil, refused.lay)
			if ran.exit != 2 || !strings.Contains(ran.stderr, refused.says) {
				t.Errorf("explain exited %d saying\n%s\nwant 2 saying %q", ran.exit, ran.stderr, refused.says)
			}
			if lay := declaredLay(t, ran); lay != nil {
				t.Errorf("the Declaration holds the lay %+v", lay)
			}
			if outcome := ran.read.Objects[len(ran.read.Objects)-1].Object.(report.End).Outcome; outcome != report.OutcomeRefused {
				t.Errorf("explain ended %s", outcome)
			}
		})
	}
	derived := false
	ran := runExplain(t, t.TempDir(), nil, func(LaySource) (*report.Lay, error) {
		derived = true
		return &report.Lay{Paths: []string{}, Modules: []report.LayModule{}}, nil
	}, "one", "two")
	if ran.exit != 2 || derived || declaredLay(t, ran) != nil {
		t.Errorf("a refused explain exited %d, derived %t, and declared %+v", ran.exit, derived, declaredLay(t, ran))
	}
}

// TestExplainReadsThePinsFromTheHistory derives the lay with the commit and the history the runner names, so a root
// laid with no history of its own still has its submodules' pins read.
func TestExplainReadsThePinsFromTheHistory(t *testing.T) {
	t.Parallel()
	history := layGoProject(t, nil)
	root := layGoFilesAt(t, map[string]string{".gitmodules": twoPins})
	ran := runExplain(t, root, map[string]string{"STEWARD_HISTORY": history, "STEWARD_CANDIDATE": *readHead(history)}, GoLay)
	if ran.exit != 0 {
		t.Fatalf("explain exited %d:\n%s", ran.exit, ran.stderr)
	}
	want := []report.LayModule{
		{System: report.ModuleSystemGit, Name: "libraries/structure", Version: exampleBaseA},
		{System: report.ModuleSystemGit, Name: "vendor", Version: exampleBaseB},
	}
	if lay := declaredLay(t, ran); lay == nil || !reflect.DeepEqual(lay.Modules, want) {
		t.Errorf("the Declaration's lay is %+v, want the modules %+v", lay, want)
	}
}
