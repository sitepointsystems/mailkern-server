// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package controlplane

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/retention"
)

func retentionServer(t *testing.T, status int, body string) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token || r.Method != http.MethodGet ||
			r.URL.Path != "/internal/v1/stores/"+storeOne.Tenant+"/retention" {
			w.WriteHeader(http.StatusTeapot)
			return
		}
		ct := "application/json"
		if status != http.StatusOK {
			ct = "application/problem+json"
		}
		w.Header().Set("Content-Type", ct)
		w.WriteHeader(status)
		io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	c, err := New(Config{BaseURL: srv.URL, Token: token})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// The example answer (the PHP contract test checks it too) is the tenant's policy and its held mailboxes; an
// unknown store is no tenant; anything else is an error.
func TestRetention(t *testing.T) {
	c := retentionServer(t, http.StatusOK, string(fixture(t, "retention.json")))
	var src retention.Source = RetentionSource{c}
	p, found, err := src.Policy(ctx, storeOne.Tenant)
	if err != nil || !found {
		t.Fatalf("%v %v", found, err)
	}
	if p.TrashDays != 30 || p.JunkDays != 30 || p.MailDays != 0 || p.Hold || !p.Holds(storeTeam.ID) || p.Holds(storeOne.ID) {
		t.Fatalf("%+v", p)
	}

	c = retentionServer(t, http.StatusNotFound, `{"type":"x","title":"x","status":404,"code":"unknown_store"}`)
	if _, found, err := c.Retention(ctx, storeOne.Tenant); err != nil || found {
		t.Fatalf("unknown store: %v %v", found, err)
	}
	c = retentionServer(t, http.StatusNotFound, `{"type":"x","title":"x","status":404,"code":"something_else"}`)
	if _, _, err := c.Retention(ctx, storeOne.Tenant); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("another 404: %v", err)
	}
	c = retentionServer(t, http.StatusBadGateway, `down`)
	if _, _, err := c.Retention(ctx, storeOne.Tenant); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("502: %v", err)
	}
	if _, _, err := c.Retention(ctx, "../x"); err == nil {
		t.Fatal("a bad store id was asked for")
	}
}

// Every answer out of its form is refused.
func TestDecodeRetentionRefuses(t *testing.T) {
	good := `{"tenant_id":"tnt_01KBQ8ZJ2M4V7T0E9XW5Y3N6RA","trash_days":30,"junk_days":30,"mail_days":0,"hold":false,"held_mailboxes":[]}`
	if _, err := DecodeRetention([]byte(good)); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"no tenant":        strings.Replace(good, `"tnt_01KBQ8ZJ2M4V7T0E9XW5Y3N6RA"`, `"x"`, 1),
		"no trash days":    strings.Replace(good, `"trash_days":30,`, ``, 1),
		"null hold":        strings.Replace(good, `"hold":false`, `"hold":null`, 1),
		"null list":        strings.Replace(good, `"held_mailboxes":[]`, `"held_mailboxes":null`, 1),
		"negative days":    strings.Replace(good, `"mail_days":0`, `"mail_days":-1`, 1),
		"too many days":    strings.Replace(good, `"junk_days":30`, `"junk_days":36501`, 1),
		"a bad mailbox":    strings.Replace(good, `[]`, `["../../x"]`, 1),
		"a mailbox twice":  strings.Replace(good, `[]`, `["cccccccc-cccc-4ccc-8ccc-cccccccccccc","cccccccc-cccc-4ccc-8ccc-cccccccccccc"]`, 1),
		"an unknown field": strings.Replace(good, `{`, `{"extra":1,`, 1),
		"data after":       good + `{}`,
		"not json":         `<html>`,
	} {
		if _, err := DecodeRetention([]byte(body)); !errors.Is(err, ErrUnavailable) {
			t.Errorf("%s: %v", name, err)
		}
	}
	many := make([]string, retention.MaxHeldMailboxes+1)
	for i := range many {
		many[i] = fmt.Sprintf(`"00000000-0000-4000-8000-%012d"`, i)
	}
	body := strings.Replace(good, `[]`, `[`+strings.Join(many, ",")+`]`, 1)
	if _, err := DecodeRetention([]byte(body)); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("too many held mailboxes: %v", err)
	}
	if _, err := DecodeRetention([]byte(strings.Replace(good, `[]`, `[`+strings.Join(many[1:], ",")+`]`, 1))); err != nil {
		t.Fatalf("the most held mailboxes: %v", err)
	}
}

// FuzzDecodeRetention: no answer makes the decoder panic, and what it takes is within the limits.
func FuzzDecodeRetention(f *testing.F) {
	f.Add([]byte(`{"tenant_id":"tnt_01KBQ8ZJ2M4V7T0E9XW5Y3N6RA","trash_days":30,"junk_days":30,"mail_days":0,"hold":false,"held_mailboxes":[]}`))
	f.Add([]byte(`{"tenant_id":"tnt_01KBQ8ZJ2M4V7T0E9XW5Y3N6RA","trash_days":1,"junk_days":0,"mail_days":36500,"hold":true,"held_mailboxes":["cccccccc-cccc-4ccc-8ccc-cccccccccccc"]}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		p, err := DecodeRetention(data)
		if err == nil && !p.Valid() {
			t.Fatalf("an answer out of its limits was taken: %+v", p)
		}
	})
}
