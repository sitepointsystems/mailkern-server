package jmapd

import (
	"mime"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// FuzzBlobNames: any blob id, media type and file name from a download URL or an upload's Content-Type. A blob id
// is an upload or a message blob in its exact form or nothing; the Content-Type and Content-Disposition written
// hold no control character, read back as a media type, and the disposition is always an attachment.
func FuzzBlobNames(f *testing.F) {
	for _, s := range [][3]string{
		{"U" + strings.Repeat("a", 32), "text/plain; charset=utf-8", "notes.txt"},
		{"B" + strings.Repeat("0", 32) + "p12", "TEXT/HTML; Charset=UTF-8; boundary=x", "Grüße \"a\".pdf"},
		{"B" + strings.Repeat("0", 32) + "p012", "multipart/mixed", "../../etc/passwd"},
		{"Bxyz", "text/plain\r\nX-Injected: yes", "a\r\nb\x00c"},
		{"", "a/b; filename*=utf-8''%0d%0a", strings.Repeat("ü", 200)},
	} {
		f.Add(s[0], s[1], s[2])
	}
	f.Fuzz(func(t *testing.T, id, accept, name string) {
		if u := uploadOf(id); u != "" && (!store.ValidBlobID(u) || "U"+u != id) {
			t.Fatalf("upload %q from %q", u, id)
		}
		if blob, part, ok := parseMessageBlob(id); ok {
			want := "B" + blob
			if part >= 0 {
				want += "p" + itoa(part)
			}
			if want != id || !store.ValidBlobID(blob) {
				t.Fatalf("%q read as %q, %d", id, blob, part)
			}
		}
		mt := mediaType(accept)
		if strings.ContainsFunc(mt, isControl) {
			t.Fatalf("%q", mt)
		}
		if _, _, err := mime.ParseMediaType(mt); err != nil {
			t.Fatalf("%q: %v", mt, err)
		}
		d := disposition(name)
		if strings.ContainsFunc(d, isControl) {
			t.Fatalf("%q", d)
		}
		kind, params, err := mime.ParseMediaType(d)
		if err != nil || kind != "attachment" {
			t.Fatalf("%q: %v", d, err)
		}
		if fn, ok := params["filename"]; ok && strings.ContainsAny(fn, "/\\") {
			t.Fatalf("a path in %q", fn)
		}
	})
}

func isControl(r rune) bool { return r < 0x20 || r == 0x7f }

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}
