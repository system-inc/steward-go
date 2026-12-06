package release

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// signingRelease runs a release of the world whose declaration signs, with variables as the run's.
func signingRelease(
	test *testing.T, world *releaseWorld, tools *fakeTools, variables map[string]string, arguments ...string,
) ran {
	test.Helper()
	declaration := toolDeclaration()
	declaration.Signing = &SigningInputs{IdentityVariable: "SIGNING_IDENTITY"}
	project := steward.Project{Name: "tool", Release: declaration.Command(), Inputs: declaration.Inputs()}
	return runCommand(test, project, world.root, tools, variables, append([]string{"release"}, arguments...)...)
}

// skipReason is the reason the report's StepEnded gives for the step named, empty when it gives none.
func skipReason(result ran, step string) string {
	for _, read := range result.report.Objects {
		if ended, isEnded := read.Object.(report.StepEnded); isEnded && ended.Name == step && ended.Reason != nil {
			return *ended.Reason
		}
	}
	return ""
}

// TestReleaseDryRunSkipsSigningOnABoxWithNoKey skips the signing of a dry run on a box the runner handed no identity,
// saying why, and ends Passed with its Artifacts, since its build steps judged; nothing is signed or published.
func TestReleaseDryRunSkipsSigningOnABoxWithNoKey(test *testing.T) {
	test.Parallel()
	world := newReleaseWorld(test, changedHead())
	tools := world.tools(test)
	result := signingRelease(test, world, tools, nil, "--version", "0.2.41", "--dry-run")
	if result.exit != 0 {
		test.Fatalf("a dry run on a box with no key exits %d, want 0: %v %v\n%s",
			result.exit, result.steps(), result.failures(), result.errors)
	}
	wantSteps := []string{
		"Version Passed", "Changed Passed", "Binaries Passed", "Signing Skipped", "Sums Passed", "Packages Passed",
		"Npm Skipped", "Page Skipped",
	}
	if got := result.steps(); !slices.Equal(got, wantSteps) {
		test.Errorf("steps %v, want %v", got, wantSteps)
	}
	if reason := skipReason(result, StepSigning); reason != NoSigningKey {
		test.Errorf("Signing skipped with the reason %q, want %q", reason, NoSigningKey)
	}
	if said := "SIGNING_IDENTITY names no identity to sign with"; !strings.Contains(result.errors, said) {
		test.Errorf("Signing skipped saying %q on standard error, want it to say %q", result.errors, said)
	}
	if result.report.Outcome != report.OutcomePassed {
		test.Errorf("the run ended %s, want Passed", result.report.Outcome)
	}
	for _, want := range []string{"Sums tool-darwin-arm64 -", "Sums tool-linux-amd64 -", "Sums SHA256SUMS -"} {
		recorded := func(artifact string) bool { return strings.HasSuffix(artifact, want) }
		if !slices.ContainsFunc(result.artifacts(), recorded) {
			test.Errorf("artifacts %v, want one ending %q", result.artifacts(), want)
		}
	}
	signs := func(command string) bool { return strings.HasPrefix(command, "codesign") }
	if slices.ContainsFunc(tools.commands(), signs) {
		test.Error("a dry run on a box with no key ran codesign")
	}
	if got := publishing(tools); len(got) > 0 {
		test.Errorf("a dry run published %v", got)
	}
}

// TestReleaseDryRunWithNoKeyHoldsItsSumsToAnotherBuilders holds the binaries a skipped signing left as built to
// --expect-sums in Sums, so a box with no key still says whether two builders agree.
func TestReleaseDryRunWithNoKeyHoldsItsSumsToAnotherBuilders(test *testing.T) {
	test.Parallel()
	world := newReleaseWorld(test, changedHead())
	first := world.release(test, toolDeclaration(), world.tools(test), "--version", "0.2.41", "--dry-run")
	if first.exit != 0 {
		test.Fatalf("the first build exits %d: %v", first.exit, first.failures())
	}
	built, failure := os.ReadFile(filepath.Join(world.root, "dist", "binaries", SumsFileName))
	if failure != nil {
		test.Fatal(failure)
	}
	expected := filepath.Join(test.TempDir(), "expected")
	if failure := os.WriteFile(expected, built, 0o644); failure != nil {
		test.Fatal(failure)
	}
	arguments := []string{"--version", "0.2.41", "--dry-run", "--expect-sums", expected}
	agreed := signingRelease(test, world, world.tools(test), nil, arguments...)
	if agreed.exit != 0 {
		test.Errorf("sums that agree exit %d: %v %v", agreed.exit, agreed.steps(), agreed.failures())
	}

	flipped := slices.Clone(built)
	flipped[0] ^= 1
	if failure := os.WriteFile(expected, flipped, 0o644); failure != nil {
		test.Fatal(failure)
	}
	differing := signingRelease(test, world, world.tools(test), nil, arguments...)
	if differing.exit != 1 || !slices.Contains(differing.steps(), "Sums Failed") {
		test.Errorf("sums that differ exit %d with %v, want 1 with Sums Failed", differing.exit, differing.steps())
	}
}

// TestReleaseWithNoKeyIsHeldWhenItWouldPublish holds a release that would publish on a box with no key, NotNow, since
// it would publish what it never signed, and publishes nothing.
func TestReleaseWithNoKeyIsHeldWhenItWouldPublish(test *testing.T) {
	test.Parallel()
	world := newReleaseWorld(test, changedHead())
	tools := world.tools(test)
	result := signingRelease(test, world, tools, map[string]string{"SIGNING_IDENTITY": ""}, "--version", "0.2.41")
	if result.exit != 75 || !strings.Contains(result.errors, NoSigningKey) {
		test.Errorf("a release that would publish on a box with no key exits %d, want 75 saying %q:\n%s",
			result.exit, NoSigningKey, result.errors)
	}
	if got := publishing(tools); len(got) > 0 {
		test.Errorf("a release held for its key published %v", got)
	}
}
