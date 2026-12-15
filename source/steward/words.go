package steward

import (
	"fmt"
	"slices"
	"strings"
)

// wordGrammar is the grammar every entry a person reaches by words keeps, the project's own commands and its generators
// alike (libraries/nexus/source/steward/contract/Commands.md, The project's own commands, and generate, Reached by
// words), told for one kind of entry: each word small letters and digits joined by single dashes; a group is a word
// holding entries and further groups, with a line saying what they are for; no first word is a standard command's;
// each name is used once among what stands beside it; and every group holds at least one entry. The words are read in
// order, and each names what the one before holds.
type wordGrammar[Entry any] struct {
	// kind and kinds name one entry that is no group, and several, as a refusal says them: "generator", "generators".
	kind  string
	kinds string
	// name and description read an entry's word and its line.
	name        func(entry Entry) string
	description func(entry Entry) string
	// held is what a group holds, nil for an entry that is no group.
	held func(entry Entry) []Entry
	// firstWordReason ends the refusal of a first word that is a standard command's, saying why none is.
	firstWordReason string
	// groupProblem and entryProblem are the problem with a group, or with an entry that is no group, beyond its words,
	// given its full words joined by single spaces; nil when it reads.
	groupProblem func(entry Entry, words string) error
	entryProblem func(entry Entry, words string) error
}

// byWords is one entry that is no group, with its full words joined by single spaces.
type byWords[Entry any] struct {
	words string
	entry Entry
}

// standardWords are the standard commands as a person types them, the two that judge nothing among them. No first word
// of the project's own commands or its generators is one.
func standardWords() []string {
	words := make([]string, 0, len(commandWords)+2)
	for _, known := range commandWords {
		words = append(words, known.word)
	}
	return append(words, generateWord, runWord)
}

// listed are each entry entries hold that is no group, a group's where the group stands, with its full words after
// groupWords, in the order they are declared.
func (grammar wordGrammar[Entry]) listed(entries []Entry, groupWords []string) []byWords[Entry] {
	var listed []byWords[Entry]
	for _, entry := range entries {
		words := append(slices.Clone(groupWords), grammar.name(entry))
		if held := grammar.held(entry); held != nil {
			listed = append(listed, grammar.listed(held, words)...)
			continue
		}
		listed = append(listed, byWords[Entry]{words: strings.Join(words, " "), entry: entry})
	}
	return listed
}

// walk follows arguments into entries, walking into each group as long as the next argument names one of what it
// holds: it answers the entry the walk ended at, the words that reached it and the arguments after them, and false when
// the first argument names none.
func (grammar wordGrammar[Entry]) walk(entries []Entry, arguments []string) (*Entry, []string, []string, bool) {
	if len(arguments) == 0 {
		return nil, nil, nil, false
	}
	index := slices.IndexFunc(entries, func(entry Entry) bool { return grammar.name(entry) == arguments[0] })
	if index < 0 {
		return nil, nil, nil, false
	}
	entry, words := &entries[index], []string{arguments[0]}
	for held := grammar.held(*entry); held != nil && len(words) < len(arguments); held = grammar.held(*entry) {
		inside := slices.IndexFunc(held, func(candidate Entry) bool { return grammar.name(candidate) == arguments[len(words)] })
		if inside < 0 {
			break
		}
		entry = &held[inside]
		words = append(words, arguments[len(words)])
	}
	return entry, words, arguments[len(words):], true
}

// problem is the problem with entries, the ones held together at the level groupWords name, empty for the first
// words, or nil when each reads: a name outside the grammar, a standard command's word first, a name used twice beside
// itself, a description that says nothing, a group holding nothing, or what groupProblem or entryProblem finds.
func (grammar wordGrammar[Entry]) problem(entries []Entry, groupWords []string) error {
	names := map[string]bool{}
	for _, entry := range entries {
		name := grammar.name(entry)
		words := strings.Join(append(slices.Clone(groupWords), name), " ")
		held := grammar.held(entry)
		kind := grammar.kind
		if held != nil {
			kind = "group"
		}
		switch {
		case !wordPattern.MatchString(name):
			return fmt.Errorf("the project's %s %q isn't named as a command is: small letters and digits, joined by dashes", kind, words)
		case len(groupWords) == 0 && slices.Contains(standardWords(), name):
			return fmt.Errorf("the project's %s %s has a standard command's name, %s", kind, name, grammar.firstWordReason)
		case names[name] && len(groupWords) == 0:
			return fmt.Errorf("the project names two %s %s, and a person calls each by its name", grammar.kinds, name)
		case names[name]:
			return fmt.Errorf("the project's group %s names two %s %s, and a person calls each by its words", strings.Join(groupWords, " "), grammar.kinds, name)
		case strings.TrimSpace(grammar.description(entry)) == "":
			return fmt.Errorf("the project's %s %s has no description, which --help and describe say", kind, words)
		}
		names[name] = true
		if held == nil {
			if problem := grammar.entryProblem(entry, words); problem != nil {
				return problem
			}
			continue
		}
		if len(held) == 0 {
			return fmt.Errorf("the project's group %s holds no %s, and a group is typed to reach one", words, grammar.kind)
		}
		if problem := grammar.groupProblem(entry, words); problem != nil {
			return problem
		}
		if problem := grammar.problem(held, append(slices.Clone(groupWords), name)); problem != nil {
			return problem
		}
	}
	return nil
}
