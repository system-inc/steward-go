package steward

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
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
// them. A file holds one objects directory a line, blank lines and lines starting `#` passed over, a line starting
// with a double quote unquoted as git's C quoting writes it, and a relative path read from the objects directory whose
// file names it. An alternate named twice is read once, as git does. One that is missing, isn't a directory or can't
// be opened is refused, as is one that names a store it is reached through, a loop, one past alternatesDeepest, and
// one past alternatesMost; each refusal names the alternate as its file spells it, never a path of the
// machine's. A directory inside an alternate that can't be read refuses the look that meets it, as the store's own do.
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
	written := []string{}
	for line := range strings.SplitSeq(string(content), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, `"`) {
			// A line git can't unquote it reads as it stands, and so does this.
			if unquoted, failure := strconv.Unquote(line); failure == nil {
				line = unquoted
			}
		}
		written = append(written, line)
	}
	return written, nil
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
// directory, or can't be opened.
func realDirectory(path string) (string, error) {
	real, failure := resolvedPath(path)
	if failure != nil {
		return "", failure
	}
	directory, failure := os.Open(real)
	if failure != nil {
		return "", unwrapPath(failure)
	}
	information, failure := directory.Stat()
	closeFailure := directory.Close()
	switch {
	case failure != nil:
		return "", unwrapPath(failure)
	case closeFailure != nil:
		return "", unwrapPath(closeFailure)
	case !information.IsDir():
		return "", errors.New("it isn't a directory")
	}
	return real, nil
}
