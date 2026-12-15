package steward

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/system-inc/steward-go/source/report"
)

// ChangedPaths is what a run changes, as Context.ChangedPaths reads it: every path that differs from
// STEWARD_BASE_COMMIT to STEWARD_CHANGE_COMMIT, or why the change can't be read as paths, so a step judges the whole
// tree. Its zero value is a change that can't be read, so a ChangedPaths no one read never lets a step judge less.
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

// ChangedPaths reads the paths the run changes, from STEWARD_BASE_COMMIT to STEWARD_CHANGE_COMMIT, through the run's
// History. A step may judge less than the whole tree only on Preview and Local, which give feedback before an
// integration that judges whole anyway, so on any other run reason the change is never read: Integrate is the one
// judgment that writes the base and never trusts a reach computed from what changed, and Warm, ReleaseCandidate and
// Integrated judge one commit, with no change to read. On Preview and Local it answers Known only when it can be sure,
// and otherwise says why not: with no STEWARD_BASE_COMMIT there is nothing to read the change against; with no
// STEWARD_CHANGE_COMMIT a Local run names the base alone, one commit with no change, and the tree judged is the
// checkout, which may hold edits no commit records; and a history that can't be read, or doesn't hold either commit,
// says nothing of what changed.
//
// A step that reads a Known change may judge less than the whole tree by it, so once it has, the steward writes a scope
// on the step's end (Report.md, StepEnded) unless the step ends Skipped: the words JudgesPart was handed, or, when the
// step said nothing through JudgesPart or JudgesWhole, words saying it may have judged less than the whole. A step
// can't forget the scope, and a step's end without one always means the whole tree.
func (stepContext *Context) ChangedPaths() ChangedPaths {
	changed := stepContext.readChangedPaths()
	if changed.Known {
		stepContext.mutex.Lock()
		stepContext.changeRead = true
		stepContext.mutex.Unlock()
	}
	return changed
}

// unsaidScope is the scope of a step that read a Known change and said nothing of what it judged through JudgesPart or
// JudgesWhole: it may have judged less than the whole tree, so its end says so rather than reading as whole.
const unsaidScope = "less than the whole tree may have been judged: the step read what the change touches and " +
	"didn't say what part"

// JudgesPart says the step judges less than the whole tree, with words saying what part and why for a person, such as
// `12 of 140 packages: the 3 changed and their readers`, as gotest's Importers and Readers say it of the packages they
// select. The steward writes the words, made one line and cut to the report's bound, as the scope of the step's end,
// unless the step ends Skipped, since a skipped step judged nothing. A step that says it judges several parts has each
// written, in the order said and each once, joined by `; `. Words that are empty once made one line are written as
// words saying the step didn't say what part.
//
// Only a Preview or a Local run judges less than the whole tree, as ChangedPaths reads a Known change on no other run
// reason, so on any other JudgesPart fails the step, as Fail does, and answers ErrStepFailed for the step to return: a
// step that judged part of an Integrate run judged less than an Integrate run must.
func (stepContext *Context) JudgesPart(words string) error {
	runReason := stepContext.Inputs.RunReason
	if runReason != report.RunReasonPreview && runReason != report.RunReasonLocal {
		return stepContext.Fail(report.Failure{Message: fmt.Sprintf("the step judges part of the tree (%s), and a run "+
			"whose reason is %s judges the whole tree: only a Preview or a Local run may judge part of it", words,
			runReason)})
	}
	line := report.OneLine(words)
	if line == "" {
		line = unsaidScope
	}
	stepContext.mutex.Lock()
	defer stepContext.mutex.Unlock()
	if !slices.Contains(stepContext.judgedParts, line) {
		stepContext.judgedParts = append(stepContext.judgedParts, line)
	}
	return nil
}

// JudgesWhole says the step judges the whole tree though it read the change through ChangedPaths, as gotest's Importers
// and Readers say it when they select every package, so the step's end carries no scope. It never takes back a part
// JudgesPart said: a step that said it judges part ends with that scope whatever else it says.
func (stepContext *Context) JudgesWhole() {
	stepContext.mutex.Lock()
	defer stepContext.mutex.Unlock()
	stepContext.judgedWhole = true
}

// scope is the scope the step's end carries, nil when the step judged the whole tree: the parts JudgesPart said, or,
// when the step read a Known change and said neither that nor JudgesWhole, words saying it may have judged less.
func (stepContext *Context) scope() *string {
	stepContext.mutex.Lock()
	defer stepContext.mutex.Unlock()
	switch {
	case len(stepContext.judgedParts) > 0:
		return new(strings.Join(stepContext.judgedParts, "; "))
	case stepContext.changeRead && !stepContext.judgedWhole:
		return new(unsaidScope)
	}
	return nil
}

// readChangedPaths is ChangedPaths' read, which leaves the step's scope as it was. SkipUnlessChanged reads through it,
// since a step it lets run judges what it would have judged without it: its skip says what it skipped, in its reason.
func (stepContext *Context) readChangedPaths() ChangedPaths {
	inputs := stepContext.Inputs
	if inputs.RunReason != report.RunReasonPreview && inputs.RunReason != report.RunReasonLocal {
		return ChangedPaths{Whole: fmt.Sprintf("a run whose reason is %s judges the whole tree, and only a Preview or a "+
			"Local run may judge what a change reaches", inputs.RunReason)}
	}
	if inputs.BaseCommit == nil {
		return ChangedPaths{Whole: fmt.Sprintf("%s is unset, so there is no base to read the change against", VariableBaseCommit)}
	}
	if inputs.ChangeCommit == nil {
		return ChangedPaths{Whole: fmt.Sprintf("%s is unset, so the tree judged is the checkout, which may hold edits "+
			"no commit records", VariableChangeCommit)}
	}
	history, failure := stepContext.History()
	if failure != nil {
		return ChangedPaths{Whole: fmt.Sprintf("the change can't be read: %v", failure)}
	}
	changes, failure := history.Changes(*inputs.BaseCommit, *inputs.ChangeCommit)
	if failure != nil {
		return ChangedPaths{Whole: fmt.Sprintf("the change from %s to %s can't be read: %v", *inputs.BaseCommit, *inputs.ChangeCommit,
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
// only what Context.ChangedPaths reads as Known, so on any run reason but Preview and Local, or when the change can't
// be read, it never skips. A step that reads paths beyond those it watches would skip a change that reaches it, so a
// step watches every path it reads.
//
// The patterns are checked before anything else, on every run reason, so a pattern that names no path fails the step
// that gave it even where it would never skip: none at all, since no change would ever match, or one MatchPath refuses.
func SkipUnlessChanged(stepContext *Context, patterns []string) error {
	if len(patterns) == 0 {
		return errors.New("steward: a step skips unless a path it watches changed, and it names no pattern to watch")
	}
	for _, pattern := range patterns {
		if _, failure := MatchPath(pattern, "go.mod"); failure != nil {
			return failure
		}
	}
	changed := stepContext.readChangedPaths()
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
	return Skip(fmt.Sprintf("nothing the change from %s touches matches %s", VariableBaseCommit, strings.Join(patterns, ", ")))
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
