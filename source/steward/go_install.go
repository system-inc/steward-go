package steward

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/system-inc/steward-go/source/report"
)

// The files a Go project pins its modules in, at the root or in each module's directory.
const (
	goModName     = "go.mod"
	goSumName     = "go.sum"
	goWorkPath    = "go.work"
	goWorkSumPath = "go.work.sum"
)

// GoInstall derives a Go project's install (libraries/nexus/source/steward/contract/Commands.md, explain, The install)
// from its own pins, never a hand-written list. A project hands it to its Project's Install, and explain calls it as it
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
// Beside them are the submodules the .gitmodules in the explained commit's tree names, each at the commit that tree
// pins it at, and the submodules each of those pins in turn, read from its own .gitmodules at that commit, all from
// git's own objects in source's GitDirectory and never from the tree. A submodule whose git directory isn't here is
// installed at its pin, and named in UnreadBeneath, since what it pins beneath wasn't read.
// The install's paths are the files it read that exist. A file that can't be read or doesn't parse is refused, naming
// the file and never the machine's path to it.
func GoInstall(source InstallSource) (DerivedInstall, error) {
	paths := []string{}
	sums := []string{}
	replaces := []goReplace{}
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
		workReplaces, failure := goWorkReplaces(workspace.directives)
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

// goReplace is one replace directive: the module it replaces, at one version or, when version is empty, at every
// one, and the module version that replaces it, or no module when a directory replaces it.
type goReplace struct {
	path       string
	version    string
	newPath    string
	newVersion string
}

// isReplacedAway says whether a replace directive replaces a module version go.sum names, so the go command never
// fetches it. A version that is itself what a replace fetches in another's place is never replaced away.
func isReplacedAway(replaces []goReplace, module report.InstallModule) bool {
	replaced := false
	for _, replace := range replaces {
		if replace.newVersion != "" && replace.newPath == module.Name && replace.newVersion == module.Version {
			return false
		}
		if replace.path == module.Name && (replace.version == "" || replace.version == module.Version) {
			replaced = true
		}
	}
	return replaced
}

// goModule is what a go.mod says that an install reads: its module's path and its replace directives.
type goModule struct {
	path     string
	replaces []goReplace
}

// readGoMod reads a go.mod's module directive and its replace directives, and refuses one that names no module.
func readGoMod(file string, content []byte) (goModule, error) {
	directives, failure := parseGoModFile(file, content, goModFileGrammar)
	if failure != nil {
		return goModule{}, failure
	}
	module := goModule{replaces: []goReplace{}}
	for _, directive := range directives {
		switch directive.keyword {
		case "module":
			if len(directive.arguments) != 1 || directive.arguments[0].punctuation {
				return goModule{}, fmt.Errorf("%s line %d is a module directive that doesn't name one module", file, directive.line)
			}
			module.path = directive.arguments[0].text
		case "replace":
			replace, failure := readGoReplace(file, directive)
			if failure != nil {
				return goModule{}, failure
			}
			module.replaces = append(module.replaces, replace)
		}
	}
	if module.path == "" {
		return goModule{}, fmt.Errorf("%s names no module", file)
	}
	return module, nil
}

// goWorkReplaces are a go.work's replace directives, which hold for the whole workspace.
func goWorkReplaces(directives []goModDirective) ([]goReplace, error) {
	replaces := []goReplace{}
	for _, directive := range directives {
		if directive.keyword != "replace" {
			continue
		}
		replace, failure := readGoReplace(goWorkPath, directive)
		if failure != nil {
			return nil, failure
		}
		replaces = append(replaces, replace)
	}
	return replaces, nil
}

// readGoReplace reads a replace directive, `path [version] => newPath [newVersion]`, as the go command reads one: a
// replacement with no version is a directory, and one with a version is a module. A replacement with no version that
// isn't a directory path, and a directory given a version, are refused, as the go command refuses them. A directory
// is read from the directory of the file that names it, and one outside the project's root, or outside the grammar a
// runner copies a path by, is refused, since no box installs it.
func readGoReplace(file string, directive goModDirective) (goReplace, error) {
	words := []string{}
	for _, argument := range directive.arguments {
		if argument.punctuation {
			return goReplace{}, fmt.Errorf("%s line %d is a replace directive holding %q", file, directive.line, argument.text)
		}
		words = append(words, argument.text)
	}
	// How many words come before the arrow and after it; with no arrow, before is -1.
	arrow := slices.Index(words, "=>")
	before, after := arrow, len(words)-arrow-1
	if before < 1 || before > 2 || after < 1 || after > 2 {
		return goReplace{}, fmt.Errorf("%s line %d is a replace directive that isn't a module, maybe a version, =>, and its replacement", file, directive.line)
	}
	replace := goReplace{path: words[0], newPath: words[arrow+1]}
	if before == 2 {
		replace.version = words[1]
	}
	if after == 2 {
		replace.newVersion = words[arrow+2]
	}
	isDirectory := isGoDirectoryPath(replace.newPath)
	switch {
	case after == 1 && !isDirectory:
		return goReplace{}, fmt.Errorf("%s line %d replaces %s with %q, which has no version and isn't a directory, one starting with ./, ../ or /", file, directive.line, replace.path, replace.newPath)
	case after == 2 && isDirectory:
		return goReplace{}, fmt.Errorf("%s line %d replaces %s with the directory %q at a version, and a directory has none", file, directive.line, replace.path, replace.newPath)
	case isDirectory:
		// path.Join reads a rooted path as one more part, so a rooted one is outside the root before it is joined.
		resolved := path.Join(path.Dir(file), replace.newPath)
		if strings.HasPrefix(replace.newPath, "/") || resolved != "." && !report.IsInstallPath(resolved) {
			return goReplace{}, fmt.Errorf("%s line %d replaces %s with the directory %q, outside the project's root or the grammar a runner copies a path by", file, directive.line, replace.path, replace.newPath)
		}
	}
	return replace, nil
}

// isGoDirectoryPath says whether a replacement is a directory, as the go command decides it: `.` or `..` or a path
// starting with either and a separator, a rooted path, or one starting with a drive letter, in either system's
// separators, since a go.mod moves between them.
func isGoDirectoryPath(replacement string) bool {
	for _, prefix := range []string{"./", `.\`, "../", `..\`, "/", `\`} {
		if strings.HasPrefix(replacement, prefix) {
			return true
		}
	}
	hasDriveLetter := len(replacement) >= 2 && replacement[1] == ':' &&
		('A' <= replacement[0] && replacement[0] <= 'Z' || 'a' <= replacement[0] && replacement[0] <= 'z')
	return replacement == "." || replacement == ".." || hasDriveLetter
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

// goModToken is one token of a go.mod or go.work line: a word, unquoted when it was quoted, or one of the
// punctuation characters the go command reads as a token of its own.
type goModToken struct {
	text        string
	punctuation bool
}

// goModDirective is one directive of a go.mod or go.work, its keyword, its arguments and its line. A directive in a
// block, `keyword (` to `)`, is its block's keyword's.
type goModDirective struct {
	keyword   string
	arguments []goModToken
	line      int
}

// goModPunctuation are the characters the go command reads as a token of their own.
const goModPunctuation = "()[]{},"

// goModGrammar is the keywords a go.mod or go.work holds, as the go command's modfile reads them: the keyword of each
// directive it knows, and the keywords that may open a block.
type goModGrammar struct {
	keywords      []string
	blockKeywords []string
}

// The keywords of a go.mod and of a go.work. A keyword outside them is refused, as the go command refuses it, rather than
// passed over, since a misspelled replace passed over would install a module the go command never fetches.
var (
	goModFileGrammar = goModGrammar{
		keywords:      []string{"module", "go", "toolchain", "godebug", "require", "exclude", "replace", "retract", "tool", "ignore"},
		blockKeywords: []string{"module", "godebug", "require", "exclude", "replace", "retract", "tool", "ignore"},
	}
	goWorkFileGrammar = goModGrammar{
		keywords:      []string{"go", "toolchain", "godebug", "use", "replace"},
		blockKeywords: []string{"godebug", "use", "replace"},
	}
)

// parseGoModFile reads a go.mod or go.work into its directives by the go command's grammar: words split by space,
// `//` comments to the end of a line, words in double quotes with Go's escapes or in backquotes, and blocks that open
// with `keyword (` and close with `)` on a line of its own. It refuses a line that doesn't read, a keyword or a block the
// grammar doesn't hold, and a block left open, naming the file and the line.
func parseGoModFile(file string, content []byte, grammar goModGrammar) ([]goModDirective, error) {
	directives := []goModDirective{}
	block, blockLine := "", 0
	for index, line := range strings.Split(string(content), "\n") {
		tokens, failure := goModTokens(line)
		if failure != nil {
			return nil, fmt.Errorf("%s line %d: %w", file, index+1, failure)
		}
		switch {
		case len(tokens) == 0:
		case block != "" && len(tokens) == 1 && tokens[0].punctuation && tokens[0].text == ")":
			block = ""
		case block != "":
			directives = append(directives, goModDirective{keyword: block, arguments: tokens, line: index + 1})
		case tokens[0].punctuation:
			return nil, fmt.Errorf("%s line %d starts with %q, not a directive", file, index+1, tokens[0].text)
		case !slices.Contains(grammar.keywords, tokens[0].text):
			return nil, fmt.Errorf("%s line %d holds the directive %q, which the go command doesn't know", file, index+1, tokens[0].text)
		case len(tokens) == 2 && tokens[1].punctuation && tokens[1].text == "(":
			if !slices.Contains(grammar.blockKeywords, tokens[0].text) {
				return nil, fmt.Errorf("%s line %d opens a %s block, and the go command reads none", file, index+1, tokens[0].text)
			}
			block, blockLine = tokens[0].text, index+1
		default:
			directives = append(directives, goModDirective{keyword: tokens[0].text, arguments: tokens[1:], line: index + 1})
		}
	}
	if block != "" {
		return nil, fmt.Errorf("%s line %d opens a %s block that is never closed", file, blockLine, block)
	}
	return directives, nil
}

// goModTokens splits one line of a go.mod or go.work into its tokens. Only a space, a tab and a carriage return part
// them, as the go command's lexer reads them, and any other space is refused rather than read as a separator.
func goModTokens(line string) ([]goModToken, error) {
	tokens := []goModToken{}
	rest := strings.TrimSuffix(line, "\r")
	for rest != "" {
		character, width := utf8.DecodeRuneInString(rest)
		switch {
		case strings.HasPrefix(rest, "//"):
			return tokens, nil
		case isGoModSeparator(character):
			rest = rest[width:]
		case strings.ContainsRune(goModPunctuation, character):
			tokens = append(tokens, goModToken{text: string(character), punctuation: true})
			rest = rest[width:]
		case character == '"' || character == '`':
			end := closingQuote(rest)
			if end < 0 {
				return nil, errors.New("a quoted word isn't closed on its line")
			}
			word, failure := strconv.Unquote(rest[:end+1])
			if failure != nil {
				return nil, fmt.Errorf("the quoted word %s doesn't unquote", rest[:end+1])
			}
			tokens = append(tokens, goModToken{text: word})
			rest = rest[end+1:]
		case character == utf8.RuneError || unicode.IsSpace(character) || !unicode.IsPrint(character):
			return nil, fmt.Errorf("it holds the character %q, which no word may", character)
		default:
			// A word ends where a character that is no part of one starts, as the go command's isIdent says.
			end := strings.IndexFunc(rest, func(next rune) bool {
				return strings.ContainsRune(goModPunctuation, next) || unicode.IsSpace(next) || !unicode.IsPrint(next)
			})
			if end < 0 {
				end = len(rest)
			}
			if comment := strings.Index(rest[:end], "//"); comment >= 0 {
				end = comment
			}
			tokens = append(tokens, goModToken{text: rest[:end]})
			rest = rest[end:]
		}
	}
	return tokens, nil
}

// isGoModSeparator is a character that parts the tokens of a go.mod or go.work line.
func isGoModSeparator(character rune) bool {
	return character == ' ' || character == '\t' || character == '\r'
}

// closingQuote is the index of the quote that closes the quoted word text starts with, -1 when none does: a
// backquote closes at the next backquote, and a double quote at the next one no backslash escapes.
func closingQuote(text string) int {
	if text[0] == '`' {
		end := strings.IndexByte(text[1:], '`')
		if end < 0 {
			return -1
		}
		return end + 1
	}
	for index := 1; index < len(text); index++ {
		switch text[index] {
		case '\\':
			index++
		case '"':
			return index
		}
	}
	return -1
}
