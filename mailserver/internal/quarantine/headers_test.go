package quarantine

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// M6.3: the quarantine screen's summary of a held message: decoded, cut, and never the body.
func TestHeadersEndpoint(t *testing.T) {
	st := newStore(t)
	mb := store.Mailbox{Tenant: tenantID, ID: mailboxID}
	msg := "From: =?UTF-8?Q?Gr=C3=BC=C3=9Fe?= <sender@example.com>\r\n" +
		"To: one@example.com, Two <two@example.com>\r\n" +
		"Cc: three@example.com\r\n" +
		"Reply-To: reply@example.com\r\n" +
		"Subject: =?UTF-8?B?w4RwZmVs?= and pears\r\n" +
		"Date: Mon, 7 Dec 2026 10:00:00 +0100\r\n" +
		"Message-ID: <abc@example.com>\r\n" +
		"\r\n" +
		"the secret body\r\n"
	if _, err := st.Quarantine(mb, blobID, []byte("X-Mailkern-Spam: yes, score=12.0\r\n"), strings.NewReader(msg)); err != nil {
		t.Fatal(err)
	}
	h := Handler(st, testToken, slog.New(slog.NewTextHandler(io.Discard, nil)))
	req := httptest.NewRequest(http.MethodPost, "/internal/v1/quarantine/headers", strings.NewReader(body(tenantID, mailboxID, blobID)))
	req.Header.Set("Authorization", "Bearer "+testToken)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "secret body") {
		t.Fatal("the body was sent")
	}
	var got Headers
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Subject == nil || *got.Subject != "Äpfel and pears" {
		t.Fatalf("subject %v", got.Subject)
	}
	if len(got.From) != 1 || got.From[0] != (Address{Name: "Grüße", Email: "sender@example.com"}) {
		t.Fatalf("from %+v", got.From)
	}
	if len(got.To) != 2 || got.To[1] != (Address{Name: "Two", Email: "two@example.com"}) || len(got.Cc) != 1 || len(got.ReplyTo) != 1 {
		t.Fatalf("%+v", got)
	}
	if got.Date == nil || *got.Date != "2026-12-07T09:00:00Z" || got.MessageID == nil || *got.MessageID != "abc@example.com" || got.Cut {
		t.Fatalf("%+v", got)
	}

	// another mailbox's request finds nothing; a released message neither
	if code, out := call(t, h, http.MethodPost, "/internal/v1/quarantine/headers", "Bearer "+testToken, body(tenantID, "33333333-3333-4333-8333-333333333333", blobID)); code != http.StatusNotFound || out["error"] != "not_held" {
		t.Fatalf("%d %v", code, out)
	}
	if _, err := st.Release(mb, blobID); err != nil {
		t.Fatal(err)
	}
	if code, out := call(t, h, http.MethodPost, "/internal/v1/quarantine/headers", "Bearer "+testToken, body(tenantID, mailboxID, blobID)); code != http.StatusNotFound || out["error"] != "not_held" {
		t.Fatalf("%d %v", code, out)
	}
	if code, _ := call(t, h, http.MethodPost, "/internal/v1/quarantine/headers", "Bearer x", body(tenantID, mailboxID, blobID)); code != http.StatusUnauthorized {
		t.Fatalf("the wrong token: %d", code)
	}
}

func TestSummarizeLimits(t *testing.T) {
	var to []string
	for i := 0; i < 30; i++ {
		to = append(to, "r"+strings.Repeat("x", i)+"@example.com")
	}
	long := strings.Repeat("é", 800) // 1,600 bytes
	msg := "To: " + strings.Join(to, ", ") + "\r\nCc: a@example.com, b@example.com\r\nSubject: " + long + "\x01\r\n\r\nbody"
	got := Summarize([]byte(msg))
	if len(got.To) != MaxAddresses || len(got.Cc) != 2 || got.MoreRecipients != 20 {
		t.Fatalf("to %d cc %d more %d", len(got.To), len(got.Cc), got.MoreRecipients)
	}
	if got.Subject == nil || len(*got.Subject) > MaxSubject || !utf8.ValidString(*got.Subject) || strings.ContainsRune(*got.Subject, 1) {
		t.Fatalf("subject %d bytes", len(*got.Subject))
	}
	if got.From == nil || len(got.From) != 0 || got.Date != nil || got.MessageID != nil || got.Cut {
		t.Fatalf("%+v", got)
	}

	// a header longer than what is read is cut, and says so
	huge := "Subject: first\r\n" + strings.Repeat("X-Filler: "+strings.Repeat("y", 900)+"\r\n", 400)
	got = Summarize([]byte(huge)[:MaxHeaderRead])
	if !got.Cut || got.Subject == nil || *got.Subject != "first" {
		t.Fatalf("cut %v subject %v", got.Cut, got.Subject)
	}
	// no header at all, and nothing
	for _, in := range []string{"", "\r\nbody", "\nbody", "not a header"} {
		got := Summarize([]byte(in))
		if got.Subject != nil || len(got.From) != 0 || got.Cut {
			t.Fatalf("%q: %+v", in, got)
		}
	}
}

func FuzzSummarize(f *testing.F) {
	f.Add([]byte("Subject: =?UTF-8?B?w4RwZmVs?=\r\nFrom: a <b@example.com>\r\n\r\nbody"))
	f.Add([]byte("To: a@example.com,,,\r\nDate: x\r\nMessage-ID: <x>\n\nbody"))
	f.Add([]byte("Subject: \x00\x1b[31m\r\n\r\n"))
	f.Fuzz(func(t *testing.T, in []byte) {
		got := Summarize(in)
		if b := encode(got); len(b) > 64<<10 {
			t.Fatalf("answer of %d bytes", len(b))
		}
		if got.Subject != nil && (len(*got.Subject) > MaxSubject || !utf8.ValidString(*got.Subject)) {
			t.Fatalf("subject %q", *got.Subject)
		}
		for _, l := range [][]Address{got.From, got.ReplyTo, got.To, got.Cc} {
			if l == nil || len(l) > MaxAddresses {
				t.Fatalf("list %v", l)
			}
			for _, a := range l {
				if len(a.Email) > MaxEmail || len(a.Name) > MaxName || strings.ContainsAny(a.Name+a.Email, "\r\n\x00") {
					t.Fatalf("address %+v", a)
				}
			}
		}
	})
}
