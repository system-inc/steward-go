package steward

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/system-inc/steward-go/report"
)

// gitModulesPath is where git keeps a checkout's submodules, at the project's root.
const gitModulesPath = ".gitmodules"

// LaySource is where a project's lay is derived from: the project's root, holding its pins, the commit the run
// judges, whose tree pins each submodule, and the git directory holding that commit. Commit is nil and GitDirectory
// empty when the run can't read them, and a lay that needs them is refused rather than guessed.
type LaySource struct {
	Root         string
	Commit       *string
	GitDirectory string
}

// writeDeclaration writes explain's Declaration, with the lay the project derives when the run was accepted, and
// answers why the run is refused when the lay can't be derived or the declaration can't hold it. A refused run reads
// nothing it needn't, so its Declaration holds no lay. A lay the report can't hold is left out rather than cut, since
// a cut lay would name modules other than the project's.
func (run *commandRun) writeDeclaration(accepted bool, commit *string) error {
	declaration := declarationOf(run.project)
	var problem error
	if accepted && run.project.Lay != nil {
		lay, failure := run.project.Lay(run.laySource(commit))
		switch {
		case failure != nil:
			problem = fmt.Errorf("the lay can't be derived: %w", failure)
		case lay != nil:
			withLay := declaration
			withLay.Lay = lay
			failure = run.writer.Write(withLay)
			if failure == nil {
				run.declared = &withLay
				return nil
			}
			problem = fmt.Errorf("the declaration can't hold the lay: %w", failure)
		}
	}
	run.declared = &declaration
	run.write(declaration)
	return problem
}

// laySource is where this run's lay is derived from: the project's root, the commit the run judges, and the git
// directory STEWARD_HISTORY names, or the checkout's own when it is unset.
func (run *commandRun) laySource(commit *string) LaySource {
	root := run.environment.WorkingDirectory
	gitDirectory, _ := gitDirectoryOf(root)
	if run.inputs.History != nil {
		gitDirectory = historyGitDirectory(root, *run.inputs.History)
	}
	return LaySource{Root: root, Commit: commit, GitDirectory: gitDirectory}
}

// describeLay says a declaration's lay, when it holds one. A lay may hold thousands of modules, so it is said by how
// many of each system, and the files it came from.
func describeLay(words *strings.Builder, lay *report.Lay) {
	if lay == nil {
		return
	}
	systems := []report.ModuleSystem{}
	counts := map[report.ModuleSystem]int{}
	for _, laid := range lay.Modules {
		if counts[laid.System] == 0 {
			systems = append(systems, laid.System)
		}
		counts[laid.System]++
	}
	counted := "no modules"
	if len(systems) > 0 {
		each := []string{}
		for _, system := range systems {
			each = append(each, fmt.Sprintf("%d %s", counts[system], system))
		}
		counted = strings.Join(each, ", ") + " modules"
	}
	from := "no files"
	if len(lay.Paths) > 0 {
		each := []string{}
		for _, path := range lay.Paths {
			each = append(each, plain(path))
		}
		from = strings.Join(each, ", ")
	}
	fmt.Fprintf(words, "\nIts lay: %s, derived from %s.\n", counted, from)
}

// readLayFile reads a file under the project's root by its path in the lay, found false when it isn't there. Any
// other failure is refused, naming the file and not the machine's path to it.
func readLayFile(root string, path string) (content []byte, found bool, failure error) {
	content, failure = os.ReadFile(filepath.Join(root, filepath.FromSlash(path)))
	if errors.Is(failure, fs.ErrNotExist) {
		return nil, false, nil
	}
	if failure != nil {
		return nil, false, fmt.Errorf("%s can't be read: %w", path, unwrapPath(failure))
	}
	return content, true, nil
}

// checkLayModuleText holds a module's name or version, as a file names it, to the text a report holds: never empty,
// valid UTF-8 with no control character, and at most report.TextBound characters, since a lay's text is written as
// given and never cut.
func checkLayModuleText(place string, field string, value string) error {
	if value == "" || !utf8.ValidString(value) || strings.ContainsFunc(value, unicode.IsControl) || utf8.RuneCountInString(value) > report.TextBound {
		return fmt.Errorf("%s names a module whose %s is empty, holds a control character, or is past %d characters", place, field, report.TextBound)
	}
	return nil
}

// layGitModules are the submodules the .gitmodules at the project's root names, each with the commit the judged
// commit's tree pins at its path, a gitlink, read from git's own files and never from the submodule's checkout. Found
// is false when the root holds no .gitmodules. A path outside the lay's grammar, a commit that can't be read, and a
// path its tree pins no submodule at are each refused, naming why.
func layGitModules(source LaySource) (modules []report.LayModule, found bool, failure error) {
	content, found, failure := readLayFile(source.Root, gitModulesPath)
	if failure != nil || !found {
		return nil, found, failure
	}
	paths, failure := submodulePaths(content)
	if failure != nil {
		return nil, true, fmt.Errorf("%s doesn't read as git reads it: %w", gitModulesPath, failure)
	}
	modules = []report.LayModule{}
	var store objectStore
	var tree string
	for _, path := range paths {
		if !report.IsLayPath(path) {
			return nil, true, fmt.Errorf("%s names the submodule %q, a path outside the grammar a runner lays a path by", gitModulesPath, path)
		}
		if tree == "" {
			if source.Commit == nil || source.GitDirectory == "" {
				return nil, true, fmt.Errorf("%s names submodules, and the judged commit can't be read, so the commits they're pinned at can't be", gitModulesPath)
			}
			store = newObjectStore(source.GitDirectory)
			commit, failure := store.readCommit(*source.Commit)
			if failure != nil {
				return nil, true, fmt.Errorf("%s names submodules, and the judged commit can't be read: %w", gitModulesPath, failure)
			}
			tree = commit.tree
		}
		entry, pinned, failure := store.entryAt(tree, path)
		if failure != nil {
			return nil, true, fmt.Errorf("the submodule %s's pin can't be read: %w", path, failure)
		}
		if !pinned || entry.mode != gitlinkMode {
			return nil, true, fmt.Errorf("%s names the submodule %s, and the commit %s pins none there", gitModulesPath, path, *source.Commit)
		}
		modules = append(modules, report.LayModule{System: report.ModuleSystemGit, Name: path, Version: entry.object})
	}
	return modules, true, nil
}

// compareLayModules orders two lay modules by system, then name, then version, each by code points.
func compareLayModules(first report.LayModule, second report.LayModule) int {
	if difference := strings.Compare(string(first.System), string(second.System)); difference != 0 {
		return difference
	}
	if difference := strings.Compare(first.Name, second.Name); difference != 0 {
		return difference
	}
	return strings.Compare(first.Version, second.Version)
}

// finishedLay is a lay of the paths and modules given, both sorted by code points with none repeated, as Report.md's
// Lay says, and refused, naming why, when it is past its bounds, since a lay is held to its bounds where it is made.
func finishedLay(paths []string, modules []report.LayModule) (*report.Lay, error) {
	// Appended to empty lists, so a lay with none of either still writes each as a list.
	paths = append([]string{}, paths...)
	slices.Sort(paths)
	paths = slices.Compact(paths)
	modules = append([]report.LayModule{}, modules...)
	slices.SortFunc(modules, compareLayModules)
	modules = slices.Compact(modules)
	if len(paths) > report.LayPathsBound {
		return nil, fmt.Errorf("the lay names %d paths, past the %d it may", len(paths), report.LayPathsBound)
	}
	if len(modules) > report.LayModulesBound {
		return nil, fmt.Errorf("the lay holds %d modules, past the %d it may", len(modules), report.LayModulesBound)
	}
	return &report.Lay{Paths: paths, Modules: modules}, nil
}
