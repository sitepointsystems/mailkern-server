// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package domainicons

import (
	"bufio"
	"errors"
	"io"
	"net/mail"
	"net/textproto"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The domains a tenant's lookups may ask for (plan decision 4): the From domains of mail delivered to its mailboxes
// within Window, outside Junk (and outside Sent and Drafts, which hold its own mail), and the email domains of its
// contacts. Quarantined mail is outside every mailbox (store.KindQuarantine), so it is never read here. Each
// folder is read from where the last run stopped (a cursor per folder), at most MaxReads messages a run, so a
// tenant with years of mail is read over a few runs and then only what came since.

// Contacts are the address books, for the email addresses of a mailbox's contacts.
type Contacts interface {
	Emails(mb store.Mailbox) ([]string, error)
}

// skipRoles are the folders whose mail is not read: Junk, and the mailbox's own sent mail and drafts.
var skipRoles = map[string]bool{"junk": true, "sent": true, "drafts": true}

// maxHeader is the most of a message read for its From field.
const maxHeader = 64 << 10

// gatherMail reads the From domains of the mail that came since the cursors. It returns the messages read.
func (r *Runner) gatherMail(tenant string, s *tenantState, own map[string]bool, now time.Time) (int, error) {
	ids, err := r.store.MailboxIDs(tenant)
	if err != nil {
		return 0, err
	}
	cut := now.Add(-r.Window)
	reads := 0
	for _, id := range ids {
		mb := store.Mailbox{Tenant: tenant, ID: id}
		if r.store.Gone(mb) {
			continue
		}
		h, err := r.store.Open(mb)
		if err != nil {
			r.log.Warn("domain icons: a mailbox cannot be read", "tenant", tenant, "mailbox", id, "error", err.Error())
			continue
		}
		for _, f := range h.Folders() {
			if skipRoles[f.Role] {
				continue
			}
			key := id + "/" + f.ID
			c := s.Cursors[key]
			if c.V != f.UIDValidity {
				c = cursor{V: f.UIDValidity}
			}
			status, err := h.Status(f.ID)
			if err != nil || status.UIDNext == 0 || status.UIDNext-1 <= c.UID {
				continue // nothing new
			}
			msgs, err := h.Messages(f.ID)
			if err != nil {
				continue
			}
			for _, m := range msgs {
				if m.UID <= c.UID {
					continue
				}
				if reads >= r.MaxReads {
					s.Cursors[key] = c
					return reads, nil
				}
				c.UID = m.UID
				if m.InternalDate.Before(cut) {
					continue
				}
				reads++
				for _, d := range fromDomains(h, m) {
					if own[d] {
						continue
					}
					rec := s.Domains[d]
					if rec == nil {
						rec = &domainRec{}
						s.Domains[d] = rec
					}
					rec.Seen = max(rec.Seen, m.InternalDate.Unix())
				}
			}
			s.Cursors[key] = c
		}
	}
	return reads, nil
}

// fromDomains are the domains of a message's From field, as looked up; none for a message that does not read.
func fromDomains(h *store.Handle, m store.Message) []string {
	rc, err := h.OpenMessage(m)
	if err != nil {
		return nil
	}
	defer rc.Close()
	hdr, err := textproto.NewReader(bufio.NewReader(io.LimitReader(rc, maxHeader))).ReadMIMEHeader()
	if err != nil && !errors.Is(err, io.EOF) && len(hdr) == 0 {
		return nil
	}
	list, err := mail.Header(hdr).AddressList("From")
	if err != nil {
		return nil
	}
	var out []string
	for _, a := range list {
		if d, ok := addressDomain(a.Address); ok {
			out = append(out, d)
		}
	}
	return out
}

// addressDomain is the domain an address is looked up as.
func addressDomain(addr string) (string, bool) {
	at := strings.LastIndexByte(addr, '@')
	if at < 1 || at == len(addr)-1 {
		return "", false
	}
	return Lookup(addr[at+1:])
}

// gatherContacts marks the domains of the tenant's contacts, read again every ContactsEvery.
func (r *Runner) gatherContacts(tenant string, s *tenantState, own map[string]bool, now time.Time) error {
	if r.contacts == nil || now.Unix()-s.ContactsAt < int64(r.ContactsEvery/time.Second) {
		return nil
	}
	ids, err := r.store.MailboxIDs(tenant)
	if err != nil {
		return err
	}
	in := map[string]bool{}
	for _, id := range ids {
		mb := store.Mailbox{Tenant: tenant, ID: id}
		if r.store.Gone(mb) {
			continue
		}
		emails, err := r.contacts.Emails(mb)
		if err != nil {
			r.log.Warn("domain icons: an address book cannot be read", "tenant", tenant, "mailbox", id, "error", err.Error())
			return nil // the marks stay as they were, and it is tried again next run
		}
		for _, e := range emails {
			if d, ok := addressDomain(e); ok && !own[d] {
				in[d] = true
			}
		}
	}
	for d, rec := range s.Domains {
		rec.Contact = in[d]
	}
	for d := range in {
		if s.Domains[d] == nil && len(s.Domains) < MaxDomains {
			s.Domains[d] = &domainRec{Contact: true}
		}
	}
	s.ContactsAt = now.Unix()
	return nil
}

// ownSet is the tenant's own mail domains, as they are and as looked up, so mail from its own people is never sent.
func ownSet(domains []string) map[string]bool {
	own := map[string]bool{}
	for _, d := range domains {
		if p, ok := Plain(d); ok {
			own[p] = true
			own[Registrable(p)] = true
		}
	}
	return own
}
