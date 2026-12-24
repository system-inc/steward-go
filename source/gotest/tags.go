package gotest

import (
	"errors"
	"fmt"
	"go/build/constraint"
	"io/fs"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// A project's tests come in four tiers, told apart by where the code under test runs, as nexus names them
// (libraries/nexus/source/steward/proctor/StewardTestTiers.ts at a440e50):
//
//   - Unit: in the test's own process, with fakes around it. Verify runs it on every change.
//   - Integration: the project's pieces together, still sealed. Verify runs it on every change.
//   - WebBrowser: a page in a real browser on this machine. `steward test web-browser` runs it, and verify never does.
//   - Deployed: a real deployment over the real network. `steward test deployed` runs it, and verify never does.
//
// In Go a test file's tier is its build tag: a Unit file has none, and each other tier's file is built only under its
// tag, as `//go:build integration`, beside any platform it is built for, as `//go:build darwin && integration`. A file
// with no tag is built under every tag set, so a tier's step runs through RunTier, which builds Unit with no tag and
// runs every other tier with its tag and an exact -run of the tests its own files define, so each step runs its tier's
// tests and no other's. Each tag is nexus's word for its tier in a test file's name wherever Go allows it, and a dash,
// which no build tag holds, is written as an underscore, so a tier's command word is its tag with each underscore a
// dash.

// The build tags of every tier but Unit, whose files carry none.
const (
	// IntegrationTag builds a test file of the Integration tier: the project's pieces together, still sealed, which
	// verify runs on every change beside the Unit tier.
	IntegrationTag = "integration"
	// WebBrowserTag builds a test file of the WebBrowser tier: a page in a real browser on this machine, which
	// `steward test web-browser` runs and verify never does.
	WebBrowserTag = "web_browser"
	// DeployedTag builds a test file of the Deployed tier: a real deployment over the real network, which
	// `steward test deployed` runs and verify never does.
	DeployedTag = "deployed"
)

// tierTags are the tags of every tier but Unit, each a tier's own.
var tierTags = []string{IntegrationTag, WebBrowserTag, DeployedTag}

// tagPattern is one build tag as go reads one: letters, digits, underscores and dots.
var tagPattern = regexp.MustCompile(`^[A-Za-z0-9_.]+$`)

// tagsArguments are tags as go is handed them, one word, `-tags=<tag>,<tag>`, the tags sorted, and none for no tags.
// go writes the tags into each test binary's build information as they are given, and keys the binary's cached test
// results on that information, so the same tags in another order would keep a second cache; sorted, every go a plan
// runs keys on one spelling.
func tagsArguments(tags []string) []string {
	if len(tags) == 0 {
		return nil
	}
	return []string{"-tags=" + strings.Join(slices.Sorted(slices.Values(tags)), ",")}
}

// goTestTags are the tags one go test of the plan is built with: the plan's, and beside them job's own for a go test of
// a test job, nil for any other. They are one list, since go takes one -tags and a second replaces the first.
func goTestTags(plan Plan, job *TestJob) []string {
	if job == nil {
		return plan.Tags
	}
	return slices.Concat(plan.Tags, job.Tags)
}

// everyTag is each tag any go test of the plan is built with, the plan's and its jobs', once.
func everyTag(plan Plan) []string {
	tags := slices.Clone(plan.Tags)
	for _, job := range plan.Jobs {
		tags = append(tags, job.Tags...)
	}
	return slices.Compact(slices.Sorted(slices.Values(tags)))
}

// checkTags refuses tags go can't be handed as one word: an empty tag, one holding what no build tag holds, such as a
// dash, a comma or a space, and one given twice. whose names whose tags they are, as a refusal says it.
func checkTags(tags []string, whose string) error {
	seen := map[string]bool{}
	for _, tag := range tags {
		switch {
		case tag == "":
			return fmt.Errorf("gotest: %s tags hold an empty one, and a build tag names something", whose)
		case !tagPattern.MatchString(tag):
			return fmt.Errorf("gotest: %s tag %q isn't a build tag, which holds letters, digits, underscores and "+
				"dots alone", whose, tag)
		case seen[tag]:
			return fmt.Errorf("gotest: %s tags name %s twice", whose, tag)
		}
		seen[tag] = true
	}
	return nil
}

// checkPlanTags refuses a plan whose tags or a test job's go can't be handed (checkTags), a job's tag the plan builds
// with already, and flags of the plan's or a job's that hand go tags of their own (checkFlagsHoldNoTags).
func checkPlanTags(plan Plan) error {
	if tagsError := checkTags(plan.Tags, "the plan's"); tagsError != nil {
		return tagsError
	}
	if flagsError := checkFlagsHoldNoTags(plan.Flags, "the plan's"); flagsError != nil {
		return flagsError
	}
	for _, job := range plan.Jobs {
		whose := fmt.Sprintf("the test job %q's", job.Name)
		if tagsError := checkTags(job.Tags, whose); tagsError != nil {
			return tagsError
		}
		for _, tag := range job.Tags {
			if slices.Contains(plan.Tags, tag) {
				return fmt.Errorf("gotest: %s tags name %s, which the plan builds every go test with", whose, tag)
			}
		}
		if flagsError := checkFlagsHoldNoTags(job.Flags, whose); flagsError != nil {
			return flagsError
		}
	}
	return nil
}

// checkModulesPlan refuses a modules plan whose tags go can't be handed (checkTags), whose flags hand go tags of their
// own (checkFlagsHoldNoTags), or whose VetTags name a set that is empty, that is the plan's Tags, which every module is
// vetted with already, or that another set names too, each set read as its tags sorted, as go is handed them.
func checkModulesPlan(plan ModulesPlan) error {
	if tagsError := checkTags(plan.Tags, "the plan's"); tagsError != nil {
		return tagsError
	}
	if flagsError := checkFlagsHoldNoTags(plan.Flags, "the plan's"); flagsError != nil {
		return flagsError
	}
	vetted := map[string]bool{strings.Join(tagsArguments(plan.Tags), ""): true}
	for _, tags := range plan.VetTags {
		if len(tags) == 0 {
			return errors.New("gotest: the plan's VetTags name an empty set, and a set vets the files of a tier's tags")
		}
		if tagsError := checkTags(tags, "a set of the plan's VetTags"); tagsError != nil {
			return tagsError
		}
		word := strings.Join(tagsArguments(tags), "")
		if vetted[word] {
			return fmt.Errorf("gotest: the plan's VetTags name the set %s, which the plan vets with already, as its "+
				"Tags or another set", strings.TrimPrefix(word, "-tags="))
		}
		vetted[word] = true
	}
	return nil
}

// checkTierTagsIn reads the test files of module in tree, the tree a step judges, for a build constraint that negates
// a tier's tag (negatedTierTags), and writes a Finding with the rule TierTag at each one's constraint, and, when any
// does, a Failure of the module naming them, answering whether any did. directories, relative to the root, are the
// packages to read alone; none reads every package of the module as `./...` finds them (moduleDirectories). A file
// that can't be read answers an error.
//
// A file built only without a tier's tag drops out of every go built with it: a file that says `//go:build
// !integration` runs in the Unit step and never in the Integration step, and verify's build and vet, built with
// IntegrationTag, never see it.
func checkTierTagsIn(stepContext *steward.Context, tree *os.Root, module string, directories []string) (bool, error) {
	if len(directories) == 0 {
		walked, failure := moduleDirectories(tree, module)
		if failure != nil {
			return false, failure
		}
		directories = walked
	}
	said := []string{}
	for _, directory := range directories {
		entries, failure := fs.ReadDir(tree.FS(), directory)
		// A directory the tree doesn't hold has no test file to read, and the go run over it says why it can't be run.
		if errors.Is(failure, fs.ErrNotExist) {
			continue
		}
		if failure != nil {
			return false, fmt.Errorf("gotest: the test files of %s can't be listed: %w", directory, failure)
		}
		for _, entry := range entries {
			if !entry.Type().IsRegular() || !strings.HasSuffix(entry.Name(), "_test.go") {
				continue
			}
			file := path.Join(directory, entry.Name())
			contents, failure := fs.ReadFile(tree.FS(), file)
			if failure != nil {
				return false, fmt.Errorf("gotest: the test file %s can't be read: %w", file, failure)
			}
			line, constraintLine, negated := negatedTierTags(string(contents))
			if len(negated) == 0 {
				continue
			}
			named := "the tier tag " + negated[0]
			if len(negated) > 1 {
				named = "the tier tags " + strings.Join(negated, " and ")
			}
			message := fmt.Sprintf("the build constraint %q negates %s, so this test file drops out of every go "+
				"built with the tag: verify's build and vet never see it, and the tier's step never runs it; a test "+
				"file of a tier names its tag, and a Unit test file names none", constraintLine, named)
			if failure := stepContext.Finding(report.Finding{File: new(file), Line: new(line), Column: new(uint64(1)),
				Rule: "TierTag", Message: message}); failure != nil {
				return false, failure
			}
			said = append(said, fmt.Sprintf("%s:%d: %s", file, line, constraintLine))
		}
	}
	if len(said) == 0 {
		return false, nil
	}
	return true, stepContext.Failure(report.Failure{
		Where: new(module),
		Message: fmt.Sprintf("%s holds test files that negate a tier's tag, so verify's build and vet, built with "+
			"it, leave them out", module),
		Lines: report.FailureLines(said),
	})
}

// moduleDirectories are the directories of module in tree that `./...` reads, relative to the root: the module's own
// and each under it, but those go leaves out of a pattern, a testdata or vendor directory and one whose name starts
// with `.` or `_`, and those holding a go.mod of their own, another module's, each with everything under it.
func moduleDirectories(tree *os.Root, module string) ([]string, error) {
	directories := []string{}
	// A module the tree doesn't hold has no directory to read, and the go run in it says why it can't be run.
	if _, statFailure := fs.Stat(tree.FS(), module); errors.Is(statFailure, fs.ErrNotExist) {
		return directories, nil
	}
	walkError := fs.WalkDir(tree.FS(), module, func(directory string, entry fs.DirEntry, failure error) error {
		if failure != nil {
			return failure
		}
		if !entry.IsDir() {
			return nil
		}
		if directory != module {
			name := entry.Name()
			if name == "testdata" || name == "vendor" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
				return fs.SkipDir
			}
			if _, statFailure := fs.Stat(tree.FS(), path.Join(directory, "go.mod")); statFailure == nil {
				return fs.SkipDir
			}
		}
		directories = append(directories, directory)
		return nil
	})
	if walkError != nil {
		return nil, fmt.Errorf("gotest: the directories of %s can't be read: %w", module, walkError)
	}
	return directories, nil
}

// negatedTierTags reads a Go file's build constraint, the `//go:build` line among the line comments and blank lines
// above its package clause, where go reads one, and answers its line, from 1, the line itself, and the tier tags it
// negates, each once in tierTags' order: a tag under an odd count of `!`, as `!integration` or `!(darwin &&
// integration)`, where the file is built only when the tag is off. A file with no constraint, or one that doesn't
// parse, which go vet's own check reports, negates none.
func negatedTierTags(contents string) (uint64, string, []string) {
	for index, line := range strings.Split(contents, "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line != "" && !strings.HasPrefix(line, "//") {
			break
		}
		if !constraint.IsGoBuild(line) {
			continue
		}
		expression, failure := constraint.Parse(line)
		if failure != nil {
			return 0, "", nil
		}
		found := map[string]bool{}
		markNegated(expression, false, found)
		negated := []string{}
		for _, tag := range tierTags {
			if found[tag] {
				negated = append(negated, tag)
			}
		}
		return uint64(index + 1), line, negated
	}
	return 0, "", nil
}

// markNegated marks in found each tier tag expression holds under an odd count of `!`, negated telling whether
// expression itself stands under one.
func markNegated(expression constraint.Expr, negated bool, found map[string]bool) {
	switch node := expression.(type) {
	case *constraint.NotExpr:
		markNegated(node.X, !negated, found)
	case *constraint.AndExpr:
		markNegated(node.X, negated, found)
		markNegated(node.Y, negated, found)
	case *constraint.OrExpr:
		markNegated(node.X, negated, found)
		markNegated(node.Y, negated, found)
	case *constraint.TagExpr:
		if negated && slices.Contains(tierTags, node.Tag) {
			found[node.Tag] = true
		}
	}
}

// checkFlagsHoldNoTags refuses flags that hand go its tags, `-tags` or `--tags`, alone or with its value joined by `=`.
// go takes a flag's last value, and a second -tags replaces the first rather than adding to it, so a flag beside the
// plan's own Tags would build without them, and the tags would no longer reach every go of the run alike: they are
// given as Tags alone. whose names whose flags they are, as a refusal says it.
func checkFlagsHoldNoTags(flags []string, whose string) error {
	for _, flag := range flags {
		name, _, _ := strings.Cut(flag, "=")
		if name == "-tags" || name == "--tags" {
			return fmt.Errorf("gotest: %s flags hand go %s, and a build's tags are given as Tags alone, since a "+
				"second -tags replaces the first rather than adding to it", whose, flag)
		}
	}
	return nil
}
