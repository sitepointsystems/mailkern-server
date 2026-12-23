// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package delivery

import (
	"fmt"
	"io"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/sieve"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/spool"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/vacation"
)

// The vacation response at delivery (work item #836): when a mailbox's response is on, the sender of a message
// filed into it gets one automatic reply per period (package vacation).
//
//   - Only mail the spam filter accepted, addressed to the mailbox itself (not a copy a rule forwarded to it, nor
//     a catch-all copy, #1705), and kept by its rules (not discarded) can get a reply; package vacation decides the
//     rest (vacation.Reason).
//   - The reply is claimed in the mailbox's replies setting before it is handed on, so a delivery repeated after a
//     crash never answers twice: at most one reply per sender and period, never two.
//   - The agent only builds the reply. It hands it to the VacationSender, which sends it as the mailbox through its
//     own sending path (mk-mail: the submission path, as JMAP's EmailSubmission). Without one nothing is sent.
//   - What happened is logged with the trace id, the tenant and the mailbox, and the reason when no reply is sent;
//     never an address or the text.

// VacationReply is a reply for a VacationSender to send.
type VacationReply struct {
	Mailbox store.Mailbox
	// From is the address the message came to, without its subaddress: the reply's envelope sender and From. To is
	// the message's envelope sender.
	From, To string
	Message  []byte
	TraceID  string
}

// VacationSender sends the vacation replies the agent makes. SendVacation must not hold up the delivery: it hands
// the reply on and returns.
type VacationSender interface {
	SendVacation(r VacationReply)
}

// SetVacation makes the agent answer mail for mailboxes whose vacation response is on, through v. Call it before
// Run.
func (a *Agent) SetVacation(v VacationSender) { a.vacation = v }

// authenticated reports whether the envelope sender, where the reply goes, is known to be who it says: a login on
// this server, or an SPF pass for the MAIL FROM identity. A DMARC pass does not count: it vouches for the From
// domain (through an aligned DKIM signature), not for MAIL FROM, so it would let anyone with a signing domain point
// the reply at a stranger (backscatter).
func authenticated(env spool.Envelope) bool {
	if env.Auth != "" {
		return true
	}
	return env.SPF != nil && env.SPF.Result == "pass" && env.SPF.Identity != "helo"
}

// vacationReply answers a message filed into mb for rcpt, when mb's vacation response is on and the message may get
// a reply. A panic is logged and the delivery goes on: a reply is never worth a message.
func (a *Agent) vacationReply(env spool.Envelope, msg io.ReadSeeker, rcpt string, mb store.Mailbox, prefix []byte) {
	if a.vacation == nil {
		return
	}
	attrs := []any{"trace_id", env.TraceID, "tenant", mb.Tenant, "mailbox", mb.ID}
	defer func() {
		if r := recover(); r != nil {
			a.log.Error("the vacation response panicked; no reply", append(attrs, "panic", fmt.Sprint(r))...)
		}
	}()
	resp, err := vacation.Load(a.store, mb)
	if err != nil {
		a.log.Warn("the vacation response is unreadable; no reply", append(attrs, "error", err.Error())...)
		return
	}
	now := a.now()
	if !resp.Active(now) {
		return
	}
	body := readerAt(msg, env, maxRuleMessage)
	if body == nil {
		a.log.Info("no vacation reply", append(attrs, "reason", "the message is too large to read")...)
		return
	}
	mail, err := sieve.NewMail(prefixedReader{prefix: prefix, body: body}, int64(len(prefix))+env.Size)
	if err != nil {
		a.log.Info("no vacation reply", append(attrs, "reason", "the message cannot be read")...)
		return
	}
	if why := vacation.Reason(vacation.Incoming{MailFrom: env.MailFrom, Recipient: rcpt, Authenticated: authenticated(env), Mail: mail}); why != "" {
		a.log.Info("no vacation reply", append(attrs, "reason", why)...)
		return
	}
	ok, err := vacation.Claim(a.store, mb, resp, vacation.Base(env.MailFrom), now)
	if err != nil {
		a.log.Warn("the vacation replies cannot be recorded; no reply", append(attrs, "error", err.Error())...)
		return
	}
	if !ok {
		a.log.Info("no vacation reply", append(attrs, "reason", "the sender had a reply in this period")...)
		return
	}
	from := vacation.Base(rcpt)
	a.vacation.SendVacation(VacationReply{Mailbox: mb, From: from, To: env.MailFrom,
		Message: vacation.Message(resp, from, env.MailFrom, mail, now, a.hostname), TraceID: env.TraceID})
	a.log.Info("vacation reply handed to the sending path", attrs...)
}
