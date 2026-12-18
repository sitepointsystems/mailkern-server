package smtpd

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
)

// FuzzSubmit: any message and recipients either are refused with a Reply or a RecipientsRefused, or are
// delivered as lines of at most 1000 bytes with CRLF, with Date and Message-ID; never a panic.
func FuzzSubmit(f *testing.F) {
	f.Add([]byte("Subject: x\r\n\r\nbody"), "other@example.com,friend@example.net")
	f.Add([]byte("Authentication-Results: mx.example.com; spf=pass\r\nDate: x\r\n\r\n.\r\n"), "known@example.com")
	f.Add([]byte("\r\nno header\r\n"), "nobody@example.com,<bad>,x@later.example.com")
	f.Add([]byte("a\nb\r\n"), "other@example.com")
	cfg := DefaultSubmissionConfig("mx.example.com", false)
	cfg.MaxMessageSize = 64 << 10
	del := &fakeDeliverer{}
	srv, err := New(cfg, fakeRecipients{}, del, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		f.Fatal(err)
	}
	srv.SetOutbound(&fakeOutbound{})
	f.Fuzz(func(t *testing.T, msg []byte, rcpts string) {
		if len(rcpts) > 4096 {
			return
		}
		del.mu.Lock()
		before := len(del.messages)
		del.mu.Unlock()
		_, err := srv.Submit(context.Background(), Submission{Account: Account{Address: "known@example.com"}, To: strings.Split(rcpts, ","), Message: msg})
		var r Reply
		var rr *RecipientsRefused
		switch {
		case errors.As(err, &rr), errors.As(err, &r):
			return
		case err != nil:
			t.Fatal(err)
		}
		del.mu.Lock()
		defer del.mu.Unlock()
		if len(del.messages) == before {
			return // every recipient was elsewhere
		}
		got := string(del.messages[len(del.messages)-1])
		for _, line := range strings.SplitAfter(got, "\r\n") {
			if len(line) > MaxTextLine || strings.ContainsAny(strings.TrimSuffix(line, "\r\n"), "\r\n") {
				t.Fatalf("%q", line)
			}
		}
		if !strings.HasSuffix(got, "\r\n") || !hasField([]byte(got), "date") || !hasField([]byte(got), "message-id") {
			t.Fatalf("%q", got[:min(len(got), 200)])
		}
	})
}
