package entry

import "time"

// Options shape how Problems runs the entry. The zero value runs it as a runner would on this machine.
type Options struct {
	// Entry is the entry's path relative to the root, with forward slashes, which each run starts as `./<entry>`.
	// Empty is `steward`, the file the contract names; another is for a repository whose root can't hold that file.
	Entry string
	// RunBound is the longest one run of the entry may take, building included, before it is stopped. Zero is two
	// minutes.
	RunBound time.Duration
	// TemporaryDirectory is where the check makes its scratch, which each run's `TMPDIR` names; it must lie outside
	// the tree. Empty is the system's temporary directory.
	TemporaryDirectory string
	// SkipPaths are paths relative to the root, with forward slashes, whose whole subtree the tree's snapshot passes
	// over, as a repository may pass a directory too large to walk twice. `.git` is passed over at every depth
	// whatever is given, since it is git's and not the tree's.
	SkipPaths []string
	// Environment is the variables each run starts from, as os.Environ spells them, every `STEWARD_` one left out and
	// `TMPDIR` naming the check's scratch, so a check run inside a steward's own run judges the entry as a person
	// asking by hand. Nil is this process's own.
	Environment []string
	// Inputs are `STEWARD_` variables each run is handed after Environment's are left out, as os.Environ spells them,
	// for a tree a runner copied with no `.git` of its own, whose describe reads the history and the commit it describes
	// from them alone: `STEWARD_GIT_REPOSITORY` and `STEWARD_CHANGE_COMMIT`, as the run that copied the tree was handed
	// them. Nil hands none, and each run asks as a person would by hand.
	Inputs []string
}
