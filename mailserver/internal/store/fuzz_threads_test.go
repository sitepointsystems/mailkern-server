package store

import (
	"bytes"
	"strings"
	"testing"
	"unicode/utf8"
)

// FuzzThreadInfo: any header gives thread keys an append record accepts, at most maxThreadRefs references and
// no key twice, and reads no further than maxThreadHeader; a thread subject is valid UTF-8, in lower case,
// trimmed, with single spaces.
func FuzzThreadInfo(f *testing.F) {
	for _, s := range []string{
		"Message-ID: <a@example.com>\r\nIn-Reply-To: <b@example.com>\r\nReferences: <c@example.com>\r\n <b@example.com>\r\nSubject: Re: [x] Fwd: hi (fwd)\r\n\r\nbody",
		"Subject: =?UTF-8?B?w7w=?= =?ISO-8859-1?Q?=E9?= =?KOI8-R?Q?=C1?=\r\n\r\n",
		"References: <<a>> <a b> <> <x\r\nmessage-id:<A@B>\r\n",
		"\r\n\r\nMessage-ID: <body@example.com>\r\n",
		"Subject: re: RE: Re:re:\r\n\tfwd:\r\n",
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, header []byte) {
		r := bytes.NewReader(header)
		ti := readThreadInfo(r)
		if read := len(header) - r.Len(); read > maxThreadHeader {
			t.Fatalf("read %d bytes", read)
		}
		rec := record{ThreadID: ti.id, ThreadRefs: ti.refs, ThreadSubj: ti.subj}
		if !validThreadKeys(rec) || ti.subj == "" {
			t.Fatalf("%+v", ti)
		}
		seen := map[string]bool{ti.id: true}
		for _, k := range ti.refs {
			if seen[k] {
				t.Fatalf("a key twice: %+v", ti)
			}
			seen[k] = true
		}
		s := threadSubject(string(header))
		if !utf8.ValidString(s) || strings.TrimSpace(s) != s || strings.Contains(s, "  ") || strings.ToLower(s) != s {
			t.Fatalf("%q", s)
		}
	})
}
