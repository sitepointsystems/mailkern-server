// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package usage

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

const (
	token   = "service-token-of-the-control-plane"
	tenant  = "11111111-1111-4111-8111-111111111111"
	mailOne = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	mailTwo = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	mailBad = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
)

type fakeStore struct {
	asked []store.Mailbox
}

func (f *fakeStore) StoredUsage(mb store.Mailbox) (int64, int, error) {
	f.asked = append(f.asked, mb)
	switch mb.ID {
	case mailOne:
		return 123456, 42, nil
	case mailBad:
		return 0, 0, errors.New("the folder index is damaged")
	}
	return 0, 0, nil
}

func call(t *testing.T, h http.Handler, method, auth, body string) (int, string) {
	t.Helper()
	r := httptest.NewRequest(method, Path, strings.NewReader(body))
	if auth != "" {
		r.Header.Set("Authorization", auth)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w.Code, w.Body.String()
}

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func validIDs(t *testing.T) {
	t.Helper()
	for _, id := range []string{mailOne, mailTwo, mailBad} {
		if !(store.Mailbox{Tenant: tenant, ID: id}).Valid() {
			t.Fatalf("the test's id %s is not a valid store id", id)
		}
	}
}

func TestTheUseOfEachMailboxAskedFor(t *testing.T) {
	validIDs(t)
	st := &fakeStore{}
	h := Handler(st, token, quiet())
	code, body := call(t, h, http.MethodPost, "Bearer "+token, `{"tenant_store_id":"`+tenant+`","mailbox_store_ids":["`+mailOne+`","`+mailTwo+`","`+mailBad+`"]}`)
	if code != http.StatusOK {
		t.Fatalf("%d %s", code, body)
	}
	var got struct {
		Usage map[string]Use `json:"usage"`
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]Use{mailOne: {Bytes: 123456, Messages: 42}, mailTwo: {}}
	if len(got.Usage) != len(want) || got.Usage[mailOne] != want[mailOne] || got.Usage[mailTwo] != want[mailTwo] {
		t.Fatalf("usage %+v", got.Usage)
	}
	if _, ok := got.Usage[mailBad]; ok {
		t.Fatal("a mailbox that cannot be read is in the answer")
	}
	for _, mb := range st.asked {
		if mb.Tenant != tenant {
			t.Fatalf("asked another tenant's mailbox: %+v", mb)
		}
	}
}

func TestOnlyTheControlPlaneAsksAndOnlyAsItShould(t *testing.T) {
	validIDs(t)
	st := &fakeStore{}
	h := Handler(st, token, quiet())
	good := `{"tenant_store_id":"` + tenant + `","mailbox_store_ids":["` + mailOne + `"]}`
	for name, c := range map[string]struct {
		method, auth, body string
		want               int
	}{
		"no token":      {http.MethodPost, "", good, http.StatusUnauthorized},
		"wrong token":   {http.MethodPost, "Bearer not-the-token", good, http.StatusUnauthorized},
		"GET":           {http.MethodGet, "Bearer " + token, "", http.StatusMethodNotAllowed},
		"no mailboxes":  {http.MethodPost, "Bearer " + token, `{"tenant_store_id":"` + tenant + `","mailbox_store_ids":[]}`, http.StatusBadRequest},
		"a path":        {http.MethodPost, "Bearer " + token, `{"tenant_store_id":"../` + tenant + `","mailbox_store_ids":["` + mailOne + `"]}`, http.StatusBadRequest},
		"unknown field": {http.MethodPost, "Bearer " + token, `{"tenant_store_id":"` + tenant + `","mailbox_store_ids":["` + mailOne + `"],"x":1}`, http.StatusBadRequest},
		"two values":    {http.MethodPost, "Bearer " + token, good + good, http.StatusBadRequest},
		"too many":      {http.MethodPost, "Bearer " + token, `{"tenant_store_id":"` + tenant + `","mailbox_store_ids":[` + strings.Repeat(`"`+mailOne+`",`, MaxMailboxes) + `"` + mailOne + `"]}`, http.StatusBadRequest},
	} {
		if code, body := call(t, h, c.method, c.auth, c.body); code != c.want {
			t.Errorf("%s: %d %s", name, code, body)
		}
	}
	if len(st.asked) != 0 {
		t.Fatalf("the store was asked for a refused call: %+v", st.asked)
	}
	if code, _ := call(t, Handler(nil, token, quiet()), http.MethodPost, "Bearer "+token, good); code != http.StatusServiceUnavailable {
		t.Fatalf("without a store: %d", code)
	}
	if code, _ := call(t, Handler(st, "", quiet()), http.MethodPost, "Bearer ", good); code != http.StatusUnauthorized {
		t.Fatalf("an empty token let a call in: %d", code)
	}
}

func FuzzDecode(f *testing.F) {
	f.Add(`{"tenant_store_id":"` + tenant + `","mailbox_store_ids":["` + mailOne + `"]}`)
	f.Add(`{"tenant_store_id":"","mailbox_store_ids":null}`)
	f.Fuzz(func(t *testing.T, body string) {
		req, err := Decode(strings.NewReader(body))
		if err != nil {
			return
		}
		if len(req.Mailboxes) == 0 || len(req.Mailboxes) > MaxMailboxes {
			t.Fatalf("%d mailboxes taken", len(req.Mailboxes))
		}
		for _, id := range req.Mailboxes {
			if !(store.Mailbox{Tenant: req.Tenant, ID: id}).Valid() {
				t.Fatalf("not valid ids taken: %q %q", req.Tenant, id)
			}
		}
	})
}
