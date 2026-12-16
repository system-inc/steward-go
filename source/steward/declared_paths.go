package steward

import (
	"fmt"
	"slices"
	"strings"

	"github.com/system-inc/steward-go/source/report"
)

// The paths a project declares beside its commands (libraries/nexus/source/steward/contract/Commands.md, describe): its
// caches, directories git ignores that hold only what its tools derive and can rebuild, and its secret patterns, naming
// the files that hold secrets. Each list is held to the grammar and the bound a declaration keeps (Report.md,
// Declaration), named once each, so a project whose list a report couldn't hold is refused before anything runs.
// Describe names each list sorted, and refuses a cache the commit it describes tracks, since what git tracks is source,
// and a runner carrying it into another working copy would carry source the commit judged doesn't hold.

// declaredPaths is one list of paths a project declares: what one is called in words, how many a declaration holds,
// its grammar and that grammar in words.
type declaredPaths struct {
	kind    string
	kinds   string
	bound   int
	valid   func(string) bool
	grammar string
}

// installPathGrammar is the install's path grammar in words, as report.IsInstallPath holds a path to it.
const installPathGrammar = "the install's path grammar: relative to the project's root with forward slashes, at most 128 bytes in at most 12 parts, each of letters, digits, `.`, `_` and `-`, never `.` or `..`"

var (
	cachesList = declaredPaths{
		kind:    "cache",
		kinds:   "caches",
		bound:   report.CachesBound,
		valid:   report.IsInstallPath,
		grammar: installPathGrammar,
	}
	secretsList = declaredPaths{
		kind:    "secret pattern",
		kinds:   "secret patterns",
		bound:   report.SecretsBound,
		valid:   report.IsSecretPattern,
		grammar: installPathGrammar + ", a part also holding `*` for any run of characters within it, or standing as `**` alone for any number of parts",
	}
)

// problem refuses a list a declaration couldn't hold: more than its bound, one outside its grammar, or one named twice,
// naming the first that breaks it. Nil when the list reads.
func (list declaredPaths) problem(given []string) error {
	if len(given) > list.bound {
		return fmt.Errorf("the project declares %d %s, and a declaration holds at most %d", len(given), list.kinds, list.bound)
	}
	seen := map[string]bool{}
	for _, path := range given {
		if !list.valid(path) {
			// A path outside the grammar may be any text, so it is quoted and only its start is named.
			return fmt.Errorf("the project's %s %q is outside %s", list.kind, firstRunes(path, 160), list.grammar)
		}
		if seen[path] {
			return fmt.Errorf("the project declares the %s %s twice, and a declaration names each once", list.kind, path)
		}
		seen[path] = true
	}
	return nil
}

// firstRunes is text cut to its first count characters.
func firstRunes(text string, count int) string {
	runes := []rune(text)
	if len(runes) <= count {
		return text
	}
	return string(runes[:count])
}

// cachesProblem refuses the project's caches when a declaration couldn't hold them, nil when they read. A cache is
// never git's own directory or inside it, which the path grammar alone would allow: a runner carrying .git between
// working copies would carry one repository's history and index into another's.
func cachesProblem(caches []string) error {
	for _, cache := range caches {
		if first, _, _ := strings.Cut(cache, "/"); first == ".git" {
			return fmt.Errorf("the cache %s is git's own directory or inside it, which is never a cache: a runner carrying it would carry one working copy's history and index into another's", cache)
		}
	}
	return cachesList.problem(caches)
}

// secretsProblem refuses the project's secret patterns when a declaration couldn't hold them, nil when they read.
func secretsProblem(secrets []string) error {
	return secretsList.problem(secrets)
}

// sortedDeclaredPaths is a declared list as a declaration holds it, sorted by code points, the order a reader holds it
// to. Go compares strings byte by byte, which for UTF-8 is code point order.
func sortedDeclaredPaths(paths []string) []string {
	sorted := slices.Clone(paths)
	slices.Sort(sorted)
	return sorted
}

// trackedCachesProblem refuses a declared cache the commit describe describes tracks, read from that commit's tree in
// git's own objects, as the install's pins are (installGitModules): a cache git tracks would carry source between
// working copies. It names the first tracked one in caches' order, and is nil when the commit tracks none. With no
// commit or no history to read, it is refused, naming what the run needs, since a cache never shown to be untracked is
// never declared; STEWARD_GIT_REPOSITORY's lacking the commit holds the run, NotNow, as a change's copy is held.
func trackedCachesProblem(caches []string, source InstallSource) error {
	if len(caches) == 0 {
		return nil
	}
	if source.GitDirectory == "" {
		return fmt.Errorf(
			"the caches are checked against the commit described, in %s's repository or the checkout's own git directory, and there is neither: hand %s",
			VariableGitRepository, VariableGitRepository,
		)
	}
	if source.Commit == nil {
		return fmt.Errorf(
			"the run names no commit to check the caches against: %s and %s are unset, and the checkout's HEAD can't be read",
			VariableChangeCommit, VariableBaseCommit,
		)
	}
	history := "the checkout's history"
	if source.FromHistory {
		history = VariableGitRepository
	}
	if _, failure := openGitDirectory(source.GitDirectory); failure != nil {
		return fmt.Errorf("the history can't be read from %s: %w", history, failure)
	}
	store := newObjectStore(source.GitDirectory)
	if source.FromHistory {
		if behind := historyBehind(store, "the described commit", *source.Commit); behind != nil {
			return behind
		}
	}
	commit, failure := store.readCommit(*source.Commit)
	if failure != nil {
		return fmt.Errorf("the described commit %s can't be read from %s: %w", *source.Commit, history, failure)
	}
	for _, cache := range caches {
		_, tracked, failure := store.entryAt(commit.tree, cache)
		if failure != nil {
			return fmt.Errorf("the commit %s's tree can't be read at the cache %s: %w", *source.Commit, cache, failure)
		}
		if tracked {
			return fmt.Errorf("the cache %s is tracked by git at the commit %s, and a cache holds only what git ignores", cache, *source.Commit)
		}
	}
	return nil
}
