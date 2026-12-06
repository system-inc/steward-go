package steward

import (
	"bufio"
	"bytes"
	"os"
	"path/filepath"
	"strings"
)

// headReadsMost is how many symbolic references readHead follows before it gives up, so a loop of them can't
// hold it.
const headReadsMost = 8

// readHead reads the commit the checkout at root has checked out, from git's own files, so the steward needs
// no git on the machine to name it. The project's root is the checkout's root: a .git above it isn't looked
// for, since a directory the steward wasn't handed is no checkout of the project's. It answers nil for anything
// it can't read whole, never a guess: no .git, a HEAD naming a branch with no commit yet, or a commit that
// isn't 40 lowercase hex digits, as a SHA-256 repository's are.
func readHead(root string) *string {
	gitDirectory, ok := gitDirectoryOf(root)
	if !ok {
		return nil
	}
	commonDirectory := commonDirectoryOf(gitDirectory)
	text, failure := os.ReadFile(filepath.Join(gitDirectory, "HEAD"))
	if failure != nil {
		return nil
	}
	value := strings.TrimSpace(string(text))
	for range headReadsMost {
		reference, symbolic := strings.CutPrefix(value, "ref: ")
		if !symbolic {
			if isLowercaseHex(value, 40) {
				return new(value)
			}
			return nil
		}
		if !strings.HasPrefix(reference, "refs/") || !isRelativePath(reference) {
			return nil
		}
		resolved, found := readReference(gitDirectory, commonDirectory, reference)
		if !found {
			return nil
		}
		value = resolved
	}
	return nil
}

// gitDirectoryOf is the git directory of the checkout at root: its .git directory, or the directory a .git
// file names, as a linked worktree or a submodule has.
func gitDirectoryOf(root string) (string, bool) {
	dotGit := filepath.Join(root, ".git")
	information, failure := os.Stat(dotGit)
	if failure != nil {
		return "", false
	}
	if information.IsDir() {
		return dotGit, true
	}
	text, failure := os.ReadFile(dotGit)
	if failure != nil {
		return "", false
	}
	named, found := strings.CutPrefix(strings.TrimSpace(string(text)), "gitdir: ")
	if !found || named == "" {
		return "", false
	}
	if !filepath.IsAbs(named) {
		named = filepath.Join(root, named)
	}
	return named, true
}

// commonDirectoryOf is the directory holding the repository's shared references and objects: the git
// directory itself, or for a linked worktree, which keeps its own HEAD and shares the rest, the one its
// commondir names.
func commonDirectoryOf(gitDirectory string) string {
	text, failure := os.ReadFile(filepath.Join(gitDirectory, "commondir"))
	if failure != nil {
		return gitDirectory
	}
	commonDirectory := strings.TrimSpace(string(text))
	if !filepath.IsAbs(commonDirectory) {
		commonDirectory = filepath.Join(gitDirectory, commonDirectory)
	}
	return commonDirectory
}

// readReference reads one reference as git keeps it: a loose file, in the worktree's own git directory or the
// shared one, and otherwise a line of the shared packed-refs.
func readReference(gitDirectory string, commonDirectory string, reference string) (string, bool) {
	for _, directory := range []string{gitDirectory, commonDirectory} {
		if text, failure := os.ReadFile(filepath.Join(directory, filepath.FromSlash(reference))); failure == nil {
			return strings.TrimSpace(string(text)), true
		}
	}
	packed, failure := os.ReadFile(filepath.Join(commonDirectory, "packed-refs"))
	if failure != nil {
		return "", false
	}
	lines := bufio.NewScanner(bytes.NewReader(packed))
	for lines.Scan() {
		commit, name, found := strings.Cut(lines.Text(), " ")
		if found && name == reference {
			return commit, true
		}
	}
	return "", false
}
