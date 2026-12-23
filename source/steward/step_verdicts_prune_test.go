package steward

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Holds the prune of a store of step verdicts to libraries/nexus/source/steward/contract/Commands.md, verify, Verdicts
// kept step by step, Where they are kept, as Nexus's source/steward/verdicts/tests/StewardStepVerdictsPrune.Test.ts holds
// its own: a prune removes what no run has used in 30 days and, past the most a store holds, what was used longest ago, by
// each file's size and time alone; a pass starts at most once an hour, adds at most two seconds to a run, and goes on with
// the next; and it removes only a store's own kept files.
//
// No case writes gigabytes: a file cut longer than what was written to it says its whole size and takes none of the disk.
// No case waits either: its clock moves by a set time each time the prune reads it.

const megabyte = 1_000_000

// tickingFrom is a clock that says start first and then moves by tick each time it is read.
func tickingFrom(start time.Time, tick time.Duration) func() time.Time {
	reads := -1
	return func() time.Time {
		reads++
		return start.Add(time.Duration(reads) * tick)
	}
}

// pruneAt prunes the store in directory at a moment, on a clock that never moves.
func pruneAt(t *testing.T, directory string, moment time.Time) {
	t.Helper()
	pruneOn(t, directory, tickingFrom(moment, 0))
}

// pruneOn prunes the store in directory on clock.
func pruneOn(t *testing.T, directory string, clock func() time.Time) {
	t.Helper()
	if failure := pruneStepVerdicts(directory, clock); failure != nil {
		t.Fatal(failure)
	}
}

// layKept lays a kept file of size bytes at name in directory, last used that long before storeNow.
func layKept(t *testing.T, directory string, name string, size int64, unusedFor time.Duration) {
	t.Helper()
	path := writeStoreFile(t, directory, name, "kept", storeNow)
	if failure := os.Truncate(path, size); failure != nil {
		t.Fatal(failure)
	}
	modifiedAt(t, path, storeNow.Add(-unusedFor))
}

// layNumbered lays count kept files in directory, each of the size sizeOf says and used a second before the one named
// before it, and answers their names in order.
func layNumbered(t *testing.T, directory string, count int, sizeOf func(index int) int64) []string {
	t.Helper()
	names := make([]string, count)
	for index := range names {
		names[index] = verdictKey([]string{strconv.Itoa(index)}) + ".json"
	}
	slices.Sort(names)
	for index, name := range names {
		layKept(t, directory, name, sizeOf(index), time.Duration(index)*time.Second)
	}
	return names
}

// namesIn are the names in directory, the prune's own two files left out.
func namesIn(t *testing.T, directory string) []string {
	t.Helper()
	entries, failure := os.ReadDir(directory)
	if failure != nil {
		t.Fatal(failure)
	}
	names := []string{}
	for _, entry := range entries {
		if entry.Name() != "pruned" && entry.Name() != "prune-from" {
			names = append(names, entry.Name())
		}
	}
	return names
}

// expectNames holds the store in directory to want, saying what differs by count and by the first name that does.
func expectNames(t *testing.T, directory string, want []string, why string) {
	t.Helper()
	got := namesIn(t, directory)
	if slices.Equal(got, want) {
		return
	}
	at := 0
	for at < len(got) && at < len(want) && got[at] == want[at] {
		at++
	}
	t.Errorf("%s: the store holds %d files and should hold %d, and they part at the file numbered %d", why, len(got), len(want), at)
}

// pruneFromIn is what the prune-from file in directory says, or empty when there is none.
func pruneFromIn(t *testing.T, directory string) string {
	t.Helper()
	path := filepath.Join(directory, "prune-from")
	if !exists(t, path) {
		return ""
	}
	text, failure := os.ReadFile(path)
	if failure != nil {
		t.Fatal(failure)
	}
	return string(text)
}

// TestAPruneRemovesEveryFileUnusedFor30DaysByItsModificationTime prunes a store holding a verdict of each last use by
// its file and of each age by what it says, a damaged verdict of each last use, and a file whose name is no key's: only
// a file no run has replayed in 30 days by its modification time goes, whatever the verdict inside says, so the prune
// never reads one, and a verdict kept long ago and replayed since stays.
func TestAPruneRemovesEveryFileUnusedFor30DaysByItsModificationTime(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	pastUse := storeNow.Add(-verdictUnusedLifetime - time.Millisecond)
	longAgo := storeNow.Add(-400 * 24 * time.Hour)
	record := func(name string, recordedAt time.Time, modified time.Time) string {
		kept := storeVerdictOf([]string{"contract 1", name}, recordedAt)
		if failure := recordStepVerdict(directory, kept); failure != nil {
			t.Fatal(failure)
		}
		path := filepath.Join(directory, kept.Key+".json")
		modifiedAt(t, path, modified)
		return path
	}
	fresh := record("fresh", storeNow, storeNow)
	unused := record("unused", pastUse, pastUse)
	// Kept long ago and replayed since, so its file says it was used within the 30 days.
	replayed := record("replayed", longAgo, storeNow.Add(-time.Hour))
	// Last used 30 days ago exactly, which is within them.
	lastDay := record("last day", longAgo, storeNow.Add(-verdictUnusedLifetime))
	// One whose file is older than what it says goes by its file.
	aged := record("aged", storeNow, pastUse)
	// A file whose time is after now, as a clock set back leaves one, stays.
	ahead := record("ahead", storeNow, storeNow.Add(time.Hour))
	// A damaged verdict is a miss at every lookup, so no replay marks it, and it stays until its file's 30 days pass.
	damagedFresh := writeStoreFile(t, directory, strings.Repeat("a", 64)+".json", "no verdict", storeNow)
	damagedStale := writeStoreFile(t, directory, strings.Repeat("b", 64)+".json", "no verdict", pastUse)
	// A file whose name is no key's is never the prune's.
	other := writeStoreFile(t, directory, "notes.txt", "kept", pastUse)

	pruneAt(t, directory, storeNow)
	for _, row := range []struct {
		name  string
		path  string
		stays bool
	}{
		{"fresh", fresh, true}, {"unused", unused, false}, {"replayed", replayed, true}, {"last day", lastDay, true},
		{"aged", aged, false}, {"ahead", ahead, true},
		{"damaged and fresh", damagedFresh, true}, {"damaged and stale", damagedStale, false}, {"no key's", other, true},
	} {
		if stays := exists(t, row.path); stays != row.stays {
			t.Errorf("the %s file stays %v, want %v", row.name, stays, row.stays)
		}
	}
	pruneAt(t, filepath.Join(directory, "never-made"), storeNow)
	if exists(t, filepath.Join(directory, "never-made")) {
		t.Error("a prune made a store that wasn't there")
	}
}

// TestAPassOverTheStoreStartsAtMostOnceAnHour holds the prune to its stamp: written as now and a line feed, a stamp
// within the hour leaves the store as it is, and a stamp from after now, one an hour old, one that reads as no time and
// none at all each start a pass.
func TestAPassOverTheStoreStartsAtMostOnceAnHour(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	stampPath := filepath.Join(directory, "pruned")
	// Unused past 30 days at every moment the case prunes at.
	pastUse := storeNow.Add(-verdictUnusedLifetime - time.Hour)
	pruneAt(t, directory, storeNow)
	if stamp, failure := os.ReadFile(stampPath); failure != nil || string(stamp) != strconv.FormatInt(storeNow.UnixMilli(), 10)+"\n" {
		t.Fatalf("the stamp reads %q, %v", stamp, failure)
	}
	staleName := strings.Repeat("c", 64) + ".json"
	stale := writeStoreFile(t, directory, staleName, "no verdict", pastUse)
	// The stamp is never a verdict to the prune, however old its file.
	modifiedAt(t, stampPath, pastUse)

	pruneAt(t, directory, storeNow.Add(time.Hour-time.Millisecond))
	if !exists(t, stale) {
		t.Error("within the hour of the last pass, the store was gone through")
	}
	pruneAt(t, directory, storeNow.Add(-time.Millisecond))
	if exists(t, stale) {
		t.Error("a stamp from after now, as a clock set back leaves, was read as a stamp")
	}
	if !exists(t, stampPath) {
		t.Error("the prune removed its own stamp")
	}

	writeStoreFile(t, directory, staleName, "no verdict", pastUse)
	pruneAt(t, directory, storeNow.Add(-time.Millisecond+time.Hour))
	if exists(t, stale) {
		t.Error("an hour after the last pass, the store wasn't gone through again")
	}

	writeStoreFile(t, directory, staleName, "no verdict", pastUse)
	writeStoreFile(t, directory, "pruned", "not a time\n", storeNow)
	pruneAt(t, directory, storeNow)
	if exists(t, stale) {
		t.Error("a stamp that reads as no time was read as a stamp")
	}

	writeStoreFile(t, directory, staleName, "no verdict", pastUse)
	if failure := os.Remove(stampPath); failure != nil {
		t.Fatal(failure)
	}
	pruneAt(t, directory, storeNow)
	if exists(t, stale) {
		t.Error("a store with no stamp wasn't pruned")
	}
}

// TestAStorePastItsSizeLosesWhatWasUsedLongestAgo prunes four files, two of them records of shared lines, which count and
// go by the same rule: at just under 2 GB on disk nothing goes, and at 3.2 GB the two used longest ago go, one kept first
// of all and replayed since staying.
func TestAStorePastItsSizeLosesWhatWasUsedLongestAgo(t *testing.T) {
	t.Parallel()
	const day = 24 * time.Hour
	replayed, oldest := strings.Repeat("c", 64), strings.Repeat("d", 64)
	oldRecord, usedRecord := strings.Repeat("a", 64)+".lines", strings.Repeat("b", 64)+".lines"
	for _, row := range []struct {
		name string
		size int64
		want []string
	}{
		{"four files of 499 MB", 499 * megabyte, []string{oldRecord, usedRecord, replayed + ".json", oldest + ".json"}},
		// 500,000,000 bytes are 122,070.3 blocks, so each takes a part of a block more, and four are past 2 GB.
		{"four files of 500 MB, past it by their last blocks alone", 500 * megabyte, []string{oldRecord, usedRecord, replayed + ".json"}},
		{"four files of 800 MB", 800 * megabyte, []string{usedRecord, replayed + ".json"}},
	} {
		directory := t.TempDir()
		layKept(t, directory, replayed+".json", row.size, 9*day)
		if failure := markVerdictReplayed(directory, replayed, storeNow); failure != nil {
			t.Fatal(failure)
		}
		layKept(t, directory, oldest+".json", row.size, 8*day)
		layKept(t, directory, oldRecord, row.size, 7*day)
		layKept(t, directory, usedRecord, row.size, time.Hour)
		pruneAt(t, directory, storeNow)
		expectNames(t, directory, row.want, row.name)
	}
}

// TestAFileFromAfterNowIsCountedAndNeverRemoved prunes a store past its size whose files' times are after now, as a clock
// set back leaves them: they count toward the size, so the one used before now goes, and none of them does.
func TestAFileFromAfterNowIsCountedAndNeverRemoved(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	used := strings.Repeat("a", 64) + ".json"
	ahead := []string{strings.Repeat("b", 64) + ".json", strings.Repeat("c", 64) + ".json"}
	layKept(t, directory, used, 1, time.Minute)
	for _, name := range ahead {
		layKept(t, directory, name, 1500*megabyte, -time.Hour)
	}
	pruneAt(t, directory, storeNow)
	expectNames(t, directory, ahead, "two files of 1.5 GB from after now")
}

// TestAPruneLeavesWhatIsntTheStores prunes a store holding a link, a folder and strangers' files, each long unused and far
// past the size: only the store's own file goes, and what the link points to and what the folder holds stay.
func TestAPruneLeavesWhatIsntTheStores(t *testing.T) {
	t.Parallel()
	outside, directory := t.TempDir(), t.TempDir()
	const unused = 400 * 24 * time.Hour
	target := strings.Repeat("1", 64) + ".json"
	layKept(t, outside, target, 3000*megabyte, unused)
	link := strings.Repeat("2", 64) + ".json"
	if failure := os.Symlink(filepath.Join(outside, target), filepath.Join(directory, link)); failure != nil {
		t.Fatal(failure)
	}
	folder := strings.Repeat("3", 64) + ".json"
	if failure := os.Mkdir(filepath.Join(directory, folder), 0o755); failure != nil {
		t.Fatal(failure)
	}
	inFolder := strings.Repeat("4", 64) + ".json"
	layKept(t, filepath.Join(directory, folder), inFolder, 3000*megabyte, unused)
	// A file system that doesn't tell a name's case apart holds the last as its own file all the same.
	strangers := []string{"notes.txt", strings.Repeat("5", 63) + ".json", strings.Repeat("6", 64) + ".json.bak", strings.Repeat("A", 64) + ".json"}
	for _, stranger := range strangers {
		layKept(t, directory, stranger, 3000*megabyte, unused)
	}
	layKept(t, directory, strings.Repeat("7", 64)+".json", 3000*megabyte, unused)

	// A link and a folder keep the day they were made, so the case prunes long after any day it could run on.
	pruneAt(t, directory, storeNow.Add(40_000*24*time.Hour))
	want := append([]string{link, folder}, strangers...)
	slices.Sort(want)
	expectNames(t, directory, want, "what isn't the store's")
	if !exists(t, filepath.Join(outside, target)) || !exists(t, filepath.Join(directory, folder, inFolder)) {
		t.Error("the prune removed what a link points to, or what a folder holds")
	}
}

// TestAPruneOutOfTimeToLookGoesOnWithTheNextRun prunes 1,545 files of 4 MB, three times what a store holds, on a clock
// that moves 2 ms each time it is read. A prune looks at 16 files before it asks the time and at 499 more before a second
// is gone, 515 in all, a third of the store, and holds them to a third of 2 GB, which is 166 of them.
func TestAPruneOutOfTimeToLookGoesOnWithTheNextRun(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	names := layNumbered(t, directory, 1545, func(int) int64 { return 4 * megabyte })
	pruneNumbered := func(minutes int) {
		t.Helper()
		start := storeNow.Add(time.Duration(minutes) * time.Minute)
		clock := tickingFrom(start, 2*time.Millisecond)
		pruneOn(t, directory, clock)
		if took := clock().Sub(start); took > 2*time.Second {
			t.Errorf("the prune %d minutes on took %s", minutes, took)
		}
	}

	pruneNumbered(0)
	expectNames(t, directory, slices.Concat(names[:166], names[515:]), "the first run")
	if place := pruneFromIn(t, directory); place != names[515]+"\n" {
		t.Errorf("the next run goes on from %q, want the first file this one didn't see", place)
	}
	// The next run goes on a minute later, with no wait for the hour, and the one after it reaches the last name.
	pruneNumbered(1)
	if held := namesIn(t, directory); !slices.Equal(held[:166], names[:166]) || len(held) >= 166+1030 {
		t.Errorf("the second run left %d files, or removed what the first kept", len(held))
	}
	pruneNumbered(2)
	if place := pruneFromIn(t, directory); place != "" {
		t.Errorf("the pass reached the last name and the next still goes on from %q", place)
	}
	afterPass := namesIn(t, directory)
	pruneNumbered(3)
	expectNames(t, directory, afterPass, "no new pass starts within the hour")

	// A few passes bring what the first left over down to the size.
	for _, minutes := range []int{60, 61, 120, 121, 180, 181, 240, 241} {
		pruneNumbered(minutes)
	}
	if count := len(namesIn(t, directory)); count*4*megabyte > 2000*megabyte || count < 480 {
		t.Errorf("a few passes on the store holds %d files of 4 MB, want about the 499 that 2 GB holds and no more", count)
	}
}

// TestAStretchPastItsShareKeepsItsShare prunes a store within its 2 GB whose first 515 names take 1.545 GB: a stretch is a
// fair sample, and even one that isn't loses only what is past its own share, the ones used longest ago.
func TestAStretchPastItsShareKeepsItsShare(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	names := layNumbered(t, directory, 1545, func(index int) int64 {
		if index < 515 {
			return 3 * megabyte
		}
		return megabyte / 5
	})
	pruneOn(t, directory, tickingFrom(storeNow, 2*time.Millisecond))
	// A third of the files, so a third of 2 GB, which is 222 of them.
	expectNames(t, directory, slices.Concat(names[:222], names[515:]), "a stretch holding every large file")
}

// TestAPruneThatSawTooFewFilesRemovesOnlyWhatIsLongUnused prunes 40 files of 1 GB on a clock whose every reading is a
// second on, as listing a huge store leaves it: 16 files don't say what the store takes, so only the one unused past 30
// days among them goes, though its time is gone, and the next run waits the hour before it goes on from there. A wait
// further off than an hour, as a clock set back leaves one, and one that reads as no time are waited for by none.
func TestAPruneThatSawTooFewFilesRemovesOnlyWhatIsLongUnused(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	names := layNumbered(t, directory, 40, func(int) int64 { return 1000 * megabyte })
	// One in each stretch of the 16 a prune looks at however little time it has.
	for _, index := range []int{3, 20, 35} {
		modifiedAt(t, filepath.Join(directory, names[index]), storeNow.Add(-31*24*time.Hour))
	}
	without := func(gone ...int) []string {
		var left []string
		for index, name := range names {
			if !slices.Contains(gone, index) {
				left = append(left, name)
			}
		}
		return left
	}
	slowAt := func(moment time.Time) {
		t.Helper()
		pruneOn(t, directory, tickingFrom(moment, time.Second))
	}

	slowAt(storeNow)
	expectNames(t, directory, without(3), "one goes though its time is gone, so no store is stuck")
	if want := names[16] + "\n" + strconv.FormatInt(storeNow.Add(time.Hour).UnixMilli(), 10) + "\n"; pruneFromIn(t, directory) != want {
		t.Errorf("the place reads %q, want %q", pruneFromIn(t, directory), want)
	}
	slowAt(storeNow.Add(time.Minute))
	expectNames(t, directory, without(3), "the next run isn't slowed by it")
	slowAt(storeNow.Add(time.Hour))
	expectNames(t, directory, without(3, 20), "an hour on it goes on from there")

	// The place now waits until two hours after storeNow, which is more than an hour after this moment.
	slowAt(storeNow.Add(time.Hour - time.Millisecond))
	expectNames(t, directory, without(3, 20, 35), "a wait further off than an hour is none")

	modifiedAt(t, filepath.Join(directory, names[36]), storeNow.Add(-31*24*time.Hour))
	writeStoreFile(t, directory, "prune-from", names[30]+"\nnot a time\n", storeNow)
	slowAt(storeNow.Add(time.Hour))
	expectNames(t, directory, without(3, 20, 35, 36), "a wait that reads as no time is none")
}

// TestAPlaceThatNamesNoKeptFileIsNone leaves a damaged prune-from in a store stamped within the hour, and then in one
// stamped before it: no pass is under way, so the first is left as it is and the second is gone through from its first name.
func TestAPlaceThatNamesNoKeptFileIsNone(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	stale := strings.Repeat("0", 64) + ".json"
	layKept(t, directory, stale, 1, 31*24*time.Hour)
	writeStoreFile(t, directory, "pruned", strconv.FormatInt(storeNow.UnixMilli(), 10)+"\n", storeNow)
	writeStoreFile(t, directory, "prune-from", "../"+strings.Repeat("f", 64)+".json\n", storeNow)
	pruneAt(t, directory, storeNow.Add(time.Minute))
	expectNames(t, directory, []string{stale}, "a damaged place within the hour")
	pruneAt(t, directory, storeNow.Add(time.Hour))
	expectNames(t, directory, []string{}, "a damaged place an hour on")
	if place := pruneFromIn(t, directory); place != "" {
		t.Errorf("the pass is over and the place still reads %q", place)
	}
}

// TestAPruneOutOfTimeToRemoveStopsAndTheNextRemovesTheRest prunes eight files of 1 GB on a clock that moves 700 ms before
// each removal but the first. Two of them are a few bytes past 2 GB on disk, so one is kept and seven go, three at a time.
func TestAPruneOutOfTimeToRemoveStopsAndTheNextRemovesTheRest(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	names := make([]string, 8)
	for index := range names {
		names[index] = strings.Repeat(strconv.Itoa(index), 64) + ".json"
		layKept(t, directory, names[index], 1000*megabyte, time.Duration(8-index)*time.Hour)
	}
	for minute, want := range [][]string{names[3:], names[6:], names[7:]} {
		pruneOn(t, directory, tickingFrom(storeNow.Add(time.Duration(minute)*time.Minute), 700*time.Millisecond))
		expectNames(t, directory, want, "the run "+strconv.Itoa(minute)+" minutes on")
	}
}

// TestAFileGoneOrUsedSinceItWasLookedAtIsPassedOver removes, by one plan, a file another run removed since, one a run
// replayed since, and one still unused: only the last goes, and neither of the others is an error.
func TestAFileGoneOrUsedSinceItWasLookedAtIsPassedOver(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	names := make([]string, 3)
	for index := range names {
		names[index] = strings.Repeat(strconv.Itoa(index+1), 64) + ".json"
		layKept(t, directory, names[index], 1, 40*24*time.Hour)
	}
	always := func() bool { return true }
	plan, failure := planStepVerdictsPrune(directory, storeNow, "", always)
	if failure != nil || len(plan.remove) != 3 {
		t.Fatalf("the plan removes %+v, %v", plan.remove, failure)
	}
	if failure := os.Remove(filepath.Join(directory, names[0])); failure != nil {
		t.Fatal(failure)
	}
	if failure := markVerdictReplayed(directory, strings.Repeat("2", 64), storeNow); failure != nil {
		t.Fatal(failure)
	}
	if finished, failure := removeKeptFiles(directory, plan.remove, always); !finished || failure != nil {
		t.Errorf("the removal finished %v, %v", finished, failure)
	}
	expectNames(t, directory, names[1:2], "the one replayed since")
}

// TestAStoreThatCantBePrunedSaysWhy prunes a store that is a file, as no folder can be written into it: the prune answers
// why, and never with the store's path, which is the machine's own.
func TestAStoreThatCantBePrunedSaysWhy(t *testing.T) {
	t.Parallel()
	path := writeStoreFile(t, t.TempDir(), "steps", "no folder", storeNow)
	failure := pruneStepVerdicts(path, tickingFrom(storeNow, 0))
	if failure == nil || strings.Contains(failure.Error(), path) {
		t.Errorf("a store that is a file answers %v", failure)
	}
}
