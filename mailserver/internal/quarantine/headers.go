package quarantine

import (
	"bytes"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sitepointsystems/mailkern-server/mailserver/mimeparse"
)

// The limits of the header summary (M6.3): what the quarantine screen shows of a held message, so that an owner
// can tell a wanted message from spam without opening it. Only the header section is read, never the body, and
// every value is cut, so an answer stays well under the control plane's 64 KiB.
const (
	// MaxHeaderRead is how much of a held message is read: the header section, or its first part.
	MaxHeaderRead = 256 << 10
	// MaxSubject is the longest subject given, in bytes (RFC 5322's line length).
	MaxSubject = 998
	// MaxAddresses is the most addresses given of one field; the rest of To and Cc are counted in MoreRecipients.
	MaxAddresses = 10
	// MaxName and MaxEmail cut a display name and an address, in bytes.
	MaxName  = 200
	MaxEmail = 254
	// MaxMessageID cuts the Message-ID, in bytes.
	MaxMessageID = 254
)

// Address is one address of the summary.
type Address struct {
	Name  string `json:"name,omitempty"`
	Email string `json:"email"`
}

// Headers is the summary of a held message's header section: the fields a person reads, decoded and cut. A field
// the message does not have is null or an empty list. Cut says the header section was longer than MaxHeaderRead.
type Headers struct {
	Subject        *string   `json:"subject"`
	From           []Address `json:"from"`
	ReplyTo        []Address `json:"reply_to"`
	To             []Address `json:"to"`
	Cc             []Address `json:"cc"`
	MoreRecipients int       `json:"more_recipients"`
	Date           *string   `json:"date"`
	MessageID      *string   `json:"message_id"`
	Cut            bool      `json:"cut"`
}

// Summarize reads the header section at the start of b (the first MaxHeaderRead bytes of a held message, or
// fewer) into Headers. It never fails: a header it cannot read gives an empty summary.
func Summarize(b []byte) Headers {
	out := Headers{From: []Address{}, ReplyTo: []Address{}, To: []Address{}, Cc: []Address{}}
	if len(b) > MaxHeaderRead {
		b = b[:MaxHeaderRead]
	}
	end, complete := headerEnd(b)
	out.Cut = !complete
	lim := mimeparse.DefaultLimits()
	h, _, err := mimeparse.ParseHeaders(bytes.NewReader(b[:end]), mimeparse.Range{Start: 0, End: int64(end)}, lim)
	if err != nil || h == nil {
		return out
	}
	if h.Subject != nil {
		s := clean(h.Subject.Decoded, MaxSubject)
		out.Subject = &s
	}
	if h.Date != nil && h.Date.Valid && h.Date.Time != nil {
		d := h.Date.Time.UTC().Format(time.RFC3339)
		out.Date = &d
	}
	if h.MessageID != nil && h.MessageID.Valid {
		id := clean(h.MessageID.ID, MaxMessageID)
		out.MessageID = &id
	}
	out.From, _ = addresses(h.From)
	out.ReplyTo, _ = addresses(h.ReplyTo)
	var more, more2 int
	out.To, more = addresses(h.To)
	out.Cc, more2 = addresses(h.Cc)
	out.MoreRecipients = more + more2
	return out
}

// headerEnd is where the header section of b ends, before the blank line, and whether that line was found. A
// message that starts with the blank line has no header.
func headerEnd(b []byte) (int, bool) {
	if bytes.HasPrefix(b, []byte("\r\n")) || bytes.HasPrefix(b, []byte("\n")) {
		return 0, true
	}
	for i := 0; i < len(b); i++ {
		if b[i] != '\n' {
			continue
		}
		rest := b[i+1:]
		if bytes.HasPrefix(rest, []byte("\r\n")) || bytes.HasPrefix(rest, []byte("\n")) {
			return i + 1, true
		}
	}
	// no blank line in what was read: the header goes on (or the message has no body); read up to the last line
	if i := bytes.LastIndexByte(b, '\n'); i >= 0 && len(b) == MaxHeaderRead {
		return i + 1, false
	}
	return len(b), len(b) < MaxHeaderRead
}

func addresses(l *mimeparse.AddressList) ([]Address, int) {
	out := []Address{}
	if l == nil {
		return out, 0
	}
	more := l.Dropped
	for _, a := range l.Addresses {
		if len(out) == MaxAddresses {
			more++
			continue
		}
		x := Address{Email: clean(a.Addr, MaxEmail)}
		if a.Name != nil {
			x.Name = clean(a.Name.Decoded, MaxName)
		}
		out = append(out, x)
	}
	return out, more
}

// clean makes s valid UTF-8 without control characters (a tab or a line break becomes a space), trimmed, and cuts
// it to at most max bytes at a character boundary.
func clean(s string, max int) string {
	s = strings.ToValidUTF8(s, "�")
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '\t' || r == '\r' || r == '\n':
			return ' '
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) || r == ' ' || r == ' ':
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if len(s) > max {
		cut := max
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = s[:cut]
	}
	return s
}
