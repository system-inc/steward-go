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

	"github.com/system-inc/steward-go/report"
)

// The files a Go project pins its modules in, at the root or in each module's directory.
const (
	goModName     = "go.mod"
	goSumName     = "go.sum"
	goWorkPath    = "go.work"
	goWorkSumPath = "go.work.sum"
)

// GoLay derives a Go project's lay (libraries/nexus/source/steward/contract/Commands.md, explain, The lay) from its
// own pins, never a hand-written list. A project hands it to its Project's Lay, and explain calls it as it runs.
//
// With no go.work, it reads the go.mod and go.sum at the root; with one, the go.work, its go.work.sum, and the go.mod
// and go.sum of each module the workspace uses, since the go command at the root builds the workspace. Its modules
// are every module and version those go.sum files name, by a module's zip line or only its go.mod line, since an
// offline go command needs the go.mod of every module in its graph and a runner lays a module by name and version.
// A module the workspace uses is built from its directory and isn't laid, and nor is a module a replace directive
// replaces: by a directory, which is the project's own files, or by another module's version, which the go command
// fetches and checks against go.sum in its place, so that version is laid as go.sum names it. Every other directive,
// the go and toolchain versions among them, lays nothing; the toolchains are the declaration's own.
//
// Beside them are the submodules the .gitmodules at the root names, each at the commit the judged commit's tree pins
// it at. The lay's paths are the files it read that exist. A file that can't be read or doesn't parse is refused,
// naming the file and never the machine's path to it.
func GoLay(source LaySource) (*report.Lay, error) {
	paths := []string{}
	directories := []string{"."}
	sums := []string{}
	replaces := []goReplace{}
	// workspaceModules are the module paths the workspace uses, each built from its directory.
	workspaceModules := map[string]bool{}
	workText, inWorkspace, failure := readLayFile(source.Root, goWorkPath)
	if failure != nil {
		return nil, failure
	}
	if inWorkspace {
		paths = append(paths, goWorkPath)
		work, failure := readGoWork(workText)
		if failure != nil {
			return nil, failure
		}
		directories = work.directories
		replaces = append(replaces, work.replaces...)
		sums = append(sums, goWorkSumPath)
	}
	for _, directory := range directories {
		modPath := path.Join(directory, goModName)
		content, found, failure := readLayFile(source.Root, modPath)
		if failure != nil {
			return nil, failure
		}
		if !found {
			if inWorkspace {
				return nil, fmt.Errorf("%s uses the module %s, which holds no %s", goWorkPath, directory, goModName)
			}
			continue
		}
		paths = append(paths, modPath)
		module, failure := readGoMod(modPath, content)
		if failure != nil {
			return nil, failure
		}
		if inWorkspace {
			workspaceModules[module.path] = true
		}
		replaces = append(replaces, module.replaces...)
		sums = append(sums, path.Join(directory, goSumName))
	}
	modules := []report.LayModule{}
	for _, sumPath := range sums {
		content, found, failure := readLayFile(source.Root, sumPath)
		if failure != nil {
			return nil, failure
		}
		if !found {
			continue
		}
		paths = append(paths, sumPath)
		summed, failure := readGoSum(sumPath, content)
		if failure != nil {
			return nil, failure
		}
		for _, laid := range summed {
			if !workspaceModules[laid.Name] && !isReplacedAway(replaces, laid) {
				modules = append(modules, laid)
			}
		}
	}
	gitModules, found, failure := layGitModules(source)
	if failure != nil {
		return nil, failure
	}
	if found {
		paths = append(paths, gitModulesPath)
		modules = append(modules, gitModules...)
	}
	return finishedLay(paths, modules)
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
func isReplacedAway(replaces []goReplace, laid report.LayModule) bool {
	replaced := false
	for _, replace := range replaces {
		if replace.newVersion != "" && replace.newPath == laid.Name && replace.newVersion == laid.Version {
			return false
		}
		if replace.path == laid.Name && (replace.version == "" || replace.version == laid.Version) {
			replaced = true
		}
	}
	return replaced
}

// goModule is what a go.mod says that a lay reads: its module's path and its replace directives.
type goModule struct {
	path     string
	replaces []goReplace
}

// readGoMod reads a go.mod's module directive and its replace directives, and refuses one that names no module.
func readGoMod(file string, content []byte) (goModule, error) {
	directives, failure := parseGoModFile(file, content)
	if failure != nil {
		return goModule{}, failure
	}
	module := goModule{replaces: []goReplace{}}
	for _, directive := range directives {
		switch directive.verb {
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

// goWork is what a go.work says that a lay reads: the directory of each module it uses, relative to the root, and its
// replace directives, which hold for the whole workspace.
type goWork struct {
	directories []string
	replaces    []goReplace
}

// readGoWork reads a go.work's use and replace directives. A module it uses outside the project's root, or at a path
// outside the grammar a runner lays a path by, is refused, since no box lays it.
func readGoWork(content []byte) (goWork, error) {
	directives, failure := parseGoModFile(goWorkPath, content)
	if failure != nil {
		return goWork{}, failure
	}
	work := goWork{directories: []string{}, replaces: []goReplace{}}
	for _, directive := range directives {
		switch directive.verb {
		case "use":
			if len(directive.arguments) != 1 || directive.arguments[0].punctuation {
				return goWork{}, fmt.Errorf("%s line %d is a use directive that doesn't name one directory", goWorkPath, directive.line)
			}
			used := directive.arguments[0].text
			// A directory above the root, or rooted anywhere else, leaves a part of its go.mod's path outside the grammar.
			directory := path.Clean(used)
			if used == "" || !report.IsLayPath(path.Join(directory, goModName)) {
				return goWork{}, fmt.Errorf("%s line %d uses the module %q, outside the project's root or the grammar a runner lays a path by", goWorkPath, directive.line, used)
			}
			work.directories = append(work.directories, directory)
		case "replace":
			replace, failure := readGoReplace(goWorkPath, directive)
			if failure != nil {
				return goWork{}, failure
			}
			work.replaces = append(work.replaces, replace)
		}
	}
	return work, nil
}

// readGoReplace reads a replace directive, `path [version] => newPath [newVersion]`. A replacement with no version is
// a directory, as the go command reads one.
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
	return replace, nil
}

// readGoSum reads every module version a go.sum names, as the go command reads one: each line not blank holds a
// module, its version, ending /go.mod for a line of its go.mod alone, and a hash. A line that doesn't is refused,
// naming the file and the line, since a lay that passed over it would leave a box without the module.
func readGoSum(file string, content []byte) ([]report.LayModule, error) {
	modules := []report.LayModule{}
	for index, line := range strings.Split(string(content), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		place := fmt.Sprintf("%s line %d", file, index+1)
		if len(fields) != 3 {
			return nil, fmt.Errorf("%s holds %d fields, and a line holds a module, its version and a hash", place, len(fields))
		}
		laid := report.LayModule{System: report.ModuleSystemGo, Name: fields[0], Version: strings.TrimSuffix(fields[1], "/"+goModName)}
		if failure := checkLayModuleText(place, "name", laid.Name); failure != nil {
			return nil, failure
		}
		if failure := checkLayModuleText(place, "version", laid.Version); failure != nil {
			return nil, failure
		}
		modules = append(modules, laid)
	}
	return modules, nil
}

// goModToken is one token of a go.mod or go.work line: a word, unquoted when it was quoted, or one of the
// punctuation characters the go command reads as a token of its own.
type goModToken struct {
	text        string
	punctuation bool
}

// goModDirective is one directive of a go.mod or go.work, its verb, its arguments and its line. A directive in a
// block, `verb (` to `)`, is its block's verb's.
type goModDirective struct {
	verb      string
	arguments []goModToken
	line      int
}

// goModPunctuation are the characters the go command reads as a token of their own.
const goModPunctuation = "()[]{},"

// parseGoModFile reads a go.mod or go.work into its directives by the go command's grammar: words split by space,
// `//` comments to the end of a line, words in double quotes with Go's escapes or in backquotes, and blocks that open
// with `verb (` and close with `)` on a line of its own. It refuses a line that doesn't read, naming the file and the
// line, and a block left open.
func parseGoModFile(file string, content []byte) ([]goModDirective, error) {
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
			directives = append(directives, goModDirective{verb: block, arguments: tokens, line: index + 1})
		case tokens[0].punctuation:
			return nil, fmt.Errorf("%s line %d starts with %q, not a directive", file, index+1, tokens[0].text)
		case len(tokens) == 2 && tokens[1].punctuation && tokens[1].text == "(":
			block, blockLine = tokens[0].text, index+1
		default:
			directives = append(directives, goModDirective{verb: tokens[0].text, arguments: tokens[1:], line: index + 1})
		}
	}
	if block != "" {
		return nil, fmt.Errorf("%s line %d opens a %s block that is never closed", file, blockLine, block)
	}
	return directives, nil
}

// goModTokens splits one line of a go.mod or go.work into its tokens.
func goModTokens(line string) ([]goModToken, error) {
	tokens := []goModToken{}
	rest := strings.TrimSuffix(line, "\r")
	for rest != "" {
		character, width := utf8.DecodeRuneInString(rest)
		switch {
		case strings.HasPrefix(rest, "//"):
			return tokens, nil
		case unicode.IsSpace(character):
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
		case character == utf8.RuneError || !unicode.IsPrint(character):
			return nil, fmt.Errorf("it holds the character %q, which no word may", character)
		default:
			end := strings.IndexFunc(rest, func(next rune) bool {
				return unicode.IsSpace(next) || strings.ContainsRune(goModPunctuation, next)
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
