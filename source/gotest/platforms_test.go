package gotest

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// platformListArguments are the arguments ListAcrossPlatforms hands go for patterns, spelled out here so a change to
// what it asks of go list is a change this test sees.
func platformListArguments(patterns ...string) string {
	return strings.Join(append([]string{"list", "-e", "-test", "-json=Dir,Standard,GoFiles,CgoFiles,CFiles,CXXFiles," +
		"MFiles,HFiles,FFiles,SFiles,SwigFiles,SwigCXXFiles,SysoFiles,IgnoredGoFiles,IgnoredOtherFiles,EmbedFiles,Module," +
		"ImportPath,Name,ForTest,TestGoFiles,XTestGoFiles,TestEmbedFiles,XTestEmbedFiles,Error,DepsErrors"}, patterns...), " ")
}

// listedObjects is a go list -json stream of objects, each one's fields as go list names them.
func listedObjects(t *testing.T, objects ...map[string]any) string {
	t.Helper()
	var stream []string
	for _, object := range objects {
		encoded, marshalError := json.MarshalIndent(object, "", "\t")
		if marshalError != nil {
			t.Fatal(marshalError)
		}
		stream = append(stream, string(encoded))
	}
	return strings.Join(stream, "\n")
}

// variablesOf is the variables ListAcrossPlatforms hands go for one platform and cgo setting, joined as fakeGo keys its
// listings.
func variablesOf(operatingSystem string, architecture string, cgo string) string {
	return "GOOS=" + operatingSystem + " GOARCH=" + architecture + " CGO_ENABLED=" + cgo
}

// distList is what `go tool dist list` printed under go 1.27.4, cut to the pairs these tests list and two beside them.
const distList = "darwin/amd64\ndarwin/arm64\nlinux/amd64\nlinux/arm64\nwindows/amd64\n"

var (
	linux   = Platform{OperatingSystem: "linux", Architecture: "amd64"}
	darwin  = Platform{OperatingSystem: "darwin", Architecture: "arm64"}
	windows = Platform{OperatingSystem: "windows", Architecture: "amd64"}
)

// TestListAcrossPlatformsUnionsEachPackagesFiles lists each platform twice, cgo on then off, with exactly that
// platform's GOOS and GOARCH and CGO_ENABLED set, and answers each package once, by import path, each of its file lists
// the union over every listing, sorted: a Go file one platform's name or tag keeps, a cgo file only cgo on compiles
// and a `!cgo` file only cgo off does, an assembly file per architecture, the test files and what tests embed. A Go
// file is ignored only when no listing compiled it. A package only one platform has is there, with that platform
// alone, and a test variant and a test main go generates are never packages of their own.
func TestListAcrossPlatformsUnionsEachPackagesFiles(t *testing.T) {
	t.Parallel()
	shared := func(fields map[string]any) map[string]any {
		object := map[string]any{
			"ImportPath":   "example.com/p",
			"Name":         "p",
			"Dir":          "/work/p",
			"TestGoFiles":  []string{"a_test.go"},
			"XTestGoFiles": []string{"b_test.go"},
			"EmbedFiles":   []string{"data.txt"},
		}
		for name, value := range fields {
			object[name] = value
		}
		return object
	}
	fake := &fakeGo{pairs: distList, listings: map[string]string{
		variablesOf("linux", "amd64", "1"): listedObjects(t, shared(map[string]any{
			"GoFiles":           []string{"a.go", "a_linux.go", "tagged.go"},
			"CgoFiles":          []string{"cgo.go"},
			"SFiles":            []string{"asm_amd64.s"},
			"IgnoredGoFiles":    []string{"a_darwin_arm64.go", "a_windows.go", "never.go", "nocgo.go"},
			"IgnoredOtherFiles": []string{"asm_arm64.s"},
			"TestEmbedFiles":    []string{"t.txt"},
		})),
		variablesOf("linux", "amd64", "0"): listedObjects(t, shared(map[string]any{
			"GoFiles":           []string{"a.go", "a_linux.go", "nocgo.go", "tagged.go"},
			"SFiles":            []string{"asm_amd64.s"},
			"IgnoredGoFiles":    []string{"a_darwin_arm64.go", "a_windows.go", "cgo.go", "never.go"},
			"IgnoredOtherFiles": []string{"asm_arm64.s"},
			"TestEmbedFiles":    []string{"t.txt"},
		})),
		variablesOf("darwin", "arm64", "1"): listedObjects(t, shared(map[string]any{
			"GoFiles":           []string{"a.go", "a_darwin_arm64.go"},
			"CgoFiles":          []string{"cgo.go"},
			"SFiles":            []string{"asm_arm64.s"},
			"IgnoredGoFiles":    []string{"a_linux.go", "a_windows.go", "never.go", "nocgo.go", "tagged.go"},
			"IgnoredOtherFiles": []string{"asm_amd64.s"},
			"XTestGoFiles":      []string{"b_darwin_test.go", "b_test.go"},
			"XTestEmbedFiles":   []string{"x.txt"},
		})),
		variablesOf("darwin", "arm64", "0"): listedObjects(t, shared(map[string]any{
			"GoFiles":           []string{"a.go", "a_darwin_arm64.go", "nocgo.go"},
			"SFiles":            []string{"asm_arm64.s"},
			"IgnoredGoFiles":    []string{"a_linux.go", "a_windows.go", "cgo.go", "never.go", "tagged.go"},
			"IgnoredOtherFiles": []string{"asm_amd64.s"},
			"XTestGoFiles":      []string{"b_darwin_test.go", "b_test.go"},
		})),
		variablesOf("windows", "amd64", "1"): listedObjects(t,
			shared(map[string]any{
				"GoFiles":           []string{"a.go", "a_windows.go", "tagged.go"},
				"CgoFiles":          []string{"cgo.go"},
				"IgnoredGoFiles":    []string{"a_darwin_arm64.go", "a_linux.go", "never.go", "nocgo.go"},
				"IgnoredOtherFiles": []string{"asm_amd64.s", "asm_arm64.s"},
			}),
			map[string]any{"ImportPath": "example.com/p/only", "Name": "only", "Dir": "/work/p/only", "GoFiles": []string{"only_windows.go"}},
			map[string]any{"ImportPath": "example.com/p.test", "Name": "main", "Dir": "/work/p", "GoFiles": []string{"/cache/f9/f94e-d"}},
			map[string]any{
				"ImportPath": "example.com/p [example.com/p.test]", "Name": "p", "Dir": "/work/p", "ForTest": "example.com/p",
				"GoFiles": []string{"a.go", "a_test.go", "a_windows.go", "tagged.go"}, "EmbedFiles": []string{"test-only.txt"},
			},
		),
		variablesOf("windows", "amd64", "0"): listedObjects(t,
			shared(map[string]any{
				"GoFiles":           []string{"a.go", "a_windows.go", "nocgo.go", "tagged.go"},
				"IgnoredGoFiles":    []string{"a_darwin_arm64.go", "a_linux.go", "cgo.go", "never.go"},
				"IgnoredOtherFiles": []string{"asm_amd64.s", "asm_arm64.s"},
			}),
			map[string]any{"ImportPath": "example.com/p/only", "Name": "only", "Dir": "/work/p/only", "GoFiles": []string{"only_windows.go"}},
		),
	}}
	packages, listError := ListAcrossPlatforms("/work", fake.runWithVariables, []Platform{linux, darwin, windows, linux}, "./...")
	if listError != nil {
		t.Fatal(listError)
	}
	wantCalls := []string{"/work: tool dist list"}
	for _, platform := range []Platform{linux, darwin, windows} {
		for _, cgo := range []string{"1", "0"} {
			wantCalls = append(wantCalls, "/work: "+variablesOf(platform.OperatingSystem, platform.Architecture, cgo)+" "+
				platformListArguments("./..."))
		}
	}
	if !slices.Equal(fake.calls, wantCalls) {
		t.Errorf("ListAcrossPlatforms asked go\n%s\nwant\n%s", strings.Join(fake.calls, "\n"), strings.Join(wantCalls, "\n"))
	}
	want := []PlatformPackage{
		{
			ImportPath:      "example.com/p",
			Name:            "p",
			Directory:       "/work/p",
			Platforms:       []Platform{linux, darwin, windows},
			GoFiles:         []string{"a.go", "a_darwin_arm64.go", "a_linux.go", "a_windows.go", "nocgo.go", "tagged.go"},
			CgoFiles:        []string{"cgo.go"},
			SFiles:          []string{"asm_amd64.s", "asm_arm64.s"},
			EmbedFiles:      []string{"data.txt"},
			TestGoFiles:     []string{"a_test.go"},
			XTestGoFiles:    []string{"b_darwin_test.go", "b_test.go"},
			TestEmbedFiles:  []string{"t.txt"},
			XTestEmbedFiles: []string{"x.txt"},
			IgnoredGoFiles:  []string{"never.go"},
		},
		{
			ImportPath: "example.com/p/only",
			Name:       "only",
			Directory:  "/work/p/only",
			Platforms:  []Platform{windows},
			GoFiles:    []string{"only_windows.go"},
		},
	}
	if !reflect.DeepEqual(packages, want) {
		t.Errorf("ListAcrossPlatforms answered\n%+v\nwant\n%+v", packages, want)
	}
}

// TestListAcrossPlatformsLeavesOutAPackageAPlatformsConstraintsExclude reads a package go list -e reports as having
// every Go file left out by the constraints, as go's walk of a wildcard leaves it out, as absent on that platform, so
// a pattern naming it is no failure; a package so on every platform is refused, as is one with no Go files at all.
func TestListAcrossPlatformsLeavesOutAPackageAPlatformsConstraintsExclude(t *testing.T) {
	t.Parallel()
	excluded := map[string]any{
		"ImportPath":     "example.com/p/only",
		"Dir":            "/work/p/only",
		"IgnoredGoFiles": []string{"only_windows.go"},
		"Error":          map[string]any{"Err": "build constraints exclude all Go files in /work/p/only"},
	}
	present := map[string]any{"ImportPath": "example.com/p/only", "Name": "only", "Dir": "/work/p/only", "GoFiles": []string{"only_windows.go"}}
	listings := func(onLinux map[string]any, onWindows map[string]any) map[string]string {
		return map[string]string{
			variablesOf("linux", "amd64", "1"):   listedObjects(t, onLinux),
			variablesOf("linux", "amd64", "0"):   listedObjects(t, onLinux),
			variablesOf("windows", "amd64", "1"): listedObjects(t, onWindows),
			variablesOf("windows", "amd64", "0"): listedObjects(t, onWindows),
		}
	}
	fake := &fakeGo{pairs: distList, listings: listings(excluded, present)}
	packages, listError := ListAcrossPlatforms("/work", fake.runWithVariables, []Platform{linux, windows}, "./p/only")
	if listError != nil {
		t.Fatal(listError)
	}
	if len(packages) != 1 || !slices.Equal(packages[0].Platforms, []Platform{windows}) || !slices.Equal(packages[0].GoFiles, []string{"only_windows.go"}) {
		t.Errorf("a package windows alone builds answered %+v, want it on windows/amd64 alone", packages)
	}

	everywhere := &fakeGo{pairs: distList, listings: listings(excluded, excluded)}
	if _, listError := ListAcrossPlatforms("/work", everywhere.runWithVariables, []Platform{linux, windows}, "./p/only"); listError == nil ||
		!strings.Contains(listError.Error(), "example.com/p/only") || !strings.Contains(listError.Error(), "every platform") {
		t.Errorf("a package no platform builds answered %v, want a refusal naming it", listError)
	}

	empty := map[string]any{"ImportPath": "example.com/p/only", "Dir": "/work/p/only", "Error": map[string]any{"Err": "no Go files in /work/p/only"}}
	noGoFiles := &fakeGo{pairs: distList, listings: listings(empty, present)}
	if _, listError := ListAcrossPlatforms("/work", noGoFiles.runWithVariables, []Platform{linux, windows}, "./p/only"); listError == nil ||
		!strings.Contains(listError.Error(), "linux/amd64") || !strings.Contains(listError.Error(), "no Go files") {
		t.Errorf("a directory with no Go files answered %v, want a refusal naming the platform and go's error", listError)
	}
}

// TestListAcrossPlatformsRefusesWhatIsNotOnePackage refuses an import path whose name or directory differs between
// platforms, naming both platforms and both values, since that would be two packages under one path.
func TestListAcrossPlatformsRefusesWhatIsNotOnePackage(t *testing.T) {
	t.Parallel()
	for field, values := range map[string][2]string{"Name": {"p", "q"}, "Dir": {"/work/p", "/elsewhere/p"}} {
		object := func(value string) map[string]any {
			listed := map[string]any{"ImportPath": "example.com/p", "Name": "p", "Dir": "/work/p", "GoFiles": []string{"a.go"}}
			listed[field] = value
			return listed
		}
		fake := &fakeGo{pairs: distList, listings: map[string]string{
			variablesOf("linux", "amd64", "1"):  listedObjects(t, object(values[0])),
			variablesOf("linux", "amd64", "0"):  listedObjects(t, object(values[0])),
			variablesOf("darwin", "arm64", "1"): listedObjects(t, object(values[1])),
			variablesOf("darwin", "arm64", "0"): listedObjects(t, object(values[1])),
		}}
		_, listError := ListAcrossPlatforms("/work", fake.runWithVariables, []Platform{linux, darwin}, "./...")
		if listError == nil {
			t.Errorf("a %s differing between platforms was not refused", field)
			continue
		}
		for _, named := range []string{"example.com/p", "linux/amd64", "darwin/arm64", values[0], values[1]} {
			if !strings.Contains(listError.Error(), named) {
				t.Errorf("a %s differing between platforms answered %q, which doesn't name %s", field, listError, named)
			}
		}
	}
}

// TestListAcrossPlatformsFailsWithTheFailingPlatform fails the whole listing when go list fails on one platform, with
// go's error and the platform and cgo setting named; when go list -e reports an error in a package or one it imports,
// a test variant's too, with go's place and words; and on output that isn't a stream of objects. No platform, and a
// platform missing a name, are refused before go runs, since go would list the host in its place.
func TestListAcrossPlatformsFailsWithTheFailingPlatform(t *testing.T) {
	t.Parallel()
	fine := map[string]any{"ImportPath": "example.com/p", "Name": "p", "Dir": "/work/p", "GoFiles": []string{"a.go"}}
	listings := func(onWindows string) map[string]string {
		return map[string]string{
			variablesOf("linux", "amd64", "1"):   listedObjects(t, fine),
			variablesOf("linux", "amd64", "0"):   listedObjects(t, fine),
			variablesOf("windows", "amd64", "1"): onWindows,
			variablesOf("windows", "amd64", "0"): onWindows,
		}
	}
	failure := errors.New("go list: exit status 1\ngo: errors parsing go.mod")
	failing := &fakeGo{pairs: distList, listings: listings(""), failures: map[string]error{variablesOf("windows", "amd64", "0"): failure}}
	_, listError := ListAcrossPlatforms("/work", failing.runWithVariables, []Platform{linux, windows}, "./...")
	if !errors.Is(listError, failure) || !strings.Contains(listError.Error(), "windows/amd64") || !strings.Contains(listError.Error(), "CGO_ENABLED=0") {
		t.Errorf("go list failing on one platform answered %v, want go's error naming windows/amd64 with CGO_ENABLED=0", listError)
	}

	for name, listing := range map[string]string{
		"its own": listedObjects(t, map[string]any{
			"ImportPath": "example.com/p", "Name": "p", "Dir": "/work/p", "GoFiles": []string{"a.go"},
			"Error": map[string]any{"Pos": "p/a.go:3:8", "Err": "expected 'package', found 'EOF'"},
		}),
		"an import's": listedObjects(t, map[string]any{
			"ImportPath": "example.com/p", "Name": "p", "Dir": "/work/p", "GoFiles": []string{"a.go"},
			"DepsErrors": []map[string]any{{"Pos": "p/a.go:3:8", "Err": "cannot find module providing package example.com/missing"}},
		}),
		"a test variant's": listedObjects(t, fine, map[string]any{
			"ImportPath": "example.com/p [example.com/p.test]", "Name": "p", "Dir": "/work/p", "ForTest": "example.com/p",
			"DepsErrors": []map[string]any{{"Pos": "p/a.go:3:8", "Err": "cannot find module providing package example.com/missing"}},
		}),
	} {
		erring := &fakeGo{pairs: distList, listings: listings(listing)}
		_, listError := ListAcrossPlatforms("/work", erring.runWithVariables, []Platform{linux, windows}, "./...")
		if listError == nil || !strings.Contains(listError.Error(), "windows/amd64") || !strings.Contains(listError.Error(), "example.com/p") ||
			!strings.Contains(listError.Error(), "p/a.go:3:8: ") {
			t.Errorf("%s error on one platform answered %v, want a refusal naming the platform, the package and go's error", name, listError)
		}
	}

	broken := &fakeGo{pairs: distList, listings: listings("null")}
	if _, listError := ListAcrossPlatforms("/work", broken.runWithVariables, []Platform{linux, windows}, "./..."); listError == nil ||
		!strings.Contains(listError.Error(), "windows/amd64") || !strings.Contains(listError.Error(), "object 0") {
		t.Errorf("a listing that isn't objects answered %v, want a refusal naming the platform and the object", listError)
	}

	for name, platforms := range map[string][]Platform{
		"no platform":                  nil,
		"one with no operating system": {{Architecture: "amd64"}},
		"one with no architecture":     {{OperatingSystem: "linux"}},
	} {
		unasked := &fakeGo{}
		if _, listError := ListAcrossPlatforms("/work", unasked.runWithVariables, platforms, "./..."); listError == nil || len(unasked.calls) > 0 {
			t.Errorf("%s answered %v after asking go %q, want a refusal before go runs", name, listError, unasked.calls)
		}
	}
}

// TestListAcrossPlatformsRefusesAPlatformGoDoesNotBuildFor asks `go tool dist list` for the pairs the toolchain builds
// for and refuses a platform outside them before any go list, since go list lists a pair it doesn't know as any other
// and would answer only the files no name or tag excludes; and fails, with go's error, when go can't say.
func TestListAcrossPlatformsRefusesAPlatformGoDoesNotBuildFor(t *testing.T) {
	t.Parallel()
	misspelled := &fakeGo{pairs: distList, listings: map[string]string{
		variablesOf("linux", "amd46", "1"): "",
		variablesOf("linux", "amd46", "0"): "",
	}}
	_, listError := ListAcrossPlatforms("/work", misspelled.runWithVariables, []Platform{{OperatingSystem: "linux", Architecture: "amd46"}}, "./...")
	if listError == nil || !strings.Contains(listError.Error(), "linux/amd46") {
		t.Errorf("a platform go doesn't build for answered %v, want a refusal naming it", listError)
	}
	if want := []string{"/work: tool dist list"}; !slices.Equal(misspelled.calls, want) {
		t.Errorf("a platform go doesn't build for asked go %q, want %q alone", misspelled.calls, want)
	}

	failure := errors.New("go tool dist: exit status 1")
	failing := &fakeGo{failures: map[string]error{"tool": failure}}
	if _, listError := ListAcrossPlatforms("/work", failing.runWithVariables, []Platform{linux}, "./..."); !errors.Is(listError, failure) {
		t.Errorf("go tool dist list failing answered %v, want its error", listError)
	}
}
