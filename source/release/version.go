package release

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Numbering says where the last part of a release's version comes from.
type Numbering string

const (
	// NumberedByPullRequest numbers a release by the highest pull request number merged on the checkout's first-parent
	// history, read from the merge commits' subjects, so the number only goes up as pull requests land.
	NumberedByPullRequest Numbering = "PullRequest"
	// NumberedByRunner numbers a release by a number the runner hands in, such as the block of a merge queue that
	// landed it. Any number higher than the last release's is taken.
	NumberedByRunner Numbering = "Runner"
)

// DefaultMergeSubject is the subject a merge commit of a pull request carries, as GitHub writes it for a merge and for
// its merge queue: `Merge pull request #<number> from ...`.
var DefaultMergeSubject = regexp.MustCompile(`^Merge pull request #([0-9]+) `)

// Versioning is how a project names its releases: a series of digits and dots, such as 0.2, then a number, so the
// releases of one series are 0.2.1, 0.2.2 and on. Each release is tagged with the version behind a prefix, v0.2.1.
type Versioning struct {
	// Series is the version's first parts, digits joined by dots, such as "0.2".
	Series string
	// Numbered says where the number after the series comes from.
	Numbered Numbering
	// MergeSubject, for NumberedByPullRequest, finds a merged pull request's number in a commit subject as its first
	// group. Nil is DefaultMergeSubject.
	MergeSubject *regexp.Regexp
	// TagPrefix is what a release's tag puts before its version. Empty is "v".
	TagPrefix string
}

// seriesPattern is a series: digits, joined by dots, each with no leading zero but a lone 0.
var seriesPattern = regexp.MustCompile(`^(0|[1-9][0-9]*)(\.(0|[1-9][0-9]*))*$`)

// numberPattern is a release's number: digits with no leading zero, since 0.2.07 would name 0.2.7 a second time.
var numberPattern = regexp.MustCompile(`^(0|[1-9][0-9]*)$`)

// check refuses a Versioning that can't name a release.
func (versioning Versioning) check() error {
	if !seriesPattern.MatchString(versioning.Series) {
		return fmt.Errorf("release: a series is digits joined by dots, such as 0.2, and was given %q", versioning.Series)
	}
	if versioning.Numbered != NumberedByPullRequest && versioning.Numbered != NumberedByRunner {
		return fmt.Errorf("release: a release is numbered by %s or %s, and was given %q", NumberedByPullRequest, NumberedByRunner, versioning.Numbered)
	}
	if versioning.MergeSubject != nil && versioning.MergeSubject.NumSubexp() < 1 {
		return errors.New("release: the merge subject's pattern holds no group for the pull request's number")
	}
	return nil
}

// tagPrefix is what a release's tag puts before its version.
func (versioning Versioning) tagPrefix() string {
	if versioning.TagPrefix == "" {
		return "v"
	}
	return versioning.TagPrefix
}

// mergeSubject is the pattern a merged pull request's subject is read by.
func (versioning Versioning) mergeSubject() *regexp.Regexp {
	if versioning.MergeSubject == nil {
		return DefaultMergeSubject
	}
	return versioning.MergeSubject
}

// Tag is the tag a version is released under.
func (versioning Versioning) Tag(version string) string {
	return versioning.tagPrefix() + version
}

// Version is the version of the series' release numbered number.
func (versioning Versioning) Version(number uint64) string {
	return versioning.Series + "." + strconv.FormatUint(number, 10)
}

// Number reads the number of version, a release of this series, or an error saying why it isn't one.
func (versioning Versioning) Number(version string) (uint64, error) {
	numberText, inSeries := strings.CutPrefix(version, versioning.Series+".")
	if !inSeries || !numberPattern.MatchString(numberText) {
		return 0, fmt.Errorf("the version %q isn't one of the series %s, %s.<number> with no leading zero", version, versioning.Series, versioning.Series)
	}
	number, failure := strconv.ParseUint(numberText, 10, 64)
	if failure != nil {
		return 0, fmt.Errorf("the version %q's number doesn't fit: %w", version, failure)
	}
	return number, nil
}

// Released is a release found in the repository by its tag.
type Released struct {
	// Tag is the release's tag, empty when there is none.
	Tag string
	// Number is the number its version ends in.
	Number uint64
	// Commit is the commit the tag names, an annotated tag peeled to it.
	Commit string
}

// releaseTagFormat is the `for-each-ref` format a release's tag is read in: the tag's name, its object and, for an
// annotated tag, the commit it peels to. The name is the ref's with refs/tags/ stripped, never `refname:short`, which
// names a tag tags/v0.2.9 when a branch v0.2.9 exists too, and the release would then go uncounted.
const releaseTagFormat = "%(refname:lstrip=2) %(objectname) %(*objectname)"

// Releases are the series' releases tagged in the repository, newest first. A tag that isn't the series' prefix, its
// series and a number, such as a rehearsal's with a suffix, is no release, and is left out.
func Releases(git Git, versioning Versioning) ([]Released, error) {
	if failure := versioning.check(); failure != nil {
		return nil, failure
	}
	listed, failure := gitOutput(git, "for-each-ref", "--format="+releaseTagFormat, "refs/tags/"+versioning.Tag(versioning.Series)+".*")
	if failure != nil {
		return nil, failure
	}
	releases := []Released{}
	for line := range strings.SplitSeq(strings.TrimSpace(listed), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		version, tagged := strings.CutPrefix(fields[0], versioning.tagPrefix())
		if !tagged {
			continue
		}
		number, notRelease := versioning.Number(version)
		if notRelease != nil {
			continue
		}
		// An annotated tag's peeled commit, the third field, is the commit it names; a lightweight tag names its
		// commit as its own object.
		releases = append(releases, Released{Tag: fields[0], Number: number, Commit: fields[len(fields)-1]})
	}
	slices.SortFunc(releases, func(first Released, second Released) int {
		switch {
		case first.Number > second.Number:
			return -1
		case first.Number < second.Number:
			return 1
		}
		return 0
	})
	return releases, nil
}

// LastRelease is the newest of the series' releases whose commit the checkout's HEAD holds in its history, and a
// sentence for each newer tag it passed over, since a tag on a commit HEAD never held is no release of this history.
// It refuses a shallow checkout, which may hold neither the tag nor its commit and so can't say. With no release in
// HEAD's history, Released's Tag is empty.
func LastRelease(git Git, versioning Versioning) (Released, []string, error) {
	shallow, failure := gitOutput(git, "rev-parse", "--is-shallow-repository")
	if failure != nil {
		return Released{}, nil, failure
	}
	if strings.TrimSpace(shallow) != "false" {
		return Released{}, nil, errors.New("the checkout is shallow, so it may hold neither the last release's tag nor its commit: check it out with its whole history and its tags")
	}
	releases, failure := Releases(git, versioning)
	if failure != nil {
		return Released{}, nil, failure
	}
	passed := []string{}
	for _, release := range releases {
		answer, failure := git("", "merge-base", "--is-ancestor", release.Commit, "HEAD")
		if failure != nil {
			return Released{}, nil, failure
		}
		switch answer.ExitCode {
		case 0:
			return release, passed, nil
		case 1:
			passed = append(passed, release.Tag+" is on no commit of HEAD's history")
		default:
			return Released{}, nil, fmt.Errorf("git merge-base couldn't say whether HEAD holds %s: %s", release.Tag, strings.Join(answer.Lines, "; "))
		}
	}
	return Released{}, passed, nil
}

// HighestMergedPullRequest is the highest pull request number merged on the checkout's first-parent history, read from
// each merge commit's subject by pattern, so a commit a pull request brought along never counts. It is an error when
// no subject holds one.
func HighestMergedPullRequest(git Git, pattern *regexp.Regexp) (uint64, error) {
	subjects, failure := gitOutput(git, "log", "--first-parent", "--format=%s", "HEAD")
	if failure != nil {
		return 0, failure
	}
	highest, found := uint64(0), false
	for subject := range strings.SplitSeq(subjects, "\n") {
		matched := pattern.FindStringSubmatch(subject)
		if matched == nil {
			continue
		}
		number, failure := strconv.ParseUint(matched[1], 10, 64)
		if failure != nil {
			continue
		}
		if !found || number > highest {
			highest, found = number, true
		}
	}
	if !found {
		return 0, errors.New("HEAD's first-parent history holds no merged pull request, so there is no number to release")
	}
	return highest, nil
}

// Planned is the version a release would publish, and whether it may.
type Planned struct {
	Version string
	Number  uint64
	// Highest is the series' newest release tagged anywhere in the repository, empty Tag when there is none.
	Highest Released
	// Higher says the version is higher than Highest, and no tag names it yet, so it may be released. When it isn't,
	// Reason says why.
	Higher bool
	Reason string
	// Tagged is the commit the version's own tag names, an annotated tag peeled to it, empty when no tag names the
	// version. A release on that commit stopped before it finished, which a run of it finishes (Finishes).
	Tagged string
}

// Finishes says the version's own tag names commit and no release higher is tagged: a release of commit that stopped
// after its tag was made, which a run of the same version on that commit finishes rather than refuses.
func (planned Planned) Finishes(commit string) bool {
	return planned.Tagged != "" && planned.Tagged == commit && planned.Highest.Number <= planned.Number
}

// PlanVersion is the version a release of the checkout would publish: the series and the highest merged pull request
// number, or the number handed in for NumberedByRunner, held against every release the repository tags. A version no
// higher than the newest release's, or one already tagged, is planned with Higher false and its reason.
func PlanVersion(git Git, versioning Versioning, handed string) (Planned, error) {
	if failure := versioning.check(); failure != nil {
		return Planned{}, failure
	}
	var number uint64
	switch versioning.Numbered {
	case NumberedByPullRequest:
		if handed != "" {
			return Planned{}, fmt.Errorf("a release numbered by %s is numbered from git, and was handed %q", NumberedByPullRequest, handed)
		}
		highest, failure := HighestMergedPullRequest(git, versioning.mergeSubject())
		if failure != nil {
			return Planned{}, failure
		}
		number = highest
	case NumberedByRunner:
		if !numberPattern.MatchString(handed) {
			return Planned{}, fmt.Errorf("a release numbered by its runner is handed a number, digits with no leading zero, and was handed %q", handed)
		}
		parsed, failure := strconv.ParseUint(handed, 10, 64)
		if failure != nil {
			return Planned{}, fmt.Errorf("the number %q doesn't fit: %w", handed, failure)
		}
		number = parsed
	}
	return planNumber(git, versioning, number)
}

// planNumber holds the series' release numbered number against every release the repository tags, and reads the
// commit its own tag names when there is one.
func planNumber(git Git, versioning Versioning, number uint64) (Planned, error) {
	planned := Planned{Version: versioning.Version(number), Number: number, Higher: true}
	releases, failure := Releases(git, versioning)
	if failure != nil {
		return Planned{}, failure
	}
	if len(releases) > 0 {
		planned.Highest = releases[0]
	}
	tagged, failure := gitOutput(git, "for-each-ref", "--format="+releaseTagFormat, "refs/tags/"+versioning.Tag(planned.Version))
	if failure != nil {
		return Planned{}, failure
	}
	// The pattern names one tag, so one line answers; its last field is the commit, as Releases reads it.
	if fields := strings.Fields(tagged); len(fields) >= 2 {
		planned.Tagged = fields[len(fields)-1]
	}
	switch {
	case planned.Highest.Tag != "" && number < planned.Highest.Number:
		planned.Higher = false
		planned.Reason = fmt.Sprintf("%s is no higher than the newest release, %s", planned.Version, planned.Highest.Tag)
	case planned.Tagged != "":
		planned.Higher = false
		planned.Reason = fmt.Sprintf("the tag %s exists already, so %s is released once and not again", versioning.Tag(planned.Version), planned.Version)
	case planned.Highest.Tag != "" && number <= planned.Highest.Number:
		planned.Higher = false
		planned.Reason = fmt.Sprintf("%s is no higher than the newest release, %s", planned.Version, planned.Highest.Tag)
	}
	return planned, nil
}
