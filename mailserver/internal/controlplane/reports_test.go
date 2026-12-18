package controlplane

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// reportsFake answers the two report calls and records what was asked.
type reportsFake struct {
	mu    sync.Mutex
	body  string
	asked []string
	done  []string
}

func newReportsFake(t *testing.T) (*reportsFake, *Client) {
	f := &reportsFake{body: string(fixture(t, "reports.json"))}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(401)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/internal/v1/reports":
			f.asked = append(f.asked, r.URL.RawQuery)
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, f.body)
		case r.Method == http.MethodPost && r.URL.Path == "/internal/v1/reports/rpt_01KC0Q3W5Z9N7RB4XAV2D6HJTM/done":
			f.done = append(f.done, r.URL.Path)
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/internal/v1/reports/"):
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(404)
			io.WriteString(w, `{"type":"x","title":"x","status":404,"code":"not_found"}`)
		default:
			w.WriteHeader(http.StatusTeapot)
		}
	}))
	t.Cleanup(srv.Close)
	c, err := New(Config{BaseURL: srv.URL, Token: token})
	if err != nil {
		t.Fatal(err)
	}
	return f, c
}

func TestReports(t *testing.T) {
	f, c := newReportsFake(t)
	list, err := c.Reports(ctx, 20)
	if err != nil || len(list) != 2 {
		t.Fatalf("%+v %v", list, err)
	}
	a, b := list[0], list[1]
	if !a.Failed || a.Status != "5.1.1" || a.Recipient != "friend@example.net" || a.Mailbox != "one@mail.example.com" ||
		a.Diagnostic != "smtp; 550 5.1.1 user unknown" || a.Subject != "Hello" || !strings.HasPrefix(a.Headers, "From: ") ||
		a.SentAt.Hour() != 11 || a.OccurredAt.Minute() != 59 {
		t.Fatalf("%+v", a)
	}
	if b.Failed || b.Status != "4.0.0" || b.Diagnostic != "" || b.Headers != "" || b.MessageID != "" {
		t.Fatalf("%+v", b)
	}
	if strings.Join(f.asked, ",") != "limit=20" {
		t.Fatalf("asked %v", f.asked)
	}
	if err := c.ReportDone(ctx, a.ID); err != nil || len(f.done) != 1 {
		t.Fatalf("%v %v", err, f.done)
	}
	if err := c.ReportDone(ctx, b.ID); err != nil {
		t.Fatalf("an unknown report: %v", err)
	}
	if err := c.ReportDone(ctx, "rpt_x/../../auth"); err == nil {
		t.Fatal("a bad id accepted")
	}
	for _, n := range []int{0, MaxReports + 1} {
		if _, err := c.Reports(ctx, n); err == nil {
			t.Fatalf("limit %d accepted", n)
		}
	}
	if _, err := c.Reports(ctx, 1); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("two answered for one: %v", err)
	}
}

func TestDecodeReports(t *testing.T) {
	ok := string(fixture(t, "reports.json"))
	if list, err := DecodeReports([]byte(`{"reports":[]}`)); err != nil || len(list) != 0 {
		t.Fatal("none is an answer", err)
	}
	for name, body := range map[string]string{
		"no list":             `{}`,
		"an unknown field":    strings.Replace(ok, `"kind": "failed",`, `"kind": "failed", "x": 1,`, 1),
		"a bad id":            strings.Replace(ok, "rpt_01KC0Q3W5Z9N7RB4XAV2D6HJTM", "rpt_short", 1),
		"a repeated id":       strings.Replace(ok, "rpt_01KC0Q3W5Z9N7RB4XAV2D6HJTP", "rpt_01KC0Q3W5Z9N7RB4XAV2D6HJTM", 1),
		"an unknown kind":     strings.Replace(ok, `"kind": "failed"`, `"kind": "bounced"`, 1),
		"a failed 4xx":        strings.Replace(ok, `"status": "5.1.1"`, `"status": "4.1.1"`, 1),
		"a delayed 5xx":       strings.Replace(ok, `"status": "4.0.0"`, `"status": "5.0.0"`, 1),
		"a bad mailbox":       strings.Replace(ok, `"mailbox": "one@mail.example.com",`, `"mailbox": "one@mail.example.com\r\nBcc: x@example.org",`, 1),
		"a bad recipient":     strings.Replace(ok, "friend@example.net", "friend", 1),
		"a bad time":          strings.Replace(ok, "2026-12-06T11:59:00.000Z", "yesterday", 1),
		"a bad Message-ID":    strings.Replace(ok, "<tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.1@mail.example.com>", "<a b>", 1),
		"a bare LF in fields": strings.Replace(ok, `To: friend@example.net\r\n`, `To: friend@example.net\n`, 1),
		"a blank line":        strings.Replace(ok, `Subject: Hello\r\n"`, `Subject: Hello\r\n\r\nbody\r\n"`, 1),
		"a long diagnostic":   strings.Replace(ok, "smtp; 550 5.1.1 user unknown", strings.Repeat("d", maxDiagnostic+1), 1),
		"data after":          ok + "{}",
	} {
		if _, err := DecodeReports([]byte(body)); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

// FuzzDecodeReports feeds report answers: never a panic, and what decodes holds to its limits.
func FuzzDecodeReports(f *testing.F) {
	f.Add(fixture(f, "reports.json"))
	f.Add([]byte(`{"reports":[]}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		list, err := DecodeReports(data)
		if err != nil {
			if !errors.Is(err, ErrUnavailable) {
				t.Fatal(err)
			}
			return
		}
		for _, r := range list {
			if !mailAddress(r.Mailbox) || !mailAddress(r.Recipient) || strings.ContainsAny(r.Mailbox+r.Recipient+r.Status+r.ID, "\r\n") ||
				len(r.Headers) > MaxReportHeaders || (r.Headers != "" && !headerSection(r.Headers)) {
				t.Fatalf("%+v", r)
			}
		}
	})
}
