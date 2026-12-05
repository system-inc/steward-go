# submit

A project's `submit` command beside the five standard commands: the one way its pull request opens, from the author's worktree, the pull request's head being its `HEAD`. A runner judges every change before it lands, and each cycle costs minutes, so submit refuses in seconds what would waste one. It is no second judge and no standard command: it opens work for a runner and judges nothing a runner trusts, so it writes no record.

## Declaring submit

```go
var submitDeclaration = submit.Declaration{
	Repository:   "example/tool",
	Base:         "main",
	BranchPrefix: "change/",
	Checks: []submit.Check{
		submit.Program("go vet of every package", "go", "vet", "./..."),
		{Said: "the linter on the files the change touches", Run: lintChanged},
	},
	Subjects: subjectRule,
}

if len(os.Args) > 1 && os.Args[1] == "submit" {
	os.Exit(submit.Command(os.Args[2:], submitDeclaration, steward.FromProcess()))
}
```

`Checks` are the project's own, cheapest first, and may be empty: a project whose rule is that nothing of it runs on the author's machine declares none, and the preflight alone runs. `submit.Program` is a check that is one program, passing on exit 0. A check of its own is handed a `Checking`: the worktree's root, the head, where the head leaves origin's base, the files it changes against that point, and `Run`, which runs a program at the root with its words going to the person reading. It answers a note its verdict carries and why it failed, nil when it passed.

`Subjects` is the same `steward.SubjectRule` the project hands `steward.SubjectsFit` in its verify. The preflight holds the merge it lays to it too, so the rule reads a merge, told apart by its `Parents`, as the queue's: `Merge pull request #<n> from <branch>`, a blank line and the title. Nil leaves the subjects unchecked, and the preflight's verdict says so.

`Preflight` are the project's own `steward.Step`s of the merge's preflight, its own scans of the merge, such as a scan of its messages or a go vet of its tree. They run in the kit's Land of the merge, after the kit's steps, so each reads the merge as the candidate (`Inputs.Candidate`) and what it was laid onto as the base (`Inputs.Base`), and runs its programs through `RunTool`. A step named as one of the kit's (`NotHeldByBase`, `SubmodulesPinned`, `SubjectsFit`) or as `FirstParent` is refused, exit 2.

## What submit does

`submit --task <id> --title <title> [--branch <name>] [--dry-run]`

| Part | What it holds |
|---|---|
| Title and branch | the title ends in ` (#<task>)`, added unless it already ends in a task's; with no `--branch`, the branch is the prefix, the task and the title's words, lowered, a hyphen between each, cut at a whole word to 40 characters, and a name git refuses exits 2 |
| Clean | a worktree with a change, staged or not, a file git doesn't ignore and the head doesn't track, or a staged submodule pin is refused naming its paths, since a pull request carries commits and a check reads the working tree |
| Fetch | origin's base and the merge queue's groups on it, each into its remote-tracking ref, pruned, never recursing into a submodule; a fetch git refuses is refused in git's words. A branch origin already has is refused naming it, before any check runs |
| Preflight | the first check: the head merged onto the newest by committer date of origin's base and the queue's groups, by `git merge-tree --write-tree` and `git commit-tree`, so only objects are written and the worktree, index and refs never move. A merge that conflicts is refused naming its paths. The library's preflight kit then runs on it through `steward.Run`, as a runner's Land: the merge the candidate, what it was laid onto the base. That is FirstParent, NotHeldByBase, SubmodulesPinned, SubjectsFit when there is a rule, and then the project's own `Preflight` steps, each reading the merge from the worktree's own git directory |
| Checks | the project's, in order after the preflight, stopping at the first that fails; each is said on a line of its own with its seconds, those after a failure `not run`, and the whole run's seconds last. One that fails exits 1 with nothing pushed |
| Green | the head the checks read pushed to the branch on origin, never forced, and the pull request opened onto the base with `gh pr create`, its body each verdict. Its address is the last line said. `--dry-run` says what it would push and open, and pushes and opens nothing |

It exits 0 once the pull request is open or a dry run's checks pass, 1 for a refusal or a check that failed, and 2 for a command line or a declaration it can't run. Every program runs through the `Environment`'s `ToolRunner`, so a test hands fakes and starts nothing.

## Moving a project's own submit onto the library

A project that already has its own submit keeps what only it knows and hands the library the rest.

What moves to the library: the options and how the title and branch are made of them, the clean worktree, the fetch and its refusal, the branch origin already has, the merge laid onto the queue, the run of the checks with their verdict lines and seconds, the push, the pull request and its body, and the dry run. The project's own copies of these are deleted, with the constants that named its repository, base and branch prefix, which become its `Declaration`.

What the preflight becomes: the library's kit on the merge, in place of the project's own judge of it. A project whose own preflight checks more than the kit does (its own guards on the merge's tree, a scan of its messages, a go vet of the merge) moves that part into `Preflight`, as steps that read the merge as the candidate, or leaves it to its runner. Its rule for subjects moves into `Subjects` as the same rule its verify holds commits to, made to read the merge's subject as the queue writes it.

What stays the project's own: its checks, each a `Check`. Its linter on the files the change touches reads `Checking.Changed` and picks what of it the linter reads; its selection of the tests to run, and what it leaves to its runner, is a check whose note says what it left. Anything it ran around each check, such as a lower priority for its processes or a token from a shared pool, stays inside its own checks' `Run`.

What it gives up: a stand-in variable for its tests, since a test of the project's submit hands fakes through the `ToolRunner`; and any record of the submit, since submit writes none.
