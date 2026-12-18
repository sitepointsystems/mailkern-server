// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"mime"
	"mime/quotedprintable"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/mailtext"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/unsubscribe"
)

// Unsubscribe (work item #1305, slice S2 of the manage subscriptions plan; docs/MAILSERVER.md, "Subscriptions"):
// Subscription/unsubscribe, the person's own click on a sender of the list. So:
//
//   - The call names an Email of the account (the list gives lastEmailId) whose List-Unsubscribe the word index
//     flagged; the ways are read from that message's List-Unsubscribe and List-Unsubscribe-Post fields. Nothing is
//     ever done without this call: the list, the indexing and the delivery make no request and send no mail.
//   - The way, unless the call names one, is the first the message offers, in the plan's order:
//     1. "oneClick" (RFC 8058): the message has List-Unsubscribe-Post: List-Unsubscribe=One-Click and an https URI;
//     the server posts the fixed body to it through the guarded client (package unsubscribe: public addresses
//     only, checked at the connection, no redirect, a time limit and a cap on the answer). Never for a suspect
//     sender (decision 5: mail in Junk or with $junk, or failed sender checks): the default then passes on to
//     the next way, and a call that asks for it is refused with suspectSender.
//     2. "mailto": the server sends the short message the URI asks for, to its one address, from the person's own
//     address (the account's address or alias the mail was sent to; a linked account's own address through its
//     own server), through the normal sending path; the copy is put into Sent, as any sent mail.
//     3. "link": the http(s) URI is answered as it is, for the webmail to open in a new tab; the server never
//     fetches it.
//   - A way the server carries out (oneClick, mailto) is at most maxServerUnsubscribes a minute for a signed-in
//     mailbox; more is rateLimit.
//   - Done, the sender's state is kept in the account's "subscriptions" setting: when, and which way. A link counts
//     as done when it is answered: the person confirms on the sender's page, and "stillSending" shows when that
//     did not work. A way that failed changes no state; the answer says why in notUnsubscribed.
//   - The audit line: one log line a call, with the signed-in mailbox, the account, the sender's address, the way,
//     the outcome and, for oneClick and link, the host of the URI only: never its path (it carries the sender's
//     token), the subject or any text of the mail.

// The ways to unsubscribe.
const (
	wayOneClick = "oneClick"
	wayMailto   = "mailto"
	wayLink     = "link"
)

const (
	// subscriptionsSetting keeps the senders' states.
	subscriptionsSetting = "subscriptions"
	// maxSenderStates is the most senders whose state is kept; the oldest go first.
	maxSenderStates = 5000
	// stillSendingAfter: mail later than this after an unsubscribe shows the sender as still sending.
	stillSendingAfter = 14 * 24 * time.Hour
	// maxServerUnsubscribes is how many oneClick and mailto unsubscribes a signed-in mailbox makes a minute.
	maxServerUnsubscribes = 5
	// oneClickTimeout bounds the call's wait for a one-click request, the client's own limit included.
	oneClickTimeout = unsubscribe.Timeout + 5*time.Second
)

// OneClicker makes a one-click unsubscribe request (package unsubscribe).
type OneClicker interface {
	Post(ctx context.Context, uri string) error
}

// SetOneClick replaces the client of the one-click requests: tests give one that reaches a fake sender. Call it
// before the server serves.
func (s *Server) SetOneClick(o OneClicker) { s.unsub.oneClick = o }

// unsubscribing is the server's part of the unsubscribes: the client, the rate and one state write at a time.
type unsubscribing struct {
	oneClick OneClicker
	mu       sync.Mutex // the rate and the state files
	recent   map[store.Mailbox][]time.Time
}

// senderState is one sender's state as kept.
type senderState struct {
	At  time.Time `json:"at"`
	Way string    `json:"way"`
}

type senderStates struct {
	Version  int                     `json:"version"`
	Senders  map[string]senderState  `json:"senders"`
	Archived map[string]archivedMail `json:"archived,omitempty"` // what Subscription/archive moved, by sender, for its undo
}

// state is the sender's state for its newest mail in the period.
func (st senderState) state(last time.Time) string {
	switch {
	case st.At.IsZero():
		return "subscribed"
	case last.After(st.At.Add(stillSendingAfter)):
		return "stillSending"
	default:
		return "unsubscribed"
	}
}

// readSenderStates reads an account's sender states; none when it has none.
func (s *Server) readSenderStates(mb store.Mailbox) (senderStates, error) {
	f := senderStates{Version: 1, Senders: map[string]senderState{}}
	if s.store == nil {
		return f, nil
	}
	data, err := s.store.ReadSetting(mb, subscriptionsSetting)
	if errors.Is(err, fs.ErrNotExist) {
		return f, nil
	}
	if err != nil {
		return f, err
	}
	if err := json.Unmarshal(data, &f); err != nil || f.Senders == nil {
		s.log.Warn("jmap subscription states unreadable", "account", accountID(mb))
		return senderStates{Version: 1, Senders: map[string]senderState{}}, nil // the next write replaces it
	}
	return f, nil
}

// markUnsubscribed keeps a sender's new state.
func (s *Server) markUnsubscribed(mb store.Mailbox, sender, way string, at time.Time) error {
	s.unsub.mu.Lock()
	defer s.unsub.mu.Unlock()
	f, err := s.readSenderStates(mb)
	if err != nil {
		return err
	}
	f.Senders[sender] = senderState{At: at, Way: way}
	for len(f.Senders) > maxSenderStates {
		oldest := ""
		for k, v := range f.Senders {
			if oldest == "" || v.At.Before(f.Senders[oldest].At) {
				oldest = k
			}
		}
		delete(f.Senders, oldest)
	}
	return s.writeSenderStates(mb, f)
}

// writeSenderStates writes an account's sender states; the caller holds s.unsub.mu.
func (s *Server) writeSenderStates(mb store.Mailbox, f senderStates) error {
	f.Version = 1
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(f); err != nil {
		return err
	}
	return s.store.WriteSetting(mb, subscriptionsSetting, buf.Bytes())
}

// allowServerUnsubscribe counts a way the server carries out against the rate: false when the mailbox made its
// maxServerUnsubscribes in the last minute.
func (s *Server) allowServerUnsubscribe(mb store.Mailbox, now time.Time) bool {
	s.unsub.mu.Lock()
	defer s.unsub.mu.Unlock()
	if s.unsub.recent == nil || len(s.unsub.recent) > maxSubmissionAccounts {
		s.unsub.recent = map[store.Mailbox][]time.Time{}
	}
	kept := slices.DeleteFunc(s.unsub.recent[mb], func(t time.Time) bool { return now.Sub(t) >= time.Minute })
	if len(kept) >= maxServerUnsubscribes {
		s.unsub.recent[mb] = kept
		return false
	}
	s.unsub.recent[mb] = append(kept, now)
	return true
}

// notUnsubscribed is why an unsubscribe was not done.
type notUnsubscribed struct {
	Type        string `json:"type"`
	Description string `json:"description"`
	Reason      string `json:"reason,omitempty"` // a one-click refusal's (package unsubscribe)
}

func subscriptionUnsubscribe(c *call, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		AccountID *string `json:"accountId"`
		EmailID   string  `json:"emailId"`
		Way       *string `json:"way"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	if a.EmailID == "" {
		return nil, invalidArguments("emailId is required.")
	}
	if a.Way != nil && *a.Way != wayOneClick && *a.Way != wayMailto && *a.Way != wayLink {
		return nil, invalidArguments("way is oneClick, mailto or link.")
	}
	m, e := c.subscriptionAccount(a.AccountID)
	if e != nil {
		return nil, e
	}
	ix, err := m.index()
	if err != nil {
		return nil, c.storeFailed(err)
	}
	id, _ := c.resolveID(a.EmailID)
	loc, ok := ix.byBlob[blobOf(id)]
	if !ok {
		return nil, invalidArguments("emailId names no Email here.")
	}
	answer := map[string]any{"accountId": m.id, "emailId": emailID(loc.msg.Blob), "sender": nil, "way": nil}
	fail := func(typ, desc, reason string) (any, *methodError) {
		answer["notUnsubscribed"] = notUnsubscribed{Type: typ, Description: desc, Reason: reason}
		return answer, nil
	}
	found, err := m.h.Find(nil, []string{loc.msg.Blob})
	if err != nil && found == nil {
		return nil, c.storeFailed(err)
	}
	if !found.Held(0) {
		return fail("notIndexed", "The message is not in the word index yet; try again in a moment.", "")
	}
	row := found.Row(0)
	if !row.Unsubscribe || row.Sender == "" {
		return fail("noWay", "The message offers no way to unsubscribe.", "")
	}
	sender := row.Sender
	answer["sender"] = sender
	om, err := openMessage(m.h, loc.msg)
	if err != nil {
		return nil, c.storeFailed(err)
	}
	list, _ := mailtext.LastValue(om.Fields, "List-Unsubscribe")
	post, _ := mailtext.LastValue(om.Fields, "List-Unsubscribe-Post")
	ways := unsubscribe.WaysOf(mailtext.Unfold(list), mailtext.Unfold(post))
	var mine []string // the addresses the message was sent to, for the mailto's sender
	for _, field := range []string{"To", "Cc"} {
		addrs, _ := lastField(om.Fields, field, formAddresses).([]mailtext.Address)
		mine = append(mine, emailsOf(addrs)...)
	}
	om.close()

	senders, _, e := c.subscriptionSenders(m, time.Time{})
	if e != nil {
		return nil, e
	}
	suspect := senders[sender] != nil && (senders[sender].junk || senders[sender].failed)

	way := ""
	switch {
	case a.Way != nil:
		way = *a.Way
	case ways.OneClick != "" && !suspect:
		way = wayOneClick
	case ways.Mailto != "":
		way = wayMailto
	case ways.Link != "":
		way = wayLink
	default:
		return fail("noWay", "The message offers no way to unsubscribe this server can use.", "")
	}
	answer["way"] = way
	audit := func(outcome, host string) {
		c.srv.log.Info("jmap subscription unsubscribe", "account", accountID(c.account.Mailbox), "subscription_account", m.id,
			"sender", sender, "way", way, "host", host, "outcome", outcome)
	}
	switch {
	case way == wayOneClick && ways.OneClick == "" || way == wayMailto && ways.Mailto == "" || way == wayLink && ways.Link == "":
		return fail("noWay", "The message does not offer that way to unsubscribe.", "")
	case way == wayOneClick && suspect:
		audit("suspectSender", hostOf(ways.OneClick))
		return fail("suspectSender", "This sender's mail is in Junk or failed the sender checks: the server makes no request to it. Mark it as junk instead.", "")
	case way != wayLink && !c.srv.allowServerUnsubscribe(c.account.Mailbox, c.srv.now()):
		audit("rateLimit", "")
		return fail("rateLimit", "Too many unsubscribes in a minute; wait a minute and try again.", "")
	}

	ctx := c.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	switch way {
	case wayOneClick:
		host := hostOf(ways.OneClick)
		if c.srv.unsub.oneClick == nil {
			audit("notSetUp", host)
			return fail("serverFail", "One-click unsubscribe is not set up on this server.", "")
		}
		pctx, cancel := context.WithTimeout(ctx, oneClickTimeout)
		err := c.srv.unsub.oneClick.Post(pctx, ways.OneClick)
		cancel()
		if err != nil {
			var r *unsubscribe.Refusal
			reason := unsubscribe.Network
			if errors.As(err, &r) {
				reason = r.Reason
			}
			audit(reason, host)
			return fail("refused", oneClickRefusal(reason), reason)
		}
		audit("done", host)
	case wayMailto:
		sent, se := c.sendUnsubscribe(ctx, m, ways.Mailto, mine)
		if se != nil {
			audit(se.Type, "")
			return fail(se.Type, se.Description, "")
		}
		answer["sentEmailId"] = sent
		audit("done", "")
	case wayLink:
		answer["link"] = ways.Link
		audit("link", hostOf(ways.Link))
	}
	now := c.srv.now()
	if err := c.srv.markUnsubscribed(m.h.Mailbox(), sender, way, now); err != nil {
		c.srv.log.Error("jmap subscription state not kept", "account", accountID(c.account.Mailbox), "error", err.Error())
	}
	answer["unsubscribedAt"] = utcDateString(now)
	return answer, nil
}

// oneClickRefusal says what a one-click refusal means for the person.
func oneClickRefusal(reason string) string {
	switch reason {
	case unsubscribe.Private, unsubscribe.NotHTTPS:
		return "The sender's unsubscribe address is not one the server may reach; use the sender's link instead."
	case unsubscribe.Redirect:
		return "The sender's server answered with a redirect, which is not followed; use the sender's link instead."
	case unsubscribe.TimedOut:
		return "The sender's server did not answer in time; try again later or use the sender's link."
	case unsubscribe.TooLarge:
		return "The sender's server answered with more than an unsubscribe needs; use the sender's link instead."
	case unsubscribe.Status:
		return "The sender's server did not take the unsubscribe; use the sender's link instead."
	default:
		return "The sender's server cannot be reached now; try again later."
	}
}

// hostOf is a URI's host, for the audit line.
func hostOf(uri string) string {
	u, err := url.Parse(uri)
	if err != nil {
		return ""
	}
	return printable(u.Hostname(), 100)
}

// sendUnsubscribe sends the message a mailto: asks for, from the person's own address: the email id of the copy in
// Sent, or nil when the copy is the linked account's own server's to make.
func (c *call) sendUnsubscribe(ctx context.Context, m *mailAcct, uri string, mine []string) (any, *setError) {
	to, err := unsubscribe.ParseMailto(uri)
	if err != nil {
		return nil, &setError{Type: "noWay", Description: "The sender's mailto: address cannot be used."}
	}
	var identity accountIdentity
	if m.linked != "" {
		i := slices.IndexFunc(c.srv.linkedIdentities(c.account), func(i accountIdentity) bool { return i.linked == m.linked })
		if i < 0 {
			return nil, &setError{Type: "forbiddenToSend", Description: "The linked account cannot send now."}
		}
		identity = c.srv.linkedIdentities(c.account)[i]
	} else {
		if c.srv.submitter == nil {
			return nil, &setError{Type: "forbiddenToSend", Description: "Sending is not set up on this server."}
		}
		ids := c.account.identities()
		identity = ids[0]
		for _, i := range ids {
			if slices.ContainsFunc(mine, func(a string) bool { return strings.EqualFold(a, i.email) }) {
				identity = i
				break
			}
		}
	}
	msg := unsubscribeMessage(identity.email, to, c.srv.now())
	sctx, cancel := context.WithTimeout(ctx, linkedSendTimeout)
	defer cancel()
	if identity.linked != "" {
		if _, _, se := c.sendLinked(sctx, identity, []string{to.To}, msg); se != nil {
			return nil, se
		}
		return nil, nil // the linked account's server keeps the copy in its Sent
	}
	_, err = c.srv.submitter.Submit(sctx, c.account, identity.email, []string{to.To}, msg)
	var refused *SubmitRefusal
	switch {
	case errors.As(err, &refused):
		return nil, refusalError(refused)
	case err != nil:
		c.srv.log.Warn("jmap unsubscribe message not sent", "account", accountID(c.account.Mailbox), "error", err.Error())
		return nil, &setError{Type: "serverUnavailable", Description: "The message cannot be sent now; try again later."}
	}
	for _, f := range m.h.Folders() {
		if f.Role != "sent" {
			continue
		}
		added, err := m.h.Append(f.ID, bytes.NewReader(msg), c.srv.now(), store.FlagSeen, nil)
		if err != nil {
			c.srv.log.Error("jmap unsubscribe message sent, not put into Sent", "account", accountID(c.account.Mailbox), "error", err.Error())
			return nil, nil
		}
		return emailID(added.Blob), nil
	}
	return nil, nil
}

// unsubscribeMessage is the short plain message a mailto: asks for.
func unsubscribeMessage(from string, to unsubscribe.Mailto, at time.Time) []byte {
	domain := "mailkern.invalid"
	if _, d, ok := strings.Cut(from, "@"); ok && d != "" {
		domain = d
	}
	var b bytes.Buffer
	b.WriteString("Date: " + at.Format(time.RFC1123Z) + "\r\n")
	b.WriteString("From: " + from + "\r\n")
	b.WriteString("To: " + to.To + "\r\n")
	b.WriteString("Subject: " + mime.QEncoding.Encode("utf-8", to.Subject) + "\r\n")
	b.WriteString("Message-ID: <" + randomHex(16) + "@" + domain + ">\r\n")
	b.WriteString("MIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n")
	qp := quotedprintable.NewWriter(&b)
	_, _ = qp.Write([]byte(strings.ReplaceAll(to.Body, "\n", "\r\n") + "\r\n"))
	_ = qp.Close()
	return b.Bytes()
}
