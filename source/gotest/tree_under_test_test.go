package gotest

import (
	"bytes"
	"compress/zlib"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// looseObjects writes git objects as loose files under a git directory's objects, as git itself would, so a test's
// history needs no git program.
type looseObjects struct {
	t            *testing.T
	gitDirectory string
	// links are the symlinks a commit's tree holds beside its files, each path with its target.
	links map[string]string
}

// write writes one object of kind and answers its name.
func (objects looseObjects) write(kind string, content []byte) string {
	objects.t.Helper()
	whole := append([]byte(fmt.Sprintf("%s %d\x00", kind, len(content))), content...)
	sum := sha1.Sum(whole)
	name := hex.EncodeToString(sum[:])
	var compressed bytes.Buffer
	writer := zlib.NewWriter(&compressed)
	_, _ = writer.Write(whole)
	_ = writer.Close()
	file := filepath.Join(objects.gitDirectory, "objects", name[:2], name[2:])
	if failure := os.MkdirAll(filepath.Dir(file), 0o755); failure != nil {
		objects.t.Fatal(failure)
	}
	if failure := os.WriteFile(file, compressed.Bytes(), 0o444); failure != nil && !os.IsExist(failure) {
		objects.t.Fatal(failure)
	}
	return name
}

// tree writes the tree of files, and of the links, under prefix, which is empty for the root or ends in a slash, and
// answers its name.
func (objects looseObjects) tree(files map[string]string, prefix string) string {
	objects.t.Helper()
	type entry struct{ mode, name, object string }
	entries := []entry{}
	directories := []string{}
	add := func(mode string, path string, content string) {
		rest, under := strings.CutPrefix(path, prefix)
		if !under {
			return
		}
		if directory, _, nested := strings.Cut(rest, "/"); nested {
			if !slices.Contains(directories, directory) {
				directories = append(directories, directory)
			}
			return
		}
		entries = append(entries, entry{mode, rest, objects.write("blob", []byte(content))})
	}
	for path, content := range files {
		add("100644", path, content)
	}
	for path, target := range objects.links {
		add("120000", path, target)
	}
	for _, directory := range directories {
		entries = append(entries, entry{"40000", directory, objects.tree(files, prefix+directory+"/")})
	}
	// git orders a tree's entries by name, a directory's read as though it ended in a slash.
	sortKey := func(written entry) string {
		if written.mode == "40000" {
			return written.name + "/"
		}
		return written.name
	}
	slices.SortFunc(entries, func(first entry, second entry) int { return strings.Compare(sortKey(first), sortKey(second)) })
	var content bytes.Buffer
	for _, written := range entries {
		object, _ := hex.DecodeString(written.object)
		content.WriteString(written.mode + " " + written.name + "\x00")
		content.Write(object)
	}
	return objects.write("tree", content.Bytes())
}

// commit writes a commit of files with no parent and answers its name.
func (objects looseObjects) commit(files map[string]string) string {
	objects.t.Helper()
	signature := "Fixture <fixture@example.com> 1764936000 +0000"
	return objects.write("commit", fmt.Appendf(nil, "tree %s\nauthor %s\ncommitter %s\n\narea: a change\n", objects.tree(files, ""), signature, signature))
}

// directoryGo is a ToolRunner whose go reads which.txt in the directory it runs in, says it, and for go list prints
// the module's package unless it read added, noting each subcommand and what it read, so a test sees which tree each
// go ran in. In a directory whose go.work uses no module there, it answers as go 1.27.4 does: it says so, and go list
// -e prints the pattern it was handed and exits 0, while any other go exits 1. Its git, which writes the work tree's
// index on a run built from the base, passes and is not noted.
type directoryGo struct {
	mutex sync.Mutex
	ran   []string
}

func (fake *directoryGo) runner() steward.ToolRunner {
	return steward.ToolRunner{
		Find: func(name string) (string, error) { return "/fake/bin/" + name, nil },
		Run: func(cancel context.Context, command steward.ToolCommand) (steward.ToolExit, error) {
			if command.Path == "/fake/bin/git" {
				return steward.ToolExit{}, nil
			}
			content, _ := os.ReadFile(filepath.Join(command.Directory, "which.txt"))
			fake.mutex.Lock()
			said := command.Arguments[0]
			if slices.Contains(command.Arguments, "-list") {
				said += " -list"
			}
			if slices.Contains(command.Arguments, "-run") {
				said += " -run"
			}
			fake.ran = append(fake.ran, said+" read "+strings.TrimSpace(string(content)))
			fake.mutex.Unlock()
			workspace, failure := steward.ReadGoWorkspace(command.Directory)
			if failure != nil {
				return steward.ToolExit{Code: -1}, failure
			}
			if workspace.HasWorkFile && !slices.ContainsFunc(workspace.Modules, func(module steward.GoWorkspaceModule) bool {
				return module.Directory == "."
			}) {
				_, _ = fmt.Fprintln(command.StandardError, "pattern ./...: directory prefix . does not contain modules "+
					"listed in go.work or their selected dependencies")
				if command.Arguments[0] == "list" {
					_, _ = fmt.Fprintln(command.StandardOutput, "./...")
					return steward.ToolExit{}, nil
				}
				return steward.ToolExit{Code: 1}, nil
			}
			if command.Arguments[0] == "list" && strings.TrimSpace(string(content)) != "added" {
				_, _ = fmt.Fprintln(command.StandardOutput, "example.com/fixture")
			}
			return steward.ToolExit{}, nil
		},
	}
}

// commands are what each go the fake ran read, in the order run.
func (fake *directoryGo) commands() []string {
	fake.mutex.Lock()
	defer fake.mutex.Unlock()
	return slices.Clone(fake.ran)
}

// TestBuiltFromTheBaseGoRunsInTheCandidatesTree builds, vets, lists and tests the candidate's tree, and checks a go
// test generator's golden files in it, when the steward was
// built from the base, since the checkout holds the base's: every go runs in the candidate's copied tree, and the
// modules are the candidate's own, so a module it adds is judged. Built from the candidate, every go runs in the
// checkout.
func TestBuiltFromTheBaseGoRunsInTheCandidatesTree(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFixture(t, root, "go.mod", "module example.com/fixture\n\ngo 1.27\n")
	writeFixture(t, root, "go.work", "go 1.27\n\nuse .\n")
	writeFixture(t, root, "which.txt", "base\n")
	candidate := looseObjects{t: t, gitDirectory: filepath.Join(root, ".git")}.commit(map[string]string{
		"go.mod":          "module example.com/fixture\n\ngo 1.27\n",
		"go.work":         "go 1.27\n\nuse (\n\t.\n\t./added\n)\n",
		"which.txt":       "candidate\n",
		"added/go.mod":    "module example.com/fixture/added\n\ngo 1.27\n",
		"added/which.txt": "added\n",
	})
	step := func(stepContext *steward.Context) error {
		if failure := BuildModules(stepContext, ModulesPlan{}); failure != nil {
			return failure
		}
		if failure := VetModules(stepContext, ModulesPlan{}); failure != nil {
			return failure
		}
		if _, failure := ListPackages(stepContext, ModulesPlan{Modules: []string{RootModule}}); failure != nil {
			return failure
		}
		// A module whose listing holds no package is refused after go env says the platform, in the same tree.
		_, _ = ListPackages(stepContext, ModulesPlan{Modules: []string{"added"}})
		// The fake's go test reports nothing, so the run is red; the directory it ran in is what's held here.
		_, _ = RunTests(stepContext, Plan{Packages: []string{"example.com/fixture"},
			Shards: []ShardRow{{Package: "example.com/fixture", Shards: 1}}})
		// A generator's check judges the candidate's golden files with the candidate's test.
		_ = steward.CheckGenerators(stepContext, []steward.Generator{
			GoTestGenerator("goldens", "./parser", "TestGolden", "update", []string{"parser/testdata"})})
		return nil
	}
	for name, want := range map[string]struct {
		variables map[string]string
		ran       []string
	}{
		"built from the base": {
			variables: map[string]string{steward.VariableCandidate: candidate, steward.VariableBuiltFrom: string(steward.BuiltFromBase),
				steward.VariableBase: "1111111111111111111111111111111111111111"},
			ran: []string{"build read candidate", "build read added", "vet read candidate", "vet read added", "list read candidate", "list read added", "env read added", "test -list read candidate",
				"test read candidate", "test -run read candidate"},
		},
		"built from the candidate": {
			variables: map[string]string{steward.VariableCandidate: candidate},
			ran:       []string{"build read base", "vet read base", "list read base", "list read ", "test -list read base", "test read base", "test -run read base"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fake := &directoryGo{}
			runTreeStep(t, root, want.variables, fake.runner(), step)
			if ran := fake.commands(); !slices.Equal(ran, want.ran) {
				t.Errorf("go ran\n  %s\nwant\n  %s", strings.Join(ran, "\n  "), strings.Join(want.ran, "\n  "))
			}
		})
	}
}

// runTreeStep runs step as the one step of a verify in the checkout at root with the variables and tools given, its
// scratch in a temporary directory of the test's own, and holds the report to reading.
func runTreeStep(t *testing.T, root string, variables map[string]string, tools steward.ToolRunner, step func(*steward.Context) error) {
	t.Helper()
	project := steward.Project{Name: "fixture", Verify: &steward.Command{Steps: []steward.Step{{Name: "Tests", Phase: report.PhaseTest, Run: step}}}}
	var ticks atomic.Int64
	start := time.Date(2026, time.December, 6, 12, 0, 0, 0, time.UTC)
	var standardOutput, standardError bytes.Buffer
	exit := steward.Run(project, []string{"verify"}, steward.Environment{
		StandardOutput:     &standardOutput,
		StandardError:      &standardError,
		Variables:          variables,
		WorkingDirectory:   root,
		Now:                func() time.Time { return start.Add(time.Duration(ticks.Add(1)) * time.Millisecond) },
		Tools:              tools,
		TemporaryDirectory: t.TempDir(),
	})
	if read, failure := report.ReadLog(&standardOutput, report.ReadOptions{Exit: &exit}); failure != nil || read.Answer != report.AnswerRead {
		t.Fatalf("the report doesn't read: %v %v\n%s", failure, read.Refusal, standardError.String())
	}
	if exit == 2 {
		t.Fatalf("the run was refused:\n%s", standardError.String())
	}
}
