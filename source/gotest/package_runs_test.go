package gotest

import (
	"slices"
	"strings"
	"testing"

	"github.com/system-inc/steward-go/source/tree"
)

// recordedRun is the recorded go test in file, whole, as one run, marked race when it ran under -race.
func recordedRun(t *testing.T, file string, race bool) TestRun {
	t.Helper()
	contents, readError := recordedStreams.ReadFile("testdata/test_streams/" + file)
	if readError != nil {
		t.Fatalf("reading the recorded %s: %v", file, readError)
	}
	return TestRun{Stream: contents, Race: race}
}

// TestReadPackageRunsReadsEachPackageFreshOrReplayed reads the recorded go tests run by run, and in a run by import
// path: plain.jsonl's alpha, which passed, and beta, which failed, ran fresh, and empty, which has no test files, isn't
// a package run; cached.jsonl's alpha replayed, plain or under -race; race.jsonl's racy ran fresh under -race; a build
// failure ran fresh; and plain.jsonl cut short in alpha's end gives beta alone, which ended before the cut. With no
// rerun report every fresh package is not explained, and a replayed one has no reason.
func TestReadPackageRunsReadsEachPackageFreshOrReplayed(t *testing.T) {
	t.Parallel()
	plain := recordedRun(t, "plain.jsonl", false)
	lines := strings.SplitAfter(string(plain.Stream), "\n")
	alphaEnd := slices.IndexFunc(lines, func(line string) bool {
		return strings.Contains(line, `"Action":"pass","Package":"example.com/fixture/alpha","Elapsed"`)
	})
	if alphaEnd < 0 {
		t.Fatal("plain.jsonl holds no end of alpha's")
	}
	cut := TestRun{Stream: []byte(strings.Join(lines[:alphaEnd], "") + lines[alphaEnd][:len(lines[alphaEnd])/2])}
	runs := []TestRun{
		plain,
		recordedRun(t, "cached.jsonl", false),
		recordedRun(t, "race.jsonl", true),
		recordedRun(t, "cached.jsonl", true),
		recordedRun(t, "broken.jsonl", false),
		cut,
	}
	packageRuns, readError := ReadPackageRuns(runs, nil)
	if readError != nil {
		t.Fatal(readError)
	}
	want := []PackageRun{
		{Run: 0, Package: alphaPackage, Reason: ReasonNotExplained},
		{Run: 0, Package: betaPackage, Reason: ReasonNotExplained},
		{Run: 1, Package: alphaPackage, Replayed: true},
		{Run: 2, Package: racyPackage, Race: true, Reason: ReasonNotExplained},
		{Run: 3, Package: alphaPackage, Race: true, Replayed: true},
		{Run: 4, Package: fixtureModule + "/broken", Reason: ReasonNotExplained},
		{Run: 5, Package: betaPackage, Reason: ReasonNotExplained},
	}
	if !slices.Equal(packageRuns, want) {
		t.Errorf("the package runs are\n%+v\nwant\n%+v", packageRuns, want)
	}
}

// TestReadPackageRunsSaysARunReadOnlyInPart counts none of a run whose line passed the reader's bound, says so, and
// still reads every other run.
func TestReadPackageRunsSaysARunReadOnlyInPart(t *testing.T) {
	t.Parallel()
	runs := []TestRun{{Stream: []byte(strings.Repeat("x", outputLineBound+1))}, recordedRun(t, "cached.jsonl", false)}
	packageRuns, readError := ReadPackageRuns(runs, nil)
	want := []PackageRun{{Run: 1, Package: alphaPackage, Replayed: true}}
	if readError == nil || !strings.Contains(readError.Error(), "run 0's output was read only in part") ||
		!slices.Equal(packageRuns, want) {
		t.Errorf("an overlong run read as %+v (%v), want %+v and why run 0 wasn't counted", packageRuns, readError, want)
	}
}

// TestAFreshPackagesReasonIsItsWhyLine reads each fresh package's reason from ExplainReruns' answer for the same runs:
// alpha, whose test log was kept, gets its why-line; beta, whose log wasn't, gets its cause, since a binary new since
// the last run reads no log; and alpha's race run, whose log wasn't kept and whose cause is past its binary, says no
// test log rather than the variable its cause can only name as a candidate. A replayed package has no reason. A rerun
// naming another work directory than its run's, as from runs handed in another order, explains nothing, and a binary
// changed is read whole without its log.
func TestAFreshPackagesReasonIsItsWhyLine(t *testing.T) {
	t.Parallel()
	treeRoot := resolvedTemporaryDirectory(t)
	plain, splitError := SplitRuns([]byte(recordedBothRan))
	if splitError != nil {
		t.Fatal(splitError)
	}
	race, raceSplitError := SplitRuns([]byte(recordedAlphaRan))
	if raceSplitError != nil {
		t.Fatal(raceSplitError)
	}
	race[0].Race = true
	runs := slices.Concat(plain, race)
	fake := &listingGo{module: treeRoot, listing: recordedBinaries, raceListing: alphaRebuilt}
	rerunReport, explainError := ExplainReruns(RerunInputs{
		Tree:         treeRoot,
		Go:           fake.run,
		Packages:     []string{"./..."},
		RacePackages: []string{"./alpha"},
		Runs:         runs,
		Reads: map[string]map[string][]string{
			"go-build1": {alphaPackage: {LogHeaderLine, "open data.txt", "getenv FIXTURE_MODE"}},
		},
		Objects: map[string]string{"alpha": "040000 tree b", "alpha/data.txt": "100644 blob two"},
		Last: &RerunRecord{
			Binaries:     map[string]string{alphaPackage: alphaFingerprint},
			Environment:  []string{"FIXTURE_MODE fast"},
			Tree:         map[string]string{"alpha": "040000 tree a", "alpha/data.txt": "100644 blob one"},
			Stamp:        tree.StampScheme,
			RaceBinaries: map[string]string{alphaPackage: alphaFingerprint},
		},
		Environment: []string{"FIXTURE_MODE fast", "UNREAD_SETTING on"},
	})
	if explainError != nil {
		t.Fatal(explainError)
	}
	packageRuns, readError := ReadPackageRuns(runs, &rerunReport)
	if readError != nil {
		t.Fatal(readError)
	}
	want := []PackageRun{
		{Run: 0, Package: alphaPackage, Reason: "its test binary is the last run's, so an input it reads changed: it " +
			"reads alpha/data.txt, which changed since the last run"},
		{Run: 0, Package: betaPackage, Reason: "its test binary is new since the last run"},
		{Run: 1, Package: alphaPackage, Race: true, Reason: ReasonNoTestLog},
		{Run: 1, Package: betaPackage, Race: true, Replayed: true},
	}
	if !slices.Equal(packageRuns, want) {
		t.Errorf("the package runs are\n%+v\nwant\n%+v", packageRuns, want)
	}

	handed := &RerunReport{Reruns: []Rerun{
		{Run: 0, Work: "go-build2", Package: alphaPackage, Cause: causeBinaryNew},
		{Run: 0, Work: "go-build1", Package: betaPackage, Cause: causeBinaryChanged, LogMissing: "it wasn't kept"},
	}}
	handedRuns, handedError := ReadPackageRuns(plain, handed)
	wantHanded := []PackageRun{
		{Run: 0, Package: alphaPackage, Reason: ReasonNotExplained},
		{Run: 0, Package: betaPackage, Reason: causeBinaryChanged},
	}
	if handedError != nil || !slices.Equal(handedRuns, wantHanded) {
		t.Errorf("the handed reruns read as\n%+v (%v)\nwant\n%+v", handedRuns, handedError, wantHanded)
	}
}
