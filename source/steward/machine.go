package steward

import (
	"bufio"
	"context"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/system-inc/steward-go/source/report"
)

// MachineReader is how a run reads the machine it runs on, for the report's Machine object: the commands it
// runs and the files it reads. FromProcess wires the real ones; a test hands fakes, so no test runs sysctl or
// reads /proc. Its zero value reads nothing, and a run that reads nothing writes no Machine at all, since an
// object with no fields would say only that nothing was read.
type MachineReader struct {
	// System is the operating system as Go's runtime names it (runtime.GOOS), which says what is read: sysctl
	// and sw_vers on darwin, files under /proc and /etc on linux, and on any other only Cores.
	System string
	// Command runs one program, name handed arguments, with variables set beside the process's own, and answers
	// what it printed on standard output. It stops the program when bounded ends.
	Command func(bounded context.Context, name string, variables map[string]string, arguments ...string) ([]byte, error)
	// ReadFile reads one file whole.
	ReadFile func(path string) ([]byte, error)
	// Cores is how many processors Go's runtime knows of, read only on a system that has no read of its own.
	Cores func() int
	// Bound is how long one read may take before its field is left out. Zero is machineReadBound.
	Bound time.Duration
}

// VersionCommand is how to ask a toolchain which version it is: a program and its arguments, whose output's
// first line holds the version, as `swift --version` or `node --version` print it.
type VersionCommand struct {
	// Name is the program, found on the path the steward runs with, or named by its whole path.
	Name      string
	Arguments []string
	// Variables are set for the program beside the process's own.
	Variables map[string]string
}

// goVersionCommand asks go its own version when the project declares go and names no other way. GOTOOLCHAIN
// set to local keeps go from switching to the toolchain a go.mod names, so the version is the one installed;
// GOENV set to off keeps a person's own go env file from changing that.
var goVersionCommand = VersionCommand{
	Name:      "go",
	Arguments: []string{"env", "GOVERSION"},
	Variables: map[string]string{"GOTOOLCHAIN": "local", "GOENV": "off"},
}

// machineReadBound is how long one read of the machine may run before it is stopped and its field left out, so
// a command that hangs costs the run seconds and never its report. The reads run side by side, so the whole
// read takes as long as its slowest read, and at most this.
const machineReadBound = 5 * time.Second

// The programs a Mac's reads run, by their whole paths, since a runner may hand a path without the sbin
// directories.
const (
	machineSysctl         = "/usr/sbin/sysctl"
	machineSystemVersions = "/usr/bin/sw_vers"
)

// The files a Linux machine's reads take.
const (
	machineProcessorInfo = "/proc/cpuinfo"
	machineMemoryInfo    = "/proc/meminfo"
	machineLoadAverage   = "/proc/loadavg"
	machineSystemRelease = "/etc/os-release"
)

// largestCount is the largest count a report holds, 2^53 - 1, so a number read past it is left out rather
// than written as a count a reader refuses.
const largestCount = 1<<53 - 1

// The patterns each text read from the machine is held to before the report says it. None holds a `/` that
// could start a path, a `:` or an `@` that could make an address, or anything that isn't printable, so a
// machine that answers with something unexpected has that field left out.
var (
	// machineModelPattern is a model's name as the hardware gives it: `Mac16,9`, `Raspberry Pi 4 Model B Rev 1.4`.
	machineModelPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ,._()+-]{0,63}$`)
	// machineChipPattern is a processor's brand: `Apple M4 Max`, `AMD EPYC 7763 64-Core Processor`, and Intel's
	// `Intel(R) Core(TM) i9-9980HK CPU @ 2.40GHz`, whose `@` is taken only before a clock speed.
	machineChipPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ,._()+-]{0,63}( @ [0-9]{1,2}\.[0-9]{1,3}GHz)?$`)
	// machineSystemPattern is a system's name as /etc/os-release's NAME gives it: `Ubuntu`, `Fedora Linux`, and
	// `Debian GNU/Linux`, whose one `/` can't start a path since the name starts with a letter or digit.
	machineSystemPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._()+-]{0,47}(/[A-Za-z0-9][A-Za-z0-9 ._()+-]{0,15})?$`)
	// machineSystemVersionPattern is a system's version: sw_vers's `27.2`, os-release's VERSION_ID `24.04`.
	machineSystemVersionPattern = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z._-]{0,31}$`)
	// machineCountPattern is a whole number as sysctl and /proc print one.
	machineCountPattern = regexp.MustCompile(`^[0-9]{1,16}$`)
	// machineLoadPattern is a load average as sysctl and /proc/loadavg print one.
	machineLoadPattern = regexp.MustCompile(`^[0-9]{1,6}(\.[0-9]{1,6})?$`)
	// machineVersionPattern is a toolchain's version once a leading word such as go's `go` or node's `v` is
	// taken off: `1.27.4`, `6.1`, and a prerelease such as `1.28rc1` or `22.3.0-nightly`.
	machineVersionPattern = regexp.MustCompile(`^[0-9]{1,8}(\.[0-9]{1,8}){1,3}([-+]?[A-Za-z][0-9A-Za-z]{0,15}(\.[0-9A-Za-z]{1,15}){0,3})?$`)
)

// startMachineRead reads the machine on its own goroutines, for a run whose steps are about to begin, and
// answers a channel that delivers what was read once every read has answered or run out its bound: nil when
// nothing was read. Cancelling parent stops every read still running, as a run refused before any step does.
func startMachineRead(parent context.Context, reader MachineReader, project Project) <-chan *report.Machine {
	read := make(chan *report.Machine, 1)
	go func() {
		read <- readMachine(parent, reader, project)
	}()
	return read
}

// readMachine reads each field of the machine by its own command or file, all side by side, each bounded in
// time and held to its pattern. A field whose read failed, ran out its bound, or doesn't fit is left out, and
// nothing is defaulted. It answers nil when nothing was read.
func readMachine(parent context.Context, reader MachineReader, project Project) *report.Machine {
	reading := machineReading{parent: parent, reader: reader}
	if reading.reader.Bound <= 0 {
		reading.reader.Bound = machineReadBound
	}
	machine := report.Machine{}
	// Each goroutine writes its own fields of machine, and machine is read only once the group has waited.
	var group sync.WaitGroup
	switch reader.System {
	case "darwin":
		// The platform's own name: a steward built for darwin runs on nothing else.
		machine.OperatingSystem = new("macOS")
		group.Go(func() { machine.Model = matched(reading.sysctl("hw.model"), machineModelPattern) })
		group.Go(func() { machine.Chip = matched(reading.sysctl("machdep.cpu.brand_string"), machineChipPattern) })
		group.Go(func() { machine.Cores = countOf(reading.sysctl("hw.ncpu")) })
		group.Go(func() { machine.MemoryBytes = countOf(reading.sysctl("hw.memsize")) })
		group.Go(func() {
			machine.OperatingSystemVersion = matched(reading.command(machineSystemVersions, nil, "-productVersion"), machineSystemVersionPattern)
		})
		// "{ 3.12 2.90 2.71 }": the first of the three is the one-minute load.
		group.Go(func() { machine.Load = loadOf(firstField(strings.Trim(reading.sysctl("vm.loadavg"), "{} "))) })
	case "linux":
		group.Go(func() {
			cpuInfo := reading.file(machineProcessorInfo)
			// x86 names its processor in "model name", and a board such as a Raspberry Pi names itself in "Model".
			machine.Chip = matched(firstValue(cpuInfo, ":", "model name"), machineChipPattern)
			machine.Model = matched(firstValue(cpuInfo, ":", "Model"), machineModelPattern)
			machine.Cores = processorsIn(cpuInfo)
		})
		group.Go(func() {
			// "MemTotal:       16303428 kB", in kibibytes whatever the unit says.
			total := strings.Fields(firstValue(reading.file(machineMemoryInfo), ":", "MemTotal"))
			if len(total) == 2 && total[1] == "kB" {
				if kibibytes := countOf(total[0]); kibibytes != nil && *kibibytes <= largestCount/1024 {
					machine.MemoryBytes = new(*kibibytes * 1024)
				}
			}
		})
		group.Go(func() {
			osRelease := reading.file(machineSystemRelease)
			machine.OperatingSystem = matched(unquoted(firstValue(osRelease, "=", "NAME")), machineSystemPattern)
			machine.OperatingSystemVersion = matched(unquoted(firstValue(osRelease, "=", "VERSION_ID")), machineSystemVersionPattern)
		})
		// "0.52 0.58 0.59 1/389 12345": the first is the one-minute load.
		group.Go(func() { machine.Load = loadOf(firstField(reading.file(machineLoadAverage))) })
	default:
		// A system with no read of its own says only what Go's runtime knows, and guesses nothing else.
		if reader.Cores != nil {
			if cores := reader.Cores(); cores > 0 {
				machine.Cores = new(uint64(cores))
			}
		}
	}

	var toolchainsMutex sync.Mutex
	toolchains := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(project.Toolchains)) {
		asked, named := project.ToolchainVersions[name]
		switch {
		case named:
		case name == "go":
			asked = goVersionCommand
		default:
			// The project names no way to ask this toolchain its version, so the report leaves it out.
			continue
		}
		group.Go(func() {
			version := versionIn(reading.command(asked.Name, asked.Variables, asked.Arguments...))
			if version == "" {
				return
			}
			toolchainsMutex.Lock()
			defer toolchainsMutex.Unlock()
			toolchains[name] = version
		})
	}
	group.Wait()
	if len(toolchains) > 0 {
		machine.Toolchains = toolchains
	}
	if machine.Model == nil && machine.Chip == nil && machine.Cores == nil && machine.MemoryBytes == nil &&
		machine.OperatingSystem == nil && machine.OperatingSystemVersion == nil && machine.Load == nil &&
		machine.Toolchains == nil {
		return nil
	}
	return &machine
}

// machineReading is one read of the machine: the reader it reads through, each read bounded by its Bound,
// and parent, whose end stops every read.
type machineReading struct {
	parent context.Context
	reader MachineReader
}

// command is what a program printed, trimmed, or empty when the reader runs no commands, the program failed,
// or it ran out its bound. The bound is kept here as well as handed to the program, so a reader that doesn't
// listen to its context still costs the run no more than the bound.
func (reading machineReading) command(name string, variables map[string]string, arguments ...string) string {
	if reading.reader.Command == nil || name == "" {
		return ""
	}
	bounded, cancel := context.WithTimeout(reading.parent, reading.reader.Bound)
	defer cancel()
	return readWithin(bounded, func() ([]byte, error) {
		return reading.reader.Command(bounded, name, variables, arguments...)
	})
}

// sysctl is the value of one sysctl key, as `sysctl -n` prints it.
func (reading machineReading) sysctl(key string) string {
	return reading.command(machineSysctl, nil, "-n", key)
}

// file is a file's text, trimmed, or empty when the reader reads no files, the read failed, or it ran out its
// bound.
func (reading machineReading) file(path string) string {
	if reading.reader.ReadFile == nil {
		return ""
	}
	bounded, cancel := context.WithTimeout(reading.parent, reading.reader.Bound)
	defer cancel()
	return readWithin(bounded, func() ([]byte, error) {
		return reading.reader.ReadFile(path)
	})
}

// readWithin runs one read on its own goroutine and answers its text, trimmed, or empty when it failed or
// bounded ended first. The channel holds one answer, so a read that answers after its bound leaves no
// goroutine waiting to hand it over.
func readWithin(bounded context.Context, read func() ([]byte, error)) string {
	answered := make(chan string, 1)
	go func() {
		output, failure := read()
		if failure != nil {
			answered <- ""
			return
		}
		answered <- strings.TrimSpace(string(output))
	}()
	select {
	case text := <-answered:
		// A read that answered just as its bound ended may still have been stopped, so its text is kept only
		// when the bound hadn't ended.
		if bounded.Err() != nil {
			return ""
		}
		return text
	case <-bounded.Done():
		return ""
	}
}

// matched is text when it fits pattern, and nil otherwise.
func matched(text string, pattern *regexp.Regexp) *string {
	if !pattern.MatchString(text) {
		return nil
	}
	return new(text)
}

// countOf is a whole number above zero that a report holds as a count, or nil for anything else.
func countOf(text string) *uint64 {
	if !machineCountPattern.MatchString(text) {
		return nil
	}
	// The pattern holds at most 16 digits, which always parse.
	value, _ := strconv.ParseUint(text, 10, 64)
	if value == 0 || value > largestCount {
		return nil
	}
	return new(value)
}

// loadOf is a load average, rounded to hundredths, or nil when text isn't one.
func loadOf(text string) *float64 {
	if !machineLoadPattern.MatchString(text) {
		return nil
	}
	// The pattern holds digits and at most one point, which always parse.
	value, _ := strconv.ParseFloat(text, 64)
	return new(math.Round(value*100) / 100)
}

// firstField is text's first whitespace-separated field, or empty when it has none.
func firstField(text string) string {
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return ""
	}
	return fields[0]
}

// firstValue is the value of the first line of text whose key, before separator and trimmed, is key: the
// form of /proc/cpuinfo's "model name\t: Apple M4" and os-release's "NAME=Ubuntu". Empty when no line has it.
func firstValue(text string, separator string, key string) string {
	lines := bufio.NewScanner(strings.NewReader(text))
	for lines.Scan() {
		lineKey, value, found := strings.Cut(lines.Text(), separator)
		if found && strings.TrimSpace(lineKey) == key {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

// processorsIn is how many processors /proc/cpuinfo lists, one "processor" line each, or nil for none.
func processorsIn(cpuInfo string) *uint64 {
	var processors uint64
	lines := bufio.NewScanner(strings.NewReader(cpuInfo))
	for lines.Scan() {
		key, _, found := strings.Cut(lines.Text(), ":")
		if found && strings.TrimSpace(key) == "processor" {
			processors++
		}
	}
	if processors == 0 {
		return nil
	}
	return new(processors)
}

// unquoted is an os-release value without the one pair of quotes around it, as the file may write it. A value
// with an escape in it keeps its backslash, which no pattern takes, so it is left out rather than misread.
func unquoted(value string) string {
	if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0] {
		return value[1 : len(value)-1]
	}
	return value
}

// versionIn is the version a toolchain printed on its output's first line: the first field that reads as a
// version once a leading word such as go's `go` or node's `v` is taken off, as in `go1.27.4`, `v22.3.0` or
// `Apple Swift version 6.1 (swiftlang-6.1.0.110.21)`. Empty when no field does.
func versionIn(output string) string {
	firstLine, _, _ := strings.Cut(output, "\n")
	for _, field := range strings.Fields(firstLine) {
		version := strings.TrimLeft(field, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz")
		if len(version) <= 64 && machineVersionPattern.MatchString(version) {
			return version
		}
	}
	return ""
}

// checkToolchainVersions refuses a way to ask a toolchain's version that names no toolchain the project
// declares, or names no program, since a declaration that says one thing and a report that reads another
// would mislead whoever compares them.
func checkToolchainVersions(project Project) error {
	for _, name := range slices.Sorted(maps.Keys(project.ToolchainVersions)) {
		if _, declared := project.Toolchains[name]; !declared {
			return fmt.Errorf("the project names a way to ask the toolchain %q its version, and doesn't declare that toolchain", name)
		}
		if project.ToolchainVersions[name].Name == "" {
			return fmt.Errorf("the project's way to ask the toolchain %q its version names no program", name)
		}
	}
	return nil
}
