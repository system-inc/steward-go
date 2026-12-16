package steward

import (
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/system-inc/steward-go/source/report"
)

// nexusGitFile is the file holding the variables Nexus's git leaves out of an inherited repository. It is nexus's,
// which this repository pins as a submodule.
const nexusGitFile = "../../libraries/nexus/source/version-control/Git.ts"

// TestTheRepositoryVariablesAreNexussOwn holds gitRepositoryVariables to the names Nexus's repositoryVariables set
// holds, in its order, so a hook's variable that one kit leaves out and the other hands on can't point the two at
// different repositories.
func TestTheRepositoryVariablesAreNexussOwn(t *testing.T) {
	t.Parallel()
	text, failure := os.ReadFile(filepath.FromSlash(nexusGitFile))
	if failure != nil {
		t.Fatalf("reading %s: %v", nexusGitFile, failure)
	}
	block := regexp.MustCompile(`(?s)const repositoryVariables: ReadonlySet<string> = new Set\(\[(.*?)\]\);`).FindSubmatch(text)
	if block == nil {
		t.Fatalf("%s holds no repositoryVariables set", nexusGitFile)
	}
	var nexus []string
	for _, name := range regexp.MustCompile(`'([A-Z_]+)'`).FindAllSubmatch(block[1], -1) {
		nexus = append(nexus, string(name[1]))
	}
	if len(nexus) == 0 || !slices.Equal(gitRepositoryVariables, nexus) {
		t.Errorf("gitRepositoryVariables is %v, and Nexus's repositoryVariables is %v", gitRepositoryVariables, nexus)
	}
}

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
		// The rows of Nexus's own table, so the two hold the matcher to the same cases.
		{".env", "workers/.env", false},
		{"**/.env", "workers/api/.env", true},
		{"config/*.pem", "config/server.pem", true},
		{"config/*.pem", "config/keys/server.pem", false},
		{"*.key", ".hidden.key", true},
		{".env*", ".env", true},
		{"*secret*", "my-secret-file", true},
		{"secrets/**", "secrets/a/b.txt", true},
		{"secrets/**", "secretsx/a", false},
		{"keys/**/*.pem", "keys/a/b/c.pem", true},
		{"a/b/c", "a/b", false},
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
// the runner named and never the checkout's index. It never enters a gitlink: a secret in a submodule the history holds
// is its own steward's to find, and a submodule whose commit the history lacks is listed all the same.
func TestSecretsStepJudgesTheChangesCommit(t *testing.T) {
	t.Parallel()
	root, gitDirectory := writeCheckout(t, "")
	pinned := writeSubmoduleRepository(t, filepath.Join(gitDirectory, "modules", "library"), map[string]committedFile{
		".env": regular("TOKEN=the submodule's\n"), "config/.env": regular("TOKEN=the submodule's\n"),
	})
	change := (&objectWriter{t: t, gitDirectory: gitDirectory}).commit("area: a change", map[string]committedFile{
		".gitmodules":      regular("[submodule \"library\"]\n\tpath = vendor/library\n[submodule \"unfetched\"]\n\tpath = vendor/unfetched\n"),
		"README.md":        regular("hello\n"),
		"config/.env":      regular("TOKEN=committed\n"),
		"config/server.go": regular("package config\n"),
		"vendor/library":   {mode: gitlinkMode, content: pinned},
		"vendor/unfetched": {mode: gitlinkMode, content: pinnedCommit},
	})
	ran := runVerifyStep(t, "verify", root, map[string]string{VariableChangeCommit: change}, ToolRunner{}, Project{
		Name: "example", Secrets: []string{"**/.env", "vendor/**"},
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

// TestSecretsStepHoldsAHistoryBehind lists nothing for a change the history lacks: it holds the run, NotNow, when
// STEWARD_GIT_REPOSITORY is a repository that lacks it, and refuses it when that is no repository or can't be read, or
// when the history is the checkout's own, each naming the change, as the change's copied tree does.
func TestSecretsStepHoldsAHistoryBehind(test *testing.T) {
	test.Parallel()
	for _, row := range historyBehindRows {
		test.Run(row.name, func(test *testing.T) {
			test.Parallel()
			root, _ := writeCheckout(test, "")
			variables := historyBehindVariables(test, root, row.history, map[string]string{})
			ran := runVerifyStepIn(test, "verify", root, variables, ToolRunner{}, test.TempDir(), Project{
				Name: "example", Secrets: []string{".env"},
				Verify: &Command{Steps: []Step{{Name: "Tests", Phase: report.PhaseTest, Run: func(*Context) error { return nil }}}},
			})
			expectHistoryBehind(test, ran.exit, ran.stderr, row.exit, row.saying)
		})
	}
}

// TestSecretsStepReadsTheIndexTheCommitRecords lists the index GIT_INDEX_FILE names when it is set, as git does, so
// under a commit hook the step judges the temporary index the commit records: a secret staged there alone, and never in
// the checkout's own index, is found, whether the variable names the index from the project's root or absolutely. The
// other variables naming a repository are still left out, so a GIT_DIR naming another repository, whose index tracks a
// secret, moves nothing, alone or with a GIT_WORK_TREE naming that repository's work tree, as a hook hands them on.
func TestSecretsStepReadsTheIndexTheCommitRecords(t *testing.T) {
	t.Parallel()
	git := newSealedGit(t)
	root := filepath.Join(t.TempDir(), "checkout")
	git.committedCheckout(root, false)
	// Another repository whose own index tracks a .env, which a GIT_DIR naming it would list.
	elsewhere := filepath.Join(t.TempDir(), "elsewhere")
	git.committedCheckout(elsewhere, false)
	if failure := os.WriteFile(filepath.Join(elsewhere, ".env"), []byte("TOKEN=elsewhere\n"), 0o644); failure != nil {
		t.Fatal(failure)
	}
	git.run(elsewhere, "add", ".env")
	if failure := os.WriteFile(filepath.Join(root, ".env"), []byte("TOKEN=staged in the commit's index\n"), 0o644); failure != nil {
		t.Fatal(failure)
	}
	// The commit's own index is the checkout's, copied, with .env staged in it alone, as `git commit .env` makes one.
	index, failure := os.ReadFile(filepath.Join(root, ".git", "index"))
	if failure != nil {
		t.Fatal(failure)
	}
	if failure := os.WriteFile(filepath.Join(root, ".git", "next-index"), index, 0o644); failure != nil {
		t.Fatal(failure)
	}
	staging := exec.Command(git.program, "add", ".env")
	staging.Dir = root
	staging.Env = []string{"HOME=" + git.home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_INDEX_FILE=.git/next-index"}
	if said, failure := staging.CombinedOutput(); failure != nil {
		t.Fatalf("staging .env in the commit's index: %v\n%s", failure, said)
	}
	if listed := git.run(root, "ls-files", ".env"); listed != "" {
		t.Fatalf("the checkout's own index holds %q, and the test needs .env staged in the commit's index alone", listed)
	}
	tools := ToolRunner{Find: exec.LookPath, Run: runToolCommand}
	project := Project{
		Name: "example", Secrets: []string{".env"},
		Verify: &Command{Steps: []Step{{Name: "Tests", Phase: report.PhaseTest, Run: func(*Context) error { return nil }}}},
	}
	sealed := map[string]string{"HOME": git.home, "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.DevNull}
	for _, each := range []struct {
		name      string
		variables map[string]string
		exit      int
		want      []string
	}{
		{"with no GIT_INDEX_FILE, the checkout's own index", map[string]string{}, 0,
			[]string{"Started Secrets", "Ended Secrets Passed", "Started Tests", "Ended Tests Passed", "End Passed"}},
		{"with GIT_DIR naming another repository, the checkout's own index", map[string]string{"GIT_DIR": filepath.Join(elsewhere, ".git")}, 0,
			[]string{"Started Secrets", "Ended Secrets Passed", "Started Tests", "Ended Tests Passed", "End Passed"}},
		{"with GIT_DIR and GIT_WORK_TREE naming another repository, the checkout's own index", map[string]string{"GIT_DIR": filepath.Join(elsewhere, ".git"), "GIT_WORK_TREE": elsewhere}, 0,
			[]string{"Started Secrets", "Ended Secrets Passed", "Started Tests", "Ended Tests Passed", "End Passed"}},
		{"with GIT_INDEX_FILE from the root", map[string]string{"GIT_INDEX_FILE": ".git/next-index"}, 1,
			[]string{"Started Secrets", "Finding .env Secrets", "Failure", "Ended Secrets Failed", "Ended Tests Skipped", "End Failed"}},
		{"with GIT_INDEX_FILE absolute", map[string]string{"GIT_INDEX_FILE": filepath.Join(root, ".git", "next-index")}, 1,
			[]string{"Started Secrets", "Finding .env Secrets", "Failure", "Ended Secrets Failed", "Ended Tests Skipped", "End Failed"}},
	} {
		variables := maps.Clone(sealed)
		maps.Copy(variables, each.variables)
		ran := runVerifyStep(t, "verify", root, variables, tools, project)
		if ran.exit != each.exit || strings.Join(ran.objects, "\n") != strings.Join(each.want, "\n") {
			t.Errorf("%s: exit %d with\n  %s\nwant exit %d with\n  %s\nstandard error:\n%s", each.name, ran.exit, strings.Join(ran.objects, "\n  "), each.exit, strings.Join(each.want, "\n  "), ran.stderr)
		}
	}
}

// TestSecretsStepPassesOverASubmoduleInTheIndex lists the checkout's index with git, a submodule added to it, and names
// nothing under the submodule's folder for a pattern that names that folder: its path is a gitlink, no file of the
// tree's, and what it holds is its own steward's to judge, as the change's commit's listing leaves it.
func TestSecretsStepPassesOverASubmoduleInTheIndex(t *testing.T) {
	t.Parallel()
	git := newSealedGit(t)
	library := filepath.Join(t.TempDir(), "library")
	git.committedCheckout(library, false)
	root := filepath.Join(t.TempDir(), "checkout")
	git.committedCheckout(root, false)
	git.run(root, "-c", "protocol.file.allow=always", "submodule", "add", "--quiet", library, "vendor/library")
	git.run(root, "commit", "--quiet", "--message", "area: a vendored library")
	if listed := git.run(root, "ls-files", "--stage", "vendor/library"); !strings.HasPrefix(listed, "160000 ") {
		t.Fatalf("the checkout's index lists %q for the submodule, and the test needs its gitlink", listed)
	}
	ran := runVerifyStep(t, "verify", root, map[string]string{"HOME": git.home, "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.DevNull}, ToolRunner{Find: exec.LookPath, Run: runToolCommand}, Project{
		Name: "example", Secrets: []string{"vendor/**"},
		Verify: &Command{Steps: []Step{{Name: "Tests", Phase: report.PhaseTest, Run: func(*Context) error { return nil }}}},
	})
	expectScratchRun(t, ran, 0, "Started Secrets", "Ended Secrets Passed", "Started Tests", "Ended Tests Passed", "End Passed")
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
