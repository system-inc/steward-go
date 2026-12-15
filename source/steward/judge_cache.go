package steward

import (
	"errors"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// goRunWork is the name of the directory `go run` builds a program in under the temporary directory, `go-build`
// followed by digits, holding each build action's directory and, in the one that links, the program in `exe`.
var goRunWork = regexp.MustCompile(`^go-build[0-9]+$`)

// judgeCacheProblem refuses a steward built from the base whose own program may have been built from a cache a step's
// code can write (libraries/nexus/source/steward/contract/Commands.md, The entry): the entry builds the judge cold, or
// from a cache written only by Warm, ReleaseCandidate and Integrated, never from one a step's code can write. Go
// decides what a build reads from its cache by each action's id and never checks a cached output again, so a planted
// entry in a cache a change's code writes would become the judge. What the steward can see of its own build is where
// its program lies: `go run` builds it in a `go-build` directory of its own from go's build cache, the one the box's go
// uses for everything, which the code a step runs can write, so a program started there is refused. The entry builds
// with `go build` into scratch, with `GOCACHE` a fresh directory of its own. A steward built from the change is the
// change's code already, and is never refused for this. executable is the steward's own program, as
// Environment.Executable holds it; empty reads none. The answer names `go run` and how the entry builds, or nil.
func judgeCacheProblem(builtFrom BuiltFrom, executable string) error {
	if builtFrom != BuiltFromBase || !startedByGoRun(executable) {
		return nil
	}
	return errors.New("this steward is built from the base and was started by go run, which builds it from go's " +
		"build cache, a cache a step's code can write; the entry builds it with go build into scratch, with " +
		"GOCACHE a fresh directory of its own")
}

// startedByGoRun says whether executable lies where `go run` builds a program: in an `exe` directory below a
// `go-build` directory of digits, as in `/tmp/go-build1422259703/b001/exe/steward`.
func startedByGoRun(executable string) bool {
	if executable == "" {
		return false
	}
	segments := strings.Split(filepath.ToSlash(filepath.Clean(executable)), "/")
	if len(segments) < 3 || segments[len(segments)-2] != "exe" {
		return false
	}
	return slices.ContainsFunc(segments[:len(segments)-2], goRunWork.MatchString)
}
