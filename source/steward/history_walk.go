package steward

import (
	"container/heap"
	"fmt"
)

// paintSlop is how many more commits the walk takes off its queue once it could stop, as git's own SLOP, 5, in
// revision.c's limit_list, so a merge a little out of time order on the base's side still reaches what it holds.
const paintSlop = 5

// paintedCommit is one commit the walk has read: what it says, and from which side it has been reached.
type paintedCommit struct {
	name   string
	commit commitObject
	time   int64
	// order is when it was read, so commits of one time leave the queue in the order they entered it.
	order int
	// fromCandidate and fromBase say from which side it is reachable. fromBase is only ever set of a commit the base
	// truly reaches, since it is passed only from a commit to its parents.
	fromCandidate bool
	fromBase      bool
	// walked says it has left the queue and its parents have been read.
	walked bool
}

// candidateOnly says the commit is reached from the candidate and not, so far, from the base.
func (painted *paintedCommit) candidateOnly() bool {
	return painted.fromCandidate && !painted.fromBase
}

// paintQueue is the commits still to walk, the newest committer time first.
type paintQueue []*paintedCommit

func (queue paintQueue) Len() int { return len(queue) }
func (queue paintQueue) Less(first int, second int) bool {
	if queue[first].time != queue[second].time {
		return queue[first].time > queue[second].time
	}
	return queue[first].order < queue[second].order
}
func (queue paintQueue) Swap(first int, second int) {
	queue[first], queue[second] = queue[second], queue[first]
}
func (queue *paintQueue) Push(commit any) { *queue = append(*queue, commit.(*paintedCommit)) }
func (queue *paintQueue) Pop() any {
	last := (*queue)[len(*queue)-1]
	*queue = (*queue)[:len(*queue)-1]
	return last
}

// paintedHistory is what a walk from a candidate and a base found.
type paintedHistory struct {
	// brought are the commits the walk found reached from the candidate and not from the base, the candidate first.
	// It holds every commit the candidate brings, and a clock gone wrong can add one the base holds.
	brought []BroughtCommit
	// held says the walk found the base reaching the candidate itself, which is always so when it says it.
	held bool
	// baseReached says the candidate's own walk reached the base, so the candidate descends from it and is none of its
	// ancestors, which is always so when it says it.
	baseReached bool
}

// holds says whether base reaches candidate, exactly, whatever the clocks say. The walk in time order answers when
// it can prove its answer: the base's paint reaching the candidate proves it held, and the candidate's walk reaching
// the base proves it isn't, since a commit that descends from the base is none of its ancestors. Otherwise, as for a
// candidate that forked from the base's line, it reads the base's whole history, and wholeHistory says so.
func (read commitWalk) holds(base string, candidate string) (held bool, wholeHistory bool, failure error) {
	painted, failure := read.paint(candidate, base)
	if failure != nil {
		return false, false, failure
	}
	if painted.held || painted.baseReached {
		return painted.held, false, nil
	}
	reached := false
	failure = read.walkWhole(base, nil, func(name string, _ commitObject) bool {
		reached = name == candidate
		return !reached
	})
	return reached, true, failure
}

// exactBrought are the commits reachable from candidate and not from base, by the whole history's walk: every commit
// the base reaches, then the candidate's walk stopping there, in the order it meets them, the candidate first. It
// reads the base's whole history, so it answers only what the walk in time order can't prove.
func (read commitWalk) exactBrought(candidate string, base string) ([]BroughtCommit, error) {
	reachedFromBase := map[string]bool{}
	failure := read.walkWhole(base, nil, func(name string, _ commitObject) bool {
		reachedFromBase[name] = true
		return true
	})
	if failure != nil {
		return nil, failure
	}
	brought := []BroughtCommit{}
	failure = read.walkWhole(candidate, reachedFromBase, func(name string, commit commitObject) bool {
		brought = append(brought, broughtOf(name, commit))
		return true
	})
	if failure != nil {
		return nil, failure
	}
	return brought, nil
}

func broughtOf(name string, commit commitObject) BroughtCommit {
	return BroughtCommit{Name: name, Parents: commit.parents, Subject: subjectOf(commit.message), Message: commit.message}
}

// walkWhole reads every commit reachable from start that stop doesn't hold, start included, each once, breadth
// first, parents in order, and hands each to visit until visit answers false. A commit in stop is neither read nor
// walked past, and a shallow history's edge is walked to and not past. Any commit it can't read whole, a parent a
// history that isn't shallow there doesn't hold included, ends the walk with an error, never a shorter walk. It
// trusts no clock, and costs one read for each commit it reaches: from a long history's base, every commit it holds.
func (read commitWalk) walkWhole(start string, stop map[string]bool, visit func(name string, commit commitObject) bool) error {
	if stop[start] {
		return nil
	}
	seen := map[string]bool{start: true}
	queue := []string{start}
	for len(queue) > 0 {
		name := queue[0]
		queue = queue[1:]
		commit, failure := read.store.readCommit(name)
		if failure != nil {
			return failure
		}
		if !visit(name, commit) {
			return nil
		}
		if read.shallow[name] {
			continue
		}
		for _, parent := range commit.parents {
			if seen[parent] || stop[parent] {
				continue
			}
			seen[parent] = true
			queue = append(queue, parent)
		}
	}
	return nil
}

// paint walks from the candidate and the base together, as git's merge-base does (commit-reach.c,
// paint_down_to_common): one queue, the newest committer time first, each commit painted from the candidate's side,
// the base's, or both. A commit taken off the queue passes its paint to its parents, reading each the first time it
// is met; the base's paint also runs on through any commit already walked, so a commit walked as the candidate's
// alone is the base's once the base turns out to reach it. Each commit is read once, so reads grow with what the
// candidate brings and how far back it forked, not with the history's length.
//
// It stops as git's rev-list does for base..candidate (revision.c, limit_list and still_interesting): when nothing is
// queued, or when every commit still queued from the candidate's side is the base's too and the newest one queued is
// older than the last commit walked as the candidate's alone, then after paintSlop more commits.
//
// Time order is only a guess at the graph's order, so this walk's answers are used only where they hold whatever the
// clocks say. The base's paint passes only from a commit to its parents, so a commit it marks is the base's, and the
// candidate's walk can't stop before it meets every commit the candidate brings, since the commits between those and
// the candidate are the candidate's alone and keep it going. So held and baseReached are proofs, and brought holds
// every commit the candidate brings. What a wrong clock can do is stop the walk while a commit the base reaches, a
// merge stamped older than its own parents, still waits in the queue, leaving a commit beneath it marked the
// candidate's alone. Checking the clocks on the edges the walk reads can't see that: the backward clock is on an edge
// beneath the commit still waiting, which the walk never reads, however deep it hides. So holds and SubjectsFit turn
// to the whole history's walk for anything this walk can't prove, and neither answer depends on the clocks.
//
// A commit it can't read whole, a parent a history that isn't shallow there doesn't hold included, and a commit
// with no committer time to order it by, end the walk with an error, never a shorter walk. A shallow history's edge
// is walked to and not past.
func (read commitWalk) paint(candidate string, base string) (paintedHistory, error) {
	painted := map[string]*paintedCommit{}
	queue := &paintQueue{}
	// candidateOnly counts the queued commits painted from the candidate's side alone.
	candidateOnly := 0
	meet := func(name string) (*paintedCommit, error) {
		if met := painted[name]; met != nil {
			return met, nil
		}
		commit, failure := read.store.readCommit(name)
		if failure != nil {
			return nil, failure
		}
		if commit.committed == nil {
			return nil, fmt.Errorf("the commit %s holds no committer time to order the walk by", name)
		}
		met := &paintedCommit{name: name, commit: commit, time: *commit.committed, order: len(painted)}
		painted[name] = met
		heap.Push(queue, met)
		return met, nil
	}
	paintCandidate := func(commit *paintedCommit) {
		if commit.fromCandidate {
			return
		}
		commit.fromCandidate = true
		if commit.candidateOnly() && !commit.walked {
			candidateOnly++
		}
	}
	// paintBase paints a commit the base's and, through every commit already walked, its parents too. Every parent of
	// a walked commit has been met, so this reads nothing.
	paintBase := func(commit *paintedCommit) {
		pending := []*paintedCommit{commit}
		for len(pending) > 0 {
			current := pending[len(pending)-1]
			pending = pending[:len(pending)-1]
			if current.fromBase {
				continue
			}
			if current.candidateOnly() && !current.walked {
				candidateOnly--
			}
			current.fromBase = true
			if current.walked && !read.shallow[current.name] {
				for _, parent := range current.commit.parents {
					pending = append(pending, painted[parent])
				}
			}
		}
	}

	met, failure := meet(candidate)
	if failure != nil {
		return paintedHistory{}, failure
	}
	paintCandidate(met)
	if met, failure = meet(base); failure != nil {
		return paintedHistory{}, failure
	}
	paintBase(met)

	walked := []*paintedCommit{}
	slop := paintSlop
	var lastCandidateTime *int64
	for queue.Len() > 0 {
		commit := heap.Pop(queue).(*paintedCommit)
		commit.walked = true
		fromCandidateAlone := commit.candidateOnly()
		if fromCandidateAlone {
			candidateOnly--
			lastCandidateTime = &commit.time
			slop = paintSlop
			walked = append(walked, commit)
		}
		if !read.shallow[commit.name] {
			for _, name := range commit.commit.parents {
				parent, failure := meet(name)
				if failure != nil {
					return paintedHistory{}, failure
				}
				if fromCandidateAlone {
					paintCandidate(parent)
				} else {
					paintBase(parent)
				}
			}
		}
		if fromCandidateAlone {
			continue
		}
		// Still interesting, as revision.c's still_interesting asks it after each commit of the base's.
		if queue.Len() == 0 {
			break
		}
		if candidateOnly > 0 || (lastCandidateTime != nil && (*queue)[0].time >= *lastCandidateTime) {
			slop = paintSlop
			continue
		}
		slop--
		if slop == 0 {
			break
		}
	}

	answered := paintedHistory{brought: []BroughtCommit{}, held: painted[candidate].fromBase, baseReached: painted[base].fromCandidate}
	for _, commit := range walked {
		if !commit.fromBase {
			answered.brought = append(answered.brought, broughtOf(commit.name, commit.commit))
		}
	}
	return answered, nil
}
