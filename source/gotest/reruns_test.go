package gotest

import (
	"encoding/json"
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/system-inc/steward-go/source/tree"
)

// recordedBinaries is what `go list -e -test -export -deps -f <testBinariesFormat> ./...` printed under go 1.27.4 for
// the module of recordedBothRan, with the module's root and the toolchain's spelled as @MODULE@ and @GOROOT@. Of the
// standard library's packages three are kept, and every list of what a package is built from is cut to the packages
// kept. Each package is listed, then each test variant `x [x.test]` and its test main `x.test`; alpha is built from
// nothing, so its line ends on the tab before an empty list.
const recordedBinaries = "example.com/fixture/alpha\tcGyz19ieTCr26a-AQOdC/ApZdpyCwa07_5z28xymG\t@MODULE@/alpha\t\n" +
	"example.com/fixture/beta\tLbo7WrRmAVCCQ3tJS5Hb/AIyRo1xjOnU7Iym8WCYH\t@MODULE@/beta\texample.com/fixture/alpha\n" +
	"errors\tMJ9uaEpFs81VNkNh7vJG/lxWuSt70W5HYXFA6qXVk\t@GOROOT@/src/errors\t\n" +
	"os\tBnXCYzPktm_z7QqD1kPE/qSDL6Xfp47ZJMtsKTefY\t@GOROOT@/src/os\terrors\n" +
	"testing\ti6bJulX5UeWncgPKgipQ/wHrhNsZj7iFZA-dBlLKE\t@GOROOT@/src/testing\terrors|os\n" +
	"example.com/fixture/alpha [example.com/fixture/alpha.test]\tM-aAl28jrJeB6AUSCvlL/yRcIbHRMK_0IPKwgoSMz\t" +
	"@MODULE@/alpha\terrors|os|testing\n" +
	"example.com/fixture/alpha.test\t8gkB43KjY68yhUsqo4xv/AtMHeeD0jPfaaRCsOFXq\t@MODULE@/alpha\t" +
	"errors|example.com/fixture/alpha [example.com/fixture/alpha.test]|os|testing\n" +
	"example.com/fixture/beta [example.com/fixture/beta.test]\tkOw24uFuvZGK3w-VIblu/VWiyxwppKwgRi5NQQPYw\t" +
	"@MODULE@/beta\terrors|example.com/fixture/alpha|os|testing\n" +
	"example.com/fixture/beta.test\tWaMNnneXc3BMEyadrZeR/Y6uYyk3-Ofl_xOfX0Jdu\t@MODULE@/beta\t" +
	"errors|example.com/fixture/alpha|example.com/fixture/beta [example.com/fixture/beta.test]|os|testing\n"

// The fingerprints the scheme gives recordedBinaries' test mains: alpha's, beta's, and beta's again once alpha's own
// package has another build id, which beta is built from and alpha's test main isn't, since it is built from alpha's
// test variant. They are fixed points, each computed by the code this package's was taken from, since a fingerprint
// a project kept and this package computes otherwise reads as a binary changed, once, for every test.
const (
	alphaFingerprint          = "acf2bdbd57a4ccd1d2acbd9ac15907326a7c5becc409cb1a581e28b1b69b9ed3"
	betaFingerprint           = "506cd7de5ef8dd4fb93086ed198061fb6ef90d64bac12611f92bcb5de8bd7343"
	betaAlphaMovedFingerprint = "e6d36f298222fb29df684421c25652b38cb81dc1eea9af6f5b5ae4b042369843"
)

// alphaRebuilt is recordedBinaries with alpha's own package built anew, under another build id.
var alphaRebuilt = strings.Replace(recordedBinaries, "cGyz19ieTCr26a-AQOdC/ApZdpyCwa07_5z28xymG", "changed-build-id", 1)

// listingGo is a Go that starts nothing: it answers a go list with listing, or raceListing when its arguments hold
// -race, each with @MODULE@ spelled as module, or with failure, or raceFailure under -race, when set, and notes every
// call's arguments.
type listingGo struct {
	module      string
	listing     string
	raceListing string
	failure     error
	raceFailure error
	mutex       sync.Mutex
	calls       []string
}

func (fake *listingGo) run(directory string, arguments ...string) (string, error) {
	fake.mutex.Lock()
	defer fake.mutex.Unlock()
	fake.calls = append(fake.calls, filepath.ToSlash(directory)+": "+strings.Join(arguments, " "))
	listing, failure := fake.listing, fake.failure
	if slices.Contains(arguments, "-race") {
		listing, failure = fake.raceListing, fake.raceFailure
	}
	if failure != nil {
		return "", failure
	}
	return strings.ReplaceAll(listing, "@MODULE@", fake.module), nil
}

// TestTestBinariesFingerprintsEachTestMain asks go list for the test binaries with its flags in place, before the
// format and the packages, and answers each tested package's fingerprint, pinned, and each package's directory, the
// test variants' and test mains' left out. A fingerprint moves when a package the test main is built from has another
// build id, and only that test main's. A listing that fails is an error naming it.
func TestTestBinariesFingerprintsEachTestMain(t *testing.T) {
	t.Parallel()
	fake := &listingGo{module: "/module", listing: recordedBinaries, raceListing: alphaRebuilt}
	binaries, directories, listError := TestBinaries("/module", fake.run, []string{"./..."})
	if listError != nil {
		t.Fatal(listError)
	}
	want := map[string]string{"example.com/fixture/alpha": alphaFingerprint, "example.com/fixture/beta": betaFingerprint}
	if !maps.Equal(binaries, want) {
		t.Errorf("the fingerprints are %q, want %q", binaries, want)
	}
	wantDirectories := map[string]string{
		"example.com/fixture/alpha":      "/module/alpha",
		"example.com/fixture/beta":       "/module/beta",
		"errors":                         "@GOROOT@/src/errors",
		"os":                             "@GOROOT@/src/os",
		"testing":                        "@GOROOT@/src/testing",
		"example.com/fixture/alpha.test": "/module/alpha",
		"example.com/fixture/beta.test":  "/module/beta",
	}
	if !maps.Equal(directories, wantDirectories) {
		t.Errorf("the directories are %q, want %q", directories, wantDirectories)
	}
	moved, _, movedError := TestBinaries("/module", fake.run, []string{"./alpha", "./beta"}, "-race")
	if movedError != nil {
		t.Fatal(movedError)
	}
	if want := map[string]string{
		"example.com/fixture/alpha": alphaFingerprint,
		"example.com/fixture/beta":  betaAlphaMovedFingerprint,
	}; !maps.Equal(moved, want) {
		t.Errorf("with alpha rebuilt the fingerprints are %q, want %q", moved, want)
	}
	wantCalls := []string{
		"/module: list -e -test -export -deps -f " + testBinariesFormat + " ./...",
		"/module: list -e -test -export -deps -race -f " + testBinariesFormat + " ./alpha ./beta",
	}
	if !slices.Equal(fake.calls, wantCalls) {
		t.Errorf("go was asked %q, want %q", fake.calls, wantCalls)
	}
	failing := &listingGo{failure: errors.New("exit status 1")}
	if _, _, failure := TestBinaries("/module", failing.run, []string{"./..."}); failure == nil ||
		!strings.Contains(failure.Error(), "go list -test -export: exit status 1") {
		t.Errorf("a failed listing answered %v", failure)
	}
}

// TestTheCauseIsChosenInOrder reads each cause in the order it is chosen: no record, a package this run's listing left
// out, which reads no cause rather than a binary changed, a binary new since, a binary changed, and with the binary the last run's, each input that moved joined in its order, the stamp's scheme, the
// paths read, past five of them counted, the paths left off the stamp and the variables; and unexplained when none
// did, a record that names no scheme claiming nothing about it.
func TestTheCauseIsChosenInOrder(t *testing.T) {
	t.Parallel()
	binaries := map[string]string{"x": "same"}
	held := func(record RerunRecord) *RerunRecord {
		record.Binaries = binaries
		return &record
	}
	unexplained := "unexplained: its test binary is the last run's, and no path or variable the record names moved"
	inputs := "its test binary is the last run's, so an input it reads changed: "
	for _, row := range []struct {
		name        string
		binaries    map[string]string
		last        *RerunRecord
		environment []string
		changed     []string
		want        string
	}{
		{"no record", binaries, nil, nil, []string{"a"}, "no record of the last run's test binaries, so no cause is read"},
		{"not listed this run", map[string]string{"y": "same"}, held(RerunRecord{}), nil, []string{"a"},
			"it wasn't listed this run, so no cause is read"},
		{"listed in neither run", map[string]string{"y": "same"}, &RerunRecord{Binaries: map[string]string{"y": "same"}},
			nil, nil, "it wasn't listed this run, so no cause is read"},
		{"a binary new since", binaries, &RerunRecord{Binaries: map[string]string{"y": "same"}}, nil, []string{"a"},
			"its test binary is new since the last run"},
		{"a binary changed", map[string]string{"x": "other"}, held(RerunRecord{Moved: []string{"m"}}), nil,
			[]string{"a"}, "its test binary changed: its own code or a package it imports"},
		{"nothing moved", binaries, held(RerunRecord{Environment: []string{"A 1"}}), []string{"A 1"}, nil, unexplained},
		{"the same scheme", binaries, held(RerunRecord{Stamp: tree.StampScheme}), nil, nil, unexplained},
		{"no scheme recorded", binaries, held(RerunRecord{}), nil, nil, unexplained},
		{"another scheme", binaries, held(RerunRecord{Stamp: "every directory at one time"}), nil, nil,
			inputs + `the tree under test's stamp changed since the last run, from "every directory at one time" to "` +
				tree.StampScheme + `", so the times of the paths it reads moved`},
		{"five paths read", binaries, held(RerunRecord{}), nil, []string{"a", "b", "c", "d", "e"},
			inputs + "it reads a, b, c, d, e, which changed since the last run"},
		{"seven paths read", binaries, held(RerunRecord{}), nil, []string{"a", "b", "c", "d", "e", "f", "g"},
			inputs + "it reads a, b, c, d, e and 2 more, which changed since the last run"},
		{"every input", binaries, held(RerunRecord{
			Stamp: "old", Moved: []string{"moved a.go 1980", "untracked out/"}, Environment: []string{"A 1", "B 2"},
		}), []string{"B 3", "C 4"}, []string{"a"}, inputs + `the tree under test's stamp changed since the last run, from ` +
			`"old" to "` + tree.StampScheme + `", so the times of the paths it reads moved; it reads a, which changed ` +
			"since the last run; the last run's tests left 2 path(s) off the stamp, moved a.go 1980, untracked out/; " +
			"the tests' environment changed since the last run, A, B, C"},
	} {
		if said := CauseOfRerun("x", row.binaries, row.last, row.environment, row.changed); said != row.want {
			t.Errorf("%s: the cause reads %q, want %q", row.name, said, row.want)
		}
	}
}

// TestAChangedVariableIsNamed names each variable whose value moved, appeared or went, in name order, a variable said
// with no value apart from one not said at all.
func TestAChangedVariableIsNamed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		before, after, want []string
	}{
		{nil, nil, []string{}},
		{[]string{"A 1", "B 2"}, []string{"B 2", "A 1"}, []string{}},
		{[]string{"B 2", "A 1"}, []string{"A 2", "C 3", "B 2"}, []string{"A", "C"}},
		{[]string{"A"}, []string{}, []string{"A"}},
		{[]string{"A"}, []string{"A "}, []string{}},
		{[]string{"A value with spaces"}, []string{"A value with  spaces"}, []string{"A"}},
	} {
		if said := changedVariables(row.before, row.after); !slices.Equal(said, row.want) {
			t.Errorf("changedVariables(%q, %q) is %q, want %q", row.before, row.after, said, row.want)
		}
	}
}

// TestExplainRerunsSaysWhyEachRunsPackagesRan reads the recorded runs, both packages in the first and alpha alone in
// the race run after it, against a last record: alpha's plain rerun names the file its own log read, which moved;
// beta's binary is new since; alpha's race run, whose log wasn't kept, reads against the last race binaries, and its
// race binary is the last run's though alpha's own package was rebuilt, since its test main is built from alpha's
// test variant, so it is unexplained. The next record holds this run's binaries, tree, stamp and inputs.
func TestExplainRerunsSaysWhyEachRunsPackagesRan(t *testing.T) {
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
	reads := map[string]map[string][]string{
		"go-build1": {"example.com/fixture/alpha": {logHeaderLine, "open data.txt", "getenv FIXTURE_MODE"}},
	}
	last := &RerunRecord{
		Binaries:     map[string]string{"example.com/fixture/alpha": alphaFingerprint},
		Environment:  []string{"FIXTURE_MODE fast"},
		Tree:         map[string]string{"alpha": "040000 tree a", "alpha/data.txt": "100644 blob one"},
		Stamp:        tree.StampScheme,
		RaceBinaries: map[string]string{"example.com/fixture/alpha": alphaFingerprint},
	}
	objects := map[string]string{"alpha": "040000 tree b", "alpha/data.txt": "100644 blob two"}
	fake := &listingGo{module: treeRoot, listing: recordedBinaries, raceListing: alphaRebuilt}
	report, explainError := ExplainReruns(RerunInputs{
		Tree:         treeRoot,
		Go:           fake.run,
		Packages:     []string{"./..."},
		RacePackages: []string{"./alpha"},
		Runs:         slices.Concat(plain, race),
		Reads:        reads,
		Objects:      objects,
		Last:         last,
		Environment:  []string{"FIXTURE_MODE fast"},
		Moved:        []string{"untracked alpha/out.txt"},
	})
	if explainError != nil {
		t.Fatal(explainError)
	}
	if report.Unread != nil {
		t.Errorf("the report says %v was unread", report.Unread)
	}
	want := []Rerun{
		{Run: 0, Work: "go-build1", Package: "example.com/fixture/alpha", Cause: "its test binary is the last run's, so an input it " +
			"reads changed: it reads alpha/data.txt, which changed since the last run"},
		{Run: 0, Work: "go-build1", Package: "example.com/fixture/beta", Cause: "its test binary is new since the last run",
			LogMissing: "its work directory go-build1 holds none of it"},
		{Run: 1, Work: "go-build2", Package: "example.com/fixture/alpha", Cause: "unexplained: its test binary is the last run's, and no " +
			"path or variable the record names moved", LogMissing: "its work directory go-build2 isn't in the work folder"},
	}
	if !slices.Equal(report.Reruns, want) {
		t.Errorf("the reruns are\n%+v\nwant\n%+v", report.Reruns, want)
	}
	next, encodeError := json.Marshal(report.Next)
	if encodeError != nil {
		t.Fatal(encodeError)
	}
	wantNext := `{"binaries":{"example.com/fixture/alpha":"` + alphaFingerprint + `","example.com/fixture/beta":"` +
		betaFingerprint + `"},"moved":["untracked alpha/out.txt"],"environment":["FIXTURE_MODE fast"],"tree":{"alpha":` +
		`"040000 tree b","alpha/data.txt":"100644 blob two"},"stamp":"` + tree.StampScheme + `","raceBinaries":{` +
		`"example.com/fixture/alpha":"` + alphaFingerprint + `","example.com/fixture/beta":"` +
		betaAlphaMovedFingerprint + `"}}`
	if string(next) != wantNext {
		t.Errorf("the next record is\n%s\nwant\n%s", next, wantNext)
	}
	var reread RerunRecord
	if decodeError := json.Unmarshal(next, &reread); decodeError != nil || !maps.Equal(reread.Tree, objects) {
		t.Errorf("the next record reads back as %+v (%v)", reread, decodeError)
	}
}

// TestExplainRerunsSaysWhatItCouldNotRead answers no report when the plain listing fails, so the caller keeps the last
// record; names no race run's cause when the race listing fails, saying so, nor any run's whose output was read only
// in part; reads a race run against no race binaries of a record that holds none; and names no read without the
// record's tree.
func TestExplainRerunsSaysWhatItCouldNotRead(t *testing.T) {
	t.Parallel()
	treeRoot := resolvedTemporaryDirectory(t)
	plain, _ := SplitRuns([]byte(recordedAlphaRan))
	race, _ := SplitRuns([]byte(recordedAlphaRan))
	race[0].Race = true
	cut := TestRun{Work: "go-build9", Stream: []byte(strings.Repeat("x", outputLineBound+1))}
	inputs := RerunInputs{
		Tree:         treeRoot,
		Packages:     []string{"./..."},
		RacePackages: []string{"./alpha"},
		Runs:         []TestRun{plain[0], race[0], cut},
		Reads:        map[string]map[string][]string{"go-build2": {}},
		Last:         &RerunRecord{Binaries: map[string]string{"example.com/fixture/alpha": alphaFingerprint}},
	}
	failing := &listingGo{failure: errors.New("exit status 1")}
	inputs.Go = failing.run
	if report, failure := ExplainReruns(inputs); failure == nil || report.Reruns != nil || report.Next.Binaries != nil {
		t.Errorf("a failed plain listing answered %+v (%v), want no report and why", report, failure)
	}
	raceFailing := &listingGo{module: treeRoot, listing: recordedBinaries, raceFailure: errors.New("exit status 2")}
	inputs.Go = raceFailing.run
	report, explainError := ExplainReruns(inputs)
	if explainError != nil {
		t.Fatal(explainError)
	}
	unread := ""
	if report.Unread != nil {
		unread = report.Unread.Error()
	}
	for _, said := range []string{"the race binaries weren't listed, so no race run names a cause", "exit status 2",
		"run 2's output was read only in part, so it names no cause"} {
		if !strings.Contains(unread, said) {
			t.Errorf("the report's unread %q doesn't say %q", unread, said)
		}
	}
	want := []Rerun{{Run: 0, Work: "go-build2", Package: "example.com/fixture/alpha", Cause: "unexplained: its test binary is the last " +
		"run's, and no path or variable the record names moved", LogMissing: "its work directory go-build2 holds none of it"}}
	if !slices.Equal(report.Reruns, want) {
		t.Errorf("the reruns are %+v, want %+v", report.Reruns, want)
	}
	if report.Next.RaceBinaries != nil || report.Next.Stamp != tree.StampScheme {
		t.Errorf("the next record holds race binaries %q and stamp %q", report.Next.RaceBinaries, report.Next.Stamp)
	}
	listing := &listingGo{module: treeRoot, listing: recordedBinaries, raceListing: recordedBinaries}
	inputs.Go = listing.run
	inputs.Runs = []TestRun{race[0]}
	raced, racedError := ExplainReruns(inputs)
	if racedError != nil {
		t.Fatal(racedError)
	}
	if len(raced.Reruns) != 1 || !strings.HasPrefix(raced.Reruns[0].Cause, "no record of the last run's") {
		t.Errorf("a race run against a record with no race binaries reads %+v", raced.Reruns)
	}
}
