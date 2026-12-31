// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/ext"
	"github.com/sitepointsystems/mailkern-server/mailserver/mimeparse"
	"github.com/sitepointsystems/mailkern-server/mailserver/sendas"
)

// SendMail, SmartReply and SmartForward ([MS-ASCMD] 2.2.1.17, 2.2.1.20, 2.2.1.19; work item #779). The device sends
// a whole MIME message; it goes out through the Submitter, which in mk-mail is the submission path JMAP and port 587
// use, so the same limits, sender rules, DKIM signing and outbound path apply.
//
//   - Every From and Sender address must be the account's address or one of its aliases, or (M8.2d) From is a mailbox
//     the account may send as (SetSendAs) and Sender is absent or its own; a message without From gets
//     the account's address. The envelope sender is the first From address.
//   - The recipients are the To, Cc and Bcc addresses; Bcc is removed from the message sent and kept in the copy
//     saved in the Sent folder (SaveInSentItems).
//   - SmartReply and SmartForward, unless ReplaceMime is given, add the original's text below the device's, as
//     Exchange does (smartquote.go, #783), except where the device quoted it already.
//   - SmartReply adds In-Reply-To and References when the device left them out, and marks the original answered.
//   - SmartForward, unless ReplaceMime is given, adds the original's attachments to the device's message and marks
//     the original $Forwarded.
//   - A ClientId seen in the last sentWindow for the same mailbox and device is not sent again (status 118).

// Submitter sends a message for an account, from the envelope sender from (the account's address or one of its
// aliases), to the envelope recipients. A *SubmitRefusal says why it was not sent; any other error means it may be
// tried again.
type Submitter interface {
	Submit(ctx context.Context, acc Account, from string, rcpts []string, msg []byte) error
}

// SubmitRefusal is a message not sent: Recipients names the recipients refused, with the reply each had; otherwise
// Code and Reply are the SMTP reply to the whole message.
type SubmitRefusal struct {
	Recipients map[string]string
	Reply      string
	Code       int
	Temporary  bool
}

func (r *SubmitRefusal) Error() string { return "eas: submission refused: " + r.Reply }

// SetSubmitter lets the endpoint send mail. Call it before it serves; without it, sending answers 120.
func (h *Handler) SetSubmitter(s Submitter) { h.submitter = s }

// SendAs answers whether a mailbox may send as the mailbox at an address (M8.2d): acl.Service.SendAs in mk-mail.
type SendAs interface {
	MaySendAs(viewer ext.Mailbox, address string) bool
}

// SetSendAs lets the account send as or on behalf of the mailboxes it may send as. Call it before the endpoint
// serves.
func (h *Handler) SetSendAs(s SendAs) { h.sendAs = s }

// The global statuses of the compose commands ([MS-ASCMD] 2.2.2).
const (
	statusInvalidContent   = "101"
	statusInvalidMIME      = "107"
	statusServerError      = "110"
	statusRetryLater       = "111"
	statusRecipientUnknown = "116"
	statusPreviouslySent   = "118"
	statusNoRecipient      = "119"
	statusSubmissionFailed = "120"
	statusTooLarge         = "122"
	statusItemNotFound     = "150"
)

// Limits and names of sending.
const (
	maxComposeMessage = 25 << 20
	submitTimeout     = 2 * time.Minute
	sentWindow        = 24 * time.Hour
	maxSentRemembered = 10000
	forwardedKeyword  = "$Forwarded"
)

// sentCache remembers the ClientIds of recent sends.
type sentCache struct {
	mu   sync.Mutex
	seen map[string]time.Time
}

func newSentCache() *sentCache { return &sentCache{seen: map[string]time.Time{}} }

// claim records a ClientId and reports false when it was seen within sentWindow.
func (c *sentCache) claim(key string, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if t, ok := c.seen[key]; ok && now.Sub(t) < sentWindow {
		return false
	}
	if len(c.seen) >= maxSentRemembered {
		for k, t := range c.seen {
			if now.Sub(t) >= sentWindow || len(c.seen) >= maxSentRemembered {
				delete(c.seen, k)
			}
		}
	}
	c.seen[key] = now
	return true
}

func (c *sentCache) forget(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.seen, key)
}

// compose answers SendMail, SmartReply and SmartForward. Success is an empty answer.
func (h *Handler) compose(acc Account, req request, in *Node) (*Node, int) {
	root := "ComposeMail:" + req.Cmd
	fail := func(status string) (*Node, int) {
		return E(root, T("ComposeMail:Status", status)), http.StatusOK
	}
	if ok, status := h.provisioned(acc, req); !ok {
		return fail(status)
	}
	if in == nil || in.Name != root {
		return fail(statusInvalidContent)
	}
	mimeNode := in.Child("ComposeMail:Mime")
	if mimeNode == nil {
		return fail(statusInvalidMIME)
	}
	raw := mimeNode.Opaque
	if raw == nil {
		raw = []byte(mimeNode.Text)
	}
	if len(raw) == 0 {
		return fail(statusInvalidMIME)
	}
	if len(raw) > maxComposeMessage {
		return fail(statusTooLarge)
	}
	clientID := in.ChildText("ComposeMail:ClientId")
	if len(clientID) > maxClientID {
		return fail(statusInvalidContent)
	}
	mh, err := h.mailHandle(acc)
	if err != nil {
		return fail(statusServerError)
	}
	var source *mailMsg
	var sourceColl mailColl
	if req.Cmd != "SendMail" {
		src := in.Child("ComposeMail:Source")
		if src == nil {
			return fail(statusInvalidContent)
		}
		sid, colID := src.ChildText("ComposeMail:ItemId"), src.ChildText("ComposeMail:FolderId")
		if long := src.ChildText("ComposeMail:LongId"); long != "" {
			sid, colID = long, ""
		}
		col, uid, ok := parseItemID(sid)
		if !ok || colID != "" && colID != col {
			return fail(statusItemNotFound)
		}
		ids, err := h.folderIDs(acc, req)
		if err != nil {
			return fail(statusServerError)
		}
		coll, m, found := findItem(mh, &hierarchy{IDs: ids}, col, uid)
		if !found {
			return fail(statusItemNotFound)
		}
		if source, err = openMail(mh, m); err != nil {
			return fail(statusServerError)
		}
		defer source.close()
		sourceColl = coll
	}
	key := acc.Mailbox.Tenant + "\x00" + acc.Mailbox.ID + "\x00" + strings.ToLower(req.DeviceID) + "\x00" + clientID
	if clientID != "" && !h.sent.claim(key, h.now()) {
		return fail(statusPreviouslySent)
	}
	status := h.send(req.context(), acc, mh, crlf(raw), source, req.Cmd, in.Child("ComposeMail:ReplaceMime") != nil,
		in.Child("ComposeMail:SaveInSentItems") != nil)
	if status != "" {
		if clientID != "" {
			h.sent.forget(key) // not sent: the device may try again with the same ClientId
		}
		return fail(status)
	}
	if source != nil {
		h.markSource(mh, sourceColl, source.m, req.Cmd)
	}
	h.answeredByMail(acc, raw) // a meeting answer (meeting.go)
	return nil, http.StatusOK
}

// send checks, completes and sends a message, and saves it in the Sent folder when asked. It returns "" when the
// message was sent, else the status to answer.
func (h *Handler) send(ctx context.Context, acc Account, mh ext.Mail, msg []byte, source *mailMsg, cmd string, replaceMime, save bool) string {
	parsed, err := mimeparse.Parse(bytes.NewReader(msg), int64(len(msg)), mimeparse.DefaultLimits())
	if err != nil {
		return statusInvalidMIME
	}
	if parsed.From == nil || len(parsed.From.Addresses) == 0 {
		msg = append([]byte("From: <"+acc.Address+">\r\n"), msg...)
		if parsed, err = mimeparse.Parse(bytes.NewReader(msg), int64(len(msg)), mimeparse.DefaultLimits()); err != nil {
			return statusInvalidMIME
		}
	}
	if len(parsed.From.Addresses) == 0 {
		return statusInvalidMIME
	}
	// package sendas's rule (M8.2d): the account's own addresses, or another mailbox's it may send as, alone in From,
	// with Sender absent (send as) or its own (on behalf of); the envelope sender is then that mailbox's address
	froms, senders, err := sendas.FromHeaders(&parsed.Headers)
	decision, ok := sendas.Decision{}, false
	if err == nil {
		decision, ok = sendas.Decide(froms, senders, acc.owns, func(a string) bool {
			return h.sendAs != nil && h.sendAs.MaySendAs(acc.Mailbox, strings.ToLower(a))
		})
	}
	if !ok {
		h.log.Info("activesync send refused: a sender the mailbox does not own", "account", acc.Address)
		return statusSubmissionFailed
	}
	from := strings.ToLower(parsed.From.Addresses[0].Addr)
	if decision.Delegated() {
		from = decision.Address
	}
	var rcpts []string
	seen := map[string]bool{}
	for _, l := range []*mimeparse.AddressList{parsed.To, parsed.Cc, parsed.Bcc} {
		if l == nil {
			continue
		}
		for _, a := range l.Addresses {
			if k := strings.ToLower(a.Addr); !seen[k] {
				seen[k] = true
				rcpts = append(rcpts, a.Addr)
			}
		}
	}
	if len(rcpts) == 0 {
		return statusNoRecipient
	}
	if source != nil {
		if !replaceMime {
			if msg, err = withOriginal(msg, parsed, source); err != nil {
				return statusInvalidMIME
			}
			if parsed, err = mimeparse.Parse(bytes.NewReader(msg), int64(len(msg)), mimeparse.DefaultLimits()); err != nil {
				return statusInvalidMIME
			}
		}
		switch {
		case cmd == "SmartReply":
			msg = withReplyHeaders(msg, parsed, source)
		case cmd == "SmartForward" && !replaceMime:
			if msg, err = withAttachments(msg, parsed, source); err != nil {
				return statusInvalidMIME
			}
		}
		if parsed, err = mimeparse.Parse(bytes.NewReader(msg), int64(len(msg)), mimeparse.DefaultLimits()); err != nil {
			return statusInvalidMIME
		}
	}
	if len(msg) > maxComposeMessage {
		return statusTooLarge
	}
	if h.submitter == nil {
		return statusSubmissionFailed
	}
	out := withoutField(msg, parsed, "Bcc")
	ctx, cancel := context.WithTimeout(ctx, submitTimeout)
	defer cancel()
	err = h.submitter.Submit(ctx, acc, from, rcpts, out)
	var refused *SubmitRefusal
	switch {
	case errors.As(err, &refused):
		h.log.Info("activesync send refused", "account", acc.Address, "tenant", acc.Tenant, "code", refused.Code, "recipients_refused", len(refused.Recipients))
		switch {
		case len(refused.Recipients) > 0:
			return statusRecipientUnknown
		case refused.Code == 552:
			return statusTooLarge
		case refused.Temporary:
			return statusRetryLater
		}
		return statusSubmissionFailed
	case err != nil:
		h.log.Warn("activesync send failed", "account", acc.Address, "tenant", acc.Tenant, "error", err.Error())
		return statusRetryLater
	}
	h.log.Info("activesync message sent", "account", acc.Address, "tenant", acc.Tenant, "command", cmd, "recipients", len(rcpts))
	if save {
		h.saveSent(acc, mh, msg)
	}
	return ""
}

// saveSent appends the message, Bcc included, to the Sent folder, read. A failure is logged: the message is sent.
func (h *Handler) saveSent(acc Account, mh ext.Mail, msg []byte) {
	for _, f := range mh.Folders() {
		if f.Role == "sent" {
			if _, err := mh.Append(f.ID, bytes.NewReader(msg), h.now(), ext.FlagSeen, nil); err != nil {
				h.log.Warn("activesync sent message could not be saved", "account", acc.Address, "error", err.Error())
			}
			return
		}
	}
}

// markSource marks the original of a reply answered and of a forward $Forwarded.
func (h *Handler) markSource(mh ext.Mail, coll mailColl, m ext.Message, cmd string) {
	flags, kw := m.Flags, slices.Clone(m.Keywords)
	if cmd == "SmartReply" {
		flags |= ext.FlagAnswered
	} else if !slices.Contains(kw, forwardedKeyword) {
		kw = append(kw, forwardedKeyword)
	}
	if _, err := mh.SetFlags(coll.key, m.UID, flags, kw); err != nil {
		h.log.Info("activesync original could not be marked", "error", err.Error())
	}
}

// crlf makes every line end CRLF.
func crlf(b []byte) []byte {
	if !bytes.Contains(b, []byte("\n")) || bytes.Count(b, []byte("\r\n")) == bytes.Count(b, []byte("\n")) {
		return b
	}
	b = bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n"))
	return bytes.ReplaceAll(b, []byte("\n"), []byte("\r\n"))
}

// fieldBytes is the raw text of every top-level field of that name.
func fieldBytes(msg []byte, parsed *mimeparse.Message, name string) [][]byte {
	var out [][]byte
	for _, f := range parsed.Fields {
		if strings.EqualFold(f.Name, name) && f.Range.End <= int64(len(msg)) && f.Range.Start <= f.Range.End {
			out = append(out, msg[f.Range.Start:f.Range.End])
		}
	}
	return out
}

// withoutField is the message with every top-level field of that name removed.
func withoutField(msg []byte, parsed *mimeparse.Message, name string) []byte {
	var out bytes.Buffer
	last := int64(0)
	for _, f := range parsed.Fields {
		if !strings.EqualFold(f.Name, name) || f.Range.Start < last || f.Range.End > int64(len(msg)) {
			continue
		}
		out.Write(msg[last:f.Range.Start])
		last = f.Range.End
	}
	if last == 0 {
		return msg
	}
	out.Write(msg[last:])
	return out.Bytes()
}

// withReplyHeaders adds In-Reply-To and References for the original when the message has neither.
func withReplyHeaders(msg []byte, parsed *mimeparse.Message, source *mailMsg) []byte {
	if parsed.InReplyTo != nil || len(fieldBytes(msg, parsed, "References")) > 0 || source.msg == nil ||
		source.msg.MessageID == nil || !source.msg.MessageID.Valid {
		return msg
	}
	id := "<" + source.msg.MessageID.ID + ">"
	refs := strings.TrimSpace(source.header("References"))
	if refs != "" {
		refs += " "
	}
	refs += id
	if len(refs) > 900 {
		refs = id
	}
	return append([]byte("In-Reply-To: "+id+"\r\nReferences: "+refs+"\r\n"), msg...)
}

// withAttachments is the device's message with the original's attachments added: a multipart/mixed whose first part
// is the device's body, under the device's header without its content fields.
func withAttachments(msg []byte, parsed *mimeparse.Message, source *mailMsg) ([]byte, error) {
	source.walk()
	if len(source.atts) == 0 {
		return msg, nil
	}
	top := parsed.Parts[0]
	if top.Body.End > int64(len(msg)) || top.Body.Start > top.Body.End {
		return nil, errors.New("eas: the message's body is out of range")
	}
	boundary := "=_mk_" + randomHex(12)
	var b bytes.Buffer
	content := map[string]bool{"content-type": true, "content-transfer-encoding": true, "mime-version": true, "content-disposition": true}
	for _, f := range parsed.Fields {
		if !content[strings.ToLower(f.Name)] {
			b.Write(msg[f.Range.Start:f.Range.End])
		}
	}
	b.WriteString("MIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=\"" + boundary + "\"\r\n\r\n")
	b.WriteString("--" + boundary + "\r\n")
	for _, name := range []string{"Content-Type", "Content-Transfer-Encoding", "Content-Disposition"} {
		for _, fb := range fieldBytes(msg, parsed, name) {
			b.Write(fb)
		}
	}
	b.WriteString("\r\n")
	b.Write(msg[top.Body.Start:top.Body.End])
	for _, idx := range source.atts {
		pt := source.msg.Parts[idx]
		part := make([]byte, pt.Body.End-pt.Header.Start)
		if n, _ := source.ra.ReadAt(part, pt.Header.Start); n != len(part) {
			return nil, errors.New("eas: the original could not be read")
		}
		b.WriteString("\r\n--" + boundary + "\r\n")
		b.Write(part)
	}
	b.WriteString("\r\n--" + boundary + "--\r\n")
	return b.Bytes(), nil
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
