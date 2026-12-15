//go:build unix

package pool

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// crossLockNames are every cross-language case the file holds, in the file's order, each read by a case of
// TestCrossLocks, so a case added to the file fails here until it is read.
var crossLockNames = []string{
	"AnFcntlHolderRefusesSqlite", "ASqliteHolderRefusesFcntl", "AnFcntlHolderRefusesFcntl", "AFreeTokenTakenByFcntl",
	"AFreeTokenTakenBySqlite",
}

// startSqlite starts the machine's sqlite3 on the file at path as a database, reading no settings of the account's
// (-init /dev/null) and no variable, stopping at the first error (-bail), and hands it script. A holder's script is
// handed with its input left open, so what it took is held until the case ends.
func startSqlite(t *testing.T, sqlite string, path string, script string, hold bool) *helper {
	t.Helper()
	command := exec.Command(sqlite, "-init", os.DevNull, "-batch", "-bail", path)
	command.Env = []string{}
	started := startProcess(t, "sqlite3", command)
	if _, failure := started.input.Write([]byte(script)); failure != nil {
		t.Fatal(failure)
	}
	if !hold {
		// Ignored: closed again, harmlessly, as the case ends.
		_ = started.input.Close()
	}
	return started
}

// TestCrossLocks refuses or gives a token as the file says, whichever way each process takes it: as this package
// takes it, fcntl's write lock on its byte, or as SQLite's `BEGIN IMMEDIATE` on the file opened as a database, by the
// machine's sqlite3. Every process here is the case's own, started and stopped by it.
func TestCrossLocks(t *testing.T) {
	t.Parallel()
	cases := readPoolCases(t).CrossLocks
	var names []string
	for _, entry := range cases {
		names = append(names, entry.Name)
	}
	if !slices.Equal(names, crossLockNames) {
		t.Fatalf("the file's cross-language cases are %v, and this test reads %v", names, crossLockNames)
	}
	sqlite, sqliteMissing := exec.LookPath("sqlite3")
	for _, entry := range cases {
		t.Run(entry.Name, func(t *testing.T) {
			t.Parallel()
			if (entry.Holder == "SqliteBeginImmediate" || entry.Taker == "SqliteBeginImmediate") && sqliteMissing != nil {
				t.Skip("sqlite3, which takes the token as SQLite's write lock as a TypeScript steward does, isn't on the path")
			}
			path := filepath.Join(t.TempDir(), TokenFileName(1))
			switch entry.Holder {
			case "Fcntl":
				if said := startHelper(t, "HoldByte", path).line(); said != "Taken" {
					t.Fatalf("the holder said %q taking the free token", said)
				}
			case "SqliteBeginImmediate":
				if said := startSqlite(t, sqlite, path, "BEGIN IMMEDIATE;\n.system echo Taken\n", true).line(); said != "Taken" {
					t.Fatalf("sqlite3 said %q taking the free token", said)
				}
			case "None":
			default:
				t.Fatalf("the case's holder %q is no way this test takes a token", entry.Holder)
			}
			taken := false
			switch entry.Taker {
			case "Fcntl":
				taken = startHelper(t, "TryByte", path).line() == "Taken"
			case "SqliteBeginImmediate":
				taken = startSqlite(t, sqlite, path, "BEGIN IMMEDIATE;\n.system echo Taken\nROLLBACK;\n", false).line() == "Taken"
			default:
				t.Fatalf("the case's taker %q is no way this test takes a token", entry.Taker)
			}
			if taken != entry.Taken {
				t.Errorf("%s: taken %t, want %t", entry.Description, taken, entry.Taken)
			}
		})
	}
}

// TestTakeAndRelease lets one holder take each token, names each holder in a look, and frees each on release, its
// holder file gone with it.
func TestTakeAndRelease(t *testing.T) {
	t.Parallel()
	pool := &Pool{Directory: filepath.Join(t.TempDir(), "pool"), Tokens: 2}
	if failure := pool.Open(); failure != nil {
		t.Fatal(failure)
	}
	first, failure := pool.TakeToken("the first")
	if failure != nil || first == nil || first.Token != 1 {
		t.Fatalf("the first take answered %+v, %v", first, failure)
	}
	second, failure := pool.TakeToken("the second")
	if failure != nil || second == nil || second.Token != 2 {
		t.Fatalf("the second take answered %+v, %v", second, failure)
	}
	if third, failure := pool.TakeToken("the third"); failure != nil || third != nil {
		t.Fatalf("a take of a full pool answered %+v, %v", third, failure)
	}
	look, failure := pool.Look()
	if failure != nil || look.Free != 0 || !slices.Equal(look.Holders, []string{"token 1: the first", "token 2: the second"}) {
		t.Fatalf("the look answered %+v, %v", look, failure)
	}
	first.Release()
	second.Release()
	second.Release()
	if look, failure := pool.Look(); failure != nil || look.Free != 2 || len(look.Holders) != 0 {
		t.Fatalf("the look after release answered %+v, %v", look, failure)
	}
	if _, failure := os.Stat(filepath.Join(pool.Directory, HolderFileName(1))); !os.IsNotExist(failure) {
		t.Errorf("token 1's holder file stays after its release: %v", failure)
	}
}

// TestALookNeverLetsGoOfATokenThisProcessHolds holds the fcntl trap shut: a process loses every lock it holds on a file
// the moment it closes any descriptor to that file, so a look, a take and a line read that opened a token's or a
// ticket's file this process holds, and closed it, would let another process take it. Each is made while this process
// holds the token and the ticket, and another process is then refused both.
func TestALookNeverLetsGoOfATokenThisProcessHolds(t *testing.T) {
	t.Parallel()
	pool := &Pool{Directory: filepath.Join(t.TempDir(), "pool"), Tokens: 1}
	if failure := pool.Open(); failure != nil {
		t.Fatal(failure)
	}
	token, failure := pool.TakeToken("this process")
	if failure != nil || token == nil {
		t.Fatalf("taking the token answered %+v, %v", token, failure)
	}
	defer token.Release()
	ticket, failure := pool.JoinLine(PriorityShould, false, os.Getpid(), time.Now())
	if failure != nil {
		t.Fatal(failure)
	}
	defer ticket.Leave()
	if look, failure := pool.Look(); failure != nil || look.Free != 0 {
		t.Fatalf("the look answered %+v, %v", look, failure)
	}
	if again, failure := pool.TakeToken("this process again"); failure != nil || again != nil {
		t.Fatalf("a second take in the holding process answered %+v, %v", again, failure)
	}
	if line, failure := pool.Line(); failure != nil || !slices.Equal(line, []string{ticket.Name}) {
		t.Fatalf("the line answered %v, %v", line, failure)
	}
	if said := startHelper(t, "TryByte", filepath.Join(pool.Directory, TokenFileName(1))).line(); said != "Refused" {
		t.Errorf("another process said %q taking the token this process holds", said)
	}
	if said := startHelper(t, "TryByte", filepath.Join(pool.Directory, LineDirectory, ticket.Name)).line(); said != "Refused" {
		t.Errorf("another process said %q taking the ticket this process holds", said)
	}
}

// TestAGoneWaitersTicketIsRemoved removes from the line the ticket of a waiter that ended without leaving, as one killed
// outright does, since the system let go of its lock, and keeps a live one, whatever its name.
func TestAGoneWaitersTicketIsRemoved(t *testing.T) {
	t.Parallel()
	directory := filepath.Join(t.TempDir(), "pool")
	pool := &Pool{Directory: directory, Tokens: 1}
	if failure := pool.Open(); failure != nil {
		t.Fatal(failure)
	}
	waiter := startHelper(t, "JoinLine", directory)
	goneName := waiter.line()
	if _, readable := ReadTicketName(goneName); !readable {
		t.Fatalf("the waiter said %q, no ticket's name", goneName)
	}
	live, failure := pool.JoinLine(PriorityWant, false, os.Getpid(), time.Now())
	if failure != nil {
		t.Fatal(failure)
	}
	defer live.Leave()
	if line, failure := pool.Line(); failure != nil || !slices.Equal(line, []string{goneName, live.Name}) {
		t.Fatalf("with both waiting the line is %v, %v", line, failure)
	}
	waiter.stop()
	if _, failure := os.Stat(filepath.Join(directory, LineDirectory, goneName)); failure != nil {
		t.Fatalf("the gone waiter's ticket should stay until a look: %v", failure)
	}
	if line, failure := pool.Line(); failure != nil || !slices.Equal(line, []string{live.Name}) {
		t.Fatalf("after the waiter ended the line is %v, %v", line, failure)
	}
	if _, failure := os.Stat(filepath.Join(directory, LineDirectory, goneName)); !os.IsNotExist(failure) {
		t.Errorf("the gone waiter's ticket stays after a look: %v", failure)
	}
	// A ticket still being made, under its dot name, is in no one's line, and no look touches it, since its maker may
	// not have locked it yet.
	pending := filepath.Join(directory, LineDirectory, ".1-00000000000000000001-1")
	if failure := os.WriteFile(pending, nil, 0o644); failure != nil {
		t.Fatal(failure)
	}
	live.Leave()
	if line, failure := pool.Line(); failure != nil || len(line) != 0 {
		t.Fatalf("after the live ticket left the line is %v, %v", line, failure)
	}
	if _, failure := os.Stat(pending); failure != nil {
		t.Errorf("a look at the line touched a ticket still being made: %v", failure)
	}
}

// TestTicketsMadeAtOneMomentKeepTheirOrder gives two tickets one process makes at the same moment names that sort in the
// order made, and that never collide.
func TestTicketsMadeAtOneMomentKeepTheirOrder(t *testing.T) {
	t.Parallel()
	pool := &Pool{Directory: filepath.Join(t.TempDir(), "pool"), Tokens: 1}
	if failure := pool.Open(); failure != nil {
		t.Fatal(failure)
	}
	moment := time.Unix(5, 0)
	first, failure := pool.JoinLine(PriorityWant, false, 7, moment)
	if failure != nil {
		t.Fatal(failure)
	}
	defer first.Leave()
	second, failure := pool.JoinLine(PriorityWant, true, 7, moment)
	if failure != nil {
		t.Fatal(failure)
	}
	defer second.Leave()
	if line, failure := pool.Line(); failure != nil || !slices.Equal(line, []string{first.Name, second.Name}) || first.Name == strings.TrimSuffix(second.Name, aloneMark) {
		t.Fatalf("the line is %v, %v", line, failure)
	}
	if !strings.HasSuffix(second.Name, aloneMark) {
		t.Errorf("a ticket waiting alone is named %q", second.Name)
	}
}

// TestNicenessIsNeverLowered sets a process's niceness to the rung's only upward: asked for 10, then 0, then 15, a
// process of its own says 10, 10 and 15, since a lower niceness takes privileges, and a run never starts a command
// ahead of where it was started. The test's own process is never niced.
func TestNicenessIsNeverLowered(t *testing.T) {
	t.Parallel()
	niceness := startHelper(t, "Niceness")
	var said []int
	for range 3 {
		value, failure := strconv.Atoi(niceness.line())
		if failure != nil {
			t.Fatalf("the helper said no niceness: %v", failure)
		}
		said = append(said, value)
	}
	if !slices.Equal(said, []int{10, 10, 15}) {
		t.Errorf("asked for 10, 0 and 15, the process was nice %v, want [10 10 15]", said)
	}
}
