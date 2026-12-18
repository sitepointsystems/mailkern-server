// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"archive/tar"
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/searchindex"
)

// smallSearch makes segments of 4 messages, and one of every 3 of a size.
func smallSearch(t testing.TB) {
	m, b, s := searchFlushMessages, searchFlushBytes, searchMergeSegments
	searchFlushMessages, searchMergeSegments = 4, 3
	t.Cleanup(func() { searchFlushMessages, searchFlushBytes, searchMergeSegments = m, b, s })
}

// searchMail appends n messages; each has a word of its own, one of three shared ones and one they all have.
func searchMail(t *testing.T, h *Handle, from, n int) []Message {
	t.Helper()
	var out []Message
	for i := from; i < from+n; i++ {
		out = append(out, appendText(t, h, h.Inbox(), fmt.Sprintf(
			"From: Ada <ada%d@example.com>\r\nSubject: Report %d\r\nDate: Sat, 5 Dec 2026 12:00:00 +0000\r\n\r\nunique%d shared%d everyone\r\n", i, i, i, i%3)))
	}
	return out
}

func openSearch(t *testing.T, s *Store, mb Mailbox) *SearchIndex {
	t.Helper()
	x, err := s.OpenSearch(mb)
	if err != nil {
		t.Fatal(err)
	}
	return x
}

// catchUp reconciles the index with the mailbox and indexes what is missing, as the indexer will; it returns how
// many messages that were.
func catchUp(t *testing.T, x *SearchIndex, h *Handle) int {
	t.Helper()
	live, all := h.LiveBlobs()
	missing, err := x.Reconcile(live, all)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range missing {
		if err := x.Index(b); err != nil {
			t.Fatal(err)
		}
	}
	return len(missing)
}

// answers is what the index says of the messages it holds: the messages of every key, and every message's row.
func answers(t *testing.T, x *SearchIndex, live []string, keys map[string]bool) (map[string][]string, map[string]searchindex.Row) {
	t.Helper()
	found, rows := map[string][]string{}, map[string]searchindex.Row{}
	err := x.Search(func(segs []*searchindex.Segment, held func(string) bool) error {
		for _, seg := range segs {
			for n := range seg.Len() {
				id := seg.ID(n)
				if b := fmt.Sprintf("%x", id[:]); held(b) {
					if _, twice := rows[b]; twice {
						t.Errorf("message %s is in the index twice", b)
					}
					rows[b] = seg.Row(n)
				}
			}
			for key := range keys {
				set := seg.NewSet()
				if err := seg.Exact(key, set); err != nil {
					return err
				}
				for n := range seg.Len() {
					id := seg.ID(n)
					if b := fmt.Sprintf("%x", id[:]); set.Has(n) && held(b) {
						found[key] = append(found[key], b)
					}
				}
			}
		}
		for _, b := range live {
			if !held(b) {
				t.Errorf("message %s is not held", b)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, ids := range found {
		slices.Sort(ids)
	}
	return found, rows
}

// wantWhole fails unless the index holds the mailbox's messages and answers every key as the messages themselves do.
func wantWhole(t *testing.T, when string, x *SearchIndex, h *Handle) {
	t.Helper()
	live, _ := h.LiveBlobs()
	want, rows, keys := map[string][]string{}, map[string]searchindex.Row{}, map[string]bool{"b never": true}
	for _, b := range live {
		r, err := h.s.searchRecordOf(h.mb, b)
		if err != nil {
			t.Fatal(err)
		}
		rows[b] = r.Row
		for _, k := range r.Keys {
			want[k], keys[k] = append(want[k], b), true
		}
	}
	for _, ids := range want {
		slices.Sort(ids)
	}
	got, gotRows := answers(t, x, live, keys)
	if !maps.EqualFunc(got, want, slices.Equal) {
		for k := range keys {
			if !slices.Equal(got[k], want[k]) {
				t.Errorf("%q: the index answers %v and the messages %v", k, got[k], want[k])
			}
		}
		t.Fatalf("%s: the index does not answer as the messages do", when)
	}
	if !maps.Equal(gotRows, rows) {
		t.Fatalf("%s: rows\n%v\nnot\n%v", when, gotRows, rows)
	}
}

// onlyItsFiles fails unless search/ holds the manifest's segments, the journal and nothing more, and tmp/ nothing.
func onlyItsFiles(t *testing.T, when string, s *Store, x *SearchIndex) {
	t.Helper()
	rep, err := s.CheckSearch(x.mb)
	if err != nil || len(rep.Damaged) > 0 || rep.Leftover > 0 || rep.Unknown > 0 || rep.DroppedBytes > 0 || rep.Segments != len(x.segments) {
		t.Fatalf("%s: %+v %v", when, rep, err)
	}
	if tmp, _ := os.ReadDir(filepath.Join(s.root, "tmp")); len(tmp) > 0 {
		t.Fatalf("%s: tmp holds %v", when, tmp)
	}
}

// onDisk reports whether any file of the index holds the text.
func onDisk(t *testing.T, s *Store, mb Mailbox, text string) bool {
	t.Helper()
	dir, _ := Path(s.root, Loc{Kind: KindSearch, Mailbox: mb})
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(data, []byte(text)) {
			return true
		}
	}
	return false
}

func TestSearchPaths(t *testing.T) {
	root := "/var/lib/mailkern-mail"
	dir := filepath.Join(root, "tenants", mbA.Tenant, "mailboxes", mbA.ID, "search")
	for want, l := range map[string]Loc{
		dir:                                 {Kind: KindSearch, Mailbox: mbA},
		filepath.Join(dir, "manifest.json"): {Kind: KindSearchManifest, Mailbox: mbA},
		filepath.Join(dir, "fresh.log"):     {Kind: KindSearchLog, Mailbox: mbA},
		filepath.Join(dir, "seg-0123456789abcdef.six"): {Kind: KindSearchSegment, Mailbox: mbA, Segment: "0123456789abcdef"},
	} {
		if got, err := Path(root, l); err != nil || got != want {
			t.Fatalf("%q %v, not %q", got, err, want)
		}
	}
	for _, seg := range []string{"", "0123456789abcde", "0123456789abcdef0", "0123456789ABCDEF", "../../0123456789", "0123456789abcde/", "0123456789abcdeg"} {
		if p, err := Path(root, Loc{Kind: KindSearchSegment, Mailbox: mbA, Segment: seg}); err == nil {
			t.Fatalf("segment %q gave %q", seg, p)
		}
	}
	if p, err := Path(root, Loc{Kind: KindSearch, Mailbox: Mailbox{Tenant: mbA.Tenant, ID: ".."}}); err == nil {
		t.Fatalf("%q", p)
	}
}

// The index follows the mailbox through flushes and merges, a move changes nothing, and it opens again as it was.
func TestSearchIndexLife(t *testing.T) {
	smallSearch(t)
	s := newTestStore(t, noSyncFS{})
	h := open(t, s, mbA)
	if _, err := s.OpenSearch(mbB); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("an index of a mailbox that is not there: %v", err)
	}
	x := openSearch(t, s, mbA)
	if again := openSearch(t, s, mbA); again != x {
		t.Fatal("two indexes of one mailbox")
	}
	for i := range 45 {
		searchMail(t, h, i, 1)
		if n := catchUp(t, x, h); n != 1 {
			t.Fatalf("message %d: %d to index", i, n)
		}
		if n := len(x.segments); n > 2*3 {
			t.Fatalf("message %d: %d segments", i, n)
		}
		wantWhole(t, fmt.Sprint("message ", i), x, h)
	}
	if x.fresh.Len() != 1 { // 45 in segments of 4
		t.Fatalf("%d in memory", x.fresh.Len())
	}
	onlyItsFiles(t, "at the end", s, x)

	msgs, _ := h.Messages(h.Inbox())
	archive, _ := h.FolderByName("Archive")
	if _, err := h.Move(h.Inbox(), msgs[3].UID, archive.ID); err != nil {
		t.Fatal(err)
	}
	before := s.BlobOpens()
	s = reopenStore(t, s)
	h, x = open(t, s, mbA), openSearch(t, s, mbA)
	if n := catchUp(t, x, h); n != 0 || s.BlobOpens() != 0 || before == 0 {
		t.Fatalf("after a restart and a move %d to index, %d files read", n, s.BlobOpens())
	}
	wantWhole(t, "after a restart", x, h)

	s.CloseSearch(mbA)
	if err := x.Flush(); !errors.Is(err, ErrSearchClosed) {
		t.Fatalf("%v", err)
	}
	answers(t, x, nil, nil) // a search finds nothing held, and does not fail
}

// A journal past its size becomes a segment however few its messages are.
func TestSearchFlushBySize(t *testing.T) {
	smallSearch(t)
	searchFlushBytes = 1
	s := newTestStore(t, noSyncFS{})
	h := open(t, s, mbA)
	searchMail(t, h, 0, 1)
	x := openSearch(t, s, mbA)
	catchUp(t, x, h)
	if len(x.segments) != 1 || x.fresh.Len() != 0 || x.logBytes != 0 {
		t.Fatalf("%d segments, %d in memory", len(x.segments), x.fresh.Len())
	}
}

// A removed message is not held at once, and after a purge no file has its words, wherever it was.
func TestSearchPurge(t *testing.T) {
	smallSearch(t)
	s := newTestStore(t, noSyncFS{})
	h := open(t, s, mbA)
	msgs := searchMail(t, h, 10, 10) // two segments and two messages in the journal
	x := openSearch(t, s, mbA)
	catchUp(t, x, h)
	if len(x.segments) != 2 || x.fresh.Len() != 2 {
		t.Fatalf("%d segments, %d in memory", len(x.segments), x.fresh.Len())
	}
	// one of each place goes: they are indexed in the order they came, as their dates are the same
	gone := []Message{msgs[0], msgs[4], msgs[9]}
	for _, m := range gone {
		if _, err := h.Expunge(h.Inbox(), []uint32{m.UID}); err != nil {
			t.Fatal(err)
		}
		x.Remove(m.Blob)
	}
	wantWhole(t, "before the purge", x, h)
	if !onDisk(t, s, mbA, "unique19") {
		t.Fatal("the test finds no words on disk")
	}
	if err := x.Purge(); err != nil {
		t.Fatal(err)
	}
	for _, word := range []string{"unique10", "unique14", "unique19", "ada10", msgs[9].Blob} {
		if onDisk(t, s, mbA, word) {
			t.Fatalf("%q is still on disk", word)
		}
	}
	if len(x.dead) != 0 {
		t.Fatalf("still dead: %v", x.dead)
	}
	wantWhole(t, "after the purge", x, h)
	onlyItsFiles(t, "after the purge", s, x)
	steps := len(x.segments)
	if err := x.Purge(); err != nil || len(x.segments) != steps {
		t.Fatalf("a purge of nothing: %v", err)
	}

	// everything goes: no segment is left, and the reconcile finds the dead without being told
	left, _ := h.Messages(h.Inbox())
	for _, m := range left {
		if _, err := h.Expunge(h.Inbox(), []uint32{m.UID}); err != nil {
			t.Fatal(err)
		}
	}
	// with a folder that cannot be read nothing is taken for dead
	if _, err := x.Reconcile(nil, false); err != nil || len(x.dead) != 0 {
		t.Fatalf("%v %v", x.dead, err)
	}
	catchUp(t, x, h)
	if err := x.Purge(); err != nil {
		t.Fatal(err)
	}
	if len(x.segments) != 0 || x.fresh.Len() != 0 || onDisk(t, s, mbA, "unique") {
		t.Fatal("words are left of an empty mailbox")
	}
	onlyItsFiles(t, "empty", s, x)
}

// noSyncFS leaves the fsyncs out: no test here turns the power off, and they take most of the time.
type noSyncFS struct{ osFS }

type noSyncFile struct{ file }

func (noSyncFile) Sync() error                          { return nil }
func (noSyncFS) SyncDir(string) error                   { return nil }
func (noSyncFS) Truncate(name string, size int64) error { return os.Truncate(name, size) }

func (n noSyncFS) Create(name string) (file, error) {
	f, err := n.osFS.Create(name)
	return noSyncFile{f}, err
}

func (n noSyncFS) Append(name string) (file, error) {
	f, err := n.osFS.Append(name)
	return noSyncFile{f}, err
}

// crashFS fails a step, or every step from one on: a disk that is gone. The fsyncs are steps too, and left out.
type crashFS struct{ *failFS }

func (c crashFS) SyncDir(string) error { return c.step("syncdir") }

func (c crashFS) Truncate(name string, size int64) error {
	if err := c.step("truncate"); err != nil {
		return err
	}
	return os.Truncate(name, size)
}

func (c crashFS) Create(name string) (file, error) { return c.open("create", name, noSyncFS{}.Create) }
func (c crashFS) Append(name string) (file, error) { return c.open("append", name, noSyncFS{}.Append) }

func (c crashFS) open(op, name string, open func(string) (file, error)) (file, error) {
	if err := c.step(op); err != nil {
		return nil, err
	}
	f, err := open(name)
	return failFile{c.failFS, f}, err
}

func (c crashFS) Remove(name string) error {
	if err := c.step("remove"); err != nil {
		return err
	}
	return c.osFS.Remove(name)
}

// The crash matrix of docs/SEARCH-INDEX.md, 4.8 and 5.3: each write, fsync, rename, cut and removal of a flush, a
// merge and a purge fails in turn, once and for good. After each the index works on in the same process, and opens
// again after a crash there: it reconciles, answers as the messages do, and no file is left that is not its own.
func TestSearchCrashMatrix(t *testing.T) {
	smallSearch(t)
	ops := []struct {
		name     string
		messages int // to index before
		expunge  []int
		do       func(*SearchIndex) error
		minSteps int
	}{
		{"flush", 7, nil, (*SearchIndex).Flush, 12},
		{"flush and merge", 11, []int{2}, (*SearchIndex).Flush, 24},
		{"purge", 10, []int{0, 4, 9}, (*SearchIndex).Purge, 30},
		{"reset", 10, nil, (*SearchIndex).Reset, 8},
	}
	for _, op := range ops {
		for _, forGood := range []bool{false, true} {
			for at := 1; ; at++ {
				ffs := &failFS{}
				s := newTestStore(t, crashFS{ffs})
				h := open(t, s, mbA)
				msgs := searchMail(t, h, 10, op.messages)
				x := openSearch(t, s, mbA)
				catchUp(t, x, h)
				for _, i := range op.expunge {
					if _, err := h.Expunge(h.Inbox(), []uint32{msgs[i].UID}); err != nil {
						t.Fatal(err)
					}
					x.Remove(msgs[i].Blob)
				}
				ffs.mu.Lock()
				ffs.n, ffs.steps = 0, nil
				if forGood {
					ffs.from = at
				} else {
					ffs.at = at
				}
				ffs.mu.Unlock()

				err := op.do(x)

				ffs.mu.Lock()
				failed, steps := ffs.failed, slices.Clone(ffs.steps)
				ffs.at, ffs.from = 0, 0
				ffs.mu.Unlock()
				when := fmt.Sprintf("%s, step %d (%s), for good %v", op.name, at, steps[min(at, len(steps))-1], forGood)
				if !failed {
					if err != nil {
						t.Fatalf("%s: no failure injected, yet %v", when, err)
					}
					if at-1 < op.minSteps {
						t.Fatalf("%s: only %d steps: %v", op.name, at-1, steps)
					}
					break
				}
				if !errors.Is(err, errInjected) {
					t.Fatalf("%s: the error is %v", when, err)
				}

				if forGood { // the process is gone too
					if s, err = newStore(s.root, noSyncFS{}, quiet()); err != nil {
						t.Fatal(err)
					}
					h, x = open(t, s, mbA), openSearch(t, s, mbA)
				} else {
					answers(t, x, nil, nil) // a search in between does not fail
				}
				catchUp(t, x, h)
				wantWhole(t, when, x, h)
				if op.name != "reset" {
					if err := op.do(x); err != nil {
						t.Fatalf("%s: again: %v", when, err)
					}
				}
				wantWhole(t, when+", again", x, h)
				onlyItsFiles(t, when, s, x)
				if op.name == "purge" {
					for _, i := range op.expunge {
						if onDisk(t, s, mbA, fmt.Sprintf("unique%d", 10+i)) {
							t.Fatalf("%s: the words of an expunged message are on disk", when)
						}
					}
				}
				s.CloseSearch(mbA)
			}
		}
	}
}

// A failed append to the journal loses nothing but that message, until it is indexed again.
func TestSearchAppendFails(t *testing.T) {
	smallSearch(t)
	for _, step := range []string{"append", "write", "close"} {
		ffs := &failFS{}
		s := newTestStore(t, crashFS{ffs})
		h := open(t, s, mbA)
		searchMail(t, h, 0, 6)
		x := openSearch(t, s, mbA)
		catchUp(t, x, h)
		m := searchMail(t, h, 6, 1)[0]
		ffs.mu.Lock()
		ffs.failOn = step
		ffs.mu.Unlock()
		if err := x.Index(m.Blob); !errors.Is(err, errInjected) {
			t.Fatalf("%s: %v", step, err)
		}
		ffs.mu.Lock()
		ffs.failOn = ""
		ffs.mu.Unlock()
		if n := catchUp(t, x, h); n > 1 {
			t.Fatalf("%s: %d to index again", step, n)
		}
		wantWhole(t, step, x, h)
		onlyItsFiles(t, step, s, x)
	}
}

// The delivery path's promise (4.6): a message indexed without a flush costs no fsync.
func TestSearchIndexDoesNotSync(t *testing.T) {
	ffs := &failFS{}
	s := newTestStore(t, crashFS{ffs})
	h := open(t, s, mbA)
	x := openSearch(t, s, mbA)
	m := searchMail(t, h, 0, 1)[0]
	ffs.mu.Lock()
	ffs.steps = nil
	ffs.mu.Unlock()
	if err := x.Index(m.Blob); err != nil {
		t.Fatal(err)
	}
	if want := []string{"append", "write", "close"}; !slices.Equal(ffs.steps, want) {
		t.Fatalf("%v, not %v", ffs.steps, want)
	}
}

// A journal cut or garbled anywhere gives the messages before that place, and the others are indexed again.
func TestSearchTornJournal(t *testing.T) {
	s := newTestStore(t, noSyncFS{})
	h := open(t, s, mbA)
	searchMail(t, h, 0, 3)
	catchUp(t, openSearch(t, s, mbA), h)
	s.CloseSearch(mbA)
	p, _ := Path(s.root, Loc{Kind: KindSearchLog, Mailbox: mbA})
	whole, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var ends []int // of the records
	_, good, err := readSearchRecords(bytes.NewReader(whole))
	if err != nil || good != int64(len(whole)) {
		t.Fatalf("%d of %d: %v", good, len(whole), err)
	}
	for at := 1; at <= len(whole); at++ {
		if _, good, _ := readSearchRecords(bytes.NewReader(whole[:at])); good == int64(at) {
			ends = append(ends, at)
		}
	}
	if len(ends) != 3 {
		t.Fatalf("records end at %v", ends)
	}
	try := func(when string, data []byte, missing int) {
		t.Helper()
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
		x := openSearch(t, s, mbA)
		defer s.CloseSearch(mbA)
		if n := catchUp(t, x, h); n != missing {
			t.Fatalf("%s: %d to index again, not %d", when, n, missing)
		}
		wantWhole(t, when, x, h)
		onlyItsFiles(t, when, s, x)
	}
	for _, cut := range []int{0, 1, 7, 8, 9, ends[0] - 1, ends[0], ends[0] + 5, ends[1], ends[2] - 1, ends[2]} {
		kept := 0
		for _, e := range ends {
			if e <= cut {
				kept++
			}
		}
		try(fmt.Sprint("cut at ", cut), whole[:cut], 3-kept)
		zeros := append(bytes.Clone(whole[:cut]), make([]byte, 100)...) // the length was written, the bytes were not
		try(fmt.Sprint("zeros from ", cut), zeros, 3-kept)
	}
	flipped := bytes.Clone(whole)
	flipped[ends[0]+20] ^= 1
	try("a byte of the second record", flipped, 2)
	huge := append(bytes.Clone(whole), 0xff, 0xff, 0xff, 0xff, 0, 0, 0, 0, 1)
	try("a length beyond the limit", huge, 0)
	bad := whole
	for _, r := range []searchRecord{{Blob: "../x"}, {Blob: blob, Keys: []string{""}}, {Blob: blob, Keys: []string{strings.Repeat("a", 67)}}} {
		frame, err := encodeSearchRecord(r)
		if err != nil {
			t.Fatal(err)
		}
		try(fmt.Sprintf("a record %+v", r), append(bytes.Clone(bad), frame...), 0)
	}
	try("the journal twice", append(bytes.Clone(whole), whole...), 0)
}

// Whatever file of the index is damaged or missing, the rest answers, the damage is removed, and its messages are
// indexed again.
func TestSearchDamage(t *testing.T) {
	smallSearch(t)
	flip := func(at func(size int) int) func(*testing.T, string) {
		return func(t *testing.T, p string) {
			data, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			data[at(len(data))] ^= 1
			if err := os.WriteFile(p, data, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	write := func(text string) func(*testing.T, string) {
		return func(t *testing.T, p string) {
			if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	remove := func(t *testing.T, p string) {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	link := func(t *testing.T, p string) {
		remove(t, p)
		if err := os.Symlink("/etc/hostname", p); err != nil {
			t.Skip("no symbolic links here")
		}
	}
	for _, c := range []struct {
		name    string
		kind    Kind
		damage  func(*testing.T, string)
		missing int  // messages to index again
		told    bool // the check calls it damage
	}{
		{"segment: footer", KindSearchSegment, flip(func(n int) int { return n - 10 }), 4, true},
		{"segment: first byte", KindSearchSegment, flip(func(int) int { return 0 }), 4, true},
		{"segment: empty", KindSearchSegment, write(""), 4, true},
		{"segment: missing", KindSearchSegment, remove, 4, true},
		{"segment: a link", KindSearchSegment, link, 4, true},
		{"manifest: missing", KindSearchManifest, remove, 10, false},
		{"manifest: not JSON", KindSearchManifest, write("{"), 10, true},
		{"manifest: another version", KindSearchManifest, write(`{"version":3,"segments":[]}`), 10, true},
		{"manifest: a path", KindSearchManifest, write(`{"version":2,"segments":["../../../../x"]}`), 10, true},
		{"manifest: too large", KindSearchManifest, write(`{"version":2,"segments":[]}` + strings.Repeat(" ", maxSearchManifest)), 10, true},
		{"manifest: a link", KindSearchManifest, link, 10, true},
		{"journal: missing", KindSearchLog, remove, 2, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newTestStore(t, noSyncFS{})
			h := open(t, s, mbA)
			searchMail(t, h, 0, 10)
			x := openSearch(t, s, mbA)
			catchUp(t, x, h)
			p, _ := Path(s.root, Loc{Kind: c.kind, Mailbox: mbA, Segment: x.segments[0].id})
			s.CloseSearch(mbA)
			c.damage(t, p)
			rep, err := s.CheckSearch(mbA)
			if err != nil || rep.Messages != 10 || rep.Indexed != 10-c.missing || len(rep.Damaged) > 0 != c.told {
				t.Fatalf("the check: %+v %v", rep, err)
			}
			x = openSearch(t, s, mbA)
			if n := catchUp(t, x, h); n != c.missing {
				t.Fatalf("%d to index again, not %d", n, c.missing)
			}
			wantWhole(t, c.name, x, h)
			onlyItsFiles(t, c.name, s, x)
		})
	}
}

// Damage that opening does not see (5.2) is met by a search, a merge or a purge: it gives an error, and then the
// segment is out of the index.
func TestSearchDamageMetLater(t *testing.T) {
	smallSearch(t)
	setUp := func(t *testing.T) (*Store, *Handle, *SearchIndex, []Message) {
		s := newTestStore(t, noSyncFS{})
		h := open(t, s, mbA)
		msgs := searchMail(t, h, 0, 8)
		x := openSearch(t, s, mbA)
		catchUp(t, x, h)
		sg := x.segments[0]
		p, _ := Path(s.root, Loc{Kind: KindSearchSegment, Mailbox: mbA, Segment: sg.id})
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		data[bytes.Index(data, []byte("everyone"))] ^= 1 // in the dictionary, which opening does not read
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
		if sg.Check() == nil {
			t.Fatal("the test damaged nothing")
		}
		return s, h, x, msgs
	}
	after := func(t *testing.T, s *Store, h *Handle, x *SearchIndex, err error) {
		t.Helper()
		if !errors.Is(err, searchindex.ErrCorrupt) {
			t.Fatalf("the error is %v", err)
		}
		if n := catchUp(t, x, h); n != 4 {
			t.Fatalf("%d to index again", n)
		}
		wantWhole(t, "after", x, h)
		onlyItsFiles(t, "after", s, x)
	}
	search := func(x *SearchIndex) error {
		return x.Search(func(segs []*searchindex.Segment, _ func(string) bool) error {
			for _, seg := range segs {
				if err := seg.Exact("b everyone", seg.NewSet()); err != nil {
					return err
				}
			}
			return nil
		})
	}
	t.Run("search", func(t *testing.T) {
		s, h, x, _ := setUp(t)
		after(t, s, h, x, search(x))
	})
	t.Run("search, then a change", func(t *testing.T) {
		s, h, x, _ := setUp(t)
		if err := search(x); err == nil {
			t.Fatal("no error")
		}
		after(t, s, h, x, x.Flush()) // the caller is told that messages are missing
	})
	t.Run("merge", func(t *testing.T) {
		s, h, x, _ := setUp(t)
		searchMail(t, h, 8, 4)
		live, _ := h.LiveBlobs()
		missing, err := x.Reconcile(live, true)
		for _, b := range missing {
			err = errors.Join(err, x.Index(b)) // the fourth makes the third segment, so a merge
		}
		after(t, s, h, x, err)
	})
	t.Run("purge", func(t *testing.T) {
		s, h, x, _ := setUp(t)
		id := x.segments[0].ID(0)
		gone := fmt.Sprintf("%x", id[:])
		msgs, _ := h.Messages(h.Inbox())
		i := slices.IndexFunc(msgs, func(m Message) bool { return m.Blob == gone })
		if _, err := h.Expunge(h.Inbox(), []uint32{msgs[i].UID}); err != nil {
			t.Fatal(err)
		}
		x.Remove(gone)
		if err := x.Purge(); !errors.Is(err, searchindex.ErrCorrupt) {
			t.Fatalf("%v", err)
		}
		if n := catchUp(t, x, h); n != 3 {
			t.Fatalf("%d to index again", n)
		}
		wantWhole(t, "after", x, h)
		onlyItsFiles(t, "after", s, x)
	})
}

// A link in the place of the directory or the journal is never followed: the index does not open.
func TestSearchLinksAreRefused(t *testing.T) {
	for _, kind := range []Kind{KindSearch, KindSearchLog} {
		s := newTestStore(t, noSyncFS{})
		h := open(t, s, mbA)
		searchMail(t, h, 0, 1)
		catchUp(t, openSearch(t, s, mbA), h)
		s.CloseSearch(mbA)
		p, _ := Path(s.root, Loc{Kind: kind, Mailbox: mbA})
		outside := filepath.Join(t.TempDir(), "outside")
		if err := os.Rename(p, outside); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, p); err != nil {
			t.Skip("no symbolic links here")
		}
		if _, err := s.OpenSearch(mbA); err == nil {
			t.Fatalf("kind %d: opened through a link", kind)
		}
		if _, err := s.CheckSearch(mbA); err == nil {
			t.Fatalf("kind %d: checked through a link", kind)
		}
		if msgs, err := h.Messages(h.Inbox()); err != nil || len(msgs) != 1 {
			t.Fatalf("the mailbox: %v", err)
		}
	}
}

// A backup has nothing of search/, a backup that has is refused, and after a restore the index is made again.
func TestSearchBackupAndRestore(t *testing.T) {
	smallSearch(t)
	src := newTestStore(t, noSyncFS{})
	h := open(t, src, bkOne)
	searchMail(t, h, 0, 6)
	catchUp(t, openSearch(t, src, bkOne), h)
	data, st := backup(t, src)
	if st.Unknown != 0 || st.Blobs != 6 {
		t.Fatalf("%+v", st)
	}
	tr := tar.NewReader(bytes.NewReader(data))
	for {
		e, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil || strings.Contains(e.Name, "search") || strings.Contains(e.Name, "seg-") || strings.Contains(e.Name, "fresh") {
			t.Fatalf("the backup holds %v: %v", e, err)
		}
	}
	for _, name := range []string{"manifest.json", "fresh.log", "seg-0123456789abcdef.six"} {
		if _, _, ok := backupEntry(bkTenant, "mailboxes/"+bkOne.ID+"/search/"+name); ok {
			t.Fatalf("a restore takes search/%s", name)
		}
	}
	root := t.TempDir()
	if _, err := RestoreTenant(root, bytes.NewReader(data), quiet()); err != nil {
		t.Fatal(err)
	}
	dst := reopenStore(t, &Store{root: root})
	if rep, err := dst.CheckSearch(bkOne); err != nil || rep.Exists || rep.Messages != 6 || rep.Indexed != 0 {
		t.Fatalf("%+v %v", rep, err)
	}
	h = open(t, dst, bkOne)
	x := openSearch(t, dst, bkOne)
	if n := catchUp(t, x, h); n != 6 {
		t.Fatalf("%d to index", n)
	}
	wantWhole(t, "restored", x, h)
}

// Removing a mailbox closes its index and leaves nothing of it.
func TestSearchOfARemovedMailbox(t *testing.T) {
	s := newTestStore(t, noSyncFS{})
	owner := Mailbox{Tenant: mbA.Tenant, ID: mbB.ID}
	open(t, s, owner)
	h := open(t, s, mbA)
	m := searchMail(t, h, 0, 2)[0]
	x := openSearch(t, s, mbA)
	catchUp(t, x, h)
	if err := s.BeginRemoval(mbA, Removal{Owner: owner, Folder: "Old account"}); err != nil {
		t.Fatal(err)
	}
	if err := x.Flush(); !errors.Is(err, ErrGone) {
		t.Fatalf("%v", err)
	}
	if _, err := s.OpenSearch(mbA); !errors.Is(err, ErrGone) {
		t.Fatalf("%v", err)
	}
	if _, err := s.RebuildSearch(mbA); !errors.Is(err, ErrGone) {
		t.Fatalf("%v", err)
	}
	if err := s.FinishRemoval(mbA); err != nil {
		t.Fatal(err)
	}
	if err := x.add(searchRecord{Blob: m.Blob}); !errors.Is(err, ErrSearchClosed) {
		t.Fatalf("%v", err)
	}
	dir, _ := Path(s.root, Loc{Kind: KindMailbox, Mailbox: mbA})
	if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the mailbox is still there: %v", err)
	}
}

// The check and the rebuild read the folders without changing a byte: mk-mail may be writing to them.
func TestSearchAdminLeavesTheFolders(t *testing.T) {
	smallSearch(t)
	s := newTestStore(t, noSyncFS{})
	h := open(t, s, mbA)
	msgs := searchMail(t, h, 0, 9)
	h.mu.Lock()
	f, _ := h.folder(h.list.Folders[0].ID)
	err := h.snapshot(f)
	h.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	searchMail(t, h, 9, 2)
	if _, err := h.Expunge(h.Inbox(), []uint32{msgs[1].UID}); err != nil {
		t.Fatal(err)
	}
	lp, _ := Path(s.root, Loc{Kind: KindLog, Mailbox: mbA, Folder: h.Inbox()})
	log, err := os.ReadFile(lp)
	if err != nil {
		t.Fatal(err)
	}
	log = append(log, 0, 0, 0, 90, 1, 2) // a record that is being written
	if err := os.WriteFile(lp, log, 0o600); err != nil {
		t.Fatal(err)
	}
	admin, err := OpenForBackup(s.root, quiet())
	if err != nil {
		t.Fatal(err)
	}
	p, _ := Path(s.root, Loc{Kind: KindBlob, Mailbox: mbA, Blob: msgs[2].Blob})
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		rep, err := admin.RebuildSearch(mbA)
		if err != nil || rep.Messages != 10 || rep.Indexed != 9 || rep.Unreadable != 1 || rep.Dead != 0 || len(rep.Damaged) != 0 {
			t.Fatalf("%+v %v", rep, err)
		}
	}
	if now, _ := os.ReadFile(lp); !bytes.Equal(now, log) {
		t.Fatal("the folder's journal changed")
	}
	saved, damaged, err := admin.savedBlobs(mbA)
	live, all := h.LiveBlobs()
	slices.Sort(saved)
	slices.Sort(live)
	if err != nil || len(damaged) != 0 || !all || !slices.Equal(saved, live) {
		t.Fatalf("%v %v, not %v", saved, damaged, live)
	}

	// a damaged folder is told, and the rest is checked
	log[9] ^= 1
	if err := os.WriteFile(lp, log, 0o600); err != nil {
		t.Fatal(err)
	}
	if rep, err := admin.CheckSearch(mbA); err != nil || len(rep.Damaged) != 1 || rep.Messages != 0 || rep.Dead != 9 {
		t.Fatalf("%+v %v", rep, err)
	}
}

func TestNewestFirst(t *testing.T) {
	day := func(d int) time.Time { return time.Date(2026, 12, d, 0, 0, 0, 0, time.UTC) }
	got := newestFirst([]Message{{Blob: "a", InternalDate: day(2)}, {Blob: "b", InternalDate: day(3)}, {Blob: "c", InternalDate: day(1)}, {Blob: "b", InternalDate: day(3)}})
	if !slices.Equal(got, []string{"b", "a", "c"}) {
		t.Fatal(got)
	}
}

// Searches run while messages are added, removed and purged; what a search finds held, it finds whole.
func TestSearchWhileItChanges(t *testing.T) {
	smallSearch(t)
	s := newTestStore(t, noSyncFS{})
	h := open(t, s, mbA)
	msgs := searchMail(t, h, 0, 40)
	x := openSearch(t, s, mbA)
	done := make(chan struct{})
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			for {
				select {
				case <-done:
					return
				default:
				}
				err := x.Search(func(segs []*searchindex.Segment, held func(string) bool) error {
					found := map[string]bool{}
					for _, seg := range segs {
						set := seg.NewSet()
						if err := seg.Exact("b everyone", set); err != nil {
							return err
						}
						for n := range seg.Len() {
							if id := seg.ID(n); set.Has(n) {
								found[fmt.Sprintf("%x", id[:])] = true
							}
						}
					}
					for _, m := range msgs {
						if held(m.Blob) && !found[m.Blob] {
							t.Errorf("%s is held and not found", m.Blob)
						}
					}
					return nil
				})
				if err != nil {
					t.Error(err)
				}
			}
		})
	}
	for i, m := range msgs {
		if err := x.Index(m.Blob); err != nil {
			t.Error(err)
		}
		if i%5 == 4 {
			x.Remove(msgs[i-3].Blob)
			if err := x.Purge(); err != nil {
				t.Error(err)
			}
		}
	}
	close(done)
	wg.Wait()
}

// FuzzSearchFiles opens an index of any manifest and journal: it opens, and then works as a new one does.
func FuzzSearchFiles(f *testing.F) {
	frame := func(r searchRecord) []byte {
		b, _ := encodeSearchRecord(r)
		return b
	}
	one := frame(searchRecord{Blob: blob, Row: searchindex.Row{HasSent: true, Sent: 7, From: "ada"}, Keys: []string{"b word", "s word"}})
	f.Add(fmt.Appendf(nil, `{"version":%d,"segments":[]}`, searchVersion), one)
	f.Add(fmt.Appendf(nil, `{"version":%d,"segments":["0123456789abcdef"]}`, searchVersion), append(bytes.Clone(one), one...))
	f.Add(fmt.Appendf(nil, `{"version":%d,"segments":[]}`, searchVersion-1), one) // an earlier version: made anew
	f.Add([]byte(`{"version":9}`), one[:20])
	f.Add([]byte(`null`), frame(searchRecord{Blob: blob, Keys: []string{"b a", "b a", "a"}}))
	f.Fuzz(func(t *testing.T, manifest, log []byte) {
		s, err := newStore(filepath.Join(t.TempDir(), "store"), noSyncFS{}, quiet())
		if err != nil {
			t.Fatal(err)
		}
		dir, _ := Path(s.root, Loc{Kind: KindSearch, Mailbox: mbA})
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		for kind, data := range map[Kind][]byte{KindSearchManifest: manifest, KindSearchLog: log} {
			p, _ := Path(s.root, Loc{Kind: kind, Mailbox: mbA})
			if err := os.WriteFile(p, data, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		x, err := s.OpenSearch(mbA)
		if err != nil {
			t.Fatal(err)
		}
		n := x.fresh.Len()
		other := strings.Repeat("ef", 16)
		if err := x.add(searchRecord{Blob: other, Keys: []string{"b new"}}); err != nil {
			t.Fatal(err)
		}
		if err := x.Flush(); err != nil {
			t.Fatal(err)
		}
		id, _ := searchID(other)
		if _, ok := x.held[id]; !ok || len(x.held) < n {
			t.Fatalf("%d messages held of %d and one", len(x.held), n)
		}
		rep, err := s.CheckSearch(mbA)
		if err != nil || len(rep.Damaged) != 0 || rep.Leftover != 0 || rep.DroppedBytes != 0 || rep.Dead != len(x.held) {
			t.Fatalf("%+v %v", rep, err)
		}
		s.CloseSearch(mbA)
	})
}
