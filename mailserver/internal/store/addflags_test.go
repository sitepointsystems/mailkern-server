package store

import (
	"errors"
	"io"
	"log/slog"
	"slices"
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
