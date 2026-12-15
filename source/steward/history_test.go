package steward

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/system-inc/steward-go/source/report"
)

// committedFile is one path a test's commit records: its mode's digits and its content, or for a gitlink the commit it
// pins.
type committedFile struct {
	mode    string
	content string
}

// regular, executable and symlink are the committed files of each kind a tests' tree holds most.
func regular(content string) committedFile    { return committedFile{mode: "100644", content: content} }
func executable(content string) committedFile { return committedFile{mode: "100755", content: content} }
func symlink(target string) committedFile     { return committedFile{mode: "120000", content: target} }

// objectWriter writes a test's objects in a git directory's store: each loose as it is written, or, when packed, held
// until finish writes them all in one pack.
type objectWriter struct {
	t            *testing.T
	gitDirectory string
	packed       bool
	entries      []packEntry
}

func (writer *objectWriter) write(kind objectKind, content []byte) string {
	writer.t.Helper()
	if !writer.packed {
		return writeLoose(writer.t, writer.gitDirectory, kind, content)
	}
	name := objectName(kind, content)
	if !slices.ContainsFunc(writer.entries, func(entry packEntry) bool { return entry.name == name }) {
		writer.entries = append(writer.entries, packEntry{kind: kind, content: content, name: name})
	}
	return name
}

// finish writes a packed writer's pack, once every object of the test is written.
func (writer *objectWriter) finish() {
	writer.t.Helper()
	if writer.packed && len(writer.entries) > 0 {
		writePack(writer.t, writer.gitDirectory, writer.entries, false)
	}
}

// commit writes a commit whose tree records files, by their slash-separated paths, and every tree on the way to them,
// and answers its name.
func (writer *objectWriter) commit(message string, files map[string]committedFile) string {
	writer.t.Helper()
	return writer.write(objectCommit, commitOn(writer.tree(files, ""), message))
}

// tree writes the tree of the files under prefix, which ends in a slash or is empty for the root, and answers its name.
func (writer *objectWriter) tree(files map[string]committedFile, prefix string) string {
	writer.t.Helper()
	entries := []gitTreeEntry{}
	directories := []string{}
	for path, file := range files {
		rest, under := strings.CutPrefix(path, prefix)
		if !under {
			continue
		}
		if directory, _, nested := strings.Cut(rest, "/"); nested {
			if !slices.Contains(directories, directory) {
				directories = append(directories, directory)
			}
			continue
		}
		object := file.content
		if file.mode != gitlinkMode {
			object = writer.write(objectBlob, []byte(file.content))
		}
		entries = append(entries, gitTreeEntry{mode: file.mode, name: rest, object: object})
	}
	for _, directory := range directories {
		entries = append(entries, gitTreeEntry{mode: treeMode, name: directory, object: writer.tree(files, prefix+directory+"/")})
	}
	return writer.write(objectTree, treeText(entries...))
}

// openedHistory opens the history of gitDirectory, failing the test when it doesn't open.
func openedHistory(t *testing.T, gitDirectory string) *History {
	t.Helper()
	opened, failure := OpenHistory(gitDirectory)
	if failure != nil {
		t.Fatalf("the history doesn't open: %v", failure)
	}
	return opened
}

// pinnedCommit is the commit of another repository the tests' gitlinks pin.
var pinnedCommit = strings.Repeat("c4", 20)

// exampleFiles are a tree holding a file of each mode, an empty file, a file under the mode an old tree may hold, a
// gitlink, and directories two deep.
var exampleFiles = map[string]committedFile{
	"README.md":            regular("hello\n"),
	"empty":                regular(""),
	"legacy.txt":           {mode: "100664", content: "written by an old git\n"},
	"link":                 symlink("README.md"),
	"tools/run.sh":         executable("#!/bin/sh\necho run\n"),
	"tools/deep/notes.txt": regular("notes\n"),
	"vendor/library":       {mode: gitlinkMode, content: pinnedCommit},
}

// TestHistoryReadsAFileAtACommit reads each kind of path a commit records, from loose objects and from a pack: a
// file's bytes and mode, an executable's, a symlink's target, an empty file, an old tree's 100664 as a regular file,
// and tells apart from an empty file a path that names nothing, a directory, and a gitlink.
func TestHistoryReadsAFileAtACommit(t *testing.T) {
	t.Parallel()
	for _, packed := range []bool{false, true} {
		t.Run(fmt.Sprintf("Packed%t", packed), func(t *testing.T) {
			t.Parallel()
			writer := &objectWriter{t: t, gitDirectory: t.TempDir(), packed: packed}
			commit := writer.commit("area: example files", exampleFiles)
			writer.finish()
			opened := openedHistory(t, writer.gitDirectory)
			for _, given := range []struct {
				path    string
				mode    Mode
				content *string
			}{
				{path: "README.md", mode: ModeRegular, content: new("hello\n")},
				{path: "empty", mode: ModeRegular, content: new("")},
				{path: "legacy.txt", mode: ModeRegular, content: new("written by an old git\n")},
				{path: "link", mode: ModeSymlink, content: new("README.md")},
				{path: "tools/run.sh", mode: ModeExecutable, content: new("#!/bin/sh\necho run\n")},
				{path: "tools/deep/notes.txt", mode: ModeRegular, content: new("notes\n")},
				{path: "tools", mode: ModeDirectory},
				{path: "tools/deep", mode: ModeDirectory},
				{path: "vendor/library", mode: ModeGitlink},
			} {
				file, found, failure := opened.File(commit, given.path)
				if failure != nil || !found {
					t.Errorf("%s: found %t, %v, want it found", given.path, found, failure)
					continue
				}
				if file.Mode != given.mode {
					t.Errorf("%s: read as %s, want %s", given.path, file.Mode, given.mode)
				}
				switch {
				case given.content == nil && file.Content != nil:
					t.Errorf("%s: read the content %q, want none", given.path, file.Content)
				case given.content != nil && (file.Content == nil || string(file.Content) != *given.content):
					t.Errorf("%s: read the content %q, want %q", given.path, file.Content, *given.content)
				}
			}
			if file, _, _ := opened.File(commit, "vendor/library"); file.Object != pinnedCommit {
				t.Errorf("the gitlink names %s, want the commit it pins, %s", file.Object, pinnedCommit)
			}
			for _, absent := range []string{"missing.txt", "README.md/inside", "tools/deep/missing", "vendor/library/inside"} {
				if file, found, failure := opened.File(commit, absent); found || failure != nil {
					t.Errorf("%s: found %t as %+v, %v, want nothing recorded there", absent, found, file, failure)
				}
			}
		})
	}
}

// expectEntries holds a listing to want, each entry as its mode and path.
func expectEntries(t *testing.T, entries []TreeEntry, want ...string) {
	t.Helper()
	listed := []string{}
	for _, entry := range entries {
		listed = append(listed, string(entry.Mode)+" "+entry.Path)
	}
	if !slices.Equal(listed, want) {
		t.Errorf("listed\n  %s\nwant\n  %s", strings.Join(listed, "\n  "), strings.Join(want, "\n  "))
	}
}

// TestHistoryListsATree lists a commit's whole tree in git's own order, each directory before what it holds and a
// directory sorted as though its name ended in a slash, then the tree under a directory with paths from the root, and
// finds no directory at a path that names a file or nothing.
func TestHistoryListsATree(t *testing.T) {
	t.Parallel()
	for _, packed := range []bool{false, true} {
		t.Run(fmt.Sprintf("Packed%t", packed), func(t *testing.T) {
			t.Parallel()
			files := withFiles(exampleFiles, map[string]committedFile{"tools.txt": regular("beside tools\n"), "tools-old/a": regular("a\n")})
			writer := &objectWriter{t: t, gitDirectory: t.TempDir(), packed: packed}
			commit := writer.commit("area: example files", files)
			writer.finish()
			opened := openedHistory(t, writer.gitDirectory)
			entries, found, failure := opened.Tree(commit, "")
			if failure != nil || !found {
				t.Fatalf("the root: found %t, %v", found, failure)
			}
			// git ls-tree -r -t's order: tools-old before tools.txt before tools/, since '-' and '.' sort before '/'.
			expectEntries(t, entries,
				"Regular README.md", "Regular empty", "Regular legacy.txt", "Symlink link",
				"Directory tools-old", "Regular tools-old/a", "Regular tools.txt",
				"Directory tools", "Directory tools/deep", "Regular tools/deep/notes.txt", "Executable tools/run.sh",
				"Directory vendor", "Gitlink vendor/library")
			readme := entries[0]
			if content, failure := opened.Blob(readme.Object); failure != nil || string(content) != "hello\n" {
				t.Errorf("the README's blob read %q, %v", content, failure)
			}
			entries, found, failure = opened.Tree(commit, "tools")
			if failure != nil || !found {
				t.Fatalf("tools: found %t, %v", found, failure)
			}
			expectEntries(t, entries, "Directory tools/deep", "Regular tools/deep/notes.txt", "Executable tools/run.sh")
			for _, notADirectory := range []string{"README.md", "missing", "vendor/library", "tools/run.sh/inside"} {
				if entries, found, failure := opened.Tree(commit, notADirectory); found || failure != nil {
					t.Errorf("%s: found %t listing %d entries, %v, want no directory there", notADirectory, found, len(entries), failure)
				}
			}
		})
	}
}

// withFiles is first with second's paths written over it.
func withFiles(first map[string]committedFile, second map[string]committedFile) map[string]committedFile {
	joined := map[string]committedFile{}
	for path, file := range first {
		joined[path] = file
	}
	for path, file := range second {
		joined[path] = file
	}
	return joined
}

// describedChanges are changes in a word and a path or two each, as a test's expectations spell them.
func describedChanges(changes []Change) []string {
	described := []string{}
	for _, change := range changes {
		if change.Kind == ChangeRenamed {
			described = append(described, fmt.Sprintf("Renamed %s -> %s", change.Before.Path, change.Path))
			continue
		}
		described = append(described, fmt.Sprintf("%s %s", change.Kind, change.Path))
	}
	return described
}

// TestHistoryChanges holds Changes to what git diff -M100% says of each pair of trees, written out by hand since the
// tests run with no git: each kind of change, a pure rename, a rename that changes a byte, identical files moved
// together, a change of mode alone, and a file that becomes a directory and back. Each pair is read from loose
// objects and from a pack.
func TestHistoryChanges(t *testing.T) {
	t.Parallel()
	base := map[string]committedFile{
		"README.md":    regular("hello\n"),
		"source/a.go":  regular("package a\n"),
		"source/b.go":  regular("package b\n"),
		"tools/run.sh": executable("#!/bin/sh\n"),
	}
	without := func(files map[string]committedFile, paths ...string) map[string]committedFile {
		kept := withFiles(files, nil)
		for _, path := range paths {
			delete(kept, path)
		}
		return kept
	}
	for _, given := range []struct {
		name     string
		from, to map[string]committedFile
		want     []string
	}{
		{name: "Nothing", from: base, to: base, want: []string{}},
		{name: "EachKind",
			from: base,
			to: withFiles(without(base, "source/b.go", "README.md"), map[string]committedFile{
				"source/a.go": regular("package a\n\nfunc A() {}\n"),
				"source/c.go": regular("package c\n"),
				"notes.md":    regular("hello\n"),
			}),
			want: []string{"Renamed README.md -> notes.md", "Modified source/a.go", "Deleted source/b.go", "Added source/c.go"}},
		{name: "PureRename", from: base, to: withFiles(without(base, "source/a.go"), map[string]committedFile{"library/a.go": regular("package a\n")}),
			want: []string{"Renamed source/a.go -> library/a.go"}},
		{name: "RenameChangingOneByte", from: base, to: withFiles(without(base, "source/a.go"), map[string]committedFile{"library/a.go": regular("package A\n")}),
			want: []string{"Added library/a.go", "Deleted source/a.go"}},
		{name: "RenameBecomingExecutable", from: base, to: withFiles(without(base, "source/a.go"), map[string]committedFile{"tools/a.go": executable("package a\n")}),
			want: []string{"Renamed source/a.go -> tools/a.go"}},
		{name: "IdenticalFilesMoved",
			from: withFiles(base, map[string]committedFile{"one/same.txt": regular("same\n"), "two/same.txt": regular("same\n")}),
			to:   withFiles(base, map[string]committedFile{"three/same.txt": regular("same\n"), "four/same.txt": regular("same\n"), "five/same.txt": regular("same\n")}),
			// Deleted one/, two/; added five/, four/, three/, each in sorted order: one pairs with five, two with
			// four, and three is left over.
			want: []string{"Renamed one/same.txt -> five/same.txt", "Renamed two/same.txt -> four/same.txt", "Added three/same.txt"}},
		{name: "ModeAlone", from: base, to: withFiles(base, map[string]committedFile{"tools/run.sh": regular("#!/bin/sh\n")}),
			want: []string{"Modified tools/run.sh"}},
		{name: "FileBecomesSymlink", from: base, to: withFiles(base, map[string]committedFile{"README.md": symlink("hello\n")}),
			want: []string{"Modified README.md"}},
		{name: "SymlinkPairsWithNoFile", from: base, to: withFiles(without(base, "README.md"), map[string]committedFile{"readme": symlink("hello\n")}),
			want: []string{"Deleted README.md", "Added readme"}},
		{name: "GitlinkMoves",
			from: withFiles(base, map[string]committedFile{"vendor/library": {mode: gitlinkMode, content: pinnedCommit}}),
			to:   withFiles(base, map[string]committedFile{"vendor/library": {mode: gitlinkMode, content: exampleBaseA}}),
			want: []string{"Modified vendor/library"}},
		{name: "FileBecomesDirectory",
			from: withFiles(base, map[string]committedFile{"library": regular("a file\n")}),
			to:   withFiles(base, map[string]committedFile{"library/a.go": regular("package library\n"), "library/b/c.go": regular("package c\n")}),
			want: []string{"Deleted library", "Added library/a.go", "Added library/b/c.go"}},
		{name: "DirectoryBecomesFile",
			from: withFiles(base, map[string]committedFile{"library/a.go": regular("package library\n"), "library/b/c.go": regular("package c\n")}),
			to:   withFiles(base, map[string]committedFile{"library": regular("a file\n")}),
			want: []string{"Added library", "Deleted library/a.go", "Deleted library/b/c.go"}},
		{name: "DirectoryDeleted", from: base, to: without(base, "source/a.go", "source/b.go"),
			want: []string{"Deleted source/a.go", "Deleted source/b.go"}},
	} {
		for _, packed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%sPacked%t", given.name, packed), func(t *testing.T) {
				t.Parallel()
				writer := &objectWriter{t: t, gitDirectory: t.TempDir(), packed: packed}
				from := writer.commit("area: before", given.from)
				to := writer.commit("area: after", given.to)
				writer.finish()
				changes, failure := openedHistory(t, writer.gitDirectory).Changes(from, to)
				if failure != nil {
					t.Fatal(failure)
				}
				if described := describedChanges(changes); !slices.Equal(described, given.want) {
					t.Errorf("changed\n  %s\nwant\n  %s", strings.Join(described, "\n  "), strings.Join(given.want, "\n  "))
				}
			})
		}
	}
}

// TestHistoryChangesSaysBothSides holds each Change's entries to the paths, modes and objects on either side.
func TestHistoryChangesSaysBothSides(t *testing.T) {
	t.Parallel()
	writer := &objectWriter{t: t, gitDirectory: t.TempDir()}
	from := writer.commit("area: before", map[string]committedFile{"run.sh": regular("#!/bin/sh\n"), "gone.txt": regular("gone\n")})
	to := writer.commit("area: after", map[string]committedFile{"bin/run": executable("#!/bin/sh\n"), "new.txt": regular("new\n")})
	changes, failure := openedHistory(t, writer.gitDirectory).Changes(from, to)
	if failure != nil {
		t.Fatal(failure)
	}
	script := objectName(objectBlob, []byte("#!/bin/sh\n"))
	want := []Change{
		{Kind: ChangeRenamed, Path: "bin/run", Before: &TreeEntry{Path: "run.sh", Mode: ModeRegular, Object: script},
			After: &TreeEntry{Path: "bin/run", Mode: ModeExecutable, Object: script}},
		{Kind: ChangeDeleted, Path: "gone.txt", Before: &TreeEntry{Path: "gone.txt", Mode: ModeRegular, Object: objectName(objectBlob, []byte("gone\n"))}},
		{Kind: ChangeAdded, Path: "new.txt", After: &TreeEntry{Path: "new.txt", Mode: ModeRegular, Object: objectName(objectBlob, []byte("new\n"))}},
	}
	if !slices.EqualFunc(changes, want, func(first Change, second Change) bool {
		sameEntry := func(first *TreeEntry, second *TreeEntry) bool {
			return (first == nil) == (second == nil) && (first == nil || *first == *second)
		}
		return first.Kind == second.Kind && first.Path == second.Path && sameEntry(first.Before, second.Before) && sameEntry(first.After, second.After)
	}) {
		t.Errorf("changed %s, want %s", describedEntries(changes), describedEntries(want))
	}
}

func describedEntries(changes []Change) string {
	described := []string{}
	for _, change := range changes {
		described = append(described, fmt.Sprintf("{%s %s before %+v after %+v}", change.Kind, change.Path, change.Before, change.After))
	}
	return strings.Join(described, " ")
}

// TestHistoryChangesSkipsEqualSubtrees reads only the commits and the trees on the way to a changed file, not the
// directories beside them whose trees are the same object on both sides. Those trees aren't in the store at all, so
// reading one would fail the read, and the count of reads holds the walk to the eight it needs.
func TestHistoryChangesSkipsEqualSubtrees(t *testing.T) {
	t.Parallel()
	gitDirectory := t.TempDir()
	siblings := []gitTreeEntry{}
	for index := range 10 {
		siblings = append(siblings, gitTreeEntry{mode: treeMode, name: fmt.Sprintf("sibling%d", index), object: strings.Repeat(fmt.Sprintf("%02x", 0x50+index), 20)})
	}
	commitWith := func(content string) string {
		file := gitTreeEntry{mode: "100644", name: "c.txt", object: writeLoose(t, gitDirectory, objectBlob, []byte(content))}
		deep := gitTreeEntry{mode: treeMode, name: "b", object: writeLoose(t, gitDirectory, objectTree, treeText(append(slices.Clone(siblings), file)...))}
		near := gitTreeEntry{mode: treeMode, name: "a", object: writeLoose(t, gitDirectory, objectTree, treeText(append(slices.Clone(siblings), deep)...))}
		root := writeLoose(t, gitDirectory, objectTree, treeText(append(slices.Clone(siblings), near)...))
		return writeLoose(t, gitDirectory, objectCommit, commitOn(root, "area: "+content))
	}
	from, to := commitWith("before\n"), commitWith("after\n")
	reads := &atomic.Int64{}
	counted := openedHistory(t, gitDirectory)
	counted.store.reads = reads
	changes, failure := counted.Changes(from, to)
	if failure != nil {
		t.Fatal(failure)
	}
	if described := describedChanges(changes); !slices.Equal(described, []string{"Modified a/b/c.txt"}) {
		t.Errorf("changed %q, want a/b/c.txt modified", described)
	}
	if reads.Load() != 8 {
		t.Errorf("read %d objects, want 8: two commits, then two trees at each of the root, a and a/b", reads.Load())
	}
}

// TestHistoryRefusesWhatDoesntRead answers an error, never an answer, for a history it can't read whole: a commit
// missing, a name that isn't a commit's, a tree missing on the way to a path or under a listing or a change, and a
// mode no entry has; and for a question that names no path.
func TestHistoryRefusesWhatDoesntRead(t *testing.T) {
	t.Parallel()
	gitDirectory := t.TempDir()
	missingTree := strings.Repeat("d5", 20)
	readme := writeLoose(t, gitDirectory, objectBlob, []byte("hello\n"))
	broken := writeLoose(t, gitDirectory, objectCommit, commitOn(writeLoose(t, gitDirectory, objectTree, treeText(
		gitTreeEntry{mode: "100644", name: "README.md", object: readme},
		gitTreeEntry{mode: treeMode, name: "source", object: missingTree},
	)), "area: a tree missing a directory"))
	// 20000 is a character device's mode, which no tree records.
	oddMode := writeLoose(t, gitDirectory, objectCommit, commitOn(writeLoose(t, gitDirectory, objectTree, treeText(
		gitTreeEntry{mode: "100644", name: "README.md", object: readme},
		gitTreeEntry{mode: "20000", name: "device", object: readme},
	)), "area: a tree with a device"))
	whole := writeLoose(t, gitDirectory, objectCommit, commitOn(writeLoose(t, gitDirectory, objectTree, treeText(
		gitTreeEntry{mode: "100644", name: "README.md", object: readme},
	)), "area: a whole tree"))
	opened := openedHistory(t, gitDirectory)
	for _, given := range []struct {
		name   string
		ask    func() error
		saying string
	}{
		{name: "FileOfAMissingCommit", saying: "no loose object and no pack holds it", ask: func() error {
			_, _, failure := opened.File(exampleBaseA, "README.md")
			return failure
		}},
		{name: "FileOfARevisionName", saying: "40 lowercase hex digits", ask: func() error {
			_, _, failure := opened.File("HEAD", "README.md")
			return failure
		}},
		{name: "FileOfABlob", saying: "and a commit was asked for", ask: func() error {
			_, _, failure := opened.File(readme, "README.md")
			return failure
		}},
		{name: "FileThroughAMissingTree", saying: "the object " + missingTree + " can't be read", ask: func() error {
			_, _, failure := opened.File(broken, "source/a.go")
			return failure
		}},
		{name: "FileOfAnUnknownMode", saying: "the mode 20000", ask: func() error {
			_, _, failure := opened.File(oddMode, "device")
			return failure
		}},
		{name: "TreeOfAnUnknownMode", saying: "the mode 20000", ask: func() error {
			_, _, failure := opened.Tree(oddMode, "")
			return failure
		}},
		{name: "ChangesOfAnUnknownMode", saying: "the mode 20000", ask: func() error {
			_, failure := opened.Changes(whole, oddMode)
			return failure
		}},
		{name: "FileOfNoPath", saying: "names no path", ask: func() error {
			_, _, failure := opened.File(whole, "")
			return failure
		}},
		{name: "FileOfADotDot", saying: "names no path", ask: func() error {
			_, _, failure := opened.File(whole, "../README.md")
			return failure
		}},
		{name: "TreeOverAMissingTree", saying: "the object " + missingTree + " can't be read", ask: func() error {
			_, _, failure := opened.Tree(broken, "")
			return failure
		}},
		{name: "BlobOfACommit", saying: "and a blob was asked for", ask: func() error {
			_, failure := opened.Blob(whole)
			return failure
		}},
		{name: "ChangesIntoAMissingTree", saying: "the object " + missingTree + " can't be read", ask: func() error {
			_, failure := opened.Changes(whole, broken)
			return failure
		}},
		{name: "ChangesFromAMissingCommit", saying: "no loose object and no pack holds it", ask: func() error {
			_, failure := opened.Changes(exampleBaseB, whole)
			return failure
		}},
	} {
		t.Run(given.name, func(t *testing.T) {
			t.Parallel()
			failure := given.ask()
			if failure == nil || !strings.Contains(failure.Error(), given.saying) {
				t.Errorf("answered %v, want an error saying %q", failure, given.saying)
			}
		})
	}
}

// TestOpenHistoryFindsTheStore opens a history from a checkout, from its git directory, and from a linked worktree's,
// whose objects its commondir names, and refuses a directory that holds no store.
func TestOpenHistoryFindsTheStore(t *testing.T) {
	t.Parallel()
	root, gitDirectory := writeCheckout(t, "")
	commit := writeLoose(t, gitDirectory, objectCommit, commitOn(writeLoose(t, gitDirectory, objectTree, treeText(
		gitTreeEntry{mode: "100644", name: "README.md", object: writeLoose(t, gitDirectory, objectBlob, []byte("hello\n"))},
	)), "area: a README"))
	worktree := filepath.Join(gitDirectory, "worktrees", "side")
	if failure := os.MkdirAll(worktree, 0o755); failure != nil {
		t.Fatal(failure)
	}
	if failure := os.WriteFile(filepath.Join(worktree, "commondir"), []byte("../..\n"), 0o644); failure != nil {
		t.Fatal(failure)
	}
	for _, directory := range []string{root, gitDirectory, worktree} {
		file, found, failure := openedHistory(t, directory).File(commit, "README.md")
		if failure != nil || !found || string(file.Content) != "hello\n" {
			t.Errorf("read %q, found %t, %v", file.Content, found, failure)
		}
	}
	if _, failure := OpenHistory(t.TempDir()); failure == nil || !strings.Contains(failure.Error(), "no objects directory") {
		t.Errorf("a directory with no store answered %v, want an error saying it holds no objects directory", failure)
	}
}

// TestContextHistoryReadsTheRunsHistory opens a step's history from the checkout and from STEWARD_GIT_REPOSITORY, as
// the preflight kit does, and refuses a run that has neither.
func TestContextHistoryReadsTheRunsHistory(t *testing.T) {
	t.Parallel()
	writeCommit := func(t *testing.T, gitDirectory string) string {
		return writeLoose(t, gitDirectory, objectCommit, commitOn(writeLoose(t, gitDirectory, objectTree, treeText(
			gitTreeEntry{mode: "100644", name: "README.md", object: writeLoose(t, gitDirectory, objectBlob, []byte("hello\n"))},
		)), "area: a README"))
	}
	reading := func(commit string) Step {
		return Step{Name: "Check", Phase: report.PhasePreflight, Run: func(stepContext *Context) error {
			opened, failure := stepContext.History()
			if failure != nil {
				return failure
			}
			file, found, failure := opened.File(commit, "README.md")
			if failure != nil {
				return Refuse(failure.Error())
			}
			if !found || string(file.Content) != "hello\n" {
				return errors.New("the README doesn't read")
			}
			return nil
		}}
	}
	t.Run("Checkout", func(t *testing.T) {
		t.Parallel()
		root, gitDirectory := writeCheckout(t, "")
		commit := writeCommit(t, gitDirectory)
		expectObjects(t, runPreflight(t, root, nil, reading(commit)), checkPassed...)
	})
	t.Run("StewardHistory", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		bare := filepath.Join(root, "history")
		commit := writeCommit(t, bare)
		expectObjects(t, runPreflight(t, root, map[string]string{"STEWARD_GIT_REPOSITORY": "history"}, reading(commit)), checkPassed...)
	})
	t.Run("Neither", func(t *testing.T) {
		t.Parallel()
		expectRefusedSaying(t, runPreflight(t, t.TempDir(), nil, reading(exampleBaseA)), "there is no history to read")
	})
}
