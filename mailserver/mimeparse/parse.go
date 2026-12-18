// Package mimeparse is the strict parse of stage 6 of the pipeline (docs/MAILSERVER.md section 4): the header
// section, the structured fields the rules need and the MIME part tree of a message in a file, with the limits
// of the design. It reads the file line by line with a fixed buffer, never the whole message, and returns a
// description: where each header block and each body is in the file, what the fields say, and a list of named
// defects with their positions. Attached messages (message/rfc822) are parsed as parts of the tree; their
// envelope is read from their header range when asked (Envelope), so the description of a message with many
// attachments stays small. Bodies are decoded on request into bounded buffers (DecodeBody, DecodeText); the
// parse itself checks each leaf's encoding and charset as a stream and records what is wrong.
//
// What is our own code and why (the standard library comes first, section 0):
//   - net/mail.ParseDate is used for Date: it works on one field of bounded size, is strict about the RFC 5322
//     date forms and skips the trailing comment.
//   - net/mail.ReadMessage and net/textproto read a header into memory with no bound of ours, join duplicate
//     fields, and report no positions; we scan the header ourselves.
//   - net/mail.ParseAddressList loses the display name as written (a rule compares it with the address, and
//     IMAP's ENVELOPE returns it undecoded) and gives one error for the whole list; addresses are our own
//     parser (address.go).
//   - mime.ParseMediaType is replaced for the reasons in mediatype.go; mime.WordDecoder decodes encoded words
//     inside other words, against RFC 2047, and returns the decoding without a bound of ours (encoded.go).
//   - mime/multipart takes a boundary line leniently, has no nesting limit and no byte ranges; the part tree
//     here matches boundaries exactly and keeps ranges.
//   - encoding/base64 and mime/quotedprintable stop at the first bad byte and say only that; the decoders in
//     decode.go stream, follow RFC 2045 on what to ignore, and name each defect. The tests use the standard
//     library's encoders as the oracle.
//
// Line endings: our SMTP server stores CRLF only and refuses a bare CR or LF, but the parser also reads files
// from elsewhere (mk-admin parse, later APPEND), so it takes LF as a line end and records bare_lf_in_header for
// a header line that ends without CR.
package mimeparse

import (
	"bytes"
	"errors"
	"io"
	"os"
	"strings"
	"time"
)

// Range is a byte range in the file, End excluded.
type Range struct {
	Start int64 `json:"start"`
	End   int64 `json:"end"`
}

// Field is one top-level header field: its name as written and where the whole field is in the file, from
// the name to the end of its last line.
type Field struct {
	Name  string `json:"name"`
	Range Range  `json:"range"`
}

// Kind is what a part is.
type Kind string

const (
	KindLeaf      Kind = "leaf"      // a body: text, an attachment, or a composite we could not read as one
	KindMultipart Kind = "multipart" // a multipart with a boundary; its parts are Children
	KindMessage   Kind = "message"   // message/rfc822 or message/global; its one child is the attached message
)

// Part is one entity: the top-level message is Parts[0], and every body part follows in file order. The child
// of a message part is the attached message itself: its header and body span the message part's body.
type Part struct {
	Index            int        `json:"index"`
	Parent           int        `json:"parent"` // -1 for the top level
	Depth            int        `json:"depth"`
	Kind             Kind       `json:"kind"`
	Header           Range      `json:"header"` // the header fields, without the blank line that ends them
	Body             Range      `json:"body"`
	Lines            int64      `json:"lines"` // lines of the body (leaf and message parts), as IMAP counts them
	ContentType      MediaType  `json:"content_type"`
	Disposition      *MediaType `json:"disposition,omitempty"`
	TransferEncoding string     `json:"transfer_encoding,omitempty"` // lower case as declared; empty when absent (7bit)
	ContentID        string     `json:"content_id,omitempty"`
	Description      string     `json:"description,omitempty"` // raw, RFC 2047 words not decoded (IMAP returns it so)
	MD5              string     `json:"md5,omitempty"`
	Language         []string   `json:"language,omitempty"`
	Location         string     `json:"location,omitempty"`
	FieldsCut        bool       `json:"fields_cut,omitempty"` // one of the five above was cut at maxExtraValue
	Children         []int      `json:"children,omitempty"`
	Preamble         *Range     `json:"preamble,omitempty"` // multipart: before the first delimiter
	Epilogue         *Range     `json:"epilogue,omitempty"` // multipart: after the closing delimiter
	Terminated       bool       `json:"terminated,omitempty"`
}

// Date is the Date field.
type Date struct {
	Raw   string     `json:"raw"`
	Time  *time.Time `json:"time,omitempty"`
	Valid bool       `json:"valid"`
}

// MessageID is the Message-ID field; ID is the part between the angle brackets.
type MessageID struct {
	Raw   string `json:"raw"`
	ID    string `json:"id,omitempty"`
	Valid bool   `json:"valid"`
}

// Headers are the fields of a message's header that the rules and IMAP's ENVELOPE need. Where a field occurs
// twice, the first counts and the defect says so; FromFields counts the From fields.
type Headers struct {
	Fields      []Field      `json:"fields"`
	Date        *Date        `json:"date,omitempty"`
	MessageID   *MessageID   `json:"message_id,omitempty"`
	From        *AddressList `json:"from,omitempty"`
	FromFields  int          `json:"from_fields"`
	Sender      *AddressList `json:"sender,omitempty"`
	ReplyTo     *AddressList `json:"reply_to,omitempty"`
	To          *AddressList `json:"to,omitempty"`
	Cc          *AddressList `json:"cc,omitempty"`
	Bcc         *AddressList `json:"bcc,omitempty"`
	Subject     *Text        `json:"subject,omitempty"`
	InReplyTo   *string      `json:"in_reply_to,omitempty"` // raw
	MIMEVersion *string      `json:"mime_version,omitempty"`
}

// Message describes a message: the top-level header, the parts and the defects.
type Message struct {
	Size int64 `json:"size"`
	Headers
	Parts   []Part   `json:"parts"`
	Defects []Defect `json:"defects"`
}

type parser struct {
	lr      *lineReader
	lim     Limits
	size    int64
	msg     *Message
	defects defects
	stack   [][]byte // the delimiters ("--" + boundary) of the multiparts we are inside, innermost last
	parts   int
	val     []byte // the value of the field being read, when read() wants it
	counts  [nFields]int
	kept    int // addresses kept in the description, against maxTotalAddresses

	// set while reading one entity's header
	ctSeen      bool
	boundary    string
	hasBoundary bool
}

// ParseFile parses the message in the file at path.
func ParseFile(path string, lim Limits) (*Message, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	return Parse(f, st.Size(), lim)
}

// Parse parses the message in the first size bytes of r. It returns a *Refusal for a message beyond the limits,
// another error when r cannot be read, and otherwise the description with its defects.
func Parse(r io.ReaderAt, size int64, lim Limits) (*Message, error) {
	return parse(r, size, lim, true)
}

// ParseStructure is Parse without the check of the bodies, for a reader of the message that has no use for its
// defects: no part is decoded, so a large attachment costs only the search for the delimiter after it. The
// description and the refusals are the same; only the defects found in bodies are missing (DefectBadBase64,
// DefectBadBase64Padding, DefectBadQuotedPrintable, DefectEightBitInSevenBit and DefectBadCharsetBytes).
func ParseStructure(r io.ReaderAt, size int64, lim Limits) (*Message, error) {
	return parse(r, size, lim, false)
}

func parse(r io.ReaderAt, size int64, lim Limits, bodies bool) (*Message, error) {
	if err := lim.Validate(); err != nil {
		return nil, err
	}
	if size < 0 {
		return nil, errors.New("mimeparse: negative size")
	}
	p := &parser{lr: newLineReader(r, 0, size, lim.MaxFieldBytes+1), lim: lim, size: size, msg: &Message{Size: size}}
	if err := p.entity(-1, 0, false); err != nil {
		return nil, err
	}
	m := p.msg
	p.messageChecks(0)
	if p.counts[fMIMEVersion] == 0 && (p.counts[fContentType] > 0 || p.counts[fContentTransferEncoding] > 0) {
		p.defects.add(DefectMissingMIMEVersion, 0, m.Parts[0].Header.Start, "")
	}
	if bodies {
		if err := p.checkBodies(r); err != nil {
			return nil, err
		}
	}
	m.Defects = p.defects.list
	if m.Defects == nil {
		m.Defects = []Defect{}
	}
	if m.Fields == nil {
		m.Fields = []Field{}
	}
	return m, nil
}

// ParseHeaders reads the header fields in rng of r as a message's header: the header of an attached message, a
// part's Header range. Envelope and BodyStructure use it, so Parse need not keep those fields for every
// attached message. The defects are those of the fields in rng.
func ParseHeaders(r io.ReaderAt, rng Range, lim Limits) (*Headers, []Defect, error) {
	if err := lim.Validate(); err != nil {
		return nil, nil, err
	}
	if rng.Start < 0 || rng.End < rng.Start {
		return nil, nil, errors.New("mimeparse: bad range")
	}
	p := &parser{lr: newLineReader(r, rng.Start, rng.End, lim.MaxFieldBytes+1), lim: lim, size: rng.End, msg: &Message{}}
	p.msg.Parts = []Part{{}}
	if _, _, err := p.header(0); err != nil {
		return nil, nil, err
	}
	p.messageChecks(0)
	if p.msg.Fields == nil {
		p.msg.Fields = []Field{}
	}
	return &p.msg.Headers, p.defects.list, nil
}

// messageChecks are the checks of a message's header as a whole.
func (p *parser) messageChecks(part int) {
	m := p.msg
	if m.From != nil && len(m.From.Addresses)+m.From.Dropped > 1 && p.counts[fSender] == 0 {
		p.defects.add(DefectMultipleFromNoSender, part, m.Parts[part].Header.Start, "")
	}
}

func (p *parser) refuse(name string, part int, offset int64) error {
	return &Refusal{Name: name, Part: part, Offset: offset}
}

// entity reads one entity from the current line: its header, then its body up to the end of the file or a
// delimiter of an enclosing multipart, which it leaves to be read again.
func (p *parser) entity(parent, depth int, digest bool) error {
	idx := len(p.msg.Parts)
	p.msg.Parts = append(p.msg.Parts, Part{Index: idx, Parent: parent, Depth: depth, Kind: KindLeaf})
	if parent >= 0 {
		p.msg.Parts[parent].Children = append(p.msg.Parts[parent].Children, idx)
	}
	p.ctSeen, p.boundary, p.hasBoundary = false, "", false
	hdr, bodyStart, err := p.header(idx)
	if err != nil {
		return err
	}
	part := &p.msg.Parts[idx]
	part.Header = hdr
	if !p.ctSeen {
		if digest {
			part.ContentType = MediaType{Type: "message", Subtype: "rfc822", Defaulted: true}
		} else {
			part.ContentType = MediaType{Type: "text", Subtype: "plain", Params: []Param{{Name: "charset", Value: "us-ascii"}}, Defaulted: true}
		}
	}
	ct := part.ContentType
	message := ct.Type == "message" && (ct.Subtype == "rfc822" || ct.Subtype == "global")
	if (ct.Type == "multipart" || message) && (part.TransferEncoding == "base64" || part.TransferEncoding == "quoted-printable") {
		p.defects.add(DefectCompositeWithEncoding, idx, hdr.Start, "")
	}
	mark := p.lr.mark()
	switch {
	case ct.Type == "multipart" && p.hasBoundary && p.boundary != "":
		return p.multipart(idx, depth, bodyStart, p.boundary, ct.Subtype == "digest")
	case ct.Type == "multipart":
		p.defects.add(DefectMissingBoundary, idx, hdr.Start, "")
	case message && part.TransferEncoding != "base64" && part.TransferEncoding != "quoted-printable":
		// an encoded attached message cannot be read as one without decoding it first; it stays a leaf
		if depth+1 > p.lim.MaxDepth {
			return p.refuse(RefuseNestingTooDeep, idx, bodyStart)
		}
		if p.parts++; p.parts > p.lim.MaxParts {
			return p.refuse(RefuseTooManyParts, idx, bodyStart)
		}
		part.Kind = KindMessage
		if err := p.entity(idx, depth+1, false); err != nil {
			return err
		}
		p.msg.Parts[idx].Body = Range{bodyStart, max(p.msg.Parts[idx+1].Body.End, bodyStart)}
		p.msg.Parts[idx].Lines = p.lr.lines(mark, p.lr.back)
		return nil
	}
	end, err := p.leafEnd(bodyStart)
	if err != nil {
		return err
	}
	p.msg.Parts[idx].Body = Range{bodyStart, end}
	p.msg.Parts[idx].Lines = p.lr.lines(mark, p.lr.back)
	return nil
}

// leafEnd reads a body to the end of the file or to a delimiter on the stack, and returns where the body ends:
// before the line break that precedes the delimiter, which belongs to the delimiter (RFC 2046 5.1.1). The
// delimiter is left to be read again.
func (p *parser) leafEnd(start int64) (int64, error) {
	l, _, _, err := p.scan()
	if err != nil {
		return 0, err
	}
	if l == nil {
		return p.lr.pos, nil
	}
	p.lr.unread()
	return max(before(l), start), nil
}

func before(l *line) int64 { return l.start - int64(l.prev) }

// scan reads lines until a delimiter of a multipart on the stack, and returns it with its stack index and
// whether it closes; l is nil at the end of the file.
func (p *parser) scan() (l *line, k int, closing bool, err error) {
	for {
		l, err := p.lr.next()
		if err == io.EOF {
			return nil, -1, false, nil
		}
		if err != nil {
			return nil, -1, false, err
		}
		if k, closing := p.match(l); k >= 0 {
			return l, k, closing, nil
		}
	}
}

// match reports which delimiter on the stack the line is, innermost first, and whether it is the closing one.
// A delimiter line is the delimiter, "--" for the closing one, and then only spaces and tabs (RFC 2046 5.1.1).
func (p *parser) match(l *line) (int, bool) {
	t := l.text
	if len(p.stack) == 0 || l.cut || len(t) < 2 || t[0] != '-' || t[1] != '-' {
		return -1, false
	}
	for k := len(p.stack) - 1; k >= 0; k-- {
		d := p.stack[k]
		if !bytes.HasPrefix(t, d) {
			continue
		}
		rest := t[len(d):]
		closing := len(rest) >= 2 && rest[0] == '-' && rest[1] == '-'
		if closing {
			rest = rest[2:]
		}
		if len(bytes.Trim(rest, " \t")) == 0 {
			return k, closing
		}
	}
	return -1, false
}

// multipart reads the body of a multipart: the preamble, each part, the closing delimiter and the epilogue.
func (p *parser) multipart(idx, depth int, bodyStart int64, boundary string, digest bool) error {
	delim := append([]byte("--"), boundary...)
	for _, d := range p.stack {
		if bytes.Equal(d, delim) {
			p.defects.add(DefectNestedBoundaryReused, idx, p.msg.Parts[idx].Header.Start, "")
			break
		}
	}
	if !validBoundary(boundary) {
		p.defects.add(DefectBadBoundary, idx, p.msg.Parts[idx].Header.Start, "")
	}
	p.msg.Parts[idx].Kind = KindMultipart
	p.stack = append(p.stack, delim)
	top := len(p.stack) - 1
	// floor is how far the multipart has read: its last delimiter line or its last part. It never ends before
	// it, even where the line break before an outer delimiter is already the end of a delimiter line of ours.
	floor := bodyStart
	// unterminated ends the multipart before the line l (an outer delimiter), or at the end of the file.
	unterminated := func(l *line, preamble bool) {
		end, at := p.lr.pos, p.lr.pos
		if l != nil {
			p.lr.unread()
			end, at = max(before(l), floor), l.start
		}
		if preamble {
			p.msg.Parts[idx].Preamble = &Range{bodyStart, end}
		}
		p.defects.add(DefectUnterminatedMultipart, idx, at, "")
		p.msg.Parts[idx].Body = Range{bodyStart, end}
		p.stack = p.stack[:top]
	}

	l, k, closing, err := p.scan()
	if err != nil {
		return err
	}
	if l == nil || k != top {
		unterminated(l, true)
		return nil
	}
	p.msg.Parts[idx].Preamble = &Range{bodyStart, max(before(l), bodyStart)}
	if closing {
		p.defects.add(DefectEmptyMultipart, idx, l.start, "")
	}
	for !closing {
		p.parts++
		if p.parts > p.lim.MaxParts {
			return p.refuse(RefuseTooManyParts, idx, l.end())
		}
		if depth+1 > p.lim.MaxDepth {
			return p.refuse(RefuseNestingTooDeep, idx, l.end())
		}
		child := len(p.msg.Parts)
		floor = l.end()
		if err := p.entity(idx, depth+1, digest); err != nil {
			return err
		}
		floor = max(floor, p.msg.Parts[child].Body.End)
		l, err = p.lr.next()
		if err == io.EOF {
			unterminated(nil, false)
			return nil
		}
		if err != nil {
			return err
		}
		if k, closing = p.match(l); k != top {
			unterminated(l, false)
			return nil
		}
	}
	p.msg.Parts[idx].Terminated = true
	p.stack = p.stack[:top]
	epiStart := l.end()
	end, err := p.leafEnd(epiStart)
	if err != nil {
		return err
	}
	p.msg.Parts[idx].Epilogue = &Range{epiStart, end}
	p.msg.Parts[idx].Body = Range{bodyStart, end}
	return nil
}

// validBoundary is RFC 2046 5.1.1: 1 to 70 of bchars, not ending in a space.
func validBoundary(b string) bool {
	if len(b) < 1 || len(b) > 70 || b[len(b)-1] == ' ' {
		return false
	}
	for i := 0; i < len(b); i++ {
		c := b[i]
		if !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || strings.IndexByte("'()+_,-./:=? ", c) >= 0) {
			return false
		}
	}
	return true
}
