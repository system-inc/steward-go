package steward

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/system-inc/steward-go/source/report"
)

// changeCheckout is a checkout whose history holds a base and a change made on it, the change's first parent
// the base, as a runner's merge is: the change modifies one file, adds one, deletes one and renames one unchanged.
func changeCheckout(t *testing.T) (root string, base string, change string) {
	t.Helper()
	root, gitDirectory := writeCheckout(t, "")
	writer := &objectWriter{t: t, gitDirectory: gitDirectory}
	base = writer.commit("base", map[string]committedFile{
		"README.md":       regular("hello\n"),
		"source/a.go":     regular("package source\n"),
		"source/old.go":   regular("package source // old\n"),
		"tools/remove.sh": executable("#!/bin/sh\n"),
	})
	change = writer.write(objectCommit, commitOn(writer.tree(map[string]committedFile{
		"README.md":     regular("hello\n"),
		"source/a.go":   regular("package source // changed\n"),
		"source/new.go": regular("package source // old\n"),
		"wire/added.go": regular("package wire\n"),
	}, ""), "change", base))
	return root, base, change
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

// TestChangedPathsReadsAPreviewsOrALocalRunsChange reads every path a change touches on a Preview and a Local run,
// sorted: one modified, one added, one deleted, and both sides of a rename.
func TestChangedPathsReadsAPreviewsOrALocalRunsChange(t *testing.T) {
	t.Parallel()
	root, base, change := changeCheckout(t)
	for _, runReason := range []string{"Preview", "Local"} {
		read := readChange(t, root, map[string]string{"STEWARD_RUN_REASON": runReason, "STEWARD_BASE_COMMIT": base, "STEWARD_CHANGE_COMMIT": change})
		want := "source/a.go source/new.go source/old.go tools/remove.sh wire/added.go"
		if !read.Known || strings.Join(read.Paths, " ") != want || read.Whole != "" {
			t.Errorf("%s read %+v, want the paths %s", runReason, read, want)
		}
	}
}

// TestChangedPathsIsWholeOffPreviewAndLocal reads no change on Integrate, which judges the whole tree, nor on Warm,
// ReleaseCandidate and Integrated, which judge one commit, each saying its run reason.
func TestChangedPathsIsWholeOffPreviewAndLocal(t *testing.T) {
	t.Parallel()
	root, base, change := changeCheckout(t)
	for _, runReason := range []string{"Integrate", "Warm", "Integrated", "ReleaseCandidate"} {
		variables := map[string]string{"STEWARD_RUN_REASON": runReason, "STEWARD_BASE_COMMIT": base, "STEWARD_CHANGE_COMMIT": change}
		if runReason == "ReleaseCandidate" {
			// A ReleaseCandidate run names the base alone, and one with a change commit is refused before any step.
			delete(variables, "STEWARD_CHANGE_COMMIT")
		}
		read := readChange(t, root, variables)
		if read.Known || len(read.Paths) > 0 || !strings.Contains(read.Whole, "a run whose reason is "+runReason+" judges the whole tree") {
			t.Errorf("%s read %+v, want the whole tree, naming the run reason", runReason, read)
		}
	}
}

// TestChangedPathsIsWholeWithoutAChangeToRead reads no change on a Preview or a Local run that names no base, on a
// Local run of one commit, whose tree is the checkout's, and on one whose history doesn't hold its change, each saying
// why.
func TestChangedPathsIsWholeWithoutAChangeToRead(t *testing.T) {
	t.Parallel()
	root, base, change := changeCheckout(t)
	for _, test := range []struct {
		name      string
		variables map[string]string
		saying    string
	}{
		{"NoBase", map[string]string{"STEWARD_RUN_REASON": "Preview", "STEWARD_CHANGE_COMMIT": change}, "STEWARD_BASE_COMMIT is unset"},
		{"NoChange", map[string]string{"STEWARD_RUN_REASON": "Local", "STEWARD_BASE_COMMIT": base}, "STEWARD_CHANGE_COMMIT is unset"},
		{"Unread", map[string]string{"STEWARD_RUN_REASON": "Local", "STEWARD_BASE_COMMIT": base, "STEWARD_CHANGE_COMMIT": exampleBaseB}, "can't be read"},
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

// TestSkipUnlessChangedSkipsOnlyAReadChange skips a Preview's step when no path the change touches matches its
// patterns, naming them, runs it when one does, and never skips it on an Integrate run, whose change is never read.
func TestSkipUnlessChangedSkipsOnlyAReadChange(t *testing.T) {
	t.Parallel()
	root, base, change := changeCheckout(t)
	run := func(runReason string, patterns []string) (firstParentRun, error) {
		answered := error(nil)
		ran := runStepsWithFirstParent(t, root, map[string]string{"STEWARD_RUN_REASON": runReason, "STEWARD_BASE_COMMIT": base, "STEWARD_CHANGE_COMMIT": change}, []Step{
			{Name: "Guards", Phase: report.PhaseCheck, Run: func(stepContext *Context) error {
				answered = SkipUnlessChanged(stepContext, patterns)
				return answered
			}},
			{Name: "Tests", Phase: report.PhaseTest, Run: func(*Context) error { return nil }},
		})
		return ran, answered
	}
	ran, answered := run("Preview", []string{"*.md", "contract/"})
	var skip *skipped
	if !errors.As(answered, &skip) || skip.reason != "nothing the change from STEWARD_BASE_COMMIT touches matches *.md, contract/" {
		t.Errorf("a Preview touching no watched path answered %v, want a skip naming the patterns", answered)
	}
	expectObjects(t, ran, "Started FirstParent", "Ended FirstParent Passed", "Started Guards", "Ended Guards Skipped",
		"Started Tests", "Ended Tests Passed", "End Passed")
	for _, patterns := range [][]string{{"wire/"}, {"*.md", "old.go"}, {"tools/*.sh"}} {
		if _, answered := run("Preview", patterns); answered != nil {
			t.Errorf("a Preview touching a path %v watches answered %v, want the step to run", patterns, answered)
		}
	}
	if _, answered := run("Integrate", []string{"*.md", "contract/"}); answered != nil {
		t.Errorf("an Integrate run answered %v, want the step to run, since an Integrate run never judges less than the tree", answered)
	}
	for _, patterns := range [][]string{nil, {"../wire/"}, {"[wire"}} {
		for _, runReason := range []string{"Preview", "Integrate"} {
			ran, answered := run(runReason, patterns)
			if answered == nil || errors.As(answered, &skip) || ran.exit != 1 {
				t.Errorf("a %s watching %q answered %v and exited %d, want the step to fail", runReason, patterns, answered, ran.exit)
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

// scopeOf is the scope a step's end carries in ran, empty for none.
func scopeOf(ran firstParentRun, step string) string {
	if scope := ran.scopes[step]; scope != nil {
		return *scope
	}
	return ""
}

// TestAScopedStepEndsWithItsScope ends a Preview's step that read the change and said what part it judges with those
// words, each part said once and joined, and one that read the change and said nothing with words saying it may have
// judged less, so a step can't forget its scope; a step that said it judged the whole, or never read the change, ends
// with none, and so does a step that read it and ended Skipped, which judged nothing.
func TestAScopedStepEndsWithItsScope(t *testing.T) {
	t.Parallel()
	root, base, change := changeCheckout(t)
	preview := map[string]string{"STEWARD_RUN_REASON": "Preview", "STEWARD_BASE_COMMIT": base, "STEWARD_CHANGE_COMMIT": change}
	reading := func(then func(*Context) error) func(*Context) error {
		return func(stepContext *Context) error {
			if changed := stepContext.ChangedPaths(); !changed.Known {
				t.Errorf("the change read whole: %s", changed.Whole)
			}
			return then(stepContext)
		}
	}
	ran := runStepsWithFirstParent(t, root, preview, []Step{
		{Name: "Said", Phase: report.PhaseCheck, Run: reading(func(stepContext *Context) error {
			for _, words := range []string{"2 of 9 packages:\nthe 1 changed and their importers", "2 of 9 packages: the 1 changed and their importers", "1 of 9 packages: the 1 changed and their readers"} {
				if failure := stepContext.JudgesPart(words); failure != nil {
					return failure
				}
			}
			stepContext.JudgesWhole()
			return nil
		})},
		{Name: "Unsaid", Phase: report.PhaseCheck, Run: reading(func(*Context) error { return nil })},
		{Name: "Whole", Phase: report.PhaseCheck, Run: reading(func(stepContext *Context) error {
			stepContext.JudgesWhole()
			return nil
		})},
		{Name: "Unread", Phase: report.PhaseCheck, Run: func(*Context) error { return nil }},
		{Name: "Watching", Phase: report.PhaseCheck, Run: func(stepContext *Context) error {
			return SkipUnlessChanged(stepContext, []string{"wire/"})
		}},
		{Name: "Failing", Phase: report.PhaseTest, Run: reading(func(stepContext *Context) error {
			if failure := stepContext.JudgesPart("1 of 9 packages: the 1 changed and their readers"); failure != nil {
				return failure
			}
			return errors.New("a test failed")
		})},
	})
	if ran.exit != 1 {
		t.Fatalf("the run exited %d, want 1 for the step that failed:\n%s", ran.exit, ran.stderr)
	}
	for step, want := range map[string]string{
		"Said":     "2 of 9 packages: the 1 changed and their importers; 1 of 9 packages: the 1 changed and their readers",
		"Unsaid":   unsaidScope,
		"Whole":    "",
		"Unread":   "",
		"Watching": "",
		"Failing":  "1 of 9 packages: the 1 changed and their readers",
	} {
		if got := scopeOf(ran, step); got != want {
			t.Errorf("%s ended with the scope %q, want %q", step, got, want)
		}
	}
	// A person's terminal keeps the report back, so the step's line says its scope.
	if !strings.Contains(ran.stdout, "\nFailing Failed 0.0s, judged 1 of 9 packages: the 1 changed and their readers\n") {
		t.Errorf("the run said\n%s\nwant Failing's line to say its scope", ran.stdout)
	}
	// A step that reads the change, says a part and then skips itself judged nothing, so its end carries no scope.
	skipped := runStepsWithFirstParent(t, root, preview, []Step{{Name: "Skipping", Phase: report.PhaseTest, Run: reading(func(stepContext *Context) error {
		if failure := stepContext.JudgesPart("1 of 9 packages"); failure != nil {
			return failure
		}
		return Skip("nothing to test here")
	})}})
	if got := scopeOf(skipped, "Skipping"); got != "" || !slices.Contains(skipped.objects, "Ended Skipping Skipped") {
		t.Errorf("a step that skipped itself ended %v with the scope %q, want Skipped with none", skipped.objects, got)
	}
}

// TestAnIntegrateNeverEndsWithAScope ends no step of an Integrate run with a scope: the change is never read there, and
// a step that says it judges part of an Integrate run fails, since an Integrate run judges the whole tree.
func TestAnIntegrateNeverEndsWithAScope(t *testing.T) {
	t.Parallel()
	root, base, change := changeCheckout(t)
	integrate := map[string]string{"STEWARD_RUN_REASON": "Integrate", "STEWARD_BASE_COMMIT": base, "STEWARD_CHANGE_COMMIT": change}
	ran := runStepsWithFirstParent(t, root, integrate, []Step{{Name: "Tests", Phase: report.PhaseTest, Run: func(stepContext *Context) error {
		if changed := stepContext.ChangedPaths(); changed.Known {
			t.Errorf("an Integrate run read the change %v", changed.Paths)
		}
		return nil
	}}})
	expectObjects(t, ran, "Started FirstParent", "Ended FirstParent Passed", "Started Tests", "Ended Tests Passed", "End Passed")
	if got := scopeOf(ran, "Tests"); got != "" {
		t.Errorf("an Integrate run's step ended with the scope %q, want none", got)
	}
	answered := error(nil)
	ran = runStepsWithFirstParent(t, root, integrate, []Step{{Name: "Tests", Phase: report.PhaseTest, Run: func(stepContext *Context) error {
		answered = stepContext.JudgesPart("1 of 9 packages: the 1 changed and their readers")
		return answered
	}}})
	if !errors.Is(answered, ErrStepFailed) || scopeOf(ran, "Tests") != "" || ran.exit != 1 ||
		len(ran.failures) != 1 || !strings.Contains(ran.failures[0], "a run whose reason is Integrate judges the whole tree") {
		t.Errorf("an Integrate run's step judging part answered %v, exiting %d, with the Failures %q and the scope %q, want "+
			"it failed, naming the run reason, with no scope", answered, ran.exit, ran.failures, scopeOf(ran, "Tests"))
	}
}

// TestAScopePastItsBoundIsCut writes a scope past the report's bound cut to it, saying so, and the run reads whole and
// passes: the scope is a line, held as a reason is, and never refused at the step's end.
func TestAScopePastItsBoundIsCut(t *testing.T) {
	t.Parallel()
	root, base, change := changeCheckout(t)
	ran := runStepsWithFirstParent(t, root, map[string]string{"STEWARD_RUN_REASON": "Local", "STEWARD_BASE_COMMIT": base, "STEWARD_CHANGE_COMMIT": change},
		[]Step{{Name: "Tests", Phase: report.PhaseTest, Run: func(stepContext *Context) error {
			return stepContext.JudgesPart(strings.Repeat("s", 500))
		}}})
	got := scopeOf(ran, "Tests")
	if ran.exit != 0 || utf8.RuneCountInString(got) != report.TextBound || !strings.HasSuffix(got, "[cut from 500 characters]") {
		t.Errorf("a scope of 500 characters exited %d and ended as %q, want it cut to %d characters, saying so", ran.exit, got, report.TextBound)
	}
}
