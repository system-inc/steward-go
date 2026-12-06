package release

import (
	_ "embed"
	"strings"
)

// The dispatcher's launcher is Node, not Go: a Go launcher would be built per platform, a package of its own for each,
// while the dispatcher is the one package everyone installs, and Node is there by construction, since this is an npm
// install. require.resolve asks the package manager where the platform package is, which understands pnpm's isolated
// store, npm's hoisting and yarn's layouts without modeling any of them.
//
// It holds two rules. A missing binary exits other than 0 naming the platform: it never falls through to a bare
// command name or a binary built for another platform, and never exits 0 having run nothing, since an empty result
// reads as a clean one. And a binary that differs from the SHA256SUMS the dispatcher was released with is never run,
// since whoever installs it extends a trust that what runs is what the release built.
//
// It is CommonJS, since a `bin` script has no package.json of its own to declare a module type. It lives in its own
// file, launcher.cjs, so it is read and tested as the JavaScript it is: launcher_test.cjs runs it under the pinned
// node with node's own test runner, and the Go tests hold only its text and its staging.
//
//go:embed launcher.cjs
var launcherSource string

// Launcher is the dispatcher's launcher for npm's packages, with their names filled in from one definition, so the
// launcher can't look for a package the manifests name otherwise.
func Launcher(npm Npm, binary string) string {
	return strings.NewReplacer(
		"__NAME__", npm.Name,
		"__PACKAGE_SCOPE__", npm.Scope,
		"__PLATFORM_PACKAGE_PREFIX__", npm.Scope+"/"+npm.Name+"-",
		"__OVERRIDE_VARIABLE__", npm.OverrideVariable,
		"__SUMS_FILE_NAME__", SumsFileName,
		"__BINARY__", binary,
	).Replace(launcherSource)
}
