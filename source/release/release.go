// Package release is a project's `steward release` from its declaration: how it numbers its versions, what it ships
// and what that is built from, its targets, and where it publishes. A project's own steward declares these and gets
// the steps, so its release holds its targets and grammar and nothing else:
//
//	project.Release = declaration.Command()
//	project.Inputs = append(project.Inputs, declaration.Inputs()...)
//
// Each step is also a function a project may call from steps of its own, through the step's Context and RunTool, so
// no part of a release starts a program a test can't fake.
package release

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// Declaration is everything a project says about its release.
type Declaration struct {
	// Versioning is how its versions are numbered and tagged.
	Versioning Versioning
	// Shipped are what a release ships, compared with the last release before anything builds.
	Shipped []Shipped
	// Build is how its binaries are built.
	Build Build
	// Signing, when set, signs and notarizes its Mac binaries with the identity the runner hands in. --expect-sums is
	// then held to the binaries before they are signed, and SHA256SUMS sums them signed, as they ship. A dry run the
	// runner handed no identity skips the signing, and Sums holds the binaries as built to --expect-sums.
	Signing *SigningInputs
	// Npm, when set, packages its binaries for npm and publishes them.
	Npm *Npm
	// Page, when set, makes its tag and its GitHub release page with SHA256SUMS. The page's repository is also where
	// npm's publishing reads the release tags from, so a release to npm names one.
	Page *Page
}

// check refuses a Declaration whose parts can't make a release.
func (declaration Declaration) check() error {
	failures := []error{declaration.Versioning.check(), declaration.Build.check()}
	if len(declaration.Shipped) == 0 {
		failures = append(failures, errors.New("release: a release ships at least one thing, and none was declared"))
	}
	if declaration.Npm != nil {
		failures = append(failures, declaration.Npm.check())
		if declaration.Page == nil {
			failures = append(failures, errors.New("release: publishing to npm reads the release tags from the page's repository, and no page is declared"))
		}
	}
	if declaration.Page != nil {
		failures = append(failures, declaration.Page.check())
	}
	return errors.Join(failures...)
}

// Inputs are the variables the release reads beyond the STEWARD_ ones, for the project's Inputs.
func (declaration Declaration) Inputs() []string {
	if declaration.Signing == nil {
		return nil
	}
	return declaration.Signing.variables()
}

// ExpectSumsFlag names a SHA256SUMS another builder made of the same commit, which the binaries as built must sum to
// byte for byte, so a release is published only when two builders agree. A release that signs holds them to it before
// signing, since a signature carries the time it was made and no two builders sign the same bytes, and keeps its own
// unsigned list in UnsignedSumsFileName for the other builder to be handed.
const ExpectSumsFlag = "expect-sums"

// The steps a declaration's release command runs, by name.
const (
	StepVersion  = "Version"
	StepChanged  = "Changed"
	StepBinaries = "Binaries"
	StepSigning  = "Signing"
	StepSums     = "Sums"
	StepPackages = "Packages"
	StepNpm      = "Npm"
	StepPage     = "Page"
)

// releaseRun is what one release's steps hand each other.
type releaseRun struct {
	version string
	commit  string
	built   Built
	// signed is true once the Signing step signed the binaries, and false when the declaration doesn't sign or a dry
	// run on a box with no signing key skipped it, so Sums holds the binaries to --expect-sums as built.
	signed bool
	sums   string
	packed Packages
}

// Command is the release command for the declaration: it checks the version and that something shipped changed,
// builds, holds the build to --expect-sums, signs when the declaration does, sums what ships, packages for npm, and
// publishes. A declaration that can't make a release refuses each run, saying why. One Command holds one run at a time.
func (declaration Declaration) Command() *steward.Command {
	run := &releaseRun{}
	declared := declaration.check()
	steps := []steward.Step{
		{Name: StepVersion, Phase: report.PhasePreflight, Description: "the version is the one the checkout names, and higher than every release", Run: func(stepContext *steward.Context) error {
			*run = releaseRun{}
			if declared != nil {
				return steward.Refuse(declared.Error())
			}
			version, commit, failure := CheckVersion(stepContext, declaration.Versioning)
			run.version, run.commit = version, commit
			return failure
		}},
		{Name: StepChanged, Phase: report.PhasePreflight, Description: "something the release ships changed since the last release", Run: func(stepContext *steward.Context) error {
			return CheckChanged(stepContext, declaration.Versioning, declaration.Shipped, run.version)
		}},
		{Name: StepBinaries, Phase: report.PhaseBuild, Description: "cross-builds every target with the pinned toolchain", Run: func(stepContext *steward.Context) error {
			built, failure := CrossBuild(stepContext, declaration.Build, run.version, run.commit)
			run.built = built
			return failure
		}},
	}
	sumsDescription := "writes SHA256SUMS, equal to --expect-sums when given"
	if declaration.Signing != nil {
		// The comparison with another builder runs on the bytes as built, before codesign stamps them with its time.
		steps = append(steps, steward.Step{Name: StepSigning, Phase: report.PhaseBuild, Description: "holds the binaries as built to --expect-sums when given and keeps their sums, then signs and notarizes the Mac binaries", Run: func(stepContext *steward.Context) error {
			signing, failure := ReadSigning(stepContext, *declaration.Signing)
			if failure != nil {
				return failure
			}
			if failure := CheckExpectedSums(stepContext, run.built); failure != nil {
				return failure
			}
			if _, failure := WriteUnsignedSums(stepContext, run.built); failure != nil {
				return failure
			}
			if failure := SignBuilt(stepContext, signing, run.built); failure != nil {
				return failure
			}
			run.signed = true
			return nil
		}})
		sumsDescription = "writes SHA256SUMS of the binaries as they ship, signed unless a dry run skipped the signing"
	}
	steps = append(steps, steward.Step{Name: StepSums, Phase: report.PhaseBuild, Description: sumsDescription, Run: func(stepContext *steward.Context) error {
		sums, failure := WriteSums(stepContext, run.built)
		if failure != nil {
			return failure
		}
		if !run.signed {
			if failure := CheckExpectedSums(stepContext, run.built); failure != nil {
				return failure
			}
		} else if _, given := stepContext.Flag(ExpectSumsFlag); given {
			_, _ = fmt.Fprintln(stepContext.StandardOutput, "--"+ExpectSumsFlag+" was held to the binaries before signing, and "+SumsFileName+" sums them signed, as they ship")
		}
		// run.sums is the list of what ships, which the steps after this one publish and package from.
		run.sums = sums
		return nil
	}})
	if declaration.Npm != nil {
		steps = append(steps,
			steward.Step{Name: StepPackages, Phase: report.PhasePackage, Description: "stages and packs a package for each platform and the dispatcher", Run: func(stepContext *steward.Context) error {
				packed, failure := PackNpm(stepContext, *declaration.Npm, declaration.Build, run.built)
				run.packed = packed
				return failure
			}},
			steward.Step{Name: StepNpm, Phase: report.PhasePublish, Description: "publishes every package to npm with provenance, the dispatcher last", Run: func(stepContext *steward.Context) error {
				return PublishNpm(stepContext, declaration.Page.Repository, declaration.Versioning, run.packed, run.commit)
			}},
		)
	}
	if declaration.Page != nil {
		steps = append(steps, steward.Step{Name: StepPage, Phase: report.PhasePublish, Description: "tags the release and makes its page with SHA256SUMS", Run: func(stepContext *steward.Context) error {
			return PublishPage(stepContext, *declaration.Page, declaration.Versioning, run.version, run.commit, run.sums)
		}})
	}
	return &steward.Command{
		Steps: steps,
		Flags: []steward.Flag{{Name: ExpectSumsFlag, TakesValue: true, Help: "a SHA256SUMS another builder made of this commit, which this build's must equal"}},
	}
}

// CheckVersion reads the version release was handed and holds it to the checkout: it must be of the series; numbered
// by pull request, its number must be the highest merged on HEAD's first-parent history, or the commit judged isn't
// the one the version names and the step fails; and it must be higher than every other release tagged, or the run is
// refused. Its own tag refuses it on any commit but HEAD's; on HEAD's it is a release that stopped after tagging, and
// the run says it finishes it, since the steps after check what was published and publish only what is missing. The working tree must hold nothing HEAD doesn't, ignored files aside, or the step fails
// naming each path, since go builds the working tree while the release stamps and tags HEAD. It answers the version
// and HEAD's commit.
func CheckVersion(stepContext *steward.Context, versioning Versioning) (string, string, error) {
	version, given := stepContext.Flag("version")
	if !given {
		return "", "", steward.Refuse("release needs --version")
	}
	number, failure := versioning.Number(version)
	if failure != nil {
		return "", "", steward.Refuse(failure.Error())
	}
	git := GitThrough(stepContext)
	commit, failure := headCommit(git)
	if failure != nil {
		return "", "", failure
	}
	if versioning.Numbered == NumberedByPullRequest {
		highest, failure := HighestMergedPullRequest(git, versioning.mergeSubject())
		if failure != nil {
			return "", "", failure
		}
		if highest != number {
			return "", "", stepContext.Fail(report.Failure{
				Message: fmt.Sprintf("%s names pull request %d, and the checkout at %s holds %d as its highest merged, so it isn't the commit that version names", version, number, shortCommit(commit), highest),
			})
		}
	}
	planned, failure := planNumber(git, versioning, number)
	if failure != nil {
		return "", "", failure
	}
	switch {
	case planned.Finishes(commit):
		_, _ = fmt.Fprintf(stepContext.StandardOutput, "the tag %s names %s already, so this run finishes that release: what is published already is checked against this build, and what is missing is published\n", versioning.Tag(version), shortCommit(commit))
	case planned.Tagged != "" && planned.Tagged != commit && planned.Highest.Number <= number:
		return "", "", steward.Refuse(fmt.Sprintf("the tag %s names %s, and this release is of %s, so %s is released once and not again", versioning.Tag(version), shortCommit(planned.Tagged), shortCommit(commit), version))
	case !planned.Higher:
		return "", "", steward.Refuse(planned.Reason)
	}
	changes, failure := workingTreeChanges(git)
	if failure != nil {
		return "", "", failure
	}
	if len(changes) > 0 {
		return "", "", stepContext.Fail(report.Failure{
			Message: fmt.Sprintf("the working tree holds what HEAD, %s, doesn't, so what builds wouldn't be the commit %s tags", shortCommit(commit), versioning.Tag(version)),
			Lines:   report.FailureLines(changes),
		})
	}
	return version, commit, nil
}

// CheckChanged refuses the run when nothing the release ships changed since the last release in the checkout's
// history, saying what it compared, so a release always means different bits and a run of nothing publishes nothing.
// When that last release is version's own, tagged on HEAD by a run that stopped before it finished, this run finishes
// it, and the change the run that tagged it found stands: HEAD compared with its own tag would always be unchanged.
func CheckChanged(stepContext *steward.Context, versioning Versioning, shipped []Shipped, version string) error {
	changes, failure := ShippedChanged(GitThrough(stepContext), versioning, shipped)
	if failure != nil {
		return failure
	}
	if changes.Since.Tag == versioning.Tag(version) && changes.Since.Commit == changes.Head {
		_, _ = fmt.Fprintf(stepContext.StandardOutput, "%s is HEAD's own tag, so the release it names is finished, judged changed by the run that tagged it\n", changes.Since.Tag)
		return nil
	}
	_, _ = fmt.Fprintln(stepContext.StandardOutput, changes.Said())
	_, _ = fmt.Fprintln(stepContext.StandardOutput, changes.Line())
	if len(changes.Changed) == 0 {
		return steward.Refuse("nothing the release ships changed since " + changes.Since.Tag + ", so nothing is released")
	}
	return nil
}

// builtSums are built's binaries' SHA256SUMS as they are on disk now.
func builtSums(stepContext *steward.Context, built Built) ([]byte, error) {
	if len(built.Binaries) == 0 {
		return nil, errors.New("release: nothing was built to sum")
	}
	names := []string{}
	for _, binary := range built.Binaries {
		names = append(names, binary.Name)
	}
	return Sums(filepath.Join(stepContext.WorkingDirectory, filepath.FromSlash(built.Output)), names)
}

// WriteSums writes built's SHA256SUMS beside its binaries, summing them as they are now, so a release that signs
// writes it after signing and the list sums what ships. It records an Artifact for each binary and for the sums, and
// answers the sums' path, relative to the project's root. It holds them to no other builder's: CheckExpectedSums does.
func WriteSums(stepContext *steward.Context, built Built) (string, error) {
	sums, failure := builtSums(stepContext, built)
	if failure != nil {
		return "", failure
	}
	path := built.Output + "/" + SumsFileName
	if failure := writeFile(filepath.Join(stepContext.WorkingDirectory, filepath.FromSlash(path)), sums, 0o644); failure != nil {
		return "", failure
	}
	names := []string{}
	for _, binary := range built.Binaries {
		names = append(names, binary.Name)
	}
	slices.Sort(names)
	for _, name := range names {
		if failure := writeArtifact(stepContext, built.Output+"/"+name, nil); failure != nil {
			return "", failure
		}
	}
	if failure := writeArtifact(stepContext, path, nil); failure != nil {
		return "", failure
	}
	_, _ = stepContext.StandardOutput.Write(sums)
	return path, nil
}

// UnsignedSumsFileName is the SHA256SUMS of a signing release's binaries as built, before signing: the list another
// signing builder hands --expect-sums, since the signed list holds each signing's own time and no two agree.
const UnsignedSumsFileName = "UNSIGNED-SHA256SUMS"

// WriteUnsignedSums writes built's binaries' sums as they are now, before signing, to UnsignedSumsFileName beside the
// binaries' directory rather than in it, so npm's packages and the page, which ship that directory's files, never
// carry it. Its lines name the binaries as SHA256SUMS does, so it is handed to --expect-sums as it is. It records an
// Artifact for it and answers its path, relative to the project's root.
func WriteUnsignedSums(stepContext *steward.Context, built Built) (string, error) {
	sums, failure := builtSums(stepContext, built)
	if failure != nil {
		return "", failure
	}
	unsignedPath := path.Join(path.Dir(built.Output), UnsignedSumsFileName)
	if failure := writeFile(filepath.Join(stepContext.WorkingDirectory, filepath.FromSlash(unsignedPath)), sums, 0o644); failure != nil {
		return "", failure
	}
	if failure := writeArtifact(stepContext, unsignedPath, nil); failure != nil {
		return "", failure
	}
	_, _ = fmt.Fprintln(stepContext.StandardOutput, "the binaries as built, before signing, are summed in "+unsignedPath+", the list another signing builder hands --"+ExpectSumsFlag)
	return unsignedPath, nil
}

// CheckExpectedSums, when --expect-sums names another builder's SHA256SUMS, sums built's binaries as they are now and
// fails the step unless the two lists are equal byte for byte; with no --expect-sums it checks nothing. A release that
// signs calls it before signing, since a signature carries the time it was made and no two builders sign the same
// bytes, so the binaries as built are what two builders can agree on.
func CheckExpectedSums(stepContext *steward.Context, built Built) error {
	expectedPath, given := stepContext.Flag(ExpectSumsFlag)
	if !given {
		return nil
	}
	sums, failure := builtSums(stepContext, built)
	if failure != nil {
		return failure
	}
	if !filepath.IsAbs(expectedPath) {
		expectedPath = filepath.Join(stepContext.WorkingDirectory, expectedPath)
	}
	expected, failure := os.ReadFile(expectedPath)
	if failure != nil {
		return steward.Refuse("--" + ExpectSumsFlag + " names a file that can't be read: " + unwrapPath(failure).Error())
	}
	if differing := SumsDiffer(expected, sums); differing != nil {
		return stepContext.Fail(report.Failure{
			Message: "the binaries as built differ from the " + SumsFileName + " --" + ExpectSumsFlag + " names, so the two builders didn't build the same bytes",
			Lines:   report.FailureLines(differing),
		})
	}
	_, _ = fmt.Fprintln(stepContext.StandardOutput, "the binaries as built sum to the "+SumsFileName+" --"+ExpectSumsFlag+" names, byte for byte")
	return nil
}
