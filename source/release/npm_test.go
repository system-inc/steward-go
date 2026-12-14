package release

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/system-inc/steward-go/source/steward"
)

// npmFixture is the npm side of a small release: a scope, a dispatcher named tool installing two commands, and a
// license every package carries.
func npmFixture() Npm {
	return Npm{
		Scope:            "@example",
		Name:             "tool",
		Commands:         []string{"t", "tool"},
		Description:      "A tool.",
		License:          "MIT",
		Author:           "Example",
		Repository:       "git+https://github.com/example/tool.git",
		OverrideVariable: "TOOL_BINARY",
		Files:            []string{"LICENSE"},
		Output:           "dist/npm",
	}
}

// npmBuilt is a cross-build of two targets whose names npm spells otherwise than Go: windows is win32 and amd64 is x64.
var npmBuilt = Built{
	Version: "1.2.3",
	Commit:  fakeCommitID("npm"),
	Output:  "dist/binaries",
	Binaries: []BuiltBinary{
		{Target: Target{OperatingSystem: "darwin", Architecture: "arm64"}, Name: "tool-darwin-arm64"},
		{Target: Target{OperatingSystem: "windows", Architecture: "amd64"}, Name: "tool-windows-amd64.exe"},
	},
}

// npmBinaries are what the fixture's build wrote for each binary.
var npmBinaries = map[string]string{
	"tool-darwin-arm64":      "a darwin binary\n",
	"tool-windows-amd64.exe": "a windows binary\n",
}

// npmBuildSums is the build's SHA256SUMS of npmBinaries, as the Sums step writes it beside them.
func npmBuildSums() string {
	return sha256Hex(npmBinaries["tool-darwin-arm64"]) + "  tool-darwin-arm64\n" +
		sha256Hex(npmBinaries["tool-windows-amd64.exe"]) + "  tool-windows-amd64.exe\n"
}

// npmRoot is a project's root holding the build's binaries, their SHA256SUMS and the license.
func npmRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	binaries := filepath.Join(root, "dist", "binaries")
	if failure := os.MkdirAll(binaries, 0o755); failure != nil {
		t.Fatal(failure)
	}
	for name, content := range npmBinaries {
		if failure := os.WriteFile(filepath.Join(binaries, name), []byte(content), 0o755); failure != nil {
			t.Fatal(failure)
		}
	}
	if failure := os.WriteFile(filepath.Join(binaries, SumsFileName), []byte(npmBuildSums()), 0o644); failure != nil {
		t.Fatal(failure)
	}
	if failure := os.WriteFile(filepath.Join(root, "LICENSE"), []byte("the license\n"), 0o644); failure != nil {
		t.Fatal(failure)
	}
	return root
}

// npmPackTools answers npm pack as npm would, writing a tarball named from the package's manifest, and fails the test
// on anything else.
func npmPackTools(t *testing.T) *fakeTools {
	return &fakeTools{answer: func(command steward.ToolCommand, _ string) fakeAnswer {
		program := strings.TrimPrefix(command.Path, "/fake/bin/")
		if program != "npm" || len(command.Arguments) == 0 || command.Arguments[0] != "pack" {
			t.Errorf("packing ran something npm pack doesn't answer: %s %s", program, strings.Join(command.Arguments, " "))
			return fakeAnswer{exit: 127}
		}
		manifest, failure := os.ReadFile(filepath.Join(command.Directory, command.Arguments[1], "package.json"))
		if failure != nil {
			return fakeAnswer{exit: 1, said: "npm ERR! no package.json"}
		}
		var named struct{ Name, Version string }
		if failure := json.Unmarshal(manifest, &named); failure != nil {
			return fakeAnswer{exit: 1, said: "npm ERR! the package.json doesn't read"}
		}
		tarball := strings.ReplaceAll(strings.TrimPrefix(named.Name, "@"), "/", "-") + "-" + named.Version + ".tgz"
		if failure := os.WriteFile(filepath.Join(command.Directory, argumentAfter(command.Arguments, "--pack-destination"), tarball), manifest, 0o644); failure != nil {
			t.Errorf("the fake npm couldn't write its tarball: %v", failure)
		}
		return fakeAnswer{output: fmt.Sprintf(`[{"filename": %q}]`, tarball)}
	}}
}

// packFixture packs the fixture in a fresh root as a release step, and answers the root, the tools, what packed and
// the run.
func packFixture(t *testing.T) (string, *fakeTools, Packages, ran) {
	t.Helper()
	root := npmRoot(t)
	tools := npmPackTools(t)
	var packages Packages
	result := inStep(t, root, tools, nil, nil, func(stepContext *steward.Context) error {
		packed, failure := PackNpm(stepContext, npmFixture(), Build{Binary: "tool"}, npmBuilt)
		packages = packed
		return failure
	})
	if result.exit != 0 {
		t.Fatalf("packing exits %d, want 0: %v\n%s", result.exit, result.failures(), result.errors)
	}
	return root, tools, packages, result
}

// npmManifest reads a staged package's package.json.
func npmManifest(t *testing.T, root string, directory string) map[string]any {
	t.Helper()
	content, failure := os.ReadFile(filepath.Join(root, "dist", "npm", directory, "package.json"))
	if failure != nil {
		t.Fatal(failure)
	}
	manifest := map[string]any{}
	if failure := json.Unmarshal(content, &manifest); failure != nil {
		t.Fatalf("%s/package.json doesn't read: %v", directory, failure)
	}
	return manifest
}

// asJSON spells a value as JSON, so manifests read back as any compare with what a test writes plainly.
func asJSON(t *testing.T, value any) string {
	t.Helper()
	encoded, failure := json.Marshal(value)
	if failure != nil {
		t.Fatal(failure)
	}
	return string(encoded)
}

func TestPackNpmStagesAPackageForEachPlatform(t *testing.T) {
	root, _, packages, _ := packFixture(t)
	for _, platform := range []struct {
		directory   string
		name        string
		os          string
		cpu         string
		binary      string
		builtBinary string
		otherBinary string
	}{
		{"tool-darwin-arm64", "@example/tool-darwin-arm64", "darwin", "arm64", "bin/tool", "tool-darwin-arm64", "bin/tool.exe"},
		{"tool-win32-x64", "@example/tool-win32-x64", "win32", "x64", "bin/tool.exe", "tool-windows-amd64.exe", "bin/tool"},
	} {
		manifest := npmManifest(t, root, platform.directory)
		want := map[string]any{
			"name":    platform.name,
			"version": "1.2.3",
			"os":      []string{platform.os},
			"cpu":     []string{platform.cpu},
			"files":   []string{"bin/", "LICENSE"},
		}
		for field, value := range want {
			if got := asJSON(t, manifest[field]); got != asJSON(t, value) {
				t.Errorf("%s's %s is %s, want %s", platform.directory, field, got, asJSON(t, value))
			}
		}
		// A platform package installs no command: only the dispatcher's launcher does, after checking the binary.
		if command, set := manifest["bin"]; set {
			t.Errorf("%s's manifest names bin %v, want none", platform.directory, command)
		}
		staged, failure := os.ReadFile(filepath.Join(root, "dist", "npm", platform.directory, filepath.FromSlash(platform.binary)))
		if failure != nil {
			t.Errorf("%s has no %s: %v", platform.directory, platform.binary, failure)
		} else if string(staged) != npmBinaries[platform.builtBinary] {
			t.Errorf("%s's %s holds %q, want the build's %s", platform.directory, platform.binary, staged, platform.builtBinary)
		}
		if _, failure := os.Stat(filepath.Join(root, "dist", "npm", platform.directory, filepath.FromSlash(platform.otherBinary))); failure == nil {
			t.Errorf("%s holds %s, which is another platform's spelling of the binary", platform.directory, platform.otherBinary)
		}
		if license, failure := os.ReadFile(filepath.Join(root, "dist", "npm", platform.directory, "LICENSE")); failure != nil || string(license) != "the license\n" {
			t.Errorf("%s's LICENSE is %q, %v, want the project's", platform.directory, license, failure)
		}
	}
	wantPlatforms := []StagedPackage{
		{Name: "@example/tool-darwin-arm64", Directory: "dist/npm/tool-darwin-arm64", Tarball: "dist/npm/example-tool-darwin-arm64-1.2.3.tgz"},
		{Name: "@example/tool-win32-x64", Directory: "dist/npm/tool-win32-x64", Tarball: "dist/npm/example-tool-win32-x64-1.2.3.tgz"},
	}
	if !slices.Equal(packages.Platforms, wantPlatforms) {
		t.Errorf("the platforms packed are %v, want %v", packages.Platforms, wantPlatforms)
	}
	if packages.Version != "1.2.3" {
		t.Errorf("the packages carry version %q, want 1.2.3", packages.Version)
	}
}

func TestPackNpmStagesADispatcherPinningEveryPlatform(t *testing.T) {
	root, _, packages, _ := packFixture(t)
	manifest := npmManifest(t, root, "tool")
	want := map[string]any{
		"name":    "@example/tool",
		"version": "1.2.3",
		// Pinned exactly, never a range, so the dispatcher can't pair with another release's binary.
		"optionalDependencies": map[string]string{"@example/tool-darwin-arm64": "1.2.3", "@example/tool-win32-x64": "1.2.3"},
		"bin":                  map[string]string{"t": "bin/tool", "tool": "bin/tool"},
		"files":                []string{"bin/", SumsFileName, "LICENSE"},
	}
	for field, value := range want {
		if got := asJSON(t, manifest[field]); got != asJSON(t, value) {
			t.Errorf("the dispatcher's %s is %s, want %s", field, got, asJSON(t, value))
		}
	}
	sums, failure := os.ReadFile(filepath.Join(root, "dist", "npm", "tool", SumsFileName))
	if failure != nil {
		t.Fatal(failure)
	}
	// The darwin path sorts first byte by byte, and each names the binary as the launcher finds it under node_modules.
	wantSums := sha256Hex(npmBinaries["tool-darwin-arm64"]) + "  tool-darwin-arm64/bin/tool\n" +
		sha256Hex(npmBinaries["tool-windows-amd64.exe"]) + "  tool-win32-x64/bin/tool.exe\n"
	if string(sums) != wantSums {
		t.Errorf("the dispatcher's %s is\n%s\nwant\n%s", SumsFileName, sums, wantSums)
	}
	launcher, failure := os.ReadFile(filepath.Join(root, "dist", "npm", "tool", "bin", "tool"))
	if failure != nil {
		t.Fatal(failure)
	}
	if string(launcher) != Launcher(npmFixture(), "tool") {
		t.Error("the dispatcher's bin/tool isn't the launcher for the fixture")
	}
	if information, failure := os.Stat(filepath.Join(root, "dist", "npm", "tool", "bin", "tool")); failure != nil || information.Mode().Perm()&0o111 == 0 {
		t.Errorf("the launcher isn't executable: %v", failure)
	}
	wantDispatcher := StagedPackage{Name: "@example/tool", Directory: "dist/npm/tool", Tarball: "dist/npm/example-tool-1.2.3.tgz"}
	if packages.Dispatcher != wantDispatcher {
		t.Errorf("the dispatcher packed is %v, want %v", packages.Dispatcher, wantDispatcher)
	}
}

func TestPackNpmStagesAnUnscopedDispatcherBesideScopedPlatforms(t *testing.T) {
	root := npmRoot(t)
	npm := npmFixture()
	npm.DispatcherUnscoped = true
	var packages Packages
	result := inStep(t, root, npmPackTools(t), nil, nil, func(stepContext *steward.Context) error {
		packed, failure := PackNpm(stepContext, npm, Build{Binary: "tool"}, npmBuilt)
		packages = packed
		return failure
	})
	if result.exit != 0 {
		t.Fatalf("packing an unscoped dispatcher exits %d, want 0: %v\n%s", result.exit, result.failures(), result.errors)
	}
	manifest := npmManifest(t, root, "tool")
	want := map[string]any{
		"name": "tool",
		// The platforms keep the scope, and the dispatcher pins them by their scoped names.
		"optionalDependencies": map[string]string{"@example/tool-darwin-arm64": "1.2.3", "@example/tool-win32-x64": "1.2.3"},
	}
	for field, value := range want {
		if got := asJSON(t, manifest[field]); got != asJSON(t, value) {
			t.Errorf("the unscoped dispatcher's %s is %s, want %s", field, got, asJSON(t, value))
		}
	}
	for _, platform := range []string{"tool-darwin-arm64", "tool-win32-x64"} {
		if got := npmManifest(t, root, platform)["name"]; got != "@example/"+platform {
			t.Errorf("%s's name is %v, want @example/%s", platform, got, platform)
		}
	}
	wantDispatcher := StagedPackage{Name: "tool", Directory: "dist/npm/tool", Tarball: "dist/npm/tool-1.2.3.tgz"}
	if packages.Dispatcher != wantDispatcher {
		t.Errorf("the dispatcher packed is %v, want %v", packages.Dispatcher, wantDispatcher)
	}
	// The launcher finds the platform package by its scoped name and reads the sums by the name without the scope, so
	// it is the same launcher a scoped dispatcher carries.
	launcher, failure := os.ReadFile(filepath.Join(root, "dist", "npm", "tool", "bin", "tool"))
	if failure != nil {
		t.Fatal(failure)
	}
	if string(launcher) != Launcher(npmFixture(), "tool") {
		t.Error("the unscoped dispatcher's launcher isn't the scoped dispatcher's")
	}
}

func TestPackNpmPacksEachPackageOnceAndRecordsItsTarball(t *testing.T) {
	_, tools, _, result := packFixture(t)
	wantPacks := []string{
		"npm pack ./dist/npm/tool-darwin-arm64 --pack-destination ./dist/npm --json",
		"npm pack ./dist/npm/tool-win32-x64 --pack-destination ./dist/npm --json",
		"npm pack ./dist/npm/tool --pack-destination ./dist/npm --json",
	}
	if got := tools.commands(); !slices.Equal(got, wantPacks) {
		t.Errorf("ran\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(wantPacks, "\n"))
	}
	wantArtifacts := []string{
		"Work example-tool-darwin-arm64-1.2.3.tgz -",
		"Work example-tool-win32-x64-1.2.3.tgz -",
		"Work example-tool-1.2.3.tgz -",
	}
	if got := result.artifacts(); !slices.Equal(got, wantArtifacts) {
		t.Errorf("artifacts\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(wantArtifacts, "\n"))
	}
}

func TestPackNpmStopsAtTheFirstPackageNpmCantPack(t *testing.T) {
	root := npmRoot(t)
	packing := npmPackTools(t)
	// Only the first platform fails, so a pack that carried on past it would show as a second command and artifacts.
	tools := &fakeTools{answer: func(command steward.ToolCommand, input string) fakeAnswer {
		if strings.HasSuffix(argumentAfter(command.Arguments, "pack"), "/tool-darwin-arm64") {
			return fakeAnswer{exit: 1, said: "npm ERR! code EACCES"}
		}
		return packing.answer(command, input)
	}}
	result := inStep(t, root, tools, nil, nil, func(stepContext *steward.Context) error {
		_, failure := PackNpm(stepContext, npmFixture(), Build{Binary: "tool"}, npmBuilt)
		return failure
	})
	if result.exit != 1 || !slices.Equal(result.steps(), []string{"Work Failed"}) {
		t.Fatalf("npm that can't pack exits %d with %v, want 1 with Work Failed", result.exit, result.steps())
	}
	if failures := result.failures(); !slices.Equal(failures, []string{"npm pack couldn't pack @example/tool-darwin-arm64 | npm ERR! code EACCES"}) {
		t.Errorf("failures %v, want one naming the package and what npm said", failures)
	}
	if got := tools.commands(); len(got) != 1 {
		t.Errorf("ran %v, want only the pack that failed", got)
	}
	if len(result.artifacts()) > 0 {
		t.Errorf("a failed pack recorded %v, want no artifact", result.artifacts())
	}
}

func TestCheckPackagesNamesWhatTheLauncherWouldRefuse(t *testing.T) {
	root, _, packages, _ := packFixture(t)
	if differing, failure := CheckPackages(root, npmFixture(), Build{Binary: "tool"}, npmBuilt, packages); failure != nil || differing != nil {
		t.Fatalf("CheckPackages of what PackNpm staged answered %v and %v, want nothing", differing, failure)
	}

	binary := filepath.Join(root, "dist", "npm", "tool-darwin-arm64", "bin", "tool")
	original, failure := os.ReadFile(binary)
	if failure != nil {
		t.Fatal(failure)
	}
	flipped := slices.Clone(original)
	flipped[len(flipped)/2] ^= 1
	if failure := os.WriteFile(binary, flipped, 0o755); failure != nil {
		t.Fatal(failure)
	}
	differing, failure := CheckPackages(root, npmFixture(), Build{Binary: "tool"}, npmBuilt, packages)
	if failure != nil {
		t.Fatal(failure)
	}
	want := []string{"tool-darwin-arm64/bin/tool is " + sha256Hex(string(flipped)) + ", and the list sums it as " + sha256Hex(string(original))}
	if !slices.Equal(differing, want) {
		t.Errorf("CheckPackages of a flipped byte answered %v, want %v", differing, want)
	}

	if failure := os.WriteFile(binary, original, 0o755); failure != nil {
		t.Fatal(failure)
	}
	// npm publishes all of bin/, so a file the sums don't name would reach every install unchecked.
	if failure := os.WriteFile(filepath.Join(root, "dist", "npm", "tool-win32-x64", "bin", "helper.dll"), []byte("unlisted\n"), 0o755); failure != nil {
		t.Fatal(failure)
	}
	differing, failure = CheckPackages(root, npmFixture(), Build{Binary: "tool"}, npmBuilt, packages)
	if failure != nil {
		t.Fatal(failure)
	}
	want = []string{"tool-win32-x64/bin/helper.dll ships, and the dispatcher's SHA256SUMS doesn't name it"}
	if !slices.Equal(differing, want) {
		t.Errorf("CheckPackages of an extra file answered %v, want %v", differing, want)
	}
}

func TestPackNpmHoldsTheBinariesToTheBuildsSums(t *testing.T) {
	// A binary changed after the Sums step wrote its list, by a step composed between or anything else, is not what the
	// two builders agreed on or what the page lists, though its staged copy would agree with a list made from itself.
	root := npmRoot(t)
	changed := "a darwin binary, changed\n"
	if failure := os.WriteFile(filepath.Join(root, "dist", "binaries", "tool-darwin-arm64"), []byte(changed), 0o755); failure != nil {
		t.Fatal(failure)
	}
	tools := npmPackTools(t)
	result := inStep(t, root, tools, nil, nil, func(stepContext *steward.Context) error {
		_, failure := PackNpm(stepContext, npmFixture(), Build{Binary: "tool"}, npmBuilt)
		return failure
	})
	if result.exit != 1 || !slices.Equal(result.steps(), []string{"Work Failed"}) {
		t.Fatalf("a binary changed after its sums exits %d with %v, want 1 with Work Failed", result.exit, result.steps())
	}
	want := []string{"a platform package doesn't match the build's SHA256SUMS, so npm would ship other bytes than the build made and its page lists" +
		" | tool-darwin-arm64/bin/tool is " + sha256Hex(changed) + ", and the list sums it as " + sha256Hex(npmBinaries["tool-darwin-arm64"])}
	if failures := result.failures(); !slices.Equal(failures, want) {
		t.Errorf("failures\n%v\nwant\n%v", failures, want)
	}
	if got := tools.commands(); len(got) > 0 {
		t.Errorf("a binary changed after its sums packed %v, want nothing", got)
	}
}

func TestPackNpmRefusesBuildSumsThatDontNameEveryBinary(t *testing.T) {
	root := npmRoot(t)
	onlyDarwin := sha256Hex(npmBinaries["tool-darwin-arm64"]) + "  tool-darwin-arm64\n"
	if failure := os.WriteFile(filepath.Join(root, "dist", "binaries", SumsFileName), []byte(onlyDarwin), 0o644); failure != nil {
		t.Fatal(failure)
	}
	tools := npmPackTools(t)
	result := inStep(t, root, tools, nil, nil, func(stepContext *steward.Context) error {
		_, failure := PackNpm(stepContext, npmFixture(), Build{Binary: "tool"}, npmBuilt)
		return failure
	})
	want := []string{"the build's SHA256SUMS and its binaries don't name the same files, so the dispatcher's can't be made from it" +
		" | tool-windows-amd64.exe was built, and the build's SHA256SUMS doesn't name it"}
	if failures := result.failures(); result.exit != 1 || !slices.Equal(failures, want) {
		t.Errorf("build sums missing a binary exit %d with failures\n%v\nwant 1 with\n%v", result.exit, failures, want)
	}
	if got := tools.commands(); len(got) > 0 {
		t.Errorf("build sums missing a binary packed %v, want nothing", got)
	}
}

func TestCheckPackagesHoldsTheCopiesToTheBuildsSums(t *testing.T) {
	// A staged copy changed and the dispatcher's list made again from the copies agree with each other, so only the
	// build's sums can say the copy isn't what was built.
	root, _, packages, _ := packFixture(t)
	output := filepath.Join(root, "dist", "npm")
	changed := "a windows binary, changed\n"
	if failure := os.WriteFile(filepath.Join(output, "tool-win32-x64", "bin", "tool.exe"), []byte(changed), 0o755); failure != nil {
		t.Fatal(failure)
	}
	madeAgain, failure := Sums(output, []string{"tool-darwin-arm64/bin/tool", "tool-win32-x64/bin/tool.exe"})
	if failure != nil {
		t.Fatal(failure)
	}
	if failure := os.WriteFile(filepath.Join(output, "tool", SumsFileName), madeAgain, 0o644); failure != nil {
		t.Fatal(failure)
	}
	differing, failure := CheckPackages(root, npmFixture(), Build{Binary: "tool"}, npmBuilt, packages)
	if failure != nil {
		t.Fatal(failure)
	}
	original := sha256Hex(npmBinaries["tool-windows-amd64.exe"])
	want := []string{
		"the dispatcher's SHA256SUMS isn't the build's: tool-win32-x64/bin/tool.exe is expected as " + original + " and was built as " + sha256Hex(changed),
		"tool-win32-x64/bin/tool.exe is " + sha256Hex(changed) + ", and the list sums it as " + original,
	}
	if !slices.Equal(differing, want) {
		t.Errorf("CheckPackages of a changed copy and a list made from it answered\n%v\nwant\n%v", differing, want)
	}
}

// placeholder is a launcher placeholder, __NAME__ and its kind. Node's own __dirname is not one: it is small letters
// and has no closing underscores.
var placeholder = regexp.MustCompile(`__[A-Z][A-Z_]*__`)

func TestLauncherFillsEveryPlaceholder(t *testing.T) {
	npm := npmFixture()
	npm.Name = "widget"
	npm.OverrideVariable = "WIDGET_BINARY"
	launcher := Launcher(npm, "widgetbinary")
	if left := placeholder.FindAllString(launcher, -1); len(left) > 0 {
		t.Errorf("the launcher still holds the placeholders %v", left)
	}
	if !placeholder.MatchString(launcherSource) {
		t.Error("the launcher's source holds no placeholder, so this test checks nothing")
	}
	for _, want := range []string{
		"const name = 'widget';",
		"const packageScope = '@example';",
		"const platformPackagePrefix = '@example/widget-';",
		"const overrideVariable = 'WIDGET_BINARY';",
		"const sumsFileName = '" + SumsFileName + "';",
		"const binaryStem = 'widgetbinary';",
	} {
		if !strings.Contains(launcher, want) {
			t.Errorf("the launcher doesn't hold %q", want)
		}
	}
	if !strings.HasPrefix(launcher, "#!/usr/bin/env node\n") {
		t.Error("the launcher doesn't start with node's shebang, so npm's bin couldn't run it")
	}
	for _, dash := range []string{"\u2014", "\u2013"} {
		if strings.Contains(launcher, dash) {
			t.Errorf("the launcher holds the dash %q", dash)
		}
	}
}

func TestNpmRefusesWhatItCantPackage(t *testing.T) {
	if failure := npmFixture().check(); failure != nil {
		t.Fatalf("the fixture is refused: %v", failure)
	}
	for _, refused := range []struct {
		name   string
		change func(npm *Npm)
		want   string
	}{
		{"a scope without @", func(npm *Npm) { npm.Scope = "example" }, `an npm scope is @ and a name, and was given "example"`},
		{"a scope that is only @", func(npm *Npm) { npm.Scope = "@" }, `an npm scope is @ and a name, and was given "@"`},
		// An unscoped dispatcher still needs the scope its platform packages publish under.
		{"no scope beside an unscoped dispatcher", func(npm *Npm) { npm.DispatcherUnscoped, npm.Scope = true, "" }, `an npm scope is @ and a name, and was given ""`},
		{"a scope in capitals", func(npm *Npm) { npm.Scope = "@Example" }, `an npm scope is @ and a name`},
		{"a name in capitals", func(npm *Npm) { npm.Name = "Tool" }, `an npm package's name is small letters, digits and ._~-, and was given "Tool"`},
		{"a name with a slash", func(npm *Npm) { npm.Name = "tool/other" }, `an npm package's name is small letters`},
		{"no name", func(npm *Npm) { npm.Name = "" }, `an npm package's name is small letters`},
		{"an override in small letters", func(npm *Npm) { npm.OverrideVariable = "tool_binary" }, `the launcher's override is a variable's name, and was given "tool_binary"`},
		{"an override starting with a digit", func(npm *Npm) { npm.OverrideVariable = "1TOOL" }, `the launcher's override is a variable's name`},
		{"no override", func(npm *Npm) { npm.OverrideVariable = "" }, `the launcher's override is a variable's name`},
		{"a command in capitals", func(npm *Npm) { npm.Commands = []string{"Tool"} }, `a command's name is small letters`},
		{"an output climbing out", func(npm *Npm) { npm.Output = "../npm" }, `the packages' output is a directory relative`},
		{"a packaged file from the root", func(npm *Npm) { npm.Files = []string{"/etc/passwd"} }, `a packaged file is relative to the project's root`},
	} {
		npm := npmFixture()
		refused.change(&npm)
		if failure := npm.check(); failure == nil || !strings.Contains(failure.Error(), refused.want) {
			t.Errorf("an Npm with %s answered %v, want an error saying %q", refused.name, failure, refused.want)
		}
	}
}

func TestPackNpmRefusesAnNpmThatCantPackage(t *testing.T) {
	root := npmRoot(t)
	tools := npmPackTools(t)
	npm := npmFixture()
	npm.Scope = "example"
	result := inStep(t, root, tools, nil, nil, func(stepContext *steward.Context) error {
		_, failure := PackNpm(stepContext, npm, Build{Binary: "tool"}, npmBuilt)
		return failure
	})
	if result.exit != 1 || len(tools.commands()) > 0 {
		t.Errorf("packing with a scope without @ exits %d and ran %v, want 1 and nothing run", result.exit, tools.commands())
	}
	if _, failure := os.Stat(filepath.Join(root, "dist", "npm")); failure == nil {
		t.Error("packing with a scope without @ staged something")
	}
}
