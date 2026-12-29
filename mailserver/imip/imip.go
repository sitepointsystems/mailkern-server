// Package imip carries calendar scheduling by mail: iMIP, RFC 6047 (M7.5b, work item #516; docs/MAILSERVER.md
// section 7). It stands on the iCalendar parser (package ical), the MIME parser (package mimeparse) and the Go
// standard library only.
//
// Read finds the iTIP object (RFC 5546) in a received message: the first text/calendar part that is not inside
// an attached message (a forwarded invitation is never applied), with METHOD REQUEST, CANCEL or REPLY, within
// hard limits, together with the address of the message's one From. What may be done with it (is the sender the
// organizer, did the mail pass DMARC) is decided by its caller, package caldav, with Trust.
//
// Build writes the mail that carries an iTIP object to one recipient: multipart/alternative with a short plain
// text for people and the text/calendar part (with its method parameter) that calendar programs read, as Gmail,
// Outlook and Apple Calendar send and understand it.
package imip

import (
	"errors"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/sitepointsystems/mailkern-server/mailserver/ical"
	"github.com/sitepointsystems/mailkern-server/mailserver/mimeparse"
)

// The methods applied to a calendar. PUBLISH, ADD, REFRESH, COUNTER and DECLINECOUNTER are left in the mail.
const (
	MethodRequest = "REQUEST"
	MethodCancel  = "CANCEL"
	MethodReply   = "REPLY"
)

// Limits on what Read takes. Each is a hard limit; beyond it the part is refused and the mail stays as it is.
const (
	// MaxObject is the most bytes of a decoded iTIP object (CalDAV's largest resource is 1 MiB by default).
	MaxObject = 1 << 20
	// MaxMessage is the largest message looked into at all.
	MaxMessage = 32 << 20
	// MaxComponents is the most events, to-dos and journals one object may carry (a master and its overrides).
	MaxComponents = 500
	// MaxCalendarParts is how many text/calendar parts are looked at; only the first one usable counts.
	MaxCalendarParts = 4
)

// Message is the iTIP object of a received mail.
type Message struct {
	Method string
	// Calendar is the VCALENDAR, METHOD included, valid by ical.Validate.
	Calendar *ical.Component
	// From is the address of the mail's one From field, lower case; empty when there is not exactly one.
	From string
	// List says that the mail calls itself list mail: a List-Id or List-Post field, or Precedence: list. A mail
	// without them can still come from a list.
	List bool
	// Size is the decoded object's size.
	Size int
}

// Refusal is an iTIP part that was found but not taken: Reason says why, in words for the log.
type Refusal struct{ Reason string }

func (r *Refusal) Error() string { return "imip: refused: " + r.Reason }

// ErrNone is a message without an iTIP part to apply.
var ErrNone = errors.New("imip: no calendar scheduling part")

// Read finds the iTIP object of the message in the first size bytes of r. It returns ErrNone when there is none,
// a *Refusal when there is one beyond a limit or not valid, and any other error when r cannot be read.
func Read(r io.ReaderAt, size int64) (*Message, error) {
	if size > MaxMessage {
		return nil, ErrNone
	}
	msg, err := mimeparse.Parse(r, size, mimeparse.DefaultLimits())
	if err != nil {
		var ref *mimeparse.Refusal
		if errors.As(err, &ref) {
			return nil, ErrNone
		}
		return nil, err
	}
	seen := 0
	var first error = ErrNone
	for _, pt := range msg.Parts {
		if pt.Kind != mimeparse.KindLeaf || pt.ContentType.Type != "text" || pt.ContentType.Subtype != "calendar" || insideMessage(msg, pt) {
			continue
		}
		if seen++; seen > MaxCalendarParts {
			break
		}
		m, err := readPart(r, pt)
		if err == nil {
			m.From = fromAddress(msg)
			if m.List, err = listMail(r, msg); err != nil {
				return nil, err
			}
			return m, nil
		}
		if errors.Is(first, ErrNone) && !errors.Is(err, ErrNone) {
			first = err
		}
	}
	return nil, first
}

// insideMessage reports whether pt is part of an attached message (message/rfc822 and its kind).
func insideMessage(msg *mimeparse.Message, pt mimeparse.Part) bool {
	for p := pt.Parent; p >= 0 && p < len(msg.Parts); p = msg.Parts[p].Parent {
		if msg.Parts[p].Kind == mimeparse.KindMessage {
			return true
		}
	}
	return false
}

func readPart(r io.ReaderAt, pt mimeparse.Part) (*Message, error) {
	if cs, ok := pt.ContentType.Param("charset"); ok && !strings.EqualFold(cs, "utf-8") && !strings.EqualFold(cs, "us-ascii") {
		return nil, &Refusal{"a charset other than UTF-8"}
	}
	body, err := mimeparse.DecodeBody(r, pt, MaxObject)
	if err != nil {
		return nil, err
	}
	switch {
	case body.Undecoded:
		return nil, &Refusal{"an unknown transfer encoding"}
	case body.Truncated:
		return nil, &Refusal{"the calendar object is larger than 1 MiB"}
	case !utf8.Valid(body.Data):
		return nil, &Refusal{"the calendar object is not UTF-8"}
	}
	cal, err := ical.Parse(body.Data)
	if err != nil {
		return nil, &Refusal{"the calendar object does not parse"}
	}
	if err := ical.Validate(cal); err != nil {
		return nil, &Refusal{"the calendar object is not valid"}
	}
	mp := cal.PropsNamed("METHOD")
	if len(mp) != 1 {
		return nil, ErrNone // no METHOD: a calendar file, not a scheduling message
	}
	method := strings.ToUpper(mp[0].Value)
	if cm, ok := pt.ContentType.Param("method"); ok && !strings.EqualFold(cm, method) {
		return nil, &Refusal{"the method parameter and METHOD differ"} // RFC 6047 section 2.4
	}
	switch method {
	case MethodRequest, MethodCancel, MethodReply:
	default:
		return nil, ErrNone
	}
	n := 0
	uid := ""
	for _, c := range cal.Children {
		if !scheduled(c.Name) {
			continue
		}
		if n++; n > MaxComponents {
			return nil, &Refusal{"too many components"}
		}
		p := c.Prop("UID")
		if p == nil || p.Value == "" || uid != "" && p.Value != uid {
			return nil, &Refusal{"the components do not share one UID"}
		}
		uid = p.Value
	}
	if n == 0 {
		return nil, &Refusal{"no event, to-do or journal"}
	}
	return &Message{Method: method, Calendar: cal, Size: len(body.Data)}, nil
}

func scheduled(name string) bool { return name == "VEVENT" || name == "VTODO" || name == "VJOURNAL" }

// fromAddress is the address of the message's one From, lower case, or "" when there is not exactly one.
func fromAddress(msg *mimeparse.Message) string {
	if msg.FromFields != 1 || msg.From == nil || msg.From.Malformed || len(msg.From.Addresses) != 1 {
		return ""
	}
	a := msg.From.Addresses[0].Addr
	if strings.Count(a, "@") != 1 || strings.ContainsAny(a, "\" \t\r\n<>") {
		return ""
	}
	return strings.ToLower(a)
}

// maxPrecedence is how much of a Precedence field is read.
const maxPrecedence = 1 << 10

// listMail reports whether the message's own header says it is list mail (RFC 2919, RFC 2369 and the older
// Precedence: list).
func listMail(r io.ReaderAt, msg *mimeparse.Message) (bool, error) {
	for _, f := range msg.Fields {
		switch {
		case strings.EqualFold(f.Name, "List-Id"), strings.EqualFold(f.Name, "List-Post"):
			return true, nil
		case strings.EqualFold(f.Name, "Precedence"):
			raw, err := io.ReadAll(io.NewSectionReader(r, f.Range.Start, min(f.Range.End-f.Range.Start, maxPrecedence)))
			if err != nil {
				return false, err
			}
			_, value, _ := strings.Cut(string(raw), ":")
			if w := strings.Fields(value); len(w) > 0 && strings.EqualFold(w[0], "list") {
				return true, nil
			}
		}
	}
	return false, nil
}

// Trust is what the receiving checks said about the mail's author (its From address).
type Trust int

const (
	// TrustNone: no check says either way (no DMARC record for the domain, or none made).
	TrustNone Trust = iota
	// TrustPass: an authenticated submission by the address, or DMARC pass for its domain.
	TrustPass
	// TrustFail: DMARC failed for the From domain.
	TrustFail
)

// DMARC is one author domain's DMARC result as the spool's envelope has it.
type DMARC struct {
	Domain string
	Result string
}

// Judge says how far from, the mail's From address, is to be trusted. submitter is the address of the account of
// this server that sent the mail (an authenticated submission), mailFrom the envelope sender: then only a From
// that is the envelope sender passes, as submission checked that the account may use it. Otherwise DMARC decides
// for the From domain.
func Judge(from, submitter, mailFrom string, dmarc []DMARC) Trust {
	if from == "" {
		return TrustFail
	}
	if submitter != "" {
		if strings.EqualFold(from, mailFrom) {
			return TrustPass
		}
		return TrustFail
	}
	_, domain, _ := strings.Cut(from, "@")
	t := TrustNone
	for _, d := range dmarc {
		if !strings.EqualFold(d.Domain, domain) {
			continue
		}
		switch strings.ToLower(d.Result) {
		case "pass":
			if t == TrustNone {
				t = TrustPass
			}
		case "fail":
			t = TrustFail
		}
	}
	return t
}
