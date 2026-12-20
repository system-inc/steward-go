package steward

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Holds a whole verify's tree lines to libraries/nexus/source/steward/contract/Commands.md, verify, Verdicts a local
// run keeps, step nine: each repository is keyed by its index's tree with every gitlink's commit written as the
// all-zero object name, a tree holding no gitlink keeping its name and every other tree named again as git names a
// tree object, in the repository's own object format. The cases are Nexus's VerdictCases.json `checkoutTrees`, which
// its own kit reads too, laid with the machine's own git in the test's temporary directory, sealed from its own setup
// (sealedGit), and the names are held to the ones git's own mktree gives the same trees.

// checkoutTreeCase is one case of verdictCasesFile's checkoutTrees, as a Go steward reads it.
type checkoutTreeCase struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Checkouts   []struct {
		Name         string                   `json:"name"`
		Repositories []checkoutTreeRepository `json:"repositories"`
		// Lines is nil where the checkout keeps and replays nothing.
		Lines []string `json:"lines"`
	} `json:"checkouts"`
	Alike bool `json:"alike"`
}

// checkoutTreeRepository is one repository a case lays, a submodule before the repository holding it: its path below
// the checkout's root, `.` for the root; each commit's files, laid over the last and committed with every change, a
// nested repository already laid committed as a gitlink at its HEAD; the files it stages the same way; and each
// gitlink it stages with nothing checked out, its path to the commit it names.
type checkoutTreeRepository struct {
	Path     string              `json:"path"`
	Commits  []map[string]string `json:"commits"`
	Staged   map[string]string   `json:"staged"`
	Gitlinks map[string]string   `json:"gitlinks"`
}

// TestEveryCheckoutTreeCaseKeysAsNexusSays lays each checkout of every checkoutTrees case and holds the tree lines the
// steward names to the case's, or, where the case keeps and replays nothing, the lines refused, and its checkouts
// keyed alike or apart as the case says.
func TestEveryCheckoutTreeCaseKeysAsNexusSays(t *testing.T) {
	t.Parallel()
	text, failure := os.ReadFile(verdictCasesFile)
	if failure != nil {
		t.Fatal(failure)
	}
	var file struct {
		CheckoutTrees struct {
			Cases []checkoutTreeCase `json:"cases"`
		} `json:"checkoutTrees"`
	}
	if failure := json.Unmarshal(text, &file); failure != nil {
		t.Fatal(failure)
	}
	if len(file.CheckoutTrees.Cases) < 3 {
		t.Errorf("%s holds %d checkoutTrees cases, and a Go steward reads at least the 3 it was written against", verdictCasesFile, len(file.CheckoutTrees.Cases))
	}
	for _, each := range file.CheckoutTrees.Cases {
		t.Run(each.Name, func(t *testing.T) {
			t.Parallel()
			git := newSealedGit(t)
			var keyed [][]string
			for _, checkout := range each.Checkouts {
				root, failure := filepath.EvalSymlinks(t.TempDir())
				if failure != nil {
					t.Fatal(failure)
				}
				lines, failure := layCheckoutTrees(t, git, root, checkout.Repositories)
				switch {
				case checkout.Lines == nil && failure == nil:
					t.Errorf("%s keeps and replays nothing, and the steward keyed it:\n  %s", checkout.Name, strings.Join(lines, "\n  "))
				case checkout.Lines != nil && failure != nil:
					t.Errorf("%s keys nothing: %v", checkout.Name, failure)
				case !slices.Equal(lines, checkout.Lines):
					t.Errorf("%s's tree lines differ\n got:\n  %s\nwant:\n  %s", checkout.Name, strings.Join(lines, "\n  "), strings.Join(checkout.Lines, "\n  "))
				}
				keyed = append(keyed, lines)
			}
			alike := true
			for _, lines := range keyed {
				alike = alike && slices.Equal(lines, keyed[0]) && (lines == nil) == (keyed[0] == nil)
			}
			if alike != each.Alike {
				t.Errorf("the checkouts key alike: %v, and the case says %v: %s", alike, each.Alike, each.Description)
			}
		})
	}
}

// layCheckoutTrees lays repositories under root in order and answers the tree lines the steward names for the
// checkout, or why it names none.
func layCheckoutTrees(t *testing.T, git sealedGit, root string, repositories []checkoutTreeRepository) ([]string, error) {
	t.Helper()
	for _, repository := range repositories {
		directory := filepath.Join(root, filepath.FromSlash(repository.Path))
		if failure := os.MkdirAll(directory, 0o755); failure != nil {
			t.Fatal(failure)
		}
		git.run(directory, "init", "--quiet", "--initial-branch=main")
		for _, files := range repository.Commits {
			writeFiles(t, directory, files)
			git.run(directory, "-c", "advice.addEmbeddedRepo=false", "add", "--all")
			git.run(directory, "commit", "--quiet", "--message", "a commit of the case")
		}
		writeFiles(t, directory, repository.Staged)
		git.run(directory, "-c", "advice.addEmbeddedRepo=false", "add", "--all")
		for _, path := range slices.Sorted(maps.Keys(repository.Gitlinks)) {
			git.run(directory, "update-index", "--add", "--cacheinfo", "160000,"+repository.Gitlinks[path]+","+path)
		}
	}
	lines, _, failure := readCheckoutTrees(t.Context(), root, sealedVariables(git))
	return lines, failure
}

// TestATreeHoldingAGitlinkIsNamedAsGitNamesItWithZeros names an index's tree holding gitlinks at its root and two
// folders deep, beside a folder holding none, in a SHA-1 and a SHA-256 repository, and holds the name to the one git's
// own mktree gives the same trees with each gitlink's commit written as zeros, built deepest first. A gitlink moved to
// another commit keeps the name, and one added at a new path changes it.
func TestATreeHoldingAGitlinkIsNamedAsGitNamesItWithZeros(t *testing.T) {
	t.Parallel()
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			git := newSealedGit(t)
			directory := t.TempDir()
			git.run(directory, "init", "--quiet", "--initial-branch=main", "--object-format="+format)
			writeFiles(t, directory, map[string]string{"README.md": "hello\n", "deep/notes.txt": "notes\n", "plain/file.txt": "plain\n"})
			git.run(directory, "add", "--all")
			nameLength := 40
			if format == "sha256" {
				nameLength = 64
			}
			commit := strings.Repeat("a", nameLength)
			git.run(directory, "update-index", "--add", "--cacheinfo", "160000,"+commit+",top")
			git.run(directory, "update-index", "--add", "--cacheinfo", "160000,"+commit+",deep/er/link")
			named := func() (tree string, name string) {
				t.Helper()
				tree = strings.TrimSpace(git.run(directory, "write-tree"))
				entries := listedTreeEntries(git.run(directory, "ls-tree", "-r", "-t", "-z", tree))
				name, failure := gitlinkFreeTree(t.Context(), directory, sealedVariables(git), tree, entries)
				if failure != nil {
					t.Fatalf("the tree can't be named: %v", failure)
				}
				return tree, name
			}
			tree, name := named()
			if want := zeroedByMktree(t, git, directory, tree, strings.Repeat("0", nameLength)); name != want {
				t.Errorf("the tree is named %s, and git names it %s", name, want)
			}
			if name == tree || len(name) != nameLength {
				t.Errorf("the tree holding gitlinks is named %s, and its index's tree is %s", name, tree)
			}

			git.run(directory, "update-index", "--cacheinfo", "160000,"+strings.Repeat("b", nameLength)+",deep/er/link")
			if moved, movedName := named(); moved == tree || movedName != name {
				t.Errorf("a gitlink moved to another commit names the tree %s, and it was %s", movedName, name)
			}
			git.run(directory, "update-index", "--add", "--cacheinfo", "160000,"+commit+",plain/added")
			if _, addedName := named(); addedName == name {
				t.Errorf("a gitlink added at a new path keeps the tree's name %s", name)
			}
		})
	}
}

// zeroedByMktree is the name git's own `mktree --missing` gives tree with every gitlink's commit written as zero,
// each subtree made first, deepest first. It writes the trees it makes to directory's object store, which is the
// test's own.
func zeroedByMktree(t *testing.T, git sealedGit, directory string, tree string, zero string) string {
	t.Helper()
	var listing strings.Builder
	for _, entry := range listedTreeEntries(git.run(directory, "ls-tree", "-z", tree)) {
		object := entry.object
		switch entry.kind {
		case "commit":
			object = zero
		case "tree":
			object = zeroedByMktree(t, git, directory, entry.object, zero)
		}
		listing.WriteString(entry.mode + " " + entry.kind + " " + object + "\t" + entry.path + "\x00")
	}
	command := exec.Command(git.program, "mktree", "-z", "--missing")
	command.Dir = directory
	command.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + git.home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_TERMINAL_PROMPT=0"}
	command.Stdin = strings.NewReader(listing.String())
	var output, standardError bytes.Buffer
	command.Stdout, command.Stderr = &output, &standardError
	if failure := command.Run(); failure != nil {
		t.Fatalf("git mktree in %s: %v\n%s", directory, failure, standardError.String())
	}
	return strings.TrimSpace(output.String())
}
