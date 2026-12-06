package release

import (
	"fmt"
	"io"
	"strconv"
)

// Release needs --version before it runs, since publishing can't be taken back, so a runner asks first what a release
// of the checkout would be. That is a project's own command outside the five standard commands, which PlanCommand
// answers:
//
//	if len(os.Args) > 1 && os.Args[1] == "release-plan" {
//		os.Exit(release.PlanCommand(os.Args[2:], declaration, release.GitIn("."), os.Stdout, os.Stderr))
//	}
//
// It prints `version=<version>` and `release=true` or `release=false` on standard output, lines a runner keeps as its
// outputs, after saying on standard error what it compared and why. It exits 0 with an answer, 1 when it can't answer,
// since a plan that can't answer must never read as nothing to release, and 2 for arguments it refuses.

// planNumberFlag hands a release numbered by its runner the number it releases.
const planNumberFlag = "--number"

// PlanCommand answers what a release of the checkout would publish, and whether it should: the version the
// declaration's grammar names, higher than every release with no tag of its own, and something shipped changed since
// the last release in the checkout's history. arguments are `--number <n>` for a release numbered by its runner, and
// nothing for one numbered by pull request.
func PlanCommand(arguments []string, declaration Declaration, git Git, standardOutput io.Writer, standardError io.Writer) int {
	handed := ""
	switch {
	case len(arguments) == 0:
	case len(arguments) == 2 && arguments[0] == planNumberFlag:
		handed = arguments[1]
	default:
		_, _ = fmt.Fprintf(standardError, "release-plan takes %s <n> or nothing, and was given %q\n", planNumberFlag, arguments)
		return 2
	}
	planned, changes, failure := Plan(declaration, git, handed)
	if failure != nil {
		_, _ = fmt.Fprintf(standardError, "release-plan can't answer: %v\n", failure)
		return 1
	}
	_, _ = fmt.Fprintln(standardError, changes.Said())
	release := planned.Higher && len(changes.Changed) > 0
	switch {
	case !planned.Higher:
		_, _ = fmt.Fprintln(standardError, planned.Reason+", so nothing is released")
	case len(changes.Changed) == 0:
		_, _ = fmt.Fprintln(standardError, "nothing the release ships changed, so nothing is released")
	default:
		_, _ = fmt.Fprintf(standardError, "%s releases %s\n", changes.Line(), planned.Version)
	}
	_, _ = fmt.Fprintf(standardOutput, "version=%s\nrelease=%s\n", planned.Version, strconv.FormatBool(release))
	return 0
}

// Plan is what a release of the checkout would publish and what changed since the last one, for a runner deciding
// whether to run release, numbered by handed when the declaration's release is numbered by its runner.
func Plan(declaration Declaration, git Git, handed string) (Planned, Changes, error) {
	planned, failure := PlanVersion(git, declaration.Versioning, handed)
	if failure != nil {
		return Planned{}, Changes{}, failure
	}
	changes, failure := ShippedChanged(git, declaration.Versioning, declaration.Shipped)
	if failure != nil {
		return Planned{}, Changes{}, failure
	}
	return planned, changes, nil
}
