package delivery

import (
	"context"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/bayes"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/scan"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/smtpd"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spam"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Directory is the address book the SMTP server asks at RCPT: the mailbox file now, the control plane later.
type Directory interface {
	smtpd.Recipients
	Resolver
}

// Recipients is the SMTP server's recipient check with the quota (docs/MAILSERVER.md, section 4, stage 5): a
// recipient the directory accepts whose mailbox has no room gets 452 4.2.2, so the sender retries while the user
// makes room. A store that cannot be read answers 451 4.3.0, never a 550.
type Recipients struct {
	dir   Directory
	store *store.Store
	bayes *bayes.Tenants
}

// SetLearning gives the tenants' learning filter databases (M6.2), for BayesHit. Call it before the SMTP server
// serves.
func (r *Recipients) SetLearning(t *bayes.Tenants) { r.bayes = t }

// BayesHit is the learning filter's rule for a recipient (smtpd.LearningFilter): its tenant's database's opinion
// of the tokens, once that database has passed its floor. A recipient the directory cannot place, or a database
// that cannot be read, has none: the message is scored without it.
func (r *Recipients) BayesHit(_ context.Context, p smtpd.Path, tokens []bayes.Token) (spam.Hit, bool) {
	if r.bayes == nil {
		return spam.Hit{}, false
	}
	mb, ok := r.dir.Resolve(p.Address())
	if !ok {
		return spam.Hit{}, false
	}
	c, err := r.bayes.Classify(mb.Tenant, tokens)
	if err != nil {
		return spam.Hit{}, false
	}
	return spam.BayesHit(c)
}

// NewRecipients wraps dir with the quota check against st.
func NewRecipients(dir Directory, st *store.Store) *Recipients {
	return &Recipients{dir: dir, store: st}
}

// Lookup answers as Recipients describes.
func (r *Recipients) Lookup(ctx context.Context, p smtpd.Path) smtpd.RecipientVerdict {
	v := r.dir.Lookup(ctx, p)
	if v != smtpd.RecipientAccept {
		return v
	}
	mb, ok := r.dir.Resolve(p.Address())
	if !ok {
		return v
	}
	h, err := r.store.Open(mb)
	if err != nil {
		return smtpd.RecipientTempFail
	}
	if !h.Fits(1) {
		if h.TenantFull(1) {
			return smtpd.RecipientStorageFull // #1550: tenant_storage_full, told apart from a full mailbox
		}
		return smtpd.RecipientOverQuota
	}
	return smtpd.RecipientAccept
}

// SpamPolicy is the recipient's tenant's spam policy when the directory knows it (M1.11 part 2): the SMTP
// server's per-recipient thresholds (smtpd.SpamPolicies).
func (r *Recipients) SpamPolicy(ctx context.Context, p smtpd.Path) (spam.Thresholds, bool) {
	if d, ok := r.dir.(smtpd.SpamPolicies); ok {
		return d.SpamPolicy(ctx, p)
	}
	return spam.Thresholds{}, false
}

// VirusPolicy is the recipient's tenant's virus policy when the directory knows it (V3): the SMTP server's
// per-recipient policy (smtpd.VirusPolicies).
func (r *Recipients) VirusPolicy(ctx context.Context, p smtpd.Path) (scan.Policy, bool) {
	if d, ok := r.dir.(smtpd.VirusPolicies); ok {
		return d.VirusPolicy(ctx, p)
	}
	return scan.Policy{}, false
}

// QuarantineFull tells whether the recipient's tenant's quarantine is past its backstop (#1549,
// smtpd.QuarantineBackstop): 1.5 times the cap the directory last gave, against the store's held total. A recipient
// the directory cannot place, or a directory without caps, is never full.
func (r *Recipients) QuarantineFull(_ context.Context, p smtpd.Path) bool {
	caps, ok := r.dir.(QuarantineCaps)
	if !ok {
		return false
	}
	mb, ok := r.dir.Resolve(p.Address())
	if !ok {
		return false
	}
	return QuarantineFull(r.store, mb.Tenant, caps.QuarantineCap(mb.Tenant))
}

// SenderVirusPolicy is the policy for the mail a mailbox sends when the directory knows it (V4): the submission
// path's (smtpd.SenderVirusPolicies).
func (r *Recipients) SenderVirusPolicy(ctx context.Context, address string) (scan.Sender, bool) {
	if d, ok := r.dir.(smtpd.SenderVirusPolicies); ok {
		return d.SenderVirusPolicy(ctx, address)
	}
	return scan.Sender{}, false
}

// SenderLists are the recipient's allow and block lists when the directory knows them (M1.11 part 3): the SMTP
// server's per-recipient lists (smtpd.SenderLists).
func (r *Recipients) SenderLists(ctx context.Context, p smtpd.Path) (spam.Lists, bool) {
	if d, ok := r.dir.(smtpd.SenderLists); ok {
		return d.SenderLists(ctx, p)
	}
	return spam.Lists{}, false
}
