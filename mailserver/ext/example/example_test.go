// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package example

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/ext"
	"github.com/sitepointsystems/mailkern-server/mailserver/ext/exttest"
)

var mb = ext.Mailbox{Tenant: "11111111-1111-4111-8111-111111111111", ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"}

func get(h http.Handler, path string, auth ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if len(auth) == 2 {
		req.SetBasicAuth(auth[0], auth[1])
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func note(h *exttest.Host, body string) (int, map[string]any) {
	rec := httptest.NewRecorder()
	h.ServeInternal(rec, httptest.NewRequest(http.MethodPost, "/internal/v1/ext/example/note", strings.NewReader(body)))
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

// The example passes the contract suite, and does each thing an extension does: it mounts a path, reads its
// environment, declares a protocol whose logins it checks, and answers an internal call from its settings namespace.
func TestTheExampleExtension(t *testing.T) {
	h := exttest.Run(t, New(), map[string]string{"MK_EXT_EXAMPLE_GREETING": "Have a good day.", "MK_MAIL_HOSTNAME": "not the extension's"})
	if got := get(h, "/example/hello").Body.String(); got != "Hello from the example extension. Have a good day.\n" {
		t.Errorf("hello: %q", got)
	}
	if rec := get(h, "/example/other"); rec.Code != 404 {
		t.Errorf("another path: %d", rec.Code)
	}

	h.Accounts["one@example.com"] = exttest.Login{Password: "mailkern-test-pw", Account: ext.Account{Address: "one@example.com", Mailbox: mb}}
	h.Accounts["off@example.com"] = exttest.Login{Err: ext.ErrNotOn}
	for _, c := range []struct {
		auth []string
		code int
		body string
	}{
		{nil, 401, ""}, {[]string{"one@example.com", "wrong"}, 401, ""}, {[]string{"off@example.com", "x"}, 404, ""},
		{[]string{"one@example.com", "mailkern-test-pw"}, 200, "one@example.com\n"},
	} {
		rec := get(h, "/example/whoami", c.auth...)
		if rec.Code != c.code || c.body != "" && rec.Body.String() != c.body {
			t.Errorf("whoami %v: %d %q", c.auth, rec.Code, rec.Body.String())
		}
	}

	ids := `"tenant":"` + mb.Tenant + `","mailbox":"` + mb.ID + `"`
	if code, out := note(h, "{"+ids+"}"); code != 200 || out["text"] != nil {
		t.Errorf("an empty note: %d %v", code, out)
	}
	if code, out := note(h, "{"+ids+`,"text":"Remember the milk"}`); code != 200 || out["text"] != "Remember the milk" {
		t.Errorf("a note written: %d %v", code, out)
	}
	if code, out := note(h, "{"+ids+"}"); code != 200 || out["text"] != "Remember the milk" {
		t.Errorf("the note read back: %d %v", code, out)
	}
	// it is in the extension's own namespace, under the key "note"
	s, _ := h.Settings(mb, "note")
	if data, err := s.Read(); err != nil || string(data) != `{"text":"Remember the milk"}` {
		t.Errorf("the setting: %q %v", data, err)
	}
	for _, body := range []string{`{"tenant":"x","mailbox":"y"}`, "{" + ids + `,"other":1}`, "not json"} {
		if code, _ := note(h, body); code != 400 {
			t.Errorf("%s: %d", body, code)
		}
	}
}

// Without the JMAP listener and the internal API the example still starts; its parts are not served.
func TestTheExampleStartsWithItsPartsOff(t *testing.T) {
	h := exttest.NewHost(New().Manifest(), nil)
	h.NoJMAP, h.NoInternal = true, true
	if err := New().Start(t.Context(), h); err != nil {
		t.Fatal(err)
	}
	if len(h.Paths()) != 0 {
		t.Fatalf("%v", h.Paths())
	}
}

// BuiltFor changes only the API version in the manifest.
func TestBuiltFor(t *testing.T) {
	m := BuiltFor(ext.APIVersion{Major: 2}).Manifest()
	if m.API.Major != 2 || ext.Compatible(m.API) == nil || ext.CheckManifest(m) != nil {
		t.Fatalf("%+v", m)
	}
}
