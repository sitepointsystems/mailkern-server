// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package linked

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The removal of a linked account's copy (#1033), as the control plane asks for it: the person's choice is carried
// out, the account is gone from the session at once, the other server keeps its mail, and no other mailbox is touched.

func askRemoval(p *Puller, body string) *httptest.ResponseRecorder {
	h := RemovalHandler(http.NotFoundHandler(), p, "token", quiet())
	r := httptest.NewRequest(http.MethodPost, RemovePath, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer token")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func removalBody(id string, owner, box store.Mailbox, keep string) string {
	return `{"id":"` + id + `","tenant_store_id":"` + owner.Tenant + `","mailbox_store_id":"` + owner.ID + `","store_id":"` + box.ID + `","keep_mail":` + keep + `}`
}

func TestRemovingAnAccountKeepsOrDeletesItsCopy(t *testing.T) {
	t.Parallel()
	for _, keep := range []string{"true", "false"} {
		t.Run("keep_mail "+keep, func(t *testing.T) {
			here, there, p, _ := linkedPair(t, "copied one", "copied two")
			var told []store.Mailbox
			p.mu.Lock()
			p.Changed = func(mb store.Mailbox) { told = append(told, mb) }
			p.mu.Unlock()
			own := side{t, here.st, ownerMB}
			w := askRemoval(p, removalBody(linkedID, ownerMB, linkedMB, keep))
			if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"removed"`) {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			if got := p.Of(ownerMB); len(got) != 0 {
				t.Errorf("still served: %v", got)
			}
			if len(told) != 1 || told[0] != ownerMB {
				t.Errorf("the session was told %v", told)
			}
			if _, ok := p.Quota(linkedMB); ok {
				t.Error("its quota is still there")
			}
			if _, err := here.st.Open(linkedMB); !errors.Is(err, store.ErrGone) {
				t.Errorf("the copy: %v", err)
			}
			for _, s := range []string{"copied one", "copied two"} {
				if kept := own.in(user+"/Inbox", s); kept != (keep == "true") {
					t.Errorf("%q in the own mailbox: %v", s, own.all()[s])
				}
			}
			// listed still (its row goes after this): not served or pulled again, and nothing changed there
			p.Refresh(context.Background())
			settled()
			if len(p.Of(ownerMB)) != 0 || !there.in("Inbox", "copied one") || !there.in("Inbox", "copied two") {
				t.Errorf("served again %v, there %v", p.Of(ownerMB), there.all())
			}
			// asked again, since the row could not be removed: done already
			if w := askRemoval(p, removalBody(linkedID, ownerMB, linkedMB, keep)); w.Code != http.StatusOK {
				t.Errorf("a second time: %d %s", w.Code, w.Body)
			}
		})
	}
}

func TestARemovalNamesTheAccountsOwnCopyOnly(t *testing.T) {
	t.Parallel()
	here, _, p, _ := linkedPair(t, "copied one")
	another := store.Mailbox{Tenant: mb.Tenant, ID: "99999999-9999-4999-8999-999999999999"}
	if _, err := here.st.Open(another); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		body string
		code int
	}{
		"an unknown account":       {removalBody("lnk_01J00000000000000000000009", ownerMB, linkedMB, "false"), http.StatusNotFound},
		"another mailbox's store":  {removalBody(linkedID, ownerMB, another, "false"), http.StatusConflict},
		"another owner":            {removalBody(linkedID, another, linkedMB, "true"), http.StatusConflict},
		"the own mailbox itself":   {removalBody(linkedID, ownerMB, ownerMB, "false"), http.StatusUnprocessableEntity},
		"without the choice":       {removalBody(linkedID, ownerMB, linkedMB, "null"), http.StatusUnprocessableEntity},
		"something that is not it": {`[]`, http.StatusUnprocessableEntity},
	} {
		if w := askRemoval(p, c.body); w.Code != c.code {
			t.Errorf("%s: %d %s, want %d", name, w.Code, w.Body, c.code)
		}
	}
	r := httptest.NewRequest(http.MethodPost, RemovePath, strings.NewReader(removalBody(linkedID, ownerMB, linkedMB, "false")))
	w := httptest.NewRecorder()
	RemovalHandler(http.NotFoundHandler(), p, "token", quiet()).ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Errorf("without the token: %d", w.Code)
	}
	if !here.in("Inbox", "copied one") || len(p.Of(ownerMB)) != 1 {
		t.Error("a refused removal changed the account")
	}
	if _, err := here.st.Open(another); err != nil {
		t.Errorf("another mailbox: %v", err)
	}
}

type full struct{ p *Puller }

func (f full) Quota(box store.Mailbox) store.Quota {
	if box == ownerMB {
		return store.Quota{Bytes: 1}
	}
	q, _ := f.p.Quota(box)
	return q
}

func TestARemovalWithoutRoomChangesNothingAndThePullGoesOn(t *testing.T) {
	t.Parallel()
	here, there, p, _ := linkedPair(t, "copied one")
	here.st.SetQuotas(full{p})
	w := askRemoval(p, removalBody(linkedID, ownerMB, linkedMB, "true"))
	if w.Code != http.StatusInsufficientStorage || !strings.Contains(w.Body.String(), "over_quota") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	p.Refresh(context.Background())
	here.flag("copied one", store.FlagSeen, 0)
	eventually(t, "the sync goes on", func() bool { return there.flags("copied one") == store.FlagSeen })
}

type heldBox struct{ box store.Mailbox }

func (h heldBox) Held(mb store.Mailbox) bool { return mb == h.box }

func TestACopyIsOnHoldWithItsOwner(t *testing.T) {
	t.Parallel()
	_, _, p, _ := linkedPair(t, "copied one")
	h := Holds{Pull: p, Others: heldBox{ownerMB}}
	if !h.Held(linkedMB) || !h.Held(ownerMB) || h.Held(mb) {
		t.Error("the copy is on hold with its owner, and no other")
	}
	if fresh := newPuller(t, &fakeControl{}, p.st, p.IMAP); !(Holds{Pull: fresh, Others: heldBox{}}).Held(mb) {
		t.Error("before the accounts are known, a mailbox is on hold")
	}
}
