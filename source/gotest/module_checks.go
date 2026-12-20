package gotest

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/system-inc/steward-go/source/gomodule"
	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// ModulesPlan is what VetModules and BuildModules run over each module with.
type ModulesPlan struct {
	// Modules are the module directories to run in, as Modules names them. Empty is every module judged, as VetModules
	// reads them.
	Modules []string
	// Packages are the import paths VetModules and BuildModules run over, as go list names them: never a pattern,
	// since each runs in the module that holds it, read from its import path, and a pattern names no module. Empty is
	// `./...` in each module. Named, each module runs over the packages it holds in place of `./...`, and a module that
	// holds none of them doesn't run. A package is held by the judged module whose path, its go.mod's `module` line,
	// is the longest that is the import path or a prefix of it ending at a slash, as the go command resolves it. A
	// pattern, a package no judged module holds, and a package held by a module Modules leaves out are refused before
	// any go runs. Named, each package is a Unit of its own, by its import path, carrying its module's outcome: Failed
	// when its module's go failed, whichever package go complained about, and Passed only when it passed; empty, each
	// module is one Unit, by its directory. ListPackages lists every package of its modules and reads none of these.
	Packages []string
	// Tags are the build tags every go is handed, as one word, `-tags=<tag>,<tag>`, sorted, after its subcommand and
	// before Flags, IntegrationTag for verify's (tags.go): so ListPackages lists a package whose only test files are
	// the tier's, the scope of Importers and Readers maps the tier's test files to their package, and VetModules and
	// BuildModules build them. Empty builds with no tag.
	Tags []string
	// VetTags are further tag sets VetModules vets every module under, after Tags, one go vet each, such as
	// {WebBrowserTag} and {DeployedTag} for the tiers verify never runs: their files are then type-checked and vetted
	// on every verify, though no go test of it builds them, so they can't go stale unseen. Each set is vetted alone, as
	// `steward test` builds its tier, so a file leaning on another tier's file is found. A set's units are each module's
	// or package's with the set's tags after it, `<module> -tags=web_browser`. An empty set, one that is Tags, and one
	// named twice are refused. BuildModules, ListPackages, Importers and Readers read none of them.
	VetTags [][]string
	// Flags are handed to go after its subcommand and its tags and before `./...` or the packages, such as -mod=mod.
	// A -tags among them is refused, since a build's tags are given as Tags.
	Flags []string
	// Variables are set for each go over the run's own, and Unset are the run's that each go runs without, as a
	// steward.Tool's are.
	Variables map[string]string
	Unset     []string
}

// positionPattern is one line go vet or go build prints about a place in a file: the file, relative to the directory
// go ran in, its line and column, and what it says there. go vet starts the line with `vet: ` when the package's own
// files, its tests among them, don't compile, and that is the same place. Other lines, a `# package` header or the
// indented detail under a type error, are no position.
var positionPattern = regexp.MustCompile(`^(?:vet: )?(?:\./)?([^\s:]+\.go):(\d+):(\d+): (.+)$`)

// VetModules runs `go vet ./...` in each module of the plan, each from its own directory, as one step's work, or with
// the plan's Packages named, go vet over the packages each module holds, in the modules that hold any: a Unit for
// each module that ran, or for each package named, as runInModules says, a Finding with the rule Vet for each place
// go vet names in the project's own files, and a Failure for each module go vet failed in, with its last lines and the
// command that reruns it. Every module is vetted even after one fails, so one run says all there is to fix. It answers steward.ErrStepFailed when any module failed, so a
// step that calls it before more work stops there, and the error that stopped it when go couldn't be run at all. A
// module whose go failed only because go couldn't fetch a module, as moduleMissing reads go's words, is judged by the
// go.sum lines go reads there (judgeModuleMissing): a module go needs that no line names failed, its Failure naming the
// module and version; one whose line is there is the box's module cache's lack, which judged nothing, so its Units are
// Skipped, and it answers steward.NotNow, the box's gap, once every module has run and none failed, since a red
// anywhere is the change's whatever the box lacks.
//
// It judges the change's code, so every go runs as a steward.Tool marked UnderTest, in the checkout, while the places
// go names are read against the tree steward.Context.ChangeTree opens, the change's read-only copy when
// STEWARD_CHANGE_COMMIT names the change, so a file a build added is never the project's. Empty Modules are the
// modules judged there, as Modules reads them.
//
// A place go vet replays from its cache, naming the same file in another checkout, names this tree's file when exactly
// one can be said, as replayedFile says.
//
// Every module is vetted with the plan's Tags, then once more for each of its VetTags, so the files of a tier verify
// never runs are type-checked and vetted too. Before its go vet, each module's test files, or those of the packages it
// holds when Packages are named, are read for a build constraint that negates a tier's tag (tags.go), such as
// `//go:build !integration`: a file built only without the tag drops out of verify, whose go tests are built with it,
// so each is a Finding with the rule TierTag at its constraint's line, and its module a Failure, though go vet passes.
func VetModules(stepContext *steward.Context, plan ModulesPlan) error {
	return runInModules(stepContext, plan, moduleCommand{
		subcommand:     "vet",
		rule:           "Vet",
		failed:         "go vet found problems in ",
		replays:        true,
		vetsTagSets:    true,
		checksTierTags: true,
	})
}

// BuildModules runs `go build ./...` in each module of the plan, each from its own directory, as one step's work, or
// with the plan's Packages named, go build over the packages each module holds, in the modules that hold any, so a
// compile error stops a run before its tests, named by its file and line: a Unit for each module that ran, or for each
// package named, as runInModules says, a Finding with the
// rule Build for each place a compile error names in the project's own files, and a Failure for each module that
// didn't build, with its last lines and the command that reruns it. Every module is built even after one fails, and
// it answers and chooses its tree as VetModules does.
//
// It writes nothing into the project's tree. A module whose `./...`, or whose one package named, is a single main
// package would have its executable written into the module's directory, so every go build is handed `-o` naming the
// null device, which go reads as building every package named and writing no result at all, however many packages
// there are.
func BuildModules(stepContext *steward.Context, plan ModulesPlan) error {
	return runInModules(stepContext, plan, moduleCommand{
		subcommand: "build",
		arguments:  []string{"-o", os.DevNull},
		rule:       "Build",
		failed:     "go build failed in ",
	})
}

// moduleCommand is one go subcommand run in each module: its own arguments before the plan's flags, the rule its
// Findings carry, the start of the message a module it failed in is said with, and whether go replays what it said
// about the same files in another checkout. go vet saves what its analyzers found beside the package's result, so it
// replays, while go caches no compile that failed, so go build's errors always name the tree it ran in. vetsTagSets
// runs it once more under each of the plan's VetTags, and checksTierTags reads each module's test files for a negated
// tier tag first, both VetModules' alone.
type moduleCommand struct {
	subcommand     string
	arguments      []string
	rule           string
	failed         string
	replays        bool
	vetsTagSets    bool
	checksTierTags bool
}

// runInModules runs command in each of the plan's modules, recording what VetModules and BuildModules say they do. A
// module run over `./...` is one Unit, by its directory. A module run over the plan's Packages writes a Unit for each
// package it held, by its import path, each with the module's outcome and seconds, since one go judged them together:
// Failed for every one when that go failed, so a Unit marked Passed never stands for code go complained about, and the
// Findings and the Failure say exactly where, or Skipped when it failed only for a module the box's cache lacks and
// go.sum holds a line for.
//
// Each module runs with the plan's Tags, and when command vets tag sets, once more under each of the plan's VetTags,
// a go each, whose units carry the set's tags after their names. A plan whose tags or flags go can't be handed as it
// says is an error before any go runs (checkModulesPlan).
func runInModules(stepContext *steward.Context, plan ModulesPlan, command moduleCommand) error {
	if planError := checkModulesPlan(plan); planError != nil {
		return planError
	}
	modules := plan.Modules
	// The modules judged are read when the plan names none, and when it names packages, since which module holds a
	// package is decided among every module judged, not only those the plan runs in.
	judged := []string{}
	if len(modules) == 0 || len(plan.Packages) > 0 {
		listed, failure := modulesUnderTest(stepContext)
		if failure != nil {
			return failure
		}
		judged = listed
	}
	if len(modules) == 0 {
		modules = judged
	}
	// The tree the modules are judged in names which file a position means, as positionsIn says, and holds the go.mod
	// that says which packages each module holds.
	tree, failure := stepContext.ChangeTree()
	if failure != nil {
		return failure
	}
	defer tree.Close()
	exists := func(file string) bool {
		_, statFailure := tree.Lstat(filepath.FromSlash(file))
		return statFailure == nil
	}
	held := map[string]modulePackages{}
	if len(plan.Packages) > 0 {
		if held, failure = packagesByModule(tree, judged, modules, plan.Packages); failure != nil {
			return failure
		}
	}
	anyFailed := false
	// heldBack is the first module's go that failed only for a module the box's cache lacks, nil while none has.
	var heldBack error
	tagSets := [][]string{plan.Tags}
	if command.vetsTagSets {
		tagSets = append(tagSets, plan.VetTags...)
	}
	for _, module := range modules {
		named := []string{"./..."}
		if len(plan.Packages) > 0 {
			named = held[module].importPaths
			if len(named) == 0 {
				continue
			}
		}
		if command.checksTierTags {
			negated, failure := checkTierTagsIn(stepContext, tree, module, held[module].directories)
			if failure != nil {
				return failure
			}
			anyFailed = anyFailed || negated
		}
		// A tool's directory is relative to the root with no `.` segment, so the root's own module runs in the root.
		directory := module
		if module == RootModule {
			directory = ""
		}
		for setIndex, tags := range tagSets {
			arguments := slices.Concat([]string{command.subcommand}, command.arguments, tagsArguments(tags), plan.Flags,
				named)
			// A further tag set's units, and its Failure, carry its tags after their names, so they are told apart from
			// the run with the plan's own Tags.
			suffix := ""
			if setIndex > 0 {
				suffix = " " + strings.Join(tagsArguments(tags), " ")
			}
			result, failure := stepContext.RunTool(steward.Tool{
				Name:      "go",
				UnderTest: true,
				Arguments: arguments,
				Directory: directory,
				Variables: plan.Variables,
				Unset:     plan.Unset,
			})
			if failure != nil {
				return failure
			}
			outcome := report.StepPassed
			message := command.failed + module
			if suffix != "" {
				message += " with" + suffix
			}
			// A go that failed only for a module it couldn't fetch is judged by go.sum: a module no line names is the
			// change's red, its Failure naming it, and otherwise the box's cache lacks it, which judged nothing of the
			// change, so its Units are Skipped and it writes no Finding and no Failure. The box's gap is held until
			// every module has run, so a red in another module still fails the step.
			if missing := moduleMissingFrom(result); missing != "" {
				verdict, failure := judgeModuleMissing(stepContext, "go "+command.subcommand+" in "+module, module,
					missing, outputLines(result))
				if failure != nil {
					return failure
				}
				var unsummed *unsummedModules
				if errors.As(verdict, &unsummed) {
					message = unsummed.Error()
				} else {
					outcome = report.StepSkipped
					if heldBack == nil {
						heldBack = verdict
					}
				}
			}
			if result.Failed() && outcome != report.StepSkipped {
				outcome = report.StepFailed
			}
			// Named packages are each their own Unit, so the report names what was judged, each carrying the outcome
			// and seconds of the one go that judged them all. A Unit Passed never stands for code go complained about.
			units := []string{module}
			if len(plan.Packages) > 0 {
				units = named
			}
			// A unit Skipped for the module the box lacks says so.
			var reason *string
			if outcome == report.StepSkipped {
				reason = new(NotRunModuleMissing)
			}
			for _, unit := range units {
				if failure := stepContext.Unit(report.UnitEnded{Name: unit + suffix, Outcome: outcome,
					Seconds: result.Seconds, Reason: reason}); failure != nil {
					return failure
				}
			}
			if outcome != report.StepFailed {
				continue
			}
			anyFailed = true
			// A place go replays from another checkout is read against the packages this go ran over: the ones named,
			// or with none named, every package of the module.
			replayed := func(named string) (string, bool) { return "", false }
			if command.replays {
				replayed = func(named string) (string, bool) {
					return replayedFile(module, held[module].directories, named, exists)
				}
			}
			for _, finding := range positionsIn(module, string(result.Output), exists, replayed) {
				finding.Rule = command.rule
				if failure := stepContext.Finding(finding); failure != nil {
					return failure
				}
			}
			if failure := stepContext.Failure(report.Failure{
				Where:   new(module + suffix),
				Message: message,
				Lines:   result.Lines(),
				Rerun:   new(rerunCommand(module, arguments, plan)),
			}); failure != nil {
				return failure
			}
		}
	}
	if anyFailed {
		return steward.ErrStepFailed
	}
	return heldBack
}

// modulePackages are the plan's packages one module holds: their import paths, in the plan's order, and beside each
// its directory relative to the root, at the same index.
type modulePackages struct {
	importPaths []string
	directories []string
}

// packagesByModule are the plan's packages by the module directory that holds each, as the go command resolves an
// import path: the module whose path is the longest that is the import path or a prefix of it ending at a slash. Each
// module's path is its go.mod's `module` line, read in tree, the tree the modules are judged in. The modules read are
// those judged and those the plan runs in, so a package a nested module holds is never taken for its parent's when the
// plan runs in the parent alone. Each module's packages keep the plan's order, each named once, each beside its
// directory.
//
// A package that is a pattern rather than an import path, that no module read holds, or that a module the plan doesn't
// run in holds is refused, as is a module whose go.mod can't be read, doesn't read by the go command's grammar or names
// no path, and two modules naming one path, which the go command refuses too, since then which module holds a package
// can't be said.
func packagesByModule(tree *os.Root, judged []string, running []string, packages []string) (map[string]modulePackages, error) {
	// modulesByPath is each module's directory by its path.
	modulesByPath := gomodule.Modules{}
	pathsByModule := map[string]string{}
	for _, module := range slices.Concat(judged, running) {
		if _, read := pathsByModule[module]; read {
			continue
		}
		goMod := "go.mod"
		if module != RootModule {
			goMod = path.Join(module, goMod)
		}
		contents, failure := tree.ReadFile(filepath.FromSlash(goMod))
		if failure != nil {
			// The handle's failure names the go.mod relative to the tree, and its cause alone is said beside the name.
			var pathFailure *fs.PathError
			if errors.As(failure, &pathFailure) {
				failure = pathFailure.Err
			}
			return nil, steward.Refuse(fmt.Sprintf("%s can't be read, so which of the plan's packages the module %s "+
				"holds can't be said: %v", goMod, module, failure))
		}
		goModFile, failure := gomodule.ParseMod(goMod, contents)
		if failure != nil {
			return nil, steward.Refuse(fmt.Sprintf("%v, so which of the plan's packages the module %s holds can't be "+
				"said", failure, module))
		}
		modulePath, failure := goModFile.ModulePath()
		if failure != nil {
			return nil, steward.Refuse(fmt.Sprintf("%v, so which of the plan's packages the module %s holds can't be "+
				"said", failure, module))
		}
		if modulePath == "" {
			return nil, steward.Refuse(fmt.Sprintf("%s names no module path, so which of the plan's packages the "+
				"module %s holds can't be said", goMod, module))
		}
		if other, named := modulesByPath[modulePath]; named {
			return nil, steward.Refuse(fmt.Sprintf("the modules %s and %s both name the path %s, so which holds a "+
				"package under it can't be said, and the go command refuses them too", other, module, modulePath))
		}
		modulesByPath[modulePath] = module
		pathsByModule[module] = modulePath
	}
	held := map[string]modulePackages{}
	for _, importPath := range packages {
		// A pattern starts with a dot, as `./...` and a relative path do, holds `...`, or is a directory's whole path.
		if importPath == "" || isPackagePattern(importPath) || path.IsAbs(importPath) {
			return nil, steward.Refuse(fmt.Sprintf("the plan's package %q is a pattern rather than an import path, "+
				"so no module can be said to hold it", importPath))
		}
		modulePath, isHeld := modulesByPath.ModuleHolding(importPath)
		if !isHeld {
			return nil, steward.Refuse(fmt.Sprintf("the plan's package %s is held by no module judged, so it can't be "+
				"run in any", importPath))
		}
		holder := modulesByPath[modulePath]
		if !slices.Contains(running, holder) {
			return nil, steward.Refuse(fmt.Sprintf("the plan's package %s is held by the module %s, which the plan's "+
				"modules leave out, so it can't be run", importPath, holder))
		}
		if slices.Contains(held[holder].importPaths, importPath) {
			continue
		}
		// The package's directory is its import path past its module's path, under the module's own directory.
		holding := held[holder]
		holding.importPaths = append(holding.importPaths, importPath)
		holding.directories = append(holding.directories, path.Join(holder, strings.TrimPrefix(importPath, modulePath)))
		held[holder] = holding
	}
	return held, nil
}

// positionsIn are the Findings, their rule unset, of every line of output that names a place in the project's own
// files, each file made relative to the root from module, the directory go ran in. go names a file relative to the
// directory it ran in, unless the relative path would be longer than the whole one, as for a file outside a deep
// module on a short root, and then by its whole path, which RunTool has already made relative to the root. The two
// read alike, so a file read relative to the module that exists names that file, and otherwise one read relative to
// the root that exists does; exists says whether a path relative to the root names anything in the tree judged. A
// whole path or one that leaves the root names a file outside the project, unless replayed reads it as a place go
// replayed from another checkout and answers the project's own file it means.
func positionsIn(module string, output string, exists func(file string) bool, replayed func(named string) (string, bool)) []report.Finding {
	findings := []report.Finding{}
	for line := range strings.SplitSeq(output, "\n") {
		parts := positionPattern.FindStringSubmatch(strings.TrimSuffix(line, "\r"))
		if parts == nil {
			continue
		}
		named := parts[1]
		file := named
		if !path.IsAbs(named) {
			file = path.Join(module, named)
			if !exists(file) && exists(named) && !strings.HasPrefix(named, "../") {
				file = path.Clean(named)
			}
		}
		// A whole path is outside the project, such as a dependency in the module cache, since RunTool has already
		// taken the root out of every path under it, and so is one that leaves the root, while a Finding names only
		// the project's own files.
		if path.IsAbs(file) || file == ".." || strings.HasPrefix(file, "../") {
			mapped, isMapped := replayed(named)
			if !isMapped {
				continue
			}
			file = mapped
		}
		lineNumber, _ := strconv.ParseUint(parts[2], 10, 64)
		columnNumber, _ := strconv.ParseUint(parts[3], 10, 64)
		findings = append(findings, report.Finding{File: new(file), Line: new(lineNumber), Column: new(columnNumber), Message: parts[4]})
	}
	return findings
}

// replayedFile is the file in the tree judged that a place go vet replayed from its cache names, and whether exactly
// one can be said. -trimpath, which RunTool hands every go marked UnderTest, keys a package's vet result on its import
// path and its files' contents rather than its directory, so go vet over the same files in another checkout that
// shares the cache, as a runner's checkouts do, replays what it said there, and its places name that checkout's files:
// relative to the directory go runs in, such as `../../001/thing/say.go`, or by the whole path when that is shorter.
// The import path is the same, so the file lies at the same place under its module in both trees, and named ends with
// that place.
//
// go vet prints no package above its places, so each tail of named, from its file outward, is read under module as a
// file of one of directories, the packages go ran over, relative to the root, or with none given, of any package of
// module that `./...` reads (inEveryPackage). A tail naming such a file that exists is a candidate, and only a sole
// candidate is the file, so a place maps to no file the tree doesn't hold, and never to one chosen between two.
func replayedFile(module string, directories []string, named string, exists func(file string) bool) (string, bool) {
	segments := strings.Split(path.Clean(named), "/")
	candidates := []string{}
	for start := len(segments) - 1; start >= 0; start-- {
		// A segment `..`, or the empty one before a whole path's first slash, is no directory under the module, and
		// every longer tail holds it too.
		if segments[start] == ".." || segments[start] == "" {
			break
		}
		tail := segments[start:]
		file := path.Join(module, path.Join(tail...))
		if len(directories) > 0 && !slices.Contains(directories, path.Dir(file)) {
			continue
		}
		if len(directories) == 0 && !inEveryPackage(module, tail, exists) {
			continue
		}
		if exists(file) {
			candidates = append(candidates, file)
		}
	}
	if len(candidates) != 1 {
		return "", false
	}
	return candidates[0], true
}

// inEveryPackage says whether `./...`, run in module, reads the file at tail under it: no directory between them holds
// a go.mod, which makes the file another module's, and no segment of tail is one the go command ignores, a name that
// starts with `.` or `_` or a directory named testdata.
func inEveryPackage(module string, tail []string, exists func(file string) bool) bool {
	for index, segment := range tail {
		if strings.HasPrefix(segment, ".") || strings.HasPrefix(segment, "_") || segment == "testdata" {
			return false
		}
		if index < len(tail)-1 && exists(path.Join(module, path.Join(tail[:index+1]...), "go.mod")) {
			return false
		}
	}
	return true
}

// rerunCommand is the go a person runs from the project's root to see one module's failure alone, with the
// arguments that module's go ran with, `./...` or the packages it holds, and the variables the plan sets and unsets,
// so it runs as the step's did.
func rerunCommand(module string, arguments []string, plan ModulesPlan) string {
	words := []string{}
	if len(plan.Unset) > 0 {
		words = append(words, "env")
		for _, name := range slices.Sorted(slices.Values(plan.Unset)) {
			words = append(words, "-u", shellCommand(name))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(plan.Variables)) {
		// The name is left bare so the shell reads the word as an assignment, and only the value is quoted.
		words = append(words, name+"="+shellCommand(plan.Variables[name]))
	}
	words = append(words, "go")
	if module != RootModule {
		words = append(words, "-C", shellCommand(module))
	}
	return strings.Join(append(words, shellCommand(arguments...)), " ")
}
