package release

import (
	"regexp"
	"slices"
	"strings"
	"testing"
)

// seriesVersioning is the series 0.2, numbered by pull request, tagged behind the default prefix.
var seriesVersioning = Versioning{Series: "0.2", Numbered: NumberedByPullRequest}

// runnerVersioning is the series 0.2, numbered by the number its runner hands in.
var runnerVersioning = Versioning{Series: "0.2", Numbered: NumberedByRunner}

// versionRepository is a repository whose HEAD holds the commits named in history, tagged with tags, and whose
// first-parent history reads subjects.
func versionRepository(history []string, tags []fakeTag, subjects []string) *fakeRepository {
	commits := map[string]fakeTree{}
	for _, commit := range history {
		commits[commit] = fakeTree{files: map[string]string{"go.mod": "module example.com/tool\n"}}
	}
	return &fakeRepository{commits: commits, head: history[0], history: history, subjects: subjects, tags: tags}
}

func TestVersioningNumberReadsOnlyTheSeriesReleases(t *testing.T) {
	number, failure := seriesVersioning.Number("0.2.41")
	if failure != nil || number != 41 {
		t.Errorf("0.2.41 reads as %d, %v, want 41", number, failure)
	}
	if zero, failure := seriesVersioning.Number("0.2.0"); failure != nil || zero != 0 {
		t.Errorf("0.2.0 reads as %d, %v, want 0, since a lone 0 is no leading zero", zero, failure)
	}
	refused := map[string]string{
		"0.3.41":                     "another series",
		"0.20.41":                    "a series that only starts like this one",
		"0.2.041":                    "a leading zero, which would name 0.2.41 a second time",
		"0.2.4x":                     "a number that isn't digits",
		"0.2.":                       "no number",
		"0.2":                        "the series alone",
		"0.2.-1":                     "a sign",
		"0.2.41-rc1":                 "a suffix",
		"0.2.99999999999999999999":   "a number too large for 64 bits",
		"v0.2.41":                    "the tag's prefix",
		" 0.2.41":                    "a leading space",
		"0.2.18446744073709551616":   "one past the largest 64 bit number",
		"0.2.1844674407370955161600": "a number far too large",
	}
	for version, why := range refused {
		if number, failure := seriesVersioning.Number(version); failure == nil {
			t.Errorf("%q reads as %d, want it refused for %s", version, number, why)
		}
	}
	if _, failure := seriesVersioning.Number("0.3.41"); failure == nil || !strings.Contains(failure.Error(), "isn't one of the series 0.2") {
		t.Errorf("another series is refused with %v, want it to name the series", failure)
	}
}

func TestVersioningNamesItsVersionsAndTags(t *testing.T) {
	if got := seriesVersioning.Version(41); got != "0.2.41" {
		t.Errorf("number 41 is version %q, want 0.2.41", got)
	}
	if got := seriesVersioning.Tag("0.2.41"); got != "v0.2.41" {
		t.Errorf("0.2.41 is tagged %q, want v0.2.41 behind the default prefix", got)
	}
	prefixed := Versioning{Series: "1", Numbered: NumberedByRunner, TagPrefix: "tool-"}
	if got := prefixed.Tag(prefixed.Version(7)); got != "tool-1.7" {
		t.Errorf("a prefixed series tags its release 7 %q, want tool-1.7", got)
	}
}

func TestVersioningCheckRefusesWhatCantNameARelease(t *testing.T) {
	for _, series := range []string{"", "0.02", "a.b", "0.2.", ".2", "0..2", "-1", "0.2 "} {
		versioning := Versioning{Series: series, Numbered: NumberedByPullRequest}
		if failure := versioning.check(); failure == nil || !strings.Contains(failure.Error(), "a series is digits joined by dots") {
			t.Errorf("the series %q is checked as %v, want it refused", series, failure)
		}
	}
	for _, numbering := range []Numbering{"", "Weekly", "pullrequest"} {
		versioning := Versioning{Series: "0.2", Numbered: numbering}
		if failure := versioning.check(); failure == nil || !strings.Contains(failure.Error(), "a release is numbered by") {
			t.Errorf("the numbering %q is checked as %v, want it refused", numbering, failure)
		}
	}
	groupless := Versioning{Series: "0.2", Numbered: NumberedByPullRequest, MergeSubject: regexp.MustCompile(`^Merge pull request #[0-9]+ `)}
	if failure := groupless.check(); failure == nil || !strings.Contains(failure.Error(), "holds no group") {
		t.Errorf("a merge subject with no group is checked as %v, want it refused", failure)
	}
	for _, accepted := range []Versioning{
		seriesVersioning,
		runnerVersioning,
		{Series: "0", Numbered: NumberedByRunner},
		{Series: "10.0.3", Numbered: NumberedByPullRequest, MergeSubject: regexp.MustCompile(`\(#([0-9]+)\)$`)},
	} {
		if failure := accepted.check(); failure != nil {
			t.Errorf("%+v is refused with %v, want it accepted", accepted, failure)
		}
	}
}

func TestReleasesKeepsTheSeriesTagsNewestFirst(t *testing.T) {
	commit9, commit10, commit40 := fakeCommitID("nine"), fakeCommitID("ten"), fakeCommitID("forty")
	annotated40 := fakeObject("tag", "v0.2.40")
	repository := versionRepository([]string{commit40, commit10, commit9}, []fakeTag{
		{name: "v0.2.9", commit: commit9},
		{name: "v0.2.40", commit: commit40, annotated: annotated40},
		{name: "v0.2.10", commit: commit10},
		{name: "v0.3.50", commit: commit40},
		{name: "v0.2.5-rc1", commit: commit40},
		{name: "v0.2.07", commit: commit40},
		{name: "v0.20.60", commit: commit40},
		{name: "release-0.2.70", commit: commit40},
	}, nil)
	releases, failure := Releases(repository.git, seriesVersioning)
	if failure != nil {
		t.Fatal(failure)
	}
	// By number, not by text, so 10 is newer than 9; the annotated tag is read as the commit it peels to.
	want := []Released{
		{Tag: "v0.2.40", Number: 40, Commit: commit40},
		{Tag: "v0.2.10", Number: 10, Commit: commit10},
		{Tag: "v0.2.9", Number: 9, Commit: commit9},
	}
	if !slices.Equal(releases, want) {
		t.Errorf("releases\n%+v\nwant\n%+v", releases, want)
	}

	prefixed := Versioning{Series: "0.2", Numbered: NumberedByRunner, TagPrefix: "release-"}
	if releases, failure := Releases(repository.git, prefixed); failure != nil || len(releases) != 1 || releases[0].Tag != "release-0.2.70" {
		t.Errorf("a prefixed series' releases are %+v, %v, want release-0.2.70 alone", releases, failure)
	}

	empty := versionRepository([]string{commit9}, nil, nil)
	if releases, failure := Releases(empty.git, seriesVersioning); failure != nil || len(releases) != 0 {
		t.Errorf("a repository with no tags has releases %+v, %v, want none", releases, failure)
	}

	if _, failure := Releases(repository.git, Versioning{Series: "x", Numbered: NumberedByRunner}); failure == nil {
		t.Error("Releases read a series that can't name a release, want it refused")
	}
}

func TestReleasesCountsATagABranchSharesItsNameWith(t *testing.T) {
	commit3, commit10 := fakeCommitID("three"), fakeCommitID("ten")
	repository := versionRepository([]string{commit10, commit3}, []fakeTag{
		{name: "v0.2.3", commit: commit3},
		{name: "v0.2.10", commit: commit10, annotated: fakeObject("tag", "v0.2.10")},
	}, nil)
	// A branch named like the newest release, which git's short ref name would tell apart as tags/v0.2.10.
	repository.branches = []string{"main", "v0.2.10"}
	releases, failure := Releases(repository.git, seriesVersioning)
	if failure != nil {
		t.Fatal(failure)
	}
	want := []Released{{Tag: "v0.2.10", Number: 10, Commit: commit10}, {Tag: "v0.2.3", Number: 3, Commit: commit3}}
	if !slices.Equal(releases, want) {
		t.Errorf("releases\n%+v\nwant\n%+v", releases, want)
	}
	planned, failure := PlanVersion(repository.git, runnerVersioning, "10")
	if failure != nil {
		t.Fatal(failure)
	}
	if want := "the tag v0.2.10 exists already, so 0.2.10 is released once and not again"; planned.Higher || planned.Reason != want {
		t.Errorf("planned %+v, want not higher because %q", planned, want)
	}
	// Read without the branch's tag, 7 would be higher than v0.2.3 and planned as a release.
	planned, failure = PlanVersion(repository.git, runnerVersioning, "7")
	if failure != nil {
		t.Fatal(failure)
	}
	if want := "0.2.7 is no higher than the newest release, v0.2.10"; planned.Higher || planned.Reason != want {
		t.Errorf("planned %+v, want not higher because %q", planned, want)
	}
}

func TestLastReleaseRefusesAShallowCheckout(t *testing.T) {
	commit := fakeCommitID("released")
	repository := versionRepository([]string{commit}, []fakeTag{{name: "v0.2.1", commit: commit}}, nil)
	repository.shallow = true
	released, passed, failure := LastRelease(repository.git, seriesVersioning)
	if failure == nil || !strings.Contains(failure.Error(), "the checkout is shallow") {
		t.Fatalf("a shallow checkout answers %+v, %v, %v, want it refused", released, passed, failure)
	}
	if released.Tag != "" {
		t.Errorf("a shallow checkout named the release %s", released.Tag)
	}
}

func TestLastReleasePassesOverATagHeadDoesNotHold(t *testing.T) {
	head, released, elsewhere := fakeCommitID("head"), fakeCommitID("released"), fakeCommitID("elsewhere")
	repository := versionRepository([]string{head, released}, []fakeTag{
		{name: "v0.2.40", commit: released},
		{name: "v0.2.41", commit: elsewhere},
		{name: "v0.2.39", commit: head},
	}, nil)
	last, passed, failure := LastRelease(repository.git, seriesVersioning)
	if failure != nil {
		t.Fatal(failure)
	}
	if last.Tag != "v0.2.40" || last.Commit != released {
		t.Errorf("the last release is %+v, want v0.2.40, the newest whose commit HEAD holds", last)
	}
	if want := []string{"v0.2.41 is on no commit of HEAD's history"}; !slices.Equal(passed, want) {
		t.Errorf("passed over %q, want %q", passed, want)
	}
}

func TestLastReleaseWithNoReleaseInTheHistoryIsEmpty(t *testing.T) {
	head := fakeCommitID("head")
	none := versionRepository([]string{head}, nil, nil)
	last, passed, failure := LastRelease(none.git, seriesVersioning)
	if failure != nil || last.Tag != "" || len(passed) != 0 {
		t.Errorf("a repository with no tags answers %+v, %q, %v, want an empty release and nothing passed", last, passed, failure)
	}

	elsewhere := versionRepository([]string{head}, []fakeTag{{name: "v0.2.3", commit: fakeCommitID("elsewhere")}}, nil)
	last, passed, failure = LastRelease(elsewhere.git, seriesVersioning)
	if failure != nil || last.Tag != "" || !slices.Equal(passed, []string{"v0.2.3 is on no commit of HEAD's history"}) {
		t.Errorf("a repository whose only tag is off HEAD's history answers %+v, %q, %v, want an empty release that names the tag it passed", last, passed, failure)
	}
}

func TestLastReleaseFailsWhenGitCantSayWhetherHeadHoldsATag(t *testing.T) {
	head := fakeCommitID("head")
	repository := versionRepository([]string{head}, []fakeTag{{name: "v0.2.3", commit: head}}, nil)
	// merge-base answers 0 or 1; anything else is git failing, which must not read as a no.
	broken := func(input string, arguments ...string) (GitResult, error) {
		if len(arguments) > 0 && arguments[0] == "merge-base" {
			return GitResult{ExitCode: 128, Lines: []string{"fatal: not a valid commit name"}}, nil
		}
		return repository.git(input, arguments...)
	}
	if last, _, failure := LastRelease(broken, seriesVersioning); failure == nil || !strings.Contains(failure.Error(), "fatal: not a valid commit name") {
		t.Errorf("a merge-base that fails answers %+v, %v, want an error quoting git", last, failure)
	}
}

func TestHighestMergedPullRequestReadsOnlyMergeSubjects(t *testing.T) {
	repository := versionRepository([]string{fakeCommitID("head")}, nil, []string{
		"Merge pull request #41 from example/change",
		"an unmerged commit (#99)",
		"Revert \"Merge pull request #500 from example/reverted\"",
		"Merge pull request #140 from example/older-but-higher",
		"Merge branch 'main' into example/other",
		"Merge pull request #7 from example/first",
	})
	highest, failure := HighestMergedPullRequest(repository.git, DefaultMergeSubject)
	if failure != nil || highest != 140 {
		t.Errorf("the highest merged pull request is %d, %v, want 140", highest, failure)
	}
	squashed := regexp.MustCompile(`\(#([0-9]+)\)$`)
	if highest, failure := HighestMergedPullRequest(repository.git, squashed); failure != nil || highest != 99 {
		t.Errorf("by a squash subject the highest is %d, %v, want 99", highest, failure)
	}
}

func TestHighestMergedPullRequestFailsWithNone(t *testing.T) {
	repository := versionRepository([]string{fakeCommitID("head")}, nil, []string{"the first commit", "a commit (#99)"})
	if highest, failure := HighestMergedPullRequest(repository.git, DefaultMergeSubject); failure == nil || !strings.Contains(failure.Error(), "holds no merged pull request") {
		t.Errorf("a history with no merged pull request answers %d, %v, want an error", highest, failure)
	}
}

func TestPlanVersionNumbersByTheHighestMergedPullRequest(t *testing.T) {
	released := fakeCommitID("released")
	repository := versionRepository([]string{fakeCommitID("head"), released}, []fakeTag{{name: "v0.2.40", commit: released}}, []string{
		"Merge pull request #41 from example/change",
		"Merge pull request #40 from example/earlier",
	})
	planned, failure := PlanVersion(repository.git, seriesVersioning, "")
	if failure != nil {
		t.Fatal(failure)
	}
	if planned.Version != "0.2.41" || planned.Number != 41 || !planned.Higher || planned.Reason != "" || planned.Highest.Tag != "v0.2.40" {
		t.Errorf("planned %+v, want 0.2.41, higher than v0.2.40", planned)
	}
	if _, failure := PlanVersion(repository.git, seriesVersioning, "41"); failure == nil || !strings.Contains(failure.Error(), "is numbered from git") {
		t.Errorf("a release numbered by pull request handed a number answers %v, want it refused", failure)
	}
}

func TestPlanVersionTakesTheRunnersNumber(t *testing.T) {
	released := fakeCommitID("released")
	repository := versionRepository([]string{fakeCommitID("head"), released}, []fakeTag{{name: "v0.2.40", commit: released}}, nil)
	planned, failure := PlanVersion(repository.git, runnerVersioning, "1200")
	if failure != nil {
		t.Fatal(failure)
	}
	if planned.Version != "0.2.1200" || !planned.Higher {
		t.Errorf("planned %+v, want 0.2.1200, higher", planned)
	}
	for _, handed := range []string{"", "07", "x", "-1", "41 ", "99999999999999999999"} {
		if planned, failure := PlanVersion(repository.git, runnerVersioning, handed); failure == nil {
			t.Errorf("a release numbered by its runner handed %q plans %+v, want it refused", handed, planned)
		}
	}
}

func TestPlanVersionRefusesAVersionNoHigherThanTheNewest(t *testing.T) {
	released, elsewhere := fakeCommitID("released"), fakeCommitID("elsewhere")
	// The newest tag counts wherever it is, since a version is released once in the whole repository.
	repository := versionRepository([]string{fakeCommitID("head"), released}, []fakeTag{
		{name: "v0.2.30", commit: released},
		{name: "v0.2.40", commit: elsewhere},
	}, nil)
	planned, failure := PlanVersion(repository.git, runnerVersioning, "39")
	if failure != nil {
		t.Fatal(failure)
	}
	if want := "0.2.39 is no higher than the newest release, v0.2.40"; planned.Higher || planned.Reason != want {
		t.Errorf("planned %+v, want not higher because %q", planned, want)
	}
	if planned.Version != "0.2.39" || planned.Highest.Tag != "v0.2.40" {
		t.Errorf("planned %+v, want it to still name 0.2.39 and the newest release", planned)
	}
}

func TestPlanVersionRefusesAVersionAlreadyTagged(t *testing.T) {
	released := fakeCommitID("released")
	repository := versionRepository([]string{fakeCommitID("head"), released}, []fakeTag{{name: "v0.2.40", commit: released}}, nil)
	planned, failure := PlanVersion(repository.git, runnerVersioning, "40")
	if failure != nil {
		t.Fatal(failure)
	}
	if want := "the tag v0.2.40 exists already, so 0.2.40 is released once and not again"; planned.Higher || planned.Reason != want {
		t.Errorf("planned %+v, want not higher because %q", planned, want)
	}
}

func TestPlanVersionWithNoReleaseIsHigher(t *testing.T) {
	repository := versionRepository([]string{fakeCommitID("head")}, nil, nil)
	planned, failure := PlanVersion(repository.git, runnerVersioning, "0")
	if failure != nil {
		t.Fatal(failure)
	}
	if planned.Version != "0.2.0" || !planned.Higher || planned.Highest.Tag != "" {
		t.Errorf("the first release plans %+v, want 0.2.0, higher, with no release before it", planned)
	}
	if _, failure := PlanVersion(repository.git, Versioning{Series: "0.2"}, "1"); failure == nil {
		t.Error("a versioning with no numbering planned a version, want it refused")
	}
}
