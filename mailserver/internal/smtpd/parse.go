package smtpd

import (
	"errors"
	"net/netip"
	"strings"
)

// Line limits of RFC 5321, section 4.5.3.1, used as ceilings: both include the CRLF.
const (
	MaxCommandLine = 512
	MaxTextLine    = 1000
)

// Path limits of RFC 5321, section 4.5.3.1.
const (
	maxLocalPart = 64
	maxDomain    = 255
	maxPath      = 256 // with the angle brackets
	maxLabel     = 63
	maxParams    = 10
	maxVerb      = 10
)

// Command is one parsed command line.
type Command struct {
	// Verb is upper case: "EHLO", "MAIL", and so on. Any verb of letters only is parsed; the session decides
	// which it knows.
	Verb string
	// Arg is everything after the verb and one space, with trailing spaces removed. It is printable ASCII.
	Arg string
}

// Errors of the parsers. The session turns each into its reply.
var (
	ErrLineTooLong      = errors.New("line too long")
	ErrBadCharacter     = errors.New("a character that is not printable ASCII")
	ErrSyntax           = errors.New("syntax error")
	ErrSourceRoute      = errors.New("source route")
	ErrQuotedLocalPart  = errors.New("quoted local part")
	ErrNonASCIIAddress  = errors.New("address that is not ASCII")
	ErrAddressTooLong   = errors.New("address too long")
	ErrNullPathRefused  = errors.New("the null path is not allowed here")
	ErrBadParameter     = errors.New("bad parameter")
	ErrDuplicateParam   = errors.New("duplicate parameter")
	ErrTooManyParams    = errors.New("too many parameters")
	ErrMissingAngleOpen = errors.New("the path must be in angle brackets")
)

// ParseCommand parses one command line given without its CRLF. Every byte must be printable ASCII (a space
// included, a tab not); the verb is letters only and at most 10 of them; one space separates it from the
// argument. Trailing spaces are dropped, because clients send them.
func ParseCommand(line string) (Command, error) {
	if len(line)+2 > MaxCommandLine {
		return Command{}, ErrLineTooLong
	}
	for i := 0; i < len(line); i++ {
		if line[i] < 0x20 || line[i] > 0x7e {
			return Command{}, ErrBadCharacter
		}
	}
	line = strings.TrimRight(line, " ")
	verb, arg, _ := strings.Cut(line, " ")
	if verb == "" || len(verb) > maxVerb {
		return Command{}, ErrSyntax
	}
	for i := 0; i < len(verb); i++ {
		c := verb[i]
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z') {
			return Command{}, ErrSyntax
		}
	}
	return Command{Verb: strings.ToUpper(verb), Arg: arg}, nil
}

// Path is a parsed reverse-path or forward-path.
type Path struct {
	// Local is the local part as sent; Domain is lower case. Both are empty for the null path. Domain is
	// empty for the bare "Postmaster" recipient; for an address literal it is the literal with its brackets.
	Local, Domain string
	// Null is the null reverse-path, "<>".
	Null bool
	// Postmaster is the bare <Postmaster> recipient of RFC 5321, section 4.1.1.3.
	Postmaster bool
	// Literal is a domain that is an address literal, such as [192.0.2.1].
	Literal bool
	// SourceRoute is set when the path had a source route, which was removed.
	SourceRoute bool
	// Percent and Bang are set when the local part has a % or a !, the old relay notations.
	Percent, Bang bool
}

// String returns the path in angle brackets, without a source route.
func (p Path) String() string {
	switch {
	case p.Null:
		return "<>"
	case p.Postmaster:
		return "<" + p.Local + ">"
	}
	return "<" + p.Local + "@" + p.Domain + ">"
}

// Address returns local@domain, or the bare local part of <Postmaster>, or "" for the null path.
func (p Path) Address() string {
	switch {
	case p.Null:
		return ""
	case p.Postmaster:
		return p.Local
	}
	return p.Local + "@" + p.Domain
}

// ParsePathArg parses the argument of MAIL or RCPT after the keyword: "FROM:" or "TO:" (any case), optional
// spaces, a path in angle brackets, then optional ESMTP parameters. It returns the path text between the
// brackets and the parameter text. A double quote inside the brackets is a quoted local part; it is reported
// as such, so a '>' or a space inside quotes can never be taken for the end of the path.
func ParsePathArg(arg, keyword string) (inner, params string, err error) {
	if len(arg) < len(keyword) || !strings.EqualFold(arg[:len(keyword)], keyword) {
		return "", "", ErrSyntax
	}
	rest := strings.TrimLeft(arg[len(keyword):], " ")
	if !strings.HasPrefix(rest, "<") {
		return "", "", ErrMissingAngleOpen
	}
	for i := 1; i < len(rest); i++ {
		switch rest[i] {
		case '"':
			return "", "", ErrQuotedLocalPart
		case '<', ' ':
			return "", "", ErrSyntax
		case '>':
			inner, after := rest[1:i], rest[i+1:]
			if after != "" && after[0] != ' ' {
				return "", "", ErrSyntax
			}
			if len(inner)+2 > maxPath {
				return "", "", ErrAddressTooLong
			}
			return inner, strings.TrimLeft(after, " "), nil
		}
	}
	return "", "", ErrSyntax
}

// ParsePath parses the text between the angle brackets. The null path is allowed only when allowNull is set
// (MAIL FROM). A source route ("@a,@b:user@example.com") is removed and reported in Path.SourceRoute; the
// session decides whether to accept it. Quoted local parts and addresses that are not ASCII (SMTPUTF8 is not
// offered) are refused here.
func ParsePath(inner string, allowNull bool) (Path, error) {
	if inner == "" {
		if !allowNull {
			return Path{}, ErrNullPathRefused
		}
		return Path{Null: true}, nil
	}
	if len(inner)+2 > maxPath {
		return Path{}, ErrAddressTooLong
	}
	for i := 0; i < len(inner); i++ {
		if inner[i] >= 0x80 {
			return Path{}, ErrNonASCIIAddress
		}
		if inner[i] <= 0x20 || inner[i] == 0x7f {
			return Path{}, ErrSyntax
		}
	}
	var p Path
	if inner[0] == '@' {
		route, mailbox, ok := strings.Cut(inner, ":")
		if !ok {
			return Path{}, ErrSyntax
		}
		for _, hop := range strings.Split(route, ",") {
			if len(hop) < 2 || hop[0] != '@' || !validDomain(hop[1:]) {
				return Path{}, ErrSyntax
			}
		}
		p.SourceRoute = true
		inner = mailbox
	}
	if inner == "" {
		return Path{}, ErrSyntax
	}
	if inner[0] == '"' {
		return Path{}, ErrQuotedLocalPart
	}
	local, domain, hasAt := strings.Cut(inner, "@")
	if !hasAt {
		if strings.EqualFold(inner, "postmaster") && !p.SourceRoute {
			p.Local, p.Postmaster = inner, true
			return p, nil
		}
		return Path{}, ErrSyntax
	}
	if strings.Contains(domain, "@") || !validDotAtom(local) || len(local) > maxLocalPart {
		return Path{}, ErrSyntax
	}
	switch {
	case strings.HasPrefix(domain, "["):
		if !validAddressLiteral(domain) {
			return Path{}, ErrSyntax
		}
		p.Literal = true
	case validDomain(domain):
	default:
		return Path{}, ErrSyntax
	}
	p.Local, p.Domain = local, strings.ToLower(domain)
	p.Percent = strings.Contains(local, "%")
	p.Bang = strings.Contains(local, "!")
	return p, nil
}

// validDotAtom: atext characters, with single dots between them (RFC 5321 Dot-string).
func validDotAtom(s string) bool {
	if s == "" || s[0] == '.' || s[len(s)-1] == '.' || strings.Contains(s, "..") {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] != '.' && !isAtext(s[i]) {
			return false
		}
	}
	return true
}

func isAtext(c byte) bool {
	if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' {
		return true
	}
	return strings.IndexByte("!#$%&'*+-/=?^_`{|}~", c) >= 0
}

// validDomain: labels of letters, digits and hyphens, 1 to 63 long, not starting or ending with a hyphen;
// at most 255 in total; no trailing dot.
func validDomain(s string) bool {
	if s == "" || len(s) > maxDomain {
		return false
	}
	for _, label := range strings.Split(s, ".") {
		if label == "" || len(label) > maxLabel || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return true
}

// validAddressLiteral: [IPv4] or [IPv6:address]. General address literals are not accepted.
func validAddressLiteral(s string) bool {
	if len(s) < 3 || s[0] != '[' || s[len(s)-1] != ']' {
		return false
	}
	body := s[1 : len(s)-1]
	if len(body) > 5 && strings.EqualFold(body[:5], "IPv6:") { // the tag is case-insensitive, as all ABNF strings
		a, err := netip.ParseAddr(body[5:])
		return err == nil && a.Is6() && !a.Is4In6() && a.Zone() == ""
	}
	a, err := netip.ParseAddr(body)
	return err == nil && a.Is4()
}

// ParseParams parses ESMTP parameters: keyword or keyword=value, separated by single or more spaces. The
// keyword is a letter or digit then letters, digits and hyphens; the value is printable ASCII without '='
// and space (RFC 5321, section 4.1.2). Keywords are returned upper case; a keyword may come once.
func ParseParams(s string) (map[string]string, error) {
	params := make(map[string]string)
	for _, field := range strings.Fields(s) {
		if len(params) == maxParams {
			return nil, ErrTooManyParams
		}
		key, value, hasValue := strings.Cut(field, "=")
		if !validParamKey(key) || hasValue && !validParamValue(value) {
			return nil, ErrBadParameter
		}
		key = strings.ToUpper(key)
		if _, dup := params[key]; dup {
			return nil, ErrDuplicateParam
		}
		params[key] = value
	}
	return params, nil
}

func validParamKey(k string) bool {
	if k == "" || len(k) > 20 {
		return false
	}
	for i := 0; i < len(k); i++ {
		c := k[i]
		alnum := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
		if !alnum && (i == 0 || c != '-') {
			return false
		}
	}
	return true
}

func validParamValue(v string) bool {
	if v == "" {
		return false
	}
	for i := 0; i < len(v); i++ {
		if v[i] < 0x21 || v[i] > 0x7e || v[i] == '=' {
			return false
		}
	}
	return true
}
