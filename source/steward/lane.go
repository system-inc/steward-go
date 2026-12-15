package steward

import (
	"fmt"
	"io"
	"sync"

	"github.com/system-inc/steward-go/source/report"
)

// laneTextBound is how many bytes a step running alongside others may say on standard output and standard error
// together while it waits for its turn. Past it the rest is dropped, and one line at its turn says how many bytes
// were, so a tool that never stops talking can't take the machine's memory while its step waits.
const laneTextBound = 64 << 20

// laneStream is where a held entry goes at its step's turn: the report, standard output or standard error.
type laneStream int

const (
	laneReport laneStream = iota
	laneOutput
	laneError
)

// laneEntry is one thing a step running alongside others wrote: a report object, or bytes said on one stream.
type laneEntry struct {
	stream laneStream
	object report.Object
	text   []byte
	// undo takes back what the step did beside writing the object, such as an artifact's file, when the report refuses
	// the object at its turn, nil when there is nothing to take back.
	undo func() error
}

// stepLane holds what a step running alongside others writes, its report objects and what it and its tools say, in
// the order written, until its turn: once it has ended and every step declared before it has been written. The report
// then holds each step whole, one after another in declared order, as it would had they run one at a time, so a reader
// never sees two steps open at once (libraries/nexus/source/steward/contract/Commands.md, Fail fast). Its methods are
// safe to call from several goroutines, as a step's own work running side by side may.
type stepLane struct {
	mutex     sync.Mutex
	entries   []laneEntry
	textBytes int
	dropped   int
	// closed is true once the step has ended, after which nothing more is held: a goroutine the step left running
	// writes nothing after its step's end, as it couldn't on a run of one step at a time.
	closed bool
}

// hold keeps one report object for the step's turn, with what undo takes back should the report refuse it there, nil
// for nothing. A closed lane holds nothing more, and answers ErrStepEnded.
func (lane *stepLane) hold(object report.Object, undo func() error) error {
	lane.mutex.Lock()
	defer lane.mutex.Unlock()
	if lane.closed {
		return ErrStepEnded
	}
	lane.entries = append(lane.entries, laneEntry{stream: laneReport, object: object, undo: undo})
	return nil
}

// say keeps bytes said on stream for the step's turn, a copy of them, within laneTextBound.
func (lane *stepLane) say(stream laneStream, text []byte) {
	lane.mutex.Lock()
	defer lane.mutex.Unlock()
	if lane.closed || len(text) == 0 {
		return
	}
	room := laneTextBound - lane.textBytes
	if len(text) > room {
		lane.dropped += len(text) - max(room, 0)
		text = text[:max(room, 0)]
	}
	if len(text) == 0 {
		return
	}
	lane.textBytes += len(text)
	lane.entries = append(lane.entries, laneEntry{stream: stream, text: append([]byte(nil), text...)})
}

// close ends what the lane holds, as its step ends.
func (lane *stepLane) close() {
	lane.mutex.Lock()
	defer lane.mutex.Unlock()
	lane.closed = true
}

// writer is an io.Writer onto one of the lane's streams, for the step's Context and the tools it runs.
func (lane *stepLane) writer(stream laneStream) io.Writer {
	return laneWriter{lane: lane, stream: stream}
}

type laneWriter struct {
	lane   *stepLane
	stream laneStream
}

// Write keeps what is said for the step's turn, and always answers it whole: a tool's output is never cut short
// because its step is waiting.
func (writer laneWriter) Write(text []byte) (int, error) {
	writer.lane.say(writer.stream, text)
	return len(text), nil
}

// replay writes what the lane holds, in the order its step wrote it, at the step's turn: each report object as the
// run writes a step's, each line said onto the stream it was said on. An object the report refuses at its turn, for
// what the objects before it decide, such as a step's second Baseline, fails the run as a report that can't be written
// whole does, since the step was told nothing of it when it wrote it, and what came with it is taken back, as an
// artifact's file is, so `STEWARD_ARTIFACTS_DIRECTORY` holds no file without its Artifact.
func (lane *stepLane) replay(run *commandRun, step Step) {
	lane.mutex.Lock()
	entries, dropped := lane.entries, lane.dropped
	lane.entries = nil
	lane.mutex.Unlock()
	for _, entry := range entries {
		switch entry.stream {
		case laneReport:
			if failure := run.writeObject(entry.object); failure != nil {
				run.noteReportFailure(fmt.Errorf("%s's %s, held for its turn, was refused there: %w", step.Name, entry.object.Type(), failure))
				if entry.undo != nil {
					if undone := entry.undo(); undone != nil {
						fmt.Fprintf(run.environment.StandardError, "steward %s: %s's %s was refused, and what came with it can't be taken back: %v\n",
							run.invocation.word, plain(step.Name), entry.object.Type(), undone)
					}
				}
			}
		case laneOutput:
			// Ignored: standard output is a person's view of the run, and the report holds what judges it.
			_, _ = run.output.Write(entry.text)
		case laneError:
			// Ignored: standard error is a person's view of the run, as above.
			_, _ = run.environment.StandardError.Write(entry.text)
		}
	}
	if dropped > 0 {
		fmt.Fprintf(run.environment.StandardError, "steward %s: %s said %d bytes more while it ran alongside other steps, past the %d held for its turn, and they were dropped\n",
			run.invocation.word, plain(step.Name), dropped, laneTextBound)
	}
}
