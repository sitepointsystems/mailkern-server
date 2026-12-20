// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package erasure

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The internal erase call (#1570): only with the token; only for a store id the control plane no longer knows;
// nothing begun when it cannot say; a hold refuses; once begun it ends, and a second call changes nothing.

const (
	token = "service-token-for-tests"
	eraA  = "era_01JFZ8Q4X6V3M2N8B5C7D9E1F0"
	eraB  = "era_01JFZ8Q4X6V3M2N8B5C7D9E1F1"
)

var (
	boxA   = store.Mailbox{Tenant: "11111111-1111-4111-8111-111111111111", ID: "33333333-3333-4333-8333-333333333333"}
	boxB   = store.Mailbox{Tenant: boxA.Tenant, ID: "44444444-4444-4444-8444-444444444444"}
	boxC   = store.Mailbox{Tenant: "55555555-5555-4555-8555-555555555555", ID: "66666666-6666-4666-8666-666666666666"}
	silent = slog.New(slog.DiscardHandler)
)

// control is a fake control plane: the store ids it knows, and whether it answers at all.
type control struct {
	mu    sync.Mutex
	known map[string]bool // "tenant" or "tenant/mailbox"
	away  bool
	asked int
}

func (c *control) StoreIDKnown(_ context.Context, tenant, mailbox string) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.asked++
	if c.away {
		return false, errors.New("control plane away")
	}
	key := tenant
	if mailbox != "" {
		key += "/" + mailbox
	}
	return c.known[key], nil
}

type heldBoxes map[store.Mailbox]bool

func (h heldBoxes) Held(mb store.Mailbox) bool { return h[mb] }

func newStore(t *testing.T) (*store.Store, string) {
	t.Helper()
	root := t.TempDir()
	st, err := store.New(root, silent)
	if err != nil {
		t.Fatal(err)
	}
	for _, mb := range []store.Mailbox{boxA, boxB, boxC} {
		h, err := st.Open(mb)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.Append(h.Inbox(), strings.NewReader("Subject: x\r\n\r\nx\r\n"), time.Now(), 0, nil); err != nil {
			t.Fatal(err)
		}
	}
	return st, root
}

// left are the paths under root with id in them, but the tombstones.
func left(t *testing.T, root, id string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(root, func(p string, _ fs.DirEntry, err error) error {
		if strings.Contains(p, id) && !strings.Contains(p, string(filepath.Separator)+"erased") {
			out = append(out, p)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func call(t *testing.T, h http.Handler, method, path, auth, body string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if auth != "" {
		req.Header.Set("Authorization", "Bearer "+auth)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func body(id string, mb store.Mailbox) string {
	m := map[string]any{"id": id, "tenant_store_id": mb.Tenant, "mailbox_store_id": nil}
	if mb.ID != "" {
		m["mailbox_store_id"] = mb.ID
	}
	data, _ := json.Marshal(m)
	return string(data)
}

func TestTheCallErasesAMailboxTheControlPlaneNoLongerKnows(t *testing.T) {
	st, root := newStore(t)
	cp := &control{known: map[string]bool{boxA.Tenant: true}}
	e := New(st, cp, silent)
	h := Handler(e, token, silent)
	code, out := call(t, h, http.MethodPost, Path, token, body(eraA, boxA))
	if code != http.StatusOK || out["state"] != "erased" {
		t.Fatalf("%d %v", code, out)
	}
	counts, _ := out["counts"].(map[string]any)
	if counts["messages"] != float64(1) || counts["folders"] == float64(0) {
		t.Errorf("counts %v", counts)
	}
	if l := left(t, root, boxA.ID); len(l) != 0 {
		t.Errorf("left: %v", l)
	}
	if _, err := st.Open(boxB); err != nil {
		t.Errorf("the neighbour: %v", err)
	}
	// the status, and the same call again: erased, nothing changes, the control plane is not asked again
	asked := cp.asked
	for _, c := range []struct{ method, path, body string }{{http.MethodGet, Path + "/" + eraA, ""}, {http.MethodPost, Path, body(eraA, boxA)}} {
		if code, out := call(t, h, c.method, c.path, token, c.body); code != http.StatusOK || out["state"] != "erased" {
			t.Errorf("%s: %d %v", c.method, code, out)
		}
	}
	if cp.asked != asked {
		t.Error("asked again for an erased mailbox")
	}
	if code, _ := call(t, h, http.MethodGet, Path+"/"+eraB, token, ""); code != http.StatusNotFound {
		t.Errorf("an unknown erasure: %d", code)
	}
}

func TestTheCallRefusesWithoutTheTokenOrOutOfItsForm(t *testing.T) {
	st, root := newStore(t)
	e := New(st, &control{}, silent)
	h := Handler(e, token, silent)
	before := len(left(t, root, boxA.ID))
	for _, auth := range []string{"", "wrong"} {
		if code, _ := call(t, h, http.MethodPost, Path, auth, body(eraA, boxA)); code != http.StatusUnauthorized {
			t.Errorf("token %q: %d", auth, code)
		}
	}
	if code, _ := call(t, Handler(e, "", silent), http.MethodPost, Path, "", body(eraA, boxA)); code != http.StatusUnauthorized {
		t.Errorf("no token set: %d", code)
	}
	for _, b := range []string{"", "{}", `{"id":"era_x","tenant_store_id":"` + boxA.Tenant + `"}`,
		`{"id":"` + eraA + `","tenant_store_id":"../x"}`, `{"id":"` + eraA + `","tenant_store_id":"` + boxA.Tenant + `","mailbox_store_id":""}`,
		`{"id":"` + eraA + `","tenant_store_id":"` + boxA.Tenant + `","extra":1}`, body(eraA, boxA) + "{}", strings.Repeat(" ", 2000) + body(eraA, boxA)} {
		if code, _ := call(t, h, http.MethodPost, Path, token, b); code != http.StatusUnprocessableEntity && code != http.StatusRequestEntityTooLarge {
			t.Errorf("%q: %d", b, code)
		}
	}
	if code, _ := call(t, h, http.MethodGet, Path, token, ""); code != http.StatusMethodNotAllowed {
		t.Errorf("GET of the list: %d", code)
	}
	if code, _ := call(t, h, http.MethodDelete, Path+"/"+eraA, token, ""); code != http.StatusMethodNotAllowed {
		t.Errorf("DELETE: %d", code)
	}
	if code, _ := call(t, Handler(nil, token, silent), http.MethodPost, Path, token, body(eraA, boxA)); code != http.StatusServiceUnavailable {
		t.Errorf("no store: %d", code)
	}
	if len(left(t, root, boxA.ID)) != before {
		t.Error("something changed")
	}
}

func TestAStoreIDTheControlPlaneKnowsOrCannotSayIsNotErased(t *testing.T) {
	st, root := newStore(t)
	cp := &control{known: map[string]bool{boxA.Tenant + "/" + boxA.ID: true, boxC.Tenant: true}}
	h := Handler(New(st, cp, silent), token, silent)
	before := len(left(t, root, boxA.Tenant))
	for _, mb := range []store.Mailbox{boxA, {Tenant: boxC.Tenant}} {
		if code, out := call(t, h, http.MethodPost, Path, token, body(eraA, mb)); code != http.StatusConflict || out["code"] != "still_known" {
			t.Errorf("%v: %d %v", mb, code, out)
		}
	}
	cp.away = true
	if code, _ := call(t, h, http.MethodPost, Path, token, body(eraA, boxB)); code != http.StatusServiceUnavailable {
		t.Errorf("away: %d", code)
	}
	if code, _ := call(t, Handler(New(st, nil, silent), token, silent), http.MethodPost, Path, token, body(eraA, boxB)); code != http.StatusServiceUnavailable {
		t.Errorf("no control plane: %d", code)
	}
	if len(left(t, root, boxA.Tenant)) != before {
		t.Error("files changed")
	}
	for _, mb := range []store.Mailbox{boxA, boxB, boxC} {
		if _, err := st.Open(mb); err != nil || st.IsErased(mb) {
			t.Errorf("%v closed: %v", mb, err)
		}
	}
}

func TestAHoldRefusesTheErasure(t *testing.T) {
	st, root := newStore(t)
	st.SetHolds(heldBoxes{boxB: true})
	h := Handler(New(st, &control{}, silent), token, silent)
	before := len(left(t, root, boxA.Tenant))
	for _, mb := range []store.Mailbox{boxB, {Tenant: boxB.Tenant}} {
		if code, out := call(t, h, http.MethodPost, Path, token, body(eraA, mb)); code != http.StatusConflict || out["code"] != "on_hold" {
			t.Errorf("%v: %d %v", mb, code, out)
		}
	}
	if len(left(t, root, boxA.Tenant)) != before {
		t.Error("files changed")
	}
}

func TestATenantIsErasedAndAnotherIdForItIsAMismatch(t *testing.T) {
	st, root := newStore(t)
	e := New(st, &control{}, silent)
	h := Handler(e, token, silent)
	if code, out := call(t, h, http.MethodPost, Path, token, body(eraA, store.Mailbox{Tenant: boxA.Tenant})); code != http.StatusOK || out["state"] != "erased" {
		t.Fatalf("%d %v", code, out)
	}
	if l := left(t, root, boxA.Tenant); len(l) != 0 {
		t.Errorf("left: %v", l)
	}
	if _, err := st.Open(boxC); err != nil {
		t.Errorf("another tenant: %v", err)
	}
	// erased under eraA: asked under another id it is erased all the same
	if code, out := call(t, h, http.MethodPost, Path, token, body(eraB, store.Mailbox{Tenant: boxA.Tenant})); code != http.StatusOK || out["state"] != "erased" {
		t.Errorf("%d %v", code, out)
	}
	// begun under one id and not done: another id is a mismatch
	st.SetHolds(heldBoxes{})
	if err := st.BeginRemoval(boxC, store.Removal{Erase: true, Erasure: eraA}); err != nil {
		t.Fatal(err)
	}
	if code, out := call(t, h, http.MethodPost, Path, token, body(eraB, boxC)); code != http.StatusConflict || out["code"] != "mismatch" {
		t.Errorf("%d %v", code, out)
	}
}

// One stopped by a hold set after it began answers erasing, and goes on by itself after a restart once lifted.
func TestAnErasureCutShortGoesOnAfterAStart(t *testing.T) {
	st, root := newStore(t)
	held := heldBoxes{}
	st.SetHolds(held)
	if err := st.BeginRemoval(boxA, store.Removal{Erase: true, Erasure: eraA}); err != nil {
		t.Fatal(err)
	}
	held[boxA] = true
	ctx, cancel := context.WithCancel(context.Background())
	e := New(st, &control{}, silent)
	e.wait = 50 * time.Millisecond
	e.Start(ctx)
	if a, err := e.Status(eraA); err != nil || a.State != "erasing" {
		t.Fatalf("%v %v", a, err)
	}
	cancel()
	e.Wait()
	// a restart, the hold lifted
	again, err := store.New(root, silent)
	if err != nil {
		t.Fatal(err)
	}
	e2 := New(again, &control{}, silent)
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	e2.Start(ctx2)
	deadline := time.Now().Add(10 * time.Second)
	for {
		if a, _ := e2.Status(eraA); a.State == "erased" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("not erased after the start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if l := left(t, root, boxA.ID); len(l) != 0 {
		t.Errorf("left: %v", l)
	}
	cancel2()
	e2.Wait()
}

func TestNewErasureIDIsInItsForm(t *testing.T) {
	seen := map[string]bool{}
	for range 200 {
		id := NewErasureID(time.Now())
		if !store.ValidErasureID(id) || seen[id] {
			t.Fatalf("%q", id)
		}
		seen[id] = true
	}
	if a, b := NewErasureID(time.UnixMilli(1)), NewErasureID(time.UnixMilli(2)); a[:14] >= b[:14] {
		t.Errorf("not in time order: %s %s", a, b)
	}
}

func FuzzDecodeErasure(f *testing.F) {
	f.Add([]byte(body(eraA, boxA)))
	f.Add([]byte(body(eraA, store.Mailbox{Tenant: boxA.Tenant})))
	f.Add([]byte(`{"id":null}`))
	f.Add([]byte(`[]`))
	f.Fuzz(func(t *testing.T, data []byte) {
		r, err := DecodeErasure(data)
		if err != nil {
			return
		}
		if !validRequest(r) {
			t.Fatalf("decoded out of form: %+v", r)
		}
		if !bytes.Contains(data, []byte(r.ID)) || !bytes.Contains(data, []byte(r.Tenant)) {
			t.Fatalf("not from the input: %+v", r)
		}
	})
}
