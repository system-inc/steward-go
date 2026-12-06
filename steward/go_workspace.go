package steward

import (
	"fmt"
	"path"
	"path/filepath"
	"strings"
)

// GoWorkspace is which modules the go command builds at a Go project's root, read from the root's go.work and go.mod.
// GoLay derives a lay from it and gotest.Modules the modules a step judges, so the two never disagree about what the
// project's modules are.
type GoWorkspace struct {
	// HasWorkFile says the root holds a go.work, so the go command at the root builds in workspace mode.
	HasWorkFile bool
	// Modules are the modules the go command builds at the root: with a go.work, each its use directives name, in the
	// order they name them; with none, the root's own alone, when it holds a go.mod.
	Modules []GoWorkspaceModule
	// directives are the go.work's, for what else it says, such as the replaces that hold for the whole workspace.
	directives []goModDirective
}

// GoWorkspaceModule is one module the go command builds at a Go project's root.
type GoWorkspaceModule struct {
	// Directory is the module's directory relative to the root with forward slashes, "." for the root itself, and
	// empty when the module lies outside the root.
	Directory string
	// Use is the go.work's use directive naming the module, as written, and empty for the root's own module when the
	// root holds no go.work.
	Use string
	// Line is the go.work's line holding that use, and 0 when the root holds no go.work.
	Line int
}

// ReadGoWorkspace reads which modules the go command builds at a Go project's root, as the go command decides it
// (cmd/go/internal/modload's LoadWorkFile, which takes a workspace's module roots from its use directives alone). With
// a go.work at the root, the modules are exactly the directories its use directives name, so a go.mod at the root that
// the workspace doesn't use is no module of the build, and the go command at the root refuses to build it. With none,
// the module is the root's own when it holds a go.mod, and there is none when it doesn't.
//
// A go.work the go command's grammar doesn't read, a use that doesn't name one directory, and a directory used twice
// are refused, as the go command refuses them. A file that can't be read is refused, naming the file and never the
// machine's path to it.
func ReadGoWorkspace(root string) (GoWorkspace, error) {
	content, hasWorkFile, failure := readLayFile(root, goWorkPath)
	if failure != nil {
		return GoWorkspace{}, failure
	}
	if !hasWorkFile {
		_, hasGoMod, failure := readLayFile(root, goModName)
		if failure != nil {
			return GoWorkspace{}, failure
		}
		workspace := GoWorkspace{Modules: []GoWorkspaceModule{}}
		if hasGoMod {
			workspace.Modules = append(workspace.Modules, GoWorkspaceModule{Directory: "."})
		}
		return workspace, nil
	}
	directives, failure := parseGoModFile(goWorkPath, content, goWorkFileGrammar)
	if failure != nil {
		return GoWorkspace{}, failure
	}
	workspace := GoWorkspace{HasWorkFile: true, Modules: []GoWorkspaceModule{}, directives: directives}
	// usedAt is the line of the use naming each module root, by its full path, as the go command tells them apart.
	usedAt := map[string]int{}
	for _, directive := range directives {
		if directive.verb != "use" {
			continue
		}
		if len(directive.arguments) != 1 || directive.arguments[0].punctuation || directive.arguments[0].text == "" {
			return GoWorkspace{}, fmt.Errorf("%s line %d is a use directive that doesn't name one directory", goWorkPath, directive.line)
		}
		used := directive.arguments[0].text
		moduleRoot := filepath.FromSlash(used)
		if !filepath.IsAbs(moduleRoot) {
			moduleRoot = filepath.Join(root, moduleRoot)
		}
		moduleRoot = filepath.Clean(moduleRoot)
		if earlier, seen := usedAt[moduleRoot]; seen {
			return GoWorkspace{}, fmt.Errorf("%s line %d uses %q, a directory line %d already uses, and the go command refuses a directory used twice", goWorkPath, directive.line, used, earlier)
		}
		usedAt[moduleRoot] = directive.line
		workspace.Modules = append(workspace.Modules, GoWorkspaceModule{Directory: directoryWithin(root, moduleRoot), Use: used, Line: directive.line})
	}
	return workspace, nil
}

// directoryWithin is a directory as relative to root with forward slashes, "." for root itself, and empty when it lies
// outside root.
func directoryWithin(root string, directory string) string {
	relative, failure := filepath.Rel(filepath.Clean(root), directory)
	if failure != nil {
		return ""
	}
	relative = path.Clean(filepath.ToSlash(relative))
	if relative == ".." || strings.HasPrefix(relative, "../") || path.IsAbs(relative) {
		return ""
	}
	return relative
}
