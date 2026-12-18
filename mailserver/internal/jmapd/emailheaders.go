package jmapd

import (
	"net/mail"
	"strings"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/mailtext"
)

// Header fields as JMAP reads them (RFC 8621, 4.1.2 and 4.1.3): the parsed forms of a field's raw value. Texts
// and addresses are read by package mailtext, as the search reads them.

// The parsed forms of a header field (RFC 8621, 4.1.2).
const (
	formRaw              = "asRaw"
	formText             = "asText"
	formAddresses        = "asAddresses"
	formGroupedAddresses = "asGroupedAddresses"
	formMessageIDs       = "asMessageIds"
	formDate             = "asDate"
	formURLs             = "asURLs"
)

// formAllowed says which forms a known field may be read as; any other field may be read as any form.
func formAllowed(name, form string) bool {
	n := strings.ToLower(name)
	switch form {
	case formRaw, formText:
		return true
	case formAddresses, formGroupedAddresses:
		switch n {
		case "from", "sender", "reply-to", "to", "cc", "bcc", "resent-from", "resent-sender", "resent-reply-to", "resent-to", "resent-cc", "resent-bcc":
			return true
		}
	case formMessageIDs:
		switch n {
		case "message-id", "in-reply-to", "references", "resent-message-id":
			return true
		}
	case formDate:
		switch n {
		case "date", "resent-date":
			return true
		}
	case formURLs:
		if strings.HasPrefix(n, "list-") {
			return true
		}
	default:
		return false
	}
	return !knownField(n)
}

// knownField: the fields RFC 5322, 2369, 2919 and 2045 define, which may only be read in the forms they allow.
func knownField(n string) bool {
	switch n {
	case "date", "from", "sender", "reply-to", "to", "cc", "bcc", "message-id", "in-reply-to", "references",
		"subject", "comments", "keywords", "resent-date", "resent-from", "resent-sender", "resent-to", "resent-cc",
		"resent-bcc", "resent-message-id", "resent-reply-to", "return-path", "received", "mime-version",
		"content-type", "content-transfer-encoding", "content-id", "content-description", "content-disposition":
		return true
	}
	return strings.HasPrefix(n, "list-")
}

// headerProperty is a parsed "header:Name[:form][:all]" property.
type headerProperty struct {
	name, form string
	all        bool
}

// parseHeaderProperty reads a "header:" property name; ok is false for a name that is not one.
func parseHeaderProperty(p string) (headerProperty, bool) {
	rest, ok := strings.CutPrefix(p, "header:")
	if !ok {
		return headerProperty{}, false
	}
	parts := strings.Split(rest, ":")
	hp := headerProperty{name: parts[0], form: formRaw}
	if hp.name == "" || len(hp.name) > 255 || len(parts) > 3 {
		return headerProperty{}, false
	}
	for _, c := range []byte(hp.name) {
		if c <= ' ' || c >= 0x7f {
			return headerProperty{}, false
		}
	}
	rest2 := parts[1:]
	if len(rest2) > 0 && rest2[len(rest2)-1] == "all" {
		hp.all = true
		rest2 = rest2[:len(rest2)-1]
	}
	switch len(rest2) {
	case 0:
	case 1:
		hp.form = rest2[0]
	default:
		return headerProperty{}, false
	}
	if !formAllowed(hp.name, hp.form) {
		return headerProperty{}, false
	}
	return hp, true
}

// value is the property's value over a header's fields.
func (hp headerProperty) value(fields []mailtext.Field) any {
	var matches []string
	for _, f := range fields {
		if strings.EqualFold(f.Name, hp.name) {
			matches = append(matches, f.Value)
		}
	}
	if hp.all {
		out := make([]any, len(matches))
		for i, v := range matches {
			out[i] = parseForm(hp.form, v)
		}
		return out
	}
	if len(matches) == 0 {
		return nil
	}
	return parseForm(hp.form, matches[len(matches)-1])
}

// lastField returns a parsed form of the last field of a name, or nil.
func lastField(fields []mailtext.Field, name, form string) any {
	return headerProperty{name: name, form: form}.value(fields)
}

func parseForm(form, raw string) any {
	switch form {
	case formRaw:
		return raw
	case formText:
		return mailtext.AsText(raw)
	case formAddresses:
		return mailtext.AsAddresses(raw)
	case formGroupedAddresses:
		return asGroupedAddresses(raw)
	case formMessageIDs:
		return asMessageIDs(raw)
	case formDate:
		return asDate(raw)
	case formURLs:
		return asURLs(raw)
	}
	return nil
}

type addressGroup struct {
	Name      *string            `json:"name"`
	Addresses []mailtext.Address `json:"addresses"`
}

// asGroupedAddresses keeps the groups, and puts the mailboxes outside any group into groups without a name, in
// order (RFC 8621, 4.1.2.4).
func asGroupedAddresses(raw string) []addressGroup {
	out := []addressGroup{}
	l := mailtext.ParseAddresses(raw)
	if l == nil {
		return out
	}
	inGroup := make([]int, len(l.Addresses)) // 1 + the group index, 0 outside groups
	starts := map[int][]int{}
	for gi, g := range l.Groups {
		for i := g.Start; i < g.Start+g.Count && i < len(l.Addresses); i++ {
			inGroup[i] = gi + 1
		}
		starts[g.Start] = append(starts[g.Start], gi)
	}
	emitGroup := func(gi int) {
		g := l.Groups[gi]
		name := mailtext.AsText(g.Name)
		ag := addressGroup{Name: &name, Addresses: []mailtext.Address{}}
		for i := g.Start; i < g.Start+g.Count && i < len(l.Addresses); i++ {
			ag.Addresses = append(ag.Addresses, mailtext.ToAddress(l.Addresses[i]))
		}
		out = append(out, ag)
	}
	for i := 0; i <= len(l.Addresses); i++ {
		for _, gi := range starts[i] {
			emitGroup(gi)
		}
		if i == len(l.Addresses) {
			break
		}
		if inGroup[i] != 0 {
			continue
		}
		if n := len(out); n == 0 || out[n-1].Name != nil {
			out = append(out, addressGroup{Addresses: []mailtext.Address{}})
		}
		out[len(out)-1].Addresses = append(out[len(out)-1].Addresses, mailtext.ToAddress(l.Addresses[i]))
	}
	return out
}

// skipCFWS skips white space and comments; ok is false for an unclosed comment.
func skipCFWS(s string, i int) (int, bool) {
	for i < len(s) {
		switch c := s[i]; {
		case c == ' ' || c == '\t' || c == '\r' || c == '\n':
			i++
		case c == '(':
			depth := 0
			for i < len(s) {
				switch s[i] {
				case '\\':
					i++
				case '(':
					depth++
				case ')':
					depth--
				}
				i++
				if depth == 0 {
					break
				}
			}
			if depth != 0 {
				return i, false
			}
		default:
			return i, true
		}
	}
	return i, true
}

// bracketed reads a list of "<...>" items, separated by CFWS and, when commas is set, commas. nil when the value
// is anything else.
func bracketed(raw string, commas bool, valid func(string) bool) []string {
	out := []string{}
	i := 0
	for {
		var ok bool
		if i, ok = skipCFWS(raw, i); !ok {
			return nil
		}
		if i >= len(raw) {
			break
		}
		if commas && raw[i] == ',' {
			i++
			continue
		}
		if raw[i] != '<' {
			return nil
		}
		end := strings.IndexByte(raw[i:], '>')
		if end < 0 {
			return nil
		}
		item := raw[i+1 : i+end]
		if !valid(item) {
			return nil
		}
		out = append(out, item)
		i += end + 1
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// asMessageIDs reads msg-ids without their angle brackets (RFC 8621, 4.1.2.5); null when it does not parse.
func asMessageIDs(raw string) any {
	ids := bracketed(mailtext.Unfold(raw), false, func(id string) bool {
		at := strings.IndexByte(id, '@')
		return at > 0 && at < len(id)-1 && !strings.ContainsAny(id, " \t<>")
	})
	if ids == nil {
		return nil
	}
	return ids
}

// asURLs reads a List-* field's URLs (RFC 2369) without their angle brackets (RFC 8621, 4.1.2.7).
func asURLs(raw string) any {
	urls := bracketed(mailtext.Unfold(raw), true, func(u string) bool {
		return u != "" && !strings.ContainsAny(u, " \t<>")
	})
	if urls == nil {
		return nil
	}
	return urls
}

// asDate reads a date-time (RFC 5322) as a JMAP Date with its zone (RFC 8621, 4.1.2.6); null when it does not
// parse.
func asDate(raw string) any {
	t, err := mail.ParseDate(strings.TrimSpace(mailtext.Unfold(raw)))
	if err != nil {
		return nil
	}
	return t.Format(time.RFC3339)
}
