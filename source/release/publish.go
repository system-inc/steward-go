package release

import (
	"bytes"
	"crypto/sha512"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// Publishing can't be taken back: npm refuses a version twice, and a release page is what people check an install
// against. So each publishing step reads the repository's release tags again before it writes, from GitHub rather
// than the checkout, since a release that finished while this one built may have taken the version or a higher one,
// and refuses a version that isn't higher than every release, or whose tag exists. The runner hands the credentials:
// npm's trusted publishing or a token, and a gh signed in to the repository.

// Page is a release's page on GitHub: its tag on the commit released, with SHA256SUMS attached.
type Page struct {
	// Repository is the GitHub repository, owner/name.
	Repository string
	// Title is the page's title. Empty is the version.
	Title string
	// NotesFile is a markdown file of the release's notes, relative to the project's root. Empty gives none.
	NotesFile string
}

// repositoryPattern is a GitHub repository, owner/name.
var repositoryPattern = regexp.MustCompile(`^[A-Za-z0-9-]+/[A-Za-z0-9._-]+$`)

// check refuses a Page that can't be made.
func (page Page) check() error {
	if !repositoryPattern.MatchString(page.Repository) {
		return fmt.Errorf("release: a repository is owner/name, and was given %q", page.Repository)
	}
	if page.NotesFile != "" && !isRelative(page.NotesFile) {
		return fmt.Errorf("release: the notes file is relative to the project's root, and was given %q", page.NotesFile)
	}
	return nil
}

// RefuseTaken refuses the run unless version is higher than every other release the repository on GitHub tags in
// the series, read through gh so a release that landed while this one built is seen. The version's own tag refuses it
// on any commit but commit; on commit it is a release of commit that stopped after tagging, which this run finishes.
func RefuseTaken(stepContext *steward.Context, repository string, versioning Versioning, version string, commit string) error {
	_, failure := tagOnGitHub(stepContext, repository, versioning, version, commit)
	return failure
}

// githubRefsQuery is what gh api's --jq reads of each matching ref: its name, and the type and name of its object,
// which for an annotated tag is the tag's own object rather than the commit.
const githubRefsQuery = `.[] | .ref + " " + .object.type + " " + .object.sha`

// tagOnGitHub is RefuseTaken, and answers whether version's own tag exists on GitHub, then naming commit.
func tagOnGitHub(stepContext *steward.Context, repository string, versioning Versioning, version string, commit string) (bool, error) {
	number, failure := versioning.Number(version)
	if failure != nil {
		return false, steward.Refuse(failure.Error())
	}
	var answer bytes.Buffer
	result, failure := stepContext.RunTool(steward.Tool{
		Name:           "gh",
		Arguments:      []string{"api", "--paginate", "repos/" + repository + "/git/matching-refs/tags/" + versioning.Tag(versioning.Series) + ".", "--jq", githubRefsQuery},
		StandardOutput: &answer,
	})
	if failure != nil {
		return false, failure
	}
	if result.Failed() {
		return false, stepContext.Fail(report.Failure{Message: "gh couldn't list " + repository + "'s release tags, so whether " + version + " is free can't be said", Lines: result.Lines()})
	}
	ownTag := false
	for line := range strings.SplitSeq(answer.String(), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if len(fields) != 3 {
			return false, stepContext.Fail(report.Failure{Message: "gh listed " + repository + "'s release tags in a line that isn't a ref, its object's type and its object, so whether " + version + " is free can't be said", Lines: []string{line}})
		}
		tag, isTag := strings.CutPrefix(fields[0], "refs/tags/")
		if !isTag {
			continue
		}
		if tag == versioning.Tag(version) {
			tagged, failure := peelOnGitHub(stepContext, repository, tag, fields[1], fields[2])
			if failure != nil {
				return false, failure
			}
			if tagged != commit {
				return false, steward.Refuse(fmt.Sprintf("the tag %s on GitHub names %s, and this release is of %s, so %s is released once and not again", tag, shortCommit(tagged), shortCommit(commit), version))
			}
			ownTag = true
			continue
		}
		tagged, isRelease := strings.CutPrefix(tag, versioning.tagPrefix())
		if !isRelease {
			continue
		}
		if other, failure := versioning.Number(tagged); failure == nil && other >= number {
			return false, steward.Refuse(fmt.Sprintf("%s is released already, and %s is no higher", tag, version))
		}
	}
	if ownTag {
		_, _ = fmt.Fprintf(stepContext.StandardOutput, "the tag %s on GitHub names %s already, so this run finishes that release\n", versioning.Tag(version), shortCommit(commit))
	}
	return ownTag, nil
}

// peelLimit is how many annotated tags deep a tag on GitHub is followed to its commit: git nests a tag of a tag only
// when someone tags a tag, and a chain longer than this is read as one that can't be said.
const peelLimit = 8

// peelOnGitHub is the commit tag names, from its ref's object, kind and object: a commit is itself, and an annotated
// tag's object is read through gh for what it names, which may be another tag in turn.
func peelOnGitHub(stepContext *steward.Context, repository string, tag string, kind string, object string) (string, error) {
	for range peelLimit {
		switch kind {
		case "commit":
			return object, nil
		case "tag":
		default:
			return "", stepContext.Fail(report.Failure{Where: new(tag), Message: fmt.Sprintf("the tag %s on GitHub names a %s, which is no commit, so whether it is this release's can't be said", tag, kind)})
		}
		var answer bytes.Buffer
		result, failure := stepContext.RunTool(steward.Tool{
			Name:           "gh",
			Arguments:      []string{"api", "repos/" + repository + "/git/tags/" + object, "--jq", `.object.type + " " + .object.sha`},
			StandardOutput: &answer,
		})
		if failure != nil {
			return "", failure
		}
		fields := strings.Fields(answer.String())
		if result.Failed() || len(fields) != 2 {
			return "", stepContext.Fail(report.Failure{Where: new(tag), Message: "gh couldn't read what the annotated tag " + tag + " names on GitHub, so whether it is this release's can't be said", Lines: result.Lines()})
		}
		kind, object = fields[0], fields[1]
	}
	return "", stepContext.Fail(report.Failure{Where: new(tag), Message: fmt.Sprintf("the tag %s on GitHub is a tag of a tag more than %d deep, so whether it is this release's can't be said", tag, peelLimit)})
}

// PublishNpm publishes each staged package's tarball to npm, platforms first and the dispatcher last, with
// provenance, which signs each with the runner's identity, and records an Artifact for each with where it went. It
// refuses before publishing anything when the version is taken on GitHub (RefuseTaken), its own tag on commit aside,
// which a release that stopped after tagging leaves. npm refuses a version twice,
// so a run that published some packages and then stopped is finished by running it again: a package npm serves at the
// version with this run's tarball, byte for byte by npm's integrity, is said and left as it is, only the packages npm
// lacks publish, and the Page step after goes on to make the page. A package npm serves with other bytes fails the
// step before anything is published, since what installs isn't what this run built.
func PublishNpm(stepContext *steward.Context, repository string, versioning Versioning, packages Packages, commit string) error {
	if failure := RefuseTaken(stepContext, repository, versioning, packages.Version, commit); failure != nil {
		return failure
	}
	// Every package is read before any publishes, so a package served with other bytes stops the run with nothing
	// more published.
	servedAlready := map[string]bool{}
	for _, staged := range packages.all() {
		if staged.Tarball == "" {
			return fmt.Errorf("release: %s was never packed, so there is nothing of it to publish", staged.Name)
		}
		served, failure := onNpm(stepContext, staged.Name, packages.Version)
		if failure != nil {
			return failure
		}
		if served == "" {
			continue
		}
		packed, failure := integrityFile(filepath.Join(stepContext.WorkingDirectory, filepath.FromSlash(staged.Tarball)))
		if failure != nil {
			return failure
		}
		if served != packed {
			return stepContext.Fail(report.Failure{
				Where: new(staged.Name),
				Message: staged.Name + "@" + packages.Version + " is on npm already with other bytes than this run packed, so nothing is published. " +
					"A signed build is signed anew on each run, so a signed release that stopped partway is finished by releasing a new version",
				Lines: []string{"npm serves " + served, "this run packed " + packed},
			})
		}
		servedAlready[staged.Name] = true
	}
	for _, staged := range packages.all() {
		where := "https://www.npmjs.com/package/" + staged.Name + "/v/" + packages.Version
		if servedAlready[staged.Name] {
			_, _ = fmt.Fprintf(stepContext.StandardOutput, "%s@%s is on npm already with these bytes, so it isn't published again\n", staged.Name, packages.Version)
			if failure := writeArtifact(stepContext, staged.Tarball, &where); failure != nil {
				return failure
			}
			continue
		}
		result, failure := stepContext.RunTool(steward.Tool{Name: "npm", Arguments: []string{"publish", "./" + staged.Tarball, "--access", "public", "--provenance"}})
		if failure != nil {
			return failure
		}
		if result.Failed() {
			return stepContext.Fail(report.Failure{Where: new(staged.Name), Message: "npm couldn't publish " + staged.Name + "@" + packages.Version + "; running the release again publishes what is missing", Lines: result.Lines()})
		}
		if failure := writeArtifact(stepContext, staged.Tarball, &where); failure != nil {
			return failure
		}
	}
	return nil
}

// onNpm says what npm serves of name at version: the tarball's integrity in npm's sha512-<base64> spelling, empty when
// npm doesn't serve it. npm answers a version it lacks with nothing, and a package it lacks with E404; anything else it
// can't answer, or an integrity this release can't compare, fails the step, since a version it can't read may be there.
func onNpm(stepContext *steward.Context, name string, version string) (string, error) {
	var answer bytes.Buffer
	result, failure := stepContext.RunTool(steward.Tool{Name: "npm", Arguments: []string{"view", name + "@" + version, "dist.integrity"}, StandardOutput: &answer})
	if failure != nil {
		return "", failure
	}
	if result.Failed() {
		if bytes.Contains(result.Output, []byte("E404")) {
			return "", nil
		}
		return "", stepContext.Fail(report.Failure{Where: new(name), Message: "npm couldn't say whether " + name + "@" + version + " is published", Lines: result.Lines()})
	}
	served := strings.TrimSpace(answer.String())
	if served != "" && !integrityPattern.MatchString(served) {
		return "", stepContext.Fail(report.Failure{Where: new(name), Message: "npm serves " + name + "@" + version + " with an integrity that isn't one sha512, so whether it is this run's can't be said", Lines: []string{served}})
	}
	return served, nil
}

// integrityPattern is one integrity in the spelling npm's registry gives a tarball: sha512- and the digest's 64 bytes in
// standard base64.
var integrityPattern = regexp.MustCompile(`^sha512-[A-Za-z0-9+/]{86}==$`)

// integrityFile is a file's integrity as npm spells a tarball's, sha512- and the digest in standard base64, so a
// tarball packed here compares with the one npm serves.
func integrityFile(path string) (string, error) {
	file, failure := os.Open(path)
	if failure != nil {
		return "", fmt.Errorf("opening %s for its integrity: %w", filepath.Base(path), unwrapPath(failure))
	}
	defer file.Close() // Ignored: the file was only read, so a failed close loses nothing.
	hash := sha512.New()
	if _, failure := io.Copy(hash, file); failure != nil {
		return "", fmt.Errorf("reading %s for its integrity: %w", filepath.Base(path), unwrapPath(failure))
	}
	return "sha512-" + base64.StdEncoding.EncodeToString(hash.Sum(nil)), nil
}

// PublishPage makes version's tag on commit and its GitHub release with sums attached, the SHA256SUMS at a path
// relative to the project's root, and records an Artifact for the sums with the page's address. It can be run again
// until it has: a page already made with these sums is the same page, and changes nothing, and the tag already made on
// commit with no page is the tag the page is made on. A page with other sums, the tag on another commit, or a version
// no higher than the newest release fails or refuses it, and nothing is changed.
func PublishPage(stepContext *steward.Context, page Page, versioning Versioning, version string, commit string, sums string) error {
	if failure := page.check(); failure != nil {
		return failure
	}
	if !isCommit(commit) {
		return fmt.Errorf("release: a page names a full commit, 40 lowercase hex digits, and was given %q", commit)
	}
	tag := versioning.Tag(version)
	where := "https://github.com/" + page.Repository + "/releases/tag/" + tag
	local, failure := os.ReadFile(filepath.Join(stepContext.WorkingDirectory, filepath.FromSlash(sums)))
	if failure != nil {
		return fmt.Errorf("reading %s: %w", sums, unwrapPath(failure))
	}
	viewed, failure := stepContext.RunTool(steward.Tool{Name: "gh", Arguments: []string{"release", "view", tag, "--repo", page.Repository, "--json", "tagName"}})
	if failure != nil {
		return failure
	}
	if !viewed.Failed() {
		return samePage(stepContext, page, tag, where, sums, local)
	}
	tagged, failure := tagOnGitHub(stepContext, page.Repository, versioning, version, commit)
	if failure != nil {
		return failure
	}
	title := page.Title
	if title == "" {
		title = version
	}
	// GitHub makes a page on a tag that exists whatever --target names, so a tag already made, which tagOnGitHub held
	// to commit, is named with --verify-tag, which makes no tag and fails if the tag is gone.
	arguments := []string{"release", "create", tag, "./" + sums, "--repo", page.Repository, "--target", commit, "--title", title, "--latest"}
	if tagged {
		arguments = []string{"release", "create", tag, "./" + sums, "--repo", page.Repository, "--verify-tag", "--title", title, "--latest"}
	}
	if page.NotesFile != "" {
		arguments = append(arguments, "--notes-file", "./"+page.NotesFile)
	} else {
		arguments = append(arguments, "--notes", "")
	}
	result, failure := stepContext.RunTool(steward.Tool{Name: "gh", Arguments: arguments})
	if failure != nil {
		return failure
	}
	if result.Failed() {
		return stepContext.Fail(report.Failure{Where: new(tag), Message: "gh couldn't make the release " + tag + "; running the step again finds what was made", Lines: result.Lines()})
	}
	return writeArtifact(stepContext, sums, &where)
}

// samePage checks a page already made has the sums at sums, local, which is all a run made again needs; any other
// sums fail the step, and the page is left as it is, since a published page is never edited.
func samePage(stepContext *steward.Context, page Page, tag string, where string, sums string, local []byte) error {
	directory, failure := os.MkdirTemp("", "release-page-")
	if failure != nil {
		return fmt.Errorf("making a directory for the page's sums: %w", unwrapPath(failure))
	}
	defer os.RemoveAll(directory) // Ignored: a temporary directory left behind loses nothing.
	downloaded := filepath.Join(directory, SumsFileName)
	result, failure := stepContext.RunTool(steward.Tool{Name: "gh", Arguments: []string{"release", "download", tag, "--repo", page.Repository, "--pattern", SumsFileName, "--output", downloaded, "--clobber"}})
	if failure != nil {
		return failure
	}
	if result.Failed() {
		return stepContext.Fail(report.Failure{Where: new(tag), Message: "the release " + tag + " is made, and its " + SumsFileName + " couldn't be read", Lines: result.Lines()})
	}
	remote, failure := os.ReadFile(downloaded)
	if failure != nil {
		return fmt.Errorf("reading the page's %s: %w", SumsFileName, unwrapPath(failure))
	}
	if differing := SumsDiffer(remote, local); differing != nil {
		return stepContext.Fail(report.Failure{
			Where:   new(tag),
			Message: "the release " + tag + " is made already with other sums, so it is left as it is",
			Lines:   report.FailureLines(differing),
		})
	}
	_, _ = fmt.Fprintf(stepContext.StandardOutput, "the release %s is made already with these sums\n", tag)
	return writeArtifact(stepContext, sums, &where)
}
