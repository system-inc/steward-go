package release

import (
	"slices"
	"strings"
	"testing"
)

// A release can stop after its tag is made and before its page is: the tag then exists at the commit released, and a
// run of the same version on the same commit finishes the release rather than refusing it, while a tag on any other
// commit still refuses it.

// pageOnTag is the gh command that makes the fixture's page on a tag that exists already.
const pageOnTag = "gh release create v0.2.41 ./dist/binaries/SHA256SUMS --repo example/tool --verify-tag --title 0.2.41 --latest --notes-file ./notes.md"

func TestReleaseTaggedWithNoPageFinishesWhenRunAgain(t *testing.T) {
	// The tag gh made on GitHub before the page failed reaches the next run's checkout when it fetches the tags, and
	// doesn't when the run checks out what it had.
	for _, fetched := range []bool{true, false} {
		name := "the checkout without the tag"
		if fetched {
			name = "the checkout with the tag fetched"
		}
		t.Run(name, func(t *testing.T) {
			world := newReleaseWorld(t, changedHead())
			world.tagsThenFails = true
			stopped := world.release(t, toolDeclaration(), world.tools(t), "--version", "0.2.41")
			if stopped.exit != 1 || !slices.Contains(stopped.steps(), "Page Failed") || len(world.served) != 3 {
				t.Fatalf("a release whose page fails after tagging exits %d with %v and npm serving %v, want 1 with Page Failed and all three on npm", stopped.exit, stopped.steps(), world.served)
			}
			if !slices.ContainsFunc(world.remoteTags, func(tag fakeTag) bool { return tag.name == "v0.2.41" && tag.commit == headCommitID }) {
				t.Fatalf("the page that failed left GitHub's tags %v, want v0.2.41 on HEAD", world.remoteTags)
			}

			world.tagsThenFails = false
			if fetched {
				world.repository.tags = append(world.repository.tags, fakeTag{name: "v0.2.41", commit: headCommitID})
			}
			tools := world.tools(t)
			again := world.release(t, toolDeclaration(), tools, "--version", "0.2.41")
			wantSteps := []string{"Version Passed", "Changed Passed", "Binaries Passed", "Sums Passed", "Packages Passed", "Npm Passed", "Page Passed"}
			if again.exit != 0 || !slices.Equal(again.steps(), wantSteps) {
				t.Fatalf("the release run again exits %d with %v, want 0 with %v: %v %q", again.exit, again.steps(), wantSteps, again.failures(), again.reason())
			}
			if got := publishing(tools); !slices.Equal(got, []string{pageOnTag}) {
				t.Errorf("run again, the release published\n%s\nwant only\n%s", strings.Join(got, "\n"), pageOnTag)
			}
			if !strings.Contains(again.output, "names "+shortCommit(headCommitID)+" already, so this run finishes that release") {
				t.Errorf("run again, the release didn't say it finishes the release the tag names:\n%s", again.output)
			}
		})
	}
}

func TestReleaseOnAnAnnotatedTagOfItsCommitFinishes(t *testing.T) {
	// An annotated tag names its own object, which the release peels to the commit, here and on GitHub.
	world := newReleaseWorld(t, changedHead())
	annotated := fakeTag{name: "v0.2.41", commit: headCommitID, annotated: fakeObject("tag", "v0.2.41 on head")}
	world.repository.tags = append(world.repository.tags, annotated)
	world.remoteTags = append(world.remoteTags, annotated)
	tools := world.tools(t)
	result := world.release(t, toolDeclaration(), tools, "--version", "0.2.41")
	if result.exit != 0 {
		t.Fatalf("a release on an annotated tag of its commit exits %d with %v: %v %q", result.exit, result.steps(), result.failures(), result.reason())
	}
	want := []string{
		"npm publish ./dist/npm/example-tool-darwin-arm64-0.2.41.tgz --access public --provenance",
		"npm publish ./dist/npm/example-tool-linux-x64-0.2.41.tgz --access public --provenance",
		"npm publish ./dist/npm/example-tool-0.2.41.tgz --access public --provenance",
		pageOnTag,
	}
	if got := publishing(tools); !slices.Equal(got, want) {
		t.Errorf("published\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestReleaseRefusesATagOnAnotherCommit(t *testing.T) {
	elsewhere := fakeCommitID("elsewhere")
	short := shortCommit(elsewhere) + ", and this release is of " + shortCommit(headCommitID)
	for _, tagged := range []struct {
		name   string
		local  []fakeTag
		remote []fakeTag
		want   string
	}{
		{
			name:   "here and on GitHub",
			local:  []fakeTag{{name: "v0.2.41", commit: elsewhere}},
			remote: []fakeTag{{name: "v0.2.41", commit: elsewhere}},
			want:   "refused by Version: the tag v0.2.41 names " + short + ", so 0.2.41 is released once and not again",
		},
		{
			name:   "annotated, here only",
			local:  []fakeTag{{name: "v0.2.41", commit: elsewhere, annotated: fakeObject("tag", "v0.2.41 elsewhere")}},
			remote: nil,
			want:   "refused by Version: the tag v0.2.41 names " + short + ", so 0.2.41 is released once and not again",
		},
		{
			name:   "on GitHub only",
			remote: []fakeTag{{name: "v0.2.41", commit: elsewhere}},
			want:   "refused by Npm: the tag v0.2.41 on GitHub names " + short + ", so 0.2.41 is released once and not again",
		},
		{
			name:   "annotated, on GitHub only",
			remote: []fakeTag{{name: "v0.2.41", commit: elsewhere, annotated: fakeObject("tag", "v0.2.41 elsewhere")}},
			want:   "refused by Npm: the tag v0.2.41 on GitHub names " + short + ", so 0.2.41 is released once and not again",
		},
		{
			// The version's own tag on its commit finishes a release only while no higher release is tagged.
			name:   "on this commit, with a higher release on GitHub",
			local:  []fakeTag{{name: "v0.2.41", commit: headCommitID}},
			remote: []fakeTag{{name: "v0.2.41", commit: headCommitID}, {name: "v0.2.42", commit: fakeCommitID("later")}},
			want:   "refused by Npm: v0.2.42 is released already, and 0.2.41 is no higher",
		},
		{
			name:   "on this commit, with a higher release here",
			local:  []fakeTag{{name: "v0.2.41", commit: headCommitID}, {name: "v0.2.42", commit: fakeCommitID("later")}},
			remote: []fakeTag{{name: "v0.2.41", commit: headCommitID}},
			want:   "refused by Version: 0.2.41 is no higher than the newest release, v0.2.42",
		},
	} {
		t.Run(tagged.name, func(t *testing.T) {
			world := newReleaseWorld(t, changedHead())
			world.repository.tags = append(world.repository.tags, tagged.local...)
			world.remoteTags = append(world.remoteTags, tagged.remote...)
			tools := world.tools(t)
			result := world.release(t, toolDeclaration(), tools, "--version", "0.2.41")
			if result.exit != 2 || result.reason() != tagged.want {
				t.Errorf("exits %d, %q, want 2, %q", result.exit, result.reason(), tagged.want)
			}
			if got := publishing(tools); len(got) > 0 {
				t.Errorf("published %v, want nothing", got)
			}
		})
	}
}
