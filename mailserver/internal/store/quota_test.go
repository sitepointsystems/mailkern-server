package store

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type quotaMap struct {
	mu sync.Mutex
	m  map[Mailbox]Quota
}

func (q *quotaMap) Quota(mb Mailbox) Quota {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.m[mb]
}

func TestQuota(t *testing.T) {
	s := newTestStore(t, nil)
	quotas := &quotaMap{m: map[Mailbox]Quota{mbA: {Bytes: 25, Messages: 3}}}
	s.SetQuotas(quotas)
	h := open(t, s, mbA)
	inbox := h.Inbox()
	sent, _ := h.FolderByName("Sent")
	appendText(t, h, inbox, "0123456789")   // 10 bytes
	appendText(t, h, sent.ID, "0123456789") // 20, in another folder: the quota is the mailbox's
	if !h.Fits(5) || h.Fits(6) || !h.Fits(1) {
		t.Fatal("Fits is wrong at the byte limit")
	}
	before, _, _ := s.Blobs(mbA)
	if _, err := h.Append(inbox, strings.NewReader("0123456"), time.Now(), 0, nil); !errors.Is(err, ErrOverQuota) {
		t.Fatalf("over the byte quota: %v", err)
	}
	if after, _, _ := s.Blobs(mbA); len(after) != len(before) {
		t.Fatal("a refused message left its file")
	}
	appendText(t, h, inbox, "01234") // 25 bytes, 3 messages: exactly full
	if b, n := h.Usage(); b != 25 || n != 3 || h.Fits(0) {
		t.Fatalf("usage %d %d", b, n)
	}
	if _, err := h.Append(inbox, strings.NewReader(""), time.Now(), 0, nil); !errors.Is(err, ErrOverQuota) {
		t.Fatalf("over the message quota: %v", err)
	}
	// the usage is the same after a restart, counted from the indexes
	s2 := reopenStore(t, s)
	s2.SetQuotas(quotas)
	if b, n := open(t, s2, mbA).Usage(); b != 25 || n != 3 {
		t.Fatalf("after a restart %d %d", b, n)
	}
	// expunge and deleting a folder make room
	h.Expunge(inbox, []uint32{1})
	if b, n := h.Usage(); b != 15 || n != 2 || !h.Fits(10) {
		t.Fatalf("after expunge %d %d", b, n)
	}
	folder, _ := h.CreateFolder("Old")
	appendText(t, h, folder.ID, "0123456789")
	if err := h.DeleteFolder(folder.ID); err != nil {
		t.Fatal(err)
	}
	if b, n := h.Usage(); b != 15 || n != 2 {
		t.Fatalf("after deleting a folder %d %d", b, n)
	}
	// no quota, no limit
	hb := open(t, s, mbB)
	appendText(t, hb, hb.Inbox(), strings.Repeat("x", 1000))
	if !hb.Fits(1 << 30) {
		t.Fatal("a mailbox without a quota is limited")
	}
}

// #945: StoredUsage is the mailbox's Usage, read from its indexes when it is not open, and 0 for one never made,
// which it does not make.
func TestStoredUsage(t *testing.T) {
	s := newTestStore(t, nil)
	h := open(t, s, mbA)
	appendText(t, h, h.Inbox(), "0123456789")
	appendText(t, h, h.Inbox(), "01234")
	if b, n, err := s.StoredUsage(mbA); err != nil || b != 15 || n != 2 {
		t.Fatalf("open: %d %d %v", b, n, err)
	}
	// not open yet: read from the indexes after a restart
	s2 := reopenStore(t, s)
	if s2.opened(mbA) != nil {
		t.Fatal("open before asking")
	}
	if b, n, err := s2.StoredUsage(mbA); err != nil || b != 15 || n != 2 {
		t.Fatalf("after a restart: %d %d %v", b, n, err)
	}
	// never made: nothing, and asking does not make it
	if b, n, err := s2.StoredUsage(mbB); err != nil || b != 0 || n != 0 {
		t.Fatalf("never made: %d %d %v", b, n, err)
	}
	dir, _ := Path(s2.root, Loc{Kind: KindFolders, Mailbox: mbB})
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("asking made the mailbox: %v", err)
	}
	if s2.opened(mbB) != nil {
		t.Fatal("asking opened a mailbox never made")
	}
	if _, _, err := s2.StoredUsage(Mailbox{Tenant: "../x", ID: mbA.ID}); err == nil {
		t.Fatal("ids that are not valid were read")
	}
}

// docs/MAILSERVER.md, section 2, "Tenant isolation on disk": no directory along a mailbox's path may be a link,
// so no tenant's or mailbox's directory can point into another's.
func TestIsolationRefusesLinks(t *testing.T) {
	for _, kind := range []Kind{KindMailbox, KindBlobs, KindFolders} {
		s := newTestStore(t, nil)
		ha := open(t, s, mbA)
		m := appendText(t, ha, ha.Inbox(), "tenant A's message")
		// B's mailbox (or its blobs/ or folders/) is made a link to A's
		target, _ := Path(s.root, Loc{Kind: kind, Mailbox: mbA})
		link, _ := Path(s.root, Loc{Kind: kind, Mailbox: Mailbox{Tenant: mbB.Tenant, ID: mbA.ID}})
		if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, link); err != nil {
			t.Skip("no symbolic links here")
		}
		other := Mailbox{Tenant: mbB.Tenant, ID: mbA.ID} // the same mailbox id under another tenant
		if _, err := s.Open(other); err == nil {
			t.Fatalf("kind %d: a mailbox through a link opened", kind)
		}
		if have, err := s.Has(other, m.Blob); have || (kind != KindFolders && err == nil) {
			t.Fatalf("kind %d: A's message seen through B's path: %v %v", kind, have, err)
		}
		if _, err := s.OpenBlob(other, m.Blob); err == nil {
			t.Fatalf("kind %d: A's message opened through B's path", kind)
		}
	}
}

// A handle reads only its own mailbox: a message of another mailbox is not found through it, and one mailbox
// id under two tenants is two mailboxes.
func TestHandlesStayInTheirMailbox(t *testing.T) {
	s := newTestStore(t, nil)
	ha := open(t, s, mbA)
	ma := appendText(t, ha, ha.Inbox(), "A")
	same := Mailbox{Tenant: mbB.Tenant, ID: mbA.ID}
	hb := open(t, s, same)
	if st, _ := hb.Status(hb.Inbox()); st.Messages != 0 {
		t.Fatal("the same mailbox id under another tenant shares messages")
	}
	if _, err := hb.OpenMessage(ma); err == nil {
		t.Fatal("B's handle opened A's message")
	}
	if _, err := hb.AddBlob(hb.Inbox(), ma.Blob, time.Now(), 0, nil, ""); err == nil {
		t.Fatal("B's handle indexed A's file")
	}
	if ha.Inbox() == hb.Inbox() {
		t.Fatal("two mailboxes share a folder id")
	}
}

// A link in place of an index file or a folder's directory stops that folder, never reads through it.
func TestIsolationRefusesLinkedIndexFiles(t *testing.T) {
	s := newTestStore(t, nil)
	ha := open(t, s, mbA)
	hb := open(t, s, mbB)
	appendText(t, ha, ha.Inbox(), "A")
	aLog, _ := Path(s.root, Loc{Kind: KindLog, Mailbox: mbA, Folder: ha.Inbox()})
	bLog, _ := Path(s.root, Loc{Kind: KindLog, Mailbox: mbB, Folder: hb.Inbox()})
	if err := os.Remove(bLog); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(aLog, bLog); err != nil {
		t.Skip("no symbolic links here")
	}
	hb2 := open(t, reopenStore(t, s), mbB)
	if _, err := hb2.Status(hb2.Inbox()); !errors.Is(err, errCorrupt) {
		t.Fatalf("B's INBOX read A's index through a link: %v", err)
	}
}
