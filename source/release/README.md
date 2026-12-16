# release

A project's `steward release` from its declaration. The project says how it numbers its versions, what it ships and what that is built from, its targets, and where it publishes; the package gives it the steps.

## Declaring a release

```go
var declaration = release.Declaration{
	Versioning: release.Versioning{Series: "0.2", Numbered: release.NumberedByPullRequest},
	Shipped: []release.Shipped{
		{Name: "tool", Commands: []string{"command/tool"}, Paths: []string{"scripts/build.sh"}},
	},
	Build: release.Build{
		Binary:          "tool",
		Command:         "./command/tool",
		Targets:         []release.Target{{OperatingSystem: "darwin", Architecture: "arm64"}, {OperatingSystem: "linux", Architecture: "amd64"}},
		Toolchain:       "go1.27.4",
		VersionVariable: "main.version",
		CommitVariable:  "main.commit",
		Output:          "dist/binaries",
	},
	Npm:  &release.Npm{Scope: "@example", Name: "tool", OverrideVariable: "TOOL_BINARY", License: "MIT", Repository: "git+https://github.com/example/tool.git", Files: []string{"LICENSE"}, Output: "dist/npm"},
	Page: &release.Page{Repository: "example/tool", NotesFile: "dist/notes.md"},
}

project.Release = declaration.Command()
project.Inputs = append(project.Inputs, declaration.Inputs()...)
```

`Build.Output` and `Npm.Output` sit under a directory git ignores, such as `dist/`, since Version refuses a working tree that holds anything HEAD doesn't, and a release run before leaves its output there. `Npm`, `Page` and `Signing` are each left out by a project that doesn't publish there or doesn't sign. Each step is also an exported function taking the step's `Context`, so a project with a step of its own between them composes its own release command from the same parts.

## What a release does

| Step | Phase | What it holds |
|---|---|---|
| Version | Preflight | `--version` is of the series; numbered by pull request, it is the highest merged on HEAD's first-parent history; it is higher than every other release tagged; its own tag refuses it on any other commit, and on HEAD's commit the run finishes that release rather than refusing it; and the working tree holds nothing HEAD doesn't, ignored files aside, since go builds the working tree while the release stamps and tags HEAD |
| Changed | Preflight | something shipped changed since the last release in HEAD's history, read from git alone; nothing changed refuses the run, so nothing is published. A run finishing a release already tagged on HEAD passes on the change the run that tagged it found. It compares the go.mod, go.sum and vendor tree of every module the build resolves through: the root, each go.work `use`, and each local `replace` target, whose packages it follows like the project's own. A replace that points outside the checkout counts as changed, since nothing shows it the same, and so does a go.mod or go.work the go command's grammar refuses, named by its file and line |
| Binaries | Build | each target built by one recipe: the pinned toolchain with `GOTOOLCHAIN=local` and `GOENV=off`, `-trimpath -buildvcs=false`, `CGO_ENABLED` as declared, the version and commit stamped by `-X` and read back from the binary the machine can run, and go's variables that change its output and that the declaration doesn't set (`GOFLAGS`, `GOEXPERIMENT`, `GOWORK`, `GOFIPS140` and every instruction level) cleared |
| Signing | Build | with `--expect-sums`, the binaries as built held to it before signing, since a signature carries the time it was made; the binaries' sums as built written to `UNSIGNED-SHA256SUMS`, beside the binaries' directory and out of what ships, for a second signing builder to pass to `--expect-sums`; then the Mac binaries signed with the hardened runtime and notarized, with the identity the runner hands in |
| Sums | Build | SHA256SUMS of the binaries as they ship, signed when the release signs, in `shasum -a 256` form, an `Artifact` for each binary and the list; with `--expect-sums <file>` and no signing, equal to another builder's byte for byte |
| Packages | Package | a package per platform with npm's `os` and `cpu`, a dispatcher whose launcher checks the binary's sum before running it, its SHA256SUMS taken from the build's, each staged binary checked against the build's sums, and each packed |
| Npm | Publish | every package published with provenance, the platforms first and the dispatcher last, refused when GitHub tags a higher release, or tags this version on another commit (an annotated tag peeled to its commit). A package npm already serves with this run's bytes is left as it is, so a run that stopped partway finishes when run again; one served with other bytes fails the step |
| Page | Publish | the tag and the GitHub release with SHA256SUMS, made once: run again, it finds the page it made, or makes the page on the tag a stopped run left on this commit |

`--dry-run` does every step but the two that publish. A runner builds on its own boxes with `--dry-run` and keeps signing and publishing with itself, so on a dry run the runner handed no signing identity, Signing is recorded `Skipped` with the reason `no signing key on this box`, its standard error naming the variable that held no identity, Sums holds the binaries as built to `--expect-sums`, and the release ends `Passed` with its Artifacts. Without `--dry-run` a release with no identity is held, `NotNow` (75), since it would publish what it never signed.

A release stopped after publishing part of it is finished by running it again with the same `--version`: the packages npm already serves with the same bytes are skipped, the missing ones published, and the page made. A signed build is signed anew on each run, so its bytes differ every time; a signed release that stopped partway can't be finished this way, and is finished by releasing a new version.

A release that stopped after its tag was made, before its page, is finished the same way, on the same commit: the tag is checked to name that commit, here and on GitHub, npm's packages are checked and only the missing ones published, and the page is made on the tag. `release-plan` still answers `release=false` for a version already tagged, so it is the failed release job that is run again, not the plan.

Run one release at a time, with none cancelled partway: `npm publish` moves npm's `latest`, so two releases overlapping can leave `latest` on the lower version. That is the runner's to hold, with a concurrency group for the release job.

The launcher is `launcher.cjs`, embedded in the package. Its checks are tested by running it under the pinned node with node's own test runner, `node --test source/release/launcher_test.cjs`, which needs no package; the Go tests hold its text and its staging.

## Before release: the plan

Release needs `--version` before it runs, since publishing can't be taken back, so a runner first asks what a release of the checkout would be. That is the project's own command beside the five standard commands:

```go
if len(os.Args) > 1 && os.Args[1] == "release-plan" {
	os.Exit(release.PlanCommand(os.Args[2:], declaration, release.GitIn("."), os.Stdout, os.Stderr))
}
```

It prints `version=<version>` and `release=true` or `release=false`, which a workflow keeps as its outputs, and says on standard error what it compared and why. A release numbered by its runner is handed its number: `release-plan --number <n>`. It exits 1 when it can't answer, so a plan that can't answer never reads as nothing to release.

## What the runner gives

The runner checks out the whole history and its tags, hands credentials for npm's trusted publishing and a `gh` signed in to the repository, and for signing, the keychain holding the identity and the notary profile, named by the variables in `SigningInputs`.

With `STEWARD_ARTIFACTS_DIRECTORY` handed, each file the release makes, the binaries, `SHA256SUMS`, `UNSIGNED-SHA256SUMS` and the npm tarballs, is also written there by its Artifact's name through `steward.Context.KeepArtifact`, with the file's own permission bits so a binary stays executable: written whole beside its name first, under a name starting with a dot, which no Artifact's name does, and linked into place, then its Artifact recorded, and taken away again if the report refuses the Artifact, so every file there has its Artifact with its sha256 and none is there without one. An Artifact of something published names a file kept already, and writes nothing more. A project whose release is its own steps keeps its files the same way with `KeepArtifact`, or `KeepArtifactBytes` with the mode its bytes are kept with.
