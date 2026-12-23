package steward_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// fakeMachine answers a run's reads of the machine from what it is given, never from the machine the test
// runs on: each command, its name and arguments joined by spaces, to what it prints, and each file to its text.
// A command or file it isn't given fails, as one the machine doesn't have would.
type fakeMachine struct {
	system   string
	commands map[string]string
	files    map[string]string
	cores    int
	bound    time.Duration
	// hang names the commands that never answer on their own: each waits for its context to end, or, when it
	// is in ignoring, for the test to end, as a reader that doesn't listen to its context would.
	hang     map[string]bool
	ignoring map[string]bool
	released chan struct{}

	mutex sync.Mutex
	// asked keeps each command run with the variables it was handed, joined as name=value.
	asked map[string][]string
}

var errNotOnMachine = errors.New("not on this machine")

func (fake *fakeMachine) reader(t *testing.T) steward.MachineReader {
	fake.released = make(chan struct{})
	t.Cleanup(func() { close(fake.released) })
	fake.asked = map[string][]string{}
	reader := steward.MachineReader{System: fake.system, Bound: fake.bound}
	reader.Command = func(bounded context.Context, name string, variables map[string]string, arguments ...string) ([]byte, error) {
		command := strings.Join(append([]string{name}, arguments...), " ")
		given := []string{}
		for variable, value := range variables {
			given = append(given, variable+"="+value)
		}
		fake.mutex.Lock()
		fake.asked[command] = given
		fake.mutex.Unlock()
		switch {
		case fake.ignoring[command]:
			<-fake.released
			return nil, errNotOnMachine
		case fake.hang[command]:
			<-bounded.Done()
			return nil, bounded.Err()
		}
		output, found := fake.commands[command]
		if !found {
			return nil, errNotOnMachine
		}
		return []byte(output), nil
	}
	reader.ReadFile = func(path string) ([]byte, error) {
		text, found := fake.files[path]
		if !found {
			return nil, errNotOnMachine
		}
		return []byte(text), nil
	}
	if fake.cores > 0 {
		reader.Cores = func() int { return fake.cores }
	}
	return reader
}

// macCommands are what a Mac's reads print.
func macCommands() map[string]string {
	return map[string]string{
		"/usr/sbin/sysctl -n hw.model":                 "Mac16,9\n",
		"/usr/sbin/sysctl -n machdep.cpu.brand_string": "Apple M4 Max\n",
		"/usr/sbin/sysctl -n hw.ncpu":                  "16\n",
		"/usr/sbin/sysctl -n hw.memsize":               "68719476736\n",
		"/usr/sbin/sysctl -n vm.loadavg":               "{ 2.438 2.90 2.71 }\n",
		"/usr/bin/sw_vers -productVersion":             "27.2\n",
		"go env GOVERSION":                             "go1.27.4\n",
		"swift --version":                              "Apple Swift version 6.1 (swiftlang-6.1.0.110.21 clang-1700.0.13.3)\nTarget: arm64-apple-macosx27.0\n",
	}
}

// runOnMachine runs verify with one passing step on the machine fake answers for, and answers the run and the
// report's objects in a word each, with the Machine it wrote, nil when it wrote none.
func runOnMachine(t *testing.T, project steward.Project, fake *fakeMachine, variables map[string]string) (int, []string, *report.Machine, time.Duration) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	began := time.Now()
	exit := steward.Run(project, []string{"verify"}, steward.Environment{
		StandardOutput:   &stdout,
		StandardError:    &stderr,
		Variables:        variables,
		WorkingDirectory: t.TempDir(),
		Now:              fakeClock(),
		Machine:          fake.reader(t),
	})
	took := time.Since(began)
	result := ran{exit: exit, stdout: stdout.String(), stderr: stderr.String()}
	read := readLog(t, result)
	var machine *report.Machine
	for _, object := range read.Objects {
		if found, isMachine := object.Object.(report.Machine); isMachine {
			machine = &found
		}
	}
	return exit, describe(read), machine, took
}

func passingProject(toolchains map[string]string, versions map[string]steward.VersionCommand) steward.Project {
	project := verifyProject(steward.Step{Name: "Tests", Phase: report.PhaseTest, Run: func(*steward.Context) error { return nil }})
	project.Toolchains = toolchains
	project.ToolchainVersions = versions
	return project
}

func expectMachine(t *testing.T, got *report.Machine, want report.Machine) {
	t.Helper()
	if got == nil {
		t.Fatalf("the report holds no Machine, want %s", machineWords(want))
	}
	if !reflect.DeepEqual(*got, want) {
		t.Errorf("Machine differs\n got: %s\nwant: %s", machineWords(*got), machineWords(want))
	}
}

// machineWords says a Machine with its pointers read, so a difference shows the values.
func machineWords(machine report.Machine) string {
	text := func(value *string) string {
		if value == nil {
			return "absent"
		}
		return fmt.Sprintf("%q", *value)
	}
	count := func(value *uint64) string {
		if value == nil {
			return "absent"
		}
		return fmt.Sprint(*value)
	}
	load := "absent"
	if machine.Load != nil {
		load = fmt.Sprint(*machine.Load)
	}
	return fmt.Sprintf("model=%s chip=%s cores=%s memoryBytes=%s os=%s osVersion=%s load=%s toolchains=%v",
		text(machine.Model), text(machine.Chip), count(machine.Cores), count(machine.MemoryBytes),
		text(machine.OperatingSystem), text(machine.OperatingSystemVersion), load, machine.Toolchains)
}

// TestMachineOnAMac reads every field from a Mac's commands, asks go with GOTOOLCHAIN=local, asks swift the way
// the project names, and leaves out node, which the project declares and names no way to ask.
func TestMachineOnAMac(t *testing.T) {
	t.Parallel()
	fake := &fakeMachine{system: "darwin", commands: macCommands()}
	project := passingProject(
		map[string]string{"go": "1.27.4", "swift": "6.1", "node": "22.3.0"},
		map[string]steward.VersionCommand{"swift": {Name: "swift", Arguments: []string{"--version"}}},
	)
	exit, objects, machine, _ := runOnMachine(t, project, fake, map[string]string{})
	if exit != 0 {
		t.Fatalf("exit %d, want 0", exit)
	}
	expectMachine(t, machine, report.Machine{
		Model:                  new("Mac16,9"),
		Chip:                   new("Apple M4 Max"),
		Cores:                  new(uint64(16)),
		MemoryBytes:            new(uint64(68719476736)),
		OperatingSystem:        new("macOS"),
		OperatingSystemVersion: new("27.2"),
		Load:                   new(2.44),
		Toolchains:             map[string]string{"go": "1.27.4", "swift": "6.1"},
	})
	fake.mutex.Lock()
	goVariables := strings.Join(slices.Sorted(slices.Values(fake.asked["go env GOVERSION"])), " ")
	_, nodeAsked := fake.asked["node --version"]
	fake.mutex.Unlock()
	if goVariables != "GOENV=off GOTOOLCHAIN=local" {
		t.Errorf("go was asked with %q, want GOENV=off GOTOOLCHAIN=local", goVariables)
	}
	if nodeAsked {
		t.Errorf("node was asked its version, and the project names no way to ask it")
	}
	if want := []string{"Begin Verify", "Machine", "Started Tests", "Ended Tests Passed", "End Passed"}; !reflect.DeepEqual(objects, want) {
		t.Errorf("report %v, want %v", objects, want)
	}
}

// TestMachineOnLinux reads every field from the files a Linux machine keeps, and runs no command but the
// toolchains'.
func TestMachineOnLinux(t *testing.T) {
	t.Parallel()
	fake := &fakeMachine{
		system:   "linux",
		commands: map[string]string{"go env GOVERSION": "go1.28rc1\n"},
		files: map[string]string{
			"/proc/cpuinfo": "processor\t: 0\nvendor_id\t: AuthenticAMD\nmodel\t\t: 1\nmodel name\t: AMD EPYC 7763 64-Core Processor\n\n" +
				"processor\t: 1\nmodel name\t: AMD EPYC 7763 64-Core Processor\n\nprocessor\t: 2\n\nprocessor\t: 3\n",
			"/proc/meminfo":   "MemTotal:       16303428 kB\nMemFree:         1234 kB\n",
			"/proc/loadavg":   "0.52 0.58 0.59 1/389 12345\n",
			"/etc/os-release": "PRETTY_NAME=\"Debian GNU/Linux 12 (bookworm)\"\nNAME=\"Debian GNU/Linux\"\nVERSION_ID=\"12\"\nID=debian\n",
		},
	}
	exit, _, machine, _ := runOnMachine(t, passingProject(map[string]string{"go": "1.28"}, nil), fake, map[string]string{})
	if exit != 0 {
		t.Fatalf("exit %d, want 0", exit)
	}
	expectMachine(t, machine, report.Machine{
		Chip:                   new("AMD EPYC 7763 64-Core Processor"),
		Cores:                  new(uint64(4)),
		MemoryBytes:            new(uint64(16303428 * 1024)),
		OperatingSystem:        new("Debian GNU/Linux"),
		OperatingSystemVersion: new("12"),
		Load:                   new(0.52),
		Toolchains:             map[string]string{"go": "1.28rc1"},
	})
	fake.mutex.Lock()
	defer fake.mutex.Unlock()
	for command := range fake.asked {
		if command != "go env GOVERSION" {
			t.Errorf("a Linux read ran %q, and Linux's facts are read from files", command)
		}
	}
}

// TestMachineElsewhere says only the cores Go's runtime knows on a system with no read of its own.
func TestMachineElsewhere(t *testing.T) {
	t.Parallel()
	fake := &fakeMachine{system: "plan9", commands: macCommands(), cores: 8}
	_, _, machine, _ := runOnMachine(t, passingProject(nil, nil), fake, map[string]string{})
	expectMachine(t, machine, report.Machine{Cores: new(uint64(8))})
}

// TestMachineReadThatHangs leaves out a field whose read runs out its bound, whether the read listens to its
// context or not, and the run stays green and ends. The bound is on the machine's own clock and holds the reads beside
// the hung ones too, so it is long enough that a busy machine answers those within it.
func TestMachineReadThatHangs(t *testing.T) {
	t.Parallel()
	fake := &fakeMachine{
		system:   "darwin",
		commands: macCommands(),
		bound:    2 * time.Second,
		hang:     map[string]bool{"/usr/sbin/sysctl -n hw.model": true},
		ignoring: map[string]bool{"go env GOVERSION": true},
	}
	exit, _, machine, took := runOnMachine(t, passingProject(map[string]string{"go": "1.27.4"}, nil), fake, map[string]string{})
	if exit != 0 {
		t.Fatalf("exit %d, want 0", exit)
	}
	if took > 30*time.Second {
		t.Errorf("the run took %s, and a read is bounded to %s", took, fake.bound)
	}
	if machine == nil || machine.Model != nil || machine.Toolchains != nil {
		t.Fatalf("Machine %v, want model and toolchains left out", machine)
	}
	if machine.Chip == nil || *machine.Chip != "Apple M4 Max" {
		t.Errorf("the reads beside the hung ones were lost: %s", machineWords(*machine))
	}
}

// TestMachineValuesOutsideTheirPatterns leaves out each value that doesn't fit its pattern, a path, an address
// and a line break among them, rather than write it or guess another.
func TestMachineValuesOutsideTheirPatterns(t *testing.T) {
	t.Parallel()
	fake := &fakeMachine{system: "darwin", commands: map[string]string{
		"/usr/sbin/sysctl -n hw.model":                 "/Users/someone/model\n",
		"/usr/sbin/sysctl -n machdep.cpu.brand_string": "someone@example.com\n",
		"/usr/sbin/sysctl -n hw.ncpu":                  "-3\n",
		"/usr/sbin/sysctl -n hw.memsize":               "99999999999999999\n",
		"/usr/sbin/sysctl -n vm.loadavg":               "{ lots }\n",
		"/usr/bin/sw_vers -productVersion":             "27.2 beta\nsecond line\n",
		"go env GOVERSION":                             "devel +4f2a1c9 /home/someone/go\n",
		"zig version":                                  "/opt/zig/0.13.0\n",
	}}
	project := passingProject(
		map[string]string{"go": "1.27.4", "zig": "0.13.0"},
		map[string]steward.VersionCommand{"zig": {Name: "zig", Arguments: []string{"version"}}},
	)
	exit, _, machine, _ := runOnMachine(t, project, fake, map[string]string{})
	if exit != 0 {
		t.Fatalf("exit %d, want 0", exit)
	}
	// The os is the platform's own word, read from no command, so it is the one field left.
	expectMachine(t, machine, report.Machine{OperatingSystem: new("macOS")})
}

// TestMachineToolchainVersions asks a toolchain the way the project names, go by its own way when the project
// names none, and leaves out a toolchain with no way to ask.
func TestMachineToolchainVersions(t *testing.T) {
	t.Parallel()
	fake := &fakeMachine{system: "linux", commands: map[string]string{
		"go env GOVERSION":                        "go1.27.4\n",
		"/opt/toolchains/go/bin/go env GOVERSION": "go1.26.2\n",
		"node --version":                          "v22.3.0\n",
		"make --version":                          "GNU Make 4.4.1\n",
	}}
	project := passingProject(
		map[string]string{"go": "1.26.2", "node": "22.3.0", "make": "4.4.1"},
		map[string]steward.VersionCommand{
			"go":   {Name: "/opt/toolchains/go/bin/go", Arguments: []string{"env", "GOVERSION"}},
			"node": {Name: "node", Arguments: []string{"--version"}},
		},
	)
	_, _, machine, _ := runOnMachine(t, project, fake, map[string]string{})
	if machine == nil || !reflect.DeepEqual(machine.Toolchains, map[string]string{"go": "1.26.2", "node": "22.3.0"}) {
		t.Fatalf("toolchains %v, want go 1.26.2 by the project's own way and node 22.3.0, make left out", machine)
	}
}

// TestMachineBeforeASkippedFirstStep writes the Machine before a step that ends Skipped with no StepStarted, the
// first step object of a Warm run that measures nothing, and so judges nothing and is refused.
func TestMachineBeforeASkippedFirstStep(t *testing.T) {
	t.Parallel()
	fake := &fakeMachine{system: "darwin", commands: macCommands()}
	project := verifyProject(steward.Step{Name: "Speed", Phase: report.PhaseMeasure, Run: func(*steward.Context) error { return nil }})
	exit, objects, _, _ := runOnMachine(t, project, fake, map[string]string{steward.VariableRunReason: "Warm"})
	if exit != 2 {
		t.Fatalf("exit %d, want 2", exit)
	}
	if want := []string{"Begin Verify", "Machine", "Ended Speed Skipped", "End Refused"}; !reflect.DeepEqual(objects, want) {
		t.Errorf("report %v, want %v", objects, want)
	}
}

// TestMachineNotReadWhenNothingRuns writes no Machine for a run refused before any step, nor for describe, which
// runs no step.
func TestMachineNotReadWhenNothingRuns(t *testing.T) {
	t.Parallel()
	fake := &fakeMachine{system: "darwin", commands: macCommands()}
	exit, objects, machine, _ := runOnMachine(t, passingProject(nil, nil), fake, map[string]string{steward.VariableRunReason: "Sometime"})
	if exit != 2 || machine != nil {
		t.Errorf("exit %d and report %v, want 2 and no Machine", exit, objects)
	}

	var stdout bytes.Buffer
	described := &fakeMachine{system: "darwin", commands: macCommands()}
	steward.Run(passingProject(nil, nil), []string{"describe", "--report", "Log"}, steward.Environment{
		StandardOutput:   &stdout,
		WorkingDirectory: t.TempDir(),
		Now:              fakeClock(),
		Machine:          described.reader(t),
	})
	for _, object := range describe(readLog(t, ran{exit: 0, stdout: stdout.String()})) {
		if object == "Machine" {
			t.Errorf("describe wrote a Machine")
		}
	}
	described.mutex.Lock()
	defer described.mutex.Unlock()
	if len(described.asked) != 0 {
		t.Errorf("describe read the machine: %v", described.asked)
	}
}

// TestMachineZeroReaderWritesNone writes no Machine at all from an Environment whose MachineReader is its zero
// value, since it reads nothing, even for a project that declares a toolchain go would be asked about.
func TestMachineZeroReaderWritesNone(t *testing.T) {
	t.Parallel()
	result := runCommand(t, passingProject(map[string]string{"go": "1.27.4"}, nil), setup{arguments: []string{"verify"}})
	expectExit(t, result, 0)
	expectReport(t, readLog(t, result), "Begin Verify", "Started Tests", "Ended Tests Passed", "End Passed")
}

// TestToolchainVersionsForAnUndeclaredToolchain refuses a way to ask a toolchain the project doesn't declare.
func TestToolchainVersionsForAnUndeclaredToolchain(t *testing.T) {
	t.Parallel()
	project := passingProject(map[string]string{"go": "1.27.4"}, map[string]steward.VersionCommand{"rust": {Name: "rustc", Arguments: []string{"--version"}}})
	result := runCommand(t, project, setup{arguments: []string{"verify"}})
	expectExit(t, result, 2)
	if !strings.Contains(result.stderr, `"rust"`) {
		t.Errorf("the refusal doesn't name the toolchain: %s", result.stderr)
	}
}

// TestAStepReadsTheMachineTheReportSays hands a step the Machine the run wrote, as its own copy, so a change to it
// leaves the next read whole, and hands nil on a run that read nothing.
func TestAStepReadsTheMachineTheReportSays(t *testing.T) {
	t.Parallel()
	read := []string{}
	project := verifyProject(steward.Step{Name: "Tests", Phase: report.PhaseTest, Run: func(stepContext *steward.Context) error {
		first := stepContext.Machine()
		if first == nil {
			read = append(read, "none")
			return nil
		}
		read = append(read, machineWords(*first))
		*first.Model = "changed"
		first.Toolchains["go"] = "changed"
		read = append(read, machineWords(*stepContext.Machine()))
		return nil
	}})
	project.Toolchains = map[string]string{"go": "1.27.4"}
	exit, _, written, _ := runOnMachine(t, project, &fakeMachine{system: "darwin", commands: macCommands()}, map[string]string{})
	if exit != 0 || written == nil {
		t.Fatalf("exit %d with Machine %v, want 0 and a Machine", exit, written)
	}
	if want := []string{machineWords(*written), machineWords(*written)}; !reflect.DeepEqual(read, want) {
		t.Errorf("the step read\n  %s\nwant\n  %s", strings.Join(read, "\n  "), strings.Join(want, "\n  "))
	}

	read = nil
	expectExit(t, runCommand(t, project, setup{arguments: []string{"verify"}}), 0)
	if !reflect.DeepEqual(read, []string{"none"}) {
		t.Errorf("a run that read no machine handed the step %v, want none", read)
	}
}
