package bayes

import (
	"cmp"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
)

// The corpus is our own, never users' mail (docs/MAILSERVER.md, M6): messages drawn from a vocabulary of spam
// words, one of ham words and one both share, with a seeded generator so every run trains the same.
var (
	spamWords   = strings.Fields("winner prize claim urgent lottery bitcoin casino jackpot unclaimed inheritance pharmacy discount viagra refinance guaranteed bonus")
	hamWords    = strings.Fields("meeting agenda invoice project deadline review minutes quarterly budget schedule draft colleague attached roadmap retrospective")
	commonWords = strings.Fields("hello please today thanks regards about with from your this that have will")
)

func message(r *rand.Rand, own []string) Text {
	var b strings.Builder
	for range 40 {
		w := commonWords[r.IntN(len(commonWords))]
		if r.IntN(2) == 0 {
			w = own[r.IntN(len(own))]
		}
		b.WriteString(w + " ")
	}
	return Text{Subject: own[r.IntN(len(own))] + " " + commonWords[r.IntN(len(commonWords))], Bodies: []string{b.String()}}
}

func trained(t *testing.T, nspam, nham int) *DB {
	t.Helper()
	r := rand.New(rand.NewPCG(1, 2))
	d := NewDB()
	for range nspam {
		d.Learn(Tokenize(message(r, spamWords)), true)
	}
	for range nham {
		d.Learn(Tokenize(message(r, hamWords)), false)
	}
	return d
}

// goldenWinner is HashToken("winner"), fixed by the file format.
const goldenWinner = "dfb1cac319e3b8cf"

func TestHashTokenIsStable(t *testing.T) {
	// The value is part of the file format: a change would make every tenant's database meaningless.
	if got := HashToken("winner"); got != HashToken("winner") || got == HashToken("Winner") || got == HashToken("subject:winner") {
		t.Fatal("tokens of different text share a value, or one text has two")
	}
	if got, want := fmt.Sprintf("%016x", uint64(HashToken("winner"))), goldenWinner; got != want {
		t.Fatalf("HashToken(winner) = %s, the format says %s", got, want)
	}
}

func TestTokenize(t *testing.T) {
	text := Text{
		Subject: "FREE Prize!!",
		From:    []string{"Sender@Mail.Example.com", "not an address"},
		Bodies: []string{"Claim your prize at https://user@www.Promo.Deals.Example.net:8443/x?y now, or write to help@example.org. " +
			"ok a an " + strings.Repeat("x", 45) + " (prize) $100"},
		Attachments: []Attachment{{Name: "invoice.pdf.exe", Type: "application/octet-stream"}},
	}
	got := map[Token]bool{}
	for _, tok := range Tokenize(text) {
		if got[tok] {
			t.Fatal("a token was given twice")
		}
		got[tok] = true
	}
	for _, want := range []string{
		"subject:free", "subject:prize", "from:sender@mail.example.com", "from-domain:mail.example.com",
		"claim", "your", "prize", "url:promo.deals.example.net", "url:deals.example.net", "url:example.net",
		"email:example.org", "skip:x 40", "$100", "attach-ext:exe", "attach-type:application/octet-stream",
	} {
		if !got[HashToken(want)] {
			t.Errorf("no token %q", want)
		}
	}
	for _, not := range []string{"ok", "a", "an", "free", "subject:prize!!", "url:www.promo.deals.example.net", "url:net", "from:not an address"} {
		if got[HashToken(not)] {
			t.Errorf("token %q", not)
		}
	}
}

func TestTokenizeLimits(t *testing.T) {
	// More distinct words than MaxMessageTokens: the rest are left out.
	var b strings.Builder
	for i := range 2 * MaxMessageTokens {
		fmt.Fprintf(&b, "word%d ", i)
	}
	if n := len(Tokenize(Text{Bodies: []string{b.String()}})); n != MaxMessageTokens {
		t.Fatalf("%d tokens", n)
	}
	// Text past MaxText is not read, across bodies.
	long := strings.Repeat("aaa ", MaxText/4)
	got := Tokenize(Text{Bodies: []string{long, "lateword"}})
	if slices.Contains(got, HashToken("lateword")) {
		t.Fatal("a word past MaxText was read")
	}
	// A subject is read up to MaxSubject, cut on a whole rune.
	got = Tokenize(Text{Subject: strings.Repeat("ø", MaxSubject) + " late"})
	if slices.Contains(got, HashToken("subject:late")) {
		t.Fatal("a subject word past MaxSubject was read")
	}
	// Invalid bytes become one U+FFFD, which is no word.
	if got := Tokenize(Text{Subject: "\xff\xfe\xfd broken"}); !slices.Equal(got, []Token{HashToken("subject:broken")}) {
		t.Fatalf("invalid UTF-8: %d tokens", len(got))
	}
}

func TestLearnUnlearn(t *testing.T) {
	d := NewDB()
	a, b := HashToken("a"), HashToken("b")
	d.Learn([]Token{a, b, a}, true) // a repeated token counts once
	d.Learn([]Token{a}, false)
	if s, h := d.Messages(); s != 1 || h != 1 {
		t.Fatalf("messages %d %d", s, h)
	}
	if s, h := d.counts(a); s != 1 || h != 1 {
		t.Fatalf("a: %d %d", s, h)
	}
	d.Unlearn([]Token{a, b}, true)
	if s, h := d.Messages(); s != 0 || h != 1 {
		t.Fatalf("messages %d %d", s, h)
	}
	if d.Len() != 1 {
		t.Fatalf("b, with no count left, is still held: %d tokens", d.Len())
	}
	// Unlearning what was never learnt stops at zero.
	d.Unlearn([]Token{a, b}, true)
	d.Unlearn([]Token{a}, false)
	d.Unlearn([]Token{a}, false)
	if s, h := d.Messages(); s != 0 || h != 0 || d.Len() != 0 {
		t.Fatalf("messages %d %d, %d tokens", s, h, d.Len())
	}
	// Counts stop at the largest value instead of wrapping.
	d = &DB{spam: math.MaxUint32, entries: []entry{{tok: a, spam: math.MaxUint32}}}
	d.Learn([]Token{a}, true)
	if s, _ := d.counts(a); s != math.MaxUint32 || d.spam != math.MaxUint32 {
		t.Fatal("a count wrapped")
	}
	// The entries stay sorted and distinct after training in any order.
	d = NewDB()
	r := rand.New(rand.NewPCG(3, 4))
	for range 50 {
		toks := make([]Token, 100)
		for i := range toks {
			toks[i] = Token(r.Uint64N(500))
		}
		d.Learn(toks, r.IntN(2) == 0)
	}
	if !slices.IsSortedFunc(d.entries, func(x, y entry) int {
		if x.tok == y.tok {
			t.Fatal("a token is held twice")
		}
		return cmp.Compare(x.tok, y.tok)
	}) {
		t.Fatal("entries out of order")
	}
}

func TestPrune(t *testing.T) {
	d := NewDB()
	for i := range 100 {
		toks := []Token{Token(i)}
		for range i % 5 {
			d.Learn(toks, true)
		}
		d.Learn(toks, false)
	}
	if d.Prune(100) || d.Len() != 100 {
		t.Fatal("pruned under the limit")
	}
	if !d.Prune(50) || d.Len() != 45 {
		t.Fatalf("pruned to %d tokens", d.Len())
	}
	for _, e := range d.entries {
		if e.spam+e.ham < 3 { // the 20 tokens seen 5 times and the 20 seen 4 times are kept, and 5 seen 3 times
			t.Fatalf("kept a token seen %d times", e.spam+e.ham)
		}
	}
	if !slices.IsSortedFunc(d.entries, func(x, y entry) int { return cmp.Compare(x.tok, y.tok) }) {
		t.Fatal("entries out of order")
	}
}

func TestEncodeDecode(t *testing.T) {
	d := trained(t, 30, 30)
	b, err := d.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	got, err := Decode(b)
	if err != nil {
		t.Fatal(err)
	}
	if got.spam != d.spam || got.ham != d.ham || !slices.Equal(got.entries, d.entries) {
		t.Fatal("the database changed on its way through the file")
	}
	empty, _ := NewDB().MarshalBinary()
	if e, err := Decode(empty); err != nil || e.Len() != 0 {
		t.Fatalf("empty: %v", err)
	}
	reseal := func(body []byte) []byte {
		sum := sha256.Sum256(body)
		return append(slices.Clone(body), sum[:]...)
	}
	body := b[:len(b)-32]
	swapped := slices.Clone(body)
	copy(swapped[headerSize:], body[headerSize+entrySize:headerSize+2*entrySize])
	copy(swapped[headerSize+entrySize:], body[headerSize:headerSize+entrySize])
	repeated := slices.Clone(body)
	copy(repeated[headerSize+entrySize:headerSize+2*entrySize], body[headerSize:headerSize+entrySize])
	zero := slices.Clone(body)
	clear(zero[headerSize+8 : headerSize+16])
	many := slices.Clone(body)
	many[16], many[17], many[18], many[19] = 0xff, 0xff, 0xff, 0xff
	for name, bad := range map[string][]byte{
		"nothing":      nil,
		"short":        b[:10],
		"magic":        append([]byte("MKBAYES3"), b[8:]...),
		"checksum":     append(slices.Clone(b[:len(b)-1]), b[len(b)-1]^1),
		"a byte off":   append(slices.Clone(b[:20]), append([]byte{b[20] ^ 1}, b[21:]...)...),
		"truncated":    reseal(body[:len(body)-1]),
		"extra":        reseal(append(slices.Clone(body), 0)),
		"out of order": reseal(swapped),
		"repeated":     reseal(repeated),
		"no count":     reseal(zero),
		"over ceiling": reseal(many),
		"too large":    make([]byte, MaxFileSize+1),
	} {
		if _, err := Decode(bad); !errors.Is(err, ErrCorrupt) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The ledger goes through the file, a key twice in it is out of form, and a version 1 file is read and written
// back as version 2.
func TestEncodeDecodeLedger(t *testing.T) {
	d := trained(t, 3, 3)
	d.Teach(10, []Token{1, 2}, true)
	d.Teach(20, []Token{2, 3}, false)
	d.Teach(31, []Token{3}, true) // the lowest bit is not part of the key
	b, _ := d.MarshalBinary()
	got, err := Decode(b)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.ledger.order, []uint64{11, 20, 31}) {
		t.Fatalf("ledger %v", got.ledger.order)
	}
	if spam, ok := got.Taught(30); !ok || !spam {
		t.Fatal("key 30 (taught as 31) is not known as spam")
	}
	body := slices.Clone(b[:len(b)-32])
	copy(body[len(body)-8:], body[len(body)-16:len(body)-8]) // the last entry repeats the one before
	sum := sha256.Sum256(body)
	if _, err := Decode(append(body, sum[:]...)); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("a key twice: %v", err)
	}

	// Version 1: the header without m, no ledger.
	v1 := append([]byte("MKBAYES1"), b[8:20]...)
	v1 = append(v1, b[headerSize:headerSize+got.Len()*entrySize]...)
	sum = sha256.Sum256(v1)
	v1 = append(v1, sum[:]...)
	old, err := Decode(v1)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(old.entries, got.entries) || old.ledger.len() != 0 {
		t.Fatal("a version 1 file read wrong")
	}
	again, _ := old.MarshalBinary()
	if string(again[:8]) != "MKBAYES2" {
		t.Fatal("not written back as version 2")
	}
	if _, err := Decode(v1[:len(v1)-40]); !errors.Is(err, ErrCorrupt) {
		t.Fatal("a short version 1 file was read")
	}
}

// Teaching a message counts it once; teaching it the other way takes the first back.
func TestTeach(t *testing.T) {
	d := NewDB()
	a, b := HashToken("a"), HashToken("b")
	if got := d.Teach(7, []Token{a, b}, true); got != Learnt {
		t.Fatal(got)
	}
	if got := d.Teach(7, []Token{a, b}, true); got != Known {
		t.Fatal(got)
	}
	if s, h := d.Messages(); s != 1 || h != 0 {
		t.Fatalf("%d %d after the same lesson twice", s, h)
	}
	if got := d.Teach(6, []Token{a, b}, false); got != Relearnt { // 6 and 7 differ only in the unused bit
		t.Fatal(got)
	}
	if s, h := d.Messages(); s != 0 || h != 1 {
		t.Fatalf("%d %d after it was taught as ham", s, h)
	}
	if s, h := d.counts(a); s != 0 || h != 1 {
		t.Fatalf("a: %d %d", s, h)
	}
	if spam, ok := d.Taught(7); !ok || spam || d.ledger.len() != 1 {
		t.Fatal("the ledger does not say ham once")
	}
	if Learnt.String() != "learnt" || Taught(0).String() != "none" {
		t.Fatal("names")
	}
	// Past MaxLedger the first taught is forgotten.
	d = NewDB()
	for i := range MaxLedger + 2 {
		d.Teach(MessageKey(i*2), nil, i%2 == 0)
	}
	if d.ledger.len() != MaxLedger || len(d.ledger.spam) != MaxLedger {
		t.Fatalf("ledger %d %d", d.ledger.len(), len(d.ledger.spam))
	}
	if _, ok := d.Taught(0); ok {
		t.Fatal("the first message is still known")
	}
	if _, ok := d.Taught(MessageKey((MaxLedger + 1) * 2)); !ok {
		t.Fatal("the last message is not known")
	}
	if _, err := Decode(must(d.MarshalBinary())); err != nil {
		t.Fatal(err)
	}
}

func TestTenantsTeach(t *testing.T) {
	st := &memStorage{files: map[string][]byte{}}
	ts, _ := NewTenants(st, DefaultSettings)
	toks := Tokenize(Text{Bodies: []string{"winner prize claim"}})
	got, err := ts.Teach(tenantA, []Lesson{{Key: 2, Tokens: toks, Spam: true}, {Key: 2, Tokens: toks, Spam: true}, {Key: 2, Tokens: toks}})
	if err != nil || !slices.Equal(got, []Taught{Learnt, Known, Relearnt}) {
		t.Fatalf("%v %v", got, err)
	}
	fresh, _ := NewTenants(st, DefaultSettings)
	if s, h, _ := fresh.Messages(tenantA); s != 0 || h != 1 {
		t.Fatalf("on file: %d %d", s, h)
	}
	st.failNext = errors.New("disk full")
	if _, err := ts.Teach(tenantA, []Lesson{{Key: 4, Tokens: toks, Spam: true}}); err == nil {
		t.Fatal("a failed write was not reported")
	}
	if _, err := ts.Teach(tenantA, make([]Lesson, MaxChanges+1)); err == nil {
		t.Fatal("more than MaxChanges lessons")
	}
}

func TestChi2Q(t *testing.T) {
	for _, c := range []struct {
		x2   float64
		v    int
		want float64
	}{
		{0, 2, 1}, {2, 2, math.Exp(-1)}, {4, 4, 3 * math.Exp(-2)}, {1e6, 300, 0}, {0, 300, 1},
	} {
		if got := chi2Q(c.x2, c.v); math.Abs(got-c.want) > 1e-12 {
			t.Errorf("chi2Q(%v, %d) = %v, want %v", c.x2, c.v, got, c.want)
		}
	}
}

func TestFloor(t *testing.T) {
	d := trained(t, 199, 400)
	spammy := Tokenize(Text{Subject: "winner prize", Bodies: []string{"claim your lottery jackpot bonus"}})
	if c := d.Classify(spammy, DefaultFloor); c.Scored || c.Probability != 0.5 {
		t.Fatalf("scored below the floor: %+v", c)
	}
	d.Learn(spammy, true)
	if c := d.Classify(spammy, DefaultFloor); !c.Scored {
		t.Fatalf("not scored at the floor: %+v", c)
	}
	for _, f := range []Floor{{19, 200}, {200, 0}, {MaxFloor + 1, 200}} {
		if f.Validate() == nil {
			t.Errorf("floor %+v accepted", f)
		}
	}
	if DefaultFloor.Validate() != nil || DefaultSettings.Validate() != nil {
		t.Fatal("the defaults are out of range")
	}
	// Whatever the floor, no score without both kinds trained.
	if c := (&DB{spam: 500}).Classify(spammy, Floor{}); c.Scored {
		t.Fatal("scored with no ham trained")
	}
}

func TestClassify(t *testing.T) {
	d := trained(t, 300, 300)
	r := rand.New(rand.NewPCG(9, 9)) // messages the database has not seen
	for range 20 {
		if c := d.Classify(Tokenize(message(r, spamWords)), DefaultFloor); !c.Scored || c.Probability < 0.99 || c.Clues == 0 {
			t.Fatalf("spam: %+v", c)
		}
		if c := d.Classify(Tokenize(message(r, hamWords)), DefaultFloor); !c.Scored || c.Probability > 0.01 {
			t.Fatalf("ham: %+v", c)
		}
	}
	// Words never trained, or seen as often in both, say nothing.
	if c := d.Classify(Tokenize(Text{Bodies: []string{"zebra quantum xylophone"}}), DefaultFloor); !c.Scored || c.Clues != 0 || c.Probability != 0.5 {
		t.Fatalf("unknown words: %+v", c)
	}
	if c := d.Classify(Tokenize(Text{Bodies: []string{strings.Join(commonWords, " ")}}), DefaultFloor); c.Clues != 0 {
		t.Fatalf("common words: %+v", c)
	}
	// Strong signs both ways give no opinion either way.
	mixed := d.Classify(Tokenize(Text{Bodies: []string{strings.Join(spamWords, " ") + " " + strings.Join(hamWords, " ")}}), DefaultFloor)
	if mixed.Probability < 0.2 || mixed.Probability > 0.8 {
		t.Fatalf("mixed: %+v", mixed)
	}
	// At most MaxClues tokens are combined, and the answer is the same for the tokens in any order.
	var many []Token
	for i := range 1000 {
		tok := HashToken(fmt.Sprintf("spamonly%d", i))
		many = append(many, tok)
	}
	for range 250 {
		d.Learn(many, true)
	}
	c := d.Classify(many, DefaultFloor)
	slices.Reverse(many)
	if c.Clues != MaxClues || d.Classify(many, DefaultFloor) != c {
		t.Fatalf("%+v", c)
	}
}

// memStorage keeps the files in memory, and can be told to fail.
type memStorage struct {
	mu       sync.Mutex
	files    map[string][]byte
	reads    int
	failNext error
}

func (m *memStorage) ReadBayes(tenant string, max int64) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reads++
	b, ok := m.files[tenant]
	if !ok {
		return nil, fmt.Errorf("open: %w", fs.ErrNotExist)
	}
	if int64(len(b)) > max {
		return nil, errors.New("too large")
	}
	return slices.Clone(b), nil
}

func (m *memStorage) WriteBayes(tenant string, data []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.failNext; err != nil {
		m.failNext = nil
		return err
	}
	m.files[tenant] = slices.Clone(data)
	return nil
}

const (
	tenantA = "11111111-1111-4111-8111-111111111111"
	tenantB = "22222222-2222-4222-8222-222222222222"
	tenantC = "33333333-3333-4333-8333-333333333333"
)

func trainTenant(t *testing.T, ts *Tenants, tenant string, n int) {
	t.Helper()
	r := rand.New(rand.NewPCG(5, 6))
	var changes []Change
	for range n {
		changes = append(changes, Change{Tokens: Tokenize(message(r, spamWords)), Spam: true}, Change{Tokens: Tokenize(message(r, hamWords))})
	}
	for len(changes) > 0 {
		k := min(len(changes), MaxChanges)
		if err := ts.Train(tenant, changes[:k]); err != nil {
			t.Fatal(err)
		}
		changes = changes[k:]
	}
}

func TestTenants(t *testing.T) {
	st := &memStorage{files: map[string][]byte{}}
	set := DefaultSettings
	set.MaxLoaded = 2
	ts, err := NewTenants(st, set)
	if err != nil {
		t.Fatal(err)
	}
	spammy := Tokenize(Text{Subject: "winner prize", Bodies: []string{"claim your lottery jackpot bonus"}})
	trainTenant(t, ts, tenantA, 250)

	// Tenant A scores; tenant B, untrained, does not, and has no file.
	if c, err := ts.Classify(tenantA, spammy); err != nil || !c.Scored || c.Probability < 0.99 {
		t.Fatalf("A: %+v %v", c, err)
	}
	if c, err := ts.Classify(tenantB, spammy); err != nil || c.Scored {
		t.Fatalf("B: %+v %v", c, err)
	}
	if _, ok := st.files[tenantB]; ok {
		t.Fatal("classifying wrote a file")
	}
	// The file holds what memory holds: a new Tenants reads the same.
	again, _ := NewTenants(st, set)
	if s, h, err := again.Messages(tenantA); err != nil || s != 250 || h != 250 {
		t.Fatalf("after a restart: %d %d %v", s, h, err)
	}
	// Undo takes a message back.
	if err := ts.Train(tenantA, []Change{{Tokens: spammy, Spam: true}, {Tokens: spammy, Spam: true, Undo: true}}); err != nil {
		t.Fatal(err)
	}
	if s, _, _ := ts.Messages(tenantA); s != 250 {
		t.Fatalf("spam %d after a learn and its undo", s)
	}

	// Only MaxLoaded databases stay in memory; A, dropped, is read again with its training.
	_, _ = ts.Classify(tenantB, spammy)
	_, _ = ts.Classify(tenantC, spammy)
	if len(ts.loaded) != 2 || ts.loaded[tenantA] != nil {
		t.Fatalf("%d loaded", len(ts.loaded))
	}
	reads := st.reads
	if c, _ := ts.Classify(tenantA, spammy); !c.Scored || st.reads != reads+1 {
		t.Fatalf("A after it was dropped: %+v", c)
	}

	// A failed write drops the database from memory, so it is read again from the file.
	st.failNext = errors.New("disk full")
	if err := ts.Train(tenantA, []Change{{Tokens: spammy, Spam: true}}); err == nil {
		t.Fatal("a failed write was not reported")
	}
	if s, _, _ := ts.Messages(tenantA); s != 250 {
		t.Fatalf("memory ran ahead of the file: %d", s)
	}

	// A file not in its form is an error, and training does not overwrite it.
	st.files[tenantC] = []byte("MKBAYES1 not really")
	delete(ts.loaded, tenantC)
	if _, err := ts.Classify(tenantC, spammy); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("a corrupt file: %v", err)
	}
	if err := ts.Train(tenantC, []Change{{Tokens: spammy, Spam: true}}); !errors.Is(err, ErrCorrupt) || string(st.files[tenantC]) != "MKBAYES1 not really" {
		t.Fatalf("training a corrupt file: %v", err)
	}

	// Ids that are not store ids never reach the storage.
	for _, bad := range []string{"", "..", "../" + tenantA, "AAAAAAAA-AAAA-4AAA-8AAA-AAAAAAAAAAAA"} {
		if _, err := ts.Classify(bad, spammy); err == nil {
			t.Errorf("tenant %q classified", bad)
		}
		if err := ts.Train(bad, nil); err == nil {
			t.Errorf("tenant %q trained", bad)
		}
	}
	if err := ts.Train(tenantA, make([]Change, MaxChanges+1)); err == nil {
		t.Fatal("more than MaxChanges in one training")
	}
	for _, s := range []Settings{{Floor: DefaultFloor, MaxTokens: 999, MaxLoaded: 8}, {Floor: DefaultFloor, MaxTokens: 300_000, MaxLoaded: 0}, {MaxTokens: 300_000, MaxLoaded: 8}} {
		if _, err := NewTenants(st, s); err == nil {
			t.Errorf("settings %+v accepted", s)
		}
	}
}

// Training past MaxTokens prunes before the file is written, and a file from a higher setting is pruned when read.
func TestTenantsPrune(t *testing.T) {
	st := &memStorage{files: map[string][]byte{}}
	set := DefaultSettings
	set.MaxTokens = 1000
	ts, _ := NewTenants(st, set)
	var toks []Token
	for i := range 3000 {
		toks = append(toks, Token(i+1))
	}
	if err := ts.Train(tenantA, []Change{{Tokens: toks, Spam: true}}); err != nil {
		t.Fatal(err)
	}
	d, err := Decode(st.files[tenantA])
	if err != nil || d.Len() != 900 {
		t.Fatalf("%v, %d tokens written", err, d.Len())
	}
	big := NewDB()
	big.Learn(toks, true)
	st.files[tenantB], _ = big.MarshalBinary()
	if err := ts.Train(tenantB, nil); err != nil {
		t.Fatal(err)
	}
	if d, _ := Decode(st.files[tenantB]); d.Len() != 900 {
		t.Fatalf("%d tokens", d.Len())
	}
}

// Classifying and training from many goroutines at once (run with -race to see the locking).
func TestTenantsConcurrent(t *testing.T) {
	st := &memStorage{files: map[string][]byte{}}
	set := DefaultSettings
	set.MaxLoaded = 1
	ts, _ := NewTenants(st, set)
	tok := Tokenize(Text{Bodies: []string{"winner prize claim"}})
	var wg sync.WaitGroup
	for i := range 8 {
		tenant := []string{tenantA, tenantB}[i%2]
		wg.Go(func() {
			for range 25 {
				if err := ts.Train(tenant, []Change{{Tokens: tok, Spam: true}}); err != nil {
					t.Error(err)
				}
				if _, err := ts.Classify(tenant, tok); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	for _, tenant := range []string{tenantA, tenantB} {
		fresh, _ := NewTenants(st, set)
		if s, _, _ := fresh.Messages(tenant); s != 100 {
			t.Fatalf("%s: %d of 100 trainings on file", tenant, s)
		}
	}
}
