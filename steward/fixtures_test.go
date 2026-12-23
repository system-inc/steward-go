package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/system-inc/steward-go/source/steward"
)

// TestTheFixturesOfANexusWithNoGitAreHeldToTheChange runs the Fixtures step over a tree whose nexus was laid with no
// .git of its own, its change and history handed by the runner, whether or not the root has a .git: nexus's steward directory laid as the change's commit
// holds it passes with no git asked, and one file changed, missing or added fails, naming it. With no change named, or a
// nexus with a .git, the checkout's git is asked.
func TestTheFixturesOfANexusWithNoGitAreHeldToTheChange(t *testing.T) {
	t.Parallel()
	const golden, contract = "libraries/nexus/source/steward/report/tests/Golden.json", "libraries/nexus/source/steward/contract/Report.md"
	committed := map[string]string{golden: "[]\n", contract: "report\n", "libraries/nexus/README.md": "nexus\n"}
	history := t.TempDir()
	change := commitFiles(t, history, committed)
	for _, row := range []struct {
		name string
		laid map[string]string
		// unnamed names no change.
		unnamed bool
		exit    int
		says    string
		asksGit bool
	}{
		{name: "AsPinned", laid: map[string]string{golden: "[]\n", contract: "report\n"}},
		{name: "Changed", laid: map[string]string{golden: "[1]\n", contract: "report\n"}, exit: 1, says: "was laid otherwise than the commit this repository pins on 1 path"},
		{name: "Missing", laid: map[string]string{golden: "[]\n"}, exit: 1, says: "was laid otherwise than the commit this repository pins on 1 path"},
		{name: "Added", laid: map[string]string{golden: "[]\n", contract: "report\n", "libraries/nexus/source/steward/Added.md": "added\n"}, exit: 1, says: "was laid otherwise than the commit this repository pins on 1 path"},
		{name: "NotLaid", laid: map[string]string{"go.mod": "module example\n"}, exit: 1, says: "was laid otherwise than the commit this repository pins on 2 paths"},
		{name: "RootWithGit", laid: map[string]string{".git/HEAD": change + "\n", golden: "[]\n", contract: "report\n"}},
		{name: "RootWithGitChanged", laid: map[string]string{".git/HEAD": change + "\n", golden: "[1]\n", contract: "report\n"}, exit: 1, says: "was laid otherwise than the commit this repository pins on 1 path"},
		{name: "NexusWithGit", laid: map[string]string{"libraries/nexus/.git": "gitdir: elsewhere\n", golden: "[]\n", contract: "report\n"}, exit: 1, says: "git names no submodule at libraries/nexus", asksGit: true},
		{name: "NoChangeNamed", laid: map[string]string{golden: "[]\n"}, unnamed: true, exit: 1, says: "git names no submodule at libraries/nexus", asksGit: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			for name, content := range row.laid {
				if failure := os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o755); failure != nil {
					t.Fatal(failure)
				}
				if failure := os.WriteFile(filepath.Join(root, name), []byte(content), 0o644); failure != nil {
					t.Fatal(failure)
				}
			}
			variables := map[string]string{steward.VariableChangeCommit: change, steward.VariableGitRepository: history}
			if row.unnamed {
				variables = map[string]string{}
			}
			tools := &directoryTools{}
			exit, stderr := runOneStep(t, root, variables, tools, t.TempDir(), "Fixtures", checkFixtures)
			if exit != row.exit || !strings.Contains(stderr, row.says) {
				t.Errorf("exited %d, want %d saying %q\n%s", exit, row.exit, row.says, stderr)
			}
			if asked := len(tools.ran) > 0; asked != row.asksGit {
				t.Errorf("the step ran %q, want git asked %t", tools.ran, row.asksGit)
			}
		})
	}
}
