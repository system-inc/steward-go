# performance

A project's `steward measure` over the report's `Metric` and `Baseline`. The project says what it measures, in groups, and takes the numbers; the package waits for a quiet machine, judges it, turns the rounds into a median and a range, compares them with the last run's, carries what wasn't taken, and writes the report.

## Declaring a measurement

```go
var measured = performance.Declaration{
	Reference: "bench",
	Groups: []performance.GroupDeclaration{
		{Name: "build", Metrics: []performance.MetricDeclaration{
			{DeclaredMetric: report.DeclaredMetric{Name: "build.cold", Unit: "ms", Better: report.BetterLower},
				Bound: &performance.Bound{Relative: 0.25}},
			{DeclaredMetric: report.DeclaredMetric{Name: "build.warm", Unit: "ms", Better: report.BetterLower}},
		}},
	},
}

project.Metrics = append(project.Metrics, measured.Metrics()...)
project.Measure = &steward.Command{Steps: []steward.Step{{Name: "Measure", Phase: report.PhaseMeasure,
	Run: func(stepContext *steward.Context) error {
		return measured.Measure(stepContext, performance.Measurement{
			Commit:  commit,
			Machine: performance.Machine{Name: "bench", Chip: chip, Cores: cores},
			Take:    take,
		})
	}}}}
```

`Take` runs the project's own rounds and answers each group's values, one a round, the keys it was taken with (`With`: a toolchain's version, how the program was built, what it checked), its rounds, and the core-seconds its own runs used. How busy the machine is, the package reads itself: with no `Sampler` handed, `DefaultSampler` reads the machine's own files, and a project with a better source hands its own `Sampler`, which reads how many of the machine's cores are busy over a couple of seconds. `Unchanged` names groups the project knows changed nothing against the baseline, which it reads with `Read`, often by a group's `Subject`, such as the digest of the program measured.

## The rules

| Rule | What it holds |
|---|---|
| Spread | every metric is its rounds' median, the mean of the middle two for an even count, with their least and most, in its own unit |
| Moved | a metric moved only when its new range is wholly above or below the old one and its median moved past its floor: the larger of `Relative`, a share of the old median (2% unless set), and `Absolute`, in the metric's unit (0 unless set). Both at zero is the ranges alone. An end shared is level |
| Groups | every group carries its own keys: the machine, `With` and its rounds. A difference in any leaves its metrics measured and not compared, and the note says which keys differ. Numbers from another machine are compared with none of this run's. A baseline of another schema is compared with nothing |
| Bound | a metric that moved the wrong way past its bound, the larger of its share and its amount, fails the step with a `Failure` naming the metric and both numbers. A bound is read only of a metric that moved, so a number that reads level never fails |
| Carry | a group not taken this run keeps its last numbers in the Baseline, with the commit, machine, keys and rounds they were taken with, marked `carried` NotQuiet or Unchanged, and the next run compares against them. The report never says a carried number is as this run's: its `Metric` says NotQuiet or Unchanged, with no value |
| Quiet | before anything is taken the run waits, three minutes at most, for the machine's busy cores to settle at or under a quarter of its cores, and it samples them across the runs. A machine that never settles, or whose other processes kept more than the share busy while the runs ran (the busy core-seconds sampled less the runs' own), is NotQuiet: nothing taken is kept, and the run ends NotNow, exit 75. A machine nothing was read of is never quiet, since holding it is a claim and not a reading. A read that fails waits five seconds before the next |
| Reference | a declaration that names its machine refuses a run on any other, exit 2 |
| Storage | the Baseline alone, JSON, kept by the runner and handed back in `STEWARD_PREVIOUS_BASELINE`. No file is written to the tree, and no comment is read: a Baseline is JSON as Report.md holds it |

The note, how the run compared, is printed on the step's output and kept in the Baseline beside the numbers.

## The default sampler

`DefaultSampler` reads files the system keeps and runs no program. A test hands recorded files through `Measurement.Files`, so no test reads the machine it runs on.

| System | What it reads |
|---|---|
| linux | `/proc/stat`, twice, `DefaultInterval` (two seconds) apart. Its cores are the CPU lines it lists, as a machine's logical CPUs. Busy is the whole machine's ticks across the interval less those spent idle or waiting on a disk, over all of them, of those cores. The guest states are already in user and nice, so they aren't counted twice. After the second read, `/proc/loadavg`'s one-minute load is the sample's `Load`, left out when it can't be read: a measurement judges by busy cores alone, and a go test's budgets judge by the load, which goes on past the cores where busy cores stop |
| darwin | nothing. darwin keeps its CPU ticks behind Mach's `host_processor_info`, which the standard library doesn't reach, and the load average sysctl gives lags what runs by about a minute, too slow to judge a measurement by. A project measuring on darwin hands its own `Sampler`, such as an `iostat` read |
| any other | nothing |

`LoadSampler` reads the load alone, for a judge of the load such as a go test's budgets: on linux `/proc/loadavg`, and on darwin the sysctl `vm.loadavg`, a `struct loadavg` read through the standard library's `syscall.Sysctl`, its first fixed-point load over its scale. Each read waits `DefaultInterval` first. It reads no busy cores, so each sample's `BusyCores` is NaN, which a measurement refuses as no read: handed to a measurement, it never reads a machine as quiet.

On a system it can't read, or when `/proc/stat` is missing, doesn't parse, or lists other cores than the machine measured says, the run is refused, exit 2, saying why. It is never read as quiet.

Its thresholds are the quiet's defaults: a quarter of the cores, three minutes to settle, five seconds after a read that failed, and a read over two seconds. A project on schema 4 judged its machine by these same values, so moving to this sampler moves none of its numbers.

## Schema 5

```json
{
	"schema": 5,
	"commit": "<the commit this run measured>",
	"note": "build against 1a2b3c4: build.cold worse by 30 ms, 25%, ranges apart (150 ms, was 120 ms)",
	"groups": [
		{
			"name": "build",
			"commit": "<the commit these numbers were taken at>",
			"machine": {"name": "bench", "chip": "Test Chip 1", "cores": 8},
			"subject": "<what was measured, never compared>",
			"with": {"go": "go1.27.4"},
			"rounds": 3,
			"metrics": [
				{"name": "build.cold", "unit": "ms", "better": "Lower", "spread": {"median": 150, "minimum": 146, "maximum": 155}}
			]
		}
	]
}
```

A group carried from an earlier run also says `"carried": "NotQuiet"` or `"carried": "Unchanged"`, and its `commit` is the one its numbers were taken at. `carried` and `subject` are left out when they are empty. `Read` refuses a key it doesn't know and a field out of shape, and reads a Baseline of another schema as none, so a key another schema names otherwise is never read as a zero.

## Moving to schema 5

A Baseline of an older schema reads as none, so the first schema 5 run of either project below compares nothing and says so, and every run after it compares as above.

### A project on schema 4

- The record moves from the project's own handed-back variable to the `Baseline` object and `STEWARD_PREVIOUS_BASELINE`. The runner keeps it, so the project's own keeping, its base64 variable and its printed lines go.
- Each row becomes a group: cold at the root, cold at the reference, warm at the root, and the timeline's areas, with rounds 1. Each row's wall, user and system times become metrics in milliseconds, `Lower` better.
- The keys move into each group's `With`: how the binary was built, the Go that built it, the reference's tag and commit, and what the row checked (its files walked and findings), so a row that checked otherwise is measured and not compared, as schema 4 said of it.
- The binary's digest becomes each group's `Subject`. A build whose digest matches the baseline's names every group `Unchanged`, in place of the skipped record.
- `machine.cpu` becomes `machine.chip`. `loadBefore`, `loadAfter`, `othersCores`, `unsampled`, `unsettled` and `heldQuiet` go: the project hands its CPU sample as the `Sampler` and its runs' user and system time as `OwnCoreSeconds`, and the package judges. A run with no sample read is no longer judged by its load: it is NotQuiet.
- A busy machine's run keeps no numbers, as before, and now carries the last real ones, so the next integration compares against them rather than against nothing.
- `parent`, `measuredAt`, `measured`, `skipped`, `against` and the timing phases leave the Baseline. What a person reads of a run's phases stays on its own output.
- Ranges alone decided a move in schema 4. To keep that, declare `Floor: &performance.Floor{}`; to take the default, leave it out.

### A project on schema 2

- The file in the tree goes, with its header comments: the Baseline is the series, kept by the runner, and nothing that builds or tests ever read the file. `measuredCommit` becomes each group's `commit`, and `unmeasured` with its reason becomes a carried group, NotQuiet when the machine wasn't quiet and Unchanged when the project names it so.
- `machine.cpu` becomes `machine.chip`. `loadBefore`, `loadAfter` and `heldQuiet`, with the flag that set it, go: the project hands a `Sampler`, and the package judges.
- The compile half becomes a group, its programs' warm builds and front ends its metrics, such as `compile.<program>.warmBuild`, with the compiler's version and the C compiler's in `With` and its rounds as the group's. The one cold build, taken once, is a group of its own with rounds 1.
- The execute half becomes a group per program, so a program judged on another measure is stopped alone, as schema 2 stops it: its judge, the compiler's and the C compiler's versions and Node's version in `With`, and native's judged spread a metric. Node's numbers, the ratio and peak memory are metrics of their own if the project keeps them, and are never keys.
- Lines, C lines and the clang and phase medians are context, not keys: metrics of their own with a value each round, or left out.
- Schema 2's floor, two percent and never under 5 ms, is `Floor: &performance.Floor{Relative: 0.02, Absolute: 5}`.
- A program new or gone is named, as before.
