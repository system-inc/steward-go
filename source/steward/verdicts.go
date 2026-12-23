package steward

import (
	"bytes"
	"context"
	"crypto/sha1"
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
// under the sha256 of its exact inputs, and the next such verify of the same key replays it, however long after: every
// step it would run ends Replayed and every Measure step Skipped. No other run reason, and no other command, reads or
// writes these verdicts. Replaying is safe only because tests are sealed: a step whose verdict a file git ignores
// decides is a bug in that step, and time is never an input. A replay sets its verdict's file's modification time to
// now, and keeping a verdict removes every one no run has replayed in 30 days, which keeps the store small and says
// nothing about trust.

// verdictContractVersion is the contract version a verdict's key names first, so a verdict kept under one version's
// key never answers another's.
const verdictContractVersion = 1

// verdictKeyingVersion is how this steward makes keys, the key's second line after the contract's version
// (libraries/nexus/source/steward/contract/Commands.md, verify, The key). The code that names a key is in no key, so a
// fix to how keys are made would leave every verdict kept before it standing: any change that widens a key or tightens
// what is kept raises it in the same commit, saying why, and every verdict kept before it misses. It is this steward's
// own number, apart from the TypeScript kit's.
const verdictKeyingVersion = 1

// verdictUnusedLifetime is how long a kept verdict no run replays stays on disk: 30 days, 2,592,000,000 milliseconds,
// from its last use, which its file's modification time says, since a replay sets it. It bounds the store's size and
// never refuses a replay, since a verdict's inputs hold no time. Both stores, this one and the step verdicts', prune by
// it.
const verdictUnusedLifetime = 30 * 24 * time.Hour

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
		found, reason := findVerdict(kept.directory, kept.key)
		if found != nil {
			run.replayedFrom = "from " + kept.key[:12]
			// A mark left unmade costs at most a rerun once the prune removes the verdict, so it changes no outcome.
			if failure := markVerdictReplayed(kept.directory, kept.key, run.environment.Now()); failure != nil {
				fmt.Fprintf(run.environment.StandardError, "steward %s: the replayed verdict's use can't be marked: %s\n", run.invocation.word, run.relative(failure.Error()))
			}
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
		"keying " + strconv.Itoa(verdictKeyingVersion),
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

// findVerdict is the verdict directory holds for key when it is there, reads whole and names the same key, or nil and
// why it doesn't answer. When it was kept is a fact a reader shows and never a reason to refuse it.
func findVerdict(directory string, key string) (*verdict, string) {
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
// it, then removes every verdict there no run has replayed in 30 days before now.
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
	if failure := writeFileWhole(directory, kept.Key+".json", text.Bytes()); failure != nil {
		return failure
	}
	return pruneUnusedVerdicts(directory, now)
}

// markVerdictReplayed says the verdict kept in directory under key was replayed at now, by setting its file's
// modification time to now, so a prune, which judges a verdict by its last use, keeps it 30 days more. Both stores file
// a verdict as `<key>.json`, so this marks either's. A verdict already gone, as one a prune in another lane removed, is
// nothing to mark.
func markVerdictReplayed(directory string, key string, now time.Time) error {
	if !verdictKeyPattern.MatchString(key) {
		return fmt.Errorf("%s is no verdict key", key)
	}
	if failure := os.Chtimes(filepath.Join(directory, key+".json"), now, now); failure != nil && !errors.Is(failure, os.ErrNotExist) {
		return unwrapPath(failure)
	}
	return nil
}

// pruneUnusedVerdicts removes every verdict in directory no run has replayed in 30 days before now, judged by its
// file's modification time and never by reading it: a verdict is written whole and renamed into place after its run
// kept it, and each replay sets its file's time since, so the file's time is the verdict's last use. A file whose time
// is after now, as a clock set back leaves one, stays. Anything whose name is no key's, a store's stamp or a folder
// beside the verdicts, is no verdict and stays. A directory that isn't there holds none to remove.
func pruneUnusedVerdicts(directory string, now time.Time) error {
	entries, failure := os.ReadDir(directory)
	if errors.Is(failure, os.ErrNotExist) {
		return nil
	}
	if failure != nil {
		return unwrapPath(failure)
	}
	for _, entry := range entries {
		if !verdictFilePattern.MatchString(entry.Name()) {
			continue
		}
		place := filepath.Join(directory, entry.Name())
		information, failure := os.Lstat(place)
		if errors.Is(failure, os.ErrNotExist) {
			continue
		}
		if failure != nil {
			return unwrapPath(failure)
		}
		if now.Sub(information.ModTime()) <= verdictUnusedLifetime {
			continue
		}
		if failure := os.Remove(place); failure != nil && !errors.Is(failure, os.ErrNotExist) {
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
	goLines, failure := readGoInputs(bounded, root, variables)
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
 * keyed by its index's tree (`git write-tree`) with every gitlink's commit written as zeros (gitlinkFreeTree) as `tree
 * <path> <tree>`, the outermost as `.`, so a clean checkout is keyed by its commits' trees and a staged one by the
 * trees its commit would hold, and a lane and an extract of the same files, whose gitlinks name different commits,
 * key alike. Each gitlink is keyed by its own repository's line instead. The outermost repository must ignore its
 * verdicts' folder (treeIgnores), since a verdict there would be a change in its tree.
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
	if !treeIgnores(bounded, outermost, variables, verdictDirectoryPath) {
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
		listed, failure := runVerdictProgram(bounded, directory, variables, "git", "ls-tree", "-r", "-t", "-z", tree)
		if failure != nil {
			return failure
		}
		entries := listedTreeEntries(listed)
		named, failure := gitlinkFreeTree(bounded, directory, variables, tree, entries)
		if failure != nil {
			return failure
		}
		lines = append(lines, "tree "+relative+" "+named)
		for _, entry := range entries {
			if entry.kind != "commit" {
				continue
			}
			entryPath := entry.path
			if relative != "." {
				entryPath = relative + "/" + entry.path
			}
			if failure := walk(filepath.Join(directory, filepath.FromSlash(entry.path)), entryPath); failure != nil {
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

// listedTreeEntry is one entry of a tree's recursive listing, as `git ls-tree -r -t` prints it: its mode as git
// prints it, its type (blob, tree or commit, a gitlink's), its object's name in hex, and its path from the listed
// tree's root with forward slashes.
type listedTreeEntry struct {
	mode   string
	kind   string
	object string
	path   string
}

// listedTreeEntries reads what `git ls-tree -r -t -z` printed, each entry `<mode> <type> <object>\t<path>` ended by a
// NUL, in the order git lists them: each tree's entries in the order it holds them, a subtree's right after it.
func listedTreeEntries(listed string) []listedTreeEntry {
	var entries []listedTreeEntry
	for record := range strings.SplitSeq(listed, "\x00") {
		meta, path, found := strings.Cut(record, "\t")
		fields := strings.Fields(meta)
		if !found || len(fields) != 3 {
			continue
		}
		entries = append(entries, listedTreeEntry{mode: fields[0], kind: fields[1], object: fields[2], path: path})
	}
	return entries
}

// entryFolder is the folder holding the entry at path in a tree's listing, the empty string for the tree itself, and
// the entry's own name.
func entryFolder(path string) (folder string, name string) {
	slash := strings.LastIndexByte(path, '/')
	if slash < 0 {
		return "", path
	}
	return path[:slash], path[slash+1:]
}

/*
 * gitlinkFreeTree is the name a checkout's key gives tree, whose recursive listing is entries: the tree with every
 * gitlink's commit written as the all-zero object name, its path and mode kept, so the key holds where each submodule
 * is and not which commit of it, since the submodule's own `tree` line keys its content. A tree that holds no gitlink
 * at any depth keeps its name. Every other tree is named again, deepest first, as git names a tree object: the hash of
 * `tree <length>`, a NUL and its body, each entry in the order the tree holds it as its mode in octal without leading
 * zeros, a space, its name, a NUL and its object's name as raw bytes, a gitlink's all zeros and a renamed tree's its
 * new name. The hash is the repository's own object format, as `git rev-parse --show-object-format` says it, SHA-1 or
 * SHA-256. Nothing is written to the object store.
 */
func gitlinkFreeTree(bounded context.Context, directory string, variables map[string]string, tree string, entries []listedTreeEntry) (string, error) {
	// Each folder holding a gitlink at any depth, by its path, the empty string for the tree itself.
	holders := map[string]bool{}
	for _, entry := range entries {
		if entry.kind != "commit" {
			continue
		}
		for folder := entry.path; folder != ""; {
			folder, _ = entryFolder(folder)
			holders[folder] = true
		}
	}
	if len(holders) == 0 {
		return tree, nil
	}
	format, failure := runVerdictProgram(bounded, directory, variables, "git", "rev-parse", "--show-object-format")
	if failure != nil {
		return "", failure
	}
	newHash := sha1.New
	switch format {
	case "sha1":
	case "sha256":
		newHash = sha256.New
	default:
		return "", fmt.Errorf("git names %s's object format %q, which is neither sha1 nor sha256, so its trees can't be named", directory, format)
	}
	zero := make([]byte, newHash().Size())
	held := map[string][]listedTreeEntry{}
	for _, entry := range entries {
		folder, _ := entryFolder(entry.path)
		held[folder] = append(held[folder], entry)
	}
	var named func(folder string) ([]byte, error)
	named = func(folder string) ([]byte, error) {
		var body bytes.Buffer
		for _, entry := range held[folder] {
			object := zero
			if entry.kind != "commit" {
				var failure error
				if entry.kind == "tree" && holders[entry.path] {
					object, failure = named(entry.path)
				} else {
					object, failure = hex.DecodeString(entry.object)
				}
				if failure != nil || len(object) != len(zero) {
					return nil, fmt.Errorf("git listed %s in %s as %q, which is no %s object name", entry.path, directory, entry.object, format)
				}
			}
			_, name := entryFolder(entry.path)
			body.WriteString(strings.TrimLeft(entry.mode, "0") + " " + name + "\x00")
			body.Write(object)
		}
		hashed := newHash()
		// Ignored: a hash's Write never fails.
		_, _ = fmt.Fprintf(hashed, "tree %d\x00", body.Len())
		_, _ = hashed.Write(body.Bytes())
		return hashed.Sum(nil), nil
	}
	renamed, failure := named("")
	if failure != nil {
		return "", failure
	}
	return hex.EncodeToString(renamed), nil
}

/*
 * treeIgnores says whether git ignores folder, relative to root with forward slashes, in root's checkout: `git
 * check-ignore --quiet <folder>` exits 0, run with the run's variables. git is asked of the folder and never of a file
 * in it, which git refuses to judge past a symbolic link, as a store linked to another checkout's is. git never
 * descends into an ignored folder, so an ignored folder, or one under an ignored folder such as `.cache/`, ignores all
 * it holds, while a folder only a pattern for its files (`*.json`) or for the link alone (`steps/`, which matches a
 * real folder and never a link) would ignore reads as not ignored, and a store there keeps nothing. Both stores, the
 * step verdicts' and a local verify's, are asked this way, so the two agree. A git that fails says nothing is ignored.
 */
func treeIgnores(bounded context.Context, root string, variables map[string]string, folder string) bool {
	_, failure := runVerdictProgram(bounded, root, variables, "git", "check-ignore", "--quiet", folder)
	return failure == nil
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

// readGoInputs is what a Go steward's steps read from outside every tree, as the contract's key spells it for one
// (goToolchainLines): the runtime, Go's variables as `go env` says them, its workspace and module mode among them,
// cgo's compilers and their flags when cgo is on, and the platform, the release as `uname -r` says it. No `installed`
// line, since go's module cache is named by content and pinned by go.sum, which is in a tree. When go builds with a
// workspace file, `build <path> <digest>` for it and the .sum beside it follow, each relative to root and missing when
// it isn't there, as a step verdict's key holds them (goBuildLines): Go advises ignoring go.work, and a file git
// ignores is in no tree line, so an edit to it would otherwise replay the green kept before it. go runs in root with
// the run's variables, so it reads what the steps' go reads.
func readGoInputs(bounded context.Context, root string, variables map[string]string) ([]string, error) {
	said, failure := runVerdictProgram(bounded, root, variables, "go", append([]string{"env", "-json"}, goEnvironmentNames...)...)
	if failure != nil {
		return nil, failure
	}
	goEnvironment := map[string]string{}
	if failure := json.Unmarshal([]byte(said), &goEnvironment); failure != nil {
		return nil, fmt.Errorf("go env -json printed what isn't JSON, so the go a step runs can't be named: %v", failure)
	}
	release, failure := runVerdictProgram(bounded, root, variables, "uname", "-r")
	if failure != nil {
		return nil, failure
	}
	lines, workspace, failure := goToolchainLines(goEnvironment, rootsOf(root), release, pathProgramDigest(root, variables["PATH"]))
	if failure != nil || workspace == "" {
		return lines, failure
	}
	digests := newTreeDigests(root)
	for _, file := range []string{workspace, workspace + ".sum"} {
		lines = append(lines, "build "+jsonText(file)+" "+digests.digest(file))
	}
	return lines, nil
}

// gitRepositoryVariables are the variables git reads for which repository, work tree, index, objects, history and refs
// to use, some of which git sets for a hook it runs. The verdicts' reads leave them out, so each repository and
// submodule is read as git finds it from its own directory, as a repository of its own. They are the names Nexus's
// git leaves out of an inherited repository (source/version-control/Git.ts, repositoryVariables), so both kits read the
// same repository under the same hook.
var gitRepositoryVariables = []string{
	"GIT_DIR", "GIT_WORK_TREE", "GIT_IMPLICIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR", "GIT_OBJECT_DIRECTORY",
	"GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_GRAFT_FILE", "GIT_NO_REPLACE_OBJECTS", "GIT_REPLACE_REF_BASE",
	"GIT_SHALLOW_FILE", "GIT_PREFIX", "GIT_NAMESPACE",
}

// runVerdictProgram runs one program in directory with the run's variables, but those naming a git repository, and
// answers what it printed on standard output, its last line feed taken off, or why it failed, with what it
// said on standard error. bounded ends it.
func runVerdictProgram(bounded context.Context, directory string, variables map[string]string, name string, arguments ...string) (string, error) {
	return runVerdictProgramWith(bounded, directory, variables, nil, name, arguments...)
}

// runVerdictProgramWith is runVerdictProgram with the variables added set over the run's own, those naming a git
// repository among them. git writes nothing it needn't: a status would else refresh the index of the repository it reads.
func runVerdictProgramWith(bounded context.Context, directory string, variables map[string]string, added map[string]string, name string, arguments ...string) (string, error) {
	command := exec.CommandContext(bounded, name, arguments...)
	command.Dir = directory
	command.Env = []string{}
	for _, variable := range slices.Sorted(maps.Keys(variables)) {
		if !slices.Contains(gitRepositoryVariables, variable) {
			command.Env = append(command.Env, variable+"="+variables[variable])
		}
	}
	command.Env = append(command.Env, "GIT_OPTIONAL_LOCKS=0")
	for _, variable := range slices.Sorted(maps.Keys(added)) {
		command.Env = append(command.Env, variable+"="+added[variable])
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
