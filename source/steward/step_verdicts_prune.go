package steward

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// What keeps a store of step verdicts small (libraries/nexus/source/steward/contract/Commands.md, verify, Verdicts kept
// step by step, Where they are kept): a verdict no run has used in 30 days goes, and past the most a store holds, the
// ones used longest ago go first. It is about disk and never about trust: a verdict serves for as long as it is there.
//
// A file's last use is its modification time, since a run writes a verdict whole and renames it into place, and each
// replay sets it, so a prune reads each file's size and time and never what it holds. It removes only a plain file whose
// name is a verdict's or a record of shared lines', from the one store it is given, and never a link or a folder.
//
// Reading the sizes of hundreds of thousands of files takes many seconds, so a pass over the store is spread over as many
// runs as it needs: the prune a run makes as it ends does what it has time for, and the next run goes on from there. A
// verdict is named by a hash, so any stretch of the names is a fair sample of the store, and each stretch is held to its
// share of the most a store holds. A store looked at whole in one run is held to it exactly.

// stepVerdictsMostBytes is the most a store holds on disk, 2 GB. A machine has a store for each main checkout and each
// library in one, so what they take together is this many times their number.
const stepVerdictsMostBytes = 2_000_000_000

// stepVerdictsPruneInterval is how often a pass over the store starts: at most once an hour, since a busy day adds
// gigabytes.
const stepVerdictsPruneInterval = time.Hour

// stepVerdictsPruneMostAdded is the most a prune adds to the run it ends, half of it for looking, so there is always time
// to remove what it found.
const stepVerdictsPruneMostAdded = 2 * time.Second

// stepVerdictsPrunedFileName is the prune's stamp beside the verdicts in a store: when the last pass over it started, in
// milliseconds since 1970, as text. Every reader of the store passes over it by this name.
const stepVerdictsPrunedFileName = "pruned"

// stepVerdictsPruneFromFileName is the file in a store that names the kept file the next run goes on from, there while a
// pass is under way. Every reader of the store passes over it by this name too.
const stepVerdictsPruneFromFileName = "prune-from"

// keptFilePattern is the name of a file a store keeps and a prune judges: a verdict, or a record of the lines verdicts
// share, which a TypeScript steward keeps, since a runner may hand both kits one store.
var keptFilePattern = regexp.MustCompile(`^[0-9a-f]{64}\.(?:json|lines)$`)

// diskBlockBytes is what a file system gives a file at a time, so a file of 100 bytes takes this much of the disk.
const diskBlockBytes = 4096

// filesLookedAtLeast is the fewest files a prune looks at, however little time it has, so a store whose names alone take
// all its time to list is still gone through.
const filesLookedAtLeast = 16

// filesSayingSize is the fewest files that say what a whole store takes: a verdict's size varies several times over, so a
// few can't. A stretch of fewer, short of the whole store, loses only what no run has used in 30 days.
const filesSayingSize = 500

// keptFile is a kept file as a prune judges it: its name, what it takes of the disk, and when a run last kept or
// replayed it.
type keptFile struct {
	name      string
	diskBytes int64
	lastUsed  time.Time
}

// stepVerdictsPrunePlan is what a prune found, before it removes anything.
type stepVerdictsPrunePlan struct {
	// remove are the files to remove, the one used longest ago first.
	remove []keptFile
	// saysSize is whether it looked at enough files, or at every one, to say what the store takes.
	saysSize bool
	// first is the name of the first file looked at, empty when none was.
	first string
	// next is the name of the first file left to the next prune, empty when it reached the last.
	next string
}

// pruneStepVerdicts prunes the store once a run has kept a verdict in it, saying on standard error why it couldn't be: a
// store left as it is costs disk and changes no outcome.
func (run *commandRun) pruneStepVerdicts() {
	if !run.keptStepVerdicts || run.stepVerdicts == nil {
		return
	}
	if failure := pruneStepVerdicts(run.stepVerdicts.directory, run.environment.Now); failure != nil {
		fmt.Fprintf(run.environment.StandardError, "steward %s: the kept step verdicts can't be pruned: %s\n", run.invocation.word, run.relative(failure.Error()))
	}
}

/*
 * pruneStepVerdicts is the prune a run makes of the store in directory as it ends: what planStepVerdictsPrune finds,
 * removed, in no more than stepVerdictsPruneMostAdded on clock, but for the listing itself, which nothing stops. A pass
 * that runs out of time goes on with the next run, whenever that ends, or in an hour where it saw too few files to say
 * the store's size. A new one starts at most once an hour: with none under way, a store stamped within the hour before
 * now is left as it is, and a stamp that is missing, doesn't read or is after now starts one. The stamp is written before
 * the store is looked at, so of the runs ending together in several lanes one starts it. A directory that isn't there
 * holds nothing to prune, and is never made for the stamp.
 */
func pruneStepVerdicts(directory string, clock func() time.Time) error {
	now := clock()
	hasTimeWithin := func(most time.Duration) func() bool {
		return func() bool { return clock().Sub(now) < most }
	}
	from, notBefore, underWay := stepVerdictsPruneFrom(directory)
	if underWay {
		// A time further off than an hour, as a clock set back leaves one, is no time to wait for.
		if now.Before(notBefore) && notBefore.Sub(now) <= stepVerdictsPruneInterval {
			return nil
		}
	} else {
		if prunedAt, stamped := stepVerdictsPrunedAt(directory); stamped && !prunedAt.After(now) && now.Sub(prunedAt) < stepVerdictsPruneInterval {
			return nil
		}
		if _, failure := os.Lstat(directory); errors.Is(failure, os.ErrNotExist) {
			return nil
		}
		if failure := writeFileWhole(directory, stepVerdictsPrunedFileName, []byte(millisecondsLine(now))); failure != nil {
			return failure
		}
	}
	plan, failure := planStepVerdictsPrune(directory, now, from, hasTimeWithin(stepVerdictsPruneMostAdded/2))
	if failure != nil {
		return failure
	}
	finished, failure := removeKeptFiles(directory, plan.remove, hasTimeWithin(stepVerdictsPruneMostAdded))
	if failure != nil {
		return failure
	}
	// The next run goes on from the first file not looked at, or from this stretch again where some of it is still to go.
	goesOnFrom := plan.next
	if !finished {
		goesOnFrom = plan.first
	}
	if goesOnFrom == "" {
		if failure := os.Remove(filepath.Join(directory, stepVerdictsPruneFromFileName)); failure != nil && !errors.Is(failure, os.ErrNotExist) {
			return unwrapPath(failure)
		}
		return nil
	}
	place := goesOnFrom + "\n"
	if !plan.saysSize {
		// A store so large that naming its files takes the time there is waits out the hour, so it slows one run and not
		// all of them.
		place += millisecondsLine(now.Add(stepVerdictsPruneInterval))
	}
	return writeFileWhole(directory, stepVerdictsPruneFromFileName, []byte(place))
}

/*
 * planStepVerdictsPrune is what a prune of the store in directory at now would remove, removing nothing: every file it
 * looked at unused for 30 days, then, while those it looked at take more than their share of stepVerdictsMostBytes, the
 * ones used longest ago. It looks at the kept files in the order of their names, from the name `from` on, or from the
 * first when that is empty, until hasTime says no. A file whose time is after now, as a clock set back leaves one, is
 * counted and never removed.
 */
func planStepVerdictsPrune(directory string, now time.Time, from string, hasTime func() bool) (stepVerdictsPrunePlan, error) {
	entries, failure := os.ReadDir(directory)
	if failure != nil && !errors.Is(failure, os.ErrNotExist) {
		return stepVerdictsPrunePlan{}, unwrapPath(failure)
	}
	// os.ReadDir lists a folder in the order of its names.
	var names []string
	for _, entry := range entries {
		if entry.Type().IsRegular() && keptFilePattern.MatchString(entry.Name()) {
			names = append(names, entry.Name())
		}
	}
	start, _ := slices.BinarySearch(names, from)
	ahead := names[start:]
	var files []keptFile
	var left int64
	lookedAt := 0
	for _, name := range ahead {
		if lookedAt >= filesLookedAtLeast && !hasTime() {
			break
		}
		lookedAt++
		file, found, failure := keptFileOf(directory, name)
		if failure != nil {
			return stepVerdictsPrunePlan{}, failure
		}
		if found {
			files = append(files, file)
			left += file.diskBytes
		}
	}
	slices.SortStableFunc(files, func(one keptFile, other keptFile) int {
		return cmp.Or(one.lastUsed.Compare(other.lastUsed), strings.Compare(one.name, other.name))
	})

	plan := stepVerdictsPrunePlan{saysSize: lookedAt == len(names) || lookedAt >= filesSayingSize}
	if lookedAt > 0 {
		plan.first = ahead[0]
	}
	if lookedAt < len(ahead) {
		plan.next = ahead[lookedAt]
	}
	for _, file := range files {
		unused := now.Sub(file.lastUsed) > verdictUnusedLifetime
		pastShare := plan.saysSize && left > stepVerdictsMostBytes*int64(lookedAt)/int64(len(names))
		if !unused && (!pastShare || file.lastUsed.After(now)) {
			break
		}
		plan.remove = append(plan.remove, file)
		left -= file.diskBytes
	}
	return plan, nil
}

// removeKeptFiles removes files, as a plan names them, from the store in directory, in order, until hasTime says no, and
// says whether it got through them all. Each is looked at again first, so one a run replayed or kept again since the plan
// stays, and one another run removed is passed over. A run looking for a verdict as it goes finds none kept, and runs the
// step. The first goes however little time is left, so a store slow to list is still brought down.
func removeKeptFiles(directory string, files []keptFile, hasTime func() bool) (finished bool, failure error) {
	for index, file := range files {
		if index > 0 && !hasTime() {
			return false, nil
		}
		current, found, failure := keptFileOf(directory, file.name)
		if failure != nil {
			return false, failure
		}
		if !found || !current.lastUsed.Equal(file.lastUsed) {
			continue
		}
		if failure := os.Remove(filepath.Join(directory, file.name)); failure != nil && !errors.Is(failure, os.ErrNotExist) {
			return false, unwrapPath(failure)
		}
	}
	return true, nil
}

// keptFileOf is the kept file at name in directory as it is on disk now, or false for one that is gone or is no plain
// file.
func keptFileOf(directory string, name string) (keptFile, bool, error) {
	information, failure := os.Lstat(filepath.Join(directory, name))
	if errors.Is(failure, os.ErrNotExist) {
		return keptFile{}, false, nil
	}
	if failure != nil {
		return keptFile{}, false, unwrapPath(failure)
	}
	if !information.Mode().IsRegular() {
		return keptFile{}, false, nil
	}
	blocks := (information.Size() + diskBlockBytes - 1) / diskBlockBytes
	return keptFile{name: name, diskBytes: blocks * diskBlockBytes, lastUsed: information.ModTime()}, true, nil
}

// stepVerdictsPrunedAt is when the last pass over the store in directory started, as its stamp says, or false when no
// stamp there reads as a time: a stamp that is missing or doesn't read is none, so a damaged stamp never stops a prune.
func stepVerdictsPrunedAt(directory string) (time.Time, bool) {
	text, failure := os.ReadFile(filepath.Join(directory, stepVerdictsPrunedFileName))
	if failure != nil {
		return time.Time{}, false
	}
	return millisecondsRead(string(text))
}

// stepVerdictsPruneFrom is where a pass under way over the store in directory goes on from, or false when none is: the
// kept file named on the first line of its place, and, where the last prune got through too little to be worth trying
// again at once, the time on the second before which no run goes on with it. A place that names no kept file is none.
func stepVerdictsPruneFrom(directory string) (name string, notBefore time.Time, underWay bool) {
	text, failure := os.ReadFile(filepath.Join(directory, stepVerdictsPruneFromFileName))
	if failure != nil {
		return "", time.Time{}, false
	}
	name, wait, _ := strings.Cut(string(text), "\n")
	if !keptFilePattern.MatchString(name) {
		return "", time.Time{}, false
	}
	// A wait that doesn't read as a time is none, so a damaged one never stops the pass.
	notBefore, _ = millisecondsRead(wait)
	return name, notBefore, true
}

// millisecondsLine is moment as the store's own files spell a time: milliseconds since 1970, as text, and a line feed.
func millisecondsLine(moment time.Time) string {
	return strconv.FormatInt(moment.UnixMilli(), 10) + "\n"
}

// millisecondsRead reads a time millisecondsLine wrote, or false when text is none.
func millisecondsRead(text string) (time.Time, bool) {
	milliseconds, failure := strconv.ParseInt(strings.TrimSpace(text), 10, 64)
	if failure != nil {
		return time.Time{}, false
	}
	return time.UnixMilli(milliseconds), true
}
