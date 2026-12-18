package mimeparse

import (
	"io"
	"strings"
)

// The data of IMAP's ENVELOPE and BODYSTRUCTURE (RFC 3501 7.4.2, RFC 9051 7.5.2), built from a description.
// The IMAP slices (M1.16 to M1.19) write them in IMAP syntax; here they are values, nil standing for NIL.

// EnvelopeAddress is one address structure. A group is a start entry (Host nil, Mailbox the group's name),
// its members, and an end entry (all nil).
type EnvelopeAddress struct {
	Name    *string `json:"name"`
	Route   *string `json:"route"` // always nil: a route is obsolete and not kept
	Mailbox *string `json:"mailbox"`
	Host    *string `json:"host"`
}

// Envelope is a message's ENVELOPE. Strings are as in the header (unfolded, RFC 2047 words not decoded), as
// the RFC asks.
type Envelope struct {
	Date      *string           `json:"date"`
	Subject   *string           `json:"subject"`
	From      []EnvelopeAddress `json:"from"`
	Sender    []EnvelopeAddress `json:"sender"`
	ReplyTo   []EnvelopeAddress `json:"reply_to"`
	To        []EnvelopeAddress `json:"to"`
	Cc        []EnvelopeAddress `json:"cc"`
	Bcc       []EnvelopeAddress `json:"bcc"`
	InReplyTo *string           `json:"in_reply_to"`
	MessageID *string           `json:"message_id"`
}

// EnvelopeOf builds the ENVELOPE of a header. Sender and Reply-To default to From when they are absent or
// empty (RFC 3501 7.4.2).
func EnvelopeOf(h *Headers) Envelope {
	e := Envelope{
		From: envelopeAddresses(h.From),
		To:   envelopeAddresses(h.To),
		Cc:   envelopeAddresses(h.Cc),
		Bcc:  envelopeAddresses(h.Bcc),
	}
	e.Sender = envelopeAddresses(h.Sender)
	if e.Sender == nil {
		e.Sender = e.From
	}
	e.ReplyTo = envelopeAddresses(h.ReplyTo)
	if e.ReplyTo == nil {
		e.ReplyTo = e.From
	}
	if h.Date != nil {
		e.Date = &h.Date.Raw
	}
	if h.Subject != nil {
		e.Subject = &h.Subject.Raw
	}
	if h.MessageID != nil {
		e.MessageID = &h.MessageID.Raw
	}
	e.InReplyTo = h.InReplyTo
	return e
}

func envelopeAddresses(l *AddressList) []EnvelopeAddress {
	if l == nil || len(l.Addresses) == 0 && len(l.Groups) == 0 {
		return nil
	}
	var out []EnvelopeAddress
	next := 0
	plain := func(to int) {
		for ; next < to; next++ {
			out = append(out, envelopeAddress(l.Addresses[next]))
		}
	}
	for _, g := range l.Groups {
		plain(g.Start)
		name := g.Name
		out = append(out, EnvelopeAddress{Mailbox: &name})
		plain(g.Start + g.Count)
		out = append(out, EnvelopeAddress{})
	}
	plain(len(l.Addresses))
	return out
}

func envelopeAddress(a Address) EnvelopeAddress {
	e := EnvelopeAddress{}
	if a.Name != nil {
		name := a.Phrase
		e.Name = &name
	}
	at := strings.LastIndexByte(a.Addr, '@')
	if at < 0 { // the address parser never keeps one without "@"
		mailbox := a.Addr
		e.Mailbox = &mailbox
		return e
	}
	mailbox, host := a.Addr[:at], a.Addr[at+1:]
	e.Mailbox, e.Host = &mailbox, &host
	return e
}

// isMessageRoot says whether part i is a message's header: the top level, or an attached message.
func (m *Message) isMessageRoot(i int) bool {
	return i == 0 || i > 0 && i < len(m.Parts) && m.Parts[m.Parts[i].Parent].Kind == KindMessage
}

// Envelope is the ENVELOPE of the top level (part 0) or of an attached message (the child of a message part),
// whose header it reads from r.
func (m *Message) Envelope(r io.ReaderAt, part int, lim Limits) (Envelope, error) {
	if !m.isMessageRoot(part) {
		return Envelope{}, errNotAMessage
	}
	if part == 0 {
		return EnvelopeOf(&m.Headers), nil
	}
	h, _, err := ParseHeaders(r, m.Parts[part].Header, lim)
	if err != nil {
		return Envelope{}, err
	}
	return EnvelopeOf(h), nil
}

// BodyStructure is one part's BODYSTRUCTURE, with the extension data.
type BodyStructure struct {
	Type        string          `json:"type"`
	Subtype     string          `json:"subtype"`
	Params      []Param         `json:"params,omitempty"`
	ID          *string         `json:"id"`
	Description *string         `json:"description"`
	Encoding    string          `json:"encoding"` // upper case, 7BIT when the part declares none
	Size        int64           `json:"size"`     // of the body as it is in the file
	Lines       *int64          `json:"lines,omitempty"`
	Envelope    *Envelope       `json:"envelope,omitempty"` // message/rfc822 and message/global
	Message     *BodyStructure  `json:"message,omitempty"`  // the attached message's own structure
	Parts       []BodyStructure `json:"parts,omitempty"`    // multipart
	MD5         *string         `json:"md5"`
	Disposition *MediaType      `json:"disposition"`
	Language    []string        `json:"language"`
	Location    *string         `json:"location"`
}

// BodyStructure builds the BODYSTRUCTURE of a part, reading the headers of attached messages from r. For the
// whole message, give part 0. A multipart that ended before its first part has no Parts; an encoded
// message/rfc822 (a defect) is a plain leaf with no Envelope: the IMAP writer has to show both validly.
func (m *Message) BodyStructure(r io.ReaderAt, part int, lim Limits) (BodyStructure, error) {
	if part < 0 || part >= len(m.Parts) {
		return BodyStructure{}, errNotAMessage
	}
	pt := &m.Parts[part]
	b := BodyStructure{
		Type:        pt.ContentType.Type,
		Subtype:     pt.ContentType.Subtype,
		Params:      pt.ContentType.Params,
		Encoding:    "7BIT",
		Size:        pt.Body.End - pt.Body.Start,
		Disposition: pt.Disposition,
		Language:    pt.Language,
	}
	if pt.TransferEncoding != "" {
		b.Encoding = strings.ToUpper(pt.TransferEncoding)
	}
	b.ID = nonEmpty(pt.ContentID)
	b.Description = nonEmpty(pt.Description)
	b.MD5 = nonEmpty(pt.MD5)
	b.Location = nonEmpty(pt.Location)
	switch pt.Kind {
	case KindMultipart:
		for _, c := range pt.Children {
			child, err := m.BodyStructure(r, c, lim)
			if err != nil {
				return BodyStructure{}, err
			}
			b.Parts = append(b.Parts, child)
		}
	case KindMessage:
		inner := pt.Children[0]
		env, err := m.Envelope(r, inner, lim)
		if err != nil {
			return BodyStructure{}, err
		}
		structure, err := m.BodyStructure(r, inner, lim)
		if err != nil {
			return BodyStructure{}, err
		}
		lines := pt.Lines
		b.Envelope, b.Message, b.Lines = &env, &structure, &lines
	default:
		if pt.ContentType.Type == "text" {
			lines := pt.Lines
			b.Lines = &lines
		}
	}
	return b, nil
}

func nonEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
