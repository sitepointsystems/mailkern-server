// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package imap

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate"
)

func read(t *testing.T, raw string, big int64) (*response, error) {
	t.Helper()
	return readResponse(bufio.NewReader(strings.NewReader(raw)), big)
}

func TestResponsesAreRead(t *testing.T) {
	r, err := read(t, "* 12 FETCH (UID 7 FLAGS (\\Seen $Work) INTERNALDATE \"01-Jan-2024 00:00:00 +0000\" BODY[] {5}\r\nHello)\r\n", 100)
	if err != nil {
		t.Fatal(err)
	}
	s := newScanner(r)
	if s.word() != "*" || s.word() != "12" || s.word() != "FETCH" {
		t.Fatal("the start of the response")
	}
	it, err := fetchItems(s)
	if err != nil {
		t.Fatal(err)
	}
	if uid, ok := it.uid(); !ok || uid != 7 {
		t.Errorf("UID %d", uid)
	}
	if b := it["BODY[]"]; string(b.bytes()) != "Hello" {
		t.Errorf("BODY[] %q", b.bytes())
	}
	if f := it["FLAGS"]; f.k != kList || len(f.list) != 2 || f.list[0].text() != `\Seen` {
		t.Errorf("FLAGS %+v", f)
	}
	if d := it["INTERNALDATE"]; d.text() != "01-Jan-2024 00:00:00 +0000" {
		t.Errorf("INTERNALDATE %q", d.text())
	}

	r, _ = read(t, `* LIST (\HasNoChildren \Sent) "/" "Sent \"Items\""`+"\r\n", 0)
	s = newScanner(r)
	_, _ = s.word(), s.word()
	e, ok := parseList(s)
	if !ok || e.raw != `Sent "Items"` || e.delim != "/" || !e.attrs[`\sent`] {
		t.Errorf("LIST %+v %v", e, ok)
	}
	r, _ = read(t, `* LIST (\Noselect) NIL ""`+"\r\n", 0)
	s = newScanner(r)
	_, _ = s.word(), s.word()
	if _, ok := parseList(s); ok {
		t.Error("a LIST with an empty name was taken")
	}
	// A status line that ends in braces that are not a literal.
	if r, err := read(t, "a1 OK done {see}\r\n", 0); err != nil || len(r.lits) != 0 {
		t.Errorf("a status line with braces: %v", err)
	}
}

func TestResponsesOverTheirLimitsAreRefused(t *testing.T) {
	if _, err := read(t, "* 1 FETCH (BODY[] {101}\r\n"+strings.Repeat("x", 101)+")\r\n", 100); !errors.Is(err, errTooLarge) {
		t.Errorf("a message over its limit: %v", err)
	}
	if _, err := read(t, "* LIST () \"/\" {70000}\r\n"+strings.Repeat("x", 70000)+"\r\n", MaxMessage); !errors.Is(err, errTooLarge) {
		t.Errorf("a folder name over its limit: %v", err)
	}
	if _, err := read(t, "* SEARCH "+strings.Repeat("1 ", maxLine)+"\r\n", 0); !errors.Is(err, errProtocol) {
		t.Errorf("a line over its limit: %v", err)
	}
	deep := "* X " + strings.Repeat("(", maxDepth+2) + strings.Repeat(")", maxDepth+2) + "\r\n"
	r, err := read(t, deep, 0)
	if err != nil {
		t.Fatal(err)
	}
	s := newScanner(r)
	_, _ = s.word(), s.word()
	if _, err := s.values(); !errors.Is(err, errProtocol) {
		t.Errorf("lists nested too deep: %v", err)
	}
	for _, bad := range []string{"* X (a\r\n", "* X \"open\r\n", "* X )\r\n", "* X \"a\\x\"\r\n"} {
		r, err := read(t, bad, 0)
		if err != nil {
			continue
		}
		s := newScanner(r)
		_, _ = s.word(), s.word()
		if _, err := s.values(); err == nil {
			t.Errorf("%q was taken", bad)
		}
	}
}

func TestQuoting(t *testing.T) {
	if q, ok := quote(`a "b" \c`); !ok || q != `"a \"b\" \\c"` {
		t.Errorf("quote %q %v", q, ok)
	}
	for _, s := range []string{"ä", "a\r\nb", strings.Repeat("x", 1001)} {
		if _, ok := quote(s); ok {
			t.Errorf("%q was quoted; it goes as a literal", s)
		}
	}
}

func TestModifiedUTF7(t *testing.T) {
	for raw, want := range map[string]string{"INBOX": "INBOX", "Kunden &- Partner": "Kunden & Partner", "&AMY-r&APg-": "Ærø", "&ZeVnLIqe-": "日本語"} {
		if got, err := decodeName(raw); err != nil || got != want {
			t.Errorf("decodeName(%q) = %q, %v; want %q", raw, got, err, want)
		}
	}
	for _, bad := range []string{"&AMY", "&*-", "&AA-"} {
		if _, err := decodeName(bad); err == nil {
			t.Errorf("decodeName(%q) took it", bad)
		}
	}
}

func list(raw, delim string, attrs ...string) listEntry {
	e := listEntry{raw: raw, delim: delim, attrs: map[string]bool{}}
	for _, a := range attrs {
		e.attrs[strings.ToLower(a)] = true
	}
	return e
}

func TestFoldersAreBuilt(t *testing.T) {
	got, noselect := buildFolders([]listEntry{
		list("inbox", "/"),
		list("INBOX/Work", "/"),
		list("[Gmail]", "/", `\Noselect`),
		list("[Gmail]/All Mail", "/", `\All`),
		list("[Gmail]/Starred", "/", `\Flagged`),
		list("[Gmail]/Sent Mail", "/", `\Sent`),
		list("[Gmail]/Bin", "/", `\Trash`),
		list("Sent", "/"), // by name, but a folder with \Sent is there already
		list("Spam", "/"),
		list("Old/Deep/Folder", "/"), // its parents are not listed
		list("Gone", "/", `\NonExistent`),
		list("Empty", "/", `\Noselect`),
	}, "")
	byID := map[string]migrate.Folder{}
	for _, f := range got {
		byID[f.ID] = f
	}
	for id, want := range map[string]migrate.Folder{
		"INBOX":             {ID: "INBOX", Name: "Inbox", Kind: migrate.KindInbox},
		"INBOX/Work":        {ID: "INBOX/Work", ParentID: "INBOX", Name: "Work"},
		"[Gmail]":           {ID: "[Gmail]", Name: "[Gmail]"},
		"[Gmail]/Sent Mail": {ID: "[Gmail]/Sent Mail", ParentID: "[Gmail]", Name: "Sent Mail", Kind: migrate.KindSent},
		"[Gmail]/Bin":       {ID: "[Gmail]/Bin", ParentID: "[Gmail]", Name: "Bin", Kind: migrate.KindTrash},
		"Sent":              {ID: "Sent", Name: "Sent"},
		"Spam":              {ID: "Spam", Name: "Spam", Kind: migrate.KindJunk},
		"Old":               {ID: "Old", Name: "Old"},
		"Old/Deep":          {ID: "Old/Deep", ParentID: "Old", Name: "Deep"},
		"Old/Deep/Folder":   {ID: "Old/Deep/Folder", ParentID: "Old/Deep", Name: "Folder"},
	} {
		if byID[id] != want {
			t.Errorf("%s: %+v, want %+v", id, byID[id], want)
		}
	}
	if len(got) != 10 {
		t.Errorf("%d folders: %+v", len(got), got)
	}
	if !noselect["[Gmail]"] || !noselect["Old"] || !noselect["Old/Deep"] || noselect["INBOX"] {
		t.Errorf("noselect %v", noselect)
	}
}

func TestHandlerChecksAnAccount(t *testing.T) {
	srv := newServer(t, srcHost)
	h := Handler("service-token", srv.options(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	call := func(token, body string) (int, map[string]any) {
		req := httptest.NewRequest(http.MethodPost, CheckPath, strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		if strings.Contains(rec.Body.String(), srcPass) || rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("the answer %q, Cache-Control %q", rec.Body.String(), rec.Header().Get("Cache-Control"))
		}
		return rec.Code, out
	}
	ok := `{"host":"imap.example.com","port":993,"username":"person@example.com","password":"` + srcPass + `"}`
	if code, _ := call("", ok); code != http.StatusUnauthorized {
		t.Errorf("without the token: %d", code)
	}
	if code, out := call("service-token", ok); code != http.StatusOK || out["state"] != "ok" {
		t.Errorf("the right password: %d %v", code, out)
	}
	if code, out := call("service-token", strings.Replace(ok, srcPass, "wrong", 1)); code != http.StatusOK || out["state"] != "refused" || out["reason"] != ReasonSignInRefused {
		t.Errorf("a wrong password: %d %v", code, out)
	}
	if code, out := call("service-token", `{"host":"10.0.0.1","username":"a","password":"b"}`); code != http.StatusUnprocessableEntity {
		t.Errorf("an address for a host: %d %v", code, out)
	}
}

func FuzzResponses(f *testing.F) {
	for _, seed := range []string{
		"* 1 FETCH (UID 1 FLAGS (\\Seen) INTERNALDATE \"01-Jan-2024 00:00:00 +0000\" RFC822.SIZE 4)\r\n",
		"* 2 FETCH (UID 2 BODY[] {3}\r\nabc)\r\n",
		"* LIST (\\HasChildren) \".\" {5}\r\nINBOX\r\n",
		"* NAMESPACE ((\"INBOX.\" \".\")) NIL NIL\r\n",
		"* OK [UIDVALIDITY 123] ok\r\n",
		"* SEARCH 1 2 3\r\n",
		"a1 NO [AUTHENTICATIONFAILED] no\r\n",
		"* X BODY[HEADER.FIELDS (A B)] {0}\r\n\r\n",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		r, err := readResponse(bufio.NewReader(strings.NewReader(raw)), 1<<16)
		if err != nil {
			return
		}
		s := newScanner(r)
		_, _ = s.word(), s.word()
		name := strings.ToUpper(s.word())
		switch name {
		case "FETCH":
			if it, err := fetchItems(s); err == nil {
				_, _ = it.uid()
			}
		case "LIST":
			if e, ok := parseList(s); ok {
				_, _ = buildFolders([]listEntry{e}, "INBOX.")
				_, _ = decodeName(e.raw)
			}
		case "NAMESPACE":
			_ = personalPrefix(s)
		default:
			_, _ = s.values()
		}
		_, _ = responseCode(raw)
	})
}
