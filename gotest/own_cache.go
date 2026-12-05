package gotest

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

// OwnCacheEnvironment is environment with its Go cache set to cache alone, for a go command a test starts: any
// `GOCACHE` and `GOCACHEPROG` it holds dropped, then `GOCACHE` naming cache and `GOCACHEPROG` empty. The environment
// it was handed is left as it was.
//
// `GOCACHE` alone doesn't do it. When `GOCACHEPROG` names a cache program, go reads and writes every entry through the
// program and only hands it `GOCACHE` as a directory it may use, so a test that builds into its own cache and then
// reads, trims or counts that directory finds nothing there. A runner that serves a whole run's go commands through a
// cache program sets both, and every test the run starts inherits them. An empty `GOCACHEPROG` is no program: cmd/go
// reads an empty variable as unset, so only a go env file could still name one, and that file is the account's own,
// which a test that wants it gone sets `GOENV` for.
func OwnCacheEnvironment(environment []string, cache string) []string {
	own := make([]string, 0, len(environment)+2)
	for _, entry := range environment {
		if !strings.HasPrefix(entry, "GOCACHE=") && !strings.HasPrefix(entry, "GOCACHEPROG=") {
			own = append(own, entry)
		}
	}
	return append(own, "GOCACHE="+cache, "GOCACHEPROG=")
}

// IsolateCache sets this process's Go cache to a new temporary directory of its own, for this process and every
// process it starts, which inherit it: `GOCACHE` naming the directory and `GOCACHEPROG` empty, as OwnCacheEnvironment
// says why. It is for a TestMain whose tests start go through code that reads the process's environment, which a
// parallel test can't hand an environment of its own: with a cache program inherited, every go command those tests
// start is served through it, or fails when it can't start. It returns the function that removes the directory once
// the tests have run.
func IsolateCache() (func(), error) {
	directory, temporaryDirectoryError := os.MkdirTemp("", "gotest-go-cache-")
	if temporaryDirectoryError != nil {
		return nil, fmt.Errorf("making the tests' Go cache: %w", temporaryDirectoryError)
	}
	if setError := os.Setenv("GOCACHE", directory); setError != nil {
		return nil, fmt.Errorf("pointing `GOCACHE` at the tests' Go cache: %w", setError)
	}
	if setError := os.Setenv("GOCACHEPROG", ""); setError != nil {
		return nil, fmt.Errorf("emptying `GOCACHEPROG` beside the tests' Go cache: %w", setError)
	}
	return func() {
		// Ignored: a temporary directory of this test binary's own, which costs only its space if it outlives the
		// run, and the run's verdict is already decided.
		_ = os.RemoveAll(directory)
	}, nil
}

// SetOwnCache sets the test process's Go cache to cache alone for the rest of the test, `GOCACHE` naming it and
// `GOCACHEPROG` empty, as OwnCacheEnvironment says why, so every go command the test starts with the process's
// environment builds into cache. Like test.Setenv, it can't be called from a parallel test.
func SetOwnCache(test testing.TB, cache string) {
	test.Helper()
	test.Setenv("GOCACHE", cache)
	test.Setenv("GOCACHEPROG", "")
}
