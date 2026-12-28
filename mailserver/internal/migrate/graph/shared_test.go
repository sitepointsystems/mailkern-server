// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package graph

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate"
)

// A shared mailbox (#1855): read at /users/{address} with Mail.Read.Shared, instead of the signed-in person's own.

const sharedAddress = "support@source.example"

// sharedEnv is the standard mailbox as a shared one, and an import of it.
func sharedEnv(t *testing.T) *env {
	t.Helper()
	v := newEnv(t)
	v.g.shared = sharedAddress
	v.src = v.sharedSource(t)
	return v
}

func (v *env) sharedSource(t *testing.T) *Source { return v.sharedAt(t, sharedAddress) }

// sharedAt is the source of the shared mailbox at one of its addresses.
func (v *env) sharedAt(t *testing.T, address string) *Source {
	t.Helper()
	cfg := v.g.config()
	cfg.Mailbox = address
	tokens, err := NewTokens(cfg, v.g.refresh)
	if err != nil {
		t.Fatal(err)
	}
	src, err := New(cfg, tokens)
	if err != nil {
		t.Fatal(err)
	}
	return src
}

func TestASharedMailboxComesOverAndASecondRunBringsOnlyNewMail(t *testing.T) {
	v := sharedEnv(t)
	p, err := v.run(t, false)
	if err != nil || p.State != migrate.StateFinished || p.Messages != 7 || p.Errors != 0 || p.FoldersDone != 8 {
		t.Fatalf("the first run: %+v %v", p, err)
	}
	for name, want := range map[string]int{"INBOX": 3, "INBOX/Projects": 1, "INBOX/Projects/2025": 1} {
		if got := v.count(t, name); got != want {
			t.Errorf("%s holds %d messages, want %d", name, got, want)
		}
	}

	inbox := v.g.folder("AAMk-inbox")
	inbox.messages = append(inbox.messages, fakeMessage{id: "AAMk-new", received: "2024-05-01T00:00:00Z"})
	v.src = v.sharedSource(t) // a new sign-in
	p, err = v.run(t, true)
	if err != nil || p.State != migrate.StateFinished || p.Messages != 8 {
		t.Fatalf("the second run: %+v %v", p, err)
	}
	if got := v.count(t, "INBOX"); got != 4 {
		t.Errorf("INBOX holds %d messages after the second run, want 4", got)
	}
	if len(v.g.ownAsks) != 0 {
		t.Errorf("another mailbox was asked for: %v", v.g.ownAsks)
	}
	for _, s := range v.g.scopes {
		if s != Scope+" "+SharedMailPermission {
			t.Errorf("a token asked %q", s)
		}
	}
}

// Without access, or with an address that is no mailbox, the import ends at once with a reason of its own.
func TestASharedMailboxWithoutAccessIsRefused(t *testing.T) {
	for _, status := range []int{http.StatusForbidden, http.StatusNotFound} {
		v := sharedEnv(t)
		v.g.sharedAnswer = status
		_, err := v.run(t, false)
		if !errors.Is(err, ErrMailboxRefused) || migrate.FatalReason(err) != "mailbox_refused" {
			t.Errorf("status %d: %v", status, err)
		}
		if err != nil && strings.Contains(err.Error(), sharedAddress) {
			t.Errorf("the error names the mailbox: %v", err)
		}
	}
	// a passing trouble is not a refusal: the run is tried again
	v := sharedEnv(t)
	v.g.sharedAnswer = http.StatusServiceUnavailable
	if _, err := v.run(t, false); err == nil || migrate.FatalReason(err) != "" {
		t.Errorf("status 503: %v", err)
	}
	// the person's own mailbox keeps its errors
	own := newEnv(t)
	if err := own.src.opened(&statusError{what: "a folder listing", status: http.StatusForbidden}, true); errors.Is(err, ErrMailboxRefused) {
		t.Error("the person's own mailbox was refused as a shared one")
	}
}

func TestTheSignInOfASharedMailbox(t *testing.T) {
	g := newFakeGraph(t)
	h := Handler(g.config(), "service-token", nil)
	call := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, SignInPath, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer service-token")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	for _, body := range []string{`{"mailbox":"` + sharedAddress + `"}`, `{}`} {
		if rec := call(body); rec.Code != http.StatusCreated {
			t.Fatalf("%s: %d %s", body, rec.Code, rec.Body)
		}
	}
	want := []string{Scope + " " + SharedMailPermission, Scope}
	if !slices.Equal(g.scopes, want) {
		t.Errorf("asked %q", g.scopes)
	}
	for _, bad := range []string{"support", "../me", "a b@source.example", "support@source.example/messages"} {
		if rec := call(`{"mailbox":"` + bad + `"}`); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "mailbox_invalid") {
			t.Errorf("%q: %d %s", bad, rec.Code, rec.Body)
		}
	}
	if !slices.Equal(g.scopes, want) {
		t.Errorf("a bad address was sent to Microsoft: %q", g.scopes)
	}
	// characters of an address that mean something in a URL stay in its one part
	if got := (Config{Graph: DefaultGraph, Mailbox: "a/b?c#d@source.example"}).mailbox(); got != DefaultGraph+"/users/a%2Fb%3Fc%23d@source.example" {
		t.Error(got)
	}
}
