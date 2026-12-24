package gotest

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/system-inc/steward-go/source/report"
	"github.com/system-inc/steward-go/source/steward"
)

// Holds what RunTests says of a package whose tests read their module's root folder (root_reads.go). Each go test of a
// case leaves the folder go keeps under -work, with a log in it as a test binary writes one, in the test's own temporary
// directory, so the logs are read and the folders removed for real, and no go starts.

// rootLogs is a fake go whose tests leave logs: the log of each package by its import path, `(cached)` for one go's
// test cache replays, and none for one that leaves none.
type rootLogs struct {
	fake *fakeTestGo
	// tree is the module's root on disk, and temporary where the folders are.
	tree      string
	temporary string
	mutex     sync.Mutex
	// asked are the go commands as the machine was handed them, and folders those the go tests kept.
	asked   [][]string
	folders []string
}

// rootLogsOf is a rootLogs whose go test of a package answers what logOf says for its arguments and import path.
func rootLogsOf(t *testing.T, logOf func(arguments []string, importPath string) string) *rootLogs {
	t.Helper()
	logs := &rootLogs{tree: resolvedTemporaryDirectory(t), temporary: t.TempDir()}
	logs.fake = &fakeTestGo{answer: func(arguments []string) fakeAnswer {
		if arguments[0] == "list" {
			listing := ""
			for _, importPath := range arguments {
				if inside, ours := strings.CutPrefix(importPath, fixtureModule+"/"); ours {
					listing += fmt.Sprintf(`{"ImportPath":%q,"Dir":%q,"Module":{"GoMod":%q}}`, importPath,
						filepath.Join(logs.tree, inside), filepath.Join(logs.tree, "go.mod")) + "\n"
				}
			}
			return fakeAnswer{stream: listing}
		}
		logs.mutex.Lock()
		folder := filepath.Join(logs.temporary, fmt.Sprintf("go-build%d", 100+len(logs.folders)))
		logs.folders = append(logs.folders, folder)
		logs.mutex.Unlock()
		stream := workLine(folder)
		for index, importPath := range packagesNamed(arguments) {
			log := logOf(arguments, importPath)
			if log == "(cached)" {
				stream += packageLines(importPath, "ok  \\t"+importPath+"\\t(cached)\\n")
				continue
			}
			stream += packageLines(importPath, "ok  \\t"+importPath+"\\t0.1s\\n")
			binary := filepath.Join(folder, fmt.Sprintf("b%03d", index+1))
			makeDirectories(t, binary)
			writeFile(t, filepath.Join(binary, filepath.Base(importPath)+".test"), "a test binary")
			writeFile(t, filepath.Join(binary, "importcfg.link"), "packagefile "+importPath+".test=/cache/51/51-d\n")
			if log != "" {
				writeFile(t, filepath.Join(binary, "testlog.txt"), LogHeaderLine+"\n"+log)
			}
		}
		return fakeAnswer{stream: stream}
	}}
	return logs
}

// packageLines are what go test -json prints of a package that passes one test, its last output line said.
func packageLines(importPath string, said string) string {
	return fmt.Sprintf(`{"Action":"pass","Package":%q,"Test":"TestOne","Elapsed":0}
{"Action":"output","Package":%q,"Output":"%s"}
{"Action":"pass","Package":%q,"Elapsed":0.1}
`, importPath, importPath, said, importPath)
}

// run runs plan with the fake, noting each command as the machine was handed it.
func (logs *rootLogs) run(t *testing.T, plan Plan, options planOptions) planRan {
	t.Helper()
	tools := logs.fake.runner()
	answer := tools.Run
	tools.Run = func(cancel context.Context, command steward.ToolCommand) (steward.ToolExit, error) {
		logs.mutex.Lock()
		logs.asked = append(logs.asked, slices.Clone(command.Arguments))
		logs.mutex.Unlock()
		return answer(cancel, command)
	}
	options.tools = tools
	return runPlanWith(t, plan, logs.fake, options)
}

// findings are the report's Findings.
func (result planRan) findings() []report.Finding {
	findings := []report.Finding{}
	for _, read := range result.report.Objects {
		if finding, isFinding := read.Object.(report.Finding); isFinding {
			findings = append(findings, finding)
		}
	}
	return findings
}

// expectFolders holds every folder the go tests kept to being gone, or there when stay is set.
func (logs *rootLogs) expectFolders(t *testing.T, stay bool) {
	t.Helper()
	if len(logs.folders) == 0 {
		t.Error("no go test kept a folder, so this case held nothing of them")
	}
	for _, folder := range logs.folders {
		if stays := exists(t, folder); stays != stay {
			t.Errorf("the folder %s is there %v after the run, want %v", filepath.Base(folder), stays, stay)
		}
	}
}

// exists says whether path is there.
func exists(t *testing.T, path string) bool {
	t.Helper()
	_, failure := os.Lstat(path)
	return failure == nil
}

// TestEachReadOfTheRootIsNamedByItsOwnLine reads one log: a stat and an open of the root by each path that names it, a
// relative one, one after a chdir, its whole path and its path through a link, each line once; and never a chdir to it,
// a file in it, a folder in it, or the folder above it.
func TestEachReadOfTheRootIsNamedByItsOwnLine(t *testing.T) {
	t.Parallel()
	root := filepath.Join(resolvedTemporaryDirectory(t), "tree")
	makeDirectories(t, root)
	link := filepath.Join(filepath.Dir(root), "link")
	if failure := os.Symlink(root, link); failure != nil {
		t.Fatal(failure)
	}
	log := []string{
		LogHeaderLine, "stat ../..", "stat ../../go.mod", "open data.txt", "stat ../..", "getenv HOME", "chdir ../..", "open .",
		"stat inner", "stat ..", "open " + root, LogHeaderLine, "stat .", "stat " + link,
	}
	want := []string{"stat ../..", "open .", "open " + root, "stat " + link}
	if reads := RootReads(log, filepath.Join(link, "inner", "alpha"), link); !slices.Equal(reads, want) {
		t.Errorf("the reads of the root are %q, want %q", reads, want)
	}
}

// TestAPackageThatReadsTheRootIsAFindingAndFailsNothing runs a plan with no RootReaders over a package that stats the
// root and one that reads only a file there: the first is a Finding with its log's lines, the run passes, every go test
// was handed -work, and the folders are gone.
func TestAPackageThatReadsTheRootIsAFindingAndFailsNothing(t *testing.T) {
	t.Parallel()
	logs := rootLogsOf(t, func(_ []string, importPath string) string {
		if importPath == alphaPackage {
			return "open data.txt\nstat ..\n"
		}
		return "stat ../go.mod\n"
	})
	result := logs.run(t, Plan{Packages: []string{alphaPackage, betaPackage}}, planOptions{})
	findings := result.findings()
	if result.exit != 0 || result.err != nil || len(findings) != 1 || len(result.failures()) != 0 {
		t.Fatalf("exit %d, %v, Findings %+v and Failures %+v, want a pass with one Finding", result.exit, result.err, findings, result.failures())
	}
	if found := findings[0]; found.Rule != "ReadsModuleRoot" || !strings.HasPrefix(found.Message, alphaPackage+"'s tests read their module's root folder") ||
		!slices.Equal(found.Lines, []string{"stat .."}) || found.File != nil {
		t.Errorf("the Finding is %+v", found)
	}
	if !slices.Equal(logs.asked[0][:4], []string{"test", "-trimpath", "-work", "-json"}) {
		t.Errorf("go was handed %q", logs.asked[0])
	}
	if said := "tests that read their module's root folder run again whenever a file is added there: " + alphaPackage + " (`stat ..`)\n"; strings.Count(result.output, said) != 1 {
		t.Errorf("the step doesn't say once %q:\n%s", said, result.output)
	}
	if strings.Contains(result.output, "not checked for tests that read") {
		t.Errorf("every package was checked, and the step says one wasn't:\n%s", result.output)
	}
	logs.expectFolders(t, false)
}

// TestAPlanThatKeepsAListIsHeldToIt runs plans that keep the list: an empty one and one naming another package or this
// one for another tier fail a package that reads the root; one naming it passes; and one naming a package that no longer
// reads it fails too, but not when a race run of it reads it, or when a go test of it was replayed, since that may be
// where it does.
func TestAPlanThatKeepsAListIsHeldToIt(t *testing.T) {
	t.Parallel()
	const reads, clean = "stat ..\n", "stat ../go.mod\n"
	alphaReads := []RootReader{{Package: alphaPackage, Reason: "it checks every file of the project"}}
	for _, row := range []struct {
		name    string
		readers []RootReader
		plain   string
		race    string
		// want is the Failure's opening, empty when the run passes.
		want string
	}{
		{"an empty list", []RootReader{}, reads, "", alphaPackage + "'s tests read their module's root folder"},
		{"a list of another package", []RootReader{{Package: betaPackage, Reason: "why"}}, reads, "", alphaPackage + "'s tests read"},
		{"a list naming it for another tier", []RootReader{{Package: alphaPackage, Tier: steward.TierIntegration, Reason: "why"}}, reads, "", alphaPackage + "'s tests read"},
		{"a list naming it", alphaReads, reads, "", ""},
		{"a list naming it for Unit", []RootReader{{Package: alphaPackage, Tier: steward.TierUnit, Reason: "why"}}, reads, "", ""},
		{"an empty list and no read", []RootReader{}, clean, "", ""},
		{"a list naming one that no longer reads it", alphaReads, clean, "", alphaPackage + " is on the plan's RootReaders, and its tests no longer read"},
		{"a listed one read under -race alone", alphaReads, clean, reads, ""},
		{"a listed one whose race run was replayed", alphaReads, clean, "(cached)", ""},
		{"a listed one replayed", alphaReads, "(cached)", "", ""},
		{"a listed one run under -race alone", alphaReads, "", clean, ""},
		{"an unlisted one read under -race alone", []RootReader{}, clean, reads, alphaPackage + "'s tests read"},
	} {
		logs := rootLogsOf(t, func(arguments []string, _ string) string {
			if slices.Contains(arguments, "-race") {
				return row.race
			}
			return row.plain
		})
		plan := Plan{Packages: []string{alphaPackage}, RootReaders: row.readers}
		if row.race != "" {
			plan.Races = []RaceToken{{Package: alphaPackage}}
		}
		if row.plain == "" {
			plan.Packages = nil
		}
		result := logs.run(t, plan, planOptions{})
		failures := result.failures()
		switch {
		case row.want == "" && (len(failures) != 0 || (result.exit != 0)):
			t.Errorf("%s: exit %d with %+v, want a pass", row.name, result.exit, failures)
		case row.want != "" && (len(failures) != 1 || !strings.HasPrefix(failures[0].Message, row.want) || result.exit != 1 || result.err == nil):
			t.Errorf("%s: exit %d, %v, with %+v, want one Failure opening %q", row.name, result.exit, result.err, failures, row.want)
		}
		if len(result.findings()) != 0 {
			t.Errorf("%s: a plan that keeps a list wrote Findings %+v", row.name, result.findings())
		}
		logs.expectFolders(t, false)
	}
}

// TestAPackageThatCouldntBeCheckedIsSaidOnce runs plans whose packages leave no log to read: under -count=1 and with a
// log missing beside one that is there, one line names those not checked and why; a replayed package is said nothing of.
func TestAPackageThatCouldntBeCheckedIsSaidOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		plan  Plan
		logOf func(arguments []string, importPath string) string
		want  string
	}{
		{"-count=1", Plan{Packages: []string{alphaPackage, betaPackage}, CountOnce: true}, func([]string, string) string { return "" },
			"since go keeps no test log under -count=1: " + alphaPackage + ", " + betaPackage + "\n"},
		{"one log missing", Plan{Packages: []string{alphaPackage, betaPackage}}, func(_ []string, importPath string) string {
			if importPath == alphaPackage {
				return ""
			}
			return "stat ../go.mod\n"
		}, "since go kept no log of them: " + alphaPackage + "\n"},
		{"replayed", Plan{Packages: []string{alphaPackage, betaPackage}}, func([]string, string) string { return "(cached)" }, ""},
	} {
		logs := rootLogsOf(t, row.logOf)
		// A list is no reason to fail a run that couldn't be checked.
		row.plan.RootReaders = []RootReader{{Package: betaPackage, Tier: steward.TierDeployed, Reason: "why"}}
		result := logs.run(t, row.plan, planOptions{})
		said := strings.Count(result.output, "not checked for tests that read their module's root folder")
		if result.exit != 0 || (row.want == "" && said != 0) || (row.want != "" && (said != 1 || !strings.Contains(result.output, row.want))) {
			t.Errorf("%s: exit %d, saying %d lines, want %q:\n%s", row.name, result.exit, said, row.want, result.output)
		}
		if asksWork := slices.Contains(logs.asked[0], "-work"); asksWork == row.plan.CountOnce {
			t.Errorf("%s: go was handed %q", row.name, logs.asked[0])
		}
	}
}

// TestAPlanThatAsksForWorkKeepsItsFolders runs a plan whose own Flags ask for -work: go is handed it once, the root's
// readers are said all the same, and the folders stay for the caller to read.
func TestAPlanThatAsksForWorkKeepsItsFolders(t *testing.T) {
	t.Parallel()
	logs := rootLogsOf(t, func([]string, string) string { return "open ..\n" })
	result := logs.run(t, Plan{Packages: []string{alphaPackage}, Flags: []string{"-work"}}, planOptions{})
	if handed := strings.Count(strings.Join(logs.asked[0], " "), "-work"); handed != 1 || len(result.findings()) != 1 {
		t.Errorf("go was handed -work %d times, with Findings %+v", handed, result.findings())
	}
	logs.expectFolders(t, true)
}

// TestABinaryGoesAsItsPackageEndsAndAFolderAsItsGoTestDoes runs two go tests, the first of two packages, looking at the
// disk between what go says: a package's binary is gone once it has ended and the next one's is still there, its log
// stays until its go test ends, and the first go test's folder is gone before the second starts. A project of hundreds
// of packages would otherwise hold every binary at once.
func TestABinaryGoesAsItsPackageEndsAndAFolderAsItsGoTestDoes(t *testing.T) {
	t.Parallel()
	logs := rootLogsOf(t, func([]string, string) string { return "stat ..\n" })
	tools := logs.fake.runner()
	looked := 0
	expect := func(folder string, file string, stays bool, when string) {
		looked++
		if there := exists(t, filepath.Join(folder, file)); there != stays {
			t.Errorf("%s, %s is there %v, want %v", when, file, there, stays)
		}
	}
	tools.Run = func(_ context.Context, command steward.ToolCommand) (steward.ToolExit, error) {
		asked, failure := askedOfGo(command.Arguments)
		if failure != nil {
			return steward.ToolExit{Code: -1}, failure
		}
		if len(logs.folders) == 1 {
			expect(logs.folders[0], "", false, "as the next go command starts")
		}
		answer := logs.fake.answer(asked)
		for line := range strings.SplitAfterSeq(answer.stream, "\n") {
			_, _ = command.StandardOutput.Write([]byte(line))
			if asked[0] == "list" || !strings.Contains(line, `"Elapsed":0.1`) {
				continue
			}
			folder := logs.folders[len(logs.folders)-1]
			if strings.Contains(line, alphaPackage) {
				expect(folder, "b001/alpha.test", false, "once alpha ended")
				expect(folder, "b001/testlog.txt", true, "once alpha ended")
				if !slices.Contains(asked, "-race") {
					expect(folder, "b002/beta.test", true, "once alpha ended")
				}
			} else {
				expect(folder, "b002/beta.test", false, "once beta ended")
			}
		}
		return steward.ToolExit{}, nil
	}
	result := runPlanWith(t, Plan{Packages: []string{alphaPackage, betaPackage}, Races: []RaceToken{{Package: alphaPackage}}}, logs.fake, planOptions{tools: tools})
	if result.exit != 0 || len(result.findings()) != 2 || looked != 7 {
		t.Errorf("exit %d with Findings %+v, having looked %d times, want a pass, two and 7", result.exit, result.findings(), looked)
	}
	logs.expectFolders(t, false)
}

// TestAFolderIsRemovedOnlyFromWhereGoBuilds asks of folders in and out of each temporary folder go may build in: the one
// this process has, the TMPDIR the go test is handed, and the GOTMPDIR go says it uses, which it is asked for only when
// the first two hold it not. One in none of them isn't RunTests' to remove, nor is a temporary folder itself.
func TestAFolderIsRemovedOnlyFromWhereGoBuilds(t *testing.T) {
	t.Parallel()
	// Neither exists, so neither is in this process's own temporary folder, and nothing is read of them but their names.
	const elsewhere, folder = "/elsewhere", "/elsewhere/go-build7"
	for _, row := range []struct {
		name      string
		folder    string
		variables map[string]string
		said      string
		asks      bool
		want      bool
	}{
		{"in this process's", filepath.Join(os.TempDir(), "go-build7"), nil, "", false, true},
		{"in the TMPDIR handed", folder, map[string]string{"TMPDIR": elsewhere}, "", false, true},
		{"in the GOTMPDIR go says", folder, nil, elsewhere + "\n", true, true},
		{"in none", folder, map[string]string{"TMPDIR": "/other"}, "\n", true, false},
		{"beside the GOTMPDIR go says", folder, nil, "/elsewhere/go-build\n", true, false},
		{"the GOTMPDIR go says itself", folder, nil, folder + "\n", true, false},
	} {
		fake := &fakeTestGo{answer: func([]string) fakeAnswer { return fakeAnswer{stream: row.said} }}
		runTreeStep(t, t.TempDir(), nil, fake.runner(), func(stepContext *steward.Context) error {
			runner := &testsRunner{stepContext: stepContext}
			if got := runner.inTemporary(row.folder, row.variables, nil); got != row.want {
				t.Errorf("a folder %s is one to remove %v, want %v", row.name, got, row.want)
			}
			return nil
		})
		if asked := slices.Contains(fake.notes(), "start env GOTMPDIR"); asked != row.asks {
			t.Errorf("a folder %s: go was asked %q", row.name, fake.notes())
		}
	}
}

// TestAFolderElsewhereIsReadAndLeft runs a plan whose go test names a folder in none of the temporary folders go builds
// in, this process's being another one: its log is read, and the folder and the binary in it stay. It isn't parallel,
// since it moves this process's own temporary folder.
func TestAFolderElsewhereIsReadAndLeft(t *testing.T) {
	logs := rootLogsOf(t, func([]string, string) string { return "stat ..\n" })
	passing := logs.fake.answer
	logs.fake.answer = func(arguments []string) fakeAnswer {
		if arguments[0] == "env" {
			return fakeAnswer{stream: "\n"}
		}
		return passing(arguments)
	}
	root := t.TempDir()
	t.Setenv("TMPDIR", t.TempDir())
	result := logs.run(t, Plan{Packages: []string{alphaPackage}}, planOptions{root: root})
	if len(result.findings()) != 1 {
		t.Errorf("the log wasn't read, with Findings %+v", result.findings())
	}
	logs.expectFolders(t, true)
	if !exists(t, filepath.Join(logs.folders[0], "b001", "alpha.test")) {
		t.Error("a binary in a folder RunTests doesn't remove was removed")
	}
}

// TestNothingGoesFromAFolderThatIsntRunTests holds one go test's folder to staying whole, its binary too, when it isn't
// one RunTests removes, and to going, its binary first, when it is.
func TestNothingGoesFromAFolderThatIsntRunTests(t *testing.T) {
	t.Parallel()
	for _, removes := range []bool{false, true} {
		folder := t.TempDir()
		makeDirectories(t, filepath.Join(folder, "b001"))
		binary := filepath.Join(folder, "b001", "alpha.test")
		writeFile(t, binary, "a test binary")
		writeFile(t, filepath.Join(folder, "b001", "importcfg.link"), "packagefile "+alphaPackage+".test=/cache/51/51-d\n")
		stream := &invocationStream{work: keptWork{folder: folder, removes: removes}}
		stream.removeBinary(alphaPackage)
		if there := exists(t, binary); there == removes {
			t.Errorf("with removes %v, the binary is there %v", removes, there)
		}
		stream.removeWork()
		if there := exists(t, folder); there == removes || stream.work.removes {
			t.Errorf("with removes %v, the folder is there %v, to be removed again %v", removes, there, stream.work.removes)
		}
	}
}

// TestALogKeepsOnlyTheLinesThatCanNameTheRoot reads a log that names one file many times: each stat and open is kept
// once until a chdir moves where it is read from, every chdir is, and a variable and the header's kind of line aren't.
func TestALogKeepsOnlyTheLinesThatCanNameTheRoot(t *testing.T) {
	t.Parallel()
	log := LogHeaderLine + "\n" + strings.Repeat("stat ..\nopen data.txt\n", 1000) + "getenv HOME\nchdir inner\nstat ..\nstat ..\nchdir inner\nstat .."
	lines, failure := rootLogLines(strings.NewReader(log))
	want := []string{LogHeaderLine, "stat ..", "open data.txt", "chdir inner", "stat ..", "chdir inner", "stat .."}
	if failure != nil || !slices.Equal(lines, want) {
		t.Errorf("the log keeps %q, %v, want %q", lines, failure, want)
	}
}

// TestARedRunSaysNothingOfTheRootAndRemovesItsFolders runs a plan whose other go test fails: the red is all it says, and
// the folders are gone.
func TestARedRunSaysNothingOfTheRootAndRemovesItsFolders(t *testing.T) {
	t.Parallel()
	logs := rootLogsOf(t, func([]string, string) string { return "stat ..\n" })
	passing := logs.fake.answer
	logs.fake.answer = func(arguments []string) fakeAnswer {
		answer := passing(arguments)
		if slices.Contains(arguments, "-race") {
			answer.stream, answer.exit = workLine(logs.folders[len(logs.folders)-1])+streamOf(t, "plain.jsonl", betaPackage), 1
		}
		return answer
	}
	result := logs.run(t, Plan{Packages: []string{alphaPackage}, Races: []RaceToken{{Package: betaPackage}}, RootReaders: []RootReader{}}, planOptions{})
	if result.exit != 1 || slices.ContainsFunc(result.failures(), func(failure report.Failure) bool { return strings.Contains(failure.Message, "root folder") }) {
		t.Errorf("exit %d with %+v, want the red alone", result.exit, result.failures())
	}
	logs.expectFolders(t, false)
}

// TestOnlyAFolderGoNamesIsRemoved has a go test name, as its work directory, folders by names go never gives and a link
// by one it does, and has a test print such a line itself: none is removed.
func TestOnlyAFolderGoNamesIsRemoved(t *testing.T) {
	t.Parallel()
	temporary := t.TempDir()
	mine, kept, printed := filepath.Join(temporary, "mine"), filepath.Join(temporary, "go-build"), filepath.Join(temporary, "go-build7")
	makeDirectories(t, mine, kept, printed)
	link := filepath.Join(temporary, "go-build8")
	if failure := os.Symlink(mine, link); failure != nil {
		t.Fatal(failure)
	}
	for _, opening := range []string{workLine(mine), workLine(kept), workLine(link), workLine("go-build7"),
		fmt.Sprintf(`{"Action":"output","Package":%q,"Test":"TestOne","Output":"WORK=%s\n"}`, alphaPackage, printed) + "\n"} {
		fake := &fakeTestGo{answer: func([]string) fakeAnswer {
			return fakeAnswer{stream: opening + packageLines(alphaPackage, "ok\\n")}
		}}
		if result := runPlan(t, Plan{Packages: []string{alphaPackage}}, fake); result.exit != 0 {
			t.Errorf("exit %d after %s", result.exit, opening)
		}
	}
	if folder := workFolder([]byte(workLine("go-build7"))); folder != "" {
		t.Errorf("a folder named from no root was taken as %s, which is wherever the steward runs", folder)
	}
	for _, path := range []string{mine, kept, printed, link} {
		if !exists(t, path) {
			t.Errorf("%s was removed", filepath.Base(path))
		}
	}
}

// TestAPackageOnlyAJobsTagBuildsIsPlacedByIt has go list place packages only when it is handed the plan's tag and the
// tag of each job, once each however many jobs share it, as go lists a package whose every file is behind a tag: the
// job's package is checked and named, rather than leaving the run's packages unchecked.
func TestAPackageOnlyAJobsTagBuildsIsPlacedByIt(t *testing.T) {
	t.Parallel()
	logs := rootLogsOf(t, func([]string, string) string { return "stat ..\n" })
	passing := logs.fake.answer
	logs.fake.answer = func(arguments []string) fakeAnswer {
		if arguments[0] == "list" && !slices.Contains(arguments, "-tags=every_rule,integration") {
			return fakeAnswer{standardError: "build constraints exclude all Go files\n", exit: 1}
		}
		return passing(arguments)
	}
	result := logs.run(t, Plan{Packages: []string{betaPackage}, Tags: []string{IntegrationTag}, Jobs: []TestJob{
		{Name: "ruled", Packages: []string{alphaPackage}, Tags: []string{"every_rule"}},
		{Name: "ruled race", Packages: []string{alphaPackage}, Tags: []string{"every_rule"}, Race: true},
	}}, planOptions{})
	named := []string{}
	for _, finding := range result.findings() {
		named = append(named, strings.SplitN(finding.Message, "'s tests", 2)[0])
	}
	slices.Sort(named)
	if result.exit != 0 || !slices.Equal(named, []string{alphaPackage, betaPackage}) {
		t.Errorf("exit %d naming %q, want alpha and beta:\n%s", result.exit, named, result.output)
	}
}

// TestAPackageThatCantBePlacedIsSaidAndNotJudged has go list fail once the tests passed: the run passes, saying why no
// package was checked.
func TestAPackageThatCantBePlacedIsSaidAndNotJudged(t *testing.T) {
	t.Parallel()
	logs := rootLogsOf(t, func([]string, string) string { return "stat ..\n" })
	passing := logs.fake.answer
	logs.fake.answer = func(arguments []string) fakeAnswer {
		if arguments[0] == "list" {
			return fakeAnswer{standardError: "go: no such package\n", exit: 1}
		}
		return passing(arguments)
	}
	result := logs.run(t, Plan{Packages: []string{alphaPackage}, RootReaders: []RootReader{}}, planOptions{})
	if result.exit != 0 || !strings.Contains(result.output, "since they can't be placed in their module: go list exited 1: go: no such package: "+alphaPackage+"\n") {
		t.Errorf("exit %d, saying:\n%s", result.exit, result.output)
	}
}

// TestManyPackagesThatReadTheRootAreNamedInOneMore runs 23 packages that each read the root: twenty Findings name one
// each, and one more names the other three.
func TestManyPackagesThatReadTheRootAreNamedInOneMore(t *testing.T) {
	t.Parallel()
	packages := []string{}
	for index := range 23 {
		packages = append(packages, fmt.Sprintf("%s/p%02d", fixtureModule, index))
	}
	logs := rootLogsOf(t, func([]string, string) string { return "stat ..\n" })
	findings := logs.run(t, Plan{Packages: packages}, planOptions{}).findings()
	if len(findings) != 21 || !strings.HasPrefix(findings[20].Message, "and 3 more packages'") ||
		!strings.HasSuffix(findings[20].Message, strings.Join(packages[20:], ", ")) {
		t.Errorf("%d Findings, the last %+v", len(findings), findings[len(findings)-1])
	}
}

// TestAListThatCantBeHeldRunsNothing hands RunTests lists it can't hold a run to: each is an error naming what is
// wrong, and no go test starts.
func TestAListThatCantBeHeldRunsNothing(t *testing.T) {
	t.Parallel()
	for want, readers := range map[string][]RootReader{
		"names no package":                   {{Reason: "why"}},
		"with no reason":                     {{Package: alphaPackage, Reason: " "}},
		`for the tier "Smoke"`:               {{Package: alphaPackage, Tier: "Smoke", Reason: "why"}},
		alphaPackage + " twice for the Unit": {{Package: alphaPackage, Reason: "why"}, {Package: alphaPackage, Tier: steward.TierUnit, Reason: "why"}},
	} {
		fake := &fakeTestGo{answer: func([]string) fakeAnswer { return fakeAnswer{} }}
		result := runPlan(t, Plan{Packages: []string{alphaPackage}, RootReaders: readers}, fake)
		if result.err == nil || !strings.Contains(result.err.Error(), want) || len(fake.notes()) != 0 {
			t.Errorf("a list answered %v having run %q, want an error saying %q", result.err, fake.notes(), want)
		}
	}
}
