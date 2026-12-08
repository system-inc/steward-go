package gotest

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// measureSuffix ends the name of the measure TrimLog writes beside a test log, after the log's own name:
// testlog.txt.measure.json beside testlog.txt.
const measureSuffix = ".measure.json"

// logPrefixesKept is how many of a log's largest path prefixes a measure keeps.
const logPrefixesKept = 10

// prefixDepth is how many directories below a named root a path prefix keeps, so it names the root and the part of
// it read: `GOROOT/src/runtime`, `module/internal/check`, and `TMPDIR/TestLoads123/001`, which names the test whose
// temporary directory it was.
const prefixDepth = 2

// variablesPrefix is the prefix a measure tallies every `getenv` line under, since it names a variable and no path.
const variablesPrefix = "getenv"

// LogPrefix is one path prefix of a test log and how many of its lines read under it (LogMeasure.Prefixes).
type LogPrefix struct {
	// Prefix is a named root and up to two directories below it, such as `GOROOT/src/runtime`, a path under no named
	// root by its first directory alone, such as `/dev`, a relative path by its first two elements as the log wrote
	// it, or `getenv` for the variables read.
	Prefix string `json:"prefix"`
	// Lines is how many of the log's lines read under it.
	Lines uint64 `json:"lines"`
}

// LogMeasure is how large one test log is as go wrote it, before any trim: its bytes, its lines, and its largest path
// prefixes, so a log that grew says where. A prefix names its root rather than spelling it, since a report holds no
// path on its machine: `module` is the tested package's module root, `GOROOT` the Go installation, `GOMODCACHE` and
// `GOCACHE` the module and build caches when their variables name them, `TMPDIR` the temporary directory and `HOME`
// the home directory, the longest that holds a path naming it.
type LogMeasure struct {
	// Bytes is the log's size as go wrote it.
	Bytes uint64 `json:"bytes"`
	// Lines is how many lines it holds, its header among them.
	Lines uint64 `json:"lines"`
	// Prefixes are its largest path prefixes by their lines, the largest first, at most ten.
	Prefixes []LogPrefix `json:"prefixes"`
	// Log and LogBytes are the sha256 of the whole log, in lowercase hex, and its size, as TrimLog left it beside the
	// measure it wrote, trimmed or whole, so a measure is read only beside the log it was written for (measureOf); both
	// zero in a measure of the log itself. The whole log is hashed, since a reader reads it whole already.
	Log      string `json:"log,omitempty"`
	LogBytes uint64 `json:"logBytes,omitempty"`
	// Unread is why the log couldn't be measured, so it is never read as size zero; empty when it was.
	Unread string `json:"-"`
}

// namedRoot is a directory a measure names a path under by its name rather than its spelling.
type namedRoot struct {
	name      string
	directory string
}

// knownRoots are the roots a measure names, each as spelled and with its links followed: module, the tested
// package's module root, empty when there is none, and the rest from lookup, the environment's variables.
func knownRoots(module string, lookup func(name string) (string, bool)) []namedRoot {
	roots := []namedRoot{}
	add := func(name string, directory string) {
		if directory == "" || !filepath.IsAbs(directory) {
			return
		}
		roots = append(roots, namedRoot{name: name, directory: filepath.Clean(directory)})
		if followed := resolved(directory); followed != filepath.Clean(directory) {
			roots = append(roots, namedRoot{name: name, directory: followed})
		}
	}
	add("module", module)
	add("GOROOT", goRoot(lookup))
	for _, name := range []string{"GOMODCACHE", "GOCACHE"} {
		value, _ := lookup(name)
		add(name, value)
	}
	temporary, temporarySet := lookup("TMPDIR")
	if !temporarySet || temporary == "" {
		temporary = os.TempDir()
	}
	add("TMPDIR", temporary)
	home, homeSet := lookup("HOME")
	if !homeSet || home == "" {
		home, _ = lookup("USERPROFILE")
	}
	add("HOME", home)
	return roots
}

// goRoot is the Go installation a test binary runs under: `GOROOT` when it is set, and otherwise the directory above
// the first directory of `PATH`, where go test puts `GOROOT/bin` for the binary it runs (cmd/go's base.AppendPATH),
// when that directory is named bin and holds the runtime's sources. Empty when neither says it.
func goRoot(lookup func(name string) (string, bool)) string {
	if root, set := lookup("GOROOT"); set && root != "" {
		return root
	}
	path, _ := lookup("PATH")
	directories := filepath.SplitList(path)
	if len(directories) == 0 || filepath.Base(directories[0]) != "bin" {
		return ""
	}
	candidate := filepath.Dir(directories[0])
	if information, statError := os.Stat(filepath.Join(candidate, "src", "runtime")); statError != nil ||
		!information.IsDir() {
		return ""
	}
	return candidate
}

// pathPrefix is the prefix path is tallied under: the longest of roots that holds it, by its name and up to
// prefixDepth directories below it, or, under none, its first directory alone, so no path on the machine is spelled.
func pathPrefix(path string, roots []namedRoot) string {
	best := -1
	for index, root := range roots {
		if inDirectory(path, root.directory) && (best < 0 || len(root.directory) > len(roots[best].directory)) {
			best = index
		}
	}
	if best < 0 {
		elements := strings.Split(strings.TrimLeft(filepath.ToSlash(strings.TrimPrefix(path,
			filepath.VolumeName(path))), "/"), "/")
		return "/" + elements[0]
	}
	relative, relativeError := filepath.Rel(roots[best].directory, path)
	if relativeError != nil || relative == "." {
		return roots[best].name
	}
	elements := strings.Split(filepath.ToSlash(relative), "/")
	return roots[best].name + "/" + strings.Join(elements[:min(len(elements), prefixDepth)], "/")
}

// measureLog measures contents, a test log as go wrote it, read from directory, the tested package's, where its
// relative paths start until a chdir moves them, and its paths named against roots. An empty directory leaves a
// relative path as the log wrote it, named by its first two elements.
func measureLog(contents []byte, directory string, roots []namedRoot) LogMeasure {
	measure := LogMeasure{Bytes: uint64(len(contents))}
	tallied := map[string]uint64{}
	// A test reads the same paths again and again, so each is named once.
	prefixes := map[string]string{}
	working := directory
	rest := contents
	for len(rest) > 0 {
		end := bytes.IndexByte(rest, '\n')
		line := rest
		if end >= 0 {
			line, rest = rest[:end], rest[end+1:]
		} else {
			rest = nil
		}
		measure.Lines++
		operation, name, found := strings.Cut(string(line), " ")
		if !found {
			continue
		}
		if operation == "getenv" {
			tallied[variablesPrefix]++
			continue
		}
		if operation != "open" && operation != "stat" && operation != "chdir" {
			continue
		}
		if !filepath.IsAbs(name) && working != "" {
			name = filepath.Join(working, name)
		}
		name = filepath.Clean(name)
		if operation == "chdir" {
			working = name
		}
		prefix, named := prefixes[name]
		if !named {
			prefix = relativePrefix(name)
			if filepath.IsAbs(name) {
				prefix = pathPrefix(name, roots)
			}
			prefixes[name] = prefix
		}
		tallied[prefix]++
	}
	for prefix, lines := range tallied {
		measure.Prefixes = append(measure.Prefixes, LogPrefix{Prefix: prefix, Lines: lines})
	}
	slices.SortFunc(measure.Prefixes, func(first LogPrefix, second LogPrefix) int {
		return cmp.Or(cmp.Compare(second.Lines, first.Lines), strings.Compare(first.Prefix, second.Prefix))
	})
	measure.Prefixes = measure.Prefixes[:min(len(measure.Prefixes), logPrefixesKept)]
	return measure
}

// relativePrefix is a relative path's first two elements, as the log wrote them.
func relativePrefix(path string) string {
	elements := strings.Split(filepath.ToSlash(path), "/")
	return strings.Join(elements[:min(len(elements), prefixDepth)], "/")
}

// writeMeasure writes measure beside the log at logPath (measureSuffix), through a file beside it renamed over it, so
// a measure is either whole or not there.
func writeMeasure(logPath string, measure LogMeasure) error {
	encoded, encodeError := json.Marshal(measure)
	if encodeError != nil {
		return encodeError
	}
	written, createError := os.CreateTemp(filepath.Dir(logPath), filepath.Base(logPath)+".measuring-*")
	if createError != nil {
		return createError
	}
	_, writeError := written.Write(append(encoded, '\n'))
	closeError := written.Close()
	if writeError == nil {
		writeError = closeError
	}
	if writeError == nil {
		writeError = os.Rename(written.Name(), logPath+measureSuffix)
	}
	if writeError != nil {
		// Ignored: the file beside the log is the only thing left, and a stray one measures nothing.
		_ = os.Remove(written.Name())
	}
	return writeError
}

// logDigest is the sha256 of a log's contents in lowercase hex, which a measure names its log by (LogMeasure.Log).
func logDigest(contents []byte) string {
	digest := sha256.Sum256(contents)
	return hex.EncodeToString(digest[:])
}

// measureOf is the measure of the log at logPath, whose contents are as read: the measure TrimLog wrote beside it,
// since the log may be trimmed since, when it names these contents by their size and sha256, or, with none there or
// one naming another log, the
// log itself, which is then as go wrote it, its paths named against roots and its relative paths left as written. A
// measure beside it that doesn't read, or isn't one, is said in Unread, since it may be the one written for this log.
func measureOf(logPath string, contents []byte, roots []namedRoot) LogMeasure {
	encoded, readError := os.ReadFile(logPath + measureSuffix)
	if errors.Is(readError, fs.ErrNotExist) {
		return measureLog(contents, "", roots)
	}
	if readError != nil {
		return LogMeasure{Unread: fmt.Sprintf("its measure %s didn't read: %v", filepath.Base(logPath)+measureSuffix,
			readError)}
	}
	var measure LogMeasure
	decodeError := json.Unmarshal(encoded, &measure)
	if decodeError == nil && (measure.LogBytes != uint64(len(contents)) || measure.Log != logDigest(contents)) {
		return measureLog(contents, "", roots)
	}
	// Every log holds its header line, so a measure of none is no measure, never a log of size zero.
	if decodeError == nil && measure.Lines == 0 {
		decodeError = errors.New("it counts no lines")
	}
	if decodeError != nil {
		return LogMeasure{Unread: fmt.Sprintf("its measure %s isn't one: %v", filepath.Base(logPath)+measureSuffix,
			decodeError)}
	}
	return measure
}
