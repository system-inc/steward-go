package entry

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
)

// What a TypeScript project's root holds of its steward, read as nexus's source/steward/launch/StewardEntry.ts reads
// it, so a Go project's root is refused for a TypeScript steward beside its tool line exactly where nexus's check
// refuses it.
const (
	// stewardScriptName is the name of package.json's script that launches the steward, and of the top-level field
	// package.json never holds.
	stewardScriptName = "steward"
	// nodeProgram is the program a TypeScript steward's script launches its entry with.
	nodeProgram = "node"
	// defaultStewardEntry is the file a TypeScript project keeping a steward of its own writes at its root.
	defaultStewardEntry = "Steward.ts"
	// installedPackagesFolder is the folder an installed package lives in, which no entry lies under.
	installedPackagesFolder = "node_modules"
)

// loaderFlags are the flags that would have node load a module before the entry, which a steward script never gives.
var loaderFlags = []string{"--import", "--require"}

// scriptShape is the one launch a steward script is, as its refusals spell it.
var scriptShape = fmt.Sprintf("`%s <entry>`, as \"%s libraries/base/Steward.ts\"", nodeProgram, nodeProgram)

// typeScriptSteward is what a root says of its TypeScript steward: none, the entry its steward script launches, or the
// problem that keeps any steward at the root from launching.
type typeScriptSteward struct {
	// entry is the path, relative to the root with forward slashes, the steward script gives node, empty for none.
	entry   string
	problem *Problem
}

// jsonText is value as JSON spells it, as nexus's refusals quote what package.json holds.
func jsonText(value any) string {
	var written bytes.Buffer
	encoder := json.NewEncoder(&written)
	encoder.SetEscapeHTML(false)
	if failure := encoder.Encode(value); failure != nil {
		return fmt.Sprint(value)
	}
	return strings.TrimSuffix(written.String(), "\n")
}

// isRelativePath is a path naming a file under the root: no leading slash or drive letter, no backslash, and no part
// that is empty, `.` or `..`.
func isRelativePath(path string) bool {
	hasDriveLetter := len(path) >= 2 && path[1] == ':' &&
		('A' <= path[0] && path[0] <= 'Z' || 'a' <= path[0] && path[0] <= 'z')
	if strings.HasPrefix(path, "/") || strings.Contains(path, `\`) || hasDriveLetter {
		return false
	}
	for _, part := range strings.Split(path, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

// entryProblem is why the path a steward script gives node is no entry, empty when it is one: a path relative to the
// root, ending `.ts`, and under no node_modules, where an installed package, not the project, would decide what the
// steward runs.
func entryProblem(entry string) string {
	said := fmt.Sprintf("the %s script's entry %s", stewardScriptName, jsonText(entry))
	switch {
	case !isRelativePath(entry):
		return said + " isn't a path relative to the root, written with forward slashes and no `..`, `.` or empty part"
	case !strings.HasSuffix(entry, ".ts"):
		return said + " doesn't end .ts, and node starts a steward from its TypeScript file"
	case slices.Contains(strings.Split(entry, "/"), installedPackagesFolder):
		return fmt.Sprintf("%s lies under %s, where an installed package, not the project, would decide what the "+
			"steward runs", said, installedPackagesFolder)
	}
	return ""
}

// scriptEntry is the entry package.json's steward script launches, held to exactly `node <entry>`, or why the script
// is no launch of one: a loader given to node, or anything else around it, a shell, a package manager, a wrapper,
// another flag, another file, a variable set or unset, or space around it.
func scriptEntry(script any) (string, string) {
	text, isText := script.(string)
	if !isText || strings.TrimSpace(text) == "" {
		return "", fmt.Sprintf("package.json's %s script holds %s, which is no command, where it is %s",
			stewardScriptName, jsonText(script), scriptShape)
	}
	said := fmt.Sprintf("the %s script %s", stewardScriptName, jsonText(text))
	words := strings.Fields(text)
	for _, flag := range loaderFlags {
		if slices.ContainsFunc(words, func(word string) bool { return word == flag || strings.HasPrefix(word, flag+"=") }) {
			return "", fmt.Sprintf("%s gives node a loader with %s, and a steward starts itself: its entry imports the "+
				"project's preload first, so the script is exactly %s", said, flag, scriptShape)
		}
	}
	entry, launchesNode := strings.CutPrefix(text, nodeProgram+" ")
	if !launchesNode || entry == "" || strings.IndexFunc(entry, unicode.IsSpace) >= 0 || strings.HasPrefix(entry, "-") {
		return "", fmt.Sprintf("%s isn't %s, the one launch of the steward's entry: node runs one file with no shell, "+
			"package manager, wrapper, flag or variable around it", said, scriptShape)
	}
	if problem := entryProblem(entry); problem != "" {
		return "", problem
	}
	return entry, ""
}

// readTypeScriptSteward reads the TypeScript steward at root from its package.json, as nexus's check reads it: no
// package.json is no TypeScript steward, and neither is one with no steward script beside no Steward.ts. A
// package.json that can't be read is a problem of the Present check; a top-level steward field, a steward script that
// is no launch of an entry, and a Steward.ts beside a package.json with no script are problems of the Script check.
// A package.json that is there and can't be read is refused rather than read as none, so a root is never judged as
// holding no TypeScript steward when it may hold one.
func readTypeScriptSteward(root string) typeScriptSteward {
	content, failure := os.ReadFile(filepath.Join(root, "package.json"))
	switch {
	case errors.Is(failure, fs.ErrNotExist):
		return typeScriptSteward{}
	case failure != nil:
		return typeScriptSteward{problem: &Problem{Check: CheckPresent, Message: fmt.Sprintf(
			"the package.json at the root can't be read: %v", failure)}}
	}
	var decoded any
	if failure := json.Unmarshal(content, &decoded); failure != nil {
		return typeScriptSteward{problem: &Problem{Check: CheckPresent, Message: fmt.Sprintf(
			"the package.json at the root can't be read: %v", failure)}}
	}
	// A package.json that is no object holds no field and no script.
	packageJSON, _ := decoded.(map[string]any)
	if _, holdsField := packageJSON[stewardScriptName]; holdsField {
		return typeScriptSteward{problem: &Problem{Check: CheckScript, Message: fmt.Sprintf(
			"package.json holds a top-level %s field, and its %s script is the one door a steward is launched by, "+
				"`\"scripts\": { \"%s\": \"%s <entry>\" }`, so the field goes",
			stewardScriptName, stewardScriptName, stewardScriptName, nodeProgram)}}
	}
	scripts, _ := packageJSON["scripts"].(map[string]any)
	script, holdsScript := scripts[stewardScriptName]
	if !holdsScript {
		if _, statFailure := os.Stat(filepath.Join(root, defaultStewardEntry)); statFailure != nil {
			return typeScriptSteward{}
		}
		return typeScriptSteward{problem: &Problem{Check: CheckScript, Message: fmt.Sprintf(
			"the root holds %s beside a package.json with no %s script, and the script is the one door a runner "+
				"launches a steward by: `\"scripts\": { \"%s\": \"%s %s\" }`",
			defaultStewardEntry, stewardScriptName, stewardScriptName, nodeProgram, defaultStewardEntry)}}
	}
	entry, problem := scriptEntry(script)
	if problem != "" {
		return typeScriptSteward{problem: &Problem{Check: CheckScript, Message: problem}}
	}
	return typeScriptSteward{entry: entry}
}
