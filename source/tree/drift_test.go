package tree

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestOffTheStampNamesWhatMoved names nothing on a tree just stamped but what the stamp left alone, then names every
// path written since: a file the tree doesn't track, a directory it doesn't track once with nothing beneath it, a
// tracked file whose time moved, and the root they were written in. It passes over the symbolic link, the submodule's
// checkout and what lies inside .git.
func TestOffTheStampNamesWhatMoved(t *testing.T) {
	t.Parallel()
	tree := writeFixedTree(t)
	if stampError := StampListing(tree, fixedListing, []string{"source/a.go"}); stampError != nil {
		t.Fatal(stampError)
	}
	stampedOff := func() []string {
		t.Helper()
		fake := &fakeGit{answers: map[string]fakeAnswer{"ls-tree": {output: fixedListing}}}
		off, offError := OffTheStamp(tree, fake.git)
		if offError != nil {
			t.Fatal(offError)
		}
		return off
	}
	moved := func(name string) string {
		t.Helper()
		return "moved " + name + " " + modified(t, tree, name).UTC().Format(time.RFC3339Nano)
	}
	if got, want := stampedOff(), []string{"untracked scratch.txt", moved("source/a.go")}; !slices.Equal(got, want) {
		t.Errorf("just stamped, the tree is off the stamp at\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	for _, name := range []string{"build/out/binary", "module/written.txt"} {
		place := filepath.Join(tree, filepath.FromSlash(name))
		if makeError := os.MkdirAll(filepath.Dir(place), 0o755); makeError != nil {
			t.Fatal(makeError)
		}
		if writeError := os.WriteFile(place, nil, 0o644); writeError != nil {
			t.Fatal(writeError)
		}
	}
	aMinuteAgo := time.Now().Add(-time.Minute)
	if changeError := os.Chtimes(filepath.Join(tree, "go.mod"), aMinuteAgo, aMinuteAgo); changeError != nil {
		t.Fatal(changeError)
	}
	want := []string{moved("."), "untracked build/", moved("go.mod"), "untracked scratch.txt", moved("source/a.go")}
	if got := stampedOff(); !slices.Equal(got, want) {
		t.Errorf("written since, the tree is off the stamp at\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
