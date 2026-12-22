package steward

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/system-inc/steward-go/source/gomodule"
	"github.com/system-inc/steward-go/source/report"
)

// A step verdict's key (libraries/nexus/source/steward/contract/Commands.md, verify, Verdicts kept step by step) is the
// sha256 of lines: what every step's key holds without the step saying so, the contract, the project, the command, the
// project's own flags given, the toolchains at the versions the Machine read, Go's own lines, the steward's build and
// every file under steward/, then the step and what it declares it reads. Each line is written as How a line is
// written says, a field a project, a person or a tool chooses as a JSON string (jsonText) and every other field plain.
// Nexus's source/steward/verdicts/tests/VerdictCases.json holds a few steps' inputs with the exact lines and key each
// yields, and step_verdict_key_test.go holds every Go case to them.

// stewardFolderPath is the root's folder of the steward's settings and checks, which holds a Go steward's own code too
// when its go.mod's tool line names it there: every file of the tree under it is a settings line.
const stewardFolderPath = "steward"

// stewardToolName is the name go gives the tool a Go steward's go.mod `tool` line names, which `go tool steward` runs.
const stewardToolName = "steward"

// missingDigest is the digest written for a file git tracks that the disk lost, a go.sum a module lacks, or a program
// the path finds nowhere.
const missingDigest = "missing"

// StepVerdictKeeper reads what a verify's step verdicts are keyed and kept by outside the steward itself.
// FromProcess hands ReadStepVerdictSources; a test hands a keeper of its own, or none.
type StepVerdictKeeper struct {
	// Read reads, for the project at root with variables as the run's own, the tree's files, where the store is kept,
	// what go says of the toolchain and the steward's build, and how to find a program's digest, or answers why they
	// can't be read, when no step verdict is kept or replayed. bounded ends with the command's deadline. Nil reads
	// none, and nothing is kept or replayed.
	Read func(bounded context.Context, root string, variables map[string]string) (StepVerdictSources, error)
}

// StepVerdictSources are what a step verdict's key and store read from outside the steward: the tree, git's store, go
// and the path.
type StepVerdictSources struct {
	// Files are every file the tree holds: what git tracks, a file deleted on disk among them, and every file it
	// neither tracks nor ignores, in root's repository and through each submodule checked out under it, relative to the
	// root with forward slashes, sorted by code point.
	Files []string
	// ListFiles lists the tree's files again as Files lists them, bounded ending with the command's deadline. A step
	// that ran green is held to it before its verdict is kept, so a file the step added under its globs is seen. Nil
	// lists none, and a step that declares globs keeps nothing.
	ListFiles func(bounded context.Context) ([]string, error)
	// StoreRoot is the directory whose .cache/steward/verdicts/steps keeps the step verdicts when
	// STEWARD_VERDICTS_DIRECTORY is unset: the main checkout of the project's repository (stepVerdictStoreRoot), or
	// the project's own root when the repository's shared directory has no working tree, as a bare repository's
	// hasn't, or outside any repository.
	StoreRoot string
	// StoreIgnored says whether git ignores the folder .cache/steward/verdicts/steps in StoreRoot, as a store there
	// must be (treeIgnores), asked of the folder so a store linked to another checkout's is judged too.
	StoreIgnored bool
	// Tree is what the tree held beside each repository's HEAD commit as the run read it (treeAgainstHead), which
	// every step verdict the run keeps names. Empty is Unknown.
	Tree StepVerdictTree
	// ReadTree reads Tree again as it is now, bounded ending with the command's deadline. A generator judged on a commit
	// is keyed only when it says Committed after the key's files were read, since an edit saved between the run's first
	// look and that read would else be keyed as the commit's. Nil says Unknown.
	ReadTree func(bounded context.Context) StepVerdictTree
	// GoEnvironment is what `go env` says of each of goEnvironmentNames, run from the root with the run's variables.
	GoEnvironment map[string]string
	// Roots are the root as go may spell it, as handed and with its links resolved, by which `go env GOWORK` names a
	// workspace file.
	Roots []string
	// Release is the operating system's release, as `uname -r` says it.
	Release string
	// Packages are each package of the steward's build outside the standard library and the module cache, as
	// `go list -deps -json <package>` names them, run from the root, the package the root's go.mod names on its steward
	// tool line (goStewardPackage). Empty when the go.mod names no steward tool.
	Packages []GoPackage
	// ProgramDigest is the sha256 of the file a program's name finds on the run's path, or the file itself when the
	// name holds a slash, or missing. Nil finds none.
	ProgramDigest func(name string) string
}

// StepVerdictTree is what the tree a run read held beside its commits, which every step verdict it keeps names, so a
// replayed step's end names a run on uncommitted changes as one.
type StepVerdictTree string

// The trees of libraries/nexus/source/steward/contract/Commands.md, verify, Verdicts kept step by step, Where they are
// kept.
const (
	// StepVerdictTreeCommitted is a tree whose every repository under the root held exactly what its HEAD commit holds.
	StepVerdictTreeCommitted StepVerdictTree = "Committed"
	// StepVerdictTreeUncommitted is a tree one of whose repositories held a change not committed, staged or not, a
	// file git neither tracks nor ignores, or a submodule off the commit its parent records.
	StepVerdictTreeUncommitted StepVerdictTree = "Uncommitted"
	// StepVerdictTreeUnknown is a tree git couldn't say of. A verdict kept with no tree reads as this, never as
	// Committed.
	StepVerdictTreeUnknown StepVerdictTree = "Unknown"
)

// stepVerdictTrees are every tree a kept verdict may name.
var stepVerdictTrees = []StepVerdictTree{StepVerdictTreeCommitted, StepVerdictTreeUncommitted, StepVerdictTreeUnknown}

// GoPackage is one package of a Go steward's build, as `go list -deps -json` names it.
type GoPackage struct {
	// Directory is the package's directory relative to the root, with forward slashes, starting `../` for one outside it.
	Directory string
	// Module is the directory holding its module's go.mod, relative to the root, or nil for a vendored package, whose
	// module has no go.mod in the tree.
	Module *string
	// Files are every file go list names for the package, relative to its directory: GoFiles, CgoFiles, CFiles,
	// CXXFiles, MFiles, HFiles, FFiles, SFiles, SwigFiles, SwigCXXFiles, SysoFiles, EmbedFiles, IgnoredGoFiles and
	// IgnoredOtherFiles, so no build constraint hides one.
	Files []string
}

// goEnvironmentNames are what ReadStepVerdictSources asks `go env`: the facts Go's toolchain lines and the steward's
// build read.
var goEnvironmentNames = []string{
	"GOVERSION", "GOOS", "GOARCH", "CGO_ENABLED", "GOEXPERIMENT", "GOFLAGS", "GOAMD64", "GOARM64", "GO111MODULE", "GOWORK",
	"CC", "CXX", "CGO_CFLAGS", "CGO_CPPFLAGS", "CGO_CXXFLAGS", "CGO_LDFLAGS", "GOMODCACHE",
}

// stepKeySources are everything a step's key is made of beyond the step: the project, the flags given, each declared
// toolchain at the version the Machine read, empty for one it didn't, what was read outside the steward, and the tree's
// digests.
type stepKeySources struct {
	project    string
	flags      map[string]string
	toolchains map[string]string
	read       StepVerdictSources
	digests    *treeDigests
}

// commandKeyLine is the line of a step's key naming its command, which a step that runs tests by tier holds none of
// (stepKeyBaseOf).
const commandKeyLine = "command Verify"

// stepKeyBaseOf is base, stepKeyBase's lines, as step's key holds them: a step that declares its tier holds no command
// line, so verify's run of it and test's answer each other, since it runs the same way under both, and every flag and
// variable it reads stays in its key (libraries/nexus/source/steward/contract/Commands.md, verify, The key). A step that
// runs no tests by tier holds base whole.
func stepKeyBaseOf(step Step, base []string) []string {
	if step.Tier == "" {
		return base
	}
	return slices.DeleteFunc(slices.Clone(base), func(line string) bool { return line == commandKeyLine })
}

// stepKeyBase is what every step's key holds that the step needn't say, in the contract's order: the contract's
// version, the keying version (verdictKeyingVersion), the project, the command, the project's own flags given sorted
// by name, each toolchain the declaration names sorted by name at the version the Machine read, Go's own toolchain
// lines (goToolchainLines), the steward's build (goBuildLines), and a settings line for each file of the tree under steward/. It answers why none can be named: a
// toolchain whose version wasn't read, a workspace file outside the root, or a build that can't be keyed.
func stepKeyBase(sources stepKeySources) ([]string, error) {
	lines := []string{
		"contract " + strconv.Itoa(verdictContractVersion),
		"keying " + strconv.Itoa(verdictKeyingVersion),
		"project " + jsonText(sources.project),
		commandKeyLine,
	}
	for _, name := range slices.Sorted(maps.Keys(sources.flags)) {
		lines = append(lines, "flag "+name+" "+jsonText(sources.flags[name]))
	}
	for _, name := range slices.Sorted(maps.Keys(sources.toolchains)) {
		version := sources.toolchains[name]
		if version == "" {
			return nil, fmt.Errorf("%s's version wasn't read", name)
		}
		lines = append(lines, "toolchain "+name+" "+jsonText(version))
	}
	toolchain, workspace, failure := goToolchainLines(sources.read.GoEnvironment, sources.read.Roots, sources.read.Release, sources.read.ProgramDigest)
	if failure != nil {
		return nil, failure
	}
	lines = append(lines, toolchain...)
	build, failure := goBuildLines(sources.read.Packages, workspace, sources.digests)
	if failure != nil {
		return nil, failure
	}
	lines = append(lines, build...)
	for _, file := range sources.read.Files {
		if strings.HasPrefix(file, stewardFolderPath+"/") {
			lines = append(lines, "settings "+jsonText(file)+" "+sources.digests.digest(file))
		}
	}
	return lines, nil
}

// stepKeyLines are a step's own lines after the base's: `step <phase> <name>`, a program line for each program it
// declares in the order declared, a variable line for each variable it declares in the order declared, `unset` for one
// that isn't set, a file line for each file of the tree its globs match in the tree's order, and then the lines it names
// itself. value reads a variable as the run has it.
func stepKeyLines(step Step, sources stepKeySources, value func(name string) (string, bool), own []string) []string {
	lines := []string{"step " + string(step.Phase) + " " + jsonText(step.Name)}
	for _, program := range step.Reads.Programs {
		lines = append(lines, "program "+program+" "+programDigestOf(sources.read.ProgramDigest, program))
	}
	for _, name := range step.Reads.Variables {
		read, set := value(name)
		if !set {
			lines = append(lines, "variable "+name+" unset")
			continue
		}
		lines = append(lines, "variable "+name+" "+jsonText(read))
	}
	return slices.Concat(lines, fileKeyLines(step.Reads.Files, sources), own)
}

// fileKeyLines are a `file` line for each file of the tree one of globs matches, in the tree's order.
func fileKeyLines(globs []string, sources stepKeySources) []string {
	if len(globs) == 0 {
		return nil
	}
	var lines []string
	for _, file := range sources.read.Files {
		if globsMatch(globs, file) {
			lines = append(lines, "file "+jsonText(file)+" "+sources.digests.digest(file))
		}
	}
	return lines
}

// programDigestOf is what find answers for name, or missing when there is nothing to ask.
func programDigestOf(find func(name string) string, name string) string {
	if find == nil {
		return missingDigest
	}
	return find(name)
}

/*
 * goToolchainLines are a Go steward's own lines, as Verdicts a local run keeps names them: `runtime go <version>` as
 * `go env GOVERSION` says it; `variable <name> <value>` for each of CGO_ENABLED, GOEXPERIMENT, GOFLAGS, GOAMD64 on
 * amd64 or GOARM64 on arm64, GO111MODULE and GOWORK, in that order, as go env says them, GOWORK's workspace file named
 * by its path relative to the root; with cgo on, the variable lines of CC, CXX, CGO_CFLAGS, CGO_CPPFLAGS, CGO_CXXFLAGS
 * and CGO_LDFLAGS, then a program line for CC and then CXX, its name the first word of the value; and
 * `platform <GOOS> <GOARCH> <release>`. It answers the workspace file too, relative to the root, empty when go builds
 * with none, and refuses one outside the root, since no line would hold its bytes.
 */
func goToolchainLines(environment map[string]string, roots []string, release string, programDigest func(name string) string) ([]string, string, error) {
	for _, name := range []string{"GOVERSION", "GOOS", "GOARCH"} {
		if environment[name] == "" {
			return nil, "", fmt.Errorf("go env says nothing of %s, so the go a step runs can't be named", name)
		}
	}
	workspace, written, failure := goWorkspace(environment["GOWORK"], roots)
	if failure != nil {
		return nil, "", failure
	}
	lines := []string{"runtime go " + environment["GOVERSION"]}
	names := []string{"CGO_ENABLED", "GOEXPERIMENT", "GOFLAGS"}
	switch environment["GOARCH"] {
	case "amd64":
		names = append(names, "GOAMD64")
	case "arm64":
		names = append(names, "GOARM64")
	}
	for _, name := range append(names, "GO111MODULE") {
		lines = append(lines, "variable "+name+" "+jsonText(environment[name]))
	}
	lines = append(lines, "variable GOWORK "+jsonText(written))
	// cgo's compilers and their flags change what builds, so they key only a build that runs them.
	if environment["CGO_ENABLED"] == "1" {
		for _, name := range []string{"CC", "CXX", "CGO_CFLAGS", "CGO_CPPFLAGS", "CGO_CXXFLAGS", "CGO_LDFLAGS"} {
			lines = append(lines, "variable "+name+" "+jsonText(environment[name]))
		}
		for _, name := range []string{"CC", "CXX"} {
			words := strings.Fields(environment[name])
			if len(words) == 0 {
				return nil, "", fmt.Errorf("go env says %s is empty, so the compiler cgo runs can't be named", name)
			}
			lines = append(lines, "program "+words[0]+" "+programDigestOf(programDigest, words[0]))
		}
	}
	return append(lines, "platform "+environment["GOOS"]+" "+environment["GOARCH"]+" "+release), workspace, nil
}

// goWorkspace reads `go env GOWORK`: the workspace file relative to the first of roots holding it, with forward
// slashes, as both the file go builds with and the value its variable line writes; or, for off and the empty value,
// no file and the value as it is. A workspace file under none of roots is refused.
func goWorkspace(said string, roots []string) (workspace string, written string, failure error) {
	if said == "" || said == "off" || !filepath.IsAbs(said) {
		return "", said, nil
	}
	for _, root := range roots {
		relative, failure := filepath.Rel(root, said)
		if failure == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			return filepath.ToSlash(relative), filepath.ToSlash(relative), nil
		}
	}
	return "", "", errors.New("go env names a workspace file outside the root, whose bytes no line can hold")
}

/*
 * goBuildLines are `build <path> <digest>` for a Go steward's own build, so a change to the steward's code reruns every
 * step: every file go list names for each package, a vendored one among them; the go.mod and go.sum of each package's
 * module that has them in the tree, a go.sum that isn't there written missing; vendor/modules.txt when the root holds
 * it; and, when go builds with a workspace file, that file and the .sum beside it; each path once, in code point order.
 * A package of the standard library or the module cache is keyed by the runtime line and go.sum, and is never among
 * packages. A root whose go.mod names no steward tool (goStewardPackage), or a package or module outside the root, keeps
 * and replays nothing.
 */
func goBuildLines(packages []GoPackage, workspace string, digests *treeDigests) ([]string, error) {
	if _, failure := goStewardPackage(digests.root); failure != nil {
		return nil, failure
	}
	paths := map[string]bool{}
	for _, built := range packages {
		if !isInsideRoot(built.Directory) {
			return nil, fmt.Errorf("the steward builds %s from outside the root, so its build can't be keyed", built.Directory)
		}
		for _, file := range built.Files {
			paths[path.Join(built.Directory, file)] = true
		}
		if built.Module == nil {
			continue
		}
		if !isInsideRoot(*built.Module) {
			return nil, fmt.Errorf("the steward builds %s of a module outside the root, so its build can't be keyed", built.Directory)
		}
		paths[path.Join(*built.Module, "go.mod")] = true
		paths[path.Join(*built.Module, "go.sum")] = true
	}
	if digests.digest("vendor/modules.txt") != missingDigest {
		paths["vendor/modules.txt"] = true
	}
	if workspace != "" {
		paths[workspace] = true
		paths[workspace+".sum"] = true
	}
	lines := make([]string, 0, len(paths))
	// Go orders strings by their bytes, which in UTF-8 is the order of their code points.
	for _, file := range slices.Sorted(maps.Keys(paths)) {
		lines = append(lines, "build "+jsonText(file)+" "+digests.digest(file))
	}
	return lines, nil
}

/*
 * goStewardPackage is the package path the go.mod at root names on the `tool` line whose tool name is steward, alone
 * or in a block, the Go steward's own package wherever it sits in the module (Where it lives), which `go list -deps
 * -json` walks for the key. It refuses a root holding no go.mod, a go.mod that can't be read, that the go command's
 * grammar refuses or that names no steward tool, and one whose tool lines name two different packages the tool
 * steward, which go refuses as ambiguous, so each keeps and replays nothing and says why.
 */
func goStewardPackage(root string) (string, error) {
	content, failure := os.ReadFile(filepath.Join(root, goModName))
	if errors.Is(failure, fs.ErrNotExist) {
		return "", fmt.Errorf("the root holds no %s naming a steward tool, so the steward's build can't be keyed", goModName)
	}
	if failure != nil {
		return "", fmt.Errorf("the root's %s can't be read, so the steward's build can't be keyed: %v", goModName, failure)
	}
	goMod, failure := gomodule.ParseMod(goModName, content)
	if failure != nil {
		return "", fmt.Errorf("the root's %s doesn't read, so the steward's build can't be keyed: %v", goModName, failure)
	}
	tools, failure := goMod.Tools()
	if failure != nil {
		return "", fmt.Errorf("the root's %s doesn't read, so the steward's build can't be keyed: %v", goModName, failure)
	}
	// One package written on two tool lines is one tool, as go keeps a module's tools by package path.
	var stewards []string
	for _, tool := range tools {
		if tool.Name() == stewardToolName && !slices.Contains(stewards, tool.Package) {
			stewards = append(stewards, tool.Package)
		}
	}
	switch len(stewards) {
	case 0:
		return "", fmt.Errorf("the root's %s names no %s tool, so the steward's build can't be keyed", goModName, stewardToolName)
	case 1:
		return stewards[0], nil
	}
	return "", fmt.Errorf("the root's %s names the tool %s by %s, which go refuses as ambiguous, so the steward's build can't be keyed", goModName, stewardToolName, strings.Join(stewards, " and "))
}

// isInsideRoot says whether a path relative to the root, with forward slashes, lies inside it.
func isInsideRoot(relative string) bool {
	cleaned := path.Clean(relative)
	return relative != "" && !path.IsAbs(cleaned) && cleaned != ".." && !strings.HasPrefix(cleaned, "../")
}

// treeDigests are the digests of files under one root, each read once however many lines hold it, with the entry each
// file had as it was read, by which a later look tells a file that still holds those bytes without reading it again.
type treeDigests struct {
	root    string
	digests map[string]string
	// entries are each file's entry, taken just before its bytes were read, so a write between the two is seen later
	// as a moved entry. A file that wasn't there has none.
	entries map[string]fileEntry
}

func newTreeDigests(root string) *treeDigests {
	return &treeDigests{root: root, digests: map[string]string{}, entries: map[string]fileEntry{}}
}

// digest is the sha256 of the file at file, relative to the root with forward slashes, or missing when there is no
// file there to read, as a file git tracks that the disk lost.
func (digests *treeDigests) digest(file string) string {
	if known, found := digests.digests[file]; found {
		return known
	}
	place := filepath.Join(digests.root, filepath.FromSlash(file))
	// The entry is the link's target's, as the read below reads the target.
	if information, failure := os.Stat(place); failure == nil {
		digests.entries[file] = fileEntryOf(information)
	}
	digest := missingDigest
	if content, failure := os.ReadFile(place); failure == nil {
		digest = sha256Text(content)
	}
	digests.digests[file] = digest
	return digest
}

// changeOf is how file, relative to the root with forward slashes, no longer holds what digest read of it, read fresh
// from the disk, or empty when it holds the same: removed when it is gone, added when it is there and wasn't, and
// changed when its mode or its bytes differ or it can't be read. A file whose size and times are as they were holds
// the same bytes, so only one whose size or a time moved is read again, through root, and with root nil, a tree that
// couldn't be opened, such a file counts as changed. A file digest never read is read now, and holds what it holds.
func (digests *treeDigests) changeOf(file string, root *os.Root) string {
	digest := digests.digest(file)
	was, present := digests.entries[file]
	information, failure := os.Stat(filepath.Join(digests.root, filepath.FromSlash(file)))
	switch {
	case failure != nil && !present:
		return ""
	case errors.Is(failure, fs.ErrNotExist):
		return "removed"
	case failure != nil:
		return "changed"
	case !present:
		return "added"
	}
	now := fileEntryOf(information)
	if now.mode != was.mode {
		return "changed"
	}
	if now.sameSizeAndTimes(was) {
		return ""
	}
	sum, failure := hex.DecodeString(digest)
	if root == nil || failure != nil || len(sum) != sha256.Size || !holdsBytes(root, file, now, [sha256.Size]byte(sum)) {
		return "changed"
	}
	return ""
}

// sha256Text is the lowercase hex sha256 of content.
func sha256Text(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

// wholeFolderGlobProblem says why glob isn't a glob over whole folders, or nil when it is: every part but the last a
// folder's name or `**`, and the last `**`, `*` and what a name ends with (`*.go`, `*.{json,jsonc}`), or `.*`, every dot
// file. A step that can't be watched as it runs replays only on such globs, never on a file named alone, since a file it
// reads beside the one named would go unkeyed. A glob holding a pattern path.Match can't read is none either.
func wholeFolderGlobProblem(glob string) error {
	parts := strings.Split(glob, "/")
	last := parts[len(parts)-1]
	for _, part := range parts[:len(parts)-1] {
		if part == "" || part == "." || part == ".." || (part != "**" && strings.ContainsAny(part, "*?[]{}")) {
			return fmt.Errorf("%s names a folder by a part that is no folder's name: %s", jsonText(glob), jsonText(part))
		}
	}
	if last == "**" || last == ".*" || (strings.HasPrefix(last, "*") && !strings.Contains(last[1:], "*") && !strings.Contains(last, "?")) {
		// A part path.Match can't read matches no file (partsMatch), so a step declaring it would key none and replay
		// on the lines every step holds alone. Each choice a brace offers is read on its own, as partsMatch reads it.
		for _, expanded := range expandBraces(glob) {
			for _, part := range strings.Split(expanded, "/") {
				if _, failure := path.Match(part, ""); failure != nil {
					return fmt.Errorf("%s names files by %s, a pattern that can't be read, so it would match no file", jsonText(glob), jsonText(part))
				}
			}
		}
		return nil
	}
	return fmt.Errorf("%s names files by %s, and a step that isn't watched declares globs over whole folders, its last part `**`, `*` and an ending such as `*.go`, or `.*`", jsonText(glob), jsonText(last))
}

// globsMatch says whether any of globs matches file.
func globsMatch(globs []string, file string) bool {
	return slices.ContainsFunc(globs, func(glob string) bool { return globMatches(glob, file) })
}

// globMatches says whether file, relative to the root with forward slashes, matches glob as Node's path.matchesGlob
// matches one over whole folders: braces offer each of their choices, `**` is any number of folders, `*` any run of a
// name, and neither `*` nor `**` matches a name starting with a dot, which only a part starting with a dot names.
func globMatches(glob string, file string) bool {
	parts := strings.Split(file, "/")
	for _, expanded := range expandBraces(glob) {
		if partsMatch(strings.Split(expanded, "/"), parts) {
			return true
		}
	}
	return false
}

// partsMatch says whether a path's parts match a glob's.
func partsMatch(pattern []string, parts []string) bool {
	if len(pattern) == 0 {
		return len(parts) == 0
	}
	if pattern[0] == "**" {
		for index := 0; index <= len(parts); index++ {
			if partsMatch(pattern[1:], parts[index:]) {
				return true
			}
			if index < len(parts) && strings.HasPrefix(parts[index], ".") {
				return false
			}
		}
		return false
	}
	if len(parts) == 0 || (strings.HasPrefix(parts[0], ".") && !strings.HasPrefix(pattern[0], ".")) {
		return false
	}
	matched, failure := path.Match(pattern[0], parts[0])
	return failure == nil && matched && partsMatch(pattern[1:], parts[1:])
}

// expandBraces is every glob a glob's braces offer, the first brace's choices in order, each choice expanded in turn.
// A brace with no comma, or one left open, is a brace of the name.
func expandBraces(glob string) []string {
	open := strings.IndexByte(glob, '{')
	if open < 0 {
		return []string{glob}
	}
	depth, commas := 0, []int{}
	for index := open; index < len(glob); index++ {
		switch glob[index] {
		case '{':
			depth++
		case ',':
			if depth == 1 {
				commas = append(commas, index)
			}
		case '}':
			depth--
			if depth > 0 {
				continue
			}
			if len(commas) == 0 {
				var expanded []string
				for _, rest := range expandBraces(glob[index+1:]) {
					expanded = append(expanded, glob[:index+1]+rest)
				}
				return expanded
			}
			var expanded []string
			start := open + 1
			for _, end := range append(commas, index) {
				expanded = append(expanded, expandBraces(glob[:open]+glob[start:end]+glob[index+1:])...)
				start = end + 1
			}
			return expanded
		}
	}
	return []string{glob}
}

// stepReadsProblem refuses a step's declared reads outside the contract's rules, naming the step: any declaration on a
// step of the Measure phase, since a measurement is taken fresh each time; a glob that isn't over whole folders; a
// variable the project doesn't declare, or one named twice; and a program that isn't a name on the path, or one named
// twice.
func stepReadsProblem(project Project, word string, step Step) error {
	reads := step.Reads
	if reads == nil {
		return nil
	}
	if step.Phase == report.PhaseMeasure {
		return fmt.Errorf("the project's %s step %q declares what it reads, and a step of the Measure phase declares nothing, since a measurement is taken fresh each time", word, step.Name)
	}
	for _, glob := range reads.Files {
		if problem := wholeFolderGlobProblem(glob); problem != nil {
			return fmt.Errorf("the project's %s step %q declares the files %v", word, step.Name, problem)
		}
	}
	for index, name := range reads.Variables {
		switch {
		case !slices.Contains(project.Inputs, name):
			return fmt.Errorf("the project's %s step %q declares it reads %s, which isn't one of the project's own variables", word, step.Name, name)
		case slices.Contains(reads.Variables[:index], name):
			return fmt.Errorf("the project's %s step %q declares it reads %s twice", word, step.Name, name)
		}
	}
	for index, name := range reads.Programs {
		switch {
		case name == "" || strings.ContainsRune(name, '/') || strings.IndexFunc(name, func(character rune) bool { return unicode.IsSpace(character) || unicode.IsControl(character) }) >= 0:
			return fmt.Errorf("the project's %s step %q declares the program %s, and a program is a name the path finds, with no slash or space", word, step.Name, jsonText(name))
		case slices.Contains(reads.Programs[:index], name):
			return fmt.Errorf("the project's %s step %q declares the program %s twice", word, step.Name, name)
		}
	}
	return nil
}

// ReadStepVerdictSources reads what a step verdict's key and store need from outside the steward, as FromProcess's
// keeper does: the tree's files (listTreeFiles), and a way to list them again after a step, where the store is kept
// and whether git ignores it there, what the tree holds beside its commits (treeAgainstHead), what go env says, the
// release as `uname -r` says it, and the steward's build as `go list -deps -json <package>` names it from the root for
// the package the root's go.mod names on its steward tool line (goStewardPackage). Every program it runs is handed
// variables, and nothing else of the process's, so go reads what the steps' go reads.
func ReadStepVerdictSources(bounded context.Context, root string, variables map[string]string) (StepVerdictSources, error) {
	files, failure := listTreeFiles(bounded, root, variables)
	if failure != nil {
		return StepVerdictSources{}, fmt.Errorf("the tree's files can't be named: %w", failure)
	}
	storeRoot := stepVerdictStoreRoot(bounded, root, variables)
	said, failure := runVerdictProgram(bounded, root, variables, "go", append([]string{"env", "-json"}, goEnvironmentNames...)...)
	if failure != nil {
		return StepVerdictSources{}, failure
	}
	goEnvironment := map[string]string{}
	if failure := json.Unmarshal([]byte(said), &goEnvironment); failure != nil {
		return StepVerdictSources{}, fmt.Errorf("go env -json printed what isn't JSON: %v", failure)
	}
	release, failure := runVerdictProgram(bounded, root, variables, "uname", "-r")
	if failure != nil {
		return StepVerdictSources{}, failure
	}
	roots := rootsOf(root)
	sources := StepVerdictSources{
		Files: files, StoreRoot: storeRoot, StoreIgnored: treeIgnores(bounded, storeRoot, variables, stepVerdictsDirectoryPath), Tree: treeAgainstHead(bounded, root, variables),
		ReadTree:      func(bounded context.Context) StepVerdictTree { return treeAgainstHead(bounded, root, variables) },
		GoEnvironment: goEnvironment, Roots: roots, Release: release, ProgramDigest: pathProgramDigest(root, variables["PATH"]),
		ListFiles: func(bounded context.Context) ([]string, error) { return listTreeFiles(bounded, root, variables) },
	}
	// A root whose go.mod names no one steward tool has no build to list, and its key says why (goBuildLines).
	stewardPackage, failure := goStewardPackage(root)
	if failure != nil {
		return sources, nil
	}
	sources.Packages, failure = listStewardPackages(bounded, root, variables, roots, goEnvironment["GOMODCACHE"], stewardPackage)
	if failure != nil {
		return StepVerdictSources{}, fmt.Errorf("the steward's build can't be named: %w", failure)
	}
	return sources, nil
}

// listedPackage is what ReadStepVerdictSources reads of each package `go list -json` prints.
type listedPackage struct {
	Dir      string
	Standard bool
	Module   *struct {
		Dir string
	}
	GoFiles, CgoFiles, CFiles, CXXFiles, MFiles, HFiles, FFiles, SFiles, SwigFiles, SwigCXXFiles, SysoFiles []string
	EmbedFiles, IgnoredGoFiles, IgnoredOtherFiles                                                           []string
}

// listStewardPackages are the packages `go list -deps -json <stewardPackage>` names from root outside the standard
// library and the module cache, each directory relative to the first of roots holding it, a vendored package's module
// nil. stewardPackage is an import path, as the go.mod's tool line writes it, which go list takes as it is.
func listStewardPackages(bounded context.Context, root string, variables map[string]string, roots []string, moduleCache string, stewardPackage string) ([]GoPackage, error) {
	said, failure := runVerdictProgram(bounded, root, variables, "go", "list", "-deps", "-json", stewardPackage)
	if failure != nil {
		return nil, failure
	}
	relative := func(directory string) string {
		for _, candidate := range roots {
			if within, failure := filepath.Rel(candidate, directory); failure == nil && isInsideRoot(filepath.ToSlash(within)) {
				return filepath.ToSlash(within)
			}
		}
		within, failure := filepath.Rel(root, directory)
		if failure != nil {
			return filepath.ToSlash(directory)
		}
		return filepath.ToSlash(within)
	}
	caches := []string{}
	if moduleCache != "" {
		caches = rootsOf(moduleCache)
	}
	var packages []GoPackage
	decoder := json.NewDecoder(strings.NewReader(said))
	for {
		var listed listedPackage
		failure := decoder.Decode(&listed)
		if errors.Is(failure, io.EOF) {
			break
		}
		if failure != nil {
			return nil, fmt.Errorf("go list printed what isn't JSON: %v", failure)
		}
		if listed.Standard || slices.ContainsFunc(caches, func(cache string) bool {
			return listed.Dir == cache || strings.HasPrefix(listed.Dir, cache+string(filepath.Separator))
		}) {
			continue
		}
		built := GoPackage{Directory: relative(listed.Dir)}
		if listed.Module != nil && listed.Module.Dir != "" && built.Directory != "vendor" && !strings.HasPrefix(built.Directory, "vendor/") {
			built.Module = new(relative(listed.Module.Dir))
		}
		built.Files = slices.Concat(listed.GoFiles, listed.CgoFiles, listed.CFiles, listed.CXXFiles, listed.MFiles, listed.HFiles,
			listed.FFiles, listed.SFiles, listed.SwigFiles, listed.SwigCXXFiles, listed.SysoFiles, listed.EmbedFiles,
			listed.IgnoredGoFiles, listed.IgnoredOtherFiles)
		packages = append(packages, built)
	}
	return packages, nil
}

/*
 * stepVerdictStoreRoot is the directory whose .cache keeps the step verdicts of the project at root: the main checkout
 * of its repository, the working tree of the directory every linked worktree of it shares (`git rev-parse
 * --git-common-dir`), so every worktree made from it and the checkout itself share one store. A repository's shared
 * directory is its main checkout's own `.git`, and a submodule's is under its superproject's `.git/modules`, whose
 * config names the submodule's checkout in core.worktree, so a linked worktree of a submodule, as a lane's nested
 * repository is, shares the submodule's store. The checkout found must be a working tree's top whose shared directory
 * is the same one, as git says from there, each path compared with its links resolved: a bare repository kept as a
 * folder's `.git`, as one whose every worktree is linked keeps it, names no working tree's top from that folder, and a
 * core.worktree left naming a moved checkout names another repository's. Root itself, whenever none is found or root
 * is in no repository, so nothing is ever written beside a bare repository or in another repository's checkout.
 */
func stepVerdictStoreRoot(bounded context.Context, root string, variables map[string]string) string {
	common, failure := runVerdictProgram(bounded, root, variables, "git", "rev-parse", "--path-format=absolute", "--git-common-dir")
	if failure != nil {
		return root
	}
	candidate := filepath.Dir(common)
	if filepath.Base(common) != ".git" {
		// The file is read alone, so a linked worktree's own config, or the machine's, can't stand in for it.
		configured, failure := runVerdictProgram(bounded, root, variables, "git", "config", "--file", filepath.Join(common, "config"), "--get", "core.worktree")
		if failure != nil || configured == "" {
			return root
		}
		candidate = configured
		if !filepath.IsAbs(candidate) {
			candidate = filepath.Join(common, candidate)
		}
	}
	said, failure := runVerdictProgram(bounded, candidate, variables, "git", "rev-parse", "--path-format=absolute", "--show-toplevel", "--git-common-dir")
	if failure != nil {
		return root
	}
	top, topCommon, found := strings.Cut(said, "\n")
	if !found {
		return root
	}
	// git names the top by its real path, so each path is read the same way before they are compared.
	candidateReal, candidateFailure := filepath.EvalSymlinks(candidate)
	topReal, topFailure := filepath.EvalSymlinks(top)
	commonReal, commonFailure := filepath.EvalSymlinks(common)
	topCommonReal, topCommonFailure := filepath.EvalSymlinks(topCommon)
	if errors.Join(candidateFailure, topFailure, commonFailure, topCommonFailure) != nil || candidateReal != topReal || commonReal != topCommonReal {
		return root
	}
	return candidateReal
}

// repositoriesUnder are the repositories of the tree at root, root's own first as `.`, then each submodule checked out
// under it as its parent's index lists it, depth first, relative to root with forward slashes. A submodule not checked
// out holds no files to read and is none of them.
func repositoriesUnder(bounded context.Context, root string, variables map[string]string) ([]string, error) {
	var repositories []string
	var visit func(relative string) error
	visit = func(relative string) error {
		repositories = append(repositories, relative)
		staged, failure := runVerdictProgram(bounded, filepath.Join(root, filepath.FromSlash(relative)), variables, "git", "ls-files", "-z", "--stage")
		if failure != nil {
			return failure
		}
		for record := range strings.SplitSeq(staged, "\x00") {
			// A record is `<mode> <object> <stage>\t<path>`, and a gitlink's mode is 160000.
			meta, file, found := strings.Cut(record, "\t")
			if !found || !strings.HasPrefix(meta, "160000 ") {
				continue
			}
			submodule := path.Join(relative, file)
			// A submodule not checked out holds no files to read.
			if _, failure := os.Stat(filepath.Join(root, filepath.FromSlash(submodule), ".git")); failure != nil {
				continue
			}
			if failure := visit(submodule); failure != nil {
				return failure
			}
		}
		return nil
	}
	if failure := visit("."); failure != nil {
		return nil, failure
	}
	return repositories, nil
}

// listTreeFiles are every file the tree at root holds that a step may read: what git tracks, a file deleted on disk
// among them, and every file it neither tracks nor ignores, in root's repository and through each submodule checked
// out under it, relative to root with forward slashes and sorted by code point. A file git ignores is no input, since
// a step whose verdict such a file decides is a bug in that step. A root in no repository can't be listed.
func listTreeFiles(bounded context.Context, root string, variables map[string]string) ([]string, error) {
	repositories, failure := repositoriesUnder(bounded, root, variables)
	if failure != nil {
		return nil, failure
	}
	files := map[string]bool{}
	for _, relative := range repositories {
		listed, failure := runVerdictProgram(bounded, filepath.Join(root, filepath.FromSlash(relative)), variables, "git", "ls-files", "-z", "--cached", "--others", "--exclude-standard")
		if failure != nil {
			return nil, failure
		}
		for file := range strings.SplitSeq(listed, "\x00") {
			joined := path.Join(relative, file)
			if file == "" || slices.Contains(repositories, joined) {
				continue
			}
			files[joined] = true
		}
	}
	return slices.Sorted(maps.Keys(files)), nil
}

/*
 * treeAgainstHead is what the tree at root holds beside each repository's HEAD commit, root's repository and every
 * submodule checked out under it (repositoriesUnder): Uncommitted when `git status --porcelain=v1` names an entry in
 * either column of one, a change staged or not, a file neither tracked nor ignored, or a submodule whose checked-out
 * commit isn't the one its parent records; Committed when none does; Unknown when a repository's status can't be read
 * or prints what isn't an entry. A submodule's own changes are its own status's, not its parent's, so its parent's
 * status ignores them (`--ignore-submodules=dirty`) and still names a submodule off its recorded commit.
 */
func treeAgainstHead(bounded context.Context, root string, variables map[string]string) StepVerdictTree {
	repositories, failure := repositoriesUnder(bounded, root, variables)
	if failure != nil {
		return StepVerdictTreeUnknown
	}
	for _, relative := range repositories {
		status, failure := runVerdictProgram(bounded, filepath.Join(root, filepath.FromSlash(relative)), variables, "git", "status", "--porcelain=v1", "--untracked-files=normal", "--ignore-submodules=dirty")
		if failure != nil {
			return StepVerdictTreeUnknown
		}
		for line := range strings.SplitSeq(status, "\n") {
			if line == "" {
				continue
			}
			// An entry is `XY path`: X the index against HEAD, Y the working tree against the index, `??` a file
			// neither tracked nor ignored.
			if len(line) < 4 || line[2] != ' ' {
				return StepVerdictTreeUnknown
			}
			if line[0] != ' ' || line[1] != ' ' {
				return StepVerdictTreeUncommitted
			}
		}
	}
	return StepVerdictTreeCommitted
}

// pathProgramDigest finds a program's digest as a step's tools find the program: a name holding a slash is the file
// itself, read from root when it isn't absolute, and any other name is the first executable file of that name in the
// directories of searchPath, in order, an empty directory read as root. A program found nowhere, or not read, is
// missing.
func pathProgramDigest(root string, searchPath string) func(name string) string {
	return func(name string) string {
		candidates := []string{}
		if strings.ContainsRune(name, '/') {
			candidates = append(candidates, name)
		} else {
			for _, directory := range filepath.SplitList(searchPath) {
				if directory == "" {
					directory = root
				}
				candidates = append(candidates, filepath.Join(directory, name))
			}
		}
		for _, candidate := range candidates {
			if !filepath.IsAbs(candidate) {
				candidate = filepath.Join(root, candidate)
			}
			information, failure := os.Stat(candidate)
			if failure != nil || information.IsDir() || information.Mode()&0o111 == 0 {
				continue
			}
			content, failure := os.ReadFile(candidate)
			if failure != nil {
				return missingDigest
			}
			return sha256Text(content)
		}
		return missingDigest
	}
}
