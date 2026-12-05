package gotest

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/system-inc/steward-go/steward"
)

// GoTestGenerator is a generator whose files a go test writes when run with one of its own flags, such as golden
// files a test rewrites under `-update-golden` and checks without it. generate runs the test with the flag, in place,
// and verify runs the same test without it as the generator's Check, so verify fails on drift and writes nothing:
//
//	gotest.GoTestGenerator("parser golden files", "./parser", "TestGolden", "update-golden", []string{"parser/testdata/golden"})
//
// is generate's `go test ./parser -run '^TestGolden$' -count=1 -args -update-golden` and verify's
// `go test ./parser -run '^TestGolden$'`, each run in the project's root.
//
// packagePath is the one package go test runs, as go names it from the root, such as ./parser. test is the test's
// name as it is, never a pattern: a top-level test, Test then letters, digits and underscores, or a subtest's path
// beneath one, TestGolden/case, each level matched whole and literally, as go -run reads a pattern split at its
// slashes. flag is the flag's name as the test declares it with the flag package, update-golden with no dash, since
// a name given with its dash would be read two ways. owns are the generator's Owns, as a Generator's are.
//
// The check may replay a pass go test cached: go keys a cached result on the test binary and on every file under
// the module the test opened, so a golden file changed since the pass runs the test again. The write is never
// cached, since `-count=1` and the flag after -args each keep go from answering for a run that must write.
//
// A constructor can't answer an error, so arguments the generator can't run with are said when it runs. An empty
// name or owns is refused by RunGenerators and CheckGenerators as any Generator's is, before any generator runs.
// A package, test or flag that can't be run is a generator whose Write refuses with why, on generate and verify
// alike, once the generators before it have run.
func GoTestGenerator(name string, packagePath string, test string, flag string, owns []string) steward.Generator {
	generator := steward.Generator{Name: name, Owns: slices.Clone(owns)}
	if problem := goTestGeneratorProblem(packagePath, test, flag); problem != "" {
		generator.Write = func(*steward.Context, string) error {
			return steward.Refuse(fmt.Sprintf("the generator %s can't be run: %s", name, problem))
		}
		return generator
	}
	check := []string{"test", packagePath, "-run", testRunPattern(test)}
	generator.InPlace = &steward.Tool{Name: "go", Arguments: slices.Concat(check, []string{"-count=1", "-args", "-" + flag})}
	generator.Check = &steward.Tool{Name: "go", Arguments: check}
	generator.Rerun = shellCommand(slices.Concat([]string{"go"}, check)...)
	return generator
}

// goTestGeneratorProblem says why a go test generator's package, test or flag can't be run, and is empty when
// they can.
func goTestGeneratorProblem(packagePath string, test string, flag string) string {
	switch {
	case packagePath == "":
		return "it names no package for go test to run"
	case strings.HasPrefix(packagePath, "-"):
		return fmt.Sprintf("its package %q begins with a dash, which go test would read as a flag", packagePath)
	}
	levels := strings.Split(test, "/")
	if !topLevelTest.MatchString(levels[0]) {
		return fmt.Sprintf("its test %q isn't a test's name: a top-level test is Test then letters, digits and underscores, given as it is and never as a pattern", test)
	}
	for _, level := range levels[1:] {
		// go names a subtest with each space written as _ and each character it can't print escaped, so a level
		// holding either, or empty, names no subtest go runs.
		if level == "" || strings.ContainsFunc(level, func(character rune) bool { return character == ' ' || !strconv.IsPrint(character) }) {
			return fmt.Sprintf("its test %q holds a subtest level that is empty or holds a space or a character go can't print, and go names no subtest so", test)
		}
	}
	switch {
	case flag == "":
		return "it names no flag for the test to write its files with"
	case strings.HasPrefix(flag, "-"):
		return fmt.Sprintf("its flag %q is given with a dash: give the flag's name alone, as the test declares it, and the generator adds the dash", flag)
	case strings.ContainsFunc(flag, func(character rune) bool { return character == '=' || character == ' ' || !strconv.IsPrint(character) }):
		return fmt.Sprintf("its flag %q isn't a switch's name, which holds no = or space, since the generator gives the switch with no value", flag)
	}
	return ""
}
