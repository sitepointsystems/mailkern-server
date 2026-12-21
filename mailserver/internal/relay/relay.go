// Package relay is mk-mail's outbound path (M2.3, docs/MAILSERVER.md section 5, "Relay"): it takes a message a
// mailbox submitted for recipients on other domains, adds a Received field and hands it to the control plane's
// sending path (POST /internal/v1/outbound), which sends it through the tenant's own SES connection with the API's
// suppressions, ledger and webhooks (D7).
//
// It does not DKIM-sign (#670). SES rewrites headers a signature covers (Message-ID, Date), so a signature made
// here fails at the receiver; SES signs the message itself with the domain's Easy DKIM key, aligned with From,
// and that is the signature receivers verify. The domain's own keys (package dkim) stay for direct delivery.
//
// It implements smtpd.Outbound. Every answer becomes the client's SMTP reply: a refusal from the control plane a
// 5xx with its explanation, anything that may pass a 451, so the client tries again. A repeated hand-over of the
// same message (the same trace id) is stored once by the control plane. Neither the message nor an address is
// logged.
package relay

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/controlplane"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/smtpd"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spool"
)

// Sender hands a message to the sending path.
type Sender interface {
	Outbound(ctx context.Context, req controlplane.OutboundRequest) (controlplane.OutboundResult, error)
}

// Relay is the outbound path. It is safe for concurrent use.
type Relay struct {
	hostname string
	send     Sender
	log      *slog.Logger
	now      func() time.Time
	spool    *spool.Outbound // nil: no outbound spool, an unavailable sending path is a 451
	sent     *hourCounter
}

// New makes the outbound path; hostname goes in the Received field.
func New(hostname string, send Sender, log *slog.Logger) (*Relay, error) {
	if hostname == "" || strings.ContainsAny(hostname, " \t\r\n;()") || send == nil || log == nil {
		return nil, errors.New("relay: a hostname, the sender and the log are required")
	}
	return &Relay{hostname: hostname, send: send, log: log, now: time.Now, sent: newHourCounter()}, nil
}

// SetSpool lets the relay keep a mailbox's message in the outbound spool while the sending path does not answer
// (#1553), for Spooler to hand over later. Call it before the relay is used.
func (r *Relay) SetSpool(o *spool.Outbound) { r.spool = o }

// Spools reports whether the relay has the outbound spool (smtpd.OutboundSpooler): RCPT on submission then counts a
// recipient the control plane cannot check now, on a domain not seen as ours lately, as outside mail (#1553).
func (r *Relay) Spools() bool { return r.spool != nil }

// The replies the outbound path gives.
var (
	replyUnavailable = smtpd.Reply{Code: 451, Status: "4.3.0", Text: "The sending path is not available now; try again later"}
	replyTooLarge    = smtpd.Reply{Code: 552, Status: "5.3.4", Text: "Message too large for the sending path"}
	replySuppressed  = smtpd.Reply{Code: 550, Status: "5.7.1", Text: "Every recipient on another domain is on the suppression list; nothing was sent"}
	replyRefused     = smtpd.Reply{Code: 550, Status: "5.7.1", Text: "This message cannot be sent"}
	replyLimited     = smtpd.Reply{Code: 452, Status: "4.5.3", Text: "This mailbox's send limit is reached; try again later"}
)

// Relay hands the message to the sending path, unsigned (SES signs it). It returns nil once the sending path has
// stored it.
func (r *Relay) Relay(ctx context.Context, msg smtpd.OutboundMessage) error {
	if _, domain, ok := strings.Cut(msg.From, "@"); !ok || domain == "" {
		return replyRefused
	}
	received := "Received: by " + r.hostname + " (Mailkern) with ESMTPSA id " + msg.TraceID + ";\r\n\t" +
		r.now().UTC().Format(time.RFC1123Z) + "\r\n"
	out := make([]byte, 0, len(received)+len(msg.Message))
	out = append(append(out, received...), msg.Message...)
	if len(out) > controlplane.MaxOutboundMessage {
		return replyTooLarge
	}

	res, err := r.send.Outbound(ctx, controlplane.OutboundRequest{TraceID: msg.TraceID, Account: msg.Account, APIKey: msg.APIKey, From: msg.From, SentAs: msg.SentAs, To: msg.To, Message: out})
	var refused *controlplane.OutboundRefused
	switch {
	case errors.As(err, &refused):
		r.log.Info("outbound refused", "message_trace_id", msg.TraceID, "status", refused.Status, "code", refused.Code)
		if refused.Status == http.StatusRequestEntityTooLarge {
			return replyTooLarge
		}
		reply := replyRefused
		if refused.Status == http.StatusTooManyRequests {
			// The mailbox's send limit (M2.6): for now, not for good, so the client keeps the message and tries later.
			reply = replyLimited
		}
		if refused.Detail != "" {
			reply.Text = "Not sent: " + refused.Detail
		}
		return reply
	case err != nil:
		r.log.Warn("outbound unavailable", "message_trace_id", msg.TraceID, "error", err.Error())
		if r.spool != nil && msg.Account != "" && msg.APIKey == "" && errors.Is(err, controlplane.ErrUnavailable) {
			return r.spoolMessage(msg, out)
		}
		return replyUnavailable
	}
	r.log.Info("outbound handed", "message_trace_id", msg.TraceID, "submission_id", res.SubmissionID, "created", res.Created,
		"queued", len(res.Queued), "suppressed", len(res.Suppressed))
	if len(res.Queued) == 0 {
		return replySuppressed
	}
	return nil
}
