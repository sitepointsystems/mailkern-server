package caldav

import (
	"errors"
	"slices"
	"strings"

	"github.com/sitepointsystems/mailkern-server/mailserver/ical"
	"github.com/sitepointsystems/mailkern-server/mailserver/imip"
)

// iMIP, RFC 6047 (M7.5b, work item #516): scheduling with other servers, and with other tenants of this one, by
// mail.
//
// Out: a scheduling message for an address that is not a mailbox of the sender's tenant here is written as a mail
// (imip.Build) and handed to the Mailer, which the daemon makes the submission path (smtpd.Submit), so it is
// signed, limited and sent as any mail the account sends. The attendee's SCHEDULE-STATUS is then 1.1 (sent).
//
// In: ReceiveMail takes the iTIP object the delivery found in a mail it stored into a mailbox's Inbox (spam and
// quarantine have had their say: mail held or put in Junk is never applied) and applies it as an internal
// delivery would: the invitation is in the calendar at once, waiting for an answer (NEEDS-ACTION, never
// accepted for the user), and an update or cancellation changes only a copy the same organizer made. The mail
// itself stays in the Inbox. Invitations are untrusted input:
//
//   - a request or cancellation is trusted only when the mail's one From is the ORGANIZER and the mail proves
//     that address (an authenticated submission by it, or DMARC pass for its domain). Otherwise a new invitation
//     is still placed, but marked: X-MAILKERN-UNVERIFIED on each component and a first line in its description
//     that says the organizer could not be verified; such mail can change or cancel only a copy so marked, never
//     one a proven organizer made, and a proven update removes the mark;
//   - a proven change or cancellation applies to a copy of the same organizer whichever address it was sent to, and
//     one older than the copy changes nothing (imipchange.go, #2509);
//   - an invitation that names another address than the mailbox's is placed only when it is proven and the mail does
//     not say it is list mail (#2510);
//   - a reply changes only the answer of the attendee who is the mail's From, and only on the recipient's own
//     event; a reply whose From domain failed DMARC is not applied;
//   - the limits: 1 MiB an object (CalDAV's resource size), the attendees of a scheduling object, 500 components,
//     the recurrence expansion of the calendar's index, and the calendar's and account's sizes.

// Mailer hands a scheduling message's mail to the sending path. from is the account that sends it, sender the address
// it goes from (the account's own or one of its aliases), to the recipient's address and mail the message, with CRLF
// line ends.
type Mailer interface {
	HandITIP(from Account, sender, to string, mail []byte) error
}

// SetMailer makes the server send the scheduling messages for other servers and tenants by mail through m. Call
// it before the server serves.
func (s *Server) SetMailer(m Mailer) { s.mailer = m }

// handToMailer writes one message as a mail and hands it to the Mailer.
func (s *Server) handToMailer(from Account, m *outgoing) error {
	addr := sender(from, m)
	mail, err := imip.Build(imip.Outgoing{From: addr, To: m.to, Calendar: m.msg, Now: s.now()})
	if err != nil {
		return err
	}
	return s.mailer.HandITIP(from, addr, m.to, mail)
}

// Incoming is an iTIP object that came by mail to one mailbox of this server.
type Incoming struct {
	// Recipient is the mailbox the mail was stored into, with its own address and, as Aliases, its other addresses and
	// the one the mail came to (the envelope recipient, which can be one only the domain's catch-all takes).
	Recipient Account
	// Partial says that the mailbox's addresses could not be looked up: Recipient has only the envelope recipient. A
	// request or cancellation that does not name that one is then refused: it may name another address of the mailbox.
	Partial bool
	Message *imip.Message
	Trust   imip.Trust
}

// Outcome is what ReceiveMail did with an incoming message.
type Outcome string

const (
	// Applied: the calendar has it (a new or updated copy, a cancellation, an answer).
	Applied Outcome = "applied"
	// AppliedUnverified: a new or updated copy marked as from an organizer not verified.
	AppliedUnverified Outcome = "unverified"
	// Ignored: nothing to do, such as a message about the recipient's own event coming back, or one older than the copy.
	Ignored Outcome = "ignored"
	// Refused: not taken (beyond a limit, not proven, not about a copy its sender may change); the mail stays.
	Refused Outcome = "refused"
)

// The mark of a copy whose organizer was not verified.
const (
	unverifiedProp   = "X-MAILKERN-UNVERIFIED"
	ownPropPrefix    = "X-MAILKERN-"
	unverifiedNotice = "Mailkern could not verify that this invitation comes from its organizer. Check with the organizer before you rely on it."
)

// ReceiveMail applies an incoming iTIP object to the recipient's calendar. An error is one of storage; the
// outcome says what was done.
func (s *Server) ReceiveMail(in Incoming) (Outcome, error) {
	m := in.Message
	rcpt := in.Recipient
	if m == nil || m.Calendar == nil || !rcpt.Mailbox.Valid() {
		return Ignored, nil
	}
	own := ownAddresses(rcpt)
	comps := schedComps(m.Calendar)
	if len(comps) == 0 || len(comps) > imip.MaxComponents || m.Size > s.cfg.MaxResourceSize || attendeeCount(m.Calendar) > s.cfg.MaxAttendees {
		return s.refuse(rcpt, m, "beyond a limit")
	}
	organizer := ""
	for i, c := range comps {
		p := c.Prop("ORGANIZER")
		if p == nil {
			return s.refuse(rcpt, m, "no organizer")
		}
		a, ok := calAddress(p.Value)
		if !ok || i > 0 && a != organizer {
			return s.refuse(rcpt, m, "no single organizer")
		}
		organizer = a
	}

	var sender string
	unverified := false
	switch m.Method {
	case imip.MethodRequest, imip.MethodCancel:
		if slices.Contains(own, organizer) {
			return Ignored, nil // the recipient's own event, such as a copy sent back
		}
		if in.Partial && !namesOwn(comps, own) {
			return s.refuse(rcpt, m, "the mailbox's addresses are not known now")
		}
		sender = organizer
		unverified = m.From != organizer || in.Trust != imip.TrustPass
	case imip.MethodReply:
		if !slices.Contains(own, organizer) {
			return s.refuse(rcpt, m, "a reply about someone else's event")
		}
		for _, c := range comps {
			as := c.PropsNamed("ATTENDEE")
			if len(as) != 1 {
				return s.refuse(rcpt, m, "a reply without exactly one attendee")
			}
			a, ok := calAddress(as[0].Value)
			if !ok || sender != "" && a != sender {
				return s.refuse(rcpt, m, "a reply for more than one attendee")
			}
			sender = a
		}
		if sender != m.From || in.Trust == imip.TrustFail {
			return s.refuse(rcpt, m, "a reply not from its attendee")
		}
	default:
		return Ignored, nil
	}

	// one that is placed without naming the mailbox gets the person's attendee line, which must fit too
	noPlace := m.List || attendeeCount(m.Calendar) >= s.cfg.MaxAttendees
	err := s.deliver(rcpt, sender, &outgoing{method: m.Method, to: own[0], msg: m.Calendar, byMail: true, noPlace: noPlace}, unverified)
	switch {
	case errors.Is(err, errOlder):
		s.log.Info("caldav: a scheduling message by mail is older than the calendar's copy", "tenant", rcpt.Mailbox.Tenant, "mailbox", rcpt.Mailbox.ID, "method", m.Method)
		return Ignored, nil
	case errors.Is(err, errNoAuthority):
		return s.refuse(rcpt, m, "not about a copy its sender may change")
	case errors.Is(err, errFull):
		return s.refuse(rcpt, m, "no room in the calendar")
	case err != nil:
		var p *ical.Problem
		var rp *resourceProblem
		if errors.As(err, &p) || errors.As(err, &rp) {
			return s.refuse(rcpt, m, "not a valid calendar object")
		}
		return "", err
	}
	if unverified && m.Method == imip.MethodRequest {
		s.log.Info("caldav: an invitation by mail was placed, marked unverified", "tenant", rcpt.Mailbox.Tenant, "mailbox", rcpt.Mailbox.ID)
		return AppliedUnverified, nil
	}
	return Applied, nil
}

func (s *Server) refuse(rcpt Account, m *imip.Message, why string) (Outcome, error) {
	s.log.Info("caldav: a scheduling message by mail was not applied", "tenant", rcpt.Mailbox.Tenant, "mailbox", rcpt.Mailbox.ID, "method", m.Method, "reason", why)
	return Refused, nil
}

// markUnverified marks each component of a copy as from an organizer not verified: the property, and the notice
// as the description's first paragraph, so every calendar program shows it.
func markUnverified(cal *ical.Component) {
	for _, c := range schedComps(cal) {
		setProp(c, unverifiedProp, "TRUE")
		notice := ical.EscapeText(unverifiedNotice)
		if p := c.Prop("DESCRIPTION"); p != nil {
			p.Value = notice + `\n\n` + p.Value
			continue
		}
		c.Props = append(c.Props, ical.Property{Name: "DESCRIPTION", Value: notice})
	}
}

// isUnverified reports whether a stored copy carries the mark.
func isUnverified(cal *ical.Component) bool {
	for _, c := range schedComps(cal) {
		if c.Prop(unverifiedProp) != nil {
			return true
		}
	}
	return false
}

// stripOwn removes the server's own X-MAILKERN- properties from a component of a message.
func stripOwn(c *ical.Component) {
	props := c.Props[:0]
	for _, p := range c.Props {
		if !strings.HasPrefix(strings.ToUpper(p.Name), ownPropPrefix) {
			props = append(props, p)
		}
	}
	c.Props = props
}
