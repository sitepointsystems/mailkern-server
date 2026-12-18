// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"

	"github.com/sitepointsystems/mailkern-server/mailserver/mailtext"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/searchindex"
)

// The word index of a mailbox (docs/SEARCH-INDEX.md, section 4):
//
//	search/manifest.json     the segments the index is made of
//	search/seg-<16 hex>.six  a segment (package searchindex), written once
//	search/fresh.log         the messages indexed since the last segment, also held in memory
//
// It is made from the message files and can always be made again, so nothing in it is ever the reason a mailbox
// cannot be read: a message it does not hold is searched by reading it, and Reconcile says which those are.
//
// A change goes: the new segment (tmp/, fsync, rename, fsync of the directory), the manifest the same way, the cut of
// the journal, the removal of the old files. So a crash leaves the index from before or the one from after, and at
// most files no manifest names and journal records a segment already holds; both go when the index is next opened.
// When a change fails, what is in memory is dropped and read again from disk before the next one. A damaged file is
// removed, not kept aside: it holds the words of messages, which must be gone when the messages are.

// When the messages in memory become a segment, and how many segments of about one size become one (4.6); tests
// lower them.
var (
	searchFlushMessages       = 2_000
	searchFlushBytes    int64 = 4 << 20
	searchMergeSegments       = 8
)

// maxSearchFiles is the segment files open at once, over all mailboxes, before the indexes used longest ago are
// dropped from memory.
var maxSearchFiles int64 = 512

var (
	// ErrSearchClosed is an index used after CloseSearch.
	ErrSearchClosed = errors.New("store: the search index is closed")
	// ErrSearchBusy is an index that another process is making anew (mk-admin search-rebuild).
	ErrSearchBusy = errors.New("store: another process is rebuilding the search index")
	// errSearchReplaced is an index that is not on disk as this process left it: another one rebuilt it.
	errSearchReplaced = errors.New("store: the search index was replaced on disk")
)

// SearchIndex is the open word index of a mailbox; the store has one for each. Its methods are safe for concurrent
// use, and a search never waits for a segment to be written, unless the index is not in memory, after a start or to stay
// within the budget (trimSearches): then the search reads it first. After an error from any of them the index may
// hold fewer messages than before: Reconcile tells which to index again.
//
// A change is made under a lock on the mailbox's directory, so mk-admin can rebuild an index next to mk-mail: until
// it is done every change here is ErrSearchBusy, and the first one after it is an error that asks for a Reconcile.
type SearchIndex struct {
	s  *Store
	mb Mailbox

	// for the budget: the memory and the open files it takes, and when it was last used (markUse)
	mem, files, lastUse atomic.Int64

	// write is held through a change. mu, taken inside it, guards the fields below it for Search: a change holds it
	// only to replace them, and reads them without it.
	write    sync.Mutex
	closed   bool
	locked   bool   // the lock on the directory is held between the changes too (RebuildSearch)
	manifest []byte // manifest.json as this process wrote or read it
	logBytes int64  // the length of fresh.log

	mu       sync.Mutex
	loaded   bool
	evicted  bool // dropped from memory for the budget; it held had messages
	had      int
	suspect  bool // a search met damage: the next change looks for it
	segments []*searchSegment
	fresh    *searchindex.Builder
	view     *searchindex.Segment        // fresh as a segment; nil after a change, until it is asked for
	held     map[searchindex.ID]place    // every message in segments and fresh
	dead     map[searchindex.ID]struct{} // those of them that are not in the mailbox any more
}

// OpenSearch opens the word index of a mailbox that is in the store: empty when it has none, and without what is
// damaged. Reconcile tells what it does not hold.
func (s *Store) OpenSearch(mb Mailbox) (*SearchIndex, error) {
	x, err := s.searchOf(mb)
	if err != nil {
		return nil, err
	}
	err = x.change(func() error { return nil })
	if err != nil && !errors.Is(err, errSearchReplaced) {
		return nil, err
	}
	return x, nil
}

// searchOf is the mailbox's index, not yet read.
func (s *Store) searchOf(mb Mailbox) (*SearchIndex, error) {
	dir, err := Path(s.root, Loc{Kind: KindMailbox, Mailbox: mb})
	if err != nil {
		return nil, err
	}
	if s.gone(mb) {
		return nil, ErrGone
	}
	if info, err := s.fs.Lstat(dir); err != nil {
		return nil, fmt.Errorf("store: %w", err)
	} else if !info.IsDir() {
		return nil, errors.New("store: a mailbox's path is not a directory")
	}
	s.searchMu.Lock()
	defer s.searchMu.Unlock()
	x := s.searches[mb]
	if x == nil {
		x = &SearchIndex{s: s, mb: mb, fresh: searchindex.NewBuilder(), dead: map[searchindex.ID]struct{}{}}
		if s.searches == nil {
			s.searches = map[Mailbox]*SearchIndex{}
		}
		s.searches[mb] = x
	}
	return x, nil
}

// lockSearch takes the lock under which a mailbox's index is changed. It is on the mailbox's directory, which
// nothing else locks, so there is no file to leave behind.
func (s *Store) lockSearch(mb Mailbox, wait bool) (unlock func(), err error) {
	dir, err := Path(s.root, Loc{Kind: KindMailbox, Mailbox: mb})
	if err != nil {
		return nil, err
	}
	unlock, ok, err := s.fs.Lock(dir, wait)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errNoMailbox
	}
	if err != nil {
		return nil, fmt.Errorf("store: the search index's lock: %w", err)
	}
	if !ok {
		return nil, ErrSearchBusy
	}
	return unlock, nil
}

// trimSearches drops the indexes used longest ago from memory until the rest is within the budget. keep stays,
// whatever it takes, and so does one that is being used. What a dropped one held is on disk, and which of its
// messages are dead is kept.
func (s *Store) trimSearches(keep *SearchIndex) {
	s.searchMu.Lock()
	defer s.searchMu.Unlock()
	if s.searchMemory == 0 {
		return
	}
	var mem, files int64
	var open []*SearchIndex
	for _, x := range s.searches {
		if n := x.mem.Load(); n > 0 {
			open = append(open, x)
			mem += n
			files += x.files.Load()
		}
	}
	slices.SortFunc(open, func(a, b *SearchIndex) int { return cmp.Compare(a.lastUse.Load(), b.lastUse.Load()) })
	for _, x := range open {
		if mem <= s.searchMemory && files <= maxSearchFiles {
			return
		}
		m, f := x.mem.Load(), x.files.Load()
		if x != keep && x.evict() {
			mem -= m
			files -= f
		}
	}
}

// evict drops the index from memory, unless it is in use.
func (x *SearchIndex) evict() bool {
	if !x.write.TryLock() {
		return false
	}
	defer x.write.Unlock()
	if !x.mu.TryLock() {
		return false
	}
	defer x.mu.Unlock()
	if !x.loaded || x.suspect { // the next change has to look at it first
		return false
	}
	had := len(x.held)
	x.drop()
	x.evicted, x.had = true, had
	return true
}

// CloseSearch closes a mailbox's index, after the change it is in; every later change of it is ErrSearchClosed.
func (s *Store) CloseSearch(mb Mailbox) {
	s.searchMu.Lock()
	x := s.searches[mb]
	delete(s.searches, mb)
	s.searchMu.Unlock()
	if x != nil {
		x.write.Lock()
		defer x.write.Unlock()
		x.closed = true
		x.unload()
	}
}

// change carries out f, one change of the index.
func (x *SearchIndex) change(f func() error) error {
	x.write.Lock()
	defer x.write.Unlock()
	if x.closed {
		return ErrSearchClosed
	}
	if x.s.gone(x.mb) {
		return ErrGone
	}
	if !x.locked {
		unlock, err := x.s.lockSearch(x.mb, false)
		if err != nil {
			return err
		}
		defer unlock()
	}
	markUse(&x.lastUse)
	if err := x.current(); err != nil {
		return err
	}
	x.mu.Lock()
	suspect := x.suspect
	x.suspect = false
	x.mu.Unlock()
	if suspect {
		if dropped, err := x.dropDamaged(); err != nil {
			x.unload()
			return err
		} else if dropped {
			return fmt.Errorf("store: part of the search index is dropped: %w", searchindex.ErrCorrupt)
		}
	}
	err := f()
	if errors.Is(err, searchindex.ErrCorrupt) {
		if _, derr := x.dropDamaged(); derr != nil {
			x.unload()
			return errors.Join(err, derr)
		}
	} else if err != nil {
		x.unload()
	}
	return err
}

// current brings into memory what is on disk. It is errSearchReplaced when that is not what this process left there,
// and the caller may take the index to hold more than it does.
func (x *SearchIndex) current() error {
	if x.loaded {
		f, _, err := x.s.openSearchFile(Loc{Kind: KindSearchManifest, Mailbox: x.mb})
		var now []byte
		if err == nil {
			now, err = io.ReadAll(io.LimitReader(f, maxSearchManifest+1))
			f.Close()
		}
		if err == nil && bytes.Equal(now, x.manifest) {
			return nil
		}
		x.unload()
		if err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, searchindex.ErrCorrupt) {
			return fmt.Errorf("store: %w", err)
		}
		return errSearchReplaced
	}
	evicted, had := x.evicted, x.had
	if err := x.load(); err != nil {
		return err
	}
	if evicted && len(x.held) != had {
		return errSearchReplaced
	}
	return nil
}

// unload forgets what is in memory except which messages are dead. Until the next change reads the disk again, a
// search finds an index without messages.
func (x *SearchIndex) unload() {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.drop()
}

// drop is unload with mu held.
func (x *SearchIndex) drop() {
	for _, sg := range x.segments {
		sg.file.Close()
	}
	x.loaded, x.evicted, x.suspect = false, false, false
	x.segments, x.fresh, x.view, x.held = nil, searchindex.NewBuilder(), nil, nil
	x.measure()
}

// measure notes what the index takes, for the budget. Call it with mu held.
func (x *SearchIndex) measure() {
	const perHeld = 48 // an id, its place in the index and its room in the map
	mem := x.fresh.Memory() + perHeld*int64(len(x.held))
	for _, sg := range x.segments {
		mem += sg.Memory()
	}
	if x.view != nil {
		mem += x.view.Size() + x.view.Memory()
	}
	x.mem.Store(mem)
	x.files.Store(int64(len(x.segments)))
}

// publish makes segments and fresh the index, which changes nothing on disk.
func (x *SearchIndex) publish(segments []*searchSegment, fresh *searchindex.Builder) error {
	view, err := freshSegment(fresh)
	if err != nil {
		return err
	}
	held := map[searchindex.ID]place{}
	for i, seg := range append(parts(segments), view) {
		for n := range seg.Len() {
			held[seg.ID(n)] = place{int32(i), int32(n)}
		}
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	x.loaded, x.evicted, x.segments, x.fresh, x.view, x.held = true, false, segments, fresh, view, held
	x.measure()
	for id := range x.dead {
		if _, ok := held[id]; !ok {
			delete(x.dead, id)
		}
	}
	return nil
}

func parts(segments []*searchSegment) []*searchindex.Segment {
	out := make([]*searchindex.Segment, 0, len(segments)+1)
	for _, sg := range segments {
		out = append(out, sg.Segment)
	}
	return out
}

// freshSegment is the messages in memory as a segment, so they answer a search, and are merged, as the others are.
func freshSegment(b *searchindex.Builder) (*searchindex.Segment, error) {
	var buf strings.Builder
	if err := b.Write(&buf); err != nil {
		return nil, err
	}
	return searchindex.Open(strings.NewReader(buf.String()), int64(buf.Len()))
}

// load reads the index from disk and puts right what a crash or damage left (4.8).
func (x *SearchIndex) load() (err error) {
	files, err := x.s.readSearch(x.mb)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			files.close()
		}
	}()
	for _, d := range files.damaged {
		x.logDamage(d)
	}
	if files.outdated {
		x.s.log.Info("search index of an earlier version; it is made anew", "tenant", x.mb.Tenant, "mailbox", x.mb.ID, "version", searchVersion)
	}
	if files.unknown > 0 {
		x.s.log.Warn("unknown files in a search index", "tenant", x.mb.Tenant, "mailbox", x.mb.ID, "files", files.unknown)
	}
	if !files.valid {
		// No index, or one of another version. Its journal goes first: beside a new manifest it would count.
		files.records, files.logGood = nil, 0
	} else if files.logGood < files.logSize {
		x.s.log.Warn("the end of a search index's journal was dropped", "tenant", x.mb.Tenant, "mailbox", x.mb.ID,
			"kept_bytes", files.logGood, "dropped_bytes", files.logSize-files.logGood)
	}
	x.manifest, x.logBytes = files.manifest, files.logSize
	if err := x.cutLog(files.logGood); err != nil {
		return err
	}
	if !files.valid || len(files.damaged) > 0 {
		if err := x.writeManifest(files.segments); err != nil {
			return err
		}
	}
	fresh, kept, err := freshFrom(files.segments, files.records, nil)
	if err != nil {
		return err
	}
	if len(kept) < len(files.records) { // a flush that did not come to cut the journal
		if err := x.writeLog(kept); err != nil {
			return err
		}
	}
	if err := x.removeSegments(files.extra); err != nil {
		return err
	}
	return x.publish(files.segments, fresh)
}

func (x *SearchIndex) logDamage(what string) {
	x.s.searchDamage.Add(1)
	x.s.log.Error("search index damaged; its messages are to be indexed again", "tenant", x.mb.Tenant, "mailbox", x.mb.ID, "damage", what)
}

// freshFrom gathers the messages of records that none of segments holds and that are not in without; kept are their
// records.
func freshFrom(segments []*searchSegment, records []searchRecord, without map[searchindex.ID]struct{}) (b *searchindex.Builder, kept []searchRecord, err error) {
	seen := map[searchindex.ID]struct{}{}
	for _, sg := range segments {
		for n := range sg.Len() {
			seen[sg.ID(n)] = struct{}{}
		}
	}
	b = searchindex.NewBuilder()
	for _, r := range records {
		id, _ := searchID(r.Blob)
		_, have := seen[id]
		_, out := without[id]
		if have || out {
			continue
		}
		seen[id] = struct{}{}
		if err := b.Add(id, r.Row, r.Keys); err != nil {
			return nil, nil, fmt.Errorf("store: %w", err)
		}
		kept = append(kept, r)
	}
	return b, kept, nil
}

// Search calls f with the segments of the index as it is now, the last of them in memory, and with held, which
// reports whether the index holds a message. A message it does not hold has to be searched by reading it. A segment
// can still hold messages that are not in the mailbox any more. The index does not change before f returns, and
// neither argument is of use after. An ErrCorrupt that f returns is remembered: the next change drops the damage,
// and the indexer is told.
func (x *SearchIndex) Search(f func(segments []*searchindex.Segment, held func(blob string) bool) error) error {
	return x.look(func(segments []*searchindex.Segment) error {
		return f(segments, func(blob string) bool { _, ok := x.placeOf(blob); return ok })
	})
}

// place is where the index holds a message: in which of its segments, the last of them in memory, under which number.
type place struct{ segment, number int32 }

// placeOf is the place of a message that is not dead. Call it with mu held.
func (x *SearchIndex) placeOf(blob string) (place, bool) {
	id, ok := searchID(blob)
	if !ok {
		return place{}, false
	}
	at, held := x.held[id]
	_, dead := x.dead[id]
	return at, held && !dead
}

// look is Search without held; f runs with mu held.
func (x *SearchIndex) look(f func(segments []*searchindex.Segment) error) error {
	x.mu.Lock()
	loaded := x.loaded
	x.mu.Unlock()
	if !loaded {
		// Dropped from memory, or not read yet since the start. One that cannot be read holds nothing, and the messages
		// are read.
		if err := x.change(func() error { return nil }); errors.Is(err, errSearchReplaced) {
			x.mu.Lock()
			x.suspect = true // so the indexer reconciles
			x.mu.Unlock()
			x.trouble()
		}
		x.s.trimSearches(x)
	}
	markUse(&x.lastUse)
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.view == nil {
		view, err := freshSegment(x.fresh)
		if err != nil {
			return err
		}
		x.view = view
		x.measure()
	}
	err := f(append(parts(x.segments), x.view))
	if errors.Is(err, searchindex.ErrCorrupt) {
		x.suspect = true
		x.trouble()
	}
	return err
}

// trouble tells the indexer that the index may hold less than it should.
func (x *SearchIndex) trouble() {
	if x.s.searchTrouble != nil {
		x.s.searchTrouble(x.mb)
	}
}

// Reconcile compares the index with live, the blob ids of the mailbox's messages (Handle.LiveBlobs), and returns
// those it does not hold, in their order. What it holds and is not in live is dead from now on. With all false live
// may lack messages (a folder that cannot be read), and nothing is taken for dead that was not already.
func (x *SearchIndex) Reconcile(live []string, all bool) ([]string, error) {
	var missing []string
	compare := func() error {
		missing = nil
		ids := make(map[searchindex.ID]struct{}, len(live))
		for _, blob := range live {
			id, ok := searchID(blob)
			if !ok {
				return errBadID
			}
			ids[id] = struct{}{}
			if _, ok := x.held[id]; !ok {
				missing = append(missing, blob)
			}
		}
		x.mu.Lock()
		defer x.mu.Unlock()
		for id := range x.held {
			if _, ok := ids[id]; ok {
				delete(x.dead, id)
			} else if all {
				x.dead[id] = struct{}{}
			}
		}
		return nil
	}
	var err error
	for range 3 {
		// damage that a search met is dropped now, or what is on disk is read again, and compare did not run
		err = x.change(compare)
		if !errors.Is(err, searchindex.ErrCorrupt) && !errors.Is(err, errSearchReplaced) {
			break
		}
	}
	return missing, err
}

// Index reads a message's file and adds the message, unless the index holds it already. The error wraps
// fs.ErrNotExist when the message is gone.
func (x *SearchIndex) Index(blob string) error {
	r, err := x.s.searchRecordOf(x.mb, blob)
	if err != nil {
		return err
	}
	return x.add(r)
}

// searchRecordOf is what the index keeps of a message. One that the parser refuses has no words, as a search that
// reads it finds none. A panic of the parser is an error here: the indexer reads every message, and one of them must
// not stop mk-mail, at every start again.
func (s *Store) searchRecordOf(mb Mailbox, blob string) (_ searchRecord, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("store: reading the words of a message: panic: %v", p)
		}
	}()
	rc, err := s.openBlob(mb, blob)
	if err != nil {
		return searchRecord{}, err
	}
	defer rc.Close()
	f, ok := rc.(interface {
		io.ReaderAt
		Stat() (fs.FileInfo, error)
	})
	if !ok {
		return searchRecord{}, errors.New("store: a message cannot be read at an offset")
	}
	info, err := f.Stat()
	if err != nil {
		return searchRecord{}, fmt.Errorf("store: %w", err)
	}
	m, err := mailtext.Read(f, info.Size())
	if err != nil {
		return searchRecord{}, fmt.Errorf("store: %w", err)
	}
	return searchRecord{Blob: blob, Row: SearchRow(m.Summary()), Keys: m.Words().Keys()}, nil
}

// SearchRow is the row the index keeps of a message with this summary, for one it does not hold yet to sort among
// those it does.
func SearchRow(s mailtext.Summary) searchindex.Row {
	row := searchindex.Row{HasAttachment: s.HasAttachment, HasSent: s.HasSent, From: rowKey(s.FromKey), To: rowKey(s.ToKey), Subject: rowKey(s.SubjectKey),
		FailedChecks: s.FailedChecks}
	if s.Unsubscribe && utf8.ValidString(s.Sender) && len(s.Sender) <= searchindex.MaxSenderBytes {
		row.Unsubscribe, row.Sender, row.SenderName = true, s.Sender, rowKey(s.SenderName)
	}
	if s.HasSent {
		row.Sent = s.Sent.Unix()
	}
	return row
}

// rowKey is a sort key as a segment keeps it, and the same before and after its way through the journal, as JSON holds
// valid UTF-8 only.
func rowKey(s string) string {
	return searchindex.CutSortKey(strings.ToValidUTF8(s[:min(len(s), 4*searchindex.MaxSortKeyBytes)], "�"))
}

func (x *SearchIndex) add(r searchRecord) error {
	id, ok := searchID(r.Blob)
	if !ok {
		return errBadID
	}
	frame, err := encodeSearchRecord(r)
	if err != nil {
		return err
	}
	return x.change(func() error {
		if _, ok := x.held[id]; ok {
			x.mu.Lock()
			delete(x.dead, id) // the message came back, and a message's file never changes
			x.mu.Unlock()
			return nil
		}
		// No fsync: what a crash loses, the reconcile finds (4.6).
		p, _ := Path(x.s.root, Loc{Kind: KindSearchLog, Mailbox: x.mb})
		w, err := x.s.fs.Append(p)
		if err != nil {
			return fmt.Errorf("store: %w", err)
		}
		_, err = w.Write(frame)
		if cerr := w.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return fmt.Errorf("store: %w", err)
		}
		x.logBytes += int64(len(frame))
		x.mu.Lock()
		x.held[id] = place{int32(len(x.segments)), int32(x.fresh.Len())}
		err = x.fresh.Add(id, r.Row, r.Keys)
		x.view = nil
		x.measure()
		x.mu.Unlock()
		if err != nil {
			return fmt.Errorf("store: %w", err)
		}
		if x.fresh.Len() >= searchFlushMessages || x.logBytes >= searchFlushBytes {
			return x.flush()
		}
		return nil
	})
}

// Remove marks messages that left the mailbox: they count as not held, and the next merge or Purge leaves them out
// of the files.
func (x *SearchIndex) Remove(blobs ...string) {
	x.write.Lock()
	defer x.write.Unlock()
	x.mu.Lock()
	defer x.mu.Unlock()
	for _, blob := range blobs {
		id, ok := searchID(blob)
		if _, held := x.held[id]; ok && (held || !x.loaded) { // load forgets those it does not hold
			x.dead[id] = struct{}{}
		}
	}
}

// counts are the dead messages whose words are still on disk, and the messages that are in no segment yet. Both are
// 0 for an index that is not in memory, except the dead.
func (x *SearchIndex) counts() (dead, fresh int) {
	x.mu.Lock()
	defer x.mu.Unlock()
	return len(x.dead), x.fresh.Len()
}

// Flush writes the messages in memory as a segment, and merges the segments when there are enough of one size. An
// added message is safe without it: it is for a mailbox that has been quiet.
func (x *SearchIndex) Flush() error { return x.change(x.flush) }

func (x *SearchIndex) flush() error {
	if x.fresh.Len() > 0 {
		if err := x.replace(nil, true); err != nil {
			return err
		}
	}
	for {
		due := mergeDue(x.segments)
		if due == nil {
			return nil
		}
		if err := x.replace(due, false); err != nil {
			return err
		}
	}
}

// mergeDue is the segments to merge into one: all of about one size when they are enough, else none.
func mergeDue(segments []*searchSegment) []*searchSegment {
	bySize := map[int][]*searchSegment{}
	for _, sg := range segments {
		size := 0
		for limit := searchFlushMessages; sg.Len() > limit; limit *= searchMergeSegments {
			size++
		}
		bySize[size] = append(bySize[size], sg)
	}
	for _, same := range bySize {
		if len(same) >= searchMergeSegments {
			return same
		}
	}
	return nil
}

// Purge rewrites every file that holds a word of a dead message, without it (4.7). The indexer calls it within the
// time decision D13 allows.
func (x *SearchIndex) Purge() error {
	return x.change(func() error {
		for _, sg := range slices.Clone(x.segments) {
			if x.countLive(sg.Segment) == sg.Len() {
				continue
			}
			if err := x.replace([]*searchSegment{sg}, false); err != nil {
				return err
			}
		}
		if len(x.dead) == 0 {
			return nil
		}
		// the rest are in memory and in the journal
		f, _, err := x.s.openSearchFile(Loc{Kind: KindSearchLog, Mailbox: x.mb})
		if err != nil {
			return fmt.Errorf("store: %w", err)
		}
		records, _, err := readSearchRecords(f)
		f.Close()
		if err != nil {
			return fmt.Errorf("store: %w", err)
		}
		fresh, kept, err := freshFrom(x.segments, records, x.dead)
		if err != nil {
			return err
		}
		if err := x.writeLog(kept); err != nil {
			return err
		}
		return x.publish(x.segments, fresh)
	})
}

// Reset empties the index, for a rebuild.
func (x *SearchIndex) Reset() error {
	return x.change(func() error { return x.commit(nil, searchindex.NewBuilder()) })
}

// countLive is how many messages of a segment are not dead.
func (x *SearchIndex) countLive(seg *searchindex.Segment) int {
	live := 0
	for n := range seg.Len() {
		if _, dead := x.dead[seg.ID(n)]; !dead {
			live++
		}
	}
	return live
}

// replace puts one new segment in the place of old, and of the messages in memory when fresh is set, without the
// dead messages; none when no other is left.
func (x *SearchIndex) replace(old []*searchSegment, fresh bool) error {
	from, builder := parts(old), x.fresh
	if fresh {
		view, err := freshSegment(x.fresh)
		if err != nil {
			return err
		}
		from, builder = append(from, view), searchindex.NewBuilder()
	}
	live := 0
	for _, seg := range from {
		live += x.countLive(seg)
	}
	segments := slices.DeleteFunc(slices.Clone(x.segments), func(sg *searchSegment) bool { return slices.Contains(old, sg) })
	if live == 0 {
		return x.commit(segments, builder)
	}
	id := newSegmentID()
	p, _ := Path(x.s.root, Loc{Kind: KindSearchSegment, Mailbox: x.mb, Segment: id})
	err := x.s.writeAtomic(p, func(w io.Writer) error {
		_, err := searchindex.Merge(w, from, func(id searchindex.ID) bool { _, dead := x.dead[id]; return dead })
		return err
	})
	if err != nil {
		return err
	}
	made, err := x.s.openSegment(x.mb, id)
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	if err := x.commit(append(segments, made), builder); err != nil {
		if !slices.Contains(x.segments, made) {
			made.file.Close()
		}
		return err
	}
	return nil
}

// commit makes segments, whose files are durable, and builder the index: the manifest, then the cut of the journal
// when builder is empty, then the removal of the files that are no part of it any more.
func (x *SearchIndex) commit(segments []*searchSegment, builder *searchindex.Builder) error {
	if err := x.writeManifest(segments); err != nil {
		return err
	}
	old := slices.DeleteFunc(slices.Clone(x.segments), func(sg *searchSegment) bool { return slices.Contains(segments, sg) })
	if err := x.publish(segments, builder); err != nil {
		return err
	}
	var ids []string
	for _, sg := range old { // no search has them any more
		sg.file.Close()
		ids = append(ids, sg.id)
	}
	if builder.Len() == 0 {
		if err := x.cutLog(0); err != nil {
			return err
		}
	}
	return x.removeSegments(ids)
}

// dropDamaged reads every segment whole and leaves the damaged ones out of the index.
func (x *SearchIndex) dropDamaged() (bool, error) {
	var good []*searchSegment
	for _, sg := range x.segments {
		err := sg.Check()
		switch {
		case err == nil:
			good = append(good, sg)
		case errors.Is(err, searchindex.ErrCorrupt):
			x.logDamage("segment " + sg.id + ": " + err.Error())
		default:
			return false, fmt.Errorf("store: %w", err)
		}
	}
	if len(good) == len(x.segments) {
		return false, nil
	}
	return true, x.commit(good, x.fresh)
}

func (x *SearchIndex) writeManifest(segments []*searchSegment) error {
	m := searchManifest{Version: searchVersion, ID: newSegmentID(), Segments: []string{}}
	for _, sg := range segments {
		m.Segments = append(m.Segments, sg.id)
	}
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	p, _ := Path(x.s.root, Loc{Kind: KindSearchManifest, Mailbox: x.mb})
	if err := x.s.writeAtomic(p, func(w io.Writer) error { _, err := w.Write(data); return err }); err != nil {
		return err
	}
	x.manifest = data
	return nil
}

// cutLog cuts the journal to keep bytes, when it is longer.
func (x *SearchIndex) cutLog(keep int64) error {
	if x.logBytes > keep {
		p, _ := Path(x.s.root, Loc{Kind: KindSearchLog, Mailbox: x.mb})
		if err := x.s.fs.Truncate(p, keep); err != nil {
			return fmt.Errorf("store: %w", err)
		}
	}
	x.logBytes = keep
	return nil
}

// writeLog replaces the journal.
func (x *SearchIndex) writeLog(records []searchRecord) error {
	size := int64(0)
	p, _ := Path(x.s.root, Loc{Kind: KindSearchLog, Mailbox: x.mb})
	err := x.s.writeAtomic(p, func(w io.Writer) error {
		for _, r := range records {
			frame, err := encodeSearchRecord(r)
			if err != nil {
				return err
			}
			if _, err := w.Write(frame); err != nil {
				return err
			}
			size += int64(len(frame))
		}
		return nil
	})
	if err == nil {
		x.logBytes = size
	}
	return err
}

// removeSegments removes segment files that are no part of the index, and makes that durable.
func (x *SearchIndex) removeSegments(ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	dir, _ := Path(x.s.root, Loc{Kind: KindSearch, Mailbox: x.mb})
	for _, id := range ids {
		p, _ := Path(x.s.root, Loc{Kind: KindSearchSegment, Mailbox: x.mb, Segment: id})
		if err := x.s.fs.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("store: %w", err)
		}
	}
	if err := x.s.fs.SyncDir(dir); err != nil {
		return fmt.Errorf("store: %w", err)
	}
	return nil
}

// LiveBlobs are the blob ids of the mailbox's messages, newest first, each once; all is false when a folder cannot
// be read, and its messages are not among them.
func (h *Handle) LiveBlobs() (blobs []string, all bool) {
	msgs, all, _ := h.live()
	return newestFirst(msgs), all
}

// live is every message of the mailbox and the state they are of. It is the indexer's, so it does not count as a use
// of the mailbox.
func (h *Handle) live() (msgs []Message, all bool, state string) {
	h.mu.Mutex.Lock()
	defer h.mu.Unlock()
	all = true
	for _, fi := range h.list.Folders {
		f, err := h.folder(fi.ID)
		if err != nil {
			all = false
			continue
		}
		msgs = append(msgs, f.msgs...)
	}
	return msgs, all, h.changes.state()
}

// messagesSince are the messages that came and went since a state; ok is false when the change log cannot tell.
func (h *Handle) messagesSince(state string) (came, went []string, now string, ok bool) {
	h.mu.Mutex.Lock()
	defer h.mu.Unlock()
	c, err := h.changes.changes(&h.changes.emails, state, math.MaxInt, nil)
	return c.Created, c.Destroyed, c.NewState, err == nil
}

func newestFirst(msgs []Message) []string {
	slices.SortStableFunc(msgs, func(a, b Message) int { return b.InternalDate.Compare(a.InternalDate) })
	seen := make(map[string]bool, len(msgs))
	var blobs []string
	for _, m := range msgs {
		if !seen[m.Blob] { // in two folders after a move that a crash cut short (move.go)
			seen[m.Blob] = true
			blobs = append(blobs, m.Blob)
		}
	}
	return blobs
}
