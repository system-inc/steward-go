# Conformance

Fixtures every implementation of the contract must pass, byte for byte the same in every language. When two implementations disagree, the fixture in hand settles it, and when the contract and a fixture disagree, one of them is wrong and is fixed in the same pull request.

## report/

One directory per case, each a rule of contract/Report.md:

- `case.json`: what a reader is handed besides the input. `description` says the rule in a sentence. `form` is `Log` or `File`. `exit` is the steward's exit code, absent when the reader is handed none. `declaration`, when present, is the events declaration the reader is handed, from an event's name to its fields' types.
- `input.log` (a runner's log, holding frames among ordinary lines) or `input.jsonl` (a file of plain JSON lines).
- `expected.json`: the answer, as contract/Report.md's Reading section gives it:
  - `{"answer": "Read", "outcome", "notes": [{"note", "step"?}], "objects": [...]}`
  - `{"answer": "Refused", "reason", "line"?, "object"?, "field"?, "early"}`, where `early` is how many objects the reader read before it refused.

An implementation's test reads every directory, hands its reader the input with the exit and the declaration, and compares its answer with `expected.json` as JSON values. A case with no directory is no case, and a directory the test doesn't read is a test that passes too easily, so each implementation also checks that it read as many cases as there are directories.

## commands/

One directory per case, each a rule of contract/Commands.md, run against a project declared as data so every implementation builds the same one:

- `case.json`: what the steward is run with.
  - `description` says the rule in a sentence.
  - `project` is the scripted project: `name`, `toolchains`, `inputs`, `metrics`, `events` (from an event's name to its fields' types), and `commands`, from a command as a person types it (`verify`, `measure`, `release`, `generate`) to `{steps, flags: [{name, takesValue, help}], deadlineMilliseconds?}`.
  - Each step is `{name, phase, description?, does}`, `description` saying what the step does for the declaration, and `does` is a list of actions run in order, each an object of one key from a closed set. `Pass`, `Replay` (the verdict was replayed) and `WaitForDeadline` (wait until the command's deadline passes, then answer that it did) hold nothing. `Fail` (answer an error) and `Panic` hold a `message`; `Refuse`, `NotNow` and `Skip` (end the step `Skipped`, saying its `reason`, and go on to the next step) hold a `reason`. `Failure`, `Unit`, `Count`, `Finding`, `Metric`, `Event`, `Artifact` and `Baseline` write that object, holding its fields as the report spells them, the step filled in. `Landing` holds `tree` and `message`, `Generated` holds `path` and `content`, `RemoveGenerated` (remove a generated file no generator makes any more) holds `path`. `ExpectBaseline` answers an error unless the step was handed `value` as its baseline, `null` meaning none, `ExpectBase` the same of its base, and `ExpectReplay` unless it was handed `value`, `Kept` or `None`, as its replay. `SetVariable` sets `name` to `value` among the variables the steward sees, as a step setting a process variable would, so a later step's `ExpectBase` or `ExpectReplay` shows whether the inputs it was handed moved. An action whose call is refused answers that refusal, and the first action that answers an error ends the step with it. An empty `does` passes.
  - `arguments` follow the program's name, `variables` are the whole environment the steward sees, `terminal` says whether standard output is one, and `files`, each relative path to its content, are laid in a fresh working directory before the run.
- `expected.json`: what the run must leave.
  - `exit` is its exit code.
  - `report` is the reader's answer, in report/'s shape, for the report the run wrote: read from the file when `--report <path>` names one, otherwise from standard output as a log, handed the run's exit. It is `null` when the run wrote none.
  - `files` is every file in the working directory after the run, by relative path. It is present whenever the case lays files or expects any, and `{}` says the directory is empty after the run. Absent, the case doesn't compare the directory.
  - `framesOnStandardOutput` says whether any line of standard output is a frame or an end line.

An implementation's test builds the project from the script, runs the command with exactly that command line and environment, and compares. Two things belong to the machine rather than the contract, and are taken out of both sides first: every `Machine` object, whose values are read from the machine the run happens on, so an implementation may write one or not; and every `seconds` field, at any depth, since times differ from machine to machine. In `expected.json`, the text `<any>` matches any text that isn't empty, and is used only for wording the contract leaves to the implementation: an End's reason, a Finding's message for a generated file changed or removed, a Failure the implementation writes in its own words, and the description its declaration gives the steward's own `FirstParent` step. Everything else must match exactly, and each implementation checks that it ran as many cases as there are directories.

## generator/

The fixtures are written by a program, since a frame's base64 and an end line's sha256 can't be typed by hand. Each case in generator/cases.go and generator/commandcases.go builds its input and states its expected answer by hand, never by running a reader or a steward, so an implementation's mistake can't confirm itself.

```
cd conformance/generator
go run . -write    write every case under report/ and commands/
go run .           read them back, and fail on any file that differs, is missing, or no case names
```

`-output <directory>` names the directory holding report/ and commands/ in place of `..`, the one beside the generator, so a steward can write every case into a scratch directory and compare each file with the tree itself.

A change to a case is a change to cases.go, then `-write`, both in the same commit.
