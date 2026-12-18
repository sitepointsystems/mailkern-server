package store

import (
	"errors"
	"io"
	"strings"
	"testing"
)

const digestMsg = "From: Quarantine digest <no-reply@example.com>\r\nSubject: 2 held\r\n\r\nlist\r\n"

// M6.4: a digest goes into the Inbox once, whatever the retries, and a deleted one does not come back.
func TestDeliverDigest(t *testing.T) {
	s := newTestStore(t, nil)
	d, err := s.DeliverDigest(mbA, blob, []byte(digestMsg))
	if err != nil || d.Repeated || d.UID == 0 {
		t.Fatalf("%+v %v", d, err)
	}
	h := open(t, s, mbA)
	if d.Folder != h.Inbox() {
		t.Fatalf("folder %q", d.Folder)
	}
	msgs, _ := h.Messages(h.Inbox())
	if len(msgs) != 1 || msgs[0].UID != d.UID {
		t.Fatalf("Inbox %+v", msgs)
	}
	rc, err := h.OpenMessage(msgs[0])
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(b) != digestMsg {
		t.Fatalf("%q", b)
	}
	again, err := s.DeliverDigest(mbA, blob, []byte("another text"))
	if err != nil || !again.Repeated || again.UID != d.UID {
		t.Fatalf("repeat %+v %v", again, err)
	}
	if msgs, _ := h.Messages(h.Inbox()); len(msgs) != 1 {
		t.Fatalf("two copies: %+v", msgs)
	}
	// another mailbox's digest of the same id is its own
	if d2, err := s.DeliverDigest(mbB, blob, []byte(digestMsg)); err != nil || d2.Repeated {
		t.Fatalf("mailbox B %+v %v", d2, err)
	}
	if _, err := h.Expunge(h.Inbox(), []uint32{d.UID}); err != nil {
		t.Fatal(err)
	}
	gone, err := s.DeliverDigest(mbA, blob, []byte(digestMsg))
	if err != nil || !gone.Repeated || gone.UID != 0 {
		t.Fatalf("after the expunge %+v %v", gone, err)
	}
	if msgs, _ := h.Messages(h.Inbox()); len(msgs) != 0 {
		t.Fatalf("delivered again after the expunge: %+v", msgs)
	}
}

func TestDeliverDigestQuotaAndIDs(t *testing.T) {
	s := newTestStore(t, nil)
	s.SetQuotas(&quotaMap{m: map[Mailbox]Quota{mbA: {Bytes: 10}}})
	if _, err := s.DeliverDigest(mbA, blob, []byte(digestMsg)); !errors.Is(err, ErrOverQuota) {
		t.Fatalf("over quota: %v", err)
	}
	if have, _ := s.Has(mbA, blob); have {
		t.Fatal("a digest over the quota was written")
	}
	for _, id := range []string{"", "../../x", blob[:31], "0123456789ABCDEF0123456789abcdef"} {
		if _, err := s.DeliverDigest(mbB, id, []byte(digestMsg)); err == nil {
			t.Fatalf("id %q taken", id)
		}
	}
	if _, err := s.DeliverDigest(mbB, blob, nil); err == nil {
		t.Fatal("an empty digest taken")
	}
}

// A delivery that wrote the file and stopped before the Inbox's record finishes with that file.
func TestDeliverDigestAfterCrash(t *testing.T) {
	s := newTestStore(t, nil)
	if _, err := s.Deliver(mbA, blob, nil, strings.NewReader(digestMsg)); err != nil {
		t.Fatal(err)
	}
	d, err := s.DeliverDigest(mbA, blob, []byte(digestMsg))
	if err != nil || d.Repeated || d.UID == 0 {
		t.Fatalf("%+v %v", d, err)
	}
	h := open(t, s, mbA)
	if msgs, _ := h.Messages(h.Inbox()); len(msgs) != 1 {
		t.Fatalf("Inbox %+v", msgs)
	}
}
