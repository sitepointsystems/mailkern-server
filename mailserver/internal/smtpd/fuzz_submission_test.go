package smtpd

import (
	"context"
	"strings"
	"testing"
	"time"
)

// FuzzHeaderFixer: whatever a submitted message is and however it arrives in pieces, the fixer passes every
// byte on in order except whole Authentication-Results fields under our name, and adds at most a Date and a
// Message-ID line in front, each only when the header section it scanned has no such field.
func FuzzHeaderFixer(f *testing.F) {
	f.Add("Subject: a\r\n\r\nbody\r\n", 3)
	f.Add("Date: x\r\nMessage-ID: <y@example.com>\r\n\r\n", 0)
	f.Add("\r\nbody", 1)
	f.Add("Subject: a\r\n Date: folded\r\n", 7)
	f.Add("Authentication-Results: (c) \"mx.example.com\";\r\n spf=pass\r\nX: y\r\n\r\nb", 30)
	f.Fuzz(func(t *testing.T, msg string, split int) {
		if len(msg) > 1<<16 {
			return
		}
		if split < 0 || split > len(msg) {
			split = len(msg) / 2
		}
		d := &fakeDeliverer{}
		del, _ := d.Open(context.Background(), &Envelope{})
		h := newHeaderFixer(del, time.Date(2026, 12, 6, 6, 0, 0, 0, time.UTC), "tr_x", testHost)
		_, _ = h.Write([]byte(msg[:split]))
		_, _ = h.Write([]byte(msg[split:]))
		if err := h.Commit(context.Background()); err != nil {
			t.Fatal(err)
		}
		out := string(d.messages[0])
		header := msg
		if strings.HasPrefix(msg, "\r\n") {
			header = ""
		} else if i := strings.Index(msg, "\r\n\r\n"); i >= 0 {
			header = msg[:i+2]
		}
		// Only whole fields of the header section are removed, and only Authentication-Results under our name.
		var kept, removed strings.Builder
		for rest := header; rest != ""; {
			n := fieldLen([]byte(rest))
			if n <= 0 || n > len(rest) {
				t.Fatalf("field length %d of %q", n, rest)
			}
			if ourResults([]byte(rest[:n]), testHost) {
				removed.WriteString(rest[:n])
			} else {
				kept.WriteString(rest[:n])
			}
			rest = rest[n:]
		}
		if r := strings.ToLower(removed.String()); r != "" && !strings.Contains(r, "authentication-results") {
			t.Fatalf("removed %q, which is not Authentication-Results", r)
		}
		if !strings.Contains(strings.ToLower(header), "authentication-results") && removed.Len() > 0 {
			t.Fatal("removed a field from a header without Authentication-Results")
		}
		added, ok := strings.CutSuffix(out, kept.String()+msg[len(header):])
		if !ok {
			t.Fatalf("the message is not passed on whole: %q -> %q", msg, out)
		}
		date := "Date: Sun, 06 Dec 2026 06:00:00 +0000\r\n"
		id := "Message-ID: <tr_x@" + testHost + ">\r\n"
		hasDate, hasID := hasField([]byte(header), "date"), hasField([]byte(header), "message-id")
		want := ""
		if !hasDate {
			want += date
		}
		if !hasID {
			want += id
		}
		if added != want {
			t.Fatalf("added %q to %q, want %q", added, msg, want)
		}
	})
}
