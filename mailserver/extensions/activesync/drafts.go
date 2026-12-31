// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"bytes"
	"encoding/base64"
	"mime"
	"strconv"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/ext"
	"github.com/sitepointsystems/mailkern-server/mailserver/mimeparse"
)

// Drafts sync (16.0 and 16.1, [MS-ASEMAIL] 2.2.2.34 and 3.1.5.3; work item #779). A 16.x device adds a draft to the
// Drafts folder with Sync Add, giving its recipients, subject, importance, body and new attachments; the draft is made
// a MIME message in the IMAP Drafts folder, marked \Draft and \Seen, so every other client sees it. A draft changed on
// the device (a Sync Change with a body) is made again: an IMAP message cannot change, so the new draft gets a new
// UID, and the device is told on its next Sync that the old one is gone and the new one is there. Email2:Send sends
// the draft through the submission path (compose.go) and files it in the Sent folder.

// Limits of a draft.
const (
	maxDraftAttachments = 50
	maxHeaderValue      = 8 << 10
)

// draft is what a draft message is made of.
type draft struct {
	to, cc, bcc, subject string
	importance           string // "0", "1" or "2"
	html                 bool
	body                 string
	inReplyTo, refs      string
	keep                 [][]byte // attachments of the draft before, raw: header, blank line, body
	add                  []newAttachment
}

type newAttachment struct {
	clientID, name, ctype, cid string
	inline                     bool
	content                    []byte
}

// headerSafe is a header value of one line.
func headerSafe(s string) string {
	s = clean(strings.NewReplacer("\r", " ", "\n", " ").Replace(s))
	if len(s) > maxHeaderValue {
		s = s[:maxHeaderValue]
	}
	return strings.TrimSpace(s)
}

// encodeAddresses rewrites an address list the device wrote, its display names RFC 2047 encoded where they are not
// ASCII; a list that does not parse is kept as it is when it is ASCII and dropped otherwise.
func encodeAddresses(s string) string {
	s = headerSafe(s)
	if s == "" {
		return ""
	}
	field := "To: " + s + "\r\n"
	h, _, err := mimeparse.ParseHeaders(strings.NewReader(field), mimeparse.Range{End: int64(len(field))}, mimeparse.DefaultLimits())
	if err != nil || h.To == nil || h.To.Malformed {
		if isASCII(s) {
			return s
		}
		return ""
	}
	var parts []string
	for _, a := range h.To.Addresses {
		name := ""
		if a.Name != nil {
			name = strings.TrimSpace(a.Name.Decoded)
		}
		switch {
		case name == "":
			parts = append(parts, "<"+a.Addr+">")
		case isASCII(name):
			parts = append(parts, `"`+strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(name)+`" <`+a.Addr+`>`)
		default:
			parts = append(parts, mime.QEncoding.Encode("utf-8", name)+" <"+a.Addr+">")
		}
	}
	return strings.Join(parts, ", ")
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

// base64Lines is data in base64, in lines of 76 characters.
func base64Lines(data []byte) string {
	enc := base64.StdEncoding.EncodeToString(data)
	var b strings.Builder
	for len(enc) > 76 {
		b.WriteString(enc[:76])
		b.WriteString("\r\n")
		enc = enc[76:]
	}
	b.WriteString(enc)
	b.WriteString("\r\n")
	return b.String()
}

// build writes the draft as a MIME message from the account's address.
func (d draft) build(from string, now time.Time) []byte {
	var b bytes.Buffer
	w := func(name, v string) {
		if v != "" {
			b.WriteString(name + ": " + v + "\r\n")
		}
	}
	w("From", "<"+from+">")
	w("To", encodeAddresses(d.to))
	w("Cc", encodeAddresses(d.cc))
	w("Bcc", encodeAddresses(d.bcc))
	if subj := headerSafe(d.subject); subj != "" {
		w("Subject", mime.QEncoding.Encode("utf-8", subj))
	}
	w("Date", now.Format(time.RFC1123Z))
	domain := from[strings.LastIndexByte(from, '@')+1:]
	w("Message-ID", "<"+randomHex(16)+"@"+domain+">")
	w("In-Reply-To", headerSafe(d.inReplyTo))
	w("References", headerSafe(d.refs))
	switch d.importance {
	case "2":
		w("Importance", "high")
	case "0":
		w("Importance", "low")
	}
	w("MIME-Version", "1.0")
	ctype := "text/plain"
	if d.html {
		ctype = "text/html"
	}
	bodyPart := "Content-Type: " + ctype + "; charset=utf-8\r\nContent-Transfer-Encoding: base64\r\n\r\n" + base64Lines([]byte(d.body))
	if len(d.keep) == 0 && len(d.add) == 0 {
		b.WriteString(bodyPart[:strings.Index(bodyPart, "\r\n\r\n")+2])
		b.WriteString("\r\n")
		b.WriteString(bodyPart[strings.Index(bodyPart, "\r\n\r\n")+4:])
		return b.Bytes()
	}
	boundary := "=_mk_" + randomHex(12)
	b.WriteString("Content-Type: multipart/mixed; boundary=\"" + boundary + "\"\r\n\r\n")
	b.WriteString("--" + boundary + "\r\n" + bodyPart)
	for _, raw := range d.keep {
		b.WriteString("--" + boundary + "\r\n")
		b.Write(raw)
		if !bytes.HasSuffix(raw, []byte("\r\n")) {
			b.WriteString("\r\n")
		}
	}
	for _, a := range d.add {
		ct := a.ctype
		if ct == "" || strings.ContainsAny(ct, "\r\n;\"") {
			ct = "application/octet-stream"
		}
		disp := "attachment"
		if a.inline {
			disp = "inline"
		}
		// an ASCII name is left unencoded by QEncoding, so a quote or a backslash would end or escape the quoted value
		name := mime.QEncoding.Encode("utf-8", strings.NewReplacer(`"`, "", `\`, "").Replace(headerSafe(a.name)))
		b.WriteString("--" + boundary + "\r\n")
		b.WriteString("Content-Type: " + ct + "; name=\"" + name + "\"\r\n")
		b.WriteString("Content-Disposition: " + disp + "; filename=\"" + name + "\"\r\n")
		if cid := headerSafe(a.cid); cid != "" && !strings.ContainsAny(cid, "<>") {
			b.WriteString("Content-ID: <" + cid + ">\r\n")
		}
		b.WriteString("Content-Transfer-Encoding: base64\r\n\r\n")
		b.WriteString(base64Lines(a.content))
	}
	b.WriteString("--" + boundary + "--\r\n")
	return b.Bytes()
}

// readDraft fills a draft from a Sync ApplicationData: only what it carries changes.
func (d *draft) read(data *Node) (deleted []string, status string) {
	set := func(name string, dst *string) {
		if n := data.Child(name); n != nil {
			*dst = n.Text
		}
	}
	set("Email:To", &d.to)
	set("Email:Cc", &d.cc)
	set("Email2:Bcc", &d.bcc)
	set("Email:Subject", &d.subject)
	if imp := data.ChildText("Email:Importance"); imp == "0" || imp == "1" || imp == "2" {
		d.importance = imp
	}
	if body := data.Child("AirSyncBase:Body"); body != nil {
		switch body.ChildText("AirSyncBase:Type") {
		case "2":
			d.html = true
		case "1", "":
			d.html = false
		default:
			return nil, syncConvert // RTF and MIME drafts are not made
		}
		d.body = body.ChildText("AirSyncBase:Data")
	}
	if atts := data.Child("AirSyncBase:Attachments"); atts != nil {
		for _, c := range atts.Children {
			switch c.Name {
			case "AirSyncBase:Add":
				if len(d.add) >= maxDraftAttachments {
					return nil, syncConvert
				}
				content := c.Child("AirSyncBase:Content")
				a := newAttachment{clientID: c.ChildText("AirSyncBase:ClientId"), name: c.ChildText("AirSyncBase:DisplayName"),
					ctype: c.ChildText("AirSyncBase:ContentType"), cid: c.ChildText("AirSyncBase:ContentId"),
					inline: c.ChildText("AirSyncBase:IsInline") == "1"}
				if content != nil {
					a.content = content.Opaque
					if a.content == nil {
						if dec, err := base64.StdEncoding.DecodeString(content.Text); err == nil {
							a.content = dec
						} else {
							a.content = []byte(content.Text)
						}
					}
				}
				if a.clientID == "" || len(a.clientID) > maxClientID {
					return nil, syncProtocol
				}
				d.add = append(d.add, a)
			case "AirSyncBase:Delete":
				deleted = append(deleted, c.ChildText("AirSyncBase:FileReference"))
			}
		}
	}
	return deleted, syncOK
}

// draftOf reads an existing draft back: its fields, its body and its attachments, raw.
func draftOf(mm *mailMsg, colID string, deleted []string) draft {
	var d draft
	if mm.msg != nil {
		d.to, d.cc, d.bcc = addressText(mm.msg.To), addressText(mm.msg.Cc), addressText(mm.msg.Bcc)
	}
	d.subject, d.importance = mm.subject(), mm.importance()
	d.inReplyTo, d.refs = mm.header("In-Reply-To"), mm.header("References")
	mm.walk()
	if mm.htmlIdx >= 0 {
		d.html = true
		d.body = mm.richText(maxTextRead)
	} else {
		d.body = mm.plainText(maxTextRead)
	}
	gone := map[string]bool{}
	for _, r := range deleted {
		gone[r] = true
	}
	for _, idx := range mm.atts {
		if gone[fileRef(colID, mm.m.UID, idx)] {
			continue
		}
		pt := mm.msg.Parts[idx]
		raw := make([]byte, pt.Body.End-pt.Header.Start)
		if n, _ := mm.ra.ReadAt(raw, pt.Header.Start); n == len(raw) {
			d.keep = append(d.keep, raw)
		}
	}
	return d
}

// addDraft makes a new draft. It returns its UID and, for each new attachment, its ClientId and FileReference.
func (h *Handler) addDraft(acc Account, req request, mh ext.Mail, coll mailColl, data *Node) (uint32, [][2]string, string) {
	var d draft
	d.importance = "1"
	if _, status := d.read(data); status != syncOK {
		return 0, nil, status
	}
	uid, status := h.storeDraft(acc, req, mh, coll, d, data.ChildText("Email2:Send") == "1")
	if status != syncOK {
		return 0, nil, status
	}
	var refs [][2]string
	if len(d.add) > 0 {
		// the new attachments are the last parts of the message, in order
		msgs, _ := mh.Messages(coll.key)
		for _, m := range msgs {
			if m.UID != uid {
				continue
			}
			if mm, err := openMail(mh, m); err == nil {
				mm.walk()
				first := len(mm.atts) - len(d.add)
				for i, a := range d.add {
					if first+i >= 0 && first+i < len(mm.atts) {
						refs = append(refs, [2]string{a.clientID, fileRef(coll.id, uid, mm.atts[first+i])})
					}
				}
				mm.close()
			}
		}
	}
	return uid, refs, syncOK
}

// replaceDraft makes a changed draft again and removes the one before. It returns the new UID.
func (h *Handler) replaceDraft(acc Account, req request, mh ext.Mail, coll mailColl, m ext.Message, data *Node) (uint32, string) {
	mm, err := openMail(mh, m)
	if err != nil {
		return 0, syncServerError
	}
	var d draft
	var dummy draft
	deleted, status := dummy.read(data) // the deletions name the old draft's parts
	if status != syncOK {
		mm.close()
		return 0, status
	}
	d = draftOf(mm, coll.id, deleted)
	mm.close()
	if _, status := d.read(data); status != syncOK {
		return 0, status
	}
	uid, status := h.storeDraft(acc, req, mh, coll, d, data.ChildText("Email2:Send") == "1")
	if status != syncOK {
		return 0, status
	}
	if _, err := mh.Expunge(coll.key, []uint32{m.UID}); err != nil {
		h.log.Warn("activesync old draft could not be removed", "account", acc.Address, "error", err.Error())
	}
	return uid, syncOK
}

// storeDraft writes the draft to the Drafts folder and, when send is set, sends it and files it in Sent.
func (h *Handler) storeDraft(acc Account, req request, mh ext.Mail, coll mailColl, d draft, send bool) (uint32, string) {
	msg := d.build(acc.Address, h.now())
	if len(msg) > maxComposeMessage {
		return 0, syncConvert
	}
	if send {
		if status := h.send(req.context(), acc, mh, msg, nil, "SendMail", false, true); status != "" {
			h.log.Info("activesync draft not sent", "account", acc.Address, "status", status)
			return 0, syncConvert
		}
		// sent and saved in Sent: the device is told the draft is gone with its next Sync
		m, err := mh.Append(coll.key, bytes.NewReader(msg), h.now(), ext.FlagSeen|ext.FlagDraft, nil)
		if err != nil {
			return 0, syncServerError
		}
		_, _ = mh.Expunge(coll.key, []uint32{m.UID})
		return m.UID, syncOK
	}
	m, err := mh.Append(coll.key, bytes.NewReader(msg), h.now(), ext.FlagSeen|ext.FlagDraft, nil)
	if err != nil {
		h.log.Warn("activesync draft could not be saved", "account", acc.Address, "error", err.Error())
		return 0, syncServerError
	}
	h.log.Info("activesync draft saved", "account", acc.Address, "tenant", acc.Tenant, "bytes", strconv.Itoa(len(msg)))
	return m.UID, syncOK
}
