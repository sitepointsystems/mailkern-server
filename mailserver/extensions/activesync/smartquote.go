// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"bytes"
	"cmp"
	"errors"
	"html"
	"mime/quotedprintable"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sitepointsystems/mailkern-server/mailserver/mailtext"
	"github.com/sitepointsystems/mailkern-server/mailserver/mimeparse"
)

// The original under a SmartReply or SmartForward (work item #783). [MS-ASCMD] 2.2.1.19 and 2.2.1.20: the device
// sends only its own text and names the original; the server adds the original, unless the device sends ReplaceMime.
// Android's Exchange clients rely on it: the AOSP Exchange client (the code the Gmail app's Exchange account comes
// from) cuts its quoted text off at the quote's start when it sends a SmartReply or SmartForward (Rfc822Output's
// buildBodyText with useSmartReply), so without this the recipient gets the reply without what it answers.
//
// What is added, as Exchange adds it: a separator, the original's From, Sent, To, Cc and Subject, and the original's
// text, below the device's text in its text/plain part and in its text/html part (before </body>). A forward whose
// message has no text part at all gets one, as the first part of its multipart/mixed. A part whose charset or
// transfer encoding Mailkern does not decode is left as it is.
//
// Some devices quote the original themselves and still send no ReplaceMime. So the original is not added when the
// device's text already holds the start of the original's text (its first quoteProbe characters, white space and
// quote marks aside): the recipient never gets it twice.

const (
	quoteProbe     = 80      // characters of the original's text looked for in the device's text
	maxQuoteRead   = 1 << 20 // the original's text read for the quote
	quoteSeparator = "-----Original message-----"
)

// withOriginal is the device's message with the original's text added. It returns msg itself when there is nothing
// to add to, the original cannot be read, or the device quoted it already.
func withOriginal(msg []byte, parsed *mimeparse.Message, source *mailMsg) ([]byte, error) {
	if source == nil || source.msg == nil || parsed == nil || len(parsed.Parts) == 0 {
		return msg, nil
	}
	dev := &mailMsg{ra: bytes.NewReader(msg), msg: parsed, textIdx: -1, htmlIdx: -1}
	dev.walk()
	source.walk()
	origText := source.plainText(maxQuoteRead)
	origHTML := ""
	if source.htmlIdx >= 0 {
		origHTML = source.richText(maxQuoteRead)
	}

	// the device's own text, decoded; a part that cannot be decoded is not touched
	decode := func(idx int) (string, bool) {
		if idx < 0 {
			return "", false
		}
		tb, err := mimeparse.DecodeText(dev.ra, parsed.Parts[idx], maxTextRead)
		if err != nil || tb.Undecoded || tb.Truncated {
			return "", false
		}
		return strings.ReplaceAll(tb.Text, "\x00", ""), true
	}
	devText, textOK := decode(dev.textIdx)
	devHTML, htmlOK := decode(dev.htmlIdx)
	if textOK && htmlOK && slices.Equal(dev.plain, dev.rich) {
		// not two forms of one text but one text in parts: the original goes below the last of them only
		if dev.rich[len(dev.rich)-1].html {
			textOK = false
		} else {
			htmlOK = false
		}
	}
	seen := dev.plainText(maxTextRead)
	if quotedAlready(seen, origText) {
		return msg, nil
	}

	head := source.quoteHeader()
	type edit struct {
		start, end int64
		with       []byte
	}
	var edits []edit
	part := func(idx int, typ, body string) (edit, error) {
		pt := parsed.Parts[idx]
		if pt.Header.Start > pt.Body.Start || pt.Body.Start > pt.Body.End || pt.Body.End > int64(len(msg)) {
			return edit{}, errors.New("eas: a part of the message is out of range")
		}
		var b bytes.Buffer
		if idx == 0 {
			// the message is one part: its header is the message's, so only the content fields change
			for _, f := range parsed.Fields {
				switch strings.ToLower(f.Name) {
				case "content-type", "content-transfer-encoding":
				default:
					b.Write(msg[f.Range.Start:f.Range.End])
				}
			}
			if parsed.MIMEVersion == nil {
				b.WriteString("MIME-Version: 1.0\r\n")
			}
		}
		b.WriteString("Content-Type: " + typ + "; charset=utf-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n")
		b.Write(qpEncode(body))
		return edit{pt.Header.Start, pt.Body.End, b.Bytes()}, nil
	}
	if textOK {
		e, err := part(dev.textIdx, "text/plain", devText+"\r\n\r\n"+head.plain()+toCRLF(origText))
		if err != nil {
			return nil, err
		}
		edits = append(edits, e)
	}
	if htmlOK {
		e, err := part(dev.htmlIdx, "text/html", insertBeforeBodyEnd(devHTML, head.html()+originalHTML(origHTML, origText)))
		if err != nil {
			return nil, err
		}
		edits = append(edits, e)
	}
	if len(edits) == 0 {
		// no text part at all: a forward of attachments; add one before the first part of a multipart/mixed
		top := parsed.Parts[0]
		boundary, _ := top.ContentType.Param("boundary")
		if dev.textIdx >= 0 || dev.htmlIdx >= 0 || top.Kind != mimeparse.KindMultipart || top.ContentType.Subtype != "mixed" ||
			len(top.Children) == 0 || boundary == "" {
			return msg, nil
		}
		at := parsed.Parts[top.Children[0]].Header.Start
		if at < 0 || at > int64(len(msg)) {
			return nil, errors.New("eas: a part of the message is out of range")
		}
		var b bytes.Buffer
		b.WriteString("Content-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n")
		b.Write(qpEncode(head.plain() + toCRLF(origText)))
		b.WriteString("\r\n--" + boundary + "\r\n")
		edits = append(edits, edit{at, at, b.Bytes()})
	}
	// apply from the end, so the offsets of the earlier edits still hold
	slices.SortFunc(edits, func(a, b edit) int { return cmp.Compare(b.start, a.start) })
	out := slices.Clone(msg)
	for _, e := range edits {
		out = slices.Concat(out[:e.start], e.with, out[e.end:])
	}
	return out, nil
}

// quoteHead is the original's header lines shown above its text.
type quoteHead struct{ from, sent, to, cc, subject string }

func (mm *mailMsg) quoteHeader() quoteHead {
	q := quoteHead{from: addressText(mm.msg.From), to: addressText(mm.msg.To), cc: addressText(mm.msg.Cc), subject: mm.subject()}
	if mm.msg.Date != nil && mm.msg.Date.Valid && mm.msg.Date.Time != nil {
		q.sent = mm.msg.Date.Time.Format(time.RFC1123Z)
	} else if !mm.m.InternalDate.IsZero() {
		q.sent = mm.m.InternalDate.Format(time.RFC1123Z)
	}
	return q
}

func (q quoteHead) lines() [][2]string {
	var l [][2]string
	for _, kv := range [][2]string{{"From", q.from}, {"Sent", q.sent}, {"To", q.to}, {"Cc", q.cc}, {"Subject", q.subject}} {
		if kv[1] != "" || kv[0] == "Subject" {
			l = append(l, kv)
		}
	}
	return l
}

func (q quoteHead) plain() string {
	var b strings.Builder
	b.WriteString(quoteSeparator + "\r\n")
	for _, kv := range q.lines() {
		b.WriteString(kv[0] + ": " + kv[1] + "\r\n")
	}
	b.WriteString("\r\n")
	return b.String()
}

func (q quoteHead) html() string {
	var b strings.Builder
	b.WriteString(`<hr style="display:inline-block;width:98%"><div id="mk-original-header">`)
	for _, kv := range q.lines() {
		b.WriteString("<b>" + kv[0] + ":</b> " + html.EscapeString(kv[1]) + "<br>")
	}
	b.WriteString("</div><br>")
	return b.String()
}

// originalHTML is what goes below the header in the HTML part: the inside of the original's <body>, or its text.
func originalHTML(origHTML, origText string) string {
	if origHTML == "" {
		return `<div style="white-space:pre-wrap">` + html.EscapeString(origText) + `</div>`
	}
	s := origHTML
	if i := strings.Index(asciiLower(s), "<body"); i >= 0 {
		if j := strings.IndexByte(s[i:], '>'); j >= 0 {
			s = s[i+j+1:]
		}
	}
	if k := strings.LastIndex(asciiLower(s), "</body"); k >= 0 {
		s = s[:k]
	}
	return "<div>" + s + "</div>"
}

// insertBeforeBodyEnd puts add before the last </body>, or at the end where there is none.
func insertBeforeBodyEnd(h, add string) string {
	if k := strings.LastIndex(asciiLower(h), "</body"); k >= 0 {
		return h[:k] + add + h[k:]
	}
	return h + add
}

// quotedAlready reports whether the device's text holds the start of the original's text, white space and quote
// marks ("> ") aside.
func quotedAlready(device, original string) bool {
	probe := quoteNormal(original)
	if probe == "" {
		return false
	}
	if utf8.RuneCountInString(probe) > quoteProbe {
		probe = string([]rune(probe)[:quoteProbe])
	}
	return strings.Contains(quoteNormal(device), probe)
}

// quoteNormal is s without the quote marks at the start of its lines, its white space made single spaces.
func quoteNormal(s string) string {
	var b strings.Builder
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimLeftFunc(line, func(r rune) bool { return r == '>' || unicode.IsSpace(r) })
		b.WriteString(line)
		b.WriteByte(' ')
	}
	return mailtext.Collapse(b.String())
}

// toCRLF makes every line end CRLF.
func toCRLF(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.ReplaceAll(s, "\n", "\r\n")
}

// qpEncode is s in quoted-printable, its line breaks CRLF.
func qpEncode(s string) []byte {
	var b bytes.Buffer
	w := quotedprintable.NewWriter(&b)
	_, _ = w.Write([]byte(toCRLF(s)))
	_ = w.Close()
	return b.Bytes()
}
