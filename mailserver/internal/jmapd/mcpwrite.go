// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"net/mail"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Writing mail over MCP (work item #2269): draft, reply, send, mark, move and move to Trash.
//
//   - Sending and moving to Trash happen in two calls, as on the control plane's MCP: without confirm_token a call
//     changes nothing and answers a preview and a token; with the token it does exactly what the preview said. A token
//     is one mailbox's, works once, and ends after mcpConfirmTime or when what it previewed has changed. Trash too,
//     because the tenant's retention empties it.
//   - What is sent is always a draft, and an Email never changes, so its id stands for its content.
//   - A draft is written and sent as the mailbox's own address or an alias only: not as a linked account, nor as a
//     mailbox it may send as, which are other mailboxes.
//   - Nothing is deleted for good, and mail_messages_move does not go around the Trash tool.

const (
	mcpMaxIDs        = 50  // messages one call changes
	mcpMaxRecipients = 100 // To, Cc and Bcc of one draft together
	mcpMaxSubject    = 500 // characters
	mcpMaxName       = 200 // characters of an address's name
	mcpMaxReferences = 20
	mcpConfirmTime   = 10 * time.Minute
	mcpConfirmsKept  = 20 // open tokens of one mailbox; the oldest goes
	mcpConfirmBoxes  = 10000
)

var (
	errMCPNoMessages = &methodError{Type: "not_found", Description: "This mailbox has no message with one of these ids; nothing was changed."}
	errMCPNoRole     = &methodError{Type: "not_found", Description: "This mailbox has no folder with the role this needs (drafts or trash)."}
	errMCPNotChanged = &methodError{Type: "unavailable", Description: "The change failed, or was made only in part; look at the messages before you try again."}
	errMCPFull       = &methodError{Type: "over_quota", Description: "The mailbox is full."}
	errMCPConfirm    = &methodError{Type: "confirmation_invalid", Description: "Nothing was done: this confirm_token was used, has expired or was made for something else, or what it previewed has changed. Call again without it for a new preview."}
)

// ---- The confirmation tokens ----

type mcpConfirm struct {
	token, digest [sha256.Size]byte
	expires       time.Time
}

// mcpConfirms are the open tokens by mailbox, in memory: a restart ends them, and the assistant previews again.
type mcpConfirms struct {
	mu   sync.Mutex
	open map[store.Mailbox][]mcpConfirm
}

func (t *mcpConfirms) issue(mb store.Mailbox, digest [sha256.Size]byte, now time.Time) (string, time.Time) {
	token, expires := randomHex(16), now.Add(mcpConfirmTime)
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.open == nil {
		t.open = map[store.Mailbox][]mcpConfirm{}
	}
	if _, there := t.open[mb]; !there && len(t.open) >= mcpConfirmBoxes {
		for k, list := range t.open {
			if !now.Before(list[len(list)-1].expires) {
				delete(t.open, k)
			}
		}
		for k := range t.open {
			if len(t.open) < mcpConfirmBoxes {
				break
			}
			delete(t.open, k) // that mailbox previews again
		}
	}
	list := append(t.open[mb], mcpConfirm{sha256.Sum256([]byte(token)), digest, expires})
	t.open[mb] = slices.Clone(list[max(0, len(list)-mcpConfirmsKept):])
	return token, expires
}

// use takes the mailbox's token, whatever comes of it, and says whether it confirms digest.
func (t *mcpConfirms) use(mb store.Mailbox, token string, digest [sha256.Size]byte, now time.Time) bool {
	sum := sha256.Sum256([]byte(token))
	t.mu.Lock()
	defer t.mu.Unlock()
	list := t.open[mb]
	i := slices.IndexFunc(list, func(c mcpConfirm) bool { return subtle.ConstantTimeCompare(c.token[:], sum[:]) == 1 })
	if i < 0 {
		return false
	}
	found := list[i]
	if list = slices.Delete(list, i, i+1); len(list) == 0 {
		delete(t.open, mb)
	} else {
		t.open[mb] = list
	}
	return now.Before(found.expires) && subtle.ConstantTimeCompare(found.digest[:], digest[:]) == 1
}

// confirmed uses the token given for preview. Without one, or with a wrong one, the call ends with answer or e.
func (c *mcpCall) confirmed(action string, preview any, token *string) (ok bool, answer any, e *methodError) {
	text, err := plainJSON([]any{action, preview})
	if err != nil {
		return false, nil, errMCPUnreadable
	}
	digest := sha256.Sum256([]byte(text))
	if token != nil {
		if !c.srv.mcpConfirms.use(c.account.Mailbox, *token, digest, c.srv.now()) {
			return false, nil, errMCPConfirm
		}
		return true, nil, nil
	}
	t, expires := c.srv.mcpConfirms.issue(c.account.Mailbox, digest, c.srv.now())
	return false, map[string]any{
		"done": false, "preview": preview, "confirm_token": t, "expires_at": expires.UTC().Format(time.RFC3339),
		"next": "Nothing has been done yet. Show the preview to the person; only after their yes, call this tool again with the same arguments and confirm_token.",
	}, nil
}

// ---- Shared by the tools ----

// messages are the messages with these ids, each once; an id that is not there ends the call.
func (c *mcpCall) messages(ids []string, properties ...string) ([]mcpEmail, *methodError) {
	if len(ids) < 1 || len(ids) > mcpMaxIDs {
		return nil, invalidArguments("ids holds 1 to " + strconv.Itoa(mcpMaxIDs) + " message ids.")
	}
	var once []string
	for _, id := range ids {
		if blobOf(id) == "" {
			return nil, errMCPNoMessages
		}
		if !slices.Contains(once, id) {
			once = append(once, id)
		}
	}
	list, e := c.emails(once, false, properties...)
	if e != nil {
		return nil, e
	}
	if len(list) != len(once) {
		return nil, errMCPNoMessages
	}
	return list, nil
}

// update makes the same change to every message of the list.
func (c *mcpCall) update(list []mcpEmail, patch map[string]any) *methodError {
	changes := make(map[string]any, len(list))
	for _, m := range list {
		changes[m.ID] = patch
	}
	var got struct {
		NotUpdated map[string]setError `json:"notUpdated"`
	}
	if e := c.jmap("Email/set", map[string]any{"update": changes}, &got); e != nil || len(got.NotUpdated) > 0 {
		return errMCPNotChanged
	}
	return nil
}

// folderWithRole is the id of the mailbox's folder with that role, "" for none.
func folderWithRole(list []mcpFolder, role string) string {
	for _, f := range list {
		if f.Role != nil && *f.Role == role {
			return f.ID
		}
	}
	return ""
}

// inTrash says whether a folder is Trash or below it.
func inTrash(list []mcpFolder, id string) bool {
	trash := folderWithRole(list, "trash")
	for range list { // no further up than there are folders
		if id == trash {
			return trash != ""
		}
		i := slices.IndexFunc(list, func(f mcpFolder) bool { return f.ID == id })
		if i < 0 || list[i].ParentID == nil {
			return false
		}
		id = *list[i].ParentID
	}
	return false
}

func idsOf(list []mcpEmail) []string {
	out := make([]string, len(list))
	for i, m := range list {
		out[i] = m.ID
	}
	return out
}

// ---- Drafts ----

// sender is the From of a draft: the address given, or the mailbox's own, with the name set for it.
func (c *mcpCall) sender(address string) (mcpAddress, *methodError) {
	if address == "" {
		address = c.account.Address
	}
	for _, i := range c.account.identities() {
		if strings.EqualFold(i.email, address) {
			from := mcpAddress{Email: i.email}
			set, _ := c.srv.loadIdentities(c.account.Mailbox)
			if name := set[i.id].Name; name != "" {
				from.Name = &name
			}
			return from, nil
		}
	}
	return mcpAddress{}, invalidArguments("from must be the mailbox's own address or one of its aliases.")
}

func tooManyRecipients() *methodError {
	return invalidArguments("A message over MCP goes to at most " + strconv.Itoa(mcpMaxRecipients) + " recipients.")
}

func mcpRecipients(field string, given []string) ([]mcpAddress, *methodError) {
	if len(given) > mcpMaxRecipients {
		return nil, tooManyRecipients()
	}
	out := make([]mcpAddress, 0, len(given))
	for _, s := range given {
		var a *mail.Address
		var err error
		if len(s) <= 1000 {
			a, err = mail.ParseAddress(s)
		}
		if a == nil || err != nil || !validEmail(a.Address) {
			return nil, invalidArguments("Each item of " + field + " is one address, such as ann@example.com or Ann <ann@example.com>.")
		}
		to := mcpAddress{Email: a.Address}
		if name, _ := firstRunes(a.Name, mcpMaxName); name != "" {
			to.Name = &name
		}
		out = append(out, to)
	}
	return out, nil
}

type mcpDraft struct {
	from                  mcpAddress
	to, cc, bcc           []mcpAddress
	subject, text         string
	inReplyTo, references []string
}

// saveDraft puts a draft into the Drafts folder and answers it as the tools do.
func (c *mcpCall) saveDraft(d mcpDraft) (any, *methodError) {
	if len(d.to)+len(d.cc)+len(d.bcc) > mcpMaxRecipients {
		return nil, tooManyRecipients()
	}
	folders, e := c.folders()
	if e != nil {
		return nil, e
	}
	drafts := folderWithRole(folders, "drafts")
	if drafts == "" {
		return nil, errMCPNoRole
	}
	obj := map[string]any{
		"mailboxIds": map[string]bool{drafts: true}, "keywords": map[string]bool{"$draft": true, "$seen": true},
		"from": []mcpAddress{d.from}, "subject": d.subject,
		"textBody": []map[string]any{{"partId": "1", "type": "text/plain"}}, "bodyValues": map[string]any{"1": map[string]any{"value": d.text}},
	}
	for name, list := range map[string][]mcpAddress{"to": d.to, "cc": d.cc, "bcc": d.bcc} {
		if len(list) > 0 {
			obj[name] = list
		}
	}
	for name, list := range map[string][]string{"inReplyTo": d.inReplyTo, "references": d.references} {
		if len(list) > 0 {
			obj[name] = list
		}
	}
	var got struct {
		Created    map[string]mcpEmail `json:"created"`
		NotCreated map[string]setError `json:"notCreated"`
	}
	if e := c.jmap("Email/set", map[string]any{"create": map[string]any{"d": obj}}, &got); e != nil {
		return nil, errMCPNotChanged
	}
	made, ok := got.Created["d"]
	if !ok {
		switch se := got.NotCreated["d"]; se.Type {
		case "overQuota":
			return nil, errMCPFull
		case "invalidProperties", "tooLarge":
			return nil, invalidArguments(se.Description) // the message builder's own words about the values given
		}
		return nil, errMCPNotChanged
	}
	return map[string]any{
		"id": made.ID, "folder_id": drafts, "from": d.from, "to": mcpAddresses(d.to), "cc": mcpAddresses(d.cc), "bcc": mcpAddresses(d.bcc),
		"subject": d.subject, "sent": false,
	}, nil
}

func mcpDraftCreate(c *mcpCall, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		To      []string `json:"to"`
		Cc      []string `json:"cc"`
		Bcc     []string `json:"bcc"`
		Subject string   `json:"subject"`
		Text    string   `json:"text"`
		From    string   `json:"from"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	if _, long := firstRunes(a.Subject, mcpMaxSubject); long {
		return nil, invalidArguments("subject is at most " + strconv.Itoa(mcpMaxSubject) + " characters.")
	}
	d := mcpDraft{subject: a.Subject, text: a.Text}
	var e *methodError
	if d.from, e = c.sender(a.From); e != nil {
		return nil, e
	}
	if d.to, e = mcpRecipients("to", a.To); e != nil {
		return nil, e
	}
	if d.cc, e = mcpRecipients("cc", a.Cc); e != nil {
		return nil, e
	}
	if d.bcc, e = mcpRecipients("bcc", a.Bcc); e != nil {
		return nil, e
	}
	return c.saveDraft(d)
}

func mcpReply(c *mcpCall, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		ID    string `json:"id"`
		Text  string `json:"text"`
		All   bool   `json:"all"`
		Quote *bool  `json:"quote"`
		From  string `json:"from"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	if a.ID == "" {
		return nil, invalidArguments("id is required.")
	}
	m, e := c.message(a.ID, "keywords", "receivedAt", "sentAt", "messageId", "references", "from", "to", "cc", "replyTo", "subject", "textBody", "bodyValues")
	if e != nil {
		return nil, e
	}
	if m.Keywords["$draft"] {
		return nil, invalidArguments("This message is a draft; a reply is to a message received or sent.")
	}
	own := c.account.owns
	d := mcpDraft{}
	if a.From == "" { // as the address it was written to
		for _, x := range slices.Concat(m.From, m.To, m.Cc) {
			if own(x.Email) {
				a.From = x.Email
				break
			}
		}
	}
	if d.from, e = c.sender(a.From); e != nil {
		return nil, e
	}

	seen := map[string]bool{}
	add := func(into *[]mcpAddress, list []mcpAddress, ownToo bool) {
		for _, x := range list {
			k := strings.ToLower(x.Email)
			if seen[k] || !validEmail(x.Email) || own(x.Email) && !ownToo {
				continue
			}
			seen[k] = true
			if x.Name != nil {
				name, _ := firstRunes(*x.Name, mcpMaxName)
				x.Name = &name
			}
			*into = append(*into, x)
		}
	}
	switch {
	case len(m.From) > 0 && own(m.From[0].Email): // one's own message: to whom it went
		add(&d.to, m.To, true)
	case len(m.ReplyTo) > 0:
		add(&d.to, m.ReplyTo, true)
	default:
		add(&d.to, m.From, true)
	}
	if a.All {
		add(&d.to, m.To, false)
		add(&d.cc, m.Cc, false)
	}
	if len(d.to) == 0 {
		return nil, &methodError{Type: "no_recipient", Description: "This message names no valid address to reply to; write a new draft instead."}
	}

	subject := ""
	if m.Subject != nil {
		subject = strings.TrimSpace(*m.Subject)
	}
	if len(subject) < 3 || !strings.EqualFold(subject[:3], "re:") {
		subject = strings.TrimSpace("Re: " + subject)
	}
	d.subject, _ = firstRunes(subject, mcpMaxSubject)

	if len(m.MessageID) > 0 && validMessageID(m.MessageID[0]) {
		d.inReplyTo = m.MessageID[:1]
		for _, id := range m.References {
			if validMessageID(id) && id != m.MessageID[0] {
				d.references = append(d.references, id)
			}
		}
		if n := len(d.references); n >= mcpMaxReferences { // the thread's first, and the latest
			d.references = slices.Concat(d.references[:1], d.references[n-mcpMaxReferences+2:])
		}
		d.references = append(d.references, m.MessageID[0])
	}

	d.text = a.Text
	if a.Quote == nil || *a.Quote {
		d.text = strings.TrimRight(a.Text, "\r\n") + "\n\n" + m.quoted()
	}
	return c.saveDraft(d)
}

// quoted is the message's text as a reply quotes it.
func (m *mcpEmail) quoted() string {
	at := m.ReceivedAt
	if m.SentAt != nil {
		at = *m.SentAt
	}
	if t, err := time.Parse(time.RFC3339, at); err == nil {
		at = t.Format("2006-01-02 15:04 -0700")
	}
	who := "the sender"
	if len(m.From) > 0 {
		who = m.From[0].Email
		if n := m.From[0].Name; n != nil && strings.TrimSpace(*n) != "" {
			name, _ := firstRunes(strings.Join(strings.Fields(*n), " "), mcpMaxName)
			who = name + " <" + who + ">"
		}
	}
	text, cut := m.text(mcpTextDefault)
	if cut {
		text += "\n[...]"
	}
	var b strings.Builder
	b.WriteString("On " + at + ", " + who + " wrote:\n")
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		if strings.HasPrefix(line, ">") {
			b.WriteString(">" + line + "\n")
		} else {
			b.WriteString(strings.TrimRight("> "+line, " ") + "\n")
		}
	}
	return b.String()
}

// ---- Sending ----

func mcpSend(c *mcpCall, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		ID           string  `json:"id"`
		ConfirmToken *string `json:"confirm_token"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	if a.ID == "" {
		return nil, invalidArguments("id is required.")
	}
	m, e := c.message(a.ID, "keywords", "from", "to", "cc", "bcc", "replyTo", "inReplyTo", "subject", "textBody", "attachments", "bodyValues")
	if e != nil {
		return nil, e
	}
	if !m.Keywords["$draft"] {
		return nil, &methodError{Type: "not_a_draft", Description: "Only a draft can be sent, and this message is none; it may have been sent already."}
	}
	identity := ""
	if len(m.From) == 1 {
		for _, i := range c.account.identities() {
			if strings.EqualFold(i.email, m.From[0].Email) {
				identity = i.id
				break
			}
		}
	}
	if identity == "" {
		return nil, &methodError{Type: "wrong_sender", Description: "This draft's From is not the mailbox's own address or alias, so it cannot be sent here."}
	}
	switch n := len(m.To) + len(m.Cc) + len(m.Bcc); {
	case n == 0:
		return nil, &methodError{Type: "no_recipient", Description: "This draft has no recipients."}
	case n > mcpMaxRecipients: // the preview must name them all
		return nil, tooManyRecipients()
	}
	text, truncated := m.text(mcpTextMax)
	ok, answer, e := c.confirmed("send", map[string]any{
		"id": m.ID, "from": mcpAddresses(m.From), "to": mcpAddresses(m.To), "cc": mcpAddresses(m.Cc), "bcc": mcpAddresses(m.Bcc), "reply_to": mcpAddresses(m.ReplyTo),
		"subject": m.Subject, "text": text, "text_truncated": truncated, "attachments": m.files(), "attachment_count": len(m.Attachments),
	}, a.ConfirmToken)
	if !ok {
		return answer, e
	}

	var got struct {
		Created    map[string]json.RawMessage `json:"created"`
		NotCreated map[string]setError        `json:"notCreated"`
	}
	if e := c.jmap("EmailSubmission/set", map[string]any{"create": map[string]any{"s": map[string]any{"identityId": identity, "emailId": m.ID}}}, &got); e != nil {
		return nil, mcpNotSent("")
	}
	if _, sent := got.Created["s"]; !sent {
		return nil, mcpNotSent(got.NotCreated["s"].Type)
	}

	// It is sent: whatever fails from here on must not read as a message that was not.
	patch := map[string]any{"keywords/$draft": nil, "keywords/$seen": true}
	filed := false
	if folders, e := c.folders(); e == nil {
		if id := folderWithRole(folders, "sent"); id != "" {
			patch["mailboxIds"], filed = map[string]bool{id: true}, true
		}
	}
	if c.update([]mcpEmail{*m}, patch) != nil {
		filed = false
	}
	c.markAnswered(m)
	return map[string]any{"done": true, "sent": true, "id": m.ID, "in_sent_folder": filed}, nil
}

// mcpNotSent is a fixed text for why a message was not sent: the sending path's own reply is not passed on.
func mcpNotSent(why string) *methodError {
	switch why {
	case "invalidRecipients", "tooManyRecipients":
		return &methodError{Type: "recipients_refused", Description: "Not sent: the recipients were refused. The draft is kept; check its addresses."}
	case "tooLarge":
		return &methodError{Type: "too_large", Description: "Not sent: the message is too large. The draft is kept."}
	case "forbiddenToSend", "forbiddenFrom", "forbiddenMailFrom", "invalidEmail", "noRecipients":
		return &methodError{Type: "refused", Description: "Not sent: this message was refused. The draft is kept; sending it from the webmail shows the reason."}
	}
	return &methodError{Type: "unavailable", Description: "Not sent: sending is not available now. The draft is kept; try again later."}
}

// markAnswered marks the message a sent reply answers. The mail is out already, so a failure changes nothing.
func (c *mcpCall) markAnswered(m *mcpEmail) {
	if len(m.InReplyTo) == 0 {
		return
	}
	var found struct {
		IDs []string `json:"ids"`
	}
	if c.jmap("Email/query", map[string]any{"filter": map[string]any{"header": []string{"Message-ID", m.InReplyTo[0]}}, "limit": 10}, &found) != nil || len(found.IDs) == 0 {
		return
	}
	list, e := c.emails(found.IDs, false, "messageId")
	if e != nil {
		return
	}
	// the query finds the id inside longer ones too
	list = slices.DeleteFunc(list, func(x mcpEmail) bool { return !slices.Contains(x.MessageID, m.InReplyTo[0]) })
	if len(list) > 0 {
		_ = c.update(list, map[string]any{"keywords/$answered": true})
	}
}

// ---- Marking, moving, Trash ----

func mcpMark(c *mcpCall, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		IDs     []string `json:"ids"`
		Flagged *bool    `json:"flagged"`
		Unread  *bool    `json:"unread"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	if a.Flagged == nil && a.Unread == nil {
		return nil, invalidArguments("Give flagged, unread or both.")
	}
	list, e := c.messages(a.IDs, "keywords")
	if e != nil {
		return nil, e
	}
	patch := map[string]any{}
	set := func(keyword string, on bool) {
		patch["keywords/"+keyword] = nil
		if on {
			patch["keywords/"+keyword] = true
		}
	}
	if a.Flagged != nil {
		set("$flagged", *a.Flagged)
	}
	if a.Unread != nil {
		set("$seen", !*a.Unread)
	}
	if e := c.update(list, patch); e != nil {
		return nil, e
	}
	return map[string]any{"done": true, "ids": idsOf(list)}, nil
}

func mcpMove(c *mcpCall, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		IDs    []string `json:"ids"`
		Folder string   `json:"folder"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	if a.Folder == "" {
		return nil, invalidArguments("folder is required.")
	}
	folders, e := c.folders()
	if e != nil {
		return nil, e
	}
	to, ok := findFolder(folders, a.Folder)
	if !ok {
		return nil, errMCPNoFolder
	}
	if inTrash(folders, to) {
		return nil, invalidArguments("Use mail_messages_trash to move messages to Trash.")
	}
	list, e := c.messages(a.IDs, "mailboxIds")
	if e != nil {
		return nil, e
	}
	if e := c.update(list, map[string]any{"mailboxIds": map[string]bool{to: true}}); e != nil {
		return nil, e
	}
	return map[string]any{"done": true, "ids": idsOf(list), "folder_id": to}, nil
}

func mcpTrash(c *mcpCall, args map[string]json.RawMessage) (any, *methodError) {
	var a struct {
		IDs          []string `json:"ids"`
		ConfirmToken *string  `json:"confirm_token"`
	}
	if e := decodeArgs(args, &a); e != nil {
		return nil, e
	}
	folders, e := c.folders()
	if e != nil {
		return nil, e
	}
	trash := folderWithRole(folders, "trash")
	if trash == "" {
		return nil, errMCPNoRole
	}
	list, e := c.messages(a.IDs, "mailboxIds", "from", "subject", "receivedAt")
	if e != nil {
		return nil, e
	}
	shown := make([]map[string]any, len(list))
	for i := range list {
		m := &list[i]
		shown[i] = map[string]any{"id": m.ID, "from": mcpAddresses(m.From), "subject": m.Subject, "received_at": m.ReceivedAt, "folder_id": m.folder()}
	}
	ok, answer, e := c.confirmed("trash", map[string]any{"messages": shown, "to_folder_id": trash}, a.ConfirmToken)
	if !ok {
		return answer, e
	}
	if e := c.update(list, map[string]any{"mailboxIds": map[string]bool{trash: true}}); e != nil {
		return nil, e
	}
	return map[string]any{"done": true, "ids": idsOf(list), "folder_id": trash}, nil
}
