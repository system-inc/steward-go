package gotest

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// A project whose tests read what earlier tests built runs them in ordered passes: the tests that build first, then
// each test that reads them once they have ended, then everything else. Each pass starts only once every pass before
// it has ended, and the run's one stop ends it at the first red, so a red in an early pass stops every pass after it
// before it starts, and a test never reads what a failed test left half built.

// NamedTest is one top-level test of one package, as a pass names it.
type NamedTest struct {
	// Package is the test's import path, as go test names it in its events.
	Package string
	// Test is the top-level test's name, such as TestBuildsTheCompiler.
	Test string
}

// String names the test as its unit does, `<package> <Test>`.
func (test NamedTest) String() string {
	return test.Package + " " + test.Test
}

// topLevelTest is a top-level test's name, as go test finds one: Test, then letters, digits and underscores.
var topLevelTest = regexp.MustCompile(`^Test[A-Za-z0-9_]*$`)

// Pass is one ordered pass of a plan's go tests.
type Pass struct {
	// Name names the pass in its jobs' names, so a stop says which pass it was in: "wave 1".
	Name string
	// Tests are named tests, each run alone as a go test of its own and a unit of its own, `<package> <Test>`, so a
	// test another pass waits on is judged by itself.
	Tests []NamedTest
	// Packages are import paths whose tests run in one go test with Run and Skip, each package a unit named with
	// them after it, `<package> -skip <Skip>`, so a package two passes run is two units.
	Packages []string
	// Run and Skip are go test's -run and -skip for Packages, empty for none.
	Run  string
	Skip string
	// Waits are the named tests of earlier passes this pass reads what they leave, each one a pass before it names.
	// The passes run in order whatever their waits say: a wait is the order checked, so a plan that would start a test
	// before what it reads is refused rather than run.
	Waits []NamedTest
}

// checkPasses refuses ordered passes that can't run as declared: a pass with no name, a named test that isn't a
// package and a top-level test, a pass's -run or -skip that doesn't compile, a wait no earlier pass names, or two
// units of one name, which the report would hold only once.
func checkPasses(plan Plan) error {
	named := map[string]bool{}
	units := map[string]string{}
	for _, importPath := range plan.Packages {
		units[importPath] = "the plan's packages"
	}
	claim := func(unit string, pass Pass) error {
		if earlier, taken := units[unit]; taken {
			return fmt.Errorf("gotest: the pass %q runs %s, which %s runs already, and a unit is written once", pass.Name, unit, earlier)
		}
		units[unit] = "the pass " + fmt.Sprintf("%q", pass.Name)
		return nil
	}
	for _, pass := range plan.Passes {
		if strings.TrimSpace(pass.Name) == "" {
			return errors.New("gotest: an ordered pass has no name to say it by")
		}
		for _, expression := range []string{pass.Run, pass.Skip} {
			if _, failure := regexp.Compile(expression); failure != nil {
				return fmt.Errorf("gotest: the pass %q's expression %q doesn't compile: %w", pass.Name, expression, failure)
			}
		}
		for _, wait := range pass.Waits {
			if !named[wait.String()] {
				return fmt.Errorf("gotest: the pass %q waits on %s, which no pass before it names", pass.Name, wait)
			}
		}
		for _, test := range pass.Tests {
			if test.Package == "" || !topLevelTest.MatchString(test.Test) {
				return fmt.Errorf("gotest: the pass %q names %q, and a named test is an import path and a top-level test", pass.Name, test.String())
			}
			if failure := claim(test.String(), pass); failure != nil {
				return failure
			}
		}
		for _, importPath := range pass.Packages {
			if importPath == "" {
				return fmt.Errorf("gotest: the pass %q names an empty package", pass.Name)
			}
			if failure := claim(testInvocation{run: pass.Run, skip: pass.Skip}.unitName(importPath), pass); failure != nil {
				return failure
			}
		}
		// A pass's own tests are named once it has run, so a pass never waits on itself.
		for _, test := range pass.Tests {
			named[test.String()] = true
		}
	}
	return nil
}

// orderedPassJobs are one ordered pass's jobs: each named test alone in a job of its own, so with Beside they run side
// by side, then its packages in one go test with its -run and -skip. Each job's name opens with the pass's.
func orderedPassJobs(plan Plan, pass Pass) []testJob {
	flags := slices.Concat([]string{"test", "-json"}, planFlags(plan, nil))
	jobs := []testJob{}
	for _, test := range pass.Tests {
		jobs = append(jobs, testJob{name: pass.Name + " " + test.String(), invocations: []testInvocation{{
			arguments: slices.Concat(flags, []string{"-run", testRunPattern(test.Test), test.Package}),
			packages:  []string{test.Package},
			run:       testRunPattern(test.Test),
			named:     test.Test,
		}}})
	}
	if len(pass.Packages) > 0 {
		selection := []string{}
		if pass.Run != "" {
			selection = append(selection, "-run", pass.Run)
		}
		if pass.Skip != "" {
			selection = append(selection, "-skip", pass.Skip)
		}
		jobs = append(jobs, testJob{name: pass.Name + " tests", invocations: []testInvocation{{
			arguments: slices.Concat(flags, selection, pass.Packages),
			packages:  slices.Clone(pass.Packages),
			run:       pass.Run,
			skip:      pass.Skip,
		}}})
	}
	return jobs
}

// WavePasses sets named tests out as ordered passes from what each waits on, waits naming each test's owners: a test
// with no owner among tests goes in the first wave, and each other in the wave after its last owner's, so every wave
// runs once the ones before it have ended. An owner that isn't among tests is left out, since nothing in this run
// builds it and the test finds it or fails naming it. Waves are named "<prefix> 1", "<prefix> 2" and on, each test in
// the order tests gives, and each wave's Waits are its tests' owners. A cycle is refused, since no order starts it.
func WavePasses(prefix string, tests []NamedTest, waits map[NamedTest][]NamedTest) ([]Pass, error) {
	present := map[NamedTest]bool{}
	for _, test := range tests {
		if present[test] {
			return nil, fmt.Errorf("gotest: %s is named twice among the tests to set out in waves", test)
		}
		present[test] = true
	}
	wave := map[NamedTest]int{}
	const walking = -1
	var place func(test NamedTest, path []NamedTest) (int, error)
	place = func(test NamedTest, path []NamedTest) (int, error) {
		switch wave[test] {
		case walking:
			cycle := []string{}
			for _, step := range append(path[slices.Index(path, test):], test) {
				cycle = append(cycle, step.String())
			}
			return 0, fmt.Errorf("gotest: the waits hold a cycle, which no order can start: %s", strings.Join(cycle, " waits on "))
		case 0:
		default:
			return wave[test], nil
		}
		wave[test] = walking
		placed := 1
		for _, owner := range waits[test] {
			if !present[owner] {
				continue
			}
			ownerWave, failure := place(owner, append(path, test))
			if failure != nil {
				return 0, failure
			}
			placed = max(placed, ownerWave+1)
		}
		wave[test] = placed
		return placed, nil
	}
	for _, test := range tests {
		if _, failure := place(test, nil); failure != nil {
			return nil, failure
		}
	}
	passes := []Pass{}
	for _, test := range tests {
		for len(passes) < wave[test] {
			passes = append(passes, Pass{Name: fmt.Sprintf("%s %d", prefix, len(passes)+1)})
		}
		pass := &passes[wave[test]-1]
		pass.Tests = append(pass.Tests, test)
		for _, owner := range waits[test] {
			if present[owner] && !slices.Contains(pass.Waits, owner) {
				pass.Waits = append(pass.Waits, owner)
			}
		}
	}
	return passes, nil
}
