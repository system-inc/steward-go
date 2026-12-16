package steward

import (
	"context"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/system-inc/steward-go/source/report"
)

// TestSecretPatternsMatchByWholeParts holds a secret pattern to the contract's matching: a part matches one part of the
// path, a `*` any run of characters within it, a leading dot among them and none at all, and a `**` part any number of
// whole parts, none among them.
func TestSecretPatternsMatchByWholeParts(t *testing.T) {
	t.Parallel()
	for _, each := range []struct {
		pattern string
		path    string
		matches bool
	}{
		{".env", ".env", true},
		{".env", "notes/.env", false},
		{".env", ".env.local", false},
		{"**/.env", ".env", true},
		{"**/.env", "a/b/.env", true},
		{"**/.env", "a/b/.env/x", false},
		{"secrets/**", "secrets/key", true},
		{"secrets/**", "secrets/deep/key", true},
		{"secrets/**", "secrets", true},
		{"secrets/**", "source/secrets/key", false},
		{"*.pem", "server.pem", true},
		{"*.pem", ".pem", true},
		{"*.pem", "keys/server.pem", false},
		{"*", ".hidden", true},
		{"a*b*c", "aXbYc", true},
		{"a*b*c", "acb", false},
		{"**", "any/path/at/all", true},
		{"**/**/key", "key", true},
		{"**/keys/**/*.pem", "x/keys/y/z/server.pem", true},
		{"**/keys/**/*.pem", "x/keys/server.pem", true},
		{"**/keys/**/*.pem", "x/locks/server.pem", false},
	} {
		if matched := matchesSecretPattern(each.pattern, each.path); matched != each.matches {
			t.Errorf("matchesSecretPattern(%q, %q) is %t, want %t", each.pattern, each.path, matched, each.matches)
		}
	}
}

// TestSecretPatternsMatchDeepPathsQuickly holds a pattern of many `**` parts against a path as deep as a copy holds
// to an answer read in one pass over the pairs, so a change can't make the step try every way the parts split.
func TestSecretPatternsMatchDeepPathsQuickly(t *testing.T) {
	t.Parallel()
	pattern := strings.Repeat("**/a/", 5) + "**/missing"
	path := strings.Repeat("a/", 127) + "a"
	if matchesSecretPattern(pattern, path) {
		t.Errorf("matchesSecretPattern(%q, a path of a parts) matched, and the path holds no missing part", pattern)
	}
}

// TestDeclaredPathsAreHeldToTheirGrammar refuses a project whose caches or secret patterns a declaration couldn't hold,
// naming why: one twice, one outside its grammar, a cache that is .git or inside it, and more than 64; and refuses a
// project step named Secrets, the library's own.
func TestDeclaredPathsAreHeldToTheirGrammar(t *testing.T) {
	t.Parallel()
	many := make([]string, report.CachesBound+1)
	for index := range many {
		many[index] = fmt.Sprintf("cache-%d", index)
	}
	verify := &Command{Steps: []Step{{Name: "Tests", Phase: report.PhaseTest, Run: func(*Context) error { return nil }}}}
	for _, each := range []struct {
		name    string
		project Project
		says    string
	}{
		{"a cache twice", Project{Name: "example", Verify: verify, Caches: []string{".cache", ".cache"}}, "declares the cache .cache twice"},
		{"a cache outside the grammar", Project{Name: "example", Verify: verify, Caches: []string{"../outside"}}, `the project's cache "../outside" is outside`},
		{"a cache that is .git", Project{Name: "example", Verify: verify, Caches: []string{".git"}}, "the cache .git is git's own directory"},
		{"a cache inside .git", Project{Name: "example", Verify: verify, Caches: []string{".git/steward"}}, "the cache .git/steward is git's own directory"},
		{"more than 64 caches", Project{Name: "example", Verify: verify, Caches: many}, "declares 65 caches, and a declaration holds at most 64"},
		{"a secret pattern twice", Project{Name: "example", Verify: verify, Secrets: []string{".env", ".env"}}, "declares the secret pattern .env twice"},
		{"a secret pattern outside the grammar", Project{Name: "example", Verify: verify, Secrets: []string{"keys/***"}}, `the project's secret pattern "keys/***" is outside`},
		{"an absolute secret pattern", Project{Name: "example", Verify: verify, Secrets: []string{"/etc/key"}}, `the project's secret pattern "/etc/key" is outside`},
		{"more than 64 secret patterns", Project{Name: "example", Verify: verify, Secrets: many}, "declares 65 secret patterns, and a declaration holds at most 64"},
		{"a step named Secrets", Project{Name: "example", Verify: &Command{Steps: []Step{{Name: SecretsStepName, Phase: report.PhasePreflight, Run: func(*Context) error { return nil }}}}}, "names a step Secrets, which is the library's own step's name"},
	} {
		problem := validateProject(each.project)
		if problem == nil || !strings.Contains(problem.Error(), each.says) {
			t.Errorf("%s: validateProject answered %v, want it to say %q", each.name, problem, each.says)
		}
	}
	if problem := validateProject(Project{Name: "example", Verify: verify, Caches: []string{".cache", "build/go"}, Secrets: []string{"**/*.pem", ".env"}}); problem != nil {
		t.Errorf("a project declaring caches and secret patterns that read is refused: %v", problem)
	}
}

// TestSecretsStepJudgesTheChangesCommit lists the files of STEWARD_CHANGE_COMMIT's tree from git's own objects, with no
// git program, a tool runner that runs nothing, and names each a pattern matches, so the change judged is the commit
// the runner named and never the checkout's index.
func TestSecretsStepJudgesTheChangesCommit(t *testing.T) {
	t.Parallel()
	root, _, change := changeTreeCheckout(t, map[string]committedFile{
		"README.md":        regular("hello\n"),
		"config/.env":      regular("TOKEN=committed\n"),
		"config/server.go": regular("package config\n"),
	})
	ran := runVerifyStep(t, "verify", root, map[string]string{VariableChangeCommit: change}, ToolRunner{}, Project{
		Name: "example", Secrets: []string{"**/.env"},
		Verify: &Command{Steps: []Step{{Name: "Tests", Phase: report.PhaseTest, Run: func(*Context) error { return nil }}}},
	})
	expectScratchRun(t, ran, 1,
		"Started Secrets", "Finding config/.env Secrets", "Failure", "Ended Secrets Failed", "Ended Tests Skipped", "End Failed",
	)
	if len(ran.failures) != 1 || !strings.Contains(ran.failures[0], "the tree tracks 1 file a declared secret pattern names") {
		t.Errorf("the failures are %q, want one counting the one file", ran.failures)
	}
	if strings.Contains(ran.stderr, "TOKEN=committed") {
		t.Errorf("standard error carries what the secret holds:\n%s", ran.stderr)
	}
}

// TestSecretsStepFailsAListItCantRead fails the step when git can't list the checkout's index, since a tree never shown
// to hold no secret is never passed.
func TestSecretsStepFailsAListItCantRead(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	broken := ToolRunner{
		Find: func(name string) (string, error) { return "/fake/bin/" + name, nil },
		Run: func(_ context.Context, command ToolCommand) (ToolExit, error) {
			_, failure := io.WriteString(command.StandardError, "fatal: not a git repository\n")
			return ToolExit{Code: 128}, failure
		},
	}
	ran := runVerifyStep(t, "verify", root, map[string]string{}, broken, Project{
		Name: "example", Secrets: []string{".env"},
		Verify: &Command{Steps: []Step{{Name: "Tests", Phase: report.PhaseTest, Run: func(*Context) error { return nil }}}},
	})
	expectScratchRun(t, ran, 1, "Started Secrets", "Failure", "Ended Secrets Failed", "Ended Tests Skipped", "End Failed")
	if len(ran.failures) != 1 || !strings.Contains(ran.failures[0], "the files the tree tracks can't be listed: git ls-files exited 128") {
		t.Errorf("the failures are %q, want one saying the list can't be read", ran.failures)
	}
}

// TestIndexFilesListEachFileOnce reads `git ls-files -z --stage` as the Secrets step does: a path in conflict, listed at
// each of its stages, once, and a gitlink, a submodule's directory, not at all.
func TestIndexFilesListEachFileOnce(t *testing.T) {
	t.Parallel()
	object := strings.Repeat("a", 40)
	listed := "100644 " + object + " 0\t.env\x00" +
		"100644 " + object + " 1\tconflict.txt\x00" + "100644 " + object + " 2\tconflict.txt\x00" + "100644 " + object + " 3\tconflict.txt\x00" +
		"160000 " + object + " 0\tlibrary\x00" +
		"100755 " + object + " 0\ttools/run.sh\x00"
	if files := strings.Join(indexFiles(listed), ","); files != ".env,conflict.txt,tools/run.sh" {
		t.Errorf("indexFiles listed %s, want .env,conflict.txt,tools/run.sh", files)
	}
}
