package imapd

import (
	"strconv"
	"strings"

	"github.com/sitepointsystems/mailkern-server/mailserver/mimeparse"
)

// Writing the parser's ENVELOPE and BODYSTRUCTURE data (package mimeparse, imap.go) in IMAP syntax (RFC 3501,
// 7.4.2 and 9: envelope, body).

// nstring writes NIL or a string. NUL cannot be sent in a string, so it is dropped.
func nstring(s *string) string {
	if s == nil {
		return "NIL"
	}
	return quote(strings.ReplaceAll(*s, "\x00", ""))
}

func qstring(s string) string { return quote(strings.ReplaceAll(s, "\x00", "")) }

func writeEnvelope(b *strings.Builder, e mimeparse.Envelope) {
	b.WriteByte('(')
	b.WriteString(nstring(e.Date))
	b.WriteByte(' ')
	b.WriteString(nstring(e.Subject))
	for _, l := range [][]mimeparse.EnvelopeAddress{e.From, e.Sender, e.ReplyTo, e.To, e.Cc, e.Bcc} {
		b.WriteByte(' ')
		writeAddresses(b, l)
	}
	b.WriteByte(' ')
	b.WriteString(nstring(e.InReplyTo))
	b.WriteByte(' ')
	b.WriteString(nstring(e.MessageID))
	b.WriteByte(')')
}

// emptyEnvelope is the ENVELOPE of a message the parser refused: every field NIL.
const emptyEnvelope = "(NIL NIL NIL NIL NIL NIL NIL NIL NIL NIL)"

func writeAddresses(b *strings.Builder, l []mimeparse.EnvelopeAddress) {
	if len(l) == 0 {
		b.WriteString("NIL")
		return
	}
	b.WriteByte('(')
	for _, a := range l {
		b.WriteByte('(')
		b.WriteString(nstring(a.Name))
		b.WriteString(" NIL ") // the route is obsolete
		b.WriteString(nstring(a.Mailbox))
		b.WriteByte(' ')
		b.WriteString(nstring(a.Host))
		b.WriteByte(')')
	}
	b.WriteByte(')')
}

// writeBody writes BODYSTRUCTURE (ext true) or BODY (ext false) of a part.
func writeBody(b *strings.Builder, bs mimeparse.BodyStructure, ext bool) {
	if strings.EqualFold(bs.Type, "multipart") {
		b.WriteByte('(')
		if len(bs.Parts) == 0 {
			// A multipart that ended before its first part: IMAP needs one, so an empty text part stands in.
			b.WriteString(`("text" "plain" ("charset" "us-ascii") NIL NIL "7BIT" 0 0)`)
		}
		for _, p := range bs.Parts {
			writeBody(b, p, ext)
		}
		b.WriteByte(' ')
		b.WriteString(qstring(bs.Subtype))
		if ext {
			b.WriteByte(' ')
			writeParams(b, bs.Params)
			writeTail(b, bs)
		}
		b.WriteByte(')')
		return
	}
	isMessage := bs.Envelope != nil && bs.Message != nil
	typ, sub := bs.Type, bs.Subtype
	if !isMessage && strings.EqualFold(typ, "message") && (strings.EqualFold(sub, "rfc822") || strings.EqualFold(sub, "global")) {
		// An encoded message/rfc822 (a defect) has no envelope; as message/rfc822 the client would expect one.
		typ, sub = "application", "octet-stream"
	}
	b.WriteByte('(')
	b.WriteString(qstring(typ))
	b.WriteByte(' ')
	b.WriteString(qstring(sub))
	b.WriteByte(' ')
	writeParams(b, bs.Params)
	b.WriteByte(' ')
	b.WriteString(nstring(bs.ID))
	b.WriteByte(' ')
	b.WriteString(nstring(bs.Description))
	b.WriteByte(' ')
	b.WriteString(qstring(bs.Encoding))
	b.WriteByte(' ')
	b.WriteString(strconv.FormatInt(bs.Size, 10))
	if isMessage {
		b.WriteByte(' ')
		writeEnvelope(b, *bs.Envelope)
		b.WriteByte(' ')
		writeBody(b, *bs.Message, ext)
	}
	if isMessage || strings.EqualFold(typ, "text") {
		var lines int64
		if bs.Lines != nil {
			lines = *bs.Lines
		}
		b.WriteByte(' ')
		b.WriteString(strconv.FormatInt(lines, 10))
	}
	if ext {
		b.WriteByte(' ')
		b.WriteString(nstring(bs.MD5))
		writeTail(b, bs)
	}
	b.WriteByte(')')
}

// writeTail writes the disposition, language and location of the extension data.
func writeTail(b *strings.Builder, bs mimeparse.BodyStructure) {
	b.WriteByte(' ')
	if bs.Disposition == nil || bs.Disposition.Type == "" {
		b.WriteString("NIL")
	} else {
		b.WriteByte('(')
		b.WriteString(qstring(bs.Disposition.Type))
		b.WriteByte(' ')
		writeParams(b, bs.Disposition.Params)
		b.WriteByte(')')
	}
	b.WriteByte(' ')
	switch len(bs.Language) {
	case 0:
		b.WriteString("NIL")
	case 1:
		b.WriteString(qstring(bs.Language[0]))
	default:
		b.WriteByte('(')
		for i, l := range bs.Language {
			if i > 0 {
				b.WriteByte(' ')
			}
			b.WriteString(qstring(l))
		}
		b.WriteByte(')')
	}
	b.WriteByte(' ')
	b.WriteString(nstring(bs.Location))
}

func writeParams(b *strings.Builder, params []mimeparse.Param) {
	if len(params) == 0 {
		b.WriteString("NIL")
		return
	}
	b.WriteByte('(')
	for i, p := range params {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(qstring(p.Name))
		b.WriteByte(' ')
		b.WriteString(qstring(p.Value))
	}
	b.WriteByte(')')
}

// fallbackBody is the structure of a message the parser refused: one opaque part of its size.
func fallbackBody(size int64) mimeparse.BodyStructure {
	return mimeparse.BodyStructure{Type: "application", Subtype: "octet-stream", Encoding: "7BIT", Size: size}
}
