package steward

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// gitSubmodule is one submodule a .gitmodules names: its name, which names its git directory under its parent's
// modules directory, and the path it is checked out at.
type gitSubmodule struct {
	name string
	path string
}

// readSubmodules reads the submodules a .gitmodules names: each `submodule.<name>.path`, the last one a submodule
// sets winning, as git reads them, in the order the submodules are first named, and a path two submodules share once,
// under the first one's name. It reads the file by git's own config grammar and answers an error for anything git
// wouldn't read, never a guess at what was meant: a line that isn't a section, a variable or a comment, a value with
// an escape git rejects or a quote left open, a variable outside any section, and a submodule's path given with no
// value.
func readSubmodules(content []byte) ([]gitSubmodule, error) {
	settings, failure := parseGitConfig(content)
	if failure != nil {
		return nil, failure
	}
	order := []string{}
	paths := map[string]string{}
	for _, setting := range settings {
		if setting.section != "submodule" || setting.subsection == "" || setting.key != "path" {
			continue
		}
		if setting.value == nil {
			return nil, fmt.Errorf("the submodule %q is given a path with no value", setting.subsection)
		}
		if _, named := paths[setting.subsection]; !named {
			order = append(order, setting.subsection)
		}
		paths[setting.subsection] = *setting.value
	}
	submodules := []gitSubmodule{}
	for _, name := range order {
		shared := slices.ContainsFunc(submodules, func(earlier gitSubmodule) bool { return earlier.path == paths[name] })
		if !shared {
			submodules = append(submodules, gitSubmodule{name: name, path: paths[name]})
		}
	}
	return submodules, nil
}

// configSetting is one variable a config file sets: its section and key lowercased, as git compares them, its
// subsection as written, and its value, nil for a variable named with no `=`, which git reads as true.
type configSetting struct {
	section    string
	subsection string
	key        string
	value      *string
}

// configReader reads a config file one character at a time, as git's own parser does: a carriage return before a
// newline is read as the newline, and the end of the file reads as a newline that says it is the end.
type configReader struct {
	content  []byte
	position int
	ended    bool
	line     int
}

func (reader *configReader) next() byte {
	if reader.position >= len(reader.content) {
		reader.ended = true
		return '\n'
	}
	character := reader.content[reader.position]
	reader.position++
	if character == '\r' && reader.position < len(reader.content) && reader.content[reader.position] == '\n' {
		reader.position++
		character = '\n'
	}
	if character == '\n' {
		reader.line++
	}
	return character
}

// parseGitConfig reads every setting of a config file, in the order written, by the grammar git's config.c reads,
// a UTF-8 byte order mark before it skipped:
// sections `[name]`, `[name "subsection"]` and the older `[name.subsection]`, variables `key = value` or `key`
// alone, comments from `#` or `;`, and values with quotes, the escapes \\ \" \n \t \b, and a backslash before a
// newline that continues the line.
func parseGitConfig(content []byte) ([]configSetting, error) {
	reader := &configReader{content: bytes.TrimPrefix(content, []byte("\xef\xbb\xbf")), line: 1}
	settings := []configSetting{}
	section, subsection := "", ""
	inSection, comment := false, false
	for {
		character := reader.next()
		switch {
		case character == '\n':
			if reader.ended {
				return settings, nil
			}
			comment = false
		case comment, isConfigSpace(character):
		case character == '#' || character == ';':
			comment = true
		case character == '[':
			var failure error
			if section, subsection, failure = reader.sectionHeader(); failure != nil {
				return nil, fmt.Errorf("line %d: %w", reader.line, failure)
			}
			inSection = true
		case isAlpha(character):
			if !inSection {
				return nil, fmt.Errorf("line %d: a variable comes before any section", reader.line)
			}
			key, value, failure := reader.variable(character)
			if failure != nil {
				return nil, fmt.Errorf("line %d: %w", reader.line, failure)
			}
			settings = append(settings, configSetting{section: section, subsection: subsection, key: key, value: value})
		default:
			return nil, fmt.Errorf("line %d: %q starts no section, variable or comment", reader.line, character)
		}
	}
}

// sectionHeader reads a section's header after its `[`: a name of letters, digits, `-` and `.`, lowercased, then
// `]`, or a space and a subsection in quotes, where a backslash keeps the character after it, then `]`. A name
// holding a dot is the older spelling, its first part the section and the rest the subsection, lowercased as git
// reads it.
func (reader *configReader) sectionHeader() (string, string, error) {
	var name strings.Builder
	for {
		character := reader.next()
		switch {
		case reader.ended:
			return "", "", errors.New("a section's header isn't closed")
		case character == ']':
			if name.Len() == 0 {
				return "", "", errors.New("a section's header names no section")
			}
			section, subsection, _ := strings.Cut(name.String(), ".")
			return section, subsection, nil
		case isConfigSpace(character):
			return reader.quotedSubsection(name.String(), character)
		case isKeyCharacter(character) || character == '.':
			name.WriteByte(lower(character))
		default:
			return "", "", fmt.Errorf("a section's name holds %q", character)
		}
	}
}

// quotedSubsection reads `"subsection"]` after a section's name and the space after it.
func (reader *configReader) quotedSubsection(name string, character byte) (string, string, error) {
	for isConfigSpace(character) {
		if character == '\n' {
			return "", "", errors.New("a section's header isn't closed")
		}
		character = reader.next()
	}
	if character != '"' {
		return "", "", errors.New("a subsection isn't in quotes")
	}
	var subsection strings.Builder
	for {
		character = reader.next()
		if character == '\\' {
			character = reader.next()
		} else if character == '"' {
			break
		}
		if character == '\n' {
			return "", "", errors.New("a subsection's quote isn't closed on its line")
		}
		subsection.WriteByte(character)
	}
	if reader.next() != ']' {
		return "", "", errors.New("a subsection isn't followed by ]")
	}
	// A name with a dot before a quoted subsection is read whole, its first part the section, as git joins them.
	section, before, dotted := strings.Cut(name, ".")
	if dotted {
		return section, before + "." + subsection.String(), nil
	}
	return section, subsection.String(), nil
}

// variable reads a variable after its first letter: its key of letters, digits and `-`, lowercased, then the end
// of the line, which sets it with no value, or `=` and its value.
func (reader *configReader) variable(first byte) (string, *string, error) {
	key := []byte{lower(first)}
	character := reader.next()
	for !reader.ended && isKeyCharacter(character) {
		key = append(key, lower(character))
		character = reader.next()
	}
	for character == ' ' || character == '\t' {
		character = reader.next()
	}
	if character == '\n' {
		return string(key), nil, nil
	}
	if character != '=' {
		return "", nil, fmt.Errorf("the variable %q is followed by %q, not =", key, character)
	}
	value, failure := reader.value()
	if failure != nil {
		return "", nil, fmt.Errorf("the variable %q: %w", key, failure)
	}
	return string(key), &value, nil
}

// value reads a value to the end of its line: space around it trimmed and space inside it kept, quotes that keep
// a comment's characters and the space at its ends, the escapes git knows, and a backslash before a newline that
// continues the value on the next line.
func (reader *configReader) value() (string, error) {
	var value []byte
	quoted, comment := false, false
	// trimFrom is where the space at the value's end starts, so it is cut there unless more follows it.
	trimFrom := -1
	for {
		character := reader.next()
		if character == '\n' {
			if quoted {
				return "", errors.New("a quote isn't closed by the end of its line")
			}
			if trimFrom >= 0 {
				value = value[:trimFrom]
			}
			return string(value), nil
		}
		if comment {
			continue
		}
		if isConfigSpace(character) && !quoted {
			if trimFrom < 0 {
				trimFrom = len(value)
			}
			if len(value) > 0 {
				value = append(value, character)
			}
			continue
		}
		if !quoted && (character == ';' || character == '#') {
			comment = true
			continue
		}
		trimFrom = -1
		switch character {
		case '\\':
			escaped := reader.next()
			switch escaped {
			case '\n':
				continue
			case 't':
				escaped = '\t'
			case 'b':
				escaped = '\b'
			case 'n':
				escaped = '\n'
			case '\\', '"':
			default:
				return "", fmt.Errorf("the escape \\%c is none git knows", escaped)
			}
			value = append(value, escaped)
		case '"':
			quoted = !quoted
		default:
			value = append(value, character)
		}
	}
}

// isConfigSpace is C's isspace, which git's parser asks.
func isConfigSpace(character byte) bool {
	return character == ' ' || character == '\t' || character == '\n' || character == '\v' || character == '\f' || character == '\r'
}

func isAlpha(character byte) bool {
	return (character >= 'a' && character <= 'z') || (character >= 'A' && character <= 'Z')
}

// isKeyCharacter is what a section's name or a key may hold: a letter, a digit or `-`.
func isKeyCharacter(character byte) bool {
	return isAlpha(character) || (character >= '0' && character <= '9') || character == '-'
}

func lower(character byte) byte {
	if character >= 'A' && character <= 'Z' {
		return character + 'a' - 'A'
	}
	return character
}
