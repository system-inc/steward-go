package gotest

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// lookupOf is an environment's lookup that reads only variables.
func lookupOf(variables map[string]string) func(name string) (string, bool) {
	return func(name string) (string, bool) {
		value, set := variables[name]
		return value, set
	}
}

// prefixesOf is a measure's prefixes, each its lines and its prefix, in the measure's order.
func prefixesOf(measure LogMeasure) []string {
	said := []string{}
	for _, prefix := range measure.Prefixes {
		said = append(said, fmt.Sprintf("%d %s", prefix.Lines, prefix.Prefix))
	}
	return said
}

// TestALogIsMeasuredByItsNamedRoots measures a log as go wrote it: its bytes and every line, and its paths tallied by
// the longest named root that holds each and two directories below it, so the module inside the temporary directory
// is named module and a test's temporary directory names the test. A relative path starts from the package's
// directory and then from each chdir, a path through `..` is read where it leads, a path under no root is named by
// its first directory alone, every variable read is tallied under getenv, the largest come first and ties by name, and
// no prefix spells a path on the machine.
func TestALogIsMeasuredByItsNamedRoots(t *testing.T) {
	t.Parallel()
	temporary := resolvedTemporaryDirectory(t)
	goInstallation := filepath.Join(temporary, "go")
	module := filepath.Join(temporary, "work", "module")
	home := filepath.Join(temporary, "home")
	roots := knownRoots(module, lookupOf(map[string]string{"GOROOT": goInstallation, "TMPDIR": temporary,
		"HOME": home, "GOMODCACHE": filepath.Join(home, "go", "pkg", "mod")}))
	lines := []string{
		"# test log",
		"getenv HOME",
		"getenv GOFLAGS",
		"open " + filepath.Join(goInstallation, "src", "runtime", "proc.go"),
		"open " + filepath.Join(goInstallation, "src", "runtime", "map.go"),
		"stat " + filepath.Join(goInstallation, "src", "runtime"),
		"stat " + filepath.Join(goInstallation, "bin", "go"),
		"open " + filepath.Join(goInstallation, "src", "os", "file.go"),
		"open testdata/case.txt",
		"stat testdata",
		"open " + filepath.Join(module, "zeta", "x.go"),
		"chdir " + filepath.Join(temporary, "TestLoads7", "001"),
		"open fixture/go.mod",
		"open " + filepath.Join(temporary, "TestLoads7", "001", "fixture", "a.go"),
		"stat " + filepath.Join(home, "go", "pkg", "mod", "example.com", "lib@v1.0.0", "lib.go"),
		"stat " + filepath.Join(home, ".config", "x"),
		"open " + filepath.Join(module, "package", "..", "go.mod"),
		"open /dev/null",
		"open /dev/null",
	}
	contents := strings.Join(lines, "\n") + "\n"
	measure := measureLog([]byte(contents), filepath.Join(module, "package"), roots)
	if measure.Bytes != uint64(len(contents)) || measure.Lines != uint64(len(lines)) {
		t.Errorf("the log measured %d bytes in %d lines, want %d in %d", measure.Bytes, measure.Lines, len(contents),
			len(lines))
	}
	// The eleventh, module/zeta/x.go, is past the ten kept.
	expectEqual(t, "the prefixes", prefixesOf(measure), []string{
		"3 GOROOT/src/runtime",
		"3 TMPDIR/TestLoads7/001",
		"2 /dev",
		"2 getenv",
		"2 module/package/testdata",
		"1 GOMODCACHE/example.com/lib@v1.0.0",
		"1 GOROOT/bin/go",
		"1 GOROOT/src/os",
		"1 HOME/.config/x",
		"1 module/go.mod",
	})
	for _, prefix := range measure.Prefixes {
		if strings.Contains(prefix.Prefix, temporary) {
			t.Errorf("the prefix %q spells a path on the machine", prefix.Prefix)
		}
	}

	// With no directory, as a log read with no measure beside it is, a relative path stays as written.
	unplaced := measureLog([]byte("# test log\nopen testdata/deep/case.txt\nstat testdata/deep\n"), "", nil)
	expectEqual(t, "a relative path read from no directory", prefixesOf(unplaced), []string{"2 testdata/deep"})
	// A last line with no newline is a line all the same.
	if cut := measureLog([]byte("# test log\nopen /dev/null"), "", nil); cut.Lines != 2 {
		t.Errorf("a log whose last line has no newline counts %d lines, want 2", cut.Lines)
	}
}

// TestTheGoInstallationIsReadFromThePath names the Go installation by `GOROOT` when it is set, and otherwise by the
// first directory of `PATH`, where go test puts its bin, only when that directory is a bin holding the runtime's
// sources; and the temporary directory and home by their variables.
func TestTheGoInstallationIsReadFromThePath(t *testing.T) {
	t.Parallel()
	temporary := resolvedTemporaryDirectory(t)
	installation := filepath.Join(temporary, "installation")
	makeDirectories(t, filepath.Join(installation, "bin"), filepath.Join(installation, "src", "runtime"),
		filepath.Join(temporary, "other", "bin"))
	path := strings.Join([]string{filepath.Join(installation, "bin"), "/usr/bin"}, string(os.PathListSeparator))
	for _, row := range []struct {
		name      string
		variables map[string]string
		want      string
	}{
		{"set", map[string]string{"GOROOT": "/somewhere/go", "PATH": path}, "/somewhere/go"},
		{"on the path", map[string]string{"PATH": path}, installation},
		{"a bin without the runtime", map[string]string{"PATH": filepath.Join(temporary, "other", "bin")}, ""},
		{"no bin first", map[string]string{"PATH": "/usr/local/sbin" + string(os.PathListSeparator) +
			filepath.Join(installation, "bin")}, ""},
		{"no path", map[string]string{}, ""},
	} {
		if got := goRoot(lookupOf(row.variables)); got != row.want {
			t.Errorf("%s: the Go installation is %q, want %q", row.name, got, row.want)
		}
	}
	roots := knownRoots("", lookupOf(map[string]string{"TMPDIR": "/scratch", "HOME": "/people/someone"}))
	names := []string{}
	for _, root := range roots {
		names = append(names, root.name+" "+root.directory)
	}
	if runtime.GOOS != "windows" {
		expectEqual(t, "the roots named with no module and no Go installation", names,
			[]string{"TMPDIR /scratch", "HOME /people/someone"})
	}
}

// TestALogsMeasureIsReadBesideIt reads the measure TrimLog wrote beside a log over the log itself, which may be
// trimmed since, only when it names that log by its sha256; with none there, or one naming another log or none,
// measures the log itself; and says, never reading as size zero, a measure that doesn't read, isn't one, or names the
// log and counts no lines.
func TestALogsMeasureIsReadBesideIt(t *testing.T) {
	t.Parallel()
	temporary := t.TempDir()
	trimmed := "# test log\ngetenv HOME\n"
	written := LogMeasure{Bytes: 4096, Lines: 50, Prefixes: []LogPrefix{{Prefix: "GOROOT/src/runtime", Lines: 40}},
		Log: logDigest([]byte(trimmed)), LogBytes: uint64(len(trimmed))}
	besideIt := filepath.Join(temporary, "measured.txt")
	writeFile(t, besideIt, trimmed)
	if writeError := writeMeasure(besideIt, written); writeError != nil {
		t.Fatal(writeError)
	}
	if got := measureOf(besideIt, []byte(trimmed), nil); got.Bytes != 4096 || got.Lines != 50 ||
		!slices.Equal(got.Prefixes, written.Prefixes) || got.Unread != "" {
		t.Errorf("a log with a measure beside it measured %+v, want %+v", got, written)
	}
	if got := measureOf(filepath.Join(temporary, "alone.txt"), []byte(trimmed), nil); got.Bytes != uint64(len(trimmed)) ||
		got.Lines != 2 || !slices.Equal(prefixesOf(got), []string{"1 getenv"}) || got.Unread != "" {
		t.Errorf("a log with no measure beside it measured %+v, want its own %d bytes", got, len(trimmed))
	}
	// A measure naming another log, as one a failed trim left beside the whole log names the trimmed one, or naming
	// none, is passed over for the log itself.
	for name, measure := range map[string]string{
		"another log": `{"bytes":4096,"lines":50,"log":"` + logDigest([]byte("# test log\n")) + `","logBytes":` +
			fmt.Sprint(len(trimmed)) + `}`,
		"another size": `{"bytes":4096,"lines":50,"log":"` + logDigest([]byte(trimmed)) + `","logBytes":` +
			fmt.Sprint(len(trimmed)+1) + `}`,
		"no log": `{"bytes":4096,"lines":50}`,
		"empty":  "{}\n",
		"null":   "null\n",
	} {
		logPath := filepath.Join(temporary, strings.ReplaceAll(name, " ", "-")+".txt")
		writeFile(t, logPath+measureSuffix, measure)
		if got := measureOf(logPath, []byte(trimmed), nil); got.Bytes != uint64(len(trimmed)) || got.Lines != 2 ||
			got.Unread != "" {
			t.Errorf("%s: a measure naming another log measured %+v, want the log's own %d bytes", name, got,
				len(trimmed))
		}
	}
	for name, measure := range map[string]string{
		"garbled": "{",
		"no lines": `{"bytes":4096,"log":"` + logDigest([]byte(trimmed)) + `","logBytes":` + fmt.Sprint(len(trimmed)) +
			`}`,
	} {
		logPath := filepath.Join(temporary, strings.ReplaceAll(name, " ", "-")+".txt")
		writeFile(t, logPath+measureSuffix, measure)
		if got := measureOf(logPath, []byte(trimmed), nil); !strings.Contains(got.Unread, "isn't one") {
			t.Errorf("%s: a measure that isn't one measured %+v, want it said", name, got)
		}
	}
	unreadable := filepath.Join(temporary, "unreadable.txt")
	makeDirectories(t, unreadable+measureSuffix)
	if got := measureOf(unreadable, []byte(trimmed), nil); !strings.Contains(got.Unread, "didn't read") {
		t.Errorf("a measure that doesn't read measured %+v, want it said", got)
	}
}
