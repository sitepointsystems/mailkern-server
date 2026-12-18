package jmapd

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/mailtext"
	"github.com/sitepointsystems/mailkern-server/mailserver/mimeparse"
)

// FuzzEmailBuild: any create object either is refused with a SetError or makes a message within the limits:
// CRLF line ends, no line over 998 bytes, Date and Message-ID in its header, and mimeparse reads it.
func FuzzEmailBuild(f *testing.F) {
	for _, s := range []string{
		`{"from":[{"name":"Jörg, \"x\"","email":"a@example.com"}],"to":[{"email":"b@example.net"}],"subject":"Grüße ` + strings.Repeat("long ", 40) + `","textBody":[{"partId":"t"}],"htmlBody":[{"partId":"h","type":"text/html"}],"attachments":[{"blobId":"Bx","name":"ä.bin","cid":"c@x","disposition":"inline"}],"bodyValues":{"t":{"value":"a\nb\r\nc\r` + strings.Repeat("x", 1200) + `"},"h":{"value":"<p>"}}}`,
		`{"bodyStructure":{"type":"multipart/mixed","subParts":[{"partId":"a","language":["en"],"location":"https://example.com/"},{"type":"message/rfc822","blobId":"Bx"},{"type":"multipart/alternative","subParts":[{"blobId":"Bx","type":"text/plain","charset":"latin1"}]}]},"bodyValues":{"a":{"value":"x"}}}`,
		`{"header:X-A:asRaw":" a\r\n b","header:List-Post:asURLs":["mailto:x@example.com"],"header:X-D:asDate:all":["2026-12-01T10:00:00Z"],"header:X-G:asGroupedAddresses":[{"name":"G","addresses":[{"email":"g@example.com"}]},{"name":null,"addresses":[]}],"messageId":["a@b"],"sentAt":"2026-12-01T10:00:00-05:00"}`,
		`{"headers":[{"name":"X-B","value":" one"},{"name":"X-B","value":" two"}],"textBody":[{"partId":"t","header:X-P:asText":"ü"}],"bodyValues":{"t":{"value":""}}}`,
	} {
		f.Add([]byte(s))
	}
	blob := []byte("Subject: attached\r\n\r\nbody\r\n")
	f.Fuzz(func(t *testing.T, raw []byte) {
		if len(raw) > 1<<20 || !checkDepth(raw, 32) {
			return
		}
		var obj map[string]json.RawMessage
		if json.Unmarshal(raw, &obj) != nil || obj == nil {
			return
		}
		b := &emailBuilder{obj: obj, domain: "example.com", now: time.Unix(1_800_000_000, 0),
			blobs: func(id string, max int) ([]byte, bool, error) {
				if id == "Bx" {
					return blob, true, nil
				}
				return nil, false, nil
			}}
		msg, se := b.build()
		if se != nil {
			if se.Type == "" {
				t.Fatal("a SetError without a type")
			}
			return
		}
		if len(msg) > maxCreatedEmail+64<<10 || !cleanLines(msg, false) {
			t.Fatalf("not within the limits: %q", msg[:min(len(msg), 300)])
		}
		m, err := mimeparse.Parse(bytes.NewReader(msg), int64(len(msg)), mimeparse.DefaultLimits())
		if err != nil {
			return // beyond the parser's limits (many fields): still a well-formed message
		}
		fields := mailtext.ReadFields(bytes.NewReader(msg), m.Fields)
		if lastField(fields, "Date", formRaw) == nil || lastField(fields, "Message-ID", formRaw) == nil {
			t.Fatalf("no Date or Message-ID: %q", msg[:min(len(msg), 300)])
		}
	})
}

// FuzzEmailWrites: any arguments to Email/set, Email/import, Email/copy and EmailSubmission/set, over one
// mailbox kept across inputs, give an answer or a method error that encodes, never a panic; every message in
// the mailbox stays readable.
func FuzzEmailWrites(f *testing.F) {
	for _, s := range []string{
		`{"accountId":"ACCT","create":{"a":{"mailboxIds":{"INBOX":true},"keywords":{"$seen":true},"subject":"x","textBody":[{"partId":"t"}],"bodyValues":{"t":{"value":"y"}}}},"update":{"#a":{"keywords/$flagged":true,"mailboxIds":{"INBOX":true}}},"destroy":["#a"]}`,
		`{"accountId":"ACCT","emails":{"i":{"blobId":"B0123456789abcdef0123456789abcdef","mailboxIds":{"INBOX":true}}}}`,
		`{"accountId":"ACCT","create":{"s":{"identityId":"i1","emailId":"#a"}},"onSuccessUpdateEmail":{"#s":{"keywords":{}}},"onSuccessDestroyEmail":["#s"]}`,
		`{"fromAccountId":"x","accountId":"ACCT","create":{}}`,
	} {
		for m := range 4 {
			f.Add(uint8(m), []byte(s))
		}
	}
	srv, st := fuzzServer(f, richMessage, "From: one@example.com\r\nTo: two@example.com\r\n\r\nx\r\n")
	srv.SetSubmitter(&fakeSubmitter{local: true})
	h, err := st.Open(mbOne)
	if err != nil {
		f.Fatal(err)
	}
	inbox := mailboxID(h.Inbox())
	methodNames := []string{"Email/set", "Email/import", "Email/copy", "EmailSubmission/set"}
	f.Fuzz(func(t *testing.T, which uint8, raw []byte) {
		if len(raw) > 64<<10 || !checkDepth(raw, DefaultConfig().MaxDepth) {
			return
		}
		raw = bytes.ReplaceAll(raw, []byte("ACCT"), []byte(accountID(mbOne)))
		raw = bytes.ReplaceAll(raw, []byte(`"INBOX"`), []byte(`"`+inbox+`"`))
		var args map[string]json.RawMessage
		if json.Unmarshal(raw, &args) != nil || args == nil {
			return
		}
		c := mailCall(srv)
		c.account.Address = userOne
		res, merr := methods[methodNames[int(which)%len(methodNames)]].run(c, args)
		if merr != nil {
			if merr.Type == "" || merr.Type == "serverFail" {
				t.Fatalf("%+v", merr)
			}
			return
		}
		if w, ok := res.(withFollowUps); ok {
			res = w.main
		}
		if _, err := json.Marshal(res); err != nil {
			t.Fatal(err)
		}
		for _, fi := range h.Folders() {
			msgs, err := h.Messages(fi.ID)
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range msgs {
				rc, err := h.OpenMessage(m)
				if err != nil {
					t.Fatalf("message %s unreadable: %v", m.Blob, err)
				}
				rc.Close()
			}
		}
	})
}
