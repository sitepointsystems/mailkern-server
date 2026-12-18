// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package vacation

import (
	"bytes"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/mail"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/sieve"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

var box = store.Mailbox{Tenant: "11111111-1111-4111-8111-111111111111", ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"}

func newStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.New(filepath.Join(t.TempDir(), "mailkern-mail"), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func mailOf(t *testing.T, msg string) *sieve.Mail {
	t.Helper()
	m, err := sieve.NewMail(strings.NewReader(msg), int64(len(msg)))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func ptr(s string) *string { return &s }

func TestLoadSaveAndActive(t *testing.T) {
	st := newStore(t)
	r, err := Load(st, box)
	if err != nil || r.IsEnabled || r.Version != 1 {
		t.Fatalf("%+v %v", r, err)
	}
	from := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	to := from.Add(14 * 24 * time.Hour)
	want := Response{Seq: 3, IsEnabled: true, FromDate: &from, ToDate: &to, Subject: ptr("Away"), HTMLBody: ptr("<p>Æ</p>")}
	if err := Save(st, box, want); err != nil {
		t.Fatal(err)
	}
	got, err := Load(st, box)
	if err != nil || got.Seq != 3 || !got.IsEnabled || !got.FromDate.Equal(from) || *got.HTMLBody != "<p>Æ</p>" || got.TextBody != nil {
		t.Fatalf("%+v %v", got, err)
	}
	for at, active := range map[time.Time]bool{from.Add(-time.Second): false, from: true, to.Add(-time.Second): true, to: false} {
		if got.Active(at) != active {
			t.Fatalf("%v: %v", at, !active)
		}
	}
	got.IsEnabled = false
	if got.Active(from) {
		t.Fatal("active while off")
	}
	if (Response{IsEnabled: true}).Active(time.Time{}) != true {
		t.Fatal("open dates are not active")
	}
	if err := st.WriteSetting(box, SettingName, []byte(`{"version":2}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(st, box); err == nil {
		t.Fatal("a later version was read")
	}
}

func TestClaim(t *testing.T) {
	st := newStore(t)
	r := Response{Seq: 1, IsEnabled: true}
	now := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	claim := func(sender string, at time.Time) bool {
		t.Helper()
		ok, err := Claim(st, box, r, sender, at)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if !claim("a@example.org", now) || claim("a@example.org", now.Add(Interval-time.Second)) || !claim("b@example.org", now) {
		t.Fatal("once per sender per interval")
	}
	if !claim("a@example.org", now.Add(Interval)) {
		t.Fatal("not again after the interval")
	}
	r.Seq = 2
	if !claim("b@example.org", now.Add(time.Minute)) {
		t.Fatal("a changed response did not start afresh")
	}
	// the list stays within its bound, the oldest going first
	defer func(n int) { maxReplies = n }(maxReplies)
	maxReplies = 50
	for i := 0; i < maxReplies+5; i++ {
		claim(fmt.Sprintf("s%d@example.org", i), now.Add(time.Duration(i)*time.Second))
	}
	data, err := st.ReadSetting(box, RepliesSetting)
	if err != nil || bytes.Count(data, []byte("@example.org")) != maxReplies {
		t.Fatalf("%d remembered, %v", bytes.Count(data, []byte("@example.org")), err)
	}
	if !claim("s0@example.org", now.Add(time.Hour)) || claim(fmt.Sprintf("s%d@example.org", maxReplies+4), now.Add(time.Hour)) {
		t.Fatal("the wrong sender was forgotten")
	}
	// a damaged log starts afresh rather than stopping replies
	if err := st.WriteSetting(box, RepliesSetting, []byte("{")); err != nil {
		t.Fatal(err)
	}
	if !claim("s1@example.org", now.Add(time.Hour)) {
		t.Fatal("a damaged log stopped the reply")
	}
}

func TestBase(t *testing.T) {
	for in, want := range map[string]string{"One+tag@Example.com": "one@example.com", "one@example.com": "one@example.com", "+x@example.com": "+x@example.com", "none": "none"} {
		if got := Base(in); got != want {
			t.Fatalf("%q: %q", in, got)
		}
	}
}

func TestMessage(t *testing.T) {
	now := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	in := mailOf(t, "From: a@example.org\r\nTo: one@example.com\r\nSubject: =?utf-8?q?Hj=C3=A6lp?=\r\nMessage-ID: <m1@example.org>\r\n\r\nx\r\n")
	// a subject with a line break and a non-ASCII text are written safely
	r := Response{Subject: ptr("Væk\r\nBcc: victim@example.net"), TextBody: ptr("Line one\nLine two")}
	out := Message(r, "one@example.com", "a@example.org", in, now, "mx.example.com")
	msg, err := mail.ReadMessage(bytes.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	if msg.Header.Get("Bcc") != "" || strings.Contains(string(out), "\r\nBcc:") {
		t.Fatalf("a header was injected:\n%s", out)
	}
	subject, err := new(mime.WordDecoder).DecodeHeader(msg.Header.Get("Subject"))
	if err != nil || subject != "Væk  Bcc: victim@example.net" {
		t.Fatalf("%q %v", subject, err)
	}
	if msg.Header.Get("In-Reply-To") != "<m1@example.org>" || msg.Header.Get("Auto-Submitted") != "auto-replied (vacation)" ||
		!strings.HasSuffix(msg.Header.Get("Message-ID"), "@mx.example.com>") || msg.Header.Get("Date") != now.Format(time.RFC1123Z) {
		t.Fatalf("%v", msg.Header)
	}
	// without a subject: "Auto: " and the message's, decoded and encoded again
	out = Message(Response{}, "one@example.com", "a@example.org", in, now, "mx.example.com")
	msg, _ = mail.ReadMessage(bytes.NewReader(out))
	if s, _ := new(mime.WordDecoder).DecodeHeader(msg.Header.Get("Subject")); s != "Auto: Hjælp" {
		t.Fatalf("%q", s)
	}
	// a message without a Message-ID gets no In-Reply-To
	out = Message(Response{}, "one@example.com", "a@example.org", mailOf(t, "From: a@example.org\r\n\r\nx\r\n"), now, "h")
	if strings.Contains(string(out), "In-Reply-To") || !strings.Contains(string(out), "Subject: Auto:\r\n") {
		t.Fatalf("%s", out)
	}
	// no line is over the SMTP limit, whatever the body
	for _, subj := range []string{strings.Repeat("ø", MaxSubject/2), strings.Repeat("x", MaxSubject)} {
		long := Message(Response{Subject: ptr(subj), TextBody: ptr(strings.Repeat("ø", 5000))}, "one@example.com", "a@example.org", in, now, "h")
		for _, l := range strings.Split(string(long), "\r\n") {
			if len(l) > 998 {
				t.Fatalf("a line of %d bytes", len(l))
			}
		}
		msg, _ := mail.ReadMessage(bytes.NewReader(long))
		if s, err := new(mime.WordDecoder).DecodeHeader(msg.Header.Get("Subject")); err != nil || s != subj {
			t.Fatalf("the subject came back as %q, %v", s, err)
		}
	}
}

func TestReasonHeaders(t *testing.T) {
	base := "From: a@example.org\r\nTo: Team <one+news@example.com>, b@example.org\r\nSubject: s\r\n"
	for _, c := range []struct {
		hdr, want string
	}{
		{"", ""},
		{"Auto-Submitted: no\r\n", ""},
		{"Auto-Submitted: auto-replied\r\n", "Auto-Submitted"},
		{"Precedence: junk\r\n", "Precedence"},
		{"Precedence: first-class\r\n", ""},
		{"List-Post: <mailto:l@example.org>\r\n", "List-Post"},
		{"X-Auto-Response-Suppress: All\r\n", "no automatic reply"},
		{"X-Auto-Response-Suppress: DR, RN\r\n", ""},
	} {
		got := Reason(Incoming{MailFrom: "a@example.org", Recipient: "one@example.com", Authenticated: true, Mail: mailOf(t, c.hdr+base+"\r\nx\r\n")})
		if c.want == "" && got != "" || c.want != "" && !strings.Contains(got, c.want) {
			t.Fatalf("%q: %q", c.hdr, got)
		}
	}
	// named in Cc counts; named nowhere does not
	if got := Reason(Incoming{MailFrom: "a@example.org", Recipient: "one@example.com", Authenticated: true, Mail: mailOf(t, "To: x@example.org\r\nCc: ONE@example.com\r\n\r\nx\r\n")}); got != "" {
		t.Fatal(got)
	}
	if got := Reason(Incoming{MailFrom: "a@example.org", Recipient: "one@example.com", Authenticated: true, Mail: mailOf(t, "To: undisclosed-recipients:;\r\n\r\nx\r\n")}); got == "" {
		t.Fatal("a reply to mail that does not name the recipient")
	}
}

func TestHTMLText(t *testing.T) {
	for in, want := range map[string]string{
		"<p>Away</p><p>Back <b>soon</b></p>":                       "Away\n\nBack soon",
		"<div>one</div><div>two</div>":                             "one\ntwo",
		"Line<br>two<br/>three":                                    "Line\ntwo\nthree",
		"<style>p{x}</style><script>alert(1)</script>Hi &amp; bye": "Hi & bye",
		"<ul><li>a</li><li>b</li></ul>\n\n\n<div>c</div>":          "a\nb\n\nc",
		"no html":                                                  "no html",
		"<p>bad \xff byte</p>":                                     "bad � byte",
	} {
		if got := HTMLText(in); got != want {
			t.Fatalf("%q: %q", in, got)
		}
	}
}

func FuzzMessage(f *testing.F) {
	f.Add("Subject: x\r\nMessage-ID: <a@b>\r\nReferences: <c@d> <e@f>\r\n\r\nbody", "subj", "text", "<p>html</p>")
	f.Fuzz(func(t *testing.T, msg, subject, text, html string) {
		m, err := sieve.NewMail(strings.NewReader(msg), int64(len(msg)))
		if err != nil {
			return
		}
		r := Response{Subject: &subject, TextBody: &text}
		if html != "" {
			r.HTMLBody = &html
		}
		out := Message(r, "one@example.com", "a@example.org", m, time.Unix(0, 0), "h")
		parsed, err := mail.ReadMessage(bytes.NewReader(out))
		if err != nil {
			t.Fatalf("%v\n%q", err, out)
		}
		for _, k := range []string{"Bcc", "Cc", "Reply-To"} {
			if parsed.Header.Get(k) != "" {
				t.Fatalf("%s injected:\n%q", k, out)
			}
		}
		if len(parsed.Header["From"]) != 1 || len(parsed.Header["To"]) != 1 {
			t.Fatalf("%q", out)
		}
	})
}
