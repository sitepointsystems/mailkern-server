// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/mailtext"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/searchindex"
)

// testIndexer is an indexer that works only when a test steps it, on a clock the test sets.
type testIndexer struct {
	*Indexer
	clock time.Time
}

func startIndexer(t testing.TB, s *Store, memory int64, at time.Time) *testIndexer {
	t.Helper()
	ix := &testIndexer{Indexer: newIndexer(s, memory, quiet()), clock: at}
	ix.now = func() time.Time { return ix.clock }
	ix.list()
	return ix
}

var indexerStart = time.Date(2026, 12, 14, 8, 0, 0, 0, time.UTC)

// smallIndexer is smallSearch with small pieces of work and no waiting for requests.
func smallIndexer(t testing.TB) {
	smallSearch(t)
	p, n, q := searchPieceMessages, searchNewest, searchYieldQuiet
	searchPieceMessages, searchNewest, searchYieldQuiet = 2, 5, 0
	t.Cleanup(func() { searchPieceMessages, searchNewest, searchYieldQuiet = p, n, q })
}

// drain does all the work there is now and returns how long there is none.
func (ix *testIndexer) drain(t testing.TB) time.Duration {
	t.Helper()
	for range 10_000 {
		if did, wait := ix.step(context.Background()); !did {
			return wait
		}
	}
	t.Fatalf("the work never ends: %+v", ix.Status())
	return 0
}

// settle drains, and waits where an error made it wait, until nothing is left but timers.
func (ix *testIndexer) settle(t testing.TB) {
	t.Helper()
	for range 200 {
		wait := ix.drain(t)
		if st := ix.Status(); st.Waiting == 0 && st.Failing == 0 {
			return
		}
		ix.clock = ix.clock.Add(wait)
	}
	t.Fatalf("not settled: %+v", ix.Status())
}

func (ix *testIndexer) pass(t testing.TB, d time.Duration) {
	t.Helper()
	ix.clock = ix.clock.Add(d)
	ix.drain(t)
}

func indexOf(s *Store, mb Mailbox) *SearchIndex {
	s.searchMu.Lock()
	defer s.searchMu.Unlock()
	return s.searches[mb]
}

// heldOf is how many of the mailbox's messages its index holds.
func heldOf(t testing.TB, s *Store, h *Handle) int {
	t.Helper()
	n := 0
	live, _ := h.LiveBlobs()
	err := indexOf(s, h.mb).Search(func(_ []*searchindex.Segment, held func(string) bool) error {
		for _, b := range live {
			if held(b) {
				n++
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

var (
	diffWords  = strings.Fields("bu bud budget budgets report reporting rapport kvartal kvartalsrapport æble øl a b x 2026 2027 plan planer projekt projektplan 東京 京都")
	diffFields = []mailtext.In{mailtext.InBody, mailtext.InSubject, mailtext.InFrom, mailtext.InTo, mailtext.InCc, mailtext.InBcc}
)

func diffMessage(rnd *rand.Rand, unique string) string {
	word := func() string { return diffWords[rnd.IntN(len(diffWords))] }
	var body []string
	for range rnd.IntN(8) {
		body = append(body, word())
	}
	return fmt.Sprintf("From: %s <%s@example.com>\r\nTo: ada@example.com\r\nCc: bo@example.com\r\nSubject: %s %s\r\n"+
		"Content-Type: text/plain; charset=utf-8\r\n\r\n%s %s\r\n",
		[]string{"Ada", "Bo", "Report"}[rnd.IntN(3)], []string{"ada", "bo.b", "plan"}[rnd.IntN(3)], []string{"budget", "plan", "2026"}[rnd.IntN(3)],
		[]string{"report", "bud", "x"}[rnd.IntN(3)], unique, strings.Join(body, " "))
}

// diffQuery is a random query: its terms, and the fields it looks in.
func diffQuery(t testing.TB, rnd *rand.Rand) (string, []mailtext.Term, []mailtext.In) {
	t.Helper()
	var parts []string
	for range 1 + rnd.IntN(3) {
		w := []rune(diffWords[rnd.IntN(len(diffWords))])
		if rnd.IntN(2) == 0 {
			w = w[:1+rnd.IntN(len(w))]
		}
		if rnd.IntN(5) == 0 {
			w = []rune(`"` + string(w) + `"`)
		}
		parts = append(parts, string(w))
	}
	q := strings.Join(parts, " ")
	terms, err := mailtext.ParseQuery(q)
	if err != nil {
		t.Fatal(err)
	}
	in := diffFields
	if rnd.IntN(2) == 0 {
		in = diffFields[rnd.IntN(len(diffFields)):][:1]
	}
	return q, terms, in
}

// scanFinds is whether the message with these keys matches.
func scanFinds(keys []string, terms []mailtext.Term, in []mailtext.In) bool {
	for _, term := range terms {
		for _, w := range term.Words {
			if !slices.ContainsFunc(keys, func(k string) bool {
				return slices.ContainsFunc(in, func(f mailtext.In) bool {
					key := mailtext.Key(f, w)
					return k == key || term.Prefix && strings.HasPrefix(k, key)
				})
			}) {
				return false
			}
		}
	}
	return true
}

// diffRun is one run of the differential test: a mailbox, what is done to it, and its indexer.
type diffRun struct {
	t     *testing.T
	rnd   *rand.Rand
	fs    *failFS
	s     *Store
	h     *Handle
	ix    *testIndexer
	words map[string]string // each message's own word
	log   []string

	// of every message there ever was
	keys    map[string][]string
	rows    map[string]searchindex.Row
	readers map[string]*mailtext.Reader
}

func (d *diffRun) fatal(format string, args ...any) {
	d.t.Helper()
	d.t.Fatalf("%s\nafter %s", fmt.Sprintf(format, args...), strings.Join(d.log, "; "))
}

// start opens the store as a new process does.
func (d *diffRun) start(root string) {
	at := indexerStart
	if d.ix != nil {
		at = d.ix.clock
	}
	d.fs = &failFS{}
	s, err := newStore(root, crashFS{d.fs}, quiet())
	if err != nil {
		d.fatal("%v", err)
	}
	d.s = s
	d.ix = startIndexer(d.t, s, 1<<30, at)
	if d.rnd.IntN(2) == 0 {
		d.ix.drain(d.t) // before anyone opens the mailbox
	}
	if d.h, err = s.Open(mbA); err != nil {
		d.fatal("%v", err)
	}
}

// setFailure makes a step, or every one from it on, fail; 0 ends that. It reports whether one did.
func (d *diffRun) setFailure(at int, forGood bool) bool {
	d.fs.mu.Lock()
	defer d.fs.mu.Unlock()
	failed := d.fs.failed
	d.fs.at, d.fs.from, d.fs.failed = 0, 0, false
	if at > 0 && forGood {
		d.fs.from = d.fs.n + at
	} else if at > 0 {
		d.fs.at = d.fs.n + at
	}
	return failed
}

// change does one thing to the mailbox. An error is one that was injected: what then is true, the folders say.
func (d *diffRun) change() string {
	folders := d.h.Folders()
	from := folders[d.rnd.IntN(len(folders))]
	msgs, _ := d.h.Messages(from.ID)
	switch op := d.rnd.IntN(12); {
	case op < 5 || len(msgs) == 0:
		word := fmt.Sprintf("%016x", d.rnd.Uint64())
		date := time.Unix(1_700_000_000+int64(d.rnd.IntN(1_000_000)), 0)
		m, err := d.h.Append(from.ID, strings.NewReader(diffMessage(d.rnd, word)), date, 0, nil)
		if err != nil {
			return "failed append"
		}
		d.words[m.Blob] = word
		return "append"
	case op < 7:
		to := folders[d.rnd.IntN(len(folders))]
		d.h.Move(from.ID, msgs[d.rnd.IntN(len(msgs))].UID, to.ID)
		return "move"
	case op < 8:
		d.h.SetFlags(from.ID, msgs[d.rnd.IntN(len(msgs))].UID, FlagSeen, []string{"$label1"})
		return "flags"
	case op < 10:
		var uids []uint32
		for range 1 + d.rnd.IntN(4) {
			uids = append(uids, msgs[d.rnd.IntN(len(msgs))].UID)
		}
		d.h.Expunge(from.ID, uids)
		return "expunge"
	case op < 11:
		d.h.CreateFolder(fmt.Sprintf("Folder %d", d.rnd.IntN(4)))
		return "new folder"
	}
	d.h.DeleteFolder(from.ID)
	return "delete folder"
}

// check compares what the index finds, now, with a scan of the messages: for those it holds, the two are the same.
// With whole it holds all of them.
func (d *diffRun) check(whole bool) {
	x := indexOf(d.s, mbA)
	if x == nil {
		return
	}
	live, all := d.h.LiveBlobs()
	if !all {
		d.fatal("a folder cannot be read")
	}
	for _, b := range live {
		if d.keys[b] == nil {
			r, err := d.s.searchRecordOf(mbA, b)
			if err != nil {
				d.fatal("message %s: %v", b, err)
			}
			d.keys[b], d.rows[b], d.readers[b] = r.Keys, r.Row, d.reader(b)
		}
	}
	var queries []string
	var conds []mailtext.Condition
	for range 6 {
		q, terms, in := diffQuery(d.t, d.rnd)
		queries, conds = append(queries, q), append(conds, mailtext.Condition{In: in, Terms: terms})
	}
	found, err := d.h.Find(conds, live)
	if err != nil {
		d.fatal("%v", err)
	}
	for i, b := range live {
		if whole && !found.Held(i) {
			d.fatal("message %s is not in the index", b)
		}
		if found.Held(i) && found.Row(i) != d.rows[b] {
			d.fatal("message %s: the index has the row %+v, not %+v", b, found.Row(i), d.rows[b])
		}
		for c, cond := range conds {
			want := scanFinds(d.keys[b], cond.Terms, cond.In)
			if found.Held(i) && found.Meets(i, c) != want {
				d.fatal("query %q in %q, message %s %q: the index says %v, a scan %v", queries[c], cond.In, b, d.keys[b], !want, want)
			}
			// and the message itself, as a search reads one the index does not hold
			r := d.readers[b]
			if got := r.Meets(cond); got != (want && r.HasPhrases(cond)) {
				d.fatal("query %q in %q, message %s %q: reading it says %v", queries[c], cond.In, b, d.keys[b], got)
			}
		}
	}
}

// reader reads the whole message, so it can be asked when the message is gone.
func (d *diffRun) reader(blob string) *mailtext.Reader {
	rc, err := d.s.openBlob(mbA, blob)
	if err != nil {
		d.fatal("message %s: %v", blob, err)
	}
	defer rc.Close()
	m, err := mailtext.Read(rc.(io.ReaderAt), 1<<20)
	if err != nil {
		d.fatal("message %s: %v", blob, err)
	}
	r := mailtext.NewReader(m)
	r.Text()
	r.Summary()
	return r
}

// diffSetup makes the indexer small and the change log short, so that it often cannot tell.
func diffSetup(t *testing.T) {
	smallIndexer(t)
	old := maxObjEvents
	maxObjEvents = 12 // so that the change log often cannot tell
	t.Cleanup(func() { maxObjEvents = old })
}

// runDiffSeed is one sequence of the differential test, the one of seed; done counts what it came to.
func runDiffSeed(t *testing.T, seed int, done map[string]int) {
	d := &diffRun{t: t, rnd: rand.New(rand.NewPCG(uint64(seed), 5)), words: map[string]string{},
		keys: map[string][]string{}, rows: map[string]searchindex.Row{}, readers: map[string]*mailtext.Reader{}}
	d.log = []string{fmt.Sprint("seed ", seed)}
	d.start(newTestStore(t, noSyncFS{}).root)
	for range 80 {
		var did string
		switch op := d.rnd.IntN(100); {
		case op < 55:
			did = d.change()
		case op < 80:
			for range 1 + d.rnd.IntN(4) {
				d.ix.step(context.Background())
			}
			did = "steps"
		case op < 85:
			d.ix.drain(t)
			did = "drain"
		case op < 90:
			d.ix.clock = d.ix.clock.Add(time.Duration(d.rnd.IntN(20*60)) * time.Second)
			did = "time passes"
		case op < 92:
			if x := indexOf(d.s, mbA); x != nil && x.evict() {
				did = "evict"
			}
		case op < 94:
			d.start(d.s.root)
			did = "restart"
		case op < 96:
			admin, err := OpenForBackup(d.s.root, quiet())
			if err == nil {
				admin.fs = noSyncFS{}
				_, err = admin.RebuildSearch(mbA)
			}
			if err != nil {
				d.fatal("rebuild: %v", err)
			}
			did = "rebuild"
		default:
			forGood := op >= 98
			d.setFailure(1+d.rnd.IntN(25), forGood)
			for range 6 {
				d.log = append(d.log, d.change()+"?")
				d.ix.step(context.Background())
			}
			if did = "no failure"; d.setFailure(0, false) {
				did = "a failed step"
			}
			if forGood {
				did = "crash"
				d.start(d.s.root)
			}
		}
		done[did]++
		d.log = append(d.log, did)
		d.check(false)
	}
	d.ix.settle(t)
	d.check(true)
	wantWhole(t, strings.Join(d.log, "; "), indexOf(d.s, mbA), d.h)

	// after a rebuild the index in memory is the one from before, until the mailbox changes
	if _, err := d.h.Append(d.h.Inbox(), strings.NewReader(diffMessage(d.rnd, "last")), time.Unix(1_800_000_000, 0), 0, nil); err != nil {
		d.fatal("%v", err)
	}
	d.ix.settle(t)
	d.ix.clock = d.ix.clock.Add(searchPurgeBound)
	d.ix.settle(t)
	d.check(true)
	onlyItsFiles(t, strings.Join(d.log, "; "), d.s, indexOf(d.s, mbA))
	if rep, err := d.s.CheckSearch(mbA); err != nil || rep.Dead != 0 || rep.Indexed != rep.Messages {
		d.fatal("%+v %v", rep, err)
	}
	live, _ := d.h.LiveBlobs()
	for b, word := range d.words {
		// the dictionary leaves out what a word shares with the one before it, which are its first characters
		if gone := !slices.Contains(live, b); gone == onDisk(t, d.s, mbA, word[6:]) {
			d.fatal("message %s is gone: %v; its word is on disk: %v", b, gone, !gone)
		}
	}
}

// The differential test of docs/SEARCH-INDEX.md, 5.4: random changes of a mailbox, pieces of the indexer's work in
// between, restarts, crashes, failed writes, rebuilds by another process and indexes dropped from memory. At every
// moment the index answers random queries as a scan does, for the messages it holds; in the end it holds them all,
// and an hour later no file has a word of a message that is gone. MK_INDEX_DIFF_RUNS sets the number of sequences
// (#1143), for a long run: `MK_INDEX_DIFF_RUNS=1500 php bin/test --go -timeout 0 -run TestIndexerDifferential ./internal/store`.
// MK_INDEX_DIFF_SEED sets the first seed, so one that failed runs alone: MK_INDEX_DIFF_SEED=1958 MK_INDEX_DIFF_RUNS=1.
func TestIndexerDifferential(t *testing.T) {
	diffSetup(t)
	runs := 120
	if testing.Short() {
		runs = 20
	}
	if n, err := strconv.Atoi(os.Getenv("MK_INDEX_DIFF_RUNS")); err == nil && n > 0 {
		runs = n
	}
	first := 0
	if n, err := strconv.Atoi(os.Getenv("MK_INDEX_DIFF_SEED")); err == nil && n >= 0 {
		first = n
	}
	done := map[string]int{}
	for seed := first; seed < first+runs; seed++ {
		runDiffSeed(t, seed, done)
	}
	for _, op := range []string{"append", "move", "flags", "expunge", "delete folder", "evict", "restart", "rebuild", "a failed step", "crash"} {
		// a run of a few seeds (MK_INDEX_DIFF_SEED) need not come to every one
		if done[op] == 0 && !testing.Short() && runs >= 120 {
			t.Errorf("the test never came to: %s (%v)", op, done)
		}
	}
}

// #1231: in seed 1958 a folder's delete failed after its list was written, at the sync of the directory. The
// folder stayed open in memory, took mail a restart would have lost, and the final check found four of its
// messages in the index and not in the saved folders. Every run checks that sequence.
func TestIndexerDifferentialSeed1958(t *testing.T) {
	diffSetup(t)
	runDiffSeed(t, 1958, map[string]int{})
}

// What the change log tells is enough: a new message costs one open of its file, a flag or a move none.
func TestIndexerFollowsTheChangeLog(t *testing.T) {
	smallIndexer(t)
	s := newTestStore(t, noSyncFS{})
	ix := startIndexer(t, s, 1<<30, indexerStart)
	h := open(t, s, mbA)
	msgs := searchMail(t, h, 0, 3)
	ix.drain(t)
	wantWhole(t, "first", indexOf(s, mbA), h)

	opens := s.BlobOpens()
	state := ix.boxes[mbA].state
	if state == "" {
		t.Fatal("an open mailbox has no state to follow")
	}
	archive, _ := h.FolderByName("Archive")
	if _, err := h.Move(h.Inbox(), msgs[0].UID, archive.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.SetFlags(h.Inbox(), msgs[1].UID, FlagSeen, nil); err != nil {
		t.Fatal(err)
	}
	if ix.Status().Waiting != 0 { // of the last piece of work
		t.Fatalf("%+v", ix.Status())
	}
	ix.drain(t)
	if n := s.BlobOpens() - opens; n != 0 {
		t.Fatalf("a move and a flag made the indexer open %d files", n)
	}
	before := s.BlobOpens()
	searchMail(t, h, 3, 2)
	delivered := s.BlobOpens() - before // the store reads the thread from a new message
	ix.drain(t)
	if n := s.BlobOpens() - before - delivered; n != 2 {
		t.Fatalf("two new messages made the indexer open %d files", n)
	}
	if _, err := h.Expunge(h.Inbox(), []uint32{msgs[2].UID}); err != nil {
		t.Fatal(err)
	}
	ix.drain(t)
	if dead, _ := indexOf(s, mbA).counts(); dead != 1 {
		t.Fatalf("%d dead", dead)
	}
	wantWhole(t, "at the end", indexOf(s, mbA), h)
	if st := ix.Status(); st.Waiting != 0 || st.Indexed != 5 || st.PurgeWaiting != 1 || st.PurgeOverdue != 0 || st.Failing != 0 || st.MemoryBytes == 0 {
		t.Fatalf("%+v", st)
	}
}

// Every mailbox gets its newest messages indexed before the older ones of any, and a delivery does not wait until a
// large mailbox is done.
func TestIndexerTakesTheNewestFirst(t *testing.T) {
	smallIndexer(t)
	s := newTestStore(t, noSyncFS{})
	one, two := open(t, s, mbA), open(t, s, mbB)
	add := func(h *Handle, day int) Message {
		m, err := h.Append(h.Inbox(), strings.NewReader("Subject: x\r\n\r\nword\r\n"), time.Date(2026, 1, 1+day, 0, 0, 0, 0, time.UTC), 0, nil)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	for i := range 40 {
		add(one, i*7%40)
		if i < 10 {
			add(two, i)
		}
	}
	newest := func(h *Handle, n int) bool {
		live, _ := h.LiveBlobs()
		ok := true
		if indexOf(s, h.mb) == nil {
			return false
		}
		indexOf(s, h.mb).Search(func(_ []*searchindex.Segment, held func(string) bool) error {
			for i, b := range live {
				ok = ok && held(b) == (i < n)
			}
			return nil
		})
		return ok
	}
	ix := startIndexer(t, s, 1<<30, indexerStart)
	for range 100 {
		if newest(one, searchNewest) && newest(two, searchNewest) {
			break
		}
		if n := heldOfAny(t, s, one) + heldOfAny(t, s, two); n > 2*searchNewest {
			t.Fatalf("%d messages are indexed, and not the newest of both mailboxes", n)
		}
		ix.step(context.Background())
	}
	if !newest(one, searchNewest) || !newest(two, searchNewest) {
		t.Fatal("the newest of both mailboxes are never the only ones indexed")
	}

	for heldOf(t, s, one) < 15 { // into the older ones of the large mailbox
		ix.step(context.Background())
	}
	if heldOf(t, s, one) > 35 {
		t.Fatal("the test came too late")
	}
	late := add(two, 300)
	for range 8 { // a sync, and its turn
		ix.step(context.Background())
	}
	isHeld := false
	indexOf(s, mbB).Search(func(_ []*searchindex.Segment, held func(string) bool) error { isHeld = held(late.Blob); return nil })
	if !isHeld || heldOf(t, s, one) == 40 {
		t.Fatalf("the delivery is indexed: %v, with %d of the large mailbox", isHeld, heldOf(t, s, one))
	}
	ix.drain(t)
	wantWhole(t, "one", indexOf(s, mbA), one)
	wantWhole(t, "two", indexOf(s, mbB), two)
}

func heldOfAny(t testing.TB, s *Store, h *Handle) int {
	if indexOf(s, h.mb) == nil {
		return 0
	}
	return heldOf(t, s, h)
}

// The words of an expunged message go after 5 quiet minutes, within the hour when the mailbox is never quiet, and at
// once when they are found at the start, as nobody knows then how long they have been there (D13).
func TestIndexerPurgeTimes(t *testing.T) {
	smallIndexer(t)
	setUp := func(t *testing.T) (*Store, *Handle, *testIndexer, []Message) {
		s := newTestStore(t, noSyncFS{})
		ix := startIndexer(t, s, 1<<30, indexerStart)
		h := open(t, s, mbA)
		msgs := searchMail(t, h, 10, 6) // a segment and two messages in the journal
		ix.drain(t)
		return s, h, ix, msgs
	}
	expunge := func(t *testing.T, h *Handle, m Message) {
		t.Helper()
		if _, err := h.Expunge(h.Inbox(), []uint32{m.UID}); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("quiet", func(t *testing.T) {
		s, h, ix, msgs := setUp(t)
		expunge(t, h, msgs[5])
		ix.pass(t, searchPurgeQuiet-time.Second)
		if !onDisk(t, s, mbA, msgs[5].Blob) || ix.Status().PurgeWaiting != 1 {
			t.Fatal("purged too early, or the test sees nothing")
		}
		ix.pass(t, time.Second)
		if onDisk(t, s, mbA, msgs[5].Blob) || ix.Status().PurgeWaiting != 0 {
			t.Fatal("not purged")
		}
		wantWhole(t, "after", indexOf(s, mbA), h)
	})
	t.Run("never quiet", func(t *testing.T) {
		s, h, ix, msgs := setUp(t)
		expunge(t, h, msgs[5])
		minutes := 0
		for ; onDisk(t, s, mbA, msgs[5].Blob); minutes++ {
			if minutes == 60 {
				t.Fatal("the words are there after an hour")
			}
			if _, err := h.SetFlags(h.Inbox(), msgs[0].UID, Flag(minutes%2)*FlagSeen, nil); err != nil {
				t.Fatal(err)
			}
			ix.pass(t, time.Minute)
		}
		if minutes < 10 {
			t.Fatalf("purged after %d minutes, in a mailbox that is not quiet", minutes)
		}
	})
	t.Run("seen late", func(t *testing.T) {
		// the hour runs from the removal, not from when the indexer comes to look
		s, h, ix, msgs := setUp(t)
		expunge(t, h, msgs[5])
		ix.clock = ix.clock.Add(45 * time.Minute)
		if _, err := h.SetFlags(h.Inbox(), msgs[0].UID, FlagSeen, nil); err != nil {
			t.Fatal(err)
		}
		if ix.drain(t); ix.Status().PurgeWaiting != 1 {
			t.Fatalf("%+v", ix.Status())
		}
		ix.clock = ix.clock.Add(4 * time.Minute)
		if _, err := h.SetFlags(h.Inbox(), msgs[0].UID, 0, nil); err != nil {
			t.Fatal(err)
		}
		ix.pass(t, 2*time.Minute)
		if onDisk(t, s, mbA, msgs[5].Blob) {
			t.Fatal("not purged 51 minutes after the removal")
		}
	})
	t.Run("at the start", func(t *testing.T) {
		s, h, _, msgs := setUp(t)
		expunge(t, h, msgs[5])
		expunge(t, h, msgs[0])
		s = reopenStore(t, s)
		ix := startIndexer(t, s, 1<<30, indexerStart)
		ix.drain(t)
		if onDisk(t, s, mbA, msgs[5].Blob) || onDisk(t, s, mbA, msgs[0].Blob) {
			t.Fatal("words of messages removed before the start are still there")
		}
		if s.opened(mbA) != nil {
			t.Fatal("the indexer opened the mailbox, which then stays in memory")
		}
		wantWhole(t, "after", indexOf(s, mbA), open(t, s, mbA))
	})
}

// The messages in memory become a segment once the mailbox has been quiet, also right after a build.
func TestIndexerFlushesAQuietMailbox(t *testing.T) {
	smallIndexer(t)
	s := newTestStore(t, noSyncFS{})
	ix := startIndexer(t, s, 1<<30, indexerStart)
	h := open(t, s, mbA)
	searchMail(t, h, 0, 3)
	ix.pass(t, searchFlushQuiet-time.Second)
	x := indexOf(s, mbA)
	if x.fresh.Len() != 3 || len(x.segments) != 0 {
		t.Fatalf("%d in memory, %d segments", x.fresh.Len(), len(x.segments))
	}
	// its time had come, but there is more to index: one segment, not two
	searchMail(t, h, 3, 3)
	searchFlushMessages = 100
	ix.boxes[mbA].changedAt = ix.clock.Add(-time.Hour)
	ix.drain(t)
	if x.fresh.Len() != 0 || len(x.segments) != 1 || x.logBytes != 0 {
		t.Fatalf("%d in memory, %d segments", x.fresh.Len(), len(x.segments))
	}
	wantWhole(t, "after", x, h)
}

// The delivery path's promise: with the indexer on, a delivery takes the same steps on disk as without it, and
// indexing the message takes no fsync.
func TestIndexerAddsNothingToADelivery(t *testing.T) {
	smallIndexer(t)
	steps := func(indexed bool) (delivery, indexing []string) {
		ffs := &failFS{}
		s := newTestStore(t, crashFS{ffs})
		var ix *testIndexer
		if indexed {
			ix = startIndexer(t, s, 1<<30, indexerStart)
		}
		h := open(t, s, mbA)
		if indexed {
			ix.drain(t)
		}
		take := func() []string {
			ffs.mu.Lock()
			defer ffs.mu.Unlock()
			out := ffs.steps
			ffs.steps = nil
			return out
		}
		take()
		id := strings.Repeat("ab", 16)
		if _, err := s.Deliver(mbA, id, nil, strings.NewReader("Subject: x\r\n\r\nword\r\n")); err != nil {
			t.Fatal(err)
		}
		if _, err := h.AddBlob(h.Inbox(), id, time.Now(), 0, nil, "spool:1"); err != nil {
			t.Fatal(err)
		}
		delivery = take()
		if indexed {
			ix.drain(t)
			indexing = take()
		}
		return delivery, indexing
	}
	without, _ := steps(false)
	with, indexing := steps(true)
	if !slices.Contains(without, "sync") || !slices.Equal(with, without) {
		t.Fatalf("with the indexer a delivery does\n%v\nwithout it\n%v", with, without)
	}
	if want := []string{"append", "write", "close"}; !slices.Equal(indexing, want) {
		t.Fatalf("indexing does %v, not %v", indexing, want)
	}
}

// The indexer waits while a mailbox is in use, for a short time only, and its own reading is no use.
func TestIndexerYields(t *testing.T) {
	q, m := searchYieldQuiet, searchYieldMost
	searchYieldQuiet, searchYieldMost = 60*time.Millisecond, 300*time.Millisecond
	t.Cleanup(func() { searchYieldQuiet, searchYieldMost = q, m })
	s := newTestStore(t, noSyncFS{})
	h := open(t, s, mbA)
	msg := searchMail(t, h, 0, 1)[0]
	ix := newIndexer(s, 1<<30, quiet())
	took := func(mb Mailbox) time.Duration {
		start := time.Now()
		ix.yield(context.Background(), mb)
		return time.Since(start)
	}
	h.Folders()
	if d := took(mbA); d < searchYieldQuiet/2 {
		t.Fatalf("after a use it waited %v", d)
	}
	h.live()
	h.messagesSince("")
	if _, err := s.searchRecordOf(mbA, msg.Blob); err != nil {
		t.Fatal(err)
	}
	if s.usedWithin(mbA, searchYieldQuiet) {
		t.Fatal("the indexer's own reading counts as a use")
	}
	rc, err := s.OpenBlob(mbA, msg.Blob)
	if err != nil {
		t.Fatal(err)
	}
	rc.Close()
	if !s.usedWithin(mbA, time.Minute) || s.usedWithin(mbB, time.Hour) {
		t.Fatal("reading a message is a use of its mailbox, and of no other")
	}
	stop := make(chan struct{})
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(time.Millisecond):
				h.Folders()
			}
		}
	}()
	if d := took(mbA); d < searchYieldMost {
		t.Errorf("with the mailbox always in use it waited only %v", d)
	}
	close(stop)
}

// Over the budget the index used longest ago goes from memory, and a search, or a change, brings it back. What is
// dead stays known.
func TestSearchMemoryBudget(t *testing.T) {
	smallIndexer(t)
	s := newTestStore(t, noSyncFS{})
	ix := startIndexer(t, s, 1, indexerStart) // room for none but the one in use
	one, two := open(t, s, mbA), open(t, s, mbB)
	msgs := searchMail(t, one, 10, 10)
	ix.drain(t)
	searchMail(t, two, 0, 6)
	ix.drain(t)
	x, y := indexOf(s, mbA), indexOf(s, mbB)
	if x.loaded || !x.evicted || x.mem.Load() != 0 || !y.loaded {
		t.Fatalf("in memory: %v and %v", x.loaded, y.loaded)
	}
	if _, err := one.Expunge(one.Inbox(), []uint32{msgs[9].UID}); err != nil {
		t.Fatal(err)
	}
	ix.drain(t)
	if err := y.Search(func([]*searchindex.Segment, func(string) bool) error { return nil }); err != nil || x.loaded || !y.loaded {
		t.Fatalf("a search did not bring its index back: %v %v %v", x.loaded, y.loaded, err)
	}
	wantWhole(t, "one", x, one)
	wantWhole(t, "two", y, two)
	if err := y.Search(func([]*searchindex.Segment, func(string) bool) error { return nil }); err != nil || x.loaded {
		t.Fatal(err)
	}
	ix.pass(t, searchPurgeQuiet)
	if onDisk(t, s, mbA, msgs[9].Blob) {
		t.Fatal("an index that is not in memory was not purged")
	}
	if st := ix.Status(); st.MemoryMax != 1 || st.MemoryBytes == 0 || st.Failing != 0 {
		t.Fatalf("%+v", st)
	}

	// many small indexes: the open files are what there is a limit for
	s.searchMemory = 1 << 40
	old := maxSearchFiles
	maxSearchFiles = 1
	t.Cleanup(func() { maxSearchFiles = old })
	wantWhole(t, "one again", x, one)
	wantWhole(t, "two again", y, two)
	if x.loaded || !y.loaded {
		t.Fatalf("over the limit of files, in memory: %v and %v", x.loaded, y.loaded)
	}
	// a search in an index does not lose it
	err := y.Search(func(segs []*searchindex.Segment, _ func(string) bool) error {
		s.trimSearches(x)
		return segs[0].Check()
	})
	if err != nil || !y.loaded {
		t.Fatalf("%v, in memory: %v", err, y.loaded)
	}
}

// mk-admin rebuilds an index next to mk-mail: the indexer leaves it alone meanwhile, and then goes on from what is on
// disk.
func TestRebuildNextToTheIndexer(t *testing.T) {
	smallIndexer(t)
	s := newTestStore(t, noSyncFS{})
	ix := startIndexer(t, s, 1<<30, indexerStart)
	h := open(t, s, mbA)
	msgs := searchMail(t, h, 0, 10)
	ix.drain(t)
	admin, err := OpenForBackup(s.root, quiet())
	if err != nil {
		t.Fatal(err)
	}

	unlock, err := admin.lockSearch(mbA, true)
	if err != nil {
		t.Fatal(err)
	}
	searchMail(t, h, 10, 1)
	ix.drain(t)
	if st := ix.Status(); st.Failing != 0 || st.Waiting != 1 {
		t.Fatalf("during a rebuild: %+v", st)
	}
	if err := indexOf(s, mbA).Flush(); !errors.Is(err, ErrSearchBusy) {
		t.Fatalf("%v", err)
	}
	if n := heldOf(t, s, h); n != 10 { // what was open goes on answering
		t.Fatalf("a search finds %d held", n)
	}
	unlock()

	if _, err := h.Expunge(h.Inbox(), []uint32{msgs[0].UID}); err != nil {
		t.Fatal(err)
	}
	if rep, err := admin.RebuildSearch(mbA); err != nil || rep.Messages != 10 || rep.Indexed != 10 || rep.Dead != 0 {
		t.Fatalf("%+v %v", rep, err)
	}
	searchMail(t, h, 11, 3)
	ix.settle(t)
	wantWhole(t, "after the rebuild", indexOf(s, mbA), h)
	onlyItsFiles(t, "after the rebuild", s, indexOf(s, mbA))

	// the index is not in memory, and what is there now holds less: the search asks for a reconcile
	if !indexOf(s, mbA).evict() {
		t.Fatal("not evicted")
	}
	dir, _ := Path(s.root, Loc{Kind: KindSearchManifest, Mailbox: mbA})
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if n := heldOf(t, s, h); n != 0 {
		t.Fatalf("%d held of an index that is gone", n)
	}
	ix.settle(t)
	wantWhole(t, "after it was gone", indexOf(s, mbA), h)
}

// A manifest another process wrote is seen as one even when its inode and time are those of the one before.
func TestAReplacedManifestIsSeen(t *testing.T) {
	s := newTestStore(t, noSyncFS{})
	h := open(t, s, mbA)
	ix := startIndexer(t, s, 1<<30, indexerStart)
	searchMail(t, h, 0, 3)
	ix.settle(t)
	x := indexOf(s, mbA)
	if err := x.Flush(); err != nil {
		t.Fatal(err)
	}

	p, _ := Path(s.root, Loc{Kind: KindSearchManifest, Mailbox: mbA})
	before, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(`{"version":1,"id":"0123456789abcdef","segments":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, before.ModTime(), before.ModTime()); err != nil {
		t.Fatal(err)
	}
	if after, err := os.Lstat(p); err != nil || !os.SameFile(before, after) || !after.ModTime().Equal(before.ModTime()) {
		t.Fatalf("not the same inode and time: %v", err)
	}
	if err := x.Flush(); !errors.Is(err, errSearchReplaced) {
		t.Fatalf("%v", err)
	}

	// two manifests with the same segments differ too
	if err := x.writeManifest(nil); err != nil {
		t.Fatal(err)
	}
	one := x.manifest
	if err := x.writeManifest(nil); err != nil {
		t.Fatal(err)
	}
	if string(one) == string(x.manifest) {
		t.Fatalf("written twice alike: %s", one)
	}
}

// An error is tried again later, one mailbox's error holds up no other, and a purge that fails holds up nothing.
func TestIndexerAfterErrors(t *testing.T) {
	smallIndexer(t)
	ffs := &failFS{}
	s := newTestStore(t, crashFS{ffs})
	fail := func(op string) {
		ffs.mu.Lock()
		ffs.failOn = op
		ffs.mu.Unlock()
	}
	ix := startIndexer(t, s, 1<<30, indexerStart)
	h := open(t, s, mbA)
	msgs := searchMail(t, h, 0, 4)
	ix.drain(t)

	searchMail(t, h, 4, 1)
	fail("append")
	if wait := ix.drain(t); wait != searchRetryFirst {
		t.Fatalf("the next try is in %v", wait)
	}
	if st := ix.Status(); st.Failing != 1 || st.LastError == "" || st.Waiting != 1 {
		t.Fatalf("%+v", st)
	}
	ix.clock = ix.clock.Add(searchRetryFirst)
	if wait := ix.drain(t); wait != 2*searchRetryFirst {
		t.Fatalf("the try after that is in %v", wait)
	}
	fail("")
	ix.settle(t)
	if st := ix.Status(); st.LastError != "" || st.Waiting != 0 {
		t.Fatalf("%+v", st)
	}
	wantWhole(t, "after the disk was full", indexOf(s, mbA), h)

	if _, err := h.Expunge(h.Inbox(), []uint32{msgs[0].UID}); err != nil {
		t.Fatal(err)
	}
	ix.drain(t)
	fail("rename") // a segment or a journal cannot be replaced, and an append can be made
	ix.pass(t, searchPurgeQuiet)
	if st := ix.Status(); st.Failing != 1 || st.PurgeWaiting != 1 {
		t.Fatalf("%+v", st)
	}
	fail("")
	m := searchMail(t, h, 5, 1)[0]
	fail("rename")
	ix.drain(t)
	held := false
	indexOf(s, mbA).Search(func(_ []*searchindex.Segment, is func(string) bool) error { held = is(m.Blob); return nil })
	if !held {
		t.Fatal("a purge that fails holds up the indexing")
	}
	ix.clock = ix.clock.Add(searchPurgeBound)
	if ix.drain(t); ix.Status().PurgeOverdue != 1 {
		t.Fatalf("%+v", ix.Status())
	}
	fail("")
	ix.settle(t)
	if st := ix.Status(); st.PurgeWaiting != 0 || st.PurgeOverdue != 0 {
		t.Fatalf("%+v", st)
	}
	wantWhole(t, "after the purge", indexOf(s, mbA), h)
}

// A message that cannot be read is passed over, once, and the rest is indexed.
func TestIndexerPassesOverAnUnreadableMessage(t *testing.T) {
	smallIndexer(t)
	s := newTestStore(t, noSyncFS{})
	h := open(t, s, mbA)
	msgs := searchMail(t, h, 0, 12)
	p, _ := Path(s.root, Loc{Kind: KindBlob, Mailbox: mbA, Blob: msgs[11].Blob})
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(p, 0o700); err != nil {
		t.Fatal(err)
	}
	ix := startIndexer(t, s, 1<<30, indexerStart)
	ix.drain(t)
	if st := ix.Status(); st.Unreadable == 0 || st.Unreadable > 2 || st.Waiting != 0 || st.Indexed != 11 || st.Failing != 0 {
		t.Fatalf("%+v", st)
	}
}

// Damage that a search meets is repaired without any change of the mailbox, and counted.
func TestIndexerRepairsWhatASearchFinds(t *testing.T) {
	smallIndexer(t)
	s := newTestStore(t, noSyncFS{})
	ix := startIndexer(t, s, 1<<30, indexerStart)
	h := open(t, s, mbA)
	searchMail(t, h, 0, 8)
	ix.drain(t)
	x := indexOf(s, mbA)
	p, _ := Path(s.root, Loc{Kind: KindSearchSegment, Mailbox: mbA, Segment: x.segments[0].id})
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	data[strings.Index(string(data), "everyone")] ^= 1
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	err = x.Search(func(segs []*searchindex.Segment, _ func(string) bool) error {
		return segs[0].Exact("b everyone", segs[0].NewSet())
	})
	if !errors.Is(err, searchindex.ErrCorrupt) {
		t.Fatalf("%v", err)
	}
	ix.settle(t)
	wantWhole(t, "after", x, h)
	onlyItsFiles(t, "after", s, x)
	if st := ix.Status(); st.Damaged != 1 {
		t.Fatalf("%+v", st)
	}
}

// A mailbox that is removed is forgotten, and its directory does not come back.
func TestIndexerForgetsARemovedMailbox(t *testing.T) {
	smallIndexer(t)
	s := newTestStore(t, noSyncFS{})
	ix := startIndexer(t, s, 1<<30, indexerStart)
	owner := Mailbox{Tenant: mbA.Tenant, ID: mbB.ID}
	open(t, s, owner)
	h := open(t, s, mbA)
	searchMail(t, h, 0, 6)
	ix.step(context.Background())
	if err := s.BeginRemoval(mbA, Removal{Owner: owner, Keep: true, Folder: "Old account"}); err != nil {
		t.Fatal(err)
	}
	ix.step(context.Background())
	if err := s.FinishRemoval(mbA); err != nil {
		t.Fatal(err)
	}
	ix.pass(t, time.Hour)
	if ix.boxes[mbA] != nil || indexOf(s, mbA) != nil || ix.Status().Failing != 0 {
		t.Fatalf("%+v", ix.Status())
	}
	dir, _ := Path(s.root, Loc{Kind: KindMailbox, Mailbox: mbA})
	if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the mailbox is back: %v", err)
	}
	wantWhole(t, "the owner", indexOf(s, owner), open(t, s, owner))
}

// Run works on its own: what is there at the start, a new mailbox and a new message, until it is told to stop.
func TestIndexerRun(t *testing.T) {
	s := newTestStore(t, noSyncFS{})
	h := open(t, s, mbA)
	searchMail(t, h, 0, 5)
	if _, err := NewIndexer(s, MinSearchMemory-1, quiet()); err == nil {
		t.Fatal("a budget below the least is taken")
	}
	ix, err := NewIndexer(s, DefaultSearchMemory, quiet())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); ix.Run(ctx) }()
	wait := func(n uint64) {
		t.Helper()
		for end := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			if st := ix.Status(); st.Indexed == n && st.Waiting == 0 {
				return
			} else if time.Now().After(end) {
				t.Fatalf("%+v", st)
			}
		}
	}
	wait(5)
	other := open(t, s, mbB)
	searchMail(t, other, 0, 2)
	wait(7)
	searchMail(t, h, 5, 1)
	wait(8)
	cancel()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("Run does not end")
	}
	wantWhole(t, "one", indexOf(s, mbA), h)
	wantWhole(t, "two", indexOf(s, mbB), other)
}

// The daemon answers /healthz from its start, which can be before the indexer has looked at anything.
func TestTheIndexerTellsItsBudgetBeforeItsFirstWork(t *testing.T) {
	ix, err := NewIndexer(newTestStore(t, noSyncFS{}), MinSearchMemory, quiet())
	if err != nil {
		t.Fatal(err)
	}
	if st := ix.Status(); st != (IndexerStatus{MemoryMax: MinSearchMemory}) {
		t.Fatalf("%+v", st)
	}
}
