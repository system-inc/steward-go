package steward

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/system-inc/steward-go/source/report"
)

// TestAWriteGeneratorAlongsideRunsNoToolInTheSharedWorkTree judges a Write generator, built from the base, in a step
// running alongside another: the generator points the step's tools at the run's work tree, which the siblings share,
// so the tool its Write runs is refused there, though it isn't marked UnderTest, unless the step says
// WritesOnlyItsScratch.
func TestAWriteGeneratorAlongsideRunsNoToolInTheSharedWorkTree(t *testing.T) {
	t.Parallel()
	const refusal = "runs alongside other steps, which share the run's work tree"
	for _, scratchOnly := range []bool{false, true} {
		t.Run(map[bool]string{false: "Refused", true: "WritesOnlyItsScratch"}[scratchOnly], func(t *testing.T) {
			t.Parallel()
			root, _, candidate := workTreeCheckout(t)
			box := newWorkTreeBox(t, "git", "sh")
			generates := Step{Name: "Generated", Phase: report.PhaseCheck, Alongside: true, WritesOnlyItsScratch: scratchOnly,
				Run: func(stepContext *Context) error {
					return CheckGenerators(stepContext, []Generator{{Name: "which", Owns: []string{"which.txt"},
						Write: func(stepContext *Context, output string) error {
							if _, failure := stepContext.RunTool(Tool{Name: "sh", Arguments: []string{"-c", "true"}}); failure != nil {
								return failure
							}
							return os.WriteFile(filepath.Join(output, "which.txt"), []byte("candidate\n"), 0o644)
						}}})
				}}
			lints := Step{Name: "Lint", Phase: report.PhaseCheck, Alongside: true, Run: func(*Context) error { return nil }}
			variables := map[string]string{
				VariableCandidate: candidate, VariableBuiltFrom: string(BuiltFromBase), VariableBase: baseCommit,
				"PATH": box.bin, "HOME": t.TempDir(), "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.DevNull,
				"GIT_DIR": filepath.Join(root, ".git"),
			}
			ran := runVerifyStepIn(t, "verify", root, variables, box.runner(), t.TempDir(),
				Project{Name: "example", BuiltFromBase: true, Verify: &Command{Steps: []Step{generates, lints}}})
			if says := strings.Contains(ran.stderr, refusal); says == scratchOnly {
				t.Errorf("standard error says %q is %t, want %t:\n%s", refusal, says, !scratchOnly, ran.stderr)
			}
			if !scratchOnly && ran.exit != 2 {
				t.Errorf("exit %d, want 2, refused:\n%s", ran.exit, ran.stderr)
			}
		})
	}
}
