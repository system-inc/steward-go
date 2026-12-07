package main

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
	"testing"
	"time"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// commitFiles writes a commit of files into the git directory under root as loose objects, as git itself would, so
// the test's history needs no git program, and answers the commit.
func commitFiles(t *testing.T, root string, files map[string]string) string {
	t.Helper()
	write := func(kind string, content []byte) string {
		whole := append(fmt.Appendf(nil, "%s %d\x00", kind, len(content)), content...)
		sum := sha1.Sum(whole)
		name := hex.EncodeToString(sum[:])
		var compressed bytes.Buffer
		writer := zlib.NewWriter(&compressed)
		_, _ = writer.Write(whole)
		_ = writer.Close()
		file := filepath.Join(root, ".git", "objects", name[:2], name[2:])
		if failure := os.MkdirAll(filepath.Dir(file), 0o755); failure != nil {
			t.Fatal(failure)
		}
		if failure := os.WriteFile(file, compressed.Bytes(), 0o444); failure != nil && !os.IsExist(failure) {
			t.Fatal(failure)
		}
		return name
	}
	var tree func(prefix string) string
	tree = func(prefix string) string {
		type entry struct{ mode, name, object string }
		entries := []entry{}
		directories := []string{}
		for path, content := range files {
			rest, under := strings.CutPrefix(path, prefix)
			if !under {
				continue
			}
			if directory, _, nested := strings.Cut(rest, "/"); nested {
				if !slices.Contains(directories, directory) {
					directories = append(directories, directory)
				}
				continue
			}
			entries = append(entries, entry{"100644", rest, write("blob", []byte(content))})
		}
		for _, directory := range directories {
			entries = append(entries, entry{"40000", directory, tree(prefix + directory + "/")})
		}
		// git orders a tree's entries by name, a directory's read as though it ended in a slash.
		key := func(written entry) string {
			if written.mode == "40000" {
				return written.name + "/"
			}
			return written.name
		}
		slices.SortFunc(entries, func(first entry, second entry) int { return strings.Compare(key(first), key(second)) })
		var content bytes.Buffer
		for _, written := range entries {
			object, _ := hex.DecodeString(written.object)
			content.WriteString(written.mode + " " + written.name + "\x00")
			content.Write(object)
		}
		return write("tree", content.Bytes())
	}
	signature := "Fixture <fixture@example.com> 1764936000 +0000"
	return write("commit", fmt.Appendf(nil, "tree %s\nauthor %s\ncommitter %s\n\narea: a change\n", tree(""), signature, signature))
}

// directoryTools is a ToolRunner that starts nothing and notes each program's name and the directory it ran in, but
// for git, which writes the work tree's index on a run built from the base before any step's tool runs there.
type directoryTools struct {
	mutex sync.Mutex
	ran   []string
}

func (tools *directoryTools) runner() steward.ToolRunner {
	return steward.ToolRunner{
		Find: func(name string) (string, error) { return "/fake/bin/" + name, nil },
		Run: func(cancel context.Context, command steward.ToolCommand) (steward.ToolExit, error) {
			if command.Path == "/fake/bin/git" {
				return steward.ToolExit{}, nil
			}
			tools.mutex.Lock()
			tools.ran = append(tools.ran, filepath.Base(command.Path)+" "+command.Directory)
			tools.mutex.Unlock()
			return steward.ToolExit{}, nil
		},
	}
}

// TestBuiltFromTheBaseTheStepsJudgeTheCandidate runs each of this steward's steps that judges the project's own files
// on a run built from the base, where the checkout holds the base's tree: the dash and name checks read the candidate's
// files, and gofmt, go test and node run in the run's work tree, a copy of the candidate's. Built from the candidate,
// each judges the checkout.
func TestBuiltFromTheBaseTheStepsJudgeTheCandidate(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	goMod := "module github.com/system-inc/steward-go\n\ngo 1.27\n"
	if failure := os.WriteFile(filepath.Join(root, "go.mod"), []byte(goMod), 0o644); failure != nil {
		t.Fatal(failure)
	}
	for name, content := range map[string]string{"notes.md": "plain\n", "code.go": "package steward\n"} {
		if failure := os.WriteFile(filepath.Join(root, name), []byte(content), 0o644); failure != nil {
			t.Fatal(failure)
		}
	}
	// The candidate's notes hold an em-dash and a project's name, each spelled so this file holds neither.
	candidate := commitFiles(t, root, map[string]string{
		"go.mod":   goMod,
		"notes.md": "a " + string(rune(0x2014)) + " b, and " + projectWords[0] + "\n",
		"code.go":  "package steward\n",
	})
	builtFromBase := map[string]string{steward.VariableCandidate: candidate, steward.VariableBuiltFrom: string(steward.BuiltFromBase),
		steward.VariableBase: "1111111111111111111111111111111111111111"}
	builtFromCandidate := map[string]string{steward.VariableCandidate: candidate}
	for _, step := range []struct {
		name string
		run  func(*steward.Context) error
		// tool is the program the step runs, empty for a step that reads files itself.
		tool string
	}{
		{name: "Dashes", run: checkDashes},
		{name: "Names", run: checkNames},
		{name: "Format", run: checkFormat, tool: "gofmt"},
		{name: "Tests", run: runTests, tool: "go"},
		{name: "Launcher", run: runLauncherTests, tool: "node"},
	} {
		t.Run(step.name, func(t *testing.T) {
			t.Parallel()
			for build, variables := range map[string]map[string]string{"Base": builtFromBase, "Candidate": builtFromCandidate} {
				tools := &directoryTools{}
				temporary := t.TempDir()
				exit, stderr := runOneStep(t, root, variables, tools, temporary, step.name, step.run)
				switch {
				case step.tool == "" && build == "Base" && exit != 1:
					t.Errorf("built from the base, %s exited %d, want 1 for the candidate's notes\n%s", step.name, exit, stderr)
				case step.tool == "" && build == "Candidate" && exit != 0:
					t.Errorf("built from the candidate, %s exited %d, want 0 for the checkout's notes\n%s", step.name, exit, stderr)
				case step.tool != "":
					ran := tools.ran
					want := root
					if build == "Base" {
						want = temporary
					}
					if len(ran) == 0 || !strings.HasPrefix(ran[0], step.tool+" "+want) {
						t.Errorf("built from the %s, %s ran %q, want %s under %s\n%s", strings.ToLower(build), step.name, ran, step.tool, want, stderr)
					}
				}
			}
		})
	}
}

// runOneStep runs verify with run as its one step, named name, in the checkout at root with the variables and tools
// given and its scratch in temporary, and answers its exit and standard error.
func runOneStep(t *testing.T, root string, variables map[string]string, tools *directoryTools, temporary string, name string, run func(*steward.Context) error) (int, string) {
	t.Helper()
	single := steward.Project{Name: "steward-go", Verify: &steward.Command{Steps: []steward.Step{{Name: name, Phase: report.PhaseCheck, Run: run}}}}
	var standardOutput, standardError bytes.Buffer
	start := time.Date(2026, time.December, 6, 12, 0, 0, 0, time.UTC)
	exit := steward.Run(single, []string{"verify", "--report", "Log"}, steward.Environment{
		StandardOutput:     &standardOutput,
		StandardError:      &standardError,
		Variables:          variables,
		WorkingDirectory:   root,
		Now:                func() time.Time { return start },
		Tools:              tools.runner(),
		TemporaryDirectory: temporary,
	})
	if read, failure := report.ReadLog(strings.NewReader(standardOutput.String()), report.ReadOptions{Exit: &exit}); failure != nil || read.Answer != report.AnswerRead {
		t.Fatalf("the report doesn't read: %v %v\n%s", failure, read.Refusal, standardError.String())
	}
	return exit, standardError.String()
}
