package release

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// sumsFixture writes each file under a fresh directory, making the directories it goes in, and answers the directory.
func sumsFixture(t *testing.T, files map[string]string) string {
	t.Helper()
	directory := t.TempDir()
	for file, content := range files {
		path := filepath.Join(directory, filepath.FromSlash(file))
		if failure := os.MkdirAll(filepath.Dir(path), 0o755); failure != nil {
			t.Fatal(failure)
		}
		if failure := os.WriteFile(path, []byte(content), 0o644); failure != nil {
			t.Fatal(failure)
		}
	}
	return directory
}

// sha256Hex is content's sha256 as a SHA256SUMS spells it, worked out here apart from the code under test.
func sha256Hex(content string) string {
	digest := sha256.Sum256([]byte(content))
	return hex.EncodeToString(digest[:])
}

// sumsFixtureFiles are paths whose byte order differs from a case-folding or natural sort: a capital sorts before
// every small letter, so Beta comes before alpha, and . sorts before /, so alpha.txt comes before alpha/one. No two
// differ only in case, since a Mac's file system would take them for one.
var sumsFixtureFiles = map[string]string{
	"zeta":      "the last\n",
	"alpha/one": "one\n",
	"Beta":      "a capital\n",
	"alpha.txt": "a dot\n",
}

func TestSumsSortsByPathByteByByte(t *testing.T) {
	directory := sumsFixture(t, sumsFixtureFiles)
	want := ""
	for _, file := range []string{"Beta", "alpha.txt", "alpha/one", "zeta"} {
		want += sha256Hex(sumsFixtureFiles[file]) + "  " + file + "\n"
	}
	// Every order the files could be handed in makes the same list, since a second builder lists its files its own way.
	for _, order := range [][]string{
		{"zeta", "alpha/one", "Beta", "alpha.txt"},
		{"alpha/one", "alpha.txt", "zeta", "Beta"},
		{"Beta", "alpha.txt", "alpha/one", "zeta"},
	} {
		sums, failure := Sums(directory, order)
		if failure != nil {
			t.Fatalf("Sums of %v: %v", order, failure)
		}
		if string(sums) != want {
			t.Errorf("Sums of %v wrote\n%s\nwant\n%s", order, sums, want)
		}
	}
}

func TestSumsRefusesWhatItCantVouchFor(t *testing.T) {
	directory := sumsFixture(t, map[string]string{"inside/binary": "a binary\n"})
	if failure := os.Symlink(filepath.Join(directory, "inside", "binary"), filepath.Join(directory, "link")); failure != nil {
		t.Fatal(failure)
	}
	for _, refused := range []struct {
		name  string
		files []string
		want  string
	}{
		{"no files", nil, "there are no files to sum"},
		{"an empty list", []string{}, "there are no files to sum"},
		{"a path climbing out", []string{"../outside"}, "no . or .. segment"},
		{"a path climbing out from inside", []string{"inside/../inside/binary"}, "no . or .. segment"},
		{"a path from the root", []string{"/inside/binary"}, "no . or .. segment"},
		{"a symbolic link", []string{"link"}, "link isn't a regular file"},
		{"a file that isn't there", []string{"inside/missing"}, "reading missing to sum it"},
	} {
		sums, failure := Sums(directory, refused.files)
		if failure == nil || !strings.Contains(failure.Error(), refused.want) {
			t.Errorf("Sums of %s answered %q and %v, want an error saying %q", refused.name, sums, failure, refused.want)
		}
	}
}

func TestFormatSumsRefusesAPathTwice(t *testing.T) {
	sums := []Sum{
		{Sha256: sha256Hex("one"), Path: "tool"},
		{Sha256: sha256Hex("other"), Path: "another"},
		{Sha256: sha256Hex("two"), Path: "tool"},
	}
	if text, failure := FormatSums(sums); failure == nil || !strings.Contains(failure.Error(), "tool is summed twice") {
		t.Errorf("FormatSums of a path twice answered %q and %v, want it refused", text, failure)
	}
	if text, failure := FormatSums([]Sum{{Sha256: strings.ToUpper(sha256Hex("one")), Path: "tool"}}); failure == nil {
		t.Errorf("FormatSums of a sum in capitals answered %q, want it refused, since shasum writes small letters", text)
	}
}

func TestParseSumsReadsOnlyTheStrictForm(t *testing.T) {
	first, second := sha256Hex("first"), sha256Hex("second")
	good := first + "  a\n" + second + "  b/c\n"
	sums, failure := ParseSums([]byte(good))
	if failure != nil {
		t.Fatalf("ParseSums of a good list: %v", failure)
	}
	if want := []Sum{{Sha256: first, Path: "a"}, {Sha256: second, Path: "b/c"}}; !slices.Equal(sums, want) {
		t.Errorf("ParseSums read %v, want %v", sums, want)
	}
	for _, refused := range []struct {
		name    string
		content string
		want    string
	}{
		{"an empty list", "", "is empty"},
		{"no last newline", strings.TrimSuffix(good, "\n"), "doesn't end with a newline"},
		{"one space", first + " a\n", "line 1"},
		{"a sum in capitals", strings.ToUpper(first) + "  a\n", "line 1"},
		{"a short sum", first[1:] + "  a\n", "line 1"},
		{"a blank line", first + "  a\n\n", "line 2"},
		{"paths out of order", second + "  b/c\n" + first + "  a\n", "line 2 of the SHA256SUMS names a out of order"},
		{"a path twice", first + "  a\n" + second + "  a\n", "line 2 of the SHA256SUMS names a out of order, or twice"},
	} {
		if sums, failure := ParseSums([]byte(refused.content)); failure == nil || !strings.Contains(failure.Error(), refused.want) {
			t.Errorf("ParseSums of %s answered %v and %v, want an error saying %q", refused.name, sums, failure, refused.want)
		}
	}
}

func TestSumsDifferNamesEachPathThatDiffers(t *testing.T) {
	first, second, third := sha256Hex("first"), sha256Hex("second"), sha256Hex("third")
	expected := first + "  a\n" + second + "  b\n" + third + "  c\n"
	if lines := SumsDiffer([]byte(expected), []byte(expected)); lines != nil {
		t.Errorf("SumsDiffer of equal lists answered %v, want nil", lines)
	}
	actual := third + "  b\n" + third + "  c\n" + first + "  d\n"
	want := []string{
		"a is expected, and wasn't built",
		"b is expected as " + second + " and was built as " + third,
		"d was built, and the expected sums don't name it",
	}
	if lines := SumsDiffer([]byte(expected), []byte(actual)); !slices.Equal(lines, want) {
		t.Errorf("SumsDiffer answered\n%s\nwant\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
	if lines := SumsDiffer([]byte("not a list\n"), []byte(actual)); len(lines) != 1 || !strings.HasPrefix(lines[0], "the expected sums don't read") {
		t.Errorf("SumsDiffer of an expected list that doesn't read answered %v, want it said whole", lines)
	}
	if lines := SumsDiffer([]byte(expected), []byte("")); len(lines) != 1 || !strings.HasPrefix(lines[0], "the built sums don't read") {
		t.Errorf("SumsDiffer of a built list that doesn't read answered %v, want it said whole", lines)
	}
}

func TestCheckSumsFindsAFlippedByteAndAMissingFile(t *testing.T) {
	directory := sumsFixture(t, sumsFixtureFiles)
	sums, failure := Sums(directory, []string{"zeta", "alpha/one", "Beta", "alpha.txt"})
	if failure != nil {
		t.Fatal(failure)
	}
	if differing, failure := CheckSums(directory, sums); failure != nil || differing != nil {
		t.Fatalf("CheckSums of the files just summed answered %v and %v, want nil", differing, failure)
	}

	flipped := []byte(sumsFixtureFiles["alpha.txt"])
	flipped[0] ^= 1
	if failure := os.WriteFile(filepath.Join(directory, "alpha.txt"), flipped, 0o644); failure != nil {
		t.Fatal(failure)
	}
	if failure := os.Remove(filepath.Join(directory, "zeta")); failure != nil {
		t.Fatal(failure)
	}
	differing, failure := CheckSums(directory, sums)
	if failure != nil {
		t.Fatal(failure)
	}
	want := []string{
		"alpha.txt is " + sha256Hex(string(flipped)) + ", and the list sums it as " + sha256Hex(sumsFixtureFiles["alpha.txt"]),
		"zeta can't be read: reading zeta to sum it: no such file or directory",
	}
	if !slices.Equal(differing, want) {
		t.Errorf("CheckSums answered\n%s\nwant\n%s", strings.Join(differing, "\n"), strings.Join(want, "\n"))
	}

	// A list naming a path outside its directory is never followed there.
	climbing := []byte(sha256Hex("outside") + "  ../outside\n")
	if differing, failure := CheckSums(directory, climbing); failure != nil || len(differing) != 1 || !strings.Contains(differing[0], "isn't a path inside the list's directory") {
		t.Errorf("CheckSums of a path climbing out answered %v and %v, want it named", differing, failure)
	}
	if _, failure := CheckSums(directory, []byte("")); failure == nil {
		t.Error("CheckSums of an empty list answered no error, want the list refused")
	}
}
