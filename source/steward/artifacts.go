package steward

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"

	"github.com/system-inc/steward-go/source/report"
)

// writeArtifactFile writes content whole into a file of its own in directory, with mode's permission bits and nothing
// beyond them, then links it to path only if nothing is there, and answers the Artifact of the bytes written. The
// file written first is named starting with a dot, which no Artifact's name does, so a file a keep cut short leaves
// behind is never read as an Artifact's, and it is removed however the keep ends, so the directory is left holding
// the artifact's file or nothing of it.
func writeArtifactFile(
	name string, content io.Reader, mode fs.FileMode, directory string, path string,
) (report.Artifact, error) {
	cannot := func(failure error) error {
		return fmt.Errorf("steward: the artifact %s can't be written in %s: %w",
			name, VariableArtifactsDirectory, unwrapPath(failure))
	}
	written, failure := os.CreateTemp(directory, "."+name+".keeping-*")
	if failure != nil {
		return report.Artifact{}, cannot(failure)
	}
	defer os.Remove(written.Name()) // Ignored: once linked into place, or not, the file written first is spare.
	artifact, failure := describeArtifact(name, content, written)
	if failure != nil {
		_ = written.Close() // Ignored: the bytes already failed, and the file is removed.
		return report.Artifact{}, failure
	}
	if failure := written.Chmod(mode.Perm()); failure != nil {
		_ = written.Close() // Ignored: the mode already failed, and the file is removed.
		return report.Artifact{}, cannot(failure)
	}
	if failure := written.Sync(); failure != nil {
		_ = written.Close() // Ignored: the bytes may not be on the disk, and the file is removed.
		return report.Artifact{}, cannot(failure)
	}
	if failure := written.Close(); failure != nil {
		return report.Artifact{}, cannot(failure)
	}
	// A link fails when path names anything, so a file the directory held before this run is never replaced.
	if failure := os.Link(written.Name(), path); failure != nil {
		if errors.Is(failure, fs.ErrExist) {
			return report.Artifact{}, fmt.Errorf(
				"steward: the artifact %s can't be kept in %s, which holds a file of that name already",
				name, VariableArtifactsDirectory)
		}
		return report.Artifact{}, cannot(failure)
	}
	return artifact, nil
}

// describeArtifact reads content whole into copy and answers the Artifact of the bytes read: name, their count and
// their sha256.
func describeArtifact(name string, content io.Reader, copy io.Writer) (report.Artifact, error) {
	hash := sha256.New()
	count, failure := io.Copy(io.MultiWriter(hash, copy), content)
	if failure != nil {
		return report.Artifact{}, fmt.Errorf("steward: the artifact %s's bytes can't be kept: %w",
			name, unwrapPath(failure))
	}
	return report.Artifact{Name: name, Bytes: uint64(count), Sha256: hex.EncodeToString(hash.Sum(nil))}, nil
}

// isArtifactName says whether name is one file name, as an Artifact's name is, that a kept file may take: not empty,
// no slash of either kind and no NUL, and not starting with a dot, . and .. among them, since a name starting with a
// dot is the file writeArtifactFile writes first.
func isArtifactName(name string) bool {
	return name != "" && !strings.HasPrefix(name, ".") && !strings.ContainsAny(name, "/\\\x00")
}
