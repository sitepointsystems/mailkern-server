// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/ext"
)

// #1427 S2: an extension's paths are served on this listener next to JMAP's, all of a call's or none; the
// listener's own paths and another mount's stay theirs.
func TestMount(t *testing.T) {
	srv, err := New(DefaultConfig(), &fakeAuth{}, nil, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	answer := func(text string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, text) })
	}
	if err := srv.Mount(Mount{Path: "/sample/", Handler: answer("tree")}, Mount{Path: "/single", Handler: answer("single")}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/jmap/", "/jmap/session", "/.well-known/jmap", "/push/apns/devices",
		"/sample/x", "/Sample/", "/single/"} {
		if err := srv.Mount(Mount{Path: path, Handler: answer("x")}); !errors.Is(err, ErrReservedPath) {
			t.Errorf("%s: %v", path, err)
		}
	}
	// a call with one path that cannot be mounted mounts none of its paths
	if err := srv.Mount(Mount{Path: "/fresh/", Handler: answer("fresh")}, Mount{Path: "/jmap/x", Handler: answer("x")}); err == nil {
		t.Fatal("a call with a reserved path was taken")
	}
	if err := srv.Mount(Mount{Path: "/", Handler: answer("x")}); !errors.Is(err, ext.ErrInvalid) {
		t.Errorf("the root: %v", err)
	}
	if err := srv.Mount(Mount{Path: "/twice/", Handler: answer("x")}, Mount{Path: "/twice/a", Handler: answer("x")}); !errors.Is(err, ErrReservedPath) {
		t.Errorf("two paths of one call that overlap: %v", err)
	}
	hs := httptest.NewServer(srv.Handler())
	defer hs.Close()
	for path, want := range map[string]string{"/sample/": "tree", "/sample/a/b": "tree", "/single": "single"} {
		resp, err := http.Get(hs.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || string(body) != want {
			t.Errorf("%s: %d %q", path, resp.StatusCode, body)
		}
	}
	for _, path := range []string{"/fresh/", "/twice/", "/single/x"} {
		resp, err := http.Get(hs.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 404 {
			t.Errorf("%s: %d", path, resp.StatusCode)
		}
	}
}
