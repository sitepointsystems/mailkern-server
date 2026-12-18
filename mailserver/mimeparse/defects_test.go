package mimeparse

import (
	"strings"
	"testing"
)

const mimeTop = "MIME-Version: 1.0\r\n"

// One case per defect: the message, the defect, the part it is in, and what the description says besides.
func TestEachDefect(t *testing.T) {
	cases := []struct {
		name   string
		defect string
		part   int
		msg    string
		check  func(t *testing.T, data []byte, m *Message)
	}{
		{"line over 998", DefectHeaderTooLong, 0, field("X-Long", 1001) + "\r\nb\r\n", nil},
		{"bare CR", DefectBareCRInHeader, 0, "Subject: a\rb\r\n\r\nb\r\n", func(t *testing.T, _ []byte, m *Message) {
			if m.Subject.Raw != "a\rb" {
				t.Fatalf("subject %q", m.Subject.Raw)
			}
		}},
		{"bare LF", DefectBareLFInHeader, 0, "Subject: a\nTo: x@example.com\r\n\r\nb\r\n", func(t *testing.T, _ []byte, m *Message) {
			if len(m.Fields) != 2 || m.Subject.Raw != "a" {
				t.Fatalf("fields %+v", m.Fields)
			}
		}},
		{"control character", DefectControlCharInHeader, 0, "Subject: a\x01b\r\n\r\nb\r\n", nil},
		{"eight-bit", DefectEightBitInHeader, 0, "Subject: Grüße\r\n\r\nb\r\n", func(t *testing.T, _ []byte, m *Message) {
			if m.Subject.Decoded != "Grüße" {
				t.Fatalf("subject %q", m.Subject.Decoded)
			}
		}},
		{"no blank line", DefectMissingHeaderSeparator, 0, "Subject: x\r\nthis is the body\r\n", func(t *testing.T, data []byte, m *Message) {
			if body(data, m.Parts[0]) != "this is the body\r\n" || len(m.Fields) != 1 {
				t.Fatalf("body %q", body(data, m.Parts[0]))
			}
		}},
		{"no header at all", DefectMissingHeaderSeparator, 0, "just text\r\n", func(t *testing.T, data []byte, m *Message) {
			if body(data, m.Parts[0]) != "just text\r\n" || len(m.Fields) != 0 || m.Parts[0].Header.End != 0 {
				t.Fatalf("part %+v", m.Parts[0])
			}
		}},
		{"part without blank line", DefectMissingHeaderSeparator, 1, mimeTop + "Content-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\nContent-Type: text/plain\r\n--b--\r\n", func(t *testing.T, data []byte, m *Message) {
			if p := m.Parts[1]; p.Body.Start != p.Body.End || contentType(p) != "text/plain" || !m.Parts[0].Terminated {
				t.Fatalf("part %+v", p)
			}
		}},
		{"folded first line", DefectContinuationWithoutField, 0, " folded\r\nSubject: x\r\n\r\nb\r\n", func(t *testing.T, _ []byte, m *Message) {
			if len(m.Fields) != 1 || m.Subject.Raw != "x" {
				t.Fatalf("fields %+v", m.Fields)
			}
		}},
		{"two From", "duplicate_from", 0, "From: a@example.com\r\nFrom: b@example.com\r\n\r\nb\r\n", func(t *testing.T, _ []byte, m *Message) {
			if m.FromFields != 2 || m.From.Addresses[0].Addr != "a@example.com" || len(m.From.Addresses) != 1 {
				t.Fatalf("from %+v, %d fields", m.From, m.FromFields)
			}
		}},
		{"two Subject", "duplicate_subject", 0, "Subject: first\r\nsubject: second\r\n\r\nb\r\n", func(t *testing.T, _ []byte, m *Message) {
			if m.Subject.Raw != "first" {
				t.Fatalf("subject %q", m.Subject.Raw)
			}
		}},
		{"two Message-ID", "duplicate_message_id", 0, "Message-ID: <a@example.com>\r\nMessage-ID: <b@example.com>\r\n\r\nb\r\n", nil},
		{"two Bcc", "duplicate_bcc", 0, "Bcc: a@example.com\r\nBcc: b@example.com\r\n\r\nb\r\n", nil},
		{"two Content-Type in a part", "duplicate_content_type", 1, mimeTop + "Content-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\nContent-Type: text/html\r\nContent-Type: text/plain\r\n\r\nx\r\n--b--\r\n", func(t *testing.T, _ []byte, m *Message) {
			if contentType(m.Parts[1]) != "text/html" {
				t.Fatalf("type %s", contentType(m.Parts[1]))
			}
		}},
		{"bad date", DefectBadDate, 0, "Date: yesterday\r\n\r\nb\r\n", func(t *testing.T, _ []byte, m *Message) {
			if m.Date.Valid || m.Date.Time != nil || m.Date.Raw != "yesterday" {
				t.Fatalf("date %+v", m.Date)
			}
		}},
		{"bad message id", DefectBadMessageID, 0, "Message-ID: no-brackets@example.com\r\n\r\nb\r\n", nil},
		{"From without address", DefectBadFrom, 0, "From: Example Shop\r\n\r\nb\r\n", func(t *testing.T, _ []byte, m *Message) {
			if !m.From.Malformed || m.From.Raw != "Example Shop" || len(m.From.Addresses) != 0 {
				t.Fatalf("from %+v", m.From)
			}
		}},
		{"From broken after one address", DefectBadFrom, 0, "From: a@example.com, Broken <b@example.com\r\n\r\nb\r\n", func(t *testing.T, _ []byte, m *Message) {
			if !m.From.Malformed || len(m.From.Addresses) != 1 || m.From.Raw != "a@example.com, Broken <b@example.com" {
				t.Fatalf("from %+v", m.From)
			}
		}},
		{"two Sender addresses", DefectBadSender, 0, "From: a@example.com\r\nSender: a@example.com, b@example.com\r\n\r\nb\r\n", nil},
		{"bad Reply-To", DefectBadReplyTo, 0, "Reply-To: <>\r\n\r\nb\r\n", nil},
		{"bad To", DefectBadTo, 0, "To: a@@example.com\r\n\r\nb\r\n", nil},
		{"bad Cc", DefectBadCc, 0, "Cc: a@example.com; b@example.com\r\n\r\nb\r\n", nil},
		{"two From addresses, no Sender", DefectMultipleFromNoSender, 0, "From: a@example.com, b@example.com\r\n\r\nb\r\n", nil},
		{"MIME-Version 2.0", DefectBadMIMEVersion, 0, "MIME-Version: 2.0\r\n\r\nb\r\n", nil},
		{"MIME fields without MIME-Version", DefectMissingMIMEVersion, 0, "Content-Type: text/plain\r\n\r\nb\r\n", nil},
		{"bad base64 word", DefectBadEncodedWord, 0, "Subject: =?utf-8?B?***?=\r\n\r\nb\r\n", func(t *testing.T, _ []byte, m *Message) {
			if m.Subject.Decoded != "=?utf-8?B?***?=" {
				t.Fatalf("subject %q", m.Subject.Decoded)
			}
		}},
		{"invalid UTF-8 in a word", DefectBadEncodedWord, 0, "Subject: =?utf-8?Q?a=FFb?=\r\n\r\nb\r\n", func(t *testing.T, _ []byte, m *Message) {
			if m.Subject.Decoded != "a�b" {
				t.Fatalf("subject %q", m.Subject.Decoded)
			}
		}},
		{"bad word in a display name", DefectBadEncodedWord, 0, "From: =?utf-8?B?!!?= <a@example.com>\r\n\r\nb\r\n", nil},
		{"CR LF in a word", DefectControlCharInEncodedWord, 0, "Subject: =?utf-8?Q?a=0D=0AX-Injected:_1?=\r\n\r\nb\r\n", func(t *testing.T, _ []byte, m *Message) {
			if strings.ContainsAny(m.Subject.Decoded, "\r\n") || m.Subject.Decoded != "a��X-Injected: 1" {
				t.Fatalf("subject %q", m.Subject.Decoded)
			}
		}},
		{"type without subtype", DefectBadContentType, 0, mimeTop + "Content-Type: text\r\n\r\nb\r\n", func(t *testing.T, _ []byte, m *Message) {
			if contentType(m.Parts[0]) != "text/plain" || !m.Parts[0].ContentType.Defaulted {
				t.Fatalf("type %+v", m.Parts[0].ContentType)
			}
		}},
		{"garbage after the parameters", DefectBadContentType, 0, mimeTop + "Content-Type: text/html; charset=utf-8 garbage\r\n\r\nb\r\n", func(t *testing.T, _ []byte, m *Message) {
			if contentType(m.Parts[0]) != "text/html" || m.Parts[0].ContentType.Defaulted {
				t.Fatalf("type %+v", m.Parts[0].ContentType)
			}
			wantParam(t, &m.Parts[0].ContentType, "charset", "utf-8")
		}},
		{"bad disposition", DefectBadContentDisposition, 0, mimeTop + "Content-Disposition: ; filename=x\r\n\r\nb\r\n", func(t *testing.T, _ []byte, m *Message) {
			if m.Parts[0].Disposition != nil {
				t.Fatalf("disposition %+v", m.Parts[0].Disposition)
			}
		}},
		{"charset twice", DefectDuplicateParameter, 0, mimeTop + "Content-Type: text/plain; charset=utf-8; CHARSET=iso-8859-1\r\n\r\nb\r\n", func(t *testing.T, _ []byte, m *Message) {
			wantParam(t, &m.Parts[0].ContentType, "charset", "utf-8")
		}},
		{"boundary twice", DefectDuplicateParameter, 0, mimeTop + "Content-Type: multipart/mixed; boundary=one; boundary=two\r\n\r\n--one\r\n\r\nx\r\n--one--\r\n", func(t *testing.T, _ []byte, m *Message) {
			if len(m.Parts) != 2 || !m.Parts[0].Terminated {
				t.Fatalf("parts %+v", m.Parts)
			}
		}},
		{"unquoted = in a boundary", DefectUnquotedSpecial, 0, mimeTop + "Content-Type: multipart/mixed; boundary=----=_Part_1\r\n\r\n------=_Part_1\r\n\r\nx\r\n------=_Part_1--\r\n", func(t *testing.T, _ []byte, m *Message) {
			wantParam(t, &m.Parts[0].ContentType, "boundary", "----=_Part_1")
			if len(m.Parts) != 2 || !m.Parts[0].Terminated {
				t.Fatalf("parts %+v", m.Parts)
			}
		}},
		{"a section missing", DefectBadParameterContinuation, 0, mimeTop + "Content-Disposition: attachment; filename*0=a; filename*2=c\r\n\r\nb\r\n", func(t *testing.T, _ []byte, m *Message) {
			wantParam(t, m.Parts[0].Disposition, "filename", "a")
		}},
		{"bad percent encoding", DefectBadParameterContinuation, 0, mimeTop + "Content-Disposition: attachment; filename*=utf-8''a%G1\r\n\r\nb\r\n", func(t *testing.T, _ []byte, m *Message) {
			p := m.Parts[0].Disposition.Params[0]
			if p.Value != "a%G1" || !p.Undecoded {
				t.Fatalf("param %+v", p)
			}
		}},
		{"unknown encoding", DefectUnknownTransferEncoding, 0, mimeTop + "Content-Transfer-Encoding: x-uuencode\r\n\r\nb\r\n", func(t *testing.T, _ []byte, m *Message) {
			if m.Parts[0].TransferEncoding != "x-uuencode" { // kept as declared, for IMAP
				t.Fatalf("encoding %q", m.Parts[0].TransferEncoding)
			}
		}},
		{"base64 multipart", DefectCompositeWithEncoding, 0, mimeTop + "Content-Type: multipart/mixed; boundary=b\r\nContent-Transfer-Encoding: base64\r\n\r\n--b\r\n\r\nx\r\n--b--\r\n", nil},
		{"multipart without boundary", DefectMissingBoundary, 0, mimeTop + "Content-Type: multipart/mixed\r\n\r\n--b\r\n\r\nx\r\n--b--\r\n", func(t *testing.T, data []byte, m *Message) {
			if len(m.Parts) != 1 || m.Parts[0].Kind != KindLeaf || !strings.HasPrefix(body(data, m.Parts[0]), "--b") {
				t.Fatalf("parts %+v", m.Parts)
			}
		}},
		{"boundary of 71", DefectBadBoundary, 0, mimeTop + "Content-Type: multipart/mixed; boundary=" + strings.Repeat("x", 71) + "\r\n\r\n--" + strings.Repeat("x", 71) + "\r\n\r\nx\r\n--" + strings.Repeat("x", 71) + "--\r\n", func(t *testing.T, _ []byte, m *Message) {
			if len(m.Parts) != 2 || !m.Parts[0].Terminated {
				t.Fatalf("still parsed by its boundary: %+v", m.Parts)
			}
		}},
		{"boundary with [", DefectBadBoundary, 0, mimeTop + "Content-Type: multipart/mixed; boundary=\"a[b\"\r\n\r\n--a[b\r\n\r\nx\r\n--a[b--\r\n", nil},
		{"inner multipart reusing the boundary", DefectNestedBoundaryReused, 1, mimeTop + "Content-Type: multipart/mixed; boundary=same\r\n\r\n--same\r\nContent-Type: multipart/alternative; boundary=same\r\n\r\n--same\r\n\r\nx\r\n--same--\r\n", nil},
		{"no closing delimiter", DefectUnterminatedMultipart, 0, mimeTop + "Content-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\n\r\nfirst\r\n--b\r\n\r\nsecond\r\n", func(t *testing.T, data []byte, m *Message) {
			if len(m.Parts) != 3 || m.Parts[0].Terminated || body(data, m.Parts[2]) != "second\r\n" || m.Parts[0].Epilogue != nil {
				t.Fatalf("parts %+v", m.Parts)
			}
		}},
		{"no delimiter at all", DefectUnterminatedMultipart, 0, mimeTop + "Content-Type: multipart/mixed; boundary=b\r\n\r\njust a preamble\r\n", func(t *testing.T, data []byte, m *Message) {
			if len(m.Parts) != 1 || m.Parts[0].Kind != KindMultipart || string(data[m.Parts[0].Preamble.Start:m.Parts[0].Preamble.End]) != "just a preamble\r\n" {
				t.Fatalf("parts %+v", m.Parts)
			}
		}},
		{"inner cut off by the outer delimiter", DefectUnterminatedMultipart, 1, mimeTop + "Content-Type: multipart/mixed; boundary=outer\r\n\r\n--outer\r\nContent-Type: multipart/alternative; boundary=inner\r\n\r\n--inner\r\n\r\ninner text\r\n--outer\r\n\r\nsecond outer\r\n--outer--\r\n", func(t *testing.T, data []byte, m *Message) {
			if len(m.Parts) != 4 || m.Parts[3].Parent != 0 || body(data, m.Parts[2]) != "inner text" || body(data, m.Parts[3]) != "second outer" || !m.Parts[0].Terminated {
				t.Fatalf("parts %+v", m.Parts)
			}
		}},
		{"closing delimiter first", DefectEmptyMultipart, 0, mimeTop + "Content-Type: multipart/mixed; boundary=b\r\n\r\n--b--\r\nepilogue\r\n", func(t *testing.T, data []byte, m *Message) {
			if len(m.Parts) != 1 || !m.Parts[0].Terminated || string(data[m.Parts[0].Epilogue.Start:m.Parts[0].Epilogue.End]) != "epilogue\r\n" {
				t.Fatalf("parts %+v", m.Parts)
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			data := []byte(c.msg)
			m, err := parseBytes(t, data, DefaultLimits())
			if err != nil {
				t.Fatal(err)
			}
			d := wantDefect(t, m, c.defect, c.part)
			if d.Offset < 0 || d.Offset > int64(len(data)) { // the end of the file is a position too
				t.Fatalf("defect offset %d", d.Offset)
			}
			if c.check != nil {
				c.check(t, data, m)
			}
		})
	}
}

// Defects carry the position of their first occurrence and count the rest, so the list stays bounded.
func TestDefectsArePositionedAndCounted(t *testing.T) {
	msg := "Subject: ok\r\nX-A: a\x01\r\nX-B: b\x02\r\nX-C: c\x03\r\n\r\nb\r\n"
	m := mustParse(t, msg)
	d := wantDefect(t, m, DefectControlCharInHeader, 0)
	if d.Count != 3 || d.Offset != int64(strings.Index(msg, "X-A")) || len(m.Defects) != 1 {
		t.Fatalf("defects %+v", m.Defects)
	}
	d = wantDefect(t, mustParse(t, "From: a@example.com\r\nTo: b@example.com\r\nFrom: c@example.com\r\n\r\nb\r\n"), "duplicate_from", 0)
	if d.Offset != int64(len("From: a@example.com\r\nTo: b@example.com\r\n")) || d.Detail != "from" {
		t.Fatalf("defect %+v", d)
	}
}

// What is legal, or obsolete but allowed to be read, is not a defect.
func TestNoDefectInvented(t *testing.T) {
	for _, msg := range []string{
		"Subject : obsolete space before the colon\r\n\r\nb\r\n",
		"Subject: no body and no blank line\r\n",
		"Subject: no line end at all",
		"",
		mimeTop + "Content-Type: text/plain; charset=utf-8;\r\n\r\ntrailing semicolon\r\n",
		mimeTop + "Content-Type: text/plain (a comment); charset=\"utf-8\" (another)\r\n\r\nb\r\n",
		mimeTop + "Content-Type: multipart/mixed; boundary=b\r\n\r\n--b   \r\n\r\nx\r\n--b--\t\r\n",
		mimeTop + "Content-Type: multipart/mixed; boundary=\"has space\"\r\n\r\n--has space\r\n\r\nx\r\n--has space--\r\n",
		"From: Sender <a@example.com>\r\nSender: a@example.com\r\nTo: undisclosed-recipients:;\r\n\r\nb\r\n",
		"From: a@example.com, b@example.com\r\nSender: a@example.com\r\n\r\nb\r\n",
		"Date: Sat, 5 Dec 2026 11:15:00 +0100 (CET)\r\nMessage-ID: <x.y@example.com> (comment)\r\n\r\nb\r\n",
		"Subject: =?unknown-8bit?Q?abc?=\r\n\r\nb\r\n",
	} {
		m := mustParse(t, msg)
		if len(m.Defects) != 0 {
			t.Fatalf("%q: defects %+v", msg, m.Defects)
		}
	}
}

// A delimiter is the boundary and then only white space; anything else is body text.
func TestDelimiterMatchingIsStrict(t *testing.T) {
	msg := mimeTop + "Content-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\n\r\n--bX\r\n --b\r\n--b-\r\n--b--x\r\n--b \t\r\n\r\nsecond\r\n--b--\r\n"
	data := []byte(msg)
	m := mustParse(t, msg)
	if len(m.Parts) != 3 {
		t.Fatalf("%d parts", len(m.Parts))
	}
	if body(data, m.Parts[1]) != "--bX\r\n --b\r\n--b-\r\n--b--x" || body(data, m.Parts[2]) != "second" {
		t.Fatalf("bodies %q %q", body(data, m.Parts[1]), body(data, m.Parts[2]))
	}
}

// An empty body between two delimiters, and a body that ends in blank lines: the line break before a
// delimiter belongs to the delimiter, the others to the body.
func TestBodyRanges(t *testing.T) {
	msg := mimeTop + "Content-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\n\r\n--b\r\n\r\ntext\r\n\r\n\r\n--b--\r\n"
	data := []byte(msg)
	m := mustParse(t, msg)
	if body(data, m.Parts[1]) != "" || body(data, m.Parts[2]) != "text\r\n\r\n" || m.Parts[1].Header.Start != m.Parts[1].Header.End {
		t.Fatalf("bodies %q %q", body(data, m.Parts[1]), body(data, m.Parts[2]))
	}
}

// An inner delimiter followed at once by an outer one: the inner multipart's last part is empty and the inner
// multipart ends where the outer delimiter starts, not inside its own delimiter line (found by fuzzing).
func TestInnerDelimiterRightBeforeOuter(t *testing.T) {
	msg := mimeTop + "Content-Type: multipart/mixed; boundary=outer\r\n\r\n--outer\r\nContent-Type: multipart/alternative; boundary=inner\r\n\r\n--inner\r\n--outer--\r\n"
	m := mustParse(t, msg)
	inner, last := m.Parts[1], m.Parts[2]
	at := int64(strings.Index(msg, "--outer--"))
	if inner.Body.End != at || last.Header.Start != at || last.Body.End != at || inner.Terminated || !m.Parts[0].Terminated {
		t.Fatalf("inner %+v, last %+v, outer delimiter at %d", inner, last, at)
	}
	wantDefect(t, m, DefectUnterminatedMultipart, 1)
	wantDefect(t, m, DefectMissingHeaderSeparator, 2)
}

// A message with LF line ends (a file from elsewhere) parses, with the line ends recorded.
func TestLFOnlyMessage(t *testing.T) {
	data := []byte(strings.ReplaceAll(string(loadMessage(t, "alternative.eml")), "\r\n", "\n"))
	m, err := parseBytes(t, data, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Parts) != 3 || body(data, m.Parts[1]) != "Hello in text." || !m.Parts[0].Terminated {
		t.Fatalf("parts %+v", m.Parts)
	}
	wantDefect(t, m, DefectBareLFInHeader, 0)
	wantDefect(t, m, DefectBareLFInHeader, 1)
}

// A digest's parts are messages unless they say otherwise (RFC 2046 5.1.5).
func TestDigestDefaultsToMessages(t *testing.T) {
	m := mustParse(t, mimeTop+"Content-Type: multipart/digest; boundary=d\r\n\r\n--d\r\n\r\nSubject: one\r\n\r\nx\r\n--d\r\nContent-Type: text/plain\r\n\r\ny\r\n--d--\r\n")
	// part 1 is the message, part 2 the attached message itself, part 3 the text
	if m.Parts[1].Kind != KindMessage || contentType(m.Parts[1]) != "message/rfc822" || !m.Parts[1].ContentType.Defaulted || m.Parts[2].Parent != 1 || contentType(m.Parts[3]) != "text/plain" || m.Parts[3].Parent != 0 {
		t.Fatalf("parts %+v", m.Parts)
	}
	wantNoDefects(t, m)
}
