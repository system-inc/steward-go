package gotest

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/system-inc/steward-go/source/tree"
)

// judgedTree is a tree's tracked paths by their modes, as `git ls-tree` gives them: a module, Go files, a document, a
// script and a test's data.
var judgedTree = map[string]string{
	"go.mod":                            "100644",
	"top.go":                            "100644",
	"internal/reader/reader_test.go":    "100644",
	"documentation/guide.md":            "100644",
	"scripts/run.sh":                    "100755",
	"internal/reader/testdata/data.txt": "100644",
}

// goNames declares Go files, and a go.mod and a vendor directory at any depth, as the names a reader's walks act on.
var goNames = NamesJudged{Patterns: []string{"**/*.go", "**/go.mod", "**/vendor"}, Reason: "a fixture"}

// listedEntries is tree, tracked paths by their modes, as tree.ParseListing reads its `git ls-tree -r -t` listing:
// each path by its mode, the type the mode makes and an object named by the path and edited, and every directory
// holding one as a tree.
func listedEntries(tracked map[string]string, edited string) []tree.Entry {
	types := map[string]string{"040000": "tree", "160000": "commit"}
	entries := []tree.Entry{}
	directories := map[string]bool{}
	for _, trackedPath := range slices.Sorted(maps.Keys(tracked)) {
		mode := tracked[trackedPath]
		kind := types[mode]
		if kind == "" {
			kind = "blob"
		}
		object := trackedPath
		if trackedPath == edited {
			object += " edited"
		}
		entries = append(entries, tree.Entry{Mode: mode, Type: kind, Object: object, Path: trackedPath})
		for directory := path.Dir(trackedPath); directory != "."; directory = path.Dir(directory) {
			directories[directory] = true
		}
	}
	for _, directory := range slices.Sorted(maps.Keys(directories)) {
		entries = append(entries, tree.Entry{Mode: "040000", Type: "tree", Object: directory, Path: directory})
	}
	return entries
}

// namesKey is judged's names part over tracked, failing the test when it has none.
func namesKey(test *testing.T, judged NamesJudged, tracked map[string]string, edited string) string {
	test.Helper()
	key, keyError := judged.Key(listedEntries(tracked, edited), nil)
	if keyError != nil {
		test.Fatal(keyError)
	}
	return key
}

// A pattern's segments match by path.Match, and `**` stands for any number of them, none included; a malformed
// segment matches nothing.
func TestATreePatternMatchesBySegment(test *testing.T) {
	test.Parallel()
	for _, row := range []struct {
		pattern, path string
		matches       bool
	}{
		{"**/*.go", "top.go", true},
		{"**/*.go", "internal/a/b.go", true},
		{"**/*.go", "internal/a/b.go.txt", false},
		{"go.work", "go.work", true},
		{"go.work", "internal/go.work", false},
		{"**/go.work", "internal/go.work", true},
		{"internal/reader/testdata/**", "internal/reader/testdata/a/b.txt", true},
		{"internal/reader/testdata/**", "internal/reader/other.txt", false},
		{"[", "[", false},
	} {
		if matches := TreePatternMatches(row.pattern, row.path); matches != row.matches {
			test.Errorf("%q against %q matched %t, want %t", row.pattern, row.path, matches, row.matches)
		}
	}
}

// A reader that declares the names its walks act on is keyed by those alone in its names part: a folder of Markdown
// alone, or a document beside a Go file, moves nothing, while a Go file added under a new folder, one added in a new
// directory below a walked one, one renamed, one made executable, and a link or gitlink added in a folder of Markdown
// alone each move it, since a walk can reach judged files through either and its name says nothing of what is behind
// it. So do a go.mod and a vendor directory named in another case, which a case-insensitive volume finds where go looks
// for go.mod and vendor, and a document whose name holds a character outside ASCII, which the key can't fold and so
// keeps. An edit to a file's contents moves neither reader's names part. The same reader declaring nothing is moved by
// every other change here.
func TestANamesJudgedKeyMovesOnlyWithTheNamesItsWalksActOn(test *testing.T) {
	test.Parallel()
	changed := func(change func(tracked map[string]string)) map[string]string {
		tracked := maps.Clone(judgedTree)
		change(tracked)
		return tracked
	}
	for _, row := range []struct {
		name    string
		tracked map[string]string
		edited  string
		moves   bool
	}{
		{name: "a folder of Markdown alone added", tracked: changed(func(tracked map[string]string) {
			tracked["notes/README.md"] = "100644"
			tracked["notes/deeper/plan.md"] = "100644"
		})},
		{name: "a document added beside a Go file", tracked: changed(func(tracked map[string]string) {
			tracked["internal/reader/notes.md"] = "100644"
		})},
		{name: "a Go file added under a new folder", tracked: changed(func(tracked map[string]string) {
			tracked["fresh/fresh.go"] = "100644"
		}), moves: true},
		{name: "a directory holding a Go file added below a walked one", tracked: changed(func(
			tracked map[string]string,
		) {
			tracked["internal/fresh/deeper/fresh.go"] = "100644"
		}), moves: true},
		{name: "a Go file renamed", tracked: changed(func(tracked map[string]string) {
			tracked["renamed.go"] = tracked["top.go"]
			delete(tracked, "top.go")
		}), moves: true},
		{name: "a Go file made executable", tracked: changed(func(tracked map[string]string) {
			tracked["top.go"] = "100755"
		}), moves: true},
		{name: "a go.mod named in another case added", tracked: changed(func(tracked map[string]string) {
			tracked["fresh/Go.mod"] = "100644"
		}), moves: true},
		{name: "a vendor directory named in another case added", tracked: changed(func(tracked map[string]string) {
			tracked["Vendor/README.md"] = "100644"
		}), moves: true},
		{name: "a document named outside ASCII added", tracked: changed(func(tracked map[string]string) {
			tracked["notes/café.md"] = "100644"
		}), moves: true},
		{name: "a link added in a folder of Markdown alone", tracked: changed(func(tracked map[string]string) {
			tracked["linked/README.md"] = "100644"
			tracked["linked/reader"] = "120000"
		}), moves: true},
		{name: "a gitlink added in a folder of Markdown alone", tracked: changed(func(tracked map[string]string) {
			tracked["vendored/README.md"] = "100644"
			tracked["vendored/library"] = "160000"
		}), moves: true},
	} {
		test.Run(row.name, func(test *testing.T) {
			test.Parallel()
			if moved := namesKey(test, goNames, row.tracked, "") != namesKey(test, goNames, judgedTree,
				""); moved != row.moves {
				test.Errorf("the names part of the reader declaring the names it judges moved: %t, want %t", moved,
					row.moves)
			}
			if namesKey(test, NamesJudged{}, row.tracked, "") == namesKey(test, NamesJudged{}, judgedTree, "") {
				test.Error("the names part of the reader declaring nothing stayed, want it moved by every change here")
			}
		})
	}
	test.Run("a file's contents edited", func(test *testing.T) {
		test.Parallel()
		for _, judged := range []NamesJudged{goNames, {}} {
			if namesKey(test, judged, judgedTree, "top.go") != namesKey(test, judged, judgedTree, "") {
				test.Errorf("the names part declaring %q moved with an edit to top.go's contents", judged.Patterns)
			}
		}
	})
	test.Run("a path its walks never enter", func(test *testing.T) {
		test.Parallel()
		tracked := changed(func(tracked map[string]string) { tracked["internal/reader/fresh.go"] = "100644" })
		passedBy := func(entryPath string) bool { return strings.HasPrefix(entryPath, "internal/reader/") }
		with, withError := goNames.Key(listedEntries(tracked, ""), passedBy)
		without, withoutError := goNames.Key(listedEntries(judgedTree, ""), passedBy)
		if withError != nil || withoutError != nil {
			test.Fatal(withError, withoutError)
		}
		if with != without {
			test.Error("a Go file below a directory its walks never enter moved the names part")
		}
	})
}

// A reader declaring the names it judges has an absence keyed only where its names part would hold the path were it to
// arrive: an absent document, or one below a file, isn't, since a document arriving there would move nothing, while an
// absent Go file, a Go file below a file, a go.mod named in another case, a name a pattern written with capitals
// matches in another case, a name outside ASCII, a path it states by name and a `.git` in any case probed in a
// directory, which git never holds, are. The reader declaring nothing has every absence keyed, its names part holding
// every path.
func TestAnAbsenceIsKeyedOnlyWhereItsNameWouldBe(test *testing.T) {
	test.Parallel()
	stating := goNames
	stating.Patterns = append(slices.Clone(goNames.Patterns), "Settings.jsonc")
	stating.StatedByName = []string{"documentation/marker"}
	for _, row := range []struct {
		path  string
		keyed bool
	}{
		{path: "docs/README.md"},
		{path: "top.go/README.md"},
		{path: "fresh"},
		{path: "fresh/fresh.go", keyed: true},
		{path: "documentation/guide.md/fresh.go", keyed: true},
		{path: "documentation/.git", keyed: true},
		{path: "documentation/.GIT", keyed: true},
		{path: "fresh/GO.MOD", keyed: true},
		{path: "settings.JSONC", keyed: true},
		{path: "fresh/résumé.md", keyed: true},
		{path: "documentation/marker", keyed: true},
	} {
		if keyed := stating.AbsenceKeyed(row.path); keyed != row.keyed {
			test.Errorf("the absence of %s was keyed %t, want %t", row.path, keyed, row.keyed)
		}
		if !(NamesJudged{}).AbsenceKeyed(row.path) {
			test.Errorf("the absence of %s wasn't keyed for the reader declaring nothing", row.path)
		}
	}
}

// A declaration holding a pattern that can't narrow the names part, one path.Match can't read or one written outside
// ASCII, which the key can't fold, gives no key, so a reader whose names can't be read is never replayed; and its
// names part, asked all the same, holds every path and keys every absence, never fewer.
func TestADeclarationThatDoesNotReadGetsNoKey(test *testing.T) {
	test.Parallel()
	for _, judged := range []NamesJudged{
		{Patterns: []string{"**/*.go", "["}, Reason: "a fixture"},
		{Patterns: []string{"**/*.go"}, StatedByName: []string{"["}, Reason: "a fixture"},
		{Patterns: []string{"**/ﬁle.go"}, Reason: "a fixture"},
	} {
		entries := listedEntries(judgedTree, "")
		if _, keyError := judged.Key(entries, nil); keyError == nil {
			test.Errorf("the declaration %q, stating %q, was keyed", judged.Patterns, judged.StatedByName)
		}
		keyed := judged.Keyed(entries)
		for _, entry := range entries {
			if !keyed(entry.Path) {
				test.Errorf("the declaration %q left %s out of its names part", judged.Patterns, entry.Path)
			}
		}
		if !judged.AbsenceKeyed("docs/README.md") {
			test.Errorf("the declaration %q left the absence of a document unkeyed", judged.Patterns)
		}
	}
}

// A declaration is unproven until the reader's package holds the test that proves it: one whose tests lack
// UnjudgedNamesGuard, or that says no reason, is refused, and so is one whose tests declare no JudgedControlsName, an
// empty one, one an element of which is no string literal, or one holding a control written outside ASCII or one no
// pattern of its Patterns or StatedByName matches, its case folded, one a pattern of whose Patterns no control matches
// and Uncontrolled doesn't name with a reason, one whose Uncontrolled names a pattern with no reason, a controlled one or
// one it doesn't declare, and one holding a pattern that doesn't read; while one holding the test and its controls, or declaring nothing,
// stands.
func TestADeclarationWithoutItsProofIsUnproven(test *testing.T) {
	test.Parallel()
	directory := test.TempDir()
	written := func(name string, contents string) string {
		file := filepath.Join(directory, name)
		if writeError := os.WriteFile(file, []byte("package reader\n\n"+contents), 0o644); writeError != nil {
			test.Fatal(writeError)
		}
		return file
	}
	without := written("without_test.go", "func TestItReads(test *testing.T) {}\n")
	with := written("with_test.go", "func "+UnjudgedNamesGuard+"(test *testing.T) {}\n")
	controlled := written("controlled_test.go", "var "+JudgedControlsName+" = []string{\"notes/Control.GO\"}\n")
	empty := written("empty_test.go", "var "+JudgedControlsName+" = []string{}\n")
	missed := written("missed_test.go", "var "+JudgedControlsName+
		" = []string{\"notes/control.go\", \"notes/README.md\"}\n")
	computed := written("computed_test.go", "var "+JudgedControlsName+" = []string{\"notes/\" + \"control.go\"}\n")
	stated := written("stated_test.go", "var "+JudgedControlsName+" = []string{\"notes/marker\", \"notes/control.go\"}\n")
	uncontrolled := written("uncontrolled_test.go", "var "+JudgedControlsName+" = []string{\"notes/control.go\"}\n")
	outside := written("outside_test.go", "var "+JudgedControlsName+" = []string{\"notes/café.go\"}\n")
	broken := written("broken_test.go", "var "+JudgedControlsName+" = \n")
	naming := NamesJudged{Patterns: []string{"**/*.go"}, Reason: "a fixture"}
	unsaid := naming
	unsaid.Reason = ""
	stating := naming
	stating.StatedByName = []string{"notes/marker"}
	unreadable := naming
	unreadable.Patterns = []string{"**/*.go", "["}
	twoPatterns := naming
	twoPatterns.Patterns = []string{"**/*.go", "**/vendor"}
	named := twoPatterns
	named.Uncontrolled = map[string]string{"**/vendor": "the fixture can't plant a vendor directory and still load"}
	namedWithoutReason := twoPatterns
	namedWithoutReason.Uncontrolled = map[string]string{"**/vendor": " "}
	namedButControlled := twoPatterns
	namedButControlled.Uncontrolled = map[string]string{"**/vendor": "a reason", "**/*.go": "no longer true"}
	namedButUndeclared := named
	namedButUndeclared.Uncontrolled = map[string]string{"**/vendor": "a reason", "**/go.sum": "a reason"}
	for _, row := range []struct {
		name       string
		judged     NamesJudged
		tests      []string
		unproven   int
		unprovenOf string
	}{
		{name: "its test absent", judged: naming, tests: []string{without, controlled}, unproven: 1},
		{name: "its test held", judged: naming, tests: []string{without, with, controlled}},
		{name: "no reason", judged: unsaid, tests: []string{with, controlled}, unproven: 1},
		{name: "no controls", judged: naming, tests: []string{with}, unproven: 1},
		{name: "its controls empty", judged: naming, tests: []string{with, empty}, unproven: 1},
		{name: "a control unkeyed", judged: naming, tests: []string{with, missed}, unproven: 1,
			unprovenOf: "notes/README.md"},
		{name: "a control computed", judged: naming, tests: []string{with, computed}, unproven: 1},
		// Its one control refused, its pattern is held by no control either.
		{name: "a control outside ASCII", judged: naming, tests: []string{with, outside}, unproven: 2},
		{name: "a control stated by name", judged: stating, tests: []string{with, stated}},
		{name: "a test file that doesn't parse", judged: naming, tests: []string{with, controlled, broken},
			unproven: 1},
		{name: "a pattern that doesn't read", judged: unreadable, tests: []string{with, controlled}, unproven: 1},
		{name: "a pattern no control matches", judged: twoPatterns, tests: []string{with, uncontrolled}, unproven: 1,
			unprovenOf: `"**/vendor"`},
		{name: "a pattern named uncontrolled", judged: named, tests: []string{with, uncontrolled}},
		{name: "a pattern named uncontrolled with no reason", judged: namedWithoutReason, tests: []string{with, uncontrolled},
			unproven: 1, unprovenOf: "says no reason"},
		{name: "a controlled pattern named uncontrolled", judged: namedButControlled, tests: []string{with, uncontrolled},
			unproven: 1, unprovenOf: `"**/*.go"`},
		{name: "an undeclared pattern named uncontrolled", judged: namedButUndeclared, tests: []string{with, uncontrolled},
			unproven: 1, unprovenOf: `"**/go.sum"`},
		{name: "nothing declared", judged: NamesJudged{}, tests: []string{without}},
	} {
		test.Run(row.name, func(test *testing.T) {
			test.Parallel()
			unproven := row.judged.Unproven(row.tests)
			if len(unproven) != row.unproven {
				test.Errorf("said %q, want %d refusals", unproven, row.unproven)
			}
			if row.unprovenOf != "" && !slices.ContainsFunc(unproven, func(line string) bool {
				return strings.Contains(line, row.unprovenOf)
			}) {
				test.Errorf("said %q, want %s named", unproven, row.unprovenOf)
			}
		})
	}
}

// goFilesFixture is a fixture a walk of Go files acts on: two Go files, a go.mod and a document.
var goFilesFixture = map[string]string{
	"go.mod":           "module example.com/fixture\n",
	"top.go":           "package top\n",
	"kept/kept.go":     "package kept\n",
	"kept/README.md":   "# kept\n",
	"kept/deeper/x.md": "# x\n",
}

// unjudgedFolder is a folder of names a walk of Go files passes by: a document, notes, data, a picture's name and a
// document named in capitals, one level down and two.
var unjudgedFolder = map[string]string{
	"notes/README.md":        "# notes\n",
	"notes/plan.txt":         "plan\n",
	"notes/data.json":        "{}\n",
	"notes/deeper/table.csv": "a,b\n",
	"notes/deeper/image.png": "png\n",
	"notes/deeper/NOTES.MD":  "# NOTES\n",
}

// walkOfNames is a walk's answer over root: each file whose name acts, as acts says, by its slash path, a line each.
func walkOfNames(acts func(name string) bool) func(root string) (string, error) {
	return func(root string) (string, error) {
		var answer []string
		walkError := filepath.WalkDir(root, func(place string, entry fs.DirEntry, pathError error) error {
			if pathError != nil || entry.IsDir() || !acts(entry.Name()) {
				return pathError
			}
			relative, relativeError := filepath.Rel(root, place)
			answer = append(answer, filepath.ToSlash(relative))
			return relativeError
		})
		return strings.Join(answer, "\n"), walkError
	}
}

// goWalk acts on the names a walk of Go files acts on: a Go file and a go.mod.
func goWalk(name string) bool { return strings.HasSuffix(name, ".go") || name == "go.mod" }

// plantedGoFiles plants unjudgedFolder in goFilesFixture, and a Go file and a go.mod as its controls, reading each
// answer by read.
func plantedGoFiles[Answer any](test *testing.T, read func(root string) (Answer, error)) PlantedNames[Answer] {
	return PlantedNames[Answer]{
		Lay: func() (string, error) {
			root := test.TempDir()
			return root, writeFiles(root, goFilesFixture)
		},
		Read:     read,
		Unjudged: unjudgedFolder,
		Controls: []string{"notes/deeper/control.go", "notes/go.mod"},
		Plant: func(root string, control string) error {
			return writeFiles(root, map[string]string{control: "package control\n"})
		},
	}
}

// requireRefused fails the test unless failures are refused, one each, in order, each holding its line.
func requireRefused(test *testing.T, failures []string, refused []string) {
	test.Helper()
	if len(failures) != len(refused) {
		test.Fatalf("said %q, want %d refusals", failures, len(refused))
	}
	for index, line := range refused {
		if !strings.Contains(failures[index], line) {
			test.Errorf("said %q, want %q", failures[index], line)
		}
	}
}

// PlantUnjudgedNames shows a walk of Go files passes a folder of documents by and acts on a Go file and a go.mod
// planted beside it, and hands back its answers without the folder and with it. A walk that comes to read every name
// is refused for the folder, one that passes Go files by is refused by the Go file's name, and one whose reading of a
// control stops its goroutine, as a test's FailNow does, is refused by that control's name, never read as moved. A
// planting with no folder, no controls or no way to lay or read, a fixture that can't be laid, or one reading fewer
// than one control at once, is refused, so a guard that plants nothing never reads as a proof.
func TestPlantingUnjudgedNamesShowsAWalkPassesThemBy(test *testing.T) {
	test.Parallel()
	for _, row := range []struct {
		name    string
		planted func(test *testing.T) PlantedNames[string]
		refused []string
	}{
		{name: "a walk of Go files", planted: func(test *testing.T) PlantedNames[string] {
			return plantedGoFiles(test, walkOfNames(goWalk))
		}},
		{name: "a walk that reads every name", planted: func(test *testing.T) PlantedNames[string] {
			return plantedGoFiles(test, walkOfNames(func(string) bool { return true }))
		}, refused: []string{"the answer moved with the unjudged folder"}},
		{name: "a walk that passes Go files by", planted: func(test *testing.T) PlantedNames[string] {
			return plantedGoFiles(test, walkOfNames(func(name string) bool { return name == "go.mod" }))
		}, refused: []string{"notes/deeper/control.go left the answer as it was"}},
		{name: "a reading that stops before it answers", planted: func(test *testing.T) PlantedNames[string] {
			return plantedGoFiles(test, func(root string) (string, error) {
				if _, statError := os.Stat(filepath.Join(root, "notes", "deeper", "control.go")); statError == nil {
					runtime.Goexit()
				}
				return walkOfNames(goWalk)(root)
			})
		}, refused: []string{"notes/deeper/control.go: its reading stopped before it gave an answer"}},
		{name: "no folder planted", planted: func(test *testing.T) PlantedNames[string] {
			names := plantedGoFiles(test, walkOfNames(goWalk))
			names.Unjudged = nil
			return names
		}, refused: []string{"it plants no unjudged name"}},
		{name: "no controls", planted: func(test *testing.T) PlantedNames[string] {
			names := plantedGoFiles(test, walkOfNames(goWalk))
			names.Controls = nil
			return names
		}, refused: []string{"it plants no control"}},
		{name: "no way to read", planted: func(test *testing.T) PlantedNames[string] {
			names := plantedGoFiles(test, walkOfNames(goWalk))
			names.Read = nil
			return names
		}, refused: []string{"it says no way"}},
		{name: "a fixture that can't be laid", planted: func(test *testing.T) PlantedNames[string] {
			names := plantedGoFiles(test, walkOfNames(goWalk))
			names.Lay = func() (string, error) { return "", errors.New("no room") }
			return names
		}, refused: []string{"laying the fixture: no room"}},
		{name: "fewer than one control at once", planted: func(test *testing.T) PlantedNames[string] {
			names := plantedGoFiles(test, walkOfNames(goWalk))
			names.Parallel = -1
			return names
		}, refused: []string{"it reads -1 controls at once, fewer than one"}},
	} {
		test.Run(row.name, func(test *testing.T) {
			test.Parallel()
			_, _, failures := PlantUnjudgedNames(row.planted(test))
			requireRefused(test, failures, row.refused)
		})
	}
	test.Run("its answers handed back", func(test *testing.T) {
		test.Parallel()
		without, with, failures := PlantUnjudgedNames(plantedGoFiles(test, walkOfNames(goWalk)))
		requireRefused(test, failures, nil)
		if want := "go.mod\nkept/kept.go\ntop.go"; without != want || with != want {
			test.Errorf("handed back %q without the folder and %q with it, want %q each", without, with, want)
		}
	})
}

// listedWalk is a walk's answer that lists every directory it enters, as go's walk of a module's packages does, and
// the files whose names it acts on, each by its slash path below the root.
type listedWalk struct {
	directories []string
	files       []string
}

// listingWalk is a walk's listedWalk over root: every directory, and each file whose name acts, as acts says.
func listingWalk(acts func(name string) bool) func(root string) (listedWalk, error) {
	return func(root string) (listedWalk, error) {
		var answer listedWalk
		walkError := filepath.WalkDir(root, func(place string, entry fs.DirEntry, pathError error) error {
			if pathError != nil {
				return pathError
			}
			relative, relativeError := filepath.Rel(root, place)
			switch {
			case entry.IsDir():
				answer.directories = append(answer.directories, filepath.ToSlash(relative))
			case acts(entry.Name()):
				answer.files = append(answer.files, filepath.ToSlash(relative))
			}
			return relativeError
		})
		return answer, walkError
	}
}

// listedDifference is how with differs from without once with's directories are narrowed to without's, since the
// walk lists a directory a planting adds by any name, empty when they are the same.
func listedDifference(with listedWalk, without listedWalk) string {
	narrowed := with
	narrowed.directories = slices.DeleteFunc(slices.Clone(with.directories), func(directory string) bool {
		return !slices.Contains(without.directories, directory)
	})
	if slices.Equal(narrowed.directories, without.directories) && slices.Equal(narrowed.files, without.files) {
		return ""
	}
	return fmt.Sprintf("%v with it, %v without", narrowed, without)
}

// pointedWalk is a walk's answer holding what it found by a pointer, as an answer holding a parsed file does.
type pointedWalk struct {
	files *[]string
}

// PlantUnjudgedNames compares two answers as the reader says. A walk that lists every directory it enters, the
// folder's among them, is refused when its answers are compared whole, and shows it passes the folder by when compared
// by its own Difference, which leaves out the directories the answer without the folder holds none of, while that
// Difference still refuses a walk that passes Go files by. And an answer holding pointers is compared by what they
// point to, so its walk of Go files shows the folder passed by and each control acted on.
func TestPlantingUnjudgedNamesComparesAnswersAsTheReaderSays(test *testing.T) {
	test.Parallel()
	for _, row := range []struct {
		name       string
		acts       func(name string) bool
		difference func(with listedWalk, without listedWalk) string
		refused    []string
	}{
		{name: "a listing walk compared by its own difference", acts: goWalk, difference: listedDifference},
		{name: "a listing walk compared whole", acts: goWalk,
			refused: []string{"the answer moved with the unjudged folder"}},
		{name: "a listing walk that passes Go files by", acts: func(name string) bool { return name == "go.mod" },
			difference: listedDifference, refused: []string{"notes/deeper/control.go left the answer as it was"}},
	} {
		test.Run(row.name, func(test *testing.T) {
			test.Parallel()
			planted := plantedGoFiles(test, listingWalk(row.acts))
			planted.Difference = row.difference
			_, _, failures := PlantUnjudgedNames(planted)
			requireRefused(test, failures, row.refused)
		})
	}
	test.Run("an answer holding pointers", func(test *testing.T) {
		test.Parallel()
		_, _, failures := PlantUnjudgedNames(plantedGoFiles(test, func(root string) (pointedWalk, error) {
			answer, walkError := walkOfNames(goWalk)(root)
			files := strings.Split(answer, "\n")
			return pointedWalk{files: &files}, walkError
		}))
		requireRefused(test, failures, nil)
	})
}

// PlantUnjudgedNames reads its controls in parallel, as many at once as Parallel says and never more, and refuses them
// in the order of Controls whichever ends first: four controls read four at a time each wait for the others to arrive,
// and a walk that passes every Go file by, its six controls read two at a time, is refused by each control in turn.
func TestPlantingUnjudgedNamesReadsItsControlsInParallel(test *testing.T) {
	test.Parallel()
	controlled := func(root string) bool {
		planted, globError := filepath.Glob(filepath.Join(root, "notes", "control*.go"))
		return globError == nil && len(planted) > 0
	}
	controls := func(count int) []string {
		names := make([]string, 0, count)
		for index := range count {
			names = append(names, fmt.Sprintf("notes/control%d.go", index))
		}
		return names
	}
	test.Run("four at once", func(test *testing.T) {
		test.Parallel()
		var arriving sync.WaitGroup
		arriving.Add(4)
		arrived := make(chan struct{})
		go func() {
			arriving.Wait()
			close(arrived)
		}()
		planted := plantedGoFiles(test, func(root string) (string, error) {
			if controlled(root) {
				arriving.Done()
				select {
				case <-arrived:
				case <-time.After(10 * time.Second):
					return "", errors.New("the other controls never arrived while this one was read")
				}
			}
			return walkOfNames(goWalk)(root)
		})
		planted.Controls = controls(4)
		planted.Parallel = 4
		_, _, failures := PlantUnjudgedNames(planted)
		requireRefused(test, failures, nil)
	})
	test.Run("two at once", func(test *testing.T) {
		test.Parallel()
		var counting sync.Mutex
		reading, most := 0, 0
		planted := plantedGoFiles(test, func(root string) (string, error) {
			if controlled(root) {
				counting.Lock()
				reading++
				most = max(most, reading)
				counting.Unlock()
				time.Sleep(20 * time.Millisecond)
				counting.Lock()
				reading--
				counting.Unlock()
			}
			return walkOfNames(func(name string) bool { return name == "go.mod" })(root)
		})
		planted.Controls = controls(6)
		planted.Parallel = 2
		_, _, failures := PlantUnjudgedNames(planted)
		refused := []string{}
		for _, control := range planted.Controls {
			refused = append(refused, control+" left the answer as it was")
		}
		requireRefused(test, failures, refused)
		if most > 2 {
			test.Errorf("read %d controls at once, want two at most", most)
		}
	})
}

// vendorWalk is a walk's answer over root holding root's own path: every Go file, and every directory named vendor,
// each by its absolute path, a line each.
func vendorWalk(root string) (string, error) {
	var answer []string
	walkError := filepath.WalkDir(root, func(place string, entry fs.DirEntry, pathError error) error {
		if pathError == nil && ((entry.IsDir() && entry.Name() == "vendor") || strings.HasSuffix(entry.Name(), ".go")) {
			answer = append(answer, place)
		}
		return pathError
	})
	return strings.Join(answer, "\n"), walkError
}

// PlantUnjudgedNames reads a reader InPlace before and after each planting in one fixture, preparing each control's
// fixture first. A walk whose answer holds its fixture's root, which no two fixtures share, shows the folder passed by
// and a Go file in a vendor directory acted on, each read in place, its directory made before it; while read in
// fixtures of their own, its answers are refused for the folder. A document in a vendor directory is refused, its
// directory made before the answer it is held to, so the directory alone can't stand for its name acted on. A
// planting that prepares a control and reads no answer before planting it, or whose preparing fails, is refused.
func TestPlantingUnjudgedNamesPreparesEachControlInPlace(test *testing.T) {
	test.Parallel()
	prepare := func(root string, control string) error {
		return os.MkdirAll(filepath.Dir(filepath.Join(root, filepath.FromSlash(control))), 0o755)
	}
	for _, row := range []struct {
		name     string
		controls []string
		inPlace  bool
		prepare  func(root string, control string) error
		refused  []string
	}{
		{name: "a Go file in a vendor directory", controls: []string{"vendor/control.go"}, inPlace: true,
			prepare: prepare},
		{name: "a document in a vendor directory", controls: []string{"vendor/control.go", "vendor/control.txt"},
			inPlace: true, prepare: prepare, refused: []string{"vendor/control.txt left the answer as it was"}},
		{name: "read in fixtures of their own", controls: []string{"vendor/control.go"},
			refused: []string{"the answer moved with the unjudged folder"}},
		{name: "prepared and never read before", controls: []string{"vendor/control.go"}, prepare: prepare,
			refused: []string{"it prepares each control and reads no answer before planting one"}},
		{name: "a preparation that fails", controls: []string{"vendor/control.go"}, inPlace: true,
			prepare: func(string, string) error { return errors.New("no room") },
			refused: []string{"vendor/control.go: preparing it: no room"}},
	} {
		test.Run(row.name, func(test *testing.T) {
			test.Parallel()
			planted := plantedGoFiles(test, vendorWalk)
			planted.Controls = row.controls
			planted.InPlace = row.inPlace
			planted.Prepare = row.prepare
			_, _, failures := PlantUnjudgedNames(planted)
			requireRefused(test, failures, row.refused)
		})
	}
}
