package gotest

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/system-inc/steward-go/source/gomodule"
	"github.com/system-inc/steward-go/source/steward"
)

// moduleLookupDisabled is what go says of a module it needs that its module cache lacks while `GOPROXY=off` keeps it
// from fetching one (errProxyOff in cmd/go/internal/modfetch). go says it at an import,
// `consumer.go:3:8: module lookup disabled by GOPROXY=off`, after `go: downloading example.com/absent v1.0.0` names
// the module, or in workspace mode as `consumer.go:3:8: example.com/absent@v1.0.0: module lookup disabled by
// GOPROXY=off`, and at a requirement its module graph needs,
// `go: example.com/absent@v1.0.0: module lookup disabled by GOPROXY=off`.
const moduleLookupDisabled = "module lookup disabled by GOPROXY=off"

// moduleUnprovided opens what go says under `-mod=mod` of an import no module the pins require provides, before it
// says the lookup was disabled: the change's own import, which no box's cache holds, since the pins never named it.
const moduleUnprovided = "cannot find module providing package"

// downloadingPrefix opens the line go says as it starts to fetch a module's zip, `go: downloading <module>
// <version>`, and goProgressPrefixes every line go says as it resolves the modules it needs, which say nothing went
// wrong.
const downloadingPrefix = "go: downloading "

var goProgressPrefixes = []string{downloadingPrefix, "go: finding module for package "}

// moduleMissing is the first of lines, what a go said as it failed, that says go couldn't fetch a module since the
// box's module cache lacks it (moduleLookupDisabled), and empty when none does or when any other line says something
// else went wrong, so a go that failed for anything of the change's is never read as a module it couldn't fetch. A
// line that only says go's progress, a package's `# ` header, and a blank line say nothing went wrong. go's words are
// the only signal, so the words read are exactly those go is seen to say:
//
//   - `module lookup disabled by GOPROXY=off`, for a module go.mod requires that the cache lacks, whether go.sum holds
//     its lines or, under `-mod=mod`, which lets go add them, doesn't, so judgeModuleMissing reads go.sum to tell the
//     two apart;
//   - and never `cannot find module providing package ...: module lookup disabled by GOPROXY=off`, an import no
//     required module provides, nor `no required module provides package` or `missing go.sum entry`, which go says of
//     the same two without `-mod=mod`, nor a compile error: each is the change's own.
func moduleMissing(lines []string) string {
	missing := ""
	for _, line := range lines {
		line = strings.TrimSuffix(line, "\r")
		switch {
		case strings.TrimSpace(line) == "", strings.HasPrefix(line, "# "):
		case slices.ContainsFunc(goProgressPrefixes, func(prefix string) bool { return strings.HasPrefix(line, prefix) }):
		case strings.Contains(line, moduleLookupDisabled) && !strings.Contains(line, moduleUnprovided):
			if missing == "" {
				missing = line
			}
		default:
			return ""
		}
	}
	return missing
}

// moduleMissingFrom is moduleMissing of what a go that failed said, and empty for a go that passed or whose output
// was cut, since a line before the cut may have said something else went wrong.
func moduleMissingFrom(result steward.ToolResult) string {
	if !result.Failed() || result.OutputCut > 0 {
		return ""
	}
	return moduleMissing(outputLines(result))
}

// outputLines are every line a go said, as its result keeps them.
func outputLines(result steward.ToolResult) []string {
	return strings.Split(string(result.Output), "\n")
}

// fetchedModule is a module version go said it tried to fetch, and whether it needed the module's go.mod alone, for
// its module graph, or its zip, to build a package of it.
type fetchedModule struct {
	module    string
	version   string
	goModOnly bool
}

// String is the module version as go.sum keys its line: `<module> <version>`, or `<module> <version>/go.mod` for its
// go.mod alone.
func (fetched fetchedModule) String() string {
	if fetched.goModOnly {
		return fetched.module + " " + fetched.version + "/go.mod"
	}
	return fetched.module + " " + fetched.version
}

// lookupNamingPattern is a `module lookup disabled` line that names its module: `go: <module>@<version>: ...` for a
// requirement its module graph needs, and `<file>:<line>:<column>: <module>@<version>: ...` for an import in
// workspace mode, which names no downloading line before it.
var lookupNamingPattern = regexp.MustCompile(`^(go: |[^\s:]+\.go:\d+:\d+: )([^\s@]+)@(\S+): ` +
	regexp.QuoteMeta(moduleLookupDisabled) + `$`)

// modulesNamed are the module versions lines name as go names one it tries to fetch, in the order named, each once:
// `go: downloading <module> <version>` and `<file>:<line>:<column>: <module>@<version>: module lookup disabled by
// GOPROXY=off` for one whose zip it needs to build an import, and `go: <module>@<version>: module lookup disabled by
// GOPROXY=off` for one whose go.mod its module graph needs. An import's `module lookup disabled` outside workspace mode
// names a place and no module, so its module is the one the downloading line named.
func modulesNamed(lines []string) []fetchedModule {
	named := []fetchedModule{}
	for _, line := range lines {
		line = strings.TrimSuffix(line, "\r")
		var fetched fetchedModule
		if downloading, isDownloading := strings.CutPrefix(line, downloadingPrefix); isDownloading {
			fields := strings.Fields(downloading)
			if len(fields) != 2 {
				continue
			}
			fetched = fetchedModule{module: fields[0], version: fields[1]}
		} else {
			parts := lookupNamingPattern.FindStringSubmatch(line)
			if parts == nil {
				continue
			}
			fetched = fetchedModule{module: parts[2], version: parts[3], goModOnly: parts[1] == "go: "}
		}
		if !slices.Contains(named, fetched) {
			named = append(named, fetched)
		}
	}
	return named
}

// unsummedModules is the red of a go, said by what, that needed modules no line of the go.sum files it reads names:
// the change's, since a change that needs a module adds its go.sum lines, and go fetches nothing offline to add them.
type unsummedModules struct {
	what    string
	modules []fetchedModule
}

func (unsummed *unsummedModules) Error() string {
	said := []string{}
	for _, fetched := range unsummed.modules {
		said = append(said, fetched.String())
	}
	return fmt.Sprintf("%s needs %s, which no go.sum it reads holds a line for, and go can't fetch it to add one: a "+
		"change that needs a module adds its go.sum lines, as `go mod tidy` writes them", unsummed.what,
		strings.Join(said, ", "))
}

// judgeModuleMissing judges a go, said by what, that ran in module, a directory as Modules names one, and failed only
// for a module it couldn't fetch, missing the line it said so in and lines every line it said. Each module lines name
// (modulesNamed) is read in the go.sum files go reads there (moduleSums): the verdict for one they hold no line for is
// the change's red, an *unsummedModules naming each, so it stays red under `-mod=mod` too, and when every one has its
// line the module is in the pins and the box's cache lacks it, so the verdict is steward.NotNow, the box's gap, which
// another box may not have (libraries/nexus/source/steward/contract/Commands.md, describe, The install). A go that
// names no module it can be picked out by, as the runner's go-test command may not, is the box's gap too, as its words
// alone say. A go.sum that can't be read or doesn't read as go reads one answers no verdict and an error saying it.
func judgeModuleMissing(stepContext *steward.Context, what string, module string, missing string,
	lines []string,
) (verdict error, failure error) {
	named := modulesNamed(lines)
	if len(named) > 0 {
		sums, unread := moduleSums(stepContext, module)
		if unread != nil {
			return nil, fmt.Errorf("%s couldn't fetch a module, and the go.sum lines that say whose gap it is can't "+
				"be read: %w", what, unread)
		}
		unsummed := []fetchedModule{}
		for _, fetched := range named {
			held := sums.HoldsZip(fetched.module, fetched.version)
			if fetched.goModOnly {
				held = sums.HoldsGoMod(fetched.module, fetched.version)
			}
			if !held {
				unsummed = append(unsummed, fetched)
			}
		}
		if len(unsummed) > 0 {
			return &unsummedModules{what: what, modules: unsummed}, nil
		}
	}
	return steward.NotNow(fmt.Sprintf("%s needs a module the box's module cache lacks, and go can't fetch it: %s: the "+
		"box's gap", what, strings.TrimSpace(missing))), nil
}

// moduleSums are the go.sum lines go reads running in module, in the tree steward.Context.ChangeTree opens: with a
// go.work at the root, as steward.ReadGoWorkspace reads it, the go.work.sum beside it and the go.sum of every module it
// uses, since go checks a module of the workspace against any of them; with none, module's own go.sum. A file that
// isn't there holds no line.
func moduleSums(stepContext *steward.Context, module string) (gomodule.Sums, error) {
	tree, failure := stepContext.ChangeTree()
	if failure != nil {
		return gomodule.Sums{}, failure
	}
	defer tree.Close() // Ignored: the handle only reads the tree.
	workspace, failure := steward.ReadGoWorkspace(tree.Name())
	if failure != nil {
		return gomodule.Sums{}, failure
	}
	files := []string{path.Join(module, "go.sum")}
	if workspace.HasWorkFile {
		files = []string{"go.work.sum"}
		for _, used := range workspace.Modules {
			if used.Directory != "" {
				files = append(files, path.Join(used.Directory, "go.sum"))
			}
		}
	}
	sums := gomodule.Sums{}
	for _, file := range files {
		content, failure := tree.ReadFile(filepath.FromSlash(file))
		if errors.Is(failure, fs.ErrNotExist) {
			continue
		}
		if failure != nil {
			// The handle's failure names the file relative to the tree, and its cause alone is said beside the name.
			var pathFailure *fs.PathError
			if errors.As(failure, &pathFailure) {
				failure = pathFailure.Err
			}
			return gomodule.Sums{}, fmt.Errorf("%s can't be read: %w", file, failure)
		}
		parsed, failure := gomodule.ParseSum(file, content)
		if failure != nil {
			return gomodule.Sums{}, failure
		}
		sums = sums.Join(parsed)
	}
	return sums, nil
}
