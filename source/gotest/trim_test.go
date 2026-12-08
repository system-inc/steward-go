package gotest

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// resolvedTemporaryDirectory is a temporary directory of the test's own with its symbolic links followed, so the only
// links under it are the ones the test makes. A system's temporary directory may itself lie under a link, as macOS's
// /var does.
func resolvedTemporaryDirectory(t *testing.T) string {
	t.Helper()
	temporary, resolveError := filepath.EvalSymlinks(t.TempDir())
	if resolveError != nil {
		t.Fatal(resolveError)
	}
	return temporary
}

// makeDirectories makes each directory, with its parents.
func makeDirectories(t *testing.T, directories ...string) {
	t.Helper()
	for _, directory := range directories {
		if makeError := os.MkdirAll(directory, 0o755); makeError != nil {
			t.Fatal(makeError)
		}
	}
}

// writeFile writes contents to path.
func writeFile(t *testing.T, path string, contents string) {
	t.Helper()
	if writeError := os.WriteFile(path, []byte(contents), 0o644); writeError != nil {
		t.Fatal(writeError)
	}
}

// TestTheKeptLinesAreTheOnesGoReadsBack drops an open or a stat of a path outside the module, by its spelling and by
// every symbolic link of it or of the root, and keeps every other line where it was: the header, a variable read, a
// directory change, a relative path, the root itself, a path in it spelled through a link, a missing file in it, and a
// last line with no newline. A sibling whose name only begins with the root's is outside.
func TestTheKeptLinesAreTheOnesGoReadsBack(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("a symbolic link needs a privilege on Windows")
	}
	temporary := resolvedTemporaryDirectory(t)
	root := filepath.Join(temporary, "module")
	outside := filepath.Join(temporary, "outside")
	makeDirectories(t, root, outside)
	inside := filepath.Join(root, "inside.txt")
	writeFile(t, inside, "inside\n")
	linkToInside := filepath.Join(outside, "link-to-inside.txt")
	linkToRoot := filepath.Join(outside, "link-to-module")
	for link, target := range map[string]string{linkToInside: inside, linkToRoot: root} {
		if linkError := os.Symlink(target, link); linkError != nil {
			t.Fatal(linkError)
		}
	}
	kept := []string{
		"# test log",
		"getenv HOME",
		"chdir " + outside,
		"open inside.txt",
		"open " + inside,
		"stat " + root,
		"open " + linkToInside,
		"open " + filepath.Join(linkToRoot, "inside.txt"),
		"open " + filepath.Join(root, "missing.txt"),
	}
	dropped := []string{
		"open " + filepath.Join(outside, "outside.txt"),
		"stat " + outside,
		"open " + root + "-sibling/file.go",
		"open " + filepath.Join(outside, "missing.txt"),
	}
	// The last line has no newline, and stays as written though it names a path outside.
	unterminated := "open " + filepath.Join(outside, "cut")
	log := strings.Join([]string{kept[0], kept[1], dropped[0], kept[2], kept[3], dropped[1], kept[4], kept[5],
		dropped[2], kept[6], kept[7], dropped[3], kept[8], unterminated}, "\n")
	want := strings.Join(append(kept, unterminated), "\n")
	// The root read either way, go's own being either spelling.
	for _, spelled := range []string{root, linkToRoot} {
		if got := string(keptLines([]byte(log), spelled)); got != want {
			t.Errorf("against %s the kept lines are\n%s\nwant\n%s", spelled, got, want)
		}
	}
}

// goInDirectory is cmd/go's search.InDir as go 1.27 writes it, in this package's words, with str.TrimFilePathPrefix's
// test for a match folded into hasFilePathPrefix and Windows' volume names left out: whether go reads path as under
// directory, which is the only line it hashes.
func goInDirectory(path string, directory string) bool {
	lexicallyUnder := func(path string, directory string) bool {
		return directory == "" || hasFilePathPrefix(path, directory)
	}
	if lexicallyUnder(path, directory) {
		return true
	}
	resolvedPath, pathError := filepath.EvalSymlinks(path)
	if pathError != nil || resolvedPath == path {
		resolvedPath = ""
	} else if lexicallyUnder(resolvedPath, directory) {
		return true
	}
	resolvedDirectory, directoryError := filepath.EvalSymlinks(directory)
	if directoryError == nil && resolvedDirectory != directory {
		if lexicallyUnder(path, resolvedDirectory) {
			return true
		}
		if resolvedPath != "" && lexicallyUnder(resolvedPath, resolvedDirectory) {
			return true
		}
	}
	return false
}

// hasFilePathPrefix is cmd/go's str.HasFilePathPrefix for paths with no volume name.
func hasFilePathPrefix(path string, prefix string) bool {
	switch {
	case len(path) == len(prefix):
		return path == prefix
	case prefix == "":
		return true
	case len(path) > len(prefix):
		if prefix[len(prefix)-1] == filepath.Separator {
			return strings.HasPrefix(path, prefix)
		}
		return path[len(prefix)] == filepath.Separator && path[:len(prefix)] == prefix
	}
	return false
}

// TestTheKeptLinesAreExactlyTheOnesGoHashes keeps exactly the opens and stats go's own reading hashes, against a copy
// of go's search.InDir: over links into the module and out of it, a chain of links to the root, dangling links,
// missing files, a sibling whose name begins with the root's and paths through `..`, each spelled through the root,
// its links and the outside, against every spelling of the root. A line go hashes and the trim drops would let a
// result replay after that file changed, so this is the test the trim's safety rests on.
func TestTheKeptLinesAreExactlyTheOnesGoHashes(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the copy of search.InDir leaves out Windows' volume names, and these links need a privilege there")
	}
	temporary := resolvedTemporaryDirectory(t)
	root := filepath.Join(temporary, "module")
	outside := filepath.Join(temporary, "outside")
	makeDirectories(t, filepath.Join(root, "sub"), outside, root+"-sibling")
	for _, file := range []string{filepath.Join(root, "inside.txt"), filepath.Join(root, "sub", "x.txt"),
		filepath.Join(outside, "target.txt"), filepath.Join(root+"-sibling", "file.go")} {
		writeFile(t, file, "file\n")
	}
	linkToRoot := filepath.Join(temporary, "link-to-module")
	linkToLink := filepath.Join(temporary, "link-to-link")
	links := [][2]string{
		{linkToRoot, root},
		{linkToLink, linkToRoot},
		{filepath.Join(root, "link-out.txt"), filepath.Join(outside, "target.txt")},
		{filepath.Join(root, "link-out-directory"), outside},
		{filepath.Join(root, "link-in-directory"), filepath.Join(root, "sub")},
		{filepath.Join(root, "dangling"), filepath.Join(temporary, "nowhere")},
		{filepath.Join(outside, "link-in.txt"), filepath.Join(root, "inside.txt")},
		{filepath.Join(outside, "link-to-root"), root},
		{filepath.Join(outside, "dangling-in"), filepath.Join(root, "nowhere")},
	}
	for _, link := range links {
		if linkError := os.Symlink(link[1], link[0]); linkError != nil {
			t.Fatal(linkError)
		}
	}
	names := []string{"", "inside.txt", "sub", "sub/x.txt", "link-out.txt", "link-out-directory/target.txt",
		"link-in-directory/x.txt", "dangling", "missing.txt", "sub/../inside.txt", "../outside/target.txt"}
	paths := []string{
		root + "-sibling/file.go",
		filepath.Join(outside, "target.txt"),
		filepath.Join(outside, "link-in.txt"),
		filepath.Join(outside, "link-to-root", "inside.txt"),
		filepath.Join(outside, "dangling-in"),
		filepath.Join(outside, "missing.txt"),
		outside + "/../module/inside.txt",
		temporary,
	}
	for _, base := range []string{root, linkToRoot, linkToLink} {
		for _, name := range names {
			paths = append(paths, base+"/"+name)
		}
	}
	for _, spelledRoot := range []string{root, linkToRoot, linkToLink} {
		log := []string{"# test log"}
		want := []string{"# test log"}
		for _, path := range paths {
			for _, operation := range []string{"open", "stat"} {
				line := operation + " " + path
				log = append(log, line)
				if goInDirectory(path, spelledRoot) {
					want = append(want, line)
				}
			}
		}
		got := strings.Split(strings.TrimSuffix(string(keptLines([]byte(strings.Join(log, "\n")+"\n"), spelledRoot)), "\n"), "\n")
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Errorf("against %s the trim kept\n%s\nand go hashes\n%s", spelledRoot, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
}

// trimCase is one log trimLogAt is handed: its name, what it holds, the run's code, the directory the binary started
// in, whether the run was in `GOPATH` mode, and what the log should read after.
type trimCase struct {
	name       string
	contents   string
	code       int
	directory  string
	modulesOff bool
	want       string
}

// TestTrimLogRewritesOnlyAPassingRunsLog rewrites the log of a passing run in a module to the lines go reads back,
// leaving no file beside it but the measure of the log as go wrote it, and leaves the log whole for a failed run, a run
// in `GOPATH` mode, a binary in no module and a file that isn't a test log. Every test log is measured, and a file that
// isn't one isn't. A log it can't read is said to the writer handed in, and so is one whose measure can't be written,
// which is kept whole, and the code is always the one handed in. Each case hands trimLogAt its log's path, since
// TrimLog itself would trim this test binary's own log.
func TestTrimLogRewritesOnlyAPassingRunsLog(t *testing.T) {
	t.Parallel()
	temporary := resolvedTemporaryDirectory(t)
	module := filepath.Join(temporary, "module")
	packageDirectory := filepath.Join(module, "package")
	noModule := filepath.Join(temporary, "loose")
	logs := filepath.Join(temporary, "logs")
	makeDirectories(t, packageDirectory, noModule, logs)
	writeFile(t, filepath.Join(module, "go.mod"), "module example.com/module\n")
	whole := "# test log\nopen " + filepath.Join(module, "data.txt") + "\nopen " + filepath.Join(temporary, "outside.txt") + "\ngetenv HOME\n"
	trimmed := "# test log\nopen " + filepath.Join(module, "data.txt") + "\ngetenv HOME\n"
	cases := []trimCase{
		{name: "passed", contents: whole, directory: packageDirectory, want: trimmed},
		{name: "failed", contents: whole, code: 1, directory: packageDirectory, want: whole},
		{name: "gopath", contents: whole, directory: packageDirectory, modulesOff: true, want: whole},
		{name: "no-module", contents: whole, directory: noModule, want: whole},
		{name: "not-a-log", contents: strings.TrimPrefix(whole, logHeader), directory: packageDirectory, want: strings.TrimPrefix(whole, logHeader)},
	}
	// A temporary directory that itself lies in a module has no directory outside one to start a binary in.
	if _, inModule := moduleRoot(noModule); inModule {
		cases = slices.DeleteFunc(cases, func(each trimCase) bool { return each.name == "no-module" })
		t.Logf("%s lies in a module, so the case of a binary in none isn't run", noModule)
	}
	for _, each := range cases {
		logPath := filepath.Join(logs, each.name+".txt")
		writeFile(t, logPath, each.contents)
		var said bytes.Buffer
		if code := trimLogAt(each.code, &said, logPath, each.directory, each.modulesOff); code != each.code {
			t.Errorf("%s: trimLogAt returned %d, want %d", each.name, code, each.code)
		}
		got, readError := os.ReadFile(logPath)
		if readError != nil {
			t.Fatal(readError)
		}
		if string(got) != each.want {
			t.Errorf("%s: the log reads\n%s\nwant\n%s", each.name, got, each.want)
		}
		if said.Len() != 0 {
			t.Errorf("%s: trimLogAt said %q", each.name, said.String())
		}
		measure := measureOf(logPath, got, nil)
		_, measureError := os.Stat(logPath + measureSuffix)
		switch {
		case !strings.HasPrefix(each.contents, logHeader):
			if measureError == nil {
				t.Errorf("%s: a file that isn't a test log was measured", each.name)
			}
		case measureError != nil:
			t.Errorf("%s: no measure beside the log: %v", each.name, measureError)
		case measure.Bytes != uint64(len(whole)) || measure.Lines != 4:
			t.Errorf("%s: the log measured %d bytes in %d lines, want the whole log's %d in 4", each.name,
				measure.Bytes, measure.Lines, len(whole))
		}
	}
	listed, listError := os.ReadDir(logs)
	if listError != nil {
		t.Fatal(listError)
	}
	if len(listed) != 2*len(cases)-1 {
		t.Errorf("the logs' directory holds %d files, want %d, each log and each test log's measure and none beside "+
			"them", len(listed), 2*len(cases)-1)
	}

	// A log whose measure can't be written, here since a directory stands where it goes, is kept whole, and said.
	unmeasured := filepath.Join(temporary, "unmeasured.txt")
	writeFile(t, unmeasured, whole)
	makeDirectories(t, unmeasured+measureSuffix)
	var unmeasuredSaid bytes.Buffer
	trimLogAt(0, &unmeasuredSaid, unmeasured, packageDirectory, false)
	if got, readError := os.ReadFile(unmeasured); readError != nil || string(got) != whole {
		t.Errorf("a log whose measure couldn't be written reads\n%s\nwant it whole (%v)", got, readError)
	}
	if !strings.Contains(unmeasuredSaid.String(), "kept the whole test log: its measure couldn't be written") {
		t.Errorf("a log whose measure couldn't be written was said as %q, want why it was kept whole",
			unmeasuredSaid.String())
	}

	var said bytes.Buffer
	if code := trimLogAt(0, &said, filepath.Join(logs, "missing.txt"), packageDirectory, false); code != 0 {
		t.Errorf("a missing log made trimLogAt return %d", code)
	}
	if !strings.Contains(said.String(), "kept the whole test log") {
		t.Errorf("a missing log was said as %q, want why it was kept whole", said.String())
	}
	if code := trimLogAt(3, &said, "", packageDirectory, false); code != 3 {
		t.Errorf("a binary handed no log made trimLogAt return %d, want 3", code)
	}
}
