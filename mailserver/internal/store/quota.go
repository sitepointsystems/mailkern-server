package store

import (
	"errors"
	"io/fs"
)

// Quotas (docs/MAILSERVER.md, section 2, "Quotas"): bytes and messages per mailbox. The usage is the sum over
// the mailbox's folder indexes, made when the mailbox is opened and kept up to date with every change, never
// recounted from the files.
//
// A pool is several mailboxes under one quota: the copies of one mailbox's linked accounts share one allowance
// (#1199). Each mailbox of a pool still counts its own usage; a check adds up the others' figures, which are read
// without their locks, so two copies filling at once never wait on each other. They can then go over together by
// at most the messages they were writing at that moment.

// Quota is a mailbox's limits; a zero field has no limit.
type Quota struct {
	Bytes    int64
	Messages int
	// Pool is the mailboxes whose messages count together against Bytes and Messages, the mailbox itself among
	// them; empty for a mailbox on its own. A member not open yet is opened by the check that needs it, unless it
	// has never been made (it holds nothing then) or is being removed (its room is given back).
	Pool []Mailbox
	// TenantBytes and TenantMessages are the mailbox's tenant's cap on all its mail (#1550); 0 has no limit. They are
	// checked against the tenant's counter (tenant_usage.go), not by adding up the tenant's mailboxes.
	TenantBytes    int64
	TenantMessages int
}

// QuotaSource gives each mailbox's quota: the mailbox file now, the control plane later.
type QuotaSource interface {
	Quota(Mailbox) Quota
}

// ErrOverQuota is a message that would take a mailbox past its quota: 452 4.2.2 at RCPT, a wait in the spool
// at delivery, NO [OVERQUOTA] for IMAP APPEND (RFC 9208).
var ErrOverQuota = errors.New("store: the mailbox is over its quota")

// SetQuotas sets where the store finds quotas. Without a source, mailboxes have no limit.
func (s *Store) SetQuotas(q QuotaSource) {
	s.handlesMu.Lock()
	s.quotas = q
	s.handlesMu.Unlock()
}

func (s *Store) quotaOf(mb Mailbox) Quota {
	s.handlesMu.Lock()
	q := s.quotas
	s.handlesMu.Unlock()
	if q == nil {
		return Quota{}
	}
	return q.Quota(mb)
}

// countPool opens the members of q's pool other than mb that are not open yet, so that their usage is counted. It
// takes no mailbox's lock and must not be called with one held: opening reads the member's folder indexes.
func (s *Store) countPool(q Quota, mb Mailbox) {
	for _, m := range q.Pool {
		if m == mb || !m.Valid() || s.gone(m) || s.opened(m) != nil {
			continue
		}
		listPath, _ := Path(s.root, Loc{Kind: KindFolderList, Mailbox: m})
		if _, err := s.fs.Lstat(listPath); errors.Is(err, fs.ErrNotExist) {
			continue // never made: it holds nothing, and a check must not make it
		}
		if _, err := s.Open(m); err != nil {
			s.log.Warn("store: a mailbox of a quota pool does not open; its mail is not counted", "mailbox", m.ID, "err", err)
		}
	}
}

// poolUsage is what the other open, live members of q's pool hold. It takes no mailbox's lock.
func (h *Handle) poolUsage(q Quota) (bytes, messages int64) {
	for _, m := range q.Pool {
		if m == h.mb || h.s.gone(m) {
			continue
		}
		if o := h.s.opened(m); o != nil {
			bytes += o.usedBytes.Load()
			messages += o.usedMessages.Load()
		}
	}
	return bytes, messages
}

// within reports whether that much more mail stays within q, the pool's other members included. The caller holds
// h.mu.
func (h *Handle) within(q Quota, bytes int64, messages int) bool {
	if !h.withinTenant(Quota{Bytes: q.TenantBytes, Messages: q.TenantMessages}, bytes, messages) {
		return false // #1550: the tenant's cap, whatever room the mailbox has
	}
	if q.Bytes <= 0 && q.Messages <= 0 {
		return true
	}
	usedBytes, usedMessages := h.usedBytes.Load(), h.usedMessages.Load()
	if len(q.Pool) > 0 {
		b, n := h.poolUsage(q)
		usedBytes, usedMessages = usedBytes+b, usedMessages+n
	}
	return (q.Bytes <= 0 || usedBytes+bytes <= q.Bytes) && (q.Messages <= 0 || usedMessages+int64(messages) <= int64(q.Messages))
}

// fits reports whether one more message of size bytes stays within q. The caller holds h.mu.
func (h *Handle) fits(q Quota, size int64) bool {
	return h.within(q, size, 1)
}

// Fits reports whether one more message of size bytes stays within the mailbox's quota. A size of 0 asks
// whether the mailbox has any room at all, as RCPT does before the message is known.
func (h *Handle) Fits(size int64) bool {
	q := h.s.quotaOf(h.mb)
	h.s.countPool(q, h.mb)
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.fits(q, size)
}

// Usage returns the mailbox's stored bytes and messages, over every folder. Folders whose index is damaged
// are not counted (their alarm is in the log). A pool's other members are not in it.
func (h *Handle) Usage() (bytes int64, messages int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.usedBytes.Load(), int(h.usedMessages.Load())
}

// StoredUsage is what a mailbox holds now, for the control plane's lists (#945): Usage of its handle. A mailbox that
// has never been made, or is being removed, holds nothing; it is not opened for this, so asking never makes one. One
// that is made but not open yet is opened, which reads its folder indexes once; it then stays open as any other.
func (s *Store) StoredUsage(mb Mailbox) (bytes int64, messages int, err error) {
	if !mb.Valid() {
		return 0, 0, errBadID
	}
	if s.gone(mb) {
		return 0, 0, nil
	}
	if h := s.opened(mb); h != nil {
		bytes, messages = h.Usage()
		return bytes, messages, nil
	}
	listPath, err := Path(s.root, Loc{Kind: KindFolderList, Mailbox: mb})
	if err != nil {
		return 0, 0, err
	}
	if _, err := s.fs.Lstat(listPath); errors.Is(err, fs.ErrNotExist) {
		return 0, 0, nil
	}
	h, err := s.Open(mb)
	if errors.Is(err, ErrGone) {
		return 0, 0, nil
	}
	if err != nil {
		return 0, 0, err
	}
	bytes, messages = h.Usage()
	return bytes, messages, nil
}

// countUsage loads every folder and sums its messages. The caller holds h.mu.
func (h *Handle) countUsage() {
	var bytes, messages int64
	for _, fi := range h.list.Folders {
		f, err := h.folder(fi.ID)
		if err != nil {
			continue
		}
		for _, m := range f.msgs {
			bytes += m.Size
		}
		messages += int64(len(f.msgs))
	}
	h.usedBytes.Store(bytes)
	h.usedMessages.Store(messages)
}
