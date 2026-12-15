package release

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// TestReleaseKeepsWhatItMakesInTheArtifactsDirectory writes each file a release makes into
// `STEWARD_ARTIFACTS_DIRECTORY` by its Artifact's name, on a dry run and on one that publishes: every file there has an
// Artifact of its name, byte count and sha256, read back from the file, and every Artifact has its file, a published
// one the file kept when it was made, so the report and the directory can't disagree.
func TestReleaseKeepsWhatItMakesInTheArtifactsDirectory(test *testing.T) {
	test.Parallel()
	for name, arguments := range map[string][]string{
		"a dry run":            {"--version", "0.2.41", "--dry-run"},
		"a run that publishes": {"--version", "0.2.41"},
	} {
		test.Run(name, func(test *testing.T) {
			test.Parallel()
			world := newReleaseWorld(test, changedHead())
			artifacts := test.TempDir()
			declaration := toolDeclaration()
			project := steward.Project{Name: "tool", Release: declaration.Command(), Inputs: declaration.Inputs()}
			result := runCommand(test, project, world.root, world.tools(test),
				map[string]string{steward.VariableArtifactsDirectory: artifacts}, append([]string{"release"}, arguments...)...)
			if result.exit != 0 {
				test.Fatalf("the release exits %d, want 0: %v %v\n%s",
					result.exit, result.steps(), result.failures(), result.errors)
			}
			entries, failure := os.ReadDir(artifacts)
			if failure != nil {
				test.Fatal(failure)
			}
			files := map[string]string{}
			for _, entry := range entries {
				content, failure := os.ReadFile(filepath.Join(artifacts, entry.Name()))
				if failure != nil {
					test.Fatal(failure)
				}
				sum := sha256.Sum256(content)
				files[entry.Name()] = describedFile(uint64(len(content)), hex.EncodeToString(sum[:]))
			}
			rows := map[string]string{}
			for _, read := range result.report.Objects {
				artifact, isArtifact := read.Object.(report.Artifact)
				if !isArtifact {
					continue
				}
				described := describedFile(artifact.Bytes, artifact.Sha256)
				if kept, found := files[artifact.Name]; !found || kept != described {
					test.Errorf("the Artifact %s of %s says %s, and the directory holds %q for it",
						artifact.Name, artifact.Step, described, kept)
				}
				rows[artifact.Name] = described
			}
			for _, kept := range slices.Sorted(maps.Keys(files)) {
				if _, found := rows[kept]; !found {
					test.Errorf("the directory holds %s, and the report has no Artifact of it", kept)
				}
			}
			for _, want := range []string{"tool-darwin-arm64", "tool-linux-amd64", SumsFileName} {
				if _, found := files[want]; !found {
					test.Errorf("the directory holds no %s, and holds %v", want, entries)
				}
			}
			// A binary is kept executable, with the mode the build left it, and the sums are kept as the file they are.
			for _, name := range []string{"tool-darwin-arm64", "tool-linux-amd64", SumsFileName} {
				built, failure := os.Stat(filepath.Join(world.root, "dist", "binaries", name))
				if failure != nil {
					test.Fatal(failure)
				}
				kept, failure := os.Stat(filepath.Join(artifacts, name))
				if failure != nil {
					test.Fatal(failure)
				}
				if kept.Mode() != built.Mode().Perm() {
					test.Errorf("%s is kept %v, and the build left it %v", name, kept.Mode(), built.Mode())
				}
				if executable := kept.Mode()&0o111 != 0; executable != (name != SumsFileName) {
					test.Errorf("%s is kept %v, executable %v", name, kept.Mode(), executable)
				}
			}
		})
	}
}

// describedFile is a file's byte count and sha256, as an Artifact says them.
func describedFile(bytes uint64, digest string) string {
	return fmt.Sprintf("%d bytes, sha256 %s", bytes, digest)
}
