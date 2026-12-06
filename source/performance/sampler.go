package performance

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

// MachineFiles is how DefaultSampler and LoadSampler read the machine: the system it runs on, as Go's runtime names
// it, a read of one of the system's own files, and a read of one of its sysctl values, raw, as darwin keeps its load.
// Its zero value is the running system's; a test hands recorded reads, so no test reads the machine it runs on. A
// test that hands ReadFile alone reads no sysctl value.
type MachineFiles struct {
	System   string
	ReadFile func(path string) ([]byte, error)
	Sysctl   func(name string) ([]byte, error)
}

// orRunning is files, or the running system's when files is the zero value.
func (files MachineFiles) orRunning() MachineFiles {
	if files.ReadFile == nil && files.Sysctl == nil {
		return MachineFiles{System: runtime.GOOS, ReadFile: os.ReadFile, Sysctl: runningSysctl}
	}
	return files
}

// DefaultInterval is how long one of DefaultSampler's reads spans: two seconds, the interval a project on schema 4
// sampled its machine's CPU over, so its numbers judge the same way on this sampler.
const DefaultInterval = 2 * time.Second

// procStatPath is where Linux says how long its CPUs have spent in each state since boot.
const procStatPath = "/proc/stat"

// procLoadAveragePath is where Linux says its load averages: "0.52 0.58 0.59 1/389 12345", the first over the last
// minute.
const procLoadAveragePath = "/proc/loadavg"

// sysctlLoadAverage is the sysctl value darwin keeps its load averages in, a struct loadavg: three fixed-point loads,
// each a uint32, the first over the last minute, then their scale, a long, so a load is its fixed point over the
// scale. On a 64-bit Mac the struct is 24 bytes, the scale at 16 after 4 bytes of padding, little-endian.
const sysctlLoadAverage = "vm.loadavg"

// loadAverageSpan is the span of the one-minute load average readLoad reads.
const loadAverageSpan = time.Minute

// procStatCore is a line of /proc/stat for one CPU of its own: cpu0, cpu1 and on.
var procStatCore = regexp.MustCompile(`^cpu[0-9]+\s`)

// cpuTicks is the whole machine's CPU time since boot, in ticks: all of it, and the part no process ran.
type cpuTicks struct {
	total uint64
	idle  uint64
}

// readProcStat reads /proc/stat's text: the whole machine's ticks, from its first line, and how many CPUs it lists,
// one line each, as a machine's logical CPUs. The first line's states are user, nice, system, idle, iowait, irq,
// softirq and steal; idle and iowait are a CPU that ran nothing, as a sampler that reads a share of idle time counts
// them. The guest states after steal are already counted in user and nice, so they are left out. A kernel that writes
// only the first four states is read by those.
func readProcStat(text []byte) (cpuTicks, int, error) {
	first, rest, _ := bytes.Cut(text, []byte("\n"))
	fields := strings.Fields(string(first))
	if len(fields) < 5 || fields[0] != "cpu" {
		return cpuTicks{}, 0, fmt.Errorf("%s's first line %q isn't its whole-machine line", procStatPath, first)
	}
	ticks := cpuTicks{}
	for index, field := range fields[1:min(len(fields), 9)] {
		value, failure := strconv.ParseUint(field, 10, 64)
		if failure != nil {
			return cpuTicks{}, 0, fmt.Errorf("%s's whole-machine line %q doesn't read as ticks", procStatPath, first)
		}
		ticks.total += value
		// The fourth state is idle and the fifth iowait.
		if index == 3 || index == 4 {
			ticks.idle += value
		}
	}
	cores := 0
	for line := range strings.SplitSeq(string(rest), "\n") {
		if procStatCore.MatchString(line) {
			cores++
		}
	}
	if cores == 0 {
		return cpuTicks{}, 0, fmt.Errorf("%s lists no CPU of its own", procStatPath)
	}
	return ticks, cores, nil
}

// readLoadAverage is the one-minute load /proc/loadavg's text says, or nil when its first field isn't a load.
func readLoadAverage(text []byte) *float64 {
	fields := strings.Fields(string(text))
	if len(fields) == 0 {
		return nil
	}
	load, failure := strconv.ParseFloat(fields[0], 64)
	if failure != nil || math.IsNaN(load) || math.IsInf(load, 0) || load < 0 {
		return nil
	}
	return &load
}

// decodeLoadAverage is the one-minute load a raw struct loadavg says, or nil when it isn't one: a read of another
// length, or a scale of zero. syscall.Sysctl drops one zero byte that ends a value, as it would a string's NUL, and a
// scale's high bytes are zero, so 23 bytes are the struct with its last byte dropped, and it is put back.
func decodeLoadAverage(raw []byte) *float64 {
	if len(raw) == 23 {
		raw = append(slices.Clone(raw), 0)
	}
	if len(raw) != 24 {
		return nil
	}
	scale := binary.LittleEndian.Uint64(raw[16:24])
	if scale == 0 {
		return nil
	}
	load := float64(binary.LittleEndian.Uint32(raw[0:4])) / float64(scale)
	return &load
}

// readLoad is the machine's one-minute load as its system keeps it: /proc/loadavg on linux, the sysctl vm.loadavg on
// darwin, and nil on any other or when the read fails or doesn't parse.
func readLoad(files MachineFiles) *float64 {
	switch {
	case files.System == "linux" && files.ReadFile != nil:
		text, failure := files.ReadFile(procLoadAveragePath)
		if failure != nil {
			return nil
		}
		return readLoadAverage(text)
	case files.System == "darwin" && files.Sysctl != nil:
		raw, failure := files.Sysctl(sysctlLoadAverage)
		if failure != nil {
			return nil
		}
		return decodeLoadAverage(raw)
	}
	return nil
}

// LoadSampler is a sampler of the machine's load alone, on linux from /proc/loadavg and on darwin from the sysctl
// vm.loadavg, for a judge of the load such as a go test's budgets. It reads at once, with no interval before the
// read: the one-minute load average is the system's own average over the last minute, so a wait adds time and nothing
// to the reading, and each sample's Seconds is the minute it spans. It reads no busy cores, so each sample's BusyCores
// is NaN, which a measurement refuses as no read at all: handed to a measurement, it never reads a machine as quiet. A
// read whose load can't be read fails. It reads the load once before it answers, so a system it reads nothing of, or
// one whose read fails, is refused before anything waits on it.
func LoadSampler(files MachineFiles) (Sampler, error) {
	files = files.orRunning()
	if readLoad(files) == nil {
		return nil, fmt.Errorf("the machine's load can't be read on %s, where this package reads /proc/loadavg on linux "+
			"and the sysctl %s on darwin", files.System, sysctlLoadAverage)
	}
	return func(context.Context) (Sample, error) {
		load := readLoad(files)
		if load == nil {
			return Sample{}, fmt.Errorf("the machine's load can't be read on %s", files.System)
		}
		return Sample{BusyCores: math.NaN(), Seconds: loadAverageSpan.Seconds(), Load: load}, nil
	}, nil
}

// DefaultSampler is the sampler a measurement that hands none reads: the machine's own report of its CPU time, read
// twice an interval apart, its busy share across them as busy cores of the cores it lists, and its one-minute load
// as readLoad says it after the second read, left nil when it can't be read, since a measurement judges by busy cores
// alone. It reads files the system keeps and runs no program. It reads Linux's /proc/stat. On any other system,
// darwin among them, it can't read the machine's busy cores: darwin keeps its CPU ticks behind a Mach call the
// standard library doesn't reach, and its load average, which LoadSampler reads, lags what runs by a minute, too slow
// to judge a measurement by. A machine it can't read is refused, never read as quiet. It reads the machine once before
// it answers, so one whose file is missing, doesn't parse, or lists other cores than cores is refused before anything
// waits on it.
func DefaultSampler(files MachineFiles, clock Clock, cores int) (Sampler, error) {
	files = files.orRunning()
	if files.System != "linux" {
		return nil, fmt.Errorf("the machine's CPU can't be read on %s, where this package reads no file that says how busy "+
			"it is; a project measuring there hands its own Sampler", files.System)
	}
	read := func() (cpuTicks, error) {
		text, failure := files.ReadFile(procStatPath)
		if failure != nil {
			return cpuTicks{}, fmt.Errorf("%s can't be read: %w", procStatPath, failure)
		}
		ticks, listed, failure := readProcStat(text)
		if failure != nil {
			return cpuTicks{}, failure
		}
		if listed != cores {
			return cpuTicks{}, fmt.Errorf("%s lists %d CPUs, and the machine measured says %d cores", procStatPath, listed, cores)
		}
		return ticks, nil
	}
	if _, failure := read(); failure != nil {
		return nil, failure
	}
	return func(sampling context.Context) (Sample, error) {
		started := clock.now()
		before, failure := read()
		if failure != nil {
			return Sample{}, failure
		}
		if failure := clock.wait(sampling, DefaultInterval); failure != nil {
			return Sample{}, failure
		}
		after, failure := read()
		if failure != nil {
			return Sample{}, failure
		}
		if after.total <= before.total || after.idle < before.idle || after.total-before.total < after.idle-before.idle {
			return Sample{}, errors.New(procStatPath + "'s ticks didn't move forward across the interval")
		}
		spent := float64(after.total - before.total)
		idle := float64(after.idle - before.idle)
		sample := Sample{BusyCores: (spent - idle) / spent * float64(cores), Seconds: clock.now().Sub(started).Seconds()}
		sample.Load = readLoad(files)
		return sample, nil
	}, nil
}
