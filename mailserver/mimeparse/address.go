package mimeparse

import "strings"

// AddressList is an address field. Raw is always kept. When the list does not parse, Malformed is set,
// Addresses holds the addresses read before the error (never a silent truncation: the defect names the field),
// and the rules can still read Raw.
type AddressList struct {
	Raw       string    `json:"raw"`
	Addresses []Address `json:"addresses"`
	Groups    []Group   `json:"groups,omitempty"`
	Dropped   int       `json:"dropped,omitempty"` // addresses parsed but not kept, over maxAddresses
	Malformed bool      `json:"malformed,omitempty"`
}

// Group is a group of the list (RFC 5322 3.4): its members are Addresses[Start:Start+Count]. An empty group,
// such as "undisclosed-recipients:;", has Count 0. Name is the phrase as IMAP returns it (see Address.Phrase).
type Group struct {
	Name  string `json:"name"`
	Start int    `json:"start"`
	Count int    `json:"count"`
}

// Address is one mailbox. Addr is local-part@domain as written (a quoted local part keeps its quotes).
type Address struct {
	Name   *Text  `json:"name,omitempty"`   // the display name, nil when there is none
	Phrase string `json:"phrase,omitempty"` // the display name unquoted but not RFC 2047 decoded, for IMAP's ENVELOPE
	Addr   string `json:"addr"`
	Group  string `json:"group,omitempty"` // the group it was listed in, raw
}

// The description keeps at most maxAddresses addresses of one field and maxTotalAddresses of one message; the
// rest are parsed (so a bad one is still found) and counted in Dropped. A 64 KiB field can hold 16,000
// addresses: kept, 5 such fields would cost megabytes.
const (
	maxAddresses      = 1000
	maxTotalAddresses = 5000
)

// maxCommentDepth bounds nested comments; deeper is a syntax error, not a recursion.
const maxCommentDepth = 64

// addrParser reads RFC 5322 section 3.4 address lists, the obsolete forms of section 4.4 included (empty list
// elements, CFWS between the parts of an address, a route in angle brackets). UTF-8 is allowed in atoms and
// quoted strings (RFC 6532); the header-level defect eight_bit_in_header already records it. It never
// backtracks more than once per address, so the work is linear in the field.
type addrParser struct {
	s    string
	i    int
	dec  *textDecoder
	list *AddressList
	room int // addresses the list may still keep
}

// parseAddressList parses raw, keeping at most room addresses. ok is false when it does not parse, or holds no
// address and no group.
func parseAddressList(raw string, dec *textDecoder, room int) (*AddressList, bool) {
	p := &addrParser{s: raw, dec: dec, room: room, list: &AddressList{Raw: raw, Addresses: []Address{}}}
	ok := p.list1()
	l := p.list
	ok = ok && (len(l.Addresses)+l.Dropped > 0 || len(l.Groups) > 0)
	l.Malformed = !ok
	return l, ok
}

func (p *addrParser) list1() bool {
	for {
		if !p.skipCFWS() {
			return false
		}
		if p.done() {
			return true
		}
		if p.s[p.i] == ',' {
			p.i++
			continue
		}
		if _, ok := p.address(true, ""); !ok {
			return false
		}
		if !p.skipCFWS() {
			return false
		}
		if p.done() {
			return true
		}
		if p.s[p.i] != ',' {
			return false
		}
		p.i++
	}
}

func (p *addrParser) done() bool { return p.i >= len(p.s) }

func (p *addrParser) peek(c byte) bool { return p.i < len(p.s) && p.s[p.i] == c }

func (p *addrParser) keep(a Address) {
	if p.room <= 0 {
		p.list.Dropped++
		return
	}
	p.room--
	p.list.Addresses = append(p.list.Addresses, a)
}

// address reads a mailbox, or a group where groups are allowed, and keeps what it read. isGroup says it met a
// group.
func (p *addrParser) address(allowGroup bool, group string) (isGroup, ok bool) {
	start := p.i
	if !p.peek('<') {
		name, nameRaw, ok := p.phrase()
		if ok && p.skipCFWS() {
			switch {
			case p.peek('<'):
				addr, ok := p.angle()
				if !ok {
					return false, false
				}
				p.keep(Address{Name: p.displayName(nameRaw, name), Phrase: phraseText(name), Addr: addr, Group: group})
				return false, true
			case p.peek(':'):
				if !allowGroup {
					return true, false
				}
				p.i++
				return true, p.group(nameRaw, phraseText(name))
			}
		}
		p.i = start
		addr, ok := p.addrSpec()
		if !ok {
			return false, false
		}
		p.keep(Address{Addr: addr, Group: group})
		return false, true
	}
	addr, ok := p.angle()
	if !ok {
		return false, false
	}
	p.keep(Address{Addr: addr, Group: group})
	return false, true
}

// group reads the mailbox list of a group up to its ";".
func (p *addrParser) group(raw, phrase string) bool {
	g := Group{Name: phrase, Start: len(p.list.Addresses)}
	defer func() {
		g.Count = len(p.list.Addresses) - g.Start
		p.list.Groups = append(p.list.Groups, g)
	}()
	for {
		if !p.skipCFWS() || p.done() {
			return false
		}
		switch p.s[p.i] {
		case ';':
			p.i++
			return true
		case ',':
			p.i++
			continue
		}
		if _, ok := p.address(false, raw); !ok {
			return false
		}
		if !p.skipCFWS() || p.done() {
			return false
		}
		switch p.s[p.i] {
		case ',':
			p.i++
		case ';':
		default:
			return false
		}
	}
}

// phraseText is a phrase as IMAP's ENVELOPE returns it: the words joined by one space, quoted strings unquoted,
// encoded words left as written.
func phraseText(words []word) string {
	var b strings.Builder
	for i, w := range words {
		if i > 0 && !(w.text == "." && !w.quoted) {
			b.WriteByte(' ')
		}
		b.WriteString(w.text)
	}
	return b.String()
}

// word is one word of a phrase: an atom, possibly an encoded word, or a quoted string's content.
type word struct {
	text   string
	quoted bool
}

// phrase reads a display name (RFC 5322 3.2.5, with the obsolete "." of 4.1). It returns the words and the raw
// text from the first word to the last.
func (p *addrParser) phrase() ([]word, string, bool) {
	var words []word
	first, last := -1, -1
	for {
		if !p.skipCFWS() {
			return nil, "", false
		}
		if p.done() {
			break
		}
		at := p.i
		switch c := p.s[p.i]; {
		case c == '"':
			q, ok := p.quoted()
			if !ok {
				return nil, "", false
			}
			words = append(words, word{q, true})
		case c == '.' && len(words) > 0:
			p.i++
			words = append(words, word{".", false})
		case isAtext(c):
			words = append(words, word{p.atom(), false})
		default:
			if first < 0 {
				return nil, "", false
			}
			return words, p.s[first:last], true
		}
		if first < 0 {
			first = at
		}
		last = p.i
	}
	if first < 0 {
		return nil, "", false
	}
	return words, p.s[first:last], true
}

// displayName decodes a phrase: encoded words only as whole atoms (RFC 2047 section 5(3); not inside quoted
// strings), the white space between two encoded words dropped, other words joined by one space.
func (p *addrParser) displayName(raw string, words []word) *Text {
	d := &textDecoder{}
	prevEncoded := false
	for i, w := range words {
		var decoded string
		ok := false
		if !w.quoted {
			decoded, ok = d.word(w.text)
		}
		if i > 0 && !(ok && prevEncoded) && !(w.text == "." && !w.quoted) {
			d.write(" ")
		}
		if ok {
			d.write(decoded)
		} else {
			d.write(w.text)
		}
		prevEncoded = ok
	}
	p.dec.bad = p.dec.bad || d.bad
	p.dec.ctl = p.dec.ctl || d.ctl
	t := d.text(raw)
	return &t
}

// angle reads "<" [route] addr-spec ">".
func (p *addrParser) angle() (string, bool) {
	p.i++ // "<"
	if !p.skipCFWS() {
		return "", false
	}
	if p.peek('@') { // obs-route: "@" domain *("," [CFWS] ["@" domain]) ":"
		for {
			if p.peek('@') {
				p.i++
				if _, ok := p.domain(); !ok {
					return "", false
				}
			}
			if !p.skipCFWS() {
				return "", false
			}
			if p.peek(',') {
				p.i++
				if !p.skipCFWS() {
					return "", false
				}
				continue
			}
			if !p.peek(':') {
				return "", false
			}
			p.i++
			break
		}
	}
	addr, ok := p.addrSpec()
	if !ok || !p.skipCFWS() || !p.peek('>') {
		return "", false
	}
	p.i++
	return addr, true
}

// addrSpec reads local-part "@" domain.
func (p *addrParser) addrSpec() (string, bool) {
	var b strings.Builder
	for {
		if !p.skipCFWS() || p.done() {
			return "", false
		}
		switch c := p.s[p.i]; {
		case c == '"':
			start := p.i
			if _, ok := p.quoted(); !ok {
				return "", false
			}
			b.WriteString(p.s[start:p.i])
		case isAtext(c):
			b.WriteString(p.atom())
		default:
			return "", false
		}
		if !p.skipCFWS() {
			return "", false
		}
		if !p.peek('.') {
			break
		}
		p.i++
		b.WriteByte('.')
	}
	if !p.peek('@') {
		return "", false
	}
	p.i++
	domain, ok := p.domain()
	if !ok {
		return "", false
	}
	b.WriteByte('@')
	b.WriteString(domain)
	return b.String(), true
}

// domain reads a dot-atom or a domain literal.
func (p *addrParser) domain() (string, bool) {
	if !p.skipCFWS() || p.done() {
		return "", false
	}
	if p.peek('[') {
		start := p.i
		p.i++
		for !p.done() && p.s[p.i] != ']' {
			c := p.s[p.i]
			if c == '[' || c == '\\' || c < 0x20 || c == 0x7f {
				return "", false
			}
			p.i++
		}
		if p.done() {
			return "", false
		}
		p.i++
		return p.s[start:p.i], true
	}
	var b strings.Builder
	for {
		if p.done() || !isAtext(p.s[p.i]) {
			return "", false
		}
		b.WriteString(p.atom())
		if !p.skipCFWS() {
			return "", false
		}
		if !p.peek('.') {
			return b.String(), true
		}
		p.i++
		b.WriteByte('.')
		if !p.skipCFWS() {
			return "", false
		}
	}
}

func (p *addrParser) atom() string {
	start := p.i
	for !p.done() && isAtext(p.s[p.i]) {
		p.i++
	}
	return p.s[start:p.i]
}

// quoted reads a quoted string and returns its content with the quoting removed.
func (p *addrParser) quoted() (string, bool) {
	p.i++ // the opening quote
	var b strings.Builder
	for !p.done() {
		switch c := p.s[p.i]; {
		case c == '"':
			p.i++
			return b.String(), true
		case c == '\\':
			if p.i+1 >= len(p.s) {
				return "", false
			}
			next := p.s[p.i+1]
			if next < 0x20 && next != '\t' || next == 0x7f {
				return "", false
			}
			b.WriteByte(next)
			p.i += 2
		case c < 0x20 && c != '\t' || c == 0x7f:
			return "", false
		default:
			b.WriteByte(c)
			p.i++
		}
	}
	return "", false
}

// skipCFWS skips white space and comments. It is false on an unclosed or too deeply nested comment.
func (p *addrParser) skipCFWS() bool {
	i, ok := skipCFWS(p.s, p.i)
	p.i = i
	return ok
}

// skipCFWS skips white space and comments in s from i.
func skipCFWS(s string, i int) (int, bool) {
	for i < len(s) {
		switch s[i] {
		case ' ', '\t':
			i++
		case '(':
			depth := 0
			for {
				if i >= len(s) {
					return i, false
				}
				switch s[i] {
				case '\\':
					i++
				case '(':
					depth++
					if depth > maxCommentDepth {
						return i, false
					}
				case ')':
					depth--
				}
				i++
				if depth == 0 {
					break
				}
			}
		default:
			return i, true
		}
	}
	return i, true
}

// isAtext is RFC 5322 atext, with bytes over 127 for UTF-8 (RFC 6532).
func isAtext(c byte) bool {
	switch {
	case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9', c >= 0x80:
		return true
	}
	return strings.IndexByte("!#$%&'*+-/=?^_`{|}~", c) >= 0
}
