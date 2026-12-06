package gotest

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// Platform is one target a build is for: an operating system and an architecture, by go's own names, the values of
// `GOOS` and `GOARCH`, such as "linux" and "amd64". `go tool dist list` prints every pair go builds for.
type Platform struct {
	// OperatingSystem is the platform's `GOOS`.
	OperatingSystem string
	// Architecture is the platform's `GOARCH`.
	Architecture string
}

// String is the platform as go spells a pair, `GOOS/GOARCH`.
func (platform Platform) String() string {
	return platform.OperatingSystem + "/" + platform.Architecture
}

// PlatformPackage is one package as ListAcrossPlatforms answers it: what is the same on every platform, the platforms
// that build it, and each list of its files as the union over them, each sorted, without duplicates, and nil when
// empty. Each name is as go list prints it, relative to Directory. The lists are go list's own, by its names, but for
// the two this library spells apart (buildPackage).
type PlatformPackage struct {
	// ImportPath, Name and Directory are the same on every platform that lists the package; ListAcrossPlatforms
	// refuses a path whose name or directory differs, since that is two packages under one path.
	ImportPath string
	Name       string
	Directory  string
	// Platforms are the platforms whose listing holds the package, in the order the caller named them.
	Platforms []Platform

	// The files a build of the package compiles, links, includes or embeds, each the union over every platform and
	// both cgo settings: a file in one is in the list it was in wherever it was listed.
	GoFiles      []string
	CgoFiles     []string
	CFiles       []string
	CxxFiles     []string
	MFiles       []string
	HFiles       []string
	FFiles       []string
	SFiles       []string
	SwigFiles    []string
	SwigCxxFiles []string
	SysoFiles    []string
	EmbedFiles   []string
	// The package's test files, its own and its external package's, and the files each embeds, the same union.
	TestGoFiles     []string
	XTestGoFiles    []string
	TestEmbedFiles  []string
	XTestEmbedFiles []string
	// IgnoredGoFiles and IgnoredOtherFiles are the files the build constraints left out of every listing that holds
	// the package: a file one platform leaves out and another compiles is in the list it is compiled in, and never
	// here. So every file go list names is in exactly one list.
	IgnoredGoFiles    []string
	IgnoredOtherFiles []string
}

// platformListedFields are the fields ListAcrossPlatforms asks of go list: listedFields, which name what a build
// reads, and beside them what names a package and its tests and what go list -e reports in it.
var platformListedFields = slices.Concat(listedFields, []string{
	"ImportPath",
	"Name",
	"ForTest",
	"TestGoFiles",
	"XTestGoFiles",
	"TestEmbedFiles",
	"XTestEmbedFiles",
	"Error",
	"DepsErrors",
})

// cgoSettings are the values of `CGO_ENABLED` ListAcrossPlatforms lists each platform under, on and then off.
var cgoSettings = []string{"1", "0"}

// ListAcrossPlatforms lists the packages patterns match, run from directory through run, RunGoWithVariables for the
// go on the path, as the union over platforms: a map of a project's packages and their files, or the files a job must
// copy, holds on every platform the project builds for only when a file behind `//go:build windows` or named
// `_linux_arm64.go` is in it wherever it was written. It answers each package once, by import path, in import path
// order, with each file list the union over every listing that holds the package (PlatformPackage), and a package
// only some platforms build is there with those platforms alone.
//
// Each platform is a `go list -e -test` of patterns with exactly that platform's `GOOS` and `GOARCH` set, and nothing
// else of the environment run gives go changed, so a caller's `GOFLAGS` and its tags still hold. -test is asked
// because go resolves the files a package's tests embed only then; the test variants and test mains it lists beside
// each package are passed over, as never packages of their own.
//
// Each platform is listed twice, under `CGO_ENABLED=1` and then `CGO_ENABLED=0`, since cgo is a build constraint as
// the platform is and a platform is built both ways: go turns cgo off by default when it cross-compiles, and it
// would list an `import "C"` file as left out, so a map written on one machine would call a cgo file the build on
// another compiles ignored; turned on, it leaves out a `//go:build !cgo` fallback that a build with cgo off
// compiles. Listing compiles nothing, so cgo on asks for no C compiler, on any platform.
//
// Each platform is checked first against `go tool dist list`, the pairs the toolchain builds for, since go list lists
// a pair it doesn't know as any other. A go list that fails on one platform fails the whole listing, naming the
// platform and cgo setting, with go's error. An error go list -e reports in a package, its own or an import's, a test
// variant's among them, fails it the same way, each in go's words, as a go list without -e would have failed, with
// one exception: a package all of whose Go files the platform's constraints leave out is absent on that platform
// rather than an error, as go's walk of a wildcard leaves it out, so a pattern naming a package only some platforms
// build lists it. One that no platform builds is refused. A package whose name or directory differs between two
// listings is refused, naming both.
func ListAcrossPlatforms(directory string, run GoWithVariables, platforms []Platform, patterns ...string) (
	[]PlatformPackage, error,
) {
	if len(platforms) == 0 {
		return nil, errors.New("listing across platforms: no platform was named")
	}
	var named []Platform
	for _, platform := range platforms {
		if platform.OperatingSystem == "" || platform.Architecture == "" {
			// go reads an empty GOOS or GOARCH as the host's, so the listing would hold this machine in its place.
			return nil, fmt.Errorf("listing across platforms: the platform %s names no operating system or no architecture",
				platform)
		}
		if !slices.Contains(named, platform) {
			named = append(named, platform)
		}
	}
	// go list lists a pair go doesn't build for as any other, keeping only the files no name or tag excludes, so a
	// misspelled platform would answer a quiet half of the map: each is checked against the toolchain's own pairs.
	pairs, pairsError := run(directory, nil, "tool", "dist", "list")
	if pairsError != nil {
		return nil, fmt.Errorf("listing across platforms, asking go which platforms it builds for: %w", pairsError)
	}
	built := strings.Fields(pairs)
	for _, platform := range named {
		if !slices.Contains(built, platform.String()) {
			return nil, fmt.Errorf("listing across platforms: go builds for no platform %s, by `go tool dist list`", platform)
		}
	}
	arguments := append([]string{"list", "-e", "-test", "-json=" + strings.Join(platformListedFields, ",")}, patterns...)
	unions := map[string]*platformUnion{}
	excluded := map[string]bool{}
	for _, platform := range named {
		for _, cgo := range cgoSettings {
			listing := platform.String() + " with CGO_ENABLED=" + cgo
			variables := []string{"GOOS=" + platform.OperatingSystem, "GOARCH=" + platform.Architecture, "CGO_ENABLED=" + cgo}
			output, runError := run(directory, variables, arguments...)
			if runError != nil {
				return nil, fmt.Errorf("go list on %s: %w", listing, runError)
			}
			packages, decodeError := decodeListing(output)
			if decodeError != nil {
				return nil, fmt.Errorf("go list on %s, in %s: %w", listing, directory, decodeError)
			}
			if reported := reportedErrors(packages); len(reported) > 0 {
				return nil, fmt.Errorf("go list on %s:\n%s", listing, strings.Join(reported, "\n"))
			}
			tested := map[string]bool{}
			for _, listed := range packages {
				if listed.ForTest == "" {
					tested[listed.ImportPath] = true
				}
			}
			for _, listed := range packages {
				if excludedByConstraints(listed) {
					excluded[listed.ImportPath] = true
					continue
				}
				// A test variant is named `p [p.test]` and tests p; a test main is `p.test`, package main, whose one Go
				// file go generated in its build cache.
				testedPath, isTestMain := strings.CutSuffix(listed.ImportPath, ".test")
				if listed.ForTest != "" || (isTestMain && listed.Name == "main" && tested[testedPath]) {
					continue
				}
				union, seen := unions[listed.ImportPath]
				if !seen {
					union = &platformUnion{
						listing: listing,
						unioned: PlatformPackage{ImportPath: listed.ImportPath, Name: listed.Name, Directory: listed.Directory},
					}
					unions[listed.ImportPath] = union
				}
				if joinError := union.join(platform, listing, listed); joinError != nil {
					return nil, joinError
				}
			}
		}
	}
	for _, importPath := range slices.Sorted(maps.Keys(excluded)) {
		if unions[importPath] == nil {
			return nil, fmt.Errorf("listing across platforms: package %s: build constraints exclude all Go files on every "+
				"platform listed, %s", importPath, platformNames(named))
		}
	}
	answered := make([]PlatformPackage, 0, len(unions))
	for _, union := range unions {
		answered = append(answered, union.finish())
	}
	slices.SortFunc(answered, func(one PlatformPackage, other PlatformPackage) int {
		return strings.Compare(one.ImportPath, other.ImportPath)
	})
	return answered, nil
}

// platformUnion is one package's PlatformPackage as ListAcrossPlatforms gathers it, its lists unsorted until finish,
// and the listing that first held it, named for a refusal.
type platformUnion struct {
	listing string
	unioned PlatformPackage
}

// join adds listed, the package as the listing on platform named listing holds it, to the union, refusing a name or a
// directory other than the first listing's.
func (union *platformUnion) join(platform Platform, listing string, listed buildPackage) error {
	for _, field := range []struct{ name, first, now string }{
		{"name", union.unioned.Name, listed.Name},
		{"directory", union.unioned.Directory, listed.Directory},
	} {
		if field.first != field.now {
			return fmt.Errorf("listing across platforms: package %s has the %s %q on %s and %q on %s, so it is two packages "+
				"under one import path", listed.ImportPath, field.name, field.first, union.listing, field.now, listing)
		}
	}
	if !slices.Contains(union.unioned.Platforms, platform) {
		union.unioned.Platforms = append(union.unioned.Platforms, platform)
	}
	lists := union.unioned.fileLists()
	for index, files := range listed.fileLists() {
		*lists[index] = append(*lists[index], files...)
	}
	return nil
}

// finish is the union with each list sorted and without duplicates, and each ignored list less every file a listing
// compiled.
func (union *platformUnion) finish() PlatformPackage {
	finished := union.unioned
	for _, list := range finished.fileLists() {
		*list = sortedSet(*list)
	}
	finished.IgnoredGoFiles = without(finished.IgnoredGoFiles, finished.GoFiles, finished.CgoFiles, finished.TestGoFiles,
		finished.XTestGoFiles)
	finished.IgnoredOtherFiles = without(finished.IgnoredOtherFiles, finished.CFiles, finished.CxxFiles, finished.MFiles,
		finished.HFiles, finished.FFiles, finished.SFiles, finished.SwigFiles, finished.SwigCxxFiles, finished.SysoFiles)
	return finished
}

// fileLists are the package's file lists, in the order buildPackage.fileLists answers go list's.
func (unioned *PlatformPackage) fileLists() []*[]string {
	return []*[]string{
		&unioned.GoFiles, &unioned.CgoFiles, &unioned.CFiles, &unioned.CxxFiles, &unioned.MFiles, &unioned.HFiles,
		&unioned.FFiles, &unioned.SFiles, &unioned.SwigFiles, &unioned.SwigCxxFiles, &unioned.SysoFiles,
		&unioned.EmbedFiles, &unioned.TestGoFiles, &unioned.XTestGoFiles, &unioned.TestEmbedFiles,
		&unioned.XTestEmbedFiles, &unioned.IgnoredGoFiles, &unioned.IgnoredOtherFiles,
	}
}

// fileLists are the listed package's file lists, in the order PlatformPackage.fileLists answers its own.
func (listed buildPackage) fileLists() [][]string {
	return [][]string{
		listed.GoFiles, listed.CgoFiles, listed.CFiles, listed.CxxFiles, listed.MFiles, listed.HFiles, listed.FFiles,
		listed.SFiles, listed.SwigFiles, listed.SwigCxxFiles, listed.SysoFiles, listed.EmbedFiles, listed.TestGoFiles,
		listed.XTestGoFiles, listed.TestEmbedFiles, listed.XTestEmbedFiles, listed.IgnoredGoFiles,
		listed.IgnoredOtherFiles,
	}
}

// excludedByConstraints reports whether go list -e reported listed as a package whose Go files the build constraints
// all leave out: go/build's NoGoError for a directory with Go files left out and none kept, a test file among the
// kept, in go's own words. A directory with no Go files at all is no such package, and is reported as an error.
func excludedByConstraints(listed buildPackage) bool {
	return listed.Error != nil && strings.HasPrefix(listed.Error.Err, "build constraints exclude all Go files") &&
		len(listed.IgnoredGoFiles) > 0 &&
		len(listed.GoFiles)+len(listed.CgoFiles)+len(listed.TestGoFiles)+len(listed.XTestGoFiles) == 0
}

// reportedErrors are the errors go list -e reported in packages, each its package's import path then go's place and
// words, in listing order and each once, but for a package the constraints leave out (excludedByConstraints).
func reportedErrors(packages []buildPackage) []string {
	var reported []string
	for _, listed := range packages {
		if excludedByConstraints(listed) {
			continue
		}
		for _, each := range append([]*listedError{listed.Error}, listed.DepsErrors...) {
			if each == nil {
				continue
			}
			line := "package " + listed.ImportPath + ": " + each.String()
			if !slices.Contains(reported, line) {
				reported = append(reported, line)
			}
		}
	}
	return reported
}

// sortedSet is names sorted and without duplicates, nil when there are none.
func sortedSet(names []string) []string {
	if len(names) == 0 {
		return nil
	}
	return slices.Compact(slices.Sorted(slices.Values(names)))
}

// without is names, sorted, less every name in any of others, nil when none is left.
func without(names []string, others ...[]string) []string {
	var kept []string
	for _, name := range names {
		if !slices.ContainsFunc(others, func(other []string) bool { return slices.Contains(other, name) }) {
			kept = append(kept, name)
		}
	}
	return kept
}

// platformNames are platforms as go spells each, joined by commas.
func platformNames(platforms []Platform) string {
	names := make([]string, 0, len(platforms))
	for _, platform := range platforms {
		names = append(names, platform.String())
	}
	return strings.Join(names, ", ")
}
