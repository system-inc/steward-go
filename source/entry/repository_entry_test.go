package entry

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/system-inc/steward-go/source/gomodule"
)

// projectSteward is the steward/main.go of the project laid out here: a Go project's steward built on steward-go's
// library, with one step of the project's own.
const projectSteward = `package main

import (
	"os"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

func main() {
	project := steward.Project{Name: "example", Verify: &steward.Command{Steps: []steward.Step{
		{Name: "Tests", Phase: report.PhaseTest, Run: func(*steward.Context) error { return nil }},
	}}}
	os.Exit(steward.Run(project, os.Args[1:], steward.FromProcess()))
}
`

// laidProject is a Go project laid out in a fresh directory as the standard says, built on the library in this
// tree, and the variables its launch runs with.
type laidProject struct {
	root        string
	environment []string
}

// layProject writes a Go project whose go.mod names `example.com/project/steward` on a tool line and requires
// steward-go through a replace to this tree's root, so the steward is built on the library in this same tree, and
// whose steward/main.go is projectSteward. The go.mod's go line is steward-go's own, the oldest go it builds with.
// Every go the launch runs is the machine's own, found by its path alone, offline, with no workspace, no toolchain
// switch and no `GOFLAGS`, and with its caches, home and configuration in the test's own directories, so nothing of
// the machine's setup reaches the build and nothing is fetched. The test is skipped when the machine has no go.
func layProject(test *testing.T) laidProject {
	test.Helper()
	goProgram, failure := exec.LookPath("go")
	if failure != nil {
		test.Skipf("the project's steward is built by the machine's own go, and it has none: %v", failure)
	}
	library := repositoryRoot(test)
	libraryGoMod, failure := os.ReadFile(filepath.Join(library, "go.mod"))
	if failure != nil {
		test.Fatal(failure)
	}
	parsed, failure := gomodule.ParseMod("go.mod", libraryGoMod)
	if failure != nil {
		test.Fatal(failure)
	}
	libraryPath, failure := parsed.ModulePath()
	if failure != nil {
		test.Fatal(failure)
	}
	project := laidProject{root: test.TempDir()}
	goMod := "module example.com/project\n\ngo " + parsed.GoVersion() + "\n\nrequire " + libraryPath + " v0.0.0\n\n" +
		"replace " + libraryPath + " => " + library + "\n\ntool example.com/project/steward\n"
	for relative, content := range map[string]string{"go.mod": goMod, "steward/main.go": projectSteward} {
		file := filepath.Join(project.root, filepath.FromSlash(relative))
		if failure := os.MkdirAll(filepath.Dir(file), 0o755); failure != nil {
			test.Fatal(failure)
		}
		if failure := os.WriteFile(file, []byte(content), 0o644); failure != nil {
			test.Fatal(failure)
		}
	}
	home := test.TempDir()
	project.environment = []string{
		"PATH=" + filepath.Dir(goProgram),
		"HOME=" + home,
		"XDG_CONFIG_HOME=" + filepath.Join(home, "configuration"),
		"CGO_ENABLED=0",
		"GOCACHE=" + filepath.Join(home, "cache"),
		"GOENV=off",
		"GOFLAGS=",
		"GOMODCACHE=" + filepath.Join(home, "modules"),
		"GOPATH=" + filepath.Join(home, "path"),
		"GOPROXY=off",
		"GOTOOLCHAIN=local",
		"GOWORK=off",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_TERMINAL_PROMPT=0",
	}
	return project
}

// check runs Problems on the project with its environment, its scratch in the test's own directory.
func (project laidProject) check(test *testing.T) []Problem {
	test.Helper()
	options := Options{TemporaryDirectory: test.TempDir(), RunBound: 5 * time.Minute, Environment: project.environment}
	problems, failure := Problems(project.root, options)
	if failure != nil {
		test.Fatal(failure)
	}
	return problems
}

// TestAGoProjectLaidOutAsTheStandardSaysLaunchesWhole holds the check to a real `go tool steward`, a project's steward
// built on this tree's library, so the library that holds the check proves a steward built on it launches whole. The
// first launch builds the steward cold, which takes some seconds; go keeps the built tool in the test's own cache, so
// the later launches reuse it. steward-go's own steward is held to this check once it lives at steward/main.go.
func TestAGoProjectLaidOutAsTheStandardSaysLaunchesWhole(test *testing.T) {
	test.Parallel()
	project := layProject(test)
	for _, problem := range project.check(test) {
		test.Errorf("%s: %s", problem.Check, problem.Message)
	}
}

// The same project with a `steward` file planted at its root, or a package.json whose steward script launches a
// TypeScript steward beside its tool line, gives a runner no one way to launch it, and is refused before any launch.
// A root holds one `steward`, so the file is planted where the steward folder stood, the folder moved aside.
func TestAGoProjectWithAPlantedLauncherIsRefused(test *testing.T) {
	test.Parallel()
	for _, row := range []struct {
		name            string
		relative        string
		content         string
		movesFolderAway bool
		part            string
	}{
		{
			name: "AStewardFile", relative: "steward", content: "#!/bin/sh\nexec go tool steward \"$@\"\n",
			movesFolderAway: true, part: "the root holds a steward file, and no root holds one",
		},
		{
			name: "AStewardScript", relative: "package.json", content: `{ "scripts": { "steward": "node Steward.ts" } }`,
			part: "so a runner has no one way to launch the steward",
		},
	} {
		test.Run(row.name, func(test *testing.T) {
			test.Parallel()
			project := layProject(test)
			if row.movesFolderAway {
				aside := filepath.Join(project.root, "steward-package")
				if failure := os.Rename(filepath.Join(project.root, "steward"), aside); failure != nil {
					test.Fatal(failure)
				}
			}
			if failure := os.WriteFile(filepath.Join(project.root, row.relative), []byte(row.content), 0o755); failure != nil {
				test.Fatal(failure)
			}
			expectProblems(test, project.check(test), []Check{CheckPresent}, row.part)
		})
	}
}

// repositoryRoot walks up from the package's directory to the first directory holding a go.mod, the module's root,
// which is the repository's.
func repositoryRoot(test *testing.T) string {
	test.Helper()
	directory, failure := os.Getwd()
	if failure != nil {
		test.Fatalf("finding the working directory: %v", failure)
	}
	for {
		if _, statFailure := os.Stat(filepath.Join(directory, "go.mod")); statFailure == nil {
			return directory
		}
		parent := filepath.Dir(directory)
		if parent == directory {
			test.Fatal("no go.mod above the package's directory")
		}
		directory = parent
	}
}
