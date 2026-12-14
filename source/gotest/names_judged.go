package gotest

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/system-inc/steward-go/source/steward"
	"github.com/system-inc/steward-go/source/tree"
)

// NamesJudged is a whole-tree reader's declaration of the names its walks act on. A whole-tree reader is a test package
// that walks a repository from its root on purpose, a census of every Go file for one, which Go's test cache can only
// key on every directory the walk lists, each entry's size and time among it (cmd/go's hashOpen), so a file added
// anywhere reruns it. A project that keys such a reader itself, by the names and modes of the tree's paths (the names
// part, Key) and the contents of the files it judges (a part of the project's own), can narrow the names part to the
// names the walks act on: a walk that lists every directory it enters and passes every other name by unread gives the
// same answer whatever those other names are, so a folder of documents alone moves nothing, and a new folder holding a
// Go file moves it.
//
// A declaration can't be proven the way a read can, since a walk lists everything it enters and a test log shows the
// listing, never which names in it the walk acted on. So it is proven by a test in the reader's own package,
// UnjudgedNamesGuard, which plants a folder of names the declaration matches none of and shows the answer unchanged,
// and plants each of a few names it matches and shows the answer moved (PlantUnjudgedNames); and the project's own
// test holds each declaring reader to that test, to a reason and to controls the declaration keeps (Unproven).
//
// Names match as a case-insensitive volume finds them, macOS's default, where a stat of go.mod finds Go.mod and a walk
// acts on it as on go.mod: a pattern and a path written in ASCII match with their letters folded, and a path holding
// any other character is kept whatever the patterns say. Folding it as the volume does takes Unicode's full case
// folding, a ligature as the letters it joins, and its forms normalized, which the standard library doesn't carry, and
// keeping a name the walk passes by costs a rerun, where leaving out one it acts on would replay a stale pass.
type NamesJudged struct {
	// Patterns are the names the reader's walks act on, each a slash-separated pattern TreePatternMatches reads, such
	// as `**/*.go` or `**/vendor`, written in ASCII. None keeps every name. A pattern matching no path of the tree is no
	// error: a name the tree doesn't hold yet is one whose arrival the key must still see.
	Patterns []string
	// StatedByName are the paths, patterns as Patterns are, whose existence and kind the reader's tests ask by a stat,
	// never its size or time, which the names part keeps beside Patterns. They narrow nothing by themselves: a
	// declaration with no Patterns keeps every name.
	StatedByName []string
	// Reason is why the reader's walks act on no name but these, which a reader declaring them must say.
	Reason string
	// Uncontrolled names each pattern of Patterns that no JudgedControlsName control matches, to why its reader's test
	// can't show a name it keeps moving the answer, such as a checksum file the fixture can't plant without breaking
	// what it reads. Unproven refuses a pattern no control matches unless it is named here with a reason, and refuses a
	// name here that isn't one of Patterns, says no reason, or names a pattern a control matches after all, so the list
	// holds only gaps that are still gaps.
	Uncontrolled map[string]string
}

// UnjudgedNamesGuard is the test a reader declaring NamesJudged holds in its own package, which plants a folder of
// names its declaration matches none of, then each of its controls, and shows its answer stays and moves
// (PlantUnjudgedNames). Unproven finds it by its name.
const UnjudgedNamesGuard = "TestItsWalkPassesByUnjudgedNames"

// JudgedControlsName is the variable a test file of a reader declaring NamesJudged holds at its top level: names its
// walks act on, slash paths below its fixture's root, each a string literal, so Unproven reads them by parsing, and
// UnjudgedNamesGuard plants each (PlantedNames.Controls).
const JudgedControlsName = "judgedControls"

// symbolicLinkMode is the mode `git ls-tree` gives a symbolic link, as the tree package reads it.
const symbolicLinkMode = "120000"

// TreePatternMatches reports whether entryPath matches pattern, both slash separated: each segment by path.Match, and a
// `**` segment standing for any number of segments, none included. A malformed segment matches nothing.
func TreePatternMatches(pattern string, entryPath string) bool {
	return treeSegmentsMatch(strings.Split(pattern, "/"), strings.Split(entryPath, "/"))
}

// treeSegmentsMatch is TreePatternMatches over the segments left of each.
func treeSegmentsMatch(pattern []string, segments []string) bool {
	if len(pattern) == 0 {
		return len(segments) == 0
	}
	if pattern[0] == "**" {
		for skipped := 0; skipped <= len(segments); skipped++ {
			if treeSegmentsMatch(pattern[1:], segments[skipped:]) {
				return true
			}
		}
		return false
	}
	if len(segments) == 0 {
		return false
	}
	matched, matchError := path.Match(pattern[0], segments[0])
	return matchError == nil && matched && treeSegmentsMatch(pattern[1:], segments[1:])
}

// Keyed reports which paths of entries, a tree's listing as tree.ParseListing reads `git ls-tree -r -t -z`, the names
// part of a reader declaring judged holds: every path for a declaration of no Patterns, or one holding a pattern it
// can't read (patternsUnread), which Key refuses; and otherwise each path it keeps by its name (keeps), each symbolic
// link and submodule gitlink, since a walk can reach judged files through either and its name says nothing of what is
// behind it, and every directory holding one of those at any depth, the listings a walk reads on its way to them.
func (judged NamesJudged) Keyed(entries []tree.Entry) func(entryPath string) bool {
	if len(judged.Patterns) == 0 || len(judged.patternsUnread()) > 0 {
		return func(string) bool { return true }
	}
	keyed := map[string]bool{}
	for _, entry := range entries {
		if entry.Type != "commit" && entry.Mode != symbolicLinkMode && !judged.keeps(entry.Path) {
			continue
		}
		keyed[entry.Path] = true
		for directory := path.Dir(entry.Path); directory != "." && directory != "/"; directory = path.Dir(directory) {
			keyed[directory] = true
		}
	}
	return func(entryPath string) bool { return keyed[entryPath] }
}

// Key is the names part of the key of a reader declaring judged over entries, a tree's listing as Keyed reads it: the
// sha256, in hex, of the mode and path of each path Keyed holds, in path order, less each passedBy reports, a path
// below a directory the reader's walks never enter, whose listing they never read; nil passes none by. A path added,
// removed, renamed or made another kind among them moves it, and an edit to a file's contents doesn't, since what the
// reader reads of a file's bytes is a part of its key of the caller's own. A declaration holding a pattern it can't
// read is refused, so a reader whose names can't be read gets no key and is never replayed.
func (judged NamesJudged) Key(entries []tree.Entry, passedBy func(entryPath string) bool) (string, error) {
	if unread := judged.patternsUnread(); len(unread) > 0 {
		return "", errors.New("the names it judges can't be read: " + strings.Join(unread, "; "))
	}
	keyed := judged.Keyed(entries)
	sorted := slices.SortedFunc(slices.Values(entries), func(first tree.Entry, second tree.Entry) int {
		return strings.Compare(first.Path, second.Path)
	})
	names := sha256.New()
	for _, entry := range sorted {
		if !keyed(entry.Path) || (passedBy != nil && passedBy(entry.Path)) {
			continue
		}
		fmt.Fprintf(names, "%s %s\x00", entry.Mode, entry.Path)
	}
	return hex.EncodeToString(names.Sum(nil)), nil
}

// AbsenceKeyed reports whether the names part of a reader declaring judged would move were entryPath, a slash path
// from the tree's root that the tree doesn't hold, to arrive as a file: always for a declaration Keyed keeps every
// path for, and otherwise for a path it would keep by its name (keeps), or one with a `.git` segment in any case,
// which git never holds in a tree, so the tree itself keys its absence. A reader's read proof vouches for an absence
// its test read only when this holds, or when a part of its key of the caller's own would hold the path, as a contents
// part holds each file it judges; any other is a name its walks pass by, whose arrival would move nothing.
func (judged NamesJudged) AbsenceKeyed(entryPath string) bool {
	if len(judged.Patterns) == 0 || len(judged.patternsUnread()) > 0 {
		return true
	}
	if slices.ContainsFunc(strings.Split(entryPath, "/"), func(segment string) bool {
		return strings.EqualFold(segment, ".git")
	}) {
		return true
	}
	return judged.keeps(entryPath)
}

// keeps reports whether judged's names part holds entryPath by its name: a path holding a character outside ASCII,
// which it can't fold as a case-insensitive volume does, or one a pattern of Patterns or StatedByName matches with the
// letters of both folded.
func (judged NamesJudged) keeps(entryPath string) bool {
	// Only ASCII folds here, on purpose. Keeping every other path in the key means the worst a name this can't fold
	// costs is a rerun, never a replay that stands for a tree whose names moved, and that is worth more than taking
	// golang.org/x/text as the library's first dependency to fold the rest.
	if !isASCII(entryPath) {
		return true
	}
	folded := strings.ToLower(entryPath)
	return slices.ContainsFunc(slices.Concat(judged.Patterns, judged.StatedByName), func(pattern string) bool {
		return TreePatternMatches(strings.ToLower(pattern), folded)
	})
}

// patternsUnread is why each pattern of judged's Patterns and StatedByName can't narrow its names part, one line
// each, empty when every one can: one holding a character outside ASCII, which it can't fold, or a segment path.Match
// can't read, which would match nothing and so leave out the names it means to keep.
func (judged NamesJudged) patternsUnread() []string {
	var unread []string
	for _, pattern := range slices.Concat(judged.Patterns, judged.StatedByName) {
		if !isASCII(pattern) {
			unread = append(unread, "its pattern "+strconv.Quote(pattern)+" holds a character outside ASCII, "+
				"which it can't fold as a case-insensitive volume does")
			continue
		}
		for segment := range strings.SplitSeq(pattern, "/") {
			if _, matchError := path.Match(segment, ""); matchError != nil {
				unread = append(unread, fmt.Sprintf("its pattern %q doesn't read: %v", pattern, matchError))
				break
			}
		}
	}
	return unread
}

// isASCII reports whether text holds no character outside ASCII.
func isASCII(text string) bool {
	for index := range len(text) {
		if text[index] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// Unproven is why judged stands unproven by testFiles, the reader's package's test files, one line each, empty when it
// stands, since its key trusts each pattern only as far as those tests show it: a declaration of Patterns says its
// Reason, holds UnjudgedNamesGuard, and declares JudgedControlsName, each control a name written in ASCII that it
// keeps (keeps), so a pattern dropped from it while its walk still acts on that name is refused here; every pattern of
// Patterns that reads is matched by a control, its letters folded, so a pattern whose control was dropped is a key no
// test has shown can move, and is refused by name unless Uncontrolled names it and says why; and every pattern of it
// reads (patternsUnread). A pattern of
// StatedByName is asked by a stat, never walked, and needs no control. A declaration of no Patterns keeps every name,
// and stands with no test.
func (judged NamesJudged) Unproven(testFiles []string) []string {
	if len(judged.Patterns) == 0 {
		return nil
	}
	unproven := judged.patternsUnread()
	if strings.TrimSpace(judged.Reason) == "" {
		unproven = append(unproven, "declares the names its walks act on and says no reason")
	}
	if !slices.ContainsFunc(testFiles, func(file string) bool {
		contents, readError := os.ReadFile(file)
		return readError == nil && strings.Contains(string(contents), "func "+UnjudgedNamesGuard+"(")
	}) {
		unproven = append(unproven, "declares the names its walks act on, and none of its tests is "+
			UnjudgedNamesGuard+", which shows its walks pass every other name by")
	}
	controls, declared, unread := judgedControlsOf(testFiles)
	unproven = append(unproven, unread...)
	if !declared {
		return append(unproven, "declares the names its walks act on, and none of its tests declares "+
			JudgedControlsName+", the names "+UnjudgedNamesGuard+" plants to show each moves its answer")
	}
	if len(controls) == 0 && len(unread) == 0 {
		unproven = append(unproven, "declares an empty "+JudgedControlsName+", so no name shows its walks act")
	}
	for _, control := range controls {
		switch {
		case !isASCII(control):
			unproven = append(unproven, "its control "+strconv.Quote(control)+" holds a character outside ASCII, "+
				"which the key keeps whatever the patterns say, so it shows no pattern holds it")
		case !judged.keeps(control):
			unproven = append(unproven, "its control "+control+" matches no pattern of the names it judges, so "+
				"its walks act on a name its key doesn't hold")
		}
	}
	// A declaration whose controls are empty or can't be read is refused for that already, and every pattern would
	// only say it again.
	for _, pattern := range judged.Patterns {
		if len(controls) == 0 || !patternReads(pattern) {
			continue
		}
		controlled := slices.ContainsFunc(controls, func(control string) bool {
			return isASCII(control) && TreePatternMatches(strings.ToLower(pattern), strings.ToLower(control))
		})
		reason, named := judged.Uncontrolled[pattern]
		switch {
		case controlled && named:
			unproven = append(unproven, "names its pattern "+strconv.Quote(pattern)+" uncontrolled, and a control of "+
				"its "+JudgedControlsName+" matches it, so the name is no longer true")
		case !controlled && !named:
			unproven = append(unproven, "its pattern "+strconv.Quote(pattern)+" matches none of its "+JudgedControlsName+
				", so no test shows a name it keeps moves the answer, and it isn't named uncontrolled with why")
		case !controlled && strings.TrimSpace(reason) == "":
			unproven = append(unproven, "names its pattern "+strconv.Quote(pattern)+" uncontrolled and says no reason")
		}
	}
	for _, pattern := range slices.Sorted(maps.Keys(judged.Uncontrolled)) {
		if !slices.Contains(judged.Patterns, pattern) {
			unproven = append(unproven, "names "+strconv.Quote(pattern)+" uncontrolled, which isn't one of its patterns")
		}
	}
	return unproven
}

// patternReads says whether pattern can narrow a names part, as patternsUnread holds every pattern to: written in
// ASCII, each segment one path.Match reads.
func patternReads(pattern string) bool {
	if !isASCII(pattern) {
		return false
	}
	for segment := range strings.SplitSeq(pattern, "/") {
		if _, matchError := path.Match(segment, ""); matchError != nil {
			return false
		}
	}
	return true
}

// judgedControlsOf is the JudgedControlsName testFiles declare at their top level, each element's value, whether any
// declares it, and why an element or a file can't be read, one line each: a file that doesn't read or parse, or an
// element that is no string literal, which only a run could read.
func judgedControlsOf(testFiles []string) ([]string, bool, []string) {
	var controls []string
	var unread []string
	declared := false
	for _, file := range testFiles {
		parsed, parseError := parser.ParseFile(token.NewFileSet(), file, nil, parser.SkipObjectResolution)
		if parseError != nil {
			unread = append(unread, "its test file "+file+" doesn't parse: "+parseError.Error())
			continue
		}
		for _, declaration := range parsed.Decls {
			general, isGeneral := declaration.(*ast.GenDecl)
			if !isGeneral || general.Tok != token.VAR {
				continue
			}
			for _, specification := range general.Specs {
				value, isValue := specification.(*ast.ValueSpec)
				if !isValue {
					continue
				}
				for index, name := range value.Names {
					if name.Name != JudgedControlsName {
						continue
					}
					declared = true
					var literal *ast.CompositeLit
					if index < len(value.Values) {
						literal, _ = value.Values[index].(*ast.CompositeLit)
					}
					if literal == nil {
						unread = append(unread, "its "+JudgedControlsName+" in "+file+" is no composite literal")
						continue
					}
					for _, element := range literal.Elts {
						control, why := stringLiteral(element)
						if why != "" {
							unread = append(unread, "its "+JudgedControlsName+" in "+file+" holds "+why)
							continue
						}
						controls = append(controls, control)
					}
				}
			}
		}
	}
	return controls, declared, unread
}

// stringLiteral is the value of expression, a Go string literal, or why it is none.
func stringLiteral(expression ast.Expr) (string, string) {
	literal, isLiteral := expression.(*ast.BasicLit)
	if !isLiteral || literal.Kind != token.STRING {
		return "", fmt.Sprintf("an element that is no string literal, a %T", expression)
	}
	value, unquoteError := strconv.Unquote(literal.Value)
	if unquoteError != nil {
		return "", "the literal " + literal.Value + ", which doesn't unquote"
	}
	return value, ""
}

// PlantedNames is what UnjudgedNamesGuard hands PlantUnjudgedNames, for a reader whose walks answer an Answer: how to
// lay the reader's fixture, read its answer and tell two answers apart, the folder of names its declaration matches
// none of, the names it matches, each planted alone, and how many of those are read at once.
type PlantedNames[Answer any] struct {
	// Lay lays the reader's fixture, a tree its walks act on, in a new directory each call, and answers its root.
	Lay func() (string, error)
	// Read is what the reader's walks answer over the tree at root.
	Read func(root string) (Answer, error)
	// Difference is how with, an answer read with a name planted, differs from without, the answer it is held to, in
	// words, empty when the two are the same: a reader whose walks list every directory they enter by design compares
	// what is left once the directories without holds none of are taken out, and one whose answer holds pointers
	// compares what they point to. None compares the two by reflect.DeepEqual and shows each as `%+v` does.
	Difference func(with Answer, without Answer) string
	// Unjudged is a folder of files whose names the reader's declaration matches none of, each a slash path below the
	// fixture's root to its contents: a document, notes and data, one named in capitals, at more than one depth.
	Unjudged map[string]string
	// Controls are names the reader's walks act on, slash paths below the fixture's root, one for each pattern of its
	// declaration the fixture can show acted on: the test file's JudgedControlsName, which Unproven holds to the
	// declaration.
	Controls []string
	// Plant plants control, one of Controls, below root as the reader's walks would act on it: a Go file that parses,
	// a directory where the walk acts on one.
	Plant func(root string, control string) error
	// InPlace reads each answer and the one it is held to in one fixture, before a planting and after it, for an
	// answer that holds its fixture's root, such as an absolute path: the folder planted in the fixture read without
	// it, and each control in a fixture laid with the folder, read before the control and after it, two answers a
	// control. Otherwise each answer is read in a fixture of its own, laid for it, as a reader that records what it
	// reads once for each directory needs, and each control's answer is held to the folder's, one answer a control;
	// the folder's answer, read in another fixture than the one without it, shows the answer holds no fixture's root.
	InPlace bool
	// Prepare readies control's fixture at root before the answer it is held to is read, such as by making the
	// directory it is planted in, so the answer can move only by the control's own name; none prepares nothing. Only
	// InPlace reads an answer before the planting, so a planted that prepares and isn't InPlace is refused.
	Prepare func(root string, control string) error
	// Parallel is how many controls are read at once, each in a fixture of its own, so Lay, Read, Prepare and Plant
	// are called from more than one goroutine at a time: zero reads as many at once as runtime.GOMAXPROCS, as `go
	// test` runs parallel tests by default, and one reads them one after another. The folder's answers are read
	// first, on the caller's goroutine.
	Parallel int
}

// PlantUnjudgedNames is the answers a reader's walks give without planted's Unjudged and with it, each the zero
// Answer where it wasn't read, for whatever else the reader's test holds them to, and why planted fails to show the
// walks pass by every name its declaration leaves out and act on each it keeps, one line each, empty when it shows
// both. Unjudged, planted in a fixture, leaves its answer as it was without it (Difference), so a key that the folder
// moves no part of replays an answer the folder could not have changed; and each of Controls, planted beside Unjudged,
// moves the answer the fixture and the folder give, so a walk that comes to pass that name by is refused, by the
// control's name, in the order of Controls. A control whose reading stops its goroutine before it answers, as a
// test's FailNow does in a goroutine the test didn't start, is refused, never read as moved. A planted with no
// Unjudged, no Controls or a function missing shows neither, and is refused, as is one that prepares a control and
// reads no answer before planting it, or reads fewer than one control at once.
func PlantUnjudgedNames[Answer any](planted PlantedNames[Answer]) (Answer, Answer, []string) {
	var unread Answer
	if planted.Lay == nil || planted.Read == nil || planted.Plant == nil {
		return unread, unread, []string{"it says no way to lay the fixture, read its answer or plant a control"}
	}
	var failures []string
	if len(planted.Unjudged) == 0 {
		failures = append(failures, "it plants no unjudged name, so nothing shows its walks pass one by")
	}
	if len(planted.Controls) == 0 {
		failures = append(failures, "it plants no control, so nothing shows its walks act on a name they keep")
	}
	if planted.Prepare != nil && !planted.InPlace {
		failures = append(failures, "it prepares each control and reads no answer before planting one, which only "+
			"InPlace reads")
	}
	if planted.Parallel < 0 {
		failures = append(failures, fmt.Sprintf("it reads %d controls at once, fewer than one", planted.Parallel))
	}
	if len(failures) > 0 {
		return unread, unread, failures
	}
	difference := planted.Difference
	if difference == nil {
		difference = deepDifference[Answer]
	}
	root, laidFailure := laidFixture(planted, nil)
	if laidFailure != "" {
		return unread, unread, []string{laidFailure}
	}
	without, readError := planted.Read(root)
	if readError != nil {
		return unread, unread, []string{"reading the answer: " + readError.Error()}
	}
	if !planted.InPlace {
		root, laidFailure = laidFixture(planted, planted.Unjudged)
		if laidFailure != "" {
			return without, unread, []string{laidFailure}
		}
	} else if writeError := writeFiles(root, planted.Unjudged); writeError != nil {
		return without, unread, []string{"planting the unjudged folder: " + writeError.Error()}
	}
	with, readError := planted.Read(root)
	if readError != nil {
		return without, unread, []string{"reading the answer with the unjudged folder: " + readError.Error()}
	}
	if moved := difference(with, without); moved != "" {
		failures = append(failures, "the answer moved with the unjudged folder: "+moved)
	}
	return without, with, append(failures, readControls(planted, difference, with)...)
}

// readControls is why each of planted's Controls fails to move its answer, in the order of Controls, read Parallel at
// a time, each control's answer held by difference to with, the folder's answer, unless planted reads InPlace.
func readControls[Answer any](
	planted PlantedNames[Answer],
	difference func(with Answer, without Answer) string,
	with Answer,
) []string {
	atOnce := planted.Parallel
	if atOnce == 0 {
		atOnce = runtime.GOMAXPROCS(0)
	}
	slots := make(chan struct{}, atOnce)
	refusals := make([]string, len(planted.Controls))
	var reading sync.WaitGroup
	for index, control := range planted.Controls {
		reading.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			// A reading that stops its goroutine, as FailNow does, still runs this, and leaves no refusal of its own,
			// so its control is refused here rather than read as moved.
			answered := false
			defer func() {
				if !answered {
					refusals[index] = control + ": its reading stopped before it gave an answer"
				}
			}()
			refusals[index] = readControl(planted, difference, with, control)
			answered = true
		})
	}
	reading.Wait()
	return slices.DeleteFunc(refusals, func(refusal string) bool { return refusal == "" })
}

// readControl is why control fails to move planted's answer, empty when it moves it: planted in a fixture laid with
// the folder, its answer is held to with, or for planted InPlace, to the answer that fixture gave once prepared
// (Prepare) and before the planting.
func readControl[Answer any](
	planted PlantedNames[Answer],
	difference func(with Answer, without Answer) string,
	with Answer,
	control string,
) string {
	root, laidFailure := laidFixture(planted, planted.Unjudged)
	if laidFailure != "" {
		return control + ": " + laidFailure
	}
	alone := with
	if planted.InPlace {
		if planted.Prepare != nil {
			if prepareError := planted.Prepare(root, control); prepareError != nil {
				return control + ": preparing it: " + prepareError.Error()
			}
		}
		var readError error
		if alone, readError = planted.Read(root); readError != nil {
			return control + ": reading the answer before it: " + readError.Error()
		}
	}
	if plantError := planted.Plant(root, control); plantError != nil {
		return control + ": planting it: " + plantError.Error()
	}
	moved, readError := planted.Read(root)
	switch {
	case readError != nil:
		return control + ": reading the answer with it planted: " + readError.Error()
	case difference(moved, alone) == "":
		return control + " left the answer as it was, so the walks pass its name by"
	}
	return ""
}

// deepDifference is how with differs from without by reflect.DeepEqual, which follows a pointer to what it points to,
// each shown as `%+v` shows it, empty when the two are deeply equal.
func deepDifference[Answer any](with Answer, without Answer) string {
	if reflect.DeepEqual(with, without) {
		return ""
	}
	return fmt.Sprintf("%+v with it, %+v without", with, without)
}

// laidFixture lays planted's fixture with files planted in it, and answers its root, or why it couldn't, empty when
// it could.
func laidFixture[Answer any](planted PlantedNames[Answer], files map[string]string) (string, string) {
	root, layError := planted.Lay()
	if layError != nil {
		return "", "laying the fixture: " + layError.Error()
	}
	if writeError := writeFiles(root, files); writeError != nil {
		return "", "planting the unjudged folder: " + writeError.Error()
	}
	return root, ""
}

// writeFiles writes each of files, a slash path below root to its contents, making the directories it needs.
func writeFiles(root string, files map[string]string) error {
	for filePath, contents := range files {
		place := filepath.Join(root, filepath.FromSlash(filePath))
		if makeError := os.MkdirAll(filepath.Dir(place), 0o755); makeError != nil {
			return makeError
		}
		if writeError := os.WriteFile(place, []byte(contents), 0o644); writeError != nil {
			return writeError
		}
	}
	return nil
}

// UncontrolledCount opens the name of the Count CountUncontrolled writes for a reader, before a space and the reader's
// own name: `UncontrolledPatterns example.com/module/census`.
const UncontrolledCount = "UncontrolledPatterns"

// CountUncontrolled writes how many of judged's Patterns its reader takes on trust, each that Uncontrolled names, as a
// Count of the step named UncontrolledCount, a space and reader, zero included, so a report says how much of a
// whole-tree reader's reach no test has shown can move. A step that keys a reader declaring judged calls it once for
// each reader, since a Count's name repeated on one step makes a runner's framed reader drop every count of it. A name
// Uncontrolled holds that isn't one of Patterns isn't counted, since Unproven refuses it.
func (judged NamesJudged) CountUncontrolled(stepContext *steward.Context, reader string) error {
	uncontrolled := 0
	for _, pattern := range judged.Patterns {
		if _, named := judged.Uncontrolled[pattern]; named {
			uncontrolled++
		}
	}
	return stepContext.Count(UncontrolledCount+" "+reader, uint64(uncontrolled))
}
