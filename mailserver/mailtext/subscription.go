// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package mailtext

import (
	"strings"
)

// What the subscriptions view (#1156, slice S1) needs of a message, read when the message is indexed: whether it
// offers a way to unsubscribe, who sent it, and whether it failed the sender checks.

// MaxSenderBytes is the longest sender address a summary keeps (RFC 5321, 4.5.3.1.3: a path of 256 octets with its
// angle brackets). A longer one is no sender the view can list.
const MaxSenderBytes = 254

// subscriptionOf fills in the summary's subscription fields.
func subscriptionOf(fields []Field, s *Summary) {
	s.FailedChecks = failedChecks(fields)
	raw, ok := LastValue(fields, "List-Unsubscribe")
	if !ok || !offersUnsubscribe(raw) {
		return
	}
	from, ok := LastValue(fields, "From")
	if !ok {
		return
	}
	list := AsAddresses(from)
	if len(list) == 0 {
		return
	}
	addr := strings.ToLower(list[0].Email)
	if addr == "" || len(addr) > MaxSenderBytes || !strings.Contains(addr, "@") {
		return
	}
	s.Unsubscribe, s.Sender = true, addr
	if list[0].Name != nil {
		s.SenderName = strings.TrimSpace(*list[0].Name)
	}
}

// offersUnsubscribe reports whether a List-Unsubscribe value (RFC 2369, 2.1) holds a URI in angle brackets: a
// mailto: or an http(s) one, the ways slice S2 can use.
func offersUnsubscribe(raw string) bool {
	v := Unfold(raw)
	for {
		open := strings.IndexByte(v, '<')
		if open < 0 {
			return false
		}
		end := strings.IndexByte(v[open:], '>')
		if end < 0 {
			return false
		}
		uri := strings.ToLower(strings.TrimSpace(v[open+1 : open+end]))
		if strings.HasPrefix(uri, "mailto:") && len(uri) > len("mailto:") ||
			strings.HasPrefix(uri, "https://") && len(uri) > len("https://") ||
			strings.HasPrefix(uri, "http://") && len(uri) > len("http://") {
			return true
		}
		v = v[open+end+1:]
	}
}

// failedChecks reports whether the topmost Authentication-Results field (RFC 8601) says the sender failed: DMARC
// failed, or, without a DMARC pass and without a DKIM pass, SPF failed. Only the topmost field counts: it is the
// one the receiving server wrote (ours for mail received here, the provider's for a linked account's), above any a
// sender put into the message. A message without one has not failed.
func failedChecks(fields []Field) bool {
	raw, ok := firstValue(fields, "Authentication-Results")
	if !ok {
		return false
	}
	results := map[string][]string{}
	parts := resultParts(Unfold(raw))
	for _, p := range parts[1:] { // the first is the authserv-id
		method, rest, ok := strings.Cut(strings.TrimSpace(p), "=")
		if !ok {
			continue
		}
		result := ""
		if words := strings.Fields(rest); len(words) > 0 { // any white space ends it, a folded field's tab too
			result = words[0]
		}
		method, result = strings.ToLower(strings.TrimSpace(method)), strings.ToLower(result)
		results[method] = append(results[method], result)
	}
	has := func(method, result string) bool {
		for _, r := range results[method] {
			if r == result {
				return true
			}
		}
		return false
	}
	switch {
	case has("dmarc", "fail"):
		return true
	case has("dmarc", "pass") || has("dkim", "pass"):
		return false
	default:
		return has("spf", "fail")
	}
}

// firstValue is the value of the first field of that name, the topmost.
func firstValue(fields []Field, name string) (string, bool) {
	for _, f := range fields {
		if strings.EqualFold(f.Name, name) {
			return f.Value, true
		}
	}
	return "", false
}

// resultParts splits a field's value at each ';' that is neither in a comment (RFC 5322, 3.2.2; nested ones and
// quoted pairs in them too) nor in a quoted string, and takes the comments out; a quoted string is kept as it is. So
// a ';' inside a quoted value, such as smtp.mailfrom="a;dkim=pass b"@example.com, starts no result. A '"' that no
// other closes starts no quoted string: it and every '"' after it are plain characters, so a broken value hides no
// ';' from the split.
func resultParts(v string) []string {
	var parts []string
	var b strings.Builder
	depth, quoted, quotes := 0, false, true
	for i := 0; i < len(v); i++ {
		c := v[i]
		switch {
		case c == '\\' && (depth > 0 || quoted):
			if depth == 0 {
				b.WriteByte(c)
				if i+1 < len(v) {
					b.WriteByte(v[i+1])
				}
			}
			i++
		case quoted:
			b.WriteByte(c)
			if c == '"' {
				quoted = false
			}
		case c == '(':
			depth++
		case c == ')' && depth > 0:
			depth--
		case depth > 0:
		case c == ';':
			parts = append(parts, b.String())
			b.Reset()
		default:
			if c == '"' && quotes {
				if closes(v[i+1:]) {
					quoted = true
				} else {
					quotes = false
				}
			}
			b.WriteByte(c)
		}
	}
	return append(parts, b.String())
}

// closes reports whether the rest of a quoted string, v, has its closing '"'.
func closes(v string) bool {
	for i := 0; i < len(v); i++ {
		switch v[i] {
		case '\\':
			i++
		case '"':
			return true
		}
	}
	return false
}
