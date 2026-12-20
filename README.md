# steward-go

Every project has a steward: its own developer and continuous integration command, never shipped to its users, always built from the checkout it judges, holding what that project means by good. A steward is entrusted with something on others' behalf and answers for its condition.

```
steward verify      is this change good?
steward test        does it hold, tier by tier?
steward measure     how fast is it, on the project's named reference?
steward release     build, sign, package, publish
steward generate    write every derived file from its sources
steward describe    what this project checks and needs
steward explain     a report in plain words
steward run         any command, under the machine's shared budget
```

A steward knows its project and nothing about where it runs. A terminal, a continuous integration service and a merge queue run the same command the same way, and they meet only through the report: typed lines every runner reads the same way.

## This repository

This repository is steward's Go implementation. The contract is the steward, and it lives in nexus with the TypeScript implementation: the report format in `source/steward/contract/Report.md` and the standard commands' rules in `source/steward/contract/Commands.md`. Nexus is private, at github.com/system-inc/nexus, and pinned here as a git submodule at libraries/nexus, which CI fetches with this repository's read-only deploy key.

```
./                the Go module at the root, github.com/system-inc/steward-go
source/           the library's packages: report/, steward/, gotest/, release/, performance/, submit/, tree/, gomodule/
                  and launcher/
steward           this repository's own steward as every runner runs it
command/steward/  this repository's own steward, a module of its own built on the root module
example/          the smallest Go project built on the library, laid out as the standard lays one out, to copy whole;
                  example.go.work builds it on this tree's library, apart from go.work so its steward tool stays its own
libraries/nexus/  nexus, pinned: the contract, and the golden reports every reader of the format reads
```

A project imports the library by version, a module or a package, and keeps only its own recipes: its steps, its checks, its measurements. Building or using the module needs nothing from nexus, and `go get` never fetches a submodule.

Every package lives under source/, so its import path is `github.com/system-inc/steward-go/source/<package>`, such as `github.com/system-inc/steward-go/source/steward`. Before v0.8.0 the packages stood at the root, as `github.com/system-inc/steward-go/<package>`; a project moving to v0.8.0 adds `source/` to each import path, and every package keeps its name, so nothing else in its code changes.

The tests need the submodule checked out, which anyone can do with `git submodule update --init` (`.gitmodules` names nexus by ssh; without a GitHub key, `git -c url.https://github.com/.insteadOf=git@github.com: submodule update --init` fetches it over https): report's tests read nexus's golden reports, in `source/steward/report/tests/GoldenReports.json`, and fail naming the submodule when it isn't there. Beside them, Go keeps cases of its own as data, maintained by hand: report cases in `source/report/testdata/cases/`, holding rules the golden reports don't, and command cases in `source/steward/testdata/commands/`, each a project declared as data, run, and held to the exit, the report and the files it leaves.

## Its own steward

This repository is judged by a steward of its own, in command/steward/, built on the Go library from the checkout it judges rather than from a published version. It runs as every repository's steward runs, from the root:

```
./steward verify      gofmt, no dashes and the node version, then the build, go vet, nexus at its pin and the names
                      rule, then the race tests, the npm launcher's tests under node and the example's own verify
./steward test unit   the race tests and the npm launcher's tests alone; a package after it, as ./source/report,
                      runs that package's tests alone
./steward describe    what it checks and needs
./steward explain     a report it wrote, in plain words
```

`./steward` builds command/steward from the tree, offline with the go on PATH, into a fresh directory under `TMPDIR`, and runs the binary with every argument as given, so a runner gets the steward's own exit code and both its streams. A person runs it the same way by hand. `--report <path>` writes the report to a file, and `explain <path>` reads it back. The go.work at the root is what builds the steward on the library in the same tree, and what lets `go run ./command/steward verify` run from the root too, though `go run` turns every failing exit into 1. The library's launcher package is the check a Go project's test calls to hold its launch to the contract's Launching a steward.

## Rules of this repository

- **Names no project.** Nothing here names a project that uses it or a machine it runs on.
- **Fails closed.** A step that didn't run never reads as passed, a missing fact never reads as unchanged, and an unreadable report is no report, said why.
- **Hermetic tests.** A test reads only this repository and its own temporary directory, and opens no network. The
  few that must show what a real git or go does start the machine's own, with every setting and directory they read
  made in the test's temporary directory, and skip, saying why, on a machine without it.
- **Through a pull request.** Changes reach main only through a pull request judged by this repository's own steward, and every version is tagged only with a person's yes, since a published version is permanent.

## License

steward is licensed under either of the Apache License, Version 2.0 ([LICENSE-APACHE](LICENSE-APACHE)) or the MIT license ([LICENSE-MIT](LICENSE-MIT)), at your option.

Unless you explicitly state otherwise, any contribution you intentionally submit for inclusion in steward, as defined in the Apache-2.0 license, is dual licensed as above, without any additional terms or conditions.
