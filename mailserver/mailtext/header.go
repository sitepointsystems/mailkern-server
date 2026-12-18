// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package mailtext

import (
	"bytes"
	"io"
	"net/mail"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/mimeparse"
)

// Field is one header field: its name as written and its raw value (after the colon, folding kept, without the
// line break that ends it).
type Field struct {
	Name, Value string
}

// MaxFieldValue bounds one raw value read from a message (the parser's own field limit is 64 KiB).
const MaxFieldValue = 1 << 20

// ReadFields reads the raw fields of a header from r.
func ReadFields(r io.ReaderAt, fields []mimeparse.Field) []Field {
	out := make([]Field, 0, len(fields))
	for _, f := range fields {
		n := f.Range.End - f.Range.Start
		if n <= 0 || n > MaxFieldValue {
			continue
		}
		buf := make([]byte, n)
		if _, err := r.ReadAt(buf, f.Range.Start); err != nil && err != io.EOF {
			continue
		}
		i := bytes.IndexByte(buf, ':')
		if i < 0 {
			continue
		}
		v := buf[i+1:]
		v = bytes.TrimSuffix(v, []byte("\n"))
		v = bytes.TrimSuffix(v, []byte("\r"))
		out = append(out, Field{Name: f.Name, Value: string(v)})
	}
	return out
}

// LastValue is the raw value of the last field of a name.
func LastValue(fields []Field, name string) (string, bool) {
	for i := len(fields) - 1; i >= 0; i-- {
		if strings.EqualFold(fields[i].Name, name) {
			return fields[i].Value, true
		}
	}
	return "", false
}

// reparse gives a value back to the parser as the value of field name, so there is one parser of mail syntax,
// with its limits.
func reparse(name, raw string) *mimeparse.Headers {
	buf := []byte(name + ":" + raw + "\r\n\r\n")
	h, _, err := mimeparse.ParseHeaders(bytes.NewReader(buf), mimeparse.Range{Start: 0, End: int64(len(buf))}, mimeparse.DefaultLimits())
	if err != nil {
		return nil
	}
	return h
}

// AsText unfolds, decodes RFC 2047 words and trims (RFC 8621, 4.1.2.2).
func AsText(raw string) string {
	if h := reparse("Subject", raw); h != nil && h.Subject != nil {
		return strings.TrimSpace(h.Subject.Decoded)
	}
	return strings.TrimSpace(Unfold(raw))
}

// Unfold takes the line breaks out of a raw value.
func Unfold(s string) string {
	return strings.NewReplacer("\r\n", "", "\n", "", "\r", "").Replace(s)
}

// Address is an EmailAddress of JMAP (RFC 8621, 4.1.2.3).
type Address struct {
	Name  *string `json:"name"`
	Email string  `json:"email"`
}

// ParseAddresses reads a raw value as an address list; nil when the parser refuses it.
func ParseAddresses(raw string) *mimeparse.AddressList {
	h := reparse("To", raw)
	if h == nil {
		return nil
	}
	return h.To
}

// ToAddress is a parsed address with its name decoded and trimmed, nil when it has none.
func ToAddress(a mimeparse.Address) Address {
	e := Address{Email: a.Addr}
	if a.Name != nil && strings.TrimSpace(a.Name.Decoded) != "" {
		n := strings.TrimSpace(a.Name.Decoded)
		e.Name = &n
	}
	return e
}

// AsAddresses is every mailbox of the field, groups flattened (RFC 8621, 4.1.2.3).
func AsAddresses(raw string) []Address {
	out := []Address{}
	if l := ParseAddresses(raw); l != nil {
		for _, a := range l.Addresses {
			out = append(out, ToAddress(a))
		}
	}
	return out
}

// addressText is an address field's names and addresses for a filter, and its first name or address for a sort,
// both in lower case.
func addressText(fields []Field, name string) (all, key string) {
	raw, ok := LastValue(fields, name)
	if !ok {
		return "", ""
	}
	var b strings.Builder
	for i, a := range AsAddresses(raw) {
		if a.Name != nil {
			b.WriteString(*a.Name)
			b.WriteByte(' ')
		}
		b.WriteString(a.Email)
		b.WriteString(", ")
		if i == 0 {
			key = a.Email
			if a.Name != nil {
				key = *a.Name
			}
		}
	}
	return strings.ToLower(b.String()), strings.ToLower(key)
}

// sentAt is a message's Date as a time, for sorting and filtering.
func sentAt(fields []Field) (time.Time, bool) {
	raw, ok := LastValue(fields, "Date")
	if !ok {
		return time.Time{}, false
	}
	t, err := mail.ParseDate(strings.TrimSpace(Unfold(raw)))
	return t, err == nil
}

// BaseSubject strips the reply and forward marks of RFC 5256, 2.1, in a simple form, and lower-cases.
func BaseSubject(s string) string {
	s = strings.ToLower(Collapse(s))
	for {
		before := s
		s = strings.TrimSpace(s)
		s = strings.TrimSuffix(s, "(fwd)")
		for _, p := range []string{"re:", "fw:", "fwd:"} {
			s = strings.TrimPrefix(s, p)
		}
		if strings.HasPrefix(s, "[") {
			if end := strings.IndexByte(s, ']'); end > 0 && end < len(s)-1 {
				s = s[end+1:]
			}
		}
		s = strings.TrimSpace(s)
		if s == before {
			return s
		}
	}
}
