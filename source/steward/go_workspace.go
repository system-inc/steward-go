package steward

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
)

// The directory the go command builds a vendored project from, and the file in it that names what it holds, at the
// root, where a module's or a workspace's vendor directory sits.
const (
	goVendorPath        = "vendor"
	goVendorModulesPath = "vendor/modules.txt"
)

// GoWorkspace is which modules the go command builds at a Go project's root, read from the root's go.work and go.mod.
// GoInstall derives an install from it and gotest.Modules the modules a step judges, so the two never disagree about
// what the project's modules are.
type GoWorkspace struct {
	// HasWorkFile says the root holds a go.work, so the go command at the root builds in workspace mode.
	HasWorkFile bool
	// Modules are the modules the go command builds at the root: with a go.work, each its use directives name, in the
	// order they name them; with none, the root's own alone, when it holds a go.mod.
	Modules []GoWorkspaceModule
	// directives are the go.work's, for what else it says, such as the replaces that hold for the whole workspace.
	directives []goModDirective
	// vendorsByDefault says the go command at the root builds from vendor/ when no -mod flag says otherwise: the root
	// holds a vendor directory, the go version of the go.work, or of the go.mod with none, is 1.14 or later, and the
	// vendor directory's modules.txt was written for the mode the go command runs in, a workspace's or a module's.
	vendorsByDefault bool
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
	content, hasWorkFile, failure := readInstallFile(root, goWorkPath)
	if failure != nil {
		return GoWorkspace{}, failure
	}
	if !hasWorkFile {
		_, hasGoMod, failure := readInstallFile(root, goModName)
		if failure != nil {
			return GoWorkspace{}, failure
		}
		workspace := GoWorkspace{Modules: []GoWorkspaceModule{}}
		if hasGoMod {
			workspace.Modules = append(workspace.Modules, GoWorkspaceModule{Directory: "."})
			if workspace.vendorsByDefault, failure = vendorsByDefault(root, goModName, false); failure != nil {
				return GoWorkspace{}, failure
			}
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
		if directive.keyword != "use" {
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
	if len(workspace.Modules) > 0 {
		if workspace.vendorsByDefault, failure = vendorsByDefault(root, goWorkPath, true); failure != nil {
			return GoWorkspace{}, failure
		}
	}
	return workspace, nil
}

// BuildsFromVendor says whether the go command at the root builds from vendor/ alone, reading no module from a proxy
// or the module cache, as cmd/go/internal/modload's setDefaultBuildMod decides it. goFlags is GOFLAGS as the build
// reads it: a -mod flag there decides, the last one given, as the go command sets each in turn, vendor building from
// vendor/ and mod or readonly from modules. With none, the go command builds from vendor/ when the root holds a vendor
// directory, the go version of the go.work, or of the go.mod with none, is 1.14 or later, and vendor/modules.txt was
// written for the mode it runs in: marked `## workspace` on its first line in a workspace, unmarked or absent outside
// one. A GOFLAGS that doesn't split, or a -mod the go command refuses, is refused, naming it. A -mod given on a go
// command's own line, or set in the machine's go env file, is the build's own word, which this reads nothing of.
func (workspace GoWorkspace) BuildsFromVendor(goFlags string) (bool, error) {
	flags, failure := splitGoFlags(goFlags)
	if failure != nil {
		return false, failure
	}
	mode := ""
	for _, flag := range flags {
		name, value, hasValue := strings.Cut(strings.TrimPrefix(flag, "-"), "=")
		if strings.TrimPrefix(name, "-") != "mod" {
			continue
		}
		if !hasValue {
			return false, fmt.Errorf("GOFLAGS holds %s with no value, and the go command reads -mod only as -mod=value", flag)
		}
		mode = value
	}
	switch {
	case mode == "":
		return workspace.vendorsByDefault, nil
	case mode != "vendor" && mode != "readonly" && mode != "mod":
		return false, fmt.Errorf("GOFLAGS sets -mod to %q, and the go command takes vendor, readonly or mod", mode)
	case mode == "mod" && workspace.HasWorkFile:
		return false, errors.New("GOFLAGS sets -mod=mod, and in a workspace the go command takes only readonly or vendor")
	}
	return mode == "vendor", nil
}

// vendorsByDefault says whether the go command at root builds from vendor/ with no -mod flag, its go version read from
// versionFile, the go.work in a workspace or the root's go.mod outside one.
func vendorsByDefault(root string, versionFile string, inWorkspace bool) (bool, error) {
	tree, failure := os.OpenRoot(root)
	if errors.Is(failure, fs.ErrNotExist) {
		return false, nil
	}
	if failure != nil {
		return false, fmt.Errorf("the project's root can't be opened to read %s: %w", goVendorPath, unwrapPath(failure))
	}
	defer tree.Close()
	information, failure := tree.Stat(goVendorPath)
	switch {
	case errors.Is(failure, fs.ErrNotExist):
		return false, nil
	case failure != nil:
		return false, fmt.Errorf("%s can't be read: %w", goVendorPath, unwrapPath(failure))
	case !information.IsDir():
		return false, nil
	}
	content, _, failure := readInstallFile(root, versionFile)
	if failure != nil {
		return false, failure
	}
	grammar := goModFileGrammar
	if inWorkspace {
		grammar = goWorkFileGrammar
	}
	directives, failure := parseGoModFile(versionFile, content, grammar)
	if failure != nil {
		return false, failure
	}
	version := ""
	for _, directive := range directives {
		if directive.keyword == "go" && len(directive.arguments) == 1 {
			version = directive.arguments[0].text
		}
	}
	// An unspecified version, or one before 1.14, leaves vendor/ unused, as the go command says it does.
	if version == "" || !goVersionAtLeast(version, 1, 14) {
		return false, nil
	}
	forWorkspace, failure := vendorIsForWorkspace(tree)
	if failure != nil {
		return false, failure
	}
	return forWorkspace == inWorkspace, nil
}

// vendorIsForWorkspace says whether vendor/modules.txt was written for a workspace: its first line, within its first
// 512 bytes as the go command reads it, a `## ` line whose entries, split by semicolons, hold `workspace`. A vendor
// directory with no modules.txt is a module's. It reads through tree, the handle rooted at the project's root.
func vendorIsForWorkspace(tree *os.Root) (bool, error) {
	file, failure := tree.Open(filepath.FromSlash(goVendorModulesPath))
	if errors.Is(failure, fs.ErrNotExist) {
		return false, nil
	}
	if failure != nil {
		return false, fmt.Errorf("%s can't be read: %w", goVendorModulesPath, unwrapPath(failure))
	}
	defer file.Close()
	start := make([]byte, 512)
	read, failure := file.Read(start)
	if failure != nil && !errors.Is(failure, io.EOF) {
		return false, fmt.Errorf("%s can't be read: %w", goVendorModulesPath, unwrapPath(failure))
	}
	line, _, _ := strings.Cut(string(start[:read]), "\n")
	annotations, marked := strings.CutPrefix(line, "## ")
	if !marked {
		return false, nil
	}
	for entry := range strings.SplitSeq(annotations, ";") {
		if strings.TrimSpace(entry) == "workspace" {
			return true, nil
		}
	}
	return false, nil
}

// goVersionAtLeast says whether a go directive's version, such as 1.21, 1.22.3 or 1.23rc1, is at least major.minor,
// read by its leading numbers as the go command's gover orders them. A version whose major number doesn't read is not.
func goVersionAtLeast(version string, major int, minor int) bool {
	majorText, rest, _ := strings.Cut(version, ".")
	minorText := rest
	if end := strings.IndexFunc(rest, func(character rune) bool { return character < '0' || character > '9' }); end >= 0 {
		minorText = rest[:end]
	}
	readMajor, failure := strconv.Atoi(majorText)
	if failure != nil {
		return false
	}
	// A version with no minor number, such as 1, is 1.0.
	readMinor, _ := strconv.Atoi(minorText)
	return readMajor > major || (readMajor == major && readMinor >= minor)
}

// splitGoFlags splits GOFLAGS into its flags as the go command's quoted.Split does: fields parted by spaces, a field
// that starts with a single or double quote running to the next of that quote and kept without them, with no escapes,
// and a quote left open refused.
func splitGoFlags(goFlags string) ([]string, error) {
	flags := []string{}
	rest := goFlags
	for {
		rest = strings.TrimLeft(rest, " \t\n\r")
		if rest == "" {
			return flags, nil
		}
		if quote := rest[0]; quote == '"' || quote == '\'' {
			end := strings.IndexByte(rest[1:], quote)
			if end < 0 {
				return nil, fmt.Errorf("GOFLAGS holds a %c quote that isn't closed", quote)
			}
			flags = append(flags, rest[1:end+1])
			rest = rest[end+2:]
			continue
		}
		end := strings.IndexAny(rest, " \t\n\r")
		if end < 0 {
			end = len(rest)
		}
		flags = append(flags, rest[:end])
		rest = rest[end:]
	}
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
