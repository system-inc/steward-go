package gotest

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/system-inc/steward-go/source/tree"
)

// readsChangedShown is how many changed paths a cause names before it counts the rest.
const readsChangedShown = 5

// RerunRecord is what one run leaves for the next to explain its reruns against, as plain data with its JSON. The
// caller keeps it where it keeps what a run leaves, ExplainReruns answering the next one and taking the last as an
// input, so it is kept only where the caller's rules say a run's writes are kept.
type RerunRecord struct {
	// Binaries is every tested package's test binary fingerprint (TestBinaries), by its import path.
	Binaries map[string]string `json:"binaries"`
	// Moved is the paths the run's tests left off the tree's stamp, as the caller said them (tree.OffTheStamp gives
	// them): the next run's lookup misses on each, since its key was saved over the time the tests left.
	Moved []string `json:"moved"`
	// Environment is the tests' environment as the caller said it, a line a variable, its name, a space and its value.
	Environment []string `json:"environment"`
	// Tree is every path of the tree under test by its object (TreeObjects), so the next run can say which path a
	// rerun's test log names changed since; nil when it wasn't read, against which nothing is named.
	Tree map[string]string `json:"tree,omitempty"`
	// Stamp is the scheme the tree under test's times were stamped by (tree.StampScheme); empty claims nothing about
	// it.
	Stamp string `json:"stamp,omitempty"`
	// RaceBinaries is every race tested package's test binary fingerprint under -race, which the race runs' reruns are
	// read against; nil when none was read, against which a race run reads no cause.
	RaceBinaries map[string]string `json:"raceBinaries,omitempty"`
	// OpenedDirectories is each tested package's directories of the tree under test its test opened, by its import path
	// (ExplainReruns fills it): go test keys a directory a test opened by its entries, so a change to them reruns the
	// test whatever it imports, and a caller can read which change will rerun which test before it runs. Nil when the
	// tree's objects weren't read, since nothing then says which path is a directory.
	OpenedDirectories map[string][]string `json:"openedDirectories,omitempty"`
}

// RerunInputs is what ExplainReruns reads one run's reruns from.
type RerunInputs struct {
	// Tree is the tree under test's root on disk, where go list runs and from which a changed path is named.
	Tree string
	// Go runs the go command: RunGo, or one wired to the tests' own environment, so every compile the listing asks of
	// it is a hit in the cache the tests filled.
	Go Go
	// Packages are the packages the tests ran, as go test was handed them.
	Packages []string
	// RacePackages are the packages the race runs ran, empty when there were none.
	RacePackages []string
	// Runs are the go tests that ran, each one go test's output (SplitRuns), a race run's marked Race.
	Runs []TestRun
	// Reads are the runs' test logs (TestReads), nil when the folder of their work directories wasn't read.
	Reads map[string]map[string][]string
	// Objects are the tree under test's objects (TreeObjects), nil when they weren't read.
	Objects map[string]string
	// Last is the record the last run left, nil when there is none or it didn't read.
	Last *RerunRecord
	// Environment is the tests' environment as RerunRecord.Environment says it.
	Environment []string
	// Moved is the paths this run's tests left off the stamp, as RerunRecord.Moved says them.
	Moved []string
}

// Rerun is why one package ran in one of the runs. Its run and package are what TestsRan.WriteUnits matches it to a
// unit by.
type Rerun struct {
	// Run is the run's index in RerunInputs.Runs.
	Run int
	// Work is the run's work directory as TestRun.Work names it, which no other go test shares, so WriteUnits matches a
	// unit to its rerun by the go test that ran it, never by where a run sat in a list.
	Work string
	// Package is the import path of the package that ran, as a TestUnit names its Package.
	Package string
	// Cause is why it ran (CauseOfRerun).
	Cause string
	// Changed is the paths of the tree under test its own test log says it read whose key moved since the last run
	// (ReadsChanged), which Cause names (ChangedReadsSaid), so a caller that says its own cause names the same; empty
	// when none moved or nothing could say, the log, the last record's tree or this run's not read.
	Changed []string
	// LogMissing is why its test log wasn't found, so no read of it is named; empty when it was.
	LogMissing string
}

// Why is the rerun's cause in one line, after why its test log wasn't found when it wasn't: what a unit's record says.
func (rerun Rerun) Why() string {
	if rerun.LogMissing == "" {
		return rerun.Cause
	}
	return "its test log wasn't found, so no read is named (" + rerun.LogMissing + "); " + rerun.Cause
}

// RerunReport is what ExplainReruns answers.
type RerunReport struct {
	// Reruns are why each package that ran ran, run by run in the order given, and in a run by import path.
	Reruns []Rerun
	// Next is this run's record, for the next run to read as its last.
	Next RerunRecord
	// Unread is what couldn't be read and what it costs, each in its own error: the race listing, so no race run names
	// a cause, or a run's output read only in part, so that run names none. Nil when everything read.
	Unread error
}

// ExplainReruns says, for each package that ran rather than replayed in each of the runs, why, against the record the
// last run left, and answers this run's record for the next. Go's test cache explains its misses only under
// `GODEBUG`, which reaches every test binary, enters every test's key, can break tests that read it, and names no
// input of a test's key at all; and `go test -exec`, which could keep it off the binaries, turns the test cache off
// whole. So the cause is read from what a caller can read itself (CauseOfRerun):
//
//   - its test binary changed: the tested package's build id, or one of a package it is built from, isn't the last
//     run's, so its own code or a package it imports changed, a rerun a change should cause;
//   - an input it reads changed while its binary didn't: a path its own test log says it opened or statted whose
//     object in the tree under test isn't the last run's (ReadsChanged), a path the last run's tests left off the
//     stamp, or a variable of the tests' environment whose value isn't the last run's, named as a candidate, since the
//     record can't say which package read which;
//   - unexplained: its binary is the last run's and nothing named moved, the case that says something not yet known.
//
// Each run is explained from its own go test's logs, by its work directory, so one shard of a package that replayed
// never hides another that ran. A race run reads against the race binaries, listed under -race.
//
// It lists the binaries through inputs.Go after the tests, in their environment, so every compile is a hit. When the
// listing of the plain binaries fails, nothing is explained and no record answered: the error says why, and the
// caller keeps the last record as it was.
func ExplainReruns(inputs RerunInputs) (RerunReport, error) {
	binaries, directories, listError := TestBinaries(inputs.Tree, inputs.Go, inputs.Packages)
	if listError != nil {
		return RerunReport{}, listError
	}
	unread := []error{}
	// Nil with no race package, or when the race listing fails, and the race runs then name no cause.
	var raceBinaries map[string]string
	if len(inputs.RacePackages) > 0 {
		listed, _, raceError := TestBinaries(inputs.Tree, inputs.Go, inputs.RacePackages, "-race")
		if raceError != nil {
			unread = append(unread, fmt.Errorf("the race binaries weren't listed, so no race run names a cause: %w",
				raceError))
		} else {
			raceBinaries = listed
		}
	}
	// The race runs read against the last run's race binaries, and a record that holds none reads as none.
	var raceLast *RerunRecord
	if inputs.Last != nil && inputs.Last.RaceBinaries != nil {
		raceLast = &RerunRecord{
			Binaries:    inputs.Last.RaceBinaries,
			Moved:       inputs.Last.Moved,
			Environment: inputs.Last.Environment,
			Tree:        inputs.Last.Tree,
			Stamp:       inputs.Last.Stamp,
		}
	}
	report := RerunReport{Reruns: []Rerun{}}
	for runIndex, run := range inputs.Runs {
		ran, ranError := RanPackages(run.Stream)
		if ranError != nil {
			unread = append(unread, fmt.Errorf("run %d's output was read only in part, so it names no cause: %w",
				runIndex, ranError))
			continue
		}
		runBinaries, runLast := binaries, inputs.Last
		if run.Race {
			// The race listing's failure is in unread, and with no race binary read no cause is.
			if raceBinaries == nil {
				continue
			}
			runBinaries, runLast = raceBinaries, raceLast
		}
		missing := logsMissing(inputs.Reads, run.Work)
		for _, ranPackage := range ran {
			log, logged := inputs.Reads[run.Work][ranPackage]
			changed := readsNamed(log, directories[ranPackage], inputs.Tree, runLast, inputs.Objects)
			unfound := missing
			if unfound == "" && !logged {
				unfound = "its work directory " + run.Work + " holds none of it"
			}
			// Nil when its log wasn't read, so every variable that changed is named as a candidate.
			var variablesRead []string
			if logged {
				variablesRead = VariablesRead(log)
			}
			report.Reruns = append(report.Reruns, Rerun{
				Run:     runIndex,
				Work:    run.Work,
				Package: ranPackage,
				Cause: CauseOfRerun(ranPackage, runBinaries, runLast, inputs.Environment, changed,
					variablesRead),
				Changed:    changed,
				LogMissing: unfound,
			})
		}
	}
	report.Next = RerunRecord{
		Binaries:     binaries,
		Moved:        inputs.Moved,
		Environment:  inputs.Environment,
		Tree:         inputs.Objects,
		Stamp:        tree.StampScheme,
		RaceBinaries: raceBinaries,
		OpenedDirectories: openedDirectories(inputs.Reads, directories, inputs.Tree, inputs.Objects, inputs.Last,
			binaries),
	}
	report.Unread = errors.Join(unread...)
	return report, nil
}

// testBinariesFormat is the template TestBinaries has go list print each package by: its import path, its build id,
// its directory and the packages it is built from, tab separated, those joined by `|`, never a space, since a test
// variant's import path holds one, as `x [x.test]`.
const testBinariesFormat = `{{.ImportPath}}{{"\t"}}{{.BuildID}}{{"\t"}}{{.Dir}}{{"\t"}}{{join .Deps "|"}}`

// TestBinaries lists each tested package of packages by its test binary's fingerprint, and each listed package by the
// directory it lies in, from `go list -e -test -export -deps` of them run in directory through run. A fingerprint is
// the sha256 of the test main's build id and the build id of every package that main is built from, so it moves when
// the tested package's code or any package it imports does, and at no other change. A tested package's key is its own
// import path. flags are the build's own, such as -race, under which every build id is another. -export compiles what
// isn't compiled, so it is for after the tests, in their environment, when every compile is a hit.
func TestBinaries(directory string, run Go, packages []string, flags ...string) (map[string]string, map[string]string,
	error,
) {
	output, listError := run(directory, slices.Concat([]string{"list", "-e", "-test", "-export", "-deps"}, flags,
		[]string{"-f", testBinariesFormat}, packages)...)
	if listError != nil {
		return nil, nil, fmt.Errorf("go list -test -export: %w", listError)
	}
	buildIds, dependencies, directories := map[string]string{}, map[string][]string{}, map[string]string{}
	// Each line on its own, never the whole output trimmed: a package built from nothing ends its line on the tab
	// before an empty list, which a trim would take.
	for line := range strings.SplitSeq(output, "\n") {
		fields := strings.SplitN(line, "\t", 4)
		if len(fields) != 4 {
			continue
		}
		buildIds[fields[0]] = fields[1]
		if !strings.Contains(fields[0], " ") {
			directories[fields[0]] = fields[2]
		}
		dependencies[fields[0]] = strings.FieldsFunc(fields[3], func(character rune) bool { return character == '|' })
	}
	binaries := map[string]string{}
	for importPath, own := range buildIds {
		tested, isTestMain := strings.CutSuffix(importPath, ".test")
		if !isTestMain || strings.Contains(importPath, " ") {
			continue
		}
		hash := sha256.New()
		fmt.Fprintf(hash, "%s %s\n", importPath, own)
		for _, dependency := range slices.Sorted(slices.Values(dependencies[importPath])) {
			fmt.Fprintf(hash, "%s %s\n", dependency, buildIds[dependency])
		}
		binaries[tested] = hex.EncodeToString(hash.Sum(nil))
	}
	return binaries, directories, nil
}

// The causes CauseOfRerun reads from the record and the binaries alone, before any input a test log names: no record,
// a package the listing left out, a binary new since, a binary changed. A rerun whose test log wasn't found still
// reads each of these whole (ReadPackageRuns).
const (
	causeNoRecord      = "no record of the last run's test binaries, so no cause is read"
	causeUnlisted      = "it wasn't listed this run, so no cause is read"
	causeBinaryNew     = "its test binary is new since the last run"
	causeBinaryChanged = "its test binary changed: its own code or a package it imports"
)

// causesReadWithoutLog are the causes above, which no test log enters.
var causesReadWithoutLog = []string{causeNoRecord, causeUnlisted, causeBinaryNew, causeBinaryChanged}

// goCacheVariables are the variables of go's own that move a test's cache lookup whatever the test reads: GOCACHE and
// GOCACHEPROG choose the cache it is looked up in, and GOFLAGS carries go test's flags, which key the run. A test's log
// never names them, since the go command reads them, not the test.
var goCacheVariables = []string{"GOCACHE", "GOCACHEPROG", "GOFLAGS"}

// CauseOfRerun is why ran, a tested package that ran rather than replayed, ran this run, whose test binaries are
// binaries (TestBinaries), against last, the record the last run left, nil when none was read; environment is the
// tests' environment as RerunRecord.Environment says it, changed the paths its own test log says it read whose object
// moved since (ReadsChanged), and read the variables its own test log says it read (VariablesRead), nil when its log
// wasn't read. One line, never a guess, chosen in this order: no record; a package this run's listing left out, which
// has no binary to read a cause from; a binary new since; a binary changed; then each input that moved, the stamp's
// scheme, the paths it read, the paths the last run's tests left off the stamp and the variables, joined; and
// unexplained when none did. Past readsChangedShown changed paths, the rest are counted.
//
// A changed variable is a cause only when go test keys this test's run by it: one its log says it read, or one of go's
// own (goCacheVariables). With read nil, every changed variable is named, as a candidate, since nothing says which the
// test read. A variable that changed and that the test didn't read is never named as the cause, since it didn't move
// the key, and is said beside an unexplained rerun only, so a reader looks elsewhere rather than at it.
func CauseOfRerun(ran string, binaries map[string]string, last *RerunRecord, environment []string,
	changed []string, read []string,
) string {
	if last == nil {
		return causeNoRecord
	}
	// A package the listing left out has no binary to compare, which isn't a binary that changed.
	now, listed := binaries[ran]
	if !listed {
		return causeUnlisted
	}
	before, known := last.Binaries[ran]
	if !known {
		return causeBinaryNew
	}
	if now != before {
		return causeBinaryChanged
	}
	causes := []string{}
	if last.Stamp != "" && last.Stamp != tree.StampScheme {
		causes = append(causes, fmt.Sprintf("the tree under test's stamp changed since the last run, from %q to %q, so the "+
			"times of the paths it reads moved", last.Stamp, tree.StampScheme))
	}
	if len(changed) > 0 {
		causes = append(causes, ChangedReadsSaid(changed))
	}
	if len(last.Moved) > 0 {
		causes = append(causes, fmt.Sprintf("the last run's tests left %d path(s) off the stamp, %s", len(last.Moved),
			strings.Join(last.Moved, ", ")))
	}
	keyed, unread := changedVariables(last.Environment, environment), []string{}
	if read != nil {
		keyed, unread = splitByRead(keyed, read)
	}
	if len(keyed) > 0 {
		causes = append(causes, "the tests' environment changed since the last run, "+strings.Join(keyed, ", "))
	}
	if len(causes) == 0 && len(unread) > 0 {
		return "unexplained: its test binary is the last run's, and no path or variable it reads moved; the " +
			"environment changed in " + strings.Join(unread, ", ") + ", which its test log doesn't show it reading"
	}
	if len(causes) == 0 {
		return "unexplained: its test binary is the last run's, and no path or variable the record names moved"
	}
	return "its test binary is the last run's, so an input it reads changed: " + strings.Join(causes, "; ")
}

// ChangedReadsSaid is the words a cause names changed by, the paths a rerun's own test log says it read whose key moved
// since the last run (ReadsChanged): the first readsChangedShown of them and a count of the rest.
func ChangedReadsSaid(changed []string) string {
	shown := changed[:min(len(changed), readsChangedShown)]
	reads := "it reads " + strings.Join(shown, ", ")
	if rest := len(changed) - len(shown); rest > 0 {
		reads += fmt.Sprintf(" and %d more", rest)
	}
	return reads + ", which changed since the last run"
}

// openedDirectories is RerunRecord.OpenedDirectories: for each package with a test log in reads (TestReads), every
// run's log of it read together, the directories of the tree under test at root its test opened (TreeReads), each once
// and sorted, the root as `.`, read against objects, this run's tree (TreeObjects), which says which path is a
// directory; a package whose log opened none holds an empty list, so it reads as recorded. directories names each
// package's directory (TestBinaries), and a log of a package with none there is passed over, since its paths can't be
// placed. Each tested package of listed (TestBinaries) with no log read, since go replayed it, holds the last record's
// entry unchanged, and one with none there holds nothing. Nil when objects is.
func openedDirectories(reads map[string]map[string][]string, directories map[string]string, root string,
	objects map[string]string, last *RerunRecord, listed map[string]string,
) map[string][]string {
	if objects == nil {
		return nil
	}
	opened := map[string]map[string]bool{}
	for _, logs := range reads {
		for importPath, log := range logs {
			directory, placed := directories[importPath]
			if !placed || directory == "" {
				continue
			}
			if opened[importPath] == nil {
				opened[importPath] = map[string]bool{}
			}
			for _, read := range TreeReads(log, directory, root) {
				if read.Kind == "open" && (read.Path == "." || isDirectoryObject(objects[read.Path])) {
					opened[importPath][read.Path] = true
				}
			}
		}
	}
	recorded := map[string][]string{}
	for importPath, held := range opened {
		// Never nil, which JSON writes as null: a package whose log opened no directory is held as an empty list.
		sorted := slices.AppendSeq(make([]string, 0, len(held)), maps.Keys(held))
		slices.Sort(sorted)
		recorded[importPath] = sorted
	}
	if last == nil {
		return recorded
	}
	for importPath := range listed {
		if _, read := recorded[importPath]; read {
			continue
		}
		if carried, held := last.OpenedDirectories[importPath]; held {
			recorded[importPath] = carried
		}
	}
	return recorded
}

// VariablesRead is each variable log, a package's test log (TestReads), says its test read by a `getenv` line, in the
// order first read, each once: the variables go test keys the test's run by. Never nil, so a log that read none says
// so, apart from a log that wasn't read.
func VariablesRead(log []string) []string {
	read := []string{}
	for _, line := range log {
		name, isVariable := strings.CutPrefix(line, "getenv ")
		if isVariable && name != "" && !slices.Contains(read, name) {
			read = append(read, name)
		}
	}
	return read
}

// splitByRead is changed, variables in name order, split into those go test keys the run by, each read names or one
// of goCacheVariables, and the rest, each keeping its order.
func splitByRead(changed []string, read []string) ([]string, []string) {
	keyed, unread := []string{}, []string{}
	for _, name := range changed {
		if slices.Contains(read, name) || slices.Contains(goCacheVariables, name) {
			keyed = append(keyed, name)
			continue
		}
		unread = append(unread, name)
	}
	return keyed, unread
}

// changedVariables names each variable whose line, as RerunRecord.Environment says the tests' environment, differs
// between before and after, or is in one and not the other, in name order.
func changedVariables(before []string, after []string) []string {
	said := func(lines []string) map[string]string {
		values := map[string]string{}
		for _, line := range lines {
			name, value, _ := strings.Cut(line, " ")
			values[name] = value
		}
		return values
	}
	was, now := said(before), said(after)
	names := maps.Clone(was)
	maps.Copy(names, now)
	changed := []string{}
	for _, name := range slices.Sorted(maps.Keys(names)) {
		_, wasSaid := was[name]
		_, nowSaid := now[name]
		if was[name] != now[name] || wasSaid != nowSaid {
			changed = append(changed, name)
		}
	}
	return changed
}
