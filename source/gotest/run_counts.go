package gotest

import (
	"encoding/json"
	"errors"
	"os"
	"time"

	"github.com/system-inc/steward-go/source/report"
)

// freshPackagesListed is how many fresh packages a RunCounts lists by name and reason; the rest are counted in its
// FreshPast, as the report keeps a red package's tests to failedTestsShown and names the rest by count.
const freshPackagesListed = 50

// RunCounts is one line a project's own pool appends for each go test run of a checkout, so how often its tests rerun
// across checkouts can be measured: how many packages go ran fresh and how many it replayed from its test cache, and
// why each fresh one ran. It is plain data with its JSON, one object to a line (AppendRunCounts), bounded so a line
// stays small: at most freshPackagesListed packages listed, each reason at most report.TextBound characters.
type RunCounts struct {
	// Lane is the root of the checkout the tests ran in, as the caller gives it.
	Lane string `json:"lane"`
	// Step is the step or command word the tests ran under, as the caller gives it, such as `test` or `verify`.
	Step string `json:"step"`
	// Time is when the run ended, as the caller gives it, in UTC.
	Time time.Time `json:"time"`
	// Fresh and Replayed count the package runs go ran fresh and replayed (ReadPackageRuns), a race run's beside the
	// plain run's.
	Fresh    int `json:"fresh"`
	Replayed int `json:"replayed"`
	// FreshPackages are the first freshPackagesListed fresh package runs, in the order read, and FreshPast how many
	// fresh ones came after them.
	FreshPackages []FreshPackage `json:"freshPackages"`
	FreshPast     int            `json:"freshPast"`
}

// FreshPackage is one package go ran fresh, as a RunCounts lists it.
type FreshPackage struct {
	// Package is its import path.
	Package string `json:"package"`
	// Race is whether it ran under -race, left out when it didn't.
	Race bool `json:"race,omitempty"`
	// Reason is why it ran (PackageRun.Reason), cut past report.TextBound characters as a report cuts a line.
	Reason string `json:"reason"`
}

// CountRuns is the RunCounts of packageRuns (ReadPackageRuns), one go test run of the checkout at lane under step,
// ended at ended.
func CountRuns(lane string, step string, ended time.Time, packageRuns []PackageRun) RunCounts {
	counts := RunCounts{Lane: lane, Step: step, Time: ended.UTC(), FreshPackages: []FreshPackage{}}
	for _, packageRun := range packageRuns {
		if packageRun.Replayed {
			counts.Replayed++
			continue
		}
		counts.Fresh++
		if len(counts.FreshPackages) == freshPackagesListed {
			counts.FreshPast++
			continue
		}
		// FailureLines cuts each line it holds past report.TextBound, saying so, and one line is held whole.
		counts.FreshPackages = append(counts.FreshPackages, FreshPackage{Package: packageRun.Package,
			Race: packageRun.Race, Reason: report.FailureLines([]string{packageRun.Reason})[0]})
	}
	return counts
}

// AppendRunCounts appends counts as one JSON line to the file at path, creating it when it isn't there. The caller
// names the file, which is the caller's own: gotest keeps no file of its own. The line is written whole in a single
// write to the file opened to append, which the system places whole at the file's end, so checkouts appending to one
// file at once never interleave their lines.
func AppendRunCounts(path string, counts RunCounts) error {
	encoded, encodeError := json.Marshal(counts)
	if encodeError != nil {
		return encodeError
	}
	file, openError := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
	if openError != nil {
		return openError
	}
	_, writeError := file.Write(append(encoded, '\n'))
	return errors.Join(writeError, file.Close())
}
