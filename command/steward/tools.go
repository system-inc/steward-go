package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/system-inc/steward-go/source/steward"
)

// nexusDirectory is the nexus submodule, relative to the project's root, pinned at one commit. It holds the contract
// (source/steward/contract) and the golden reports report's tests read.
const nexusDirectory = "libraries/nexus"

// isSetAside says whether a directory, by its path relative to the root with forward slashes, holds what isn't the
// project's own: git's, and nexus, another repository's tree, pinned here and judged there.
func isSetAside(relative string) bool {
	return path.Base(relative) == ".git" || relative == nexusDirectory
}

// projectFiles are every regular file under the project's root but what isSetAside sets aside, relative to the root
// with forward slashes, in lexical order. The working tree is read rather than git's index, so a file not yet added
// is judged before it can be committed.
func projectFiles(root string) ([]string, error) {
	var files []string
	failure := filepath.WalkDir(root, func(walked string, entry fs.DirEntry, walkFailure error) error {
		if walkFailure != nil {
			return walkFailure
		}
		relative, relativeFailure := filepath.Rel(root, walked)
		if relativeFailure != nil {
			return relativeFailure
		}
		relative = filepath.ToSlash(relative)
		if entry.IsDir() && isSetAside(relative) {
			return filepath.SkipDir
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		files = append(files, relative)
		return nil
	})
	if failure != nil {
		return nil, fmt.Errorf("the project's files couldn't be listed: %v", failure)
	}
	return files, nil
}

// lineMatch is one line of a file that a rule matched, its column counted in characters from 1.
type lineMatch struct {
	line   uint64
	column uint64
	text   string
}

// matchLines finds the first match of pattern on each line of content.
func matchLines(content []byte, pattern *regexp.Regexp) []lineMatch {
	var matches []lineMatch
	for index, line := range bytes.Split(content, []byte("\n")) {
		location := pattern.FindIndex(line)
		if location == nil {
			continue
		}
		matches = append(matches, lineMatch{
			line:   uint64(index + 1),
			column: uint64(len([]rune(string(line[:location[0]]))) + 1),
			text:   string(line[location[0]:location[1]]),
		})
	}
	return matches
}

// linesOf splits text into its lines, without the empty one a final newline leaves.
func linesOf(text string) []string {
	text = strings.TrimRight(text, "\n")
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

// shellSafePattern is text a shell reads as one word as it stands.
var shellSafePattern = regexp.MustCompile(`^[A-Za-z0-9_./=:,+-]+$`)

// shellQuoted is text as one shell word, so a rerun line can be pasted as it is.
func shellQuoted(text string) string {
	if shellSafePattern.MatchString(text) {
		return text
	}
	return "'" + strings.ReplaceAll(text, "'", `'\''`) + "'"
}

// shellCommand is a command line a person can paste, each argument quoted as it needs.
func shellCommand(words ...string) string {
	quoted := make([]string, len(words))
	for index, word := range words {
		quoted[index] = shellQuoted(word)
	}
	return strings.Join(quoted, " ")
}

// treeUnderTest is the directory of the tree a step judges, as steward.Context.TreeUnderTest opens it: built from the
// base, the candidate's read-only copy, since the checkout holds the base's; the checkout otherwise.
func treeUnderTest(stepContext *steward.Context) (string, error) {
	tree, failure := stepContext.TreeUnderTest()
	if failure != nil {
		return "", failure
	}
	defer tree.Close()
	return tree.Name(), nil
}

// readFile reads one of the project's files by its relative path, through a handle rooted at root so a link never
// reads outside it, naming only that path when it can't.
func readFile(root string, relative string) ([]byte, error) {
	tree, failure := os.OpenRoot(root)
	if failure != nil {
		return nil, fmt.Errorf("%s couldn't be read: %v", relative, causeOf(failure))
	}
	defer tree.Close()
	content, failure := tree.ReadFile(filepath.FromSlash(relative))
	if failure != nil {
		return nil, fmt.Errorf("%s couldn't be read: %v", relative, causeOf(failure))
	}
	return content, nil
}

// causeOf keeps a file error's cause and drops its path, which is the machine's own.
func causeOf(failure error) error {
	var pathError *fs.PathError
	if errors.As(failure, &pathError) {
		return pathError.Err
	}
	return failure
}

// counted is a count with its noun, singular for one.
func counted(count int, one string, many string) string {
	if count == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", count, many)
}
