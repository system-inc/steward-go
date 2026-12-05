package gotest

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// RootModule is the project's root as Modules names it, when the root holds a go.mod of its own.
const RootModule = "."

// Modules are the module directories a step works over, relative to the project's root with forward slashes: the
// root's own, RootModule, first when the root holds a go.mod, then each directory the root's go.work uses, in lexical
// order, each once. They are read from the project's own files rather than listed by a steward, so a module added to
// the workspace is judged without anyone remembering to name it again.
//
// A use outside the project's root is left out: it is another project's module, and a tool runs only under the root.
// A project with neither a go.mod nor a go.work at its root has nothing to judge, and that is an error.
func Modules(root string) ([]string, error) {
	modules := []string{}
	if _, failure := os.Stat(filepath.Join(root, "go.mod")); failure == nil {
		modules = append(modules, RootModule)
	} else if !errors.Is(failure, fs.ErrNotExist) {
		return nil, fmt.Errorf("the project's go.mod couldn't be read: %v", causeOfPath(failure))
	}
	workspace, failure := os.ReadFile(filepath.Join(root, "go.work"))
	if failure != nil && !errors.Is(failure, fs.ErrNotExist) {
		return nil, fmt.Errorf("the project's go.work couldn't be read: %v", causeOfPath(failure))
	}
	uses, failure := workspaceUses(string(workspace))
	if failure != nil {
		return nil, failure
	}
	used := []string{}
	for _, use := range uses {
		directory, inside := withinRoot(root, use)
		switch {
		case !inside || slices.Contains(modules, directory) || slices.Contains(used, directory):
			continue
		case directory == RootModule:
			// modules holds nothing yet, since the root has no go.mod of its own, so the root is still first.
			modules = append(modules, RootModule)
		default:
			used = append(used, directory)
		}
	}
	slices.Sort(used)
	modules = append(modules, used...)
	if len(modules) == 0 {
		return nil, errors.New("the project's root holds neither a go.mod nor a go.work that uses a module, so there is nothing to judge")
	}
	return modules, nil
}

// workspaceUses are the directories a go.work's use directives name, as written: a use on its own line, or a block of
// them between `use (` and `)`, each bare or quoted, with `//` comments taken out.
func workspaceUses(workspace string) ([]string, error) {
	uses := []string{}
	inBlock := false
	for number, line := range strings.Split(workspace, "\n") {
		words, failure := workspaceWords(line)
		if failure != nil {
			return nil, fmt.Errorf("go.work:%d: %v", number+1, failure)
		}
		if inBlock {
			if len(words) > 0 && words[0] == ")" {
				inBlock = false
				continue
			}
			uses = append(uses, words...)
			continue
		}
		if len(words) == 0 || words[0] != "use" {
			continue
		}
		words = words[1:]
		if len(words) > 0 && words[0] == "(" {
			// A block may open and close on one line, `use ( ./a )`, and otherwise runs to its own `)`.
			if words[len(words)-1] == ")" {
				uses = append(uses, words[1:len(words)-1]...)
				continue
			}
			inBlock = true
			uses = append(uses, words[1:]...)
			continue
		}
		uses = append(uses, words...)
	}
	return uses, nil
}

// workspaceWords splits one line of a go.work into its words, up to a `//` comment: each parenthesis its own word,
// and a quoted word unquoted, so a path that holds a space or `//` is read whole.
func workspaceWords(line string) ([]string, error) {
	words := []string{}
	rest := line
	for {
		rest = strings.TrimLeft(rest, " \t\r")
		switch {
		case rest == "" || strings.HasPrefix(rest, "//"):
			return words, nil
		case rest[0] == '(' || rest[0] == ')':
			words = append(words, rest[:1])
			rest = rest[1:]
		case rest[0] == '"' || rest[0] == '`':
			quoted, failure := strconv.QuotedPrefix(rest)
			if failure != nil {
				return nil, fmt.Errorf("a quoted path doesn't close: %s", rest)
			}
			word, _ := strconv.Unquote(quoted)
			words = append(words, word)
			rest = rest[len(quoted):]
		default:
			end := strings.IndexAny(rest, " \t\r()")
			if end < 0 {
				end = len(rest)
			}
			if comment := strings.Index(rest[:end], "//"); comment >= 0 {
				end = comment
			}
			words = append(words, rest[:end])
			rest = rest[end:]
		}
	}
}

// withinRoot is a go.work use as a directory relative to the root with forward slashes, RootModule for the root
// itself, and whether it lies under the root at all.
func withinRoot(root string, use string) (string, bool) {
	directory := filepath.FromSlash(use)
	if filepath.IsAbs(directory) {
		relative, failure := filepath.Rel(root, directory)
		if failure != nil {
			return "", false
		}
		directory = relative
	}
	cleaned := path.Clean(filepath.ToSlash(directory))
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") || path.IsAbs(cleaned) {
		return "", false
	}
	return cleaned, true
}

// causeOfPath keeps a file error's cause and drops its path, which is the machine's own.
func causeOfPath(failure error) error {
	var pathError *fs.PathError
	if errors.As(failure, &pathError) {
		return pathError.Err
	}
	return failure
}
