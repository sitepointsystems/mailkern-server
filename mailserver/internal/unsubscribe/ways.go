// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package unsubscribe

import (
	"errors"
	"net/mail"
	"net/url"
	"strings"
)

// OneClickValue is the List-Unsubscribe-Post value that offers one-click (RFC 8058, 3.1).
const OneClickValue = "List-Unsubscribe=One-Click"

// The longest subject and body a mailto: gives the unsubscribe message.
const (
	maxMailtoSubject = 200
	maxMailtoBody    = 2000
)

// Ways are the ways a message offers to unsubscribe, read from its List-Unsubscribe (RFC 2369) and
// List-Unsubscribe-Post (RFC 8058) fields, each "" when it offers none: OneClick the https URI to post to, Mailto
// the first mailto: URI, Link the first http(s) URI for the person's browser.
type Ways struct {
	OneClick, Mailto, Link string
}

// WaysOf reads the two fields' values, unfolded. The URIs are those in angle brackets, in their order, with any white
// space in them taken out (RFC 2369, 2). One-click needs the post field to be exactly the one-click value and an
// https URI in the list (RFC 8058, 3.1): the first https one.
func WaysOf(listUnsubscribe, listUnsubscribePost string) Ways {
	var w Ways
	v := listUnsubscribe
	for {
		open := strings.IndexByte(v, '<')
		if open < 0 {
			break
		}
		end := strings.IndexByte(v[open:], '>')
		if end < 0 {
			break
		}
		uri := strings.Join(strings.Fields(v[open+1:open+end]), "")
		v = v[open+end+1:]
		lower := strings.ToLower(uri)
		switch {
		case strings.HasPrefix(lower, "mailto:") && len(uri) > len("mailto:"):
			if w.Mailto == "" {
				w.Mailto = uri
			}
		case strings.HasPrefix(lower, "https://") && len(uri) > len("https://"):
			if w.OneClick == "" {
				w.OneClick = uri
			}
			if w.Link == "" {
				w.Link = uri
			}
		case strings.HasPrefix(lower, "http://") && len(uri) > len("http://"):
			if w.Link == "" {
				w.Link = uri
			}
		}
	}
	if !strings.EqualFold(strings.TrimSpace(listUnsubscribePost), OneClickValue) {
		w.OneClick = ""
	}
	return w
}

// Mailto is the unsubscribe message a mailto: URI asks for (RFC 6068): one recipient, a subject and a body.
type Mailto struct {
	To, Subject, Body string
}

// ParseMailto reads a mailto: URI. It takes exactly one recipient, from the path and any "to" field together; cc
// and bcc, and every other field, are left out, so the message goes to the one address that asked for it. Without a
// subject or a body, each is "unsubscribe". The subject is one line; both are cut to a short length.
func ParseMailto(raw string) (Mailto, error) {
	if len(raw) > MaxURL || !strings.HasPrefix(strings.ToLower(raw), "mailto:") {
		return Mailto{}, errors.New("unsubscribe: not a mailto: URI")
	}
	rest := raw[len("mailto:"):]
	path, query, _ := strings.Cut(rest, "?")
	// The fields as RFC 6068 has them: '&' between them, percent-encoding, and a '+' that is a plus, not a space.
	var to []string
	add := func(list string) {
		for _, a := range strings.Split(list, ",") {
			if a = strings.TrimSpace(a); a != "" {
				to = append(to, a)
			}
		}
	}
	p, err := url.PathUnescape(path)
	if err != nil {
		return Mailto{}, errors.New("unsubscribe: the mailto: address is not readable")
	}
	add(p)
	m := Mailto{}
	var subject, body bool
	for _, kv := range strings.Split(query, "&") {
		k, v, _ := strings.Cut(kv, "=")
		k, err1 := url.PathUnescape(k)
		v, err2 := url.PathUnescape(v)
		if err1 != nil || err2 != nil {
			return Mailto{}, errors.New("unsubscribe: the mailto: URI is not readable")
		}
		switch strings.ToLower(k) {
		case "to":
			add(v)
		case "subject":
			if !subject {
				m.Subject, subject = v, true
			}
		case "body":
			if !body {
				m.Body, body = v, true
			}
		}
	}
	if len(to) != 1 {
		return Mailto{}, errors.New("unsubscribe: a mailto: URI must name exactly one address")
	}
	addr, err := mail.ParseAddress(to[0])
	if err != nil || addr.Name != "" || !strings.Contains(addr.Address, "@") || strings.ContainsAny(addr.Address, "\r\n<>") {
		return Mailto{}, errors.New("unsubscribe: the mailto: address is not an address")
	}
	m.To = addr.Address
	m.Subject = cut(strings.Join(strings.Fields(m.Subject), " "), maxMailtoSubject)
	if m.Subject == "" {
		m.Subject = "unsubscribe"
	}
	m.Body = cut(strings.TrimSpace(strings.ReplaceAll(m.Body, "\r", "")), maxMailtoBody)
	if m.Body == "" {
		m.Body = "unsubscribe"
	}
	return m, nil
}

// cut shortens s to at most n bytes, at a character boundary.
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n]
}
