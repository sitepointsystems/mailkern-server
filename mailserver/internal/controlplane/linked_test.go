// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

var linkedMailbox = store.Mailbox{Tenant: "11111111-1111-4111-8111-111111111111", ID: "22222222-2222-4222-8222-222222222222"}

// newLinkedFake serves the /internal/v1/linked-accounts calls with one answer, and keeps the last body received.
func newLinkedFake(t *testing.T, status int, answer string) (*Client, *[]byte) {
	t.Helper()
	got := new([]byte)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusTeapot)
			return
		}
		*got, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(answer))
	}))
	t.Cleanup(srv.Close)
	c, err := New(Config{BaseURL: srv.URL, Token: token})
	if err != nil {
		t.Fatal(err)
	}
	return c, got
}

const linkedCapAnswer = `{"maxLinkedAccounts":10,"authMethods":["password"],"presets":[{"id":"gmail","name":"Gmail","password":"An app password.","imap":{"host":"imap.gmail.com","port":993},"smtp":{"host":"smtp.gmail.com","port":465,"security":"tls"}}]}`

func TestLinkedCapability(t *testing.T) {
	c, _ := newLinkedFake(t, 200, linkedCapAnswer)
	v, err := c.LinkedCapability(context.Background())
	if err != nil || string(v) != linkedCapAnswer {
		t.Fatalf("%v %s", err, v)
	}
	c, _ = newLinkedFake(t, 404, `{"type":"about:blank","title":"Not available","status":404,"code":"unavailable"}`)
	if _, err := c.LinkedCapability(context.Background()); !errors.Is(err, ErrLinkedNotOffered) {
		t.Fatalf("%v", err)
	}
	for _, bad := range []string{`{}`, `{"maxLinkedAccounts":0,"authMethods":["password"],"presets":[]}`, `{"maxLinkedAccounts":10,"authMethods":[],"presets":[]}`, `{"maxLinkedAccounts":10,"authMethods":["password"],"presets":[],"extra":1}`, `[]`,
		`{"maxLinkedAccounts":10,"authMethods":["password","oauth"],"presets":[],"oauth":"google"}`, `{"maxLinkedAccounts":10,"authMethods":["password","oauth"],"presets":[],"oauth":[]}`} {
		c, _ = newLinkedFake(t, 200, bad)
		if _, err := c.LinkedCapability(context.Background()); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("%s: %v", bad, err)
		}
	}
	// #2240: no number is no limit, and a limit may be above 100
	for _, good := range []string{`{"authMethods":["password"],"presets":[]}`, `{"maxLinkedAccounts":101,"authMethods":["password"],"presets":[]}`, `{"maxLinkedAccounts":10000,"authMethods":["password"],"presets":[]}`} {
		c, _ = newLinkedFake(t, 200, good)
		if v, err := c.LinkedCapability(context.Background()); err != nil || string(v) != good {
			t.Fatalf("%s: %v %s", good, err, v)
		}
	}
	for _, bad := range []string{`{"maxLinkedAccounts":-1,"authMethods":["password"],"presets":[]}`, `{"maxLinkedAccounts":10001,"authMethods":["password"],"presets":[]}`} {
		c, _ = newLinkedFake(t, 200, bad)
		if _, err := c.LinkedCapability(context.Background()); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("%s: %v", bad, err)
		}
	}
	// #1036: Google sign-in's part is passed on as it is
	withOAuth := `{"maxLinkedAccounts":10,"authMethods":["password","oauth"],"presets":[],"oauth":{"google":{"preset":"gmail","redirectUri":"https://mail.example.com/oauth/google/callback","scope":"https://mail.google.com/","signInMinutes":10,"guide":{"steps":["One."],"workspace":[],"notes":[]}}}}`
	c, _ = newLinkedFake(t, 200, withOAuth)
	if v, err := c.LinkedCapability(context.Background()); err != nil || string(v) != withOAuth {
		t.Fatalf("with oauth: %v %s", err, v)
	}
}

// #1036: the Google sign-in's two methods are handed on, and the client secret in the arguments is never in an error.
func TestLinkedSignInCalls(t *testing.T) {
	args := json.RawMessage(`{"accountId":"m1","account":{"address":"person@gmail.example"},"clientId":"123-abc.apps.googleusercontent.com","clientSecret":"secret-client-secret"}`)
	c, got := newLinkedFake(t, 200, `{"response":{"accountId":"m1","signInId":"lsi_1","url":"https://accounts.google.com/o/oauth2/v2/auth?x=1","expiresAt":"2026-12-13T10:00:00Z"}}`)
	for _, method := range []string{"LinkedAccount/lookup", "LinkedAccount/signIn", "LinkedAccount/signInStatus"} {
		if a, err := c.LinkedCall(context.Background(), "one@example.com", linkedMailbox, method, args); err != nil || a.Error != nil {
			t.Fatalf("%s: %v %+v", method, err, a)
		}
		if !strings.Contains(string(*got), `"method":"`+method+`"`) {
			t.Fatalf("%s: sent %s", method, *got)
		}
	}
	c, _ = newLinkedFake(t, 500, `{}`)
	if _, err := c.LinkedCall(context.Background(), "one@example.com", linkedMailbox, "LinkedAccount/signIn", args); !errors.Is(err, ErrUnavailable) || strings.Contains(err.Error(), "secret-client-secret") {
		t.Fatalf("%v", err)
	}
}

func TestLinkedCall(t *testing.T) {
	args := json.RawMessage(`{"accountId":"m1","account":{"address":"person@gmail.example","preset":"gmail","password":"secret-app-password"}}`)
	c, got := newLinkedFake(t, 200, `{"response":{"accountId":"m1","check":{"ok":true}}}`)
	a, err := c.LinkedCall(context.Background(), "one@example.com", linkedMailbox, "LinkedAccount/check", args)
	if err != nil || a.Error != nil || string(a.Response) != `{"accountId":"m1","check":{"ok":true}}` {
		t.Fatalf("%v %+v", err, a)
	}
	var sent struct {
		Mailbox struct {
			Address string            `json:"address"`
			Store   map[string]string `json:"store"`
		} `json:"mailbox"`
		Method    string          `json:"method"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(*got, &sent); err != nil || sent.Mailbox.Address != "one@example.com" || sent.Mailbox.Store["tenant"] != linkedMailbox.Tenant ||
		sent.Mailbox.Store["mailbox"] != linkedMailbox.ID || sent.Method != "LinkedAccount/check" || string(sent.Arguments) != string(args) {
		t.Fatalf("%v %s", err, *got)
	}

	// a method error, with what it names
	c, _ = newLinkedFake(t, 200, `{"error":{"type":"rateLimit","description":"Try again in 20 minutes.","retryAfter":1200}}`)
	a, err = c.LinkedCall(context.Background(), "one@example.com", linkedMailbox, "LinkedAccount/set", json.RawMessage(`{}`))
	if err != nil || a.Error == nil || a.Error.Type != "rateLimit" || a.Error.RetryAfter != 1200 {
		t.Fatalf("%v %+v", err, a)
	}
	// a mailbox that may not, and an installation that offers none
	c, _ = newLinkedFake(t, 403, `{"type":"about:blank","title":"Forbidden","status":403,"code":"may_not_link","detail":"This mailbox may not link accounts."}`)
	var refused *Refused
	if _, err := c.LinkedCall(context.Background(), "one@example.com", linkedMailbox, "LinkedAccount/get", json.RawMessage(`{}`)); !errors.As(err, &refused) || refused.Code != "may_not_link" {
		t.Fatalf("%v", err)
	}
	c, _ = newLinkedFake(t, 404, `{"code":"unavailable"}`)
	if _, err := c.LinkedCall(context.Background(), "one@example.com", linkedMailbox, "LinkedAccount/get", json.RawMessage(`{}`)); !errors.Is(err, ErrLinkedNotOffered) {
		t.Fatalf("%v", err)
	}
	// answers not in the contract's form
	for _, bad := range []string{`{}`, `{"response":{},"error":{"type":"x"}}`, `{"response":[]}`, `{"error":{"type":"no spaces"}}`, `{"error":{"type":"rateLimit","retryAfter":-1}}`, `{"error":{"type":"x","properties":["a\nb"]}}`} {
		c, _ = newLinkedFake(t, 200, bad)
		if _, err := c.LinkedCall(context.Background(), "one@example.com", linkedMailbox, "LinkedAccount/get", json.RawMessage(`{}`)); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("%s: %v", bad, err)
		}
	}
	// what is not a call is not sent, and an error never holds the arguments
	c, got = newLinkedFake(t, 500, `{}`)
	*got = nil
	for _, call := range []struct {
		method string
		mb     store.Mailbox
		args   string
	}{{"Email/get", linkedMailbox, `{}`}, {"LinkedAccount/get", store.Mailbox{}, `{}`}, {"LinkedAccount/get", linkedMailbox, `{`}, {"LinkedAccount/get", linkedMailbox, `{"a":"` + strings.Repeat("x", MaxLinkedArguments) + `"}`}} {
		if _, err := c.LinkedCall(context.Background(), "one@example.com", call.mb, call.method, json.RawMessage(call.args)); err == nil {
			t.Fatalf("%s taken", call.method)
		}
	}
	if *got != nil {
		t.Fatal("a bad call was sent")
	}
	if _, err := c.LinkedCall(context.Background(), "one@example.com", linkedMailbox, "LinkedAccount/check", args); !errors.Is(err, ErrUnavailable) || strings.Contains(err.Error(), "secret-app-password") {
		t.Fatalf("%v", err)
	}
}
