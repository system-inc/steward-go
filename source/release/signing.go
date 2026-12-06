package release

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// Gatekeeper blocks an unsigned binary a Mac downloaded, and an npm tarball counts, while one built on the Mac itself
// runs: so an unsigned release works on the machine that built it and fails on every one that installs it. Signing
// and notarizing are a step a project turns on, on a Mac holding its identity, after the build and before the sums,
// since codesign rewrites the binary and a sum taken before it would refuse every signed one. The step first holds
// the binaries as built to --expect-sums, since codesign's secure timestamp makes every signing's bytes its own, so
// two builders agree on what they built and the release ships it signed.

// Signing is who signs a release's Mac binaries, and how the notary service is reached.
type Signing struct {
	// Identity is the Developer ID codesign signs with, as it names it in the keychain.
	Identity string
	// NotaryProfile is the notarytool keychain profile holding the notary service's credentials. Empty signs without
	// notarizing, and a quarantined launch is then still blocked until the notary service has seen the build.
	NotaryProfile string
	// NotaryKeychain is the keychain the profile is in, by its path, when it isn't the default one.
	NotaryKeychain string
}

// SigningInputs are the variables a project's runner hands its signing in, read through Context.Variable, so each is
// one the project declares in its inputs (Declaration.Inputs).
type SigningInputs struct {
	// IdentityVariable holds Signing.Identity. A release that signs refuses to run without it, since a release that
	// meant to sign and didn't must never look like one that did.
	IdentityVariable string
	// NotaryProfileVariable and NotaryKeychainVariable hold the others; either may be empty, naming none.
	NotaryProfileVariable  string
	NotaryKeychainVariable string
}

// variables are the inputs' variable names, the empty ones left out.
func (inputs SigningInputs) variables() []string {
	names := []string{}
	for _, name := range []string{inputs.IdentityVariable, inputs.NotaryProfileVariable, inputs.NotaryKeychainVariable} {
		if name != "" {
			names = append(names, name)
		}
	}
	return names
}

// NoSigningKey is why a step that signs skips on a dry run on a box that holds no signing key, in the contract's words
// (libraries/nexus/source/steward/contract/Commands.md, release).
const NoSigningKey = "no signing key on this box"

// ReadSigning reads the signing the runner handed in. A box the runner handed no identity holds no signing key: under
// --dry-run the step skips with exactly the contract's reason, NoSigningKey, and says on its standard error which
// variable held no identity, since the runner keeps signing and publishing with itself and builds on its own boxes
// with --dry-run; without it the release is held, NotNow, since it would publish what it never signed.
func ReadSigning(stepContext *steward.Context, inputs SigningInputs) (Signing, error) {
	if inputs.IdentityVariable == "" {
		return Signing{}, fmt.Errorf("release: signing names no variable for its identity")
	}
	identity, set := stepContext.Variable(inputs.IdentityVariable)
	if !set || identity == "" {
		if _, dryRun := stepContext.Flag("dry-run"); dryRun {
			said := inputs.IdentityVariable + " names no identity to sign with, so signing is skipped\n"
			if _, failure := io.WriteString(stepContext.StandardError, said); failure != nil {
				return Signing{}, fmt.Errorf("release: saying why signing is skipped: %w", failure)
			}
			return Signing{}, steward.Skip(NoSigningKey)
		}
		return Signing{}, steward.NotNow(NoSigningKey + ": the release signs its Mac binaries, and " +
			inputs.IdentityVariable + " names no identity to sign with, so it is published from a box that holds one")
	}
	signing := Signing{Identity: identity}
	if inputs.NotaryProfileVariable != "" {
		signing.NotaryProfile, _ = stepContext.Variable(inputs.NotaryProfileVariable)
	}
	if inputs.NotaryKeychainVariable != "" {
		signing.NotaryKeychain, _ = stepContext.Variable(inputs.NotaryKeychainVariable)
	}
	return signing, nil
}

// SignBuilt signs each of built's Mac binaries and checks the signature took, then notarizes it when signing names a
// notary profile. A signature that didn't take, or a notary that didn't accept, fails the step with a Failure, and
// nothing after it is signed or sent to the notary.
func SignBuilt(stepContext *steward.Context, signing Signing, built Built) error {
	signed := 0
	for _, binary := range built.Binaries {
		if binary.Target.OperatingSystem != "darwin" {
			continue
		}
		path := filepath.Join(stepContext.WorkingDirectory, filepath.FromSlash(built.path(binary)))
		if failure := Sign(stepContext, signing, binary.Name, path); failure != nil {
			return failure
		}
		if signing.NotaryProfile != "" {
			if failure := Notarize(stepContext, signing, binary.Name, path); failure != nil {
				return failure
			}
		}
		signed++
	}
	state := "signed and notarized"
	if signing.NotaryProfile == "" {
		state = "signed and not notarized, so a quarantined launch is blocked until the notary service has seen the build"
	}
	_, _ = fmt.Fprintf(stepContext.StandardOutput, "%d Mac binaries %s\n", signed, state)
	return nil
}

// Sign signs one binary at path, named name in what it says, with the hardened runtime and a secure timestamp, which
// notarization needs, then checks the signature verifies and isn't ad hoc, which Gatekeeper doesn't accept.
func Sign(stepContext *steward.Context, signing Signing, name string, path string) error {
	if signing.Identity == "" {
		return fmt.Errorf("release: %s can't be signed with no identity", name)
	}
	result, failure := stepContext.RunTool(steward.Tool{Name: "codesign", Arguments: []string{"--sign", signing.Identity, "--force", "--options", "runtime", "--timestamp", path}})
	if failure != nil {
		return failure
	}
	if result.Failed() {
		return stepContext.Fail(report.Failure{Where: new(name), Message: "codesign couldn't sign " + name, Lines: result.Lines()})
	}
	result, failure = stepContext.RunTool(steward.Tool{Name: "codesign", Arguments: []string{"--verify", "--strict", "--verbose=2", path}})
	if failure != nil {
		return failure
	}
	if result.Failed() {
		return stepContext.Fail(report.Failure{Where: new(name), Message: "the signature on " + name + " doesn't verify", Lines: result.Lines()})
	}
	// codesign --display writes what it reads on standard error, so the whole of what it said is read here.
	result, failure = stepContext.RunTool(steward.Tool{Name: "codesign", Arguments: []string{"--display", "--verbose=2", path}})
	if failure != nil {
		return failure
	}
	if result.Failed() {
		return stepContext.Fail(report.Failure{Where: new(name), Message: "the signature on " + name + " can't be read", Lines: result.Lines()})
	}
	if bytes.Contains(result.Output, []byte("Signature=adhoc")) {
		return stepContext.Fail(report.Failure{Where: new(name), Message: name + " carries only an ad hoc signature, which Gatekeeper doesn't accept, so signing didn't take"})
	}
	return nil
}

// notaryVerdict is the part of notarytool's answer a release reads.
type notaryVerdict struct {
	Identifier string `json:"id"`
	Status     string `json:"status"`
}

// Notarize sends one signed binary at path to Apple's notary service in a zip, as notarytool takes a bare binary, and
// waits for its verdict. A verdict other than Accepted fails the step, with the service's log for it.
func Notarize(stepContext *steward.Context, signing Signing, name string, path string) error {
	directory, failure := os.MkdirTemp("", "notarize-")
	if failure != nil {
		return fmt.Errorf("making a directory for the notary's zip: %w", unwrapPath(failure))
	}
	defer os.RemoveAll(directory) // Ignored: a temporary directory left behind loses nothing.
	archive := filepath.Join(directory, name+".zip")
	result, failure := stepContext.RunTool(steward.Tool{Name: "ditto", Arguments: []string{"-c", "-k", "--keepParent", path, archive}})
	if failure != nil {
		return failure
	}
	if result.Failed() {
		return stepContext.Fail(report.Failure{Where: new(name), Message: "ditto couldn't zip " + name + " for the notary service", Lines: result.Lines()})
	}
	credentials := []string{"--keychain-profile", signing.NotaryProfile}
	if signing.NotaryKeychain != "" {
		credentials = append(credentials, "--keychain", signing.NotaryKeychain)
	}
	var answer bytes.Buffer
	arguments := append(append([]string{"notarytool", "submit", archive}, credentials...), "--wait", "--output-format", "json")
	result, failure = stepContext.RunTool(steward.Tool{Name: "xcrun", Arguments: arguments, StandardOutput: &answer})
	if failure != nil {
		return failure
	}
	var verdict notaryVerdict
	if result.Failed() || json.Unmarshal(answer.Bytes(), &verdict) != nil || verdict.Status == "" {
		return stepContext.Fail(report.Failure{Where: new(name), Message: "the notary service gave no verdict on " + name, Lines: result.Lines()})
	}
	if verdict.Status == "Accepted" {
		_, _ = fmt.Fprintf(stepContext.StandardOutput, "notarized %s: Accepted, submission %s\n", name, verdict.Identifier)
		return nil
	}
	var log bytes.Buffer
	logResult, failure := stepContext.RunTool(steward.Tool{Name: "xcrun", Arguments: append([]string{"notarytool", "log", verdict.Identifier}, credentials...), StandardOutput: &log})
	if failure != nil {
		return failure
	}
	lines := strings.Split(strings.TrimSpace(log.String()), "\n")
	if logResult.Failed() || log.Len() == 0 {
		lines = logResult.Lines()
	}
	return stepContext.Fail(report.Failure{
		Where:   new(name),
		Message: fmt.Sprintf("the notary service answered %s for %s, submission %s", verdict.Status, name, verdict.Identifier),
		Lines:   report.FailureLines(lines),
	})
}
