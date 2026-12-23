package release

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"io"
	"maps"
	"path"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// fakeRepository is a git repository held in memory, answering the git commands a release asks, so no test starts git.
// Its objects are named by a sha1 of what they hold, so two commits holding the same file name it the same.
type fakeRepository struct {
	// commits are each commit's tree: every file's path to its content. A path in gitlinks is a submodule instead,
	// named by the commit it pins.
	commits map[string]fakeTree
	// head is the commit checked out.
	head string
	// history are the commits HEAD holds, itself among them.
	history []string
	// subjects are HEAD's first-parent history's subjects, newest first.
	subjects []string
	// tags are the repository's tags, and branches its branches' names.
	tags     []fakeTag
	branches []string
	// changes are what `git status --porcelain` says of the working tree, a line each; none is a clean tree.
	changes []string
	// shallow says the checkout is shallow.
	shallow bool
	// asked are the git commands asked, each its arguments joined by spaces.
	mutex sync.Mutex
	asked []string
}

// fakeTree is one commit's tree.
type fakeTree struct {
	files    map[string]string
	gitlinks map[string]string
}

// fakeTag is a tag: its name, the commit it names, and, for an annotated tag, its own object.
type fakeTag struct {
	name      string
	commit    string
	annotated string
}

// fakeCommitID is a commit's name from a word, 40 hex digits.
func fakeCommitID(word string) string {
	digest := sha1.Sum([]byte("commit " + word))
	return hex.EncodeToString(digest[:])
}

// fakeObject names content as an object of kind.
func fakeObject(kind string, content string) string {
	digest := sha1.Sum([]byte(kind + " " + content))
	return hex.EncodeToString(digest[:])
}

// git answers a git command as the repository would.
func (repository *fakeRepository) git(input string, arguments ...string) (GitResult, error) {
	repository.mutex.Lock()
	repository.asked = append(repository.asked, strings.Join(arguments, " "))
	repository.mutex.Unlock()
	said := strings.Join(arguments, " ")
	switch {
	case said == "rev-parse --verify HEAD^{commit}":
		return GitResult{Output: repository.head + "\n"}, nil
	case said == "rev-parse --is-shallow-repository":
		return GitResult{Output: fmt.Sprintf("%t\n", repository.shallow)}, nil
	case said == "log --first-parent --format=%s HEAD":
		return GitResult{Output: strings.Join(repository.subjects, "\n") + "\n"}, nil
	case said == "status --porcelain --untracked-files=all":
		if len(repository.changes) == 0 {
			return GitResult{}, nil
		}
		return GitResult{Output: strings.Join(repository.changes, "\n") + "\n"}, nil
	case len(arguments) == 3 && arguments[0] == "for-each-ref":
		listed, known := repository.forEachRef(strings.TrimPrefix(arguments[1], "--format="), arguments[2])
		if !known {
			return GitResult{ExitCode: 128, Lines: []string{"the fake repository doesn't answer the format " + arguments[1]}}, nil
		}
		return GitResult{Output: listed}, nil
	case len(arguments) == 4 && arguments[0] == "merge-base" && arguments[1] == "--is-ancestor" && arguments[3] == "HEAD":
		if slices.Contains(repository.history, arguments[2]) {
			return GitResult{}, nil
		}
		return GitResult{ExitCode: 1}, nil
	case len(arguments) == 6 && strings.Join(arguments[:5], " ") == "ls-tree -r -t -z --full-tree":
		tree, found := repository.commits[arguments[5]]
		if !found {
			return GitResult{ExitCode: 128, Lines: []string{"fatal: not a tree object"}}, nil
		}
		return GitResult{Output: tree.listing()}, nil
	case said == "cat-file --batch":
		return GitResult{Output: repository.batch(input)}, nil
	}
	return GitResult{ExitCode: 129, Lines: []string{"the fake repository doesn't answer git " + said}}, nil
}

// forEachRef lists the tags matching pattern in format, its atoms joined by spaces, each rendered as git renders it,
// and says whether it knows every atom. `%(refname:short)` is the shortest name git reads unambiguously, so a tag that
// shares its name with a branch is `tags/<name>`, as git prints it.
func (repository *fakeRepository) forEachRef(format string, pattern string) (string, bool) {
	lines := []string{}
	for _, tag := range repository.tags {
		if matched, _ := path.Match(pattern, "refs/tags/"+tag.name); !matched {
			continue
		}
		fields := []string{}
		for atom := range strings.SplitSeq(format, " ") {
			switch atom {
			case "%(refname:short)":
				if slices.Contains(repository.branches, tag.name) {
					fields = append(fields, "tags/"+tag.name)
				} else {
					fields = append(fields, tag.name)
				}
			case "%(refname:lstrip=2)":
				fields = append(fields, tag.name)
			case "%(objectname)":
				if tag.annotated != "" {
					fields = append(fields, tag.annotated)
				} else {
					fields = append(fields, tag.commit)
				}
			case "%(*objectname)":
				// A lightweight tag peels to nothing, so git prints the atom empty.
				if tag.annotated != "" {
					fields = append(fields, tag.commit)
				} else {
					fields = append(fields, "")
				}
			default:
				return "", false
			}
		}
		lines = append(lines, strings.Join(fields, " "))
	}
	if len(lines) == 0 {
		return "", true
	}
	return strings.Join(lines, "\n") + "\n", true
}

// objects are every path's object in the tree, a directory's named by what it holds.
func (tree fakeTree) objects() (map[string]string, map[string]string) {
	objects, kinds := map[string]string{}, map[string]string{}
	for file, content := range tree.files {
		objects[file], kinds[file] = fakeObject("blob", content), "blob"
	}
	for link, commit := range tree.gitlinks {
		objects[link], kinds[link] = commit, "commit"
	}
	for entry := range maps.Clone(objects) {
		for directory := path.Dir(entry); directory != "."; directory = path.Dir(directory) {
			kinds[directory] = "tree"
		}
	}
	// Deepest first, so a directory's object is made from its children's.
	directories := slices.Collect(maps.Keys(kinds))
	slices.SortFunc(directories, func(first string, second string) int { return strings.Count(second, "/") - strings.Count(first, "/") })
	for _, directory := range directories {
		if kinds[directory] != "tree" {
			continue
		}
		children := []string{}
		for entry := range kinds {
			if path.Dir(entry) == directory {
				children = append(children, entry+" "+objects[entry])
			}
		}
		slices.Sort(children)
		objects[directory] = fakeObject("tree", strings.Join(children, "\n"))
	}
	return objects, kinds
}

// listing is the tree as `git ls-tree -r -t -z --full-tree` lists it.
func (tree fakeTree) listing() string {
	objects, kinds := tree.objects()
	var listed strings.Builder
	for _, entry := range slices.Sorted(maps.Keys(objects)) {
		mode := map[string]string{"blob": "100644", "tree": "040000", "commit": "160000"}[kinds[entry]]
		listed.WriteString(mode + " " + kinds[entry] + " " + objects[entry] + "\t" + entry + "\x00")
	}
	return listed.String()
}

// batch answers `git cat-file --batch` for each object named in input, from every commit's files.
func (repository *fakeRepository) batch(input string) string {
	blobs := map[string]string{}
	for _, tree := range repository.commits {
		for _, content := range tree.files {
			blobs[fakeObject("blob", content)] = content
		}
	}
	var answer strings.Builder
	for object := range strings.SplitSeq(strings.TrimSpace(input), "\n") {
		content, found := blobs[object]
		if !found {
			answer.WriteString(object + " missing\n")
			continue
		}
		answer.WriteString(fmt.Sprintf("%s blob %d\n%s\n", object, len(content), content))
	}
	return answer.String()
}

// fakeAnswer is what a fake tool does when run.
type fakeAnswer struct {
	output string
	said   string
	exit   int
}

// fakeTools is a ToolRunner that starts nothing: every program is found under /fake/bin, a path is found as itself,
// and each run does what answer says of it, noted in order.
type fakeTools struct {
	answer func(command steward.ToolCommand, input string) fakeAnswer
	mutex  sync.Mutex
	ran    []steward.ToolCommand
}

func (fake *fakeTools) runner() steward.ToolRunner {
	return steward.ToolRunner{
		Find: func(name string) (string, error) {
			if strings.HasPrefix(name, "/") {
				return name, nil
			}
			return "/fake/bin/" + name, nil
		},
		Run: func(_ context.Context, command steward.ToolCommand) (steward.ToolExit, error) {
			input, _ := io.ReadAll(command.StandardInput)
			fake.mutex.Lock()
			fake.ran = append(fake.ran, command)
			fake.mutex.Unlock()
			answer := fake.answer(command, string(input))
			_, _ = command.StandardError.Write([]byte(answer.said))
			_, _ = command.StandardOutput.Write([]byte(answer.output))
			return steward.ToolExit{Code: answer.exit}, nil
		},
	}
}

// commands are each run's program and arguments, the program by its name, joined by spaces.
func (fake *fakeTools) commands() []string {
	fake.mutex.Lock()
	defer fake.mutex.Unlock()
	commands := []string{}
	for _, command := range fake.ran {
		commands = append(commands, strings.TrimPrefix(command.Path, "/fake/bin/")+" "+strings.Join(command.Arguments, " "))
	}
	return commands
}

// variable is a run's variable's value, and whether it was handed.
func variable(command steward.ToolCommand, name string) (string, bool) {
	for _, entry := range command.Variables {
		if value, found := strings.CutPrefix(entry, name+"="); found {
			return value, true
		}
	}
	return "", false
}

// ran is what one standard command's run left.
type ran struct {
	exit   int
	report report.Result
	output string
	errors string
}

// steps are the report's steps, each its name and outcome, in order.
func (result ran) steps() []string {
	steps := []string{}
	for _, read := range result.report.Objects {
		if ended, isEnded := read.Object.(report.StepEnded); isEnded {
			steps = append(steps, ended.Name+" "+string(ended.Outcome))
		}
	}
	return steps
}

// failures are the report's Failures' messages, in order.
func (result ran) failures() []string {
	messages := []string{}
	for _, read := range result.report.Objects {
		if failure, isFailure := read.Object.(report.Failure); isFailure {
			messages = append(messages, failure.Message+" | "+strings.Join(failure.Lines, " / "))
		}
	}
	return messages
}

// artifacts are the report's Artifacts, each its step, name and where, in order.
func (result ran) artifacts() []string {
	artifacts := []string{}
	for _, read := range result.report.Objects {
		if artifact, isArtifact := read.Object.(report.Artifact); isArtifact {
			where := "-"
			if artifact.Where != nil {
				where = *artifact.Where
			}
			artifacts = append(artifacts, artifact.Step+" "+artifact.Name+" "+where)
		}
	}
	return artifacts
}

// reason is the report's End's reason, empty when it gave none.
func (result ran) reason() string {
	for _, read := range result.report.Objects {
		if ended, isEnd := read.Object.(report.End); isEnd && ended.Reason != nil {
			return *ended.Reason
		}
	}
	return ""
}

// runCommand runs project's standard command with arguments in root, its tools through tools and variables as the
// run's, headCommitID its change when they name none, since a release that publishes needs one, and reads the report it wrote.
func runCommand(t *testing.T, project steward.Project, root string, tools *fakeTools, variables map[string]string, arguments ...string) ran {
	t.Helper()
	var output, errors bytes.Buffer
	var ticks atomic.Int64
	start := time.Date(2026, time.December, 4, 12, 0, 0, 0, time.UTC)
	variables = maps.Clone(variables)
	if variables == nil {
		variables = map[string]string{}
	}
	if _, named := variables[steward.VariableChangeCommit]; !named {
		variables[steward.VariableChangeCommit] = headCommitID
	}
	exit := steward.Run(project, arguments, steward.Environment{
		StandardOutput:   &output,
		StandardError:    &errors,
		Variables:        variables,
		WorkingDirectory: root,
		Now:              func() time.Time { return start.Add(time.Duration(ticks.Add(1)) * time.Millisecond) },
		Tools:            tools.runner(),
	})
	read, failure := report.ReadLog(strings.NewReader(output.String()), report.ReadOptions{Exit: new(exit)})
	if failure != nil || read.Kind != report.ResultRead {
		t.Fatalf("the report doesn't read: %v %v\n%s", failure, read.Refusal, output.String())
	}
	return ran{exit: exit, report: read, output: output.String(), errors: errors.String()}
}

// inStep runs work as the one step of a release in root, with a version, its tools through tools, and answers the
// run; the step's own error is the step's.
func inStep(t *testing.T, root string, tools *fakeTools, variables map[string]string, flags []steward.Flag, work func(stepContext *steward.Context) error, arguments ...string) ran {
	t.Helper()
	project := steward.Project{Name: "fixture", Release: &steward.Command{
		Steps: []steward.Step{{Name: "Work", Phase: report.PhaseBuild, Run: work}},
		Flags: flags,
	}}
	for name := range variables {
		project.Inputs = append(project.Inputs, name)
	}
	return runCommand(t, project, root, tools, variables, append([]string{"release", "--version", "1.2.3"}, arguments...)...)
}
