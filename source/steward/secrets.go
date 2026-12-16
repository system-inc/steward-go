package steward

import (
	"bytes"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/system-inc/steward-go/source/report"
)

// SecretsStepName names verify's step of the library's own that holds the tree to the project's secret patterns
// (libraries/nexus/source/steward/contract/Commands.md, verify, Secrets). A project's own step may not take it, since a
// report holds each step name once.
const SecretsStepName = "Secrets"

// ruleSecrets is the rule of each Finding the Secrets step writes for a tracked file a secret pattern names.
const ruleSecrets = "Secrets"

// secretsStepDescription says what the Secrets step checks, for --help and describe's declaration, and that it is the
// library's own.
const secretsStepDescription = "the library's own step: the tree tracks no file a declared secret pattern matches"

// secretsFindingsBound is how many tracked files the Secrets step names one by one, well inside a report's 1,000
// Findings; past it, its Failure counts them all.
const secretsFindingsBound = 100

// secretPatternAnyParts is the part of a secret pattern that stands for any number of whole parts, none among them.
const secretPatternAnyParts = "**"

// secretsStep is verify's Secrets step, which the library gives every project declaring a secret pattern, in Preflight
// after FirstParent and ahead of the project's own Preflight steps. It declares no reads, so it never replays: it reads
// no file, only the list of what the tree tracks, which is cheap to read again.
func secretsStep(patterns []string) Step {
	sorted := sortedDeclaredPaths(patterns)
	return Step{Name: SecretsStepName, Phase: report.PhasePreflight, Description: secretsStepDescription, Run: func(stepContext *Context) error {
		return judgeSecrets(stepContext, sorted)
	}}
}

// judgeSecrets lists the files the tree the run judges tracks and writes a Finding with rule Secrets for each one a
// pattern matches, naming the file and the first pattern in patterns' order that matches it, never what the file holds,
// then one Failure counting them, so the step fails. It reads no file's content, so a secret committed by mistake is
// named without being carried any further, and writes nothing.
func judgeSecrets(stepContext *Context, patterns []string) error {
	tracked, failure := trackedFiles(stepContext)
	if failure != nil {
		return failure
	}
	type matched struct {
		path    string
		pattern string
	}
	var found []matched
	for _, file := range tracked {
		if index := slices.IndexFunc(patterns, func(pattern string) bool { return matchesSecretPattern(pattern, file) }); index >= 0 {
			found = append(found, matched{path: file, pattern: patterns[index]})
		}
	}
	if len(found) == 0 {
		return nil
	}
	for _, each := range found[:min(len(found), secretsFindingsBound)] {
		message := fmt.Sprintf("the tree tracks it, and the declared secret pattern %s names it: remove it from the index with git rm --cached and commit that, since a file holding a secret is never committed", each.pattern)
		finding := report.Finding{File: new(each.path), Rule: ruleSecrets, Message: message}
		// A path git tracks may hold what a report's relative path can't, a backslash say, so such a one is named in the
		// message instead.
		if !isRelativePath(each.path) {
			finding = report.Finding{Rule: ruleSecrets, Message: fmt.Sprintf("%q: %s", each.path, message)}
		}
		if failure := stepContext.Finding(finding); failure != nil {
			return failure
		}
	}
	named := "named in a Secrets finding"
	switch {
	case len(found) > secretsFindingsBound:
		named = fmt.Sprintf("the first %d named in Secrets findings", secretsFindingsBound)
	case len(found) > 1:
		named = "each named in a Secrets finding"
	}
	paths := make([]string, len(found))
	for index, each := range found {
		paths[index] = each.path
	}
	return stepContext.Fail(report.Failure{
		Message: fmt.Sprintf("the tree tracks %s a declared secret pattern names, %s: a file holding a secret is never committed", countedFiles(len(found)), named),
		Lines:   report.FailureLines(paths),
	})
}

// trackedFiles are the paths of every file the tree the run judges tracks, relative to the project's root, with no
// directory or gitlink among them, and none of a submodule's, since a submodule is its own steward's to judge. With
// STEWARD_CHANGE_COMMIT unset the tree judged is the checkout, so they are what the index the next commit records holds,
// staged files among them, listed by git (indexFiles); with it set, they are the change's commit's (commitFiles). A
// list that can't be read fails the step, since a tree never shown to hold no secret is never passed.
func trackedFiles(stepContext *Context) ([]string, error) {
	if change := stepContext.changeCommitInput(); change != nil {
		return commitFiles(stepContext, *change)
	}
	var listed bytes.Buffer
	// The variables naming another repository, work tree or objects are left out, so git lists the checkout's own, as
	// the verdicts' reads of the tree do. GIT_INDEX_FILE is kept, as git itself keeps it: under a commit hook it names
	// the temporary index the commit records, which is the tree judged. Git reads a relative one from the directory it
	// runs in, and the step runs it in the project's root, where the runner launched the steward and so where the
	// runner's git read it too.
	result, failure := stepContext.RunTool(Tool{
		Name: "git", Arguments: []string{"ls-files", "-z", "--stage"}, StandardOutput: &listed, Unset: checkoutListUnset,
	})
	if failure != nil {
		return nil, failure
	}
	if result.Failed() {
		return nil, stepContext.Fail(report.Failure{
			Message: fmt.Sprintf("the files the tree tracks can't be listed: git ls-files exited %d", result.ExitCode),
			Lines:   result.Lines(),
		})
	}
	return indexFiles(listed.String()), nil
}

// checkoutListUnset are the variables the Secrets step lists the checkout's index without: every one naming which
// repository, work tree or objects git reads, but GIT_INDEX_FILE, which names the index the next commit records.
var checkoutListUnset = slices.DeleteFunc(slices.Clone(gitRepositoryVariables), func(name string) bool { return name == "GIT_INDEX_FILE" })

// commitFiles are the paths of every file and link change's tree records, read from git's own objects in the run's
// history, STEWARD_GIT_REPOSITORY's or the checkout's, as FirstParent and the preflight kit read it, so the list is what
// `git ls-tree -r -z --full-tree <change>` prints but its gitlinks: a gitlink is never entered, so a submodule's files
// are left to its own steward, as the checkout's index leaves them. A change the history lacks is held, NotNow, when
// STEWARD_GIT_REPOSITORY's repository lacks it, since the runner's copy is behind, and refused when the checkout's own
// lacks it, as Inputs says and the change's copied tree does; a history that can't be read is refused. A tree that
// can't be listed fails the step.
func commitFiles(stepContext *Context, change string) ([]string, error) {
	judged, failure := readChangeHistory(stepContext)
	if failure != nil {
		return nil, failure
	}
	history, failure := openGitDirectory(judged.gitDirectory)
	if failure != nil {
		return nil, judged.unreadable(failure)
	}
	if held, failure := history.store.holds(change); failure != nil || !held {
		if failure != nil {
			return nil, Refuse(fmt.Sprintf("the change %s can't be looked for in %s: %v", change, judged.source, failure))
		}
		return nil, Refuse(fmt.Sprintf("%s is %s, a commit %s doesn't hold, so its files can't be listed", VariableChangeCommit, change, judged.source))
	}
	entries, _, failure := history.Tree(change, "")
	if failure != nil {
		return nil, stepContext.Fail(report.Failure{Message: fmt.Sprintf("the files the change %s tracks can't be listed from %s: %v", change, judged.source, failure)})
	}
	files := []string{}
	for _, entry := range entries {
		switch entry.Mode {
		case ModeRegular, ModeExecutable, ModeSymlink:
			files = append(files, entry.Path)
		}
	}
	return files, nil
}

// indexFiles are the paths `git ls-files -z --stage` lists, each once and in the order listed, a path in conflict
// listed at each of its stages among them, and no gitlink, whose path is a submodule's directory rather than a file.
func indexFiles(listed string) []string {
	files := []string{}
	for record := range strings.SplitSeq(listed, "\x00") {
		// A record is `<mode> <object> <stage>\t<path>`, and a gitlink's mode is 160000.
		meta, file, found := strings.Cut(record, "\t")
		if !found || strings.HasPrefix(meta, "160000 ") {
			continue
		}
		// A path in conflict is listed at each stage one after another, so only the one before it can repeat it.
		if len(files) > 0 && files[len(files)-1] == file {
			continue
		}
		files = append(files, file)
	}
	return files
}

// matchesSecretPattern says whether a path relative to the project's root, with forward slashes, is one a secret
// pattern names: each part of the pattern matches one part of the path, a `*` in it standing for any run of characters
// within that part, a leading dot among them, and a `**` part stands for any number of whole parts, none among them.
// So `.env` names only the root's, `**/.env` one in any directory, and `secrets/**` everything under secrets.
func matchesSecretPattern(pattern string, file string) bool {
	patternParts, pathParts := strings.Split(pattern, "/"), strings.Split(file, "/")
	// matches[patternIndex][pathIndex] says whether the pattern's parts from patternIndex on match the path's from
	// pathIndex on, filled from the ends back, so several `**` parts try each count they may take in one pass over the
	// pairs rather than in every combination of them.
	matches := make([][]bool, len(patternParts)+1)
	for patternIndex := range matches {
		matches[patternIndex] = make([]bool, len(pathParts)+1)
	}
	matches[len(patternParts)][len(pathParts)] = true
	for patternIndex := len(patternParts) - 1; patternIndex >= 0; patternIndex-- {
		for pathIndex := len(pathParts); pathIndex >= 0; pathIndex-- {
			if patternParts[patternIndex] == secretPatternAnyParts {
				// A `**` takes no part, or takes this one and stands for the rest.
				matches[patternIndex][pathIndex] = matches[patternIndex+1][pathIndex] ||
					(pathIndex < len(pathParts) && matches[patternIndex][pathIndex+1])
				continue
			}
			matches[patternIndex][pathIndex] = pathIndex < len(pathParts) &&
				partMatches(patternParts[patternIndex], pathParts[pathIndex]) && matches[patternIndex+1][pathIndex+1]
		}
	}
	return matches[0][0]
}

// partMatches says whether one part of a path matches one part of a secret pattern other than `**`. A pattern's part
// holds only letters, digits, `.`, `_`, `-` and `*` (report.IsSecretPattern), so path.Match reads it as a glob of one
// part whose one wildcard is `*`, a leading dot matched like any other character, and never as a malformed pattern.
func partMatches(patternPart string, pathPart string) bool {
	matched, failure := path.Match(patternPart, pathPart)
	return failure == nil && matched
}
