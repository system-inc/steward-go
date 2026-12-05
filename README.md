# steward

Every project has a steward: its own developer and continuous integration command, never shipped to its users, always built from the checkout it judges, holding what that project means by good. A steward is entrusted with something on others' behalf and answers for its condition.

```
steward verify      is this change good?
steward measure     how fast is it, on the project's named reference?
steward release     build, sign, package, publish
steward generate    rebuild everything derived, then fail on drift
steward explain     what this project checks and needs; a record in plain words
```

A steward knows its project and nothing about where it runs. A terminal, a continuous integration service and a merge queue run the same command the same way, and they meet only through the record: typed lines every runner reads the same way.

## This repository

```
contract/        the record format (Record.md) and the standard commands' rules (Verbs.md), as a spec
conformance/     fixtures every implementation must pass: the same records in, the same verdicts and refusals out
./               the Go module at the root, github.com/system-inc/steward-go: record/, steward/, gotest/, release/,
                 performance/, submit/ and tree/
command/steward/ this repository's own steward, a module of its own built on the root module
typescript/      the npm package, @system-inc/steward
```

The contract is the steward. Each implementation speaks it, and the conformance suite holds every one of them to it with the same fixtures. A change to the contract lands with its fixtures and every implementation in the same pull request.

A project imports the library by version, a module or a package, and keeps only its own recipes: its steps, its checks, its measurements.

## Its own steward

This repository is judged by a steward of its own, in command/steward/, built on the Go library from the checkout it judges rather than from a published version. From the repository's root:

```
go run ./command/steward verify      gofmt, no dashes and the node version, then the TypeScript package's dependencies, then
                                     go vet, tsc, the fixtures' drift and the names rule, then the race tests and vitest
go run ./command/steward generate    write the conformance fixtures again, remove any no case writes, and fail on any change
go run ./command/steward explain     what it checks and needs, or a record it wrote, in plain words
```

`--record <path>` writes the record to a file, and `explain <path>` reads it back. The go.work at the root is what lets these run from there. A runner builds it first (`go build -o <scratch>/steward ./command/steward`) and runs the binary, since `go run` turns every failing exit into 1 and a runner needs the steward's own code.

## Rules of this repository

- **Names no project.** Nothing here names a project that uses it or a machine it runs on.
- **Fails closed.** A step that didn't run never reads as passed, a missing fact never reads as unchanged, and an unreadable record is no record, said why.
- **Hermetic tests.** A test reads only this repository and its own temporary directory, and starts no outside tool.
- **Through a pull request.** Changes reach main only through a pull request judged by this repository's own steward, and every version is tagged only with a person's yes, since a published version is permanent.

## License

steward is licensed under either of the Apache License, Version 2.0 ([LICENSE-APACHE](LICENSE-APACHE)) or the MIT license ([LICENSE-MIT](LICENSE-MIT)), at your option.

Unless you explicitly state otherwise, any contribution you intentionally submit for inclusion in steward, as defined in the Apache-2.0 license, is dual licensed as above, without any additional terms or conditions.
