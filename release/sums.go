package release

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// SumsFileName is the checksum list a release ships. Its name and its lines are `shasum -a 256`'s, so it is checked
// with a command every machine already has rather than with a tool of the project's, which would be one more thing to
// trust before trusting the binary.
const SumsFileName = "SHA256SUMS"

// Sum is one line of a SHA256SUMS: a file's sha256 in lowercase hex, and its path from the list's directory with
// forward slashes.
type Sum struct {
	Sha256 string
	Path   string
}

// sumLine is one line of a SHA256SUMS: 64 lowercase hex digits, two spaces, and a path.
var sumLine = regexp.MustCompile(`^([0-9a-f]{64})  (.+)$`)

// Sums hashes files, paths relative to directory with forward slashes, into a SHA256SUMS: a line for each, `<hex>
// <path>`, sorted by path byte by byte, so the list reads the same from every machine that builds it and checks with
// `shasum -a 256 -c` from directory. A file that isn't a regular file is refused, since hashing what a link points at
// would vouch for a file outside what ships.
func Sums(directory string, files []string) ([]byte, error) {
	if len(files) == 0 {
		return nil, fmt.Errorf("release: there are no files to sum")
	}
	sums := []Sum{}
	for _, file := range files {
		if !isRelative(file) {
			return nil, fmt.Errorf("release: a summed file's path is relative, with forward slashes and no . or .. segment, and was given %q", file)
		}
		digest, failure := sha256File(filepath.Join(directory, filepath.FromSlash(file)))
		if failure != nil {
			return nil, failure
		}
		sums = append(sums, Sum{Sha256: digest, Path: file})
	}
	return FormatSums(sums)
}

// FormatSums writes sums as a SHA256SUMS, sorted by path byte by byte. Two lines naming one path are refused.
func FormatSums(sums []Sum) ([]byte, error) {
	sorted := slices.Clone(sums)
	slices.SortFunc(sorted, func(first Sum, second Sum) int { return strings.Compare(first.Path, second.Path) })
	var text bytes.Buffer
	for index, sum := range sorted {
		if index > 0 && sorted[index-1].Path == sum.Path {
			return nil, fmt.Errorf("release: %s is summed twice", sum.Path)
		}
		if !sumLine.MatchString(sum.Sha256 + "  " + sum.Path) {
			return nil, fmt.Errorf("release: %q is no sha256 of %s", sum.Sha256, sum.Path)
		}
		text.WriteString(sum.Sha256 + "  " + sum.Path + "\n")
	}
	return text.Bytes(), nil
}

// ParseSums reads a SHA256SUMS strictly: every line a sum, ended by a newline, its paths in order and each once. A list
// any other tool wrote differently is refused, since what is compared byte for byte must read one way.
func ParseSums(content []byte) ([]Sum, error) {
	text := string(content)
	if text == "" {
		return nil, fmt.Errorf("the SHA256SUMS is empty")
	}
	if !strings.HasSuffix(text, "\n") {
		return nil, fmt.Errorf("the SHA256SUMS doesn't end with a newline")
	}
	sums := []Sum{}
	for index, line := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		matched := sumLine.FindStringSubmatch(line)
		if matched == nil {
			return nil, fmt.Errorf("line %d of the SHA256SUMS, %q, isn't 64 lowercase hex digits, two spaces and a path", index+1, line)
		}
		sum := Sum{Sha256: matched[1], Path: matched[2]}
		if len(sums) > 0 && strings.Compare(sums[len(sums)-1].Path, sum.Path) >= 0 {
			return nil, fmt.Errorf("line %d of the SHA256SUMS names %s out of order, or twice", index+1, sum.Path)
		}
		sums = append(sums, sum)
	}
	return sums, nil
}

// SumsDiffer says how two SHA256SUMS differ, a line for each path that one holds and the other doesn't or that they
// sum differently, in path order; nil when they are the same byte for byte. A list that doesn't read is said whole.
func SumsDiffer(expected []byte, actual []byte) []string {
	if bytes.Equal(expected, actual) {
		return nil
	}
	expectedSums, expectedFailure := ParseSums(expected)
	actualSums, actualFailure := ParseSums(actual)
	switch {
	case expectedFailure != nil:
		return []string{"the expected sums don't read: " + expectedFailure.Error()}
	case actualFailure != nil:
		return []string{"the built sums don't read: " + actualFailure.Error()}
	}
	byPath := func(sums []Sum) map[string]string {
		paths := map[string]string{}
		for _, sum := range sums {
			paths[sum.Path] = sum.Sha256
		}
		return paths
	}
	expectedPaths, actualPaths := byPath(expectedSums), byPath(actualSums)
	paths := []string{}
	for _, sums := range [][]Sum{expectedSums, actualSums} {
		for _, sum := range sums {
			if !slices.Contains(paths, sum.Path) {
				paths = append(paths, sum.Path)
			}
		}
	}
	slices.Sort(paths)
	lines := []string{}
	for _, entryPath := range paths {
		wanted, expectedHolds := expectedPaths[entryPath]
		built, actualHolds := actualPaths[entryPath]
		switch {
		case !expectedHolds:
			lines = append(lines, entryPath+" was built, and the expected sums don't name it")
		case !actualHolds:
			lines = append(lines, entryPath+" is expected, and wasn't built")
		case wanted != built:
			lines = append(lines, fmt.Sprintf("%s is expected as %s and was built as %s", entryPath, wanted, built))
		}
	}
	if len(lines) == 0 {
		lines = append(lines, "the two lists name the same sums, and differ in their bytes")
	}
	return lines
}

// CheckSums checks each file a SHA256SUMS names, from directory, against its sum, and answers a line for each that is
// missing or differs, nil when every one matches: what `shasum -a 256 -c` checks.
func CheckSums(directory string, content []byte) ([]string, error) {
	sums, failure := ParseSums(content)
	if failure != nil {
		return nil, failure
	}
	differing := []string{}
	for _, sum := range sums {
		if !isRelative(sum.Path) {
			differing = append(differing, sum.Path+" isn't a path inside the list's directory")
			continue
		}
		digest, failure := sha256File(filepath.Join(directory, filepath.FromSlash(sum.Path)))
		switch {
		case failure != nil:
			differing = append(differing, sum.Path+" can't be read: "+failure.Error())
		case digest != sum.Sha256:
			differing = append(differing, fmt.Sprintf("%s is %s, and the list sums it as %s", sum.Path, digest, sum.Sha256))
		}
	}
	if len(differing) == 0 {
		return nil, nil
	}
	return differing, nil
}

// sha256File is a regular file's sha256 in lowercase hex, the spelling `shasum` prints and compares.
func sha256File(path string) (string, error) {
	information, failure := os.Lstat(path)
	if failure != nil {
		return "", fmt.Errorf("reading %s to sum it: %w", filepath.Base(path), unwrapPath(failure))
	}
	if !information.Mode().IsRegular() {
		return "", fmt.Errorf("%s isn't a regular file, so its sum wouldn't describe what ships", filepath.Base(path))
	}
	file, failure := os.Open(path)
	if failure != nil {
		return "", fmt.Errorf("opening %s to sum it: %w", filepath.Base(path), unwrapPath(failure))
	}
	defer file.Close() // Ignored: the file was only read, so a failed close loses nothing.
	hash := sha256.New()
	if _, failure := io.Copy(hash, file); failure != nil {
		return "", fmt.Errorf("reading %s to sum it: %w", filepath.Base(path), unwrapPath(failure))
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

// isRelative says whether a path is relative, with forward slashes and no empty, . or .. segment.
func isRelative(path string) bool {
	if path == "" || strings.HasPrefix(path, "/") || strings.Contains(path, `\`) || (len(path) >= 2 && path[1] == ':') {
		return false
	}
	for segment := range strings.SplitSeq(path, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return false
		}
	}
	return true
}

// unwrapPath keeps a file error's cause and drops its path, which is the machine's own.
func unwrapPath(failure error) error {
	var pathError *os.PathError
	if errors.As(failure, &pathError) {
		return pathError.Err
	}
	return failure
}
