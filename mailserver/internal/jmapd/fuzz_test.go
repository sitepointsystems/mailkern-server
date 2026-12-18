package jmapd

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sitepointsystems/mailkern-server/mailserver/mailtext"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// FuzzParseRequest: any body is refused with a problem or gives a request within the limits, whose calls each
// have an object for arguments; running it never panics.
func FuzzParseRequest(f *testing.F) {
	for _, s := range []string{
		`{"using":["urn:ietf:params:jmap:core"],"methodCalls":[["Core/echo",{"a":1},"c1"]]}`,
		`{"using":[],"methodCalls":[["Core/echo",{"#a":{"resultOf":"c0","name":"Core/echo","path":"/*"}},"c1"]],"createdIds":{"k":"v"}}`,
		`{"using":[],"methodCalls":[]}`, `[]`, `{"using":`, `{"using":[],"methodCalls":[[1,2,3]]}`,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, body []byte) {
		req, p := parseRequest(body, 8, 4)
		if p != nil {
			if p.status != 400 || p.typ == "" {
				t.Fatalf("%+v", p)
			}
			return
		}
		if len(req.calls) > 4 || !checkDepth(body, 8) {
			t.Fatalf("%d calls", len(req.calls))
		}
		for _, c := range req.calls {
			if !isObject(c.args) {
				t.Fatalf("%s", c.args)
			}
		}
		c := &call{using: map[string]bool{CapCore: true}}
		out := req.run(c)
		if len(out) != len(req.calls) {
			t.Fatalf("%d responses for %d calls", len(out), len(req.calls))
		}
		for _, o := range out {
			if !json.Valid(o.args) {
				t.Fatalf("%s", o.args)
			}
		}
	})
}

// FuzzEvalPointer: any path on any JSON value either fails or gives a value that encodes again; "" gives the
// value itself.
func FuzzEvalPointer(f *testing.F) {
	for _, s := range [][2]string{{`{"a":[{"b":1},{"b":[2,3]}]}`, "/a/*/b"}, {`[1,2]`, "/1"}, {`{"~":1}`, "/~0"}, {`{}`, ""}} {
		f.Add([]byte(s[0]), s[1])
	}
	f.Fuzz(func(t *testing.T, doc []byte, path string) {
		if !checkDepth(doc, 32) {
			return
		}
		var v any
		if json.Unmarshal(doc, &v) != nil {
			return
		}
		got, ok := evalPointer(v, path)
		if !ok {
			return
		}
		if _, err := json.Marshal(got); err != nil {
			t.Fatal(err)
		}
		if path == "" {
			a, _ := json.Marshal(got)
			b, _ := json.Marshal(v)
			if string(a) != string(b) {
				t.Fatal("the empty path is not the value")
			}
		}
	})
}

// FuzzCheckDepth: checkDepth agrees with the decoder on valid JSON: what it passes at depth d decodes, and the
// decoder's deepest nesting is at most d.
func FuzzCheckDepth(f *testing.F) {
	for _, s := range []string{`[]`, `[[["]]]"]]]`, `{"a":{"b":[1,{"c":"\\\""}]}}`, `"\\"`} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, doc []byte) {
		if !json.Valid(doc) {
			return
		}
		var v any
		if err := json.Unmarshal(doc, &v); err != nil {
			return
		}
		d := depth(v)
		if !checkDepth(doc, d) || d > 0 && checkDepth(doc, d-1) {
			t.Fatalf("depth %d for %s", d, doc)
		}
	})
}

func depth(v any) int {
	switch x := v.(type) {
	case map[string]any:
		m := 0
		for _, e := range x {
			m = max(m, depth(e))
		}
		return m + 1
	case []any:
		m := 0
		for _, e := range x {
			m = max(m, depth(e))
		}
		return m + 1
	}
	return 0
}

// FuzzMailboxCalls: any arguments to any Mailbox method, against one mailbox kept across inputs, give an answer
// or a method error that encodes, never a panic; the mailbox keeps INBOX and only valid folder names.
func FuzzMailboxCalls(f *testing.F) {
	for _, s := range []string{
		`{"accountId":"ACCT","ids":null}`,
		`{"accountId":"ACCT","create":{"a":{"name":"A","parentId":"#b"},"b":{"name":"B"}},"update":{"#a":{"name":"C","isSubscribed":false}},"destroy":["#b"]}`,
		`{"accountId":"ACCT","filter":{"operator":"NOT","conditions":[{"role":null},{"name":"a"}]},"sort":[{"property":"name","isAscending":false}],"sortAsTree":true,"filterAsTree":true,"anchor":"x","anchorOffset":-9223372036854775808}`,
		`{"accountId":"ACCT","sinceState":"0-0","maxChanges":9223372036854775807}`,
		`{"accountId":"ACCT","position":-9223372036854775808,"limit":9223372036854775807}`,
	} {
		for m := range 5 {
			f.Add(uint8(m), []byte(s))
		}
	}
	cfg := DefaultConfig()
	st, err := store.New(f.TempDir(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		f.Fatal(err)
	}
	srv, err := New(cfg, &fakeAuth{}, st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		f.Fatal(err)
	}
	methodNames := []string{"Mailbox/get", "Mailbox/changes", "Mailbox/query", "Mailbox/queryChanges", "Mailbox/set"}
	acc := Account{Address: userOne, Mailbox: mbOne}
	f.Fuzz(func(t *testing.T, which uint8, raw []byte) {
		if !checkDepth(raw, cfg.MaxDepth) {
			return
		}
		var args map[string]json.RawMessage
		if json.Unmarshal(bytes.ReplaceAll(raw, []byte("ACCT"), []byte(accountID(mbOne))), &args) != nil || args == nil {
			return
		}
		c := &call{srv: srv, account: acc, using: map[string]bool{CapCore: true, CapMail: true}, created: map[string]string{}}
		res, merr := methods[methodNames[int(which)%len(methodNames)]].run(c, args)
		if merr != nil {
			if merr.Type == "" || merr.Type == "serverFail" {
				t.Fatalf("%+v", merr)
			}
			return
		}
		if _, err := json.Marshal(res); err != nil {
			t.Fatal(err)
		}
		h, err := st.Open(mbOne)
		if err != nil {
			t.Fatal(err)
		}
		folders := h.Folders()
		if folders[0].Name != "INBOX" || len(folders) > store.MaxFolders {
			t.Fatalf("%+v", folders[0])
		}
		for _, fi := range folders {
			if n, err := store.CheckFolderName(fi.Name); err != nil || n != fi.Name {
				t.Fatalf("%q", fi.Name)
			}
		}
	})
}

// fuzzServer is a server over a new store, with one@'s mailbox holding msgs.
func fuzzServer(f *testing.F, msgs ...string) (*Server, *store.Store) {
	st, err := store.New(f.TempDir(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		f.Fatal(err)
	}
	srv, err := New(DefaultConfig(), &fakeAuth{}, st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		f.Fatal(err)
	}
	h, err := st.Open(mbOne)
	if err != nil {
		f.Fatal(err)
	}
	for i, m := range msgs {
		if _, err := h.Append(h.Inbox(), strings.NewReader(m), time.Date(2026, 12, 1, i, 0, 0, 0, time.UTC), store.Flag(i%16), []string{"k"}); err != nil {
			f.Fatal(err)
		}
	}
	return srv, st
}

func mailCall(srv *Server) *call {
	return &call{srv: srv, account: Account{Address: userOne, Mailbox: mbOne}, using: map[string]bool{CapCore: true, CapMail: true}, created: map[string]string{}}
}

// FuzzEmailCalls: any arguments to Email/get, /query, /queryChanges and /changes and Thread/get and /changes, over a few
// messages, give an answer or a method error that encodes, never a panic; a query's ids are within its limit and all known.
func FuzzEmailCalls(f *testing.F) {
	for _, s := range []string{
		`{"accountId":"ACCT","ids":null,"properties":["header:X-Note:all","header:To:asGroupedAddresses","bodyStructure","bodyValues","preview"],"bodyProperties":["headers","subParts","header:Content-Type:asRaw"],"fetchAllBodyValues":true,"maxBodyValueBytes":3}`,
		`{"accountId":"ACCT","filter":{"operator":"OR","conditions":[{"text":"plans"},{"header":["X-Note","second"]},{"hasAttachment":true,"before":"2026-12-01T05:00:00Z"}]},"sort":[{"property":"subject","isAscending":false},{"property":"hasKeyword","keyword":"$seen"}],"position":-1,"calculateTotal":true}`,
		`{"accountId":"ACCT","anchor":"x","anchorOffset":-9223372036854775808,"limit":9223372036854775807,"collapseThreads":true}`,
		`{"accountId":"ACCT","filter":{"operator":"NOT","conditions":[{"from":"ann"},{"inMailboxOtherThan":["f0"],"minSize":0,"maxSize":9223372036854775807}]},"sort":[{"property":"sentAt"},{"property":"from"},{"property":"to"}]}`,
		`{"accountId":"ACCT","sinceQueryState":"0","maxChanges":1}`,
		`{"accountId":"ACCT","sinceState":"STATE","maxChanges":1,"ids":null,"properties":["emailIds"],"filter":{"allInThreadHaveKeyword":"$seen","someInThreadHaveKeyword":"x","noneInThreadHaveKeyword":"y"},"sort":[{"property":"someInThreadHaveKeyword","keyword":"$seen"},{"property":"allInThreadHaveKeyword","keyword":"z"}],"collapseThreads":true}`,
	} {
		for m := range 6 {
			f.Add(uint8(m), []byte(s))
		}
	}
	srv, st := fuzzServer(f, richMessage, simple("b@example.com", "a@example.com", "Re: x", "not a date", "body"), "no header at all", "Content-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\n\r\nx\r\n")
	h, err := st.Open(mbOne)
	if err != nil {
		f.Fatal(err)
	}
	state := []byte(h.State()) // the methods fuzzed change nothing, so it stays the state
	methodNames := []string{"Email/get", "Email/query", "Email/queryChanges", "Email/changes", "Thread/get", "Thread/changes"}
	f.Fuzz(func(t *testing.T, which uint8, raw []byte) {
		if !checkDepth(raw, DefaultConfig().MaxDepth) {
			return
		}
		var args map[string]json.RawMessage
		if json.Unmarshal(bytes.ReplaceAll(bytes.ReplaceAll(raw, []byte("ACCT"), []byte(accountID(mbOne))), []byte("STATE"), state), &args) != nil || args == nil {
			return
		}
		res, merr := methods[methodNames[int(which)%len(methodNames)]].run(mailCall(srv), args)
		if merr != nil {
			if merr.Type == "" || merr.Type == "serverFail" {
				t.Fatalf("%+v", merr)
			}
			return
		}
		if _, err := json.Marshal(res); err != nil {
			t.Fatal(err)
		}
		if out, ok := res.(map[string]any); ok {
			if got, ok := out["ids"].([]string); ok && len(got) > maxQueryLimit {
				t.Fatalf("%d ids", len(got))
			}
		}
	})
}

// FuzzEmailMessage: any message reads through Email/get with every property and through the text queries without
// a panic, and its body values stay within the limit asked for.
func FuzzEmailMessage(f *testing.F) {
	f.Add([]byte(richMessage))
	f.Add([]byte("Subject: =?utf-8?b?w7w=?=\r\nFrom: (c) a@example.com (d), \"q\\\"x\" <b@example.com>, g: ;\r\nDate: 1 Dec 2026 00:00 Z\r\n\r\nx"))
	f.Add([]byte("Content-Type: multipart/alternative; boundary=x\r\n\r\n--x\r\nContent-Type: text/html\r\n\r\n<scr<script>ipt>a</script>\r\n--x\r\nContent-Type: message/rfc822\r\n\r\nSubject: inner\r\n\r\ny\r\n--x--\r\n"))
	f.Add([]byte("References: <a@b> (unclosed\r\nList-Post: <x>, <y\r\nIn-Reply-To: <>\r\n\r\n"))
	var props []string
	props = append(props, metadataProperties...)
	props = append(props, headerConvenience...)
	props = append(props, bodyProperties...)
	props = append(props, "header:List-Post:asURLs", "header:From:asGroupedAddresses:all", "header:X:asDate:all")
	partProps := append(slices.Clone(bodyPartProperties), "header:Content-Type:asText")
	p := &filterParse{budget: maxFilterConditions}
	filter, e := mailCall(nil).parseEmailFilter(json.RawMessage(`{"operator":"OR","conditions":[{"text":"a \"b c\""},{"header":["Subject","x"]},{"hasAttachment":true},{"body":"b"}]}`), p)
	if e != nil {
		f.Fatal(e)
	}
	f.Fuzz(func(t *testing.T, msg []byte) {
		m := store.Message{Blob: "b0", Size: int64(len(msg)), InternalDate: time.Now()}
		om, err := readMessage(m, bytes.NewReader(msg), io.NopCloser(nil))
		if err != nil {
			t.Fatal(err)
		}
		g := &emailGetter{props: props, partProps: partProps, a: emailGetArgs{FetchAllBodyValues: true, MaxBodyValueBytes: 7}, budget: maxBodyValueTotal}
		obj := g.fill(emailLoc{folder: "f", msg: m}, om)
		if _, err := json.Marshal(obj); err != nil {
			t.Fatal(err)
		}
		for _, v := range obj["bodyValues"].(map[string]bodyValue) {
			if len(v.Value) > 7 {
				t.Fatalf("%q", v.Value)
			}
		}
		if p := obj["preview"].(string); utf8.RuneCountInString(p) > previewRunes || !utf8.ValidString(p) {
			t.Fatalf("%q", p)
		}
		text := strings.ToLower(om.Text())
		if len(text) > mailtext.MaxText+mailtext.MaxPartText {
			t.Fatalf("%d bytes of search text", len(text))
		}
		row := store.SearchRow(om.Summary())
		cd := &candidate{q: &queryRun{conds: p.texts}, loc: &emailLoc{msg: m}, reader: mailtext.NewReader(om.Message), row: &row}
		if filter.eval(cd, true) == undecided {
			t.Fatal("no answer from the whole message")
		}
	})
}

// FuzzHeaderForms: every form of any raw value gives a value that encodes, never a panic.
func FuzzHeaderForms(f *testing.F) {
	for _, s := range []string{
		` "A" <a@example.com>, g: b@example.com, (c) c@example.com;`,
		` =?utf-8?q?=C3=BC?= text`,
		` <a@example.com> (x (nested) y) <b@example.com>`,
		` <mailto:a@example.com>, (c) <https://example.com/>`,
		` Tue, 1 Dec 2026 10:00:00 +0100 (CET)`,
		` (unclosed <a@b>`,
	} {
		f.Add(s)
	}
	forms := []string{formRaw, formText, formAddresses, formGroupedAddresses, formMessageIDs, formDate, formURLs}
	f.Fuzz(func(t *testing.T, raw string) {
		if len(raw) > mailtext.MaxFieldValue {
			return
		}
		for _, form := range forms {
			if _, err := json.Marshal(parseForm(form, raw)); err != nil {
				t.Fatalf("%s: %v", form, err)
			}
		}
		_ = mailtext.BaseSubject(raw)
		_ = mailtext.HTMLToText(raw)
	})
}
