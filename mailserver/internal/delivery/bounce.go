// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package delivery

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/dsn"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/sieve"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spool"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/trace"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/traceid"
)

// The bounce after three days (#1547; docs/MAILSERVER.md section 2, "Quotas"): a copy that waited in the spool
// because its mailbox was full, or whose address is no longer known here, expires three days after the message
// came (or after the grace marker, for what waited before this was deployed). Its recipient is then written into
// the entry's bounce record before anything is sent, and is never delivered again, even when room frees. Once no
// other recipient of the entry is still waiting, its sender gets one notification naming every expired recipient,
// and the entry goes.
//
// A copy for a mailbox whose tenant is suspended is held instead, and delivered when the suspension ends; it expires
// thirty days after the message came (#1776). The control plane sends nothing for a suspended tenant, so while it is
// suspended only a sender with a mailbox here gets the notification; an outside sender's is refused.
//
//   - Only to an authenticated envelope sender (a login here, or SPF pass for MAIL FROM, as the vacation reply),
//     never to the null sender, automatic mail (Auto-Submitted other than no) or a report (multipart/report).
//   - A sender with a mailbox here gets it in that Inbox, from the null sender (the Bouncer's Local); anyone else
//     through the full mailbox's tenant and its sending service (Outbound), at most 100 an hour per tenant.
//   - A permanent refusal drops it; a sending path that is away is tried again, for 2 more days.
//   - A trace event bounced per expired recipient says what was done: status, reason, and sent (local, outbound
//     or none). The log names no address.

// Times of the bounce.
const (
	BounceAfter        = 72 * time.Hour
	SuspendedAfter     = 30 * 24 * time.Hour // for the copies of a suspended tenant (#1776)
	bounceRetryFor     = 48 * time.Hour
	bouncesPerHour     = 100
	maxBounceHeaderLen = dsn.MaxHeaders
)

// Bouncer sends the notifications the agent writes. Local puts one into the inbox of to, a mailbox here, from the
// null sender; Outbound hands one to the sending path of the tenant of account (the mailbox that stayed full), from
// its MAILER-DAEMON. A refusal for good is ErrBounceRefused; anything else is tried again.
type Bouncer interface {
	Local(ctx context.Context, traceID, to string, msg []byte) error
	Outbound(ctx context.Context, traceID, account, to string, msg []byte) error
}

// ErrBounceRefused marks a notification the sending path refused for good (no sending service, the sender
// suppressed, the tenant may not send).
var ErrBounceRefused = errors.New("delivery: the bounce was refused")

var errBounceCap = errors.New(errPrefix + "the tenant's bounces for this hour are used up")

// SetBounces makes the agent send its notifications through b. Without one the expired copies are dropped with
// sent: none. Call it before Run.
func (a *Agent) SetBounces(b Bouncer) { a.bounces = b }

// ownFull is a recipient's own mailbox being full (not a mailbox one of its rules forwards to).
type ownFull struct{ err error }

func (o ownFull) Error() string { return o.err.Error() }
func (o ownFull) Unwrap() error { return o.err }

// deadline is when the copies of an entry that may wait for after (BounceAfter or SuspendedAfter) expire.
func (a *Agent) deadline(env spool.Envelope, after time.Duration) time.Time {
	start := env.ReceivedAt
	if a.since.After(start) {
		start = a.since
	}
	return start.Add(after)
}

// expire writes the recipients past the deadline into the entry's bounce record: full lists the indexes whose own
// mailbox is full, unknown those without a mailbox, held those whose tenant is suspended. It returns the record and
// whether those recipients are no longer waiting. The time left to send the notification counts from the last expiry:
// it cannot go before, and a suspended tenant's copy expires weeks after the others.
func (a *Agent) expire(id string, b spool.Bounce, has bool, full, unknown, held []int) (spool.Bounce, bool, error) {
	if !has {
		b = spool.Bounce{TraceID: traceid.Message(traceid.New(), 1)}
	}
	b.DecidedAt = a.now().UTC()
	add := func(indexes []int, reason string) {
		for _, i := range indexes {
			if !b.Has(i) {
				b.Expired = append(b.Expired, spool.Expired{Index: i, Reason: reason})
			}
		}
	}
	add(full, spool.BounceMailboxFull)
	add(unknown, spool.BounceUnknownRecipient)
	add(held, spool.BounceTenantSuspended)
	if err := a.spool.WriteBounce(id, b); err != nil {
		return b, has, err
	}
	return b, true, nil
}

// headerSection reads the message's header section, at most maxBounceHeaderLen.
func headerSection(msg io.ReadSeeker) []byte {
	if _, err := msg.Seek(0, io.SeekStart); err != nil {
		return nil
	}
	buf := make([]byte, maxBounceHeaderLen)
	n, _ := io.ReadFull(msg, buf)
	buf = buf[:n]
	if i := bytes.Index(buf, []byte("\r\n\r\n")); i >= 0 {
		return buf[:i+2]
	}
	if i := bytes.Index(buf, []byte("\n\n")); i >= 0 {
		return buf[:i+1]
	}
	return buf
}

// noBounce says why the sender gets no notification; "" when it does (decision B2).
func noBounce(env spool.Envelope, mail *sieve.Mail) string {
	switch {
	case env.MailFrom == "":
		return "null_sender"
	case !authenticated(env):
		return "unauthenticated_sender"
	case mail == nil:
		return "unreadable"
	}
	for _, v := range mail.Header("Auto-Submitted") {
		if !strings.EqualFold(strings.TrimSpace(strings.SplitN(v, ";", 2)[0]), "no") {
			return "automatic_mail"
		}
	}
	if mail.ContentType() == "multipart/report" {
		return "report"
	}
	return ""
}

// allowBounce takes one of a tenant's bounces for this hour.
func (a *Agent) allowBounce(tenant string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	hour := a.now().UTC().Truncate(time.Hour)
	if !hour.Equal(a.bounceHour) {
		a.bounceHour, a.bounceCount = hour, map[string]int{}
	}
	if a.bounceCount[tenant] >= bouncesPerHour {
		return false
	}
	a.bounceCount[tenant]++
	return true
}

// sendBounce sends the entry's notification, once no recipient is still waiting, and records what was done. nil
// means the entry may go.
func (a *Agent) sendBounce(id string, env spool.Envelope, msg io.ReadSeeker, b spool.Bounce) error {
	headers := headerSection(msg)
	mail, _ := sieve.NewMail(bytes.NewReader(append(append([]byte{}, headers...), '\r', '\n')), int64(len(headers)+2))
	why := noBounce(env, mail)
	sent := "none"
	// the tenant that sends it: the first full mailbox's, or a suspended tenant's when there is no other
	var account string
	var tenant store.Mailbox
	unanswered := false // a lookup got no answer: who sends the notification, and how, is not known now (#1773)
	for _, e := range b.Expired {
		if e.Reason != spool.BounceUnknownRecipient {
			mb, _, ok, err := a.resolve(env.Recipients[e.Index])
			if ok || account == "" && suspended(mb, ok) {
				account, tenant = env.Recipients[e.Index], mb
			}
			if ok {
				break
			}
			unanswered = unanswered || err != nil
		}
	}
	from, _, local, err := a.resolve(env.MailFrom)
	// #1776: a sender whose own tenant is suspended still has its mailbox here; the notification is held for it in the
	// spool as any mail is
	local = local || suspended(from, local)
	// the sender's own lookup decides between its Inbox and the outside; a full mailbox's only matters without another
	unanswered = err != nil || !local && account == "" && unanswered
	switch {
	case why != "":
	case a.bounces == nil:
		why = "no_sending_path"
	case unanswered && a.now().Before(b.DecidedAt.Add(bounceRetryFor)):
		return fmt.Errorf("%w (for the bounce)", errLookup) // tried again with the entry's pause
	case unanswered:
		why = "unavailable"
	case !local && account == "":
		why = "no_tenant" // every recipient is unknown here: no tenant's sending service to use
	}
	if why == "" {
		e := dsn.Expired{ID: b.TraceID, Sender: env.MailFrom, ReceivedAt: env.ReceivedAt, Waited: BounceAfter, Headers: string(headers)}
		if mail != nil {
			e.Subject = first(mail.Header("Subject"))
			if d, err := new(mime.WordDecoder).DecodeHeader(e.Subject); err == nil {
				e.Subject = d
			}
			e.MessageID = strings.TrimSpace(first(mail.Header("Message-ID")))
		}
		for _, x := range b.Expired {
			r := dsn.ExpiredRecipient{Address: env.Recipients[x.Index], Reason: x.Reason}
			if x.Reason == spool.BounceTenantSuspended {
				r.Waited = SuspendedAfter
			}
			e.Recipients = append(e.Recipients, r)
		}
		fromDomain := a.hostname
		if !local {
			_, fromDomain, _ = strings.Cut(account, "@")
			fromDomain = strings.ToLower(fromDomain)
		}
		out, err := dsn.BuildExpired(e, a.hostname, fromDomain, a.now())
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		switch {
		case err != nil:
			why = "cannot_be_written"
		case local:
			sent = "local"
			err = a.bounces.Local(ctx, b.TraceID, env.MailFrom, out)
		case !a.allowBounce(tenant.Tenant):
			return errBounceCap
		default:
			sent = "outbound"
			err = a.bounces.Outbound(ctx, b.TraceID, account, env.MailFrom, out)
		}
		switch {
		case why != "":
		case errors.Is(err, ErrBounceRefused):
			sent, why = "none", "refused"
		case err != nil && a.now().Before(b.DecidedAt.Add(bounceRetryFor)):
			return err // tried again with the entry's pause
		case err != nil:
			sent, why = "none", "unavailable"
		}
	}
	for _, x := range b.Expired {
		status := "5.2.2"
		switch x.Reason {
		case spool.BounceUnknownRecipient:
			status = "5.1.1"
		case spool.BounceTenantSuspended:
			status = "5.2.1"
		}
		data := map[string]any{"status": status, "reason": x.Reason, "sent": sent}
		if why != "" {
			data["why"] = why
		}
		mb, _, _, _ := a.resolve(env.Recipients[x.Index]) // a suspended tenant's mailbox too: the event is its tenant's
		a.traceEvent(env, x.Index, trace.Bounced, mb, data)
	}
	a.mu.Lock()
	a.bounced += uint64(len(b.Expired))
	a.mu.Unlock()
	a.log.Info("expired copies bounced", "trace_id", env.TraceID, "spool_id", id, "bounce_trace_id", b.TraceID, "recipients", len(b.Expired), "sent", sent, "why", why)
	return nil
}

func first(v []string) string {
	if len(v) == 0 {
		return ""
	}
	return v[0]
}

// countOverdue logs, at start, how many entries are already past three days by their receipt: those would bounce
// once the grace has passed (decision B6). A count, never an address.
func (a *Agent) countOverdue() {
	n := 0
	for _, id := range a.spool.Pending() {
		env, msg, err := a.spool.Read(id)
		if err != nil {
			continue
		}
		_ = msg.Close()
		if a.now().Sub(env.ReceivedAt) >= BounceAfter {
			n++
		}
	}
	a.log.Info("spool entries past three days", "count", n, "bounce_since", a.since.UTC().Format(time.RFC3339), "would_bounce_after", a.since.Add(BounceAfter).UTC().Format(time.RFC3339))
}
