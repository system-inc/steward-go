package steward

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// The files a tree holds that a step may read as inputs, through each submodule under it, as git lists them
// (libraries/nexus/source/steward/contract/Commands.md, verify, Verdicts kept step by step, A tree laid without
// repositories).
//
// A checkout is listed by its own repositories. A runner may lay a tree, or a submodule in it, as plain files with no
// `.git` beside them, and git asked there passes over them, calls the tree clean, or lists the folder as one name. Such a
// folder is listed through the run's history instead (TreeHistory): the same git commands, pointed at the repository that
// holds its commit, with an index of that commit made in the run's scratch. Only the list comes from the history and
// every digest is read from the disk, so a tree laid whole reads as a checkout of its commit does. Nothing is written in
// any repository.

// TreeHistory is what a folder with no `.git` is listed through.
type TreeHistory struct {
	// Named says the runner named the history, in STEWARD_GIT_REPOSITORY, rather than leaving the checkout's own. Only
	// then is a root with no `.git` listed through it.
	Named bool
	// GitDirectory is the history's git directory, whose modules hold its submodules' own, empty for none.
	GitDirectory string
	// Commit is the commit the tree was laid from, empty when the run can name none.
	Commit string
	// Scratch is a directory outside the tree each index is made under and removed from, empty for none.
	Scratch string
}

// TreeFiles are the files of a tree a step may read as inputs.
type TreeFiles struct {
	// Files are every file git tracks, one deleted on disk among them, and every file it neither tracks nor ignores, in
	// the root's repository and through each submodule, relative to the root with forward slashes, sorted by code point.
	Files []string
	// Unlaid are the submodules whose folder is empty or missing, in the order git lists them.
	Unlaid []UnlaidSubmodule
}

// UnlaidSubmodule is a submodule nothing is laid of, which a step may still read from the history at its commit, so the
// commit stands in every step's key for its files.
type UnlaidSubmodule struct {
	// Path is where it sits, relative to the root with forward slashes.
	Path string
	// Commit is the commit it is pinned at.
	Commit string
}

// treeRepository is one repository of a tree: the root's own or a submodule's.
type treeRepository struct {
	// relative is its path relative to the root with forward slashes, `.` for the root itself.
	relative  string
	directory string
	variables map[string]string
	// through is what points git at the history for a folder with no `.git`, nil for a repository of its own.
	through map[string]string
}

// git runs git in the repository. One read through the history asks for no watcher its settings name, which would
// outlive the run.
func (repository treeRepository) git(bounded context.Context, arguments ...string) (string, error) {
	if repository.through == nil {
		return runVerdictProgram(bounded, repository.directory, repository.variables, "git", arguments...)
	}
	return runVerdictProgramWith(bounded, repository.directory, repository.variables, repository.through, "git",
		append([]string{"-c", "core.fsmonitor=false"}, arguments...)...)
}

// treeRepositories are the repositories of a tree, root's own first, then each submodule laid under it as its parent
// lists it, depth first, and the submodules nothing is laid of.
type treeRepositories struct {
	repositories []treeRepository
	unlaid       []UnlaidSubmodule
	// scratch holds each index made of the history, empty when none was.
	scratch string
}

// close removes the indexes made of the history.
func (found *treeRepositories) close() {
	if found.scratch != "" {
		// The scratch directory is the listing's own, made for it, so removing it removes nothing else. Ignored: one left
		// behind is read by nothing.
		_ = os.RemoveAll(found.scratch)
	}
}

// openTreeRepositories finds the repositories of the tree at root, or says why the files of one can't be listed. A root
// with no `.git` is listed through a history the runner named, and otherwise as part of the repository around it, unless
// that repository holds it as a submodule, whose files it can't list. The caller closes what it answers.
func openTreeRepositories(bounded context.Context, root string, variables map[string]string, history TreeHistory) (*treeRepositories, error) {
	found := &treeRepositories{}
	var visit func(relative string, commit string) error
	visit = func(relative string, commit string) error {
		repository := treeRepository{relative: relative, directory: filepath.Join(root, filepath.FromSlash(relative)), variables: variables}
		if _, failure := os.Stat(filepath.Join(repository.directory, ".git")); failure != nil && (relative != "." || history.Named) {
			through, failure := found.throughHistory(bounded, root, repository, commit, history)
			if failure != nil {
				return failure
			}
			repository.through = through
		}
		found.repositories = append(found.repositories, repository)
		staged, failure := repository.git(bounded, "ls-files", "-z", "--stage")
		if failure != nil {
			return failure
		}
		for record := range strings.SplitSeq(staged, "\x00") {
			// A record is `<mode> <object> <stage>\t<path>`, and a gitlink's mode is 160000.
			meta, file, isRecord := strings.Cut(record, "\t")
			fields := strings.Fields(meta)
			if !isRecord || len(fields) != 3 || fields[0] != "160000" {
				continue
			}
			// The repository around a folder lists the folder itself so when it is one of its submodules.
			if file == "./" {
				return errors.New("the root is a submodule and holds no .git, so the files it holds can't be listed")
			}
			submodule := path.Join(relative, file)
			entries, failure := os.ReadDir(filepath.Join(root, filepath.FromSlash(submodule)))
			if errors.Is(failure, fs.ErrNotExist) || (failure == nil && len(entries) == 0) {
				found.unlaid = append(found.unlaid, UnlaidSubmodule{Path: submodule, Commit: fields[1]})
				continue
			}
			if failure := visit(submodule, fields[1]); failure != nil {
				return failure
			}
		}
		return nil
	}
	if failure := visit(".", history.Commit); failure != nil {
		found.close()
		return nil, failure
	}
	return found, nil
}

// throughHistory is what points git at the history for the folder of repository, laid with no `.git`, its index made at
// commit in the scratch, or why the folder can't be listed so.
func (found *treeRepositories) throughHistory(bounded context.Context, root string, repository treeRepository, commit string, history TreeHistory) (map[string]string, error) {
	place := repository.relative
	if place == "." {
		place = "the root"
	}
	switch {
	case history.GitDirectory == "" || commit == "":
		return nil, fmt.Errorf("%s holds files and no .git, and no history was given to list them by", place)
	case history.Scratch == "" || liesWithin(history.Scratch, root):
		return nil, fmt.Errorf("%s holds files and no .git, and the run has no scratch outside the tree to list them in", place)
	}
	gitDirectory, failure := gitDirectoryHolding(history.GitDirectory, commit)
	if failure != nil {
		return nil, fmt.Errorf("%s holds files and no .git, and the history can't be read for its commit %s: %w", place, commit, failure)
	}
	if gitDirectory == "" {
		return nil, fmt.Errorf("%s holds files and no .git, and the history doesn't hold its commit %s", place, commit)
	}
	if found.scratch == "" {
		if found.scratch, failure = os.MkdirTemp(history.Scratch, "steward-tree-"); failure != nil {
			return nil, fmt.Errorf("%s holds files and no .git, and no scratch can be made to list them in: %w", place, unwrapPath(failure))
		}
	}
	repository.through = map[string]string{
		"GIT_DIR": gitDirectory, "GIT_WORK_TREE": repository.directory,
		"GIT_INDEX_FILE": filepath.Join(found.scratch, fmt.Sprintf("index-%d", len(found.repositories))),
	}
	if _, failure := repository.git(bounded, "read-tree", commit); failure != nil {
		return nil, fmt.Errorf("%s holds files and no .git, and its commit can't be listed: %w", place, failure)
	}
	return repository.through, nil
}

// gitDirectoryHolding is the git directory that holds commit, of a history's own and then each of its submodules'
// repositories, as a copy of the change looks for a submodule's (treeCopier.storeOf), or empty when none does.
func gitDirectoryHolding(gitDirectory string, commit string) (string, error) {
	for _, candidate := range append([]string{gitDirectory}, submoduleGitDirectories(gitDirectory)...) {
		held, failure := newObjectStore(candidate).holds(commit)
		if failure != nil {
			return "", failure
		}
		if held {
			return filepath.Abs(candidate)
		}
	}
	return "", nil
}

// listTreeFiles are the files of the tree at root a step may read as inputs (TreeFiles). A file git ignores is none,
// since a step whose verdict such a file decides is a bug in that step. A root in no repository, and files no history can
// list, can't be listed.
func listTreeFiles(bounded context.Context, root string, variables map[string]string, history TreeHistory) (TreeFiles, error) {
	found, failure := openTreeRepositories(bounded, root, variables, history)
	if failure != nil {
		return TreeFiles{}, failure
	}
	defer found.close()
	// git lists a submodule's own path among its parent's files, and it is no file: one laid is listed by its own files,
	// and one unlaid stands in the key by its pin.
	submodules := map[string]bool{}
	for _, repository := range found.repositories {
		submodules[repository.relative] = true
	}
	for _, submodule := range found.unlaid {
		submodules[submodule.Path] = true
	}
	files := []string{}
	for _, repository := range found.repositories {
		listed, failure := repository.git(bounded, "ls-files", "-z", "--cached", "--others", "--exclude-standard")
		if failure != nil {
			return TreeFiles{}, failure
		}
		for file := range strings.SplitSeq(listed, "\x00") {
			if joined := path.Join(repository.relative, file); file != "" && !submodules[joined] {
				files = append(files, joined)
			}
		}
	}
	slices.Sort(files)
	return TreeFiles{Files: slices.Compact(files), Unlaid: found.unlaid}, nil
}

/*
 * treeAgainstHead is what the tree at root holds beside each repository's HEAD commit, root's repository and every
 * submodule laid under it (openTreeRepositories): Uncommitted when `git status --porcelain=v1` names an entry in either
 * column of one, a change staged or not, a file neither tracked nor ignored, or a submodule whose checked-out commit
 * isn't the one its parent records; Committed when none does; Unknown when a repository's status can't be read or prints
 * what isn't an entry. A submodule's own changes are its own status's, not its parent's, so its parent's status ignores
 * them (`--ignore-submodules=dirty`) and still names a submodule off its recorded commit. A folder listed through the
 * history has no `HEAD`, and is held to the commit it was laid from: a file modified, lost or added there is a change.
 */
func treeAgainstHead(bounded context.Context, root string, variables map[string]string, history TreeHistory) StepVerdictTree {
	found, failure := openTreeRepositories(bounded, root, variables, history)
	if failure != nil {
		return StepVerdictTreeUnknown
	}
	defer found.close()
	for _, repository := range found.repositories {
		if repository.through != nil {
			changed, failure := repository.git(bounded, "ls-files", "-z", "--modified", "--deleted", "--others", "--exclude-standard")
			if failure != nil {
				return StepVerdictTreeUnknown
			}
			if changed != "" {
				return StepVerdictTreeUncommitted
			}
			continue
		}
		status, failure := repository.git(bounded, "status", "--porcelain=v1", "--untracked-files=normal", "--ignore-submodules=dirty")
		if failure != nil {
			return StepVerdictTreeUnknown
		}
		for line := range strings.SplitSeq(status, "\n") {
			if line == "" {
				continue
			}
			// An entry is `XY path`: X the index against HEAD, Y the working tree against the index, `??` a file
			// neither tracked nor ignored.
			if len(line) < 4 || line[2] != ' ' {
				return StepVerdictTreeUnknown
			}
			if line[0] != ' ' || line[1] != ' ' {
				return StepVerdictTreeUncommitted
			}
		}
	}
	return StepVerdictTreeCommitted
}
