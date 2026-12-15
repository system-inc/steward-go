package steward

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/system-inc/steward-go/source/report"
)

// A person's own verify keeps what it found green, so running it again on the same exact inputs costs nothing
// (libraries/nexus/source/steward/contract/Commands.md, verify, Verdicts a local run keeps). A verify a Local run makes
// on the checkout itself, with no change commit, base commit or git repository set, that ends Passed keeps a verdict
// under the sha256 of its exact inputs, and the next such verify of the same key within a day replays it: every step it
// would run ends Replayed and every Measure step Skipped. No other run reason, and no other command, reads or writes
// these verdicts. Replaying is safe only because tests are sealed: a step whose verdict a file git ignores decides is a
// bug in that step.

// verdictContractVersion is the contract version a verdict's key names first, so a verdict kept under one version's
// key never answers another's.
const verdictContractVersion = 1

// verdictLifetime is how long a verdict answers for from when it was kept: a day, 86,400,000 milliseconds.
const verdictLifetime = 24 * time.Hour

// verdictDirectoryPath is where verdicts are kept below the outermost repository's root, which that repository must
// ignore.
const verdictDirectoryPath = ".cache/steward/verdicts"

// replayedMeasuresNothing is why a Measure step is Skipped on a verify a verdict answered: nothing ran, so nothing was
// measured.
const replayedMeasuresNothing = "a replayed verify measures nothing"

// verdictKeyPattern is a key: a sha256 in lowercase hex, and so a file name of its own and never a path.
var verdictKeyPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// verdictFilePattern is a verdict's file name, its key and `.json`.
var verdictFilePattern = regexp.MustCompile(`^([0-9a-f]{64})\.json$`)

// VerdictKeeper names the exact inputs of a verify a Local run makes on the checkout itself. FromProcess hands
// ReadCheckoutInputs; a test hands a keeper of its own, or none.
type VerdictKeeper struct {
	// Inputs names the exact inputs of the checkout at root, read with variables as the run's own, and the
	// directory its verdicts are kept in, or answers why they can't be named, when nothing is kept or replayed.
	// bounded ends with the command's deadline. Nil names none, and nothing is kept or replayed.
	Inputs func(bounded context.Context, root string, variables map[string]string) (CheckoutInputs, error)
}

// CheckoutInputs are a checkout's exact inputs, one fact a line, as the last lines of a verdict's key, and the
// directory its verdicts are kept in.
type CheckoutInputs struct {
	Lines     []string
	Directory string
}

// verdict is one kept verdict as the contract spells its file.
type verdict struct {
	// Key is the key it is kept under, the sha256 of Inputs.
	Key string `json:"key"`
	// Subject is the project's name and the command's word, for a person reading it.
	Subject string `json:"subject"`
	// RecordedAtInMilliseconds is when it was kept, in milliseconds since the Unix epoch.
	RecordedAtInMilliseconds int64 `json:"recordedAtInMilliseconds"`
	// RecordedBy is who kept it: `steward verify`.
	RecordedBy string `json:"recordedBy"`
	// Inputs are the key's lines.
	Inputs []string `json:"inputs"`
}

// verdictToKeep is the verdict a run keeps once it ends Passed: the directory it is kept in, its key, and the lines
// the key was made of.
type verdictToKeep struct {
	directory string
	key       string
	lines     []string
}

// verdictKey is the key of lines: the lowercase hex sha256 of them, each ended by one line feed, in the order given.
func verdictKey(lines []string) string {
	hash := sha256.New()
	for _, line := range lines {
		// Ignored: a hash's Write never fails.
		_, _ = io.WriteString(hash, line+"\n")
	}
	return hex.EncodeToString(hash.Sum(nil))
}

// jsonText is value written as a JSON string as JSON.stringify writes one, the spelling a TypeScript steward's key
// holds: a quote, a backslash and every control character escaped, `\b`, `\f`, `\n`, `\r` and `\t` by their short
// forms, and everything else as itself. A byte that isn't UTF-8 is written as U+FFFD, as a string read from it would
// hold.
func jsonText(value string) string {
	var text strings.Builder
	text.WriteByte('"')
	for _, character := range value {
		switch character {
		case '"':
			text.WriteString(`\"`)
		case '\\':
			text.WriteString(`\\`)
		case '\b':
			text.WriteString(`\b`)
		case '\f':
			text.WriteString(`\f`)
		case '\n':
			text.WriteString(`\n`)
		case '\r':
			text.WriteString(`\r`)
		case '\t':
			text.WriteString(`\t`)
		default:
			if character < 0x20 {
				fmt.Fprintf(&text, `\u%04x`, character)
				continue
			}
			text.WriteRune(character)
		}
	}
	text.WriteByte('"')
	return text.String()
}

// lookUpVerdict decides, as a verify's steps are about to begin, whether a kept verdict answers the run, and if none
// does, which verdict it keeps once it ends Passed. A run whose inputs can't be named does neither, and says why.
func (run *commandRun) lookUpVerdict(commandContext context.Context, steps []Step) {
	kept := run.verdictInputs(commandContext, steps)
	if kept == nil {
		return
	}
	if run.inputs.Replay == ReplayKept {
		found, reason := findVerdict(kept.directory, kept.key, run.environment.Now())
		if found != nil {
			run.replayedFrom = "from " + kept.key[:12]
			run.say("replayed: these exact inputs were green at %s, recorded by %s at %s; %s=None runs every step",
				kept.key[:12], plain(found.RecordedBy), time.UnixMilli(found.RecordedAtInMilliseconds).UTC().Format("2006-01-02T15:04:05.000Z"), VariableReplay)
			return
		}
		run.say("%s at %s, so every step runs", run.relative(reason), kept.key[:12])
	}
	run.verdictToKeep = kept
}

// verdictInputs is the verdict a run of this verify is found and kept under: its key's lines are the contract's
// version, the project, the command, every step it holds in the order they run, the steps asked, the project's own
// flags given, each variable the project reads, each toolchain it declares at the version the Machine read, then the
// checkout's exact inputs, which the environment's keeper names. Nil when the run keeps none: a command but verify, a
// run reason but Local, or a Local run naming a change, a base or a git repository, since each judges a tree other
// than the checkout; no keeper; or inputs it can't name, which it says.
func (run *commandRun) verdictInputs(commandContext context.Context, steps []Step) *verdictToKeep {
	if run.environment.Verdicts.Inputs == nil || run.command != report.CommandVerify || run.inputs.RunReason != report.RunReasonLocal ||
		run.inputs.ChangeCommit != nil || run.inputs.BaseCommit != nil || run.inputs.GitRepository != nil {
		return nil
	}
	lines := []string{
		"contract " + strconv.Itoa(verdictContractVersion),
		"project " + jsonText(run.project.Name),
		"command " + string(run.command),
	}
	for _, step := range steps {
		lines = append(lines, "step "+string(step.Phase)+" "+jsonText(step.Name))
	}
	// Go orders strings by their bytes, which in UTF-8 is the order of their code points.
	for _, name := range slices.Sorted(slices.Values(run.invocation.steps)) {
		lines = append(lines, "asked "+jsonText(name))
	}
	for _, name := range slices.Sorted(maps.Keys(run.invocation.flags)) {
		lines = append(lines, "flag "+name+" "+jsonText(run.invocation.flags[name]))
	}
	for _, name := range run.project.Inputs {
		value, set := run.environment.Variables[name]
		if !set {
			lines = append(lines, "variable "+name+" unset")
			continue
		}
		lines = append(lines, "variable "+name+" "+jsonText(value))
	}
	for _, name := range slices.Sorted(maps.Keys(run.project.Toolchains)) {
		var version string
		if run.machine != nil {
			version = run.machine.Toolchains[name]
		}
		if version == "" {
			run.say("%s's version wasn't read, so no verdict of this %s is replayed or kept", plain(name), run.invocation.word)
			return nil
		}
		lines = append(lines, "toolchain "+name+" "+jsonText(version))
	}
	named, failure := run.environment.Verdicts.Inputs(commandContext, run.environment.WorkingDirectory, run.environment.Variables)
	if failure != nil {
		run.say("this checkout's exact inputs can't be named, so no verdict of this %s is replayed or kept: %s", run.invocation.word, run.relative(failure.Error()))
		return nil
	}
	lines = append(lines, named.Lines...)
	return &verdictToKeep{directory: named.Directory, key: verdictKey(lines), lines: lines}
}

// keepVerdict keeps the verdict of a verify that ended Passed, its report whole, saying so, or on standard error why it
// couldn't be: a verdict left unkept costs the next run its time and changes no outcome.
func (run *commandRun) keepVerdict() {
	kept := run.verdictToKeep
	if kept == nil {
		return
	}
	now := run.environment.Now()
	failure := recordVerdict(kept.directory, verdict{
		Key:                      kept.key,
		Subject:                  run.project.Name + " " + run.invocation.word,
		RecordedAtInMilliseconds: now.UnixMilli(),
		RecordedBy:               "steward " + run.invocation.word,
		Inputs:                   kept.lines,
	}, now)
	if failure != nil {
		fmt.Fprintf(run.environment.StandardError, "steward %s: the green verdict can't be kept: %s\n", run.invocation.word, run.relative(failure.Error()))
		return
	}
	run.say("kept: these exact inputs are green at %s", kept.key[:12])
}

// findVerdict is the verdict directory holds for key when it is there, reads whole, names the same key, and was kept
// no more than a day before now and not after it, or nil and why it doesn't answer.
func findVerdict(directory string, key string, now time.Time) (*verdict, string) {
	if !verdictKeyPattern.MatchString(key) {
		return nil, key + " is no verdict key"
	}
	path := filepath.Join(directory, key+".json")
	text, failure := os.ReadFile(path)
	if errors.Is(failure, os.ErrNotExist) {
		return nil, "no green run of these inputs is recorded"
	}
	if failure != nil {
		return nil, unwrapPath(failure).Error()
	}
	found, failure := readVerdict(text)
	if failure != nil {
		return nil, fmt.Sprintf("%s is no verdict: %v", path, failure)
	}
	if found.Key != key {
		return nil, path + " holds the verdict of another key"
	}
	age := now.Sub(time.UnixMilli(found.RecordedAtInMilliseconds))
	if age < 0 || age > verdictLifetime {
		return nil, fmt.Sprintf("the green run of these inputs from %s is past its day", time.UnixMilli(found.RecordedAtInMilliseconds).UTC().Format("2006-01-02T15:04:05.000Z"))
	}
	return found, ""
}

// readVerdict reads a verdict's file whole: one JSON object holding every field and nothing else.
func readVerdict(text []byte) (*verdict, error) {
	var read struct {
		Key                      *string   `json:"key"`
		Subject                  *string   `json:"subject"`
		RecordedAtInMilliseconds *int64    `json:"recordedAtInMilliseconds"`
		RecordedBy               *string   `json:"recordedBy"`
		Inputs                   *[]string `json:"inputs"`
	}
	decoder := json.NewDecoder(bytes.NewReader(text))
	decoder.DisallowUnknownFields()
	if failure := decoder.Decode(&read); failure != nil {
		return nil, failure
	}
	if _, failure := decoder.Token(); !errors.Is(failure, io.EOF) {
		return nil, errors.New("something follows its object")
	}
	if read.Key == nil || read.Subject == nil || read.RecordedAtInMilliseconds == nil || read.RecordedBy == nil || read.Inputs == nil {
		return nil, errors.New("a field is missing")
	}
	return &verdict{Key: *read.Key, Subject: *read.Subject, RecordedAtInMilliseconds: *read.RecordedAtInMilliseconds, RecordedBy: *read.RecordedBy, Inputs: *read.Inputs}, nil
}

// recordVerdict keeps kept in directory under its key, written whole to a file of its own beside it and renamed over
// it, then removes every verdict there that no longer answers at now, past its day among them, so the directory holds
// about a day of green runs.
func recordVerdict(directory string, kept verdict, now time.Time) error {
	if !verdictKeyPattern.MatchString(kept.Key) {
		return fmt.Errorf("%s is no verdict key", kept.Key)
	}
	var text bytes.Buffer
	encoder := json.NewEncoder(&text)
	encoder.SetEscapeHTML(false)
	if failure := encoder.Encode(kept); failure != nil {
		return failure
	}
	if failure := os.MkdirAll(directory, 0o755); failure != nil {
		return unwrapPath(failure)
	}
	written, failure := os.CreateTemp(directory, kept.Key+".json.*.writing")
	if failure != nil {
		return unwrapPath(failure)
	}
	_, failure = written.Write(text.Bytes())
	failure = errors.Join(failure, written.Close())
	if failure == nil {
		failure = os.Rename(written.Name(), filepath.Join(directory, kept.Key+".json"))
	}
	if failure != nil {
		// Ignored: the file half written is the run's own, and one left behind matches no verdict's name.
		_ = os.Remove(written.Name())
		return unwrapPath(failure)
	}
	entries, failure := os.ReadDir(directory)
	if failure != nil {
		return unwrapPath(failure)
	}
	for _, entry := range entries {
		match := verdictFilePattern.FindStringSubmatch(entry.Name())
		if match == nil || match[1] == kept.Key {
			continue
		}
		if found, _ := findVerdict(directory, match[1], now); found != nil {
			continue
		}
		if failure := os.Remove(filepath.Join(directory, entry.Name())); failure != nil && !errors.Is(failure, os.ErrNotExist) {
			return unwrapPath(failure)
		}
	}
	return nil
}

// ReadCheckoutInputs names the exact inputs of a run in the live checkout at root, as FromProcess's keeper does: the
// tree of the outermost repository holding root and of every submodule under it (readCheckoutTrees), then what a Go
// steward's steps read from outside every tree (readGoInputs). The verdicts are kept in the outermost repository's
// .cache/steward/verdicts. Every program it runs is handed variables, and nothing else of the process's.
func ReadCheckoutInputs(bounded context.Context, root string, variables map[string]string) (CheckoutInputs, error) {
	lines, outermost, failure := readCheckoutTrees(bounded, root, variables)
	if failure != nil {
		return CheckoutInputs{}, failure
	}
	goLines, failure := readGoInputs(bounded, outermost, variables)
	if failure != nil {
		return CheckoutInputs{}, failure
	}
	return CheckoutInputs{Lines: append(lines, goLines...), Directory: filepath.Join(outermost, filepath.FromSlash(verdictDirectoryPath))}, nil
}

/*
 * readCheckoutTrees names the trees of a run in the live checkout at root, and the outermost repository holding it.
 * The repositories are the outermost one, found up through each superproject, and every submodule under it, each
 * gitlink in its parent's index tree, depth first. Each must be checked out as a repository of its own and hold on
 * disk only what its index holds: `git status --porcelain=v1 --untracked-files=all --ignore-submodules=dirty` prints
 * only entries whose second column is a space, so no change git hasn't staged, no merge left unresolved, no file git
 * neither tracks nor ignores, and no submodule at a commit other than the one its parent's index records. Each is
 * keyed by its index's tree (`git write-tree`) as `tree <path> <tree>`, the outermost as `.`, so a clean checkout is
 * keyed by its commits' trees and a staged one by the trees its commit would hold. The outermost repository must
 * ignore its verdicts' directory, since a verdict there would be a change in its tree.
 */
func readCheckoutTrees(bounded context.Context, root string, variables map[string]string) ([]string, string, error) {
	top, failure := runVerdictProgram(bounded, root, variables, "git", "rev-parse", "--show-toplevel")
	if failure != nil {
		return nil, "", fmt.Errorf("%s is in no git repository, so no tree names what it holds", root)
	}
	outermost := top
	for {
		above, failure := runVerdictProgram(bounded, outermost, variables, "git", "rev-parse", "--show-superproject-working-tree")
		if failure != nil {
			return nil, "", failure
		}
		if above == "" {
			break
		}
		outermost = above
	}
	if _, failure := runVerdictProgram(bounded, outermost, variables, "git", "check-ignore", "--quiet", verdictDirectoryPath+"/verdict.json"); failure != nil {
		return nil, "", fmt.Errorf("%s doesn't ignore %s, so a verdict kept there would be a change in its tree", outermost, verdictDirectoryPath)
	}
	var lines []string
	var walk func(directory string, relative string) error
	walk = func(directory string, relative string) error {
		top, failure := runVerdictProgram(bounded, directory, variables, "git", "rev-parse", "--show-toplevel")
		if failure != nil || top != directory {
			return fmt.Errorf("%s isn't checked out as a repository of its own", relative)
		}
		status, failure := runVerdictProgram(bounded, directory, variables, "git", "status", "--porcelain=v1", "--untracked-files=all", "--ignore-submodules=dirty")
		if failure != nil {
			return failure
		}
		if problem := checkoutChange(status, relative); problem != nil {
			return problem
		}
		tree, failure := runVerdictProgram(bounded, directory, variables, "git", "write-tree")
		if failure != nil {
			return failure
		}
		lines = append(lines, "tree "+relative+" "+tree)
		listed, failure := runVerdictProgram(bounded, directory, variables, "git", "ls-tree", "-r", "-z", tree)
		if failure != nil {
			return failure
		}
		for entry := range strings.SplitSeq(listed, "\x00") {
			// An entry is `<mode> <type> <object>\t<path>`, and a gitlink's type is commit.
			meta, path, found := strings.Cut(entry, "\t")
			if fields := strings.Fields(meta); !found || len(fields) != 3 || fields[1] != "commit" {
				continue
			}
			entryPath := path
			if relative != "." {
				entryPath = relative + "/" + path
			}
			if failure := walk(filepath.Join(directory, filepath.FromSlash(path)), entryPath); failure != nil {
				return failure
			}
		}
		return nil
	}
	if failure := walk(outermost, "."); failure != nil {
		return nil, "", failure
	}
	return lines, outermost, nil
}

// checkoutChange is why a repository's status, as `git status --porcelain=v1` printed it, holds anything on disk its
// index doesn't, naming the first entry whose second column isn't a space, its path below the outermost root, or nil
// when there is none.
func checkoutChange(status string, relative string) error {
	for line := range strings.SplitSeq(status, "\n") {
		if line == "" {
			continue
		}
		if len(line) < 4 {
			return fmt.Errorf("git status printed %q, which isn't an entry it prints", line)
		}
		if line[1] == ' ' {
			continue
		}
		path := line[3:]
		if relative != "." {
			path = relative + "/" + path
		}
		if strings.HasPrefix(line, "??") {
			return fmt.Errorf("%s is a file git doesn't track or ignore", path)
		}
		return fmt.Errorf("%s has a change git hasn't staged", path)
	}
	return nil
}

// goInputNames are what readGoInputs asks `go env`, in the order it prints them.
var goInputNames = []string{"GOVERSION", "GOOS", "GOARCH", "CGO_ENABLED", "GOEXPERIMENT", "GOFLAGS", "GOAMD64", "GOARM64"}

// readGoInputs is what a Go steward's steps read from outside every tree, as the contract's key spells it for one:
// `runtime go <version>` as `go env GOVERSION` says it; `variable <name> <value>` for each of CGO_ENABLED, GOEXPERIMENT,
// GOFLAGS, and GOAMD64 on amd64 or GOARM64 on arm64, as `go env` says them; and `platform <GOOS> <GOARCH> <release>`,
// the release as `uname -r` says it. No `installed` line, since go's module cache is named by content and pinned by
// go.sum, which is in a tree. go runs in root with the run's variables, so it reads what the steps' go reads.
func readGoInputs(bounded context.Context, root string, variables map[string]string) ([]string, error) {
	said, failure := runVerdictProgram(bounded, root, variables, "go", append([]string{"env"}, goInputNames...)...)
	if failure != nil {
		return nil, failure
	}
	values := strings.Split(said, "\n")
	if len(values) != len(goInputNames) || values[0] == "" {
		return nil, fmt.Errorf("go env printed %d lines for %d names, so the go a step runs can't be named", len(values), len(goInputNames))
	}
	goEnvironment := map[string]string{}
	for index, name := range goInputNames {
		goEnvironment[name] = values[index]
	}
	release, failure := runVerdictProgram(bounded, root, variables, "uname", "-r")
	if failure != nil {
		return nil, failure
	}
	lines := []string{"runtime go " + goEnvironment["GOVERSION"]}
	names := []string{"CGO_ENABLED", "GOEXPERIMENT", "GOFLAGS"}
	switch goEnvironment["GOARCH"] {
	case "amd64":
		names = append(names, "GOAMD64")
	case "arm64":
		names = append(names, "GOARM64")
	}
	for _, name := range names {
		lines = append(lines, "variable "+name+" "+jsonText(goEnvironment[name]))
	}
	return append(lines, "platform "+goEnvironment["GOOS"]+" "+goEnvironment["GOARCH"]+" "+release), nil
}

// gitRepositoryVariables are the variables git reads for which repository, index and objects to use, which git sets
// for a hook it runs. The verdicts' reads leave them out, so each repository and submodule is read as git finds it
// from its own directory, as a repository of its own.
var gitRepositoryVariables = []string{
	"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR", "GIT_OBJECT_DIRECTORY",
	"GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_PREFIX",
}

// runVerdictProgram runs one program in directory with the run's variables, but those naming a git repository, and
// answers what it printed on standard output, its last line feed taken off, or why it failed, with what it
// said on standard error. bounded ends it.
func runVerdictProgram(bounded context.Context, directory string, variables map[string]string, name string, arguments ...string) (string, error) {
	command := exec.CommandContext(bounded, name, arguments...)
	command.Dir = directory
	command.Env = []string{}
	for _, variable := range slices.Sorted(maps.Keys(variables)) {
		if !slices.Contains(gitRepositoryVariables, variable) {
			command.Env = append(command.Env, variable+"="+variables[variable])
		}
	}
	command.WaitDelay = time.Second
	var output, standardError bytes.Buffer
	command.Stdout, command.Stderr = &output, &standardError
	if failure := command.Run(); failure != nil {
		said := strings.TrimSpace(standardError.String())
		if !utf8.ValidString(said) || said == "" {
			said = "it said nothing"
		}
		return "", fmt.Errorf("%s %s failed: %v: %s", name, strings.Join(arguments, " "), failure, said)
	}
	return strings.TrimSuffix(output.String(), "\n"), nil
}
