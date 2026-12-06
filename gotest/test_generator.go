package gotest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/system-inc/steward-go/report"
	"github.com/system-inc/steward-go/steward"
)

// GoTestGenerator is a generator whose files a go test writes when run with one of its own flags, such as golden
// files a test rewrites under `-update-golden` and checks without it. generate runs the test with the flag, in place,
// and verify runs the same test without it as the generator's Check, so verify fails on drift and writes nothing:
//
//	gotest.GoTestGenerator("parser golden files", "./parser", "TestGolden", "update-golden", []string{"parser/testdata/golden"})
//
// is generate's `go test ./parser -run '^TestGolden$' -json -count=1 -args -update-golden` and verify's
// `go test ./parser -run '^TestGolden$' -json`, each run in the project's root, and a person reruns the check as
// `go test ./parser -run '^TestGolden$'`.
//
// packagePath is the one package go test runs, as go names it from the root, such as ./parser. test is the test's
// name as it is, never a pattern: a top-level test, Test then letters, digits and underscores, or a subtest's path
// beneath one, TestGolden/case, each level matched whole and literally, as go -run reads a pattern split at its
// slashes. flag is the flag's name as the test declares it with the flag package, update-golden with no dash, since
// a name given with its dash would be read two ways. owns are the generator's Owns, as a Generator's are.
//
// A go test whose -run matches nothing exits 0, so a test renamed, misspelled or left out by a build constraint
// would pass a check that judged nothing and a write that wrote nothing. Each run is read from its -json events, and
// fails the generator unless the test and each level of it named ran and passed; one that skipped judged nothing.
//
// The check may replay a pass go test cached: go keys a cached result on the test binary and on every file under
// the module the test opened, so a golden file changed since the pass runs the test again, and a replay holds the
// test's own events as the run did. The write is never cached, since `-count=1` and the flag after -args each keep
// go from answering for a run that must write.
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
	selection := []string{"test", packagePath, "-run", testRunPattern(test)}
	generator.InPlace = &steward.Tool{Name: "go", Arguments: slices.Concat(selection, []string{"-json", "-count=1", "-args", "-" + flag})}
	// The check judges the candidate's golden files against the candidate's test, so on a run built from the base it
	// runs in the candidate's laid tree; the write writes the checkout's own files, on generate alone, and runs there.
	generator.Check = &steward.Tool{Name: "go", UnderTest: true, Arguments: slices.Concat(selection, []string{"-json"})}
	generator.Rerun = shellCommand(slices.Concat([]string{"go"}, selection)...)
	generator.RunTool = func(stepContext *steward.Context, tool steward.Tool) (steward.ToolResult, error) {
		return runGeneratorTest(stepContext, tool, packagePath, test)
	}
	return generator
}

// runGeneratorTest runs one go test -json of a go test generator and reads its events. The result's Output is what
// go said on standard error, then what the test said, as go test prints it without -json, so a Failure's lines read
// as a person's own run would. A go test that exited 0 without test and each level of it passing is a
// GeneratorFailure naming the level that didn't.
func runGeneratorTest(stepContext *steward.Context, tool steward.Tool, packagePath string, test string) (steward.ToolResult, error) {
	stream := &generatorTestStream{ended: map[string]string{}}
	tool.StandardOutput = stream
	result, failure := stepContext.RunTool(tool)
	stream.flush()
	// RunTool takes the root out of what it keeps, and the root's other spellings are taken out by the report's writer.
	said := report.RelativeToRoots(strings.Join(stream.said, "\n"), stepContext.WorkingDirectory)
	if said != "" {
		result.Output = append(append(result.Output, said...), '\n')
	}
	result.OutputCut += stream.cut
	if failure != nil || result.Failed() {
		return result, failure
	}
	if problem := stream.unran(packagePath, test); problem != "" {
		return result, &steward.GeneratorFailure{Message: problem, Lines: result.Lines()}
	}
	return result, nil
}

// generatorTestStream reads what one go test -json writes on standard output, a line at a time: how each test ended,
// by its whole name, and what was said, as go test prints it without -json. RunTool answers only once the go test's
// output has ended, so the stream is read only after every write to it is done, and holds no lock.
type generatorTestStream struct {
	// pending is the start of a line not yet ended. unread is set once a line passed outputLineBound and was dropped.
	pending []byte
	unread  bool
	// ended is each test's last pass, fail or skip, by its whole name.
	ended map[string]string
	// said are the lines said, the last of them, at most steward.ToolOutputKept bytes, and cut the bytes let go
	// before them.
	said      []string
	saidBytes int
	cut       int64
}

func (stream *generatorTestStream) Write(text []byte) (int, error) {
	stream.pending = append(stream.pending, text...)
	for {
		end := bytes.IndexByte(stream.pending, '\n')
		if end < 0 {
			break
		}
		stream.readLine(stream.pending[:end])
		stream.pending = stream.pending[end+1:]
	}
	if len(stream.pending) > outputLineBound {
		stream.unread = true
		stream.pending = nil
	}
	stream.pending = slices.Clone(stream.pending)
	return len(text), nil
}

// flush reads a last line the go test left unended.
func (stream *generatorTestStream) flush() {
	if len(stream.pending) > 0 {
		stream.readLine(stream.pending)
		stream.pending = nil
	}
}

// readLine reads one line the go test wrote, its newline taken off.
func (stream *generatorTestStream) readLine(line []byte) {
	var event testEvent
	// go test -json writes only events on standard output, and anything else there is said as it stands.
	if json.Unmarshal(line, &event) != nil {
		stream.say(strings.TrimSuffix(string(line), "\r"))
		return
	}
	switch event.Action {
	case "output", "build-output":
		// A `=== RUN` frame only announces a test, as packageAccount leaves it out too.
		if text := strings.TrimRight(event.Output, "\n"); !strings.HasPrefix(text, "=== ") {
			stream.say(text)
		}
	case "pass", "fail", "skip":
		if event.Test != "" {
			stream.ended[event.Test] = event.Action
		}
	}
}

// say keeps one line said, letting go of the first ones once more than steward.ToolOutputKept bytes are held.
func (stream *generatorTestStream) say(line string) {
	stream.said = append(stream.said, line)
	stream.saidBytes += len(line) + 1
	for stream.saidBytes > steward.ToolOutputKept && len(stream.said) > 1 {
		stream.saidBytes -= len(stream.said[0]) + 1
		stream.cut += int64(len(stream.said[0]) + 1)
		stream.said = stream.said[1:]
	}
}

// unran says why the go test of packagePath didn't run test, each level of it run and passed, and is empty when it
// did. The levels are read from the top, so a parent that skipped is named before the subtest it never ran.
func (stream *generatorTestStream) unran(packagePath string, test string) string {
	levels := strings.Split(test, "/")
	for index := range levels {
		name := strings.Join(levels[:index+1], "/")
		switch ended := stream.ended[name]; ended {
		case "pass":
			continue
		case "skip":
			return fmt.Sprintf("%s skipped in %s, and a test that skips judges and writes nothing", name, packagePath)
		case "":
			if stream.unread {
				return fmt.Sprintf("a line go test said passed %d bytes, so whether %s ran in %s couldn't be read", outputLineBound, name, packagePath)
			}
			return fmt.Sprintf("go test ran no test named %s in %s, and exited 0 having judged and written nothing; a test renamed, misspelled or left out by a build constraint isn't run", name, packagePath)
		default:
			return fmt.Sprintf("%s ended %s in %s, and go test still exited 0", name, ended, packagePath)
		}
	}
	return ""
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
