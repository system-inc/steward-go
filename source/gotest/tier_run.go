package gotest

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// tierTag is the build tag a tier's test files carry (tags.go), empty for the Unit tier, whose files carry none, and
// for a tier outside the contract's set.
func tierTag(tier steward.Tier) string {
	switch tier {
	case steward.TierIntegration:
		return IntegrationTag
	case steward.TierWebBrowser:
		return WebBrowserTag
	case steward.TierDeployed:
		return DeployedTag
	}
	return ""
}

// RunTier runs the plan's tests of the tier the step declares (steward.Context.Tier) as one step's work, through
// RunTests, so one Plan a project builds serves each of its tier steps, a step's tier deciding how each is built and
// which of its tests run (libraries/nexus/source/steward/contract/Commands.md, test):
//
//   - Unit builds with no tag, so only files with no tier tag build and a tagged file's tests never run. It runs the
//     plan's packages the untagged build holds a Go file of, so a package that holds tagged files alone is left out
//     rather than failing to build, and takes the rest of the plan as RunTests does.
//   - Integration, WebBrowser and Deployed build with the tier's tag, and run in each package only the top-level tests
//     defined in the test files the tag adds to `go list`'s listing (taggedPackages), by an exact -run, so a test of an
//     untagged file never runs though the tag's build holds it. The packages share one go test where their names allow
//     it, and a package whose names would run another's untagged test runs in one of its own (tierRunsOf). Each
//     package's unit is its import path.
//
// WebBrowser and Deployed run -count=1, since go's test cache can't see a browser or a deployment, and Deployed runs
// one package at a time, as a deployed tier runs one file at a time; the steward hands its programs the deployment in
// steward.VariableDeployedEnvironment. A Failure's rerun is `steward test <tier> <package>` (steward.Context.TestRerun).
// A budget is held to the units the tier runs, and one naming a unit it doesn't run is left to the step that does.
//
// The packages `steward test <tier> <package>` names (steward.Context.Packages) narrow the run to them, every go test
// -count=1, since a person who names one asked for it to run; one that holds no test of the tier among the plan's
// packages refuses the step, naming it. A plan whose packages hold no test file of the tier ends the step Skipped,
// saying so, and a refusal or a skip runs no go test, writes no count and holds no unit.
//
// Each listing costs one `go list` of the plan's packages for Unit, and two for every other tier, the untagged one
// and the tagged one, and the tagged files' tests are read from the files, building nothing. A step that declares no
// tier, a plan holding Tags of its own, which the tier decides, a Unit plan's test job built with another tier's tag, and
// a plan of any tier but Unit holding Races, Shards, Passes, Jobs or First, which each select tests by a -run of their
// own that would run tests the tier's exact run leaves out, answer an error and run nothing.
func RunTier(stepContext *steward.Context, plan Plan) (TestsRan, error) {
	tier := stepContext.Tier()
	none := TestsRan{Runs: []TestRun{}, Units: []TestUnit{}, written: &atomic.Bool{}, logBound: plan.TestLogBound,
		logsJudged: &atomic.Bool{}}
	if problem := checkTierPlan(tier, plan); problem != nil {
		return none, problem
	}
	untagged, failure := listTierPackages(stepContext, plan, nil)
	if failure != nil {
		return none, failure
	}
	tag := tierTag(tier)
	var selected []tierPackage
	tested := false
	if tag == "" {
		selected, tested = unitPackages(plan, untagged)
	} else {
		tagged, failure := listTierPackages(stepContext, plan, []string{tag})
		if failure != nil {
			return none, failure
		}
		if selected, failure = taggedPackages(plan, untagged, tagged); failure != nil {
			return none, failure
		}
		// A test named both in the tier's files and in the untagged files beside it, its internal and external test
		// packages building into one binary, can't be selected exactly: -run would run the untagged one too, under the
		// tier's name. So the step fails, naming each, and runs neither.
		if clashes := sameNamedTests(selected); len(clashes) > 0 {
			return none, stepContext.Fail(report.Failure{Message: fmt.Sprintf(
				"%s can't run exactly: each is a test the tier's files define and an untagged file beside them defines "+
					"too, in one test binary, so -run would run the untagged one as the tier's; rename one",
				strings.Join(clashes, ", "))})
		}
		tested = len(selected) > 0
	}
	named := stepContext.Packages()
	if len(named) > 0 {
		narrowed, problem := namedTierPackages(tier, selected, named, tag == "", untagged)
		if problem != nil {
			return none, problem
		}
		selected = narrowed
	}
	if !tested || len(selected) == 0 {
		return none, steward.Skip(fmt.Sprintf("the plan's packages hold no %s test file", tier.Word()))
	}
	return RunTests(stepContext, tierPlan(plan, tier, selected, len(named) > 0))
}

// tierPlan is plan as RunTests runs tier's selected packages: Unit's as its plain packages, built with no tag, and
// every other tier's as its exact runs (tierRunsOf), built with its tag; each package's directory kept for its rerun;
// the budgets of units it doesn't run left out; -count=1 for WebBrowser, Deployed and a run of named packages; and
// Deployed's go tests one after another.
func tierPlan(plan Plan, tier steward.Tier, selected []tierPackage, named bool) Plan {
	tiered := plan
	tiered.packageDirectories = map[string]string{}
	judged := []string{}
	for _, held := range selected {
		tiered.packageDirectories[held.importPath] = held.directory
		judged = append(judged, held.importPath)
	}
	tiered.Budgets = slices.DeleteFunc(slices.Clone(plan.Budgets), func(budget UnitBudget) bool {
		unitPackage, _, _ := strings.Cut(budget.Unit, " ")
		return !slices.Contains(judged, unitPackage)
	})
	if tag := tierTag(tier); tag == "" {
		tiered.Packages = judged
	} else {
		tiered.Packages = nil
		tiered.Tags = []string{tag}
		tiered.tierRuns = tierRunsOf(selected, tier == steward.TierDeployed)
	}
	if tier == steward.TierWebBrowser || tier == steward.TierDeployed || named {
		tiered.CountOnce = true
	}
	if tier == steward.TierDeployed {
		tiered.Beside = false
	}
	return tiered
}

// checkTierPlan refuses a run RunTier can't make as the tier says: a step that declares no tier, a plan with Tags of
// its own, since the tier decides them, and a plan of a tier with a tag holding Races, Shards, Passes, Jobs or First.
// Each of those selects tests by a -run of its own, which would run tests of untagged files the tier's exact run leaves
// out, or leave out the tier's own; no project yet runs a tagged tier under the race detector, so none is carried. The
// Unit tier's jobs may build with a tag of the project's own, and never with another tier's, whose tests they would run.
func checkTierPlan(tier steward.Tier, plan Plan) error {
	switch {
	case tier.Word() == "":
		return errors.New("gotest: RunTier runs the tests of the tier the step declares, and the step declares none")
	case len(plan.Tags) > 0:
		return fmt.Errorf("gotest: the plan hands RunTier the tags %s, and the %s tier decides its own build's tags",
			strings.Join(plan.Tags, ","), tier)
	case tier == steward.TierUnit:
		for _, job := range plan.Jobs {
			for _, tag := range job.Tags {
				if slices.Contains(tierTags, tag) {
					return fmt.Errorf("gotest: the test job %q builds with the tag %s, another tier's, and the %s tier "+
						"runs its own files' tests alone", job.Name, tag, tier)
				}
			}
		}
		return nil
	case len(plan.Races) > 0, len(plan.Shards) > 0, len(plan.Passes) > 0, len(plan.Jobs) > 0, len(plan.First) > 0:
		return fmt.Errorf("gotest: the plan of the %s tier holds races, shards, passes, jobs or a first pass, each "+
			"selecting tests by a -run of its own, and the tier runs exactly its own files' tests", tier)
	}
	return nil
}

// namedTierPackages are selected narrowed to the packages a person named, in the order selected holds them. A package
// named that holds no test of the tier among them refuses the step, naming it: for Unit, one the untagged build holds no
// test file of.
func namedTierPackages(tier steward.Tier, selected []tierPackage, named []string, unit bool, untagged map[string]listedTierPackage) ([]tierPackage, error) {
	for _, directory := range named {
		index := slices.IndexFunc(selected, func(held tierPackage) bool { return held.directory == directory })
		if index < 0 || (unit && len(untagged[selected[index].importPath].testFiles()) == 0) {
			return nil, steward.Refuse(fmt.Sprintf("the package %s holds no %s test among the packages the step runs",
				directory, tier.Word()))
		}
	}
	return slices.DeleteFunc(slices.Clone(selected), func(held tierPackage) bool {
		return !slices.Contains(named, held.directory)
	}), nil
}
