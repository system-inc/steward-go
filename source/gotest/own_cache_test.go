package gotest

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// TestTheEnvironmentHoldsOneCacheOfItsOwn leaves one `GOCACHE` and one `GOCACHEPROG`, its own, last, and the rest of
// the environment as it was, without writing into the slice it was handed.
func TestTheEnvironmentHoldsOneCacheOfItsOwn(t *testing.T) {
	t.Parallel()
	handed := []string{"HOME=/home", "GOCACHE=/caller", "GOCACHEPROG=program", "PATH=/bin"}
	kept := slices.Clone(handed)
	got := OwnCacheEnvironment(handed[:len(handed):len(handed)], "/own")
	want := []string{"HOME=/home", "PATH=/bin", "GOCACHE=/own", "GOCACHEPROG="}
	if !slices.Equal(got, want) {
		t.Errorf("OwnCacheEnvironment gave %q, want %q", got, want)
	}
	if !slices.Equal(handed, kept) {
		t.Errorf("OwnCacheEnvironment changed what it was handed to %q", handed)
	}
}

// expectOwnCache fails the test unless this process's `GOCACHE` is cache and its `GOCACHEPROG` is set and empty, which
// every child it starts inherits.
func expectOwnCache(t *testing.T, cache string) {
	t.Helper()
	if got := os.Getenv("GOCACHE"); got != cache {
		t.Errorf("`GOCACHE` reads %q, want %q", got, cache)
	}
	if program, set := os.LookupEnv("GOCACHEPROG"); !set || program != "" {
		t.Errorf("`GOCACHEPROG` reads %q (set %v), want it set and empty, so no child inherits the program", program, set)
	}
}

// TestAnIsolatedProcessHandsItsChildrenACacheOfItsOwn points the process's `GOCACHE` at a new directory of its own and
// empties its `GOCACHEPROG`, though the process was handed a program, and its remove takes the directory away.
//
// Not parallel: IsolateCache sets the process's own `GOCACHE` and `GOCACHEPROG`, which t.Setenv puts back after.
func TestAnIsolatedProcessHandsItsChildrenACacheOfItsOwn(t *testing.T) {
	handed := t.TempDir()
	t.Setenv("GOCACHE", handed)
	t.Setenv("GOCACHEPROG", filepath.Join(t.TempDir(), "a cache program"))
	remove, isolateError := IsolateCache()
	if isolateError != nil {
		t.Fatal(isolateError)
	}
	isolated := os.Getenv("GOCACHE")
	if isolated == handed {
		t.Fatalf("`GOCACHE` still names the cache the process was handed, %s", handed)
	}
	expectOwnCache(t, isolated)
	if information, statError := os.Stat(isolated); statError != nil || !information.IsDir() {
		t.Errorf("the isolated cache %s isn't a directory: %v", isolated, statError)
	}
	remove()
	if _, statError := os.Stat(isolated); !os.IsNotExist(statError) {
		t.Errorf("the isolated cache %s outlived its remove: %v", isolated, statError)
	}
}

// TestSetOwnCacheSetsTheTestsCacheAlone points the test process's `GOCACHE` at the cache it is handed and empties its
// `GOCACHEPROG`, though the process was handed a program.
//
// Not parallel: SetOwnCache sets the process's own variables through t.Setenv, which a parallel test can't call.
func TestSetOwnCacheSetsTheTestsCacheAlone(t *testing.T) {
	t.Setenv("GOCACHEPROG", filepath.Join(t.TempDir(), "a cache program"))
	cache := t.TempDir()
	SetOwnCache(t, cache)
	expectOwnCache(t, cache)
}
