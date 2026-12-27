// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package controlplane

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/linked"
)

// A password, or an access token for an account that signs in with Google (#1036): one of the two, or it is refused
// without the value in the error.
func TestTheSecretIsAPasswordOrAnAccessToken(t *testing.T) {
	const id = "lnk_01J00000000000000000000001"
	ask := func(status int, answer string) (linked.Secret, error) {
		c, _ := newLinkedFake(t, status, answer)
		return NewLinkedControl(c).Secret(context.Background(), id)
	}
	if s, err := ask(200, `{"password":"an app password"}`); err != nil || s != (linked.Secret{Password: "an app password"}) {
		t.Errorf("a password: %v", err)
	}
	if s, err := ask(200, `{"access_token":"ya29.mailkern-test"}`); err != nil || s != (linked.Secret{AccessToken: "ya29.mailkern-test"}) {
		t.Errorf("an access token: %v", err)
	}
	for _, bad := range []string{`{}`, `{"password":"secret-one","access_token":"secret-one"}`, `{"access_token":"secret-one with a space"}`, `{"access_token":"secret-one","more":1}`} {
		if _, err := ask(200, bad); !errors.Is(err, ErrUnavailable) || strings.Contains(err.Error(), "secret-one") {
			t.Errorf("%s: %v", bad, err)
		}
	}
	if _, err := ask(404, `{"code":"no_secret"}`); !errors.Is(err, linked.ErrNoSecret) {
		t.Errorf("no secret: %v", err)
	}
	if _, err := ask(503, `{"code":"google_unavailable"}`); !errors.Is(err, ErrUnavailable) {
		t.Errorf("Google out of reach: %v", err)
	}
}

// #2240: with no limit a mailbox, the list and a mailbox's own LinkedAccount/get are far larger than the 64 KiB of the
// other answers, and both are read whole.
func TestListsOfManyLinkedAccountsAreRead(t *testing.T) {
	entries := make([]string, 600)
	for i := range entries {
		entries[i] = fmt.Sprintf(`{"id":"lnk_01J00000000000000000000%03d","tenant_store_id":"11111111-1111-4111-8111-111111111111","mailbox_store_id":"22222222-2222-4222-8222-222222222222",`+
			`"store_id":"33333333-3333-4333-8333-333333333%03d","address":"person%d@example.net","imap":{"host":"imap.example.net","port":993},"username":"person%d@example.net",`+
			`"auth":"password","history_months":12,"state":"active","version":1,"quota":{"bytes":0,"messages":0}}`, i, i, i, i)
	}
	list := `{"linked_accounts":[` + strings.Join(entries, ",") + `]}`
	if len(list) <= MaxAnswerBytes {
		t.Fatalf("the list is only %d bytes", len(list))
	}
	c, _ := newLinkedFake(t, 200, list)
	if got, err := NewLinkedControl(c).Accounts(context.Background()); err != nil || len(got) != len(entries) {
		t.Errorf("the pull's list: %d accounts, %v", len(got), err)
	}
	c, _ = newLinkedFake(t, 200, `{"response":{"accountId":"m1","list":[`+strings.Join(entries, ",")+`]}}`)
	if a, err := c.LinkedCall(context.Background(), "one@example.com", linkedMailbox, "LinkedAccount/get", []byte(`{"accountId":"m1"}`)); err != nil || a.Error != nil {
		t.Errorf("a mailbox's own: %v", err)
	}
}

// The linked accounts' pull list (#1032): testdata/linked-pull.json is the contract's example (the PHP contract test
// checks it against openapi/internal.yaml), and anything not in its form is refused whole.
func TestTheLinkedPullListIsReadAndChecked(t *testing.T) {
	data, err := os.ReadFile("testdata/linked-pull.json")
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeLinkedPull(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("%d accounts", len(got))
	}
	a, b := got[0], got[1]
	if a.ID != "lnk_01J00000000000000000000001" || !a.Active || a.HistoryMonths != 12 || a.Version != 3 || a.Quota.Bytes != 5000000 ||
		a.IMAP.Host != "imap.gmail.com" || a.IMAP.Port != 993 || a.IMAP.Username != "person@gmail.example" || a.IMAP.Password != "" ||
		a.Owner.ID != "22222222-2222-4222-8222-222222222222" || a.Store.ID != "33333333-3333-4333-8333-333333333333" || a.Auth != "password" {
		t.Errorf("the first: %+v", a)
	}
	if b.Active || b.HistoryMonths != 0 || b.Quota.Bytes != 0 {
		t.Errorf("the second: %+v", b)
	}
	// #1840: an account on this installation says so
	here, err := DecodeLinkedPull([]byte(strings.Replace(string(data), `"auth": "password",`, `"auth": "password", "here": true,`, 1)))
	if err != nil || !here[0].Here || here[1].Here || a.Here {
		t.Errorf("here: %v %+v", err, here)
	}

	text := string(data)
	for name, bad := range map[string]string{
		"a bad id":                 strings.Replace(text, "lnk_01J00000000000000000000002", "lnk_x", 1),
		"the same id twice":        strings.Replace(text, "lnk_01J00000000000000000000002", "lnk_01J00000000000000000000001", 1),
		"its own mailbox":          strings.Replace(text, "33333333-3333-4333-8333-333333333333", "22222222-2222-4222-8222-222222222222", 1),
		"a host that is not":       strings.Replace(text, "imap.gmail.com", "10.0.0.1", 1),
		"a state that is not":      strings.Replace(text, `"paused"`, `"gone"`, 1),
		"a window that is not":     strings.Replace(text, `"history_months": 12`, `"history_months": 0`, 1),
		"a field it does not know": strings.Replace(text, `"auth": "password",`, `"auth": "password", "password": "x",`, 1),
		"no list":                  `{}`,
	} {
		if _, err := DecodeLinkedPull([]byte(bad)); err == nil {
			t.Errorf("%s: taken", name)
		}
	}
	if _, err := DecodeLinkedPull([]byte(`{"linked_accounts": []}`)); err != nil {
		t.Errorf("an empty list: %v", err)
	}
}
