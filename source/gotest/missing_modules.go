package gotest

import (
	"fmt"
	"slices"
	"strings"

	"github.com/system-inc/steward-go/source/steward"
)

// moduleLookupDisabled is what go says of a module it needs that its module cache lacks while `GOPROXY=off` keeps it
// from fetching one (errProxyOff in cmd/go/internal/modfetch): a module the pins name, at the version they name, that
// the box wasn't given. go says it at an import, `consumer.go:3:8: module lookup disabled by GOPROXY=off`, and at a
// requirement its module graph needs, `go: example.com/absent@v1.0.0: module lookup disabled by GOPROXY=off`.
const moduleLookupDisabled = "module lookup disabled by GOPROXY=off"

// moduleUnprovided opens what go says under `-mod=mod` of an import no module the pins require provides, before it
// says the lookup was disabled: the change's own import, which no box's cache holds, since the pins never named it.
const moduleUnprovided = "cannot find module providing package"

// goProgressPrefixes open the lines go says as it resolves the modules it needs, which say nothing went wrong.
var goProgressPrefixes = []string{"go: downloading ", "go: finding module for package "}

// moduleMissing is the first of lines, what a go said as it failed, that says go couldn't fetch a module the pins name
// since the box's module cache lacks it (moduleLookupDisabled), and empty when none does or when any other line says
// something else went wrong, so a go that failed for anything of the change's is never read as the box's gap. A line
// that only says go's progress, a package's `# ` header, and a blank line say nothing went wrong. go's words are the
// only signal, so the words read are exactly those go is seen to say:
//
//   - `module lookup disabled by GOPROXY=off`, for a module go.mod requires that the cache lacks, whether go.sum holds
//     its lines or, under `-mod=mod`, which lets go add them, doesn't;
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
	return moduleMissing(strings.Split(string(result.Output), "\n"))
}

// moduleMissingNotNow is the steward.NotNow of a go, said by what, that failed only for a module the box's module
// cache lacks, missing the line go said it in: the box's gap, which another box may not have, and never the change's
// red (libraries/nexus/source/steward/contract/Commands.md, describe, The install).
func moduleMissingNotNow(what string, missing string) error {
	return steward.NotNow(fmt.Sprintf("%s needs a module the box's module cache lacks, and go can't fetch it: %s: the "+
		"box's gap", what, strings.TrimSpace(missing)))
}
