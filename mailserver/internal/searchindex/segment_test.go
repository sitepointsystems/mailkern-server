// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package searchindex

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/mailtext"
)

type message struct {
	id   ID
	row  Row
	keys []string
}

// messages makes n messages with words of a few letters, so that keys share starts and are shared by messages.
func messages(rng *rand.Rand, n int) []message {
	word := func() string {
		b := make([]byte, 1+rng.IntN(4))
		for i := range b {
			b[i] = "abcde"[rng.IntN(5)]
		}
		return string(b)
	}
	out := make([]message, n)
	for i := range out {
		m := &out[i]
		for j := range m.id {
			m.id[j] = byte(rng.Uint32())
		}
		m.row = Row{From: word(), To: word(), Subject: word() + " æ " + word(), HasAttachment: rng.IntN(2) == 0}
		if rng.IntN(4) > 0 {
			m.row.HasSent, m.row.Sent = true, rng.Int64N(1<<40)-1<<39
		}
		ws := mailtext.NewWordSet()
		ws.Add(mailtext.InSubject, m.row.Subject)
		ws.Add(mailtext.InFrom, m.row.From)
		for range rng.IntN(30) {
			ws.Add(mailtext.InBody, word())
		}
		m.keys = ws.Keys()
	}
	return out
}

func build(t testing.TB, msgs []message) []byte {
	t.Helper()
	b := NewBuilder()
	for _, m := range msgs {
		if err := b.Add(m.id, m.row, m.keys); err != nil {
			t.Fatal(err)
		}
	}
	var out bytes.Buffer
	if err := b.Write(&out); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func open(t testing.TB, file []byte) *Segment {
	t.Helper()
	s, err := Open(bytes.NewReader(file), int64(len(file)))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// holding is what a lookup must find: the messages with a key that match accepts.
func holding(s *Segment, msgs []message, match func(string) bool) Set {
	set := s.NewSet()
	for n, m := range msgs {
		if slices.ContainsFunc(m.keys, match) {
			set.add(uint32(n))
		}
	}
	return set
}

func allKeys(msgs []message) []string {
	keys := map[string]bool{}
	for _, m := range msgs {
		for _, k := range m.keys {
			keys[k] = true
		}
	}
	return slices.Sorted(maps.Keys(keys))
}

func TestRoundTrip(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 1))
	for _, n := range []int{0, 1, 2, 63, 64, 65, 700} {
		msgs := messages(rng, n)
		s := open(t, build(t, msgs))
		if err := s.Check(); err != nil {
			t.Fatalf("%d messages: %v", n, err)
		}
		if s.Len() != n {
			t.Fatalf("%d messages read as %d", n, s.Len())
		}
		for i, m := range msgs {
			if s.ID(i) != m.id || s.Row(i) != m.row {
				t.Fatalf("message %d of %d is %x %+v, not %x %+v", i, n, s.ID(i), s.Row(i), m.id, m.row)
			}
		}
		keys := allKeys(msgs)
		if int(s.keys) != len(keys) {
			t.Fatalf("%d messages: %d keys, not %d", n, s.keys, len(keys))
		}
		for _, k := range slices.Concat(keys, []string{"", "a", "b", "b ", "b aaaaa", "s zz", "z", "\xff"}) {
			got := s.NewSet()
			if err := s.Exact(k, got); err != nil {
				t.Fatal(err)
			}
			if want := holding(s, msgs, func(key string) bool { return key == k }); !slices.Equal(got, want) {
				t.Fatalf("%d messages: Exact(%q) finds %d messages, not %d", n, k, got.Len(), want.Len())
			}
			for cut := range len(k) + 1 {
				prefix := k[:cut]
				got := s.NewSet()
				if _, err := s.Prefix(prefix, math.MaxInt, got); err != nil {
					t.Fatal(err)
				}
				want := holding(s, msgs, func(key string) bool { return strings.HasPrefix(key, prefix) })
				if !slices.Equal(got, want) {
					t.Fatalf("%d messages: Prefix(%q) finds %d messages, not %d", n, prefix, got.Len(), want.Len())
				}
				if len(keys) > 200 && cut > 3 {
					break
				}
			}
		}
	}
}

func TestPrefixLimit(t *testing.T) {
	var msgs []message
	for i := range 300 {
		msgs = append(msgs, message{id: ID{byte(i), byte(i >> 8)}, keys: []string{fmt.Sprintf("b k%03d", i)}})
	}
	s := open(t, build(t, msgs))
	for _, c := range []struct {
		prefix    string
		limit     int
		ok        bool
		wantFound int
	}{
		{"b k", 300, true, 300},
		{"b k", 299, false, 0},
		{"b k1", 100, true, 100},
		{"b k1", 99, false, 0},
		{"b k299", 1, true, 1},
		{"b x", 0, true, 0},
	} {
		set := s.NewSet()
		keys, err := s.Prefix(c.prefix, c.limit, set)
		if err != nil || (keys <= c.limit) != c.ok || c.ok && keys != c.wantFound || set.Len() != c.wantFound {
			t.Errorf("Prefix(%q, %d) = %v, %v with %d messages", c.prefix, c.limit, keys, err, set.Len())
		}
	}
}

func TestSet(t *testing.T) {
	s := open(t, build(t, messages(rand.New(rand.NewPCG(2, 2)), 130)))
	a, b := s.NewSet(), s.NewSet()
	for n := range 130 {
		if n%2 == 0 {
			a.add(uint32(n))
		}
		if n%3 == 0 {
			b.add(uint32(n))
		}
	}
	both, either := slices.Clone(a), slices.Clone(a)
	both.Intersect(b)
	either.Union(b)
	count := [2]int{}
	for n := range 130 {
		if both.Has(n) != (n%6 == 0) || either.Has(n) != (n%2 == 0 || n%3 == 0) {
			t.Errorf("message %d: in both %v, in either %v", n, both.Has(n), either.Has(n))
		}
		if both.Has(n) {
			count[0]++
		}
		if either.Has(n) {
			count[1]++
		}
	}
	if both.Len() != count[0] || either.Len() != count[1] {
		t.Errorf("Len is %d and %d, not %v", both.Len(), either.Len(), count)
	}
}

func TestAddRefuses(t *testing.T) {
	b := NewBuilder()
	longest := mailtext.Key(mailtext.InBody, strings.Repeat("x", mailtext.MaxWordBytes))
	if err := b.Add(ID{1}, Row{}, []string{longest, "b a", "b a"}); err != nil {
		t.Fatal(err)
	}
	for name, err := range map[string]error{
		"a message twice": b.Add(ID{1}, Row{}, []string{"b no"}),
		"a long key":      b.Add(ID{2}, Row{}, []string{"b no", longest + "x"}),
		"an empty key":    b.Add(ID{2}, Row{}, []string{"b no", ""}),
	} {
		if err == nil {
			t.Errorf("%s is taken", name)
		}
	}
	var out bytes.Buffer
	if err := b.Write(&out); err != nil {
		t.Fatal(err)
	}
	s := open(t, out.Bytes())
	if err := s.Check(); err != nil || s.Len() != 1 || s.keys != 2 {
		t.Errorf("after the refusals: %v, %d messages, %d keys", err, s.Len(), s.keys)
	}
}

func TestSortKeysAreCut(t *testing.T) {
	long := strings.Repeat("x", MaxSortKeyBytes-1)
	row := Row{Sent: math.MinInt64, From: long + "æ", To: long + "yz", Subject: strings.Repeat("\x80", 200)}
	s := open(t, build(t, []message{{row: row}}))
	want := Row{Sent: math.MinInt64, From: long, To: long + "y", Subject: strings.Repeat("\x80", MaxSortKeyBytes-4)}
	if got := s.Row(0); got != want {
		t.Errorf("the row is %+v", got)
	}
}

// The subscription fields (#1156): the sender and name are kept with Unsubscribe only, an address of the longest
// length too (its length takes two bytes), and they come through a merge.
func TestSubscriptionRows(t *testing.T) {
	longest := strings.Repeat("a", MaxSenderBytes-len("@example.com")) + "@example.com"
	rows := []Row{
		{Unsubscribe: true, Sender: "news@example.com", SenderName: "News", FailedChecks: true, From: "news"},
		{Unsubscribe: true, Sender: longest, SenderName: strings.Repeat("n", 100)},
		{Sender: "kept@example.com", SenderName: "only with the flag", FailedChecks: true},
		{Unsubscribe: true, Sender: longest + "x"}, // too long: no sender, so no flag
		{Unsubscribe: true},
		// a name of 2-byte characters whose 33rd would end past byte 64: cut at a character, so 32 of them
		{Unsubscribe: true, Sender: "jorg@example.com", SenderName: "x" + strings.Repeat("ö", 40)},
	}
	want := []Row{
		rows[0],
		{Unsubscribe: true, Sender: longest, SenderName: strings.Repeat("n", MaxSortKeyBytes)},
		{FailedChecks: true},
		{},
		{},
		{Unsubscribe: true, Sender: "jorg@example.com", SenderName: "x" + strings.Repeat("ö", 31)},
	}
	var msgs []message
	for i, r := range rows {
		msgs = append(msgs, message{id: ID{byte(i + 1)}, row: r, keys: []string{"b x"}})
	}
	s := open(t, build(t, msgs))
	var merged bytes.Buffer
	if _, err := Merge(&merged, []*Segment{s}, func(ID) bool { return false }); err != nil {
		t.Fatal(err)
	}
	for _, seg := range []*Segment{s, open(t, merged.Bytes())} {
		for i := range want {
			if got := seg.Row(i); got != want[i] {
				t.Errorf("row %d: %+v, want %+v", i, got, want[i])
			}
		}
	}
	// a flag this version does not know is damage
	doc := appendDoc(nil, ID{1}, Row{})
	doc[idBytes] = rowUnknown
	if _, _, ok := decodeRow(doc[idBytes:]); ok {
		t.Error("an unknown flag was read")
	}
	// a flagged row without its sender is damage
	doc = appendDoc(nil, ID{1}, Row{})
	doc[idBytes] = rowUnsubscribe
	if _, _, ok := decodeRow(append(doc[idBytes:], 0, 0)); ok {
		t.Error("a flagged row without a sender was read")
	}
}

// A merge is the same file as a segment built from the same messages at once, whatever is dead and however the
// messages were split.
func TestMerge(t *testing.T) {
	rng := rand.New(rand.NewPCG(3, 3))
	for round := range 60 {
		msgs := messages(rng, rng.IntN(300))
		var segs []*Segment
		for rest := msgs; len(rest) > 0 || len(segs) == 0; {
			n := min(len(rest), rng.IntN(120))
			segs = append(segs, open(t, build(t, rest[:n])))
			rest = rest[n:]
		}
		dead := map[ID]bool{}
		live := slices.DeleteFunc(slices.Clone(msgs), func(m message) bool {
			dead[m.id] = rng.IntN(5) < round%6 // round 5 of 6 leaves none
			return dead[m.id]
		})
		if round%3 == 0 && len(msgs) > 0 { // a message in two segments counts once
			segs = append(segs, open(t, build(t, msgs[len(msgs)/2:])))
		}
		var out bytes.Buffer
		n, err := Merge(&out, segs, func(id ID) bool { return dead[id] })
		if err != nil {
			t.Fatal(err)
		}
		if n != len(live) || !bytes.Equal(out.Bytes(), build(t, live)) {
			t.Fatalf("round %d: %d segments merged to %d messages differ from the %d built at once", round, len(segs), n, len(live))
		}
		if err := open(t, out.Bytes()).Check(); err != nil {
			t.Fatal(err)
		}
	}
}

// Every byte of a segment is covered by a checksum that is checked before the byte is used: a changed one is
// refused when the file is opened, or else by Check, by a merge, and by each lookup that would have read it.
func TestDamageIsRefused(t *testing.T) {
	msgs := messages(rand.New(rand.NewPCG(4, 4)), 40)
	file := build(t, msgs)
	good := open(t, file)
	keys := allKeys(msgs)
	if len(good.blocks) < 3 {
		t.Fatalf("only %d blocks", len(good.blocks))
	}
	var want []Set
	for _, k := range keys {
		set := good.NewSet()
		if err := good.Exact(k, set); err != nil {
			t.Fatal(err)
		}
		want = append(want, set)
	}
	opened := 0
	for at := range file {
		for _, flip := range []byte{0xff, 1 << (at % 8)} {
			bad := bytes.Clone(file)
			bad[at] ^= flip
			s, err := Open(bytes.NewReader(bad), int64(len(bad)))
			if err != nil {
				if !errors.Is(err, ErrCorrupt) {
					t.Fatalf("byte %d: %v", at, err)
				}
				continue
			}
			opened++
			if err := s.Check(); !errors.Is(err, ErrCorrupt) {
				t.Fatalf("byte %d changed by %#x passes Check: %v", at, flip, err)
			}
			if _, err := Merge(io.Discard, []*Segment{good, s}, func(ID) bool { return false }); !errors.Is(err, ErrCorrupt) {
				t.Fatalf("byte %d changed by %#x is merged: %v", at, flip, err)
			}
			refused := 0
			for i := at % 5; i < len(keys); i += 5 {
				set := s.NewSet()
				if err := s.Exact(keys[i], set); errors.Is(err, ErrCorrupt) {
					refused++
				} else if err != nil || !slices.Equal(set, want[i]) {
					t.Fatalf("byte %d changed by %#x: %q is answered wrong, %v", at, flip, keys[i], err)
				}
			}
			if refused == 0 {
				t.Fatalf("byte %d changed by %#x: no lookup notices", at, flip)
			}
		}
	}
	if opened == 0 {
		t.Error("the postings and the dictionary are read at Open")
	}
	for size := range file {
		if _, err := Open(bytes.NewReader(file[:size]), int64(size)); !errors.Is(err, ErrCorrupt) {
			t.Fatalf("cut to %d bytes: %v", size, err)
		}
		// a file that is shorter than its size says
		if _, err := Open(bytes.NewReader(file[:size]), int64(len(file))); !errors.Is(err, ErrCorrupt) {
			t.Fatalf("ends after %d bytes: %v", size, err)
		}
	}
	if _, err := Open(bytes.NewReader(append(bytes.Clone(file), 0)), int64(len(file))+1); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("a byte more: %v", err)
	}
}

// A footer with the right checksum can still say anything.
func TestFooterLies(t *testing.T) {
	file := build(t, messages(rand.New(rand.NewPCG(5, 5)), 40))
	s := open(t, file)
	var lengths [sections]uint64
	for i, n := range s.lengths {
		lengths[i] = uint64(n)
	}
	docs, keys := uint32(s.Len()), s.keys
	try := func(name string, lengths [sections]uint64, docs uint32, keys uint64) error {
		bad := append(bytes.Clone(file[:len(file)-footerSize]), footer(lengths, s.sums, docs, keys)...)
		_, err := Open(bytes.NewReader(bad), int64(len(bad)))
		if err != nil && !errors.Is(err, ErrCorrupt) {
			t.Errorf("%s: %v", name, err)
		}
		return err
	}
	if err := try("the truth", lengths, docs, keys); err != nil {
		t.Fatal(err)
	}
	wrap, huge, shifted := lengths, lengths, lengths
	wrap[0] += 1 << 63
	wrap[1] += 1 << 63 // the sum is the same modulo 2^64
	huge[3] = math.MaxUint64
	shifted[0]--
	shifted[1]++
	for name, err := range map[string]error{
		"lengths that wrap":  try("lengths that wrap", wrap, docs, keys),
		"a huge length":      try("a huge length", huge, docs, keys),
		"a shifted length":   try("a shifted length", shifted, docs, keys),
		"a message more":     try("a message more", lengths, docs+1, keys),
		"a message less":     try("a message less", lengths, docs-1, keys),
		"no message":         try("no message", lengths, 0, keys),
		"4 billion messages": try("4 billion messages", lengths, math.MaxUint32, keys),
		"no key":             try("no key", lengths, docs, 0),
		"a block more":       try("a block more", lengths, docs, keys+blockKeys),
		"2^64 keys":          try("2^64 keys", lengths, docs, math.MaxUint64),
	} {
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

type failing struct {
	io.ReaderAt
	after int // reads that work
}

var errDisk = errors.New("the disk")

func (f *failing) ReadAt(b []byte, at int64) (int, error) {
	if f.after--; f.after < 0 {
		return 0, errDisk
	}
	return f.ReaderAt.ReadAt(b, at)
}

func (f *failing) Write(b []byte) (int, error) {
	if f.after -= len(b); f.after < 0 {
		return 0, errDisk
	}
	return len(b), nil
}

// A disk that fails is not a damaged segment: it must not be set aside for it.
func TestDiskErrors(t *testing.T) {
	msgs := messages(rand.New(rand.NewPCG(6, 6)), 40)
	file := build(t, msgs)
	failed := 0
	for reads := range 100 {
		s, err := Open(&failing{bytes.NewReader(file), reads}, int64(len(file)))
		if err == nil {
			set := s.NewSet()
			err = errors.Join(s.Exact(msgs[0].keys[0], set), s.Check())
		}
		if err == nil {
			break
		}
		failed++
		if !errors.Is(err, errDisk) || errors.Is(err, ErrCorrupt) {
			t.Fatalf("read %d fails: %v", reads, err)
		}
	}
	if failed < 8 || failed == 100 {
		t.Errorf("%d reads were made to fail", failed)
	}
	b := NewBuilder()
	if err := b.Add(msgs[0].id, msgs[0].row, msgs[0].keys); err != nil {
		t.Fatal(err)
	}
	if err := b.Write(&failing{after: 10}); !errors.Is(err, errDisk) {
		t.Errorf("a write that fails: %v", err)
	}
	if _, err := Merge(&failing{after: 10}, []*Segment{open(t, file)}, func(ID) bool { return false }); !errors.Is(err, errDisk) {
		t.Errorf("a merge whose write fails: %v", err)
	}
}
