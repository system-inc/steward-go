package gotest

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"syscall"

	"github.com/system-inc/steward-go/source/steward"
)

// RootModule is the project's root as Modules names it, when the root's own go.mod is a module the go command builds.
const RootModule = "."

// Modules are the module directories a step works over, relative to the project's root with forward slashes: those
// the go command builds at the root, as steward.ReadGoWorkspace reads them, the root's own, RootModule, first when it
// is one, then the rest in lexical order. With a go.work, they are exactly the directories it uses, so a go.mod at the
// root the workspace doesn't use is no module, since the go command at the root refuses to build it; with none, the
// root's own alone. They are read from the project's own files rather than listed by a steward, so a module added to
// the workspace is judged without anyone remembering to name it again.
//
// A use outside the project's root is left out: it is another project's module, and a tool runs only under the root.
// A project whose root holds neither a go.mod nor a go.work that uses a module under it has nothing to judge, and that
// is an error.
func Modules(root string) ([]string, error) {
	workspace, failure := steward.ReadGoWorkspace(root)
	if failure != nil {
		return nil, fmt.Errorf("the project's modules couldn't be read: %w", failure)
	}
	modules := []string{}
	used := []string{}
	for _, module := range workspace.Modules {
		switch module.Directory {
		case "":
			// The module lies outside the root, where no tool of the step runs.
		case RootModule:
			modules = append(modules, RootModule)
		default:
			used = append(used, module.Directory)
		}
	}
	slices.Sort(used)
	modules = append(modules, used...)
	if len(modules) == 0 {
		return nil, errors.New("the project's root holds neither a go.mod nor a go.work that uses a module under it, so there is nothing to judge")
	}
	return modules, nil
}

// modulesUnderTest are the modules a step judges, as steward.Context.JudgedSet reads them with Modules
// (libraries/nexus/source/steward/contract/Commands.md, Inputs, wall 4). Built from the base with a candidate, they are
// every module the base's go.work names, or with none at the base the root's own, that still holds its go.mod in the
// candidate's tree, then each module the candidate's go.work adds: a candidate whose go.work drops a module it keeps,
// the root's own among them, is still judged on it, and a module it adds is judged. On any other run they are the
// modules of the tree steward.Context.TreeUnderTest opens, as Modules reads them there.
func modulesUnderTest(stepContext *steward.Context) ([]string, error) {
	return stepContext.JudgedSet(Modules, moduleStillExists)
}

// moduleStillExists says whether module, a module directory as Modules names it, still holds its go.mod in tree, as
// the go command reads it: a go.mod that is a link, or under a directory that is one, is followed to what it names, as
// go follows it, so a module whose go.mod a candidate makes a link is still judged. It is read through a handle rooted
// at the tree, so a link that leads out of the tree reads nothing there, and that is refused, naming the go.mod, since
// go would build the module from files no copy of the candidate holds. A go.mod that is missing, or isn't a file,
// holds no module.
func moduleStillExists(tree string, module string) (bool, error) {
	goMod := "go.mod"
	if module != RootModule {
		goMod = path.Join(module, goMod)
	}
	root, failure := os.OpenRoot(tree)
	if failure != nil {
		return false, fmt.Errorf("the candidate's tree can't be opened to read %s: %w", goMod, failure)
	}
	defer root.Close() // Ignored: the handle was only read through.
	information, failure := root.Stat(filepath.FromSlash(goMod))
	// Every failure the system answers is an Errno; the handle's own refusal of a path that leads out of the tree,
	// through a link at the go.mod or at a directory above it, is the one that isn't.
	var systemFailure syscall.Errno
	switch {
	case failure == nil:
		return information.Mode().IsRegular(), nil
	case errors.Is(failure, fs.ErrNotExist), errors.Is(failure, syscall.ENOTDIR):
		return false, nil
	case !errors.As(failure, &systemFailure):
		return false, steward.Refuse(fmt.Sprintf("the candidate's %s, the module %s names, leads out of its tree "+
			"through a link, so the module can't be judged from the candidate's own files", goMod, module))
	}
	return false, fmt.Errorf("the candidate's %s, the module %s names, can't be read: %w", goMod, module, failure)
}
