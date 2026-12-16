//go:build unix

package pool

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// lockedBuffer is a buffer several goroutines write to.
type lockedBuffer struct {
	mutex  sync.Mutex
	buffer bytes.Buffer
}

func (locked *lockedBuffer) Write(text []byte) (int, error) {
	locked.mutex.Lock()
	defer locked.mutex.Unlock()
	return locked.buffer.Write(text)
}

func (locked *lockedBuffer) String() string {
	locked.mutex.Lock()
	defer locked.mutex.Unlock()
	return locked.buffer.String()
}

// waitLongest is how long a test waits on the pool for anything, a token, a ticket, a child's line or a run's share,
// before it fails naming what it waited for: far past what a pool that moves takes, and far short of go test's own
// timeout, which names nothing.
const waitLongest = 5 * time.Second

// within waits for one value from values, failing the test past waitLongest, naming what it waited for.
func within[Value any](t *testing.T, what string, values <-chan Value) Value {
	t.Helper()
	timer := time.NewTimer(waitLongest)
	defer timer.Stop()
	select {
	case value := <-values:
		return value
	case <-timer.C:
		t.Fatalf("waited %s for %s, which never came", waitLongest, what)
	}
	var none Value
	return none
}

// testHost is a host that reads nothing of the machine: sixteen cores, no home, and each niceness it is asked for kept
// in niceness rather than set, looking at the line every few milliseconds and waiting in it at most waitLongest.
func testHost(niceness *[]int, mutex *sync.Mutex) Host {
	return Host{
		System:            "darwin",
		ProcessIdentifier: 4242,
		AccountHome:       func() (string, error) { return "", os.ErrNotExist },
		Cores:             func() int { return 16 },
		SetNiceness: func(value int) error {
			mutex.Lock()
			defer mutex.Unlock()
			*niceness = append(*niceness, value)
			return nil
		},
		Now:          time.Now,
		LookInterval: 5 * time.Millisecond,
		WaitLongest:  waitLongest,
	}
}

// freeTokens are how many of pool's tokens are free now.
func freeTokens(t *testing.T, pool *Pool) int {
	t.Helper()
	look, failure := pool.Look()
	if failure != nil {
		t.Fatal(failure)
	}
	return look.Free
}

// waitUntil waits for holds to hold, failing the test past waitLongest, which only a pool that never moves takes.
func waitUntil(t *testing.T, what string, holds func() bool) {
	t.Helper()
	deadline := time.Now().Add(waitLongest)
	for !holds() {
		if time.Now().After(deadline) {
			t.Fatalf("waited %s for %s, which never happened", waitLongest, what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// lineHolds waits until pool's line holds count tickets.
func lineHolds(t *testing.T, pool *Pool, count int) {
	t.Helper()
	waitUntil(t, fmt.Sprintf("a line of %d tickets", count), func() bool {
		line, failure := pool.Line()
		return failure == nil && len(line) == count
	})
}

// TestBorrowingByRung borrows by rung from the tokens free as a share is taken, and says the cores they are worth and
// whether it holds every token.
func TestBorrowingByRung(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name       string
		priority   Priority
		waiting    bool
		free       int
		cores      int
		holdsEvery bool
	}{
		{name: "NowEveryFreeToken", priority: PriorityNow, free: 0, cores: 16, holdsEvery: true},
		{name: "MustAllButOne", priority: PriorityMust, free: 1, cores: 12},
		{name: "ShouldAllButOne", priority: PriorityShould, free: 1, cores: 12},
		{name: "ShouldNoneWhileAnyoneWaits", priority: PriorityShould, waiting: true, free: 3, cores: 4},
		{name: "WantNone", priority: PriorityWant, free: 3, cores: 4},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool := &Pool{Directory: filepath.Join(t.TempDir(), "pool"), Tokens: 4}
			if failure := pool.Open(); failure != nil {
				t.Fatal(failure)
			}
			if row.waiting {
				// Someone in line behind the run, who takes no token, since an Idea takes one only on an idle pool.
				waiter, failure := pool.JoinLine(PriorityIdea, false, 99, time.Now().Add(time.Hour))
				if failure != nil {
					t.Fatal(failure)
				}
				defer waiter.Leave()
			}
			var niceness []int
			var mutex sync.Mutex
			share, failure := TakeShare(context.Background(), testHost(&niceness, &mutex), Request{Subject: "steward run", Priority: row.priority, What: "true", Directory: pool.Directory, Tokens: 4}, &lockedBuffer{})
			if failure != nil {
				t.Fatal(failure)
			}
			if got := freeTokens(t, pool); got != row.free {
				t.Errorf("%d tokens are free while it runs, want %d", got, row.free)
			}
			if share.Cores != row.cores {
				t.Errorf("the share is worth %d cores, want %d", share.Cores, row.cores)
			}
			if share.HoldsEveryToken != row.holdsEvery {
				t.Errorf("the share holds every token %t, want %t", share.HoldsEveryToken, row.holdsEvery)
			}
			if !slices.Equal(niceness, []int{Niceness(row.priority)}) {
				t.Errorf("the niceness asked for was %v, want [%d]", niceness, Niceness(row.priority))
			}
			share.Release()
			if got := freeTokens(t, pool); got != 4 {
				t.Errorf("%d tokens are free once it gave them back, want 4", got)
			}
		})
	}
}

// TestAloneWaitsForEveryToken takes every free token first in line and keeps them while it waits for the rest, says
// that it waits and who holds them, and runs on every core once it holds the pool.
func TestAloneWaitsForEveryToken(t *testing.T) {
	t.Parallel()
	pool := &Pool{Directory: filepath.Join(t.TempDir(), "pool"), Tokens: 2}
	if failure := pool.Open(); failure != nil {
		t.Fatal(failure)
	}
	other, failure := pool.TakeToken("another run")
	if failure != nil || other == nil {
		t.Fatalf("taking a token answered %+v, %v", other, failure)
	}
	var niceness []int
	var mutex sync.Mutex
	said := &lockedBuffer{}
	taken := make(chan *Share, 1)
	go func() {
		share, failure := TakeShare(context.Background(), testHost(&niceness, &mutex), Request{Subject: "steward measure", Priority: PriorityShould, Alone: true, What: "measure", Directory: pool.Directory, Tokens: 2}, said)
		if failure != nil {
			t.Error(failure)
		}
		taken <- share
	}()
	lineHolds(t, pool, 1)
	waitUntil(t, "the run alone taking the free token", func() bool { return freeTokens(t, pool) == 0 })
	time.Sleep(40 * time.Millisecond)
	select {
	case <-taken:
		t.Fatal("the run alone took its share while another run held a token")
	default:
	}
	other.Release()
	share := within(t, "the run alone's share once the other run gave its token back", taken)
	if share == nil {
		t.FailNow()
	}
	defer share.Release()
	if share.Cores != 16 || !share.HoldsEveryToken || freeTokens(t, pool) != 0 {
		t.Errorf("the share is worth %d cores holding every token %t with %d tokens free, want 16, every token and none free", share.Cores, share.HoldsEveryToken, freeTokens(t, pool))
	}
	for _, want := range []string{"steward measure: waiting for every token as Should; the pool holds 2", "token 1: another run", "took every token after waiting"} {
		if !strings.Contains(said.String(), want) {
			t.Errorf("it said:\n%s\nwhich lacks %q", said.String(), want)
		}
	}
}

// TestTheLineIsServedByRungThenArrival serves a busy pool by rung, then by arrival, whatever order the runs came in.
func TestTheLineIsServedByRungThenArrival(t *testing.T) {
	t.Parallel()
	pool := &Pool{Directory: filepath.Join(t.TempDir(), "pool"), Tokens: 1}
	if failure := pool.Open(); failure != nil {
		t.Fatal(failure)
	}
	first, failure := pool.TakeToken("the run before them all")
	if failure != nil || first == nil {
		t.Fatalf("taking a token answered %+v, %v", first, failure)
	}
	var niceness []int
	var mutex sync.Mutex
	var order []string
	var running sync.WaitGroup
	for index, priority := range []Priority{PriorityIdea, PriorityWant, PriorityShould, PriorityNow, PriorityMust, PriorityShould} {
		what := string(priority) + " " + string(rune('a'+index))
		running.Go(func() {
			share, failure := TakeShare(context.Background(), testHost(&niceness, &mutex), Request{Subject: "steward run", Priority: priority, What: what, Directory: pool.Directory, Tokens: 1}, &lockedBuffer{})
			if failure != nil {
				t.Error(failure)
				return
			}
			mutex.Lock()
			order = append(order, what)
			mutex.Unlock()
			share.Release()
		})
		// Each joins the line before the next arrives, so their arrivals are in this order.
		lineHolds(t, pool, index+1)
	}
	first.Release()
	served := make(chan struct{})
	go func() {
		running.Wait()
		close(served)
	}()
	within(t, "every run in line to be served", served)
	if want := []string{"Now d", "Must e", "Should c", "Should f", "Want b", "Idea a"}; !slices.Equal(order, want) {
		t.Errorf("the line was served %v, want %v", order, want)
	}
}

// shareInLineLongest is how long TestAShareWaitsForATokenAnotherProcessHolds waits for its share to join the line, and
// then to be taken, and how long its host lets the share wait: generous, since the share is taken beside a process of
// its own and every other package's tests, and on a loaded machine joining the line has taken past waitLongest.
const shareInLineLongest = 2 * time.Minute

// shareTaken is what a TakeShare run in a test's goroutine answered.
type shareTaken struct {
	share   *Share
	failure error
}

// TestAShareWaitsForATokenAnotherProcessHolds shares one pool with a run in another process, waiting for the token it
// holds, naming it, and taking it once that process ends. The share is taken in a goroutine that reports only through
// a channel and that the test waits for however it ends, so nothing it reports lands after the test has ended.
func TestAShareWaitsForATokenAnotherProcessHolds(t *testing.T) {
	t.Parallel()
	directory := filepath.Join(t.TempDir(), "pool")
	other := startHelper(t, "HoldToken", directory, "1")
	if said := other.line(); said != "Held 1" {
		t.Fatalf("the other process said %q", said)
	}
	pool := &Pool{Directory: directory, Tokens: 1}
	var niceness []int
	var mutex sync.Mutex
	host := testHost(&niceness, &mutex)
	host.WaitLongest = shareInLineLongest
	said := &lockedBuffer{}
	waiting, stopWaiting := context.WithCancel(context.Background())
	taken := make(chan shareTaken, 1)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		share, failure := TakeShare(waiting, host, Request{Subject: "steward run", Priority: PriorityMust, What: "true", Directory: directory, Tokens: 1}, said)
		taken <- shareTaken{share: share, failure: failure}
	}()
	// However the test ends, its wait is stopped and the goroutine waited for, and a share it took but the test never
	// read is given back.
	defer func() {
		stopWaiting()
		<-ended
		select {
		case unread := <-taken:
			if unread.share != nil {
				unread.share.Release()
			}
		default:
		}
	}()
	// Waits for the share's ticket in the line, and fails at once if the share answered before it got there.
	deadline := time.Now().Add(shareInLineLongest)
	for {
		line, failure := pool.Line()
		if failure == nil && len(line) == 1 {
			break
		}
		select {
		case early := <-taken:
			if early.share != nil {
				early.share.Release()
			}
			t.Fatalf("the share answered %v before its ticket was seen in the line, while another process held the token", early.failure)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("waited %s for the share's ticket in the line, which held %v (%v)", shareInLineLongest, line, failure)
		}
		time.Sleep(2 * time.Millisecond)
	}
	time.Sleep(40 * time.Millisecond)
	select {
	case early := <-taken:
		if early.share != nil {
			early.share.Release()
		}
		t.Fatalf("the share answered %v while another process held the token", early.failure)
	default:
	}
	other.stop()
	timer := time.NewTimer(shareInLineLongest)
	defer timer.Stop()
	var result shareTaken
	select {
	case result = <-taken:
	case <-timer.C:
		t.Fatalf("waited %s for the share once the other process ended, which never came", shareInLineLongest)
	}
	if result.failure != nil {
		t.Fatal(result.failure)
	}
	result.share.Release()
	if !strings.Contains(said.String(), "token 1: a run in another process") {
		t.Errorf("it said:\n%s\nwhich names no holder", said.String())
	}
}

// TestInsideAShareTakesNothing runs inside its parent's share: it takes no token, joins no line, makes no directory and
// leaves its niceness, and adds no variable and says nothing, since its parent's are set.
func TestInsideAShareTakesNothing(t *testing.T) {
	t.Parallel()
	directory := filepath.Join(t.TempDir(), "pool")
	var niceness []int
	var mutex sync.Mutex
	said := &lockedBuffer{}
	share, failure := TakeShare(context.Background(), testHost(&niceness, &mutex), Request{Subject: "steward run", Priority: PriorityIdea, Alone: true, InsideShare: true, CoresNamed: true, Directory: directory, Tokens: 1}, said)
	if failure != nil {
		t.Fatal(failure)
	}
	share.Release()
	if _, failure := os.Stat(directory); !os.IsNotExist(failure) {
		t.Errorf("the pool's directory was made: %v", failure)
	}
	if len(niceness) != 0 || share.Variables() != nil || share.Cores != 0 || said.String() != "" {
		t.Errorf("it asked for niceness %v, set %v, is worth %d cores and said %q", niceness, share.Variables(), share.Cores, said.String())
	}
}

// TestInsideAShareThatNamesNoCoresTakesItsProcessors runs inside a parent's share that names no cores as wide as the
// processors its host gives it, names them for what it starts beside the parent's held mark, and says so once however
// many shares it takes, still taking nothing of the pool. A host with no cores reader says so without a number and
// names none.
func TestInsideAShareThatNamesNoCoresTakesItsProcessors(t *testing.T) {
	t.Parallel()
	directory := filepath.Join(t.TempDir(), "pool")
	var niceness []int
	var mutex sync.Mutex
	said := &lockedBuffer{}
	request := Request{Subject: "steward verify", Priority: PriorityShould, InsideShare: true, Directory: directory, Tokens: 1}
	for range 2 {
		share, failure := TakeShare(context.Background(), testHost(&niceness, &mutex), request, said)
		if failure != nil {
			t.Fatal(failure)
		}
		share.Release()
		if want := map[string]string{VariableCores: "16"}; share.Cores != 16 || share.HoldsEveryToken || !maps.Equal(share.Variables(), want) {
			t.Errorf("the share is worth %d cores holding every token %t and sets %v, want 16, not every token, and %v", share.Cores, share.HoldsEveryToken, share.Variables(), want)
		}
	}
	if want := "steward verify: runs inside a share another run holds, which names no cores (STEWARD_POOL_CORES is unset), so as wide as the 16 processors it is given\n"; said.String() != want {
		t.Errorf("it said %q, want %q", said.String(), want)
	}
	if _, failure := os.Stat(directory); !os.IsNotExist(failure) || len(niceness) != 0 {
		t.Errorf("the pool's directory was made (%v) or niceness asked for (%v)", failure, niceness)
	}
	host := testHost(&niceness, &mutex)
	host.Cores = nil
	unread := &lockedBuffer{}
	share, failure := TakeShare(context.Background(), host, request, unread)
	if failure != nil {
		t.Fatal(failure)
	}
	if want := "steward verify: runs inside a share another run holds, which names no cores (STEWARD_POOL_CORES is unset), so as wide as the processors it is given\n"; unread.String() != want || share.Variables() != nil {
		t.Errorf("a host with no cores reader said %q and set %v, want %q and none", unread.String(), share.Variables(), want)
	}
}

// TestNoPoolIsSaid answers why a share can't be taken: a host with no pool, and an account whose home the user
// database doesn't name, with no STEWARD_POOL_DIRECTORY to name the pool instead.
func TestNoPoolIsSaid(t *testing.T) {
	t.Parallel()
	if _, failure := TakeShare(context.Background(), Host{}, Request{Priority: PriorityShould}, &lockedBuffer{}); failure == nil || !strings.Contains(failure.Error(), "no pool") {
		t.Errorf("a host with no pool answered %v", failure)
	}
	var niceness []int
	var mutex sync.Mutex
	if _, failure := TakeShare(context.Background(), testHost(&niceness, &mutex), Request{Priority: PriorityShould}, &lockedBuffer{}); failure == nil || !strings.Contains(failure.Error(), VariableDirectory) {
		t.Errorf("an account with no home answered %v", failure)
	}
}

// TestWaitingEnds stops waiting once its context ends, leaving the line and holding nothing.
func TestWaitingEnds(t *testing.T) {
	t.Parallel()
	pool := &Pool{Directory: filepath.Join(t.TempDir(), "pool"), Tokens: 1}
	if failure := pool.Open(); failure != nil {
		t.Fatal(failure)
	}
	holder, failure := pool.TakeToken("the holder")
	if failure != nil || holder == nil {
		t.Fatalf("taking a token answered %+v, %v", holder, failure)
	}
	defer holder.Release()
	waiting, stop := context.WithCancel(context.Background())
	var niceness []int
	var mutex sync.Mutex
	ended := make(chan error, 1)
	go func() {
		_, failure := TakeShare(waiting, testHost(&niceness, &mutex), Request{Subject: "steward run", Priority: PriorityNow, Directory: pool.Directory, Tokens: 1}, &lockedBuffer{})
		ended <- failure
	}()
	lineHolds(t, pool, 1)
	stop()
	if failure := within(t, "the wait to end once its context ended", ended); failure == nil {
		t.Error("a wait whose context ended took a share")
	}
	lineHolds(t, pool, 0)
}
