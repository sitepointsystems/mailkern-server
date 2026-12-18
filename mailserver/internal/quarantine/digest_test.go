package quarantine

import (
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

const digestID = "fedcba9876543210fedcba9876543210"

// goodDigest is a message of the form the control plane writes.
func goodDigest() string {
	return "From: Quarantine digest <no-reply@example.com>\r\n" +
		"To: user@example.com\r\n" +
		"Subject: 2 messages held in quarantine\r\n" +
		"Date: Tue, 08 Dec 2026 06:00:00 +0000\r\n" +
		"Message-ID: <qd.fedcba98@example.com>\r\n" +
		"Auto-Submitted: auto-generated\r\n" +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: text/plain; charset=utf-8\r\n" +
		"Content-Transfer-Encoding: 8bit\r\n" +
		"\r\n" +
		"Two messages were held. Ä subject\r\n"
}

func digestBody(tenant, mailbox, id, msg string) string {
	b, _ := json.Marshal(DigestRequest{Tenant: tenant, Mailbox: mailbox, Digest: id, Message: msg})
	return string(b)
}

func TestDigest(t *testing.T) {
	st := newStore(t)
	h := Handler(st, testToken, slog.New(slog.NewTextHandler(io.Discard, nil)))
	bearer := "Bearer " + testToken
	path := "/internal/v1/quarantine/digest"
	ok := digestBody(tenantID, mailboxID, digestID, goodDigest())

	if code, _ := call(t, h, "POST", path, "", ok); code != 401 {
		t.Fatalf("no token: %d", code)
	}
	if code, _ := call(t, h, "POST", path, "Bearer "+strings.Repeat("x", 40), ok); code != 401 {
		t.Fatalf("wrong token: %d", code)
	}
	if code, _ := call(t, h, "GET", path, bearer, ""); code != 405 {
		t.Fatalf("GET: %d", code)
	}
	code, out := call(t, h, "POST", path, bearer, ok)
	if code != 200 || out["folder"] == "" || out["repeated"] != false || out["uid"].(float64) < 1 {
		t.Fatalf("%d %v", code, out)
	}
	code, again := call(t, h, "POST", path, bearer, ok)
	if code != 200 || again["repeated"] != true || again["uid"] != out["uid"] {
		t.Fatalf("repeat %d %v", code, again)
	}
	mb := store.Mailbox{Tenant: tenantID, ID: mailboxID}
	sh, err := st.Open(mb)
	if err != nil {
		t.Fatal(err)
	}
	if msgs, _ := sh.Messages(sh.Inbox()); len(msgs) != 1 {
		t.Fatalf("Inbox %+v", msgs)
	}

	bad := []string{
		digestBody(tenantID, mailboxID, "../x", goodDigest()),
		digestBody("..", mailboxID, digestID, goodDigest()),
		digestBody(tenantID, mailboxID, digestID, strings.ReplaceAll(goodDigest(), "Auto-Submitted: auto-generated\r\n", "")),
		`{"tenant":"` + tenantID + `","mailbox":"` + mailboxID + `","digest":"` + digestID + `","message":"x","more":1}`,
		ok + ok,
		"[]",
	}
	for _, b := range bad {
		if code, _ := call(t, h, "POST", path, bearer, b); code != 400 {
			t.Fatalf("%.80q: %d", b, code)
		}
	}
	huge := digestBody(tenantID, mailboxID, digestID, goodDigest()+strings.Repeat("\x01", MaxDigestBody))
	if code, _ := call(t, h, "POST", path, bearer, huge); code != 400 {
		t.Fatalf("too large: %d", code)
	}

	none := Handler(nil, testToken, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if code, _ := call(t, none, "POST", path, bearer, ok); code != 503 {
		t.Fatalf("no store: %d", code)
	}
}

func TestDigestOverQuota(t *testing.T) {
	st := newStore(t)
	mb := store.Mailbox{Tenant: tenantID, ID: mailboxID}
	st.SetQuotas(quotaOf{mb: {Bytes: 16}})
	h := Handler(st, testToken, slog.New(slog.NewTextHandler(io.Discard, nil)))
	code, out := call(t, h, "POST", "/internal/v1/quarantine/digest", "Bearer "+testToken, digestBody(tenantID, mailboxID, digestID, goodDigest()))
	if code != 409 || out["error"] != "over_quota" {
		t.Fatalf("%d %v", code, out)
	}
}

type quotaOf map[store.Mailbox]store.Quota

func (q quotaOf) Quota(mb store.Mailbox) store.Quota { return q[mb] }

func TestCheckDigest(t *testing.T) {
	if err := CheckDigest([]byte(goodDigest())); err != nil {
		t.Fatal(err)
	}
	folded := strings.Replace(goodDigest(), "Subject: 2 messages held in quarantine\r\n", "Subject: 2 messages\r\n held in quarantine\r\n", 1)
	if err := CheckDigest([]byte(folded)); err != nil {
		t.Fatalf("a folded subject: %v", err)
	}
	g := goodDigest()
	bad := map[string]string{
		"empty":             "",
		"no final CRLF":     strings.TrimSuffix(g, "\r\n"),
		"bare LF":           strings.Replace(g, "Two messages", "Two\nmessages", 1),
		"bare CR":           strings.Replace(g, "Two messages", "Two\rmessages", 1),
		"NUL":               strings.Replace(g, "Two messages", "Two\x00messages", 1),
		"bad UTF-8":         strings.Replace(g, "Two messages", "Two\xffmessages", 1),
		"8-bit header":      strings.Replace(g, "Subject: 2", "Subject: Ä 2", 1),
		"control in header": strings.Replace(g, "Subject: 2", "Subject: \x1b[31m2", 1),
		"long line":         strings.Replace(g, "Two messages", strings.Repeat("x", 999), 1),
		"no body":           strings.SplitN(g, "\r\n\r\n", 2)[0] + "\r\n",
		"two From":          "From: a@example.com\r\n" + g,
		"no Message-ID":     strings.Replace(g, "Message-ID: <qd.fedcba98@example.com>\r\n", "", 1),
		"auto-replied":      strings.Replace(g, "auto-generated", "auto-replied", 1),
		"starts folded":     " x\r\n" + g,
		"not a field":       strings.Replace(g, "MIME-Version: 1.0", "MIME Version 1.0", 1),
		"too large":         g + strings.Repeat("x\r\n", MaxDigest/3),
	}
	for name, m := range bad {
		if err := CheckDigest([]byte(m)); err == nil {
			t.Errorf("%s taken", name)
		}
	}
}

func FuzzDecodeDigest(f *testing.F) {
	f.Add([]byte(digestBody(tenantID, mailboxID, digestID, goodDigest())))
	f.Add([]byte(`{"tenant":"","mailbox":"","digest":"","message":""}`))
	f.Add([]byte(digestBody(tenantID, mailboxID, digestID, "From: a\r\n\r\n")))
	f.Fuzz(func(t *testing.T, in []byte) {
		req, err := DecodeDigest(strings.NewReader(string(in)))
		if err != nil {
			return
		}
		if !(store.Mailbox{Tenant: req.Tenant, ID: req.Mailbox}).Valid() || !store.ValidBlobID(req.Digest) {
			t.Fatalf("ids taken: %+v", req)
		}
		if len(req.Message) > MaxDigest || CheckDigest([]byte(req.Message)) != nil {
			t.Fatalf("message taken: %q", req.Message)
		}
		if strings.Contains(req.Message, "\x00") || !strings.HasSuffix(req.Message, "\r\n") {
			t.Fatalf("message taken: %q", req.Message)
		}
	})
}
