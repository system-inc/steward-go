package steward

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/system-inc/steward-go/source/report"
)

// declarationOf is what the project checks and needs, as describe's report holds it. Its inputs name every STEWARD_
// variable, since Run reads each of them strictly before any step, then each variable the library's own helpers read
// (libraryVariables), and then the project's own. Each command's steps hold the library's FirstParent, since any
// command that runs steps may run on Integrate or Preview with a base, and a report that shows a step the declaration
// never named would leave a person asking where it came from; its description says it is the library's and when it
// runs. Verify's hold the library's Generated too, when the project holds a generator, and its Secrets, when the
// project declares a secret pattern, and the generators are named by their full words, in the order generate runs
// them, when they read, since a declaration names none that don't. The project's own commands are named the same way,
// by their full words, in the order --help says them, and its caches and secret patterns sorted by code points, as a
// reader holds them, when they read. A step of test whose tier the project names in Gates carries `gates`, when they
// read.
func declarationOf(project Project) report.Declaration {
	declaration := report.Declaration{
		Toolchains: project.Toolchains,
		Inputs:     slices.Concat(stewardVariables, libraryVariables, project.Inputs),
		Metrics:    project.Metrics,
		Events:     project.Events,
	}
	if len(project.Caches) > 0 && cachesProblem(project.Caches) == nil {
		declaration.Caches = sortedDeclaredPaths(project.Caches)
	}
	if len(project.Secrets) > 0 && secretsProblem(project.Secrets) == nil {
		declaration.Secrets = sortedDeclaredPaths(project.Secrets)
	}
	if len(project.Generators) > 0 && generatorsProblem(project.Generators) == nil {
		for _, listed := range generatorGrammar.listed(project.Generators, nil) {
			declaration.Generators = append(declaration.Generators, report.DeclaredGenerator{Name: listed.words, Description: listed.entry.Description})
		}
	}
	if len(project.Commands) > 0 && projectCommandsProblem(project.Commands) == nil {
		for _, listed := range projectCommandGrammar.listed(project.Commands, nil) {
			declaration.ProjectCommands = append(declaration.ProjectCommands, report.DeclaredProjectCommand{Name: listed.words, Description: listed.entry.Description})
		}
	}
	// A step says its tier gates only for a project whose gates read, and only a step of test can: WebBrowser, the one
	// tier gates may name, is declared by test's own steps alone. A project naming none writes no `gates` for a reader
	// that doesn't read it yet (libraries/nexus/source/steward/contract/Report.md, Receivers first).
	var gates []Tier
	if gatesProblem(project) == nil {
		gates = project.Gates
	}
	for _, known := range commandWords {
		held := heldCommand(project, known.command)
		if held == nil {
			continue
		}
		var generators []Generator
		var secrets []string
		if known.command == report.CommandVerify {
			generators, secrets = project.Generators, project.Secrets
		}
		steps := orderedSteps(held, true, generators, secrets)
		declared := report.DeclaredCommand{Command: known.command, Steps: []report.DeclaredStep{}}
		for _, step := range steps {
			declaredStep := report.DeclaredStep{Name: step.Name, Phase: step.Phase, Gates: slices.Contains(gates, step.Tier)}
			if step.Description != "" {
				declaredStep.Description = new(step.Description)
			}
			declared.Steps = append(declared.Steps, declaredStep)
		}
		declaration.Commands = append(declaration.Commands, declared)
	}
	return declaration
}

// describe says the project's declaration in plain words: the one its report holds, the install it derived included.
func (run *commandRun) describe() report.Outcome {
	var words strings.Builder
	declared := declarationOf(run.project)
	if run.declared != nil {
		declared = *run.declared
	}
	describeDeclaration(&words, run.project.Name, declared)
	describeUnreadBeneath(&words, run.unreadBeneath)
	run.say("%s", strings.TrimSuffix(words.String(), "\n"))
	return report.OutcomePassed
}

// describeDeclaration says a declaration in plain words.
func describeDeclaration(words *strings.Builder, project string, declaration report.Declaration) {
	held := []string{}
	for _, declared := range declaration.Commands {
		held = append(held, strings.ToLower(string(declared.Command)))
	}
	held = append(held, "describe", "explain")
	if len(declaration.Generators) > 0 {
		held = append(held, generateWord)
	}
	fmt.Fprintf(words, "%s holds %s.\n", plain(project), strings.Join(held, ", "))
	for _, declared := range declaration.Commands {
		fmt.Fprintf(words, "\n%s runs, in order:\n", strings.ToLower(string(declared.Command)))
		if len(declared.Steps) == 0 {
			fmt.Fprintf(words, "  no steps\n")
		}
		describeSteps(words, declared.Steps)
	}
	if len(declaration.Generators) > 0 {
		fmt.Fprintf(words, "\ngenerate runs, in order:\n")
		width := 0
		for _, generator := range declaration.Generators {
			width = max(width, utf8.RuneCountInString(plain(generator.Name)))
		}
		for _, generator := range declaration.Generators {
			fmt.Fprintf(words, "  %-*s  %s\n", width, plain(generator.Name), plain(generator.Description))
		}
	}
	if len(declaration.ProjectCommands) > 0 {
		fmt.Fprintf(words, "\nThe project's own commands, which give no verdict:\n")
		width := 0
		for _, command := range declaration.ProjectCommands {
			width = max(width, utf8.RuneCountInString(plain(command.Name)))
		}
		for _, command := range declaration.ProjectCommands {
			fmt.Fprintf(words, "  %-*s  %s\n", width, plain(command.Name), plain(command.Description))
		}
	}
	fmt.Fprintf(words, "\nToolchains it needs:\n")
	if len(declaration.Toolchains) == 0 {
		fmt.Fprintf(words, "  none\n")
	}
	for _, name := range slices.Sorted(maps.Keys(declaration.Toolchains)) {
		fmt.Fprintf(words, "  %s %s\n", plain(name), plain(declaration.Toolchains[name]))
	}
	fmt.Fprintf(words, "\nInputs it reads:\n")
	for _, input := range declaration.Inputs {
		fmt.Fprintf(words, "  %s\n", plain(input))
	}
	fmt.Fprintf(words, "\nMetrics it measures:\n")
	if len(declaration.Metrics) == 0 {
		fmt.Fprintf(words, "  none\n")
	}
	for _, metric := range declaration.Metrics {
		fmt.Fprintf(words, "  %s, in %s, %s is better\n", plain(metric.Name), plain(metric.Unit), strings.ToLower(string(metric.Better)))
	}
	fmt.Fprintf(words, "\nEvents it prints:\n")
	if len(declaration.Events) == 0 {
		fmt.Fprintf(words, "  none\n")
	}
	for _, event := range declaration.Events {
		fields := []string{}
		for _, declaredField := range event.Fields {
			fields = append(fields, plain(declaredField.Name)+" "+string(declaredField.Type))
		}
		fmt.Fprintf(words, "  %s: %s\n", plain(event.Name), strings.Join(fields, ", "))
	}
	describeInstall(words, declaration.Install)
	if len(declaration.Caches) > 0 {
		fmt.Fprintf(words, "\nCaches a runner may carry into another working copy of this repository:\n")
		for _, cache := range declaration.Caches {
			fmt.Fprintf(words, "  %s\n", plain(cache))
		}
	}
	if len(declaration.Secrets) > 0 {
		fmt.Fprintf(words, "\nFiles that hold secrets, which a runner never copies, reports or commits:\n")
		for _, pattern := range declaration.Secrets {
			fmt.Fprintf(words, "  %s\n", plain(pattern))
		}
	}
}

// describeSteps says each step in the order it runs, its phase, its name and, where the project gives one,
// what it does, the descriptions lined up after the longest name, and of a step that gates, that its red run at a gate
// refuses the change.
func describeSteps(words *strings.Builder, steps []report.DeclaredStep) {
	nameWidth := 0
	for _, step := range steps {
		nameWidth = max(nameWidth, utf8.RuneCountInString(plain(step.Name)))
	}
	for _, step := range steps {
		said := []string{}
		if step.Description != nil {
			said = append(said, plain(*step.Description))
		}
		if step.Gates {
			said = append(said, "its red run at a gate refuses the change")
		}
		if len(said) == 0 {
			fmt.Fprintf(words, "  %-10s %s\n", step.Phase, plain(step.Name))
			continue
		}
		fmt.Fprintf(words, "  %-10s %-*s  %s\n", step.Phase, nameWidth, plain(step.Name), strings.Join(said, "; "))
	}
}
