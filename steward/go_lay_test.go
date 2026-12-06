package steward

import (
	"bytes"
	"fmt"
	"maps"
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
	derived, failure := GoLay(sourceOf(root))
	if failure != nil {
		t.Fatalf("deriving refused: %v", failure)
	}
	lay := derived.Lay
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
	derived, failure := GoLay(sourceOf(root))
	if failure == nil {
		t.Fatalf("deriving didn't refuse, and answered %+v", derived)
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

// TestGoLayOfAVendoredProject lays no module from go.sum for a project the go command builds from vendor/ alone, with
// vendor/modules.txt among its paths, and lays go.sum's modules for one it builds from modules, each as
// cmd/go/internal/modload's setDefaultBuildMod decides: a -mod flag in GOFLAGS, the last one, first, then a vendor
// directory under a go version of 1.14 or later whose modules.txt was written for the mode the build runs in.
func TestGoLayOfAVendoredProject(t *testing.T) {
	t.Parallel()
	goMod := func(version string) string {
		if version == "" {
			return "module example.com/project\n\nrequire example.com/alpha v1.2.0\n"
		}
		return "module example.com/project\n\ngo " + version + "\n\nrequire example.com/alpha v1.2.0\n"
	}
	goSum := "example.com/alpha v1.2.0 h1:one=\nexample.com/alpha v1.2.0/go.mod h1:two=\n"
	moduleVendor := "# example.com/alpha v1.2.0\n## explicit\nexample.com/alpha\n"
	workspaceVendor := "## workspace\n" + moduleVendor
	vendoredPaths, moduleLay := []string{"go.mod", "vendor/modules.txt"}, goModules("example.com/alpha v1.2.0")
	for _, row := range []struct {
		name     string
		files    map[string]string
		goFlags  string
		vendored bool
	}{
		{"Vendored", map[string]string{"go.mod": goMod("1.21"), "go.sum": goSum, "vendor/modules.txt": moduleVendor}, "", true},
		{"VendoredWithNoModulesFile", map[string]string{"go.mod": goMod("1.21"), "go.sum": goSum, "vendor/example.com/alpha/alpha.go": "package alpha\n"}, "", true},
		{"BeforeGo1_14", map[string]string{"go.mod": goMod("1.13"), "go.sum": goSum, "vendor/modules.txt": moduleVendor}, "", false},
		{"NoGoVersion", map[string]string{"go.mod": goMod(""), "go.sum": goSum, "vendor/modules.txt": moduleVendor}, "", false},
		{"ReleaseCandidate", map[string]string{"go.mod": goMod("1.14rc1"), "go.sum": goSum, "vendor/modules.txt": moduleVendor}, "", true},
		{"NoVendorDirectory", map[string]string{"go.mod": goMod("1.21"), "go.sum": goSum}, "", false},
		{"ModulesFromGoFlags", map[string]string{"go.mod": goMod("1.21"), "go.sum": goSum, "vendor/modules.txt": moduleVendor}, "-trimpath -mod=mod", false},
		{"VendorFromGoFlags", map[string]string{"go.mod": goMod("1.13"), "go.sum": goSum, "vendor/modules.txt": moduleVendor}, "-mod=readonly --mod=vendor", true},
		{"WorkspaceVendorOutsideAWorkspace", map[string]string{"go.mod": goMod("1.21"), "go.sum": goSum, "vendor/modules.txt": workspaceVendor}, "", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			derived, failure := GoLay(LaySource{Root: layGoFilesAt(t, row.files), GoFlags: row.goFlags})
			if failure != nil {
				t.Fatalf("deriving refused: %v", failure)
			}
			wantPaths, wantModules := vendoredPaths, []report.LayModule{}
			if _, hasModulesFile := row.files["vendor/modules.txt"]; !hasModulesFile {
				wantPaths = []string{"go.mod"}
			}
			if !row.vendored {
				wantPaths, wantModules = []string{"go.mod", "go.sum"}, moduleLay
			}
			if !reflect.DeepEqual(derived.Lay.Paths, wantPaths) || !reflect.DeepEqual(derived.Lay.Modules, wantModules) {
				t.Errorf("laid %v and %v, want %v and %v", derived.Lay.Paths, derived.Lay.Modules, wantPaths, wantModules)
			}
		})
	}

	// A workspace builds from vendor/ only when its modules.txt was written for a workspace, and reads no go.work.sum.
	workspace := map[string]string{"go.work": "go 1.22\n\nuse .\n", "go.work.sum": "example.com/delta v1.0.0/go.mod h1:six=\n", "go.mod": goMod("1.21"), "go.sum": goSum}
	for _, row := range []struct {
		vendor   string
		vendored bool
	}{{workspaceVendor, true}, {moduleVendor, false}} {
		files := maps.Clone(workspace)
		files["vendor/modules.txt"] = row.vendor
		derived, failure := GoLay(LaySource{Root: layGoFilesAt(t, files)})
		if failure != nil {
			t.Fatalf("deriving refused: %v", failure)
		}
		wantPaths, wantModules := []string{"go.mod", "go.work", "vendor/modules.txt"}, []report.LayModule{}
		if !row.vendored {
			wantPaths, wantModules = []string{"go.mod", "go.sum", "go.work", "go.work.sum"}, goModules("example.com/alpha v1.2.0", "example.com/delta v1.0.0")
		}
		if !reflect.DeepEqual(derived.Lay.Paths, wantPaths) || !reflect.DeepEqual(derived.Lay.Modules, wantModules) {
			t.Errorf("a workspace with %q laid %v and %v, want %v and %v", row.vendor, derived.Lay.Paths, derived.Lay.Modules, wantPaths, wantModules)
		}
	}

	// A GOFLAGS the go command refuses is refused, naming it.
	for goFlags, says := range map[string]string{
		"-mod=fast":    `GOFLAGS sets -mod to "fast"`,
		"-mod":         "GOFLAGS holds -mod with no value",
		`'-ldflags=-s`: "GOFLAGS holds a ' quote that isn't closed",
	} {
		if _, failure := GoLay(LaySource{Root: layGoFilesAt(t, map[string]string{"go.mod": goMod("1.21")}), GoFlags: goFlags}); failure == nil || !strings.Contains(failure.Error(), says) {
			t.Errorf("GOFLAGS %q answered %v, want a refusal saying %q", goFlags, failure, says)
		}
	}
	if _, failure := GoLay(LaySource{Root: layGoFilesAt(t, workspace), GoFlags: "-mod=mod"}); failure == nil || !strings.Contains(failure.Error(), "in a workspace the go command takes only readonly or vendor") {
		t.Errorf("-mod=mod in a workspace answered %v", failure)
	}
}

// TestExplainHandsGoLayTheRunsGoFlags derives the lay with the GOFLAGS the run was handed, so a vendored project whose
// runner builds it with -mod=mod lays go.sum's modules.
func TestExplainHandsGoLayTheRunsGoFlags(t *testing.T) {
	t.Parallel()
	root := layGoFilesAt(t, map[string]string{
		"go.mod":             "module example.com/project\n\ngo 1.21\n\nrequire example.com/alpha v1.2.0\n",
		"go.sum":             "example.com/alpha v1.2.0 h1:one=\n",
		"vendor/modules.txt": "# example.com/alpha v1.2.0\n## explicit\nexample.com/alpha\n",
	})
	for goFlags, want := range map[string][]report.LayModule{"": {}, "-mod=mod": goModules("example.com/alpha v1.2.0")} {
		ran := runExplain(t, root, map[string]string{"GOFLAGS": goFlags}, GoLay)
		if lay := declaredLay(t, ran); ran.exit != 0 || lay == nil || !reflect.DeepEqual(lay.Modules, want) {
			t.Errorf("explain with GOFLAGS %q exited %d declaring %+v, want the modules %v\n%s", goFlags, ran.exit, lay, want, ran.stderr)
		}
	}
}

// TestGoFlagsAndVersionsReadAsTheGoCommandReadsThem splits GOFLAGS by spaces with quoted fields kept whole, as
// quoted.Split does, and orders a go directive's version by its leading numbers.
func TestGoFlagsAndVersionsReadAsTheGoCommandReadsThem(t *testing.T) {
	t.Parallel()
	flags, failure := splitGoFlags(` -trimpath  "-ldflags=-s -w"	'-tags=a b' -mod=vendor `)
	if want := []string{"-trimpath", "-ldflags=-s -w", "-tags=a b", "-mod=vendor"}; failure != nil || !reflect.DeepEqual(flags, want) {
		t.Errorf("split %q, %v, want %q", flags, failure, want)
	}
	for version, atLeast := range map[string]bool{"1.14": true, "1.13.15": false, "1.21rc1": true, "1.9": false, "2": true, "1": false, "go": false} {
		if goVersionAtLeast(version, 1, 14) != atLeast {
			t.Errorf("goVersionAtLeast(%q, 1, 14) isn't %t", version, atLeast)
		}
	}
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
	// The submodule's own checkout is at another commit, which the lay never reads. Its git directory is kept apart
	// from the modules directory, where the lay would read the submodules it pins.
	root := layGoProject(t, map[string]string{".gitmodules": twoPins, "vendor/.git": "gitdir: ../.git/checkouts/vendor\n"})
	layGoFiles(t, root, map[string]string{".git/checkouts/vendor/HEAD": strings.Repeat("d4", 20) + "\n"})
	expectLay(t, root, []string{".gitmodules"}, []report.LayModule{
		{System: report.ModuleSystemGit, Name: "libraries/structure", Version: exampleBaseA},
		{System: report.ModuleSystemGit, Name: "vendor", Version: exampleBaseB},
	})

	missing := layGoProject(t, map[string]string{".gitmodules": twoPins + "[submodule \"missing\"]\n\tpath = libraries/missing\n"})
	expectLayRefused(t, missing, ".gitmodules names the submodule libraries/missing, and the commit "+*readHead(missing)+" pins none there")
	file := layGoProject(t, map[string]string{".gitmodules": twoPins + "[submodule \"readme\"]\n\tpath = README.md\n"})
	expectLayRefused(t, file, ".gitmodules names the submodule README.md, and the commit "+*readHead(file)+" pins none there")

	unread := layGoProject(t, map[string]string{".gitmodules": twoPins})
	derived, failure := GoLay(LaySource{Root: unread, Commit: nil, GitDirectory: filepath.Join(unread, ".git")})
	if failure == nil || !strings.Contains(failure.Error(), "the judged commit can't be read") {
		t.Errorf("deriving with no commit answered %+v, %v", derived, failure)
	}
}

// layCommit lays a commit in the repository whose git directory is gitDirectory, on a tree of the entries given beside
// a .gitmodules holding gitmodules when it isn't empty, and answers the commit.
func layCommit(t *testing.T, gitDirectory string, gitmodules string, entries ...gitTreeEntry) string {
	t.Helper()
	if gitmodules != "" {
		entries = append(entries, gitTreeEntry{mode: "100644", name: ".gitmodules", object: writeLoose(t, gitDirectory, objectBlob, []byte(gitmodules))})
	}
	tree := writeLoose(t, gitDirectory, objectTree, treeText(entries...))
	return writeLoose(t, gitDirectory, objectCommit, commitOn(tree, "area: a change"))
}

// structurePin is a .gitmodules naming one submodule, libraries/structure, by the name git keeps its git directory
// under.
const structurePin = "[submodule \"structure\"]\n\tpath = libraries/structure\n"

// layNestedProject lays a checkout whose .gitmodules names libraries/structure, pinned at the commit structure lays
// in that submodule's git directory, and answers its root.
func layNestedProject(t *testing.T, structure func(gitDirectory string) string) string {
	t.Helper()
	root := pinnedCheckout(t, func(gitDirectory string) []gitTreeEntry {
		pinned := structure(filepath.Join(gitDirectory, "modules", "structure"))
		return withGitmodules(t, gitDirectory, structurePin,
			directoryOf(t, gitDirectory, "libraries", gitTreeEntry{mode: gitlinkMode, name: "structure", object: pinned}))
	})
	layGoFiles(t, root, map[string]string{".gitmodules": structurePin})
	return root
}

// TestGoLayReadsNestedSubmodules lays the submodules a submodule pins, read from its .gitmodules at its pinned commit
// through its git directory, kept under its parent's by its name, a name holding a slash among them, each level down
// in turn, and lays a submodule whose git directory is missing at its pin with nothing beneath it, naming it unread.
func TestGoLayReadsNestedSubmodules(t *testing.T) {
	t.Parallel()
	var structure, nexus string
	root := layNestedProject(t, func(gitDirectory string) string {
		nexusDirectory := filepath.Join(gitDirectory, "modules", "libraries", "nexus")
		nexus = layCommit(t, nexusDirectory, "[submodule \"deep\"]\n\tpath = deep\n", gitTreeEntry{mode: gitlinkMode, name: "deep", object: exampleGitlink})
		structure = layCommit(t, gitDirectory, "[submodule \"libraries/nexus\"]\n\tpath = libraries/nexus\n",
			directoryOf(t, gitDirectory, "libraries", gitTreeEntry{mode: gitlinkMode, name: "nexus", object: nexus}))
		return structure
	})
	expectLay(t, root, []string{".gitmodules"}, []report.LayModule{
		{System: report.ModuleSystemGit, Name: "libraries/structure", Version: structure},
		{System: report.ModuleSystemGit, Name: "libraries/structure/libraries/nexus", Version: nexus},
		{System: report.ModuleSystemGit, Name: "libraries/structure/libraries/nexus/deep", Version: exampleGitlink},
	})
	derived, _ := GoLay(sourceOf(root))
	unread := []report.LayModule{{System: report.ModuleSystemGit, Name: "libraries/structure/libraries/nexus/deep", Version: exampleGitlink}}
	if !reflect.DeepEqual(derived.UnreadBeneath, unread) {
		t.Errorf("the submodules unread beneath are %+v, want %+v", derived.UnreadBeneath, unread)
	}
}

// TestGoLayRefusesNestedSubmodulesItCantLay refuses, naming why, a nested submodule's path that climbs out of its
// parent, a nested submodule its parent's commit pins nothing at, a submodule pinned at a commit its git directory
// doesn't hold, a submodule whose name git refuses, a submodule whose git directory is a repository it sits within,
// and submodules nested past the levels a lay reads.
func TestGoLayRefusesNestedSubmodulesItCantLay(t *testing.T) {
	t.Parallel()
	escaping := layNestedProject(t, func(gitDirectory string) string {
		return layCommit(t, gitDirectory, "[submodule \"up\"]\n\tpath = ../up\n")
	})
	expectLayRefused(t, escaping, "libraries/structure/.gitmodules names the submodule \"../up\", a path outside the submodule libraries/structure")
	var unpinnedCommit string
	unpinned := layNestedProject(t, func(gitDirectory string) string {
		unpinnedCommit = layCommit(t, gitDirectory, "[submodule \"missing\"]\n\tpath = missing\n")
		return unpinnedCommit
	})
	expectLayRefused(t, unpinned, "libraries/structure/.gitmodules names the submodule missing, and the commit "+unpinnedCommit+" pins none there")
	unfetched := layGoProject(t, map[string]string{".gitmodules": twoPins, ".git/modules/vendor/objects/info/packs": ""})
	expectLayRefused(t, unfetched, "the submodule vendor is pinned at "+exampleBaseB+", which can't be read from its git directory")
	misnamed := layGoProject(t, map[string]string{".gitmodules": "[submodule \"../outside\"]\n\tpath = vendor\n"})
	expectLayRefused(t, misnamed, "the submodule vendor is named \"../outside\", which git refuses")

	// The vendor submodule's git directory is the project's own, so it sits within itself.
	within := layGoProject(t, map[string]string{".gitmodules": twoPins})
	if failure := os.MkdirAll(filepath.Join(within, ".git", "modules"), 0o755); failure != nil {
		t.Fatal(failure)
	}
	if failure := os.Symlink(filepath.Join(within, ".git"), filepath.Join(within, ".git", "modules", "vendor")); failure != nil {
		t.Fatal(failure)
	}
	expectLayRefused(t, within, "the submodule vendor is a repository it sits within, a cycle")

	for _, row := range []struct {
		levels int
		says   string
	}{{submoduleNestingDeepest, ""}, {submoduleNestingDeepest + 1, "names submodules 9 levels down, past the 8 a lay reads"}} {
		root := pinnedCheckout(t, func(gitDirectory string) []gitTreeEntry {
			// Each level's repository is kept under the one above's modules directory, by the name n.
			directories := []string{gitDirectory}
			for range submoduleNestingDeepest {
				directories = append(directories, filepath.Join(directories[len(directories)-1], "modules", "n"))
			}
			pinned := exampleGitlink
			for level := submoduleNestingDeepest; level >= 1; level-- {
				gitmodules, entries := "", []gitTreeEntry{}
				if level < row.levels {
					gitmodules, entries = "[submodule \"n\"]\n\tpath = n\n", []gitTreeEntry{{mode: gitlinkMode, name: "n", object: pinned}}
				}
				pinned = layCommit(t, directories[level], gitmodules, entries...)
			}
			return withGitmodules(t, gitDirectory, "[submodule \"n\"]\n\tpath = n\n", gitTreeEntry{mode: gitlinkMode, name: "n", object: pinned})
		})
		layGoFiles(t, root, map[string]string{".gitmodules": "[submodule \"n\"]\n\tpath = n\n"})
		if row.says != "" {
			expectLayRefused(t, root, row.says)
			continue
		}
		derived, failure := GoLay(sourceOf(root))
		if failure != nil || len(derived.Lay.Modules) != submoduleNestingDeepest {
			t.Errorf("submodules %d levels deep laid %+v, %v, want one module a level", row.levels, derived, failure)
		}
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
		{"SubmoduleAboveTheRoot", map[string]string{".gitmodules": "[submodule \"up\"]\n\tpath = ../outside\n"}, ".gitmodules names the submodule \"../outside\", a path outside the project's root or the grammar"},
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
func runExplain(t *testing.T, root string, variables map[string]string, lay func(LaySource) (DerivedLay, error), arguments ...string) explainRun {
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
// Declaration, and says it in words, with a line for each submodule laid at its pin whose git directory isn't here.
func TestExplainWritesTheLay(t *testing.T) {
	t.Parallel()
	root := layGoProject(t, map[string]string{"go.mod": singleGoMod, "go.sum": singleGoSum, ".gitmodules": twoPins})
	ran := runExplain(t, root, nil, GoLay)
	if ran.exit != 0 {
		t.Fatalf("explain exited %d:\n%s", ran.exit, ran.stderr)
	}
	want, _ := GoLay(sourceOf(root))
	if lay := declaredLay(t, ran); !reflect.DeepEqual(lay, want.Lay) {
		t.Errorf("the Declaration's lay is %+v, want %+v", lay, want.Lay)
	}
	// Neither submodule is fetched here, so what each pins beneath wasn't read, and explain says so of each.
	said := "\nIts lay: 2 Git, 3 Go modules, derived from .gitmodules, go.mod, go.sum.\n" +
		"libraries/structure is laid at " + exampleBaseA + "; what it pins beneath wasn't read, since it isn't fetched here.\n" +
		"vendor is laid at " + exampleBaseB + "; what it pins beneath wasn't read, since it isn't fetched here.\n"
	if !strings.Contains(ran.stdout, said) {
		t.Errorf("explain doesn't say the lay and what it didn't read:\n%s", ran.stdout)
	}
}

// TestExplainRefusesALayItCantDerive refuses explain, naming why, for a lay that can't be derived or that the
// Declaration can't hold, and its Declaration holds no lay rather than a guess or a cut one. A run refused for its
// arguments derives nothing.
func TestExplainRefusesALayItCantDerive(t *testing.T) {
	t.Parallel()
	unsorted := func(LaySource) (DerivedLay, error) {
		return DerivedLay{Lay: &report.Lay{Paths: []string{"go.sum", "go.mod"}, Modules: []report.LayModule{}}}, nil
	}
	cases := []struct {
		name string
		lay  func(LaySource) (DerivedLay, error)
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
	ran := runExplain(t, t.TempDir(), nil, func(LaySource) (DerivedLay, error) {
		derived = true
		return DerivedLay{Lay: &report.Lay{Paths: []string{}, Modules: []report.LayModule{}}}, nil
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
