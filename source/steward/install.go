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

	"github.com/system-inc/steward-go/source/report"
)

// gitModulesPath is where git keeps a checkout's submodules, at the project's root.
const gitModulesPath = ".gitmodules"

// InstallSource is where a project's install is derived from: the project's root, holding its pins, the commit describe
// describes, whose tree records the .gitmodules and pins each submodule, and the git directory holding that commit.
// Commit is nil and GitDirectory empty when the run can't read them, and an install that needs them is refused rather
// than guessed. FromHistory says GitDirectory is STEWARD_GIT_REPOSITORY's, the runner's copy of the history, so one
// that lacks Commit is behind it and holds the run rather than refusing it. GoFlags is `GOFLAGS` as the run was handed
// it, whose -mod flag decides whether a Go project builds from vendor/.
type InstallSource struct {
	Root         string
	Commit       *string
	GitDirectory string
	FromHistory  bool
	GoFlags      string
}

// DerivedInstall is what a project's Install derives: the install describe's Declaration holds, and what describe says
// beside it that the install itself can't hold.
type DerivedInstall struct {
	// Install is the install, nil when the project declares none.
	Install *report.Install
	// UnreadBeneath are the submodules installed at their pin whose git directory isn't here, so the submodules each
	// pins in turn weren't read. Describe names each, so an install that may be short of them never is so silently.
	UnreadBeneath []report.InstallModule
}

// writeDeclaration writes describe's Declaration, with the install the project derives from commit when the run was
// accepted, and answers why the run is refused, or held when the install or the history says NotNow, when commit
// tracks a cache the project declares, or the install can't be derived or the declaration can't hold it. A refused run
// reads nothing it needn't, so its Declaration holds no install. An install the report can't hold is left out rather
// than cut, since a cut install would name modules other than the project's.
func (run *commandRun) writeDeclaration(accepted bool, commit *string) error {
	declaration := declarationOf(run.project)
	var problem error
	// A cache the commit described tracks refuses the run before the install is derived, so the refused run's
	// Declaration holds no install, and still names the caches the project declares, as it names its other lists.
	if accepted && len(run.project.Caches) > 0 {
		problem = trackedCachesProblem(run.project.Caches, run.installSource(commit))
	}
	if accepted && problem == nil && run.project.Install != nil {
		derived, failure := run.project.Install(run.installSource(commit))
		switch {
		case failure != nil:
			problem = fmt.Errorf("the install can't be derived: %w", failure)
		case derived.Install != nil:
			withInstall := declaration
			withInstall.Install = derived.Install
			failure = run.writer.Write(withInstall)
			if failure == nil {
				run.declared = &withInstall
				run.unreadBeneath = derived.UnreadBeneath
				return nil
			}
			problem = fmt.Errorf("the declaration can't hold the install: %w", failure)
		}
	}
	run.declared = &declaration
	run.write(declaration)
	return problem
}

// installSource is where this run's install is derived from: the project's root, the commit described, the git
// directory STEWARD_GIT_REPOSITORY names, or the checkout's own when it is unset, and the run's GOFLAGS.
func (run *commandRun) installSource(commit *string) InstallSource {
	goFlags, _ := run.environment.variable("GOFLAGS")
	root := run.environment.WorkingDirectory
	gitDirectory, _ := gitDirectoryOf(root)
	if run.inputs.GitRepository != nil {
		gitDirectory = historyGitDirectory(root, *run.inputs.GitRepository)
	}
	return InstallSource{
		Root: root, Commit: commit, GitDirectory: gitDirectory, FromHistory: run.inputs.GitRepository != nil,
		GoFlags: goFlags,
	}
}

// describeInstall says a declaration's install, when it holds one. An install may hold thousands of modules, so it is
// said by how many of each system, and the files it came from.
func describeInstall(words *strings.Builder, install *report.Install) {
	if install == nil {
		return
	}
	systems := []report.ModuleSystem{}
	counts := map[report.ModuleSystem]int{}
	for _, module := range install.Modules {
		if counts[module.System] == 0 {
			systems = append(systems, module.System)
		}
		counts[module.System]++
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
	if len(install.Paths) > 0 {
		each := []string{}
		for _, path := range install.Paths {
			each = append(each, plain(path))
		}
		from = strings.Join(each, ", ")
	}
	fmt.Fprintf(words, "\nIts install: %s, derived from %s.\n", counted, from)
}

// describeUnreadBeneath says each submodule installed at its pin whose own submodules weren't read, one a line, so an
// install that may be short of them says so.
func describeUnreadBeneath(words *strings.Builder, unread []report.InstallModule) {
	for _, submodule := range unread {
		fmt.Fprintf(words, "%s is installed at %s; what it pins beneath wasn't read, since it isn't fetched here.\n", plain(submodule.Name), plain(submodule.Version))
	}
}

// readInstallFile reads a file under the project's root by its path in the install, found false when it isn't there.
// Any other failure is refused, naming the file and not the machine's path to it. It reads through a handle rooted at
// root, so a link that leads out of the root reads nothing outside it and is refused, as a change's copied tree
// holds every read to it (Commands.md, Where a change is copied).
func readInstallFile(root string, path string) (content []byte, found bool, failure error) {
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

// checkInstallModuleText holds a module's name or version, as a file names it, to the text a report holds: never empty,
// valid UTF-8 with no control character, and at most report.TextBound characters, since an install's text is written as
// given and never cut.
func checkInstallModuleText(place string, field string, value string) error {
	if value == "" || !utf8.ValidString(value) || strings.ContainsFunc(value, unicode.IsControl) || utf8.RuneCountInString(value) > report.TextBound {
		return fmt.Errorf("%s names a module whose %s is empty, holds a control character, or is past %d characters", place, field, report.TextBound)
	}
	return nil
}

// submoduleNestingDeepest bounds how many levels of submodules an install reads, the root's own the first, so a chain
// of submodules each pinning another ends in a refusal rather than a walk as long as the histories it reads.
const submoduleNestingDeepest = 8

// installGitModules are the submodules the .gitmodules in the described commit's tree names, each with the commit
// that tree pins at its path, a gitlink, and beneath each the submodules it pins in turn, all read from git's own
// files, never from the tree or a submodule's checkout, so a .gitmodules changed in the tree and never committed
// changes nothing. Found is false when the commit records no .gitmodules. With no git directory or no commit to read
// them from it is refused, naming what the run needs, whatever the tree holds, since only the commit says whether it
// pins any submodule (Commands.md, describe, The install). A history that can't be read is refused, and
// STEWARD_GIT_REPOSITORY's lacking the commit holds the run, NotNow, as a change's copy is held. A path outside the
// install's grammar, a commit that can't be read, and a path its tree pins no submodule at are each refused, naming
// why.
func installGitModules(source InstallSource) (walk submoduleWalk, found bool, failure error) {
	walk = submoduleWalk{modules: []report.InstallModule{}, unreadBeneath: []report.InstallModule{}}
	if source.GitDirectory == "" {
		return walk, false, fmt.Errorf(
			"the pins are read from the commit described, in %s's repository or the checkout's own git directory, "+
				"and there is neither: hand %s",
			VariableGitRepository, VariableGitRepository,
		)
	}
	if source.Commit == nil {
		return walk, false, fmt.Errorf(
			"the run names no commit to read its pins from: %s and %s are unset, and the checkout's HEAD can't be read",
			VariableChangeCommit, VariableBaseCommit,
		)
	}
	history := "the checkout's history"
	if source.FromHistory {
		history = VariableGitRepository
	}
	if _, failure := openGitDirectory(source.GitDirectory); failure != nil {
		return walk, false, fmt.Errorf("the history can't be read from %s: %w", history, failure)
	}
	project := submoduleRepository{
		gitDirectory: source.GitDirectory, store: newObjectStore(source.GitDirectory), commit: *source.Commit,
	}
	if source.FromHistory {
		if behind := historyBehind(project.store, "the described commit", project.commit); behind != nil {
			return walk, false, behind
		}
	}
	commit, failure := project.store.readCommit(project.commit)
	if failure != nil {
		return walk, false, fmt.Errorf(
			"the described commit %s can't be read from %s: %w", project.commit, history, failure,
		)
	}
	project.tree = commit.tree
	content, found, failure := committedGitmodules(project, gitModulesPath)
	if failure != nil || !found {
		return walk, found, failure
	}
	submodules, failure := readSubmodules(content)
	if failure != nil {
		return walk, true, fmt.Errorf("%s doesn't read as git reads it: %w", gitModulesPath, failure)
	}
	if failure := walk.install(project, gitModulesPath, submodules, []string{}); failure != nil {
		return walk, true, failure
	}
	return walk, true, nil
}

// committedGitmodules reads the .gitmodules repository's commit records at its root, found false when it records none,
// and refuses one recorded as anything but a file. File names it in words, by its path from the project's root.
func committedGitmodules(repository submoduleRepository, file string) (content []byte, found bool, failure error) {
	declared, found, failure := repository.store.entryAt(repository.tree, gitModulesPath)
	if failure != nil {
		return nil, false, fmt.Errorf("%s can't be read: %w", file, failure)
	}
	if !found {
		return nil, false, nil
	}
	if declared.mode != "100644" && declared.mode != "100755" {
		return nil, false, fmt.Errorf(
			"the commit %s records %s as %s, not a file, so git reads no submodule from it",
			repository.commit, file, describedMode(declared.mode),
		)
	}
	kind, content, failure := repository.store.read(declared.object)
	if failure != nil {
		return nil, false, fmt.Errorf("%s can't be read: %w", file, failure)
	}
	if kind != objectBlob {
		return nil, false, fmt.Errorf(
			"%s is recorded as a file and names the %s %s", file, objectKindWords[kind], declared.object,
		)
	}
	return content, true, nil
}

// submoduleRepository is one repository an install reads submodule pins from: the project's own or a submodule's, its
// git directory and store, the commit it is at, and that commit's tree. Path is where it is checked out relative to
// the project's root, empty for the project's own.
type submoduleRepository struct {
	path         string
	gitDirectory string
	store        objectStore
	commit       string
	tree         string
}

// submoduleWalk is the install of a project's submodules as installGitModules reads them, each level down from the
// root's, and the submodules among them whose git directory isn't here, so what each pins beneath wasn't read.
type submoduleWalk struct {
	modules       []report.InstallModule
	unreadBeneath []report.InstallModule
}

// install installs each of submodules, which the .gitmodules at file in repository names, at the commit repository's
// tree pins it at, then the submodules each pins in turn. Enclosing are the objects directories of the repositories
// repository sits within, its own last, so a submodule found within itself is refused as a cycle.
func (walk *submoduleWalk) install(repository submoduleRepository, file string, submodules []gitSubmodule, enclosing []string) error {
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
		return fmt.Errorf("%s names submodules %d levels down, past the %d an install reads", file, len(enclosing)+1, submoduleNestingDeepest)
	}
	objects, failure := filepath.EvalSymlinks(repository.store.directory)
	if failure != nil {
		return fmt.Errorf("the objects of %s can't be read: %w", parent, unwrapPath(failure))
	}
	enclosing = append(slices.Clone(enclosing), objects)
	for _, submodule := range submodules {
		submodulePath := path.Join(repository.path, submodule.path)
		if !report.IsInstallPath(submodulePath) {
			return fmt.Errorf("%s names the submodule %q, at %s, outside the grammar a runner copies a path by", file, submodule.path, submodulePath)
		}
		entry, pinned, failure := repository.store.entryAt(repository.tree, submodule.path)
		if failure != nil {
			return fmt.Errorf("the submodule %s's pin can't be read: %w", submodulePath, failure)
		}
		if !pinned || entry.mode != gitlinkMode {
			return fmt.Errorf("%s names the submodule %s, and the commit %s pins none there", file, submodule.path, repository.commit)
		}
		walk.modules = append(walk.modules, report.InstallModule{System: report.ModuleSystemGit, Name: submodulePath, Version: entry.object})
		if len(walk.modules) > report.InstallModulesBound {
			return fmt.Errorf("the install holds more than the %d modules it may in submodules alone", report.InstallModulesBound)
		}
		if failure := walk.installWithin(repository, submodule, submodulePath, entry.object, enclosing); failure != nil {
			return failure
		}
	}
	return nil
}

// installWithin installs the submodules the submodule at submodulePath pins, read from its .gitmodules at the commit it
// is pinned at, through its git directory under its parent's modules directory, where git keeps it by its name. A
// submodule whose git directory is missing has never been fetched there, and is installed at its pin with nothing read
// beneath it, as the root's submodules are installed without their checkouts, and kept among the walk's unread so
// describe names it.
func (walk *submoduleWalk) installWithin(parent submoduleRepository, submodule gitSubmodule, submodulePath string, commit string, enclosing []string) error {
	if !isSubmoduleName(submodule.name) {
		return fmt.Errorf("the submodule %s is named %q, which git refuses, since its git directory would leave its parent's", submodulePath, submodule.name)
	}
	gitDirectory := filepath.Join(parent.gitDirectory, "modules", filepath.FromSlash(submodule.name))
	if _, failure := os.Stat(gitDirectory); errors.Is(failure, fs.ErrNotExist) {
		walk.unreadBeneath = append(walk.unreadBeneath, report.InstallModule{System: report.ModuleSystemGit, Name: submodulePath, Version: commit})
		return nil
	} else if failure != nil {
		return fmt.Errorf("the submodule %s's git directory can't be read: %w", submodulePath, unwrapPath(failure))
	}
	repository := submoduleRepository{path: submodulePath, gitDirectory: gitDirectory, store: newObjectStore(gitDirectory), commit: commit}
	if objects, failure := filepath.EvalSymlinks(repository.store.directory); failure == nil && slices.Contains(enclosing, objects) {
		return fmt.Errorf("the submodule %s is a repository it sits within, a cycle no install ends", submodulePath)
	}
	read, failure := repository.store.readCommit(commit)
	if failure != nil {
		return fmt.Errorf("the submodule %s is pinned at %s, which can't be read from its git directory: %w", submodulePath, commit, failure)
	}
	repository.tree = read.tree
	file := path.Join(submodulePath, gitModulesPath)
	content, found, failure := committedGitmodules(repository, file)
	if failure != nil || !found {
		return failure
	}
	submodules, failure := readSubmodules(content)
	if failure != nil {
		return fmt.Errorf("%s doesn't read as git reads it: %w", file, failure)
	}
	return walk.install(repository, file, submodules, enclosing)
}

// checkSubmodulePaths holds each path a .gitmodules names to the grammar a runner copies a path by, relative to the
// repository the file is in, so a path that climbs out of it, or is rooted anywhere else, is refused.
func checkSubmodulePaths(file string, parent string, submodules []gitSubmodule) error {
	for _, submodule := range submodules {
		if !report.IsInstallPath(submodule.path) {
			return fmt.Errorf("%s names the submodule %q, a path outside %s or the grammar a runner copies a path by", file, submodule.path, parent)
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

// compareInstallModules orders two install modules by system, then name, then version, each by code points.
func compareInstallModules(first report.InstallModule, second report.InstallModule) int {
	if difference := strings.Compare(string(first.System), string(second.System)); difference != 0 {
		return difference
	}
	if difference := strings.Compare(first.Name, second.Name); difference != 0 {
		return difference
	}
	return strings.Compare(first.Version, second.Version)
}

// finishedInstall is an install of the paths and modules given, both sorted by code points with none repeated, as
// Report.md's Install says, and refused, naming why, when it is past its bounds, since an install is held to its bounds
// where it is made.
func finishedInstall(paths []string, modules []report.InstallModule) (*report.Install, error) {
	// Appended to empty lists, so an install with none of either still writes each as a list.
	paths = append([]string{}, paths...)
	slices.Sort(paths)
	paths = slices.Compact(paths)
	modules = append([]report.InstallModule{}, modules...)
	slices.SortFunc(modules, compareInstallModules)
	modules = slices.Compact(modules)
	if len(paths) > report.InstallPathsBound {
		return nil, fmt.Errorf("the install names %d paths, past the %d it may", len(paths), report.InstallPathsBound)
	}
	if len(modules) > report.InstallModulesBound {
		return nil, fmt.Errorf("the install holds %d modules, past the %d it may", len(modules), report.InstallModulesBound)
	}
	return &report.Install{Paths: paths, Modules: modules}, nil
}
