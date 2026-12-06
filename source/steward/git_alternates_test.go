package steward

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Holds the reading of a history's alternates to git's own (gitrepository-layout, objects/info/alternates): a
// candidate held only through an alternate is read, through a relative path, a quoted one and an alternate's own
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

// historyThroughAlternates is the variables of a Land whose candidate is a merge on exampleBaseA that only the
// alternates written by arrange hold, the history at root's `history`, a bare repository.
func historyThroughAlternates(test *testing.T, root string, arrange func(history string) string) map[string]string {
	test.Helper()
	history := filepath.Join(root, "history")
	if failure := os.MkdirAll(filepath.Join(history, "objects"), 0o755); failure != nil {
		test.Fatal(failure)
	}
	return map[string]string{
		"STEWARD_EVENT": "Land", "STEWARD_BASE": exampleBaseA, "STEWARD_CANDIDATE": arrange(history),
		"STEWARD_HISTORY": "history",
	}
}

func TestACandidateHeldThroughAnAlternateIsRead(test *testing.T) {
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

// TestAQuotedAlternateIsUnquotedAsGitUnquotesIt holds unquotedLine to git's unquote_c_style: the letters a, b, f, n,
// r, t and v, a backslash, a double quote and three octal digits starting 0 to 3 are its escapes, and any other
// escape, an unclosed quote or a quote inside leaves the line unquoted, read as it stands, as git reads it.
func TestAQuotedAlternateIsUnquotedAsGitUnquotesIt(test *testing.T) {
	test.Parallel()
	rows := []struct {
		line     string
		unquoted string
		quoted   bool
	}{
		{line: `"plain/objects"`, unquoted: "plain/objects", quoted: true},
		{line: `"\a\b\f\n\r\t\v\\\""`, unquoted: "\a\b\f\n\r\t\v\\\"", quoted: true},
		{line: `"caf\303\251/objects"`, unquoted: "caf\u00e9/objects", quoted: true},
		{line: `"\000\377"`, unquoted: "\x00\xff", quoted: true},
		{line: `""`, unquoted: "", quoted: true},
		{line: `"\x41"`},
		{line: `"\u0041"`},
		{line: `"\U00000041"`},
		{line: `"\400"`},
		{line: `"\07"`},
		{line: `"\'"`},
		{line: `"a"b"`},
		{line: `"trailing\"`},
		{line: `"unclosed`},
		{line: `unquoted/objects`},
		{line: `"`},
	}
	for _, row := range rows {
		unquoted, quoted := unquotedLine(row.line)
		if unquoted != row.unquoted || quoted != row.quoted {
			test.Errorf("%s unquotes to %q, %v, want %q, %v", row.line, unquoted, quoted, row.unquoted, row.quoted)
		}
	}
}
