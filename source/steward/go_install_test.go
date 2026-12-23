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

	"github.com/system-inc/steward-go/source/report"
)

// writeGoFiles writes each file under root, by its path with forward slashes, making the directories it needs.
func writeGoFiles(t *testing.T, root string, files map[string]string) {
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

// writeGoProject writes a checkout whose HEAD is a commit whose tree pins libraries/structure at exampleBaseA and
// vendor at exampleBaseB, with files written at its root, and answers its root. The commit records the .gitmodules
// among files when they hold one, and twoPins otherwise, since an install reads the commit's and never the tree's.
func writeGoProject(t *testing.T, files map[string]string) string {
	t.Helper()
	gitmodules, given := files[gitModulesPath]
	if !given {
		gitmodules = twoPins
	}
	root := pinnedCheckout(t, func(gitDirectory string) []gitTreeEntry {
		return withGitmodules(t, gitDirectory, gitmodules,
			directoryOf(t, gitDirectory, "libraries", gitTreeEntry{mode: gitlinkMode, name: "structure", object: exampleBaseA}),
			gitTreeEntry{mode: gitlinkMode, name: "vendor", object: exampleBaseB},
		)
	})
	writeGoFiles(t, root, files)
	return root
}

// sourceOf is the install source of the checkout at root, its commit and git directory read as describe reads them.
func sourceOf(root string) InstallSource {
	gitDirectory, _ := gitDirectoryOf(root)
	return InstallSource{Root: root, Commit: readHead(root), GitDirectory: gitDirectory}
}

// goModules are Go install modules, each given as `name version`.
func goModules(namedVersions ...string) []report.InstallModule {
	modules := []report.InstallModule{}
	for _, namedVersion := range namedVersions {
		name, version, _ := strings.Cut(namedVersion, " ")
		modules = append(modules, report.InstallModule{System: report.ModuleSystemGo, Name: name, Version: version})
	}
	return modules
}

// expectInstall derives the install of the project at root and holds it to the paths and modules wanted.
func expectInstall(t *testing.T, root string, paths []string, modules []report.InstallModule) {
	t.Helper()
	derived, failure := GoInstall(sourceOf(root))
	if failure != nil {
		t.Fatalf("deriving refused: %v", failure)
	}
	install := derived.Install
	if !reflect.DeepEqual(install.Paths, paths) {
		t.Errorf("the install's paths are\n  %v\nwant\n  %v", install.Paths, paths)
	}
	if !reflect.DeepEqual(install.Modules, modules) {
		t.Errorf("the install's modules are\n  %v\nwant\n  %v", install.Modules, modules)
	}
}

// expectInstallRefused derives the install of the project at root and holds it to a refusal saying words, never the
// machine's path to the root.
func expectInstallRefused(t *testing.T, root string, words string) {
	t.Helper()
	derived, failure := GoInstall(sourceOf(root))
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

// TestGoInstallOfOneModule installs every module version go.sum names once, whether by its zip line or its go.mod line
// alone, sorted, beside the submodules each at the commit the described commit pins it at; the go and toolchain
// directives install nothing.
func TestGoInstallOfOneModule(t *testing.T) {
	t.Parallel()
	root := writeGoProject(t, map[string]string{"go.mod": singleGoMod, "go.sum": singleGoSum, ".gitmodules": twoPins})
	expectInstall(t, root, []string{".gitmodules", "go.mod", "go.sum"}, append([]report.InstallModule{
		{System: report.ModuleSystemGit, Name: "libraries/structure", Version: exampleBaseA},
		{System: report.ModuleSystemGit, Name: "vendor", Version: exampleBaseB},
	}, goModules("example.com/alpha v1.2.0", "example.com/beta v0.3.1", "example.com/gamma v0.0.0-20251201000000-abcdefabcdef")...))
}

// TestGoInstallNamesOnlyTheFilesItRead installs nothing for a root with no go.mod, and a module with no go.sum installs
// no module.
func TestGoInstallNamesOnlyTheFilesItRead(t *testing.T) {
	t.Parallel()
	expectInstall(t, writeGoFilesAt(t, nil), []string{}, []report.InstallModule{})
	expectInstall(t, writeGoFilesAt(t, map[string]string{"go.mod": "module example.com/project\n"}), []string{"go.mod"}, []report.InstallModule{})
}

// writeGoFilesAt writes files at the root of a checkout whose `HEAD` is a commit that pins no submodule, and answers
// it.
func writeGoFilesAt(t *testing.T, files map[string]string) string {
	t.Helper()
	root := pinnedCheckout(t, func(gitDirectory string) []gitTreeEntry {
		readme := writeLoose(t, gitDirectory, objectBlob, []byte("hello\n"))
		return []gitTreeEntry{{mode: "100644", name: "README.md", object: readme}}
	})
	writeGoFiles(t, root, files)
	return root
}

// writeTreeWithNoGit writes files at a fresh root with no checkout, as a tree a runner copied is, and answers it.
func writeTreeWithNoGit(test *testing.T, files map[string]string) string {
	test.Helper()
	root := test.TempDir()
	writeGoFiles(test, root, files)
	return root
}

// sourceWithFlags is the install source of the checkout at root, as sourceOf reads it, with the `GOFLAGS` given.
func sourceWithFlags(root string, goFlags string) InstallSource {
	source := sourceOf(root)
	source.GoFlags = goFlags
	return source
}

// TestGoInstallOfAWorkspace reads the go.work, its go.work.sum, and each module it uses, and installs no module the
// workspace builds from its directory, though another's go.sum names it.
func TestGoInstallOfAWorkspace(t *testing.T) {
	t.Parallel()
	root := writeGoFilesAt(t, map[string]string{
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
	expectInstall(t, root,
		[]string{"go.mod", "go.sum", "go.work", "go.work.sum", "tools/generate/go.mod", "tools/generate/go.sum"},
		goModules("example.com/alpha v1.2.0", "example.com/beta v0.3.1", "example.com/delta v1.0.0", "example.com/gamma v0.0.0-20251201000000-abcdefabcdef"))
}

// TestGoInstallOfAWorkspaceWithoutTheRoot leaves out the root's go.mod and go.sum when the go.work doesn't use the
// root, since the go command at the root builds the workspace and never reads them.
func TestGoInstallOfAWorkspaceWithoutTheRoot(t *testing.T) {
	t.Parallel()
	root := writeGoFilesAt(t, map[string]string{
		"go.work":      "use ./tools\n",
		"go.mod":       singleGoMod,
		"go.sum":       singleGoSum,
		"tools/go.mod": "module example.com/project/tools\n",
		"tools/go.sum": "example.com/delta v1.0.0 h1:six=\n",
	})
	expectInstall(t, root, []string{"go.work", "tools/go.mod", "tools/go.sum"}, goModules("example.com/delta v1.0.0"))
}

// TestGoInstallOfAVendoredProject installs no module from go.sum for a project the go command builds from vendor/
// alone, with vendor/modules.txt among its paths, and installs go.sum's modules for one it builds from modules, each as
// cmd/go/internal/modload's setDefaultBuildMod decides: a -mod flag in GOFLAGS, the last one, first, then a vendor
// directory under a go version of 1.14 or later whose modules.txt was written for the mode the build runs in.
func TestGoInstallOfAVendoredProject(t *testing.T) {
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
	vendoredPaths, moduleInstall := []string{"go.mod", "vendor/modules.txt"}, goModules("example.com/alpha v1.2.0")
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
			derived, failure := GoInstall(sourceWithFlags(writeGoFilesAt(t, row.files), row.goFlags))
			if failure != nil {
				t.Fatalf("deriving refused: %v", failure)
			}
			wantPaths, wantModules := vendoredPaths, []report.InstallModule{}
			if _, hasModulesFile := row.files["vendor/modules.txt"]; !hasModulesFile {
				wantPaths = []string{"go.mod"}
			}
			if !row.vendored {
				wantPaths, wantModules = []string{"go.mod", "go.sum"}, moduleInstall
			}
			if !reflect.DeepEqual(derived.Install.Paths, wantPaths) || !reflect.DeepEqual(derived.Install.Modules, wantModules) {
				t.Errorf("installed %v and %v, want %v and %v", derived.Install.Paths, derived.Install.Modules, wantPaths, wantModules)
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
		derived, failure := GoInstall(sourceOf(writeGoFilesAt(t, files)))
		if failure != nil {
			t.Fatalf("deriving refused: %v", failure)
		}
		wantPaths, wantModules := []string{"go.mod", "go.work", "vendor/modules.txt"}, []report.InstallModule{}
		if !row.vendored {
			wantPaths, wantModules = []string{"go.mod", "go.sum", "go.work", "go.work.sum"}, goModules("example.com/alpha v1.2.0", "example.com/delta v1.0.0")
		}
		if !reflect.DeepEqual(derived.Install.Paths, wantPaths) || !reflect.DeepEqual(derived.Install.Modules, wantModules) {
			t.Errorf("a workspace with %q installed %v and %v, want %v and %v", row.vendor, derived.Install.Paths, derived.Install.Modules, wantPaths, wantModules)
		}
	}

	// A GOFLAGS the go command refuses is refused, naming it.
	for goFlags, says := range map[string]string{
		"-mod=fast":    `GOFLAGS sets -mod to "fast"`,
		"-mod":         "GOFLAGS holds -mod with no value",
		`'-ldflags=-s`: "GOFLAGS holds a ' quote that isn't closed",
	} {
		if _, failure := GoInstall(InstallSource{Root: writeGoFilesAt(t, map[string]string{"go.mod": goMod("1.21")}), GoFlags: goFlags}); failure == nil || !strings.Contains(failure.Error(), says) {
			t.Errorf("GOFLAGS %q answered %v, want a refusal saying %q", goFlags, failure, says)
		}
	}
	if _, failure := GoInstall(InstallSource{Root: writeGoFilesAt(t, workspace), GoFlags: "-mod=mod"}); failure == nil || !strings.Contains(failure.Error(), "in a workspace the go command takes only readonly or vendor") {
		t.Errorf("-mod=mod in a workspace answered %v", failure)
	}
}

// TestDescribeHandsGoInstallTheRunsGoFlags derives the install with the GOFLAGS the run was handed, so a vendored
// project whose runner builds it with -mod=mod installs go.sum's modules.
func TestDescribeHandsGoInstallTheRunsGoFlags(t *testing.T) {
	t.Parallel()
	root := writeGoFilesAt(t, map[string]string{
		"go.mod":             "module example.com/project\n\ngo 1.21\n\nrequire example.com/alpha v1.2.0\n",
		"go.sum":             "example.com/alpha v1.2.0 h1:one=\n",
		"vendor/modules.txt": "# example.com/alpha v1.2.0\n## explicit\nexample.com/alpha\n",
	})
	for goFlags, want := range map[string][]report.InstallModule{"": {}, "-mod=mod": goModules("example.com/alpha v1.2.0")} {
		ran := runDescribe(t, root, map[string]string{"GOFLAGS": goFlags}, GoInstall)
		if install := declaredInstall(t, ran); ran.exit != 0 || install == nil || !reflect.DeepEqual(install.Modules, want) {
			t.Errorf("describe with GOFLAGS %q exited %d declaring %+v, want the modules %v\n%s", goFlags, ran.exit, install, want, ran.stderr)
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

// TestGoInstallOfReplacedModules installs no module a directory replaces, nor one another module's version replaces,
// and installs that version as go.sum names it, whether the go.mod or the go.work replaces it, one version or every
// one.
func TestGoInstallOfReplacedModules(t *testing.T) {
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
	expectInstall(t, writeGoFilesAt(t, map[string]string{"go.mod": goMod, "go.sum": goSum}), []string{"go.mod", "go.sum"},
		goModules("example.com/every v2.0.0", "example.com/held v1.0.0", "example.com/kept v1.1.0", "example.com/new v1.2.0", "example.com/old v1.1.0"))
	workspace := writeGoFilesAt(t, map[string]string{
		"go.work": "use .\nreplace example.com/held => ./held\n",
		"go.mod":  "module example.com/project\n",
		"go.sum":  "example.com/held v1.0.0 h1:j=\nexample.com/other v1.0.0 h1:k=\n",
	})
	expectInstall(t, workspace, []string{"go.mod", "go.sum", "go.work"}, goModules("example.com/other v1.0.0"))
}

// TestGoInstallReadsThePinsFromTheCommit installs each submodule at the commit the described commit's tree pins, never
// at what its checkout holds, and refuses a submodule its tree pins nothing at, and submodules when the commit can't be
// read.
func TestGoInstallReadsThePinsFromTheCommit(t *testing.T) {
	t.Parallel()
	// The submodule's own checkout is at another commit, which the install never reads. Its git directory is kept apart
	// from the modules directory, where the install would read the submodules it pins.
	root := writeGoProject(t, map[string]string{".gitmodules": twoPins, "vendor/.git": "gitdir: ../.git/checkouts/vendor\n"})
	writeGoFiles(t, root, map[string]string{".git/checkouts/vendor/HEAD": strings.Repeat("d4", 20) + "\n"})
	expectInstall(t, root, []string{".gitmodules"}, []report.InstallModule{
		{System: report.ModuleSystemGit, Name: "libraries/structure", Version: exampleBaseA},
		{System: report.ModuleSystemGit, Name: "vendor", Version: exampleBaseB},
	})

	missing := writeGoProject(t, map[string]string{".gitmodules": twoPins + "[submodule \"missing\"]\n\tpath = libraries/missing\n"})
	expectInstallRefused(t, missing, ".gitmodules names the submodule libraries/missing, and the commit "+*readHead(missing)+" pins none there")
	file := writeGoProject(t, map[string]string{".gitmodules": twoPins + "[submodule \"readme\"]\n\tpath = README.md\n"})
	expectInstallRefused(t, file, ".gitmodules names the submodule README.md, and the commit "+*readHead(file)+" pins none there")

	unread := writeGoProject(t, map[string]string{".gitmodules": twoPins})
	derived, failure := GoInstall(InstallSource{Root: unread, Commit: nil, GitDirectory: filepath.Join(unread, ".git")})
	noCommit := "the run names no commit to read its pins from: STEWARD_CHANGE_COMMIT and STEWARD_BASE_COMMIT are unset"
	if failure == nil || !strings.Contains(failure.Error(), noCommit) {
		t.Errorf("deriving with no commit answered %+v, %v", derived, failure)
	}
}

// TestGoInstallReadsGitmodulesFromTheCommit installs the submodules the commit's own .gitmodules names, so one changed
// or removed in the tree and never committed changes nothing, and one only the tree holds installs nothing.
func TestGoInstallReadsGitmodulesFromTheCommit(test *testing.T) {
	test.Parallel()
	pinned := []report.InstallModule{
		{System: report.ModuleSystemGit, Name: "libraries/structure", Version: exampleBaseA},
		{System: report.ModuleSystemGit, Name: "vendor", Version: exampleBaseB},
	}
	changed := writeGoProject(test, nil)
	uncommitted := "[submodule \"structure\"]\n\tpath = libraries/structure\n" +
		"[submodule \"missing\"]\n\tpath = libraries/missing\n"
	writeGoFiles(test, changed, map[string]string{gitModulesPath: uncommitted})
	expectInstall(test, changed, []string{".gitmodules"}, pinned)

	// writeGoProject writes no .gitmodules in the tree when files name none, so the commit's is the only one.
	removed := writeGoProject(test, nil)
	expectInstall(test, removed, []string{".gitmodules"}, pinned)

	treeOnly := pinnedCheckout(test, func(gitDirectory string) []gitTreeEntry {
		readme := writeLoose(test, gitDirectory, objectBlob, []byte("hello\n"))
		return []gitTreeEntry{{mode: "100644", name: "README.md", object: readme}}
	})
	writeGoFiles(test, treeOnly, map[string]string{gitModulesPath: twoPins})
	expectInstall(test, treeOnly, []string{}, []report.InstallModule{})
}

// writeCommit writes a commit in the repository whose git directory is gitDirectory, on a tree of the entries given
// beside a .gitmodules holding gitmodules when it isn't empty, and answers the commit.
func writeCommit(t *testing.T, gitDirectory string, gitmodules string, entries ...gitTreeEntry) string {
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

// writeNestedProject writes a checkout whose .gitmodules names libraries/structure, pinned at the commit structure
// writes in that submodule's git directory, and answers its root.
func writeNestedProject(t *testing.T, structure func(gitDirectory string) string) string {
	t.Helper()
	root := pinnedCheckout(t, func(gitDirectory string) []gitTreeEntry {
		pinned := structure(filepath.Join(gitDirectory, "modules", "structure"))
		return withGitmodules(t, gitDirectory, structurePin,
			directoryOf(t, gitDirectory, "libraries", gitTreeEntry{mode: gitlinkMode, name: "structure", object: pinned}))
	})
	writeGoFiles(t, root, map[string]string{".gitmodules": structurePin})
	return root
}

// TestGoInstallReadsNestedSubmodules installs the submodules a submodule pins, read from its .gitmodules at its pinned
// commit through its git directory, kept under its parent's by its name, a name holding a slash among them, each level
// down in turn, and installs a submodule whose git directory is missing at its pin with nothing beneath it, naming it
// unread.
func TestGoInstallReadsNestedSubmodules(t *testing.T) {
	t.Parallel()
	var structure, nexus string
	root := writeNestedProject(t, func(gitDirectory string) string {
		nexusDirectory := filepath.Join(gitDirectory, "modules", "libraries", "nexus")
		nexus = writeCommit(t, nexusDirectory, "[submodule \"deep\"]\n\tpath = deep\n", gitTreeEntry{mode: gitlinkMode, name: "deep", object: exampleGitlink})
		structure = writeCommit(t, gitDirectory, "[submodule \"libraries/nexus\"]\n\tpath = libraries/nexus\n",
			directoryOf(t, gitDirectory, "libraries", gitTreeEntry{mode: gitlinkMode, name: "nexus", object: nexus}))
		return structure
	})
	expectInstall(t, root, []string{".gitmodules"}, []report.InstallModule{
		{System: report.ModuleSystemGit, Name: "libraries/structure", Version: structure},
		{System: report.ModuleSystemGit, Name: "libraries/structure/libraries/nexus", Version: nexus},
		{System: report.ModuleSystemGit, Name: "libraries/structure/libraries/nexus/deep", Version: exampleGitlink},
	})
	derived, _ := GoInstall(sourceOf(root))
	unread := []report.InstallModule{{System: report.ModuleSystemGit, Name: "libraries/structure/libraries/nexus/deep", Version: exampleGitlink}}
	if !reflect.DeepEqual(derived.UnreadBeneath, unread) {
		t.Errorf("the submodules unread beneath are %+v, want %+v", derived.UnreadBeneath, unread)
	}
}

// TestGoInstallRefusesNestedSubmodulesItCantInstall refuses, naming why, a nested submodule's path that climbs out of
// its parent, a nested submodule its parent's commit pins nothing at, a submodule pinned at a commit its git directory
// doesn't hold, a submodule whose name git refuses, a submodule whose git directory is a repository it sits within,
// and submodules nested past the levels an install reads.
func TestGoInstallRefusesNestedSubmodulesItCantInstall(t *testing.T) {
	t.Parallel()
	escaping := writeNestedProject(t, func(gitDirectory string) string {
		return writeCommit(t, gitDirectory, "[submodule \"up\"]\n\tpath = ../up\n")
	})
	expectInstallRefused(t, escaping, "libraries/structure/.gitmodules names the submodule \"../up\", a path outside the submodule libraries/structure")
	var unpinnedCommit string
	unpinned := writeNestedProject(t, func(gitDirectory string) string {
		unpinnedCommit = writeCommit(t, gitDirectory, "[submodule \"missing\"]\n\tpath = missing\n")
		return unpinnedCommit
	})
	expectInstallRefused(t, unpinned, "libraries/structure/.gitmodules names the submodule missing, and the commit "+unpinnedCommit+" pins none there")
	unfetched := writeGoProject(t, map[string]string{".gitmodules": twoPins, ".git/modules/vendor/objects/info/packs": ""})
	expectInstallRefused(t, unfetched, "the submodule vendor is pinned at "+exampleBaseB+", which can't be read from its git directory")
	misnamed := writeGoProject(t, map[string]string{".gitmodules": "[submodule \"../outside\"]\n\tpath = vendor\n"})
	expectInstallRefused(t, misnamed, "the submodule vendor is named \"../outside\", which git refuses")

	// The vendor submodule's git directory is the project's own, so it sits within itself.
	within := writeGoProject(t, map[string]string{".gitmodules": twoPins})
	if failure := os.MkdirAll(filepath.Join(within, ".git", "modules"), 0o755); failure != nil {
		t.Fatal(failure)
	}
	if failure := os.Symlink(filepath.Join(within, ".git"), filepath.Join(within, ".git", "modules", "vendor")); failure != nil {
		t.Fatal(failure)
	}
	expectInstallRefused(t, within, "the submodule vendor is a repository it sits within, a cycle")

	for _, row := range []struct {
		levels int
		says   string
	}{{submoduleNestingDeepest, ""}, {submoduleNestingDeepest + 1, "names submodules 9 levels down, past the 8 an install reads"}} {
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
				pinned = writeCommit(t, directories[level], gitmodules, entries...)
			}
			return withGitmodules(t, gitDirectory, "[submodule \"n\"]\n\tpath = n\n", gitTreeEntry{mode: gitlinkMode, name: "n", object: pinned})
		})
		writeGoFiles(t, root, map[string]string{".gitmodules": "[submodule \"n\"]\n\tpath = n\n"})
		if row.says != "" {
			expectInstallRefused(t, root, row.says)
			continue
		}
		derived, failure := GoInstall(sourceOf(root))
		if failure != nil || len(derived.Install.Modules) != submoduleNestingDeepest {
			t.Errorf("submodules %d levels deep installed %+v, %v, want one module a level", row.levels, derived, failure)
		}
	}
}

// TestGoInstallRefusesWhatItCantDeriveWhole refuses, naming the file and never the machine's path, a file it can't
// read, one that doesn't parse, an install past its bounds, and a path outside the grammar a runner copies a path by.
func TestGoInstallRefusesWhatItCantDeriveWhole(t *testing.T) {
	t.Parallel()
	pastBound := strings.Builder{}
	for index := range report.InstallModulesBound + 1 {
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
		// The go.sum's 8193 modules beside the two submodules the commit pins.
		{"ModulesPastBound", map[string]string{"go.mod": module, "go.sum": pastBound.String()},
			"the install holds 8195 modules, past the 8192 it may"},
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
		{"ModUnknownKeyword", map[string]string{"go.mod": module + "replce example.com/a => ./local\n"}, "go.mod line 2 holds the directive \"replce\", which the go command doesn't know"},
		{"ModUnknownBlock", map[string]string{"go.mod": module + "go (\n\t1.27\n)\n"}, "go.mod line 2 opens a go block, and the go command reads none"},
		{"WorkUnknownKeyword", map[string]string{"go.work": "use .\nrequire example.com/a v1.0.0\n", "go.mod": module}, "go.work line 2 holds the directive \"require\", which the go command doesn't know"},
		{"ModSpaceOtherThanASCII", map[string]string{"go.mod": "module\u00a0example.com/project\n"}, "go.mod line 1: it holds the character"},
		{"SumGoModTwice", map[string]string{"go.mod": module, "go.sum": "example.com/alpha v1.2.0/go.mod/go.mod h1:one=\n"}, "go.sum line 1 names the version \"v1.2.0/go.mod/go.mod\", which isn't a module version"},
		{"SumVersionWithNoV", map[string]string{"go.mod": module, "go.sum": "example.com/alpha 1.2.0 h1:one=\n"}, "go.sum line 1 names the version \"1.2.0\", which isn't a module version"},
		{"SubmoduleAboveTheRoot", map[string]string{".gitmodules": "[submodule \"up\"]\n\tpath = ../outside\n"}, ".gitmodules names the submodule \"../outside\", a path outside the project's root or the grammar"},
		{"GitmodulesThatDoesntRead", map[string]string{".gitmodules": "[submodule \"up\"]\n\tpath = \"vendor\n"}, ".gitmodules doesn't read as git reads it"},
	}
	for _, refused := range cases {
		t.Run(refused.name, func(t *testing.T) {
			t.Parallel()
			expectInstallRefused(t, writeGoProject(t, refused.files), refused.says)
		})
	}
}

// TestFinishedInstallHoldsItsBounds sorts an install's paths and modules with none repeated, and refuses one past its
// bound of paths.
func TestFinishedInstallHoldsItsBounds(t *testing.T) {
	t.Parallel()
	install, failure := finishedInstall([]string{"go.sum", "go.mod", "go.sum"}, goModules("example.com/b v1.0.0", "example.com/a v2.0.0", "example.com/a v1.0.0", "example.com/b v1.0.0"))
	if failure != nil || !reflect.DeepEqual(install.Paths, []string{"go.mod", "go.sum"}) ||
		!reflect.DeepEqual(install.Modules, goModules("example.com/a v1.0.0", "example.com/a v2.0.0", "example.com/b v1.0.0")) {
		t.Errorf("finished %+v, %v", install, failure)
	}
	paths := []string{}
	for index := range report.InstallPathsBound + 1 {
		paths = append(paths, fmt.Sprintf("module%d/go.mod", index))
	}
	if _, failure := finishedInstall(paths, nil); failure == nil || !strings.Contains(failure.Error(), "the install names 513 paths, past the 512 it may") {
		t.Errorf("finishing an install past its paths answered %v", failure)
	}
}

// describeRun is what one describe run left: its exit, its report, and what it said.
type describeRun struct {
	exit   int
	read   report.Result
	stdout string
	stderr string
}

// runDescribe runs describe, with the arguments given after it, of a project whose install is derived by install, in the
// checkout at root with the variables given, and reads its report.
func runDescribe(t *testing.T, root string, variables map[string]string, install func(InstallSource) (DerivedInstall, error), arguments ...string) describeRun {
	t.Helper()
	project := Project{Name: "example", Install: install, Verify: &Command{Steps: []Step{{Name: "Tests", Phase: report.PhaseTest, Run: func(*Context) error { return nil }}}}}
	var standardOutput, standardError bytes.Buffer
	var ticks atomic.Int64
	start := time.Date(2026, time.December, 5, 12, 0, 0, 0, time.UTC)
	exit := Run(project, append([]string{"describe", "--report", "Log"}, arguments...), Environment{
		StandardOutput:   &standardOutput,
		StandardError:    &standardError,
		Variables:        variables,
		WorkingDirectory: root,
		Now:              func() time.Time { return start.Add(time.Duration(ticks.Add(1)) * time.Millisecond) },
	})
	read, failure := report.ReadLog(strings.NewReader(standardOutput.String()), report.ReadOptions{Exit: &exit})
	if failure != nil || read.Kind != report.ResultRead {
		t.Fatalf("the report doesn't read: %v %v\n%s", failure, read.Refusal, standardOutput.String())
	}
	return describeRun{exit: exit, read: read, stdout: standardOutput.String(), stderr: standardError.String()}
}

// declaredInstall is the install a describe run's Declaration holds, nil when it holds none.
func declaredInstall(t *testing.T, ran describeRun) *report.Install {
	t.Helper()
	if len(ran.read.Objects) < 2 {
		t.Fatalf("the report holds %d objects", len(ran.read.Objects))
	}
	declaration, isDeclaration := ran.read.Objects[1].Object.(report.Declaration)
	if !isDeclaration {
		t.Fatalf("the report's second object is a %s", ran.read.Objects[1].Object.Type())
	}
	return declaration.Install
}

// TestDescribeWritesTheInstall derives the install as describe runs, from the checkout's root and its HEAD, writes it in
// the Declaration, and says it in words, with a line for each submodule installed at its pin whose git directory isn't
// here.
func TestDescribeWritesTheInstall(t *testing.T) {
	t.Parallel()
	root := writeGoProject(t, map[string]string{"go.mod": singleGoMod, "go.sum": singleGoSum, ".gitmodules": twoPins})
	ran := runDescribe(t, root, nil, GoInstall)
	if ran.exit != 0 {
		t.Fatalf("describe exited %d:\n%s", ran.exit, ran.stderr)
	}
	want, _ := GoInstall(sourceOf(root))
	if install := declaredInstall(t, ran); !reflect.DeepEqual(install, want.Install) {
		t.Errorf("the Declaration's install is %+v, want %+v", install, want.Install)
	}
	// Neither submodule is fetched here, so what each pins beneath wasn't read, and describe says so of each.
	said := "\nIts install: 2 Git, 3 Go modules, derived from .gitmodules, go.mod, go.sum.\n" +
		"libraries/structure is installed at " + exampleBaseA + "; what it pins beneath wasn't read, since it isn't fetched here.\n" +
		"vendor is installed at " + exampleBaseB + "; what it pins beneath wasn't read, since it isn't fetched here.\n"
	if !strings.Contains(ran.stdout, said) {
		t.Errorf("describe doesn't say the install and what it didn't read:\n%s", ran.stdout)
	}
}

// TestDescribeRefusesAnInstallItCantDerive refuses describe, naming why, for an install that can't be derived or that the
// Declaration can't hold, and its Declaration holds no install rather than a guess or a cut one. A run refused for its
// arguments derives nothing.
func TestDescribeRefusesAnInstallItCantDerive(t *testing.T) {
	t.Parallel()
	unsorted := func(InstallSource) (DerivedInstall, error) {
		return DerivedInstall{Install: &report.Install{Paths: []string{"go.sum", "go.mod"}, Modules: []report.InstallModule{}}}, nil
	}
	cases := []struct {
		name    string
		install func(InstallSource) (DerivedInstall, error)
		says    string
	}{
		{"Underived", GoInstall, "steward describe: refused: the install can't be derived: go.sum line 1 holds 2 fields"},
		{"Unheld", unsorted, "steward describe: refused: the declaration can't hold the install: report refused: ValueNotInSet"},
	}
	for _, refused := range cases {
		t.Run(refused.name, func(t *testing.T) {
			t.Parallel()
			root := writeGoProject(t, map[string]string{"go.mod": "module example.com/project\n", "go.sum": "example.com/alpha v1.2.0\n"})
			ran := runDescribe(t, root, nil, refused.install)
			if ran.exit != 2 || !strings.Contains(ran.stderr, refused.says) {
				t.Errorf("describe exited %d saying\n%s\nwant 2 saying %q", ran.exit, ran.stderr, refused.says)
			}
			if install := declaredInstall(t, ran); install != nil {
				t.Errorf("the Declaration holds the install %+v", install)
			}
			if outcome := ran.read.Objects[len(ran.read.Objects)-1].Object.(report.End).Outcome; outcome != report.OutcomeRefused {
				t.Errorf("describe ended %s", outcome)
			}
		})
	}
	derived := false
	ran := runDescribe(t, t.TempDir(), nil, func(InstallSource) (DerivedInstall, error) {
		derived = true
		return DerivedInstall{Install: &report.Install{Paths: []string{}, Modules: []report.InstallModule{}}}, nil
	}, "one", "two")
	if ran.exit != 2 || derived || declaredInstall(t, ran) != nil {
		t.Errorf("a refused describe exited %d, derived %t, and declared %+v", ran.exit, derived, declaredInstall(t, ran))
	}
}

// TestDescribeReadsThePinsFromTheHistory derives the install with the commit and the history the runner names, so a root
// written with no history of its own still has its submodules' pins read.
func TestDescribeReadsThePinsFromTheHistory(t *testing.T) {
	t.Parallel()
	history := writeGoProject(t, nil)
	root := writeTreeWithNoGit(t, map[string]string{".gitmodules": twoPins})
	ran := runDescribe(t, root, map[string]string{"STEWARD_GIT_REPOSITORY": history, "STEWARD_CHANGE_COMMIT": *readHead(history)}, GoInstall)
	if ran.exit != 0 {
		t.Fatalf("describe exited %d:\n%s", ran.exit, ran.stderr)
	}
	want := []report.InstallModule{
		{System: report.ModuleSystemGit, Name: "libraries/structure", Version: exampleBaseA},
		{System: report.ModuleSystemGit, Name: "vendor", Version: exampleBaseB},
	}
	if install := declaredInstall(t, ran); install == nil || !reflect.DeepEqual(install.Modules, want) {
		t.Errorf("the Declaration's install is %+v, want the modules %+v", install, want)
	}
}

// TestDescribeReadsThePinsFromTheHistoryInATreeWithNoGit derives, in a tree copied with no .git and no .gitmodules of
// its own, the same install as in the checkout it was copied from, reading the pins and the .gitmodules naming them
// from the commit in STEWARD_GIT_REPOSITORY.
func TestDescribeReadsThePinsFromTheHistoryInATreeWithNoGit(test *testing.T) {
	test.Parallel()
	files := map[string]string{"go.mod": singleGoMod, "go.sum": singleGoSum}
	checkout := writeGoProject(test, files)
	inCheckout := runDescribe(test, checkout, nil, GoInstall)
	copied := writeTreeWithNoGit(test, files)
	inputs := map[string]string{"STEWARD_GIT_REPOSITORY": checkout, "STEWARD_CHANGE_COMMIT": *readHead(checkout)}
	inCopy := runDescribe(test, copied, inputs, GoInstall)
	if inCheckout.exit != 0 || inCopy.exit != 0 {
		test.Fatalf("describe exited %d in the checkout and %d in the copy:\n%s%s",
			inCheckout.exit, inCopy.exit, inCheckout.stderr, inCopy.stderr)
	}
	want, copiedInstall := declaredInstall(test, inCheckout), declaredInstall(test, inCopy)
	if want == nil || len(want.Modules) != 5 || !reflect.DeepEqual(copiedInstall, want) {
		test.Errorf("the copy's install is %+v, want the checkout's %+v", copiedInstall, want)
	}
}

// TestDescribeReadsThePinsOfTheCommitItDescribes reads the pins from the commit describe's Begin names:
// STEWARD_CHANGE_COMMIT when it is set, then the checkout's HEAD, and STEWARD_BASE_COMMIT where neither can be read, as a
// Local run of one commit laid with no .git names it.
func TestDescribeReadsThePinsOfTheCommitItDescribes(test *testing.T) {
	test.Parallel()
	history := writeGoProject(test, nil)
	base := *readHead(history)
	gitDirectory := filepath.Join(history, ".git")
	structure := gitTreeEntry{mode: gitlinkMode, name: "structure", object: exampleBaseA}
	change := writeCommit(test, gitDirectory, twoPins,
		directoryOf(test, gitDirectory, "libraries", structure),
		gitTreeEntry{mode: gitlinkMode, name: "vendor", object: exampleGitlink},
	)
	cases := []struct {
		name      string
		variables map[string]string
		vendor    string
	}{
		{"HeadBeforeTheBase", map[string]string{"STEWARD_BASE_COMMIT": change}, exampleBaseB},
		{"ChangeCommit", map[string]string{"STEWARD_CHANGE_COMMIT": change, "STEWARD_BASE_COMMIT": base}, exampleGitlink},
		{"LocalRunOfOneCommit", map[string]string{"STEWARD_BASE_COMMIT": base}, exampleBaseB},
	}
	for _, row := range cases {
		test.Run(row.name, func(test *testing.T) {
			test.Parallel()
			variables := maps.Clone(row.variables)
			variables["STEWARD_GIT_REPOSITORY"] = history
			directory := writeTreeWithNoGit(test, nil)
			if row.name == "HeadBeforeTheBase" {
				directory = history
			}
			ran := runDescribe(test, directory, variables, GoInstall)
			if ran.exit != 0 {
				test.Fatalf("describe exited %d:\n%s", ran.exit, ran.stderr)
			}
			want := []report.InstallModule{
				{System: report.ModuleSystemGit, Name: "libraries/structure", Version: exampleBaseA},
				{System: report.ModuleSystemGit, Name: "vendor", Version: row.vendor},
			}
			if install := declaredInstall(test, ran); install == nil || !reflect.DeepEqual(install.Modules, want) {
				test.Errorf("the Declaration's install is %+v, want the modules %+v", install, want)
			}
		})
	}
}

// TestDescribeRefusesOrHoldsWhenThePinsCantBeRead refuses describe in a tree with neither a .git nor
// STEWARD_GIT_REPOSITORY to read the pins from, whether or not the tree holds a .gitmodules, since only the commit says
// what it pins, and with a STEWARD_GIT_REPOSITORY that is no repository, and holds it, NotNow, when
// STEWARD_GIT_REPOSITORY's repository lacks the commit, since the runner's copy of the history is then behind.
func TestDescribeRefusesOrHoldsWhenThePinsCantBeRead(test *testing.T) {
	test.Parallel()
	history := writeGoProject(test, nil)
	base := *readHead(history)
	noHistory := "steward describe: refused: the install can't be derived: " +
		"the pins are read from the commit described, in STEWARD_GIT_REPOSITORY's repository " +
		"or the checkout's own git directory, and there is neither: hand STEWARD_GIT_REPOSITORY"
	cases := []struct {
		name       string
		gitmodules bool
		variables  map[string]string
		exit       int
		says       string
	}{
		{"NoHistory", true, nil, 2, noHistory},
		{"NoHistoryNorGitmodules", false, nil, 2, noHistory},
		{"HistoryNoRepository", true, map[string]string{"STEWARD_GIT_REPOSITORY": test.TempDir(), "STEWARD_CHANGE_COMMIT": base},
			2,
			"the history can't be read from STEWARD_GIT_REPOSITORY: it holds no objects directory"},
		{"HistoryBehind", true, map[string]string{"STEWARD_GIT_REPOSITORY": history, "STEWARD_CHANGE_COMMIT": exampleGitlink}, 75,
			"steward describe: not now: the install can't be derived: " +
				"STEWARD_GIT_REPOSITORY doesn't hold the described commit " + exampleGitlink},
	}
	for _, row := range cases {
		test.Run(row.name, func(test *testing.T) {
			test.Parallel()
			files := map[string]string{"go.mod": "module example.com/project\n"}
			if row.gitmodules {
				files[gitModulesPath] = twoPins
			}
			root := writeTreeWithNoGit(test, files)
			ran := runDescribe(test, root, row.variables, GoInstall)
			if ran.exit != row.exit || !strings.Contains(ran.stderr, row.says) {
				test.Errorf("describe exited %d saying\n%s\nwant %d saying %q", ran.exit, ran.stderr, row.exit, row.says)
			}
			if install := declaredInstall(test, ran); install != nil {
				test.Errorf("the Declaration holds the install %+v", install)
			}
		})
	}
}
