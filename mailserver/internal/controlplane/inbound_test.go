package controlplane

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/reportin"
)

func TestInboundReport(t *testing.T) {
	var got []byte
	status, answer := 200, `{"kept":false,"reason":"not_own_domain"}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token || r.Method != http.MethodPost || r.URL.Path != "/internal/v1/inbound-reports" ||
			r.Header.Get("Content-Type") != "application/json" {
			w.WriteHeader(http.StatusTeapot)
			return
		}
		got, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		io.WriteString(w, answer)
	}))
	t.Cleanup(srv.Close)
	c, err := New(Config{BaseURL: srv.URL, Token: token})
	if err != nil {
		t.Fatal(err)
	}
	a, err := c.InboundReport(ctx, []byte(`{"x":1}`))
	if err != nil || a.Kept || a.Reason != "not_own_domain" || string(got) != `{"x":1}` {
		t.Fatalf("%+v %v %s", a, err, got)
	}
	status = 422
	if _, err := c.InboundReport(ctx, []byte(`{}`)); !errors.Is(err, reportin.ErrRefused) {
		t.Fatal(err)
	}
	status = 503
	if _, err := c.InboundReport(ctx, []byte(`{}`)); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
	if _, err := c.InboundReport(ctx, make([]byte, MaxInboundReportBody+1)); !errors.Is(err, reportin.ErrRefused) {
		t.Fatal(err)
	}
}

// The examples the PHP contract test checks too (tests/Contract/InternalApiTest.php).
func TestInboundReportExamples(t *testing.T) {
	it, err := reportin.DecodeItem(fixture(t, "inbound-report.json"))
	if err != nil || it.Report.Domain != "example.com" || len(it.Report.Rows) != 2 {
		t.Fatalf("%+v %v", it, err)
	}
	if a, err := DecodeInboundAnswer(fixture(t, "inbound-report-result.json")); err != nil || a.Kept || a.Reason != "not_own_domain" {
		t.Fatalf("%+v %v", a, err)
	}
}

func FuzzDecodeInboundAnswer(f *testing.F) {
	f.Add([]byte(`{"kept":true,"reason":null}`))
	f.Add([]byte(`{"kept":false,"reason":"duplicate"}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		if a, err := DecodeInboundAnswer(data); err == nil && len(a.Reason) > maxInboundReason {
			t.Fatal("a long reason passed")
		}
	})
}
