# The commands

A steward is a project's own command for its own work, never shipped to its users, always built from the checkout it judges. It answers five questions, the same way in every project and every language:

```
steward verify      is this change good?
steward measure     how fast is it, on the project's named reference?
steward release     build, sign, package, publish
steward generate    rebuild everything derived, then fail on drift
steward explain     what this project checks and needs; a report in plain words
```

A steward knows its project and nothing about where it runs. A terminal, a continuous integration service and a merge queue run the same command with the same arguments and read the same report (Report.md). How it is spelled is the project's: `go run ./command/steward verify` by hand in a Go module, `pnpm steward verify` in a TypeScript package. What it does is this contract. A runner needs the exit code as the steward gave it (Exit codes), and `go run` turns every failing exit into 1, so a runner of a Go steward builds it from the checkout and runs the binary, and any spelling a runner uses must hand the code through unchanged.

## Every command

### Arguments

Run with no arguments, a command does its whole job. A project may add flags of its own to a command (verify's quick tier, say), and none of them may be needed to do the whole job. Every command takes:

- `--report <destination>`: where the report goes. `Log` prints it framed on standard output (Report.md, On a log). A path writes it as plain JSON lines to that file, replacing it. With no `--report`, the report is printed framed when standard output isn't a terminal, and kept back when it is, so a runner always gets it and a person's terminal isn't filled with frames.
- `--help`: what the command does, its steps in the order they run with each one's description (Report.md, Declaration), and every flag it takes, then exit 0, running nothing and writing no report. Given with no command (`steward --help`), it says each command the project holds, the same way.

An argument the command doesn't know, a command the project doesn't hold, and a flag that takes a value given none (`--report` alone) are refused (exit 2), naming them, never ignored or defaulted. Beside `--help` they are refused the same way, since help that passed over an argument would tell a person it was taken.

### Inputs

A runner hands a steward what it knows through these variables, and through nothing else. Each is optional; a steward reads only what its command needs, and says in its declaration (explain) which it reads.

| variable | holds |
|---|---|
| `STEWARD_EVENT` | why it runs: `Land` (judge a candidate before it lands), `Fill` (judge the base itself, to warm what's kept), `Push` (after a change landed), `Ask` (asked by hand). Absent means `Ask`. |
| `STEWARD_CANDIDATE` | the full commit to judge, when it isn't the checkout's own `HEAD`: a merge the runner made, laid beside the checkout. |
| `STEWARD_BASE` | the full commit the candidate is judged against: the base's tip the runner laid the candidate onto. The runner sets it from the merge it laid, never from anything in the candidate's tree. Absent means there is no base, and a step that needs one refuses, naming it, rather than guess one such as `HEAD^`. On `Land` it is the commit the candidate's first parent must be (verify). |
| `STEWARD_HISTORY` | a directory holding a git repository with the candidate's history, read only. |
| `STEWARD_TASK` | the task the change finishes, for a landing's message. |
| `STEWARD_BASELINE` | base64 of the JSON the last `Baseline` object held (Report.md), from the run that last landed on the base. Empty means there's none, and a steward says so rather than comparing with nothing. What it holds is read as Report.md reads JSON: one value, valid UTF-8, no key twice in an object and no lone surrogate, so anything else is refused, naming the variable. |
| `STEWARD_CACHE` | a directory the steward may keep across runs on this machine. Absent means nothing is kept, and the run is as correct, only slower. |
| `STEWARD_REPLAY` | whether a step may replay what was kept: `Kept`, and a step may replay what a landed or base run kept, or `None`, and nothing kept is read: no verdict is replayed, `STEWARD_CACHE` is not read, and every unit runs. Absent means `Kept`. Under `None` a run still writes as its event's rule below says: a `Push` refreshes the kept cache from a cold run, an `Ask` keeps nothing, and a `Land` writes only its layer. |

A steward reads every input once, as it starts, before any step runs, and nothing a step does later moves what it read.

**A candidate's writes are kept only if it lands.** On `Land` and `Ask` the steward is built from the code it judges, so it is untrusted there, and what it writes must not reach a later run unless that code becomes the base's own. So:

- On `Land`, `STEWARD_CACHE` is a layer over the kept cache. The runner keeps the layer only when the candidate lands: when the base, read by the runner from where the base lives and never from the job's word, is exactly the commit the run judged. A run that went red, was abandoned, or judged a commit other than the one that landed has its layer dropped. When two runs judged the one commit that landed, one layer is kept and the other dropped, said in words, and layers never merge. A layer not kept within 24 hours of its run is gone.
- On `Ask`, `STEWARD_CACHE` is a copy that dies with the run.
- On `Fill` and `Push`, which run code the base already holds, the steward writes the kept cache itself.

A steward expects nothing it writes to be there next time, and is as correct on an empty cache as on a warm one. The same rule holds for any store a later run reads a verdict from: a verdict replayed is one a landed or base run kept, never one a candidate wrote.

A variable that is set but can't be read as its grammar says (an event outside the set, a commit that isn't 40 hex, a baseline that isn't base64 JSON, a directory that isn't one, a replay other than `Kept` or `None`) is refused (exit 2), naming it. It is never read as unset. A project's own facts (a toolchain's root, a laid dependency set) come in variables the project names itself, declared the same way.

### Exit codes

| code | outcome | means |
|---|---|---|
| 0 | `Passed` | the command did its whole job and the project is good by it |
| 1 | `Failed` | the command ran and the project is not good by it: a step failed, a measurement regressed past its bound, generated files drifted, a publish failed |
| 2 | `Refused` | the command didn't judge anything: an argument or input it couldn't read, a toolchain it needs isn't there. It says why in words. |
| 75 | `NotNow` | the machine can't run it now (held, not quiet), and the same run may pass later. sysexits' `EX_TEMPFAIL`. |
| 124 | `TimedOut` | the command's own deadline passed. coreutils timeout's code. |

Only 0 is good. Every other code, including one not listed here, reads as not good. The report's `End.outcome` names the same outcome as the exit; where they disagree, the exit wins and the reader says so.

### When a run judges nothing

A run that is refused, held for later or out of time still writes its report, so a runner reads why rather than guessing from silence: `Begin` (and, for `explain`, its `Declaration`), the steps as far as they went, and `End` with its outcome and its `reason` (Report.md, End). Only a command line naming no command, or a command no steward has, writes no report, since `Begin` needs a command; it says why on standard error and exits 2. `--help` given alone names no command and is no refusal: it says the commands and exits 0 (Arguments).

- **Refused before any step:** an argument, an input, or the project's own declaration that doesn't read. No step runs.
- **A step refuses or says not now:** that step judged nothing, so it is recorded `Skipped`, every later step is `Skipped`, and the run ends `Refused` (2) or `NotNow` (75).
- **A step skips itself:** a step may say it doesn't belong to this run, such as a release's `Assemble` on a machine whose stage is the build. It is recorded `Skipped` with its `reason` (Report.md, StepEnded), and the next step runs. A skip judged nothing either, so a run in which no step of the project's own passed or replayed, every one of them skipped by whatever skipped it, ends `Refused` (2), its `End.reason` saying nothing was judged. A run that judged nothing never reads green. The steward's own `FirstParent` step doesn't count, since it judges where the candidate sits, never the project.
- **The deadline passes:** the step running then is recorded `Failed` with a `Failure` naming the deadline, every later step `Skipped`, and the run ends `TimedOut` (124).
- **A step panics or crashes the steward's own code:** that step is `Failed`, with a `Failure` holding what the crash said, never a report cut off with no `End`.

### Fail closed

- A step that didn't run is `Skipped`, never `Passed`. A skipped step is recorded with its `StepEnded`, so the report shows what wasn't judged.
- A fact the steward couldn't read is absent, never a default. A measurement not taken is `Unchanged` or `NotQuiet`, said, never last time's number.
- A step whose verdict is replayed from a kept one names it `Replayed`, and replays only when every input the verdict depends on is the same. With `STEWARD_REPLAY` set to `None` nothing kept may be read, so a step that names its verdict `Replayed` there fails, and so does a unit it names `Replayed`.
- A step that writes a `Failure` ends `Failed`, whatever it returns, since a `Failure` says why a step failed and a report never says that of a step it shows as passed.
- A report that doesn't read whole is no report, and the reader says why.

### Steps and their order

A command's work is a sequence of steps, each with its project's own name and a phase from the closed set (Report.md, StepStarted). Steps run in phase order, `Prepare`, `Preflight`, `Build`, `Check`, `Test`, `Measure`, `Package`, `Publish`, `Deploy`, skipping phases a command doesn't use. Within a phase the project orders its own steps.

**Fail fast.** The first failed step ends the command. Every step after it is recorded `Skipped`. The cheapest refusals go first (`Preflight`), so a change that can't pass learns it in seconds.

**Measure last.** Measurement runs after every step that judges the change (`Preflight`, `Build`, `Check`, `Test`) has passed, never before, so a red run pays nothing for a number it doesn't need, and a number is only ever taken of a change that is otherwise good. Phase order gives this: `Package`, `Publish` and `Deploy` come after `Measure` because they ship what was already judged, not because they judge it.

### Output

Standard output carries one line per step as it ends, its name, outcome and seconds, then the report's frames when they go to the log. Those lines are for people and have no grammar a reader may depend on; the report is what's read. A line a step left unfinished is ended before a frame is printed, so a frame always starts its own line. Standard error carries what the step's tools said, so a person reading the log sees why. Every text a steward prints holds paths relative to the project's root, never the machine's own paths.

## The five

### verify

Is this change good? Judges the checkout, or `STEWARD_CANDIDATE` when it's set, through every step the project names: `Preflight`, `Build`, `Check`, `Test`, and `Measure` last, where the project measures on verify. Prints `UnitEnded` for each unit a step ran or replayed, `Finding` for what a check reported, and a `Failure` before every failed step.

On a `Land` event whose every step passed, it may print one `Landing` object: the tree to land in place of the candidate and its message, when the project changes what lands. A step asks for it, and it is printed after the last step, only once every step passed. A run that asked for a landing in which a step was skipped prints none and ends `Failed` (1), saying why, since the runner would otherwise land the candidate without the tree its project asked for. Asked for on any other event, the landing is an error to the step that asked, and a step that returns that error fails. It commits and pushes nothing itself.

On a `Fill` event it judges the base as it would a candidate, keeps what it warms in `STEWARD_CACHE`, measures nothing and prints no `Landing`.

On a `Land` event with `STEWARD_BASE` set, the first parent check is a must. The steward runs a step of its own, `FirstParent` in `Preflight`, ahead of the project's own `Preflight` steps and after any `Prepare` step, as phase order says. It reads the candidate (`STEWARD_CANDIDATE`, or the checkout's `HEAD` when that is unset) from git's own files, in `STEWARD_HISTORY`'s repository or the checkout's own when that is unset, and passes when the candidate's first parent is `STEWARD_BASE`. When it isn't, the step fails with a `Failure` naming both commits (exit 1), so a tree laid on anything but the base is never judged as though it were the merge. A candidate it can't read is a refusal (2) that says why, never a pass. On any other event, or with no base, the step doesn't exist. Every command that runs steps holds it the same way, since any of them may run on `Land`, so the declaration names `FirstParent` first in `Preflight` of each, with a description in the steward's own words, and a project may not give a step of its own that name.

### measure

How fast is it? Measures the project on its named reference: a machine and a commit the project names, so numbers compare across runs. Runs only on a quiet machine, and exits 75 when it can't get one. Prints a `Metric` for each measurement and one `Baseline` holding what the next run compares against. The project compares each metric by name against what its own last `Baseline` held, handed back in `STEWARD_BASELINE`, since only the project knows what it kept there. A change past a bound the project keeps fails the run, with a `Failure` naming the metric and both numbers.

### release

Build, sign, package, publish. Its steps are `Build`, `Package` and `Publish`, after the project's own `Preflight`, and it prints an `Artifact` for each thing it makes, with its sha256, and for each thing it publishes, with where. Publishing can't be taken back, so release refuses (exit 2) before any step unless `--version <version>` names the version it publishes. How a version names its commit (a tag, a manifest) is the project's, so checking that the commit judged is the one that version names is the project's own `Preflight` step, which fails the release when it isn't. `--dry-run` does every step but `Publish`, recorded `Skipped`, and still needs `--version`, since what it packages is named by the version.

### generate

Rebuild everything derived from the project's sources, then fail on drift. Writes every generated file in place and removes every generated file the generators no longer make, prints a `Finding` (rule `Generated`) for each file whose bytes changed or that was removed, and exits 1 if any did, 0 if none did. A stale generated file left in place would read as one the generators still make, so it counts as drift like a changed one. A drift fails no step, so every generator still runs and the tree is left whole; the run ends `Failed` on its findings alone. Run by hand, it fixes the tree and says what to commit. Run by a runner on a clean checkout, a drift fails the change.

### explain

What does this project check, and what does it need? With no argument, prints the project's declaration: the commands it holds, each command's steps with their phases and descriptions, the toolchains and versions it needs, the inputs it reads, the metrics it measures and the events it declares. Its report holds one `Declaration` object (Report.md), right after `Begin`. The declaration is for people and for `explain`: a runner that checks a candidate's events takes their declaration from its own trusted description of the job, never from the candidate's steward.

With a report as its argument (a file, or a log holding frames), it reads the report by this contract and says it in plain words: what ran, what failed and why, what was measured, and the command that reruns each failure locally where the report names one. It exits 0 when the report reads whole and 2 when it doesn't, saying why.

## Versions

This is contract version 1. A change to it lands with its fixtures in `conformance/` and every implementation in the same pull request. A change a reader of version 1 would misread raises the version, and a reader refuses a version it doesn't know.
