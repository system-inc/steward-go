package release

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// Target is one platform a release ships a binary for.
type Target struct {
	// OperatingSystem and Architecture are what go build is asked for, as GOOS and GOARCH.
	OperatingSystem string
	Architecture    string
	// Variables are more of go's variables this target builds with, such as GOARM64 for a feature level only this
	// target's machines all have.
	Variables map[string]string
}

// String names the target as Go does, darwin/arm64.
func (target Target) String() string {
	return target.OperatingSystem + "/" + target.Architecture
}

// executableSuffix is what the target's executables end in: .exe on Windows, which runs nothing without it.
func (target Target) executableSuffix() string {
	if target.OperatingSystem == "windows" {
		return ".exe"
	}
	return ""
}

// NpmOperatingSystem is the target's operating system as npm's `os` field and Node's process.platform spell it: Go's
// windows is npm's win32, and the rest agree.
func (target Target) NpmOperatingSystem() string {
	if target.OperatingSystem == "windows" {
		return "win32"
	}
	return target.OperatingSystem
}

// NpmArchitecture is the target's architecture as npm's `cpu` field and Node's process.arch spell it: Go's amd64 is
// npm's x64 and Go's 386 npm's ia32, and the rest agree.
func (target Target) NpmArchitecture() string {
	switch target.Architecture {
	case "amd64":
		return "x64"
	case "386":
		return "ia32"
	}
	return target.Architecture
}

// goWord is a GOOS or a GOARCH: small letters and digits.
var goWord = regexp.MustCompile(`^[a-z0-9]+$`)

// Build is how a release builds its binaries: one Go command, cross-built for each target by one recipe, so a second
// builder given the same commit and toolchain builds the same bytes.
type Build struct {
	// Binary is the command's name, such as "tool". Each target's binary is named Binary-<goos>-<goarch>, with .exe on
	// Windows.
	Binary string
	// Command is the package to build, as go build is handed it from the project's root: "./command/tool".
	Command string
	// Targets are every platform the release ships, in the order they are built.
	Targets []Target
	// Toolchain is the go that builds, as `go env GOVERSION` reports it: "go1.27.4". A machine whose go reports any
	// other is refused, never used, since another toolchain builds other bytes.
	Toolchain string
	// Cgo turns cgo on, CGO_ENABLED=1. Off, the default, the binary links no C and cross-builds from any machine.
	Cgo bool
	// VersionVariable is the variable go's linker stamps with the version, as -X takes it: "main.version".
	VersionVariable string
	// CommitVariable, when set, is the variable stamped with the commit built.
	CommitVariable string
	// VersionLine is the first line the built binary prints for --version, given the version and the commit, read
	// back from the binary the build machine can run, since go build takes an -X naming a variable that isn't there
	// and stamps nothing. Nil is "<Binary> <version>".
	VersionLine func(version string, commit string) string
	// BuildFlags are more of go build's flags, such as -pgo, given before -o.
	BuildFlags []string
	// LinkerFlags are more words for -ldflags, such as -s and -w, given after the stamps.
	LinkerFlags []string
	// Variables are more of go's variables every target builds with. A target's own Variables win.
	Variables map[string]string
	// Output is the directory the binaries and their SHA256SUMS are written to, relative to the project's root.
	Output string
}

// clearedVariables are go's variables that change what it builds without a flag saying so, which a build never takes
// from the machine: a box's -mod=vendor in GOFLAGS, a tuned instruction level of any architecture, an experiment, the
// FIPS 140 module GOFIPS140 selects. A target or the build sets one on purpose.
var clearedVariables = []string{
	"GOFLAGS", "GOEXPERIMENT", "GOWORK", "GOFIPS140",
	"GO386", "GOAMD64", "GOARM", "GOARM64", "GOMIPS", "GOMIPS64", "GOPPC64", "GORISCV64", "GOWASM",
}

// check refuses a Build that can't build.
func (build Build) check() error {
	switch {
	case !goWord.MatchString(build.Binary):
		return fmt.Errorf("release: a binary's name is small letters and digits, and was given %q", build.Binary)
	case build.Command == "":
		return errors.New("release: the build names no command to build")
	case len(build.Targets) == 0:
		return errors.New("release: the build names no target")
	case !strings.HasPrefix(build.Toolchain, "go"):
		return fmt.Errorf("release: a toolchain is named as go env GOVERSION names it, go1.27.4, and was given %q", build.Toolchain)
	case build.VersionVariable == "":
		return errors.New("release: the build names no variable to stamp the version in")
	case !isRelative(build.Output):
		return fmt.Errorf("release: the build's output is a directory relative to the project's root, and was given %q", build.Output)
	}
	for index, target := range build.Targets {
		if !goWord.MatchString(target.OperatingSystem) || !goWord.MatchString(target.Architecture) {
			return fmt.Errorf("release: a target is a GOOS and a GOARCH, small letters and digits, and was given %q", target.String())
		}
		if slices.ContainsFunc(build.Targets[:index], func(earlier Target) bool { return earlier.String() == target.String() }) {
			return fmt.Errorf("release: %s is a target twice", target)
		}
	}
	return nil
}

// versionLine is the first line the binary should print for --version.
func (build Build) versionLine(version string, commit string) string {
	if build.VersionLine == nil {
		return build.Binary + " " + version
	}
	return build.VersionLine(version, commit)
}

// BinaryName is the file the build writes for target, Binary-<goos>-<goarch>, with .exe on Windows.
func (build Build) BinaryName(target Target) string {
	return build.Binary + "-" + target.OperatingSystem + "-" + target.Architecture + target.executableSuffix()
}

// Built is what a cross-build made.
type Built struct {
	// Version and Commit are what each binary was stamped with.
	Version string
	Commit  string
	// Output is the directory the binaries are in, relative to the project's root.
	Output string
	// Binaries are each target's binary, in the build's order.
	Binaries []BuiltBinary
}

// BuiltBinary is one target's binary.
type BuiltBinary struct {
	Target Target
	// Name is its file's name in Built.Output.
	Name string
}

// path is the binary's path relative to the project's root, with forward slashes.
func (built Built) path(binary BuiltBinary) string {
	return built.Output + "/" + binary.Name
}

// CrossBuild builds the command for each target, stamped with version and commit, into the build's output: with go
// exactly the build's toolchain, GOTOOLCHAIN=local so a newer go is refused rather than fetched, GOENV=off so no `go
// env -w` file reaches it, -trimpath so no path of the machine is in the binary, and -buildvcs=false so the bytes
// don't depend on the checkout's state. It records a unit for each target, then reads the version back from the binary
// of the machine it runs on, when that is a target. A go other than the build's refuses the run; a build that fails,
// or a binary that says another version, fails the step with a Failure.
func CrossBuild(stepContext *steward.Context, build Build, version string, commit string) (Built, error) {
	if failure := build.check(); failure != nil {
		return Built{}, failure
	}
	if !isCommit(commit) {
		return Built{}, fmt.Errorf("release: a build is stamped with a full commit, 40 lowercase hex digits, and was given %q", commit)
	}
	pinned := map[string]string{"GOTOOLCHAIN": "local", "GOENV": "off"}
	reported, failure := goAnswer(stepContext, pinned, "env", "GOVERSION")
	if failure != nil {
		return Built{}, failure
	}
	if reported != build.Toolchain {
		return Built{}, steward.Refuse(fmt.Sprintf("the release builds with %s, and the go on the path is %s", build.Toolchain, reported))
	}
	output := filepath.Join(stepContext.WorkingDirectory, filepath.FromSlash(build.Output))
	if failure := os.MkdirAll(output, 0o755); failure != nil {
		return Built{}, fmt.Errorf("making %s: %w", build.Output, unwrapPath(failure))
	}
	built := Built{Version: version, Commit: commit, Output: build.Output}
	stamps := []string{"-X", build.VersionVariable + "=" + version}
	if build.CommitVariable != "" {
		stamps = append(stamps, "-X", build.CommitVariable+"="+commit)
	}
	linkerFlags := strings.Join(slices.Concat(stamps, build.LinkerFlags), " ")
	for _, target := range build.Targets {
		binary := BuiltBinary{Target: target, Name: build.BinaryName(target)}
		arguments := slices.Concat([]string{"build", "-trimpath", "-buildvcs=false", "-ldflags", linkerFlags}, build.BuildFlags,
			[]string{"-o", built.path(binary), build.Command})
		variables := map[string]string{"GOOS": target.OperatingSystem, "GOARCH": target.Architecture, "CGO_ENABLED": "0"}
		if build.Cgo {
			variables["CGO_ENABLED"] = "1"
		}
		for _, set := range []map[string]string{pinned, build.Variables, target.Variables} {
			for name, value := range set {
				variables[name] = value
			}
		}
		unset := []string{}
		for _, name := range clearedVariables {
			if _, set := variables[name]; !set {
				unset = append(unset, name)
			}
		}
		result, failure := stepContext.RunTool(steward.Tool{Name: "go", Arguments: arguments, Variables: variables, Unset: unset})
		if failure != nil {
			return Built{}, failure
		}
		outcome := report.StepPassed
		if result.Failed() {
			outcome = report.StepFailed
		}
		if failure := stepContext.Unit(report.UnitEnded{Name: binary.Name, Outcome: outcome, Seconds: result.Seconds}); failure != nil {
			return Built{}, failure
		}
		if result.Failed() {
			return Built{}, stepContext.Fail(report.Failure{
				Where:   new(binary.Name),
				Message: "go build of " + build.Command + " for " + target.String() + " failed",
				Lines:   result.Lines(),
			})
		}
		built.Binaries = append(built.Binaries, binary)
	}
	return built, readBackVersion(stepContext, build, built)
}

// readBackVersion runs the binary built for the machine the build runs on, when it is one of the targets, and fails
// the step unless the first line it prints for --version is the one its stamps make.
func readBackVersion(stepContext *steward.Context, build Build, built Built) error {
	host, failure := goAnswer(stepContext, map[string]string{"GOTOOLCHAIN": "local", "GOENV": "off"}, "env", "GOHOSTOS", "GOHOSTARCH")
	if failure != nil {
		return failure
	}
	hostOperatingSystem, hostArchitecture, _ := strings.Cut(host, "\n")
	index := slices.IndexFunc(built.Binaries, func(binary BuiltBinary) bool {
		return binary.Target.OperatingSystem == hostOperatingSystem && binary.Target.Architecture == strings.TrimSpace(hostArchitecture)
	})
	if index < 0 {
		_, _ = fmt.Fprintf(stepContext.StandardOutput, "no binary was built for this machine, %s/%s, so none reads back its version\n", hostOperatingSystem, strings.TrimSpace(hostArchitecture))
		return nil
	}
	binary := built.Binaries[index]
	var said bytes.Buffer
	result, failure := stepContext.RunTool(steward.Tool{
		Name:           filepath.Join(stepContext.WorkingDirectory, filepath.FromSlash(built.path(binary))),
		Arguments:      []string{"--version"},
		StandardOutput: &said,
	})
	if failure != nil {
		return failure
	}
	first, _, _ := strings.Cut(said.String(), "\n")
	want := build.versionLine(built.Version, built.Commit)
	if result.Failed() || first != want {
		return stepContext.Fail(report.Failure{
			Where:   new(binary.Name),
			Message: fmt.Sprintf("%s --version says %q, and its stamps make %q, so the version wasn't stamped", binary.Name, first, want),
			Lines:   result.Lines(),
		})
	}
	_, _ = fmt.Fprintf(stepContext.StandardOutput, "%s says %s\n", binary.Name, first)
	return nil
}

// goAnswer is what `go <arguments>` printed, trimmed, run with variables; a go that fails refuses the run, since
// nothing can be built without its answer.
func goAnswer(stepContext *steward.Context, variables map[string]string, arguments ...string) (string, error) {
	var output bytes.Buffer
	result, failure := stepContext.RunTool(steward.Tool{Name: "go", Arguments: arguments, Variables: variables, StandardOutput: &output})
	if failure != nil {
		return "", failure
	}
	if result.Failed() {
		return "", steward.Refuse("go " + strings.Join(arguments, " ") + " failed, so the build can't be planned")
	}
	return strings.TrimSpace(output.String()), nil
}
