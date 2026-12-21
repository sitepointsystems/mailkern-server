package smtpd

import (
	"context"
	"io"
	"net/netip"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spf"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/trace"
)

// Envelope is what the session knows about a message when it hands it over.
type Envelope struct {
	// TraceID is the message's trace id (the connection's id plus ".n"); SessionTraceID is the connection's.
	TraceID, SessionTraceID string
	Remote                  netip.AddrPort
	Helo                    string
	ESMTP, TLS              bool
	From                    Path
	// Recipients are the local ones, which the Deliverer gets.
	Recipients []Path
	// Outbound are the recipients on other domains (submission with an Outbound, M2.3); the Deliverer does
	// not deliver to them.
	Outbound []Path
	// Body is "7BIT" or "8BITMIME", from MAIL's BODY parameter; 7BIT when none was given.
	Body string
	// DeclaredSize is MAIL's SIZE parameter, 0 when none was given.
	DeclaredSize int64
	ReceivedAt   time.Time
	// Auth is the account that logged in on a submission listener, "" on port 25.
	Auth string
	// SentAs is the envelope sender, lower case, when it is another mailbox's that the account may send as (M8.2d);
	// "" otherwise.
	SentAs string
	// SPF is the SPF outcome on port 25 (SetSPF, M1.8); nil when it was not checked.
	SPF *spf.Outcome
	// DKIM is the DKIM outcome on port 25 (SetDKIM, M1.9), set when the message is complete, before Commit; nil
	// when it was not checked.
	DKIM *DKIMOutcome
	// DMARC is the DMARC outcome on port 25 (SetDMARC, M1.10), set with DKIM; nil when it was not checked.
	DMARC *DMARCOutcome
	// Spam is the verdict on port 25 (SetSpam, M1.11), set before the Delivery's Commit; nil when not judged.
	Spam *SpamOutcome
	// Virus is the virus scan's outcome on port 25 (SetScan, V3), set before the Delivery's Commit; nil when nothing
	// was scanned, because there is no scanner or no recipient's tenant has scanning on.
	Virus *VirusOutcome

	events *trace.Trace // the message's trace (SetTrace, M1.12); nil records nothing
	// refusedWhy is why the verdict gate refused the message, when the reply alone does not say it (#1549:
	// quarantine_full); the rejected event carries it as why
	refusedWhy string
	// queued: the outside part waits in the outbound spool (#1553); the 250 says so
	queued bool
}

// Deliverer takes accepted messages. The session calls Open after DATA is accepted and before it answers 354;
// it writes the message to the Delivery, dot-unstuffed with CRLF line ends and never more than
// Config.MaxMessageSize bytes; then it calls Commit once the message is complete and within the limits, or
// Abort otherwise. An error from Open or Commit that is a Reply is sent to the client as it is (with the trace
// id added); any other error becomes 451 4.3.0.
//
// The daemon's Deliverer is the inbound spool (package spool): its Delivery is a size-bounded spool file, and
// Commit returns only once the message and its envelope are on disk. The store follows in M1.5.
type Deliverer interface {
	Open(ctx context.Context, env *Envelope) (Delivery, error)
}

// Delivery receives one message's bytes.
type Delivery interface {
	io.Writer
	Commit(ctx context.Context) error
	Abort()
}

// RecipientVerdict is a Recipients answer.
type RecipientVerdict int

const (
	// RecipientAccept: a local recipient; RCPT gets 250.
	RecipientAccept RecipientVerdict = iota
	// RecipientUnknown: a local domain without this recipient; 550 5.1.1.
	RecipientUnknown
	// RecipientNotLocal: not one of our domains; 550 5.7.1, relaying denied.
	RecipientNotLocal
	// RecipientTempFail: cannot tell now; 451 4.3.0, never a 550, so no mail is lost.
	RecipientTempFail
	// RecipientOverQuota: a local mailbox that is full; 452 4.2.2, so the sender retries while the user makes
	// room (docs/MAILSERVER.md, section 2, "Quotas").
	RecipientOverQuota
	// RecipientStorageFull: the mailbox's tenant is at its storage cap (#1550), whatever room the mailbox has; 452
	// 4.2.2 too, worded so it is told apart from a full mailbox.
	RecipientStorageFull
	// RecipientUnreachable: the directory does not answer and the domain was not seen as ours lately (#1553). For a
	// mailbox's submission whose outbound path spools (OutboundSpooler), a recipient on another domain: it waits in
	// the outbound spool, and if the domain is ours after all the sending path brings it back in over port 25.
	// Everywhere else it is RecipientTempFail: 451 4.3.0.
	RecipientUnreachable
)

// Recipients decides about each RCPT whose path parsed and is not a relay notation. The control plane's
// recipient lookup (docs/MAILSERVER.md, section 1) takes this place in a later slice.
type Recipients interface {
	Lookup(ctx context.Context, rcpt Path) RecipientVerdict
}

// LocalDomains is the daemon's Recipients until the control plane answers. With no domain listed it answers
// RecipientTempFail for every recipient. With domains listed, a recipient in one of them is accepted (whether
// the mailbox exists cannot be known yet), <Postmaster> is accepted, and every other domain is not local.
type LocalDomains map[string]bool

// NewLocalDomains makes LocalDomains from names, lower-cased.
func NewLocalDomains(names []string) LocalDomains {
	d := make(LocalDomains)
	for _, n := range names {
		if n = strings.ToLower(strings.TrimSpace(n)); n != "" {
			d[n] = true
		}
	}
	return d
}

// Lookup answers as LocalDomains describes.
func (d LocalDomains) Lookup(_ context.Context, rcpt Path) RecipientVerdict {
	switch {
	case len(d) == 0:
		return RecipientTempFail
	case rcpt.Postmaster:
		return RecipientAccept
	case !rcpt.Literal && d[rcpt.Domain]:
		return RecipientAccept
	}
	return RecipientNotLocal
}
