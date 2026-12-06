package tree

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Git runs git in directory with arguments and answers what it wrote on standard output, or an error when git couldn't
// be run or exited with another code than 0. A caller wires it to its own way of running git; a test hands a fake
// that answers recorded output, so no test starts git.
type Git func(directory string, arguments ...string) (string, error)

// Stamp stamps tree, a checked-out worktree, by its `HEAD`, asking git through git: the index refreshed, the tracked
// files that differ from `HEAD`, and the listing of `HEAD`, which StampListing then applies. It answers the tracked
// files it left unstamped because they differ, so the caller can say why they read as changed.
//
// The index is refreshed first, so a file that matches `HEAD` but was only touched reads as clean, and is stamped.
func Stamp(tree string, git Git) ([]string, error) {
	// Ignored: --refresh exits 1 when an entry needs updating, which the diff below reads in its own words.
	_, _ = git(tree, "update-index", "-q", "--refresh")
	differing, diffError := git(tree, "diff-index", "--name-only", "-z", "--no-renames", "HEAD", "--")
	if diffError != nil {
		return nil, fmt.Errorf("reading which tracked files differ from the tree's HEAD: %w", diffError)
	}
	listing, listError := git(tree, "ls-tree", "-r", "-t", "-z", "--full-tree", "HEAD")
	if listError != nil {
		return nil, fmt.Errorf("listing the tree to stamp: %w", listError)
	}
	unstamped := ParsePaths(differing)
	if stampError := StampListing(tree, listing, unstamped); stampError != nil {
		return nil, stampError
	}
	return unstamped, nil
}

// stampedPath is one path StampListing gives a time: what kind of path it is, the blob's id when it is a file, and
// its path from the tree's root with forward slashes.
type stampedPath struct {
	kind   stampedKind
	object string
	path   string
}

// stampedKind is the kind of path StampListing stamps, each timed its own way.
type stampedKind string

// The kinds of path StampListing stamps: a tracked file, a directory or the root, and the tree's .git.
const (
	stampedFile      stampedKind = "File"
	stampedDirectory stampedKind = "Directory"
	stampedGitEntry  stampedKind = "GitEntry"
)

// StampListing stamps tree, a tree on disk whose `git ls-tree -r -t -z --full-tree` output is listing: every tracked
// file by its blob's id (ObjectTime), and every directory and the root by the names and kinds in it (DirectoryTimes),
// the directories last and deepest first, since stamping a file leaves its directory's time alone but nothing else may
// touch a directory once it is stamped. A symbolic link and a submodule's gitlink are left as they are: the link's own
// time is the link's, and a submodule is a tree of its own, stamped by its own call.
//
// A blob's time is a claim that the bytes on disk are that blob, so each path in differing, a tracked file whose bytes
// on disk aren't its blob's, is left the time it was written: stamped, a file of the same size would read to Go as
// unchanged, and a test could replay a result saved over other bytes.
//
// A path already at its stamp is left as it is, so a tree stamped before and changed since is restamped only where it
// changed: stamped again, a file keeps its time but its change time moves, and git's index then reads it as a file to
// hash again, and a checkout as one to write again.
func StampListing(tree string, listing string, differing []string) error {
	entries, parseError := ParseListing(listing)
	if parseError != nil {
		return parseError
	}
	directoryStamps, directoriesError := DirectoryTimes(listing)
	if directoriesError != nil {
		return directoriesError
	}
	leftAlone := map[string]bool{}
	for _, differs := range differing {
		leftAlone[differs] = true
	}
	files, directories := []stampedPath{}, []stampedPath{}
	for _, entry := range entries {
		switch {
		case entry.Type == "blob" && entry.Mode != modeLink && !leftAlone[entry.Path]:
			files = append(files, stampedPath{kind: stampedFile, object: entry.Object, path: entry.Path})
		case entry.Type == "tree":
			directories = append(directories, stampedPath{kind: stampedDirectory, path: entry.Path})
		}
	}
	// Deepest first, so a directory is stamped after every directory inside it.
	slices.SortStableFunc(directories, func(first stampedPath, second stampedPath) int {
		return strings.Count(second.path, "/") - strings.Count(first.path, "/")
	})
	// The tree's own .git, a worktree's file naming its git directory or a repository's directory, is written whenever
	// the tree is, and git never tracks it, so it is stamped at GitEntryTime, before the root: a test that lists
	// the root reads its stat, and one that finds the repository opens it. A .git written anew for each run would rerun
	// every test that reads the root, on an identical tree.
	for _, stamped := range slices.Concat(
		files,
		directories,
		[]stampedPath{{kind: stampedGitEntry, path: ".git"}, {kind: stampedDirectory, path: "."}},
	) {
		when := GitEntryTime()
		switch stamped.kind {
		case stampedDirectory:
			when = directoryStamps[stamped.path]
		case stampedFile:
			stamp, timeError := ObjectTime(stamped.object)
			if timeError != nil {
				return fmt.Errorf("stamping %s: %w", stamped.path, timeError)
			}
			when = stamp
		}
		place := filepath.Join(tree, filepath.FromSlash(stamped.path))
		if changeError := changeTime(place, when); changeError != nil {
			if stamped.kind != stampedFile && errors.Is(changeError, os.ErrNotExist) {
				// A directory git tracks only through files that aren't checked out has nothing on disk to stamp, and
				// a tree written without a .git of its own has none.
				continue
			}
			return fmt.Errorf("stamping %s: %w", stamped.path, changeError)
		}
	}
	return nil
}

// StampRoot gives tree's root, a tree Stamp stamped, its stamp again, asking git through git for the names `HEAD`
// tracks directly in it. StampRootListing says when.
func StampRoot(tree string, git Git) error {
	listing, listError := git(tree, "ls-tree", "-z", "--full-tree", "HEAD")
	if listError != nil {
		return fmt.Errorf("listing the tree's root: %w", listError)
	}
	return StampRootListing(tree, listing)
}

// StampRootListing gives tree's root its stamp again, the time drawn from the names and kinds directly in it, from
// listing, its `git ls-tree -z --full-tree` output (a recursive listing reads the same for the root). A step that made
// an entry in the root and removed it leaves the root's names as the stamp drew them, and its time the removal's;
// this puts the stamp back. A root already at its stamp is left as it is, as StampListing leaves one.
func StampRootListing(tree string, listing string) error {
	stamps, directoriesError := DirectoryTimes(listing)
	if directoriesError != nil {
		return directoriesError
	}
	return changeTime(tree, stamps["."])
}

// changeTime gives place the access and modification time when, unless its modification time is already when, which
// leaves its change time alone too.
func changeTime(place string, when time.Time) error {
	if information, statError := os.Lstat(place); statError == nil && information.ModTime().Equal(when) {
		return nil
	}
	return os.Chtimes(place, when, when)
}
