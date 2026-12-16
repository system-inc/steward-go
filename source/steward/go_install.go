package steward

import (
	"fmt"
	"path"
	"strings"

	"github.com/system-inc/steward-go/source/gomodule"
	"github.com/system-inc/steward-go/source/report"
)

// The files a Go project pins its modules in, at the root or in each module's directory.
const (
	goModName     = "go.mod"
	goSumName     = "go.sum"
	goWorkPath    = "go.work"
	goWorkSumPath = "go.work.sum"
)

// GoInstall derives a Go project's install (libraries/nexus/source/steward/contract/Commands.md, describe, The install)
// from its own pins, never a hand-written list. A project hands it to its Project's Install, and describe calls it as it
// runs.
//
// With no go.work, it reads the go.mod and go.sum at the root; with one, the go.work, its go.work.sum, and the go.mod
// and go.sum of each module the workspace uses, since the go command at the root builds the workspace, and never the
// root's own when the workspace doesn't use it; ReadGoWorkspace holds that rule, which gotest.Modules reads too. Its
// modules are every module and version those go.sum files name, by a module's zip line or only its go.mod line, since
// an offline go command needs the go.mod of every module in its graph and a runner installs a module by name and
// version. A module the workspace uses is built from its directory and isn't installed, and nor is a module a replace
// directive replaces: by a directory, which is the project's own files, or by another module's version, which the go
// command fetches and checks against go.sum in its place, so that version is installed as go.sum names it. Every other
// directive, the go and toolchain versions among them, installs nothing; the toolchains are the declaration's own. A
// project the go command builds from vendor/ alone, as GoWorkspace.BuildsFromVendor decides it from the files and
// source's GOFLAGS, fetches no module, so its go.sum files are read for nothing and install none, and
// vendor/modules.txt, which names what vendor/ holds, is among the paths instead.
//
// Beside them are the submodules the .gitmodules in the described commit's tree names, each at the commit that tree
// pins it at, and the submodules each of those pins in turn, read from its own .gitmodules at that commit, all from
// git's own objects in source's GitDirectory and never from the tree. A submodule whose git directory isn't here is
// installed at its pin, and named in UnreadBeneath, since what it pins beneath wasn't read.
// The install's paths are the files it read that exist. A file that can't be read or doesn't parse is refused, naming
// the file and never the machine's path to it.
func GoInstall(source InstallSource) (DerivedInstall, error) {
	paths := []string{}
	sums := []string{}
	replaces := []gomodule.Replace{}
	// workspaceModules are the module paths the workspace uses, each built from its directory.
	workspaceModules := map[string]bool{}
	workspace, failure := ReadGoWorkspace(source.Root)
	if failure != nil {
		return DerivedInstall{}, failure
	}
	vendored, failure := workspace.BuildsFromVendor(source.GoFlags)
	if failure != nil {
		return DerivedInstall{}, failure
	}
	if workspace.HasWorkFile {
		paths = append(paths, goWorkPath)
		// A go.work's replace directives hold for the whole workspace.
		workReplaces, failure := installReplaces(goWorkPath, workspace.workFile)
		if failure != nil {
			return DerivedInstall{}, failure
		}
		replaces = append(replaces, workReplaces...)
		sums = append(sums, goWorkSumPath)
	}
	for _, module := range workspace.Modules {
		// A directory above the root, or rooted anywhere else, leaves a part of its go.mod's path outside the grammar.
		if workspace.HasWorkFile && (module.Directory == "" || !report.IsInstallPath(path.Join(path.Clean(module.Use), goModName))) {
			return DerivedInstall{}, fmt.Errorf("%s line %d uses the module %q, outside the project's root or the grammar a runner copies a path by", goWorkPath, module.Line, module.Use)
		}
		modPath := path.Join(module.Directory, goModName)
		content, found, failure := readInstallFile(source.Root, modPath)
		if failure != nil {
			return DerivedInstall{}, failure
		}
		if !found {
			return DerivedInstall{}, fmt.Errorf("%s uses the module %s, which holds no %s", goWorkPath, module.Directory, goModName)
		}
		paths = append(paths, modPath)
		goMod, failure := readGoMod(modPath, content)
		if failure != nil {
			return DerivedInstall{}, failure
		}
		if workspace.HasWorkFile {
			workspaceModules[goMod.path] = true
		}
		replaces = append(replaces, goMod.replaces...)
		sums = append(sums, path.Join(module.Directory, goSumName))
	}
	if vendored {
		// The build reads every module from vendor/, which the checkout holds, and fetches none, so no go.sum is read
		// and none of the modules it names is installed.
		sums = []string{}
		_, found, failure := readInstallFile(source.Root, goVendorModulesPath)
		if failure != nil {
			return DerivedInstall{}, failure
		}
		if found {
			paths = append(paths, goVendorModulesPath)
		}
	}
	modules := []report.InstallModule{}
	for _, sumPath := range sums {
		content, found, failure := readInstallFile(source.Root, sumPath)
		if failure != nil {
			return DerivedInstall{}, failure
		}
		if !found {
			continue
		}
		paths = append(paths, sumPath)
		summed, failure := readGoSum(sumPath, content)
		if failure != nil {
			return DerivedInstall{}, failure
		}
		for _, module := range summed {
			if !workspaceModules[module.Name] && !isReplacedAway(replaces, module) {
				modules = append(modules, module)
			}
		}
	}
	submodules, found, failure := installGitModules(source)
	if failure != nil {
		return DerivedInstall{}, failure
	}
	if found {
		paths = append(paths, gitModulesPath)
		modules = append(modules, submodules.modules...)
	}
	install, failure := finishedInstall(paths, modules)
	if failure != nil {
		return DerivedInstall{}, failure
	}
	return DerivedInstall{Install: install, UnreadBeneath: submodules.unreadBeneath}, nil
}

// isReplacedAway says whether a replace directive replaces a module version go.sum names, so the go command never
// fetches it. A version that is itself what a replace fetches in another's place is never replaced away.
func isReplacedAway(replaces []gomodule.Replace, module report.InstallModule) bool {
	replaced := false
	for _, replace := range replaces {
		if !replace.IsDirectory() && replace.NewPath == module.Name && replace.NewVersion == module.Version {
			return false
		}
		if replace.Path == module.Name && (replace.Version == "" || replace.Version == module.Version) {
			replaced = true
		}
	}
	return replaced
}

// goModule is what a go.mod says that an install reads: its module's path and its replace directives.
type goModule struct {
	path     string
	replaces []gomodule.Replace
}

// readGoMod reads a go.mod's module directive and its replace directives, and refuses one that names no module.
func readGoMod(file string, content []byte) (goModule, error) {
	goMod, failure := gomodule.ParseMod(file, content)
	if failure != nil {
		return goModule{}, failure
	}
	modulePath, failure := goMod.ModulePath()
	if failure != nil {
		return goModule{}, failure
	}
	if modulePath == "" {
		return goModule{}, fmt.Errorf("%s names no module", file)
	}
	replaces, failure := installReplaces(file, goMod)
	if failure != nil {
		return goModule{}, failure
	}
	return goModule{path: modulePath, replaces: replaces}, nil
}

// installReplaces are the replace directives of file, a go.mod or a go.work, as gomodule reads them. A directory is
// read from the directory of the file that names it, and one outside the project's root, or outside the grammar a
// runner copies a path by, is refused, since no box installs it.
func installReplaces(file string, goFile gomodule.File) ([]gomodule.Replace, error) {
	replaces, failure := goFile.Replaces()
	if failure != nil {
		return nil, failure
	}
	for _, replace := range replaces {
		if !replace.IsDirectory() {
			continue
		}
		// path.Join reads a rooted path as one more part, so a rooted one is outside the root before it is joined.
		resolved := path.Join(path.Dir(file), replace.NewPath)
		if strings.HasPrefix(replace.NewPath, "/") || resolved != "." && !report.IsInstallPath(resolved) {
			return nil, fmt.Errorf("%s line %d replaces %s with the directory %q, outside the project's root or the grammar a runner copies a path by", file, replace.Line, replace.Path, replace.NewPath)
		}
	}
	return replaces, nil
}

// readGoSum reads every module version a go.sum names, as the go command reads one: each line not blank holds a
// module, its version, ending /go.mod for a line of its go.mod alone, and a hash. A line that doesn't is refused,
// naming the file and the line, since an install that passed over it would leave a box without the module.
func readGoSum(file string, content []byte) ([]report.InstallModule, error) {
	modules := []report.InstallModule{}
	for index, line := range strings.Split(string(content), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		place := fmt.Sprintf("%s line %d", file, index+1)
		if len(fields) != 3 {
			return nil, fmt.Errorf("%s holds %d fields, and a line holds a module, its version and a hash", place, len(fields))
		}
		module := report.InstallModule{System: report.ModuleSystemGo, Name: fields[0], Version: strings.TrimSuffix(fields[1], "/"+goModName)}
		if failure := checkInstallModuleText(place, "name", module.Name); failure != nil {
			return nil, failure
		}
		if failure := checkInstallModuleText(place, "version", module.Version); failure != nil {
			return nil, failure
		}
		if !strings.HasPrefix(module.Version, "v") || strings.Contains(module.Version, "/") {
			return nil, fmt.Errorf("%s names the version %q, which isn't a module version: one starts with v and holds no slash", place, fields[1])
		}
		modules = append(modules, module)
	}
	return modules, nil
}
