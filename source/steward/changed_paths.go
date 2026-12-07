package steward

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/system-inc/steward-go/source/report"
)

// ChangedPaths is what a run changes, as Context.ChangedPaths reads it: every path that differs from STEWARD_BASE to
// STEWARD_CANDIDATE, or why the change can't be read as paths, so a step judges the whole tree. Its zero value is a
// change that can't be read, so a ChangedPaths no one read never lets a step judge less.
type ChangedPaths struct {
	// Known is true only when Paths holds every path the run changes. False, the step judges the whole tree, and Whole
	// says why.
	Known bool
	// Paths are the paths that differ, slash-separated from the commit's root, which is the project's root, sorted and
	// each once: those added, modified and deleted, and both sides of a rename, since a path a file left is a change
	// to whatever read it there. A submodule's pin is its one path. Empty when Known is false.
	Paths []string
	// Whole is why the change can't be read as paths, in words for a person, empty when Known is true.
	Whole string
}

// ChangedPaths reads the paths the run changes, from STEWARD_BASE to STEWARD_CANDIDATE, through the run's History. A
// step may judge less than the whole tree only on Proof and Ask, which give feedback before a landing that judges
// whole anyway, so on any other event the change is never read: a Land is the one judgment that writes the base and
// never trusts a reach computed from what changed, and Fill, Cut and Push judge one commit, with no change to read. On
// Proof and Ask it answers Known only when it can be sure, and otherwise says why not: with no STEWARD_BASE there is
// nothing to read the change against; with no STEWARD_CANDIDATE an Ask names the base alone, one commit with no
// change, and the tree judged is the checkout, which may hold edits no commit records; and a history that can't be
// read, or doesn't hold either commit, says nothing of what changed.
func (stepContext *Context) ChangedPaths() ChangedPaths {
	inputs := stepContext.Inputs
	if inputs.Event != report.RunEventProof && inputs.Event != report.RunEventAsk {
		return ChangedPaths{Whole: fmt.Sprintf("a %s judges the whole tree, and only a Proof or an Ask may judge what "+
			"a change reaches", inputs.Event)}
	}
	if inputs.Base == nil {
		return ChangedPaths{Whole: fmt.Sprintf("%s is unset, so there is no base to read the change against", VariableBase)}
	}
	if inputs.Candidate == nil {
		return ChangedPaths{Whole: fmt.Sprintf("%s is unset, so the tree judged is the checkout, which may hold edits "+
			"no commit records", VariableCandidate)}
	}
	history, failure := stepContext.History()
	if failure != nil {
		return ChangedPaths{Whole: fmt.Sprintf("the change can't be read: %v", failure)}
	}
	changes, failure := history.Changes(*inputs.Base, *inputs.Candidate)
	if failure != nil {
		return ChangedPaths{Whole: fmt.Sprintf("the change from %s to %s can't be read: %v", *inputs.Base, *inputs.Candidate,
			failure)}
	}
	paths := []string{}
	for _, change := range changes {
		paths = append(paths, change.Path)
		if change.Kind == ChangeRenamed && change.Before != nil {
			paths = append(paths, change.Before.Path)
		}
	}
	slices.Sort(paths)
	return ChangedPaths{Known: true, Paths: slices.Compact(paths)}
}

// SkipUnlessChanged ends a step Skipped when no path the run changes matches any of patterns, as MatchPath reads them,
// answering the skip for the step to return, with a reason naming the patterns, and nil when the step runs. It skips
// only what Context.ChangedPaths reads as Known, so on any event but Proof and Ask, or when the change can't be read,
// it never skips. A step that reads paths beyond those it watches would skip a change that reaches it, so a step
// watches every path it reads.
//
// The patterns are checked before anything else, on every event, so a pattern that names no path fails the step that
// gave it even where it would never skip: none at all, since no change would ever match, or one MatchPath refuses.
func SkipUnlessChanged(stepContext *Context, patterns []string) error {
	if len(patterns) == 0 {
		return errors.New("steward: a step skips unless a path it watches changed, and it names no pattern to watch")
	}
	for _, pattern := range patterns {
		if _, failure := MatchPath(pattern, "go.mod"); failure != nil {
			return failure
		}
	}
	changed := stepContext.ChangedPaths()
	if !changed.Known {
		return nil
	}
	for _, changedPath := range changed.Paths {
		for _, pattern := range patterns {
			// Every pattern was checked above, so MatchPath answers no error here.
			if matched, _ := MatchPath(pattern, changedPath); matched {
				return nil
			}
		}
	}
	return Skip(fmt.Sprintf("nothing the change from %s touches matches %s", VariableBase, strings.Join(patterns, ", ")))
}

// MatchPath says whether pattern matches changedPath, a path slash-separated from the project's root, as
// SkipUnlessChanged and a project naming the paths a package reads hold them:
//
//   - a pattern with no slash matches a path's last name, at any depth: `*.go`, `go.mod`;
//   - a pattern ending in a slash names a directory, and matches every path under it: `wire/`, `source/*/testdata/`;
//   - any other pattern matches the whole path: `contract/Commands.md`, `source/*/schema.json`.
//
// Each is matched as path.Match matches, so `*` and `?` never match a slash, and `[...]` and a backslash escape mean
// what they mean there. A pattern that names no path is an error naming it: empty, starting with a slash, holding an
// empty, `.` or `..` name, or malformed as path.Match reads it.
func MatchPath(pattern string, changedPath string) (bool, error) {
	directory, isDirectory := strings.CutSuffix(pattern, "/")
	if directory == "" || strings.HasPrefix(directory, "/") || !isTreePath(directory) {
		return false, fmt.Errorf("steward: the pattern %q names no path: a path is relative to the project's root, "+
			"its names slash-separated, none empty, . or ..", pattern)
	}
	// path.Match reads the whole pattern before it answers, so a malformed one is an error whatever the path.
	if _, failure := path.Match(directory, ""); failure != nil {
		return false, fmt.Errorf("steward: the pattern %q is malformed: %w", pattern, failure)
	}
	switch {
	case isDirectory:
		// Each directory on the path is matched whole, so `wire/` matches `wire/a` and never `wireless/a`.
		for index := range len(changedPath) {
			if changedPath[index] != '/' {
				continue
			}
			if matched, _ := path.Match(directory, changedPath[:index]); matched {
				return true, nil
			}
		}
		return false, nil
	case !strings.Contains(directory, "/"):
		matched, _ := path.Match(directory, path.Base(changedPath))
		return matched, nil
	default:
		matched, _ := path.Match(directory, changedPath)
		return matched, nil
	}
}
