package steward

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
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
// empty when the run can't read them, and a lay that needs them is refused rather than guessed. GoFlags is GOFLAGS as
// the run was handed it, whose -mod flag decides whether a Go project builds from vendor/.
type LaySource struct {
	Root         string
	Commit       *string
	GitDirectory string
	GoFlags      string
}

// DerivedLay is what a project's Lay derives: the lay explain's Declaration holds, and what explain says beside it
// that the lay itself can't hold.
type DerivedLay struct {
	// Lay is the lay, nil when the project declares none.
	Lay *report.Lay
	// UnreadBeneath are the submodules laid at their pin whose git directory isn't here, so the submodules each pins
	// in turn weren't read. Explain names each, so a lay that may be short of them never is so silently.
	UnreadBeneath []report.LayModule
}

// writeDeclaration writes explain's Declaration, with the lay the project derives when the run was accepted, and
// answers why the run is refused when the lay can't be derived or the declaration can't hold it. A refused run reads
// nothing it needn't, so its Declaration holds no lay. A lay the report can't hold is left out rather than cut, since
// a cut lay would name modules other than the project's.
func (run *commandRun) writeDeclaration(accepted bool, commit *string) error {
	declaration := declarationOf(run.project)
	var problem error
	if accepted && run.project.Lay != nil {
		derived, failure := run.project.Lay(run.laySource(commit))
		switch {
		case failure != nil:
			problem = fmt.Errorf("the lay can't be derived: %w", failure)
		case derived.Lay != nil:
			withLay := declaration
			withLay.Lay = derived.Lay
			failure = run.writer.Write(withLay)
			if failure == nil {
				run.declared = &withLay
				run.unreadBeneath = derived.UnreadBeneath
				return nil
			}
			problem = fmt.Errorf("the declaration can't hold the lay: %w", failure)
		}
	}
	run.declared = &declaration
	run.write(declaration)
	return problem
}

// laySource is where this run's lay is derived from: the project's root, the commit the run judges, the git
// directory STEWARD_HISTORY names, or the checkout's own when it is unset, and the run's GOFLAGS.
func (run *commandRun) laySource(commit *string) LaySource {
	goFlags, _ := run.environment.variable("GOFLAGS")
	root := run.environment.WorkingDirectory
	gitDirectory, _ := gitDirectoryOf(root)
	if run.inputs.History != nil {
		gitDirectory = historyGitDirectory(root, *run.inputs.History)
	}
	return LaySource{Root: root, Commit: commit, GitDirectory: gitDirectory, GoFlags: goFlags}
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

// describeUnreadBeneath says each submodule laid at its pin whose own submodules weren't read, one a line, so a lay
// that may be short of them says so.
func describeUnreadBeneath(words *strings.Builder, unread []report.LayModule) {
	for _, submodule := range unread {
		fmt.Fprintf(words, "%s is laid at %s; what it pins beneath wasn't read, since it isn't fetched here.\n", plain(submodule.Name), plain(submodule.Version))
	}
}

// readLayFile reads a file under the project's root by its path in the lay, found false when it isn't there. Any
// other failure is refused, naming the file and not the machine's path to it. It reads through a handle rooted at
// root, so a link that leads out of the root reads nothing outside it and is refused, as a candidate's laid tree
// holds every read to it (Commands.md, Where a candidate is laid).
func readLayFile(root string, path string) (content []byte, found bool, failure error) {
	tree, failure := os.OpenRoot(root)
	if errors.Is(failure, fs.ErrNotExist) {
		return nil, false, nil
	}
	if failure != nil {
		return nil, false, fmt.Errorf("the project's root can't be opened to read %s: %w", path, unwrapPath(failure))
	}
	defer tree.Close()
	content, failure = tree.ReadFile(filepath.FromSlash(path))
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

// submoduleNestingDeepest bounds how many levels of submodules a lay reads, the root's own the first, so a chain of
// submodules each pinning another ends in a refusal rather than a walk as long as the histories it reads.
const submoduleNestingDeepest = 8

// layGitModules are the submodules the .gitmodules at the project's root names, each with the commit the judged
// commit's tree pins at its path, a gitlink, read from git's own files and never from the submodule's checkout, and
// beneath each the submodules it pins in turn. Found is false when the root holds no .gitmodules. A path outside the
// lay's grammar, a commit that can't be read, and a path its tree pins no submodule at are each refused, naming why.
func layGitModules(source LaySource) (walk submoduleWalk, found bool, failure error) {
	walk = submoduleWalk{modules: []report.LayModule{}, unreadBeneath: []report.LayModule{}}
	content, found, failure := readLayFile(source.Root, gitModulesPath)
	if failure != nil || !found {
		return walk, found, failure
	}
	submodules, failure := readSubmodules(content)
	if failure != nil {
		return walk, true, fmt.Errorf("%s doesn't read as git reads it: %w", gitModulesPath, failure)
	}
	if len(submodules) == 0 {
		return walk, true, nil
	}
	if source.Commit == nil || source.GitDirectory == "" {
		// The paths are held to the grammar first, since a path no box lays is refused whatever the commit pins.
		if failure := checkSubmodulePaths(gitModulesPath, "the project's root", submodules); failure != nil {
			return walk, true, failure
		}
		return walk, true, fmt.Errorf("%s names submodules, and the judged commit can't be read, so the commits they're pinned at can't be", gitModulesPath)
	}
	project := submoduleRepository{gitDirectory: source.GitDirectory, store: newObjectStore(source.GitDirectory), commit: *source.Commit}
	commit, failure := project.store.readCommit(project.commit)
	if failure != nil {
		return walk, true, fmt.Errorf("%s names submodules, and the judged commit can't be read: %w", gitModulesPath, failure)
	}
	project.tree = commit.tree
	if failure := walk.lay(project, gitModulesPath, submodules, []string{}); failure != nil {
		return walk, true, failure
	}
	return walk, true, nil
}

// submoduleRepository is one repository a lay reads submodule pins from: the project's own or a submodule's, its
// git directory and store, the commit it is at, and that commit's tree. Path is where it is checked out relative to
// the project's root, empty for the project's own.
type submoduleRepository struct {
	path         string
	gitDirectory string
	store        objectStore
	commit       string
	tree         string
}

// submoduleWalk is the lay of a project's submodules as layGitModules reads them, each level down from the root's,
// and the submodules among them whose git directory isn't here, so what each pins beneath wasn't read.
type submoduleWalk struct {
	modules       []report.LayModule
	unreadBeneath []report.LayModule
}

// lay lays each of submodules, which the .gitmodules at file in repository names, at the commit repository's tree
// pins it at, then the submodules each pins in turn. Enclosing are the objects directories of the repositories
// repository sits within, its own last, so a submodule found within itself is refused as a cycle.
func (walk *submoduleWalk) lay(repository submoduleRepository, file string, submodules []gitSubmodule, enclosing []string) error {
	if len(submodules) == 0 {
		return nil
	}
	parent := "the project's root"
	if repository.path != "" {
		parent = "the submodule " + repository.path
	}
	if failure := checkSubmodulePaths(file, parent, submodules); failure != nil {
		return failure
	}
	if len(enclosing) >= submoduleNestingDeepest {
		return fmt.Errorf("%s names submodules %d levels down, past the %d a lay reads", file, len(enclosing)+1, submoduleNestingDeepest)
	}
	objects, failure := filepath.EvalSymlinks(repository.store.directory)
	if failure != nil {
		return fmt.Errorf("the objects of %s can't be read: %w", parent, unwrapPath(failure))
	}
	enclosing = append(slices.Clone(enclosing), objects)
	for _, submodule := range submodules {
		laidPath := path.Join(repository.path, submodule.path)
		if !report.IsLayPath(laidPath) {
			return fmt.Errorf("%s names the submodule %q, at %s, outside the grammar a runner lays a path by", file, submodule.path, laidPath)
		}
		entry, pinned, failure := repository.store.entryAt(repository.tree, submodule.path)
		if failure != nil {
			return fmt.Errorf("the submodule %s's pin can't be read: %w", laidPath, failure)
		}
		if !pinned || entry.mode != gitlinkMode {
			return fmt.Errorf("%s names the submodule %s, and the commit %s pins none there", file, submodule.path, repository.commit)
		}
		walk.modules = append(walk.modules, report.LayModule{System: report.ModuleSystemGit, Name: laidPath, Version: entry.object})
		if len(walk.modules) > report.LayModulesBound {
			return fmt.Errorf("the lay holds more than the %d modules it may in submodules alone", report.LayModulesBound)
		}
		if failure := walk.layWithin(repository, submodule, laidPath, entry.object, enclosing); failure != nil {
			return failure
		}
	}
	return nil
}

// layWithin lays the submodules the submodule at laidPath pins, read from its .gitmodules at the commit it is pinned
// at, through its git directory under its parent's modules directory, where git keeps it by its name. A submodule
// whose git directory is missing has never been fetched there, and is laid at its pin with nothing read beneath it,
// as the root's submodules are laid without their checkouts, and kept among the walk's unread so explain names it.
func (walk *submoduleWalk) layWithin(parent submoduleRepository, submodule gitSubmodule, laidPath string, commit string, enclosing []string) error {
	if !isSubmoduleName(submodule.name) {
		return fmt.Errorf("the submodule %s is named %q, which git refuses, since its git directory would leave its parent's", laidPath, submodule.name)
	}
	gitDirectory := filepath.Join(parent.gitDirectory, "modules", filepath.FromSlash(submodule.name))
	if _, failure := os.Stat(gitDirectory); errors.Is(failure, fs.ErrNotExist) {
		walk.unreadBeneath = append(walk.unreadBeneath, report.LayModule{System: report.ModuleSystemGit, Name: laidPath, Version: commit})
		return nil
	} else if failure != nil {
		return fmt.Errorf("the submodule %s's git directory can't be read: %w", laidPath, unwrapPath(failure))
	}
	repository := submoduleRepository{path: laidPath, gitDirectory: gitDirectory, store: newObjectStore(gitDirectory), commit: commit}
	if objects, failure := filepath.EvalSymlinks(repository.store.directory); failure == nil && slices.Contains(enclosing, objects) {
		return fmt.Errorf("the submodule %s is a repository it sits within, a cycle no lay ends", laidPath)
	}
	read, failure := repository.store.readCommit(commit)
	if failure != nil {
		return fmt.Errorf("the submodule %s is pinned at %s, which can't be read from its git directory: %w", laidPath, commit, failure)
	}
	repository.tree = read.tree
	declared, found, failure := repository.store.entryAt(repository.tree, gitModulesPath)
	if failure != nil {
		return fmt.Errorf("the submodule %s's %s can't be read: %w", laidPath, gitModulesPath, failure)
	}
	if !found {
		return nil
	}
	file := path.Join(laidPath, gitModulesPath)
	if declared.mode != "100644" && declared.mode != "100755" {
		return fmt.Errorf("the commit %s records %s as %s, not a file, so git reads no submodule from it", commit, file, describedMode(declared.mode))
	}
	kind, content, failure := repository.store.read(declared.object)
	if failure != nil {
		return fmt.Errorf("%s can't be read: %w", file, failure)
	}
	if kind != objectBlob {
		return fmt.Errorf("%s is recorded as a file and names the %s %s", file, objectKindWords[kind], declared.object)
	}
	submodules, failure := readSubmodules(content)
	if failure != nil {
		return fmt.Errorf("%s doesn't read as git reads it: %w", file, failure)
	}
	return walk.lay(repository, file, submodules, enclosing)
}

// checkSubmodulePaths holds each path a .gitmodules names to the grammar a runner lays a path by, relative to the
// repository the file is in, so a path that climbs out of it, or is rooted anywhere else, is refused.
func checkSubmodulePaths(file string, parent string, submodules []gitSubmodule) error {
	for _, submodule := range submodules {
		if !report.IsLayPath(submodule.path) {
			return fmt.Errorf("%s names the submodule %q, a path outside %s or the grammar a runner lays a path by", file, submodule.path, parent)
		}
	}
	return nil
}

// isSubmoduleName says whether git accepts a submodule's name, as its check_submodule_name does: a name that isn't
// empty and holds no `..` between separators of either system, so the git directory it names stays within its
// parent's modules directory. A name starting with a separator is joined beneath that directory all the same.
func isSubmoduleName(name string) bool {
	if name == "" {
		return false
	}
	for part := range strings.FieldsFuncSeq(name, func(character rune) bool { return character == '/' || character == '\\' }) {
		if part == ".." {
			return false
		}
	}
	return true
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
