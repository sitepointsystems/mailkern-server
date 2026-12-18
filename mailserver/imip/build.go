package imip

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"mime"
	"mime/quotedprintable"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/sitepointsystems/mailkern-server/mailserver/ical"
)

// Outgoing is what Build needs.
type Outgoing struct {
	// From is the sender's address: the organizer for a request or cancellation, the attendee for a reply.
	From string
	// To is the recipient's address.
	To string
	// Calendar is the iTIP object, METHOD included.
	Calendar *ical.Component
	// Now is the mail's Date.
	Now time.Time
}

// maxSubject is the most characters of the event's summary in the subject.
const maxSubject = 120

var errAddress = errors.New("imip: an address is not usable in a header")

// Build writes the mail for o: CRLF line ends, no line over 998 bytes, every value from the object encoded.
func Build(o Outgoing) ([]byte, error) {
	if !headerAddress(o.From) || !headerAddress(o.To) {
		return nil, errAddress
	}
	mp := o.Calendar.PropsNamed("METHOD")
	if len(mp) != 1 {
		return nil, errors.New("imip: the object has no METHOD")
	}
	method := strings.ToUpper(mp[0].Value)
	data, err := o.Calendar.Encode()
	if err != nil {
		return nil, err
	}
	var comp *ical.Component
	for _, c := range o.Calendar.Children {
		if scheduled(c.Name) {
			comp = c
			break
		}
	}
	if comp == nil {
		return nil, errors.New("imip: the object has no event, to-do or journal")
	}
	summary := cleanLine(textOf(comp, "SUMMARY"), maxSubject)
	if summary == "" {
		summary = "(no title)"
	}

	boundary := randomHex(16)
	var b bytes.Buffer
	_, domain, _ := strings.Cut(o.From, "@")
	b.WriteString("From: <" + o.From + ">\r\n")
	b.WriteString("To: <" + o.To + ">\r\n")
	// encoded words are at most 75 characters each: one to a line keeps every line short
	subj := strings.ReplaceAll(mime.QEncoding.Encode("utf-8", subject(method, comp, o.From, summary)), "?= =?", "?=\r\n =?")
	b.WriteString("Subject: " + subj + "\r\n")
	b.WriteString("Date: " + o.Now.UTC().Format(time.RFC1123Z) + "\r\n")
	b.WriteString("Message-ID: <" + randomHex(16) + "@" + domain + ">\r\n")
	b.WriteString("MIME-Version: 1.0\r\n")
	b.WriteString("Content-Type: multipart/alternative; boundary=\"" + boundary + "\"\r\n")
	b.WriteString("\r\n")

	b.WriteString("--" + boundary + "\r\n")
	b.WriteString("Content-Type: text/plain; charset=utf-8\r\n")
	b.WriteString("Content-Transfer-Encoding: quoted-printable\r\n\r\n")
	qp := quotedprintable.NewWriter(&b)
	if _, err := qp.Write([]byte(plainText(method, comp, o.From, summary))); err != nil {
		return nil, err
	}
	if err := qp.Close(); err != nil {
		return nil, err
	}
	b.WriteString("\r\n--" + boundary + "\r\n")
	b.WriteString("Content-Type: text/calendar; charset=utf-8; method=" + method + "\r\n")
	b.WriteString("Content-Transfer-Encoding: base64\r\n\r\n")
	enc := base64.StdEncoding.EncodeToString(data)
	for len(enc) > 76 {
		b.WriteString(enc[:76] + "\r\n")
		enc = enc[76:]
	}
	b.WriteString(enc + "\r\n")
	b.WriteString("--" + boundary + "--\r\n")
	return b.Bytes(), nil
}

// headerAddress accepts an address that can be written in angle brackets as it is.
func headerAddress(a string) bool {
	if a == "" || len(a) > 254 || strings.Count(a, "@") != 1 || a[0] == '@' || a[len(a)-1] == '@' {
		return false
	}
	for i := 0; i < len(a); i++ {
		if c := a[i]; c <= ' ' || c >= 0x7f || strings.IndexByte("<>()[]\\,;:\"", c) >= 0 {
			return false
		}
	}
	return true
}

// subject is the mail's subject: what the message is, then the event's summary.
func subject(method string, comp *ical.Component, from, summary string) string {
	switch method {
	case MethodCancel:
		return "Cancelled: " + summary
	case MethodReply:
		switch replyStatus(comp, from) {
		case "ACCEPTED":
			return "Accepted: " + summary
		case "TENTATIVE":
			return "Tentative: " + summary
		case "DECLINED":
			return "Declined: " + summary
		}
		return "Reply: " + summary
	}
	if p := comp.Prop("SEQUENCE"); p != nil {
		if n, err := strconv.Atoi(p.Value); err == nil && n > 0 {
			return "Updated invitation: " + summary
		}
	}
	return "Invitation: " + summary
}

// replyStatus is the PARTSTAT of the attendee from in a reply.
func replyStatus(comp *ical.Component, from string) string {
	for _, a := range comp.PropsNamed("ATTENDEE") {
		if strings.EqualFold(strings.TrimPrefix(strings.ToLower(a.Value), "mailto:"), from) {
			v, _ := a.Param("PARTSTAT")
			return strings.ToUpper(v)
		}
	}
	return ""
}

// plainText is the part people read: what it is, when and where, and that the calendar program answers it.
func plainText(method string, comp *ical.Component, from, summary string) string {
	var b strings.Builder
	switch method {
	case MethodCancel:
		b.WriteString(from + " has cancelled this event.\r\n\r\n")
	case MethodReply:
		switch replyStatus(comp, from) {
		case "ACCEPTED":
			b.WriteString(from + " has accepted.\r\n\r\n")
		case "TENTATIVE":
			b.WriteString(from + " has answered maybe.\r\n\r\n")
		case "DECLINED":
			b.WriteString(from + " has declined.\r\n\r\n")
		default:
			b.WriteString(from + " has answered.\r\n\r\n")
		}
	default:
		b.WriteString(from + " invites you.\r\n\r\n")
	}
	b.WriteString("What: " + summary + "\r\n")
	if p := comp.Prop("DTSTART"); p != nil {
		if dt, err := p.DateTime(); err == nil {
			b.WriteString("When: " + when(dt) + "\r\n")
		}
	}
	if loc := cleanLine(textOf(comp, "LOCATION"), 200); loc != "" {
		b.WriteString("Where: " + loc + "\r\n")
	}
	if method == MethodRequest {
		b.WriteString("\r\nYour calendar program shows this invitation with Accept, Maybe and Decline.\r\n")
	}
	return b.String()
}

// when writes a start as people read it; the zone is named, not converted.
func when(dt ical.DateTime) string {
	s := dt.String()
	if len(s) >= 8 {
		out := s[:4] + "-" + s[4:6] + "-" + s[6:8]
		if len(s) >= 15 && s[8] == 'T' {
			out += " " + s[9:11] + ":" + s[11:13]
			if strings.HasSuffix(s, "Z") {
				out += " UTC"
			} else if dt.TZID != "" {
				out += " (" + cleanLine(dt.TZID, 64) + ")"
			}
		}
		return out
	}
	return s
}

func textOf(c *ical.Component, name string) string {
	p := c.Prop(name)
	if p == nil {
		return ""
	}
	return ical.UnescapeText(p.Value)
}

// cleanLine is s on one line: controls become spaces, runs of space one, cut at max characters.
func cleanLine(s string, max int) string {
	var b strings.Builder
	n := 0
	space := false
	for _, r := range s {
		if unicode.IsControl(r) || unicode.IsSpace(r) || r == ' ' || r == ' ' {
			space = b.Len() > 0
			continue
		}
		if space {
			b.WriteByte(' ')
			n++
			space = false
		}
		if n >= max {
			b.WriteString("…")
			break
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}

func randomHex(n int) string {
	buf := make([]byte, n)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}
