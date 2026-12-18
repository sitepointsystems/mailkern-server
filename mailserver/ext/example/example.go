// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

// Package example is an example extension of the mail server (package ext, #1427 S2): the smallest one that uses
// each kind of thing an extension does, built and tested with the core so the API is exercised without any private
// code. It is not in mk-mail's binary; a distribution that wants it registers it:
//
//	func init() { ext.Register(example.New()) }
//
// It declares the protocol "example" and mounts /example/ on the JMAP listener:
//
//	GET /example/hello    "Hello from the example extension." and the greeting MK_EXT_EXAMPLE_GREETING sets
//	GET /example/whoami   with HTTP Basic: the address of the mailbox whose login has the protocol "example"
//
// and one internal call, behind the service token:
//
//	POST /internal/v1/ext/example/note   {"tenant", "mailbox", "text"?}: writes text, when given, into the mailbox's
//	                                     setting "note" of the extension's namespace, and answers what it holds
package example

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"strings"

	"github.com/sitepointsystems/mailkern-server/mailserver/ext"
)

// Name is the extension's name, and Protocol its protocol's.
const (
	Name     = "example"
	Protocol = "example"
	Path     = "/example/"
	Call     = "note"
)

// Extension is the example extension.
type Extension struct {
	host ext.Host
	// api is the API version the manifest says it was built for: ext.API, unless a test says otherwise.
	api ext.APIVersion
}

// New returns the extension, built for this API (ext.API).
func New() *Extension { return &Extension{api: ext.API} }

// BuiltFor returns the extension with a manifest that says it was built for v: how a test shows the core's refusal
// of another major version.
func BuiltFor(v ext.APIVersion) *Extension { return &Extension{api: v} }

func (e *Extension) Manifest() ext.Manifest {
	return ext.Manifest{
		Name: Name, Version: "1.0.0", API: e.api,
		Protocols: []ext.Protocol{{Name: Protocol, Label: "Example protocol", Statement: "An example extension's protocol; it serves nothing of the mailbox but its address."}},
		Paths:     []string{Path},
		Internal:  []string{Call},
	}
}

func (e *Extension) Start(_ context.Context, host ext.Host) error {
	e.host = host
	mux := http.NewServeMux()
	mux.HandleFunc("GET /example/hello", e.hello)
	mux.HandleFunc("GET /example/whoami", e.whoami)
	mux.HandleFunc("/example/", http.NotFound)
	// a part that is off is no reason not to start: the rest is still served
	if err := host.MountHTTP(Path, mux); err != nil && !errors.Is(err, ext.ErrUnavailable) {
		return err
	}
	if err := host.MountInternal(http.HandlerFunc(e.note)); err != nil && !errors.Is(err, ext.ErrUnavailable) {
		return err
	}
	host.Logger().Info("the example extension started", "greeting_set", host.Env("GREETING") != "")
	return nil
}

func (e *Extension) Stop(context.Context) error { return nil }

func (e *Extension) hello(w http.ResponseWriter, _ *http.Request) {
	text := "Hello from the example extension."
	if g := e.host.Env("GREETING"); g != "" {
		text += " " + g
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = io.WriteString(w, text+"\n")
}

func (e *Extension) whoami(w http.ResponseWriter, r *http.Request) {
	user, pass, ok := r.BasicAuth()
	if !ok {
		w.Header().Set("WWW-Authenticate", `Basic realm="example"`)
		http.Error(w, "a login is needed", http.StatusUnauthorized)
		return
	}
	logins, err := e.host.Logins(Protocol)
	if err != nil {
		http.Error(w, "logins cannot be checked", http.StatusServiceUnavailable)
		return
	}
	remote, _ := netip.ParseAddrPort(r.RemoteAddr)
	acc, err := logins.Check(r.Context(), user, pass, remote.Addr())
	switch {
	case errors.Is(err, ext.ErrBadLogin):
		w.Header().Set("WWW-Authenticate", `Basic realm="example"`)
		http.Error(w, "the address or the password is wrong", http.StatusUnauthorized)
	case errors.Is(err, ext.ErrNotOn):
		http.NotFound(w, r)
	case errors.Is(err, ext.ErrRefused):
		http.Error(w, "the mailbox may not log in now", http.StatusForbidden)
	case err != nil:
		http.Error(w, "logins cannot be checked now", http.StatusServiceUnavailable)
	default:
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, acc.Address+"\n")
	}
}

// noteRequest is the internal call's body.
type noteRequest struct {
	Tenant  string  `json:"tenant"`
	Mailbox string  `json:"mailbox"`
	Text    *string `json:"text"`
}

// maxNote is the longest note.
const maxNote = 1000

func (e *Extension) note(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != "/internal/v1/ext/"+Name+"/"+Call {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found"})
		return
	}
	var req noteRequest
	dec := json.NewDecoder(io.LimitReader(r.Body, 8<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || req.Text != nil && (len(*req.Text) > maxNote || strings.ContainsRune(*req.Text, 0)) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}
	s, err := e.host.Settings(ext.Mailbox{Tenant: req.Tenant, ID: req.Mailbox}, Call)
	if err != nil {
		settingError(w, err)
		return
	}
	if req.Text != nil {
		data, _ := json.Marshal(map[string]string{"text": *req.Text})
		if err := s.Write(data); err != nil {
			settingError(w, err)
			return
		}
	}
	data, err := s.Read()
	if errors.Is(err, ext.ErrNoSetting) {
		writeJSON(w, http.StatusOK, map[string]any{"text": nil})
		return
	}
	if err != nil {
		settingError(w, err)
		return
	}
	var stored struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(data, &stored); err != nil {
		settingError(w, fmt.Errorf("the stored note: %w", err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"text": stored.Text})
}

func settingError(w http.ResponseWriter, err error) {
	if errors.Is(err, ext.ErrInvalid) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}
	writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "unavailable"})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
