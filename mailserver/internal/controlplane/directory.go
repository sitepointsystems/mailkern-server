package controlplane

import (
	"context"
	"errors"
	"strings"
	"sync"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/scan"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/smtpd"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spam"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Directory is the control plane in the place of the mailbox file: the SMTP server's recipient check, the
// delivery's map from a recipient to its mailbox, and the store's quota source. It is safe for concurrent use.
//
// At RCPT (docs/MAILSERVER.md, section 1, "When the control plane is down"):
//   - a mailbox gets 250, or 451 while its tenant is suspended;
//   - an unknown address in a local domain 550 5.1.1, another domain "not local";
//   - a control plane that does not answer 451 4.3.0, never a 550, unless the mailbox was seen in the last hour;
//     when its domain was not seen as ours in that hour either, the verdict is RecipientUnreachable, which a
//     mailbox's submission with the outbound spool takes as outside mail (#1553) and everything else as 451.
//
// The bare <Postmaster> gets 451 4.3.0 until aliases name a postmaster (the aliases slice); postmaster@ a domain is
// looked up like any address.
type Directory struct {
	client *Client

	mu     sync.Mutex
	quotas map[store.Mailbox]store.Quota
	// caps are each tenant's quarantine cap from its mailboxes' last answer (#1549), by tenant store id
	caps map[string]int64
}

// NewDirectory wraps the client.
func NewDirectory(c *Client) *Directory {
	return &Directory{client: c, quotas: map[store.Mailbox]store.Quota{}, caps: map[string]int64{}}
}

// QuarantineCap is the tenant's quarantine cap from its mailboxes' last answer (#1549); 0, no cap, before the first
// or from a control plane that does not send one.
func (d *Directory) QuarantineCap(tenant string) int64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.caps[tenant]
}

// Client is the underlying client, for logins.
func (d *Directory) Client() *Client { return d.client }

func (d *Directory) recipient(ctx context.Context, address string) (Mailbox, error) {
	m, err := d.client.Recipient(ctx, address)
	if err == nil {
		d.mu.Lock()
		if len(d.quotas) >= MaxEntries {
			clear(d.quotas) // filled again by the next lookups; a quota is always looked up before it is needed
			clear(d.caps)
		}
		q := m.Quota
		q.TenantBytes, q.TenantMessages = m.TenantStorage.Bytes, m.TenantStorage.Messages // #1550: the tenant's cap
		d.quotas[m.Store] = q
		d.caps[m.Store.Tenant] = m.QuarantineCapBytes
		d.mu.Unlock()
	}
	return m, err
}

// Lookup is the SMTP server's recipient check.
func (d *Directory) Lookup(ctx context.Context, p smtpd.Path) smtpd.RecipientVerdict {
	switch {
	case p.Postmaster:
		return smtpd.RecipientTempFail
	case p.Literal:
		return smtpd.RecipientNotLocal
	}
	m, err := d.recipient(ctx, strings.ToLower(p.Local+"@"+p.Domain))
	switch {
	case err == nil && m.AcceptsMail:
		return smtpd.RecipientAccept
	case err == nil:
		return smtpd.RecipientTempFail
	case errors.Is(err, ErrNotLocal):
		return smtpd.RecipientNotLocal
	case errors.Is(err, ErrUnknownRecipient):
		return smtpd.RecipientUnknown
	case !d.client.SeenLocal(p.Domain):
		// #1553: the control plane does not answer and the domain was not ours in the last hour; a mailbox's
		// submission may count it as outside and spool it, port 25 still says 451
		return smtpd.RecipientUnreachable
	}
	return smtpd.RecipientTempFail
}

// SpamPolicy is the recipient's tenant's spam policy (M1.11 part 2), from the same cached answer as Lookup's; false
// when the recipient cannot be looked up now, and the server then uses its default thresholds.
func (d *Directory) SpamPolicy(ctx context.Context, p smtpd.Path) (spam.Thresholds, bool) {
	if p.Postmaster || p.Literal {
		return spam.Thresholds{}, false
	}
	m, err := d.recipient(ctx, strings.ToLower(p.Local+"@"+p.Domain))
	if err != nil {
		return spam.Thresholds{}, false
	}
	return m.Spam, true
}

// VirusPolicy is the recipient's tenant's virus policy (V3), from the same cached answer as Lookup's; false when the
// recipient cannot be looked up now, and the server then uses the platform's default.
func (d *Directory) VirusPolicy(ctx context.Context, p smtpd.Path) (scan.Policy, bool) {
	if p.Postmaster || p.Literal {
		return scan.Policy{}, false
	}
	m, err := d.recipient(ctx, strings.ToLower(p.Local+"@"+p.Domain))
	if err != nil {
		return scan.Policy{}, false
	}
	return m.Virus, true
}

// SenderVirusPolicy is the policy for the mail a mailbox sends (V4), its tenant's, from the same cached answer as
// Lookup's: for the senders through Submit whose account does not carry it. False when the mailbox cannot be looked
// up now, and the server then uses the platform's default.
func (d *Directory) SenderVirusPolicy(ctx context.Context, address string) (scan.Sender, bool) {
	m, err := d.recipient(ctx, strings.ToLower(address))
	if err != nil {
		return scan.Sender{}, false
	}
	return m.VirusSent, true
}

// SubjectTag is the subject tag of the recipient's tenant (#1555), from the same cached answer as Lookup's, for the
// delivery of a copy whose verdict is tag; empty when it has none or the recipient cannot be looked up now.
func (d *Directory) SubjectTag(recipient string) string {
	ctx, cancel := context.WithTimeout(context.Background(), d.client.http.Timeout)
	defer cancel()
	m, err := d.recipient(ctx, strings.ToLower(recipient))
	if err != nil {
		return ""
	}
	return m.SubjectTag
}

// MailboxAddress is the own address of the mailbox the recipient delivers into (#1695), from the same cached answer
// as Lookup's, for the copy's Delivered-To; empty when the recipient cannot be looked up now.
func (d *Directory) MailboxAddress(recipient string) string {
	ctx, cancel := context.WithTimeout(context.Background(), d.client.http.Timeout)
	defer cancel()
	m, err := d.recipient(ctx, strings.ToLower(recipient))
	if err != nil {
		return ""
	}
	return m.MailboxAddress
}

// ForwardOf is the outside address the recipient's mailbox also sends its mail to (#1755), "" for none, and own, the
// mailbox's own address followed by its aliases, from the same cached answer as Lookup's. An address that only the
// domain's catch-all takes forwards nowhere. ok is false when the recipient cannot be looked up now.
func (d *Directory) ForwardOf(recipient string) (to string, own []string, ok bool) {
	ctx, cancel := context.WithTimeout(context.Background(), d.client.http.Timeout)
	defer cancel()
	m, err := d.recipient(ctx, strings.ToLower(recipient))
	if err != nil {
		return "", nil, false
	}
	if m.Via == ViaCatchAll {
		return "", nil, true
	}
	return m.ForwardTo, append([]string{m.MailboxAddress}, m.Aliases...), true
}

// OwnAddresses are the addresses of the mailbox the recipient delivers into (#2509), its own first, then its aliases,
// from the same cached answer as Lookup's; also for an address that only the domain's catch-all takes. ok is false when
// the recipient cannot be looked up now.
func (d *Directory) OwnAddresses(recipient string) (own []string, ok bool) {
	ctx, cancel := context.WithTimeout(context.Background(), d.client.http.Timeout)
	defer cancel()
	m, err := d.recipient(ctx, strings.ToLower(recipient))
	if err != nil {
		return nil, false
	}
	return append([]string{m.MailboxAddress}, m.Aliases...), true
}

// SenderLists are the recipient's mailbox's and tenant's allow and block lists (M1.11 part 3), from the same cached
// answer as Lookup's; false when the recipient cannot be looked up now, and the server then applies none.
func (d *Directory) SenderLists(ctx context.Context, p smtpd.Path) (spam.Lists, bool) {
	if p.Postmaster || p.Literal {
		return spam.Lists{}, false
	}
	m, err := d.recipient(ctx, strings.ToLower(p.Local+"@"+p.Domain))
	if err != nil {
		return spam.Lists{}, false
	}
	return m.Lists, true
}

// Resolve maps a spool recipient to its mailbox. A recipient that cannot be resolved now (unknown, or the control
// plane down) waits in the spool and is tried again.
func (d *Directory) Resolve(recipient string) (store.Mailbox, bool) {
	mb, _, ok, _ := d.ResolveCatchAll(recipient)
	if !ok {
		return store.Mailbox{}, false
	}
	return mb, true
}

// ResolveCatchAll is Resolve that also tells, from the same answer, whether the domain's catch-all took the recipient
// (#1705), for the delivery's one copy per original recipient (delivery.CatchAlls). err is set when the control plane
// gave no answer about the recipient (#1773): that is temporary and says nothing about the address. Not ok without
// an error is an answer: no mailbox for an address the control plane does not know, and the mailbox itself while its
// tenant is suspended and it takes no mail (#1776).
func (d *Directory) ResolveCatchAll(recipient string) (mb store.Mailbox, catchAll, ok bool, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), d.client.http.Timeout)
	defer cancel()
	m, err := d.recipient(ctx, recipient)
	switch {
	case errors.Is(err, ErrNotLocal) || errors.Is(err, ErrUnknownRecipient):
		return store.Mailbox{}, false, false, nil
	case err != nil:
		return store.Mailbox{}, false, false, err
	}
	return m.Store, m.Via == ViaCatchAll, m.AcceptsMail, nil
}

// Quota is the store's quota source: the quota from the mailbox's last answer, none before the first.
func (d *Directory) Quota(mb store.Mailbox) store.Quota {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.quotas[mb]
}
