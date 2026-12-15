package steward

import (
	"fmt"
	"strings"
)

// retiredVariables are the runner's variables the steward standard renamed or removed, in the order Commands.md once
// listed them. A run that finds one set is refused before anything runs, naming it and what took its place
// (retiredVariableProblem). Without the refusal a runner older than the standard would set only names this steward
// never reads, and the run would quietly judge the checkout as a Local run and could pass: a runner that lays the base
// in the checkout and names the change in STEWARD_CANDIDATE would see the base judged and the change waved through,
// and so would one that builds the steward from the base and says so in STEWARD_BUILT_FROM.
// This file goes once every runner sets the standard's names. They are a list of constants, apart from their
// successors, since TestTheDeclarationNamesEveryVariableTheLibraryReads finds a read by name only through such a list.
var retiredVariables = []string{
	"STEWARD_EVENT", "STEWARD_CANDIDATE", "STEWARD_BASE", "STEWARD_HISTORY", "STEWARD_BASELINE", "STEWARD_CACHE",
	"STEWARD_ARTIFACTS", "STEWARD_BUILT_FROM",
}

// retiredVariableSuccessors are each renamed variable's name in the standard. A retired variable it doesn't name was
// removed, and retiredVariableRemovals says why.
var retiredVariableSuccessors = map[string]string{
	"STEWARD_EVENT":     VariableRunReason,
	"STEWARD_CANDIDATE": VariableChangeCommit,
	"STEWARD_BASE":      VariableBaseCommit,
	"STEWARD_HISTORY":   VariableGitRepository,
	"STEWARD_BASELINE":  VariablePreviousBaseline,
	"STEWARD_CACHE":     VariableCacheDirectory,
	"STEWARD_ARTIFACTS": VariableArtifactsDirectory,
}

// retiredVariableRemovals say, for each retired variable no name took over, what the standard does in its place.
var retiredVariableRemovals = map[string]string{
	"STEWARD_BUILT_FROM": "the steward standard builds every steward from the commit it judges, and a runner sets " +
		"nothing for that",
}

// retiredVariableProblem refuses a run whose environment sets a retired variable, naming each one set and the name the
// standard gives it, or why it has none, so the runner that set it learns it is older than this steward rather than
// seeing a run that ignored what it asked.
func retiredVariableProblem(environment Environment) error {
	said := []string{}
	for _, name := range retiredVariables {
		if _, set := environment.variable(name); !set {
			continue
		}
		if successor, renamed := retiredVariableSuccessors[name]; renamed {
			said = append(said, fmt.Sprintf("%s is set, and the steward standard renamed it %s", name, successor))
			continue
		}
		said = append(said, fmt.Sprintf("%s is set, and %s", name, retiredVariableRemovals[name]))
	}
	if len(said) == 0 {
		return nil
	}
	return fmt.Errorf("%s, so the runner that set it is older than this steward", strings.Join(said, "; "))
}
