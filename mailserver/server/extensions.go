// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/ext"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/acl"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/caldav"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/carddav"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/controlplane"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/exthost"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/jmapd"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/smtpd"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The extensions (package ext, #1427 S2): the registry's check of each manifest, the Host over today's packages, and
// the internal calls /internal/v1/extensions and /internal/v1/ext/<name>/.

// extInternalPrefix is where an extension's internal calls are, followed by its name and the call.
const (
	extInternalPrefix = "/internal/v1/ext/"
	extListPath       = "/internal/v1/extensions"
	extStopTimeout    = 10 * time.Second
)

// extParts is what the core lends the extensions: each nil when that part is off.
type extParts struct {
	getenv   func(string) string
	log      *slog.Logger
	jmap     *jmapd.Server        // the JMAP listener's server, for MountHTTP
	internal bool                 // whether the internal API is served (with the control plane)
	store    *store.Store         // the mailbox settings
	client   *controlplane.Client // the logins and the tenant directory
	submit   *smtpd.Server        // the submission path
	sharing  *acl.Service         // sending as another mailbox
	cal      *caldav.Server       // the calendars and to-dos (API 1.1); nil without the CalDAV listener
	cards    *carddav.Direct      // the address books (API 1.1); nil without the CalDAV listener
	secret   string               // the service token, which the extensions' keys come from; never logged
}

// startedExt is an extension that started: its manifest and its internal handler (nil: none).
type startedExt struct {
	e        ext.Extension
	m        ext.Manifest
	internal http.Handler
}

// extensions are the started extensions, in the order they started.
type extensions struct {
	started []*startedExt
	log     *slog.Logger
}

// startExtensions checks and starts each extension. One that is not valid, is built for another major version of the
// API, repeats a name, a protocol or a path of one before it, or does not start is refused with a log line, and the
// daemon goes on without it: nothing it mounted is served.
func startExtensions(ctx context.Context, list []ext.Extension, p extParts) *extensions {
	out := &extensions{log: p.log}
	names, protocols := map[string]bool{}, map[string]string{}
	var paths []string
	for _, e := range list {
		m := e.Manifest()
		refuse := func(err error) {
			p.log.Error("an extension is refused and not started", "extension", m.Name, "version", m.Version, "built_for_api", m.API.String(), "api", ext.API.String(), "error", err.Error())
		}
		if err := ext.CheckManifest(m); err != nil {
			refuse(err)
			continue
		}
		if err := ext.Compatible(m.API); err != nil {
			refuse(err)
			continue
		}
		if names[m.Name] {
			refuse(ext.ErrDuplicate)
			continue
		}
		if err := clashes(m, protocols, paths); err != nil {
			refuse(err)
			continue
		}
		if m.API.Minor > ext.API.Minor {
			p.log.Warn("an extension is built for a newer minor version of the API than this core serves", "extension", m.Name, "built_for_api", m.API.String(), "api", ext.API.String())
		}
		h := &extHost{m: m, p: p, log: p.log.With("extension", m.Name)}
		h.starting.Store(true)
		err := e.Start(ctx, h)
		h.starting.Store(false)
		if err != nil {
			refuse(fmt.Errorf("it did not start: %w", err))
			continue
		}
		if err := h.commit(); err != nil {
			// it started, but a path it mounted is served already: what it started is ended
			refuse(fmt.Errorf("its paths cannot be served: %w", err))
			stopCtx, cancel := context.WithTimeout(context.Background(), extStopTimeout)
			_ = e.Stop(stopCtx)
			cancel()
			continue
		}
		names[m.Name] = true
		for _, pr := range m.Protocols {
			protocols[pr.Name] = m.Name
			controlplane.AllowProtocol(pr.Name)
		}
		paths = append(paths, m.Paths...)
		out.started = append(out.started, &startedExt{e: e, m: m, internal: h.internal})
		p.log.Info("an extension started", "extension", m.Name, "version", m.Version, "built_for_api", m.API.String(), "api", ext.API.String())
	}
	return out
}

// knowProtocols makes the protocols of every built-in extension with a valid manifest known to the control plane's
// client before the first login (package controlplane rejects a mailbox answer naming a protocol it does not know):
// a mailbox that has an extension's protocol on logs in over IMAP and the rest whether or not the extension starts,
// as it did while the protocol was the core's.
func knowProtocols(list []ext.Extension) {
	for _, e := range list {
		m := e.Manifest()
		if ext.CheckManifest(m) != nil || ext.Compatible(m.API) != nil {
			continue
		}
		for _, pr := range m.Protocols {
			controlplane.AllowProtocol(pr.Name)
		}
	}
}

// knowLegacy takes, from every built-in extension with a valid manifest that implements ext.Legacy, the settings and
// the key the core kept for it before it was an extension (API 1.2), before the stores are used: they are read,
// written and backed up as the extension's whether or not it starts, so nothing is lost while it is away. A claim
// that is not valid, or one another extension made, is refused with a log line.
func knowLegacy(list []ext.Extension, log *slog.Logger) {
	for _, e := range list {
		m := e.Manifest()
		l, ok := e.(ext.Legacy)
		if !ok || ext.CheckManifest(m) != nil || ext.Compatible(m.API) != nil {
			continue
		}
		if err := exthost.UseLegacy(m.Name, l.LegacySettings(), l.LegacyKey()); err != nil {
			log.Error("an extension's legacy settings are refused", "extension", m.Name, "error", err.Error())
		}
	}
}

// clashes reports a protocol or a path of m that an extension started before it has.
func clashes(m ext.Manifest, protocols map[string]string, paths []string) error {
	for _, pr := range m.Protocols {
		if other, ok := protocols[pr.Name]; ok {
			return fmt.Errorf("%w: the protocol %q is %s's", ext.ErrDuplicate, pr.Name, other)
		}
	}
	for _, mp := range m.Paths {
		for _, q := range paths {
			if ext.Overlap(mp, q) {
				return fmt.Errorf("%w: the path %q overlaps %q of another extension", ext.ErrDuplicate, mp, q)
			}
		}
	}
	return nil
}

// count is the number of started extensions; x may be nil (none were given).
func (x *extensions) count() int {
	if x == nil {
		return 0
	}
	return len(x.started)
}

// stop stops the started extensions in the reverse order, each within extStopTimeout; x may be nil.
func (x *extensions) stop() {
	if x == nil {
		return
	}
	for i := len(x.started) - 1; i >= 0; i-- {
		s := x.started[i]
		ctx, cancel := context.WithTimeout(context.Background(), extStopTimeout)
		if err := s.e.Stop(ctx); err != nil {
			x.log.Error("an extension did not stop cleanly", "extension", s.m.Name, "error", err.Error())
		}
		cancel()
	}
}

// extList is the answer of GET /internal/v1/extensions.
type extList struct {
	API        ext.APIVersion `json:"api"`
	Extensions []ext.Manifest `json:"extensions"`
}

// handler serves /internal/v1/extensions and /internal/v1/ext/<name>/<call>..., behind the service token; x may be
// nil, and the list is then empty.
func (x *extensions) handler(token string) http.Handler {
	if x == nil {
		x = &extensions{}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		given, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || token == "" || subtle.ConstantTimeCompare([]byte(given), []byte(token)) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeExtJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
			return
		}
		if r.URL.Path == extListPath {
			if r.Method != http.MethodGet {
				w.Header().Set("Allow", "GET")
				writeExtJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method_not_allowed"})
				return
			}
			list := extList{API: ext.API, Extensions: []ext.Manifest{}}
			for _, s := range x.started {
				list.Extensions = append(list.Extensions, normalManifest(s.m))
			}
			writeExtJSON(w, http.StatusOK, list)
			return
		}
		rest, _ := strings.CutPrefix(r.URL.Path, extInternalPrefix)
		name, call, _ := strings.Cut(rest, "/")
		call, _, _ = strings.Cut(call, "/")
		for _, s := range x.started {
			if s.m.Name == name && s.internal != nil && slices.Contains(s.m.Internal, call) {
				s.internal.ServeHTTP(w, r)
				return
			}
		}
		writeExtJSON(w, http.StatusNotFound, map[string]string{"error": "not_found"})
	})
}

// normalManifest gives the lists as empty lists rather than null, so the control plane reads one shape.
func normalManifest(m ext.Manifest) ext.Manifest {
	if m.Protocols == nil {
		m.Protocols = []ext.Protocol{}
	}
	if m.Paths == nil {
		m.Paths = []string{}
	}
	if m.Internal == nil {
		m.Internal = []string{}
	}
	return m
}

func writeExtJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// extHost is the Host one extension gets. Its mounts are kept while Start runs and served only after Start returned
// nil (commit), so an extension that does not start leaves nothing behind.
type extHost struct {
	m        ext.Manifest
	p        extParts
	log      *slog.Logger
	starting atomic.Bool // only while Start runs may it mount
	mu       sync.Mutex
	paths    []jmapd.Mount
	internal http.Handler
}

var _ ext.Host = (*extHost)(nil)

// commit serves what the extension mounted.
func (h *extHost) commit() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.paths) > 0 {
		return h.p.jmap.Mount(h.paths...)
	}
	return nil
}

func (h *extHost) Logger() *slog.Logger { return h.log }

func (h *extHost) Env(key string) string {
	name, ok := ext.EnvName(h.m.Name, key)
	if !ok {
		return ""
	}
	return h.p.getenv(name)
}

func (h *extHost) MountHTTP(path string, handler http.Handler) error {
	switch {
	case !h.starting.Load():
		return fmt.Errorf("%w: mounts are made during Start", ext.ErrUnavailable)
	case handler == nil || !ext.ValidPath(path):
		return ext.ErrInvalid
	case !slices.Contains(h.m.Paths, path):
		return fmt.Errorf("%w: the path %q", ext.ErrNotDeclared, path)
	case h.p.jmap == nil:
		return fmt.Errorf("%w: the JMAP listener is off", ext.ErrUnavailable)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, m := range h.paths {
		if m.Path == path {
			return fmt.Errorf("%w: the path %q is mounted already", ext.ErrInvalid, path)
		}
	}
	h.paths = append(h.paths, jmapd.Mount{Path: path, Handler: handler})
	return nil
}

func (h *extHost) MountInternal(handler http.Handler) error {
	switch {
	case !h.starting.Load():
		return fmt.Errorf("%w: mounts are made during Start", ext.ErrUnavailable)
	case handler == nil:
		return ext.ErrInvalid
	case len(h.m.Internal) == 0:
		return fmt.Errorf("%w: no internal calls", ext.ErrNotDeclared)
	case !h.p.internal:
		return fmt.Errorf("%w: there is no internal API without the control plane", ext.ErrUnavailable)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.internal != nil {
		return fmt.Errorf("%w: the internal calls are mounted already", ext.ErrInvalid)
	}
	h.internal = handler
	return nil
}

func (h *extHost) Logins(protocol string) (ext.Logins, error) {
	declared := false
	for _, p := range h.m.Protocols {
		declared = declared || p.Name == protocol
	}
	if !declared {
		return nil, fmt.Errorf("%w: the protocol %q", ext.ErrNotDeclared, protocol)
	}
	return extLogins{client: h.p.client, protocol: protocol}, nil
}

func (h *extHost) Settings(mb ext.Mailbox, key string) (ext.Setting, error) {
	return exthost.Settings(h.p.store, h.m.Name, mb, key)
}

func (h *extHost) Submit(ctx context.Context, s ext.Submission) error {
	if h.p.submit == nil {
		return fmt.Errorf("%w: there is no submission path (SMTP off)", ext.ErrUnavailable)
	}
	aliases := make([]string, len(s.Account.Aliases))
	for i, a := range s.Account.Aliases {
		aliases[i] = strings.ToLower(a)
	}
	account := smtpd.Account{Address: strings.ToLower(s.Account.Address), Aliases: aliases, Tenant: s.Account.Tenant}
	_, err := h.p.submit.Submit(ctx, smtpd.Submission{Account: account, From: strings.ToLower(s.From), To: s.To, Message: s.Message})
	var refused *smtpd.RecipientsRefused
	var reply smtpd.Reply
	switch {
	case errors.As(err, &refused):
		r := &ext.SubmitRefusal{Recipients: map[string]string{}}
		for a, rp := range refused.Replies {
			r.Recipients[a] = rp.String()
			r.Temporary = r.Temporary || rp.Code < 500
		}
		return r
	case errors.As(err, &reply):
		return &ext.SubmitRefusal{Reply: reply.String(), Code: reply.Code, Temporary: reply.Code < 500}
	}
	return err
}

func (h *extHost) MaySendAs(viewer ext.Mailbox, address string) bool {
	if h.p.sharing == nil {
		return false
	}
	_, ok := h.p.sharing.SendAs(store.Mailbox{Tenant: viewer.Tenant, ID: viewer.ID}, address)
	return ok
}

func (h *extHost) Directory(tenant string) ext.Directory {
	return extDirectory{client: h.p.client, tenant: tenant}
}

func (h *extHost) Mail(mb ext.Mailbox) (ext.Mail, error) { return exthost.Mail(h.p.store, mb) }

func (h *extHost) Calendars() (ext.Calendars, error) { return exthost.Calendars(h.p.cal) }

func (h *extHost) Contacts() (ext.Contacts, error) { return exthost.Contacts(h.p.cards) }

func (h *extHost) Vacation(mb ext.Mailbox) (ext.Vacation, error) {
	return exthost.Vacation(h.p.store, mb)
}

func (h *extHost) OnChange(f func(ext.Mailbox)) error {
	switch {
	case !h.starting.Load():
		return fmt.Errorf("%w: change notifications are asked for during Start", ext.ErrUnavailable)
	case f == nil:
		return ext.ErrInvalid
	}
	exthost.OnChange(h.p.store, h.p.cal, h.p.cards, f)
	return nil
}

func (h *extHost) Key() ([]byte, error) { return exthost.Key(h.p.secret, h.m.Name) }

// extLogins checks an extension's protocol with the control plane's /internal/v1/auth. Without the control plane (the
// mailbox file has no protocols) no mailbox has an extension's protocol on.
type extLogins struct {
	client   *controlplane.Client
	protocol string
}

func (l extLogins) Check(ctx context.Context, username, password string, remote netip.Addr) (ext.Account, error) {
	if l.client == nil {
		return ext.Account{}, ext.ErrNotOn
	}
	ip := ""
	if remote.IsValid() {
		ip = remote.String()
	}
	m, err := l.client.Auth(ctx, username, password, l.protocol, ip)
	var refused *controlplane.Refused
	switch {
	case err == nil && m.Paused:
		return ext.Account{}, ext.ErrRefused
	case err == nil:
		return ext.Account{Address: m.Address, Aliases: m.Aliases, Tenant: m.TenantID, Mailbox: ext.Mailbox{Tenant: m.Store.Tenant, ID: m.Store.ID}}, nil
	case errors.Is(err, controlplane.ErrBadLogin):
		return ext.Account{}, ext.ErrBadLogin
	case errors.As(err, &refused) && refused.Code == "protocol_not_allowed":
		return ext.Account{}, ext.ErrNotOn
	case errors.As(err, &refused):
		return ext.Account{}, ext.ErrRefused
	default:
		return ext.Account{}, ext.ErrUnavailable
	}
}

// extDirectory is one tenant's directory from the control plane's /internal/v1/tenants/{tenant}/directory.
type extDirectory struct {
	client *controlplane.Client
	tenant string
}

func (d extDirectory) Search(ctx context.Context, query string, max int) ([]ext.DirEntry, error) {
	if d.client == nil {
		return nil, fmt.Errorf("%w: there is no directory without the control plane", ext.ErrUnavailable)
	}
	entries, err := d.client.Directory(ctx, d.tenant, query, max)
	if err != nil {
		return nil, err
	}
	out := make([]ext.DirEntry, 0, len(entries))
	for _, e := range entries {
		out = append(out, ext.DirEntry{Address: e.Address, Aliases: e.Aliases})
	}
	return out, nil
}
