// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/delivery"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/smtpd"
)

// The vacation replies (work item #836) go down the submission path as mail the mailbox sends, as JMAP's
// EmailSubmission and CalDAV's invitations do: a reply to a mailbox on this server goes through the spool and its
// delivery, and one to another domain through the outbound path, where the control plane applies the mailbox's
// send limits, its pause, the suppressions and the tenant's sending connection. Without the control plane there is
// no outbound path, and a reply to another domain is refused and logged. This work switches no outside send on.
const (
	vacationSubmitTimeout = 2 * time.Minute
	// maxVacationSends bounds the replies being sent at once; a reply past it is dropped and logged, never queued
	// against the delivery.
	maxVacationSends = 8
)

// vacationMailer is the delivery's VacationSender.
type vacationMailer struct {
	srv  *smtpd.Server
	log  *slog.Logger
	busy chan struct{}
}

func newVacationMailer(srv *smtpd.Server, log *slog.Logger) *vacationMailer {
	return &vacationMailer{srv: srv, log: log, busy: make(chan struct{}, maxVacationSends)}
}

// SendVacation sends the reply in the background and logs the outcome with the trace ids, never an address.
func (m *vacationMailer) SendVacation(r delivery.VacationReply) {
	attrs := []any{"trace_id", r.TraceID, "tenant", r.Mailbox.Tenant, "mailbox", r.Mailbox.ID}
	select {
	case m.busy <- struct{}{}:
	default:
		m.log.Warn("vacation reply dropped: too many replies being sent", attrs...)
		return
	}
	go func() {
		defer func() { <-m.busy }()
		m.send(r, attrs)
	}()
}

func (m *vacationMailer) send(r delivery.VacationReply, attrs []any) {
	ctx, cancel := context.WithTimeout(context.Background(), vacationSubmitTimeout)
	defer cancel()
	res, err := m.srv.Submit(ctx, smtpd.Submission{
		Account: smtpd.Account{Address: r.From, Tenant: r.Mailbox.Tenant},
		From:    r.From, To: []string{r.To}, Message: r.Message,
	})
	var refused *smtpd.RecipientsRefused
	var reply smtpd.Reply
	switch {
	case errors.As(err, &refused):
		for _, rp := range refused.Replies {
			m.log.Info("vacation reply refused", append(attrs, "reply", rp.String())...)
		}
	case errors.As(err, &reply):
		m.log.Info("vacation reply refused", append(attrs, "reply", reply.String())...)
	case err != nil:
		m.log.Warn("vacation reply not sent", append(attrs, "error", err.Error())...)
	default:
		m.log.Info("vacation reply sent", append(attrs, "reply_trace_id", res.TraceID, "local", len(res.Local), "outbound", len(res.Outbound))...)
	}
}
