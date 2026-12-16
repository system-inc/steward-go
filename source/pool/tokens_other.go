//go:build !unix

package pool

import (
	"errors"
	"time"
)

// errNoLocks is why this system has no pool: a token is a POSIX fcntl lock on one byte of a file, which only a Unix
// system takes, so a run here can't share the machine with the stewards that take it.
var errNoLocks = errors.New("the machine's pool takes its tokens as POSIX fcntl locks, which this system doesn't have")

// Open refuses, as errNoLocks says why.
func (pool *Pool) Open() error {
	return errNoLocks
}

// Look refuses, as errNoLocks says why.
func (pool *Pool) Look() (Look, error) {
	return Look{}, errNoLocks
}

// TakeToken refuses, as errNoLocks says why.
func (pool *Pool) TakeToken(string) (*HeldToken, error) {
	return nil, errNoLocks
}

// Release does nothing, since no token is taken here.
func (token *HeldToken) Release() {}

// JoinLine refuses, as errNoLocks says why.
func (pool *Pool) JoinLine(Priority, bool, int, time.Time) (*HeldTicket, error) {
	return nil, errNoLocks
}

// Leave does nothing, since no ticket is taken here.
func (ticket *HeldTicket) Leave() {}

// Line refuses, as errNoLocks says why.
func (pool *Pool) Line() ([]string, error) {
	return nil, errNoLocks
}
