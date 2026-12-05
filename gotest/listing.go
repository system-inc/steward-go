package gotest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// Go runs the go command in directory with arguments and answers what it wrote on standard output, or an error when
// go couldn't be run or exited with another code than 0. RunGo is the go on the path, under this process's
// environment; a test hands a fake that answers recorded output, so no test starts go.
type Go func(directory string, arguments ...string) (string, error)

// RunGo runs the go on the path in directory with arguments, under this process's environment, and answers its
// standard output. A run that fails, or exits with another code than 0, is an error naming the command and carrying
// what it wrote on standard error.
func RunGo(directory string, arguments ...string) (string, error) {
	command := exec.Command("go", arguments...)
	command.Dir = directory
	output, outputError := command.Output()
	if outputError != nil {
		standardError := ""
		var exitError *exec.ExitError
		if errors.As(outputError, &exitError) {
			standardError = strings.TrimSpace(string(exitError.Stderr))
		}
		return "", fmt.Errorf("go %s: %w\n%s", strings.Join(arguments, " "), outputError, standardError)
	}
	return string(output), nil
}

// listedFields are the fields of go list's -json output that name what a package's build reads, asked of go list so
// it prints nothing else. Each is a field of buildPackage, by go list's own name.
var listedFields = []string{
	"Dir",
	"Standard",
	"GoFiles",
	"CgoFiles",
	"CFiles",
	"CXXFiles",
	"MFiles",
	"HFiles",
	"FFiles",
	"SFiles",
	"SwigFiles",
	"SwigCXXFiles",
	"SysoFiles",
	"IgnoredGoFiles",
	"IgnoredOtherFiles",
	"EmbedFiles",
	"Module",
}

// buildPackage is what RecordBuildInputs reads of one object of go list's -json output: the package's directory,
// whether it is the standard library's, the lists of files a build of it reads, and its module's go.mod. A field whose
// name this library spells apart from go list's is tagged with go list's.
type buildPackage struct {
	Directory         string `json:"Dir"`
	Standard          bool
	GoFiles           []string
	CgoFiles          []string
	CFiles            []string
	CxxFiles          []string `json:"CXXFiles"`
	MFiles            []string
	HFiles            []string
	FFiles            []string
	SFiles            []string
	SwigFiles         []string
	SwigCxxFiles      []string `json:"SwigCXXFiles"`
	SysoFiles         []string
	IgnoredGoFiles    []string
	IgnoredOtherFiles []string
	EmbedFiles        []string
	Module            *buildModule
}

// buildModule is what RecordBuildInputs reads of a listed package's module: the go.mod go resolved it through, a main
// module's own or a module cache's `<version>.mod`, and empty for a package in no module.
type buildModule struct {
	GoMod string
}

// readFiles are the names of the files a build of the package reads, list by list: the files it compiles or links, the
// headers its cgo and assembly include from the package's directory and the files it embeds, then the files a build
// constraint leaves out, so no build tag leaves a file out of the key. A package's test variant names its test files
// in these lists too. Each name is as go list printed it: relative to the package's directory, or absolute in go's own
// build cache for the test main go generates.
func (listed buildPackage) readFiles() []string {
	var names []string
	for _, list := range [][]string{
		listed.GoFiles,
		listed.CgoFiles,
		listed.CFiles,
		listed.CxxFiles,
		listed.MFiles,
		listed.HFiles,
		listed.FFiles,
		listed.SFiles,
		listed.SwigFiles,
		listed.SwigCxxFiles,
		listed.SysoFiles,
		listed.EmbedFiles,
		listed.IgnoredGoFiles,
		listed.IgnoredOtherFiles,
	} {
		names = append(names, list...)
	}
	return names
}

// decodeListing reads go list's -json output, a stream of objects, into its packages in go's order: dependencies first
// under -deps. The empty output is no packages. Anything that isn't a stream of objects, a value of another type or
// one cut short, is refused, named by its place in the stream, since a null would read as a package with nothing in it.
func decodeListing(output string) ([]buildPackage, error) {
	var packages []buildPackage
	decoder := json.NewDecoder(strings.NewReader(output))
	for {
		index := len(packages)
		// The decoder stops at the end of the value before, so the next one starts at its offset, after any white space.
		next := bytes.TrimLeft([]byte(output[decoder.InputOffset():]), " \t\r\n")
		if len(next) == 0 {
			return packages, nil
		}
		if next[0] != '{' {
			return nil, fmt.Errorf("reading go list's output, object %d: %.40q isn't an object", index, next)
		}
		packages = append(packages, buildPackage{})
		if decodeError := decoder.Decode(&packages[index]); decodeError != nil {
			return nil, fmt.Errorf("reading go list's output, object %d: %w", index, decodeError)
		}
	}
}
