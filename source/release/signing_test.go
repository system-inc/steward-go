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

// signingIdentity is a Developer ID as codesign names it, made up for the tests.
const signingIdentity = "Developer ID Application: Example (EXAMPLE123)"

// signingInputs are the variables the tests hand signing in through.
var signingInputs = SigningInputs{IdentityVariable: "SIGNING_IDENTITY", NotaryProfileVariable: "NOTARY_PROFILE", NotaryKeychainVariable: "NOTARY_KEYCHAIN"}

// inSigningStep runs work as a release's one step with every signing variable declared, and only those in variables
// set, since inStep declares only what it sets and a variable read undeclared panics rather than reading as unset.
// flags are handed after the version.
func inSigningStep(
	test *testing.T, root string, tools *fakeTools, variables map[string]string,
	work func(stepContext *steward.Context) error, flags ...string,
) ran {
	test.Helper()
	project := steward.Project{
		Name:    "fixture",
		Inputs:  signingInputs.variables(),
		Release: &steward.Command{Steps: []steward.Step{{Name: "Work", Phase: report.PhaseBuild, Run: work}}},
	}
	arguments := append([]string{"release", "--version", "1.2.3"}, flags...)
	return runCommand(test, project, root, tools, variables, arguments...)
}

// codesignWorld answers codesign, ditto and notarytool as a Mac would, each part of it changeable by a test.
type codesignWorld struct {
	// signExit, verifyExit and displayExit are codesign's exit for each of its three runs.
	signExit, verifyExit, displayExit int
	// display is what codesign --display says, on standard error as codesign writes it.
	display string
	// submitted is notarytool submit's JSON answer, and submitExit its exit; log is notarytool log's answer.
	submitted  string
	submitExit int
	log        string
}

// newCodesignWorld is a Mac where signing and notarizing pass.
func newCodesignWorld() *codesignWorld {
	return &codesignWorld{
		display:   "Executable=/fixture/tool\nIdentifier=tool\nAuthority=" + signingIdentity + "\nTimestamp=Dec 4, 2026\nRuntime Version=15.0.0\n",
		submitted: `{"id":"submission-1","status":"Accepted","message":"Processing complete"}`,
	}
}

// tools answers what signing runs, and fails the test on anything else.
func (world *codesignWorld) tools(t *testing.T) *fakeTools {
	return &fakeTools{answer: func(command steward.ToolCommand, _ string) fakeAnswer {
		program := strings.TrimPrefix(command.Path, "/fake/bin/")
		arguments := command.Arguments
		switch {
		case program == "codesign" && arguments[0] == "--sign":
			if world.signExit != 0 {
				return fakeAnswer{exit: world.signExit, said: signingIdentity + ": no identity found"}
			}
			return fakeAnswer{said: arguments[len(arguments)-1] + ": signed Mach-O thin (arm64)"}
		case program == "codesign" && arguments[0] == "--verify":
			if world.verifyExit != 0 {
				return fakeAnswer{exit: world.verifyExit, said: "invalid signature (code or signature have been modified)"}
			}
			return fakeAnswer{said: "valid on disk\nsatisfies its Designated Requirement"}
		case program == "codesign" && arguments[0] == "--display":
			return fakeAnswer{exit: world.displayExit, said: world.display}
		case program == "ditto":
			// The zip's bytes never matter to the fake notary, so none is written.
			return fakeAnswer{}
		case program == "xcrun" && len(arguments) > 1 && arguments[1] == "submit":
			return fakeAnswer{output: world.submitted, exit: world.submitExit, said: "Conducting pre-submission checks"}
		case program == "xcrun" && len(arguments) > 1 && arguments[1] == "log":
			return fakeAnswer{output: world.log}
		}
		t.Errorf("signing ran something the Mac doesn't answer: %s %s", program, strings.Join(arguments, " "))
		return fakeAnswer{exit: 127}
	}}
}

// signingRoot is a fresh project root, with the notary's temporary directory inside the test's own too, since
// Notarize makes its own with os.MkdirTemp.
func signingRoot(t *testing.T) string {
	t.Helper()
	t.Setenv("TMPDIR", t.TempDir())
	return t.TempDir()
}

// TestReadSigningHoldsWithNoIdentity holds a release on a box the runner handed no identity, NotNow, since it would
// publish what it never signed, and skips the step on a dry run with the contract's reason, its standard error naming
// the variable that held no identity.
func TestReadSigningHoldsWithNoIdentity(test *testing.T) {
	test.Parallel()
	for _, unset := range []struct {
		name      string
		variables map[string]string
	}{
		{"unset", map[string]string{"NOTARY_PROFILE": "notary"}},
		{"empty", map[string]string{"SIGNING_IDENTITY": "", "NOTARY_PROFILE": "notary"}},
	} {
		work := func(stepContext *steward.Context) error {
			_, failure := ReadSigning(stepContext, signingInputs)
			return failure
		}
		result := inSigningStep(test, test.TempDir(), &fakeTools{}, unset.variables, work)
		if result.exit != 75 {
			test.Errorf("an identity %s exits %d, want 75, held", unset.name, result.exit)
		}
		want := "not now, said Work: no signing key on this box: the release signs its Mac binaries, and " +
			"SIGNING_IDENTITY names no identity to sign with, so it is published from a box that holds one"
		if result.reason() != want {
			test.Errorf("an identity %s gives the reason %q, want %q", unset.name, result.reason(), want)
		}
		dryRun := inSigningStep(test, test.TempDir(), &fakeTools{}, unset.variables, work, "--dry-run")
		if got := dryRun.steps(); !slices.Equal(got, []string{"Work Skipped"}) || dryRun.exit != 2 {
			test.Errorf("an identity %s on a dry run gives %v exiting %d, want Work Skipped, its only step, exiting 2",
				unset.name, got, dryRun.exit)
		}
		if reason := skipReason(dryRun, "Work"); reason != NoSigningKey {
			test.Errorf("an identity %s on a dry run skips with the reason %q, want %q",
				unset.name, reason, NoSigningKey)
		}
		if said := "SIGNING_IDENTITY names no identity to sign with"; !strings.Contains(dryRun.errors, said) {
			test.Errorf("an identity %s on a dry run says %q on standard error, want it to say %q",
				unset.name, dryRun.errors, said)
		}
	}
}

func TestReadSigningReadsTheNotaryProfile(t *testing.T) {
	variables := map[string]string{"SIGNING_IDENTITY": signingIdentity, "NOTARY_PROFILE": "notary", "NOTARY_KEYCHAIN": "/keychains/release.keychain-db"}
	var read Signing
	result := inSigningStep(t, t.TempDir(), &fakeTools{}, variables, func(stepContext *steward.Context) error {
		signing, failure := ReadSigning(stepContext, signingInputs)
		read = signing
		return failure
	})
	if result.exit != 0 {
		t.Fatalf("reading signing exits %d, want 0: %v", result.exit, result.failures())
	}
	if want := (Signing{Identity: signingIdentity, NotaryProfile: "notary", NotaryKeychain: "/keychains/release.keychain-db"}); read != want {
		t.Errorf("ReadSigning read %+v, want %+v", read, want)
	}

	// With no profile set it signs without notarizing, rather than refusing.
	delete(variables, "NOTARY_PROFILE")
	delete(variables, "NOTARY_KEYCHAIN")
	result = inSigningStep(t, t.TempDir(), &fakeTools{}, variables, func(stepContext *steward.Context) error {
		signing, failure := ReadSigning(stepContext, signingInputs)
		read = signing
		return failure
	})
	if result.exit != 0 || read != (Signing{Identity: signingIdentity}) {
		t.Errorf("reading signing with no profile exits %d with %+v, want 0 with the identity alone", result.exit, read)
	}
}

func TestSignSignsVerifiesAndReadsTheSignature(t *testing.T) {
	root := signingRoot(t)
	world := newCodesignWorld()
	tools := world.tools(t)
	binary := filepath.Join(root, "tool")
	result := inStep(t, root, tools, nil, nil, func(stepContext *steward.Context) error {
		return Sign(stepContext, Signing{Identity: signingIdentity}, "tool", binary)
	})
	if result.exit != 0 {
		t.Fatalf("signing exits %d, want 0: %v", result.exit, result.failures())
	}
	want := []string{
		"codesign --sign " + signingIdentity + " --force --options runtime --timestamp " + binary,
		"codesign --verify --strict --verbose=2 " + binary,
		"codesign --display --verbose=2 " + binary,
	}
	if got := tools.commands(); !slices.Equal(got, want) {
		t.Errorf("ran\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestSignFailsWhatGatekeeperWouldRefuse(t *testing.T) {
	for _, failing := range []struct {
		name    string
		change  func(world *codesignWorld)
		want    string
		running int
	}{
		{
			"an ad hoc signature",
			func(world *codesignWorld) {
				world.display = "Executable=/fixture/tool\nSignature=adhoc\nTeamIdentifier=not set\n"
			},
			"tool carries only an ad hoc signature, which Gatekeeper doesn't accept, so signing didn't take | ",
			3,
		},
		{
			"codesign failing to sign",
			func(world *codesignWorld) { world.signExit = 1 },
			"codesign couldn't sign tool | " + signingIdentity + ": no identity found",
			1,
		},
		{
			"a signature that doesn't verify",
			func(world *codesignWorld) { world.verifyExit = 3 },
			"the signature on tool doesn't verify | invalid signature (code or signature have been modified)",
			2,
		},
		{
			"a signature that can't be read",
			func(world *codesignWorld) {
				world.displayExit = 1
				world.display = "tool: code object is not signed at all"
			},
			"the signature on tool can't be read | tool: code object is not signed at all",
			3,
		},
	} {
		root := signingRoot(t)
		world := newCodesignWorld()
		failing.change(world)
		tools := world.tools(t)
		result := inStep(t, root, tools, nil, nil, func(stepContext *steward.Context) error {
			return Sign(stepContext, Signing{Identity: signingIdentity}, "tool", filepath.Join(root, "tool"))
		})
		if result.exit != 1 || !slices.Equal(result.steps(), []string{"Work Failed"}) {
			t.Errorf("%s exits %d with %v, want 1 with Work Failed", failing.name, result.exit, result.steps())
		}
		if failures := result.failures(); !slices.Equal(failures, []string{failing.want}) {
			t.Errorf("%s fails with %q, want %q", failing.name, failures, failing.want)
		}
		if got := tools.commands(); len(got) != failing.running {
			t.Errorf("%s ran %v, want codesign %d times, stopping at the run that failed", failing.name, got, failing.running)
		}
	}
}

func TestNotarizePassesAnAcceptedSubmission(t *testing.T) {
	root := signingRoot(t)
	world := newCodesignWorld()
	tools := world.tools(t)
	binary := filepath.Join(root, "tool")
	signing := Signing{Identity: signingIdentity, NotaryProfile: "notary", NotaryKeychain: "/keychains/release.keychain-db"}
	result := inStep(t, root, tools, nil, nil, func(stepContext *steward.Context) error {
		return Notarize(stepContext, signing, "tool", binary)
	})
	if result.exit != 0 {
		t.Fatalf("notarizing exits %d, want 0: %v", result.exit, result.failures())
	}
	commands := tools.commands()
	if len(commands) != 2 {
		t.Fatalf("ran %v, want ditto and notarytool submit", commands)
	}
	// The zip goes in a directory of Notarize's own, which it leaves nothing of.
	archive := strings.Fields(commands[0])[len(strings.Fields(commands[0]))-1]
	if want := "ditto -c -k --keepParent " + binary + " " + archive; commands[0] != want || filepath.Base(archive) != "tool.zip" {
		t.Errorf("ran %q, want %q with an archive named tool.zip", commands[0], want)
	}
	if _, failure := os.Stat(filepath.Dir(archive)); !os.IsNotExist(failure) {
		t.Errorf("the notary's directory %s is still there: %v", filepath.Dir(archive), failure)
	}
	if want := "xcrun notarytool submit " + archive + " --keychain-profile notary --keychain /keychains/release.keychain-db --wait --output-format json"; commands[1] != want {
		t.Errorf("ran %q, want %q", commands[1], want)
	}
	if !strings.Contains(result.output, "notarized tool: Accepted, submission submission-1") {
		t.Errorf("notarizing didn't say what it was told:\n%s", result.output)
	}
}

func TestNotarizeFailsWithTheLogOfARejectedSubmission(t *testing.T) {
	root := signingRoot(t)
	world := newCodesignWorld()
	world.submitted = `{"id":"submission-2","status":"Invalid","message":"Processing complete"}`
	world.log = "{\n  \"status\": \"Invalid\",\n  \"issues\": [\n    {\"message\": \"The binary is not signed with a valid Developer ID certificate.\"}\n  ]\n}\n"
	tools := world.tools(t)
	result := inStep(t, root, tools, nil, nil, func(stepContext *steward.Context) error {
		return Notarize(stepContext, Signing{Identity: signingIdentity, NotaryProfile: "notary"}, "tool", filepath.Join(root, "tool"))
	})
	if result.exit != 1 || !slices.Equal(result.steps(), []string{"Work Failed"}) {
		t.Fatalf("a rejected submission exits %d with %v, want 1 with Work Failed", result.exit, result.steps())
	}
	failures := result.failures()
	if len(failures) != 1 || !strings.HasPrefix(failures[0], "the notary service answered Invalid for tool, submission submission-2 | ") ||
		!strings.Contains(failures[0], "The binary is not signed with a valid Developer ID certificate.") {
		t.Errorf("failures %v, want one naming the verdict with the log's lines", failures)
	}
	if got := tools.commands(); len(got) != 3 || got[2] != "xcrun notarytool log submission-2 --keychain-profile notary" {
		t.Errorf("ran %v, want the log of submission-2 read last", got)
	}
}

func TestNotarizeFailsWithNoVerdict(t *testing.T) {
	for _, silent := range []struct {
		name   string
		change func(world *codesignWorld)
	}{
		{"an answer that isn't JSON", func(world *codesignWorld) { world.submitted = "Error: HTTP status code: 401" }},
		{"an answer with no status", func(world *codesignWorld) { world.submitted = `{"id":"submission-3"}` }},
		{"notarytool failing", func(world *codesignWorld) { world.submitExit = 69 }},
	} {
		root := signingRoot(t)
		world := newCodesignWorld()
		silent.change(world)
		result := inStep(t, root, world.tools(t), nil, nil, func(stepContext *steward.Context) error {
			return Notarize(stepContext, Signing{Identity: signingIdentity, NotaryProfile: "notary"}, "tool", filepath.Join(root, "tool"))
		})
		if failures := result.failures(); result.exit != 1 || len(failures) != 1 || !strings.HasPrefix(failures[0], "the notary service gave no verdict on tool") {
			t.Errorf("%s exits %d with %v, want 1 with no verdict", silent.name, result.exit, failures)
		}
	}
}

// signingBuilt is a build of two Mac binaries and a Linux one.
var signingBuilt = Built{
	Version: "1.2.3",
	Output:  "dist/binaries",
	Binaries: []BuiltBinary{
		{Target: Target{OperatingSystem: "darwin", Architecture: "arm64"}, Name: "tool-darwin-arm64"},
		{Target: Target{OperatingSystem: "linux", Architecture: "amd64"}, Name: "tool-linux-amd64"},
		{Target: Target{OperatingSystem: "darwin", Architecture: "amd64"}, Name: "tool-darwin-amd64"},
	},
}

// programs are the programs a run ran, with codesign's first argument, which says what it was asked.
func programs(tools *fakeTools) []string {
	ran := []string{}
	for _, command := range tools.commands() {
		fields := strings.Fields(command)
		switch fields[0] {
		case "codesign", "xcrun":
			ran = append(ran, fields[0]+" "+fields[1])
		default:
			ran = append(ran, fields[0])
		}
	}
	return ran
}

func TestSignBuiltSignsOnlyMacBinaries(t *testing.T) {
	root := signingRoot(t)
	tools := newCodesignWorld().tools(t)
	result := inStep(t, root, tools, nil, nil, func(stepContext *steward.Context) error {
		return SignBuilt(stepContext, Signing{Identity: signingIdentity}, signingBuilt)
	})
	if result.exit != 0 {
		t.Fatalf("signing exits %d, want 0: %v", result.exit, result.failures())
	}
	signed := []string{}
	for _, command := range tools.commands() {
		if strings.HasPrefix(command, "codesign --sign ") {
			signed = append(signed, filepath.Base(command))
		}
	}
	if want := []string{"tool-darwin-arm64", "tool-darwin-amd64"}; !slices.Equal(signed, want) {
		t.Errorf("signed %v, want only the Mac binaries %v", signed, want)
	}
	// With no profile nothing is notarized, and the run says a quarantined launch is still blocked.
	if got := programs(tools); slices.Contains(got, "ditto") || slices.Contains(got, "xcrun notarytool") {
		t.Errorf("signing with no notary profile ran %v, want nothing sent to the notary", got)
	}
	if !strings.Contains(result.output, "2 Mac binaries signed and not notarized") {
		t.Errorf("signing didn't say the binaries aren't notarized:\n%s", result.output)
	}
}

func TestSignBuiltNotarizesOnlyWithAProfile(t *testing.T) {
	root := signingRoot(t)
	tools := newCodesignWorld().tools(t)
	result := inStep(t, root, tools, nil, nil, func(stepContext *steward.Context) error {
		return SignBuilt(stepContext, Signing{Identity: signingIdentity, NotaryProfile: "notary"}, signingBuilt)
	})
	if result.exit != 0 {
		t.Fatalf("signing exits %d, want 0: %v", result.exit, result.failures())
	}
	oneBinary := []string{"codesign --sign", "codesign --verify", "codesign --display", "ditto", "xcrun notarytool"}
	if want := slices.Concat(oneBinary, oneBinary); !slices.Equal(programs(tools), want) {
		t.Errorf("ran %v, want each Mac binary signed and then notarized, %v", programs(tools), want)
	}
	if !strings.Contains(result.output, "2 Mac binaries signed and notarized") {
		t.Errorf("signing didn't say the binaries are notarized:\n%s", result.output)
	}
}

func TestSignBuiltStopsAtTheFirstBinaryThatFails(t *testing.T) {
	root := signingRoot(t)
	world := newCodesignWorld()
	world.display = "Executable=/fixture/tool\nSignature=adhoc\n"
	tools := world.tools(t)
	result := inStep(t, root, tools, nil, nil, func(stepContext *steward.Context) error {
		return SignBuilt(stepContext, Signing{Identity: signingIdentity, NotaryProfile: "notary"}, signingBuilt)
	})
	if result.exit != 1 || !slices.Equal(result.steps(), []string{"Work Failed"}) {
		t.Fatalf("an ad hoc signature exits %d with %v, want 1 with Work Failed", result.exit, result.steps())
	}
	// A binary whose signature didn't take is never sent to the notary, and no other binary is signed after it.
	if want := []string{"codesign --sign", "codesign --verify", "codesign --display"}; !slices.Equal(programs(tools), want) {
		t.Errorf("ran %v, want %v and nothing after", programs(tools), want)
	}
	if failures := result.failures(); len(failures) != 1 || !strings.Contains(failures[0], "tool-darwin-arm64 carries only an ad hoc signature") {
		t.Errorf("failures %v, want one naming the first Mac binary", failures)
	}
	if strings.Contains(result.output, "Mac binaries signed") {
		t.Errorf("a signing that failed said the binaries were signed:\n%s", result.output)
	}
}
