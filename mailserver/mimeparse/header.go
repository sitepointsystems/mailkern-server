package mimeparse

import (
	"bytes"
	"io"
	"net/mail"
	"strings"
)

// maxHeaderLine is the RFC 5322 2.1.1 line limit; a longer header line is the defect header_too_long.
const maxHeaderLine = 998

// maxExtraValue bounds what a part keeps of Content-ID, Content-Description, Content-MD5 and Content-Location,
// and of each Content-Language tag; maxLanguages bounds the tags. A cut value sets Part.FieldsCut.
const (
	maxExtraValue = 1024
	maxLanguages  = 16
)

type fieldID int

const (
	fNone fieldID = iota
	fDate
	fFrom
	fSender
	fReplyTo
	fTo
	fCc
	fBcc
	fMessageID
	fInReplyTo
	fReferences
	fSubject
	fMIMEVersion
	fContentType // the MIME fields of a part from here on
	fContentDisposition
	fContentTransferEncoding
	fContentID
	fContentDescription
	fContentMD5
	fContentLanguage
	fContentLocation
	nFields
)

// fieldNames are the fields that occur at most once (RFC 5322 3.6, RFC 2045, RFC 2183, RFC 3282, RFC 2557) and
// those the parse reads.
var fieldNames = [nFields]string{
	fDate: "date", fFrom: "from", fSender: "sender", fReplyTo: "reply-to", fTo: "to", fCc: "cc", fBcc: "bcc",
	fMessageID: "message-id", fInReplyTo: "in-reply-to", fReferences: "references", fSubject: "subject",
	fMIMEVersion: "mime-version", fContentType: "content-type", fContentDisposition: "content-disposition",
	fContentTransferEncoding: "content-transfer-encoding", fContentID: "content-id",
	fContentDescription: "content-description", fContentMD5: "content-md5", fContentLanguage: "content-language",
	fContentLocation: "content-location",
}

func isMIMEField(id fieldID) bool { return id >= fContentType }

// read reports whether the parse reads the value of a field: everything at the top, the MIME fields in parts.
func read(id fieldID, top bool) bool {
	switch id {
	case fNone, fReferences:
		return false
	}
	return top || isMIMEField(id)
}

// fieldState is the header field being read.
type fieldState struct {
	active bool
	id     fieldID
	start  int64
	name   string // top level only
	size   int64  // unfolded
	keep   bool   // collect the value
}

// header reads one header section. It returns the range of the fields and where the body starts. Part 0 is a
// message's header: all fields are read and listed; other parts read their MIME fields.
func (p *parser) header(part int) (Range, int64, error) {
	top := part == 0
	start := p.lr.offset()
	var counts [nFields]int
	var f fieldState
	fields := 0
	end := func(at int64) {
		if !f.active {
			return
		}
		f.active = false
		if top {
			p.msg.Fields = append(p.msg.Fields, Field{Name: f.name, Range: Range{f.start, at}})
		}
		if f.id == fNone || !top && !isMIMEField(f.id) {
			return
		}
		counts[f.id]++
		if top {
			p.counts[f.id]++
			if f.id == fFrom {
				p.msg.FromFields++
			}
		}
		if counts[f.id] > 1 {
			p.defects.add(DuplicateDefect(fieldNames[f.id]), part, f.start, fieldNames[f.id])
			return
		}
		if f.keep {
			p.structured(part, f.id, string(bytes.Trim(p.val, " \t")), f.start)
		}
	}
	// stop ends the header before the line l, which is left for the body.
	stop := func(l *line) (Range, int64, error) {
		end(l.start)
		p.defects.add(DefectMissingHeaderSeparator, part, l.start, "")
		p.lr.unread()
		return Range{start, l.start}, l.start, nil
	}
	for {
		l, err := p.lr.next()
		if err == io.EOF {
			end(p.lr.pos)
			return Range{start, p.lr.pos}, p.lr.pos, nil
		}
		if err != nil {
			return Range{}, 0, err
		}
		tooLarge := l.end()-start > int64(p.lim.MaxHeaderBytes) // the blank line counts too
		if l.n == 0 {
			if tooLarge {
				return Range{}, 0, p.refuse(RefuseHeaderSectionTooLarge, part, l.start)
			}
			end(l.start)
			return Range{start, l.start}, l.end(), nil
		}
		if k, _ := p.match(l); k >= 0 {
			return stop(l)
		}
		cont := isWSP(l.text[0])
		colon := 0
		if !cont {
			var ok bool
			if colon, ok = fieldName(l.text); !ok {
				return stop(l)
			}
		}
		if tooLarge {
			return Range{}, 0, p.refuse(RefuseHeaderSectionTooLarge, part, l.start)
		}
		if l.nul {
			return Range{}, 0, p.refuse(RefuseNULInHeader, part, l.start)
		}
		p.lineDefects(part, l)
		if cont {
			if !f.active {
				p.defects.add(DefectContinuationWithoutField, part, l.start, "")
				continue
			}
			f.size += l.n
			if f.size > int64(p.lim.MaxFieldBytes) {
				return Range{}, 0, p.refuse(RefuseHeaderFieldTooLong, part, f.start)
			}
			if f.keep {
				p.val = append(p.val, l.text...)
			}
			continue
		}
		end(l.start)
		if fields++; fields > p.lim.MaxFields {
			return Range{}, 0, p.refuse(RefuseTooManyHeaderFields, part, l.start)
		}
		if l.n > int64(p.lim.MaxFieldBytes) {
			return Range{}, 0, p.refuse(RefuseHeaderFieldTooLong, part, l.start)
		}
		name := bytes.TrimRight(l.text[:colon], " \t")
		f = fieldState{active: true, id: lookupField(name), start: l.start, size: l.n}
		if top {
			f.name = string(name)
		}
		f.keep = read(f.id, top) && counts[f.id] == 0
		p.val = append(p.val[:0], l.text[colon+1:]...)
	}
}

// lineDefects records what is wrong with a header line short of a refusal.
func (p *parser) lineDefects(part int, l *line) {
	if l.n > maxHeaderLine {
		p.defects.add(DefectHeaderTooLong, part, l.start, "")
	}
	if l.bareCR {
		p.defects.add(DefectBareCRInHeader, part, l.start, "")
	}
	if l.ending == 1 {
		p.defects.add(DefectBareLFInHeader, part, l.start, "")
	}
	if l.ctl {
		p.defects.add(DefectControlCharInHeader, part, l.start, "")
	}
	if l.high {
		p.defects.add(DefectEightBitInHeader, part, l.start, "")
	}
}

func isWSP(c byte) bool { return c == ' ' || c == '\t' }

// fieldName finds the colon of a field line: a name of printable ASCII other than ":" (RFC 5322 2.2), with the
// obsolete white space before the colon allowed (4.5). It returns the index of the colon.
func fieldName(t []byte) (int, bool) {
	colon := bytes.IndexByte(t, ':')
	if colon <= 0 {
		return 0, false
	}
	name := bytes.TrimRight(t[:colon], " \t")
	if len(name) == 0 {
		return 0, false
	}
	for _, c := range name {
		if c < 33 || c > 126 {
			return 0, false
		}
	}
	return colon, true
}

func lookupField(name []byte) fieldID {
	for id := fDate; id < nFields; id++ {
		if equalFold(name, fieldNames[id]) {
			return id
		}
	}
	return fNone
}

// equalFold compares ASCII without case and without allocating.
func equalFold(b []byte, s string) bool {
	if len(b) != len(s) {
		return false
	}
	for i := range b {
		c := b[i]
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != s[i] {
			return false
		}
	}
	return true
}

// structured reads the value of a field the parse wants.
func (p *parser) structured(part int, id fieldID, v string, at int64) {
	m := p.msg
	pt := &p.msg.Parts[part]
	switch id {
	case fDate:
		d := &Date{Raw: v}
		if t, err := mail.ParseDate(v); err == nil {
			d.Time, d.Valid = &t, true
		} else {
			p.defects.add(DefectBadDate, part, at, "")
		}
		m.Date = d
	case fMessageID:
		m.MessageID = parseMessageID(v)
		if !m.MessageID.Valid {
			p.defects.add(DefectBadMessageID, part, at, "")
		}
	case fInReplyTo:
		m.InReplyTo = &v
	case fFrom:
		m.From = p.addresses(v, part, at, DefectBadFrom)
	case fSender:
		m.Sender = p.addresses(v, part, at, DefectBadSender)
		if !m.Sender.Malformed && (len(m.Sender.Addresses) != 1 || m.Sender.Addresses[0].Group != "") {
			p.defects.add(DefectBadSender, part, at, "")
		}
	case fReplyTo:
		m.ReplyTo = p.addresses(v, part, at, DefectBadReplyTo)
	case fTo:
		m.To = p.addresses(v, part, at, DefectBadTo)
	case fCc:
		m.Cc = p.addresses(v, part, at, DefectBadCc)
	case fBcc:
		// an empty Bcc is allowed (RFC 5322 3.6.3)
		if strings.Trim(v, " \t") == "" {
			m.Bcc = &AddressList{Addresses: []Address{}}
			return
		}
		m.Bcc = p.addresses(v, part, at, DefectBadBcc)
	case fSubject:
		d := &textDecoder{}
		decodeUnstructured(v, d)
		t := d.text(v)
		m.Subject = &t
		p.decoderDefects(d, part, at)
	case fMIMEVersion:
		m.MIMEVersion = &v
		if version, ok := withoutCFWS(v); !ok || version != "1.0" {
			p.defects.add(DefectBadMIMEVersion, part, at, "")
		}
	case fContentType:
		mt, res := parseMediaType(v, false)
		if !res.typeOK {
			p.defects.add(DefectBadContentType, part, at, "")
			return
		}
		if !res.paramsOK {
			p.defects.add(DefectBadContentType, part, at, "")
		}
		p.paramDefects(res, part, at)
		pt.ContentType = mt
		p.ctSeen, p.boundary, p.hasBoundary = true, res.boundary, res.hasBoundary
	case fContentDisposition:
		mt, res := parseMediaType(v, true)
		if !res.typeOK || !res.paramsOK {
			p.defects.add(DefectBadContentDisposition, part, at, "")
		}
		if res.typeOK {
			p.paramDefects(res, part, at)
			pt.Disposition = &mt
		}
	case fContentTransferEncoding:
		enc, ok := withoutCFWS(v)
		enc = strings.ToLower(enc)
		switch enc {
		case "7bit", "8bit", "binary", "quoted-printable", "base64":
			if ok {
				pt.TransferEncoding = enc
				return
			}
		}
		if t, rest := token(enc, 0); ok && t != "" && rest == len(enc) && len(enc) <= maxToken {
			pt.TransferEncoding = enc // kept as declared, so IMAP can show it; DecodeBody leaves it undecoded
		}
		p.defects.add(DefectUnknownTransferEncoding, part, at, "")
	case fContentID:
		pt.ContentID = p.extra(pt, v)
	case fContentDescription:
		pt.Description = p.extra(pt, v)
	case fContentMD5:
		pt.MD5 = p.extra(pt, v)
	case fContentLocation:
		pt.Location = p.extra(pt, v)
	case fContentLanguage:
		for _, tag := range strings.Split(v, ",") {
			tag, ok := withoutCFWS(tag)
			if !ok || tag == "" {
				continue
			}
			if len(pt.Language) == maxLanguages {
				pt.FieldsCut = true
				break
			}
			pt.Language = append(pt.Language, p.extra(pt, tag))
		}
	}
}

// extra keeps a value cut at maxExtraValue.
func (p *parser) extra(pt *Part, v string) string {
	v, wasCut := cut(v, maxExtraValue)
	if wasCut {
		pt.FieldsCut = true
	}
	return v
}

func (p *parser) addresses(v string, part int, at int64, defect string) *AddressList {
	d := &textDecoder{}
	room := max(0, min(maxAddresses, maxTotalAddresses-p.kept))
	l, ok := parseAddressList(v, d, room)
	p.kept += len(l.Addresses)
	if !ok {
		p.defects.add(defect, part, at, "")
	}
	p.decoderDefects(d, part, at)
	return l
}

func (p *parser) decoderDefects(d *textDecoder, part int, at int64) {
	if d.bad {
		p.defects.add(DefectBadEncodedWord, part, at, "")
	}
	if d.ctl {
		p.defects.add(DefectControlCharInEncodedWord, part, at, "")
	}
}

func (p *parser) paramDefects(res mediaResult, part int, at int64) {
	if res.duplicate {
		p.defects.add(DefectDuplicateParameter, part, at, "")
	}
	if res.unquoted {
		p.defects.add(DefectUnquotedSpecial, part, at, "")
	}
	if res.continuation {
		p.defects.add(DefectBadParameterContinuation, part, at, "")
	}
}

// withoutCFWS returns s without its white space and comments; ok is false on a broken comment.
func withoutCFWS(s string) (string, bool) {
	var b strings.Builder
	i := 0
	for i < len(s) {
		j, ok := skipCFWS(s, i)
		if !ok {
			return b.String(), false
		}
		for i = j; i < len(s) && s[i] != ' ' && s[i] != '\t' && s[i] != '('; i++ {
			b.WriteByte(s[i])
		}
	}
	return b.String(), true
}

// parseMessageID reads msg-id (RFC 5322 3.6.4): "<" id-left "@" id-right ">", with comments and white space
// around it, printable ASCII inside and exactly one "@".
func parseMessageID(s string) *MessageID {
	m := &MessageID{Raw: s}
	i, ok := skipCFWS(s, 0)
	if !ok || i >= len(s) || s[i] != '<' {
		return m
	}
	j := strings.IndexByte(s[i:], '>')
	if j < 0 {
		return m
	}
	id := s[i+1 : i+j]
	if rest, ok := skipCFWS(s, i+j+1); !ok || rest != len(s) {
		return m
	}
	at := strings.IndexByte(id, '@')
	if at <= 0 || at == len(id)-1 || strings.Count(id, "@") != 1 {
		return m
	}
	for k := 0; k < len(id); k++ {
		if c := id[k]; c < 33 || c > 126 || c == '<' {
			return m
		}
	}
	m.ID, m.Valid = id, true
	return m
}
