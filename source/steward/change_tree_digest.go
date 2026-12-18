package steward

import (
	"crypto/sha256"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/system-inc/steward-go/source/report"
)

// changedPathsNamedMost bounds how many paths the Failure of a copied tree that changed names, the rest counted: a step
// that rewrote the whole tree would otherwise name every path, while the first few are what a person reads to find
// the step that wrote them, and ten paths and the steps that ran stay well inside the 4,000 characters a Failure's
// message holds.
const changedPathsNamedMost = 10

// fileEntry is what one path held when it was read, as the change's copied tree held it as the copy was laid or a file
// of the project's tree as a step's key read it, or holds as it is checked: its mode, and the size and times by which
// a path whose bytes are unchanged is known without reading them.
type fileEntry struct {
	mode     fs.FileMode
	size     int64
	modified time.Time
	// statusChanged is when the path's bytes or mode last changed, which no process can set back as it can the
	// modification time, zero where the system keeps none (statusChangedAt).
	statusChanged time.Time
}

// fileEntryOf is the entry information says of its path.
func fileEntryOf(information fs.FileInfo) fileEntry {
	return fileEntry{
		mode:          information.Mode(),
		size:          information.Size(),
		modified:      information.ModTime(),
		statusChanged: statusChangedAt(information),
	}
}

// sameSizeAndTimes says whether entry's size and times are earlier's, so the path still holds the bytes it held then
// without them being read: a write that sets the modification time back still moves the status change time.
func (entry fileEntry) sameSizeAndTimes(earlier fileEntry) bool {
	return entry.size == earlier.size && entry.modified.Equal(earlier.modified) && entry.statusChanged.Equal(earlier.statusChanged)
}

// copyDigest is what the change's copied tree held as it was laid: the entry of every path, the tree's root as `.`, and
// the sha256 of each file's and link's bytes, taken as the copy wrote them.
type copyDigest struct {
	entries map[string]fileEntry
	sums    map[string][sha256.Size]byte
}

// readCopiedEntries reads the entry of every path under directory, the directory itself as `.`, never following a
// link, and answers too the paths that couldn't be read, in the order the walk met them.
func readCopiedEntries(directory string) (map[string]fileEntry, []string) {
	entries, unreadable := map[string]fileEntry{}, []string{}
	// Ignored: the walk answers nothing of its own, since every failure it meets is kept in unreadable and walked past.
	_ = filepath.WalkDir(directory, func(place string, entry fs.DirEntry, failure error) error {
		path := "."
		if place != directory {
			path = filepath.ToSlash(strings.TrimPrefix(place, directory+string(filepath.Separator)))
		}
		if failure != nil {
			unreadable = append(unreadable, path)
			return nil
		}
		information, failure := entry.Info()
		if failure != nil {
			unreadable = append(unreadable, path)
			return nil
		}
		entries[path] = fileEntryOf(information)
		return nil
	})
	return entries, unreadable
}

// changedPaths answers each path of the change's copied tree that no longer holds what was laid, with how, in bytewise
// order of the paths: changed when its mode or its bytes differ, or it can't be read; added when the copy didn't lay
// it; removed when it is gone. A path whose size and times are as laid holds its bytes, so only one whose size or a
// time differs is read and hashed, and a directory, whose own size and times follow what is added and removed in it,
// is held to its mode alone. With no copy laid this run there is nothing to check, and it answers none.
func (copied *changeTreeCopy) changedPaths() []string {
	copied.mutex.Lock()
	defer copied.mutex.Unlock()
	if copied.laid == nil {
		return nil
	}
	current, unreadable := readCopiedEntries(copied.directory)
	// A tree that can't be opened holds no bytes to compare, so every path whose size or a time differs counts as
	// changed.
	root, failure := os.OpenRoot(copied.directory)
	if failure == nil {
		defer root.Close()
	}
	changes := map[string]string{}
	for path, laid := range copied.laid.entries {
		now, present := current[path]
		switch {
		case !present:
			changes[path] = "removed"
		case now.mode != laid.mode:
			changes[path] = "changed"
		case laid.mode.IsDir():
		case now.sameSizeAndTimes(laid):
		default:
			sum, summed := copied.laid.sums[path]
			if !summed || failure != nil || !holdsBytes(root, path, now, sum) {
				changes[path] = "changed"
			}
		}
	}
	for path := range current {
		if _, laid := copied.laid.entries[path]; !laid {
			changes[path] = "added"
		}
	}
	for _, path := range unreadable {
		if _, said := changes[path]; !said {
			changes[path] = "changed"
		}
	}
	paths := make([]string, 0, len(changes))
	for path := range changes {
		paths = append(paths, path)
	}
	slices.Sort(paths)
	said := make([]string, 0, len(paths))
	for _, path := range paths {
		said = append(said, path+" "+changes[path])
	}
	return said
}

// holdsBytes says whether the file or link at path in the tree root opens, whose entry is now, still holds the bytes
// whose sha256 is sum.
func holdsBytes(root *os.Root, path string, now fileEntry, sum [sha256.Size]byte) bool {
	name := filepath.FromSlash(path)
	switch {
	case now.mode.Type() == fs.ModeSymlink:
		target, failure := root.Readlink(name)
		return failure == nil && sha256.Sum256([]byte(target)) == sum
	case now.mode.IsRegular():
		file, failure := root.Open(name)
		if failure != nil {
			return false
		}
		defer file.Close()
		hash := sha256.New()
		if _, failure := io.Copy(hash, file); failure != nil {
			return false
		}
		return [sha256.Size]byte(hash.Sum(nil)) == sum
	}
	return false
}

// namedAtMost is changes joined by commas, the first most of them named and the rest counted.
func namedAtMost(changes []string, most int) string {
	said := changes[:min(len(changes), most)]
	if len(changes) > most {
		said = append(slices.Clone(said), fmt.Sprintf("and %d more", len(changes)-most))
	}
	return strings.Join(said, ", ")
}

// checkChangeTree fails a run whose copy of the change's tree no longer holds what was laid, once the last step that
// judges has ended, with a Failure naming each path that changed, up to changedPathsNamedMost, and the steps that ran,
// since any of them may have written it and a later step judged what it wrote. It answers what that leaves the run's
// outcome as, given the outcome before it. The read-only modes the copy is laid with keep an honest tool from writing
// it; this catches one that gave a mode back. A run that was refused, held or timed out is left as it is: it judged
// nothing to fail, and a step the deadline cut off may still be running.
func (run *commandRun) checkChangeTree(outcome report.Outcome) report.Outcome {
	if outcome != report.OutcomePassed && outcome != report.OutcomeFailed {
		return outcome
	}
	changes := run.changeTree.changedPaths()
	if len(changes) == 0 {
		return outcome
	}
	names := make([]string, 0, len(run.stepsRan))
	for _, step := range run.stepsRan {
		names = append(names, step.Name)
	}
	message := fmt.Sprintf(
		"the change's copied tree changed while the run ran, so a step may have judged bytes that aren't the change's: %s; the steps that ran: %s",
		namedAtMost(changes, changedPathsNamedMost), strings.Join(names, ", "),
	)
	fmt.Fprintf(run.environment.StandardError, "steward %s: %s\n", run.invocation.word, run.relative(message))
	// A Failure names a step of the report, and the copy is laid only by a step that ran, so the last that ran is
	// there to hold it.
	if len(run.stepsRan) > 0 {
		run.write(report.Failure{Step: run.stepsRan[len(run.stepsRan)-1].Name, Message: message})
	}
	return report.OutcomeFailed
}
