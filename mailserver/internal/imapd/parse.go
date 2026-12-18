package imapd

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"strconv"
	"strings"
)

// Reading a command (RFC 9051, section 2.2 and 4.3): lines ending in CRLF, and literals. A line that ends in
// {n} announces a synchronising literal: the client waits for our "+" before it sends n bytes. A line that ends
// in {n+} announces a non-synchronising literal (LITERAL-, RFC 7888), at most 4 KiB, sent at once. After the
// literal the command goes on with the next line. The whole command, lines and literals, is bounded by
// MaxCommandBytes and comes back as it was on the wire, so the parser below reads literals in place.

var (
	errLineTooLong  = errors.New("imapd: the command is too long")
	errBareLF       = errors.New("imapd: a line ends in LF without CR")
	errLiteralLarge = errors.New("imapd: the literal is too large")
	errNonSyncLarge = errors.New("imapd: a non-synchronising literal over the limit")
)

// commandReader reads whole commands from a buffered reader.
type commandReader struct {
	br         *bufio.Reader
	max        int
	maxNonSync int
	// cont is called when a synchronising literal is accepted, to send "+ Ready"; it gets the tag so far.
	cont func() error

	// After errAppendData: the size of APPEND's message literal and whether the client waits for "+".
	appendN    int64
	appendSync bool
}

// errAppendData: the command so far is an APPEND whose message literal comes next. Nothing of it has been read.
var errAppendData = errors.New("imapd: an APPEND message follows")

// isAppendData reports whether cmd, which ends in a literal's {n}, is an APPEND whose literal is the message:
// something stands between the command name and the literal (the folder at least), so it is not the folder
// written as a literal.
func isAppendData(cmd []byte) bool {
	c, err := parseCommand(cmd)
	if err != nil || c.name != "APPEND" || c.args == nil {
		return false
	}
	rest := c.args.b[c.args.i:]
	open := bytes.LastIndexByte(rest, '{')
	return open > 0 && rest[open-1] == ' '
}

// read returns one command with its literals, without the final CRLF. errLiteralLarge comes with the part read
// so far, so the caller can answer the tag with BAD; the client then sends nothing more for that command.
func (r *commandReader) read() ([]byte, error) {
	var cmd []byte
	for {
		line, err := r.line(r.max - len(cmd))
		if err != nil {
			return cmd, err
		}
		cmd = append(cmd, line...)
		n, sync, ok := literalAtEnd(line)
		if !ok {
			return cmd, nil
		}
		if !sync && n > int64(r.maxNonSync) {
			return cmd, errNonSyncLarge
		}
		if isAppendData(cmd) {
			// APPEND's message: the session streams it into the store instead of holding it here.
			r.appendN, r.appendSync = n, sync
			return cmd, errAppendData
		}
		if n > int64(r.max-len(cmd)-2) {
			if !sync {
				return cmd, errNonSyncLarge
			}
			return cmd, errLiteralLarge
		}
		if sync {
			if err := r.cont(); err != nil {
				return cmd, err
			}
		}
		cmd = append(cmd, '\r', '\n')
		start := len(cmd)
		cmd = append(cmd, make([]byte, n)...)
		if _, err := io.ReadFull(r.br, cmd[start:]); err != nil {
			return cmd, err
		}
	}
}

// line reads one line of at most max bytes without its CRLF.
func (r *commandReader) line(max int) ([]byte, error) {
	var out []byte
	for {
		chunk, err := r.br.ReadSlice('\n')
		if len(out)+len(chunk) > max+2 {
			// Too long: the rest of the line is not read; the session ends.
			return nil, errLineTooLong
		}
		out = append(out, chunk...)
		if err == nil {
			break
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return nil, err
		}
	}
	if len(out) < 2 || out[len(out)-2] != '\r' {
		return nil, errBareLF
	}
	out = out[:len(out)-2]
	if bytes.IndexByte(out, '\r') >= 0 || bytes.IndexByte(out, 0) >= 0 {
		return nil, errBareLF
	}
	return out, nil
}

// literalAtEnd finds {n} or {n+} at the end of a line.
func literalAtEnd(line []byte) (n int64, sync, ok bool) {
	if len(line) < 3 || line[len(line)-1] != '}' {
		return 0, false, false
	}
	open := bytes.LastIndexByte(line, '{')
	if open < 0 {
		return 0, false, false
	}
	digits := line[open+1 : len(line)-1]
	sync = true
	if len(digits) > 0 && digits[len(digits)-1] == '+' {
		digits, sync = digits[:len(digits)-1], false
	}
	if len(digits) == 0 || len(digits) > 10 {
		return 0, false, false
	}
	for _, c := range digits {
		if c < '0' || c > '9' {
			return 0, false, false
		}
	}
	n, err := strconv.ParseInt(string(digits), 10, 64)
	if err != nil {
		return 0, false, false
	}
	return n, sync, true
}

// parser reads the arguments of a command as the wire has them.
type parser struct {
	b []byte
	i int
}

var errSyntax = errors.New("imapd: syntax error")

func (p *parser) done() bool { return p.i >= len(p.b) }

// end checks that nothing is left.
func (p *parser) end() error {
	if !p.done() {
		return errSyntax
	}
	return nil
}

// sp reads exactly one space.
func (p *parser) sp() error {
	if p.i < len(p.b) && p.b[p.i] == ' ' {
		p.i++
		return nil
	}
	return errSyntax
}

func (p *parser) peek() byte {
	if p.i < len(p.b) {
		return p.b[p.i]
	}
	return 0
}

// isAtomChar: any CHAR except atom-specials: ( ) { SP CTL % * " \ ].
func isAtomChar(c byte) bool {
	if c <= 0x1f || c >= 0x7f {
		return false
	}
	switch c {
	case '(', ')', '{', ' ', '%', '*', '"', '\\', ']':
		return false
	}
	return true
}

// tag reads a tag: ASTRING-CHARs except '+'.
func (p *parser) tag() (string, error) {
	start := p.i
	for p.i < len(p.b) && (isAtomChar(p.b[p.i]) || p.b[p.i] == ']') && p.b[p.i] != '+' {
		p.i++
	}
	if p.i == start || p.i-start > 64 {
		return "", errSyntax
	}
	return string(p.b[start:p.i]), nil
}

// atom reads an atom.
func (p *parser) atom() (string, error) {
	start := p.i
	for p.i < len(p.b) && isAtomChar(p.b[p.i]) {
		p.i++
	}
	if p.i == start {
		return "", errSyntax
	}
	return string(p.b[start:p.i]), nil
}

// astring reads an atom with ']' allowed, a quoted string or a literal.
func (p *parser) astring() (string, error) {
	switch p.peek() {
	case '"', '{':
		return p.str()
	}
	start := p.i
	for p.i < len(p.b) && (isAtomChar(p.b[p.i]) || p.b[p.i] == ']') {
		p.i++
	}
	if p.i == start {
		return "", errSyntax
	}
	return string(p.b[start:p.i]), nil
}

// listMailbox reads a LIST pattern: list-chars (atom chars, % * and ]) or a string.
func (p *parser) listMailbox() (string, error) {
	switch p.peek() {
	case '"', '{':
		return p.str()
	}
	start := p.i
	for p.i < len(p.b) && (isAtomChar(p.b[p.i]) || p.b[p.i] == ']' || p.b[p.i] == '%' || p.b[p.i] == '*') {
		p.i++
	}
	if p.i == start {
		return "", errSyntax
	}
	return string(p.b[start:p.i]), nil
}

// str reads a quoted string or a literal.
func (p *parser) str() (string, error) {
	switch p.peek() {
	case '"':
		p.i++
		var b strings.Builder
		for p.i < len(p.b) {
			c := p.b[p.i]
			p.i++
			switch c {
			case '"':
				return b.String(), nil
			case '\\':
				if p.i >= len(p.b) || p.b[p.i] != '"' && p.b[p.i] != '\\' {
					return "", errSyntax
				}
				b.WriteByte(p.b[p.i])
				p.i++
			case '\r', '\n', 0:
				return "", errSyntax
			default:
				b.WriteByte(c)
			}
		}
		return "", errSyntax
	case '{':
		close := bytes.IndexByte(p.b[p.i:], '}')
		if close < 0 {
			return "", errSyntax
		}
		n, _, ok := literalAtEnd(p.b[p.i : p.i+close+1])
		if !ok || bytes.IndexByte(p.b[p.i+1:p.i+close], '{') >= 0 {
			return "", errSyntax
		}
		p.i += close + 1
		if p.i+2 > len(p.b) || p.b[p.i] != '\r' || p.b[p.i+1] != '\n' {
			return "", errSyntax
		}
		p.i += 2
		if n > int64(len(p.b)-p.i) {
			return "", errSyntax
		}
		s := string(p.b[p.i : p.i+int(n)])
		p.i += int(n)
		if strings.IndexByte(s, 0) >= 0 {
			return "", errSyntax
		}
		return s, nil
	}
	return "", errSyntax
}

// nstring reads NIL or a string.
func (p *parser) nstring() (s string, isNil bool, err error) {
	if p.i+3 <= len(p.b) && strings.EqualFold(string(p.b[p.i:p.i+3]), "NIL") && (p.i+3 == len(p.b) || !isAtomChar(p.b[p.i+3])) {
		p.i += 3
		return "", true, nil
	}
	s, err = p.str()
	return s, false, err
}

// atomList reads "(" [atom *(SP atom)] ")" with at most max atoms.
func (p *parser) atomList(max int) ([]string, error) {
	if p.peek() != '(' {
		return nil, errSyntax
	}
	p.i++
	var out []string
	for p.peek() != ')' {
		if len(out) > 0 {
			if err := p.sp(); err != nil {
				return nil, err
			}
		}
		a, err := p.atom()
		if err != nil {
			return nil, err
		}
		if len(out) == max {
			return nil, errSyntax
		}
		out = append(out, a)
	}
	p.i++
	return out, nil
}

// command is a parsed command line: its tag, its name in upper case, and the parser at its arguments (after
// the space that follows the name, if any).
type command struct {
	tag  string
	name string
	args *parser
}

// parseCommand reads the tag and the command name.
func parseCommand(b []byte) (command, error) {
	p := &parser{b: b}
	tag, err := p.tag()
	if err != nil {
		return command{}, err
	}
	if err := p.sp(); err != nil {
		return command{tag: tag}, err
	}
	name, err := p.atom()
	if err != nil {
		return command{tag: tag}, err
	}
	if len(name) > 32 {
		return command{tag: tag}, errSyntax
	}
	name = strings.ToUpper(name)
	if !p.done() {
		if err := p.sp(); err != nil {
			return command{tag: tag, name: name}, err
		}
		if p.done() {
			return command{tag: tag, name: name}, errSyntax
		}
	}
	return command{tag: tag, name: name, args: p}, nil
}

// tagOf finds the tag at the start of a command, for answering one that could not be read whole.
func tagOf(b []byte) string {
	p := &parser{b: b}
	t, err := p.tag()
	if err != nil || p.sp() != nil {
		return "*"
	}
	return t
}

// quote writes s as an IMAP string: quoted when it is printable ASCII, a literal otherwise.
func quote(s string) string {
	plain := true
	for i := 0; i < len(s); i++ {
		if c := s[i]; c < 0x20 || c > 0x7e {
			plain = false
			break
		}
	}
	if !plain {
		return "{" + strconv.Itoa(len(s)) + "}\r\n" + s
	}
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}
