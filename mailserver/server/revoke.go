// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"time"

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

// A change the control plane did not answer about is asked again after revokeFirstPause, then after twice as long each
// time up to revokeMostPause, until there is an answer, no session it concerns is open, or revokeGiveUp has passed. At
// most revokeQueue changes wait so. A change that concerns many mailboxes stops at revokeUnanswered addresses in a row
// without an answer, so a control plane that is away does not hold the other changes up for long.
const (
	revokeFirstPause = time.Second
	revokeMostPause  = time.Minute
	revokeGiveUp     = 24 * time.Hour
	revokeUnanswered = 3
)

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
// No session ends without an answer of the control plane (decision C1). The feed names a change once and nothing else
// checks an open session, so a change without an answer is asked again.
type revoker struct {
	reg    *sessions.Registry
	client *controlplane.Client
	log    *slog.Logger
	work   chan controlplane.Change

	waiting                     map[controlplane.Change]unanswered // run's own; by change without its id
	firstPause, mostPause, give time.Duration
}

// unanswered is a change to ask about again.
type unanswered struct {
	since, next time.Time
	pause       time.Duration
}

func newRevoker(reg *sessions.Registry, client *controlplane.Client, log *slog.Logger) *revoker {
	return &revoker{reg: reg, client: client, log: log, work: make(chan controlplane.Change, revokeQueue),
		waiting: map[controlplane.Change]unanswered{}, firstPause: revokeFirstPause, mostPause: revokeMostPause, give: revokeGiveUp}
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

// run handles the queued changes, and those without an answer again, until ctx ends.
func (r *revoker) run(ctx context.Context) {
	for {
		var again <-chan time.Time
		late, ok := r.nextWaiting()
		if ok {
			again = time.After(time.Until(r.waiting[late].next))
		}
		select {
		case <-ctx.Done():
			return
		case ch := <-r.work:
			ch.ID = 0
			delete(r.waiting, ch) // a newer change of the same kind starts afresh
			r.try(ctx, ch)
		case <-again:
			r.try(ctx, late)
		}
	}
}

// nextWaiting is the waiting change that is due first.
func (r *revoker) nextWaiting() (first controlplane.Change, ok bool) {
	for ch, w := range r.waiting {
		if !ok || w.next.Before(r.waiting[first].next) {
			first, ok = ch, true
		}
	}
	return first, ok
}

// try handles a change, and keeps it waiting when the control plane did not answer.
func (r *revoker) try(ctx context.Context, ch controlplane.Change) {
	err := r.handle(ctx, ch)
	if ctx.Err() != nil {
		return
	}
	w, waited := r.waiting[ch]
	now := time.Now()
	switch {
	case err == nil:
		if waited {
			r.log.Info("a change was checked against the open sessions after all", "kind", ch.Kind, "waited_seconds", int64(now.Sub(w.since)/time.Second))
		}
		delete(r.waiting, ch)
		return
	case waited && now.Sub(w.since) >= r.give:
		r.log.Warn("the control plane never answered about a change; its open sessions stay", "kind", ch.Kind, "error", err.Error())
		delete(r.waiting, ch)
		return
	case waited:
		w.pause = min(2*w.pause, r.mostPause)
	case len(r.waiting) >= revokeQueue:
		r.log.Warn("too many changes wait for the control plane; a change was not checked against open sessions", "kind", ch.Kind)
		return
	default:
		w = unanswered{since: now, pause: r.firstPause}
		r.log.Warn("the control plane did not answer about a change; its open sessions stay until it does", "kind", ch.Kind, "error", err.Error())
	}
	w.next = now.Add(w.pause)
	r.waiting[ch] = w
}

// handle ends the open sessions the change revoked. An error says that the control plane did not answer about one.
func (r *revoker) handle(ctx context.Context, ch controlplane.Change) error {
	var open []*sessions.Session
	switch ch.Kind {
	case controlplane.ChangeMailboxCredentials:
		open = r.reg.Of(func(m store.Mailbox) bool { return m == ch.Mailbox })
		if len(open) == 0 {
			return nil
		}
		return r.credentials(ctx, ch.Mailbox, open)
	case controlplane.ChangeMailboxAccess, controlplane.ChangeMailboxDeleted:
		open = r.reg.Of(func(m store.Mailbox) bool { return m == ch.Mailbox })
	case controlplane.ChangeTenantChanged:
		open = r.reg.Of(func(m store.Mailbox) bool { return m.Tenant == ch.Tenant })
	case controlplane.ChangeDomainChanged:
		open = r.reg.Of(func(store.Mailbox) bool { return true })
		open = slices.DeleteFunc(open, func(s *sessions.Session) bool { return !strings.HasSuffix(s.Address, "@"+ch.Domain) })
	}
	answers := map[string]*controlplane.Mailbox{} // by address; nil: gone
	silent := map[string]bool{}                   // the addresses without an answer
	var silence error
	inRow := 0
	for _, s := range open {
		if silent[s.Address] {
			continue
		}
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
			default: // no answer: nothing ends (C1), and the change is asked again
				silent[s.Address], silence = true, err
				if inRow++; inRow >= revokeUnanswered {
					return silence
				}
				continue
			}
			answers[s.Address], inRow = m, 0
		}
		if m == nil || m.Paused || !m.AcceptsMail || !m.Allows(s.Protocol) {
			r.end(s, ch.Kind)
		}
	}
	return silence
}

// credentials ends the mailbox's open sessions whose login is no longer valid, or returns why there was no answer.
func (r *revoker) credentials(ctx context.Context, mb store.Mailbox, open []*sessions.Session) error {
	cctx, cancel := context.WithTimeout(ctx, controlplane.DefaultTimeout)
	creds, err := r.client.MailboxCredentials(cctx, mb)
	cancel()
	switch {
	case errors.Is(err, controlplane.ErrUnknownMailbox):
		for _, s := range open {
			r.end(s, controlplane.ChangeMailboxCredentials)
		}
		return nil
	case err != nil:
		return err
	}
	for _, s := range open {
		if s.LoginAt.Before(creds.PasswordChangedAt.Add(passwordGrace)) || s.Selector != "" && !slices.Contains(creds.AppPasswords, s.Selector) {
			r.end(s, controlplane.ChangeMailboxCredentials)
		}
	}
	return nil
}

func (r *revoker) end(s *sessions.Session, kind string) {
	r.log.Info("an open session ended: its login was revoked", "protocol", s.Protocol, "account", s.Address, "change", kind, "app_password", s.Selector != "")
	s.End()
}
