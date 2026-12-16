package gomodule

import (
	"reflect"
	"strings"
	"testing"
)

// parsedMod is content read as a go.mod named go.mod, failing the test when the grammar refuses it.
func parsedMod(t *testing.T, content string) File {
	t.Helper()
	file, failure := ParseMod("go.mod", []byte(content))
	if failure != nil {
		t.Fatalf("ParseMod(%q) refused it: %v", content, failure)
	}
	return file
}

// TestModulePathReadsTheModuleDirective reads the path a go.mod's module directive names, quoted or bare, past
// comments and spaces, and empty when the file names none, and refuses a module directive that doesn't name one
// module and a second one, as the go command does.
func TestModulePathReadsTheModuleDirective(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"module example.com/tool\n\ngo 1.27\n":               "example.com/tool",
		"// a module\nmodule example.com/tool // the tool\n": "example.com/tool",
		"module \"example.com/quoted\"\n":                    "example.com/quoted",
		"  module   example.com/spaced  \r\n":                "example.com/spaced",
		"module (\n\texample.com/blocked\n)\n":               "example.com/blocked",
		"go 1.27\n\nrequire example.com/outside v1.0.0\n":    "",
		"// module example.com/commented\ngo 1.27\n":         "",
		"": "",
		"require example.com/module v1.0.0 // module example\n": "",
	}
	for goMod, want := range cases {
		if got, failure := parsedMod(t, goMod).ModulePath(); failure != nil || got != want {
			t.Errorf("ModulePath of %q is %q, %v, want %q", goMod, got, failure, want)
		}
	}
	refused := map[string]string{
		"module\n": "go.mod line 1 is a module directive that doesn't name one module",
		"module example.com/one example.com/two\n":         "go.mod line 1 is a module directive that doesn't name one module",
		"module example.com/one\nmodule example.com/two\n": "go.mod line 2 is a module directive, and line 1 already names the module",
	}
	for goMod, says := range refused {
		if got, failure := parsedMod(t, goMod).ModulePath(); failure == nil || failure.Error() != says {
			t.Errorf("ModulePath of %q is %q, %v, want it refused saying %q", goMod, got, failure, says)
		}
	}
}

// TestUsesReadsBothForms reads a go.work's use directives, one to a line and in a block, quoted or bare, each as
// written and with its line, passing over comments and every other directive.
func TestUsesReadsBothForms(t *testing.T) {
	t.Parallel()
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
	file, failure := ParseWork("go.work", []byte(goWork))
	if failure != nil {
		t.Fatal(failure)
	}
	want := []Use{
		{Directory: "./single", Line: 4}, {Directory: "./quoted", Line: 5}, {Directory: ".", Line: 7},
		{Directory: "./libraries/shared/", Line: 8}, {Directory: "./libraries/quoted", Line: 10}, {Directory: "libraries/bare", Line: 12},
	}
	if got, failure := file.Uses(); failure != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("Uses is %+v, %v, want %+v", got, failure, want)
	}
	empty, failure := ParseWork("go.work", []byte("go 1.27\n"))
	if failure != nil {
		t.Fatal(failure)
	}
	if got, failure := empty.Uses(); failure != nil || len(got) != 0 {
		t.Errorf("a workspace with no use directives uses %+v, %v, want nothing", got, failure)
	}
}

// TestToolsReadsBothForms reads a go.mod's tool directives, one to a line and in a block, quoted or bare, each with its
// line, passing over comments and every other directive.
func TestToolsReadsBothForms(t *testing.T) {
	t.Parallel()
	goMod := strings.Join([]string{
		"module example.com/project",
		"",
		"// tool example.com/project/commented",
		"tool example.com/project/steward // the steward",
		"tool (",
		"\texample.com/project/other",
		"\t// example.com/project/inside a comment",
		"\t\"example.com/project/quoted\"",
		")",
		"require example.com/outside v1.0.0",
	}, "\n")
	want := []Tool{
		{Package: "example.com/project/steward", Line: 4}, {Package: "example.com/project/other", Line: 6},
		{Package: "example.com/project/quoted", Line: 8},
	}
	if got, failure := parsedMod(t, goMod).Tools(); failure != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("Tools is %+v, %v, want %+v", got, failure, want)
	}
	if got, failure := parsedMod(t, "module example.com/project\n").Tools(); failure != nil || len(got) != 0 {
		t.Errorf("a go.mod with no tool directives has the tools %+v, %v, want none", got, failure)
	}
	refused := map[string]string{
		"tool\n":                                 "go.mod line 1 is a tool directive that doesn't name one package",
		"tool example.com/one example.com/two\n": "go.mod line 1 is a tool directive that doesn't name one package",
		"tool (\n\t\"\"\n)\n":                    "go.mod line 2 is a tool directive that doesn't name one package",
		"tool example.com/one,\n":                "go.mod line 1 is a tool directive that doesn't name one package",
	}
	for content, says := range refused {
		if got, failure := parsedMod(t, content).Tools(); failure == nil || failure.Error() != says {
			t.Errorf("Tools of %q is %+v, %v, want it refused saying %q", content, got, failure, says)
		}
	}
}

// TestAToolIsNamedAsTheGoCommandNamesIt names a tool by its package's last path element, past a major version element
// of v2 and above written with no leading zero, and never past v0, v1, a leading zero or a version that is no number,
// as the go command's exeFromImportPath does.
func TestAToolIsNamedAsTheGoCommandNamesIt(t *testing.T) {
	t.Parallel()
	for packagePath, want := range map[string]string{
		"example.com/project/steward":       "steward",
		"example.com/project/steward/v2":    "steward",
		"example.com/project/steward/v10":   "steward",
		"example.com/project/v3/steward/v3": "steward",
		"example.com/project/steward/v1":    "v1",
		"example.com/project/steward/v0":    "v0",
		"example.com/project/steward/v02":   "v02",
		"example.com/project/steward/v2a":   "v2a",
		"example.com/project/steward/v":     "v",
		"example.com/project/steward/v2/v3": "v2",
		"example.com/project/steward/lint":  "lint",
		"steward":                           "steward",
		"v2":                                "v2",
	} {
		if got := (Tool{Package: packagePath}).Name(); got != want {
			t.Errorf("the tool %s is named %q, want %q", packagePath, got, want)
		}
	}
}

// TestReplacesReadsBothForms reads a go.mod's replace directives, one to a line and in a block, quoted or bare, each
// with its versions and line, and says which a directory replaces.
func TestReplacesReadsBothForms(t *testing.T) {
	t.Parallel()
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
		"\texample.com/windows => C:\\modules\\windows",
		"\texample.com/here => .",
		")",
		"require example.com/single v1.0.0",
	}, "\n")
	want := []Replace{
		{Path: "example.com/single", NewPath: "./single", Line: 4},
		{Path: "example.com/versioned", Version: "v1.2.0", NewPath: "../versioned", Line: 5},
		{Path: "example.com/remote", NewPath: "example.com/fork", NewVersion: "v1.0.0", Line: 6},
		{Path: "example.com/inside", NewPath: "./inside/", Line: 8},
		{Path: "example.com/quoted", NewPath: "./quoted", Line: 9},
		{Path: "example.com/elsewhere", Version: "v0.1.0", NewPath: "example.com/elsewhere", NewVersion: "v0.2.0", Line: 10},
		{Path: "example.com/rooted", NewPath: "/opt/rooted", Line: 11},
		{Path: "example.com/windows", NewPath: `C:\modules\windows`, Line: 12},
		{Path: "example.com/here", NewPath: ".", Line: 13},
	}
	got, failure := parsedMod(t, goMod).Replaces()
	if failure != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("Replaces is %+v, %v, want %+v", got, failure, want)
	}
	directories := []string{}
	for _, replace := range got {
		if replace.IsDirectory() {
			directories = append(directories, replace.Path)
		}
	}
	wantDirectories := []string{"example.com/single", "example.com/versioned", "example.com/inside", "example.com/quoted", "example.com/rooted", "example.com/windows", "example.com/here"}
	if !reflect.DeepEqual(directories, wantDirectories) {
		t.Errorf("a directory replaces %q, want %q", directories, wantDirectories)
	}
}

// TestGoVersionReadsTheGoDirective reads the version a go directive names, empty when the file holds none.
func TestGoVersionReadsTheGoDirective(t *testing.T) {
	t.Parallel()
	for goMod, want := range map[string]string{"module example.com/tool\n\ngo 1.22.3\n": "1.22.3", "module example.com/tool\n": ""} {
		if got := parsedMod(t, goMod).GoVersion(); got != want {
			t.Errorf("GoVersion of %q is %q, want %q", goMod, got, want)
		}
	}
}

// TestTheGrammarRefusesWhatTheGoCommandRefuses refuses, naming the file and the line, a line that doesn't read, a
// keyword or block the file's grammar doesn't hold, a block left open, and a use or replace the go command refuses.
func TestTheGrammarRefusesWhatTheGoCommandRefuses(t *testing.T) {
	t.Parallel()
	module := "module example.com/project\n"
	cases := []struct {
		name    string
		isWork  bool
		content string
		says    string
	}{
		{"ModUnknownKeyword", false, module + "replce example.com/a => ./local\n", `go.mod line 2 holds the directive "replce", which the go command doesn't know`},
		{"ModUseKeyword", false, module + "use ./tools\n", `go.mod line 2 holds the directive "use", which the go command doesn't know`},
		{"WorkUnknownKeyword", true, "use .\nrequire example.com/a v1.0.0\n", `go.work line 2 holds the directive "require", which the go command doesn't know`},
		{"ModUnknownBlock", false, module + "go (\n\t1.27\n)\n", "go.mod line 2 opens a go block, and the go command reads none"},
		{"WorkUnknownBlock", true, "toolchain (\n\tgo1.27.4\n)\n", "go.work line 1 opens a toolchain block, and the go command reads none"},
		{"ModBlockLeftOpen", false, module + "require (\n\texample.com/alpha v1.2.0\n", "go.mod line 2 opens a require block that is never closed"},
		{"ModStartsWithPunctuation", false, module + ") \n", `go.mod line 2 starts with ")", not a directive`},
		{"ModQuoteLeftOpen", false, "module \"example.com/project\n", "go.mod line 1: a quoted word isn't closed on its line"},
		{"ModQuoteThatDoesntUnquote", false, "module \"example.com/\\q\"\n", `go.mod line 1: the quoted word "example.com/\q" doesn't unquote`},
		{"ModSpaceOtherThanASCII", false, "module\u00a0example.com/project\n", "go.mod line 1: it holds the character '\\u00a0', which no word may"},
		{"WorkUseOfNothing", true, "use \"\"\n", "go.work line 1 is a use directive that doesn't name one directory"},
		{"WorkUseOfTwo", true, "use (\n\t./one ./two\n)\n", "go.work line 2 is a use directive that doesn't name one directory"},
		{"ReplaceHoldingPunctuation", false, module + "replace example.com/a => ./local,\n", `go.mod line 2 is a replace directive holding ","`},
		{"ReplaceWithNoArrow", false, module + "replace example.com/a example.com/b\n", "go.mod line 2 is a replace directive that isn't a module, maybe a version, =>, and its replacement"},
		{"ReplaceOfNothing", true, "replace => ./local\n", "go.work line 1 is a replace directive that isn't a module, maybe a version, =>, and its replacement"},
		{"ReplaceModuleWithNoVersion", false, module + "replace example.com/a => example.com/b\n", `go.mod line 2 replaces example.com/a with "example.com/b", which has no version and isn't a directory, one starting with ./, ../ or /`},
		{"ReplaceDirectoryAtAVersion", true, "replace example.com/a => ./local v1.0.0\n", `go.work line 1 replaces example.com/a with the directory "./local" at a version, and a directory has none`},
	}
	for _, refused := range cases {
		t.Run(refused.name, func(t *testing.T) {
			t.Parallel()
			parse, name := ParseMod, "go.mod"
			if refused.isWork {
				parse, name = ParseWork, "go.work"
			}
			file, failure := parse(name, []byte(refused.content))
			if failure == nil {
				_, failure = file.Uses()
			}
			if failure == nil {
				_, failure = file.Replaces()
			}
			if failure == nil || failure.Error() != refused.says {
				t.Errorf("%q read as %s answers %v, want it refused saying %q", refused.content, name, failure, refused.says)
			}
		})
	}
}

// TestParseSumReadsEachLine reads a go.sum's zip lines and go.mod lines apart, past blank lines and spaces, joins two
// files' lines, and refuses a line that isn't a module, a version and a hash, and a version that isn't one, naming the
// file and the line.
func TestParseSumReadsEachLine(t *testing.T) {
	t.Parallel()
	sums, failure := ParseSum("go.sum", []byte("example.com/both v1.0.0 h1:zip=\nexample.com/both v1.0.0/go.mod h1:mod=\n\n"+
		"  example.com/graph v0.2.0/go.mod   h1:mod=\r\n"))
	if failure != nil {
		t.Fatalf("ParseSum refused it: %v", failure)
	}
	other, failure := ParseSum("tools/go.sum", []byte("example.com/tool v2.0.0 h1:zip=\n"))
	if failure != nil {
		t.Fatalf("ParseSum refused the other: %v", failure)
	}
	joined := sums.Join(other)
	for _, row := range []struct {
		module, version string
		zip, goMod      bool
	}{
		{"example.com/both", "v1.0.0", true, true},
		{"example.com/graph", "v0.2.0", false, true},
		{"example.com/tool", "v2.0.0", true, false},
		{"example.com/both", "v1.1.0", false, false},
		{"example.com/absent", "v1.0.0", false, false},
	} {
		if zip, goMod := joined.HoldsZip(row.module, row.version), joined.HoldsGoMod(row.module, row.version); zip != row.zip ||
			goMod != row.goMod {
			t.Errorf("%s %s holds a zip line %t and a go.mod line %t, want %t and %t", row.module, row.version, zip, goMod,
				row.zip, row.goMod)
		}
	}
	if (Sums{}).HoldsZip("example.com/both", "v1.0.0") || sums.HoldsZip("example.com/tool", "v2.0.0") {
		t.Error("a go.sum holds a line it doesn't read")
	}
	for content, says := range map[string]string{
		"example.com/two v1.0.0\n":                    "go.sum line 1 holds 2 fields",
		"\nexample.com/four v1.0.0 h1:a= extra\n":     "go.sum line 2 holds 4 fields",
		"example.com/bare 1.0.0 h1:a=\n":              `go.sum line 1 names the version "1.0.0"`,
		"example.com/nested v1.0.0/other.mod h1:a=\n": `go.sum line 1 names the version "v1.0.0/other.mod"`,
	} {
		if _, failure := ParseSum("go.sum", []byte(content)); failure == nil || !strings.Contains(failure.Error(), says) {
			t.Errorf("ParseSum(%q) answered %v, want a refusal saying %q", content, failure, says)
		}
	}
}

// TestModuleHoldingIsTheLongestPathUpToASlash resolves an import path to the module whose path is the longest that is
// the import path or a prefix of it ending at a slash, as the go command does, and to none when no module holds it.
func TestModuleHoldingIsTheLongestPathUpToASlash(t *testing.T) {
	t.Parallel()
	modules := Modules{"example.com/fixture": ".", "example.com/fixture/tools": "tools", "example.com/other": "other"}
	for importPath, want := range map[string]string{
		"example.com/fixture":              "example.com/fixture",
		"example.com/fixture/lib":          "example.com/fixture",
		"example.com/fixture/tools":        "example.com/fixture/tools",
		"example.com/fixture/tools/linter": "example.com/fixture/tools",
		"example.com/fixture/toolsmith":    "example.com/fixture",
		"example.com/fixtures":             "",
		"example.com/othertool":            "",
		"example.org/elsewhere":            "",
	} {
		got, held := modules.ModuleHolding(importPath)
		if got != want || held != (want != "") {
			t.Errorf("ModuleHolding(%q) is %q, %t, want %q", importPath, got, held, want)
		}
	}
}
