# The report

Every command prints a report: typed lines that say what the steward did, in an order and a form any runner can read without knowing the project. A terminal, a continuous integration service and a merge queue all read the same lines.

The exit code is the verdict (Commands.md, Exit codes), and the report can only make it worse: a report that says a step failed, or never finished, turns a 0 into `Failed`, and nothing in a report turns a failing exit into a pass.

This file is the format, version 1. The conformance suite (`conformance/`) pins every rule here with a fixture, and a rule with no fixture is not yet part of the contract.

## Objects

The report is a sequence of JSON objects. Every object has a `type` from the closed set below, and holds exactly the fields its type lists: a field it lacks that isn't optional, a field its type doesn't list, a value of the wrong JSON type, or a value outside its closed set is refused, naming the object and the field. A reader that skipped what it didn't know could miss a failure.

Field names are camelCase. A value chosen from a closed set is PascalCase. In the field lists:

- `text` is a JSON string, bounded (Bounds).
- `line` is text on one line: it holds no control character (Unicode's `Cc`), format character (`Cf`), line separator (`Zl`) or paragraph separator (`Zp`), so no newline, carriage return, tab, zero-width character or direction override. It is bounded as every other text, 400 characters, which is at most 1,600 bytes in UTF-8. A writer puts one space in place of each run of those characters, drops a run at either end, and then shortens the line to its bound.
- `seconds` is a JSON number, zero or more, that a 64-bit float holds finite (`1e400` isn't one).
- `count` is a JSON number written with no fraction, no exponent and no minus sign, at most 9,007,199,254,740,991: `3`, never `3.0`, `3e0` or `-0`. `version` is written the same way. `load` is held as `seconds` is.
- `commit` is 40 lowercase hex digits, and `sha256` 64.
- `relative path` is text naming a file under the project's root: it doesn't start with `/` or a drive letter (`C:`), holds no `\`, and every segment between its `/`s is neither empty, `.` nor `..`.
- `file name` is text with no `/` or `\`, and isn't `.` or `..`.
- `step`, in any object but a step's own, names a step started or ended earlier in the report.
- The keys of an object-valued field (`toolchains`, an event's `fields`) are text, bounded as text.
- `?` marks a field that may be absent. Absent never means zero, passed or unchanged.

### Begin

The first object, and only there.

| field | value |
|---|---|
| `format` | `StewardReport` |
| `version` | `1` |
| `command` | `Verify`, `Measure`, `Release`, `Generate` or `Explain` |
| `project` | text: the project's own name for itself |
| `commit?` | commit: the commit the steward judged: `STEWARD_CANDIDATE` when the runner set it (Commands.md, Inputs), otherwise the checkout's `HEAD`. Absent when the steward can't read it. |

```json
{"type":"Begin","format":"StewardReport","version":1,"command":"Verify","project":"example","commit":"0123456789abcdef0123456789abcdef01234567"}
```

### Machine

At most one, before the first `StepStarted` or `StepEnded`. Every field is what the steward read from the machine, never what it was told, and a fact it couldn't read is absent, never guessed.

| field | value |
|---|---|
| `model?` | text |
| `chip?` | text |
| `cores?` | count |
| `memoryBytes?` | count |
| `os?` | text |
| `osVersion?` | text |
| `load?` | JSON number, zero or more: the one-minute load average when the command began |
| `toolchains?` | object of text to text: each toolchain's name and the version it reported |

```json
{"type":"Machine","model":"Mac16,9","chip":"Apple M4 Max","cores":16,"memoryBytes":68719476736,"os":"macOS","osVersion":"27.2","load":2.4,"toolchains":{"go":"1.27.4"}}
```

### StepStarted

| field | value |
|---|---|
| `name` | text: the project's own word for the step, unique within the report |
| `phase` | `Prepare`, `Preflight`, `Build`, `Check`, `Test`, `Measure`, `Package`, `Publish` or `Deploy` |

Steps line up across projects by phase, never by name. Steps don't nest: a `StepStarted` while another step is open is refused.

### StepEnded

| field | value |
|---|---|
| `name` | text |
| `phase` | as StepStarted's |
| `outcome` | `Passed`, `Failed`, `Skipped` or `Replayed` |
| `seconds` | seconds |
| `parts?` | array of `{name: text, seconds: seconds, beside?: true}`: the step's own pieces, `beside` when a part ran beside the one before it rather than after |
| `reason?` | line: why the step didn't run, in words for a person. Present only when `outcome` is `Skipped`, and then optional; checked right after `outcome`. |

- `Passed` and `Failed` close the open step of the same name and phase. Anything else is refused.
- `Skipped` (the step didn't run) and `Replayed` (its verdict was read from a kept verdict whose inputs all match, not run again) close the open step of the same name and phase when there is one, and otherwise stand alone, with no `StepStarted`. Their `seconds` are what deciding took.
- `Replayed` counts as passed. `Skipped` is never counted as passed: a reader showing what was judged shows a skipped step as not judged. It doesn't change the outcome by itself, since a release's `--dry-run` skips `Publish` and passes.
- A `Skipped` step's `reason` is the step's own word on why it didn't run (`this run's stage is build`). A reader shows it and never parses it.
- A step name starts at most once and ends at most once.

```json
{"type":"StepStarted","name":"Tests","phase":"Test"}
{"type":"StepEnded","name":"Tests","phase":"Test","outcome":"Passed","seconds":778.3,"parts":[{"name":"plain","seconds":512.0},{"name":"race","seconds":266.3,"beside":true}]}
{"type":"StepStarted","name":"Assemble","phase":"Package"}
{"type":"StepEnded","name":"Assemble","phase":"Package","outcome":"Skipped","seconds":0.01,"reason":"this run's stage is build"}
```

### UnitEnded

One unit of a step's work finished: a package's tests, a target's build, a generated file.

| field | value |
|---|---|
| `step` | text: a step this report started or ended |
| `name` | text |
| `outcome` | as StepEnded's |
| `seconds` | seconds |
| `why?` | text: why it ran rather than replayed, in words |
| `shard?` | `{index: count, of: count}`, `of` at least 1, and `index` from 1 to `of` |
| `slowest?` | `{name: text, seconds: seconds}`: its slowest piece |

### Count

| field | value |
|---|---|
| `name` | text |
| `value` | count |
| `step?` | text: a step of this report |

### Metric

| field | value |
|---|---|
| `name` | text: what a metric is compared by, across runs |
| `value?` | JSON number, finite; present exactly when `measured` is `Measured` |
| `unit` | text |
| `better` | `Lower` or `Higher` |
| `measured` | `Measured` (taken this run), `Unchanged` (not taken, since nothing it depends on changed against the baseline) or `NotQuiet` (not taken, since the machine wasn't quiet enough to trust a number) |

### Finding

Something a check reported about the project's own files.

| field | value |
|---|---|
| `step` | text: a step of this report |
| `file` | relative path |
| `line?` | count, from 1 |
| `column?` | count, from 1 |
| `rule` | text |
| `message` | text |

### Failure

Why a step failed, in the steward's words or the tool's.

| field | value |
|---|---|
| `step` | text: a step of this report |
| `where?` | text: the unit it failed in |
| `test?` | text |
| `file?` | relative path |
| `line?` | count, from 1 |
| `message` | text |
| `lines?` | array of text: the tool's own last lines about it |
| `rerun?` | text: the command a person runs from the project's root to see this failure alone |

### Artifact

Something the command produced to keep or publish.

| field | value |
|---|---|
| `step` | text: a step of this report |
| `name` | file name |
| `bytes` | count |
| `sha256` | sha256 |
| `where?` | text: the public address it was published to, when it was |

### Baseline

At most one. Any JSON the project wants handed back on its next run (Commands.md, Inputs). A reader keeps it and never reads inside it.

| field | value |
|---|---|
| `value` | any JSON, the object's JSON text, as the reader received it, at most 65,536 bytes, since it comes back in an environment variable (Linux holds one to 128 KiB) |

### Event

An event of the project's own.

| field | value |
|---|---|
| `name` | text, PascalCase: `[A-Z][A-Za-z0-9]{0,63}` |
| `fields` | object of at most 16 fields, each named `[a-z][A-Za-z0-9]{0,63}` and holding a String (at most 400 characters), a Number a 64-bit float holds finite, or a Boolean |

A reader handed a declaration of the project's events refuses an event the declaration doesn't name, a field it doesn't list, a field it lists that the event lacks, and a value of another type than it says. A runner takes that declaration from a source it trusts, such as its own description of the job read from the base branch, never from the `Declaration` the candidate's own steward prints, since code under judgment doesn't get to describe itself to its judge.

### Declaration

What the project checks and needs, for people and for `explain`. The second object of an `Explain` report, right after `Begin`, and in no other report.

| field | value |
|---|---|
| `commands` | object whose keys are from `Verify`, `Measure`, `Release` and `Generate` (another is `ValueNotInSet` at `commands.<key>`), each to `{steps: [{name: text, phase, description?: text}]}`, its steps in order, each with what it checks or does in words when the project says. A command the project doesn't hold is absent. |
| `toolchains` | object of text to text: each toolchain it needs and the version |
| `inputs` | array of text: each variable it reads. First the `STEWARD_*` ones it reads, in the order Commands.md's Inputs table lists them, then the project's own, in the project's order. |
| `metrics` | array of `{name: text, unit: text, better}` |
| `events` | object from an event's name to an object of at most 16 fields, each `String`, `Number` or `Boolean`, the names held to Event's grammar. At most 32 events. |

### Landing

On a `Verify` run of a `Land` event whose every step passed, the tree the runner lands in place of the candidate and its message, when the project changes what lands (a stamped file, a regenerated index). At most one, after the last step, with nothing after it but `End`.

| field | value |
|---|---|
| `tree` | 40 lowercase hex digits |
| `message` | text, bounded as a message |

The tree is chosen by the candidate's own code, so a runner holds it to what it trusts: it computes the tree's difference from the candidate itself, and lands it only when that difference touches nothing but paths it declares as stamped or generated, read from a source the candidate can't change. Any other difference refuses the landing, and the change doesn't land.

### End

The last object, and only there.

| field | value |
|---|---|
| `outcome` | `Passed`, `Failed`, `Refused`, `NotNow` or `TimedOut`, as the exit code names it (Commands.md, Exit codes) |
| `seconds` | seconds: the command's whole time |
| `reason?` | text, bounded as a message: why, in words. Present exactly when `outcome` is `Refused`, `NotNow` or `TimedOut`, since those runs judged nothing and have no `Failure` to say it; checked right after `outcome`. |

## Bounds

A writer keeps every field within its bound, shortening a longer text and saying in it that it was cut and from how long. A reader refuses a field past its bound, naming it, since a reader that trusted a size it didn't check is the one that gets surprised.

| field | at most |
|---|---|
| `message` | 4,000 characters |
| `why` | 200 characters |
| each of `lines` | 400 characters, and 30 lines |
| an Event's String field | 400 characters |
| every other text | 400 characters |
| `Failure` objects in a report | 400 |
| `Finding` objects in a report | 10,000 |
| `UnitEnded` objects in a report | 100,000 |
| a `Baseline` object's JSON text | 65,536 bytes |
| pieces of one object, on a log | 64 |

Characters are Unicode code points. The report as a whole has no bound.

## Text

A text field is text, never markup: a reader escapes it for wherever it renders. A steward writes paths relative to the project's root and puts no path on its machine (`/Users/`, `/home/`, `/private/`, `/var/`, `/opt/`, `/srv/`, `/run/`, `/tmp/`, a drive letter), no address and no credential in any text. That is the writer's floor. A reader that renders a report in public runs its own checks, as wide as its own house needs, and leaves a field that fails out, saying why, rather than show it.

## On a log: frames

On a runner's log, the report travels framed, so that a line cut short, a line from another process, or a report cut off at the end is found rather than misread.

Each object, as its JSON text in UTF-8 with no newline, is cut into pieces and printed as one frame line per piece, in order:

```
steward-report: <object> <piece>/<pieces> <base64 of the piece>
```

- `<object>` counts the report's objects from 1, `<piece>` counts the object's pieces from 1, and `<pieces>` is how many it has, the same in every frame of the object. Each is decimal, 1 or more, with no leading zero, and `<piece>` is at most `<pieces>`.
- The base64 is standard, with padding, never empty, and decodes strictly: padding bits are zero. Nothing follows it on the line.
- A line ends at `\n`. A `\r` before it is part of the line, so a frame ending `\r` doesn't parse.
- Each frame line, from `steward-report:` to the end of its base64, is at most 16,384 bytes, under every runner's line cut found so far (32 KiB on one, 48 KiB on another).
- At most 64 pieces an object, so a reader never holds one object without end.
- A reader may read an object as soon as its last piece arrives, so a runner can tell people about a `Failure` while the steward is still running.

The report closes with one line:

```
steward-report-end: <objects> <sha256>
```

where the sha256, in lowercase hex, is of the whole report: every object's JSON text, each followed by `\n`, in order. A reader keeps a report only when every object arrived whole and in order, the count agrees and the sha256 agrees. Otherwise there is no report, and the reader says why (Reading).

Any other line is the steward's ordinary output, for people, and a reader passes over it. A frame is found only at the start of a line. The one exception is a line starting `steward-record:` or `steward-record-end:`, prefixes this contract doesn't speak: it is refused by name (Reading), never passed over.

**What an object read early may do.** Until the end line arrives and the whole report checks, nothing it holds is proven. So an object read early drives only what can be taken back: a notice to people, such as a comment edited in place. It never drives a landing, a publish, a verdict, a kept report or a page. When the report then reads as none, the reader revises every notice it drove to say the report didn't read, and why.

**A forged frame fails closed.** Anything that writes to the steward's standard output can print a line that looks like a frame: a test, a tool. A frame out of the expected order, a second `Begin`, an object number repeated or a second end line makes the report none (Reading), never a report that skipped the stray line. On a run that would land a change, a report that reads as none is a refusal.

## In a file

Written to a file (`--report <path>`, Commands.md), the report is its objects' JSON text, each followed by `\n`, with no frames and no end line. A reader reads it line by line, one object a line. A blank line is `NotJson`, and a last line without its `\n` is read as if it had one.

## Reading

A reader answers in one of two ways, so that every implementation can be held to the same answer.

### Refused

There is no report, and the outcome is `Failed`. The answer names one reason from the table below, where it found it, and `early`: how many objects it read before the refusal, which a runner may already have told people about.

- A reason about frames names the log's line, counting from 1, except `EndLineMissing`, which names none.
- A reason about an object names the object's number, counting from 1, and, when the reason is about one field, that field as a path of keys and array indices joined by dots (`parts.0.seconds`). Shape reasons other than `NotJson` always name their field, and `TypeUnknown` names `type`, whether `type` is absent, not a string or not in the set. Of the place reasons, `StepNotStarted` and `StepRepeated` name `name`, `StepUnknown` names `step`, and `EventUndeclared` names `name` or the field under `fields`. `FirstNotBegin`, `ObjectMisplaced`, `StepOverlaps`, and a `FieldPastBound` for too many objects of a type, name none.
- A report with no objects at all, an empty file or a log whose end line counts 0, is refused `FirstNotBegin`, naming no object.
- Five names this contract spells another way are refused by name: the prefixes `steward-record:` and `steward-record-end:`, the format `StewardRecord`, and the fields `Begin.verb` and `Declaration.verbs`. The reason and place are the table's, and the reader says the name in words as well, for people; the words are no part of the answer.

A reader stops at the first reason it meets, reading in order:

1. **Each line of a log,** in order: its length (`LineTooLong`), its grammar (`FrameMalformed`, which takes in a `<pieces>` that differs from the object's first frame), its order (`PieceMissing`, `PieceOutOfOrder`, `EndLineRepeated`), then, on an object's first frame, its pieces (`ObjectTooLarge`). Once the end line has arrived, any later frame or end line is `EndLineRepeated`. The end line's count, then its sha256, are checked when it arrives. An object is checked as soon as its last piece arrives, before any later line.
2. **Each object's shape:** `NotJson` (which takes in a duplicate key, invalid UTF-8 and a lone surrogate), then `TypeUnknown`, then each field the type lists, in the order its table lists them, checked for `FieldMissing`, `FieldWrongType`, `ValueNotInSet` and `FieldPastBound` in that order. A field whose presence depends on another (`Metric.value` on `measured`, `StepEnded.reason` and `End.reason` on `outcome`) is checked right after the field it depends on. A field's own type and count bound are checked before the values it holds, and those values are checked the same way, in the order the field holds them, so the first that fails is named. Then every field the type doesn't list, in the order the object's text holds them, is `FieldUnknown`. `Begin`'s `format` and then `version` are checked before its other fields: absent is `FieldMissing`, the wrong JSON type `FieldWrongType`, and a value of the right type that isn't known `VersionUnknown`. `Begin.verb` is checked just before `command`, and `Declaration.verbs` just before `commands`, each `FieldUnknown` at its own name, so a report holding one is told that name rather than that `command` or `commands` is missing.
3. **Each object's place,** in the order of the table below.

| reason | when |
|---|---|
| `LineTooLong` | a frame line past 16,384 bytes |
| `FrameMalformed` | a line starting `steward-report:` or `steward-report-end:` that doesn't parse as its grammar, or whose base64 doesn't decode strictly, or any line starting `steward-record:` or `steward-record-end:` |
| `PieceMissing` | a frame for another object, or the end line, came before an object's last piece |
| `PieceOutOfOrder` | a frame for an object or piece other than the next one expected |
| `EndLineRepeated` | a second end line, or a frame after the end line |
| `ObjectTooLarge` | an object's first frame says more than 64 pieces |
| `EndLineMissing` | the log ended with no end line |
| `CountDisagrees` | the end line's count isn't the number of objects read |
| `HashDisagrees` | the end line's sha256 isn't the whole report's |
| `NotJson` | an object's text isn't one JSON object |
| `TypeUnknown` | a `type` outside the closed set |
| `VersionUnknown` | `Begin.format` isn't `StewardReport` (`StewardRecord` is refused by name), or `Begin.version` isn't a version the reader knows |
| `FieldMissing` | a field the type requires is absent, or one it requires on a condition that holds (a `Metric`'s `value` when `Measured`, an `End`'s `reason` when it judged nothing) |
| `FieldWrongType` | a value of another JSON type than its field takes, a `count` written with a fraction or an exponent among them |
| `ValueNotInSet` | a value outside its field's closed set or grammar, a `line` holding a character a line may not among them |
| `FieldPastBound` | a value past its bound, or a type's objects past their count |
| `FieldUnknown` | a field the type doesn't list, or one it lists on a condition that doesn't hold (a `reason` on a step that wasn't `Skipped`), `Begin.verb` and `Declaration.verbs` among them |
| `FirstNotBegin` | the first object isn't `Begin`, `Begin` appears again, or the report has no objects |
| `ObjectMisplaced` | an object where its type may not be: a second `Machine`, `Baseline` or `Landing`; `Machine` after a step; an `Explain` report whose second object isn't `Declaration`, or a `Declaration` anywhere else; a `Landing` in a report whose command isn't `Verify`, or with a step open, or after a step that ended `Failed` or `Skipped`; anything after a `Landing` but `End`; anything after `End` |
| `StepOverlaps` | a `StepStarted` while another step is open |
| `StepNotStarted` | a `Passed` or `Failed` `StepEnded` with no open step of its name and phase |
| `StepRepeated` | a step name started twice, or ended twice, or a `Skipped` or `Replayed` end for a name started before and not open under the same phase |
| `StepUnknown` | a `step` field naming no step started or ended before it |
| `EventUndeclared` | an Event the declaration the reader was handed doesn't allow: a name it doesn't declare, a field it doesn't list, a field it lists that the event lacks, a value of another type |

### Read

The answer holds the objects in order, the outcome, and the notes that changed or explain it.

The outcome starts as the exit code's (Commands.md, Exit codes), or `Failed` for an exit outside that table. Handed no exit code, as when a person hands a file to `explain`, it starts as `End.outcome`, or `Failed` when there's no `End`.

Then each row of this table is applied in order. A note about a step names the step, one note a step, in the order the steps first appeared. A row whose outcome is `Failed` changes a `Passed` to `Failed` and leaves `Failed`, `Refused`, `NotNow` and `TimedOut` as they are, so a note only ever makes the outcome worse.

| note | when | outcome |
|---|---|---|
| `EndMissing` | the report has no `End` (in a file, or when the steward died before writing it) | `Failed` |
| `StepNeverEnded` | a step started and never ended | `Failed` |
| `FailureNotSaid` | a step ended `Failed` and no `Failure` anywhere in the report names it | unchanged |
| `ExitUnknown` | an exit code outside Commands.md's table | `Failed` |
| `ReportSaysFailed` | the outcome so far is `Passed`, and a step ended `Failed` or the report's `End` says another outcome than `Passed` | `Failed` |
| `EndDisagreesWithExit` | the exit is in Commands.md's table, the report has an `End`, and its outcome isn't the exit's | unchanged |
