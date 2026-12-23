package gotest

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// buildVariables are the environment variables that change what a go build produces. Each is read with os.Getenv,
// set or not, so Go's test cache keys on its value.
var buildVariables = []string{
	"CGO_ENABLED",
	"GOARCH",
	"GOARM64",
	"GOAMD64",
	"GOEXPERIMENT",
	"GOFLAGS",
	"GOOS",
	"GOTOOLCHAIN",
	"GOWORK",
}

// buildRecording is one RecordBuildInputs of a build, made once per test process however many tests ask for it: what
// a process opened once is in its test log for the whole run.
type buildRecording struct {
	once    sync.Once
	opened  int
	failure error
}

// buildRecordings holds a *buildRecording for each directory and arguments RecordBuildInputs was handed in this
// process.
var buildRecordings sync.Map

// RecordBuildInputs makes Go's test cache see a binary a test builds and runs. Go keys a test's cached result on the
// linked test binary and on the files and environment variables the test process itself opens and reads. A test that
// builds a command with a go build child and judges that binary depends on every source file the child reads, and Go
// sees none of them. An edit that only the built binary reaches is code the test binary's linker drops as dead, so the
// test binary is the same to the byte, and Go replays the last pass without running the test.
//
// Called before the build, it opens in the calling test's process every file a go build of arguments run from
// directory reads, and reads the environment variables that shape that build, so each one joins the cache key: an edit
// to any of them is a miss. It asks go through run, RunGo for the go on the path, for `go list -deps` of the build and
// for `go env GOWORK`. arguments are what the build is given after `go build`, less its -o: its flags and its packages,
// such as "-tags", "planted", ".". For a `go test`, add -test, so the test files and what they import are listed too.
// It returns how many files it opened and directories it statted. It records each directory and arguments once per
// process, with the run the first call handed, and fails the test when it can't.
//
// Statted is every package's directory outside the standard library, whose size, mode and modification time Go
// hashes, and whose time moves when an entry is added, removed or renamed in it: a file system moves it so, and a tree
// the tree package stamps does too. So a file added to a package is a miss, while an edit to a file the build doesn't
// read, a test file of a package only built, is not. Opening the directory instead would key on the time of every
// entry in it, so such an edit would rerun every test that recorded the package. Opened are each of its Go, cgo,
// assembly, embedded and build ignored files, the last so no build tag leaves a file out, and the go.mod, go.sum,
// go.work and go.work.sum the build resolves through. A standard package changes only with the toolchain, which the
// test binary carries. Go rechecks only files inside the test's own module, so a module from the module cache is
// covered by the go.sum that pins it.
func RecordBuildInputs(test testing.TB, directory string, run Go, arguments ...string) int {
	test.Helper()
	key := directory + "\x00" + strings.Join(arguments, "\x00")
	value, _ := buildRecordings.LoadOrStore(key, &buildRecording{})
	entry, isRecording := value.(*buildRecording)
	if !isRecording {
		// Invariant: buildRecordings holds nothing but what this function stores in it.
		test.Fatalf("buildRecordings holds a %T", value)
	}
	entry.once.Do(func() {
		entry.opened, entry.failure = recordBuild(directory, arguments, run, osReads)
	})
	if entry.failure != nil {
		test.Fatalf("recording what go build %s reads in %s: %v", strings.Join(arguments, " "), directory, entry.failure)
	}
	return entry.opened
}

// recordBuild is RecordBuildInputs' work, unrecorded, asking go through run and reading each path through reads.
func recordBuild(directory string, arguments []string, run Go, reads fileReads) (int, error) {
	for _, name := range buildVariables {
		os.Getenv(name)
	}
	listing, listError := run(directory, buildListArguments(arguments)...)
	if listError != nil {
		return 0, listError
	}
	packages, decodeError := decodeListing(listing)
	if decodeError != nil {
		return 0, fmt.Errorf("go list in %s: %w", directory, decodeError)
	}
	directories, paths := []string{}, []string{}
	modules := map[string]bool{}
	for _, listed := range packages {
		if listed.Standard {
			continue
		}
		directories = append(directories, listed.Directory)
		for _, file := range listed.readFiles() {
			// A test main go generates is named by its path in the build cache: go's own, not the project's.
			if !filepath.IsAbs(file) {
				paths = append(paths, filepath.Join(listed.Directory, file))
			}
		}
		if listed.Module != nil && listed.Module.GoMod != "" && !modules[listed.Module.GoMod] {
			modules[listed.Module.GoMod] = true
			paths = append(paths, moduleFiles(listed.Module.GoMod)...)
		}
	}
	workspace, workspaceError := run(directory, "env", "GOWORK")
	if workspaceError != nil {
		return 0, workspaceError
	}
	workspace = strings.TrimSpace(workspace)
	if workspace != "" && workspace != "off" {
		paths = append(paths, workspace, workspace+".sum")
	}
	opened := 0
	// With -test a package is listed again as its test variant, so its files come twice.
	seen := map[string]bool{}
	for _, packageDirectory := range directories {
		if seen[packageDirectory] {
			continue
		}
		seen[packageDirectory] = true
		if _, statError := reads.stat(packageDirectory); statError != nil {
			return opened, fmt.Errorf("statting %s: %w", packageDirectory, statError)
		}
		opened++
	}
	for _, path := range paths {
		if seen[path] {
			continue
		}
		seen[path] = true
		file, openError := reads.open(path)
		if errors.Is(openError, os.ErrNotExist) && isSumFile(path) {
			// A module with no requirements has no go.sum, and a workspace no go.work.sum. The failed open is logged
			// all the same, so one that appears later is a miss.
			continue
		}
		if openError != nil {
			return opened, fmt.Errorf("opening %s: %w", path, openError)
		}
		opened++
		if closeError := file.Close(); closeError != nil {
			return opened, fmt.Errorf("closing %s: %w", path, closeError)
		}
	}
	return opened, nil
}

// buildListArguments are go's arguments for `go list -deps` of a build of arguments, printing only listedFields. The
// build's arguments go after the listing's own flags as they are, flags and packages alike, which is how go list takes
// a build's.
func buildListArguments(arguments []string) []string {
	return append([]string{"list", "-deps", "-json=" + strings.Join(listedFields, ",")}, arguments...)
}

// OutsideModule returns directory, a place a test runs the go command, after failing the test unless it lies outside
// the module the test belongs to, symbolic links followed. Go rechecks only files inside that module, so a go command
// run on a module the test wrote somewhere of its own reads nothing the cache could miss, and needs no
// RecordBuildInputs; one that runs inside the module reads the module's code, and does. A check that holds a test's go
// commands to a RecordBuildInputs can accept one whose directory is set from this in its place, so the claim is
// checked rather than trusted.
//
// It never stats the module's own directory, since Go's test cache keys a directory's stat on its size and time, which
// any new entry at the module's root moves: a README there would rerun every test that calls this. Resolving a path
// stats every directory from `/` down, so nothing is resolved. The module is found by its go.mod, a file stat keyed on
// that file alone, and directory is refused when its own go.mod or a parent's is that same file. Each parent is named by
// appending "..", which the file system resolves from wherever a symbolic link led, so the walk follows links as
// resolving them would, and it stops at `/`, or at the module's go.mod before it would stat the module's root.
func OutsideModule(test testing.TB, directory string) string {
	test.Helper()
	return outsideModule(test, directory, osReads)
}

// outsideModule is OutsideModule's work, reading each path through reads.
func outsideModule(test testing.TB, directory string, reads fileReads) string {
	test.Helper()
	workingDirectory, workingDirectoryError := os.Getwd()
	if workingDirectoryError != nil {
		test.Fatal(workingDirectoryError)
	}
	module := workingDirectory
	var moduleFile fs.FileInfo
	for {
		information, statError := reads.stat(filepath.Join(module, "go.mod"))
		if statError == nil {
			moduleFile = information
			break
		}
		parent := filepath.Dir(module)
		if parent == module {
			test.Fatalf("no go.mod above %s, so there is no module to be outside of", workingDirectory)
		}
		module = parent
	}
	absolute, absoluteError := filepath.Abs(directory)
	if absoluteError != nil {
		test.Fatal(absoluteError)
	}
	separator := string(filepath.Separator)
	fileSystemRoot, rootError := reads.stat(separator)
	if rootError != nil {
		test.Fatal(rootError)
	}
	// Joined by hand, since filepath.Join would clean each ".." away against the name instead of the link's target.
	for reached := absolute; ; reached += separator + ".." {
		information, statError := reads.stat(reached + separator + "go.mod")
		if statError == nil && os.SameFile(information, moduleFile) {
			test.Fatalf(
				"%s is inside the module at %s, so the go command run there reads the module's code: call RecordBuildInputs for it",
				directory,
				module,
			)
		}
		here, hereError := reads.stat(reached)
		if hereError != nil {
			test.Fatal(hereError)
		}
		if os.SameFile(here, fileSystemRoot) {
			return directory
		}
	}
}

// moduleFiles are the files a build resolves a module through, from its GoMod as go list names it: that file, and a
// go.sum beside it when it is a module's own go.mod. A module from the module cache has its go.mod named by the cache's
// `<version>.mod` in its download directory, which holds no go.sum, so naming one there would open a path no module
// ever has; the go.sum of the main module that pins it covers it.
func moduleFiles(goMod string) []string {
	if filepath.Base(goMod) != "go.mod" {
		return []string{goMod}
	}
	return []string{goMod, filepath.Join(filepath.Dir(goMod), "go.sum")}
}

// isSumFile is whether path is a go.sum or a go.work.sum, which a module or a workspace may lack.
func isSumFile(path string) bool {
	return strings.HasSuffix(path, "go.sum") || strings.HasSuffix(path, "go.work.sum")
}
