package smtpd

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"strconv"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/trace"
)

// Outbound (M2.3, docs/MAILSERVER.md section 5, "Relay"): on a submission listener with an Outbound set, a
// recipient on another domain is accepted at RCPT and kept apart from the local ones. At the end of DATA the
// message, as the header fixer left it, goes to Outbound.Relay first, which signs it and hands it to the
// control plane's sending path; only when that succeeded is the local copy committed, and only then does the
// client get 250. A refusal from Relay is the client's answer, and nothing is delivered locally either, so a
// retry sends nothing twice.
//
// One case is not all or nothing: the outside recipients have the message and the local copy then fails to
// commit (a full or broken spool). The client gets 451 and may send again, and the outside recipients may get it
// twice. That is logged as an error.

// MaxOutboundBytes is the largest message for recipients on other domains: the sending path's 10 MiB, less room
// for the DKIM-Signature and Received fields added before it is handed over.
const MaxOutboundBytes = 10<<20 - 64<<10

// MaxOutboundRecipients is the most recipients on other domains in one message, as the sending path allows.
const MaxOutboundRecipients = 50

// The names under which the outbound path is counted.
const (
	CountRelayed       = "relayed_outbound"
	CountRelayRefused  = "refused_by_outbound"
	CountOutboundLarge = "refused_outbound_too_large"
)

// Outbound takes a submitted message for its recipients on other domains. Relay returns nil once the message is
// stored for sending; a Reply error is sent to the client as it is (with the trace id added); any other error
// becomes 451 4.3.0, so the client tries again.
type Outbound interface {
	Relay(ctx context.Context, msg OutboundMessage) error
}

// OutboundMessage is what Relay gets.
type OutboundMessage struct {
	TraceID string
	// Account is the mailbox that logged in, or APIKey the API key's id (M2.8): one of the two. From is MAIL FROM,
	// which submission already checked the account may use.
	Account, APIKey, From string
	// SentAs is From when it is the address of another mailbox the account may send as (M8.2d), "" otherwise: the
	// control plane then sends as that mailbox, with the account's limits.
	SentAs string
	// To are the recipients on other domains, in the order given, without repeats.
	To []string
	// Message is the message with CRLF line ends, Date and Message-ID present, at most MaxOutboundBytes.
	Message []byte
	// Tenant is the account's tenant, and SendLimitHour the mailbox's own hourly send limit from its login answer (0:
	// none known), for the outbound spool's local cap (#1553).
	Tenant                    string
	StoreTenant, StoreMailbox string
	SendLimitHour             int
}

// Spooled is what Relay returns when the sending path did not answer and the message waits in the outbound spool
// (#1553) instead: it counts as accepted, so the local copy is committed and the client gets 250 "Queued". Undo takes
// it out of the spool again when that local commit fails, so a 451 never leaves a copy waiting to go out.
type Spooled struct {
	Undo func()
}

func (*Spooled) Error() string { return "smtpd: the message waits in the outbound spool" }

// QueuedText is the 250's text for a message that waits in the outbound spool (decision O8 of #1553), before its
// trace id.
const QueuedText = "Queued; it is sent when the sending service answers; queued as "

// OutboundSpooler is an Outbound that keeps a mailbox's message in the outbound spool while the sending path does
// not answer (#1553). Only then does a RecipientUnreachable count as outside mail.
type OutboundSpooler interface {
	Spools() bool
}

// spoolsFor reports whether a recipient the directory cannot check now may go out as outside mail for this account:
// a mailbox (not an API key, whose mail is never spooled) on an outbound path with the spool on.
func spoolsFor(o Outbound, a Account) bool {
	sp, ok := o.(OutboundSpooler)
	return ok && sp.Spools() && a.Address != "" && a.APIKey == ""
}

// SetOutbound lets a submission server accept recipients on other domains and relay their messages through o.
// Call it before the server serves. Without it, those recipients get 550 5.7.1.
func (s *Server) SetOutbound(o Outbound) { s.outbound = o }

// outboundDelivery writes the message to the local Delivery (nil when every recipient is elsewhere) and keeps a
// copy for Relay, up to MaxOutboundBytes.
type outboundDelivery struct {
	local  Delivery
	relay  Outbound
	msg    OutboundMessage
	buf    bytes.Buffer
	over   bool
	log    *slog.Logger
	events *trace.Trace
	queued *bool // set when the message waits in the outbound spool (#1553)
}

func (o *outboundDelivery) Write(p []byte) (int, error) {
	if o.local != nil {
		if n, err := o.local.Write(p); err != nil {
			return n, err
		}
	}
	switch {
	case o.over:
	case o.buf.Len()+len(p) > MaxOutboundBytes:
		o.over = true
		o.buf = bytes.Buffer{} // let the memory go at once
	default:
		o.buf.Write(p)
	}
	return len(p), nil
}

func (o *outboundDelivery) Commit(ctx context.Context) error {
	if o.over {
		o.Abort()
		return outboundTooLarge
	}
	o.msg.Message = o.buf.Bytes()
	var spooled *Spooled
	if err := o.relay.Relay(ctx, o.msg); errors.As(err, &spooled) {
		o.events.Add(trace.OutboundSpooled, "", "", map[string]any{"recipients": len(o.msg.To)})
		if o.local != nil {
			if err := o.local.Commit(ctx); err != nil {
				// the spooled copy goes again, so the client's retry sends nothing twice
				if spooled.Undo != nil {
					spooled.Undo()
				}
				o.log.Warn("smtp local copy failed; the spooled outbound copy was removed", "message_trace_id", o.msg.TraceID, "error", err.Error())
				return err
			}
		}
		if o.queued != nil {
			*o.queued = true
		}
		return nil
	} else if err != nil {
		o.Abort()
		return err
	}
	o.events.Add(trace.OutboundHanded, "", "", map[string]any{"recipients": len(o.msg.To)})
	if o.local != nil {
		if err := o.local.Commit(ctx); err != nil {
			o.log.Error("smtp local copy failed after the message was handed to the sending path", "message_trace_id", o.msg.TraceID, "error", err.Error())
			return err
		}
	}
	return nil
}

// Contents gives back the message for the scan gate (V4): the local spool copy when there is one that can be read
// back, otherwise the copy kept for Relay. A message past MaxOutboundBytes is not read, as Commit refuses it.
func (o *outboundDelivery) Contents() (io.ReaderAt, int64, io.Closer, error) {
	if o.over {
		return nil, 0, nil, outboundTooLarge
	}
	if c, ok := o.local.(Contents); ok {
		return c.Contents()
	}
	b := o.buf.Bytes()
	return bytes.NewReader(b), int64(len(b)), io.NopCloser(nil), nil
}

func (o *outboundDelivery) Abort() {
	o.buf = bytes.Buffer{}
	if o.local != nil {
		o.local.Abort()
	}
}

var outboundTooLarge = Reply{552, "5.3.4", "Message too large for recipients on other domains; at most " + strconv.Itoa(MaxOutboundBytes) + " bytes"}

// addresses are the paths' addresses.
func addresses(paths []Path) []string {
	out := make([]string, len(paths))
	for i, p := range paths {
		out[i] = p.Address()
	}
	return out
}
