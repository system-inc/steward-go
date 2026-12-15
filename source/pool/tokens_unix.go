//go:build unix

package pool

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// lockRequest is the lock a token or a ticket is, of lockType: from the file's start, LockByte, one byte long.
func lockRequest(lockType int16) syscall.Flock_t {
	return syscall.Flock_t{Type: lockType, Whence: io.SeekStart, Start: LockByte, Len: 1}
}

// tryLock takes the write lock on file without waiting, answering false when another process holds it.
func tryLock(file *os.File) (bool, error) {
	request := lockRequest(syscall.F_WRLCK)
	failure := syscall.FcntlFlock(file.Fd(), setLock, &request)
	// POSIX lets a refused F_SETLK answer either.
	if errors.Is(failure, syscall.EAGAIN) || errors.Is(failure, syscall.EACCES) {
		return false, nil
	}
	return failure == nil, failure
}

// unlock lets go of the lock tryLock took on file.
func unlock(file *os.File) {
	request := lockRequest(syscall.F_UNLCK)
	// Ignored: an unlock fails only on a descriptor that isn't open, and every caller closes the file next, which lets
	// go of the lock whatever this answered.
	_ = syscall.FcntlFlock(file.Fd(), setLock, &request)
}

// Open makes the pool's directory and its line's, when they are missing.
func (pool *Pool) Open() error {
	if failure := os.MkdirAll(filepath.Join(pool.Directory, LineDirectory), 0o755); failure != nil {
		return fmt.Errorf("the pool's directory can't be made: %w", failure)
	}
	return nil
}

// Look looks at every token: a token whose lock can be taken is free, and is let go of at once. A token this process
// holds is read as held, never opened.
func (pool *Pool) Look() (Look, error) {
	held.Lock()
	defer held.Unlock()
	look := Look{}
	for token := 1; token <= pool.Tokens; token++ {
		lockPath := filepath.Join(pool.Directory, TokenFileName(token))
		if !heldHere(lockPath) {
			free, failure := lockIsFree(lockPath)
			if failure != nil {
				return Look{}, fmt.Errorf("token %d can't be read: %w", token, failure)
			}
			if free {
				look.Free++
				continue
			}
		}
		look.Holders = append(look.Holders, fmt.Sprintf("token %d: %s", token, pool.holderOf(token)))
	}
	return look, nil
}

// lockIsFree says whether the lock on the file at path can be taken, taking it and letting go at once. The caller holds
// held's mutex and doesn't hold the lock, so closing the file here loses nothing.
func lockIsFree(path string) (bool, error) {
	file, failure := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if failure != nil {
		return false, failure
	}
	// Ignored: opened only to test its lock, and never written.
	defer file.Close()
	taken, failure := tryLock(file)
	if taken {
		unlock(file)
	}
	return taken, failure
}

// holderOf is the line token's holder file names its holder by, for a person.
func (pool *Pool) holderOf(token int) string {
	contents, failure := os.ReadFile(filepath.Join(pool.Directory, HolderFileName(token)))
	if failure != nil && !errors.Is(failure, fs.ErrNotExist) {
		return fmt.Sprintf("held, and its holder can't be read: %v", failure)
	}
	// A holder file not written yet is a run that took the lock and hasn't named itself.
	if line := strings.TrimSpace(string(contents)); line != "" {
		return line
	}
	return "held, by a run that has not named itself yet"
}

// TakeToken takes the first free token, naming its holder with holder, or answers nil when every token is held.
func (pool *Pool) TakeToken(holder string) (*HeldToken, error) {
	held.Lock()
	defer held.Unlock()
	for token := 1; token <= pool.Tokens; token++ {
		lockPath := filepath.Join(pool.Directory, TokenFileName(token))
		if heldHere(lockPath) {
			continue
		}
		file, failure := os.OpenFile(lockPath, os.O_RDWR|os.O_CREATE, 0o644)
		if failure != nil {
			return nil, fmt.Errorf("token %d can't be taken: %w", token, failure)
		}
		taken, failure := tryLock(file)
		if !taken {
			// Ignored: the file was opened only to take its lock, which another process holds.
			_ = file.Close()
			if failure != nil {
				return nil, fmt.Errorf("token %d can't be taken: %w", token, failure)
			}
			continue
		}
		holderPath := filepath.Join(pool.Directory, HolderFileName(token))
		// Ignored: the holder file only tells a waiting person who holds the token, and the lock holds it either way.
		_ = os.WriteFile(holderPath, []byte(holder+"\n"), 0o644)
		held.files[lockPath] = file
		return &HeldToken{Token: token, lockPath: lockPath, holderPath: holderPath, file: file}, nil
	}
	return nil, nil
}

// Release lets go of the token, and does nothing once it has.
func (token *HeldToken) Release() {
	held.Lock()
	defer held.Unlock()
	if token.released {
		return
	}
	token.released = true
	// Ignored: a holder file left behind names no one, since a token is held by its lock, which a look reads first.
	_ = os.Remove(token.holderPath)
	unlock(token.file)
	// Ignored: never written, and its lock is let go of above.
	_ = token.file.Close()
	delete(held.files, token.lockPath)
}

// JoinLine joins the line with a ticket for priority, alone when it waits to hold every token, for the process
// processIdentifier, arriving at now. The ticket is locked under its name with a dot before it first and only then
// renamed into the line, so no waiter ever sees it unlocked and removes it as a gone waiter's.
func (pool *Pool) JoinLine(priority Priority, alone bool, processIdentifier int, now time.Time) (*HeldTicket, error) {
	held.Lock()
	defer held.Unlock()
	arrival := uint64(max(0, now.UnixNano()))
	if arrival <= held.lastArrival {
		arrival = held.lastArrival + 1
	}
	held.lastArrival = arrival
	name := TicketName(Ticket{Priority: priority, ArrivalNanoseconds: arrival, ProcessIdentifier: processIdentifier, Alone: alone})
	line := filepath.Join(pool.Directory, LineDirectory)
	pending := filepath.Join(line, "."+name)
	file, failure := os.OpenFile(pending, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o644)
	if failure != nil {
		return nil, fmt.Errorf("a ticket can't be made in the line: %w", failure)
	}
	abandon := func() {
		// Ignored: joining fails with its own error either way, and a pending ticket left behind is named with a dot,
		// which no look at the line counts.
		_ = file.Close()
		_ = os.Remove(pending)
	}
	taken, failure := tryLock(file)
	if failure != nil || !taken {
		abandon()
		if failure == nil {
			failure = errors.New("this run made it, and another process holds its lock")
		}
		return nil, fmt.Errorf("a ticket can't be locked in the line: %w", failure)
	}
	path := filepath.Join(line, name)
	if failure := os.Rename(pending, path); failure != nil {
		unlock(file)
		abandon()
		return nil, fmt.Errorf("a ticket can't join the line: %w", failure)
	}
	held.files[path] = file
	return &HeldTicket{Name: name, path: path, file: file}, nil
}

// Leave takes the ticket out of line, and does nothing once it has.
func (ticket *HeldTicket) Leave() {
	held.Lock()
	defer held.Unlock()
	if ticket.left {
		return
	}
	ticket.left = true
	// Ignored: a ticket left behind once its lock is let go of below is a gone waiter's, which the next look at the line
	// removes.
	_ = os.Remove(ticket.path)
	unlock(ticket.file)
	// Ignored: never written, and its lock is let go of above.
	_ = ticket.file.Close()
	delete(held.files, ticket.path)
}

// Line is every live ticket in line, in the order the line is served. A ticket whose lock can be taken belongs to a
// waiter that is gone, however it ended, and is removed on the way. One whose lock can't be read counts as live, the
// side on which no one in line is passed over, and a ticket of this process's own is live and never opened.
func (pool *Pool) Line() ([]string, error) {
	held.Lock()
	defer held.Unlock()
	directory := filepath.Join(pool.Directory, LineDirectory)
	entries, failure := os.ReadDir(directory)
	if failure != nil {
		return nil, fmt.Errorf("the line can't be read: %w", failure)
	}
	names := []string{}
	for _, entry := range entries {
		// A ticket still being made is in no one's line yet.
		if strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		path := filepath.Join(directory, entry.Name())
		if heldHere(path) {
			names = append(names, entry.Name())
			continue
		}
		file, failure := os.OpenFile(path, os.O_RDWR, 0)
		if errors.Is(failure, fs.ErrNotExist) {
			// Removed since the listing, by its waiter taking a token or by another waiter's look.
			continue
		}
		if failure != nil {
			names = append(names, entry.Name())
			continue
		}
		// Ignored: a ticket whose lock can't be tested counts as live.
		taken, _ := tryLock(file)
		if taken {
			// Ignored: a gone waiter's ticket that stays is passed over by every look, as here.
			_ = os.Remove(path)
			unlock(file)
		} else {
			names = append(names, entry.Name())
		}
		// Ignored: opened only to test its lock, and never written.
		_ = file.Close()
	}
	return LineOrder(names), nil
}
