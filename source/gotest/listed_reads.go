package gotest

import (
	"io/fs"
	"path/filepath"
	"strings"
)

// ListedPackage is what ReopenListing needs of one package a go list child listed.
type ListedPackage struct {
	ImportPath string
	Directory  string
	// Root is whether a pattern matched the package, rather than its being listed as a dependency.
	Root bool
	// MainModule is whether the package is in a main module, and MainGoMod that module's go.mod.
	MainModule bool
	MainGoMod  string
	// Files are the names, in Directory, of the files go list read whose contents the caller judges and never reads
	// itself, so ReopenListing opens each.
	Files []string
	// IgnoredFiles are the names, in Directory, of the files go list left out by their build constraints, its
	// IgnoredGoFiles and, for a caller that judges them, IgnoredOtherFiles. ReopenListing opens each, since an edit in
	// place that flips one in moves which files the package is, and neither the directory's stat nor the caller's own
	// reads of the files it kept would move.
	IgnoredFiles []string
}

// WithoutTestFiles is names less each test file, the ignored files a caller passes when it judges a package and not
// its tests: a test file the constraints leave out changes nothing of the package, and keyed it would rerun the
// caller's test on an edit there it never judges.
func WithoutTestFiles(names []string) []string {
	var kept []string
	for _, name := range names {
		if !strings.HasSuffix(name, "_test.go") {
			kept = append(kept, name)
		}
	}
	return kept
}

// TestFiles is the test files among names, the ignored files a caller passes when it reads a package's tests beside a
// listing that passed WithoutTestFiles.
func TestFiles(names []string) []string {
	var kept []string
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			kept = append(kept, name)
		}
	}
	return kept
}

// ReopenListing reads, in this process, what a go list of patterns from workspace read in its own, so a test that
// loads packages through a go list child has its result keyed on what the child read.
//
// Go's test cache keys a test's result on the linked test binary and on what the test's own process reads: a file it
// opens by its size and modification time, a directory it opens by every entry's name, size and modification time, and
// a path it stats by its own size and modification time. A loader that lists packages with go list in a child process
// reads nothing the key sees, so a test whose fixtures go list found would replay its pass when a fixture file was
// added.
//
// ReopenListing stats each listed package's directory in workspace or a main module, opens each main module's go.mod,
// go.sum, go.work and go.work.sum and each file a caller names in Files or IgnoredFiles, and, for a pattern ending in
// `/...`, stats every directory go's walk of it looks in and opens each file there whose header go/build reads. A
// module outside workspace, in the module cache, is keyed by the go.sum line that pins it, and the toolchain by the
// test binary, which carries it. The reads cost a few system calls beside a go list child.
//
// A directory is statted and not opened because an open keys every entry's size and time too, so a test would rerun
// on an edit to a file there it never reads, a test file beside a package or a Markdown file anywhere a wildcard
// walks. A directory's stat moves when an entry is added, removed or renamed there, or replaced by one of another
// kind, a file by a directory or a link, and never when a file's contents change: a file system moves its time so,
// and a tree the tree package stamps gives each directory a time drawn from the names and kinds of the entries in it.
// So what a caller judges of a package moves the key through which files there are, which the directory's stat keys,
// and through their contents, which the caller reads itself or names in Files. A caller that judges what go list read
// in a file it never opens, such as the modules a package imports, names the file in Files. A file the build
// constraints leave out is opened too, as IgnoredFiles: an edit in place that flips its constraint changes which files
// the package is, and moves no directory's stat.
//
// A wildcard's walk judges which packages exist below it, so in each directory it looks in it also opens every file
// go/build reads a header of, a package's or not, test files among them: go/build reads a test file's header whether
// or not its caller loads tests, since a directory of test files alone is a package and a test file's package clause
// names it, so a .go file whose constraint flips in place can make a package where there was none, a .s file's changes
// what go list says of its package, and neither moves a stat. ReopenListing carries that key itself and never leans on
// what its caller opens. The walk reads each directory's entries through a descriptor the test log never sees, since a
// directory os.Open reads is keyed as an open. Where it cannot, on a system other than darwin and linux or in a
// directory it may not read, the walk opens each directory as os does, which keys each entry's size and time too, more
// than the walk judges and never less.
func ReopenListing(workspace string, patterns []string, packages []ListedPackage) {
	reopenListing(osReads, workspace, patterns, packages)
}

// reopenListing is ReopenListing, reading each path through reads.
func reopenListing(reads fileReads, workspace string, patterns []string, packages []ListedPackage) {
	reopened := listedReads{reads: reads, read: map[string]bool{}}
	// The walks first, so a listed package's stat after them finds a directory a wildcard looked in already read,
	// opened where the walk could not read it unlogged.
	reopened.walk(workspace, patterns, packages)
	for _, listed := range packages {
		if listed.Directory == "" || (!listed.MainModule && !isWithin(listed.Directory, workspace)) {
			continue
		}
		reopened.stat(listed.Directory)
		for _, name := range listed.Files {
			reopened.open(filepath.Join(listed.Directory, name))
		}
		for _, name := range listed.IgnoredFiles {
			reopened.open(filepath.Join(listed.Directory, name))
		}
		if listed.MainModule && listed.MainGoMod != "" {
			reopened.open(listed.MainGoMod)
			// Beside the go.mod, the files the module's build resolves through, as RecordBuildInputs keys them: go.sum
			// pins each module outside the workspace, and go.work and go.work.sum name the workspace. Each is opened
			// whether it is there or not, so one added keys as a change too.
			for _, name := range []string{"go.sum", "go.work", "go.work.sum"} {
				reopened.open(filepath.Join(filepath.Dir(listed.MainGoMod), name))
			}
		}
	}
}

// listedReads are the reads ReopenListing makes only to be logged, each path once, through reads.
type listedReads struct {
	reads fileReads
	read  map[string]bool
}

// open opens and closes path, once.
func (reopened listedReads) open(path string) {
	if path == "" || reopened.read[path] {
		return
	}
	reopened.read[path] = true
	// Ignored: a path that cannot be opened, or closed, was read by go list or reported by it, and this read exists
	// only to be logged.
	if file, openError := reopened.reads.open(path); openError == nil {
		if closeError := file.Close(); closeError != nil {
			return
		}
	}
}

// stat stats path, once.
func (reopened listedReads) stat(path string) {
	if path == "" || reopened.read[path] {
		return
	}
	reopened.read[path] = true
	// Ignored: a path that cannot be statted was read by go list or reported by it, and this read exists only to be
	// logged.
	_, _ = reopened.reads.stat(path)
}

// walk stats each directory the walk of each `/...` among patterns looks in and opens each file there go/build reads a
// header of, or, where the walk cannot read a directory unlogged, opens each directory.
func (reopened listedReads) walk(workspace string, patterns []string, packages []ListedPackage) {
	for _, pattern := range patterns {
		prefix, wildcard := strings.CutSuffix(pattern, "/...")
		if !wildcard || strings.Contains(prefix, "...") {
			continue
		}
		for _, base := range wildcardBases(workspace, prefix, packages) {
			if walked, unlogged := unloggedWalk(reopened.reads, base); unlogged {
				for _, directory := range walked {
					reopened.stat(directory.path)
					for _, name := range directory.headerRead {
						reopened.open(filepath.Join(directory.path, name))
					}
				}
				continue
			}
			// Ignored: a walk that fails reads less, and go list already answered for the directories it read.
			directories, _ := packageDirectories(reopened.reads, base, func(string) bool { return true })
			for _, directory := range directories {
				// The walk opened each to read its entries already; this open keeps the read whatever the walk does.
				reopened.open(directory)
			}
		}
	}
}

// wildcardBases is the directory a `prefix/...` pattern walks: prefix itself for a directory pattern, and otherwise
// the directory of the package named prefix, read off each root that matched, since in module and in `GOPATH` mode
// alike a root's directory ends in its import path below prefix.
func wildcardBases(workspace string, prefix string, packages []ListedPackage) []string {
	if filepath.IsAbs(prefix) {
		return []string{prefix}
	}
	if prefix == "." || strings.HasPrefix(prefix, "./") || strings.HasPrefix(prefix, "../") {
		return []string{filepath.Join(workspace, prefix)}
	}
	seen := map[string]bool{}
	var bases []string
	for _, listed := range packages {
		if !listed.Root || listed.Directory == "" {
			continue
		}
		below, matched := strings.CutPrefix(listed.ImportPath, prefix)
		if !matched || (below != "" && !strings.HasPrefix(below, "/")) {
			continue
		}
		base, isBelow := strings.CutSuffix(filepath.ToSlash(listed.Directory), below)
		if !isBelow || seen[base] {
			continue
		}
		seen[base] = true
		bases = append(bases, filepath.FromSlash(base))
	}
	return bases
}

// PackageDirectories is every directory below root, root among them, that go's walk of a pattern looks in, in its
// order: it leaves out a directory whose name starts with a dot or an underscore, testdata, one that holds a module
// of its own, and one wanted declines, and never follows a symbolic link. A directory named vendor is looked in, as a
// wildcard matches one, but nothing below it is, as no wildcard matches a vendored package (cmd/go's pkgpattern). It
// returns the walk's failure as a sentence, empty when it read every directory.
func PackageDirectories(root string, wanted func(string) bool) ([]string, string) {
	return packageDirectories(osReads, root, wanted)
}

// packageDirectories is PackageDirectories, walking and statting each go.mod through reads.
func packageDirectories(reads fileReads, root string, wanted func(string) bool) ([]string, string) {
	var directories []string
	walkError := reads.walk(root, func(directory string, entry fs.DirEntry, pathError error) error {
		if pathError != nil {
			return pathError
		}
		if !entry.IsDir() {
			return nil
		}
		if directory != root {
			if walkLeavesOut(reads, directory, entry.Name(), wanted) {
				return filepath.SkipDir
			}
			if entry.Name() == "vendor" {
				directories = append(directories, directory)
				return filepath.SkipDir
			}
		}
		directories = append(directories, directory)
		return nil
	})
	if walkError != nil {
		return nil, "walking " + root + ": " + walkError.Error()
	}
	return directories, ""
}

// walkLeavesOut reports whether go's walk of a pattern leaves out directory, named name, below its root: one whose
// name starts with a dot or an underscore, testdata, one wanted declines, and one that holds a module of its own,
// checked in that order, so a go.mod is statted only where the walk would have looked.
func walkLeavesOut(reads fileReads, directory string, name string, wanted func(string) bool) bool {
	return strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || name == "testdata" || !wanted(directory) ||
		goModAt(reads, directory)
}

// walkedDirectory is one directory a wildcard's walk looks in, and the names in it whose contents go/build reads.
type walkedDirectory struct {
	path       string
	headerRead []string
}

// unloggedWalk is the directories PackageDirectories(root) would return, each with the names in it go/build reads a
// header of, read with no directory opened as the test log sees an open (unloggedEntries), or false where any of them
// could not be read so, and the caller walks as os does instead. A go.mod's stat, which says where a module of its own
// starts, is read through reads as it is in PackageDirectories.
func unloggedWalk(reads fileReads, root string) ([]walkedDirectory, bool) {
	var walked []walkedDirectory
	var walk func(directory string, descends bool) bool
	walk = func(directory string, descends bool) bool {
		entries, read := unloggedEntries(directory)
		if !read {
			return false
		}
		each := walkedDirectory{path: directory}
		var below []string
		for _, entry := range entries {
			if entry.IsDir() {
				below = append(below, entry.Name())
			} else if readsHeader(entry.Name()) {
				each.headerRead = append(each.headerRead, entry.Name())
			}
		}
		walked = append(walked, each)
		if !descends {
			return true
		}
		for _, name := range below {
			child := filepath.Join(directory, name)
			if walkLeavesOut(reads, child, name, func(string) bool { return true }) {
				continue
			}
			// A directory named vendor is looked in, and nothing below it is, as in PackageDirectories.
			if !walk(child, name != "vendor") {
				return false
			}
		}
		return true
	}
	if !walk(root, true) {
		return nil, false
	}
	return walked, true
}

// headerReadExtensions are the extensions of the files besides .go ones that go/build matches to a package, the cases
// of fileListForExt in go/build's build.go (Go 1.27.4). Its matchFile reads the build constraints in each one's header,
// all but a .syso's, which it takes whole; a .syso is opened here too, so the list stays go/build's own.
var headerReadExtensions = map[string]bool{
	".c": true, ".cc": true, ".cpp": true, ".cxx": true, ".m": true, ".h": true, ".hh": true, ".hpp": true,
	".hxx": true, ".f": true, ".F": true, ".for": true, ".f90": true, ".s": true, ".S": true, ".sx": true,
	".swig": true, ".swigcxx": true, ".syso": true,
}

// readsHeader reports whether go/build reads the file named name to decide which package's files it is: a .go file,
// or one of headerReadExtensions, whose name starts with neither a dot nor an underscore, the names its matchFile
// passes over unread.
func readsHeader(name string) bool {
	if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
		return false
	}
	extension := ""
	if index := strings.LastIndex(name, "."); index >= 0 {
		extension = name[index:]
	}
	return extension == ".go" || headerReadExtensions[extension]
}

// GoModAt reports whether directory holds a go.mod, which makes it a module of its own that go's walk stops at.
func GoModAt(directory string) bool {
	return goModAt(osReads, directory)
}

// goModAt is GoModAt, statting the go.mod through reads.
func goModAt(reads fileReads, directory string) bool {
	information, statError := reads.stat(filepath.Join(directory, "go.mod"))
	return statError == nil && !information.IsDir()
}

// isWithin reports whether path is directory or below it, by the relative path from one to the other, so a spelling
// through `..` reads where it leads.
func isWithin(path string, directory string) bool {
	relative, relativeError := filepath.Rel(directory, path)
	return relativeError == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}
