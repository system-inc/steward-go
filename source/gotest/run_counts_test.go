package gotest

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/system-inc/steward-go/source/report"
)

// TestRunCountsAreOneLineOfJSON counts a run's fresh and replayed packages, a race run's beside the plain run's, lists
// each fresh one with its reason, and writes it as exactly this line, its time in UTC. A second append keeps the first
// line before it, and a run of no package lists none as an empty list, never null.
func TestRunCountsAreOneLineOfJSON(t *testing.T) {
	t.Parallel()
	ended := time.Date(2026, time.December, 17, 18, 30, 0, 0, time.FixedZone("MST", -7*60*60))
	counts := CountRuns("/lanes/one", "test", ended, []PackageRun{
		{Run: 0, Package: alphaPackage, Reason: causeBinaryChanged},
		{Run: 0, Package: betaPackage, Replayed: true},
		{Run: 1, Package: racyPackage, Race: true, Reason: ReasonNoTestLog},
	})
	want := `{"lane":"/lanes/one","step":"test","time":"2026-12-18T01:30:00Z","fresh":2,"replayed":1,"freshPackages":[` +
		`{"package":"example.com/fixture/alpha","reason":"its test binary changed: its own code or a package it imports"},` +
		`{"package":"example.com/fixture/racy","race":true,"reason":"no test log"}],"freshPast":0}`
	none := CountRuns("/lanes/two", "verify", ended, nil)
	wantNone := `{"lane":"/lanes/two","step":"verify","time":"2026-12-18T01:30:00Z","fresh":0,"replayed":0,` +
		`"freshPackages":[],"freshPast":0}`
	path := filepath.Join(t.TempDir(), "runs.jsonl")
	for _, appended := range []RunCounts{counts, none} {
		if appendError := AppendRunCounts(path, appended); appendError != nil {
			t.Fatal(appendError)
		}
	}
	written, readError := os.ReadFile(path)
	if readError != nil {
		t.Fatal(readError)
	}
	if string(written) != want+"\n"+wantNone+"\n" {
		t.Errorf("the file holds\n%s\nwant\n%s\n%s", written, want, wantNone)
	}
}

// TestRunCountsListAtMostFiftyFreshPackages lists the first fifty fresh packages in the order read and counts the rest,
// while the counts hold every package run, and cuts a reason past report.TextBound characters, saying so.
func TestRunCountsListAtMostFiftyFreshPackages(t *testing.T) {
	t.Parallel()
	packageRuns := []PackageRun{{Package: "replayed/first", Replayed: true}}
	for index := range freshPackagesListed + 3 {
		packageRuns = append(packageRuns, PackageRun{Package: fmt.Sprintf("fresh/%02d", index), Reason: "a reason"})
	}
	packageRuns = append(packageRuns, PackageRun{Package: "replayed/last", Replayed: true})
	packageRuns[1].Reason = strings.Repeat("r", 500)
	counts := CountRuns("/lanes/one", "test", time.Unix(0, 0), packageRuns)
	if counts.Fresh != freshPackagesListed+3 || counts.Replayed != 2 || counts.FreshPast != 3 ||
		len(counts.FreshPackages) != freshPackagesListed {
		t.Fatalf("counted %d fresh, %d replayed, %d listed and %d past, want %d, 2, %d and 3", counts.Fresh,
			counts.Replayed, len(counts.FreshPackages), counts.FreshPast, freshPackagesListed+3, freshPackagesListed)
	}
	if first, last := counts.FreshPackages[0], counts.FreshPackages[freshPackagesListed-1]; first.Package != "fresh/00" ||
		last.Package != fmt.Sprintf("fresh/%02d", freshPackagesListed-1) {
		t.Errorf("listed %s first and %s last, want the first fifty in the order read", first.Package, last.Package)
	}
	if reason := counts.FreshPackages[0].Reason; utf8.RuneCountInString(reason) != report.TextBound ||
		!strings.HasSuffix(reason, "[cut from 500 characters]") {
		t.Errorf("a reason of 500 characters was kept as %q, want it cut to %d, saying so", reason, report.TextBound)
	}
}

// TestRunCountsAppendedAtOnceNeverInterleave has two writers append to one file at once, each line long, and reads
// every line back whole, each writer's every line once.
func TestRunCountsAppendedAtOnceNeverInterleave(t *testing.T) {
	t.Parallel()
	const linesEach = 200
	path := filepath.Join(t.TempDir(), "runs.jsonl")
	packageRuns := []PackageRun{}
	for index := range freshPackagesListed {
		packageRuns = append(packageRuns, PackageRun{Package: fmt.Sprintf("fresh/%02d", index),
			Reason: strings.Repeat("a long reason ", 25)})
	}
	lanes := []string{"/lanes/one", "/lanes/two"}
	appendErrors := make([]error, len(lanes))
	var writers sync.WaitGroup
	for writer, lane := range lanes {
		writers.Go(func() {
			counts := CountRuns(lane, "test", time.Unix(0, 0), packageRuns)
			for range linesEach {
				if appendError := AppendRunCounts(path, counts); appendError != nil {
					appendErrors[writer] = appendError
					return
				}
			}
		})
	}
	writers.Wait()
	for _, appendError := range appendErrors {
		if appendError != nil {
			t.Fatal(appendError)
		}
	}
	written, readError := os.ReadFile(path)
	if readError != nil {
		t.Fatal(readError)
	}
	seen := map[string]int{}
	for line := range strings.SplitSeq(strings.TrimSuffix(string(written), "\n"), "\n") {
		var counts RunCounts
		if decodeError := json.Unmarshal([]byte(line), &counts); decodeError != nil ||
			len(counts.FreshPackages) != freshPackagesListed {
			t.Fatalf("a line isn't one whole: %.200q (%v)", line, decodeError)
		}
		seen[counts.Lane]++
	}
	for _, lane := range lanes {
		if seen[lane] != linesEach {
			t.Errorf("%s appended %d lines, want %d", lane, seen[lane], linesEach)
		}
	}
}
