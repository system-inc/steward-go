package gotest

import (
	"slices"
	"strings"
	"testing"
)

// packagesNamed are the fixture's import paths among a go test's arguments, in order.
func packagesNamed(arguments []string) []string {
	packages := []string{}
	for _, argument := range arguments {
		if strings.HasPrefix(argument, fixtureModule) {
			packages = append(packages, argument)
		}
	}
	return packages
}

// TestOrderedPassesRunInOrderEachTestAUnit runs a named test alone in the first wave, a package's named test in the
// second once the first has ended, then the rest of a package skipping the named one. Each named test is a unit of
// its own, `<package> <Test>`, and the last pass's unit carries its -skip, so alpha run twice is two units.
func TestOrderedPassesRunInOrderEachTestAUnit(t *testing.T) {
	t.Parallel()
	fake := &fakeTestGo{answer: func(arguments []string) fakeAnswer {
		return fakeAnswer{stream: streamOf(t, "plain.jsonl", packagesNamed(arguments)...)}
	}}
	result := runPlan(t, Plan{
		Module: fixtureModule,
		Passes: []Pass{
			{Name: "wave 1", Tests: []NamedTest{{Package: alphaPackage, Test: "TestAdd"}}},
			{Name: "wave 2", Tests: []NamedTest{{Package: emptyPackage, Test: "TestReadsWhatAddBuilt"}},
				Waits: []NamedTest{{Package: alphaPackage, Test: "TestAdd"}}},
			{Name: "rest", Packages: []string{alphaPackage}, Skip: "^TestAdd$"},
		},
		Beside: true,
	}, fake)
	expectEqual(t, "the go tests", fake.notes(), []string{
		"start test -json -run ^TestAdd$ " + alphaPackage,
		"ended test -json -run ^TestAdd$ " + alphaPackage,
		"start test -json -run ^TestReadsWhatAddBuilt$ " + emptyPackage,
		"ended test -json -run ^TestReadsWhatAddBuilt$ " + emptyPackage,
		"start test -json -skip ^TestAdd$ " + alphaPackage,
		"ended test -json -skip ^TestAdd$ " + alphaPackage,
	})
	expectEqual(t, "the units", result.units(), []string{
		alphaPackage + " -skip ^TestAdd$ Passed",
		alphaPackage + " TestAdd Passed",
		emptyPackage + " TestReadsWhatAddBuilt Skipped",
	})
	if result.exit != 0 {
		t.Errorf("the run exited %d, want 0:\n%s", result.exit, result.stderr)
	}
}

// TestARedInAWaveStopsTheWavesAfterItBeforeTheyStart fails beta's named test in the first wave. The second wave, which
// waits on it, and the pass after never start, side by side or in series: their units are Skipped, never Passed, and
// the step fails on beta's Failures, whose rerun runs the named test alone.
func TestARedInAWaveStopsTheWavesAfterItBeforeTheyStart(t *testing.T) {
	t.Parallel()
	for _, beside := range []bool{true, false} {
		fake := &fakeTestGo{answer: func(arguments []string) fakeAnswer {
			named := packagesNamed(arguments)
			if slices.Contains(named, betaPackage) {
				return fakeAnswer{stream: streamOf(t, "plain.jsonl", betaPackage), exit: 1}
			}
			return fakeAnswer{stream: streamOf(t, "plain.jsonl", named...)}
		}}
		result := runPlan(t, Plan{
			Module: fixtureModule,
			Passes: []Pass{
				{Name: "wave 1", Tests: []NamedTest{{Package: betaPackage, Test: "TestHalf"}, {Package: alphaPackage, Test: "TestAdd"}}},
				{Name: "wave 2", Tests: []NamedTest{{Package: alphaPackage, Test: "TestSkipped"}},
					Waits: []NamedTest{{Package: betaPackage, Test: "TestHalf"}}},
				{Name: "rest", Packages: []string{alphaPackage, emptyPackage}, Skip: "^(TestAdd|TestSkipped)$"},
			},
			Beside: beside,
		}, fake)
		for _, note := range fake.notes() {
			if strings.Contains(note, "TestSkipped") || strings.Contains(note, "-skip") {
				t.Errorf("with beside %t a go test after the red wave started: %q", beside, note)
			}
		}
		units := result.units()
		for _, want := range []string{
			alphaPackage + " TestSkipped Skipped",
			alphaPackage + " -skip ^(TestAdd|TestSkipped)$ Skipped",
			emptyPackage + " -skip ^(TestAdd|TestSkipped)$ Skipped",
			betaPackage + " TestHalf Failed",
		} {
			if !slices.Contains(units, want) {
				t.Errorf("with beside %t the units %q lack %q", beside, units, want)
			}
		}
		failures := result.failures()
		if result.exit != 1 || len(failures) == 0 {
			t.Fatalf("with beside %t the run exited %d with %d Failures, want 1 and beta's", beside, result.exit, len(failures))
		}
		if where := *failures[0].Where; where != betaPackage+" TestHalf" {
			t.Errorf("with beside %t the first Failure is in %q, want the named test's unit", beside, where)
		}
	}
}

// TestAPassThatSkipsRerunsWithItsSkip fails a package run with -skip, and its Failure's command reruns it with the
// same -skip, so a person reruns what the pass ran.
func TestAPassThatSkipsRerunsWithItsSkip(t *testing.T) {
	t.Parallel()
	fake := &fakeTestGo{answer: func(arguments []string) fakeAnswer {
		return fakeAnswer{stream: streamOf(t, "broken.jsonl", packagesNamed(arguments)...), exit: 1}
	}}
	broken := fixtureModule + "/broken"
	result := runPlan(t, Plan{
		Module: fixtureModule,
		Passes: []Pass{{Name: "rest", Packages: []string{broken}, Skip: "^TestProduct_"}},
	}, fake)
	failures := result.failures()
	if len(failures) == 0 || failures[len(failures)-1].Rerun == nil {
		t.Fatalf("the red pass wrote no Failure with a rerun: %v\n%s", failures, result.stderr)
	}
	if rerun := *failures[len(failures)-1].Rerun; !strings.Contains(rerun, "-skip '^TestProduct_'") {
		t.Errorf("the rerun %q doesn't carry the pass's -skip", rerun)
	}
}

// TestPassesThatCantRunAsDeclaredAreRefused refuses, before anything runs, each way ordered passes can't run as
// declared.
func TestPassesThatCantRunAsDeclaredAreRefused(t *testing.T) {
	t.Parallel()
	add := NamedTest{Package: alphaPackage, Test: "TestAdd"}
	for _, given := range []struct {
		name   string
		plan   Plan
		refuse string
	}{
		{"a wait on a later pass", Plan{Passes: []Pass{
			{Name: "wave 1", Waits: []NamedTest{add}},
			{Name: "wave 2", Tests: []NamedTest{add}},
		}}, `the pass "wave 1" waits on ` + add.String() + ", which no pass before it names"},
		{"a wait on its own pass", Plan{Passes: []Pass{
			{Name: "wave 1", Tests: []NamedTest{add}, Waits: []NamedTest{add}},
		}}, "which no pass before it names"},
		{"a named test twice", Plan{Passes: []Pass{
			{Name: "wave 1", Tests: []NamedTest{add}},
			{Name: "wave 2", Tests: []NamedTest{add}},
		}}, `the pass "wave 2" runs ` + add.String() + `, which the pass "wave 1" runs already`},
		{"a package the plan runs already", Plan{Packages: []string{alphaPackage}, Passes: []Pass{
			{Name: "rest", Packages: []string{alphaPackage}},
		}}, "which the plan's packages runs already"},
		{"a subtest", Plan{Passes: []Pass{
			{Name: "wave 1", Tests: []NamedTest{{Package: alphaPackage, Test: "TestAdd/sub"}}},
		}}, "a named test is an import path and a top-level test"},
		{"no name", Plan{Passes: []Pass{{Tests: []NamedTest{add}}}}, "an ordered pass has no name"},
		{"a skip that doesn't compile", Plan{Passes: []Pass{
			{Name: "rest", Packages: []string{alphaPackage}, Skip: "^(TestAdd"},
		}}, "doesn't compile"},
	} {
		t.Run(given.name, func(t *testing.T) {
			t.Parallel()
			if _, failure := testPasses(given.plan); failure == nil || !strings.Contains(failure.Error(), given.refuse) {
				t.Errorf("the plan was answered %v, want a refusal saying %q", failure, given.refuse)
			}
		})
	}
}

// TestWavePassesOrdersTestsAfterTheirOwners sets named tests out in waves from what each waits on: a test after its
// last owner's wave, an owner this run doesn't hold left out, and each wave's waits its tests' owners.
func TestWavePassesOrdersTestsAfterTheirOwners(t *testing.T) {
	t.Parallel()
	named := func(test string) NamedTest { return NamedTest{Package: "example.com/fixture/products", Test: test} }
	compiler, runtime, reader, late, alone := named("TestProduct_Compiler"), named("TestProduct_Runtime"),
		named("TestProduct_Reader"), named("TestProduct_Late"), named("TestProduct_Alone")
	passes, failure := WavePasses("wave", []NamedTest{late, reader, compiler, runtime, alone}, map[NamedTest][]NamedTest{
		runtime: {compiler},
		reader:  {compiler, runtime, named("TestProduct_NotInThisRun")},
		late:    {reader},
	})
	if failure != nil {
		t.Fatal(failure)
	}
	said := []string{}
	for _, pass := range passes {
		tests, waits := []string{}, []string{}
		for _, test := range pass.Tests {
			tests = append(tests, test.Test)
		}
		for _, wait := range pass.Waits {
			waits = append(waits, wait.Test)
		}
		said = append(said, pass.Name+": "+strings.Join(tests, " ")+" | waits "+strings.Join(waits, " "))
	}
	expectEqual(t, "the waves", said, []string{
		"wave 1: TestProduct_Compiler TestProduct_Alone | waits ",
		"wave 2: TestProduct_Runtime | waits TestProduct_Compiler",
		"wave 3: TestProduct_Reader | waits TestProduct_Compiler TestProduct_Runtime",
		"wave 4: TestProduct_Late | waits TestProduct_Reader",
	})
	if _, failure := testPasses(Plan{Passes: passes}); failure != nil {
		t.Errorf("the waves don't run as a plan: %v", failure)
	}
}

// TestWavePassesRefusesACycleAndATestTwice refuses waits no order can start, and a test named twice.
func TestWavePassesRefusesACycleAndATestTwice(t *testing.T) {
	t.Parallel()
	first, second := NamedTest{Package: alphaPackage, Test: "TestFirst"}, NamedTest{Package: alphaPackage, Test: "TestSecond"}
	_, failure := WavePasses("wave", []NamedTest{first, second}, map[NamedTest][]NamedTest{first: {second}, second: {first}})
	if failure == nil || !strings.Contains(failure.Error(), "a cycle, which no order can start: "+first.String()+" waits on "+second.String()+" waits on "+first.String()) {
		t.Errorf("a cycle was answered %v, want a refusal naming it", failure)
	}
	if _, failure := WavePasses("wave", []NamedTest{first, first}, nil); failure == nil || !strings.Contains(failure.Error(), "named twice") {
		t.Errorf("a test named twice was answered %v, want a refusal", failure)
	}
}
