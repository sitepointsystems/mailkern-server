// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sitepointsystems/mailkern-server/mailserver/applenote"
)

// FuzzNoteMessage: any message in the Notes folder is read without a failure: Note/get and Note/query answer, every
// Note has valid ids and a text without CR, and a message without the note type is no Note.
func FuzzNoteMessage(f *testing.F) {
	f.Add(appleNote)
	f.Add(strings.Replace(appleNote, "7bit", "quoted-printable", 1) + "=C3=BC=\r\nx")
	f.Add("X-Uniform-Type-Identifier: com.apple.mail-note\r\nContent-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\nContent-Type: text/plain\r\n\r\na\r\n--b--\r\n")
	f.Add("X-Uniform-Type-Identifier: com.apple.mail-note\r\nX-Universally-Unique-Identifier:\r\nDate: nope\r\n\r\n")
	f.Fuzz(func(t *testing.T, msg string) {
		if len(msg) > 64<<10 {
			return
		}
		ts := newTestServer(t, nil)
		h := ts.handle(t, mbOne)
		if _, err := h.Append(notesFolderOf(t, h, "Notes"), strings.NewReader(msg), time.Unix(1_800_000_000, 0), 0, nil); err != nil {
			return // refused by the store
		}
		rs := ts.notes(t, `["Note/get",{"accountId":"ACCT"},"g"],["Note/query",{"accountId":"ACCT","filter":{"text":"a"}},"q"]`)
		list := args(t, rs, 0, "Note/get")["list"].([]any)
		args(t, rs, 1, "Note/query")
		if !strings.Contains(strings.ToLower(msg), "com.apple.mail-note") && len(list) != 0 {
			t.Fatalf("not a note, yet %v", list)
		}
		for _, o := range list {
			n := o.(map[string]any)
			if !validID(n["id"].(string)) || !strings.HasPrefix(n["emailId"].(string), "e") || strings.Contains(n["text"].(string), "\r") {
				t.Fatalf("%v", n)
			}
		}
	})
}

// FuzzNoteRoundTrip: a note created with any title and HTML is refused with a SetError or read back with that
// title and the same text.
func FuzzNoteRoundTrip(f *testing.F) {
	f.Add("Shopping", "<div>Milk</div>")
	f.Add("Grüße", "ä\r\n\rb\n"+strings.Repeat("y", 1200))
	f.Add("", "<html><body>&amp;</body></html>\n\n")
	f.Fuzz(func(t *testing.T, title, html string) {
		// JSON would replace bytes that are not UTF-8, and an ASCII title that looks like an RFC 2047 word is read
		// as one (as every mail reader does)
		if len(html) > 64<<10 || !utf8.ValidString(title) || !utf8.ValidString(html) || strings.Contains(title, "=?") {
			return
		}
		ts := newTestServer(t, nil)
		obj, _ := json.Marshal(map[string]any{"a": map[string]any{"title": title, "html": html}})
		rs := ts.notes(t, `["Note/set",{"accountId":"ACCT","create":`+string(obj)+`},"s"],["Note/get",{"accountId":"ACCT","ids":["#a"]},"g"]`)
		s := args(t, rs, 0, "Note/set")
		if nc, _ := s["notCreated"].(map[string]any); nc != nil {
			if se := nc["a"].(map[string]any); se["type"] == "serverFail" || se["type"] == "" {
				t.Fatalf("%v", se)
			}
			return
		}
		list := args(t, rs, 1, "Note/get")["list"].([]any)
		if len(list) != 1 {
			t.Fatalf("%v", rs)
		}
		n := list[0].(map[string]any)
		if n["title"] != strings.TrimSpace(title) {
			t.Fatalf("title %q != %q", n["title"], title)
		}
		if got, want := n["text"].(string), applenote.Text(applenote.Document(html)); got != want {
			t.Fatalf("text %q != %q", got, want)
		}
	})
}
