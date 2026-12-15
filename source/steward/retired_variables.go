package steward

import (
	"fmt"
	"strings"
)

// retiredVariables are the runner's variables the steward standard renamed or removed, in the order Commands.md's
// Inputs and nexus's source/steward/commands/tests/InputCases.json list them. A steward started with one set, even
// empty, is refused before anything runs, whatever it was asked, `run` and `--help` among them, naming each and what
// holds it now (retiredVariableProblem). Without the refusal a runner older than the standard would set only names this
// steward never reads, and the run would quietly judge the checkout as a Local run and could pass: a runner that lays
// the base in the checkout and names the change in STEWARD_CANDIDATE would see the base judged and the change waved
// through, and so would one that builds the steward from the base and says so in STEWARD_BUILT_FROM.
// This file goes once every runner sets the standard's names. They are a list of constants, apart from their
// successors, since TestTheDeclarationNamesEveryVariableTheLibraryReads finds a read by name only through such a list.
var retiredVariables = []string{
	"STEWARD_EVENT", "STEWARD_CANDIDATE", "STEWARD_BASE", "STEWARD_HISTORY", "STEWARD_BASELINE", "STEWARD_CACHE",
	"STEWARD_ARTIFACTS", "STEWARD_BUILT_FROM",
}

// retiredVariableSuccessors are each renamed variable's name in the standard. A retired variable it doesn't name has
// nothing in its place, and retiredVariableRemovals says why.
var retiredVariableSuccessors = map[string]string{
	"STEWARD_EVENT":     VariableRunReason,
	"STEWARD_CANDIDATE": VariableChangeCommit,
	"STEWARD_BASE":      VariableBaseCommit,
	"STEWARD_HISTORY":   VariableGitRepository,
	"STEWARD_BASELINE":  VariablePreviousBaseline,
	"STEWARD_CACHE":     VariableCacheDirectory,
	"STEWARD_ARTIFACTS": VariableArtifactsDirectory,
}

// retiredVariableRemovals say, for each retired variable no name took over, why nothing holds it now.
var retiredVariableRemovals = map[string]string{
	"STEWARD_BUILT_FROM": "every steward is the steward of the code it sits in",
}

// retiredVariableProblem refuses a steward whose environment sets a retired variable, naming each one set and the name
// that holds it now, or why nothing does, in the words nexus's kit says them, so the runner that set it learns to set
// the new names rather than seeing a run that ignored what it asked.
func retiredVariableProblem(environment Environment) error {
	said := []string{}
	for _, name := range retiredVariables {
		if _, set := environment.variable(name); !set {
			continue
		}
		if successor, renamed := retiredVariableSuccessors[name]; renamed {
			said = append(said, fmt.Sprintf("%s is set, a name the contract retired for %s", name, successor))
			continue
		}
		said = append(said, fmt.Sprintf("%s is set, a name the contract retired with nothing in its place, since %s", name, retiredVariableRemovals[name]))
	}
	if len(said) == 0 {
		return nil
	}
	return fmt.Errorf("%s: a steward refuses a retired name rather than judge a run its runner never asked for, so the "+
		"runner sets the new names", strings.Join(said, "; "))
}
