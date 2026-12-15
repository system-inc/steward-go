# submit

A project's `submit` command beside the five standard commands: the one way its pull request opens, from the author's worktree, the pull request's head being its `HEAD`. A runner judges every change before it lands, and each cycle costs minutes, so submit refuses in seconds what would waste one. It is no second judge and no standard command: it opens work for a runner and judges nothing a runner trusts, so it writes no report.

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

`Subjects` is the same `steward.SubjectRule` the project hands `steward.SubjectsFit` in its verify. The preflight holds the merge it makes to it too, so the rule reads a merge, told apart by its `Parents`, as the queue's: `Merge pull request #<n> from <branch>`, a blank line and the title. Nil leaves the subjects unchecked, and the preflight's verdict says so.

`Preflight` are the project's own `steward.Step`s of the merge's preflight, its own scans of the merge, such as a scan of its messages or a go vet of its tree. They run in the kit's Integrate run of the merge, after the kit's steps, so each reads the merge as the change (`Inputs.ChangeCommit`) and what it was merged onto as the base (`Inputs.BaseCommit`), and runs its programs through `RunTool`. A step named as one of the kit's (`NotHeldByBase`, `SubmodulesPinned`, `SubjectsFit`) or as `FirstParent` is refused, exit 2.

### Squashing, and landing through a queue of the project's own

```go
var submitDeclaration = submit.Declaration{
	Base:             "main",
	BranchPrefix:     "change/",
	Subjects:         subjectRule,
	Squash:           true,
	KeptBranchPrefix: "kept/",
	Opener:           &submit.Opener{Program: "land", Arguments: []string{"open"}},
	Fetch: &submit.Fetch{
		Refspecs: []string{
			"+refs/heads/main:refs/remotes/origin/main",
			"+refs/heads/landing/main/*:refs/remotes/origin/landing/main/*",
		},
		BaseRef:   "refs/remotes/origin/main",
		GroupRefs: []string{"refs/remotes/origin/landing/main/"},
	},
}
```

`Squash` makes every submit a squash unless `--no-squash` is given; without it, `--squash` asks for one. The command line wins either way, and both at once is refused, exit 2. A squash needs `KeptBranchPrefix`, the branch it keeps the head on being the prefix and the branch it pushes to, such as `kept/change/abc123-fix`; a squash with none declared is refused, exit 2, since the record of the head's commits would be lost.

`Opener` is the project's own tool for opening a landing, in place of `gh pr create`. It runs at the worktree's root as its `Program`, its `Arguments`, then `--commit=<the commit pushed> --branch=<the branch> --title=<title> --body=<body>`, each one argument with its value joined by `=`, so a title that opens with a dash is never read as a flag. It exits 0 once the landing is open, its last line on standard output being the landing's address or name, which submit says as its own last line; any other exit is said in the tool's words from its standard error, exit 1. A project with an opener declares no `Repository`, which is gh's alone. Nil opens a pull request with gh.

`Fetch` is what submit fetches from origin in place of GitHub's base and merge queue groups: its `Refspecs`, pruned and never recursing into a submodule. Among the refs they fetch into, the bases are `BaseRef`, the ref the base itself is fetched into, named in full, and what `GroupRefs` name, each a pattern as `git for-each-ref` reads one: a full ref, a prefix ending in a slash, or a glob. The newest base by committer date is the one the preflight merges onto; a check's `ForkPoint` is where the head leaves `BaseRef`, and a squash's parent is `BaseRef` itself. A `BaseRef` none of the `Refspecs` fetches into is refused, exit 2, since it would hold whatever an earlier fetch left. Nil fetches origin's `Base` into `refs/remotes/origin/<base>` and the queue's groups into `refs/remotes/origin/gh-readonly-queue/<base>/`, all of them bases.

## What submit does

`submit --task <id> --title <title> [--branch <name>] [--squash | --no-squash] [--dry-run]`

| Part | What it holds |
|---|---|
| Title and branch | the title ends in ` (#<task>)`, added unless it already ends in a task's; with no `--branch`, the branch is the prefix, the task and the title's words, lowered, a hyphen between each, cut at a whole word to 40 characters, and a name git refuses exits 2 |
| Clean | a worktree with a change, staged or not, a file git doesn't ignore and the head doesn't track, or a staged submodule pin is refused naming its paths, since a pull request carries commits and a check reads the working tree |
| Fetch | origin's base and the merge queue's groups on it, or the project's declared refspecs, each into its remote-tracking ref, pruned, never recursing into a submodule; a fetch git refuses is refused in git's words. A branch origin already has is refused naming it, before any check runs, unless it is what this run would push, as an earlier run whose opener failed leaves it: for a plain submit, the head itself; for a squash, a commit whose tree is the head's, whose one parent is `BaseRef`'s commit as fetched now, and whose whole message is the one this run would write of its title, with the kept branch at the head. That branch is fetched as objects alone, with no ref or `FETCH_HEAD` written, and read. When it holds, it is taken as pushed: no squash is made and nothing is pushed, the preflight and the checks read the commit there, since it is what lands, and the opener is handed it. When it doesn't, it is refused naming each condition that fails, with the commits involved, and a message under another subject against this run's title. A squash's kept branch origin already has at this same head is the record an earlier run kept before its push of the squash failed, so it is taken as kept and not pushed again; at any other commit it is refused, naming both |
| Squash | with `--squash`, or `Squash` declared: one commit whose tree is the head's and whose parent is the base itself, `BaseRef` as the fetch left it, never a group of the queue, since the squash is pushed and a group's commits are other pull requests' work. It is made by `git commit-tree` alone, so it is an object until it is pushed and the worktree, index and local branches never move. Its message is the title, a blank line, a line saying how many commits it squashes and the branch they are kept on, a blank line, and their subjects, oldest first, the first 50 and then `- and <n> more`. Its author and committer are the worktree's, as git writes them for a commit made there from its configuration, and it is signed when that configuration signs commits, since it is what lands. A head that conflicts with the base is refused naming the paths. Whether the head has taken the base is a check of trees, not of ancestry: merging the head onto the base must give the head's own tree. A head that took the base's changes by any road passes, and one missing any of them is refused, the branch having to take the base first, so a squash never undoes a change of the base's. A head that brings no commit is refused too. The squash is then the head: every check reads it, and the preflight makes its merge |
| Preflight | the first check: the head merged onto the newest by committer date of the bases the fetch left, by `git merge-tree --write-tree` and `git commit-tree`, so only objects are written and the worktree, index and refs never move. A squash is merged onto that newest base just as a head is, so the subjects held to the rule are the merge's and the squash's, which is the title. A merge that conflicts is refused naming its paths. The library's preflight kit then runs on it through `steward.Run`, as a runner's Integrate run: the merge the change, what it was merged onto the base. That is FirstParent, NotHeldByBase, SubmodulesPinned, SubjectsFit when there is a rule, and then the project's own `Preflight` steps, each reading the merge from the worktree's own git directory |
| Checks | the project's, in order after the preflight, stopping at the first that fails; each is said on a line of its own with its seconds, those after a failure `not run`, and the whole run's seconds last. One that fails exits 1 with nothing pushed |
| Green | a squash's head kept on origin first, as it is, under `KeptBranchPrefix`; then the commit the checks read pushed to the branch on origin, both never forced, and the pull request opened onto the base with `gh pr create`, or the landing opened by the project's `Opener`, its body each verdict. Its address is the last line said. `--dry-run` says what it would keep, push and open, and pushes and opens nothing |

It exits 0 once the pull request or the landing is open or a dry run's checks pass, 1 for a refusal or a check that failed, and 2 for a command line or a declaration it can't run. Every program runs through the `Environment`'s `ToolRunner`, so a test hands fakes and starts nothing.

## Moving a project's own submit onto the library

A project that already has its own submit keeps what only it knows and hands the library the rest.

What moves to the library: the options and how the title and branch are made of them, the clean worktree, the fetch and its refusal, the branch origin already has, the merge made onto the queue, the run of the checks with their verdict lines and seconds, the push, the pull request and its body, and the dry run. The project's own copies of these are deleted, with the constants that named its repository, base and branch prefix, which become its `Declaration`.

What the preflight becomes: the library's kit on the merge, in place of the project's own judge of it. A project whose own preflight checks more than the kit does (its own guards on the merge's tree, a scan of its messages, a go vet of the merge) moves that part into `Preflight`, as steps that read the merge as the change, or leaves it to its runner. Its rule for subjects moves into `Subjects` as the same rule its verify holds commits to, made to read the merge's subject as the queue writes it.

What stays the project's own: its checks, each a `Check`. Its linter on the files the change touches reads `Checking.Changed` and picks what of it the linter reads; its selection of the tests to run, and what it leaves to its runner, is a check whose note says what it left. Anything it ran around each check, such as a lower priority for its processes or a token from a shared pool, stays inside its own checks' `Run`.

What it gives up: a stand-in variable for its tests, since a test of the project's submit hands fakes through the `ToolRunner`; and any report of the submit, since submit writes none.
