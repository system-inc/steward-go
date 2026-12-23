package steward

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/system-inc/steward-go/source/report"
)

// verdictCasesFile is Nexus's file of step verdict keys, which every steward that keeps step verdicts reads, so a Go
// steward and a TypeScript steward key the same inputs alike.
const verdictCasesFile = "../../libraries/nexus/source/steward/verdicts/tests/VerdictCases.json"

// verdictCase is one case of verdictCasesFile, as a Go steward reads it.
type verdictCase struct {
	Name     string `json:"name"`
	Language string `json:"language"`
	Project  string `json:"project"`
	Flags    []struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	} `json:"flags"`
	Toolchains []struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	} `json:"toolchains"`
	Machine struct {
		Environment map[string]string `json:"environment"`
		Root        string            `json:"root"`
		Release     string            `json:"release"`
	} `json:"machine"`
	Packages []struct {
		Directory string   `json:"directory"`
		Module    *string  `json:"module"`
		Files     []string `json:"files"`
	} `json:"packages"`
	Files map[string]string `json:"files"`
	// Submodules are each submodule nothing is laid of, by its path, to its pin and whether its folder is Empty or Missing.
	Submodules map[string]struct {
		Commit string `json:"commit"`
		Folder string `json:"folder"`
	} `json:"submodules"`
	Step struct {
		Phase     report.Phase `json:"phase"`
		Name      string       `json:"name"`
		Files     []string     `json:"files"`
		Variables []string     `json:"variables"`
		Programs  []string     `json:"programs"`
	} `json:"step"`
	Variables map[string]string `json:"variables"`
	Programs  map[string]string `json:"programs"`
	Lines     []string          `json:"lines"`
	Key       *string           `json:"key"`
	// Keying is the keying number the case's lines and key are computed with, each steward's own.
	Keying int `json:"keying"`
}

// TestEveryGoVerdictCaseKeysAsNexusSays holds the key of a step's verdict to every Go case of Nexus's VerdictCases.json:
// its tree laid in a scratch directory, what go and the path say handed as the case says them, and the lines and key
// the steward makes compared with the case's whole, or, where the case keeps and replays nothing, the key refused.
func TestEveryGoVerdictCaseKeysAsNexusSays(t *testing.T) {
	t.Parallel()
	text, failure := os.ReadFile(verdictCasesFile)
	if failure != nil {
		t.Fatal(failure)
	}
	var file struct {
		Cases []verdictCase `json:"cases"`
	}
	if failure := json.Unmarshal(text, &file); failure != nil {
		t.Fatal(failure)
	}
	goCases := 0
	for _, each := range file.Cases {
		if each.Language != "Go" {
			continue
		}
		goCases++
		t.Run(each.Name, func(t *testing.T) {
			t.Parallel()
			// A case computed with another keying number keys another steward's way, so the case is moved in the same
			// change that raises verdictKeyingVersion.
			if each.Keying != verdictKeyingVersion {
				t.Fatalf("the case is computed with keying %d, and this steward keys with %d", each.Keying, verdictKeyingVersion)
			}
			root := t.TempDir()
			for name, content := range each.Files {
				place := filepath.Join(root, filepath.FromSlash(name))
				if failure := os.MkdirAll(filepath.Dir(place), 0o755); failure != nil {
					t.Fatal(failure)
				}
				if failure := os.WriteFile(place, []byte(content), 0o644); failure != nil {
					t.Fatal(failure)
				}
			}
			sources := stepKeySources{project: each.Project, flags: map[string]string{}, toolchains: map[string]string{}, digests: newTreeDigests(root)}
			for _, flag := range each.Flags {
				sources.flags[flag.Name] = flag.Value
			}
			for _, toolchain := range each.Toolchains {
				sources.toolchains[toolchain.Name] = toolchain.Version
			}
			// Go orders strings by their bytes, which in UTF-8 is the order of their code points, as the tree's are.
			for name := range each.Files {
				sources.read.Files = append(sources.read.Files, name)
			}
			slices.Sort(sources.read.Files)
			for _, name := range slices.Sorted(maps.Keys(each.Submodules)) {
				sources.read.Unlaid = append(sources.read.Unlaid, UnlaidSubmodule{Path: name, Commit: each.Submodules[name].Commit})
			}
			sources.read.GoEnvironment = each.Machine.Environment
			sources.read.Roots = []string{each.Machine.Root}
			sources.read.Release = each.Machine.Release
			for _, built := range each.Packages {
				sources.read.Packages = append(sources.read.Packages, GoPackage{Directory: built.Directory, Module: built.Module, Files: built.Files})
			}
			sources.read.ProgramDigest = func(name string) string {
				if digest, found := each.Programs[name]; found {
					return digest
				}
				return missingDigest
			}
			step := Step{Name: each.Step.Name, Phase: each.Step.Phase, Reads: &StepReads{Files: each.Step.Files, Variables: each.Step.Variables, Programs: each.Step.Programs}}
			base, failure := stepKeyBase(sources)
			if each.Lines == nil {
				if failure == nil {
					t.Fatalf("the case keeps and replays nothing, and the steward keyed it:\n  %s", strings.Join(base, "\n  "))
				}
				return
			}
			if failure != nil {
				t.Fatalf("the steward keys nothing: %v", failure)
			}
			lines := append(base, stepKeyLines(step, sources, func(name string) (string, bool) {
				value, set := each.Variables[name]
				return value, set
			}, nil)...)
			if !slices.Equal(lines, each.Lines) {
				t.Errorf("the key's lines differ\n got:\n  %s\nwant:\n  %s", strings.Join(lines, "\n  "), strings.Join(each.Lines, "\n  "))
			}
			if each.Key == nil || verdictKey(lines) != *each.Key {
				t.Errorf("the key is %s, and the case says %v", verdictKey(lines), each.Key)
			}
		})
	}
	if goCases < 6 {
		t.Errorf("%s holds %d Go cases, and a Go steward reads at least the 6 it was written against", verdictCasesFile, goCases)
	}
}

// TestAGoModNamingNoOneStewardToolKeysNothing holds a Go steward's build lines to the go.mod's steward tool line alone: a
// root holding steward/main.go whose go.mod names no steward tool, or names two different packages the tool steward,
// keeps and replays nothing and says why, while one naming the tool once is keyed.
func TestAGoModNamingNoOneStewardToolKeysNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		goMod   string
		refused string
	}{
		{"NoToolLine", "module example.com/example\n\ngo 1.25.5\n", "names no steward tool"},
		{"AnotherTool", "module example.com/example\n\ngo 1.25.5\n\ntool example.com/example/lint\n", "names no steward tool"},
		{"TwoStewards", "module example.com/example\n\ngo 1.25.5\n\ntool (\n\texample.com/example/steward\n\texample.com/example/go/command/steward\n)\n", "which go refuses as ambiguous"},
		{"OneSteward", "module example.com/example\n\ngo 1.25.5\n\ntool example.com/example/steward\n", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			for name, content := range map[string]string{"go.mod": row.goMod, "steward/main.go": "package main\n\nfunc main() {}\n"} {
				place := filepath.Join(root, filepath.FromSlash(name))
				if failure := os.MkdirAll(filepath.Dir(place), 0o755); failure != nil {
					t.Fatal(failure)
				}
				if failure := os.WriteFile(place, []byte(content), 0o644); failure != nil {
					t.Fatal(failure)
				}
			}
			packages := []GoPackage{{Directory: "steward", Module: new("."), Files: []string{"main.go"}}}
			lines, failure := goBuildLines(packages, "", newTreeDigests(root))
			if row.refused == "" {
				if failure != nil {
					t.Fatalf("the go.mod names one steward tool, and the steward keyed nothing: %v", failure)
				}
				return
			}
			if failure == nil {
				t.Fatalf("the go.mod names no one steward tool, and the steward keyed it:\n  %s", strings.Join(lines, "\n  "))
			}
			if !strings.Contains(failure.Error(), row.refused) {
				t.Errorf("the steward refused the key saying %q, which doesn't say %q", failure, row.refused)
			}
		})
	}
}

// TestAGlobOverWholeFoldersMatchesAsNodeDoes holds globMatches to Node's path.matchesGlob for the globs a step may
// declare: `**` crosses any number of folders but none starting with a dot, `*` and an ending match a name in one
// folder, braces offer each choice, and `.*` alone names a folder's dot files.
func TestAGlobOverWholeFoldersMatchesAsNodeDoes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		glob    string
		file    string
		matches bool
	}{
		{"source/**", "source/Lint.ts", true},
		{"source/**", "source/rules/Quotes.ts", true},
		{"source/**", "other/Notes.md", false},
		{"source/**", "source/.hidden", false},
		{"source/**", "source/.folder/inside.ts", false},
		{"source/**/*.ts", "source/Lint.ts", true},
		{"source/**/*.ts", "source/deep/er/Lint.ts", true},
		{"source/**/*.ts", "source/Lint.md", false},
		{"internal/**/*.go", "internal/checks/checks_test.go", true},
		{"configuration/.*", "configuration/.lintrc", true},
		{"configuration/.*", "configuration/Lint.json", false},
		{"configuration/.*", "configuration/deeper/.lintrc", false},
		{"settings/*.{json,jsonc}", "settings/Verify.jsonc", true},
		{"settings/*.{json,jsonc}", "settings/Verify.json", true},
		{"settings/*.{json,jsonc}", "settings/Verify.yaml", false},
		{"settings/*.json", "settings/.hidden.json", false},
		{"**/*.go", "command/steward/main.go", true},
		{"**/*.go", ".git/hooks/main.go", false},
	} {
		if matched := globMatches(row.glob, row.file); matched != row.matches {
			t.Errorf("%s matching %s answered %v", row.glob, row.file, matched)
		}
	}
}

// TestAGlobNamingAFileAloneIsRefused holds wholeFolderGlobProblem to the contract's globs over whole folders: every part
// but the last a folder's name or `**`, and the last `**`, `*` and an ending, or `.*`.
func TestAGlobNamingAFileAloneIsRefused(t *testing.T) {
	t.Parallel()
	for _, glob := range []string{"source/**", "**/*.go", "source/**/*.ts", "configuration/.*", "settings/*.{json,jsonc}", "*.go", "source/*"} {
		if problem := wholeFolderGlobProblem(glob); problem != nil {
			t.Errorf("%s is over whole folders, and was refused: %v", glob, problem)
		}
	}
	// A pattern path.Match can't read matches no file, so a step declaring it would key none and replay on the base
	// lines alone: `src/*.[ch` opens a class it never closes, and so does one brace's choice.
	for _, glob := range []string{"go.mod", "source/main.go", "source/*/main.go", "source/main*", "/source/**", "../source/**", "source/**/*.g?", "./source/**", "source//**",
		"src/*.[ch", "src/*.[", "src/*.{go,[ch}", `src/*.go\`} {
		if problem := wholeFolderGlobProblem(glob); problem == nil {
			t.Errorf("%s names files other than by whole folders, and was taken", glob)
		}
	}
}
