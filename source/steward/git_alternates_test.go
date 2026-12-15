package steward

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Holds the reading of a history's alternates to git's own (gitrepository-layout, objects/info/alternates): a
// change held only through an alternate is read, through a relative path, a quoted one and an alternate's own
// alternates, and an alternate that can't be read, loops, or nests past git's depth refuses the run, exit 2, naming
// it, never holding it as a history behind.

// writeAlternates writes the alternates file of the objects directory under gitDirectory, holding lines.
func writeAlternates(test *testing.T, gitDirectory string, lines ...string) {
	test.Helper()
	directory := filepath.Join(gitDirectory, "objects", "info")
	if failure := os.MkdirAll(directory, 0o755); failure != nil {
		test.Fatal(failure)
	}
	content := []byte(strings.Join(lines, "\n") + "\n")
	if failure := os.WriteFile(filepath.Join(directory, "alternates"), content, 0o644); failure != nil {
		test.Fatal(failure)
	}
}

// historyThroughAlternates is the variables of an Integrate run whose change is a merge on exampleBaseA that only the
// alternates written by arrange hold, the history at root's `history`, a bare repository.
func historyThroughAlternates(test *testing.T, root string, arrange func(history string) string) map[string]string {
	test.Helper()
	history := filepath.Join(root, "history")
	if failure := os.MkdirAll(filepath.Join(history, "objects"), 0o755); failure != nil {
		test.Fatal(failure)
	}
	return map[string]string{
		"STEWARD_RUN_REASON": "Integrate", "STEWARD_BASE_COMMIT": exampleBaseA, "STEWARD_CHANGE_COMMIT": arrange(history),
		"STEWARD_GIT_REPOSITORY": "history",
	}
}

func TestAChangeHeldThroughAnAlternateIsRead(test *testing.T) {
	test.Parallel()
	merge := commitText("Merge", exampleBaseA)
	rows := []struct {
		name    string
		arrange func(test *testing.T, root string, history string) string
	}{
		{name: "RelativeAndLoose", arrange: func(test *testing.T, root string, history string) string {
			writeAlternates(test, history, "# the clone's reference", "", "../../other/objects")
			return writeLoose(test, filepath.Join(root, "other"), objectCommit, merge)
		}},
		{name: "QuotedAndNestedAndPacked", arrange: func(test *testing.T, root string, history string) string {
			writeAlternates(test, history, `"../../middle/objects"`)
			writeAlternates(test, filepath.Join(root, "middle"), filepath.Join(root, "deep", "objects"))
			name := objectName(objectCommit, merge)
			entries := []packEntry{{kind: objectCommit, content: merge, name: name}}
			writePack(test, filepath.Join(root, "deep"), entries, false)
			return name
		}},
		{name: "QuotedWithGitsEscapes", arrange: func(test *testing.T, root string, history string) string {
			// \145 is e and \056 a dot, in octal, so the line names ../../other/objects/., read as git reads it.
			writeAlternates(test, history, `"../../oth\145r/objects/\056"`)
			return writeLoose(test, filepath.Join(root, "other"), objectCommit, merge)
		}},
		{name: "AnEmptyQuotedEntryAndAByteAfterAQuote", arrange: func(test *testing.T, root string, history string) string {
			// git names nothing by `""`, and passes over the byte after a closing quote, so this names other alone.
			writeAlternates(test, history, `""`, `"../../other/objects"x`)
			return writeLoose(test, filepath.Join(root, "other"), objectCommit, merge)
		}},
		{name: "NamedTwice", arrange: func(test *testing.T, root string, history string) string {
			writeAlternates(test, history, "../../other/objects", filepath.Join(root, "other", "objects"))
			return writeLoose(test, filepath.Join(root, "other"), objectCommit, merge)
		}},
	}
	for _, row := range rows {
		test.Run(row.name, func(test *testing.T) {
			test.Parallel()
			root, _ := writeCheckout(test, "")
			variables := historyThroughAlternates(test, root, func(history string) string {
				return row.arrange(test, root, history)
			})
			expectObjects(test, runWithFirstParent(test, root, variables), firstParentPassed...)
		})
	}
}

func TestAnAlternateThatDoesntReadIsRefused(test *testing.T) {
	test.Parallel()
	rows := []struct {
		name    string
		arrange func(test *testing.T, root string, history string)
		saying  string
	}{
		{name: "Missing", arrange: func(test *testing.T, root string, history string) {
			writeAlternates(test, history, "../../nowhere/objects")
		}, saying: `objects/info/alternates names the alternate "../../nowhere/objects", which can't be read`},
		{name: "NotADirectory", arrange: func(test *testing.T, root string, history string) {
			if failure := os.WriteFile(filepath.Join(root, "file"), []byte("objects\n"), 0o644); failure != nil {
				test.Fatal(failure)
			}
			writeAlternates(test, history, "../../file")
		}, saying: `names the alternate "../../file", which can't be read: it isn't a directory`},
		{name: "UnreadableAndNotADirectory", arrange: func(test *testing.T, root string, history string) {
			file := filepath.Join(root, "file")
			if failure := os.WriteFile(file, []byte("objects\n"), 0); failure != nil {
				test.Fatal(failure)
			}
			if opened, failure := os.Open(file); failure == nil {
				_ = opened.Close() // Ignored: the file was only opened to see whether it could be.
				test.Skip("a file with no permissions still opens here, as it does for root")
			}
			writeAlternates(test, history, "../../file")
		}, saying: `names the alternate "../../file", which can't be read: it isn't a directory`},
		{name: "QuotedWithAnEscapeGitDoesntRead", arrange: func(test *testing.T, root string, history string) {
			// git's C quoting has no \x, so git can't unquote the line and reads it as it stands, quotes and all,
			// naming a directory that isn't there, never storeA, which a \x41 read as A would name.
			if failure := os.MkdirAll(filepath.Join(root, "storeA", "objects"), 0o755); failure != nil {
				test.Fatal(failure)
			}
			writeAlternates(test, history, `"../../store\x41/objects"`)
		}, saying: `names the alternate "\"../../store\\x41/objects\"", which can't be read`},
		{name: "Unreadable", arrange: func(test *testing.T, root string, history string) {
			directory := filepath.Join(root, "other", "objects")
			if failure := os.MkdirAll(directory, 0o755); failure != nil {
				test.Fatal(failure)
			}
			unreadable(test, directory)
			writeAlternates(test, history, "../../other/objects")
		}, saying: `names the alternate "../../other/objects", which can't be read`},
		{name: "ALoop", arrange: func(test *testing.T, root string, history string) {
			writeAlternates(test, history, "../../other/objects")
			writeAlternates(test, filepath.Join(root, "other"), "../../history/objects")
		}, saying: `the alternate "../../other/objects"'s info/alternates names the alternate ` +
			`"../../history/objects", a store it is reached through, so its alternates loop`},
		{name: "ItsOwnDirectory", arrange: func(test *testing.T, root string, history string) {
			writeAlternates(test, history, ".")
		}, saying: `names the alternate ".", a store it is reached through`},
		{name: "PastGitsDepth", arrange: func(test *testing.T, root string, history string) {
			// The history's own file and five of its alternates' name six alternates deep, so the seventh, named by
			// the sixth's file, is one too deep.
			writeAlternates(test, history, "../../store1/objects")
			for depth := 1; depth <= 6; depth++ {
				writeAlternates(test, filepath.Join(root, fmt.Sprintf("store%d", depth)),
					fmt.Sprintf("../../store%d/objects", depth+1))
			}
			if failure := os.MkdirAll(filepath.Join(root, "store7", "objects"), 0o755); failure != nil {
				test.Fatal(failure)
			}
		}, saying: `names the alternate "../../store7/objects", past the 6 alternates deep git reads`},
	}
	for _, row := range rows {
		test.Run(row.name, func(test *testing.T) {
			test.Parallel()
			root, _ := writeCheckout(test, "")
			variables := historyThroughAlternates(test, root, func(history string) string {
				row.arrange(test, root, history)
				return exampleBaseB
			})
			ran := runWithFirstParent(test, root, variables)
			expectHistoryBehind(test, ran.exit, ran.stderr, 2, row.saying)
		})
	}
}

// TestAnAlternatesFileIsReadAsGitReadsIt holds readAlternatesFile to git's reading of an alternates file
// (odb/source-files.c, parse_alternates, and quote.c, unquote_c_style), each row checked against git 2.54: entry after
// entry up to each newline, a comment and an empty entry naming nothing, `""` among them. A quoted entry git unquotes
// ends at its closing quote, may hold a newline, and passes over the one byte after the quote, whatever it is; its
// escapes are the letters a, b, f, n, r, t and v, a backslash, a double quote and three octal digits starting 0 to 3.
// Any other escape, \x, \u and \U among them, or an unclosed quote leaves the entry as it stands, up to its newline.
// Nothing after a NUL byte is read, as git reads the file as a C string.
func TestAnAlternatesFileIsReadAsGitReadsIt(test *testing.T) {
	test.Parallel()
	rows := []struct {
		content string
		names   []string
	}{
		{content: "# a comment\n\nplain/objects\n", names: []string{"plain/objects"}},
		{content: `"plain/objects"` + "\n", names: []string{"plain/objects"}},
		{content: `"\a\b\f\n\r\t\v\\\""` + "\n", names: []string{"\a\b\f\n\r\t\v\\\""}},
		{content: `"caf\303\251/objects"` + "\n", names: []string{"caf\u00e9/objects"}},
		{content: `"\377/objects"` + "\n", names: []string{"\xff/objects"}},
		{content: `""` + "\nplain/objects\n", names: []string{"plain/objects"}},
		{content: `"a"b` + "\nplain/objects\n", names: []string{"a", "plain/objects"}},
		{content: `"a"xplain/objects` + "\n", names: []string{"a", "plain/objects"}},
		{content: `"a"bc` + "\n", names: []string{"a", "c"}},
		{content: `"a"b"` + "\n", names: []string{"a", `"`}},
		{content: "\"one\ntwo\"\nthree\n", names: []string{"one\ntwo", "three"}},
		{content: "\"unclosed\nplain/objects\n", names: []string{`"unclosed`, "plain/objects"}},
		{content: `"trailing\"` + "\n", names: []string{`"trailing\"`}},
		{content: `"\x41"` + "\n", names: []string{`"\x41"`}},
		{content: `"\u0041"` + "\n", names: []string{`"\u0041"`}},
		{content: `"\U00000041"` + "\n", names: []string{`"\U00000041"`}},
		{content: `"\400"` + "\n", names: []string{`"\400"`}},
		{content: `"\07"` + "\n", names: []string{`"\07"`}},
		{content: `"\'"` + "\n", names: []string{`"\'"`}},
		{content: `"` + "\n", names: []string{`"`}},
		{content: "first\x00\nsecond\n", names: []string{"first"}},
		{content: `"a\000b"` + "\nplain/objects\n", names: []string{"a", "plain/objects"}},
		{content: "no/newline", names: []string{"no/newline"}},
	}
	for _, row := range rows {
		file := filepath.Join(test.TempDir(), "alternates")
		if failure := os.WriteFile(file, []byte(row.content), 0o644); failure != nil {
			test.Fatal(failure)
		}
		names, failure := readAlternatesFile(file)
		if failure != nil || !slices.Equal(names, row.names) {
			test.Errorf("%q reads as %q, %v, want %q", row.content, names, failure, row.names)
		}
	}
}
