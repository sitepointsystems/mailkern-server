package imapd

import (
	"bufio"
	"bytes"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sitepointsystems/mailkern-server/mailserver/mimeparse"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// FuzzParseCommand feeds the command reader, the command parser and the argument parsers. Nothing may panic, a
// command never exceeds its limit, and quoted text parses back to itself.
func FuzzParseCommand(f *testing.F) {
	for _, seed := range []string{
		"a1 NOOP\r\n",
		"a2 LOGIN {3}\r\none {5+}\r\nsecret\r\n",
		`a3 LIST "" "*"` + "\r\n",
		`a4 STATUS "Entw&APw-rfe" (MESSAGES UNSEEN)` + "\r\n",
		`a5 ID ("name" "x" "version" NIL)` + "\r\n",
		"a6 AUTHENTICATE PLAIN AG9uZUBleGFtcGxlLmNvbQBwYXNz\r\n",
		"a7 LOGIN {99999}\r\n",
		"a8 NOOP\n",
		`a9 LOGIN "a\"b\\c" x` + "\r\n",
		"b1 FETCH 1:*,3 (UID FLAGS BODY.PEEK[1.2.HEADER.FIELDS (From \"To\")]<0.100> BODYSTRUCTURE)\r\n",
		"b2 STORE 2:4 +FLAGS.SILENT (\\Seen $Label1)\r\n",
		"b3 SEARCH CHARSET UTF-8 OR (FROM x SINCE 1-Feb-2026) NOT UID 1:* HEADER Subject {3+}\r\nabc\r\n",
		"c1 APPEND {5+}\r\nINBOX (\\Seen $X) \" 5-Dec-2026 10:00:00 +0100\" {7+}\r\nSubj: x\r\nc2 UID MOVE 1:* Trash\r\n",
		"c3 APPEND Drafts {12}\r\nhello\r\n",
		"c4 IDLE\r\nDONE\r\nc5 UID EXPUNGE 4,6:7\r\n",
		`d1 SETACL "Other Users/one@example.com/INBOX" two@example.com +lrs` + "\r\n",
		"d2 GETACL INBOX\r\nd3 LISTRIGHTS INBOX {15+}\r\ntwo@example.com\r\nd4 MYRIGHTS \"Shared Folders/team@example.com/INBOX\"\r\n",
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		r := &commandReader{br: bufio.NewReader(bytes.NewReader(data)), max: 1024, maxNonSync: 64, cont: func() error { return nil }}
		for i := 0; i < 8; i++ {
			b, err := r.read()
			if err != nil {
				if err == errLiteralLarge {
					continue
				}
				if err == errAppendData {
					// The message is the session's to stream; here it is skipped, and the line goes on.
					if r.appendN < 0 || !isAppendData(b) {
						t.Fatalf("APPEND data of %d bytes after %q", r.appendN, b)
					}
					if _, err := r.br.Discard(int(min(r.appendN, 1<<20))); err != nil {
						break
					}
					continue
				}
				break
			}
			if len(b) > 1024 {
				t.Fatalf("a command of %d bytes", len(b))
			}
			c, err := parseCommand(b)
			if err != nil {
				_ = tagOf(b)
				continue
			}
			// Each argument parser on its own copy of the arguments.
			args := c.args.b[c.args.i:]
			for _, parse := range []func(*parser) error{
				func(p *parser) error { _, err := p.astring(); return err },
				func(p *parser) error { _, err := p.listMailbox(); return err },
				func(p *parser) error { _, _, err := p.nstring(); return err },
				func(p *parser) error { _, err := p.atomList(16); return err },
				func(p *parser) error { _, err := p.fetchAtts(); return err },
				func(p *parser) error { _, _, err := p.flagArgs(); return err },
				func(p *parser) error { _, err := p.appendDate(); return err },
				func(p *parser) error { _, err := p.searchProgram(); return err },
				func(p *parser) error {
					set, err := p.seqSet()
					if err == nil {
						r := set.resolve(100)
						for i := 1; i < len(r); i++ {
							if r[i][0] <= r[i-1][1] {
								t.Fatalf("ranges overlap: %v", r)
							}
						}
					}
					return err
				},
				func(p *parser) error {
					s, err := p.str()
					if err == nil {
						q := &parser{b: []byte(quote(s))}
						back, err := q.str()
						if err != nil || back != s || !q.done() {
							t.Fatalf("quote(%q) = %q does not parse back: %q %v", s, quote(s), back, err)
						}
					}
					return err
				},
			} {
				p := &parser{b: args}
				_ = parse(p)
				if p.i > len(p.b) {
					t.Fatal("the parser ran past its input")
				}
			}
		}
	})
}

// FuzzFetchMessage feeds any message through what FETCH writes: ENVELOPE and BODYSTRUCTURE must keep IMAP's
// shape whatever the message holds, and a section's pieces must stay inside the file.
func FuzzFetchMessage(f *testing.F) {
	f.Add([]byte(mixedMessage), "2.HEADER")
	f.Add([]byte(plainMessage), "1")
	f.Add([]byte("Content-Type: multipart/mixed; boundary=x\r\n\r\n--x\r\nContent-Type: message/rfc822\r\nContent-Transfer-Encoding: base64\r\n\r\nAAAA\r\n--x--\r\n"), "1.1.MIME")
	f.Add([]byte("Subject: \x01\x7f\xff\"\\\r\nFrom: g: a@b.c, d@e.f;\r\n\r\n"), "HEADER.FIELDS (Subject \"From\")")
	f.Fuzz(func(t *testing.T, data []byte, spec string) {
		if len(data) > 1<<16 || len(spec) > 256 {
			return
		}
		ra := bytes.NewReader(data)
		m, err := mimeparse.Parse(ra, int64(len(data)), mimeparse.DefaultLimits())
		if err != nil {
			return
		}
		var b strings.Builder
		b.WriteString("* 1 FETCH (ENVELOPE ")
		writeEnvelope(&b, mimeparse.EnvelopeOf(&m.Headers))
		if bs, err := m.BodyStructure(ra, 0, mimeparse.DefaultLimits()); err == nil {
			b.WriteString(" BODYSTRUCTURE ")
			writeBody(&b, bs, true)
			b.WriteString(" BODY ")
			writeBody(&b, bs, false)
		}
		b.WriteString(")")
		if err := checkSyntax(b.String()); err != nil {
			t.Fatalf("%v: %q", err, b.String())
		}
		p := &parser{b: []byte("[" + spec + "]")}
		sec, err := p.section()
		if err != nil {
			return
		}
		d := &msgData{m: store.Message{Size: int64(len(data))}, ra: ra}
		pieces, err := sectionData(d, sec)
		if err != nil {
			return
		}
		for _, pc := range pieces {
			if pc.file && (pc.off < 0 || pc.n < 0 || pc.off+pc.n > int64(len(data))) {
				t.Fatalf("a piece outside the file: %+v of %d bytes", pc, len(data))
			}
			if !pc.file && len(pc.b) > maxFieldsSection+maxHeaderName+1024 {
				t.Fatalf("a section of %d bytes", len(pc.b))
			}
		}
		for _, pc := range cut(pieces, 3, 5) {
			if pc.size() > 5 {
				t.Fatal("cut kept too much")
			}
		}
	})
}

// FuzzModifiedUTF7: whatever decodes encodes back to the same bytes, and every valid name round-trips.
func FuzzModifiedUTF7(f *testing.F) {
	for _, seed := range []string{"INBOX", "Entw&APw-rfe", "&-", "&ZeVnLIqe-", "&2D3eAA-", "&", "&AGE-", "Entwürfe"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if name, err := decodeMUTF7(s); err == nil {
			if !utf8.ValidString(name) {
				t.Fatalf("%q decoded to invalid UTF-8", s)
			}
			if back := encodeMUTF7(name); back != s {
				t.Fatalf("%q decoded to %q, which encodes to %q", s, name, back)
			}
		}
		if name, err := decodeName(s); err == nil && (!utf8.ValidString(name) || name == s && hasControl(s)) {
			t.Fatalf("%q read as the name %q", s, name)
		}
		if utf8.ValidString(s) {
			enc := encodeMUTF7(s)
			name, err := decodeMUTF7(enc)
			if err != nil && !hasControl(s) {
				t.Fatalf("encode(%q) = %q does not decode: %v", s, enc, err)
			}
			if err == nil && name != s {
				t.Fatalf("round trip %q -> %q -> %q", s, enc, name)
			}
		}
	})
}
