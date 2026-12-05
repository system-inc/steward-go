package gotest

import (
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// recordedBothRan is what `go test -json -work ./...` printed under go 1.27.4 for a module of two packages, alpha and
// beta, the first time it ran, so both ran; recordedAlphaRan is what it printed after a file only alpha's test reads
// changed, so alpha ran and beta replayed. Each event's time is cut, and each work directory respelled under /tmp.
const (
	recordedBothRan = `{"ImportPath":"","Action":"build-output","Output":"WORK=/tmp/go-build1\n"}
{"Action":"start","Package":"example.com/fixture/alpha"}
{"Action":"start","Package":"example.com/fixture/beta"}
{"Action":"run","Package":"example.com/fixture/alpha","Test":"TestAlpha"}
{"Action":"output","Package":"example.com/fixture/alpha","Test":"TestAlpha","Output":"=== RUN   TestAlpha\n","OutputType":"frame"}
{"Action":"output","Package":"example.com/fixture/alpha","Test":"TestAlpha","Output":"--- PASS: TestAlpha (0.00s)\n","OutputType":"frame"}
{"Action":"pass","Package":"example.com/fixture/alpha","Test":"TestAlpha","Elapsed":0}
{"Action":"output","Package":"example.com/fixture/alpha","Output":"PASS\n","OutputType":"frame"}
{"Action":"run","Package":"example.com/fixture/beta","Test":"TestBeta"}
{"Action":"output","Package":"example.com/fixture/beta","Test":"TestBeta","Output":"=== RUN   TestBeta\n","OutputType":"frame"}
{"Action":"output","Package":"example.com/fixture/beta","Test":"TestBeta","Output":"--- PASS: TestBeta (0.00s)\n","OutputType":"frame"}
{"Action":"pass","Package":"example.com/fixture/beta","Test":"TestBeta","Elapsed":0}
{"Action":"output","Package":"example.com/fixture/beta","Output":"PASS\n","OutputType":"frame"}
{"Action":"output","Package":"example.com/fixture/alpha","Output":"ok  \texample.com/fixture/alpha\t0.104s\n"}
{"Action":"output","Package":"example.com/fixture/beta","Output":"ok  \texample.com/fixture/beta\t0.105s\n"}
{"Action":"pass","Package":"example.com/fixture/alpha","Elapsed":0.106}
{"Action":"pass","Package":"example.com/fixture/beta","Elapsed":0.107}
`
	recordedAlphaRan = `{"ImportPath":"","Action":"build-output","Output":"WORK=/tmp/go-build2\n"}
{"Action":"start","Package":"example.com/fixture/alpha"}
{"Action":"start","Package":"example.com/fixture/beta"}
{"Action":"run","Package":"example.com/fixture/beta","Test":"TestBeta"}
{"Action":"output","Package":"example.com/fixture/beta","Test":"TestBeta","Output":"=== RUN   TestBeta\n","OutputType":"frame"}
{"Action":"output","Package":"example.com/fixture/beta","Test":"TestBeta","Output":"--- PASS: TestBeta (0.00s)\n","OutputType":"frame"}
{"Action":"pass","Package":"example.com/fixture/beta","Test":"TestBeta","Elapsed":0}
{"Action":"output","Package":"example.com/fixture/beta","Output":"PASS\n","OutputType":"frame"}
{"Action":"output","Package":"example.com/fixture/beta","Output":"ok  \texample.com/fixture/beta\t(cached)\n"}
{"Action":"pass","Package":"example.com/fixture/beta","Elapsed":0.001}
{"Action":"run","Package":"example.com/fixture/alpha","Test":"TestAlpha"}
{"Action":"output","Package":"example.com/fixture/alpha","Test":"TestAlpha","Output":"=== RUN   TestAlpha\n","OutputType":"frame"}
{"Action":"output","Package":"example.com/fixture/alpha","Test":"TestAlpha","Output":"--- PASS: TestAlpha (0.00s)\n","OutputType":"frame"}
{"Action":"pass","Package":"example.com/fixture/alpha","Test":"TestAlpha","Elapsed":0}
{"Action":"output","Package":"example.com/fixture/alpha","Output":"PASS\n","OutputType":"frame"}
{"Action":"output","Package":"example.com/fixture/alpha","Output":"ok  \texample.com/fixture/alpha\t0.066s\n"}
{"Action":"pass","Package":"example.com/fixture/alpha","Elapsed":0.067}
`
)

// recordedTestLog is the test log go test kept for alpha in recordedAlphaRan's work directory, and
// recordedLinkConfiguration the line of the importcfg.link beside it that names the test main, its build cache
// respelled under /cache.
const (
	recordedTestLog           = "# test log\nopen data.txt\ngetenv FIXTURE_MODE\n"
	recordedLinkConfiguration = "packagefile example.com/fixture/alpha.test=/cache/51/518206bb-d\n" +
		"packagefile os=/cache/0a/0a1b-d\n"
)

// workLine is the build-output event go test -json -work writes for the work directory work.
func workLine(work string) string {
	return `{"ImportPath":"","Action":"build-output","Output":"WORK=` + work + `\n"}` + "\n"
}

// TestSplitRunsCutsAtEachWorkDirectory cuts two go tests printed one after another into two runs at the second's
// work directory, each run keyed by its work directory's last element and holding its own lines, its work line left
// out. Lines before the first work line are the first run's, an output with none is one run naming none, an output
// whose go test named its work directory without -json events is no work line, and a line longer than the reader
// takes returns the runs before it and why.
func TestSplitRunsCutsAtEachWorkDirectory(t *testing.T) {
	t.Parallel()
	runs, splitError := SplitRuns([]byte(recordedBothRan + recordedAlphaRan))
	if splitError != nil {
		t.Fatal(splitError)
	}
	if len(runs) != 2 {
		t.Fatalf("two go tests split into %d runs: %+v", len(runs), runs)
	}
	for index, want := range []struct{ work, stream string }{
		{"go-build1", strings.TrimPrefix(recordedBothRan, workLine("/tmp/go-build1"))},
		{"go-build2", strings.TrimPrefix(recordedAlphaRan, workLine("/tmp/go-build2"))},
	} {
		if runs[index].Work != want.work || string(runs[index].Stream) != want.stream || runs[index].Race {
			t.Errorf("run %d is %q with %d bytes, want %q with %d bytes", index, runs[index].Work,
				len(runs[index].Stream), want.work, len(want.stream))
		}
	}
	before, beforeError := SplitRuns([]byte("a line first\n" + workLine("/tmp/w1") + "inside\n" + workLine("/tmp/w2")))
	if beforeError != nil {
		t.Fatal(beforeError)
	}
	if len(before) != 2 || before[0].Work != "w1" || string(before[0].Stream) != "a line first\ninside\n" ||
		before[1].Work != "w2" || len(before[1].Stream) != 0 {
		t.Errorf("lines before the first work line split as %+v", before)
	}
	for _, output := range []string{"", "WORK=/tmp/w1\n{\"Action\":\"output\",\"Output\":\"WORK=/tmp/w2\\n\"}\n"} {
		none, noneError := SplitRuns([]byte(output))
		if noneError != nil || len(none) != 1 || none[0].Work != "" || string(none[0].Stream) != output {
			t.Errorf("%q split as %+v (%v), want one run naming no work directory", output, none, noneError)
		}
	}
	overlong := workLine("/tmp/w1") + "kept\n" + workLine("/tmp/w2") + strings.Repeat("x", outputLineBound+1) + "\n"
	cut, cutError := SplitRuns([]byte(overlong))
	if cutError == nil || len(cut) != 2 || cut[0].Work != "w1" || string(cut[0].Stream) != "kept\n" {
		t.Errorf("an overlong line split as %d runs (%v), want the runs before it and why", len(cut), cutError)
	}
}

// TestRanPackagesNamesWhatDidNotReplay names each package a stream ended without its package output saying
// `(cached)`, in name order: both packages of the first recorded run, alpha alone of the second. A cached line with a
// note after it replays, a test's own output saying `(cached)` doesn't, a package that failed ran, one that never
// ended isn't named, and a line longer than the reader takes is no answer.
func TestRanPackagesNamesWhatDidNotReplay(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		stream string
		want   []string
	}{
		"both ran":   {recordedBothRan, []string{"example.com/fixture/alpha", "example.com/fixture/beta"}},
		"alpha ran":  {recordedAlphaRan, []string{"example.com/fixture/alpha"}},
		"no package": {"", []string{}},
		"cached with a note": {`{"Action":"output","Package":"x","Output":"ok  \tx\t(cached) [no tests to run]\n"}` +
			"\n" + `{"Action":"pass","Package":"x"}`, []string{}},
		"a test says cached": {`{"Action":"output","Package":"x","Test":"T","Output":"(cached)\n"}` + "\n" +
			`{"Action":"pass","Package":"x"}`, []string{"x"}},
		"failed": {`{"Action":"output","Package":"x","Output":"FAIL\tx\t0.1s\n"}` + "\n" +
			`{"Action":"fail","Package":"x"}`, []string{"x"}},
		"never ended": {`{"Action":"start","Package":"x"}`, []string{}},
	} {
		ran, ranError := RanPackages([]byte(row.stream))
		if ranError != nil || !slices.Equal(ran, row.want) {
			t.Errorf("%s: ran %q (%v), want %q", name, ran, ranError, row.want)
		}
	}
	if ran, ranError := RanPackages([]byte(strings.Repeat("x", outputLineBound+1))); ranError == nil || ran != nil {
		t.Errorf("an overlong line read as %q (%v), want no answer and why", ran, ranError)
	}
}

// TestTheTestLogsAreReadByTheirWorkDirectory reads each go test's logs by the work directory it kept, each by the
// package its link names as `<import path>.test`, a race binary's as a plain one's, so two runs of one package are two
// logs. A log under a name the caller hands is read beside testlog.txt, a work directory whose tests all replayed is
// there holding none, a log whose link names no test main isn't read, and a folder that isn't there reads as none.
func TestTheTestLogsAreReadByTheirWorkDirectory(t *testing.T) {
	t.Parallel()
	folder := t.TempDir()
	for directory, configuration := range map[string]string{
		"go-build1/b001": recordedLinkConfiguration,
		"go-build2/b073": "packagefile example.com/fixture/alpha.test=/x\npackagefile runtime/race=/z\n",
		"go-build4/b002": "packagefile example.com/fixture/beta=/x\n",
	} {
		makeDirectories(t, filepath.Join(folder, directory))
		writeFile(t, filepath.Join(folder, directory, "importcfg.link"), configuration)
		writeFile(t, filepath.Join(folder, directory, "testlog.txt"), recordedTestLog+"open "+directory+"\n")
	}
	makeDirectories(t, filepath.Join(folder, "go-build3", "b001"), filepath.Join(folder, "go-build5", "b001"))
	writeFile(t, filepath.Join(folder, "go-build3", "b001", "importcfg.link"),
		"packagefile example.com/fixture/alpha.test=/x\n")
	writeFile(t, filepath.Join(folder, "go-build5", "b001", "importcfg.link"),
		"packagefile example.com/fixture/beta.test=/x\n")
	writeFile(t, filepath.Join(folder, "go-build5", "b001", "wrapped-testlog.txt"), "# test log\nstat beta.go\n")
	reads, readsError := TestReads(folder, "wrapped-testlog.txt")
	if readsError != nil {
		t.Fatal(readsError)
	}
	want := map[string]map[string][]string{
		"go-build1": {"example.com/fixture/alpha": {"# test log", "open data.txt", "getenv FIXTURE_MODE",
			"open go-build1/b001"}},
		"go-build2": {"example.com/fixture/alpha": {"# test log", "open data.txt", "getenv FIXTURE_MODE",
			"open go-build2/b073"}},
		"go-build3": {},
		"go-build4": {},
		"go-build5": {"example.com/fixture/beta": {"# test log", "stat beta.go"}},
	}
	if !maps.EqualFunc(reads, want, func(got map[string][]string, wanted map[string][]string) bool {
		return maps.EqualFunc(got, wanted, slices.Equal)
	}) {
		t.Errorf("the reads are %q, want %q", reads, want)
	}
	if missing, missingError := TestReads(filepath.Join(folder, "missing")); missingError != nil || len(missing) != 0 {
		t.Errorf("a folder that isn't there reads as %q (%v), want none", missing, missingError)
	}
}

// TestJoinedLogsJoinsAPackagesLogsInRunOrder joins each package's logs from the runs it is handed, in their order,
// and reads nothing of a run it isn't handed.
func TestJoinedLogsJoinsAPackagesLogsInRunOrder(t *testing.T) {
	t.Parallel()
	reads := map[string]map[string][]string{
		"w1": {"a": {"# test log", "open one"}},
		"w2": {"a": {"# test log", "open two"}, "b": {"# test log", "stat b"}},
		"w3": {"a": {"# test log", "open three"}},
	}
	logs := JoinedLogs([]TestRun{{Work: "w2"}, {Work: "w1"}, {Work: "missing"}}, reads)
	want := map[string][]string{
		"a": {"# test log", "open two", "# test log", "open one"},
		"b": {"# test log", "stat b"},
	}
	if !maps.EqualFunc(logs, want, slices.Equal) {
		t.Errorf("the joined logs are %q, want %q", logs, want)
	}
}

// TestALogsAbsenceIsSaidByWhy says why a run's logs aren't there, the folder unread, no work directory named or one
// not moved into the folder, and nothing when they are.
func TestALogsAbsenceIsSaidByWhy(t *testing.T) {
	t.Parallel()
	reads := map[string]map[string][]string{"w1": {}}
	for _, row := range []struct {
		reads map[string]map[string][]string
		work  string
		want  string
	}{
		{nil, "w1", "the tests' work folder wasn't read"},
		{reads, "", "its go test named no work directory"},
		{reads, "w2", "its work directory w2 isn't in the work folder"},
		{reads, "w1", ""},
	} {
		if said := logsMissing(row.reads, row.work); said != row.want {
			t.Errorf("logsMissing(%v, %q) is %q, want %q", row.reads, row.work, said, row.want)
		}
	}
	rerun := Rerun{Cause: "its test binary changed: its own code or a package it imports"}
	if rerun.Why() != rerun.Cause {
		t.Errorf("a rerun whose log was found says %q", rerun.Why())
	}
	rerun.LogMissing = "its go test named no work directory"
	if want := "its test log wasn't found, so no read is named (its go test named no work directory); " +
		rerun.Cause; rerun.Why() != want {
		t.Errorf("a rerun whose log wasn't found says %q, want %q", rerun.Why(), want)
	}
}
