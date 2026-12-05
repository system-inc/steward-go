package release

import (
	"bytes"
	"strings"
	"testing"
)

// planDeclaration is a release of the workspace's tool numbered by numbering, as a runner's plan reads it.
func planDeclaration(numbering Numbering) Declaration {
	return Declaration{Versioning: Versioning{Series: "0.2", Numbered: numbering}, Shipped: []Shipped{toolShipped}}
}

// planAnswer is what one PlanCommand answered.
type planAnswer struct {
	exit   int
	output string
	errors string
}

// runPlan runs PlanCommand with arguments against repository.
func runPlan(declaration Declaration, repository *fakeRepository, arguments ...string) planAnswer {
	var output, errors bytes.Buffer
	exit := PlanCommand(arguments, declaration, repository.git, &output, &errors)
	return planAnswer{exit: exit, output: output.String(), errors: errors.String()}
}

// coreChanged is the workspace with the package its command imports changed since v0.2.1.
func coreChanged() *fakeRepository {
	return shippedChange(map[string]string{"internal/core/core.go": "package core\n\nfunc Run() string { return \"changed\" }\n"})
}

func TestPlanCommandAnswersARelease(t *testing.T) {
	answer := runPlan(planDeclaration(NumberedByPullRequest), coreChanged())
	if answer.exit != 0 {
		t.Fatalf("the plan exits %d, want 0: %s", answer.exit, answer.errors)
	}
	if want := "version=0.2.2\nrelease=true\n"; answer.output != want {
		t.Errorf("the plan printed %q, want %q", answer.output, want)
	}
	for _, want := range []string{"compared with v0.2.1", "tool by internal/core", "shipped changed: tool releases 0.2.2"} {
		if !strings.Contains(answer.errors, want) {
			t.Errorf("the plan said %q, want it to say %q", answer.errors, want)
		}
	}
}

func TestPlanCommandTakesTheRunnersNumber(t *testing.T) {
	answer := runPlan(planDeclaration(NumberedByRunner), coreChanged(), "--number", "1200")
	if answer.exit != 0 || answer.output != "version=0.2.1200\nrelease=true\n" {
		t.Errorf("the plan exits %d printing %q, want 0 and 0.2.1200 released: %s", answer.exit, answer.output, answer.errors)
	}
}

func TestPlanCommandReleasesNothingWhenNothingShippedChanged(t *testing.T) {
	repository := shippedChange(map[string]string{"internal/core/core_test.go": "package core\n\n// a test changed\n"})
	answer := runPlan(planDeclaration(NumberedByPullRequest), repository)
	if answer.exit != 0 {
		t.Fatalf("the plan exits %d, want 0: %s", answer.exit, answer.errors)
	}
	if want := "version=0.2.2\nrelease=false\n"; answer.output != want {
		t.Errorf("the plan printed %q, want %q", answer.output, want)
	}
	if !strings.Contains(answer.errors, "nothing the release ships changed, so nothing is released") {
		t.Errorf("the plan said %q, want it to say nothing shipped changed", answer.errors)
	}
}

func TestPlanCommandReleasesNothingWhenTheVersionIsNotHigher(t *testing.T) {
	repository := coreChanged()
	repository.tags = append(repository.tags, fakeTag{name: "v0.2.50", commit: fakeCommitID("elsewhere")})
	answer := runPlan(planDeclaration(NumberedByRunner), repository, "--number", "49")
	if answer.exit != 0 {
		t.Fatalf("the plan exits %d, want 0: %s", answer.exit, answer.errors)
	}
	if want := "version=0.2.49\nrelease=false\n"; answer.output != want {
		t.Errorf("the plan printed %q, want %q", answer.output, want)
	}
	if !strings.Contains(answer.errors, "0.2.49 is no higher than the newest release, v0.2.50, so nothing is released") {
		t.Errorf("the plan said %q, want it to say why", answer.errors)
	}
}

func TestPlanCommandRefusesItsArguments(t *testing.T) {
	for _, arguments := range [][]string{
		{"--number"},
		{"--count", "3"},
		{"3"},
		{"--number", "3", "--number", "4"},
		{"--number=3"},
	} {
		answer := runPlan(planDeclaration(NumberedByRunner), coreChanged(), arguments...)
		if answer.exit != 2 || answer.output != "" || !strings.Contains(answer.errors, "release-plan takes --number <n> or nothing") {
			t.Errorf("the arguments %q exit %d printing %q and saying %q, want 2, nothing printed, and the usage", arguments, answer.exit, answer.output, answer.errors)
		}
	}
}

func TestPlanCommandCantAnswer(t *testing.T) {
	shallow := coreChanged()
	shallow.shallow = true
	noMerge := coreChanged()
	noMerge.subjects = []string{"the first commit"}
	cases := []struct {
		name        string
		declaration Declaration
		repository  *fakeRepository
		arguments   []string
		says        string
	}{
		{"a shallow checkout", planDeclaration(NumberedByPullRequest), shallow, nil, "the checkout is shallow"},
		{"a runner's release handed no number", planDeclaration(NumberedByRunner), coreChanged(), nil, "is handed a number"},
		{"a runner's number with a leading zero", planDeclaration(NumberedByRunner), coreChanged(), []string{"--number", "07"}, "is handed a number"},
		{"a pull request's release handed a number", planDeclaration(NumberedByPullRequest), coreChanged(), []string{"--number", "3"}, "is numbered from git"},
		{"no merged pull request", planDeclaration(NumberedByPullRequest), noMerge, nil, "holds no merged pull request"},
		{"nothing shipped", Declaration{Versioning: seriesVersioning}, coreChanged(), nil, "ships at least one thing"},
	}
	for _, tested := range cases {
		t.Run(tested.name, func(t *testing.T) {
			answer := runPlan(tested.declaration, tested.repository, tested.arguments...)
			// Nothing on standard output, since a plan that can't answer must never read as nothing to release.
			if answer.exit != 1 || answer.output != "" {
				t.Errorf("exits %d printing %q, want 1 and nothing printed", answer.exit, answer.output)
			}
			if !strings.Contains(answer.errors, "release-plan can't answer: ") || !strings.Contains(answer.errors, tested.says) {
				t.Errorf("said %q, want it to say it can't answer because %q", answer.errors, tested.says)
			}
		})
	}
}
