// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/controlplane"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/sessions"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// passwordGrace: a session that logged in up to this long after the password changed still ends with the change.
// Until the next poll drops the cached login (at most PollInterval) the old password still opens a session, and
// that one must end too.
const passwordGrace = 3 * controlplane.PollInterval

// revokeQueue is how many changes wait for the revoker; past it a change is dropped from the revoker only (its
// cached answers are dropped all the same) and logged.
const revokeQueue = 1000

// revoker ends the open sessions a change in the feed revoked (#1548 S5, decision C2). It works beside the poller,
// so a slow control plane never holds the feed up:
//
//   - mailbox.credentials: it asks the mailbox's credentials, then ends each session that logged in before the
//     password changed (with passwordGrace), or with an app password whose selector is gone. A session with the
//     mailbox's own password survives the revoke of an app password, and the other way round.
//   - mailbox.access, mailbox.deleted, tenant.changed and domain.changed: it asks the mailbox's recipient answer
//     again (the poller dropped the cached one) and ends each session whose mailbox is gone, paused, suspended or
//     no longer allowed its protocol.
//
// When the control plane cannot answer, nothing ends: the feed only makes things earlier (decision C1).
type revoker struct {
	reg    *sessions.Registry
	client *controlplane.Client
	log    *slog.Logger
	work   chan controlplane.Change
}

func newRevoker(reg *sessions.Registry, client *controlplane.Client, log *slog.Logger) *revoker {
	return &revoker{reg: reg, client: client, log: log, work: make(chan controlplane.Change, revokeQueue)}
}

// MailChanged queues the change when it may end sessions.
func (r *revoker) MailChanged(ch controlplane.Change) {
	switch ch.Kind {
	case controlplane.ChangeMailboxCredentials, controlplane.ChangeMailboxAccess, controlplane.ChangeMailboxDeleted,
		controlplane.ChangeTenantChanged, controlplane.ChangeDomainChanged:
	default:
		return
	}
	select {
	case r.work <- ch:
	default:
		r.log.Warn("the session revoker is behind; a change was not checked against open sessions", "kind", ch.Kind)
	}
}

// MailReset ends nothing: a reset says only that the cursor was lost, not what changed.
func (r *revoker) MailReset() {}

// run handles the queued changes until ctx ends.
func (r *revoker) run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case ch := <-r.work:
			r.handle(ctx, ch)
		}
	}
}

func (r *revoker) handle(ctx context.Context, ch controlplane.Change) {
	var open []*sessions.Session
	switch ch.Kind {
	case controlplane.ChangeMailboxCredentials:
		open = r.reg.Of(func(m store.Mailbox) bool { return m == ch.Mailbox })
		if len(open) > 0 {
			r.credentials(ctx, ch.Mailbox, open)
		}
		return
	case controlplane.ChangeMailboxAccess, controlplane.ChangeMailboxDeleted:
		open = r.reg.Of(func(m store.Mailbox) bool { return m == ch.Mailbox })
	case controlplane.ChangeTenantChanged:
		open = r.reg.Of(func(m store.Mailbox) bool { return m.Tenant == ch.Tenant })
	case controlplane.ChangeDomainChanged:
		open = r.reg.Of(func(store.Mailbox) bool { return true })
		open = slices.DeleteFunc(open, func(s *sessions.Session) bool { return !strings.HasSuffix(s.Address, "@"+ch.Domain) })
	}
	answers := map[string]*controlplane.Mailbox{} // by address; nil: gone
	for _, s := range open {
		m, asked := answers[s.Address]
		if !asked {
			cctx, cancel := context.WithTimeout(ctx, controlplane.DefaultTimeout)
			got, err := r.client.Recipient(cctx, s.Address)
			cancel()
			switch {
			case err == nil && got.Store == s.Mailbox:
				m = &got
			case err == nil, errors.Is(err, controlplane.ErrUnknownRecipient), errors.Is(err, controlplane.ErrNotLocal):
				m = nil // gone, or the address is another mailbox's now
			default:
				continue // no answer: nothing ends (C1); the address is asked again for the next session
			}
			answers[s.Address] = m
		}
		if m == nil || m.Paused || !m.AcceptsMail || !m.Allows(s.Protocol) {
			r.end(s, ch.Kind)
		}
	}
}

func (r *revoker) credentials(ctx context.Context, mb store.Mailbox, open []*sessions.Session) {
	cctx, cancel := context.WithTimeout(ctx, controlplane.DefaultTimeout)
	creds, err := r.client.MailboxCredentials(cctx, mb)
	cancel()
	switch {
	case errors.Is(err, controlplane.ErrUnknownMailbox):
		for _, s := range open {
			r.end(s, controlplane.ChangeMailboxCredentials)
		}
		return
	case err != nil:
		r.log.Warn("the credentials of a mailbox could not be asked; its open sessions stay", "error", err.Error())
		return
	}
	for _, s := range open {
		if s.LoginAt.Before(creds.PasswordChangedAt.Add(passwordGrace)) || s.Selector != "" && !slices.Contains(creds.AppPasswords, s.Selector) {
			r.end(s, controlplane.ChangeMailboxCredentials)
		}
	}
}

func (r *revoker) end(s *sessions.Session, kind string) {
	r.log.Info("an open session ended: its login was revoked", "protocol", s.Protocol, "account", s.Address, "change", kind, "app_password", s.Selector != "")
	s.End()
}
