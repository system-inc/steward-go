package tree

import (
	"crypto/sha256"
	"encoding/hex"
	"path"
	"strings"
	"testing"
	"time"
)

// fixedBlob, fixedTree and fixedCommit are the ids fixedListing names: git's empty blob, its empty tree, and a
// submodule's commit of all f.
const (
	fixedBlob   = "e69de29bb2d1d6434b8b29ae775ad8c2e48c5391"
	fixedTree   = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"
	fixedCommit = "ffffffffffffffffffffffffffffffffffffffff"
)

// fixedListing is a small tree as `git ls-tree -r -t -z --full-tree` lists it: a file at the root, a directory
// holding a file, an executable, a symbolic link and a directory of its own, and a submodule.
var fixedListing = strings.Join([]string{
	"100644 blob " + fixedBlob + "\tgo.mod",
	"040000 tree " + fixedTree + "\tsource",
	"100644 blob " + fixedBlob + "\tsource/a.go",
	"100755 blob " + fixedBlob + "\tsource/run.sh",
	"120000 blob " + fixedBlob + "\tsource/link",
	"040000 tree " + fixedTree + "\tsource/inner",
	"100644 blob " + fixedBlob + "\tsource/inner/b.go",
	"160000 commit " + fixedCommit + "\tmodule",
}, "\x00") + "\x00"

// TestTheSchemesFixedPoints pins the times the scheme gives a handful of inputs, the scheme's name and the time of a
// tree's .git. They are the scheme's fixed points: each is a key in a test cache someone kept, so a change that moves
// any of them reruns every test that cache holds, and changes StampScheme with it.
func TestTheSchemesFixedPoints(t *testing.T) {
	t.Parallel()
	if StampScheme != "files by their blobs, directories by the names and kinds in them" {
		t.Errorf("the scheme is named %q", StampScheme)
	}
	if want := time.Unix(315532800, 0); !GitEntryTime().Equal(want) {
		t.Errorf("a tree's .git is stamped %v, want %v", GitEntryTime(), want)
	}
	objects := map[string]time.Time{
		fixedBlob:   time.Unix(522755651, 910867138),
		fixedTree:   time.Unix(740305465, 292812424),
		fixedCommit: time.Unix(570092415, 709551615),
		"0000000000000000000000000000000000000000":                         time.Unix(315532800, 0),
		"473a0f4c3be8a93681a267e3b1e9a7dcda1185436fe141f7749120a303721813": time.Unix(434940854, 759947228),
	}
	for id, want := range objects {
		got, timeError := ObjectTime(id)
		if timeError != nil {
			t.Errorf("ObjectTime refused %s: %v", id, timeError)
			continue
		}
		if !got.Equal(want) {
			t.Errorf("ObjectTime(%s) is %v, want %v", id, got.UTC().Format(time.RFC3339Nano), want.UTC().Format(time.RFC3339Nano))
		}
	}
	listings := []struct {
		name    string
		listing string
		want    map[string]time.Time
	}{
		{name: "the fixed listing", listing: fixedListing, want: map[string]time.Time{
			".":            time.Unix(782002218, 836284252),
			"source":       time.Unix(617767109, 757021681),
			"source/inner": time.Unix(321394025, 804447770),
		}},
		{name: "an empty listing", listing: "", want: map[string]time.Time{".": time.Unix(410306452, 400149284)}},
	}
	for _, each := range listings {
		got, timesError := DirectoryTimes(each.listing)
		if timesError != nil {
			t.Fatal(timesError)
		}
		if len(got) != len(each.want) {
			t.Errorf("DirectoryTimes of %s gave %d directories, want %d: %v", each.name, len(got), len(each.want), got)
		}
		for directory, wantTime := range each.want {
			if !got[directory].Equal(wantTime) {
				t.Errorf("DirectoryTimes of %s gave %s %v, want %v", each.name, directory, got[directory].UTC().Format(time.RFC3339Nano), wantTime.UTC().Format(time.RFC3339Nano))
			}
		}
	}
}

// TestAnObjectsTimeFollowsItsId gives the same id the same time and ids that differ in their first sixteen bytes
// different times, every one years in the past, out of reach of Go's two-second rule, and refuses a string that isn't
// an object id rather than stamping it.
func TestAnObjectsTimeFollowsItsId(t *testing.T) {
	t.Parallel()
	first, second := strings.Repeat("ab", 20), "ab"+strings.Repeat("cd", 19)
	firstTime, firstError := ObjectTime(first)
	again, againError := ObjectTime(first)
	secondTime, secondError := ObjectTime(second)
	if firstError != nil || againError != nil || secondError != nil {
		t.Fatalf("ObjectTime refused an object id: %v, %v, %v", firstError, againError, secondError)
	}
	if !firstTime.Equal(again) {
		t.Errorf("one id gave %v and %v", firstTime, again)
	}
	if firstTime.Equal(secondTime) {
		t.Errorf("two ids gave one time, %v", firstTime)
	}
	for _, stamped := range []time.Time{firstTime, secondTime} {
		if stamped.Before(GitEntryTime()) || time.Since(stamped) < 365*24*time.Hour {
			t.Errorf("a stamped time %v lies outside 1980 to a year ago", stamped)
		}
	}
	// A sha256 object id is the same hex past its first sixteen bytes, and reads the same way.
	if _, sha256Error := ObjectTime(strings.Repeat("0f", 32)); sha256Error != nil {
		t.Errorf("a sha256 object id was refused: %v", sha256Error)
	}
	for _, refused := range []string{"", "not hex", strings.Repeat("ab", 15)} {
		if _, refusedError := ObjectTime(refused); refusedError == nil {
			t.Errorf("ObjectTime took %q as an object id", refused)
		}
	}
}

// TestADirectorysTimeFollowsTheNamesAndKindsInIt moves a directory's time when an entry is added, removed, renamed or
// written as another kind there, and only that directory's, while an edit to a file beneath it, the order git lists it
// in, or a file's executable bit moves no directory's time, the root's included. A file swapped for another of a new
// name keeps the count of entries, which is all some file systems' directory size says, and still moves the time.
func TestADirectorysTimeFollowsTheNamesAndKindsInIt(t *testing.T) {
	t.Parallel()
	blob := func(name string, id string) string { return "100644 blob " + strings.Repeat(id, 40) + "\t" + name }
	executable := func(name string, id string) string { return "100755 blob " + strings.Repeat(id, 40) + "\t" + name }
	tree := func(name string) string { return "040000 tree " + strings.Repeat("e", 40) + "\t" + name }
	link := func(name string) string { return "120000 blob " + strings.Repeat("f", 40) + "\t" + name }
	timesOf := func(lines ...string) map[string]time.Time {
		t.Helper()
		times, timesError := DirectoryTimes(strings.Join(lines, "\x00") + "\x00")
		if timesError != nil {
			t.Fatal(timesError)
		}
		return times
	}
	before := timesOf(tree("source"), blob("source/a.go", "1"), blob("source/b.go", "2"), blob("go.mod", "3"))
	if len(before) != 2 {
		t.Fatalf("the listing gave times for %d directories, want the root and source: %v", len(before), before)
	}
	for name, listing := range map[string][]string{
		"a file edited":    {tree("source"), blob("source/a.go", "9"), blob("source/b.go", "2"), blob("go.mod", "3")},
		"listed reordered": {blob("go.mod", "3"), tree("source"), blob("source/b.go", "2"), blob("source/a.go", "1")},
		"made executable":  {tree("source"), executable("source/a.go", "1"), blob("source/b.go", "2"), blob("go.mod", "3")},
	} {
		if after := timesOf(listing...); !after["."].Equal(before["."]) || !after["source"].Equal(before["source"]) {
			t.Errorf("%s moved a directory's time: %v, then %v", name, before, after)
		}
	}
	for name, listing := range map[string][]string{
		"a file added":            {tree("source"), blob("source/a.go", "1"), blob("source/b.go", "2"), blob("source/c.go", "4"), blob("go.mod", "3")},
		"a file removed":          {tree("source"), blob("source/a.go", "1"), blob("go.mod", "3")},
		"a file renamed":          {tree("source"), blob("source/a.go", "1"), blob("source/c.go", "2"), blob("go.mod", "3")},
		"a file made a directory": {tree("source"), blob("source/a.go", "1"), tree("source/b.go"), blob("source/b.go/c.go", "2"), blob("go.mod", "3")},
		"a file made a link":      {tree("source"), blob("source/a.go", "1"), link("source/b.go"), blob("go.mod", "3")},
		"a file swapped":          {tree("source"), blob("source/a.go", "1"), blob("source/z.go", "2"), blob("go.mod", "3")},
	} {
		after := timesOf(listing...)
		if after["source"].Equal(before["source"]) {
			t.Errorf("%s in source left its time %v", name, before["source"])
		}
		if !after["."].Equal(before["."]) {
			t.Errorf("%s in source moved the root's time, whose names are the same", name)
		}
	}
}

// TestParseListingReadsEachEntry reads every field of every line in git's order, takes the listing with or without
// its last NUL, and refuses a line that isn't a mode, a type, an id and a path, quoting it.
func TestParseListingReadsEachEntry(t *testing.T) {
	t.Parallel()
	for _, listing := range []string{fixedListing, strings.TrimSuffix(fixedListing, "\x00")} {
		entries, parseError := ParseListing(listing)
		if parseError != nil {
			t.Fatal(parseError)
		}
		if len(entries) != 8 {
			t.Fatalf("read %d entries, want 8: %v", len(entries), entries)
		}
		if want := (Entry{Mode: "160000", Type: "commit", Object: fixedCommit, Path: "module"}); entries[7] != want {
			t.Errorf("the last entry read %+v, want %+v", entries[7], want)
		}
	}
	for _, refused := range []string{"100644 blob " + fixedBlob + " go.mod\x00", "100644 " + fixedBlob + "\tgo.mod\x00"} {
		if _, parseError := ParseListing(refused); parseError == nil || !strings.Contains(parseError.Error(), "go.mod") {
			t.Errorf("ParseListing(%q) answered %v, want a refusal quoting the line", refused, parseError)
		}
	}
	if paths := ParsePaths("a.go\x00source/b c.go\x00"); strings.Join(paths, "|") != "a.go|source/b c.go" {
		t.Errorf("ParsePaths read %q", paths)
	}
}

// TestStampInputIsWhatADirectorysTimeIsDrawnFrom gives, for each directory of fixedListing, the input whose digest
// DirectoryTimes stamps the directory by, from the entries directly in it, in any order.
func TestStampInputIsWhatADirectorysTimeIsDrawnFrom(t *testing.T) {
	t.Parallel()
	entries, parseError := ParseListing(fixedListing)
	if parseError != nil {
		t.Fatal(parseError)
	}
	times, timesError := DirectoryTimes(fixedListing)
	if timesError != nil {
		t.Fatal(timesError)
	}
	held := map[string][]Entry{".": {}}
	for _, entry := range entries {
		parent := path.Dir(entry.Path)
		// Prepended, so the input is shown to sort what it is handed.
		held[parent] = append([]Entry{entry}, held[parent]...)
	}
	for directory, inside := range held {
		digest := sha256.Sum256([]byte(StampInput(inside)))
		stamp, timeError := ObjectTime(hex.EncodeToString(digest[:]))
		if timeError != nil {
			t.Fatal(timeError)
		}
		if !stamp.Equal(times[directory]) {
			t.Errorf("%s's stamp input times it %v, but DirectoryTimes stamps it %v", directory, stamp, times[directory])
		}
	}
	if want := "a.go\x00file\x00" + "inner\x00directory\x00" + "link\x00link\x00" + "run.sh\x00file\x00"; StampInput(
		held["source"]) != want {
		t.Errorf("source's stamp input is %q, want %q", StampInput(held["source"]), want)
	}
}
