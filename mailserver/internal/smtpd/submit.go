package smtpd

import (
	"bytes"
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/trace"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/traceid"
)

// Submit (M4.4): a message submitted other than over SMTP, by JMAP's EmailSubmission, goes down the path of a
// submission's DATA, with the same checks: each recipient is looked up as RCPT looks it up, the outside ones go
// to Outbound first and the local ones to the Deliverer only when that succeeded, Date and Message-ID are added
// when missing, and an Authentication-Results under our name is removed. Nothing here is an SMTP session, so the
// spool's envelope names "jmap" as the HELO and no remote address.

// Submission is what Submit gets.
type Submission struct {
	// Account is the mailbox that logged in.
	Account Account
	// From is the envelope sender: the account's address or one of its aliases (M5.2b), or the address of a mailbox
	// it may send as (M8.2d, sendas.go). Empty: the account's address.
	From string
	// To are the envelope recipients.
	To []string
	// Message has CRLF line ends, no line over MaxTextLine bytes.
	Message []byte
}

// SubmitResult says where the message went.
type SubmitResult struct {
	TraceID         string
	Local, Outbound []string
	// Spooled: the outside part waits in the outbound spool until the sending path answers (#1553).
	Spooled bool
}

// RecipientsRefused is Submit's answer when a recipient was not taken: nothing was sent. Replies are by
// recipient, as given, with the reply RCPT would have had.
type RecipientsRefused struct {
	Replies map[string]Reply
}

func (r *RecipientsRefused) Error() string {
	return "smtpd: " + strconv.Itoa(len(r.Replies)) + " recipients refused"
}

// ErrNotSubmission is Submit on a server that is not a submission server.
var ErrNotSubmission = errors.New("smtpd: Submit needs a submission server")

// Submit hands the message over. A Reply error is the answer a client would have had after DATA, with nothing
// sent; a *RecipientsRefused names the recipients refused, with nothing sent; any other error is "try again".
func (s *Server) Submit(ctx context.Context, sub Submission) (SubmitResult, error) {
	if !s.cfg.Submission {
		return SubmitResult{}, ErrNotSubmission
	}
	session := traceid.New() // one submission is a session of one message, as the spool's envelope wants
	res := SubmitResult{TraceID: session + ".1"}
	events := trace.Start(s.tracer, res.TraceID)
	sender := sub.From
	if sender == "" {
		sender = sub.Account.Address
	}
	from, err := ParsePath(sender, false)
	sentAs := ""
	switch {
	case err != nil || sub.Account.Address == "":
		return res, Reply{553, "5.7.1", "The account's address cannot be the sender"}
	case sub.Account.APIKey != "":
		return res, replySenderNotOwned
	case !sub.Account.ownsAddress(from.Address()):
		// another mailbox's address, which the account may send as (M8.2d, sendas.go)
		if sentAs = s.sentAs(sub.Account, from); sentAs == "" {
			return res, replySenderNotOwned
		}
	}
	events.Add(trace.MailFrom, "", from.Address(), map[string]any{"null": false, "body": "8BITMIME", "declared_size": len(sub.Message)})

	env := &Envelope{TraceID: res.TraceID, SessionTraceID: session, Helo: "jmap", ESMTP: true, TLS: true, From: from,
		Body: "8BITMIME", DeclaredSize: int64(len(sub.Message)), Auth: sub.Account.Address, SentAs: sentAs, events: events}
	refused := map[string]Reply{}
	if len(sub.To) == 0 {
		return res, Reply{554, "5.5.1", "No valid recipients"}
	}
	if len(sub.To) > s.cfg.MaxRecipientsPerMessage {
		return res, Reply{452, "4.5.3", "Too many recipients for this message"}
	}
	for _, to := range sub.To {
		p, err := ParsePath(to, false)
		switch {
		case errors.Is(err, ErrNonASCIIAddress):
			refused[to] = Reply{553, "5.6.7", "Addresses that are not ASCII are not accepted"}
			continue
		case err != nil || p.SourceRoute || p.Percent || p.Bang || p.Literal:
			refused[to] = Reply{501, "5.1.3", "Bad recipient address syntax"}
			continue
		}
		lctx, cancel := context.WithTimeout(ctx, lookupTimeout)
		verdict := s.recipients.Lookup(lctx, p)
		cancel()
		if verdict == RecipientUnreachable && spoolsFor(s.outbound, sub.Account) {
			// #1553: the control plane is down and the domain was not ours lately: outside mail, for the spool
			verdict = RecipientNotLocal
		}
		switch verdict {
		case RecipientAccept:
			if !hasPath(env.Recipients, p) {
				env.Recipients = append(env.Recipients, p)
			}
		case RecipientUnknown:
			refused[to] = Reply{550, "5.1.1", "No such recipient here"}
		case RecipientNotLocal:
			switch {
			case s.outbound == nil:
				refused[to] = Reply{550, "5.7.1", "Sending to other domains is not available here; only addresses on this server"}
			case hasPath(env.Outbound, p):
			case len(env.Outbound) >= MaxOutboundRecipients:
				refused[to] = Reply{452, "4.5.3", "Too many recipients on other domains for this message"}
			default:
				env.Outbound = append(env.Outbound, p)
			}
		case RecipientOverQuota:
			refused[to] = Reply{452, "4.2.2", "Mailbox full; try again later"}
		case RecipientStorageFull:
			refused[to] = Reply{452, "4.2.2", "The organisation's mail storage is full; try again later"}
		default:
			refused[to] = Reply{451, "4.3.0", "Recipient cannot be checked now; try again later"}
		}
	}
	if len(refused) > 0 {
		events.Add(trace.Rejected, "", "", map[string]any{"code": 550, "status": "5.1.0", "reason": strconv.Itoa(len(refused)) + " recipients refused"})
		s.log.Info("jmap submission refused", "message_trace_id", res.TraceID, "refused", len(refused))
		return res, &RecipientsRefused{Replies: refused}
	}
	msg := sub.Message
	if len(msg) > 0 && !bytes.HasSuffix(msg, crlf) {
		msg = append(msg[:len(msg):len(msg)], crlf...) // DATA ends every line with CRLF
	}
	if r, ok := s.checkSubmitted(msg, len(env.Outbound) > 0); !ok {
		traceResult(events, r)
		return res, r
	}

	env.ReceivedAt = time.Now().UTC()
	var d Delivery
	if len(env.Recipients) > 0 {
		if d, err = s.deliverer.Open(ctx, env); err != nil {
			r := deliveryReply(err)
			traceResult(events, r)
			return res, r
		}
	}
	if len(env.Outbound) > 0 {
		d = &outboundDelivery{local: d, relay: s.outbound, log: s.log, events: events, queued: &res.Spooled,
			msg: OutboundMessage{TraceID: res.TraceID, Account: sub.Account.Address, From: strings.ToLower(from.Address()), SentAs: sentAs, To: addresses(env.Outbound),
				Tenant: sub.Account.Tenant, SendLimitHour: sub.Account.SendLimitHour, StoreTenant: sub.Account.StoreTenant, StoreMailbox: sub.Account.StoreMailbox}}
	}
	d = s.newScanGate(ctx, d, sub.Account, res.TraceID, events, s.log) // the virus scan of sent mail (V4), as on DATA
	check := newSenderCheck(d, sub.Account, sentAs, s.delegation, s.cfg.MaxMessageSize)
	d = newHeaderFixer(check, env.ReceivedAt, res.TraceID, s.cfg.Hostname)
	if _, err := d.Write(msg); err != nil {
		d.Abort()
		r := deliveryReply(err)
		traceResult(events, r)
		return res, r
	}
	if !check.decide() {
		d.Abort()
		traceResult(events, replySenderNotOwned)
		s.log.Info("jmap submission refused", "message_trace_id", res.TraceID, "reason", "from or sender not allowed")
		return res, replySenderNotOwned
	}
	data := map[string]any{"size": len(msg), "recipients": len(env.Recipients), "outbound_recipients": len(env.Outbound)}
	if check.decision.Delegated() {
		data["send_mode"] = string(check.decision.Mode) // the address is mail_from's
	}
	events.Add(trace.Submitted, sub.Account.Tenant, sub.Account.Address, data)
	if err := d.Commit(ctx); err != nil {
		r := deliveryReply(err)
		var refused scanRefusal
		switch {
		case errors.Is(err, outboundTooLarge):
			r = outboundTooLarge
		case errors.As(err, &refused):
			// as a submission's DATA answers, with the trace id: JMAP's SetError carries the same text
			traceResult(events, refused.r)
			r = withTrace(refused.r, res.TraceID)
			s.log.Info("jmap submission", "message_trace_id", res.TraceID, "code", r.Code, "reason", "virus scan")
			return res, r
		}
		traceResult(events, r)
		s.log.Info("jmap submission", "message_trace_id", res.TraceID, "code", r.Code)
		return res, r
	}
	if res.Spooled {
		traceResult(events, Reply{250, "2.0.0", QueuedText + res.TraceID})
	} else {
		traceResult(events, Reply{250, "2.0.0", "Ok: queued as " + res.TraceID})
	}
	s.logSentAs(res.TraceID, sub.Account, check.decision)
	res.Local, res.Outbound = addresses(env.Recipients), addresses(env.Outbound)
	s.log.Info("jmap submission", "message_trace_id", res.TraceID, "size", len(msg), "recipients", len(res.Local), "outbound_recipients", len(res.Outbound), "code", 250)
	return res, nil
}

// checkSubmitted holds a message to DATA's limits: the size, the line length and CRLF line ends.
func (s *Server) checkSubmitted(msg []byte, outbound bool) (Reply, bool) {
	switch {
	case int64(len(msg)) > s.cfg.MaxMessageSize:
		return Reply{552, "5.3.4", "Message too large; at most " + strconv.FormatInt(s.cfg.MaxMessageSize, 10) + " bytes"}, false
	case outbound && len(msg) > MaxOutboundBytes:
		return outboundTooLarge, false
	}
	for rest := msg; len(rest) > 0; {
		i := bytes.IndexByte(rest, '\n')
		line := rest
		if i >= 0 {
			line, rest = rest[:i+1], rest[i+1:]
		} else {
			rest = nil
		}
		if len(line) > MaxTextLine {
			return Reply{554, "5.6.0", "A line is longer than " + strconv.Itoa(MaxTextLine) + " bytes"}, false
		}
		text := line
		if i >= 0 {
			if len(line) < 2 || line[len(line)-2] != '\r' {
				return replyBareLF, false
			}
			text = line[:len(line)-2]
		}
		if bytes.IndexByte(text, '\r') >= 0 {
			return replyBareLF, false
		}
	}
	return Reply{}, true
}

var replyBareLF = Reply{554, "5.6.0", "A line does not end with CRLF"}

func hasPath(ps []Path, p Path) bool {
	for _, have := range ps {
		if have.Address() == p.Address() {
			return true
		}
	}
	return false
}
