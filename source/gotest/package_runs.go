package gotest

import (
	"errors"
	"fmt"
	"maps"
	"slices"
)

// ReasonNoTestLog is a fresh package's Reason when its cause needs its test log and its run kept none: any cause past
// its test binary, which only the paths and variables its log says it read can name.
const ReasonNoTestLog = "no test log"

// ReasonNotExplained is a fresh package's Reason when no rerun of its run was read: no RerunReport was handed, or
// ExplainReruns named no cause for that run, a race run whose binaries weren't listed or a run read only in part.
const ReasonNotExplained = "not explained: no rerun of its run was read"

// PackageRun is one package's result in one go test, as ReadPackageRuns reads it: whether go ran its test binary fresh
// or replayed its result from go's test cache, and for a fresh one why. It is what a project's own pool counts to
// measure how often its tests rerun across checkouts, since go keys a cached test on the absolute paths and the times
// of the files it opened, so the same commit in another checkout can run every such test again.
type PackageRun struct {
	// Run is the index in the runs handed of the go test it ended in.
	Run int
	// Package is its import path, as the stream names it.
	Package string
	// Race is whether its go test ran under -race, as its TestRun says.
	Race bool
	// Replayed is whether go replayed its result from its test cache, its package output saying `(cached)`.
	Replayed bool
	// Reason is why a fresh package ran: its rerun's why-line (Rerun.Why), its cause alone when the cause reads no
	// test log, ReasonNoTestLog when it needs one and its run kept none, or ReasonNotExplained. Empty for a replayed
	// one.
	Reason string
}

// ReadPackageRuns reads each package that ended in runs, each one go test's `go test -json` stream (SplitRuns, or
// TestsRan.Runs), run by run in the order given, and in a run by import path. A package is fresh when it ended, passed
// or failed, and its package output never said `(cached)`, the rule RanPackages reads by, so a package whose build
// failed ran fresh, since go caches no failure. A package with no test files ran nothing and isn't one, and neither is
// a package the stream never says ended, in a go test stopped or cut short.
//
// rerunReport is ExplainReruns' answer for runs as given, nil when none was read. A fresh package takes its Reason from
// the rerun of its run and its package, matched as TestsRan.WriteUnits matches one: by its run's index and only when
// the rerun names the same work directory. A rerun whose test log was found gives its why-line. One whose log wasn't
// found gives its cause when the cause is read from the binaries alone, a binary new or changed, no record or no
// listing, and otherwise ReasonNoTestLog, since a cause past the binary read without the log names candidates, never
// what the test read. A fresh package with no rerun to match is ReasonNotExplained.
//
// A run read only in part, a line longer than the reader takes, gives none of its packages, and is said in the error
// beside every other run's packages.
func ReadPackageRuns(runs []TestRun, rerunReport *RerunReport) ([]PackageRun, error) {
	type runPackage struct {
		run         int
		packageName string
	}
	reruns := map[runPackage]Rerun{}
	if rerunReport != nil {
		for _, rerun := range rerunReport.Reruns {
			reruns[runPackage{run: rerun.Run, packageName: rerun.Package}] = rerun
		}
	}
	packageRuns, unread := []PackageRun{}, []error{}
	for runIndex, run := range runs {
		ended, readError := endedPackages(run.Stream)
		if readError != nil {
			unread = append(unread, fmt.Errorf("run %d's output was read only in part, so none of its packages is "+
				"counted: %w", runIndex, readError))
			continue
		}
		for _, importPath := range slices.Sorted(maps.Keys(ended)) {
			packageRun := PackageRun{Run: runIndex, Package: importPath, Race: run.Race, Replayed: ended[importPath]}
			if !packageRun.Replayed {
				rerun, explained := reruns[runPackage{run: runIndex, packageName: importPath}]
				packageRun.Reason = reasonOf(rerun, explained && rerun.Work == run.Work)
			}
			packageRuns = append(packageRuns, packageRun)
		}
	}
	return packageRuns, errors.Join(unread...)
}

// reasonOf is a fresh package's Reason from its rerun, when explained says one matched its run (ReadPackageRuns).
func reasonOf(rerun Rerun, explained bool) string {
	switch {
	case !explained:
		return ReasonNotExplained
	case rerun.LogMissing == "":
		return rerun.Why()
	case slices.Contains(causesReadWithoutLog, rerun.Cause):
		return rerun.Cause
	}
	return ReasonNoTestLog
}
