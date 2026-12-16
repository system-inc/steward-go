package gomodule

import (
	"fmt"
	"path"
	"slices"
	"strings"
)

// ModulePath is the path a go.mod's module directive names, empty when the file holds none. A module directive that
// doesn't name one module, and a second module directive, are refused, as the go command refuses them.
func (file File) ModulePath() (string, error) {
	modulePath, namedAt := "", 0
	for _, read := range file.directives {
		if read.keyword != "module" {
			continue
		}
		if len(read.arguments) != 1 || read.arguments[0].punctuation {
			return "", fmt.Errorf("%s line %d is a module directive that doesn't name one module", file.name, read.line)
		}
		if namedAt != 0 {
			return "", fmt.Errorf("%s line %d is a module directive, and line %d already names the module", file.name, read.line, namedAt)
		}
		modulePath, namedAt = read.arguments[0].text, read.line
	}
	return modulePath, nil
}

// GoVersion is the version the go directive names, such as 1.22.3, empty when the file holds none.
func (file File) GoVersion() string {
	version := ""
	for _, read := range file.directives {
		if read.keyword == "go" && len(read.arguments) == 1 {
			version = read.arguments[0].text
		}
	}
	return version
}

// Use is one use directive of a go.work: the directory it names, as written, and its line.
type Use struct {
	// Directory is the module's directory as the go.work writes it, relative to the go.work's directory unless it is
	// rooted, neither cleaned nor joined to anything.
	Directory string
	Line      int
}

// Uses are a go.work's use directives, in the order the file gives them. A use that doesn't name one directory is
// refused, as the go command refuses it.
func (file File) Uses() ([]Use, error) {
	uses := []Use{}
	for _, read := range file.directives {
		if read.keyword != "use" {
			continue
		}
		if len(read.arguments) != 1 || read.arguments[0].punctuation || read.arguments[0].text == "" {
			return nil, fmt.Errorf("%s line %d is a use directive that doesn't name one directory", file.name, read.line)
		}
		uses = append(uses, Use{Directory: read.arguments[0].text, Line: read.line})
	}
	return uses, nil
}

// Tool is one tool directive of a go.mod: the package it names, which `go tool` runs by its last path element, and its
// line.
type Tool struct {
	// Package is the tool's package path as the go.mod writes it, unquoted when it was quoted.
	Package string
	// Line is the line of the go.mod the tool is named on, counted from 1.
	Line int
}

// Name is the name `go tool <name>` runs the tool by, as the go command names it: its package's last path element, or,
// when that element is a major version, `v2` and above with no leading zero, the element before it, so
// example.com/lint/v2 is the tool lint while example.com/lint/v1 is the tool v1. A package path of one element is its
// own name.
func (tool Tool) Name() string {
	directory, name := path.Split(tool.Package)
	if directory != "" && isMajorVersion(name) {
		return path.Base(path.Dir(tool.Package))
	}
	return name
}

// isMajorVersion says whether element is a major version element the go command names a tool past: `v` and a number
// of 2 or more written with no leading zero, never v0, v1 or v05.
func isMajorVersion(element string) bool {
	digits, isVersion := strings.CutPrefix(element, "v")
	if !isVersion || digits == "" || digits[0] == '0' || digits == "1" {
		return false
	}
	return strings.Trim(digits, "0123456789") == ""
}

// Tools are a go.mod's tool directives, one to a line and in a block, in the order the file gives them. A tool that
// doesn't name one package is refused, as the go command refuses it.
func (file File) Tools() ([]Tool, error) {
	tools := []Tool{}
	for _, read := range file.directives {
		if read.keyword != "tool" {
			continue
		}
		if len(read.arguments) != 1 || read.arguments[0].punctuation || read.arguments[0].text == "" {
			return nil, fmt.Errorf("%s line %d is a tool directive that doesn't name one package", file.name, read.line)
		}
		tools = append(tools, Tool{Package: read.arguments[0].text, Line: read.line})
	}
	return tools, nil
}

// Replace is one replace directive, `Path [Version] => NewPath [NewVersion]`: the module it replaces, at Version or,
// when Version is empty, at every one, and what replaces it, another module at NewVersion, or, when NewVersion is
// empty, the directory NewPath, as written and relative to the directory of the file that names it unless it is
// rooted.
type Replace struct {
	Path       string
	Version    string
	NewPath    string
	NewVersion string
	Line       int
}

// IsDirectory says whether a directory replaces the module rather than another module's version.
func (replace Replace) IsDirectory() bool {
	return replace.NewVersion == ""
}

// Replaces are a go.mod's or go.work's replace directives, in the order the file gives them, each read as the go
// command reads one: a replacement with no version is a directory, and one with a version is a module. A directive
// that isn't a module, maybe a version, =>, and its replacement, a replacement with no version that isn't a directory
// path, and a directory given a version are refused, as the go command refuses them.
func (file File) Replaces() ([]Replace, error) {
	replaces := []Replace{}
	for _, read := range file.directives {
		if read.keyword != "replace" {
			continue
		}
		replace, failure := file.readReplace(read)
		if failure != nil {
			return nil, failure
		}
		replaces = append(replaces, replace)
	}
	return replaces, nil
}

// readReplace reads one replace directive, as Replaces says.
func (file File) readReplace(read directive) (Replace, error) {
	words := []string{}
	for _, argument := range read.arguments {
		if argument.punctuation {
			return Replace{}, fmt.Errorf("%s line %d is a replace directive holding %q", file.name, read.line, argument.text)
		}
		words = append(words, argument.text)
	}
	// How many words come before the arrow and after it; with no arrow, before is -1.
	arrow := slices.Index(words, "=>")
	before, after := arrow, len(words)-arrow-1
	if before < 1 || before > 2 || after < 1 || after > 2 {
		return Replace{}, fmt.Errorf("%s line %d is a replace directive that isn't a module, maybe a version, =>, and its replacement", file.name, read.line)
	}
	replace := Replace{Path: words[0], NewPath: words[arrow+1], Line: read.line}
	if before == 2 {
		replace.Version = words[1]
	}
	if after == 2 {
		replace.NewVersion = words[arrow+2]
	}
	isDirectory := isDirectoryPath(replace.NewPath)
	switch {
	case after == 1 && !isDirectory:
		return Replace{}, fmt.Errorf("%s line %d replaces %s with %q, which has no version and isn't a directory, one starting with ./, ../ or /", file.name, read.line, replace.Path, replace.NewPath)
	case after == 2 && isDirectory:
		return Replace{}, fmt.Errorf("%s line %d replaces %s with the directory %q at a version, and a directory has none", file.name, read.line, replace.Path, replace.NewPath)
	}
	return replace, nil
}

// isDirectoryPath says whether a replacement is a directory, as the go command decides it: `.` or `..` or a path
// starting with either and a separator, a rooted path, or one starting with a drive letter, in either system's
// separators, since a go.mod moves between them.
func isDirectoryPath(replacement string) bool {
	for _, prefix := range []string{"./", `.\`, "../", `..\`, "/", `\`} {
		if strings.HasPrefix(replacement, prefix) {
			return true
		}
	}
	hasDriveLetter := len(replacement) >= 2 && replacement[1] == ':' &&
		('A' <= replacement[0] && replacement[0] <= 'Z' || 'a' <= replacement[0] && replacement[0] <= 'z')
	return replacement == "." || replacement == ".." || hasDriveLetter
}
