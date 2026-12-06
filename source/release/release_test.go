package release

import (
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/system-inc/steward-go/source/steward"
)

// The fixture's two commits: the last release's, and HEAD's, one pull request later.
var (
	releasedCommit = fakeCommitID("released")
	headCommitID   = fakeCommitID("head")
)

// toolTree is a small project's tree: a command that imports a package of its own module, with a test beside it.
func toolTree(core string, coreTest string) fakeTree {
	return fakeTree{files: map[string]string{
		"go.mod":                       "module example.com/tool\n\ngo 1.27\n",
		"command/tool/main.go":         "package main\n\nimport \"example.com/tool/internal/core\"\n\nfunc main() { core.Run() }\n",
		"internal/core/core.go":        core,
		"internal/core/core_test.go":   coreTest,
		"internal/unshipped/helper.go": "package unshipped\n",
	}}
}

// toolRepository is the fixture's repository: v0.2.40 released at releasedCommit, and HEAD with pull request 41 merged
// changing what head's tree holds.
func toolRepository(head fakeTree) *fakeRepository {
	return &fakeRepository{
		commits: map[string]fakeTree{
			releasedCommit: toolTree("package core\n\nfunc Run() {}\n", "package core\n"),
			headCommitID:   head,
		},
		head:     headCommitID,
		history:  []string{headCommitID, releasedCommit},
		subjects: []string{"Merge pull request #41 from example/change", "Merge pull request #40 from example/earlier", "an unmerged commit (#99)"},
		tags:     []fakeTag{{name: "v0.2.40", commit: releasedCommit, annotated: fakeObject("tag", "v0.2.40")}},
	}
}

// toolDeclaration is the fixture's release: two targets, npm, and a page.
func toolDeclaration() Declaration {
	return Declaration{
		Versioning: Versioning{Series: "0.2", Numbered: NumberedByPullRequest},
		Shipped:    []Shipped{{Name: "tool", Commands: []string{"command/tool"}}},
		Build: Build{
			Binary:          "tool",
			Command:         "./command/tool",
			Targets:         []Target{{OperatingSystem: "darwin", Architecture: "arm64", Variables: map[string]string{"GOARM64": "v8.4"}}, {OperatingSystem: "linux", Architecture: "amd64"}},
			Toolchain:       "go1.27.4",
			VersionVariable: "main.version",
			CommitVariable:  "main.commit",
			Output:          "dist/binaries",
		},
		Npm: &Npm{
			Scope:            "@example",
			Name:             "tool",
			Commands:         []string{"t", "tool"},
			Description:      "A tool.",
			License:          "MIT",
			Author:           "Example",
			Repository:       "git+https://github.com/example/tool.git",
			OverrideVariable: "TOOL_BINARY",
			Files:            []string{"LICENSE"},
			Output:           "dist/npm",
		},
		Page: &Page{Repository: "example/tool", NotesFile: "notes.md"},
	}
}

// releaseWorld is a release's outside world: its repository, what GitHub's tags and npm hold, and how the build machine
// answers.
type releaseWorld struct {
	repository *fakeRepository
	root       string
	// remoteTags are the tags GitHub holds, each with the commit it names and, for an annotated tag, its own object.
	remoteTags []fakeTag
	// served are the packages npm serves at the version, each its integrity, which npm publish adds to and refuses a
	// package already in, as npm does. publishFails names a package whose publish fails, createFails makes gh fail to
	// make the page, and tagsThenFails makes it tag the commit on GitHub and then fail to make the page, each as a run
	// stopped partway would.
	served        map[string]string
	publishFails  string
	createFails   bool
	tagsThenFails bool
	// pageSums, when set, is a page already made, with these sums.
	pageSums string
	// viewFails makes npm view fail for a reason other than a missing package, and tagsFail makes gh fail to list the tags.
	viewFails bool
	tagsFail  bool
	// toolchain is what go env GOVERSION says; versionSays what the host's binary prints for --version, empty for the
	// line its stamps make.
	toolchain   string
	versionSays string
}

// newReleaseWorld is the world a release of HEAD finds when everything is as it should be.
func newReleaseWorld(t *testing.T, head fakeTree) *releaseWorld {
	t.Helper()
	root := t.TempDir()
	for file, content := range map[string]string{"LICENSE": "the license\n", "notes.md": "what changed\n"} {
		if failure := os.WriteFile(filepath.Join(root, file), []byte(content), 0o644); failure != nil {
			t.Fatal(failure)
		}
	}
	return &releaseWorld{repository: toolRepository(head), root: root, remoteTags: []fakeTag{{name: "v0.2.40", commit: releasedCommit}}, toolchain: "go1.27.4"}
}

// argumentAfter is the argument after flag in arguments, empty when there is none.
func argumentAfter(arguments []string, flag string) string {
	index := slices.Index(arguments, flag)
	if index < 0 || index+1 >= len(arguments) {
		return ""
	}
	return arguments[index+1]
}

// tools answers every program a release runs as the world would.
func (world *releaseWorld) tools(t *testing.T) *fakeTools {
	return &fakeTools{answer: func(command steward.ToolCommand, input string) fakeAnswer {
		program := strings.TrimPrefix(command.Path, "/fake/bin/")
		arguments := command.Arguments
		said := strings.Join(arguments, " ")
		switch {
		case program == "git":
			answer, _ := world.repository.git(input, arguments...)
			return fakeAnswer{output: answer.Output, exit: answer.ExitCode, said: strings.Join(answer.Lines, "\n")}
		case program == "go" && said == "env GOVERSION":
			return fakeAnswer{output: world.toolchain + "\n"}
		case program == "go" && said == "env GOHOSTOS GOHOSTARCH":
			return fakeAnswer{output: "linux\namd64\n"}
		case program == "go" && arguments[0] == "build":
			goos, _ := variable(command, "GOOS")
			goarch, _ := variable(command, "GOARCH")
			output := filepath.Join(command.Directory, argumentAfter(arguments, "-o"))
			if failure := os.WriteFile(output, []byte("binary "+goos+" "+goarch+" "+argumentAfter(arguments, "-ldflags")), 0o755); failure != nil {
				t.Errorf("the fake go couldn't write its binary: %v", failure)
			}
			return fakeAnswer{}
		case strings.HasSuffix(program, "/tool-linux-amd64") && said == "--version":
			if world.versionSays != "" {
				return fakeAnswer{output: world.versionSays + "\n"}
			}
			return fakeAnswer{output: "tool 0.2.41\n"}
		case program == "npm" && arguments[0] == "pack":
			directory := filepath.Join(command.Directory, arguments[1])
			manifest, failure := os.ReadFile(filepath.Join(directory, "package.json"))
			if failure != nil {
				return fakeAnswer{exit: 1, said: "npm ERR! no package.json"}
			}
			var named struct{ Name, Version string }
			_ = json.Unmarshal(manifest, &named)
			tarball := strings.ReplaceAll(strings.TrimPrefix(named.Name, "@"), "/", "-") + "-" + named.Version + ".tgz"
			if failure := os.WriteFile(filepath.Join(command.Directory, argumentAfter(arguments, "--pack-destination"), tarball), manifest, 0o644); failure != nil {
				t.Errorf("the fake npm couldn't write its tarball: %v", failure)
			}
			return fakeAnswer{output: fmt.Sprintf(`[{"filename": %q}]`, tarball)}
		case program == "npm" && len(arguments) == 3 && arguments[0] == "view" && arguments[2] == "dist.integrity":
			if world.viewFails {
				return fakeAnswer{exit: 1, said: "npm ERR! code ETIMEDOUT"}
			}
			name, isVersion := strings.CutSuffix(arguments[1], "@0.2.41")
			if integrity, served := world.served[name]; isVersion && served {
				return fakeAnswer{output: integrity + "\n"}
			}
			return fakeAnswer{}
		case program == "npm" && arguments[0] == "publish":
			// The fake tarball is the package's manifest, so its name reads from it.
			tarball, failure := os.ReadFile(filepath.Join(command.Directory, arguments[1]))
			if failure != nil {
				return fakeAnswer{exit: 1, said: "npm ERR! no tarball"}
			}
			var named struct{ Name string }
			_ = json.Unmarshal(tarball, &named)
			if _, served := world.served[named.Name]; served {
				return fakeAnswer{exit: 1, said: "npm ERR! code E403 cannot publish over the previously published versions"}
			}
			if named.Name == world.publishFails {
				return fakeAnswer{exit: 1, said: "npm ERR! code ETIMEDOUT"}
			}
			if world.served == nil {
				world.served = map[string]string{}
			}
			world.served[named.Name] = sha512Integrity(tarball)
			return fakeAnswer{}
		case program == "gh" && arguments[0] == "api" && strings.HasPrefix(arguments[1], "repos/example/tool/git/tags/"):
			return githubTagObject(world.remoteTags, strings.TrimPrefix(arguments[1], "repos/example/tool/git/tags/"))
		case program == "gh" && arguments[0] == "api":
			if world.tagsFail {
				return fakeAnswer{exit: 1, said: "HTTP 502"}
			}
			return fakeAnswer{output: githubRefs(world.remoteTags)}
		case program == "gh" && said == "release view v0.2.41 --repo example/tool --json tagName":
			if world.pageSums == "" {
				return fakeAnswer{exit: 1, said: "release not found"}
			}
			return fakeAnswer{output: `{"tagName":"v0.2.41"}`}
		case program == "gh" && arguments[0] == "release" && arguments[1] == "download":
			if failure := os.WriteFile(argumentAfter(arguments, "--output"), []byte(world.pageSums), 0o644); failure != nil {
				t.Errorf("the fake gh couldn't write the sums: %v", failure)
			}
			return fakeAnswer{}
		case program == "gh" && arguments[0] == "release" && arguments[1] == "create":
			tagged := slices.ContainsFunc(world.remoteTags, func(tag fakeTag) bool { return tag.name == arguments[2] })
			switch {
			case slices.Contains(arguments, "--verify-tag") && !tagged:
				return fakeAnswer{exit: 1, said: "tag " + arguments[2] + " doesn't exist in the repo"}
			case !slices.Contains(arguments, "--verify-tag") && tagged:
				// GitHub makes a release on a tag that exists, whatever --target names, so a release never sees that
				// tag's commit unless it asks first.
				t.Errorf("gh release create %s ran with --target while the tag exists, so the tag's commit was never asked", arguments[2])
			case world.tagsThenFails:
				world.remoteTags = append(world.remoteTags, fakeTag{name: arguments[2], commit: argumentAfter(arguments, "--target")})
				return fakeAnswer{exit: 1, said: "HTTP 502"}
			case world.createFails:
				return fakeAnswer{exit: 1, said: "HTTP 502"}
			}
			return fakeAnswer{}
		}
		t.Errorf("the release ran something the world doesn't answer: %s %s", program, said)
		return fakeAnswer{exit: 127}
	}}
}

// githubRefs are tags as RefuseTaken's gh api lists them: each ref, its object's type and its object, which for an
// annotated tag is the tag's own object rather than the commit.
func githubRefs(tags []fakeTag) string {
	var listed strings.Builder
	for _, tag := range tags {
		if tag.annotated != "" {
			listed.WriteString("refs/tags/" + tag.name + " tag " + tag.annotated + "\n")
		} else {
			listed.WriteString("refs/tags/" + tag.name + " commit " + tag.commit + "\n")
		}
	}
	return listed.String()
}

// githubTagObject answers gh api for an annotated tag's object as RefuseTaken reads it: the type and name of what it
// points at, the commit.
func githubTagObject(tags []fakeTag, object string) fakeAnswer {
	for _, tag := range tags {
		if tag.annotated == object {
			return fakeAnswer{output: "commit " + tag.commit + "\n"}
		}
	}
	return fakeAnswer{exit: 1, said: "gh: Not Found (HTTP 404)"}
}

// sha512Integrity is content's integrity as npm's registry spells a tarball's.
func sha512Integrity(content []byte) string {
	digest := sha512.Sum512(content)
	return "sha512-" + base64.StdEncoding.EncodeToString(digest[:])
}

// release runs the declaration's release command in the world with arguments after release.
func (world *releaseWorld) release(t *testing.T, declaration Declaration, tools *fakeTools, arguments ...string) ran {
	t.Helper()
	project := steward.Project{Name: "tool", Release: declaration.Command(), Inputs: declaration.Inputs()}
	return runCommand(t, project, world.root, tools, nil, append([]string{"release"}, arguments...)...)
}

// changedHead is HEAD's tree with the shipped package changed.
func changedHead() fakeTree {
	return toolTree("package core\n\nfunc Run() { println(\"changed\") }\n", "package core\n")
}

// publishing are the commands that publish, in order.
func publishing(tools *fakeTools) []string {
	commands := []string{}
	for _, command := range tools.commands() {
		if strings.HasPrefix(command, "npm publish") || strings.HasPrefix(command, "gh release create") {
			commands = append(commands, command)
		}
	}
	return commands
}

func TestReleasePublishesEveryPackageThenThePage(t *testing.T) {
	world := newReleaseWorld(t, changedHead())
	tools := world.tools(t)
	result := world.release(t, toolDeclaration(), tools, "--version", "0.2.41")
	if result.exit != 0 {
		t.Fatalf("the release exits %d, want 0: %v\n%s", result.exit, result.failures(), result.output)
	}
	wantSteps := []string{"Version Passed", "Changed Passed", "Binaries Passed", "Sums Passed", "Packages Passed", "Npm Passed", "Page Passed"}
	if got := result.steps(); !slices.Equal(got, wantSteps) {
		t.Errorf("steps %v, want %v", got, wantSteps)
	}
	wantPublishing := []string{
		"npm publish ./dist/npm/example-tool-darwin-arm64-0.2.41.tgz --access public --provenance",
		"npm publish ./dist/npm/example-tool-linux-x64-0.2.41.tgz --access public --provenance",
		"npm publish ./dist/npm/example-tool-0.2.41.tgz --access public --provenance",
		"gh release create v0.2.41 ./dist/binaries/SHA256SUMS --repo example/tool --target " + headCommitID + " --title 0.2.41 --latest --notes-file ./notes.md",
	}
	if got := publishing(tools); !slices.Equal(got, wantPublishing) {
		t.Errorf("published\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(wantPublishing, "\n"))
	}
	wantArtifacts := []string{
		"Sums tool-darwin-arm64 -",
		"Sums tool-linux-amd64 -",
		"Sums SHA256SUMS -",
		"Packages example-tool-darwin-arm64-0.2.41.tgz -",
		"Packages example-tool-linux-x64-0.2.41.tgz -",
		"Packages example-tool-0.2.41.tgz -",
		"Npm example-tool-darwin-arm64-0.2.41.tgz https://www.npmjs.com/package/@example/tool-darwin-arm64/v/0.2.41",
		"Npm example-tool-linux-x64-0.2.41.tgz https://www.npmjs.com/package/@example/tool-linux-x64/v/0.2.41",
		"Npm example-tool-0.2.41.tgz https://www.npmjs.com/package/@example/tool/v/0.2.41",
		"Page SHA256SUMS https://github.com/example/tool/releases/tag/v0.2.41",
	}
	if got := result.artifacts(); !slices.Equal(got, wantArtifacts) {
		t.Errorf("artifacts\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(wantArtifacts, "\n"))
	}
}

func TestReleaseBuildsReproduciblyWithThePinnedToolchain(t *testing.T) {
	world := newReleaseWorld(t, changedHead())
	tools := world.tools(t)
	if result := world.release(t, toolDeclaration(), tools, "--version", "0.2.41", "--dry-run"); result.exit != 0 {
		t.Fatalf("the release exits %d, want 0: %v", result.exit, result.failures())
	}
	builds := 0
	for _, command := range tools.ran {
		if !slices.Contains(command.Arguments, "build") {
			continue
		}
		builds++
		said := strings.Join(command.Arguments, " ")
		wantStart := "build -trimpath -buildvcs=false -ldflags -X main.version=0.2.41 -X main.commit=" + headCommitID + " -o dist/binaries/tool-"
		if !strings.HasPrefix(said, wantStart) || !strings.HasSuffix(said, " ./command/tool") {
			t.Errorf("go %s, want it to start %q and build ./command/tool", said, wantStart)
		}
		for name, want := range map[string]string{"CGO_ENABLED": "0", "GOTOOLCHAIN": "local", "GOENV": "off"} {
			if got, _ := variable(command, name); got != want {
				t.Errorf("go build ran with %s=%q, want %q", name, got, want)
			}
		}
		goos, _ := variable(command, "GOOS")
		level, set := variable(command, "GOARM64")
		if goos == "darwin" && level != "v8.4" {
			t.Errorf("darwin's build ran with GOARM64=%q, want the target's v8.4", level)
		}
		if goos == "linux" && set {
			t.Errorf("linux's build ran with GOARM64=%q, which no target set and the machine's must not reach", level)
		}
		if flags, set := variable(command, "GOFLAGS"); set {
			t.Errorf("go build ran with GOFLAGS=%q, which the machine's must not reach", flags)
		}
	}
	if builds != 2 {
		t.Errorf("%d builds ran, want one for each of the 2 targets", builds)
	}
}

func TestReleaseDryRunPublishesNothing(t *testing.T) {
	world := newReleaseWorld(t, changedHead())
	tools := world.tools(t)
	result := world.release(t, toolDeclaration(), tools, "--version", "0.2.41", "--dry-run")
	if result.exit != 0 {
		t.Fatalf("the dry run exits %d, want 0: %v", result.exit, result.failures())
	}
	wantSteps := []string{"Version Passed", "Changed Passed", "Binaries Passed", "Sums Passed", "Packages Passed", "Npm Skipped", "Page Skipped"}
	if got := result.steps(); !slices.Equal(got, wantSteps) {
		t.Errorf("steps %v, want %v", got, wantSteps)
	}
	if got := publishing(tools); len(got) > 0 {
		t.Errorf("a dry run published %v", got)
	}
}

func TestReleaseRefusesWhenNothingShippedChanged(t *testing.T) {
	// Only a test changed, which no build reads.
	world := newReleaseWorld(t, toolTree("package core\n\nfunc Run() {}\n", "package core\n\n// a test changed\n"))
	tools := world.tools(t)
	result := world.release(t, toolDeclaration(), tools, "--version", "0.2.41")
	if result.exit != 2 {
		t.Fatalf("the release exits %d, want 2, refused: %v", result.exit, result.steps())
	}
	if want := "refused by Changed: nothing the release ships changed since v0.2.40, so nothing is released"; result.reason() != want {
		t.Errorf("the reason is %q, want %q", result.reason(), want)
	}
	if slices.ContainsFunc(tools.commands(), func(command string) bool { return strings.HasPrefix(command, "go build") }) {
		t.Error("a release with nothing changed built something")
	}
	if !strings.Contains(result.output, "shipped unchanged") {
		t.Errorf("the release didn't say what it compared:\n%s", result.output)
	}
}

func TestReleaseRefusesAVersionTheCheckoutDoesNotName(t *testing.T) {
	world := newReleaseWorld(t, changedHead())
	result := world.release(t, toolDeclaration(), world.tools(t), "--version", "0.2.42")
	if result.exit != 1 || !slices.Equal(result.steps()[:1], []string{"Version Failed"}) {
		t.Fatalf("a version the checkout doesn't name exits %d with %v, want 1 with Version Failed", result.exit, result.steps())
	}
	if failures := result.failures(); len(failures) != 1 || !strings.Contains(failures[0], "holds 41 as its highest merged") {
		t.Errorf("failures %v, want one naming the highest merged pull request", failures)
	}
}

func TestReleaseRefusesAVersionAlreadyTagged(t *testing.T) {
	world := newReleaseWorld(t, changedHead())
	world.repository.tags = append(world.repository.tags, fakeTag{name: "v0.2.41", commit: fakeCommitID("elsewhere")})
	result := world.release(t, toolDeclaration(), world.tools(t), "--version", "0.2.41")
	if result.exit != 2 {
		t.Fatalf("a version already tagged exits %d, want 2: %v", result.exit, result.steps())
	}
	if want := "refused by Version: the tag v0.2.41 names " + shortCommit(fakeCommitID("elsewhere")) + ", and this release is of " + shortCommit(headCommitID) + ", so 0.2.41 is released once and not again"; result.reason() != want {
		t.Errorf("the reason is %q, want %q", result.reason(), want)
	}
}

func TestReleaseHoldsItsSumsToAnotherBuilders(t *testing.T) {
	world := newReleaseWorld(t, changedHead())
	first := world.release(t, toolDeclaration(), world.tools(t), "--version", "0.2.41", "--dry-run")
	if first.exit != 0 {
		t.Fatalf("the first build exits %d: %v", first.exit, first.failures())
	}
	sums, failure := os.ReadFile(filepath.Join(world.root, "dist", "binaries", SumsFileName))
	if failure != nil {
		t.Fatal(failure)
	}
	expected := filepath.Join(t.TempDir(), "expected")

	if failure := os.WriteFile(expected, sums, 0o644); failure != nil {
		t.Fatal(failure)
	}
	if same := world.release(t, toolDeclaration(), world.tools(t), "--version", "0.2.41", "--dry-run", "--expect-sums", expected); same.exit != 0 {
		t.Errorf("a build whose sums equal the expected ones exits %d: %v", same.exit, same.failures())
	}

	flipped := []byte(string(sums))
	flipped[0] ^= 1
	if failure := os.WriteFile(expected, flipped, 0o644); failure != nil {
		t.Fatal(failure)
	}
	tools := world.tools(t)
	other := world.release(t, toolDeclaration(), tools, "--version", "0.2.41", "--expect-sums", expected)
	wantSteps := []string{"Version Passed", "Changed Passed", "Binaries Passed", "Sums Failed", "Packages Skipped", "Npm Skipped", "Page Skipped"}
	if other.exit != 1 || !slices.Equal(other.steps(), wantSteps) {
		t.Fatalf("a build whose sums differ exits %d with %v, want 1 with %v", other.exit, other.steps(), wantSteps)
	}
	if failures := other.failures(); len(failures) != 1 || !strings.Contains(failures[0], "tool-darwin-arm64 is expected as") {
		t.Errorf("failures %v, want one naming the binary whose sum differs", failures)
	}
	if got := publishing(tools); len(got) > 0 {
		t.Errorf("a build whose sums differ published %v", got)
	}
}

func TestReleaseFailsABinaryThatWasNotStamped(t *testing.T) {
	world := newReleaseWorld(t, changedHead())
	world.versionSays = "tool dev"
	result := world.release(t, toolDeclaration(), world.tools(t), "--version", "0.2.41", "--dry-run")
	if result.exit != 1 || !slices.Contains(result.steps(), "Binaries Failed") {
		t.Fatalf("an unstamped binary exits %d with %v, want 1 with Binaries Failed", result.exit, result.steps())
	}
	if failures := result.failures(); len(failures) != 1 || !strings.Contains(failures[0], `says "tool dev", and its stamps make "tool 0.2.41"`) {
		t.Errorf("failures %v, want one naming what the binary said", failures)
	}
}

func TestReleaseRefusesAnotherToolchain(t *testing.T) {
	world := newReleaseWorld(t, changedHead())
	world.toolchain = "go1.27.5"
	result := world.release(t, toolDeclaration(), world.tools(t), "--version", "0.2.41", "--dry-run")
	if result.exit != 2 {
		t.Fatalf("another toolchain exits %d, want 2: %v", result.exit, result.steps())
	}
	if want := "refused by Binaries: the release builds with go1.27.4, and the go on the path is go1.27.5"; result.reason() != want {
		t.Errorf("the reason is %q, want %q", result.reason(), want)
	}
}

// npmPublishing are the commands that publish to npm, in order.
func npmPublishing(tools *fakeTools) []string {
	return slices.DeleteFunc(publishing(tools), func(command string) bool { return !strings.HasPrefix(command, "npm publish") })
}

func TestReleaseStoppedBeforeThePageFinishesWhenRunAgain(t *testing.T) {
	world := newReleaseWorld(t, changedHead())
	world.createFails = true
	stopped := world.release(t, toolDeclaration(), world.tools(t), "--version", "0.2.41")
	if stopped.exit != 1 || !slices.Contains(stopped.steps(), "Page Failed") || len(world.served) != 3 {
		t.Fatalf("a release whose page fails exits %d with %v and npm serving %v, want 1 with Page Failed and all three on npm", stopped.exit, stopped.steps(), world.served)
	}

	world.createFails = false
	tools := world.tools(t)
	again := world.release(t, toolDeclaration(), tools, "--version", "0.2.41")
	if again.exit != 0 {
		t.Fatalf("the release run again exits %d, want 0: %v %v", again.exit, again.steps(), again.failures())
	}
	if got := npmPublishing(tools); len(got) > 0 {
		t.Errorf("run again, the release published %v, want nothing, since npm serves every package", got)
	}
	wantPage := []string{"gh release create v0.2.41 ./dist/binaries/SHA256SUMS --repo example/tool --target " + headCommitID + " --title 0.2.41 --latest --notes-file ./notes.md"}
	if got := publishing(tools); !slices.Equal(got, wantPage) {
		t.Errorf("run again, the release made\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(wantPage, "\n"))
	}
	for _, name := range []string{"@example/tool-darwin-arm64", "@example/tool-linux-x64", "@example/tool"} {
		if said := name + "@0.2.41 is on npm already with these bytes, so it isn't published again"; !strings.Contains(again.output, said) {
			t.Errorf("run again, the release didn't say %q", said)
		}
	}
	if !slices.Contains(again.artifacts(), "Npm example-tool-0.2.41.tgz https://www.npmjs.com/package/@example/tool/v/0.2.41") {
		t.Errorf("run again, the release's artifacts %v don't say where the dispatcher is", again.artifacts())
	}
}

func TestReleaseStoppedBeforeTheDispatcherPublishesOnlyItWhenRunAgain(t *testing.T) {
	world := newReleaseWorld(t, changedHead())
	world.publishFails = "@example/tool"
	stopped := world.release(t, toolDeclaration(), world.tools(t), "--version", "0.2.41")
	if stopped.exit != 1 || !slices.Contains(stopped.steps(), "Npm Failed") || len(world.served) != 2 {
		t.Fatalf("a release whose dispatcher fails to publish exits %d with %v and npm serving %v, want 1 with Npm Failed and the two platforms on npm", stopped.exit, stopped.steps(), world.served)
	}

	world.publishFails = ""
	tools := world.tools(t)
	again := world.release(t, toolDeclaration(), tools, "--version", "0.2.41")
	if again.exit != 0 {
		t.Fatalf("the release run again exits %d, want 0: %v %v", again.exit, again.steps(), again.failures())
	}
	want := []string{
		"npm publish ./dist/npm/example-tool-0.2.41.tgz --access public --provenance",
		"gh release create v0.2.41 ./dist/binaries/SHA256SUMS --repo example/tool --target " + headCommitID + " --title 0.2.41 --latest --notes-file ./notes.md",
	}
	if got := publishing(tools); !slices.Equal(got, want) {
		t.Errorf("run again, the release published\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestReleaseFailsWhatNpmServesWithOtherBytes(t *testing.T) {
	world := newReleaseWorld(t, changedHead())
	other := sha512Integrity([]byte("another build's tarball"))
	world.served = map[string]string{"@example/tool-linux-x64": other}
	tools := world.tools(t)
	result := world.release(t, toolDeclaration(), tools, "--version", "0.2.41")
	if result.exit != 1 || !slices.Contains(result.steps(), "Npm Failed") || !slices.Contains(result.steps(), "Page Skipped") {
		t.Fatalf("a package npm serves with other bytes exits %d with %v, want 1 with Npm Failed and Page Skipped", result.exit, result.steps())
	}
	tarball, failure := os.ReadFile(filepath.Join(world.root, "dist", "npm", "example-tool-linux-x64-0.2.41.tgz"))
	if failure != nil {
		t.Fatal(failure)
	}
	failures := result.failures()
	if len(failures) != 1 {
		t.Fatalf("failures %v, want one", failures)
	}
	for _, want := range []string{"@example/tool-linux-x64@0.2.41 is on npm already with other bytes", "signed anew on each run", "npm serves " + other, "this run packed " + sha512Integrity(tarball)} {
		if !strings.Contains(failures[0], want) {
			t.Errorf("the failure %q doesn't say %q", failures[0], want)
		}
	}
	// Every package is read before any publishes, so the darwin package npm lacks isn't published either.
	if got := publishing(tools); len(got) > 0 {
		t.Errorf("published %v, want nothing", got)
	}
}

func TestReleaseRefusesAVersionReleasedWhileItBuilt(t *testing.T) {
	world := newReleaseWorld(t, changedHead())
	world.remoteTags = append(world.remoteTags, fakeTag{name: "v0.2.43", commit: fakeCommitID("later")})
	tools := world.tools(t)
	result := world.release(t, toolDeclaration(), tools, "--version", "0.2.41")
	if result.exit != 2 || result.reason() != "refused by Npm: v0.2.43 is released already, and 0.2.41 is no higher" {
		t.Fatalf("a version lower than GitHub's newest exits %d, %q", result.exit, result.reason())
	}
	if got := publishing(tools); len(got) > 0 {
		t.Errorf("published %v, want nothing", got)
	}
}

func TestRefuseTakenComparesVersionsByNumber(t *testing.T) {
	// 0.2.10 and 0.2.9 order one way as numbers and the other as text, so only a comparison of numbers gets both right.
	for _, ordering := range []struct {
		tagged  string
		version string
		refused string
	}{
		{"v0.2.10", "0.2.9", "v0.2.10 is released already, and 0.2.9 is no higher"},
		{"v0.2.9", "0.2.10", ""},
	} {
		tools := &fakeTools{answer: func(command steward.ToolCommand, _ string) fakeAnswer {
			if strings.TrimPrefix(command.Path, "/fake/bin/") != "gh" || command.Arguments[0] != "api" {
				t.Errorf("RefuseTaken ran %s %s, want only gh api", command.Path, strings.Join(command.Arguments, " "))
				return fakeAnswer{exit: 127}
			}
			return fakeAnswer{output: githubRefs([]fakeTag{{name: ordering.tagged, commit: releasedCommit}})}
		}}
		result := inStep(t, t.TempDir(), tools, nil, nil, func(stepContext *steward.Context) error {
			return RefuseTaken(stepContext, "example/tool", Versioning{Series: "0.2", Numbered: NumberedByPullRequest}, ordering.version, headCommitID)
		})
		switch {
		case ordering.refused != "" && (result.exit != 2 || result.reason() != "refused by Work: "+ordering.refused):
			t.Errorf("%s against %s exits %d, %q, want 2, refused: %s", ordering.version, ordering.tagged, result.exit, result.reason(), ordering.refused)
		case ordering.refused == "" && result.exit != 0:
			t.Errorf("%s against %s exits %d, %q, want 0", ordering.version, ordering.tagged, result.exit, result.reason())
		}
	}
}

func TestReleasePageMadeAgainChangesNothing(t *testing.T) {
	world := newReleaseWorld(t, changedHead())
	first := world.release(t, toolDeclaration(), world.tools(t), "--version", "0.2.41", "--dry-run")
	if first.exit != 0 {
		t.Fatalf("the build exits %d: %v", first.exit, first.failures())
	}
	sums, failure := os.ReadFile(filepath.Join(world.root, "dist", "binaries", SumsFileName))
	if failure != nil {
		t.Fatal(failure)
	}
	page := Declaration{Versioning: toolDeclaration().Versioning, Page: &Page{Repository: "example/tool"}}
	built := Built{Version: "0.2.41", Commit: headCommitID, Output: "dist/binaries"}

	world.pageSums = string(sums)
	tools := world.tools(t)
	same := inStep(t, world.root, tools, nil, nil, func(stepContext *steward.Context) error {
		return PublishPage(stepContext, *page.Page, page.Versioning, built.Version, built.Commit, "dist/binaries/"+SumsFileName)
	})
	if same.exit != 0 || len(publishing(tools)) > 0 {
		t.Errorf("a page made with the same sums exits %d and ran %v, want 0 and nothing made", same.exit, publishing(tools))
	}

	world.pageSums = strings.Replace(string(sums), "tool-linux-amd64", "tool-linux-arm64", 1)
	tools = world.tools(t)
	other := inStep(t, world.root, tools, nil, nil, func(stepContext *steward.Context) error {
		return PublishPage(stepContext, *page.Page, page.Versioning, built.Version, built.Commit, "dist/binaries/"+SumsFileName)
	})
	if other.exit != 1 || len(publishing(tools)) > 0 {
		t.Errorf("a page made with other sums exits %d and ran %v, want 1 and nothing made", other.exit, publishing(tools))
	}
	if failures := other.failures(); len(failures) != 1 || !strings.Contains(failures[0], "is made already with other sums") {
		t.Errorf("failures %v, want one saying the page holds other sums", failures)
	}
}

func TestDeclarationRefusesWhatCantRelease(t *testing.T) {
	declaration := toolDeclaration()
	declaration.Page = nil
	declaration.Build.Toolchain = "1.27.4"
	world := newReleaseWorld(t, changedHead())
	tools := world.tools(t)
	result := world.release(t, declaration, tools, "--version", "0.2.41")
	if result.exit != 2 {
		t.Fatalf("a declaration that can't release exits %d, want 2", result.exit)
	}
	for _, want := range []string{"a toolchain is named as go env GOVERSION names it", "no page is declared"} {
		if !strings.Contains(result.reason(), want) {
			t.Errorf("the reason %q doesn't say %q", result.reason(), want)
		}
	}
	if len(tools.commands()) > 0 {
		t.Errorf("a declaration that can't release ran %v", tools.commands())
	}
}

func TestReleasePublishesNothingWhenACheckCantAnswer(t *testing.T) {
	for _, broken := range []string{"npm view", "gh api", "npm integrity"} {
		t.Run(broken, func(t *testing.T) {
			world := newReleaseWorld(t, changedHead())
			world.viewFails = broken == "npm view"
			world.tagsFail = broken == "gh api"
			if broken == "npm integrity" {
				// An integrity that isn't one sha512 can't be compared, so it can't say the package is this run's.
				world.served = map[string]string{"@example/tool": "sha1-" + strings.Repeat("A", 27) + "="}
			}
			tools := world.tools(t)
			result := world.release(t, toolDeclaration(), tools, "--version", "0.2.41")
			if result.exit != 1 || !slices.Contains(result.steps(), "Npm Failed") {
				t.Fatalf("a check that can't answer exits %d with %v, want 1 with Npm Failed", result.exit, result.steps())
			}
			if got := publishing(tools); len(got) > 0 {
				t.Errorf("published %v after a check that couldn't answer", got)
			}
		})
	}
}
