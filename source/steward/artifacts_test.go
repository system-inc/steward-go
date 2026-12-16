package steward_test

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// What the Package step of these tests keeps: one artifact handed as bytes, and one handed as a file the build left
// in the project.
const (
	archiveName    = "example-darwin-arm64.tar.gz"
	archiveBytes   = "the archive\n"
	checksumsName  = "checksums.txt"
	checksumsPath  = "built/checksums.txt"
	checksumsBytes = "the checksums\n"
	// fillerBound is the most objects fillReport writes before it gives up on the report refusing one: far past what
	// a report at its bound holds.
	fillerBound = 200_000
)

// releaseArguments are a dry run of the version every release names, so nothing publishes.
var releaseArguments = []string{"release", "--version", "1.2.0", "--dry-run"}

// keptArtifact is what an Artifact says of the bytes it names.
type keptArtifact struct {
	name   string
	bytes  uint64
	sha256 string
}

// describedBytes is what an Artifact of content says of it.
func describedBytes(name string, content string) keptArtifact {
	sum := sha256.Sum256([]byte(content))
	return keptArtifact{name: name, bytes: uint64(len(content)), sha256: hex.EncodeToString(sum[:])}
}

// releaseKeeping is a release whose Package step does what keeping says, after a Compile step that passes.
func releaseKeeping(keeping func(stepContext *steward.Context) error) steward.Project {
	return steward.Project{Name: "example", Release: &steward.Command{Steps: []steward.Step{
		{Name: "Compile", Phase: report.PhaseBuild, Run: func(*steward.Context) error { return nil }},
		{Name: "Package", Phase: report.PhasePackage, Run: keeping},
	}}}
}

// keepBoth keeps the archive by its bytes and the checksums by their file.
func keepBoth(stepContext *steward.Context) error {
	if failure := stepContext.KeepArtifactBytes(archiveName, []byte(archiveBytes), 0o644); failure != nil {
		return failure
	}
	return stepContext.KeepArtifact(checksumsName, checksumsPath)
}

// layProject is a project root holding the file the build left.
func layProject(test *testing.T) string {
	test.Helper()
	root := test.TempDir()
	if failure := os.MkdirAll(filepath.Join(root, "built"), 0o755); failure != nil {
		test.Fatal(failure)
	}
	checksums := filepath.Join(root, filepath.FromSlash(checksumsPath))
	if failure := os.WriteFile(checksums, []byte(checksumsBytes), 0o644); failure != nil {
		test.Fatal(failure)
	}
	return root
}

// entriesUnder is every entry below directory, by its path relative to it with forward slashes, in lexical order.
func entriesUnder(test *testing.T, directory string) []string {
	test.Helper()
	entries := []string{}
	failure := filepath.WalkDir(directory, func(path string, _ os.DirEntry, failure error) error {
		if failure != nil {
			return failure
		}
		if path == directory {
			return nil
		}
		relative, relativeFailure := filepath.Rel(directory, path)
		if relativeFailure != nil {
			return relativeFailure
		}
		entries = append(entries, filepath.ToSlash(relative))
		return nil
	})
	if failure != nil {
		test.Fatal(failure)
	}
	return entries
}

// artifactsOf is each Artifact a run's report holds, as its name, byte count and sha256, in the report's order.
func artifactsOf(test *testing.T, result ran) []keptArtifact {
	test.Helper()
	artifacts := []keptArtifact{}
	for _, read := range readLog(test, result).Objects {
		if artifact, isArtifact := read.Object.(report.Artifact); isArtifact {
			kept := keptArtifact{name: artifact.Name, bytes: artifact.Bytes, sha256: artifact.Sha256}
			artifacts = append(artifacts, kept)
		}
	}
	return artifacts
}

// filesKept is every file in directory as an Artifact would say it, read back from the file and hashed here, by
// name in lexical order.
func filesKept(test *testing.T, directory string) []keptArtifact {
	test.Helper()
	files := []keptArtifact{}
	for _, name := range entriesUnder(test, directory) {
		content, failure := os.ReadFile(filepath.Join(directory, name))
		if failure != nil {
			test.Fatal(failure)
		}
		files = append(files, describedBytes(name, string(content)))
	}
	return files
}

// sortedByName is artifacts in their names' lexical order.
func sortedByName(artifacts []keptArtifact) []keptArtifact {
	sorted := slices.Clone(artifacts)
	slices.SortFunc(sorted, func(first keptArtifact, second keptArtifact) int {
		return strings.Compare(first.name, second.name)
	})
	return sorted
}

// expectArtifacts holds what was kept to want.
func expectArtifacts(test *testing.T, what string, got []keptArtifact, want []keptArtifact) {
	test.Helper()
	if !reflect.DeepEqual(got, want) {
		test.Errorf("%s are %+v, want %+v", what, got, want)
	}
}

// TestArtifactsHoldAFileForEveryArtifactAndAnArtifactForEveryFile keeps, with `STEWARD_ARTIFACTS_DIRECTORY` handed,
// every file there with an Artifact of its name, byte count and sha256, read back from the file, and every Artifact
// with its file, holding the bytes the step kept, and writes nothing into the project.
func TestArtifactsHoldAFileForEveryArtifactAndAnArtifactForEveryFile(test *testing.T) {
	test.Parallel()
	root := layProject(test)
	artifacts := test.TempDir()
	result := runCommand(test, releaseKeeping(keepBoth), setup{arguments: releaseArguments, directory: root,
		variables: map[string]string{steward.VariableArtifactsDirectory: artifacts}})
	expectExit(test, result, 0)
	rows := artifactsOf(test, result)
	expectArtifacts(test, "the report's Artifacts", rows,
		[]keptArtifact{describedBytes(archiveName, archiveBytes), describedBytes(checksumsName, checksumsBytes)})
	expectArtifacts(test, "the files kept", filesKept(test, artifacts), sortedByName(rows))
	if entries := entriesUnder(test, root); !slices.Equal(entries, []string{"built", checksumsPath}) {
		test.Errorf("the project holds %v, so something was written into it", entries)
	}
}

// TestArtifactsWriteNothingWhenNoneIsHanded says the Artifacts in the report alone when no
// `STEWARD_ARTIFACTS_DIRECTORY` is handed, each sha256 still read from its bytes, and writes nothing: the project holds
// only what the build left.
func TestArtifactsWriteNothingWhenNoneIsHanded(test *testing.T) {
	test.Parallel()
	root := layProject(test)
	result := runCommand(test, releaseKeeping(keepBoth), setup{arguments: releaseArguments, directory: root})
	expectExit(test, result, 0)
	expectArtifacts(test, "the report's Artifacts", artifactsOf(test, result),
		[]keptArtifact{describedBytes(archiveName, archiveBytes), describedBytes(checksumsName, checksumsBytes)})
	if entries := entriesUnder(test, root); !slices.Equal(entries, []string{"built", checksumsPath}) {
		test.Errorf("the project holds %v, so something was written into it", entries)
	}
}

// TestArtifactsRefuseANameKeptTwice fails the step on a second artifact of a name kept already, naming it, and the
// directory holds the first alone, with its Artifact.
func TestArtifactsRefuseANameKeptTwice(test *testing.T) {
	test.Parallel()
	artifacts := test.TempDir()
	result := runCommand(test, releaseKeeping(func(stepContext *steward.Context) error {
		if failure := stepContext.KeepArtifactBytes(archiveName, []byte(archiveBytes), 0o644); failure != nil {
			return failure
		}
		return stepContext.KeepArtifactBytes(archiveName, []byte("another archive\n"), 0o644)
	}), setup{arguments: releaseArguments, directory: layProject(test),
		variables: map[string]string{steward.VariableArtifactsDirectory: artifacts}})
	expectExit(test, result, 1)
	if !strings.Contains(result.stderr, "the artifact "+archiveName+" was kept already") {
		test.Errorf("standard error doesn'test name the artifact kept twice:\n%s", result.stderr)
	}
	first := []keptArtifact{describedBytes(archiveName, archiveBytes)}
	expectArtifacts(test, "the files kept", filesKept(test, artifacts), first)
	expectArtifacts(test, "the report's Artifacts", artifactsOf(test, result), first)
}

// TestArtifactsLeaveNoFileBehindAnArtifactTheReportRefuses takes the file of an Artifact the report refuses away
// again, here for a report already at its bound, so the directory holds no file without its Artifact. The report itself
// is cut short, so the test reads the refusal the step was handed rather than the report.
func TestArtifactsLeaveNoFileBehindAnArtifactTheReportRefuses(test *testing.T) {
	test.Parallel()
	artifacts := test.TempDir()
	refused := make(chan error, 1)
	result := runCommand(test, releaseKeeping(func(stepContext *steward.Context) error {
		if failure := fillReport(stepContext); failure != nil {
			return failure
		}
		refused <- stepContext.KeepArtifactBytes(archiveName, []byte(archiveBytes), 0o644)
		return nil
	}), setup{arguments: releaseArguments, directory: layProject(test),
		variables: map[string]string{steward.VariableArtifactsDirectory: artifacts}})
	if result.exit == 0 {
		test.Errorf("a run whose report refused an object exited 0\n%s", result.stderr)
	}
	var refusal *report.Refusal
	answer := answered(test, refused, result)
	if !errors.As(answer, &refusal) || refusal.Reason != report.ReasonReportTooLarge {
		test.Errorf("KeepArtifactBytes was answered %v, want the report's refusal %s",
			answer, report.ReasonReportTooLarge)
	}
	if entries := entriesUnder(test, artifacts); len(entries) != 0 {
		test.Errorf("the directory holds %v after the report refused their Artifacts", entries)
	}
}

// TestArtifactsAreKeptByReleaseAlone refuses to keep an artifact on any command but release, and writes nothing.
func TestArtifactsAreKeptByReleaseAlone(test *testing.T) {
	test.Parallel()
	artifacts := test.TempDir()
	keeps := func(stepContext *steward.Context) error {
		return stepContext.KeepArtifactBytes(archiveName, []byte(archiveBytes), 0o644)
	}
	result := runCommand(test, verifyProject(step(&journal{}, "Tests", report.PhaseTest, keeps)),
		setup{arguments: []string{"verify"}, variables: map[string]string{steward.VariableArtifactsDirectory: artifacts}})
	expectExit(test, result, 1)
	if !strings.Contains(result.stderr, "only release keeps an artifact") {
		test.Errorf("standard error doesn'test say only release keeps one:\n%s", result.stderr)
	}
	if entries := entriesUnder(test, artifacts); len(entries) != 0 {
		test.Errorf("verify wrote %v", entries)
	}
}

// TestArtifactsRefuseANameThatIsNoFileName refuses a name with a slash, or one that starts with a dot, . and .. among
// them, naming it, and writes nothing. A name starting with a dot is the file a keep writes first, so a file in
// `STEWARD_ARTIFACTS_DIRECTORY` whose name starts with one is never an Artifact's.
func TestArtifactsRefuseANameThatIsNoFileName(test *testing.T) {
	test.Parallel()
	keeping := "." + archiveName + ".keeping-1"
	for _, name := range []string{"../escaped", "nested/name", ".", "..", "", ".hidden", keeping} {
		artifacts := test.TempDir()
		result := runCommand(test, releaseKeeping(func(stepContext *steward.Context) error {
			return stepContext.KeepArtifactBytes(name, []byte(archiveBytes), 0o644)
		}), setup{arguments: releaseArguments, directory: layProject(test),
			variables: map[string]string{steward.VariableArtifactsDirectory: artifacts}})
		expectExit(test, result, 1)
		if !strings.Contains(result.stderr, "an artifact's name is one file name") {
			test.Errorf("keeping %q was answered:\n%s", name, result.stderr)
		}
		if entries := entriesUnder(test, artifacts); len(entries) != 0 {
			test.Errorf("keeping %q wrote %v", name, entries)
		}
		escaped := filepath.Join(filepath.Dir(artifacts), "escaped")
		if _, failure := os.Lstat(escaped); !errors.Is(failure, os.ErrNotExist) {
			test.Errorf("keeping %q wrote beside the directory: %v", name, failure)
		}
	}
}

// TestArtifactsKeepTheirFilesMode keeps a file with its own mode's permission bits, so an executable stays one, and
// bytes with the mode handed, never anything past the permission bits: a setuid bit is left behind.
func TestArtifactsKeepTheirFilesMode(test *testing.T) {
	test.Parallel()
	rows := []struct {
		name string
		// mode is the file's mode, or with bytes true the mode handed with its bytes, and kept the kept file's.
		mode  os.FileMode
		bytes bool
		kept  os.FileMode
	}{
		{name: "an executable file", mode: 0o755, kept: 0o755},
		{name: "a plain file", mode: 0o644, kept: 0o644},
		{name: "a file only its owner reads", mode: 0o600, kept: 0o600},
		{name: "a setuid file", mode: 0o755 | os.ModeSetuid, kept: 0o755},
		{name: "executable bytes", mode: 0o755, bytes: true, kept: 0o755},
		{name: "plain bytes", mode: 0o644, bytes: true, kept: 0o644},
		{name: "setuid bytes", mode: 0o755 | os.ModeSetuid, bytes: true, kept: 0o755},
	}
	for _, row := range rows {
		test.Run(row.name, func(test *testing.T) {
			test.Parallel()
			root := layProject(test)
			file := filepath.Join(root, filepath.FromSlash(checksumsPath))
			if !row.bytes {
				// Chmod sets the mode whole, past the umask WriteFile's mode is held to.
				if failure := os.Chmod(file, row.mode); failure != nil {
					test.Fatal(failure)
				}
				if information, failure := os.Stat(file); failure != nil || information.Mode() != row.mode {
					test.Skipf("the file's mode can't be set to %v here: %v", row.mode, failure)
				}
			}
			artifacts := test.TempDir()
			result := runCommand(test, releaseKeeping(func(stepContext *steward.Context) error {
				if row.bytes {
					return stepContext.KeepArtifactBytes(archiveName, []byte(archiveBytes), row.mode)
				}
				return stepContext.KeepArtifact(archiveName, checksumsPath)
			}), setup{arguments: releaseArguments, directory: root,
				variables: map[string]string{steward.VariableArtifactsDirectory: artifacts}})
			expectExit(test, result, 0)
			information, failure := os.Stat(filepath.Join(artifacts, archiveName))
			if failure != nil {
				test.Fatal(failure)
			}
			if information.Mode() != row.kept {
				test.Errorf("the kept file's mode is %v, want %v", information.Mode(), row.kept)
			}
		})
	}
}

// fillReport writes Findings, then Counts, until the report refuses one, so the next object the step writes is
// refused too: no Count fits, and an Artifact is larger than a Count. Bounded, so a report that never fills fails its
// test rather than hanging it.
func fillReport(stepContext *steward.Context) error {
	longest := strings.Repeat("a", 4000)
	written := 0
	for {
		if written > fillerBound {
			return errors.New("the report took every Finding and never refused one")
		}
		if stepContext.Finding(report.Finding{Rule: "Filler", Message: longest}) != nil {
			break
		}
		written++
	}
	for {
		if written > fillerBound {
			return errors.New("the report took every Count and never refused one")
		}
		if stepContext.Count("filler", uint64(written)) != nil {
			return nil
		}
		written++
	}
}
