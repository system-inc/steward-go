package release

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

// The two commits ShippedChanged compares: the last release's, tagged v0.2.1, and HEAD's.
var (
	shippedReleasedCommit = fakeCommitID("shipped released")
	shippedHeadCommit     = fakeCommitID("shipped head")
)

// shippedFiles are a small workspace's files: a command reaching a package of its own module, which reaches a package
// of a second module the workspace uses and embeds a directory of templates, beside a test and a package nothing reaches.
// The second module replaces a module with a directory outside the workspace's modules, whose package it imports, and
// the workspace vendors a module from outside.
func shippedFiles() map[string]string {
	return map[string]string{
		"go.mod":  "module example.com/tool\n\ngo 1.27\n",
		"go.work": "go 1.27\n\nuse (\n\t.\n\t./libraries/shared // the shared module\n)\n",
		"command/tool/main.go": "package main\n\nimport (\n\t\"fmt\"\n\n\t\"example.com/tool/internal/core\"\n)\n\n" +
			"func main() { fmt.Println(core.Run()) }\n",
		"internal/core/core.go": "package core\n\nimport (\n\t\"embed\"\n\n\t\"example.com/shared/text\"\n)\n\n" +
			"//go:embed all:templates\nvar templates embed.FS\n\nfunc Run() string { return text.Greeting() }\n",
		"internal/core/core_test.go":          "package core\n",
		"internal/core/templates/page.html":   "<p>hello</p>\n",
		"internal/unshipped/helper.go":        "package unshipped\n",
		"libraries/shared/go.mod":             sharedGoMod,
		"libraries/shared/text/text.go":       "package text\n\nimport \"example.com/forked/words\"\n\nfunc Greeting() string { return words.Hello() }\n",
		"libraries/shared/unreached/other.go": "package unreached\n",
		"third_party/forked/go.mod":           "module example.com/forked\n\ngo 1.27\n",
		"third_party/forked/words/words.go":   "package words\n\nfunc Hello() string { return \"hello\" }\n",
		"third_party/forked/unreached/far.go": "package unreached\n",
		"vendor/modules.txt":                  "# example.com/outside v1.0.0\n## explicit\nexample.com/outside\n",
		"vendor/example.com/outside/out.go":   "package outside\n",
		"scripts/build.sh":                    "#!/bin/sh\n",
		".github/workflows/release.yml":       "go-version: go1.27.4\n",
	}
}

// sharedGoMod is the workspace's second module, which replaces a module with a directory beside the workspace's.
const sharedGoMod = "module example.com/shared\n\ngo 1.27\n\nrequire example.com/forked v1.0.0\n\nreplace example.com/forked => ../../third_party/forked\n"

// shippedRepository is a repository whose HEAD is one commit after the release v0.2.1, each commit holding files and,
// for each path in gitlinks, a submodule at that commit.
func shippedRepository(released fakeTree, head fakeTree) *fakeRepository {
	return &fakeRepository{
		commits:  map[string]fakeTree{shippedReleasedCommit: released, shippedHeadCommit: head},
		head:     shippedHeadCommit,
		history:  []string{shippedHeadCommit, shippedReleasedCommit},
		subjects: []string{"Merge pull request #2 from example/change", "Merge pull request #1 from example/first"},
		tags:     []fakeTag{{name: "v0.2.1", commit: shippedReleasedCommit, annotated: fakeObject("tag", "v0.2.1")}},
	}
}

// shippedChange is shippedFiles at the release and, at HEAD, with change made: a path to its new content, or to
// empty to remove it.
func shippedChange(change map[string]string) *fakeRepository {
	head := shippedFiles()
	for file, content := range change {
		if content == "" {
			delete(head, file)
			continue
		}
		head[file] = content
	}
	return shippedRepository(fakeTree{files: shippedFiles()}, fakeTree{files: head})
}

// goVersionPin is the Go a workflow names on its go-version line.
var goVersionPin = Pin{File: ".github/workflows/release.yml", What: "the Go it's built with", Read: func(contents string) string {
	for line := range strings.SplitSeq(contents, "\n") {
		if version, found := strings.CutPrefix(line, "go-version: "); found {
			return version
		}
	}
	return ""
}}

// toolShipped is the workspace's tool, built from its command.
var toolShipped = Shipped{Name: "tool", Commands: []string{"command/tool"}}

func TestShippedChangedByWhatTheCommandReaches(t *testing.T) {
	cases := []struct {
		name   string
		change map[string]string
		// because is the input named as changed, empty when nothing shipped changed.
		because string
	}{
		{"a package the command imports", map[string]string{"internal/core/core.go": strings.Replace(shippedFiles()["internal/core/core.go"], "Run()", "Run ()", 1)}, "internal/core"},
		{"a file added beside a package the command imports", map[string]string{"internal/core/extra.go": "package core\n"}, "internal/core"},
		{"a package of the workspace's other module", map[string]string{"libraries/shared/text/text.go": "package text\n\nfunc Greeting() string { return \"hi\" }\n"}, "libraries/shared/text"},
		{"the command itself", map[string]string{"command/tool/main.go": shippedFiles()["command/tool/main.go"] + "\n// a comment a build still reads\n"}, "command/tool"},
		{"an embedded file", map[string]string{"internal/core/templates/page.html": "<p>changed</p>\n"}, "internal/core"},
		{"an embedded file added", map[string]string{"internal/core/templates/other.html": "<p>new</p>\n"}, "internal/core"},
		{"go.mod", map[string]string{"go.mod": "module example.com/tool\n\ngo 1.27\n\nrequire example.com/outside v1.0.0\n"}, "go.mod"},
		{"go.sum appearing", map[string]string{"go.sum": "example.com/outside v1.0.0 h1:abc=\n"}, "go.sum"},
		{"go.work", map[string]string{"go.work": "go 1.27\n\nuse .\n"}, "go.work"},
		{"the other module's go.mod", map[string]string{"libraries/shared/go.mod": sharedGoMod + "\nrequire example.com/outside v1.2.0\n"}, "libraries/shared/go.mod"},
		{"the other module's go.sum appearing", map[string]string{"libraries/shared/go.sum": "example.com/outside v1.2.0 h1:abc=\n"}, "libraries/shared/go.sum"},
		{"a package of a replace target the command imports", map[string]string{"third_party/forked/words/words.go": "package words\n\nfunc Hello() string { return \"hi\" }\n"}, "third_party/forked/words"},
		{"a replace target's go.mod", map[string]string{"third_party/forked/go.mod": "module example.com/forked\n\ngo 1.27\n\nrequire example.com/outside v1.0.0\n"}, "third_party/forked/go.mod"},
		{"a vendored file", map[string]string{"vendor/example.com/outside/out.go": "package outside\n\nfunc Out() {}\n"}, "vendor"},
		{"a vendored file removed", map[string]string{"vendor/example.com/outside/out.go": ""}, "vendor"},
		{"a test beside a package the command imports", map[string]string{"internal/core/core_test.go": "package core\n\n// a test changed\n"}, ""},
		{"a test added beside the command", map[string]string{"command/tool/main_test.go": "package main\n"}, ""},
		{"a package nothing reaches", map[string]string{"internal/unshipped/helper.go": "package unshipped\n\nfunc Help() {}\n"}, ""},
		{"a package of a replace target nothing reaches", map[string]string{"third_party/forked/unreached/far.go": "package unreached\n\nfunc Far() {}\n"}, ""},
		{"a package of the other module nothing reaches", map[string]string{"libraries/shared/unreached/other.go": "package unreached\n\nfunc Other() {}\n"}, ""},
		{"a script the tool doesn't name", map[string]string{"scripts/build.sh": "#!/bin/sh\nset -eu\n"}, ""},
		{"nothing", nil, ""},
	}
	for _, tested := range cases {
		t.Run(tested.name, func(t *testing.T) {
			repository := shippedChange(tested.change)
			changes, failure := ShippedChanged(repository.git, seriesVersioning, []Shipped{toolShipped})
			if failure != nil {
				t.Fatal(failure)
			}
			if changes.Since.Tag != "v0.2.1" || changes.Since.Commit != shippedReleasedCommit || changes.Head != shippedHeadCommit {
				t.Errorf("compared %s (%s) with %s, want v0.2.1's commit with HEAD", changes.Since.Tag, changes.Since.Commit, changes.Head)
			}
			if tested.because == "" {
				if len(changes.Changed) > 0 {
					t.Errorf("changed %q because %q, want nothing changed", changes.Changed, changes.Because)
				}
				if changes.Line() != "shipped unchanged" {
					t.Errorf("the line is %q, want shipped unchanged", changes.Line())
				}
				return
			}
			if want := []string{"tool by " + tested.because}; !slices.Equal(changes.Changed, []string{"tool"}) || !slices.Equal(changes.Because, want) {
				t.Errorf("changed %q because %q, want tool because %q", changes.Changed, changes.Because, want)
			}
			if changes.Line() != "shipped changed: tool" {
				t.Errorf("the line is %q, want shipped changed: tool", changes.Line())
			}
		})
	}
}

func TestShippedChangedNamesEachThingInTheOrderDeclared(t *testing.T) {
	repository := shippedChange(map[string]string{"scripts/build.sh": "#!/bin/sh\nset -eu\n", "internal/core/core.go": "package core\n"})
	shipped := []Shipped{
		{Name: "unchanged", Paths: []string{"internal/unshipped"}},
		toolShipped,
		{Name: "script", Paths: []string{"scripts"}},
	}
	changes, failure := ShippedChanged(repository.git, seriesVersioning, shipped)
	if failure != nil {
		t.Fatal(failure)
	}
	if want := []string{"tool", "script"}; !slices.Equal(changes.Changed, want) {
		t.Errorf("changed %q, want %q", changes.Changed, want)
	}
	if want := []string{"tool by internal/core", "script by scripts"}; !slices.Equal(changes.Because, want) {
		t.Errorf("because %q, want %q", changes.Because, want)
	}
	said := changes.Said()
	if !strings.HasPrefix(said, shortCommit(shippedHeadCommit)+" compared with v0.2.1 ("+shortCommit(shippedReleasedCommit)+"): tool by internal/core; script by scripts") {
		t.Errorf("it said %q, want it to name both commits and why each changed", said)
	}
}

func TestShippedChangedByAPin(t *testing.T) {
	shipped := []Shipped{{Name: "tool", Commands: toolShipped.Commands, Pins: []Pin{goVersionPin}}}

	same := shippedChange(map[string]string{".github/workflows/release.yml": "name: release\ngo-version: go1.27.4\n"})
	if changes, failure := ShippedChanged(same.git, seriesVersioning, shipped); failure != nil || len(changes.Changed) > 0 {
		t.Errorf("a workflow that changed but names the same Go answers %q, %v, want nothing changed", changes.Because, failure)
	}

	other := shippedChange(map[string]string{".github/workflows/release.yml": "go-version: go1.27.5\n"})
	changes, failure := ShippedChanged(other.git, seriesVersioning, shipped)
	if failure != nil {
		t.Fatal(failure)
	}
	if want := []string{"tool by the Go it's built with (.github/workflows/release.yml)"}; !slices.Equal(changes.Because, want) {
		t.Errorf("because %q, want %q", changes.Because, want)
	}

	// A release that named no Go was built with one nobody can say, so it can't be shown the same.
	unnamed := shippedRepository(fakeTree{files: shippedFiles()}, fakeTree{files: shippedFiles()})
	unnamed.commits[shippedReleasedCommit].files[".github/workflows/release.yml"] = "name: release\n"
	if changes, failure := ShippedChanged(unnamed.git, seriesVersioning, shipped); failure != nil || len(changes.Changed) != 1 {
		t.Errorf("a pin the release didn't name answers %q, %v, want it changed", changes.Because, failure)
	}

	whole := []Shipped{{Name: "schema", Pins: []Pin{{File: "scripts/build.sh", What: "the build script"}}}}
	scripted := shippedChange(map[string]string{"scripts/build.sh": "#!/bin/sh\nset -eu\n"})
	if changes, failure := ShippedChanged(scripted.git, seriesVersioning, whole); failure != nil || !slices.Equal(changes.Because, []string{"schema by the build script (scripts/build.sh)"}) {
		t.Errorf("a pin with no Read answers %q, %v, want the whole file compared", changes.Because, failure)
	}
}

func TestShippedChangedRefusesAPinHeadDoesNotName(t *testing.T) {
	shipped := []Shipped{{Name: "tool", Commands: toolShipped.Commands, Pins: []Pin{goVersionPin}}}
	for name, change := range map[string]map[string]string{
		"a workflow naming no Go": {".github/workflows/release.yml": "name: release\n"},
		"no workflow":             {".github/workflows/release.yml": ""},
	} {
		repository := shippedChange(change)
		changes, failure := ShippedChanged(repository.git, seriesVersioning, shipped)
		if failure == nil || !strings.Contains(failure.Error(), ".github/workflows/release.yml at "+shortCommit(shippedHeadCommit)+" doesn't name the Go it's built with") {
			t.Errorf("%s answers %+v, %v, want it refused", name, changes, failure)
		}
	}
}

func TestShippedChangedComparesAPathInsideASubmoduleByItsCommit(t *testing.T) {
	released := fakeTree{files: shippedFiles(), gitlinks: map[string]string{"vendor/engine": fakeCommitID("engine one")}}
	shipped := []Shipped{{Name: "engine", Paths: []string{"vendor/engine/build/make.sh"}}}

	same := shippedRepository(released, fakeTree{files: shippedFiles(), gitlinks: map[string]string{"vendor/engine": fakeCommitID("engine one")}})
	if changes, failure := ShippedChanged(same.git, seriesVersioning, shipped); failure != nil || len(changes.Changed) > 0 {
		t.Errorf("a submodule at the same commit answers %q, %v, want nothing changed", changes.Because, failure)
	}

	moved := shippedRepository(released, fakeTree{files: shippedFiles(), gitlinks: map[string]string{"vendor/engine": fakeCommitID("engine two")}})
	changes, failure := ShippedChanged(moved.git, seriesVersioning, shipped)
	if failure != nil {
		t.Fatal(failure)
	}
	if want := []string{"engine by vendor/engine/build/make.sh"}; !slices.Equal(changes.Because, want) {
		t.Errorf("a submodule at another commit answers %q, want %q", changes.Because, want)
	}
}

func TestShippedChangedReadsAPathMissingFromBothAsTheSame(t *testing.T) {
	// The directory that would hold the path changes, and the path is in neither commit.
	shipped := []Shipped{{Name: "script", Paths: []string{"scripts/missing.sh"}}}
	repository := shippedChange(map[string]string{"scripts/build.sh": "#!/bin/sh\nset -eu\n"})
	if changes, failure := ShippedChanged(repository.git, seriesVersioning, shipped); failure != nil || len(changes.Changed) > 0 {
		t.Errorf("a path in neither commit answers %q, %v, want nothing changed", changes.Because, failure)
	}
}

func TestShippedChangedWithNoReleaseChangedEverything(t *testing.T) {
	repository := shippedChange(nil)
	repository.tags = []fakeTag{{name: "v0.2.9", commit: fakeCommitID("elsewhere")}}
	shipped := []Shipped{toolShipped, {Name: "script", Paths: []string{"scripts"}}}
	changes, failure := ShippedChanged(repository.git, seriesVersioning, shipped)
	if failure != nil {
		t.Fatal(failure)
	}
	if want := []string{"tool", "script"}; !slices.Equal(changes.Changed, want) || changes.Since.Tag != "" {
		t.Errorf("with no release in the history, changed %q since %q, want %q since none", changes.Changed, changes.Since.Tag, want)
	}
	want := "compared with no release: no release tag is in HEAD's history, so everything ships. v0.2.9 is on no commit of HEAD's history"
	if said := changes.Said(); said != want {
		t.Errorf("it said %q, want %q", said, want)
	}
}

func TestShippedChangedRefusesNothingShipped(t *testing.T) {
	repository := shippedChange(nil)
	if changes, failure := ShippedChanged(repository.git, seriesVersioning, nil); failure == nil || !strings.Contains(failure.Error(), "ships at least one thing") {
		t.Errorf("nothing shipped answers %+v, %v, want it refused", changes, failure)
	}
}

func TestShippedChangedRefusesAShallowCheckout(t *testing.T) {
	repository := shippedChange(nil)
	repository.shallow = true
	if changes, failure := ShippedChanged(repository.git, seriesVersioning, []Shipped{toolShipped}); failure == nil || !strings.Contains(failure.Error(), "shallow") {
		t.Errorf("a shallow checkout answers %+v, %v, want it refused", changes, failure)
	}
}

func TestShippedChangedFollowsTheWorkspacesReplace(t *testing.T) {
	// The workspace's go.work replaces the module instead of the second module's go.mod.
	files := shippedFiles()
	files["libraries/shared/go.mod"] = "module example.com/shared\n\ngo 1.27\n\nrequire example.com/forked v1.0.0\n"
	files["go.work"] += "\nreplace example.com/forked v1.0.0 => ./third_party/forked\n"
	head := maps.Clone(files)
	head["third_party/forked/words/words.go"] = "package words\n\nfunc Hello() string { return \"hi\" }\n"
	repository := shippedRepository(fakeTree{files: files}, fakeTree{files: head})
	changes, failure := ShippedChanged(repository.git, seriesVersioning, []Shipped{toolShipped})
	if failure != nil {
		t.Fatal(failure)
	}
	if want := []string{"tool by third_party/forked/words"}; !slices.Equal(changes.Because, want) {
		t.Errorf("a package the workspace's replace serves answers %q, want %q", changes.Because, want)
	}
}

func TestShippedChangedCountsAReplaceOutsideTheTreeAsChanged(t *testing.T) {
	// A directory outside the checkout is in neither commit, so nothing shows it the same.
	files := shippedFiles()
	files["libraries/shared/go.mod"] = strings.Replace(sharedGoMod, "../../third_party/forked", "../../../forked", 1)
	repository := shippedRepository(fakeTree{files: files}, fakeTree{files: maps.Clone(files)})
	changes, failure := ShippedChanged(repository.git, seriesVersioning, []Shipped{toolShipped})
	if failure != nil {
		t.Fatal(failure)
	}
	if want := []string{"tool by ../forked, a replace outside the tree"}; !slices.Equal(changes.Because, want) {
		t.Errorf("a replace outside the tree answers %q, want %q", changes.Because, want)
	}
}

func TestLocalReplacesReadsBothForms(t *testing.T) {
	goMod := strings.Join([]string{
		"module example.com/tool",
		"",
		"// replace example.com/commented => ./commented",
		"replace example.com/single => ./single // one line",
		"replace example.com/versioned v1.2.0 => ../versioned",
		"replace example.com/remote => example.com/fork v1.0.0",
		"replace (",
		"\texample.com/inside => ./inside/",
		"\t\"example.com/quoted\" => \"./quoted\"",
		"\texample.com/elsewhere v0.1.0 => example.com/elsewhere v0.2.0",
		"\texample.com/rooted => /opt/rooted",
		"\texample.com/here => .",
		")",
		"require example.com/single v1.0.0",
	}, "\n")
	want := []localReplace{
		{modulePath: "example.com/single", target: "./single"},
		{modulePath: "example.com/versioned", target: "../versioned"},
		{modulePath: "example.com/inside", target: "./inside/"},
		{modulePath: "example.com/quoted", target: "./quoted"},
		{modulePath: "example.com/rooted", target: "/opt/rooted"},
		{modulePath: "example.com/here", target: "."},
	}
	if got := localReplaces(goMod); !slices.Equal(got, want) {
		t.Errorf("localReplaces is %+v, want %+v", got, want)
	}
}

func TestModulePathReadsTheModuleLine(t *testing.T) {
	cases := map[string]string{
		"module example.com/tool\n\ngo 1.27\n":               "example.com/tool",
		"// a module\nmodule example.com/tool // the tool\n": "example.com/tool",
		"module \"example.com/quoted\"\n":                    "example.com/quoted",
		"  module   example.com/spaced  \r\n":                "example.com/spaced",
		"go 1.27\n\nrequire example.com/outside v1.0.0\n":    "",
		"module\n": "",
		"// module example.com/commented\ngo 1.27\n": "",
		"module example.com/one example.com/two\n":   "",
		"": "",
		"require example.com/module v1.0.0 // module example\n": "",
	}
	for goMod, want := range cases {
		if got := ModulePath(goMod); got != want {
			t.Errorf("ModulePath(%q) is %q, want %q", goMod, got, want)
		}
	}
}

func TestWorkspaceUsesReadsBothForms(t *testing.T) {
	goWork := strings.Join([]string{
		"go 1.27",
		"",
		"// use ./commented",
		"use ./single // one line",
		"use \"./quoted\"",
		"use (",
		"\t.",
		"\t./libraries/shared/ // trailing slash",
		"\t// ./inside a comment",
		"\t\"./libraries/quoted\"",
		"",
		"\tlibraries/bare",
		")",
		"toolchain go1.27.4",
		"replace example.com/outside => ./outside",
	}, "\n")
	want := []string{"single", "quoted", ".", "libraries/shared", "libraries/quoted", "libraries/bare"}
	if got := WorkspaceUses(goWork); !slices.Equal(got, want) {
		t.Errorf("WorkspaceUses is %q, want %q", got, want)
	}
	if got := WorkspaceUses("go 1.27\n"); len(got) != 0 {
		t.Errorf("a workspace with no use lines uses %q, want nothing", got)
	}
}
