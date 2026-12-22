// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"slices"
	"sync"
	"time"
)

// Indexer keeps the word index of every mailbox up to date (docs/SEARCH-INDEX.md, 4.5 to 4.7 and 4.9). It is one
// goroutine (Run), and nothing waits for it: a message it has not come to is searched by reading it.
//
// Its work is cut into pieces of at most a second (a merge or a purge of a large mailbox takes longer), and before
// each piece it takes the most urgent of all mailboxes:
//
//  1. purge: rewrite the files that hold words of removed messages, when its time has come;
//  2. sync: read the change log of a mailbox that changed, or reconcile when the log cannot tell;
//  3. flush: write the messages in memory as a segment, when the mailbox has been quiet and nothing is missing;
//  4. index: read messages, the newest first, the mailboxes taking turns;
//  5. fill: start on the older messages of a mailbox, when no mailbox has newer ones waiting.
//
// So a delivery or a removal in one mailbox does not wait until another, large one is indexed. After any error the
// mailbox is reconciled, some time later.
type Indexer struct {
	s     *Store
	log   *slog.Logger
	now   func() time.Time
	wakes chan struct{}

	// mu guards boxes and the three fields of each that wake sets. It is taken with a mailbox's lock held, so nothing
	// here takes a lock of the store with mu held. The other fields of a box are the goroutine's own.
	mu     sync.Mutex
	boxes  map[Mailbox]*indexBox
	status IndexerStatus

	listed bool
	turn   uint64
}

// Times of the indexer; tests change those that are variables.
const (
	// searchPurgeQuiet and searchPurgeLatest are when the words of a removed message go from the files: once the
	// mailbox had no change for the first, and at the latest the second after the removal. Decision D13 gives an hour;
	// the rest of it is for the work itself and for a first try that fails.
	searchPurgeQuiet  = 5 * time.Minute
	searchPurgeLatest = 50 * time.Minute
	searchPurgeBound  = time.Hour
	searchFlushQuiet  = 10 * time.Minute

	searchRetryFirst = 10 * time.Second // after an error; doubled with each one that follows
	searchRetryMost  = 5 * time.Minute
	searchIdle       = time.Minute // the longest sleep
	searchPiece      = time.Second // of indexing, before other mailboxes get a look
)

var (
	searchPieceMessages = 500 // the same, in messages
	// searchNewest is how many messages of a mailbox are indexed before the older ones of any.
	searchNewest = 500
	// A mailbox that a request used within searchYieldQuiet is in use. Each message waits for that to end, at most
	// searchYieldMost, so that a mailbox always in use is indexed too.
	searchYieldQuiet = 20 * time.Millisecond
	searchYieldMost  = 100 * time.Millisecond
)

// The limits of the memory budget (MK_MAIL_SEARCH_MEMORY).
const (
	DefaultSearchMemory int64 = 256 << 20
	MinSearchMemory     int64 = 16 << 20
	MaxSearchMemory     int64 = 64 << 30
)

// indexBox is what the indexer knows of one mailbox.
type indexBox struct {
	mb Mailbox

	// set by wake, under Indexer.mu
	changed   bool
	since     time.Time // the first change not looked at yet; zero when that is from before the start
	changedAt time.Time // the last change

	x         *SearchIndex
	state     string    // the change log is followed to here; "" asks for a reconcile
	missing   []string  // to be indexed, the newest last
	older     bool      // there are more, older ones, that a fill finds
	dead      bool      // words of removed messages are on disk
	deadSince time.Time // when the first of them was removed, or earlier; zero when that is not known
	fresh     bool      // messages are in no segment yet
	turn      uint64    // of the last piece of work

	// After an error nothing is done before retryAt. A purge that fails does not hold up the rest: it has a time of its
	// own, as it needs room on the disk for a whole segment where the other work goes on without.
	fails, purgeFails int
	retryAt, purgeAt  time.Time
}

// IndexerStatus is what /healthz shows as search_indexing.
type IndexerStatus struct {
	Waiting    int    `json:"waiting"`    // mailboxes with messages that are not indexed, or changes not looked at
	Indexed    uint64 `json:"indexed"`    // messages, since the start
	Unreadable uint64 `json:"unreadable"` // messages whose file could not be read; a search reads them
	Damaged    int64  `json:"damaged"`    // damaged parts of indexes, removed and made again
	Failing    int    `json:"failing"`    // mailboxes whose last piece of work failed
	LastError  string `json:"last_error,omitempty"`
	// PurgeWaiting are the mailboxes with words of removed messages on disk, PurgeOverdue those of them past the hour.
	PurgeWaiting int   `json:"purge_waiting"`
	PurgeOverdue int   `json:"purge_overdue"`
	MemoryBytes  int64 `json:"memory_bytes"`
	MemoryMax    int64 `json:"memory_max_bytes"`
}

// NewIndexer makes the store's indexer; memory is the budget for all open indexes. Call it once, before the store is
// used, so that no change is missed.
func NewIndexer(s *Store, memory int64, log *slog.Logger) (*Indexer, error) {
	if memory < MinSearchMemory || memory > MaxSearchMemory {
		return nil, errors.New("store: the memory for the search indexes must be 16 MiB to 64 GiB")
	}
	return newIndexer(s, memory, log), nil
}

func newIndexer(s *Store, memory int64, log *slog.Logger) *Indexer {
	ix := &Indexer{s: s, log: log, now: s.now, wakes: make(chan struct{}, 1), boxes: map[Mailbox]*indexBox{}}
	s.searchMu.Lock()
	s.searchMemory = memory
	s.searchMu.Unlock()
	// The rest of the status is zero until the first work, which /healthz can come before.
	ix.status.MemoryMax = memory
	s.searchTrouble = ix.wake // the index is marked then (isSuspect), so the sync reconciles
	s.OnChange(ix.wake)
	return ix
}

// wake notes a change of a mailbox. It is called with the mailbox's lock held.
func (ix *Indexer) wake(mb Mailbox) {
	now := ix.now()
	ix.mu.Lock()
	b := ix.boxes[mb]
	if b == nil {
		b = &indexBox{mb: mb}
		ix.boxes[mb] = b
	}
	b.changedAt = now
	if !b.changed {
		b.changed, b.since = true, now
	}
	ix.mu.Unlock()
	select {
	case ix.wakes <- struct{}{}:
	default:
	}
}

// Status reports the work that waits and the counters.
func (ix *Indexer) Status() IndexerStatus {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	return ix.status
}

// Run indexes until ctx ends, and returns after the piece of work it is in.
func (ix *Indexer) Run(ctx context.Context) {
	for ctx.Err() == nil {
		if !ix.listed {
			ix.list()
		}
		did, wait := ix.step(ctx)
		if did {
			continue
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
		case <-ix.wakes:
		case <-t.C:
		}
		t.Stop()
	}
}

// list takes up the mailboxes there are at the start; a later one tells of itself when it is made.
func (ix *Indexer) list() {
	var all []Mailbox
	tenants, err := ix.s.Tenants()
	for _, t := range tenants {
		ids, terr := ix.s.MailboxIDs(t)
		err = errors.Join(err, terr)
		for _, id := range ids {
			all = append(all, Mailbox{Tenant: t, ID: id})
		}
	}
	now := ix.now()
	ix.mu.Lock()
	for _, mb := range all {
		b := ix.boxes[mb]
		if b == nil {
			b = &indexBox{mb: mb, changedAt: now}
			ix.boxes[mb] = b
		}
		if b.x == nil {
			b.changed, b.since = true, time.Time{} // a message may have been removed before the start
		}
	}
	ix.mu.Unlock()
	if err != nil { // the rest is tried again
		ix.log.Error("search indexing: the store's mailboxes cannot be listed", "error", err.Error())
		return
	}
	ix.listed = true
}

// The pieces of work, the most urgent first.
const (
	jobPurge = iota
	jobSync
	jobFlush
	jobIndex
	jobFill
	jobNone
)

// next is the box's next piece of work, or jobNone and the time to look again; zero is when it changes. Call it with
// mu held.
func (b *indexBox) next(now time.Time) (job int, at time.Time) {
	if b.retryAt.After(now) {
		return jobNone, b.retryAt
	}
	sooner := func(t time.Time) {
		if at.IsZero() || t.Before(at) {
			at = t
		}
	}
	if b.dead {
		due := b.changedAt.Add(searchPurgeQuiet)
		if latest := b.deadSince.Add(searchPurgeLatest); latest.Before(due) {
			due = latest
		}
		if b.purgeAt.After(due) {
			due = b.purgeAt
		}
		if !due.After(now) {
			return jobPurge, now
		}
		sooner(due)
	}
	if b.changed {
		return jobSync, now
	}
	switch {
	case len(b.missing) > 0:
		return jobIndex, now
	case b.older:
		return jobFill, now
	case b.fresh:
		due := b.changedAt.Add(searchFlushQuiet)
		if !due.After(now) {
			return jobFlush, now
		}
		sooner(due)
	}
	return jobNone, at
}

// step does the most urgent piece of work. Without any it answers false and how long there will be none, unless a
// mailbox changes.
func (ix *Indexer) step(ctx context.Context) (did bool, wait time.Duration) {
	now := ix.now()
	ix.mu.Lock()
	best, bestJob, until := (*indexBox)(nil), jobNone, now.Add(searchIdle)
	for _, b := range ix.boxes {
		job, at := b.next(now)
		if job == jobNone {
			if !at.IsZero() && at.Before(until) {
				until = at
			}
			continue
		}
		if job < bestJob || job == bestJob && b.turn < best.turn {
			best, bestJob = b, job
		}
	}
	if best == nil {
		ix.report(now)
		ix.mu.Unlock()
		return false, until.Sub(now)
	}
	since := now // when what this piece finds removed was removed, at the earliest
	if best.changed {
		since = best.since
	}
	if bestJob == jobSync { // what changes from here on is for the next time
		best.changed, best.since = false, time.Time{}
	}
	ix.turn++
	best.turn = ix.turn
	ix.mu.Unlock()

	var err error
	switch bestJob {
	case jobPurge:
		err = best.x.Purge()
	case jobSync:
		err = ix.sync(best, since)
	case jobFlush:
		err = best.x.Flush()
	case jobIndex:
		err = ix.index(ctx, best)
	case jobFill:
		err = ix.reconcile(best, since, true)
	}
	ix.after(best, bestJob, since, err)
	ix.s.trimSearches(best.x)

	ix.mu.Lock()
	ix.report(ix.now())
	ix.mu.Unlock()
	return true, 0
}

// after settles a piece of work: what is left to do, and when after an error.
func (ix *Indexer) after(b *indexBox, job int, since time.Time, err error) {
	if b.x != nil {
		dead, fresh := b.x.counts()
		if dead > 0 && (!b.dead || since.Before(b.deadSince)) {
			b.deadSince = since
		}
		b.dead, b.fresh = dead > 0, fresh > 0
	}
	if err == nil {
		b.retryAt = time.Time{}
		if !b.dead {
			b.purgeFails, b.purgeAt = 0, time.Time{}
		}
		if job == jobFlush || job == jobIndex || len(b.missing) == 0 && !b.older {
			b.fails = 0 // not yet after a look at what is missing: the writing is what failed, and is still to come
		}
		return
	}
	if ix.s.gone(b.mb) || errors.Is(err, errNoMailbox) {
		ix.s.CloseSearch(b.mb)
		ix.mu.Lock()
		delete(ix.boxes, b.mb)
		ix.mu.Unlock()
		return
	}
	// What was found missing and what the index holds are no longer sure: reconcile.
	b.state, b.missing, b.older = "", nil, false
	if errors.Is(err, ErrSearchClosed) { // it is opened again, and finds its dead again
		if b.dead && b.deadSince.Before(since) {
			since = b.deadSince
		}
		b.x, b.dead, b.fresh = nil, false, false
	}
	ix.mu.Lock()
	if !b.changed || since.Before(b.since) {
		b.changed, b.since = true, since
	}
	ix.mu.Unlock()
	now := ix.now()
	if errors.Is(err, errSearchReplaced) { // no failure: the rebuild is done
		ix.log.Info("a search index was rebuilt by another process", "tenant", b.mb.Tenant, "mailbox", b.mb.ID)
		return
	}
	if errors.Is(err, ErrSearchBusy) {
		ix.log.Info("search indexing waits for a rebuild", "tenant", b.mb.Tenant, "mailbox", b.mb.ID)
		b.retryAt = now.Add(searchRetryFirst)
		return
	}
	fails, retryAt := &b.fails, &b.retryAt
	if job == jobPurge {
		fails, retryAt = &b.purgeFails, &b.purgeAt
	}
	wait := min(searchRetryFirst<<min(*fails, 10), searchRetryMost)
	*fails++
	*retryAt = now.Add(wait)
	ix.log.Error("search indexing failed; searches read the messages", "tenant", b.mb.Tenant, "mailbox", b.mb.ID,
		"purge", job == jobPurge, "retry_in", wait.String(), "error", err.Error())
	ix.mu.Lock()
	ix.status.LastError = err.Error()
	ix.mu.Unlock()
}

// report brings the status up to date. Call it with mu held.
func (ix *Indexer) report(now time.Time) {
	st := &ix.status
	st.Waiting, st.Failing, st.PurgeWaiting, st.PurgeOverdue = 0, 0, 0, 0
	for _, b := range ix.boxes {
		if b.changed || len(b.missing) > 0 || b.older {
			st.Waiting++
		}
		if b.fails+b.purgeFails > 0 {
			st.Failing++
		}
		if b.dead {
			st.PurgeWaiting++
			if now.Sub(b.deadSince) > searchPurgeBound {
				st.PurgeOverdue++
			}
		}
	}
	if st.Failing == 0 {
		st.LastError = ""
	}
	st.Damaged = ix.s.searchDamage.Load()
	st.MemoryBytes, st.MemoryMax = ix.s.searchMemoryUsed()
}

// searchMemoryUsed is what the open indexes take in memory, and the budget.
func (s *Store) searchMemoryUsed() (used, budget int64) {
	s.searchMu.Lock()
	defer s.searchMu.Unlock()
	for _, x := range s.searches {
		used += x.mem.Load()
	}
	return used, s.searchMemory
}

// errNoMailbox is a mailbox whose directory is not there any more.
var errNoMailbox = errors.New("store: the mailbox is not in the store")

// sync follows the mailbox's change log, and reconciles when it cannot tell what happened (4.6). A message that only
// changed its flags or folder is not looked at: nothing the index holds of it can change.
func (ix *Indexer) sync(b *indexBox, since time.Time) error {
	h := ix.s.opened(b.mb)
	if b.x == nil || b.state == "" || h == nil || b.x.isSuspect() {
		return ix.reconcile(b, since, false)
	}
	came, went, state, ok := h.messagesSince(b.state)
	if !ok {
		return ix.reconcile(b, since, false)
	}
	b.x.Remove(went...)
	if len(went) > 0 && len(b.missing) > 0 {
		// Its file is there still when removing it failed; indexed now, nothing would tell that it is dead.
		gone := make(map[string]bool, len(went))
		for _, blob := range went {
			gone[blob] = true
		}
		b.missing = slices.DeleteFunc(b.missing, func(blob string) bool { return gone[blob] })
	}
	b.missing = append(b.missing, came...)
	b.state = state
	return nil
}

// isSuspect reports whether a search found the index wrong since the last change of it.
func (x *SearchIndex) isSuspect() bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.suspect
}

// opened is the mailbox's handle when it is open.
func (s *Store) opened(mb Mailbox) *Handle {
	s.handlesMu.Lock()
	defer s.handlesMu.Unlock()
	return s.handles[mb]
}

// reconcile compares the index with the mailbox's messages (4.6). Of those it lacks it takes the newest; with all,
// every one. A mailbox nobody has opened yet is read from its files and not opened for this, as an open one stays in
// memory: it has no state to follow, so its first change reconciles it once more.
func (ix *Indexer) reconcile(b *indexBox, since time.Time, all bool) error {
	b.state, b.missing, b.older = "", nil, false
	if b.x == nil {
		x, err := ix.s.OpenSearch(b.mb)
		if errors.Is(err, fs.ErrNotExist) {
			return errNoMailbox
		}
		if err != nil {
			return err
		}
		b.x = x
	}

	var live []string
	var whole bool
	var err error
	state := ""
	if h := ix.s.opened(b.mb); h != nil {
		var msgs []Message
		msgs, whole, state = h.live()
		live = newestFirst(msgs)
	} else {
		var damaged []string
		if live, damaged, err = ix.s.savedBlobs(b.mb); err != nil {
			return err
		}
		whole = len(damaged) == 0
	}
	missing, err := b.x.Reconcile(live, whole)
	if err != nil {
		return err
	}
	if !all && len(missing) > searchNewest {
		missing, b.older = missing[:searchNewest], true
	}
	b.missing = slices.Clone(missing) // not the whole list kept for its first part
	slices.Reverse(b.missing)
	b.state = state
	return nil
}

// index reads the newest of the missing messages, for one piece of time.
func (ix *Indexer) index(ctx context.Context, b *indexBox) error {
	start := time.Now()
	var done, unreadable uint64
	defer func() {
		ix.mu.Lock()
		ix.status.Indexed += done
		ix.status.Unreadable += unreadable
		ix.mu.Unlock()
	}()
	for range searchPieceMessages {
		if len(b.missing) == 0 || time.Since(start) > searchPiece {
			return nil
		}
		ix.yield(ctx, b.mb)
		if ctx.Err() != nil {
			return nil
		}
		last := len(b.missing) - 1
		blob := b.missing[last]
		b.missing = b.missing[:last]
		r, err := ix.s.searchRecordOf(b.mb, blob)
		if errors.Is(err, fs.ErrNotExist) {
			continue // removed meanwhile; the change log tells
		}
		if err != nil { // a search reads it, as it does today; the next start tries again
			unreadable++
			ix.log.Warn("a message could not be read for the search index", "tenant", b.mb.Tenant, "mailbox", b.mb.ID, "blob", blob, "error", err.Error())
			continue
		}
		if err := b.x.add(r); err != nil {
			return err
		}
		done++
	}
	return nil
}

// yield waits while requests use the mailbox.
func (ix *Indexer) yield(ctx context.Context, mb Mailbox) {
	for start := time.Now(); ix.s.usedWithin(mb, searchYieldQuiet) && time.Since(start) < searchYieldMost; {
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Millisecond):
		}
	}
}
