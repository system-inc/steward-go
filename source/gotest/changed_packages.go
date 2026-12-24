package gotest

import (
	"bytes"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/system-inc/steward-go/source/steward"
)

// requirementFiles are the names of the files that say what a module requires, at any depth: a change to one can reach
// every package of the module, or of every module a workspace holds, whatever its imports say.
var requirementFiles = []string{"go.mod", "go.sum", "go.work", "go.work.sum"}

// Changed reads the paths the run changes, as steward.Context.ChangedPaths reads them, for a step that judges Go
// packages: a change it reads that touches a go.mod, a go.sum, a go.work or a go.work.sum, at any depth, is answered
// whole, naming the file, since what a module requires reaches every package without a line of its imports changing.
// Every change ChangedPaths can't read is answered whole as it says, on any run reason but Preview and Local among
// them.
func Changed(stepContext *steward.Context) steward.ChangedPaths {
	changed := stepContext.ChangedPaths()
	if !changed.Known {
		return changed
	}
	for _, changedPath := range changed.Paths {
		if slices.Contains(requirementFiles, path.Base(changedPath)) {
			return steward.ChangedPaths{Whole: fmt.Sprintf("the change touches %s, and what a module requires reaches "+
				"every package", changedPath)}
		}
	}
	return changed
}

// Scope is what Importers and Readers select over.
type Scope struct {
	// Plan is the modules whose packages are listed, and the flags and environment each go list runs with, as
	// ListPackages reads them: empty Modules is every module judged, GOOS among Variables chooses the platform, and Tags
	// the tags, so a tier's test file is listed with its package when the tier's tag is among them. A test job's own
	// Tags belong here too, since nothing here reads a test plan's jobs: left out, a change that only the job's tagged
	// test files read doesn't select their package. Its Packages and VetTags aren't read.
	Plan ModulesPlan
	// Reads name the paths a package reads that none of its file lists hold, such as its tests' testdata, so a change
	// to one reaches that package rather than making the selection whole.
	Reads []PackageReads
}

// PackageReads names paths a package reads beyond its own files.
type PackageReads struct {
	// Pattern names the paths, as steward.MatchPath reads it, such as `source/report/testdata/` or `wire/`.
	Pattern string
	// Packages are the import paths of the packages that read them, each one go list lists among the scope's.
	Packages []string
}

// Selection is the packages a scoped step judges, as Importers and Readers answer them. Its zero value judges the
// whole tree, so a Selection no one made never lets a step judge less.
type Selection struct {
	// Scoped is true only when Packages are every package the change can reach. False, the step judges the whole
	// tree, and Whole says why.
	Scoped bool
	// Packages are the packages selected, module by module in the order the scope's modules are listed, each module's
	// sorted, and a module with none left out, as a Plan's Directory and Packages take them. Never empty when Scoped,
	// and empty when it isn't.
	Packages []ModulePackages
	// Whole is why the step judges the whole tree, in words for a person, empty when Scoped.
	Whole string
}

// ImportPaths are every package selected, sorted, as ModulesPlan.Packages takes them.
func (selection Selection) ImportPaths() []string {
	paths := []string{}
	for _, module := range selection.Packages {
		paths = append(paths, module.Packages...)
	}
	slices.Sort(paths)
	return paths
}

// Importers selects the packages go vet and go build judge for changed, as Changed reads it: the changed packages, and
// every package that imports one, through its own imports, its tests' or its external tests', each reached through
// any number of packages. A package reaches on through what it imports itself, as go list's Deps of it say, and its
// tests reach through whatever they import, as the Deps of its test binary say. A test's imports change nothing a
// package hands its importers, so a package whose tests alone reach a changed one is selected and selects nothing
// that imports it. Importers holds every package Readers holds, and beside them each package with no tests that
// imports a changed one.
//
// A changed path reaches its package through the file lists go list names, read by mapChangedPaths. The selection is
// whole, saying why, whenever the change can't be read as packages: a change Changed reads whole, a change of no path,
// a path no package names, or a listed package go list reports an error in, since its imports may then be read short.
// It says on the step's standard output how many packages it judges and which, or why it judges every one. It writes
// no Finding, since a Finding is a problem a check reported: the report names a scoped step's packages through the
// Units the step's run of them writes, one a package, as RunTests and, with ModulesPlan.Packages named, VetModules and
// BuildModules write them. It tells the steward what part of the tree the step judges, through
// steward.Context.JudgesPart, `14 of 140 packages: the 3 changed and their importers`, which the steward writes as the
// scope of the step's end, or that it judges the whole, through steward.Context.JudgesWhole, when the selection is
// whole or holds every package listed.
func Importers(stepContext *steward.Context, changed steward.ChangedPaths, scope Scope) (Selection, error) {
	return selectPackages(stepContext, changed, scope, reach{
		words:     "the packages it changes and every package that imports one",
		followers: "importers",
		reaches: func(listing *scopeListing, listed buildPackage, changed map[string]bool) bool {
			return slices.ContainsFunc(listed.Deps, func(dependency string) bool { return changed[dependency] }) ||
				listing.testBinaryReaches(listed.ImportPath, changed)
		},
	})
}

// Readers selects the packages go test judges for changed, as Changed reads it: the changed packages, and every package
// whose test binary depends on one, as go list -test's Deps of the binary say, through its tests, its external tests
// and whatever they import. A package with no test files builds no test binary, so only a change to it selects it. It
// is whole when Importers is, for the same reasons, and says what it judges as Importers does, its scope `12 of 140
// packages: the 3 changed and their readers`.
func Readers(stepContext *steward.Context, changed steward.ChangedPaths, scope Scope) (Selection, error) {
	return selectPackages(stepContext, changed, scope, reach{
		words:     "the packages it changes and every package whose tests read one",
		followers: "readers",
		reaches: func(listing *scopeListing, listed buildPackage, changed map[string]bool) bool {
			return listing.testBinaryReaches(listed.ImportPath, changed)
		},
	})
}

// testBinaryReaches says whether the test binary of the package importPath depends on a changed package. A binary
// depends on packages built again for it, `<path> [<path>.test]`, which are those packages changed.
func (listing *scopeListing) testBinaryReaches(importPath string, changed map[string]bool) bool {
	binary, tested := listing.testBinaries[importPath]
	return tested && slices.ContainsFunc(binary.Deps, func(dependency string) bool {
		dependencyPath, _, _ := strings.Cut(dependency, " [")
		return changed[dependencyPath]
	})
}

// reach is what one selection follows: whether a listed package is reached from the changed ones, how the step's
// standard output says what it judges, and what the step's scope calls the packages reached beside the changed ones.
type reach struct {
	words     string
	followers string
	reaches   func(listing *scopeListing, listed buildPackage, changed map[string]bool) bool
}

// scopeListedFields are the fields Importers and Readers ask of go list: what names a package, its test variants and
// the errors in it, every file list, and its imports and dependencies.
var scopeListedFields = slices.Concat(platformListedFields, []string{"Imports", "TestImports", "XTestImports", "Deps"})

// scopeListing is what go list -test lists in the scope's modules.
type scopeListing struct {
	// packages are each module's own packages by import path, never a test variant or a test binary.
	packages map[string]buildPackage
	// modules name the module that listed each package, and order the modules as they were listed.
	modules     map[string]string
	moduleOrder []string
	// testBinaries are each package's test binary, `<path>.test`, by the path of the package it tests.
	testBinaries map[string]buildPackage
	// directories are each package's directory, relative to the tree with forward slashes, by import path.
	directories map[string]string
	// unloaded names a package go list reports an error in, empty when it reports none.
	unloaded string
}

// selectPackages is Importers' and Readers' work: the change read as packages, and those the reach follows from them.
func selectPackages(stepContext *steward.Context, changed steward.ChangedPaths, scope Scope, followed reach) (Selection, error) {
	for _, reads := range scope.Reads {
		if _, failure := steward.MatchPath(reads.Pattern, "go.mod"); failure != nil {
			return Selection{}, failure
		}
		if len(reads.Packages) == 0 {
			return Selection{}, fmt.Errorf("the scope names the paths %s as read, and names no package that reads them", reads.Pattern)
		}
	}
	whole := func(reason string) (Selection, error) {
		_, _ = fmt.Fprintf(stepContext.StandardOutput, "judging every package: %s\n", reason)
		stepContext.JudgesWhole()
		return Selection{Whole: reason}, nil
	}
	if !changed.Known {
		return whole(changed.Whole)
	}
	if len(changed.Paths) == 0 {
		return whole("the change touches no path")
	}
	listing, failure := listScope(stepContext, scope.Plan)
	if failure != nil {
		return Selection{}, failure
	}
	if listing.unloaded != "" {
		return whole(fmt.Sprintf("go list reports an error in %s, so what it imports may be read short", listing.unloaded))
	}
	changedPackages, unmapped, failure := mapChangedPaths(listing, changed.Paths, scope.Reads)
	if failure != nil {
		return Selection{}, failure
	}
	if unmapped != "" {
		return whole(fmt.Sprintf("the change touches %s, which no package's files name and the scope names no reader "+
			"of", unmapped))
	}
	byModule := map[string][]string{}
	for importPath, listed := range listing.packages {
		if changedPackages[importPath] || followed.reaches(listing, listed, changedPackages) {
			byModule[listing.modules[importPath]] = append(byModule[listing.modules[importPath]], importPath)
		}
	}
	selection := Selection{Scoped: true, Packages: []ModulePackages{}}
	for _, module := range listing.moduleOrder {
		if packages := byModule[module]; len(packages) > 0 {
			slices.Sort(packages)
			selection.Packages = append(selection.Packages, ModulePackages{Module: module, Packages: packages})
		}
	}
	selected := selection.ImportPaths()
	if len(selected) == 0 {
		// Every changed path maps to a listed package, which is selected, so this is never reached.
		return whole("the change reaches no package listed")
	}
	_, _ = fmt.Fprintf(stepContext.StandardOutput, "judging %d of %d packages, %s:\n  %s\n", len(selected),
		len(listing.packages), followed.words, strings.Join(selected, "\n  "))
	// A selection that reached every package listed judged the whole, and says so, so its end reads as whole.
	if len(selected) == len(listing.packages) {
		stepContext.JudgesWhole()
		return selection, nil
	}
	if failure := stepContext.JudgesPart(fmt.Sprintf("%d of %d packages: the %d changed and their %s", len(selected),
		len(listing.packages), len(changedPackages), followed.followers)); failure != nil {
		return Selection{}, failure
	}
	return selection, nil
}

// listScope lists every package of the plan's modules with its test variants, each module's as
// `go list -e -json -test ./...` finds them run from the module's own directory in the checkout, as
// ListPackages runs its listing. A go list that fails answers an error naming the module, or, when it failed only for
// a module it couldn't fetch, what judgeModuleMissing answers, one that answers a pattern in place of a package is refused,
// and a module that lists no package is refused, as ListPackages answers and refuses them.
func listScope(stepContext *steward.Context, plan ModulesPlan) (*scopeListing, error) {
	if planError := checkModulesPlan(plan); planError != nil {
		return nil, planError
	}
	modules := plan.Modules
	if len(modules) == 0 {
		listed, failure := modulesUnderTest(stepContext)
		if failure != nil {
			return nil, failure
		}
		modules = listed
	}
	// go list runs in the checkout and names each package's directory there, so the checkout is the root its
	// directories are read from.
	treeRoots := []string{filepath.Clean(stepContext.WorkingDirectory)}
	if resolved, resolveFailure := filepath.EvalSymlinks(stepContext.WorkingDirectory); resolveFailure == nil && resolved != treeRoots[0] {
		treeRoots = append(treeRoots, resolved)
	}
	arguments := slices.Concat([]string{"list", "-e", "-json=" + strings.Join(scopeListedFields, ","), "-test"},
		tagsArguments(plan.Tags), plan.Flags, []string{"./..."})
	listing := &scopeListing{
		packages:     map[string]buildPackage{},
		modules:      map[string]string{},
		testBinaries: map[string]buildPackage{},
		directories:  map[string]string{},
	}
	for _, module := range modules {
		// A tool's directory is relative to the root with no `.` segment, so the root's own module runs in the root.
		directory := module
		if module == RootModule {
			directory = ""
		}
		var output bytes.Buffer
		result, failure := stepContext.RunTool(steward.Tool{
			Name:           "go",
			UnderTest:      true,
			Arguments:      arguments,
			Directory:      directory,
			StandardOutput: &output,
			Variables:      plan.Variables,
			Unset:          plan.Unset,
		})
		if failure != nil {
			return nil, failure
		}
		if missing := moduleMissingFrom(result); missing != "" {
			verdict, failure := judgeModuleMissing(stepContext, "go list in "+module, module, missing, outputLines(result))
			if failure != nil {
				return nil, failure
			}
			return nil, verdict
		}
		if result.Failed() {
			return nil, fmt.Errorf("go list couldn't list the packages of %s, exiting %d: %s", module, result.ExitCode,
				strings.Join(result.Lines(), "\n"))
		}
		packages, failure := decodeListing(output.String())
		if failure != nil {
			return nil, fmt.Errorf("go list's listing of %s doesn't read: %w", module, failure)
		}
		if failure := listing.add(module, packages, treeRoots, result); failure != nil {
			return nil, failure
		}
		if !slices.Contains(listing.moduleOrder, module) {
			return nil, refuseEmptyModule(stepContext, plan, module, directory)
		}
	}
	return listing, nil
}

// add takes one module's listing into the scope's: its packages, their directories and their test binaries.
func (listing *scopeListing) add(module string, packages []buildPackage, treeRoots []string, result steward.ToolResult) error {
	tested := map[string]bool{}
	for _, listed := range packages {
		if listed.ForTest != "" {
			tested[listed.ForTest] = true
		}
	}
	for _, listed := range packages {
		if listed.Error != nil && listing.unloaded == "" {
			listing.unloaded = listed.ImportPath
		}
		if len(listed.DepsErrors) > 0 && listing.unloaded == "" {
			listing.unloaded = listed.ImportPath
		}
		if listed.ForTest != "" {
			continue
		}
		// A test binary is `<path>.test`, beside a test variant of the package it tests.
		if testedPath, isBinary := strings.CutSuffix(listed.ImportPath, ".test"); isBinary && tested[testedPath] {
			listing.testBinaries[testedPath] = listed
			continue
		}
		if listed.ImportPath == "" || isPackagePattern(listed.ImportPath) {
			return steward.Refuse(fmt.Sprintf("go list answered %q in %s rather than an import path, so it found no "+
				"package there to judge: %s", listed.ImportPath, module, strings.Join(result.Lines(), "\n")))
		}
		if _, seen := listing.packages[listed.ImportPath]; seen {
			continue
		}
		listing.packages[listed.ImportPath] = listed
		listing.modules[listed.ImportPath] = module
		if !slices.Contains(listing.moduleOrder, module) {
			listing.moduleOrder = append(listing.moduleOrder, module)
		}
		if directory, inTree := relativeToTree(treeRoots, listed.Directory); inTree {
			listing.directories[listed.ImportPath] = directory
		}
	}
	return nil
}

// relativeToTree is directory, as go list names it, from the tree's root with forward slashes, `.` for the root
// itself; false when it lies outside the tree, as the module cache's and the standard library's do. Each of roots is
// the tree's root, as handed and with its links followed.
func relativeToTree(roots []string, directory string) (string, bool) {
	if directory == "" {
		return "", false
	}
	for _, root := range roots {
		relative, failure := filepath.Rel(root, filepath.Clean(directory))
		if failure == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			return filepath.ToSlash(relative), true
		}
	}
	return "", false
}

// mapChangedPaths reads each changed path as the packages it changes, answering them, or the first path that maps to
// none. A path reaches a package through any of the lists go list names its files in: those it compiles, links and
// includes, those a build constraint leaves out here, such as a `_windows.go` changed on darwin, its tests', and what
// it and its tests embed. Any of reads whose pattern matches it reaches the packages it names, each of which must be
// one go list lists. A `.go` file in a package's directory that no list names, as one deleted, maps to that package,
// the one package a Go file there can belong to.
func mapChangedPaths(listing *scopeListing, changedPaths []string, reads []PackageReads) (map[string]bool, string, error) {
	filePackages := map[string][]string{}
	directoryPackages := map[string]string{}
	for importPath, listed := range listing.packages {
		directory, inTree := listing.directories[importPath]
		if !inTree {
			continue
		}
		directoryPackages[directory] = importPath
		for _, list := range listed.fileLists() {
			for _, name := range list {
				file := path.Join(directory, filepath.ToSlash(name))
				filePackages[file] = append(filePackages[file], importPath)
			}
		}
	}
	changed := map[string]bool{}
	for _, changedPath := range changedPaths {
		reached := slices.Clone(filePackages[changedPath])
		for _, read := range reads {
			// Every pattern was checked as the selection began, so MatchPath answers no error here.
			if matched, _ := steward.MatchPath(read.Pattern, changedPath); !matched {
				continue
			}
			for _, importPath := range read.Packages {
				if _, listed := listing.packages[importPath]; !listed {
					return nil, "", steward.Refuse(fmt.Sprintf("the scope names %s as reading %s, and go list lists "+
						"no such package among the scope's", importPath, read.Pattern))
				}
				reached = append(reached, importPath)
			}
		}
		if importPath, inPackage := directoryPackages[path.Dir(changedPath)]; len(reached) == 0 && inPackage &&
			strings.HasSuffix(changedPath, ".go") {
			reached = append(reached, importPath)
		}
		if len(reached) == 0 {
			return nil, changedPath, nil
		}
		for _, importPath := range reached {
			changed[importPath] = true
		}
	}
	return changed, "", nil
}
