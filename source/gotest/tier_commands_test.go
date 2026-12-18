package gotest

import (
	"bytes"
	"context"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/system-inc/steward-go/source/pool"
	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// The fixture's packages a tier's run lists: page holds a Unit test file and a web browser one, helpers a web browser
// file of helpers alone, and other a Unit test file alone.
const (
	pagePackage    = fixtureModule + "/page"
	helpersPackage = fixtureModule + "/helpers"
	otherPackage   = fixtureModule + "/other"
)

// webBrowserListing and unitListing are go list's -json listings of the fixture with the web browser tier's tag and
// without it: the tag adds page's and helpers' web browser files.
const (
	webBrowserListing = `{"ImportPath":"` + helpersPackage + `","TestGoFiles":["helpers_web_browser_test.go"]}` + "\n" +
		`{"ImportPath":"` + otherPackage + `","TestGoFiles":["other_test.go"]}` + "\n" +
		`{"ImportPath":"` + pagePackage + `","TestGoFiles":["page_test.go","page_web_browser_test.go"]}` + "\n"
	unitListing = `{"ImportPath":"` + helpersPackage + `"}` + "\n" +
		`{"ImportPath":"` + otherPackage + `","TestGoFiles":["other_test.go"]}` + "\n" +
		`{"ImportPath":"` + pagePackage + `","TestGoFiles":["page_test.go"]}` + "\n"
)

// tierGo is a ToolRunner that starts nothing: go is found under /fake/bin, and answers each go of a tier's run, its
// listings from listings by the tags it was handed, empty for none, its tests' listings from tests by the tags and
// the package, `-tags=web_browser example.com/fixture/page`, and a go test that runs tests with a line of go's and
// runExit, noting each command it was handed as its directory relative to root and the arguments the command asked
// for, the -trimpath and -p RunTool adds taken out.
type tierGo struct {
	root     string
	listings map[string]string
	tests    map[string]string
	runExit  int
	mutex    sync.Mutex
	asked    []string
	handed   []steward.ToolCommand
}

func (fake *tierGo) runner() steward.ToolRunner {
	return steward.ToolRunner{
		Find: func(name string) (string, error) { return "/fake/bin/" + name, nil },
		Run: func(cancel context.Context, command steward.ToolCommand) (steward.ToolExit, error) {
			asked, untrimmed := askedOfGo(command.Arguments)
			if untrimmed != nil {
				return steward.ToolExit{Code: -1}, untrimmed
			}
			asked = slices.DeleteFunc(asked, func(word string) bool { return strings.HasPrefix(word, "-p=") })
			module, failure := filepath.Rel(fake.root, command.Directory)
			if failure != nil {
				return steward.ToolExit{Code: -1}, failure
			}
			fake.mutex.Lock()
			fake.asked = append(fake.asked, filepath.ToSlash(module)+": go "+strings.Join(asked, " "))
			fake.handed = append(fake.handed, command)
			fake.mutex.Unlock()
			tags := ""
			if tagged := slices.IndexFunc(asked, func(word string) bool { return strings.HasPrefix(word, "-tags=") }); tagged >= 0 {
				tags = asked[tagged]
			}
			switch {
			case asked[0] == "list":
				_, _ = command.StandardOutput.Write([]byte(fake.listings[tags]))
			case slices.Contains(asked, "-list"):
				_, _ = command.StandardOutput.Write([]byte(fake.tests[strings.TrimSpace(tags+" "+asked[len(asked)-1])]))
			default:
				_, _ = command.StandardOutput.Write([]byte("ok  \t" + asked[len(asked)-1] + "\t0.120s\n"))
				return steward.ToolExit{Code: fake.runExit}, nil
			}
			return steward.ToolExit{}, nil
		},
	}
}

// tierRan is what one run of the project's own `steward test` left: its exit and what it said on each stream.
type tierRan struct {
	exit   int
	stdout string
	stderr string
}

// runTierCommand runs a project mounting TierCommands with the arguments given, at a root holding the fixture's
// go.mod, its go through fake, inside a parent's share of the pool, so it takes no token of its own.
func runTierCommand(t *testing.T, fake *tierGo, arguments ...string) tierRan {
	t.Helper()
	writeFixture(t, fake.root, "go.mod", "module "+fixtureModule+"\n\ngo 1.27\n")
	project := steward.Project{
		Name: "fixture",
		Verify: &steward.Command{Steps: []steward.Step{{Name: "Tests", Phase: report.PhaseTest,
			Run: func(*steward.Context) error { return nil }}}},
		Commands: []steward.ProjectCommand{TierCommands(TierSettings{Variables: map[string]string{"GOFLAGS": "-mod=mod"},
			Timeout: 2 * time.Minute})},
	}
	var standardOutput, standardError bytes.Buffer
	exit := steward.Run(project, arguments, steward.Environment{
		StandardOutput:   &standardOutput,
		StandardError:    &standardError,
		Variables:        map[string]string{pool.VariableTokenHeld: pool.TokenHeldValue, pool.VariableCores: "2"},
		WorkingDirectory: fake.root,
		Now:              time.Now,
		Tools:            fake.runner(),
	})
	return tierRan{exit: exit, stdout: standardOutput.String(), stderr: standardError.String()}
}

// TestStewardTestWebBrowserRunsOnlyItsTiersTests runs `steward test web-browser` over a module whose page package
// holds a Unit test beside a web browser one, whose helpers package holds a web browser file of helpers alone, and
// whose other package holds Unit tests alone. It lists the module with the tier's tag and without it, lists the tests
// of each package the tag adds test files to, and runs page's web browser test alone, never cached, with the settings'
// timeout and environment, its output passed through and go's exit answered: TestUnit, which verify runs, never runs,
// and neither does any test of helpers or other. A project with no file of the tier says so and passes, running no
// test, and the tiers verify runs already are words the group doesn't hold.
func TestStewardTestWebBrowserRunsOnlyItsTiersTests(t *testing.T) {
	t.Parallel()
	lists := []string{
		".: go list -e -json=ImportPath,TestGoFiles,XTestGoFiles -tags=web_browser ./...",
		".: go list -e -json=ImportPath,TestGoFiles,XTestGoFiles ./...",
	}
	for _, row := range []struct {
		name     string
		listings map[string]string
		runExit  int
		exit     int
		asked    []string
		stdout   string
		stderr   string
	}{
		{
			name:     "OnlyItsTests",
			listings: map[string]string{"-tags=web_browser": webBrowserListing, "": unitListing},
			asked: append(slices.Clone(lists),
				".: go test -tags=web_browser -list .* "+helpersPackage,
				".: go test -tags=web_browser -list .* "+pagePackage,
				".: go test -list .* "+pagePackage,
				".: go test -count=1 -timeout 2m -tags=web_browser -run ^(TestPage)$ "+pagePackage,
			),
			stdout: "ok  \t" + pagePackage + "\t0.120s\nsteward test web-browser: passed in " + pagePackage + "\n",
		},
		{
			name:     "AFailurePassesGosExitThrough",
			listings: map[string]string{"-tags=web_browser": webBrowserListing, "": unitListing},
			runExit:  3,
			exit:     3,
			asked: append(slices.Clone(lists),
				".: go test -tags=web_browser -list .* "+helpersPackage,
				".: go test -tags=web_browser -list .* "+pagePackage,
				".: go test -list .* "+pagePackage,
				".: go test -count=1 -timeout 2m -tags=web_browser -run ^(TestPage)$ "+pagePackage,
			),
			stdout: "ok  \t" + pagePackage + "\t0.120s\n",
			stderr: "steward test web-browser: failed in " + pagePackage + "\n",
		},
		{
			name:     "NoFileOfTheTier",
			listings: map[string]string{"-tags=web_browser": unitListing, "": unitListing},
			asked:    lists,
			stdout:   "steward test web-browser: the project holds no web browser test file\n",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := &tierGo{root: t.TempDir(), listings: row.listings, runExit: row.runExit, tests: map[string]string{
				"-tags=web_browser " + helpersPackage: "ok  \t" + helpersPackage + "\t0.010s\n",
				"-tags=web_browser " + pagePackage:    "TestUnit\nTestPage\nok  \t" + pagePackage + "\t0.010s\n",
				pagePackage:                           "TestUnit\nok  \t" + pagePackage + "\t0.010s\n",
			}}
			result := runTierCommand(t, fake, "test", "web-browser")
			expectEqual(t, "the go commands", fake.asked, row.asked)
			if result.exit != row.exit || result.stdout != row.stdout || result.stderr != row.stderr {
				t.Errorf("exited %d saying\nstdout %q\nstderr %q\nwant %d saying\nstdout %q\nstderr %q", result.exit,
					result.stdout, result.stderr, row.exit, row.stdout, row.stderr)
			}
			for _, command := range fake.handed {
				if !slices.Contains(command.Variables, "GOFLAGS=-mod=mod") {
					t.Errorf("%q ran without the settings' variables: %q", command.Arguments, command.Variables)
				}
			}
		})
	}
	for _, word := range []string{"integration", "unit"} {
		fake := &tierGo{root: t.TempDir()}
		result := runTierCommand(t, fake, "test", word)
		want := `steward test: refused: steward test has no subcommand "` + word + `"; its subcommands are web-browser, ` +
			"deployed. Usage: steward test <subcommand>\n"
		if result.exit != 2 || result.stderr != want || len(fake.asked) > 0 {
			t.Errorf("steward test %s exited %d saying %q after %q, want 2 saying %q and no go", word, result.exit,
				result.stderr, fake.asked, want)
		}
	}
}
