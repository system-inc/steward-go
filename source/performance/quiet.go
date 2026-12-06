package performance

import (
	"context"
	"fmt"
	"math"
	"sync"
	"time"
)

// Sample is one reading of how busy the machine was: how many of its cores were busy, on average, across Seconds, and
// its load as the system said it when the read ended.
type Sample struct {
	BusyCores float64
	Seconds   float64
	// Load is the machine's one-minute load average when the read ended: how many threads were running or waiting
	// for a core. Busy cores stop at the machine's cores however much waits, and the load goes on past them, so it is
	// what says a machine has more to run than cores to run it. Nil when the sampler doesn't read it, which a
	// measurement never needs.
	Load *float64
}

// Sampler reads the machine once, and one read spans its own seconds: DefaultSampler's a couple of seconds, as
// iostat's report does, and LoadSampler's the minute a load average spans, read at once. A project may hand its own;
// one that hands none reads DefaultSampler, which reads the system's own files and runs no program. A read that fails
// is skipped, and a run with no read at all can't be read as quiet.
type Sampler func(sampling context.Context) (Sample, error)

// Quiet is how a run judges that its machine was quiet enough to trust a number. Holding the machine helps, and is
// never a reading: the run samples it whatever holds it.
type Quiet struct {
	// Share is the share of the machine's cores other processes may keep busy while it still reads quiet, and the
	// share its busy cores settle to before anything is taken. Zero is DefaultQuietShare.
	Share float64
	// Settle is the longest the run waits, before taking anything, for the machine's busy cores to settle under
	// Share. Zero is DefaultSettle.
	Settle time.Duration
	// Pause is how long the run waits after a read that failed before it reads again, so a sampler that fails at
	// once never spins. Zero is DefaultPause.
	Pause time.Duration
}

// The defaults of Quiet. A quarter of the cores leaves room for a machine's own housekeeping while a busy neighbour
// still reads as one. Three minutes lets a build the run made just before decay, and five seconds between failed
// reads keeps a broken sampler from spinning.
const (
	DefaultQuietShare = 0.25
	DefaultSettle     = 3 * time.Minute
	DefaultPause      = 5 * time.Second
)

// share is the quiet share, its default when unset.
func (quiet Quiet) share() float64 {
	if quiet.Share <= 0 {
		return DefaultQuietShare
	}
	return quiet.Share
}

// settle is the longest wait to settle, its default when unset.
func (quiet Quiet) settle() time.Duration {
	if quiet.Settle <= 0 {
		return DefaultSettle
	}
	return quiet.Settle
}

// pause is the wait after a failed read, its default when unset.
func (quiet Quiet) pause() time.Duration {
	if quiet.Pause <= 0 {
		return DefaultPause
	}
	return quiet.Pause
}

// Clock is the time a run reads and how it waits. Its zero value is the real clock; a test hands one of its own, so
// no test waits on the wall.
type Clock struct {
	Now func() time.Time
	// Wait waits for duration, or until waiting ends, and answers waiting's error then.
	Wait func(waiting context.Context, duration time.Duration) error
}

// now reads the clock, the real one when none is handed.
func (clock Clock) now() time.Time {
	if clock.Now == nil {
		return time.Now()
	}
	return clock.Now()
}

// wait waits on the clock, the real one when none is handed.
func (clock Clock) wait(waiting context.Context, duration time.Duration) error {
	if clock.Wait != nil {
		return clock.Wait(waiting, duration)
	}
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-waiting.Done():
		return waiting.Err()
	}
}

// read is one sample, and whether it read: a sample that failed, or says something no machine of cores could, such as
// more busy cores than it has, doesn't.
func read(sampling context.Context, sampler Sampler, cores int) (Sample, bool) {
	sample, failure := sampler(sampling)
	if failure != nil || math.IsNaN(sample.BusyCores) || math.IsInf(sample.BusyCores, 0) || sample.BusyCores < 0 ||
		sample.BusyCores > float64(cores) || math.IsNaN(sample.Seconds) || math.IsInf(sample.Seconds, 0) ||
		sample.Seconds <= 0 {
		return Sample{}, false
	}
	return sample, true
}

// settle waits for the machine's busy cores to settle at or under the quiet share of cores, reading it until one sample
// does or the quiet's settle has passed. It answers why the machine never settled, empty once it did, or the context's
// error when it ended first.
func settle(settling context.Context, sampler Sampler, cores int, quiet Quiet, clock Clock) (string, error) {
	bound := quiet.share() * float64(cores)
	started := clock.now()
	var last *Sample
	for {
		sample, took := read(settling, sampler, cores)
		if settling.Err() != nil {
			return "", settling.Err()
		}
		if took {
			last = &sample
			if sample.BusyCores <= bound {
				return "", nil
			}
		}
		waited := clock.now().Sub(started)
		if waited >= quiet.settle() {
			if last == nil {
				return fmt.Sprintf("no sample of the machine read in %s, so it can't be read as settled", waited.Round(time.Second)), nil
			}
			return fmt.Sprintf("the machine never settled before the runs: %.2f of its %d cores were still busy after %s, "+
				"where a quiet machine settles at or under %.2f", last.BusyCores, cores, waited.Round(time.Second), bound), nil
		}
		if !took {
			if failure := clock.wait(settling, quiet.pause()); failure != nil {
				return "", failure
			}
		}
	}
}

// watching is the sampler read over and over on its own goroutine while the measurement runs.
type watching struct {
	cancel  context.CancelFunc
	done    sync.WaitGroup
	mutex   sync.Mutex
	samples []Sample
}

// watch reads sampler again and again until stop, pausing after a read that failed.
func watch(parent context.Context, sampler Sampler, cores int, quiet Quiet, clock Clock) *watching {
	watched, cancel := context.WithCancel(parent)
	watcher := &watching{cancel: cancel}
	watcher.done.Go(func() {
		for watched.Err() == nil {
			sample, took := read(watched, sampler, cores)
			if took {
				// A read that answered whole is kept even when the stop came as it answered, since it covers the
				// seconds it says.
				watcher.mutex.Lock()
				watcher.samples = append(watcher.samples, sample)
				watcher.mutex.Unlock()
				continue
			}
			if watched.Err() == nil {
				// Ignored: a wait that ended early ends the loop on its next look at the context.
				_ = clock.wait(watched, quiet.pause())
			}
		}
	})
	return watcher
}

// stop ends the reads and answers every sample read whole. A read the stop cut short answers no sample, and is left
// out, since it covers less than it would say.
func (watcher *watching) stop() []Sample {
	watcher.cancel()
	watcher.done.Wait()
	watcher.mutex.Lock()
	defer watcher.mutex.Unlock()
	return watcher.samples
}

// othersCores is how many of the machine's cores other processes kept busy on average across samples: the busy
// core-seconds the samples read, less the measurement's own, ownCoreSeconds, over the samples' seconds, to two places,
// and never under none, since a sampler's whole percents can read a little under the measurement's own.
func othersCores(samples []Sample, ownCoreSeconds float64) float64 {
	busy, window := 0.0, 0.0
	for _, sample := range samples {
		busy += sample.BusyCores * sample.Seconds
		window += sample.Seconds
	}
	return math.Round(max(0, busy-ownCoreSeconds)/window*100) / 100
}

// judge is why the machine wasn't quiet while the measurement ran, empty when it was: other processes kept more than
// the quiet share of its cores busy, by the samples read across it. With no sample read, nothing is known of what ran
// beside the measurement, so it can't be read as quiet.
func judge(samples []Sample, cores int, quiet Quiet, ownCoreSeconds float64) string {
	if len(samples) == 0 {
		return "no sample of the machine read while the measurement ran, so it can't be read as quiet"
	}
	bound := quiet.share() * float64(cores)
	if others := othersCores(samples, ownCoreSeconds); others > bound {
		return fmt.Sprintf("other processes kept %.2f of its %d cores busy on average while the measurement ran, where a "+
			"quiet machine leaves them at most %.2f", others, cores, bound)
	}
	return ""
}
