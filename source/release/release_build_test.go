package release

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/system-inc/steward-go/source/steward"
)

func TestReleaseFailsAWorkingTreeHeadDoesNotHold(t *testing.T) {
	clean := newReleaseWorld(t, changedHead())
	if result := clean.release(t, toolDeclaration(), clean.tools(t), "--version", "0.2.41", "--dry-run"); result.exit != 0 {
		t.Fatalf("a clean tree's release exits %d, want 0: %v", result.exit, result.failures())
	}
	if !slices.Contains(clean.repository.asked, "status --porcelain --untracked-files=all") {
		t.Errorf("the release never asked git whether the working tree is clean: %v", clean.repository.asked)
	}

	// An untracked file go build would compile, and a tracked one changed since HEAD.
	dirty := newReleaseWorld(t, changedHead())
	dirty.repository.changes = []string{"?? command/tool/extra.go", " M internal/core/core.go"}
	tools := dirty.tools(t)
	result := dirty.release(t, toolDeclaration(), tools, "--version", "0.2.41", "--dry-run")
	if steps := result.steps(); result.exit != 1 || len(steps) == 0 || steps[0] != "Version Failed" {
		t.Fatalf("a dirty tree's release exits %d with %v, want 1 with Version Failed", result.exit, steps)
	}
	failures := result.failures()
	if len(failures) != 1 || !strings.Contains(failures[0], "?? command/tool/extra.go") || !strings.Contains(failures[0], " M internal/core/core.go") {
		t.Errorf("failures %v, want one naming each path the tree holds and HEAD doesn't", failures)
	}
	if slices.ContainsFunc(tools.commands(), func(command string) bool { return strings.HasPrefix(command, "go build") }) {
		t.Error("a release of a dirty tree built something")
	}
}

func TestReleaseBuildClearsEveryVariableThatChangesGosOutput(t *testing.T) {
	// Each is set on the machine to a value that would change the bytes go builds, if it reached go build.
	machine := map[string]string{
		"GOFLAGS":      "-mod=vendor",
		"GOAMD64":      "v4",
		"GOARM":        "5",
		"GOARM64":      "v9.0",
		"GO386":        "softfloat",
		"GOEXPERIMENT": "arenas",
		"GOWORK":       "/elsewhere/go.work",
		"GOFIPS140":    "latest",
		"GOMIPS":       "softfloat",
		"GOMIPS64":     "softfloat",
		"GOPPC64":      "power10",
		"GORISCV64":    "rva23u64",
		"GOWASM":       "satconv",
	}
	world := newReleaseWorld(t, changedHead())
	tools := world.tools(t)
	project := steward.Project{Name: "tool", Release: toolDeclaration().Command()}
	result := runCommand(t, project, world.root, tools, machine, "release", "--version", "0.2.41", "--dry-run")
	if result.exit != 0 {
		t.Fatalf("the release exits %d, want 0: %v", result.exit, result.failures())
	}
	builds := 0
	for _, command := range tools.ran {
		if len(command.Arguments) == 0 || command.Arguments[0] != "build" {
			continue
		}
		builds++
		goos, _ := variable(command, "GOOS")
		for _, name := range slices.Sorted(maps.Keys(machine)) {
			value, set := variable(command, name)
			// The darwin target sets its own GOARM64, which the machine's must not replace.
			if name == "GOARM64" && goos == "darwin" {
				if value != "v8.4" {
					t.Errorf("darwin's build ran with GOARM64=%q, want the target's v8.4", value)
				}
				continue
			}
			if set {
				t.Errorf("%s's build ran with the machine's %s=%q, which no target or build set", goos, name, value)
			}
		}
	}
	if builds != 2 {
		t.Errorf("%d builds ran, want one for each of the 2 targets", builds)
	}
}

// signingTools are the world's tools with a Mac's codesign, which rewrites the binary it signs with a time of its
// own, as `codesign --timestamp` does, so no two signings make the same bytes.
func signingTools(t *testing.T, world *releaseWorld) *fakeTools {
	base := world.tools(t)
	var signings atomic.Int64
	return &fakeTools{answer: func(command steward.ToolCommand, input string) fakeAnswer {
		if strings.TrimPrefix(command.Path, "/fake/bin/") != "codesign" {
			return base.answer(command, input)
		}
		path := command.Arguments[len(command.Arguments)-1]
		switch command.Arguments[0] {
		case "--sign":
			file, failure := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
			if failure != nil {
				return fakeAnswer{exit: 1, said: "the fake codesign can't open the binary: " + failure.Error()}
			}
			defer file.Close() // Ignored: the write's own error is checked, and the test reads the file back.
			if _, failure := fmt.Fprintf(file, " signed at %d", signings.Add(1)); failure != nil {
				return fakeAnswer{exit: 1, said: failure.Error()}
			}
			return fakeAnswer{said: path + ": signed Mach-O thin (arm64)"}
		case "--verify":
			return fakeAnswer{said: path + ": valid on disk"}
		case "--display":
			return fakeAnswer{said: "Executable=" + path + "\nAuthority=" + signingIdentity + "\nTimestamp=Dec 4, 2026\n"}
		}
		t.Errorf("the release ran codesign %s, which the Mac doesn't answer", strings.Join(command.Arguments, " "))
		return fakeAnswer{exit: 127}
	}}
}

func TestReleaseHoldsTheUnsignedBuildToAnotherBuildersSumsAndShipsTheSigned(t *testing.T) {
	world := newReleaseWorld(t, changedHead())
	// Another builder's sums: the same commit built and not signed.
	if unsigned := world.release(t, toolDeclaration(), world.tools(t), "--version", "0.2.41", "--dry-run"); unsigned.exit != 0 {
		t.Fatalf("the unsigned build exits %d: %v", unsigned.exit, unsigned.failures())
	}
	output := filepath.Join(world.root, "dist", "binaries")
	unsignedSums, failure := os.ReadFile(filepath.Join(output, SumsFileName))
	if failure != nil {
		t.Fatal(failure)
	}
	expected := filepath.Join(t.TempDir(), "expected")
	if failure := os.WriteFile(expected, unsignedSums, 0o644); failure != nil {
		t.Fatal(failure)
	}

	declaration := toolDeclaration()
	declaration.Signing = &SigningInputs{IdentityVariable: "SIGNING_IDENTITY"}
	project := steward.Project{Name: "tool", Release: declaration.Command(), Inputs: declaration.Inputs()}
	variables := map[string]string{"SIGNING_IDENTITY": signingIdentity}
	tools := signingTools(t, world)
	result := runCommand(t, project, world.root, tools, variables, "release", "--version", "0.2.41", "--dry-run", "--expect-sums", expected)
	if result.exit != 0 {
		t.Fatalf("a signed build whose unsigned sums equal the expected ones exits %d: %v %v", result.exit, result.steps(), result.failures())
	}
	wantSteps := []string{"Version Passed", "Changed Passed", "Binaries Passed", "Signing Passed", "Sums Passed", "Packages Passed", "Npm Skipped", "Page Skipped"}
	if got := result.steps(); !slices.Equal(got, wantSteps) {
		t.Errorf("steps %v, want %v", got, wantSteps)
	}
	// What ships is what was signed: SHA256SUMS sums the binaries as they are now, and differs from the unsigned list
	// in the Mac binary alone.
	shipped, failure := os.ReadFile(filepath.Join(output, SumsFileName))
	if failure != nil {
		t.Fatal(failure)
	}
	signed, failure := Sums(output, []string{"tool-darwin-arm64", "tool-linux-amd64"})
	if failure != nil {
		t.Fatal(failure)
	}
	if string(shipped) != string(signed) {
		t.Errorf("%s holds\n%s\nwant the signed binaries' sums\n%s", SumsFileName, shipped, signed)
	}
	if differing := SumsDiffer(unsignedSums, shipped); len(differing) != 1 || !strings.HasPrefix(differing[0], "tool-darwin-arm64 is expected as") {
		t.Errorf("the shipped sums differ from the unsigned ones by %v, want the Mac binary alone", differing)
	}
	// The unsigned sums are kept beside the binaries' directory, out of what npm and the page ship, as the proof a
	// signing builder hands another.
	kept := filepath.Join(world.root, "dist", "UNSIGNED-SHA256SUMS")
	keptSums, failure := os.ReadFile(kept)
	if failure != nil {
		t.Fatalf("a signing release kept no unsigned sums: %v", failure)
	}
	if string(keptSums) != string(unsignedSums) {
		t.Errorf("UNSIGNED-SHA256SUMS holds\n%s\nwant the unsigned build's sums\n%s", keptSums, unsignedSums)
	}
	if !slices.Contains(result.artifacts(), "Signing UNSIGNED-SHA256SUMS -") {
		t.Errorf("artifacts %v, want the unsigned sums recorded by Signing", result.artifacts())
	}
	handed := filepath.Join(t.TempDir(), "handed")
	if failure := os.WriteFile(handed, keptSums, 0o644); failure != nil {
		t.Fatal(failure)
	}
	second := runCommand(t, project, world.root, signingTools(t, world), variables, "release", "--version", "0.2.41", "--dry-run", "--expect-sums", handed)
	if second.exit != 0 {
		t.Errorf("a second signing builder handed the first's unsigned sums exits %d: %v %v", second.exit, second.steps(), second.failures())
	}

	// Another builder's sums that differ fail the run before anything is signed.
	flipped := []byte(string(unsignedSums))
	flipped[0] ^= 1
	if failure := os.WriteFile(expected, flipped, 0o644); failure != nil {
		t.Fatal(failure)
	}
	tools = signingTools(t, world)
	other := runCommand(t, project, world.root, tools, variables, "release", "--version", "0.2.41", "--dry-run", "--expect-sums", expected)
	if other.exit != 1 || !slices.Contains(other.steps(), "Signing Failed") {
		t.Fatalf("a signed build whose unsigned sums differ exits %d with %v, want 1 with Signing Failed", other.exit, other.steps())
	}
	if failures := other.failures(); len(failures) != 1 || !strings.Contains(failures[0], "tool-darwin-arm64 is expected as") {
		t.Errorf("failures %v, want one naming the binary whose sum differs", failures)
	}
	if slices.ContainsFunc(tools.commands(), func(command string) bool { return strings.HasPrefix(command, "codesign") }) {
		t.Error("a build whose sums differ from another builder's was signed")
	}
}
