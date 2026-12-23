package gotest

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestTreeObjectsKeysEachPathByItsObject reads a recursive listing, a submodule's gitlink among its entries, into
// each path's mode, type and object as git lists them, and refuses a line that isn't one.
func TestTreeObjectsKeysEachPathByItsObject(t *testing.T) {
	t.Parallel()
	listing := "040000 tree " + strings.Repeat("a", 40) + "\tsource\x00" +
		"100644 blob " + strings.Repeat("b", 40) + "\tsource/a b.go\x00" +
		"160000 commit " + strings.Repeat("c", 40) + "\tvendored\x00"
	objects, objectsError := TreeObjects(listing)
	if objectsError != nil {
		t.Fatal(objectsError)
	}
	want := map[string]string{
		"source":        "040000 tree " + strings.Repeat("a", 40),
		"source/a b.go": "100644 blob " + strings.Repeat("b", 40),
		"vendored":      "160000 commit " + strings.Repeat("c", 40),
	}
	if !maps.Equal(objects, want) {
		t.Errorf("the objects are %q, want %q", objects, want)
	}
	if _, refusal := TreeObjects("100644 blob\tgo.mod\x00"); refusal == nil {
		t.Error("a line with no object was read")
	}
}

// TestAReadIsNamedAsGoTestsKeyReadsIt names what a rerun's log read that moved: nothing against a record with no
// tree or with no tree read this run; a file by its blob, named once though it was read twice; a directory's stat by
// the names in it, as the stamp times it, so one entry renamed moves it and an entry's content changed doesn't; a
// directory opened by its entries, a subdirectory by the names in it; a submodule's gitlink moved, which the stat of
// its checkout never reads; every log starting again from the package's directory, whatever a log before it changed
// to; and nothing outside the tree.
func TestAReadIsNamedAsGoTestsKeyReadsIt(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	directory := filepath.Join(root, "package")
	last := map[string]string{
		"package":            "040000 tree a",
		"package/data.txt":   "100644 blob one",
		"package/renamed.go": "100644 blob same",
		"vendored":           "160000 commit pin-one",
	}
	now := map[string]string{
		"package":          "040000 tree b",
		"package/data.txt": "100644 blob two",
		"package/named.go": "100644 blob same",
		"vendored":         "160000 commit pin-two",
	}
	log := []string{
		LogHeaderLine, "chdir ..", LogHeaderLine, "open data.txt", "stat .", "stat ../vendored", "open data.txt",
		"open /etc/hosts", "getenv HOME",
	}
	for _, row := range []struct {
		name string
		last *RerunRecord
		now  map[string]string
		log  []string
		want []string
	}{
		{"no record", nil, now, log, nil},
		{"a record with no tree", &RerunRecord{}, now, log, nil},
		{"no tree read this run", &RerunRecord{Tree: last}, nil, log, nil},
		{"a statted directory, one entry renamed", &RerunRecord{Tree: last}, now, log,
			[]string{"package/data.txt", "package"}},
		{"a statted directory, one entry's content changed", &RerunRecord{Tree: last}, map[string]string{
			"package": "040000 tree c", "package/data.txt": "100644 blob two", "package/renamed.go": "100644 blob same",
			"vendored": "160000 commit pin-one",
		}, []string{LogHeaderLine, "stat ."}, []string{}},
		{"a directory opened, a subdirectory's names moved", &RerunRecord{Tree: last}, now,
			[]string{LogHeaderLine, "open .."}, []string{"."}},
		{"the same directory opened", &RerunRecord{Tree: last}, now, []string{LogHeaderLine, "open ."},
			[]string{"package"}},
		{"an absolute path in the tree after a chdir", &RerunRecord{Tree: last}, now,
			[]string{LogHeaderLine, "chdir /", "open " + filepath.Join(directory, "data.txt"), "stat package"},
			[]string{"package/data.txt"}},
	} {
		if said := readsNamed(row.log, directory, root, row.last, row.now); !slices.Equal(said, row.want) {
			t.Errorf("%s: named %q, want %q", row.name, said, row.want)
		}
	}
}

// TestAReadThroughALinkedRootIsNamed names a path the log spells through the tree's root with its links followed, as
// a test that resolved its directory logs it, the root handed as the link.
func TestAReadThroughALinkedRootIsNamed(t *testing.T) {
	t.Parallel()
	resolvedRoot := filepath.Join(resolvedTemporaryDirectory(t), "tree")
	makeDirectories(t, resolvedRoot)
	linkedRoot := filepath.Join(filepath.Dir(resolvedRoot), "link")
	if linkError := os.Symlink(resolvedRoot, linkedRoot); linkError != nil {
		t.Fatal(linkError)
	}
	said := ReadsChanged([]string{LogHeaderLine, "open " + filepath.Join(resolvedRoot, "a.txt")},
		filepath.Join(linkedRoot, "package"), linkedRoot, map[string]string{"a.txt": "100644 blob one"},
		map[string]string{"a.txt": "100644 blob two"})
	if !slices.Equal(said, []string{"a.txt"}) {
		t.Errorf("a read through the resolved root named %q, want a.txt", said)
	}
}

// TestTreeReadsNamesEachReadInTheTree names each open and stat a log holds in the tree, in the log's order and each
// time it is read: a relative path from the package's directory and from each chdir after it, an absolute path
// through the root as handed or with its links followed, and every log starting from the package's directory again
// at its header line. A read outside the tree, a variable, a chdir and a line that names no path aren't named.
func TestTreeReadsNamesEachReadInTheTree(test *testing.T) {
	test.Parallel()
	resolvedRoot := filepath.Join(resolvedTemporaryDirectory(test), "tree")
	makeDirectories(test, resolvedRoot)
	linkedRoot := filepath.Join(filepath.Dir(resolvedRoot), "link")
	if linkError := os.Symlink(resolvedRoot, linkedRoot); linkError != nil {
		test.Fatal(linkError)
	}
	log := []string{
		LogHeaderLine, "open data.txt", "stat .", "getenv HOME", "open /etc/hosts", "chdir ..", "stat go.mod",
		"open .", "chdir /", "open " + filepath.Join(resolvedRoot, "internal"), "stat ..", LogHeaderLine,
		"stat ../vendored", "open data.txt", "chdir",
	}
	want := []TreeRead{
		{Kind: "open", Path: "package/data.txt", Line: "open data.txt"}, {Kind: "stat", Path: "package", Line: "stat ."},
		{Kind: "stat", Path: "go.mod", Line: "stat go.mod"}, {Kind: "open", Path: ".", Line: "open ."},
		{Kind: "open", Path: "internal", Line: "open " + filepath.Join(resolvedRoot, "internal")},
		{Kind: "stat", Path: "vendored", Line: "stat ../vendored"}, {Kind: "open", Path: "package/data.txt", Line: "open data.txt"},
	}
	if reads := TreeReads(log, filepath.Join(linkedRoot, "package"), linkedRoot); !slices.Equal(reads, want) {
		test.Errorf("the reads are %+v, want %+v", reads, want)
	}
	if reads := TreeReads(nil, filepath.Join(linkedRoot, "package"), linkedRoot); len(reads) != 0 {
		test.Errorf("no log read %+v", reads)
	}
}
