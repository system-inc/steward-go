package steward

import (
	"errors"
	"strings"
	"testing"

	"github.com/system-inc/steward-go/source/report"
)

// changeCheckout is a checkout whose history holds a base and a candidate made on it, the candidate's first parent
// the base, as a runner's merge is: the candidate modifies one file, adds one, deletes one and renames one unchanged.
func changeCheckout(t *testing.T) (root string, base string, candidate string) {
	t.Helper()
	root, gitDirectory := writeCheckout(t, "")
	writer := &objectWriter{t: t, gitDirectory: gitDirectory}
	base = writer.commit("base", map[string]committedFile{
		"README.md":       regular("hello\n"),
		"source/a.go":     regular("package source\n"),
		"source/old.go":   regular("package source // old\n"),
		"tools/remove.sh": executable("#!/bin/sh\n"),
	})
	candidate = writer.write(objectCommit, commitOn(writer.tree(map[string]committedFile{
		"README.md":     regular("hello\n"),
		"source/a.go":   regular("package source // changed\n"),
		"source/new.go": regular("package source // old\n"),
		"wire/added.go": regular("package wire\n"),
	}, ""), "candidate", base))
	return root, base, candidate
}

// readChange runs a verify of one Check step in root under variables, answering what ChangedPaths read in it.
func readChange(t *testing.T, root string, variables map[string]string) ChangedPaths {
	t.Helper()
	read := ChangedPaths{}
	ran := runStepsWithFirstParent(t, root, variables, []Step{{Name: "Check", Phase: report.PhaseCheck, Run: func(stepContext *Context) error {
		read = stepContext.ChangedPaths()
		return nil
	}}})
	if ran.exit != 0 {
		t.Fatalf("the run exited %d:\n%s", ran.exit, ran.stderr)
	}
	return read
}

// TestChangedPathsReadsAProofsOrAnAsksChange reads every path a change touches on a Proof and an Ask, sorted: one
// modified, one added, one deleted, and both sides of a rename.
func TestChangedPathsReadsAProofsOrAnAsksChange(t *testing.T) {
	t.Parallel()
	root, base, candidate := changeCheckout(t)
	for _, event := range []string{"Proof", "Ask"} {
		read := readChange(t, root, map[string]string{"STEWARD_EVENT": event, "STEWARD_BASE": base, "STEWARD_CANDIDATE": candidate})
		want := "source/a.go source/new.go source/old.go tools/remove.sh wire/added.go"
		if !read.Known || strings.Join(read.Paths, " ") != want || read.Whole != "" {
			t.Errorf("%s read %+v, want the paths %s", event, read, want)
		}
	}
}

// TestChangedPathsIsWholeOffProofAndAsk reads no change on Land, which judges the whole tree, nor on Fill, Cut and
// Push, which judge one commit, each saying its event.
func TestChangedPathsIsWholeOffProofAndAsk(t *testing.T) {
	t.Parallel()
	root, base, candidate := changeCheckout(t)
	for _, event := range []string{"Land", "Fill", "Push", "Cut"} {
		variables := map[string]string{"STEWARD_EVENT": event, "STEWARD_BASE": base, "STEWARD_CANDIDATE": candidate}
		if event == "Cut" {
			// A Cut names the base alone, and one with a candidate is refused before any step.
			delete(variables, "STEWARD_CANDIDATE")
		}
		read := readChange(t, root, variables)
		if read.Known || len(read.Paths) > 0 || !strings.Contains(read.Whole, "a "+event+" judges the whole tree") {
			t.Errorf("%s read %+v, want the whole tree, naming the event", event, read)
		}
	}
}

// TestChangedPathsIsWholeWithoutAChangeToRead reads no change on a Proof or an Ask that names no base, on an Ask of one
// commit, whose tree is the checkout's, and on one whose history doesn't hold its candidate, each saying why.
func TestChangedPathsIsWholeWithoutAChangeToRead(t *testing.T) {
	t.Parallel()
	root, base, candidate := changeCheckout(t)
	for _, test := range []struct {
		name      string
		variables map[string]string
		saying    string
	}{
		{"NoBase", map[string]string{"STEWARD_EVENT": "Proof", "STEWARD_CANDIDATE": candidate}, "STEWARD_BASE is unset"},
		{"NoCandidate", map[string]string{"STEWARD_EVENT": "Ask", "STEWARD_BASE": base}, "STEWARD_CANDIDATE is unset"},
		{"Unread", map[string]string{"STEWARD_EVENT": "Ask", "STEWARD_BASE": base, "STEWARD_CANDIDATE": exampleBaseB}, "can't be read"},
	} {
		read := readChange(t, root, test.variables)
		if read.Known || len(read.Paths) > 0 || !strings.Contains(read.Whole, test.saying) {
			t.Errorf("%s read %+v, want the whole tree, saying %q", test.name, read, test.saying)
		}
	}
	if (ChangedPaths{}).Known {
		t.Error("a ChangedPaths no one read is Known, and would let a step judge less than the tree")
	}
}

// TestSkipUnlessChangedSkipsOnlyAReadChange skips a Proof's step when no path the change touches matches its patterns,
// naming them, runs it when one does, and never skips it on a Land, whose change is never read.
func TestSkipUnlessChangedSkipsOnlyAReadChange(t *testing.T) {
	t.Parallel()
	root, base, candidate := changeCheckout(t)
	run := func(event string, patterns []string) (firstParentRun, error) {
		answered := error(nil)
		ran := runStepsWithFirstParent(t, root, map[string]string{"STEWARD_EVENT": event, "STEWARD_BASE": base, "STEWARD_CANDIDATE": candidate}, []Step{
			{Name: "Guards", Phase: report.PhaseCheck, Run: func(stepContext *Context) error {
				answered = SkipUnlessChanged(stepContext, patterns)
				return answered
			}},
			{Name: "Tests", Phase: report.PhaseTest, Run: func(*Context) error { return nil }},
		})
		return ran, answered
	}
	ran, answered := run("Proof", []string{"*.md", "contract/"})
	var skip *skipped
	if !errors.As(answered, &skip) || skip.reason != "nothing the change from STEWARD_BASE touches matches *.md, contract/" {
		t.Errorf("a Proof touching no watched path answered %v, want a skip naming the patterns", answered)
	}
	expectObjects(t, ran, "Started FirstParent", "Ended FirstParent Passed", "Started Guards", "Ended Guards Skipped",
		"Started Tests", "Ended Tests Passed", "End Passed")
	for _, patterns := range [][]string{{"wire/"}, {"*.md", "old.go"}, {"tools/*.sh"}} {
		if _, answered := run("Proof", patterns); answered != nil {
			t.Errorf("a Proof touching a path %v watches answered %v, want the step to run", patterns, answered)
		}
	}
	if _, answered := run("Land", []string{"*.md", "contract/"}); answered != nil {
		t.Errorf("a Land answered %v, want the step to run, since a Land never judges less than the tree", answered)
	}
	for _, patterns := range [][]string{nil, {"../wire/"}, {"[wire"}} {
		for _, event := range []string{"Proof", "Land"} {
			ran, answered := run(event, patterns)
			if answered == nil || errors.As(answered, &skip) || ran.exit != 1 {
				t.Errorf("a %s watching %q answered %v and exited %d, want the step to fail", event, patterns, answered, ran.exit)
			}
		}
	}
}

// TestMatchPath matches a pattern with no slash against a path's last name, one ending in a slash against each
// directory on the path, and any other against the whole path, and refuses a pattern that names no path.
func TestMatchPath(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		pattern string
		path    string
		matched bool
	}{
		{"*.go", "main.go", true},
		{"*.go", "source/deep/a.go", true},
		{"*.go", "source/a.go.txt", false},
		{"go.mod", "tools/go.mod", true},
		{"wire/", "wire/a.proto", true},
		{"wire/", "wire/deep/a.proto", true},
		{"wire/", "wireless/a.proto", false},
		{"wire/", "wire", false},
		{"source/*/testdata/", "source/gotest/testdata/a.json", true},
		{"source/*/testdata/", "source/testdata/a.json", false},
		{"contract/Commands.md", "contract/Commands.md", true},
		{"contract/Commands.md", "nexus/contract/Commands.md", false},
		{"source/*.go", "source/deep/a.go", false},
	} {
		matched, failure := MatchPath(test.pattern, test.path)
		if failure != nil || matched != test.matched {
			t.Errorf("MatchPath(%q, %q) answered %v, %v, want %v", test.pattern, test.path, matched, failure, test.matched)
		}
	}
	for _, pattern := range []string{"", "/", "/wire/", "wire//", "./wire", "wire/../x", "[wire"} {
		if _, failure := MatchPath(pattern, "wire/a"); failure == nil {
			t.Errorf("MatchPath accepted the pattern %q, which names no path", pattern)
		}
	}
}
