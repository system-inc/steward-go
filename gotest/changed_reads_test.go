package gotest

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestLaidTreeObjectsKeysEachPathByItsObject reads a recursive listing, a submodule's gitlink among its entries, into
// each path's mode, type and object as git lists them, and refuses a line that isn't one.
func TestLaidTreeObjectsKeysEachPathByItsObject(t *testing.T) {
	t.Parallel()
	listing := "040000 tree " + strings.Repeat("a", 40) + "\tsource\x00" +
		"100644 blob " + strings.Repeat("b", 40) + "\tsource/a b.go\x00" +
		"160000 commit " + strings.Repeat("c", 40) + "\tvendored\x00"
	objects, objectsError := LaidTreeObjects(listing)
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
	if _, refusal := LaidTreeObjects("100644 blob\tgo.mod\x00"); refusal == nil {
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
		logHeaderLine, "chdir ..", logHeaderLine, "open data.txt", "stat .", "stat ../vendored", "open data.txt",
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
		}, []string{logHeaderLine, "stat ."}, []string{}},
		{"a directory opened, a subdirectory's names moved", &RerunRecord{Tree: last}, now,
			[]string{logHeaderLine, "open .."}, []string{"."}},
		{"the same directory opened", &RerunRecord{Tree: last}, now, []string{logHeaderLine, "open ."},
			[]string{"package"}},
		{"an absolute path in the tree after a chdir", &RerunRecord{Tree: last}, now,
			[]string{logHeaderLine, "chdir /", "open " + filepath.Join(directory, "data.txt"), "stat package"},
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
	resolvedRoot := filepath.Join(resolvedTemporaryDirectory(t), "laid")
	makeDirectories(t, resolvedRoot)
	linkedRoot := filepath.Join(filepath.Dir(resolvedRoot), "link")
	if linkError := os.Symlink(resolvedRoot, linkedRoot); linkError != nil {
		t.Fatal(linkError)
	}
	said := ReadsChanged([]string{logHeaderLine, "open " + filepath.Join(resolvedRoot, "a.txt")},
		filepath.Join(linkedRoot, "package"), linkedRoot, map[string]string{"a.txt": "100644 blob one"},
		map[string]string{"a.txt": "100644 blob two"})
	if !slices.Equal(said, []string{"a.txt"}) {
		t.Errorf("a read through the resolved root named %q, want a.txt", said)
	}
}
