package controlplane

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

const outboundTrace = "tr_ABCDEFGHIJKLMNOPQRSTUVWXYZ.1"

var outboundTo = []string{"friend@example.net", "gone@example.org"}

// outboundFake answers /internal/v1/outbound with status and body, and keeps the last request.
type outboundFake struct {
	mu      sync.Mutex
	status  int
	ct      string
	body    string
	header  http.Header
	message string
	calls   int
}

func newOutboundFake(t *testing.T) (*outboundFake, *Client) {
	f := &outboundFake{status: 201, ct: "application/json", body: string(fixture(t, "outbound.json"))}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.calls++
		if r.Method != http.MethodPost || r.URL.Path != "/internal/v1/outbound" || r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusTeapot)
			return
		}
		f.header, f.message = r.Header.Clone(), string(raw)
		w.Header().Set("Content-Type", f.ct)
		w.WriteHeader(f.status)
		io.WriteString(w, f.body)
	}))
	t.Cleanup(srv.Close)
	c, err := New(Config{BaseURL: srv.URL, Token: token})
	if err != nil {
		t.Fatal(err)
	}
	return f, c
}

func (f *outboundFake) set(status int, ct, body string) {
	f.mu.Lock()
	f.status, f.ct, f.body = status, ct, body
	f.mu.Unlock()
}

func outboundReq() OutboundRequest {
	return OutboundRequest{TraceID: outboundTrace, Account: "one@mail.example.com", From: "one@mail.example.com", To: outboundTo,
		Message: []byte("From: one@mail.example.com\r\nSubject: hi\r\n\r\nHello.\r\n")}
}

func TestOutbound(t *testing.T) {
	f, c := newOutboundFake(t)
	res, err := c.Outbound(ctx, outboundReq())
	if err != nil {
		t.Fatal(err)
	}
	if res.SubmissionID != "sub_01KC0Q3W5Z9N7RB4XAV2D6HJTM" || !res.Created || strings.Join(res.Queued, ",") != "friend@example.net" || strings.Join(res.Suppressed, ",") != "gone@example.org" {
		t.Fatalf("%+v", res)
	}
	h := f.header
	if h.Get("Content-Type") != "message/rfc822" || h.Get("Mailkern-Account") != "one@mail.example.com" || h.Get("Mailkern-Mail-From") != "one@mail.example.com" ||
		h.Get("Mailkern-Rcpt-To") != "friend@example.net,gone@example.org" || h.Get("Mailkern-Trace-Id") != outboundTrace {
		t.Fatalf("headers %v", h)
	}
	if f.message != string(outboundReq().Message) {
		t.Fatalf("body %q", f.message)
	}
}

// #1553: a message that waited in the outbound spool says when it was submitted; one handed over at once does not.
func TestOutboundSpooledAt(t *testing.T) {
	f, c := newOutboundFake(t)
	if _, err := c.Outbound(ctx, outboundReq()); err != nil || f.header.Values("Mailkern-Spooled-At") != nil {
		t.Fatalf("%v %v", err, f.header)
	}
	r := outboundReq()
	r.SpooledAt = time.Date(2026, 12, 21, 4, 5, 6, 700, time.FixedZone("x", 3600))
	if _, err := c.Outbound(ctx, r); err != nil || f.header.Get("Mailkern-Spooled-At") != "2026-12-21T03:05:06Z" {
		t.Fatalf("%v %v", err, f.header)
	}
}

// #1547: a bounce names the full mailbox, sends an empty Mail-From and Mailkern-Bounce: 1; with a sender, a key or
// without the mailbox it is not sent at all.
func TestOutboundBounce(t *testing.T) {
	f, c := newOutboundFake(t)
	r := outboundReq()
	r.From, r.Bounce = "", true
	if _, err := c.Outbound(ctx, r); err != nil {
		t.Fatal(err)
	}
	if h := f.header; h.Get("Mailkern-Bounce") != "1" || h.Get("Mailkern-Account") != "one@mail.example.com" || h.Values("Mailkern-Mail-From") == nil || h.Get("Mailkern-Mail-From") != "" {
		t.Fatalf("headers %v", h)
	}
	if _, err := c.Outbound(ctx, outboundReq()); err != nil || f.header.Values("Mailkern-Bounce") != nil {
		t.Fatalf("%v %v", err, f.header)
	}
	withFrom := r
	withFrom.From = "one@mail.example.com"
	key := r
	key.Account, key.APIKey = "", "key_01J00000000000000000000000"
	noAccount := r
	noAccount.Account = ""
	plain := outboundReq()
	plain.From = ""
	for _, bad := range []OutboundRequest{withFrom, key, noAccount, plain} {
		if _, err := c.Outbound(ctx, bad); err == nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
	if f.calls != 2 {
		t.Fatalf("%d calls", f.calls)
	}
}

// M2.8: a message an API key submitted names the key, not a mailbox.
func TestOutboundForAnApiKey(t *testing.T) {
	f, c := newOutboundFake(t)
	r := outboundReq()
	r.Account, r.APIKey, r.From = "", "key_01J00000000000000000000000", "news@news.example.com"
	if _, err := c.Outbound(ctx, r); err != nil {
		t.Fatal(err)
	}
	if h := f.header; h.Get("Mailkern-Api-Key") != r.APIKey || h.Values("Mailkern-Account") != nil || h.Get("Mailkern-Mail-From") != r.From {
		t.Fatalf("headers %v", h)
	}
}

// M8.2d: a message sent as another mailbox says so in Mailkern-Sent-As, its address as MAIL FROM; without it the
// header is absent; SentAs on a key, or other than From, is not sent at all.
func TestOutboundSentAs(t *testing.T) {
	f, c := newOutboundFake(t)
	r := outboundReq()
	r.From, r.SentAs = "team@mail.example.com", "team@mail.example.com"
	if _, err := c.Outbound(ctx, r); err != nil {
		t.Fatal(err)
	}
	if h := f.header; h.Get("Mailkern-Sent-As") != "team@mail.example.com" || h.Get("Mailkern-Mail-From") != "team@mail.example.com" || h.Get("Mailkern-Account") != "one@mail.example.com" {
		t.Fatalf("headers %v", h)
	}
	if _, err := c.Outbound(ctx, outboundReq()); err != nil || f.header.Values("Mailkern-Sent-As") != nil {
		t.Fatalf("%v %v", err, f.header)
	}
	other := outboundReq()
	other.SentAs = "team@mail.example.com"
	key := r
	key.Account, key.APIKey = "", "key_01J00000000000000000000000"
	for _, bad := range []OutboundRequest{other, key} {
		if _, err := c.Outbound(ctx, bad); err == nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
	if f.calls != 2 {
		t.Fatalf("%d calls", f.calls)
	}
}

func TestOutboundRefusals(t *testing.T) {
	f, c := newOutboundFake(t)
	f.set(422, "application/problem+json", `{"type":"x","title":"Unprocessable","status":422,"code":"validation_failed","errors":[{"field":"from","message":"The domain is not a verified sending domain.\r\n550 forged"}]}`)
	_, err := c.Outbound(ctx, outboundReq())
	var refused *OutboundRefused
	if !errors.As(err, &refused) || refused.Status != 422 || refused.Code != "validation_failed" || refused.Detail != "The domain is not a verified sending domain.550 forged" {
		t.Fatalf("%#v", err)
	}
	f.set(403, "application/problem+json", `{"type":"x","title":"Forbidden","status":403,"code":"sender_not_allowed","detail":"`+strings.Repeat("d", 500)+`"}`)
	if _, err := c.Outbound(ctx, outboundReq()); !errors.As(err, &refused) || refused.Status != 403 || len(refused.Detail) != maxDetail {
		t.Fatalf("%#v", err)
	}
	f.set(413, "application/problem+json", `{"type":"x","title":"Too large","status":413,"code":"too_large"}`)
	if _, err := c.Outbound(ctx, outboundReq()); !errors.As(err, &refused) || refused.Status != 413 {
		t.Fatalf("%#v", err)
	}
	// The mailbox's send limit (M2.6) is a refusal too, which the relay answers with a temporary reply.
	f.set(429, "application/problem+json", `{"type":"x","title":"Send limit reached","status":429,"code":"send_limit","detail":"This mailbox may send to 500 recipients an hour."}`)
	if _, err := c.Outbound(ctx, outboundReq()); !errors.As(err, &refused) || refused.Status != 429 || refused.Code != "send_limit" {
		t.Fatalf("%#v", err)
	}
	// Anything else is unavailable: a 500, a 401, HTML, a refusal without a code.
	for _, a := range []struct {
		status   int
		ct, body string
	}{
		{500, "application/problem+json", `{"code":"internal"}`},
		{401, "application/problem+json", `{"code":"unauthenticated"}`},
		{201, "text/html", "<html></html>"},
		{403, "application/problem+json", `{"title":"no code"}`},
	} {
		f.set(a.status, a.ct, a.body)
		if _, err := c.Outbound(ctx, outboundReq()); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("%d %s: %v", a.status, a.body, err)
		}
	}
}

func TestOutboundChecksTheRequest(t *testing.T) {
	f, c := newOutboundFake(t)
	bad := map[string]func(*OutboundRequest){
		"a bad trace":          func(r *OutboundRequest) { r.TraceID = "tr_x.1" },
		"no account":           func(r *OutboundRequest) { r.Account = "" },
		"an account and a key": func(r *OutboundRequest) { r.APIKey = "key_01J00000000000000000000000" },
		"a bad key id":         func(r *OutboundRequest) { r.Account, r.APIKey = "", "key_x\r\nX-Evil: 1" },
		"a header in the from": func(r *OutboundRequest) { r.From = "one@mail.example.com\r\nX-Evil: 1" },
		"no recipients":        func(r *OutboundRequest) { r.To = nil },
		"a comma":              func(r *OutboundRequest) { r.To = []string{"a@example.net,b@example.net"} },
		"too many":             func(r *OutboundRequest) { r.To = make([]string, MaxOutboundRecipients+1) },
		"empty":                func(r *OutboundRequest) { r.Message = nil },
		"too large":            func(r *OutboundRequest) { r.Message = make([]byte, MaxOutboundMessage+1) },
	}
	for name, change := range bad {
		r := outboundReq()
		change(&r)
		if _, err := c.Outbound(ctx, r); err == nil {
			t.Fatalf("%s: accepted", name)
		}
	}
	if f.calls != 0 {
		t.Fatalf("%d calls for bad requests", f.calls)
	}
}

func TestDecodeOutbound(t *testing.T) {
	ok := string(fixture(t, "outbound.json"))
	for name, body := range map[string]string{
		"an unknown field":    strings.Replace(ok, `"created"`, `"x":1,"created"`, 1),
		"no created":          strings.Replace(ok, `"created": true,`, ``, 1),
		"no submission":       strings.Replace(ok, `"sub_01KC0Q3W5Z9N7RB4XAV2D6HJTM"`, `""`, 1),
		"an unknown state":    strings.Replace(ok, `"queued"`, `"sent"`, 1),
		"another recipient":   strings.Replace(ok, "friend@example.net", "else@example.net", 1),
		"a recipient twice":   strings.Replace(ok, "gone@example.org", "friend@example.net", 1),
		"a recipient missing": `{"submission_id":"sub_x","created":true,"recipients":[{"to":"friend@example.net","state":"queued"}]}`,
		"data after":          ok + "{}",
	} {
		if _, err := DecodeOutbound([]byte(body), outboundTo); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	// The answer may write an address in another case.
	if res, err := DecodeOutbound([]byte(strings.Replace(ok, "friend@example.net", "Friend@Example.net", 1)), outboundTo); err != nil || len(res.Queued) != 1 {
		t.Fatalf("%+v %v", res, err)
	}
}

// FuzzDecodeOutbound feeds outbound answers: never a panic, and what decodes answers each recipient once.
func FuzzDecodeOutbound(f *testing.F) {
	f.Add(fixture(f, "outbound.json"))
	f.Add([]byte(`{"submission_id":"sub_x","created":false,"recipients":[]}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		res, err := DecodeOutbound(data, outboundTo)
		if err != nil {
			if !errors.Is(err, ErrUnavailable) {
				t.Fatal(err)
			}
			return
		}
		if len(res.Queued)+len(res.Suppressed) != len(outboundTo) || res.SubmissionID == "" {
			t.Fatalf("%+v", res)
		}
	})
}
