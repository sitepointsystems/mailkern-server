package dkim

import (
	"context"
	"strings"
	"testing"
	"time"
)

// FuzzBodyCanonicalization: however a body arrives in pieces, the streaming canonicalization gives what a
// plain line-by-line reading of RFC 6376 gives for the whole body.
func FuzzBodyCanonicalization(f *testing.F) {
	f.Add(" C \r\nD \t E\r\n\r\n\r\n", 3)
	f.Add("", 0)
	f.Add("a\r", 1)
	f.Add("\r\n \t\r\nx", 2)
	f.Fuzz(func(t *testing.T, body string, split int) {
		if len(body) > 1<<16 {
			return
		}
		if split < 0 || split > len(body) {
			split = len(body) / 2
		}
		for _, c := range []string{Simple, Relaxed} {
			var rec recorder
			b := newBodyHasher(c, &rec, -1)
			b.Write([]byte(body[:split]))
			b.Write([]byte(body[split:]))
			n := b.finish()
			if got, want := rec.String(), referenceBody(body, c); got != want || n != int64(len(want)) {
				t.Fatalf("%s %q: got %q (%d), want %q", c, body, got, n, want)
			}
		}
	})
}

// referenceBody is the RFC's procedure on whole lines: split at CRLF (or a bare LF), canonicalize each line,
// drop the empty lines at the end, end every line with CRLF.
func referenceBody(body, c string) string {
	body = strings.ReplaceAll(body, "\r\n", "\n")
	ls := strings.Split(body, "\n")
	if ls[len(ls)-1] == "" {
		ls = ls[:len(ls)-1]
	}
	for i, l := range ls {
		if c == Relaxed {
			l = strings.Join(strings.FieldsFunc(l, func(r rune) bool { return r == ' ' || r == '\t' }), " ")
			if len(ls[i]) > 0 && (ls[i][0] == ' ' || ls[i][0] == '\t') && l != "" {
				l = " " + l
			}
		}
		ls[i] = l
	}
	for len(ls) > 0 && ls[len(ls)-1] == "" {
		ls = ls[:len(ls)-1]
	}
	if len(ls) == 0 {
		if c == Simple {
			return "\r\n"
		}
		return ""
	}
	return strings.Join(ls, "\r\n") + "\r\n"
}

// FuzzVerify: any message, with any signature fields, is answered within the bounds and never panics; a
// result always names a status.
func FuzzVerify(f *testing.F) {
	f.Add(rfc8463Message)
	f.Add("DKIM-Signature: v=1; a=rsa-sha256; d=example.com; s=s; h=from; bh=; b=\r\nFrom: x\r\n\r\nbody")
	f.Add("DKIM-Signature: ;;\r\n\r\n")
	f.Add("DKIM-Signature: v=1; a=ed25519-sha256; c=simple; d=a.b; s=c; h=from:from; l=2; x=1; bh=AA==; b=AA==\r\nfrom:x\r\n\r\n")
	keys := map[string]string{}
	for k, v := range rfc8463Keys {
		keys[k] = v
	}
	lookup := zone(keys)
	f.Fuzz(func(t *testing.T, msg string) {
		if len(msg) > 1<<16 {
			return
		}
		res, err := Verify(context.Background(), strings.NewReader(msg), lookup, time.Unix(1700000000, 0))
		if err != nil {
			return
		}
		if len(res) > MaxSignatures {
			t.Fatalf("%d results", len(res))
		}
		for _, r := range res {
			switch r.Status {
			case Pass, Fail, PermError, TempError:
			default:
				t.Fatalf("status %q", r.Status)
			}
		}
	})
}

// FuzzParseKeyRecord: any TXT value parses or is refused without a panic; one that parses has a key.
func FuzzParseKeyRecord(f *testing.F) {
	for _, v := range rfc8463Keys {
		f.Add(v)
	}
	f.Add("v=DKIM1; p=")
	f.Add("k=ed25519;;p=AAAA")
	f.Fuzz(func(t *testing.T, txt string) {
		rec, err := parseKeyRecord(txt)
		if err == nil && rec.key == nil {
			t.Fatalf("%q: parsed without a key", txt)
		}
	})
}
