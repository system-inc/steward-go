package gotest

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
)

// recordedListing is what `go list -deps -test -json=<listedFields> .` printed for listingModule's tree under go 1.27.4,
// with the module's root, the toolchain's root and the build cache spelled as @MODULE@, @GOROOT@ and @CACHE@, for a test
// to place in its own temporary directory. Of the standard library's packages, which RecordBuildInputs passes over,
// two are kept and the rest cut. The module's package comes twice, the second time as its test variant, and last is the
// test main go generates, its one file in the build cache.
const recordedListing = `{
	"Dir": "@GOROOT@/src/embed",
	"Standard": true,
	"GoFiles": [
		"embed.go"
	]
}
{
	"Dir": "@MODULE@/inner",
	"Module": {
		"Path": "example.com/fixture",
		"Main": true,
		"Dir": "@MODULE@",
		"GoMod": "@MODULE@/go.mod",
		"GoVersion": "1.27"
	},
	"GoFiles": [
		"inner.go"
	]
}
{
	"Dir": "@MODULE@",
	"Module": {
		"Path": "example.com/fixture",
		"Main": true,
		"Dir": "@MODULE@",
		"GoMod": "@MODULE@/go.mod",
		"GoVersion": "1.27"
	},
	"GoFiles": [
		"lib.go"
	],
	"IgnoredGoFiles": [
		"other.go"
	],
	"IgnoredOtherFiles": [
		"asm_plan9.s"
	],
	"EmbedFiles": [
		"data.txt"
	]
}
{
	"Dir": "@GOROOT@/src/testing",
	"Standard": true,
	"GoFiles": [
		"allocs.go",
		"benchmark.go",
		"cover.go",
		"example.go",
		"fuzz.go",
		"match.go",
		"newcover.go",
		"run_example.go",
		"testing.go",
		"testing_other.go"
	],
	"IgnoredGoFiles": [
		"run_example_wasm.go",
		"testing_windows.go",
		"testing_windows_test.go"
	]
}
{
	"Dir": "@MODULE@",
	"Module": {
		"Path": "example.com/fixture",
		"Main": true,
		"Dir": "@MODULE@",
		"GoMod": "@MODULE@/go.mod",
		"GoVersion": "1.27"
	},
	"GoFiles": [
		"lib.go",
		"lib_test.go"
	],
	"IgnoredGoFiles": [
		"other.go"
	],
	"IgnoredOtherFiles": [
		"asm_plan9.s"
	],
	"EmbedFiles": [
		"data.txt"
	]
}
{
	"Dir": "@MODULE@",
	"Module": {
		"Path": "example.com/fixture",
		"Main": true,
		"Dir": "@MODULE@",
		"GoMod": "@MODULE@/go.mod",
		"GoVersion": "1.27"
	},
	"GoFiles": [
		"@CACHE@/f9/f94ed85602659934565df0dcc83513c55664350b31d0616ba5c81cb1b5307699-d"
	]
}
`

// listingModule are the files of the module recordedListing lists: a package that embeds a file, imports a package of
// its own module and holds a Go file and an assembly file its constraints leave out, and a test file. It has no
// go.sum, since it requires nothing.
var listingModule = map[string]string{
	"go.mod":         "module example.com/fixture\n\ngo 1.27\n",
	"lib.go":         "package fixture\n\nimport (\n\t_ \"embed\"\n\n\t\"example.com/fixture/inner\"\n)\n\n//go:embed data.txt\nvar data string\n",
	"lib_test.go":    "package fixture\n",
	"other.go":       "//go:build never\n\npackage fixture\n",
	"asm_plan9.s":    "// assembled for plan9 alone\n",
	"data.txt":       "embedded\n",
	"inner/inner.go": "package inner\n",
}

// writeListingModule writes listingModule under a temporary directory of the test's own, its symbolic links followed,
// and answers its root, spelled with forward slashes as go list's paths are compared here, and the listing go list
// printed for it there.
func writeListingModule(t *testing.T) (string, string) {
	t.Helper()
	module := filepath.ToSlash(resolvedTemporaryDirectory(t))
	for name, contents := range listingModule {
		place := filepath.Join(module, filepath.FromSlash(name))
		makeDirectories(t, filepath.Dir(place))
		writeFile(t, place, contents)
	}
	// Each placeholder is replaced by the path as JSON spells it, so a path with a backslash reads back as itself.
	spelled := func(path string) string {
		quoted, marshalError := json.Marshal(filepath.ToSlash(path))
		if marshalError != nil {
			t.Fatal(marshalError)
		}
		return strings.Trim(string(quoted), "\"")
	}
	listing := strings.NewReplacer(
		"@MODULE@", spelled(module),
		"@GOROOT@", spelled(filepath.Join(t.TempDir(), "goroot")),
		"@CACHE@", spelled(filepath.Join(t.TempDir(), "cache")),
	).Replace(recordedListing)
	return module, listing
}

// fakeGo is a Go that starts nothing: it answers `list` with listing and `env` with workspace, or failure for either
// when set, and notes every call. As a GoWithVariables (runWithVariables) it answers `list` with listings by the
// variables it was handed, joined by spaces, and `tool dist list` with pairs, and fails a call whose variables or
// subcommand failures holds.
type fakeGo struct {
	listing   string
	listings  map[string]string
	pairs     string
	workspace string
	failures  map[string]error
	mutex     sync.Mutex
	calls     []string
}

func (fake *fakeGo) run(directory string, arguments ...string) (string, error) {
	fake.mutex.Lock()
	defer fake.mutex.Unlock()
	fake.calls = append(fake.calls, filepath.ToSlash(directory)+": "+strings.Join(arguments, " "))
	if failure := fake.failures[arguments[0]]; failure != nil {
		return "", failure
	}
	if arguments[0] == "env" {
		return fake.workspace + "\n", nil
	}
	return fake.listing, nil
}

func (fake *fakeGo) runWithVariables(directory string, variables []string, arguments ...string) (string, error) {
	fake.mutex.Lock()
	defer fake.mutex.Unlock()
	set := strings.Join(variables, " ")
	fake.calls = append(fake.calls, filepath.ToSlash(directory)+": "+strings.Join(slices.Concat(variables, arguments), " "))
	if failure := fake.failures[set]; failure != nil {
		return "", failure
	}
	if failure := fake.failures[arguments[0]]; failure != nil {
		return "", failure
	}
	if arguments[0] == "tool" {
		return fake.pairs, nil
	}
	listing, listed := fake.listings[set]
	if !listed {
		return "", fmt.Errorf("the fake holds no listing under %q", set)
	}
	return listing, nil
}

// recordingReads are fileReads that read as the os does and note each read as the test log would write it, `stat` or
// `open` and the path, with forward slashes, in order. A walk notes the reads filepath.WalkDir makes through os as it
// makes them: an lstat of the root, then an open of each directory its visit doesn't skip, before reading its entries.
type recordingReads struct {
	mutex sync.Mutex
	lines []string
}

func (recording *recordingReads) note(operation string, path string) {
	recording.mutex.Lock()
	defer recording.mutex.Unlock()
	recording.lines = append(recording.lines, operation+" "+filepath.ToSlash(path))
}

func (recording *recordingReads) reads() fileReads {
	return fileReads{
		stat: func(path string) (fs.FileInfo, error) {
			recording.note("stat", path)
			return os.Stat(path)
		},
		open: func(path string) (io.Closer, error) {
			recording.note("open", path)
			return openFile(path)
		},
		walk: func(root string, visit fs.WalkDirFunc) error {
			recording.note("stat", root)
			return filepath.WalkDir(root, func(path string, entry fs.DirEntry, pathError error) error {
				visited := visit(path, entry, pathError)
				if pathError == nil && visited == nil && entry != nil && entry.IsDir() {
					recording.note("open", path)
				}
				return visited
			})
		},
	}
}

// TestRecordBuildInputsReadsWhatTheBuildReads asks go list for the build's packages with the listing's own flags
// before the build's, and go env for the workspace, then stats each package directory outside the standard library
// once and opens each file the build reads once: compiled, embedded and left out by a constraint, test files with
// -test, and the module's go.mod and go.sum, which it may lack. It reads nothing of the standard library or the build
// cache. A workspace brings its go.work and go.work.sum.
func TestRecordBuildInputsReadsWhatTheBuildReads(t *testing.T) {
	t.Parallel()
	module, listing := writeListingModule(t)
	fake := &fakeGo{listing: listing, workspace: "off"}
	recording := &recordingReads{}
	opened, recordError := recordBuild(filepath.FromSlash(module), []string{"-tags", "planted", "-test", "."}, fake.run, recording.reads())
	if recordError != nil {
		t.Fatal(recordError)
	}
	wantCalls := []string{
		module + ": list -deps -json=Dir,Standard,GoFiles,CgoFiles,CFiles,CXXFiles,MFiles,HFiles,FFiles,SFiles,SwigFiles,SwigCXXFiles,SysoFiles,IgnoredGoFiles,IgnoredOtherFiles,EmbedFiles,Module -tags planted -test .",
		module + ": env GOWORK",
	}
	if !slices.Equal(fake.calls, wantCalls) {
		t.Errorf("RecordBuildInputs asked go\n%s\nwant\n%s", strings.Join(fake.calls, "\n"), strings.Join(wantCalls, "\n"))
	}
	wantReads := []string{
		"stat " + module + "/inner",
		"stat " + module,
		"open " + module + "/inner/inner.go",
		"open " + module + "/go.mod",
		"open " + module + "/go.sum",
		"open " + module + "/lib.go",
		"open " + module + "/data.txt",
		"open " + module + "/other.go",
		"open " + module + "/asm_plan9.s",
		"open " + module + "/lib_test.go",
	}
	if !slices.Equal(recording.lines, wantReads) {
		t.Errorf("RecordBuildInputs read\n%s\nwant\n%s", strings.Join(recording.lines, "\n"), strings.Join(wantReads, "\n"))
	}
	// Every read but the missing go.sum's.
	if want := len(wantReads) - 1; opened != want {
		t.Errorf("RecordBuildInputs counted %d paths, want %d", opened, want)
	}

	workspace := filepath.Join(t.TempDir(), "go.work")
	writeFile(t, workspace, "go 1.27\n\nuse "+module+"\n")
	inWorkspace := &fakeGo{listing: listing, workspace: workspace}
	recording = &recordingReads{}
	if _, recordError := recordBuild(filepath.FromSlash(module), []string{"."}, inWorkspace.run, recording.reads()); recordError != nil {
		t.Fatal(recordError)
	}
	wantTail := []string{"open " + filepath.ToSlash(workspace), "open " + filepath.ToSlash(workspace) + ".sum"}
	if got := recording.lines[len(recording.lines)-len(wantTail):]; !slices.Equal(got, wantTail) {
		t.Errorf("in a workspace RecordBuildInputs ended reading %q, want %q", got, wantTail)
	}
}

// TestRecordBuildInputsRefusesWhatItCannotRead fails on a source file the listing names and the tree lacks, naming it,
// on go list or go env failing, with go's own error, and on a listing that isn't a stream of objects.
func TestRecordBuildInputsRefusesWhatItCannotRead(t *testing.T) {
	t.Parallel()
	module, listing := writeListingModule(t)
	if removeError := os.Remove(filepath.Join(module, "data.txt")); removeError != nil {
		t.Fatal(removeError)
	}
	fake := &fakeGo{listing: listing, workspace: "off"}
	if _, recordError := recordBuild(module, []string{"."}, fake.run, osReads); recordError == nil || !strings.Contains(recordError.Error(), "data.txt") {
		t.Errorf("a missing embedded file answered %v, want a refusal naming it", recordError)
	}
	for subcommand, failure := range map[string]error{"list": errors.New("go list: exit status 1"), "env": errors.New("go env: exit status 1")} {
		failing := &fakeGo{listing: listing, failures: map[string]error{subcommand: failure}}
		if _, recordError := recordBuild(module, []string{"."}, failing.run, osReads); !errors.Is(recordError, failure) {
			t.Errorf("go %s failing answered %v, want its error", subcommand, recordError)
		}
	}
	for _, broken := range []string{"null", "{\"Dir\": \"cut", "[]"} {
		failing := &fakeGo{listing: broken, workspace: "off"}
		if _, recordError := recordBuild(module, []string{"."}, failing.run, osReads); recordError == nil || !strings.Contains(recordError.Error(), "object 0") {
			t.Errorf("the listing %q answered %v, want a refusal naming its first object", broken, recordError)
		}
	}
	if packages, decodeError := decodeListing(" \n"); decodeError != nil || len(packages) != 0 {
		t.Errorf("an empty listing decoded as %v, %v, want no packages", packages, decodeError)
	}
}

// TestRecordBuildInputsRecordsOncePerProcess asks go and reads the tree once for a directory and arguments however
// many tests ask, answering the same count each time, and fails the test that asks when the recording failed.
func TestRecordBuildInputsRecordsOncePerProcess(t *testing.T) {
	t.Parallel()
	module, listing := writeListingModule(t)
	fake := &fakeGo{listing: listing, workspace: "off"}
	first := RecordBuildInputs(t, module, fake.run, ".")
	second := RecordBuildInputs(t, module, fake.run, ".")
	if first != 9 || second != first {
		t.Errorf("RecordBuildInputs counted %d then %d, want 9 both times, the two directories and seven files", first, second)
	}
	if len(fake.calls) != 2 {
		t.Errorf("two records of one build asked go %q, want one list and one env", fake.calls)
	}

	failing := &fakeGo{failures: map[string]error{"list": errors.New("go list: exit status 1")}}
	refused := stopped(func(stopping stoppingTest) { RecordBuildInputs(stopping, t.TempDir(), failing.run, ".") }, t)
	if !strings.Contains(refused, "go list: exit status 1") {
		t.Errorf("a failing go list was refused as %q, want go's error", refused)
	}
}

// refusal is what a stoppingTest panics with when the code under test fails it, so the call ends where a real test's
// would and the case reads the message.
type refusal struct{ message string }

// stoppingTest is a test whose Fatal and Fatalf stop the call that made them, as a real test's do, and keep the
// message, so a refusal can be watched without failing the test that watches it.
type stoppingTest struct{ testing.TB }

func (stopping stoppingTest) Helper() {
	// No frame is ever reported from a stand-in, so none needs marking.
}

func (stopping stoppingTest) Fatal(arguments ...any) { panic(refusal{fmt.Sprint(arguments...)}) }

func (stopping stoppingTest) Fatalf(format string, arguments ...any) {
	panic(refusal{fmt.Sprintf(format, arguments...)})
}

// stopped runs call with a stoppingTest over t and answers the message it was refused with, empty when it wasn't.
func stopped(call func(stoppingTest), t *testing.T) (refused string) {
	defer func() {
		if recovered := recover(); recovered != nil {
			stop, isRefusal := recovered.(refusal)
			if !isRefusal {
				panic(recovered)
			}
			refused = stop.message
		}
	}()
	call(stoppingTest{t})
	return ""
}

// TestOutsideModuleRefusesADirectoryInsideTheModule passes a directory of the test's own and refuses this package's,
// and one that only reaches this package through a symbolic link, since what go reads there is the module's code.
func TestOutsideModuleRefusesADirectoryInsideTheModule(t *testing.T) {
	t.Parallel()
	fixture := t.TempDir()
	var returned string
	if refused := stopped(func(stopping stoppingTest) { returned = OutsideModule(stopping, fixture) }, t); refused != "" || returned != fixture {
		t.Errorf("a temporary directory was refused or changed: returned %q, refused %q", returned, refused)
	}
	if refused := stopped(func(stopping stoppingTest) { OutsideModule(stopping, ".") }, t); !strings.Contains(refused, "is inside the module") {
		t.Errorf("this package's own directory was not refused as inside the module: %q", refused)
	}
	if runtime.GOOS == "windows" {
		t.Skip("a symbolic link needs a privilege on Windows")
	}
	here, workingDirectoryError := os.Getwd()
	if workingDirectoryError != nil {
		t.Fatal(workingDirectoryError)
	}
	link := filepath.Join(fixture, "link")
	if symlinkError := os.Symlink(here, link); symlinkError != nil {
		t.Fatal(symlinkError)
	}
	if refused := stopped(func(stopping stoppingTest) { OutsideModule(stopping, link) }, t); !strings.Contains(refused, "is inside the module") {
		t.Errorf("a link into the module was not refused: %q", refused)
	}
}

// TestOutsideModuleNeverStatsTheModulesRoot watches every path OutsideModule stats, for a directory outside the module,
// one inside it and a link into it: none is the module's root, whose stat Go's test cache keys on its entries, so a new
// file there would rerun every test that calls it.
func TestOutsideModuleNeverStatsTheModulesRoot(t *testing.T) {
	t.Parallel()
	here, workingDirectoryError := os.Getwd()
	if workingDirectoryError != nil {
		t.Fatal(workingDirectoryError)
	}
	// Two folders above this package's, read by its go.mod, so this test never stats the root either.
	moduleFile, statError := os.Stat(filepath.Join(here, "..", "..", "go.mod"))
	if statError != nil {
		t.Fatal(statError)
	}
	outside := t.TempDir()
	directories := []string{outside, here}
	if link := filepath.Join(outside, "link"); os.Symlink(here, link) == nil {
		directories = append(directories, link)
	}
	for _, directory := range directories {
		statted := []string{}
		watched := osReads
		watched.stat = func(path string) (fs.FileInfo, error) {
			statted = append(statted, path)
			// The root is known by the go.mod in it, so nothing here has to stat it to know it.
			if information, failure := os.Stat(path + string(filepath.Separator) + "go.mod"); failure == nil && os.SameFile(information, moduleFile) {
				t.Errorf("OutsideModule of %s statted the module's root, as %s", directory, path)
			}
			return os.Stat(path)
		}
		_ = stopped(func(stopping stoppingTest) { outsideModule(stopping, directory, watched) }, t)
		if len(statted) < 3 {
			t.Errorf("OutsideModule of %s statted %q, so this case watched nothing", directory, statted)
		}
	}
}

// TestAModuleCachesGoModBringsNoGoSum brings the go.sum beside a module's own go.mod, and none beside a module cache's
// `<version>.mod`, since its download directory never holds one and an open of it would read a path no module has.
func TestAModuleCachesGoModBringsNoGoSum(t *testing.T) {
	t.Parallel()
	for goMod, want := range map[string][]string{
		"/repository/go.mod":                                       {"/repository/go.mod", "/repository/go.sum"},
		"/repository/modules/inner/go.mod":                         {"/repository/modules/inner/go.mod", "/repository/modules/inner/go.sum"},
		"/modules/cache/download/golang.org/x/sync/@v/v0.23.0.mod": {"/modules/cache/download/golang.org/x/sync/@v/v0.23.0.mod"},
	} {
		got := moduleFiles(filepath.FromSlash(goMod))
		for index := range got {
			got[index] = filepath.ToSlash(got[index])
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s brings %q, want %q", goMod, got, want)
		}
	}
}
