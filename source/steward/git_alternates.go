package steward

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// alternatesDeepest is the deepest alternates file whose alternates are read, the store's own at 0, as git bounds
// them. Git passes over a deeper file's alternates with an error; this refuses them, since a store read without them
// may lack what it holds.
const alternatesDeepest = 5

// alternatesMost bounds how many alternates one store reads, so a history can't name more stores than a look through
// them all can bear.
const alternatesMost = 64

// alternatesFileBytesMost bounds an alternates file, far past what any list of directories takes.
const alternatesFileBytesMost = 64 << 10

// alternatesFile is where an objects directory names its alternates, from that directory.
var alternatesFile = filepath.Join("info", "alternates")

// readAlternates reads the object stores an objects directory's `info/alternates` names, as a history cloned with
// `--reference` or `--shared` holds its objects, each followed by its own alternates before the next, as git reads
// them. A file names objects directories as alternatesEntries reads them, and a relative path is read from the
// objects directory whose file names it. An alternate named twice is read once, as git does. One that is missing,
// isn't a directory or can't be opened is refused, as is one that names a store it is reached through, a loop, one
// past alternatesDeepest, and one past alternatesMost; each refusal names the alternate as its file spells it, never
// a path of the machine's. A directory inside an alternate that can't be read refuses the look that meets it, as the
// store's own do.
func readAlternates(objectsDirectory string) ([]objectStore, error) {
	own, failure := resolvedPath(objectsDirectory)
	if errors.Is(failure, fs.ErrNotExist) {
		return []objectStore{}, nil
	}
	if failure != nil {
		return nil, fmt.Errorf("the objects directory can't be read: %w", failure)
	}
	found := []objectStore{}
	seen := map[string]bool{own: true}
	var follow func(directory string, reached []string, depth int, naming string) error
	follow = func(directory string, reached []string, depth int, naming string) error {
		written, failure := readAlternatesFile(filepath.Join(directory, alternatesFile))
		if failure != nil {
			return fmt.Errorf("%s can't be read: %w", naming, failure)
		}
		for _, alternate := range written {
			if depth > alternatesDeepest {
				return fmt.Errorf("%s names the alternate %q, past the %d alternates deep git reads",
					naming, alternate, alternatesDeepest+1)
			}
			path := alternate
			if !filepath.IsAbs(path) {
				path = filepath.Join(directory, path)
			}
			real, failure := realDirectory(path)
			switch {
			case failure != nil:
				return fmt.Errorf("%s names the alternate %q, which can't be read: %w", naming, alternate, failure)
			case slices.Contains(reached, real):
				return fmt.Errorf("%s names the alternate %q, a store it is reached through, so its alternates loop",
					naming, alternate)
			case seen[real]:
				continue
			case len(found) == alternatesMost:
				return fmt.Errorf("%s names the alternate %q, past the %d alternates a history may hold",
					naming, alternate, alternatesMost)
			}
			seen[real] = true
			found = append(found, objectStore{directory: real})
			naming := fmt.Sprintf("the alternate %q's %s", alternate, filepath.ToSlash(alternatesFile))
			if failure := follow(real, append(slices.Clone(reached), real), depth+1, naming); failure != nil {
				return failure
			}
		}
		return nil
	}
	if failure := follow(own, []string{own}, 0, "objects/"+filepath.ToSlash(alternatesFile)); failure != nil {
		return nil, failure
	}
	return found, nil
}

// readAlternatesFile reads the objects directories an alternates file names, as it spells them, none when there is
// no file.
func readAlternatesFile(path string) ([]string, error) {
	file, failure := os.Open(path)
	if errors.Is(failure, fs.ErrNotExist) {
		return []string{}, nil
	}
	if failure != nil {
		return nil, unwrapPath(failure)
	}
	content, failure := io.ReadAll(io.LimitReader(file, alternatesFileBytesMost+1))
	closeFailure := file.Close()
	if failure != nil {
		return nil, unwrapPath(failure)
	}
	if closeFailure != nil {
		return nil, unwrapPath(closeFailure)
	}
	if len(content) > alternatesFileBytesMost {
		return nil, fmt.Errorf("it holds more than the %d bytes it may take", alternatesFileBytesMost)
	}
	return alternatesEntries(string(content)), nil
}

// alternatesEntries are the objects directories the content of an alternates file names, read as git reads it
// (odb/source-files.c, parse_alternates): entry after entry, each up to the next newline. An entry starting `#` is a
// comment. One starting with a double quote that git's C quoting unquotes, as unquotedEntry says, is the unquoted
// path, and it ends at its closing quote, so it may hold a newline, and the one byte after that quote is passed over,
// whatever it is: `"a"b` names a, and `"a"bc` names a and then c. Any other entry, a quote git can't unquote among
// them, is read as it stands. An empty entry, a blank line or `""`, names nothing. git reads the file and each path as
// a C string, so nothing after a NUL byte in the file is read, and an unquoted path is read up to a NUL it spells.
func alternatesEntries(content string) []string {
	content, _, _ = strings.Cut(content, "\x00")
	entries := []string{}
	for content != "" {
		entry := ""
		end := strings.IndexByte(content, '\n')
		if end < 0 {
			end = len(content)
		}
		unquoted, after, quoted := unquotedEntry(content)
		switch {
		case content[0] == '#':
			// A comment runs to its newline and names nothing.
		case quoted:
			entry, end = unquoted, after
		default:
			entry = content[:end]
		}
		if end < len(content) {
			end++
		}
		content = content[end:]
		if entry, _, _ = strings.Cut(entry, "\x00"); entry != "" {
			entries = append(entries, entry)
		}
	}
	return entries
}

// cQuotedLetters are the byte each letter after a backslash stands for in git's C quoting.
var cQuotedLetters = map[byte]byte{'a': '\a', 'b': '\b', 'f': '\f', 'n': '\n', 'r': '\r', 't': '\t', 'v': '\v'}

// unquotedEntry is the path quoted at the start of content as git's C quoting writes it (quote.c, unquote_c_style),
// the index just past its closing quote, and whether content starts so: a double quote, then any byte but a double
// quote or a backslash, or a backslash before one of a, b, f, n, r, t and v, a backslash, a double quote, or three
// octal digits, the first 0 to 3, spelling a byte, up to the first double quote that closes it, whatever follows. Any
// other escape, \x, \u and \U among them, and a quote left unclosed are no quoting git reads.
func unquotedEntry(content string) (string, int, bool) {
	if content == "" || content[0] != '"' {
		return "", 0, false
	}
	unquoted := []byte{}
	for index := 1; index < len(content); index++ {
		character := content[index]
		switch character {
		case '"':
			return string(unquoted), index + 1, true
		case '\\':
		default:
			unquoted = append(unquoted, character)
			continue
		}
		index++
		if index == len(content) {
			return "", 0, false
		}
		escape := content[index]
		switch {
		case escape == '\\' || escape == '"':
			unquoted = append(unquoted, escape)
		case cQuotedLetters[escape] != 0:
			unquoted = append(unquoted, cQuotedLetters[escape])
		case escape >= '0' && escape <= '3' && index+2 < len(content) && isOctal([]byte(content[index+1:index+3])):
			unquoted = append(unquoted, (escape-'0')<<6|(content[index+1]-'0')<<3|(content[index+2]-'0'))
			index += 2
		default:
			return "", 0, false
		}
	}
	return "", 0, false
}

// resolvedPath is path made absolute with every link resolved, as git compares alternates.
func resolvedPath(path string) (string, error) {
	absolute, failure := filepath.Abs(path)
	if failure != nil {
		return "", failure
	}
	real, failure := filepath.EvalSymlinks(absolute)
	if failure != nil {
		return "", unwrapPath(failure)
	}
	return real, nil
}

// realDirectory is the directory at path, resolved as resolvedPath says, and an error when it is missing, isn't a
// directory, or can't be opened. It is asked whether it is a directory before it is opened, so a file that can't be
// read says it isn't a directory, and a named pipe is never opened and waited on.
func realDirectory(path string) (string, error) {
	real, failure := resolvedPath(path)
	if failure != nil {
		return "", failure
	}
	information, failure := os.Stat(real)
	switch {
	case failure != nil:
		return "", unwrapPath(failure)
	case !information.IsDir():
		return "", errors.New("it isn't a directory")
	}
	directory, failure := os.Open(real)
	if failure != nil {
		return "", unwrapPath(failure)
	}
	if failure := directory.Close(); failure != nil {
		return "", unwrapPath(failure)
	}
	return real, nil
}
