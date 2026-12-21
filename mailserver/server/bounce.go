// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/controlplane"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/delivery"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/smtpd"
)

// The bounce after three days (#1547): the delivery's Bouncer. A sender with a mailbox here gets the notification
// through the inbound spool, from the null sender, as the delivery reports (M2.5) come; anyone else through the
// control plane's outbound call with Mailkern-Bounce, sent by the full mailbox's tenant. Without the control plane
// there is no outside path, and such a notification is refused for good (the copy is dropped with sent: none).

// outboundBouncer is the part of the control plane's client the bouncer uses.
type outboundBouncer interface {
	Outbound(ctx context.Context, req controlplane.OutboundRequest) (controlplane.OutboundResult, error)
}

type bounceMailer struct {
	spool    smtpd.Deliverer
	client   outboundBouncer // nil without the control plane
	hostname string
	log      *slog.Logger
}

func newBounceMailer(spool smtpd.Deliverer, client outboundBouncer, hostname string, log *slog.Logger) *bounceMailer {
	return &bounceMailer{spool: spool, client: client, hostname: hostname, log: log}
}

// Local spools the notification for the mailbox to here, from the null sender, under its own trace id.
func (m *bounceMailer) Local(ctx context.Context, traceID, to string, msg []byte) error {
	rcpt, err := smtpd.ParsePath(to, false)
	if err != nil {
		return fmt.Errorf("%w: %v", delivery.ErrBounceRefused, err)
	}
	session, _, _ := strings.Cut(traceID, ".")
	env := &smtpd.Envelope{
		TraceID: traceID, SessionTraceID: session, Helo: m.hostname, ESMTP: true,
		From: smtpd.Path{Null: true}, Recipients: []smtpd.Path{rcpt}, Body: "8BITMIME",
		DeclaredSize: int64(len(msg)), ReceivedAt: time.Now().UTC(),
	}
	d, err := m.spool.Open(ctx, env)
	if err != nil {
		return err
	}
	if _, err := d.Write(msg); err != nil {
		d.Abort()
		return err
	}
	return d.Commit(ctx)
}

// Outbound hands the notification to the control plane, sent by account's tenant. A refusal is for good.
func (m *bounceMailer) Outbound(ctx context.Context, traceID, account, to string, msg []byte) error {
	if m.client == nil {
		return fmt.Errorf("%w: no control plane", delivery.ErrBounceRefused)
	}
	res, err := m.client.Outbound(ctx, controlplane.OutboundRequest{TraceID: traceID, Account: account, To: []string{to}, Message: msg, Bounce: true})
	var refused *controlplane.OutboundRefused
	switch {
	case errors.As(err, &refused):
		m.log.Info("bounce refused", "bounce_trace_id", traceID, "status", refused.Status, "code", refused.Code)
		return fmt.Errorf("%w: %d %s", delivery.ErrBounceRefused, refused.Status, refused.Code)
	case err != nil:
		// a request the client will not send (a bad address) is refused for good too
		if !errors.Is(err, controlplane.ErrUnavailable) {
			return fmt.Errorf("%w: %v", delivery.ErrBounceRefused, err)
		}
		return err
	}
	m.log.Info("bounce handed", "bounce_trace_id", traceID, "submission_id", res.SubmissionID, "created", res.Created, "suppressed", len(res.Suppressed))
	return nil
}
