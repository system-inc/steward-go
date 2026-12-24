package gotest

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

// A project whose tests run some packages a second way, under a wrapper of its own with `-exec`, under -race with a
// pattern, or with a variable only those tests should see, runs each as a job of the plan: one go test of its own,
// run after every pass of the plain run has ended green, one job after another, under the run's one stop and counts.

// TestJob is one extra go test of a plan, run with flags and variables of its own after the plain run.
type TestJob struct {
	// Name names the job wherever a job is named: its go test's stop line and each of its units, `<package> <Name>`,
	// which its Failures' Where and its budgets name, so a project's report keeps its own words for each part. It is
	// unique among the plan's jobs and opens with no dash, so its units never read as a race run's or a pass's.
	Name string
	// Packages are the import paths whose tests the job runs, as go list names them: never a pattern, since a package
	// the job was handed and never reported is judged by its name, and a pattern names none. One with a row in the
	// plan's Shards runs in its shards, listed, dealt and proved as any sharded package, every go test of it with the
	// job's flags and variables, and the rest in one go test, unless the job is Unsharded.
	Packages []string
	// Uncarried runs the job's go tests on the account's own go under a plan's TestCommand, its flags and variables
	// kept, recorded nowhere, as the command's Uncarried tests run: for a job whose flags or variables the command
	// can't carry, such as one that hands its test binaries to a wrapper with -exec, and which would otherwise be
	// refused there. With no TestCommand it changes nothing.
	Uncarried bool
	// Unsharded runs every package of the job in its one go test, a package with a row in the plan's Shards among
	// them, for a job whose go test can't be split: one that hands its test binaries to a wrapper with -exec, which
	// chooses the tests they run, or one whose -run selects a few tests of a sharded package.
	Unsharded bool
	// Run is go test's -run for the job, empty for every test. A job whose packages include a sharded one runs every
	// test, since each shard's -run names exactly the tests it was dealt (checkJobs), unless it is Unsharded.
	Run string
	// Race runs the job's go tests under -race, its sharded packages' listings and shards among them.
	Race bool
	// Tags are build tags the job's go tests are built with beside the plan's own Tags, all in the one -tags word go
	// takes, so a job alone runs the test files behind a tag no other go test of the plan builds. Handed as an argument
	// and never in `GOFLAGS`, which a test reads and every go it starts obeys, they reach the job's go tests alone: a
	// sharded package's listing and shards among them, and its Failures' reruns. Importers and Readers never see a
	// plan's jobs, so a project that narrows a run by its change names these tags in the scope's Plan too.
	Tags []string
	// Flags are flags the job's go test gets after the plan's own and before its -race and -run, such as
	// `-exec <wrapper>`, and its Failures' reruns carry them.
	Flags []string
	// Variables are set over the plan's own for the job's go test alone, taken out of the plan's Unset, and its
	// Failures' reruns set them before go. A run whose STEWARD_REPLAY is None sets an empty `GOCACHEPROG` whatever
	// they say, as Plan.replaysNothing says why.
	Variables map[string]string
}

// checkJobs refuses jobs that can't run as declared: a job with no name, one whose name opens with a dash, two of one
// name, one with no packages, an empty package or a pattern in place of an import path, a -run that doesn't compile,
// a -run beside a sharded package, or a unit the plain run or a pass already names, which the report would hold only
// once.
func checkJobs(plan Plan) error {
	units := plainUnits(plan)
	names := map[string]bool{}
	for _, job := range plan.Jobs {
		switch {
		case strings.TrimSpace(job.Name) == "":
			return errors.New("gotest: a test job has no name to say it by")
		case strings.HasPrefix(job.Name, "-"):
			return fmt.Errorf("gotest: the test job %q opens its name with a dash, which would read as a flag in its "+
				"units' names", job.Name)
		case names[job.Name]:
			return fmt.Errorf("gotest: two test jobs are named %q, and a job's name is what says it", job.Name)
		case len(job.Packages) == 0:
			return fmt.Errorf("gotest: the test job %q names no package", job.Name)
		}
		names[job.Name] = true
		if _, failure := regexp.Compile(job.Run); failure != nil {
			return fmt.Errorf("gotest: the test job %q's -run %q doesn't compile: %w", job.Name, job.Run, failure)
		}
		for _, importPath := range job.Packages {
			switch {
			case importPath == "":
				return fmt.Errorf("gotest: the test job %q names an empty package", job.Name)
			case isPackagePattern(importPath) || slices.Contains(goPatternWords, importPath):
				return fmt.Errorf("gotest: the test job %q names the pattern %s, and a job's package is an import path, "+
					"since a package a job never reported is judged by its name", job.Name, importPath)
			// A shard's -run is the one go test reads, naming exactly the tests dealt it from the package's whole
			// listing, which its shards are proved to run once each. A job's pattern would narrow that listing beneath
			// the row's pins and the proof, and joining two patterns into one -run reads them as a test and a subtest.
			case job.Run != "" && !job.Unsharded && plan.shardRowOf(importPath) != nil:
				return fmt.Errorf("gotest: the test job %q runs %s, which is sharded, with the -run %q, and a shard's "+
					"-run names exactly the tests it was dealt from its package's whole listing, which a job's own "+
					"pattern would narrow beneath the row's pins and its proof that each listed test ran once",
					job.Name, importPath, job.Run)
			}
			unit := testInvocation{job: &job}.unitName(importPath)
			if earlier, taken := units[unit]; taken {
				return fmt.Errorf("gotest: the test job %q runs %s, which %s runs already, and a unit is written once",
					job.Name, unit, earlier)
			}
			units[unit] = fmt.Sprintf("the test job %q", job.Name)
		}
	}
	return nil
}

// goPatternWords are the words go reads as a pattern of many packages rather than as one import path.
var goPatternWords = []string{"all", "std", "cmd", "tool", "work"}

// plainUnits are the units the plain run and the plan's passes name, each by what runs it: the plan's packages, each
// race token's, and each pass's.
func plainUnits(plan Plan) map[string]string {
	units := map[string]string{}
	for _, importPath := range plan.Packages {
		units[importPath] = "the plan's packages"
	}
	for _, token := range plan.Races {
		units[testInvocation{race: true, run: token.Run}.unitName(token.Package)] = "the race token " + token.String()
	}
	for _, pass := range plan.Passes {
		for _, test := range pass.Tests {
			units[test.String()] = fmt.Sprintf("the pass %q", pass.Name)
		}
		for _, importPath := range pass.Packages {
			units[testInvocation{run: pass.Run, skip: pass.Skip}.unitName(importPath)] = fmt.Sprintf("the pass %q",
				pass.Name)
		}
	}
	return units
}

// jobPasses are the plan's jobs as passes, one job a pass, so each starts only once everything before it has ended
// and nothing is red, side by side or not. A job's packages run in one go test, which gets the plan's flags, then its
// own, then -race and -run, and each of its sharded packages in a sharded job of its own beside it (runShardedJob).
func jobPasses(plan Plan) [][]testJob {
	passes := [][]testJob{}
	for index := range plan.Jobs {
		job := &plan.Jobs[index]
		arguments := slices.Concat([]string{"test", "-json"}, planFlags(plan, job))
		if job.Race {
			arguments = append(arguments, "-race")
		}
		if job.Run != "" {
			arguments = append(arguments, "-run", job.Run)
		}
		plain, sharded := []string{}, []testJob{}
		for _, importPath := range job.Packages {
			if shardRow := plan.shardRowOf(importPath); shardRow != nil && !job.Unsharded {
				sharded = append(sharded, testJob{name: job.Name + " sharded " + importPath,
					sharded: &shardedPackage{row: *shardRow, race: job.Race, job: job}})
				continue
			}
			plain = append(plain, importPath)
		}
		pass := []testJob{}
		if len(plain) > 0 {
			pass = append(pass, testJob{name: job.Name, invocations: []testInvocation{{
				arguments: slices.Concat(arguments, plain),
				packages:  plain,
				race:      job.Race,
				run:       job.Run,
				job:       job,
			}}})
		}
		passes = append(passes, append(pass, sharded...))
	}
	return passes
}

// jobVariables are the plan's variables with the job's set over them, and the plan's unset names without those the
// job sets, since a name both set and unset is refused; the plan's own for no job.
func jobVariables(plan Plan, job *TestJob) (map[string]string, []string) {
	if job == nil || len(job.Variables) == 0 {
		return plan.Variables, plan.Unset
	}
	variables := maps.Clone(plan.Variables)
	if variables == nil {
		variables = map[string]string{}
	}
	maps.Copy(variables, job.Variables)
	return variables, slices.DeleteFunc(slices.Clone(plan.Unset), func(name string) bool {
		_, set := job.Variables[name]
		return set
	})
}
