package pool

import (
	"os"
	"sync"
)

// Pool is one pool on disk: its directory and how many tokens it holds.
//
// A token is a POSIX fcntl write lock on LockByte of its file in Directory, held without waiting and until its holder
// lets go or ends, the file never written, so it stays empty. The system lets go of the lock with its holder however
// the holder ends, so no token is held by a run that is gone. The line is LineDirectory, a directory of tickets, each
// held under the same lock, named so the names sort in the order the line is served (TicketName).
type Pool struct {
	Directory string
	Tokens    int
}

// Look is what one look at the tokens finds: how many are free, and who holds each held one, as its holder file says.
type Look struct {
	Free    int
	Holders []string
}

// HeldToken is a token this process holds, until Release, or until it ends.
type HeldToken struct {
	Token      int
	lockPath   string
	holderPath string
	file       *os.File
	released   bool
}

// HeldTicket is this run's ticket in line, held until Leave, or until the process ends.
type HeldTicket struct {
	Name string
	path string
	file *os.File
	left bool
}

// held is every token's and ticket's file this process holds a lock on, by path, each opened once as its lock was
// taken and never again until the lock is let go of. fcntl's locks carry a trap: a process loses every lock it holds
// on a file the moment it closes any descriptor to that file, whichever descriptor took the lock. So a look at the pool
// reads a file held here as held, without opening it. The mutex is held across every look and take, so no goroutine
// opens a file another is taking, and a token two goroutines of one process look at, which fcntl would give both, is
// taken by one. It is emptied as each lock is let go of, so it holds nothing once a run ends.
var held = struct {
	sync.Mutex
	files map[string]*os.File
	// lastArrival is the last arrival a ticket of this process took, so two tickets one process makes in the same
	// moment still sort in the order they were made and never share a name.
	lastArrival uint64
}{files: map[string]*os.File{}}

// heldHere says whether this process holds the lock on path. The caller holds held's mutex.
func heldHere(path string) bool {
	_, holds := held.files[path]
	return holds
}
