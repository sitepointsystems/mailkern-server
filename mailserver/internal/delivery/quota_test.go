package delivery

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/smtpd"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

type quotas map[store.Mailbox]store.Quota

func (q quotas) Quota(mb store.Mailbox) store.Quota { return q[mb] }

// directoryStub is a Directory over the test resolver: a resolved address is accepted, another is unknown.
type directoryStub struct{ *resolver }

func (d directoryStub) Lookup(_ context.Context, p smtpd.Path) smtpd.RecipientVerdict {
	if _, ok := d.Resolve(p.Address()); ok {
		return smtpd.RecipientAccept
	}
	return smtpd.RecipientUnknown
}

// docs/MAILSERVER.md, section 2, "Quotas": a full mailbox gets 452 4.2.2 at RCPT; a store that cannot be read
// 451; the directory's own answers pass through.
func TestRecipientsQuota(t *testing.T) {
	e := setup(t)
	e.store.SetQuotas(quotas{one: {Messages: 1}})
	r := NewRecipients(directoryStub{e.res}, e.store)
	ctx := context.Background()
	if v := r.Lookup(ctx, rcpt("one@example.com")); v != smtpd.RecipientAccept {
		t.Fatalf("an empty mailbox: %v", v)
	}
	h, err := e.store.Open(one)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Append(h.Inbox(), strings.NewReader(msg), time.Now(), 0, nil); err != nil {
		t.Fatal(err)
	}
	if v := r.Lookup(ctx, rcpt("one@example.com")); v != smtpd.RecipientOverQuota {
		t.Fatalf("a full mailbox: %v", v)
	}
	if v := r.Lookup(ctx, rcpt("nobody@example.com")); v != smtpd.RecipientUnknown {
		t.Fatalf("an unknown address: %v", v)
	}
	// mailbox two's directory is a file: the store cannot be read, the sender retries
	p, _ := store.Path(e.dir, store.Loc{Kind: store.KindMailbox, Mailbox: two})
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if v := r.Lookup(ctx, rcpt("two@example.com")); v != smtpd.RecipientTempFail {
		t.Fatalf("an unreadable mailbox: %v", v)
	}
}

// A message that does not fit waits in the spool, for that recipient only, and is delivered once there is room.
func TestOverQuotaWaitsInTheSpool(t *testing.T) {
	e := setup(t)
	e.store.SetQuotas(quotas{one: {Bytes: 1000}})
	big := msg + strings.Repeat("x", 1000) + "\r\n"
	e.put(t, big, rcpt("two@example.com"), rcpt("one@example.com"))
	if n := e.agent.RunOnce(); n != 0 {
		t.Fatal("delivered over the quota")
	}
	if len(e.mailbox(t, two)) != 1 {
		t.Fatal("the recipient with room has no copy")
	}
	st := e.agent.Status()
	if st.Waiting != 1 || !strings.Contains(st.LastError, store.ErrOverQuota.Error()) {
		t.Fatalf("%+v", st)
	}
	if len(e.mailbox(t, one)) != 0 || len(e.spool.Pending()) != 1 {
		t.Fatal("a file over the quota, or the entry left the spool")
	}
	// room is made; the next attempt delivers to one and does not copy to two again
	e.store.SetQuotas(quotas{one: {Bytes: 1 << 20}})
	e.now = e.now.Add(61 * time.Second)
	if n := e.agent.RunOnce(); n != 1 {
		t.Fatal(e.agent.Status().LastError)
	}
	if len(e.mailbox(t, one)) != 1 || len(e.mailbox(t, two)) != 1 || len(e.spool.Pending()) != 0 {
		t.Fatal("a missing copy or a duplicate")
	}
	h, _ := e.store.Open(one)
	if b, n := h.Usage(); n != 1 || b <= int64(len(big)) {
		t.Fatalf("usage %d %d", b, n)
	}
}

// #1547 S1: a full mailbox first in the entry does not hold back the recipient after it, which has its copy at
// once; the next attempt leaves the full one waiting and files nothing twice.
func TestAFullMailboxDoesNotHoldBackTheNextRecipient(t *testing.T) {
	e := setup(t)
	e.store.SetQuotas(quotas{one: {Bytes: 1000}})
	big := msg + strings.Repeat("x", 1000) + "\r\n"
	e.put(t, big, rcpt("one@example.com"), rcpt("two@example.com"))
	if n := e.agent.RunOnce(); n != 0 {
		t.Fatal("delivered over the quota")
	}
	if len(e.mailbox(t, two)) != 1 {
		t.Fatal("the recipient after the full mailbox has no copy")
	}
	if len(e.mailbox(t, one)) != 0 || len(e.spool.Pending()) != 1 {
		t.Fatal("a copy over the quota, or the entry left the spool")
	}
	e.now = e.now.Add(61 * time.Second)
	if n := e.agent.RunOnce(); n != 0 {
		t.Fatal("delivered over the quota on the second attempt")
	}
	st := e.agent.Status()
	if st.Waiting != 1 || st.Deferrals != 2 || st.Copies != 1 || !strings.Contains(st.LastError, store.ErrOverQuota.Error()) {
		t.Fatalf("%+v", st)
	}
	h, _ := e.store.Open(two)
	if msgs, _ := h.Messages(h.Inbox()); len(msgs) != 1 || len(e.mailbox(t, two)) != 1 {
		t.Fatalf("filed twice: %d records", len(msgs))
	}
}

// #1547 S1: a full mailbox and a mailbox the store cannot open, in one entry: both are reported, and the
// recipient after them has its copy.
func TestEveryRecipientsErrorIsReported(t *testing.T) {
	e := setup(t)
	three := store.Mailbox{Tenant: one.Tenant, ID: "cccccccc-cccc-4ccc-8ccc-cccccccccccc"}
	e.res.set("three@example.com", three)
	e.store.SetQuotas(quotas{one: {Bytes: 1000}})
	// mailbox two's directory is a file: the store cannot open it
	p, _ := store.Path(e.dir, store.Loc{Kind: store.KindMailbox, Mailbox: two})
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	big := msg + strings.Repeat("x", 1000) + "\r\n"
	id, _ := e.put(t, big, rcpt("one@example.com"), rcpt("two@example.com"), rcpt("three@example.com"))
	err := e.agent.deliver(id)
	var errs joined
	if !errors.As(err, &errs) || len(errs) != 2 || !errors.Is(errs[0], store.ErrOverQuota) || errors.Is(errs[1], store.ErrOverQuota) {
		t.Fatalf("%v", err)
	}
	if strings.Contains(err.Error(), "\n") || !strings.Contains(err.Error(), "; ") {
		t.Fatalf("not one line: %q", err.Error())
	}
	if len(e.mailbox(t, three)) != 1 || len(e.spool.Pending()) != 1 {
		t.Fatal("the last recipient has no copy, or the entry left the spool")
	}
}
