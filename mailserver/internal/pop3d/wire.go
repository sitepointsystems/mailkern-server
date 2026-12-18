package pop3d

import (
	"bufio"
	"errors"
	"io"
	"strings"
)

// The wire format (RFC 1939, 3): a command is a keyword of 3 or 4 letters, case-insensitive, then arguments
// separated by single spaces, ending in CRLF. The line limit is above RFC 2449's 255 octets so a long password
// fits; a longer line, a bare LF or a control character ends the session.
const maxLine = 5 + maxPassword + 2 // "PASS " + the longest password + CRLF

var (
	errLineTooLong = errors.New("pop3d: the command line is too long")
	errBareLF      = errors.New("pop3d: a line must end in CRLF")
)

// readLine reads one command line without its CRLF.
func readLine(br *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		chunk, err := br.ReadSlice('\n')
		if len(line)+len(chunk) > maxLine {
			return nil, errLineTooLong
		}
		line = append(line, chunk...)
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil {
			return nil, err
		}
		break
	}
	if len(line) < 2 || line[len(line)-2] != '\r' {
		return nil, errBareLF
	}
	return line[:len(line)-2], nil
}

// command is a parsed line: the keyword in upper case and the rest of the line after the first space.
type command struct {
	name   string
	arg    string
	spaced bool // the line had an argument
}

var errSyntax = errors.New("pop3d: not a command")

// parseCommand splits a line. A control character anywhere (a password's bytes above 0x7f are fine), a keyword
// that is not 3 or 4 letters, or a space with nothing after it is a syntax error.
func parseCommand(line []byte) (command, error) {
	for _, c := range line {
		if c < 0x20 || c == 0x7f {
			return command{}, errSyntax
		}
	}
	s := string(line)
	name, arg, spaced := strings.Cut(s, " ")
	if len(name) < 3 || len(name) > 4 {
		return command{}, errSyntax
	}
	for i := 0; i < len(name); i++ {
		if c := name[i] | 0x20; c < 'a' || c > 'z' {
			return command{}, errSyntax
		}
	}
	if spaced && arg == "" {
		return command{}, errSyntax
	}
	return command{name: strings.ToUpper(name), arg: arg, spaced: spaced}, nil
}

// msgNumber reads a message number: decimal digits only, 1 to 10 of them, not 0.
func msgNumber(s string) (int, bool) {
	if s == "" || len(s) > 10 {
		return 0, false
	}
	n := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < '0' || c > '9' {
			return 0, false
		}
		n = n*10 + int(c-'0')
	}
	return n, n > 0
}

// lineCount reads TOP's number of lines: decimal digits only, 1 to 10 of them; 0 is allowed (the header only).
func lineCount(s string) (int, bool) {
	if s == "0" {
		return 0, true
	}
	return msgNumber(s)
}

// copyTop copies a message's header section, the blank line that ends it, and then at most n lines of its body.
// A line is up to an LF, however long; a message without a blank line is all header.
func copyTop(w io.Writer, src io.Reader, n int) error {
	br := bufio.NewReaderSize(src, 4096)
	inHeader, lineStart, body := true, true, 0
	for {
		if !inHeader && lineStart && body >= n {
			return nil
		}
		chunk, err := br.ReadSlice('\n')
		if len(chunk) > 0 {
			ended := chunk[len(chunk)-1] == '\n'
			blank := lineStart && ended && (len(chunk) == 1 || len(chunk) == 2 && chunk[0] == '\r')
			if _, werr := w.Write(chunk); werr != nil {
				return werr
			}
			switch {
			case inHeader && blank:
				inHeader = false
			case !inHeader && ended:
				body++
			}
			lineStart = ended
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// dotWriter writes a message as a multi-line response body (RFC 1939, 3): a line starting with "." gets one
// more, a bare LF becomes CRLF, and Close ends the last line when the message did not and writes the ".".
type dotWriter struct {
	w         *bufio.Writer
	lineStart bool
	prevCR    bool
}

func newDotWriter(w *bufio.Writer) *dotWriter { return &dotWriter{w: w, lineStart: true} }

func (d *dotWriter) Write(p []byte) (int, error) {
	for _, c := range p {
		if d.lineStart && c == '.' {
			if err := d.w.WriteByte('.'); err != nil {
				return 0, err
			}
		}
		if c == '\n' && !d.prevCR {
			if err := d.w.WriteByte('\r'); err != nil {
				return 0, err
			}
		}
		if err := d.w.WriteByte(c); err != nil {
			return 0, err
		}
		d.lineStart, d.prevCR = c == '\n', c == '\r'
	}
	return len(p), nil
}

// Close ends the body.
func (d *dotWriter) Close() error {
	if !d.lineStart {
		if _, err := d.w.WriteString("\r\n"); err != nil {
			return err
		}
	}
	_, err := d.w.WriteString(".\r\n")
	return err
}

var _ io.WriteCloser = (*dotWriter)(nil)
