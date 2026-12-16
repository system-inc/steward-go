// Package gomodule reads a Go project's go.mod and go.work files as the go command's modfile reads them, and its
// go.sum and go.work.sum files as the go command reads them, and says which of a project's modules holds an import
// path as the go command resolves one. It is the one reader of those files that steward, release, gotest and entry
// share, and it imports none of them.
//
// A file is read whole by the grammar before anything is read from it, so a line the go command would refuse, a
// keyword it doesn't know among them, is refused here too, naming the file and the line, rather than passed over: a
// misspelled replace passed over would read a module as served from somewhere the go command never serves it.
package gomodule

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// File is a go.mod or a go.work read into its directives by the go command's grammar, with the name it is said by.
type File struct {
	// name is the file as its refusals name it, such as go.mod or tools/go.mod, never the machine's path to it.
	name       string
	directives []directive
}

// token is one token of a go.mod or go.work line: a word, unquoted when it was quoted, or one of the punctuation
// characters the go command reads as a token of its own.
type token struct {
	text        string
	punctuation bool
}

// directive is one directive of a go.mod or go.work, its keyword, its arguments and its line. A directive in a block,
// `keyword (` to `)`, is its block's keyword's.
type directive struct {
	keyword   string
	arguments []token
	line      int
}

// punctuation are the characters the go command reads as a token of their own.
const punctuation = "()[]{},"

// grammar is the keywords a go.mod or go.work holds, as the go command's modfile reads them: the keyword of each
// directive it knows, and the keywords that may open a block.
type grammar struct {
	keywords      []string
	blockKeywords []string
}

// The keywords of a go.mod and of a go.work. A keyword outside them is refused, as the go command refuses it, rather
// than passed over.
var (
	modGrammar = grammar{
		keywords:      []string{"module", "go", "toolchain", "godebug", "require", "exclude", "replace", "retract", "tool", "ignore"},
		blockKeywords: []string{"module", "godebug", "require", "exclude", "replace", "retract", "tool", "ignore"},
	}
	workGrammar = grammar{
		keywords:      []string{"go", "toolchain", "godebug", "use", "replace"},
		blockKeywords: []string{"godebug", "use", "replace"},
	}
)

// ParseMod reads a go.mod by the go command's grammar, name being the file as its refusals name it.
func ParseMod(name string, content []byte) (File, error) {
	return parse(name, content, modGrammar)
}

// ParseWork reads a go.work by the go command's grammar, name being the file as its refusals name it.
func ParseWork(name string, content []byte) (File, error) {
	return parse(name, content, workGrammar)
}

// parse reads a go.mod or go.work into its directives by the go command's grammar: words split by space, `//`
// comments to the end of a line, words in double quotes with Go's escapes or in backquotes, and blocks that open with
// `keyword (` and close with `)` on a line of its own. It refuses a line that doesn't read, a keyword or a block the
// grammar doesn't hold, and a block left open, naming the file and the line.
func parse(name string, content []byte, fileGrammar grammar) (File, error) {
	file := File{name: name, directives: []directive{}}
	block, blockLine := "", 0
	for index, line := range strings.Split(string(content), "\n") {
		tokens, failure := lineTokens(line)
		if failure != nil {
			return File{}, fmt.Errorf("%s line %d: %w", name, index+1, failure)
		}
		switch {
		case len(tokens) == 0:
		case block != "" && len(tokens) == 1 && tokens[0].punctuation && tokens[0].text == ")":
			block = ""
		case block != "":
			file.directives = append(file.directives, directive{keyword: block, arguments: tokens, line: index + 1})
		case tokens[0].punctuation:
			return File{}, fmt.Errorf("%s line %d starts with %q, not a directive", name, index+1, tokens[0].text)
		case !slices.Contains(fileGrammar.keywords, tokens[0].text):
			return File{}, fmt.Errorf("%s line %d holds the directive %q, which the go command doesn't know", name, index+1, tokens[0].text)
		case len(tokens) == 2 && tokens[1].punctuation && tokens[1].text == "(":
			if !slices.Contains(fileGrammar.blockKeywords, tokens[0].text) {
				return File{}, fmt.Errorf("%s line %d opens a %s block, and the go command reads none", name, index+1, tokens[0].text)
			}
			block, blockLine = tokens[0].text, index+1
		default:
			file.directives = append(file.directives, directive{keyword: tokens[0].text, arguments: tokens[1:], line: index + 1})
		}
	}
	if block != "" {
		return File{}, fmt.Errorf("%s line %d opens a %s block that is never closed", name, blockLine, block)
	}
	return file, nil
}

// lineTokens splits one line of a go.mod or go.work into its tokens. Only a space, a tab and a carriage return part
// them, as the go command's lexer reads them, and any other space is refused rather than read as a separator.
func lineTokens(line string) ([]token, error) {
	tokens := []token{}
	rest := strings.TrimSuffix(line, "\r")
	for rest != "" {
		character, width := utf8.DecodeRuneInString(rest)
		switch {
		case strings.HasPrefix(rest, "//"):
			return tokens, nil
		case isSeparator(character):
			rest = rest[width:]
		case strings.ContainsRune(punctuation, character):
			tokens = append(tokens, token{text: string(character), punctuation: true})
			rest = rest[width:]
		case character == '"' || character == '`':
			end := closingQuote(rest)
			if end < 0 {
				return nil, errors.New("a quoted word isn't closed on its line")
			}
			word, failure := strconv.Unquote(rest[:end+1])
			if failure != nil {
				return nil, fmt.Errorf("the quoted word %s doesn't unquote", rest[:end+1])
			}
			tokens = append(tokens, token{text: word})
			rest = rest[end+1:]
		case character == utf8.RuneError || unicode.IsSpace(character) || !unicode.IsPrint(character):
			return nil, fmt.Errorf("it holds the character %q, which no word may", character)
		default:
			// A word ends where a character that is no part of one starts, as the go command's isIdent says.
			end := strings.IndexFunc(rest, func(next rune) bool {
				return strings.ContainsRune(punctuation, next) || unicode.IsSpace(next) || !unicode.IsPrint(next)
			})
			if end < 0 {
				end = len(rest)
			}
			if comment := strings.Index(rest[:end], "//"); comment >= 0 {
				end = comment
			}
			tokens = append(tokens, token{text: rest[:end]})
			rest = rest[end:]
		}
	}
	return tokens, nil
}

// isSeparator is a character that parts the tokens of a go.mod or go.work line.
func isSeparator(character rune) bool {
	return character == ' ' || character == '\t' || character == '\r'
}

// closingQuote is the index of the quote that closes the quoted word text starts with, -1 when none does: a
// backquote closes at the next backquote, and a double quote at the next one no backslash escapes.
func closingQuote(text string) int {
	if text[0] == '`' {
		end := strings.IndexByte(text[1:], '`')
		if end < 0 {
			return -1
		}
		return end + 1
	}
	for index := 1; index < len(text); index++ {
		switch text[index] {
		case '\\':
			index++
		case '"':
			return index
		}
	}
	return -1
}
