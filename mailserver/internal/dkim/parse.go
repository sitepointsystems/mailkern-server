package dkim

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"strings"
)

// Bounds on what is read and parsed (docs/MAILSERVER.md, section 4, "Limits").
const (
	MaxHeaderBytes  = 1 << 20 // the header section
	MaxHeaderFields = 1000
	MaxSignatures   = 5 // signatures checked per message; later ones are not
	maxTags         = 64
	maxSignedFields = 64       // names in h=
	maxKeyRecord    = 16 << 10 // a key record's TXT strings together
	maxLine         = 64 << 10 // one header line
)

var (
	errHeaderTooLarge = errors.New("dkim: the header section is larger than 1 MiB or has more than 1000 fields")
	errBadTagList     = errors.New("dkim: malformed tag list")
)

// field is one header field as it was received: its name and its raw bytes with every CRLF.
type field struct {
	name string // as written, without trailing white space
	raw  []byte
}

// readHeader reads the header section up to the blank line, which it consumes, and leaves r at the body. A
// message without a blank line is all header. Lines that are not fields (no colon) are kept as they are but
// never match a name.
func readHeader(r *bufio.Reader) ([]field, error) {
	var fields []field
	total := 0
	for {
		line, err := readLine(r)
		total += len(line)
		if total > MaxHeaderBytes {
			return nil, errHeaderTooLarge
		}
		if len(line) == 0 && err != nil {
			if errors.Is(err, io.EOF) {
				return fields, nil
			}
			return nil, err
		}
		if bytes.Equal(line, crlf) || bytes.Equal(line, []byte("\n")) {
			return fields, nil
		}
		if (line[0] == ' ' || line[0] == '\t') && len(fields) > 0 {
			last := &fields[len(fields)-1]
			last.raw = append(last.raw, line...)
		} else {
			if len(fields) == MaxHeaderFields {
				return nil, errHeaderTooLarge
			}
			name := ""
			if colon := bytes.IndexByte(line, ':'); colon > 0 {
				name = strings.TrimRight(string(line[:colon]), " \t")
			}
			fields = append(fields, field{name: name, raw: append([]byte(nil), line...)})
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return fields, nil
			}
			return nil, err
		}
	}
}

// readLine reads one line with its line end, at most maxLine bytes.
func readLine(r *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		part, err := r.ReadSlice('\n')
		line = append(line, part...)
		if len(line) > maxLine {
			return nil, errHeaderTooLarge
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return line, err
		}
	}
}

// tag is one tag of a tag list (RFC 6376, 3.2), with where its value is in the text it was parsed from.
type tag struct {
	name, value string
	start, end  int // the value's bytes in the parsed text
}

// parseTags parses a tag list: tag=value pairs separated by ';', with folding white space around names and
// values. Names are letters, digits and '_' starting with a letter; a name may appear once. A value is
// returned with its surrounding white space removed (inner white space stays; callers that allow it remove it).
func parseTags(s string) ([]tag, error) {
	var tags []tag
	seen := map[string]bool{}
	pos := 0
	for _, part := range strings.Split(s, ";") {
		start := pos
		pos += len(part) + 1
		if strings.TrimLeft(part, " \t\r\n") == "" {
			if start+len(part) == len(s) {
				break // a trailing ';' is allowed
			}
			return nil, errBadTagList
		}
		eq := strings.IndexByte(part, '=')
		if eq < 0 {
			return nil, errBadTagList
		}
		name := strings.Trim(part[:eq], " \t\r\n")
		if !validTagName(name) || seen[name] || len(tags) == maxTags {
			return nil, errBadTagList
		}
		seen[name] = true
		raw := part[eq+1:]
		value := strings.Trim(raw, " \t\r\n")
		for i := 0; i < len(value); i++ {
			c := value[i]
			if c < 0x21 && !isWSP(c) && c != '\r' && c != '\n' || c >= 0x7f {
				return nil, errBadTagList
			}
		}
		tags = append(tags, tag{name: name, value: value, start: start + eq + 1, end: start + len(part)})
	}
	return tags, nil
}

func validTagName(n string) bool {
	if n == "" || !isAlpha(n[0]) {
		return false
	}
	for i := 1; i < len(n); i++ {
		if c := n[i]; !isAlpha(c) && !(c >= '0' && c <= '9') && c != '_' {
			return false
		}
	}
	return true
}

func isAlpha(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

func tagMap(tags []tag) map[string]string {
	m := make(map[string]string, len(tags))
	for _, t := range tags {
		m[t.name] = t.value
	}
	return m
}

// stripFWS removes all white space and line breaks, as base64 values and h= lists allow them.
func stripFWS(s string) string {
	return strings.Map(func(r rune) rune {
		if r == ' ' || r == '\t' || r == '\r' || r == '\n' {
			return -1
		}
		return r
	}, s)
}
