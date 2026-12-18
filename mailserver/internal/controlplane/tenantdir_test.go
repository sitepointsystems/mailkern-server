// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package controlplane

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

const dirTenant = "tnt_01KBQ8ZJ2M4V7T0E9XW5Y3N6RA"

// TestTenantDirectory: the client asks for the named tenant only, sends the query lower-cased, keeps the limit within
// bounds, reads the example answer the PHP contract test checks too, and takes a 404 as nobody.
func TestTenantDirectory(t *testing.T) {
	answer := fixture(t, "directory.json")
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		asked = append(asked, r.URL.RequestURI())
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/internal/v1/tenants/"+dirTenant+"/directory" {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"type":"x","title":"x","status":404,"code":"not_found"}`))
			return
		}
		w.Write(answer)
	}))
	defer srv.Close()
	c, err := New(Config{BaseURL: srv.URL, Token: token})
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.Directory(ctx, dirTenant, "  One & Two ", 500)
	if err != nil {
		t.Fatal(err)
	}
	want := []DirectoryEntry{
		{Address: "one@mail.example.com", Aliases: []string{"hello@mail.example.com"}},
		{Address: "two@mail.example.com", Aliases: []string{}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v", got)
	}
	if asked[0] != "/internal/v1/tenants/"+dirTenant+"/directory?q=one+%26+two&limit=100" {
		t.Fatal(asked[0])
	}
	if got, err := c.Directory(ctx, "tnt_01KBQ8ZJ2M4V7T0E9XW5Y3N6RB", "one", 0); err != nil || got != nil {
		t.Fatalf("%v %v", got, err)
	}
	if !strings.HasSuffix(asked[1], "&limit=1") {
		t.Fatal(asked[1])
	}
	// searches the client refuses before asking
	for _, tc := range []struct{ tenant, q string }{
		{"../x", "one"}, {"mbx_01KBQ8ZJ2M4V7T0E9XW5Y3N6RA", "one"}, {dirTenant, " "}, {dirTenant, "a\x00b"},
		{dirTenant, strings.Repeat("a", MaxDirectoryQuery+1)}, {dirTenant, "\xff"},
	} {
		if _, err := c.Directory(ctx, tc.tenant, tc.q, 10); err == nil {
			t.Fatalf("%q %q asked", tc.tenant, tc.q)
		}
	}
	if len(asked) != 2 {
		t.Fatalf("%d calls", len(asked))
	}
}

func TestDecodeDirectoryRefuses(t *testing.T) {
	for _, body := range []string{
		`{}`,
		`{"entries":null}`,
		`{"entries":[{"address":"One@mail.example.com","aliases":[]}]}`,
		`{"entries":[{"address":"nobody","aliases":[]}]}`,
		`{"entries":[{"address":"one@mail.example.com"}],"x":1}`,
		`{"entries":[{"address":"one@mail.example.com","aliases":["bad"]}]}`,
		`{"entries":[{"address":"one@mail.example.com","aliases":[],"extra":true}]}`,
		`{"entries":[` + strings.TrimSuffix(strings.Repeat(`{"address":"a@mail.example.com","aliases":[]},`, MaxDirectoryEntries+1), ",") + `]}`,
	} {
		if _, err := DecodeDirectory([]byte(body)); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("%s: %v", body, err)
		}
	}
	if got, err := DecodeDirectory([]byte(`{"entries":[]}`)); err != nil || len(got) != 0 {
		t.Fatalf("%v %v", got, err)
	}
}
