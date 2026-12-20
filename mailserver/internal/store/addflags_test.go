package store

import (
	"errors"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// AddFlags adds to the flags a message has now, keeps its keywords, and leaves the modseq alone when nothing
// changes.
func TestAddFlagsKeepsWhatIsThere(t *testing.T) {
	s, err := New(t.TempDir(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	h, err := s.Open(Mailbox{Tenant: "11111111-1111-4111-8111-111111111111", ID: "22222222-2222-4222-8222-222222222222"})
	if err != nil {
		t.Fatal(err)
	}
	inbox := h.Inbox()
	m, err := h.Append(inbox, strings.NewReader("Subject: x\r\n\r\nx\r\n"), time.Now(), 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Changed by someone else after the caller read the message.
	if _, err := h.SetFlags(inbox, m.UID, FlagFlagged, []string{"$Work"}); err != nil {
		t.Fatal(err)
	}
	got, err := h.AddFlags(inbox, m.UID, FlagSeen)
	if err != nil || got.Flags != FlagFlagged|FlagSeen || !slices.Equal(got.Keywords, []string{"$Work"}) {
		t.Fatalf("%+v %v", got, err)
	}
	again, err := h.AddFlags(inbox, m.UID, FlagSeen)
	if err != nil || again.ModSeq != got.ModSeq {
		t.Fatalf("%+v %v", again, err)
	}
	if _, err := h.AddFlags(inbox, m.UID+1, FlagSeen); !errors.Is(err, ErrNoMessage) {
		t.Fatal(err)
	}
}

// AddKeyword (#1157) adds one keyword to what the message has now, flags and keywords, and leaves the modseq alone
// when the message has it already.
func TestAddKeywordKeepsWhatIsThere(t *testing.T) {
	s, err := New(t.TempDir(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	h, err := s.Open(Mailbox{Tenant: "11111111-1111-4111-8111-111111111111", ID: "22222222-2222-4222-8222-222222222222"})
	if err != nil {
		t.Fatal(err)
	}
	inbox := h.Inbox()
	m, err := h.Append(inbox, strings.NewReader("Subject: x\r\n\r\nx\r\n"), time.Now(), 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.SetFlags(inbox, m.UID, FlagSeen, []string{"$work"}); err != nil {
		t.Fatal(err)
	}
	got, err := h.AddKeyword(inbox, m.UID, "label/abcd1234")
	if err != nil || got.Flags != FlagSeen || !slices.Equal(got.Keywords, []string{"$work", "label/abcd1234"}) {
		t.Fatalf("%+v %v", got, err)
	}
	again, err := h.AddKeyword(inbox, m.UID, "label/abcd1234")
	if err != nil || again.ModSeq != got.ModSeq {
		t.Fatalf("%+v %v", again, err)
	}
	if _, err := h.AddKeyword(inbox, m.UID+1, "label/abcd1234"); !errors.Is(err, ErrNoMessage) {
		t.Fatal(err)
	}
	if _, err := h.AddKeyword(inbox, m.UID, "not a keyword"); err == nil {
		t.Fatal("a keyword that is not an atom was taken")
	}
}

// AddKeywordMany (#1429) adds the keyword to a batch of messages with one write and one fsync of the folder's log,
// keeps each message's flags and keywords, and says which messages had it, are gone, or have no room for it. What it
// wrote is there after a reload.
func TestAddKeywordManyOneSync(t *testing.T) {
	s, err := New(t.TempDir(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	mb := Mailbox{Tenant: "11111111-1111-4111-8111-111111111111", ID: "22222222-2222-4222-8222-222222222222"}
	h, err := s.Open(mb)
	if err != nil {
		t.Fatal(err)
	}
	inbox := h.Inbox()
	var uids []uint32
	for range 50 {
		m, err := h.Append(inbox, strings.NewReader("Subject: x\r\n\r\nx\r\n"), time.Now(), 0, nil)
		if err != nil {
			t.Fatal(err)
		}
		uids = append(uids, m.UID)
	}
	const kw = "label/abcd1234"
	if _, err := h.SetFlags(inbox, uids[0], FlagSeen, []string{"$work"}); err != nil {
		t.Fatal(err)
	}
	had, err := h.AddKeyword(inbox, uids[1], kw)
	if err != nil {
		t.Fatal(err)
	}
	full := make([]string, MaxKeywordsPerMessage)
	for i := range full {
		full[i] = "k" + strconv.Itoa(i)
	}
	if _, err := h.SetFlags(inbox, uids[2], 0, full); err != nil {
		t.Fatal(err)
	}
	gone := uids[len(uids)-1] + 100

	fs := &failFS{}
	s.fs = fs
	res, err := h.AddKeywordMany(inbox, append(slices.Clone(uids), gone), kw)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Added) != len(uids)-2 || !slices.Equal(res.Had, []uint32{uids[1]}) || !slices.Equal(res.Missing, []uint32{gone}) || !slices.Equal(res.Refused, []uint32{uids[2]}) {
		t.Fatalf("%+v", res)
	}
	syncs := 0
	for _, st := range fs.steps {
		if st == "sync" {
			syncs++
		}
	}
	if syncs != 1 {
		t.Fatalf("%d fsyncs for one batch: %v", syncs, fs.steps)
	}
	s.fs = osFS{}

	check := func(h *Handle) {
		t.Helper()
		msgs, err := h.Messages(inbox)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range msgs {
			switch m.UID {
			case uids[0]:
				if m.Flags != FlagSeen || !slices.Equal(m.Keywords, []string{"$work", kw}) {
					t.Fatalf("%+v", m)
				}
			case uids[1]:
				if m.ModSeq != had.ModSeq {
					t.Fatalf("a message that had the keyword was written again: %+v", m)
				}
			case uids[2]:
				if slices.Contains(m.Keywords, kw) {
					t.Fatalf("%+v", m)
				}
			default:
				if !slices.Equal(m.Keywords, []string{kw}) {
					t.Fatalf("%+v", m)
				}
			}
		}
	}
	check(h)
	check(open(t, reopenStore(t, s), mb))

	if _, err := h.AddKeywordMany(inbox, uids, "not a keyword"); err == nil {
		t.Fatal("a keyword that is not an atom was taken")
	}
}
