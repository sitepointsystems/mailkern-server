// Package jmapd is mk-mail's JMAP server (docs/MAILSERVER.md, sections 0, 4 and 7, milestone M4): JMAP core, RFC
// 8620, over HTTP behind the proxy.
//
// Part 1 (M4.1): the session resource at /.well-known/jmap and /jmap/session, authentication, and the API endpoint
// with the request processing every later method uses: the Request object checked against its limits, method
// calls run in order, result references (RFC 8620, 3.7) and method errors, and Core/echo.
//
// Part 2 (M4.2): the mail capability (RFC 8621) and the Mailbox methods (mailbox.go). Email (M4.3, M4.4),
// submission (M4.4), Thread with Email/changes and Thread/changes (M4.5, thread.go), and upload, download and
// Blob/copy (blob.go) with the event source for push (eventsource.go, M4.6) follow.
//
// Notes (work item #730): Mailkern's notes capability over the notes in Apple's IMAP format (notes.go).
//
// Mail rules (work item #835, RFC 9661): SieveScript over the mailbox's Sieve scripts, which the delivery runs
// (sieve.go).
//
// Push (work item #689, push.go): PushSubscription with web push for browsers, through a push.Transport that APNs
// and FCM can join later; the event source stays for open pages.
//
// Contacts (M7.8, RFC 9610): AddressBook and ContactCard (contacts.go, contactcard.go) over CardDAV's address
// books, converted by package jscontact, offered only when mk-mail gives the server a carddav.Direct.
//
// Calendars (M7.9, draft-ietf-jmap-calendars): Calendar, CalendarEvent, ParticipantIdentity and
// CalendarEventNotification (calendars.go, calendarevent.go) over CalDAV's calendars, converted by package
// jscalendar, offered only when mk-mail gives the server the caldav.Server.
//
// Todos (work item #1082, docs/TODOS.md): Mailkern's todos capability, Todo and TodoComment (todos.go,
// todocomments.go) over the to-dos of CalDAV's calendars, offered with the calendars.
//
// Shared accounts (M8.2c, shared.go): another mailbox that shares folders with the session is an account of it, and
// the mail methods work on it within the folders the session may read, with the rights of package acl.
//
// Linked accounts (work item #1060, linkedaccounts.go): the mailbox's own person lists, tests, adds, pauses, resumes
// and removes the mailbox's linked accounts, on the control plane through LinkedAccounts, offered only when
// SetLinkedAccounts gave one and the control plane offers them.
//
// Authentication is HTTP Basic with the mailbox address and password (or app password), checked by the mailbox
// file or the control plane with protocol "jmap", and only over TLS: the proxy ends it and says so with
// X-Forwarded-Proto. Failed logins wait, are counted per source and per account, and a password is never logged.
//
// Browser sign-in (work item #687, websession.go and account.go): a page of the mail host signs the mailbox owner
// in with the mailbox's own password, and its JMAP requests are then let in by an HttpOnly session cookie with a CSRF
// check, instead of HTTP Basic. The account page at /jmap/account changes the password and manages app passwords.
package jmapd

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/ext"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/acl"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/caldav"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/carddav"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/sessions"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/trace"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/training"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/unsubscribe"
)

// The HTTP server's limits.
const (
	ReadHeaderTimeout = 10 * time.Second
	ReadTimeout       = time.Minute
	WriteTimeout      = time.Minute
	IdleTimeout       = 2 * time.Minute
	MaxHeaderBytes    = 16 << 10
	ShutdownTimeout   = 10 * time.Second
)

// The names under which logins and refusals are counted (Server.Counters).
const (
	CountLoggedIn         = "logins"
	CountLoginCached      = "logins_cached"
	CountLoginFailed      = "logins_failed"
	CountLoginRefused     = "logins_refused"
	CountLoginUnavailable = "logins_unavailable"
	CountLoginsBlocked    = "logins_blocked_per_source"
	CountLoginsSlowed     = "logins_slowed_per_account"
	CountNoCredentials    = "requests_without_credentials"
	CountInsecure         = "requests_refused_without_tls"
	CountAPIRequests      = "api_requests"
	CountBadRequests      = "api_requests_refused"
	CountTooLarge         = "api_requests_too_large"
	CountTooManyRequests  = "api_requests_too_many_at_once"
	CountSessions         = "session_requests"
)

// Server is the JMAP server.
type Server struct {
	cfg         Config
	auth        Authenticator
	store       *store.Store
	log         *slog.Logger
	logins      *loginCache
	open        *sessions.Registry // the event-source streams as open sessions (#1548 S5); nil keeps none
	sources     *failures[netip.Prefix]
	accounts    *failures[[sha256.Size]byte]
	names       hmacKey
	requests    *perAccount
	counts      counters
	now         func() time.Time
	sleep       func(context.Context, time.Duration)
	submitter   Submitter
	submissions submissions
	identityMu  sync.Mutex  // one Identity/set write at a time (identity.go)
	sieveMu     sync.Mutex  // one SieveScript/set write at a time (sieve.go)
	vacationMu  sync.Mutex  // one VacationResponse/set write at a time (vacation.go)
	labelsMu    sync.Mutex  // one Label/set write at a time, of any account (labels.go)
	senderRuns  senderRuns  // the runs that label a sender's mail, by account (labelsender.go)
	uploads     *perAccount // uploads at once per account (blob.go)
	hub         *hub        // the event source streams (eventsource.go)
	minPing     int         // the shortest ping interval, in seconds; tests lower it
	// recipients: SetRecipients, the directory a mail rule's redirects are checked against (sieve.go)
	recipients RecipientResolver
	// trainer and traceRec: SetTraining (junk.go)
	trainer  *training.Trainer
	traceRec trace.Recorder
	// contacts: SetContacts (contacts.go); nil without the contacts capability. fields: the cards' query fields
	// (contactcard.go).
	contacts *carddav.Direct
	fields   fieldsCache
	// calendars: SetCalendars (calendars.go); nil without the calendars and todos capabilities.
	calendars *caldav.Server
	// sharing: SetSharing (sharing.go); nil without shared mailboxes and the principals capability
	sharing *acl.Service
	// the notes (notes.go): the heads of note messages, and the note lists of the states given out
	noteHeads *noteHeadCache
	noteSnaps noteSnapshots
	// web and webCache: SetWebSessions (websession.go, #687); nil without the browser sign-in.
	web      WebSessions
	webCache *webCache
	// mounts: Mount (#1427 S2), the extensions' paths; guarded by mountMu.
	mounts  []Mount
	mountMu sync.Mutex
	// push: SetPush (push.go, #689); nil without a push transport.
	push *pusher
	// apns: SetAPNs and SetFCM (apns.go, #1477 and #1504); nil without the relay for the iOS and Android apps.
	apns *apnsRelay
	// linked and linkedCap: SetLinkedAccounts (linkedaccounts.go, #1060); nil without the linked accounts.
	linked    LinkedAccounts
	linkedCap *linkedCap
	// linkedMail: SetLinkedMail (linkedmail.go, #1032); nil without the linked accounts' pull.
	linkedMail LinkedMail
	// linkedSender: SetLinkedSender (linkedsend.go, #1033); nil: no Identity for a linked address.
	linkedSender LinkedSender
	// unsub: the one-click client, the rate and the sender states of Subscription/unsubscribe (subscriptionunsub.go)
	unsub unsubscribing
	// iconTenants: whether each tenant holds domain icons, for the capability (domainicons.go, #1481)
	iconTenants iconTenants
	// ai and aiCaps: SetAI (ai.go, #1467); nil without AI assist, and the capability per mailbox as last asked.
	ai     AI
	copyRules CopyRules // the calendar copy rules (copyrules.go, #1144 S2)
	aiCaps aiCaps
	// mailboxSettings: SetMailboxSettings (mailboxsettings.go, #2236); nil without the control plane.
	mailboxSettings MailboxSettings
	// appPasswords: SetAppPasswords (mcp.go, #2268); nil without the mailbox over MCP. appLogins caches its logins
	// apart: one that the mailbox's own password opened is never taken for an app password's.
	appPasswords AppPasswords
	appLogins    *loginCache
	mcpConfirms  mcpConfirms // the open confirm_tokens of its tools (mcpwrite.go, #2269)
}

// reservedPaths are the paths this listener serves itself, which no extension may mount (Mount).
var reservedPaths = []string{"/jmap/", "/.well-known/", "/push/"}

// ErrReservedPath: the path is this listener's own, or another mount's.
var ErrReservedPath = errors.New("jmapd: the path is served already")

// Mount serves an extension's paths on this listener (package ext, #1427 S2), all of them or none: exactly the path,
// or everything under it when it ends in "/". A path that is not ext.ValidPath is refused, as is one that overlaps
// the listener's own paths, another mount or another path of the same call. Call it before Handler.
func (s *Server) Mount(mounts ...Mount) error {
	s.mountMu.Lock()
	defer s.mountMu.Unlock()
	for i, m := range mounts {
		if !ext.ValidPath(m.Path) || m.Handler == nil {
			return fmt.Errorf("%w: the path %q", ext.ErrInvalid, m.Path)
		}
		for _, r := range reservedPaths {
			if ext.Overlap(m.Path, r) {
				return fmt.Errorf("%w: %s", ErrReservedPath, m.Path)
			}
		}
		for _, o := range append(s.mounts[:len(s.mounts):len(s.mounts)], mounts[:i]...) {
			if ext.Overlap(m.Path, o.Path) {
				return fmt.Errorf("%w: %s", ErrReservedPath, m.Path)
			}
		}
	}
	s.mounts = append(s.mounts, mounts...)
	return nil
}

// Mount is one path an extension serves on this listener.
type Mount struct {
	Path    string
	Handler http.Handler
}

// New returns a server, or an error when the config is not valid. st may be nil when the store cannot be opened.
func New(cfg Config, auth Authenticator, st *store.Store, log *slog.Logger) (*Server, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if auth == nil || log == nil {
		return nil, errors.New("jmapd: an authenticator and a log are required")
	}
	cfg.PublicURL = strings.TrimSuffix(cfg.PublicURL, "/")
	s := &Server{
		cfg:       cfg,
		auth:      auth,
		store:     st,
		log:       log,
		logins:    newLoginCache(cfg.LoginCacheTime, cfg.LoginCacheEntries),
		appLogins: newLoginCache(cfg.LoginCacheTime, cfg.LoginCacheEntries),
		sources:   newFailures[netip.Prefix](cfg.AuthFailuresPerSource, cfg.AuthFailureWindow, cfg.TrackedSources),
		accounts:  newFailures[[sha256.Size]byte](cfg.AuthFailuresPerAccount, cfg.AuthFailureWindow, cfg.TrackedSources),
		names:     newHMACKey(),
		requests:  &perAccount{max: cfg.MaxConcurrentRequests, n: map[store.Mailbox]int{}},
		now:       time.Now,
		sleep:     sleepCtx,
		uploads:   &perAccount{max: cfg.MaxConcurrentUpload, n: map[store.Mailbox]int{}},
		hub:       newHub(),
		minPing:   minPing,
		noteHeads: newNoteHeadCache(maxNoteHeads),
		unsub:     unsubscribing{oneClick: unsubscribe.New(unsubscribe.Config{})},
	}
	if st != nil {
		st.OnChange(s.hub.signal)
	}
	return s, nil
}

func sleepCtx(ctx context.Context, d time.Duration) {
	if d <= 0 {
		return
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
	case <-ctx.Done():
	}
}

// Counters returns how often each login, refusal and request happened, by the Count… names.
func (s *Server) Counters() map[string]uint64 { return s.counts.snapshot() }

// Handler is the JMAP HTTP handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /.well-known/jmap", s.authed(s.session))
	mux.Handle("GET /jmap/session", s.authed(s.session))
	mux.Handle("POST /jmap/api", s.authed(s.api))
	for path, allow := range map[string]string{"/.well-known/jmap": "GET, HEAD", "/jmap/session": "GET, HEAD", "/jmap/api": "POST"} {
		mux.HandleFunc(path, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Allow", allow)
			s.writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"type": "about:blank", "status": 405})
		})
	}
	mux.Handle("POST /jmap/upload/{accountId}/", s.authed(s.upload))
	mux.Handle("GET /jmap/download/{accountId}/{blobId}/{name}", s.authed(s.download))
	mux.Handle("GET /jmap/eventsource", s.authed(s.eventSource))
	for path, allow := range map[string]string{"/jmap/upload/": "POST", "/jmap/download/": "GET, HEAD", "/jmap/eventsource": "GET, HEAD"} {
		mux.Handle(path, s.authed(func(w http.ResponseWriter, r *http.Request, _ Account) {
			if (r.Method == http.MethodPost) == (allow == "POST") {
				s.writeJSON(w, http.StatusNotFound, map[string]any{"type": "about:blank", "status": 404})
				return
			}
			w.Header().Set("Allow", allow)
			s.writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"type": "about:blank", "status": 405})
		}))
	}
	if s.web != nil {
		mux.HandleFunc("POST /jmap/auth/login", s.authLogin)
		mux.Handle("GET /jmap/auth/session", s.webAuthed(s.authSession))
		mux.Handle("POST /jmap/auth/logout", s.webAuthed(s.authLogout))
		mux.Handle("POST /jmap/auth/password", s.webAuthed(s.authPassword))
		mux.Handle("GET /jmap/auth/app-passwords", s.webAuthed(s.authAppPasswords))
		mux.Handle("POST /jmap/auth/app-passwords", s.webAuthed(s.authCreateAppPassword))
		mux.Handle("DELETE /jmap/auth/app-passwords/{id}", s.webAuthed(s.authRevokeAppPassword))
		mux.Handle("GET /jmap/auth/sessions", s.webAuthed(s.authSessions))
		mux.Handle("DELETE /jmap/auth/sessions/{id}", s.webAuthed(s.authEndSession))
		s.accountRoutes(mux)
	}
	if s.appPasswords != nil {
		mux.HandleFunc(mcpPath, s.mcp)
	}
	s.apnsRoutes(mux)
	s.mountMu.Lock()
	for _, m := range s.mounts {
		mux.Handle(m.Path, m.Handler)
	}
	s.mountMu.Unlock()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		s.writeJSON(w, http.StatusNotFound, map[string]any{"type": "about:blank", "status": 404})
	})
	return mux
}

// HTTPServer is an http.Server for Handler with the timeouts and header limit above.
func (s *Server) HTTPServer() *http.Server {
	return &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: ReadHeaderTimeout,
		ReadTimeout:       ReadTimeout,
		WriteTimeout:      WriteTimeout,
		IdleTimeout:       IdleTimeout,
		MaxHeaderBytes:    MaxHeaderBytes,
		ErrorLog:          slog.NewLogLogger(s.log.Handler(), slog.LevelWarn),
	}
}

// Serve serves on ln until ctx ends, then shuts down within ShutdownTimeout. It returns nil after a shutdown
// through ctx.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	srv := s.HTTPServer()
	srv.BaseContext = func(net.Listener) context.Context { return ctx }
	go s.RunPush(ctx)
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), ShutdownTimeout)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
		<-errc
		return nil
	}
}

// secure: the request came over TLS, or the proxy says it did, or tests allow plain HTTP.
func (s *Server) secure(r *http.Request) bool {
	return r.TLS != nil || s.cfg.InsecureHTTP || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

// authed checks the request's credentials and calls next with the account.
func (s *Server) authed(next func(http.ResponseWriter, *http.Request, Account)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if !s.secure(r) {
			s.counts.add(CountInsecure)
			s.writeJSON(w, http.StatusForbidden, map[string]any{"type": "about:blank", "status": 403, "detail": "JMAP is served over https only."})
			return
		}
		if s.web != nil && len(r.Header.Values("Authorization")) == 0 {
			if token := sessionToken(r); token != "" {
				s.cookieAuthed(w, r, token, next)
				return
			}
		}
		user, pass, ok := basicAuth(r)
		if !ok {
			s.counts.add(CountNoCredentials)
			s.unauthorized(w)
			return
		}
		acc, ok := s.login(w, r, user, pass)
		if ok {
			next(w, r, acc)
		}
	})
}

func (s *Server) unauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Basic realm="Mailkern JMAP", charset="UTF-8"`)
	s.writeJSON(w, http.StatusUnauthorized, map[string]any{"type": "about:blank", "status": 401, "detail": "Log in with the mailbox address and its password."})
}

// login checks the credentials, from the cache when they were right a moment ago. It answers the request itself
// when they are not. The password is never logged; nor is a user name that failed, which may be a password typed
// in the wrong field.
func (s *Server) login(w http.ResponseWriter, r *http.Request, user, pass string) (Account, bool) {
	return s.loginWith(w, r, user, pass, s.logins, s.auth.Authenticate, s.unauthorized)
}

// loginWith is login with the cache, the check and the 401 of one way in: JMAP's, or MCP's (mcp.go), which takes app
// passwords only. The failures of both count together, so one gives no extra guesses at the other.
func (s *Server) loginWith(w http.ResponseWriter, r *http.Request, user, pass string, cache *loginCache,
	check func(ctx context.Context, username, password string, remote netip.Addr) (Account, error), unauthorized func(http.ResponseWriter)) (Account, bool) {
	now := s.now()
	if acc, ok := cache.get(user, pass, now); ok {
		s.counts.add(CountLoginCached)
		return acc, true
	}
	remote := clientAddr(r)
	key, hasKey := sourceKey(remote)
	if hasKey && s.sources.over(key, now) {
		s.counts.add(CountLoginsBlocked)
		s.sleep(r.Context(), s.cfg.AuthFailureDelay)
		w.Header().Set("Retry-After", strconv.Itoa(int(s.cfg.AuthFailureWindow.Seconds())))
		s.writeJSON(w, http.StatusTooManyRequests, map[string]any{"type": "about:blank", "status": 429, "detail": "Too many failed logins from your address; try again later."})
		return Account{}, false
	}
	name := s.names.sum(strings.ToLower(user))
	if s.accounts.over(name, now) {
		s.counts.add(CountLoginsSlowed)
		s.sleep(r.Context(), s.cfg.AccountFailureDelay)
	}
	ctx, cancel := context.WithTimeout(r.Context(), authTimeout)
	acc, err := check(ctx, user, pass, remote)
	cancel()
	attrs := []any{"remote_ip", addrString(remote)}
	var refused *Refused
	switch {
	case err == nil:
		s.counts.add(CountLoggedIn)
		cache.put(user, pass, acc, s.now())
		s.log.Info("jmap login", append(attrs, "account", acc.Address, "tenant", acc.Tenant)...)
		return acc, true
	case errors.Is(err, ErrBadLogin):
		s.counts.add(CountLoginFailed)
		s.log.Info("jmap login failed", attrs...)
		if hasKey {
			s.sources.fail(key, s.now())
		}
		s.accounts.fail(name, s.now())
		s.sleep(r.Context(), s.cfg.AuthFailureDelay)
		unauthorized(w)
	case errors.As(err, &refused):
		s.counts.add(CountLoginRefused)
		s.log.Info("jmap login refused", append(attrs, "reason", refused.Reason)...)
		s.writeJSON(w, http.StatusForbidden, map[string]any{"type": "about:blank", "status": 403, "detail": "This mailbox may not log in now."})
	default:
		s.counts.add(CountLoginUnavailable)
		s.log.Warn("jmap login could not be checked", append(attrs, "error", err.Error())...)
		w.Header().Set("Retry-After", "30")
		s.writeJSON(w, http.StatusServiceUnavailable, map[string]any{"type": "about:blank", "status": 503, "detail": "Logins cannot be checked now; try again later."})
	}
	return Account{}, false
}

func addrString(a netip.Addr) string {
	if !a.IsValid() {
		return ""
	}
	return a.String()
}

// accountID is the JMAP id of a mailbox: "m" and its store id without hyphens. It names the mailbox only inside
// the session's own login.
func accountID(mb store.Mailbox) string { return "m" + strings.ReplaceAll(mb.ID, "-", "") }

type accountInfo struct {
	Name                string         `json:"name"`
	IsPersonal          bool           `json:"isPersonal"`
	IsReadOnly          bool           `json:"isReadOnly"`
	AccountCapabilities map[string]any `json:"accountCapabilities"`
}

type sessionResource struct {
	Capabilities    map[string]any         `json:"capabilities"`
	Accounts        map[string]accountInfo `json:"accounts"`
	PrimaryAccounts map[string]string      `json:"primaryAccounts"`
	Username        string                 `json:"username"`
	APIURL          string                 `json:"apiUrl"`
	DownloadURL     string                 `json:"downloadUrl"`
	UploadURL       string                 `json:"uploadUrl"`
	EventSourceURL  string                 `json:"eventSourceUrl"`
	State           string                 `json:"state"`
}

func (s *Server) coreCapability() map[string]any {
	return map[string]any{
		"maxSizeUpload":         s.cfg.MaxSizeUpload,
		"maxConcurrentUpload":   s.cfg.MaxConcurrentUpload,
		"maxSizeRequest":        s.cfg.MaxSizeRequest,
		"maxConcurrentRequests": s.cfg.MaxConcurrentRequests,
		"maxCallsInRequest":     s.cfg.MaxCallsInRequest,
		"maxObjectsInGet":       s.cfg.MaxObjectsInGet,
		"maxObjectsInSet":       s.cfg.MaxObjectsInSet,
		"collationAlgorithms":   []string{},
	}
}

// sessionState changes when what the session object says about the account changes.
func (s *Server) sessionState(acc Account) string {
	list := []any{s.coreCapability(), s.mailCapability(), s.submissionCapability(), map[string]any{CapNotes: s.notesCapability()}, map[string]any{CapSieve: s.sieveCapability()}, map[string]any{CapVacationResponse: map[string]any{}}, map[string]any{CapSubscriptions: map[string]any{}}, map[string]any{CapLabels: labelsCapability(true)}}
	if s.contacts != nil {
		list = append(list, map[string]any{CapContacts: s.contactsCapability()})
	}
	if s.calendars != nil {
		list = append(list, map[string]any{CapCalendars: s.calendarsCapability()}, map[string]any{CapTodos: todosCapability()})
	}
	if s.push != nil {
		list = append(list, map[string]any{CapPush: s.pushCapability()})
	}
	if v, ok := s.linkedCapability(context.Background()); ok {
		list = append(list, map[string]any{CapLinkedAccounts: v})
	}
	if s.sharing != nil {
		list = append(list, CapPrincipals)
		// the shared accounts (shared.go): which there are, and what each allows
		for _, m := range s.sharedAccounts(acc) {
			list = append(list, map[string]any{m.id: s.sharedInfo(acc, m)})
		}
	}
	for _, l := range s.linkedMailAccounts(acc) { // the linked accounts' mail (linkedmail.go)
		list = append(list, map[string]any{accountID(l.Store): s.linkedInfo(l)})
	}
	if s.domainIconsOffered(acc) {
		list = append(list, CapDomainIcons)
	}
	if v, ok := s.aiCapability(context.Background(), acc); ok {
		list = append(list, map[string]any{CapAI: v})
	}
	if s.mailboxSettings != nil {
		list = append(list, map[string]any{CapMailboxSettings: settingsCapability()})
	}
	if s.copyRulesOffered() {
		list = append(list, CapCalendarCopyRules)
	}
	caps, _ := json.Marshal(list)
	sum := sha256.Sum256([]byte("mailkern jmap session v2\x00" + accountID(acc.Mailbox) + "\x00" + acc.Address + "\x00" + string(caps)))
	return hex.EncodeToString(sum[:8])
}

// session serves the session resource (RFC 8620, 2).
func (s *Server) session(w http.ResponseWriter, r *http.Request, acc Account) {
	base, ok := s.baseURL(r)
	if !ok {
		s.writeJSON(w, http.StatusBadRequest, map[string]any{"type": "about:blank", "status": 400, "detail": "The Host header is not a host name."})
		return
	}
	s.counts.add(CountSessions)
	id := accountID(acc.Mailbox)
	caps := map[string]any{CapCore: s.coreCapability(), CapMail: map[string]any{}, CapSubmission: map[string]any{}, CapNotes: map[string]any{}, CapSieve: map[string]any{}, CapVacationResponse: map[string]any{}, CapSubscriptions: map[string]any{}, CapLabels: map[string]any{}}
	accountCaps := map[string]any{CapMail: s.mailCapability(), CapSubmission: s.submissionCapability(), CapNotes: s.notesCapability(), CapSieve: s.sieveCapability(), CapVacationResponse: map[string]any{}, CapSubscriptions: map[string]any{}, CapLabels: labelsCapability(true)}
	primary := map[string]string{CapMail: id, CapSubmission: id, CapNotes: id, CapSieve: id, CapVacationResponse: id, CapSubscriptions: id, CapLabels: id}
	if s.contacts != nil {
		caps[CapContacts], accountCaps[CapContacts], primary[CapContacts] = map[string]any{}, s.contactsCapability(), id
	}
	if s.calendars != nil {
		caps[CapCalendars], accountCaps[CapCalendars], primary[CapCalendars] = map[string]any{}, s.calendarsCapability(), id
		caps[CapTodos], accountCaps[CapTodos], primary[CapTodos] = map[string]any{}, todosCapability(), id
	}
	if s.push != nil {
		caps[CapPush] = s.pushCapability()
	}
	// the linked accounts (#1060): the mailbox's own session only, which a shared mailbox never has
	if v, ok := s.linkedCapability(r.Context()); ok {
		caps[CapLinkedAccounts], accountCaps[CapLinkedAccounts], primary[CapLinkedAccounts] = map[string]any{}, v, id
	}
	// the domain icons (domainicons.go, #1481): while the tenant holds any
	if s.domainIconsOffered(acc) {
		caps[CapDomainIcons], accountCaps[CapDomainIcons], primary[CapDomainIcons] = map[string]any{}, map[string]any{}, id
	}
	// AI assist (ai.go, #1467): the mailbox's own session, while its tenant has a key
	if v, ok := s.aiCapability(r.Context(), acc); ok {
		caps[CapAI], accountCaps[CapAI], primary[CapAI] = map[string]any{}, v, id
	}
	// the settings document (mailboxsettings.go, #2236): the mailbox's own session
	if s.mailboxSettings != nil {
		caps[CapMailboxSettings], accountCaps[CapMailboxSettings], primary[CapMailboxSettings] = map[string]any{}, settingsCapability(), id
	}
	// the calendar copy rules (copyrules.go, #1144 S2): the mailbox's own session, with the calendars
	if s.copyRulesOffered() {
		caps[CapCalendarCopyRules], accountCaps[CapCalendarCopyRules], primary[CapCalendarCopyRules] = map[string]any{}, copyRulesCapability(), id
	}
	accounts := map[string]accountInfo{id: {Name: acc.Address, IsPersonal: true, AccountCapabilities: accountCaps}}
	if s.sharing != nil {
		caps[CapPrincipals], accountCaps[CapPrincipals], primary[CapPrincipals] = map[string]any{}, map[string]any{"currentUserPrincipalId": id}, id
		for _, m := range s.sharedAccounts(acc) {
			accounts[m.id] = s.sharedInfo(acc, m)
		}
	}
	for _, l := range s.linkedMailAccounts(acc) { // the linked accounts' mail (linkedmail.go, #1032)
		accounts[accountID(l.Store)] = s.linkedInfo(l)
	}
	s.writeJSON(w, http.StatusOK, sessionResource{
		Capabilities:    caps,
		Accounts:        accounts,
		PrimaryAccounts: primary,
		Username:        acc.Address,
		APIURL:          base + "/jmap/api",
		DownloadURL:     base + "/jmap/download/{accountId}/{blobId}/{name}?accept={type}",
		UploadURL:       base + "/jmap/upload/{accountId}/",
		EventSourceURL:  base + "/jmap/eventsource?types={types}&closeafter={closeafter}&ping={ping}",
		State:           s.sessionState(acc),
	})
}

// baseURL is the origin of the session's URLs: the configured one, or the request's Host with https (http only
// for a plain request in tests).
func (s *Server) baseURL(r *http.Request) (string, bool) {
	if s.cfg.PublicURL != "" {
		return s.cfg.PublicURL, true
	}
	if !validHost(r.Host) {
		return "", false
	}
	scheme := "https"
	if r.TLS == nil && s.cfg.InsecureHTTP && !strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "http"
	}
	return scheme + "://" + r.Host, true
}

// validHost: a host name or IP address with an optional port, as a Host header carries it.
func validHost(h string) bool {
	if h == "" || len(h) > 260 {
		return false
	}
	host, port, err := net.SplitHostPort(h)
	if err != nil {
		host, port = h, ""
	}
	if port != "" {
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
			return false
		}
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return true
	}
	label := 0
	for i := 0; i < len(host); i++ {
		c := host[i]
		switch {
		case c == '.':
			if label == 0 {
				return false
			}
			label = 0
		case c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-':
			label++
			if label > 63 {
				return false
			}
		default:
			return false
		}
	}
	return label > 0
}

func (s *Server) writeJSON(w http.ResponseWriter, status int, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		status, body = http.StatusInternalServerError, []byte(`{"type":"about:blank","status":500}`)
	}
	if status >= 400 {
		w.Header().Set("Content-Type", "application/problem+json")
	} else {
		w.Header().Set("Content-Type", "application/json")
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func (s *Server) problem(w http.ResponseWriter, p *problem) {
	v := map[string]any{"type": p.typ, "status": p.status, "detail": p.detail}
	if p.limit != "" {
		v["limit"] = p.limit
	}
	s.writeJSON(w, p.status, v)
}

// perAccount counts what runs at once per mailbox.
type perAccount struct {
	mu  sync.Mutex
	max int
	n   map[store.Mailbox]int
}

func (p *perAccount) take(mb store.Mailbox) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.n[mb] >= p.max {
		return false
	}
	p.n[mb]++
	return true
}

func (p *perAccount) release(mb store.Mailbox) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.n[mb] <= 1 {
		delete(p.n, mb)
		return
	}
	p.n[mb]--
}

// counters is a set of named counts, safe for concurrent use.
type counters struct {
	mu sync.Mutex
	n  map[string]uint64
}

func (c *counters) add(name string) {
	c.mu.Lock()
	if c.n == nil {
		c.n = make(map[string]uint64)
	}
	c.n[name]++
	c.mu.Unlock()
}

func (c *counters) snapshot() map[string]uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[string]uint64, len(c.n))
	for k, v := range c.n {
		out[k] = v
	}
	return out
}
