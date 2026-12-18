package spf

import (
	"errors"
	"net/netip"
	"strconv"
	"strings"
)

// term is one directive or modifier of a record.
type term struct {
	text      string // as written, for the Outcome
	modifier  bool
	qualifier Result // of a mechanism
	name      string // the mechanism or modifier name, lower case
	spec      string // the domain specification, unexpanded; "" when none
	prefix    netip.Prefix
	cidr4     int
	cidr6     int
}

var mechanisms = map[string]bool{"all": true, "include": true, "a": true, "mx": true, "ptr": true, "ip4": true, "ip6": true, "exists": true}

// parse splits a record into its terms and checks their syntax (RFC 7208, section 12). Any error is permerror.
func parse(record string) ([]term, error) {
	fields := strings.Split(record, " ")
	var terms []term
	seen := map[string]bool{}
	for _, f := range fields[1:] { // fields[0] is v=spf1
		if f == "" {
			continue // several spaces between terms
		}
		t, err := parseTerm(f)
		if err != nil {
			return nil, err
		}
		if t.modifier && (t.name == "redirect" || t.name == "exp") {
			if seen[t.name] {
				return nil, errors.New("two " + t.name + "= modifiers")
			}
			seen[t.name] = true
		}
		terms = append(terms, t)
	}
	return terms, nil
}

func parseTerm(f string) (term, error) {
	t := term{text: f, qualifier: Pass, cidr4: 32, cidr6: 128}
	bad := func(why string) (term, error) { return term{}, errors.New(why + ": " + printable(f, 60)) }
	body := f
	switch f[0] {
	case '+', '-', '~', '?':
		t.qualifier = map[byte]Result{'+': Pass, '-': Fail, '~': SoftFail, '?': Neutral}[f[0]]
		body = f[1:]
	}
	end := strings.IndexAny(body, ":/=")
	name := body
	if end >= 0 {
		name = body[:end]
	}
	lower := strings.ToLower(name)
	if end >= 0 && body[end] == '=' && body == f {
		// a modifier: name "=" macro-string, the name ALPHA *( ALPHA / DIGIT / "-" / "_" / "." )
		if !modifierName(name) {
			return bad("a bad modifier name")
		}
		t.modifier, t.name, t.spec = true, lower, body[end+1:]
		if err := checkMacros(t.spec, t.name != "redirect"); err != nil {
			return bad(err.Error())
		}
		if (t.name == "redirect" || t.name == "exp") && t.spec == "" {
			return bad("an empty " + t.name + "=")
		}
		return t, nil
	}
	if !mechanisms[lower] {
		return bad("an unknown mechanism")
	}
	t.name = lower
	rest := ""
	if end >= 0 {
		rest = body[end:]
	}
	switch t.name {
	case "all":
		if rest != "" {
			return bad("all takes nothing")
		}
	case "include", "exists":
		spec, ok := strings.CutPrefix(rest, ":")
		if !ok || spec == "" {
			return bad(t.name + " needs a domain")
		}
		if err := checkMacros(spec, false); err != nil {
			return bad(err.Error())
		}
		t.spec = spec
	case "a", "mx":
		spec, c4, c6, err := dualCIDR(rest)
		if err != nil {
			return bad(err.Error())
		}
		if s, ok := strings.CutPrefix(spec, ":"); ok {
			if s == "" {
				return bad("an empty domain")
			}
			if err := checkMacros(s, false); err != nil {
				return bad(err.Error())
			}
			t.spec = s
		} else if spec != "" {
			return bad("a bad " + t.name)
		}
		t.cidr4, t.cidr6 = c4, c6
	case "ptr":
		if rest != "" {
			s, ok := strings.CutPrefix(rest, ":")
			if !ok || s == "" {
				return bad("a bad ptr")
			}
			if err := checkMacros(s, false); err != nil {
				return bad(err.Error())
			}
			t.spec = s
		}
	case "ip4", "ip6":
		s, ok := strings.CutPrefix(rest, ":")
		if !ok {
			return bad(t.name + " needs an address")
		}
		addr, bits, hasBits := strings.Cut(s, "/")
		a, err := netip.ParseAddr(addr)
		if err != nil || a.Zone() != "" || t.name == "ip4" && !a.Is4() || t.name == "ip6" && (!a.Is6() || a.Is4In6()) {
			return bad("a bad address")
		}
		n := a.BitLen()
		if hasBits {
			if n, err = cidrLength(bits, a.BitLen()); err != nil {
				return bad(err.Error())
			}
		}
		t.prefix, _ = a.Prefix(n)
	}
	return t, nil
}

func modifierName(n string) bool {
	if n == "" || !letter(n[0]) {
		return false
	}
	for i := 1; i < len(n); i++ {
		c := n[i]
		if !letter(c) && !('0' <= c && c <= '9') && c != '-' && c != '_' && c != '.' {
			return false
		}
	}
	return true
}

func letter(c byte) bool { return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' }

// dualCIDR splits "[:domain-spec][/n][//m]" from the end: the domain part, and the IPv4 and IPv6 lengths.
func dualCIDR(s string) (rest string, c4, c6 int, err error) {
	c4, c6 = 32, 128
	if i := strings.LastIndex(s, "//"); i >= 0 && digits(s[i+2:]) {
		if c6, err = cidrLength(s[i+2:], 128); err != nil {
			return "", 0, 0, err
		}
		s = s[:i]
	}
	if i := strings.LastIndexByte(s, '/'); i >= 0 && digits(s[i+1:]) {
		if c4, err = cidrLength(s[i+1:], 32); err != nil {
			return "", 0, 0, err
		}
		s = s[:i]
	}
	return s, c4, c6, nil
}

func digits(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}

// cidrLength is a prefix length: digits without a leading zero (RFC 7208 12: ip4-cidr-length), at most max.
func cidrLength(s string, max int) (int, error) {
	n, err := strconv.Atoi(s)
	if !digits(s) || err != nil || len(s) > 1 && s[0] == '0' || n > max {
		return 0, errors.New("a bad CIDR length")
	}
	return n, nil
}

// checkMacros checks a macro-string's syntax without expanding it: the letters a domain specification may use
// (RFC 7208 7.2); exp= may also use c, r and t.
func checkMacros(s string, exp bool) error {
	allowed := "slodiphv"
	if exp {
		allowed += "crt"
	}
	_, err := expandWith(s, func(l byte) (string, bool) { return "x", strings.IndexByte(allowed, l) >= 0 })
	return err
}

// escape is the URL escaping of an upper-case macro letter: everything but RFC 3986's unreserved characters as
// %XX (RFC 7208 7.3).
func escape(s string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if letter(c) || '0' <= c && c <= '9' || c == '-' || c == '.' || c == '_' || c == '~' {
			b.WriteByte(c)
		} else {
			b.WriteByte('%')
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&15])
		}
	}
	return b.String()
}

// expand expands the macros of a domain specification (RFC 7208, section 7) for the current domain.
func (e *eval) expand(spec, domain string) (string, error) {
	return expandWith(spec, func(letter byte) (string, bool) {
		switch letter {
		case 's':
			return e.sender, true
		case 'l':
			return e.local, true
		case 'o':
			return e.senderDomain, true
		case 'd':
			return domain, true
		case 'i':
			return dotted(e.ip), true
		case 'p':
			return "unknown", true // section 7.3: no validated name; see the package comment
		case 'v':
			if e.ip.Is4() {
				return "in-addr", true
			}
			return "ip6", true
		case 'h':
			return e.helo, true
		}
		return "", false // c, r and t are only for exp=
	})
}

// expandWith expands a macro-string with value giving each macro letter's value (lower case letter; false for a
// letter not allowed here).
func expandWith(s string, value func(byte) (string, bool)) (string, error) {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x21 || c > 0x7e {
			return "", errors.New("a character a macro-string may not have")
		}
		if c != '%' {
			b.WriteByte(c)
			continue
		}
		if i+1 >= len(s) {
			return "", errors.New("a % at the end")
		}
		i++
		switch s[i] {
		case '%':
			b.WriteByte('%')
		case '_':
			b.WriteByte(' ')
		case '-':
			b.WriteString("%20")
		case '{':
			end := strings.IndexByte(s[i:], '}')
			if end < 0 {
				return "", errors.New("a macro without }")
			}
			out, err := macro(s[i+1:i+end], value)
			if err != nil {
				return "", err
			}
			b.WriteString(out)
			i += end
		default:
			return "", errors.New("a bad % escape")
		}
		if b.Len() > 4096 {
			return "", errors.New("a macro expansion too long")
		}
	}
	return b.String(), nil
}

// macro expands the inside of one %{...}: a letter, optional digits, an optional r, optional delimiters.
func macro(m string, value func(byte) (string, bool)) (string, error) {
	if m == "" {
		return "", errors.New("an empty macro")
	}
	l := m[0]
	upper := 'A' <= l && l <= 'Z'
	if upper {
		l += 'a' - 'A'
	}
	v, ok := value(l)
	if !ok {
		return "", errors.New("a macro letter not allowed here")
	}
	rest := m[1:]
	n := 0
	for n < len(rest) && '0' <= rest[n] && rest[n] <= '9' {
		n++
	}
	keep := 0
	if n > 0 {
		k, err := strconv.Atoi(rest[:n])
		if err != nil || k == 0 || n > 3 {
			return "", errors.New("a bad macro digit transformer")
		}
		keep = k
	}
	rest = rest[n:]
	reverse := false
	if rest != "" && (rest[0] == 'r' || rest[0] == 'R') {
		reverse, rest = true, rest[1:]
	}
	if strings.Trim(rest, ".-+,/_=") != "" {
		return "", errors.New("a bad macro delimiter")
	}
	delims := rest
	if delims == "" {
		delims = "."
	}
	parts := strings.FieldsFunc(v, func(r rune) bool { return strings.ContainsRune(delims, r) })
	if len(parts) == 0 {
		parts = []string{v}
	}
	if reverse {
		for i, j := 0, len(parts)-1; i < j; i, j = i+1, j-1 {
			parts[i], parts[j] = parts[j], parts[i]
		}
	}
	if keep > 0 && keep < len(parts) {
		parts = parts[len(parts)-keep:]
	}
	out := strings.Join(parts, ".")
	if upper {
		out = escape(out)
	}
	return out, nil
}

// dotted is the i macro: an IPv4 address as it is, an IPv6 address as 32 dot-separated nibbles (RFC 7208 7.3).
func dotted(ip netip.Addr) string {
	if ip.Is4() {
		return ip.String()
	}
	const hex = "0123456789abcdef"
	b := ip.As16()
	var s strings.Builder
	for i, x := range b {
		if i > 0 {
			s.WriteByte('.')
		}
		s.WriteByte(hex[x>>4])
		s.WriteByte('.')
		s.WriteByte(hex[x&15])
	}
	return s.String()
}
