package performance

import (
	"context"
	"fmt"
	"io/fs"
	"math"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// recordedFiles is a machine's files as a test recorded them: each read of a path answers its next recording, and
// its last once they are spent, and a path with none answers that it doesn't exist.
type recordedFiles struct {
	system     string
	mutex      sync.Mutex
	recordings map[string][]string
	reads      map[string]int
}

func newRecordedFiles(system string, recordings map[string][]string) *recordedFiles {
	return &recordedFiles{system: system, recordings: recordings, reads: map[string]int{}}
}

// files are the MachineFiles a measurement reads.
func (recorded *recordedFiles) files() MachineFiles {
	return MachineFiles{System: recorded.system, ReadFile: func(path string) ([]byte, error) {
		recorded.mutex.Lock()
		defer recorded.mutex.Unlock()
		recordings := recorded.recordings[path]
		if len(recordings) == 0 {
			return nil, &fs.PathError{Op: "open", Path: path, Err: fs.ErrNotExist}
		}
		index := min(recorded.reads[path], len(recordings)-1)
		recorded.reads[path]++
		return []byte(recordings[index]), nil
	}}
}

// procStat is /proc/stat as a Linux machine of cores writes it, its whole-machine line holding these ticks, user to
// guest, each CPU's line a share of them, and the lines after them a real file holds.
func procStat(cores int, user, nice, system, idle, iowait, irq, softirq, steal, guest uint64) string {
	lines := []string{fmt.Sprintf("cpu  %d %d %d %d %d %d %d %d %d 0", user, nice, system, idle, iowait, irq, softirq, steal, guest)}
	share := func(ticks uint64) uint64 { return ticks / uint64(cores) }
	for core := range cores {
		lines = append(lines, fmt.Sprintf("cpu%d %d %d %d %d %d %d %d %d %d 0", core, share(user), share(nice), share(system),
			share(idle), share(iowait), share(irq), share(softirq), share(steal), share(guest)))
	}
	lines = append(lines, "intr 1964217386 0 9 0 0 0", "ctxt 3518396620", "btime 1764835200", "processes 2817301",
		"procs_running 3", "procs_blocked 0", "softirq 620171592 0 101236459 31 34191012 0 0 1270563 249018377 0 234455150")
	return strings.Join(lines, "\n") + "\n"
}

// TestAMachineItCantReadIsRefused holds the default sampler to its refusal: a measurement that hands no sampler, on a
// system the package reads nothing of, or whose /proc/stat is missing, doesn't parse, or counts other cores than the
// machine says, is refused, exit 2, saying why, before it waits on or takes anything. It never reads a machine it
// can't read as quiet.
func TestAMachineItCantReadIsRefused(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		files *recordedFiles
		want  string
	}{
		{"darwin", newRecordedFiles("darwin", nil), "the machine's CPU can't be read on darwin, where this package reads no file"},
		{"another system", newRecordedFiles("plan9", nil), "the machine's CPU can't be read on plan9"},
		{"no /proc/stat", newRecordedFiles("linux", nil), "/proc/stat can't be read: open /proc/stat: file does not exist"},
		{"a /proc/stat that doesn't parse", newRecordedFiles("linux", map[string][]string{"/proc/stat": {"cpu  12 x 3 4\ncpu0 12 0 3 4\n"}}),
			`/proc/stat's whole-machine line "cpu  12 x 3 4" doesn't read as ticks`},
		{"a /proc/stat with no CPU of its own", newRecordedFiles("linux", map[string][]string{"/proc/stat": {"cpu  1 2 3 4\nintr 5\n"}}),
			"/proc/stat lists no CPU of its own"},
		{"other cores", newRecordedFiles("linux", map[string][]string{"/proc/stat": {procStat(4, 100, 0, 50, 800, 0, 0, 0, 0, 0)}}),
			"/proc/stat lists 4 CPUs, and the machine measured says 8 cores"},
	} {
		var calls atomic.Int64
		measurement, _, _ := quietMeasurement(Taken{}, &calls)
		measurement.Sampler = nil
		measurement.Files = test.files.files()
		result := runMeasure(t, timeDeclaration(), measurement, nil)
		if result.exit != 2 || !strings.Contains(result.reason(), test.want) || !strings.Contains(result.reason(), "the machine can't be read, so it can't be judged quiet: ") ||
			calls.Load() != 0 {
			t.Errorf("%s: the run exited %d saying %q and took %d times, want 2 saying %q", test.name, result.exit, result.reason(),
				calls.Load(), test.want)
		}
	}
}

// TestTheDefaultSamplerReadsBusyCoresFromProcStat holds a read of /proc/stat to the share a sampler of idle time
// reads: across the interval, the ticks the whole machine spent, less those it spent idle or waiting on a disk, over
// all it spent, of the CPUs it lists. Guest time, already in user time, is never counted twice, a kernel that writes
// only four states reads by those, and a read whose ticks didn't move forward doesn't read.
func TestTheDefaultSamplerReadsBusyCoresFromProcStat(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name       string
		before     string
		after      string
		busy       float64
		doesntRead string
	}{
		{"every state", procStat(8, 1000, 0, 500, 8000, 200, 0, 0, 0, 300), procStat(8, 2200, 0, 900, 9500, 300, 0, 0, 0, 700), 4, ""},
		{"irq, softirq and steal are busy", procStat(8, 0, 0, 0, 1000, 0, 0, 0, 0, 0), procStat(8, 100, 100, 0, 1400, 0, 50, 50, 100, 0), 4, ""},
		{"four states", "cpu  100 0 100 800\ncpu0 25 0 25 200\ncpu1 25 0 25 200\ncpu2 25 0 25 200\ncpu3 25 0 25 200\ncpu4 0 0 0 0\ncpu5 0 0 0 0\ncpu6 0 0 0 0\ncpu7 0 0 0 0\n",
			"cpu  300 0 300 1400\ncpu0 75 0 75 350\ncpu1 75 0 75 350\ncpu2 75 0 75 350\ncpu3 75 0 75 350\ncpu4 0 0 0 0\ncpu5 0 0 0 0\ncpu6 0 0 0 0\ncpu7 0 0 0 0\n", 3.2, ""},
		{"ticks that didn't move", procStat(8, 1000, 0, 500, 8000, 0, 0, 0, 0, 0), procStat(8, 1000, 0, 500, 8000, 0, 0, 0, 0, 0), 0,
			"/proc/stat's ticks didn't move forward across the interval"},
	} {
		recorded := newRecordedFiles("linux", map[string][]string{"/proc/stat": {test.before, test.before, test.after}})
		clock := newFakeClock()
		sampler, failure := DefaultSampler(recorded.files(), clock.clock(), 8)
		if failure != nil {
			t.Fatalf("%s: the sampler was refused: %v", test.name, failure)
		}
		sample, failure := sampler(t.Context())
		if test.doesntRead != "" {
			if failure == nil || failure.Error() != test.doesntRead {
				t.Errorf("%s: the read answered %+v, %v, want %q", test.name, sample, failure, test.doesntRead)
			}
			continue
		}
		if failure != nil || sample.BusyCores != test.busy || sample.Seconds != 2 || clock.waits != 1 {
			t.Errorf("%s: the read answered %+v, %v after %d waits, want %v busy cores over 2 seconds after one", test.name,
				sample, failure, clock.waits, test.busy)
		}
	}
}

// TestTheDefaultSamplerReadsTheLoadFromProcLoadavg holds a read to the one-minute load /proc/loadavg says after the
// second read of /proc/stat, which goes on past the cores where busy cores stop, and to no load at all when the file
// is missing or its first field isn't a load, while the busy cores still read.
func TestTheDefaultSamplerReadsTheLoadFromProcLoadavg(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		loadavg []string
		want    string
	}{
		{"a load past the cores", []string{"19.20 12.04 9.87 25/1203 48211\n"}, "19.2"},
		{"no /proc/loadavg", nil, "none"},
		{"a first field that isn't a load", []string{"busy 1.0 1.0 1/1 1\n"}, "none"},
	} {
		recordings := map[string][]string{"/proc/stat": {procStat(8, 0, 0, 0, 1000, 0, 0, 0, 0, 0),
			procStat(8, 0, 0, 0, 1000, 0, 0, 0, 0, 0), procStat(8, 800, 0, 0, 1000, 0, 0, 0, 0, 0)}}
		if test.loadavg != nil {
			recordings["/proc/loadavg"] = test.loadavg
		}
		sampler, failure := DefaultSampler(newRecordedFiles("linux", recordings).files(), newFakeClock().clock(), 8)
		if failure != nil {
			t.Fatalf("%s: the sampler was refused: %v", test.name, failure)
		}
		sample, failure := sampler(t.Context())
		load := "none"
		if sample.Load != nil {
			load = fmt.Sprint(*sample.Load)
		}
		if failure != nil || sample.BusyCores != 8 || load != test.want {
			t.Errorf("%s: the read answered %v busy cores, load %s, %v, want 8 busy cores, load %s", test.name, sample.BusyCores,
				load, failure, test.want)
		}
	}
}

// recordedLoadavg is the sysctl vm.loadavg a Mac of 16 cores answered through syscall.Sysctl, its last zero byte
// trimmed as Sysctl trims one: loads of 18574, 16971 and 21675 over a scale of 2048, sysctl's { 9.07 8.29 10.58 }.
var recordedLoadavg = []byte{142, 72, 0, 0, 75, 66, 0, 0, 171, 84, 0, 0, 0, 0, 0, 0, 0, 8, 0, 0, 0, 0, 0}

// TestTheLoadSamplerReadsTheLoadOnDarwinAndLinux holds LoadSampler to the one-minute load each system keeps: on darwin
// the sysctl vm.loadavg, its struct decoded whether or not Sysctl trimmed its last zero byte, and on linux
// /proc/loadavg, each read at once, with no busy cores read, over the minute the load average spans. A read whose
// context has already ended still answers, since a read that waited on nothing never meets the end. A read too short
// to hold the struct, a scale of zero, and a system it reads nothing of are refused before anything waits, never read
// as a load.
func TestTheLoadSamplerReadsTheLoadOnDarwinAndLinux(t *testing.T) {
	t.Parallel()
	sysctl := func(raw []byte) func(string) ([]byte, error) {
		return func(name string) ([]byte, error) {
			if name != "vm.loadavg" {
				return nil, fmt.Errorf("no sysctl %s on the test Mac", name)
			}
			return raw, nil
		}
	}
	zeroScale := append(slices.Clone(recordedLoadavg[:16]), 0, 0, 0, 0, 0, 0, 0, 0)
	for _, test := range []struct {
		name    string
		files   MachineFiles
		load    float64
		refused string
	}{
		{"darwin, its last byte trimmed", MachineFiles{System: "darwin", Sysctl: sysctl(recordedLoadavg)}, 18574.0 / 2048, ""},
		{"darwin, whole", MachineFiles{System: "darwin", Sysctl: sysctl(append(slices.Clone(recordedLoadavg), 0))}, 18574.0 / 2048, ""},
		{"linux", newRecordedFiles("linux", map[string][]string{"/proc/loadavg": {"19.20 12.04 9.87 25/1203 48211\n"}}).files(), 19.2, ""},
		{"darwin, a short read", MachineFiles{System: "darwin", Sysctl: sysctl(recordedLoadavg[:20])}, 0,
			"the machine's load can't be read on darwin"},
		{"darwin, a scale of zero", MachineFiles{System: "darwin", Sysctl: sysctl(zeroScale)}, 0,
			"the machine's load can't be read on darwin"},
		{"darwin, no sysctl", MachineFiles{System: "darwin", ReadFile: func(string) ([]byte, error) { return nil, fs.ErrNotExist }}, 0,
			"the machine's load can't be read on darwin"},
		{"another system", MachineFiles{System: "plan9", Sysctl: sysctl(recordedLoadavg)}, 0,
			"the machine's load can't be read on plan9"},
	} {
		sampler, failure := LoadSampler(test.files)
		if test.refused != "" {
			if failure == nil || !strings.HasPrefix(failure.Error(), test.refused) {
				t.Errorf("%s: the sampler answered %v, want refused saying %q", test.name, failure, test.refused)
			}
			continue
		}
		if failure != nil {
			t.Fatalf("%s: the sampler was refused: %v", test.name, failure)
		}
		ended, end := context.WithCancel(t.Context())
		end()
		sample, failure := sampler(ended)
		if failure != nil || sample.Load == nil || *sample.Load != test.load || !math.IsNaN(sample.BusyCores) ||
			sample.Seconds != 60 {
			t.Errorf("%s: the read answered %+v, %v, want load %v, no busy cores, over 60 seconds, at once", test.name,
				sample, failure, test.load)
		}
		if _, took := read(t.Context(), sampler, 16); took {
			t.Errorf("%s: a measurement took a sample of the load alone as a read of its busy cores", test.name)
		}
	}
}

// TestTheDefaultsAreTheThresholdsASchemaFourProjectJudgedBy pins the quiet's defaults to the ones a project on schema
// 4 judged its machine by, so its numbers don't move when it reads its machine here: a quarter of the cores, three
// minutes to settle, five seconds after a read that failed, and a read over two seconds.
func TestTheDefaultsAreTheThresholdsASchemaFourProjectJudgedBy(t *testing.T) {
	t.Parallel()
	if DefaultQuietShare != 0.25 || DefaultSettle != 180*time.Second || DefaultPause != 5*time.Second || DefaultInterval != 2*time.Second {
		t.Errorf("the defaults are a share of %v, a settle of %s, a pause of %s and an interval of %s", DefaultQuietShare,
			DefaultSettle, DefaultPause, DefaultInterval)
	}
}

// tickingMachine is a Linux machine of 8 CPUs whose /proc/stat moves on 800 ticks at each read, busy of them busy,
// so a sample, the ticks between two reads, says busy over 100 of its cores are busy: busyBefore for its first
// readsBefore reads and busyAfter from then on. Its busy share changes at a read rather than at a store from another
// goroutine, so every sample falls wholly on one side and an average of samples is exact however the reads are
// scheduled. reads counts its reads.
type tickingMachine struct {
	busyBefore  uint64
	busyAfter   uint64
	readsBefore int64
	reads       atomic.Int64
	mutex       sync.Mutex
	user        uint64
	idle        uint64
}

func (machine *tickingMachine) files() MachineFiles {
	return MachineFiles{System: "linux", ReadFile: func(path string) ([]byte, error) {
		if path != "/proc/stat" {
			return nil, &fs.PathError{Op: "open", Path: path, Err: fs.ErrNotExist}
		}
		machine.mutex.Lock()
		defer machine.mutex.Unlock()
		busy := machine.busyBefore
		if machine.reads.Add(1) > machine.readsBefore {
			busy = machine.busyAfter
		}
		machine.user += busy
		machine.idle += 800 - busy
		return []byte(procStat(8, machine.user, 0, 0, machine.idle, 0, 0, 0, 0, 0)), nil
	}}
}

// readsBeforeTheMeasurement are the reads of /proc/stat a measurement makes before it watches the machine: one when
// the default sampler is made, to see it can read the machine, and two for settle's one sample of a machine that is
// already quiet. Every read after them is the watcher's, while the measurement runs.
const readsBeforeTheMeasurement = 3

// TestAMeasurementThatHandsNoSamplerReadsTheMachine holds the default in use: a measurement that hands no sampler on a
// machine it can read settles and is judged by what the machine's own files say, quiet when one of its eight cores is
// busy, and NotNow when six are while it measures.
func TestAMeasurementThatHandsNoSamplerReadsTheMachine(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name      string
		busyAfter uint64
		exit      int
		reason    string
	}{
		{"quiet", 100, 0, ""},
		{"busy while it measured", 600, 75, "other processes kept 6.00 of its 8 cores busy on average while the measurement ran"},
	} {
		machine := &tickingMachine{busyBefore: 100, busyAfter: test.busyAfter, readsBefore: readsBeforeTheMeasurement}
		clock := newFakeClock()
		var calls atomic.Int64
		measurement := Measurement{Commit: commitNow, Machine: bench, Files: machine.files(), Clock: clock.clock(),
			Take: func(taking context.Context) (Taken, error) {
				calls.Add(1)
				// At least two whole samples while it runs, each two reads of the file. Every one of them is the watcher's,
				// so each says busyAfter however many there are.
				for machine.reads.Load() < readsBeforeTheMeasurement+4 && taking.Err() == nil {
					runtime.Gosched()
				}
				return Taken{Groups: []GroupTaken{buildTaken([]float64{1, 1, 1}, []float64{1, 1, 1}), sizeTaken(1)}}, nil
			}}
		result := runMeasure(t, timeDeclaration(), measurement, nil)
		if result.exit != test.exit || !strings.Contains(result.reason(), test.reason) || calls.Load() != 1 {
			t.Errorf("%s: the run exited %d saying %q and took %d times, want %d", test.name, result.exit, result.reason(),
				calls.Load(), test.exit)
		}
	}
}

// TestAProjectsOwnSamplerIsRead holds that a sampler the project hands is the one read, and the machine's files are
// never: a measurement on a system the default can't read still measures with its own.
func TestAProjectsOwnSamplerIsRead(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	measurement, sampler, _ := quietMeasurement(Taken{Groups: []GroupTaken{
		buildTaken([]float64{1, 1, 1}, []float64{1, 1, 1}), sizeTaken(1),
	}}, &calls)
	unread := newRecordedFiles("darwin", nil)
	measurement.Files = unread.files()
	result := runMeasure(t, timeDeclaration(), measurement, nil)
	if result.exit != 0 || sampler.reads.Load() == 0 || len(unread.reads) != 0 {
		t.Errorf("the run exited %d saying %q, its own sampler read %d times and the files %v", result.exit, result.reason(),
			sampler.reads.Load(), unread.reads)
	}
}
