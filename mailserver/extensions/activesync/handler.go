// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

// Package eas is mk-mail's Exchange ActiveSync endpoint (work item #778, the first of the ActiveSync slices #778 to
// #783), at /Microsoft-Server-ActiveSync on the JMAP listener behind the proxy.
//
// ActiveSync is OFF BY DEFAULT EVERYWHERE (decided 2026-12-10): it answers only for a
// mailbox whose protocols include "activesync", which no mailbox has until a tenant member turns it on, and to
// everyone else it answers 404, as if it were not built. Using ActiveSync is at the operator's own risk: Microsoft
// holds patents on the protocol, and the operator should obtain a licence from Microsoft (docs/ACTIVESYNC.md in this folder).
//
// This slice serves the HTTP layer ([MS-ASHTTP]: OPTIONS, POST with the plain and the base64 query, HTTP Basic over
// TLS), the WBXML codec ([MS-ASWBXML], wbxml.go), Provision with an empty policy and the policy key handshake
// ([MS-ASPROV], provision.go; remote wipe is never asked for) and Settings' device information and user information
// ([MS-ASCMD] 2.2.1.18, settings.go). Its second half (#809) serves FolderSync, FolderCreate, FolderUpdate and
// FolderDelete over the mailbox's IMAP folders (folders.go), keeps each device's state in the mailbox store (state.go)
// and remembers right logins for a minute (logincache.go). The mail class (#779) serves Sync for the Email class
// (sync.go, message.go, mailstate.go), GetItemEstimate, MoveItems and ItemOperations (items.go), SendMail, SmartReply
// and SmartForward (compose.go), Search and Find (search.go) and drafts (drafts.go). Contacts and calendars (#780)
// serve the Contacts and Calendar classes on the CardDAV and CalDAV stores (pim.go, contact.go, calendar.go,
// tzblob.go), MeetingResponse and the invitations in the Inbox (meeting.go), and ResolveRecipients and the GAL from
// the tenant's directory (gal.go). Notes and tasks (#781) serve the Notes and Tasks classes (note.go, task.go). Push
// (#782) serves Ping, woken by the stores' change notifications (ping.go), Settings' out-of-office from the
// mailbox's vacation response (settings.go), and the device list with "remove device" for mk-mail's internal API
// (devices.go). Every other command answers 501.
package activesync

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/sitepointsystems/mailkern-server/mailserver/ext"
)

// Path is where clients find the endpoint.
const Path = "/Microsoft-Server-ActiveSync"

// Account is a mailbox an ActiveSync login opened.
type Account struct {
	Address string
	// Aliases are the mailbox's other addresses, lower case: with Address, the senders it may send as.
	Aliases []string
	Tenant  string
	Mailbox ext.Mailbox
}

// owns reports whether address is the account's address or one of its aliases, in any case.
func (a Account) owns(address string) bool {
	if strings.EqualFold(address, a.Address) {
		return true
	}
	for _, al := range a.Aliases {
		if strings.EqualFold(address, al) {
			return true
		}
	}
	return false
}

// Authenticator checks a login with protocol "activesync": only the control plane knows which mailboxes have it on.
type Authenticator interface {
	Authenticate(ctx context.Context, username, password string, remote netip.Addr) (Account, error)
}

// The answers an Authenticator gives besides an account. Any other error counts as ErrUnavailable.
var (
	ErrBadLogin    = errors.New("eas: the address or the password is wrong")                 // 401
	ErrNotOn       = errors.New("eas: ActiveSync is not turned on for this mailbox")         // 404, as if not built
	ErrRefused     = errors.New("eas: the mailbox may not log in now (paused or suspended)") // 403
	ErrUnavailable = errors.New("eas: logins cannot be checked now")                         // 503
)

// Config is the endpoint's settings.
type Config struct {
	// Secret keys the policy keys (provision.go). mk-mail gives it the service token, which only it and the control
	// plane hold; it is never logged.
	Secret string
	// InsecureHTTP lets credentials come without TLS. Only tests set it.
	InsecureHTTP bool
	// FailureDelay is how long a failed login waits; FailuresPerSource failed logins from one address (an IPv6 /64)
	// within FailureWindow block it until the window ends.
	FailureDelay      time.Duration
	FailuresPerSource int
	FailureWindow     time.Duration
	// A right login is remembered (as an HMAC of the name and the password under a key made at start, never the
	// password) for LoginCacheTime, so a phone that polls does not ask the control plane on every request. Turning
	// ActiveSync off for a mailbox therefore takes effect within LoginCacheTime. Zero turns the cache off.
	LoginCacheTime    time.Duration
	LoginCacheEntries int
	// MaxPings bounds the held Pings (and Syncs with Wait) of the process, MaxPingsPerMailbox those of one mailbox
	// (one each per device); past them a Ping is answered 503 (ping.go). Zero takes the default.
	MaxPings           int
	MaxPingsPerMailbox int
	// MailWindow is the most mail a device gets, as a FilterType from 1 (a day) to 5 (a month); 0: no cap (mailwindow.go).
	MailWindow int
}

// DefaultConfig is the production setting without the secret.
func DefaultConfig() Config {
	return Config{FailureDelay: 2 * time.Second, FailuresPerSource: 20, FailureWindow: 15 * time.Minute,
		LoginCacheTime: time.Minute, LoginCacheEntries: 10000, MaxPings: DefaultMaxPings, MaxPingsPerMailbox: DefaultMaxPingsPerMailbox, MailWindow: DefaultMailWindow}
}

// Limits.
const (
	maxBody       = 256 << 10 // Provision, Settings, the folder commands, Search and the like are small
	maxBigBody    = 36 << 20  // SendMail, SmartReply, SmartForward and Sync (a draft) carry a message: 25 MiB and WBXML
	maxUsername   = 254
	maxPassword   = 1024
	maxAuthHeader = 8 + (maxUsername+1+maxPassword+2)/3*4
	authTimeout   = 10 * time.Second
	maxSources    = 10000
	contentType   = "application/vnd.ms-sync.wbxml"
)

// Commands is what OPTIONS announces: only what this build answers.
var Commands = []string{"Provision", "Settings", "FolderSync", "FolderCreate", "FolderUpdate", "FolderDelete",
	"Sync", "GetItemEstimate", "ItemOperations", "MoveItems", "SendMail", "SmartReply", "SmartForward", "Search", "Find",
	"MeetingResponse", "ResolveRecipients", "Ping"}

// Handler is the endpoint.
type Handler struct {
	cfg     Config
	auth    Authenticator
	host    ext.Host // what the core lends: the mail store, the settings, the out-of-office reply (#1427 S3)
	log     *slog.Logger
	now     func() time.Time
	sleep   func(context.Context, time.Duration)
	mu      sync.Mutex
	sources map[netip.Prefix]*failState
	logins  *loginCache
	locks   stateLocks
	// the mail class (#779): sending, the hold of a Sync with Wait, and the ClientIds of recent sends
	submitter Submitter
	sendAs    SendAs // sending as another mailbox (M8.2d); nil: only the account's own addresses
	pollEvery time.Duration
	maxHold   time.Duration
	sent      *sentCache
	// contacts and calendars (#780): the address books, the calendars and the tenant directory; nil leaves their
	// folders empty stand-ins and the GAL empty
	cards ext.Contacts
	cals  ext.Calendars
	dir   Directory
	// notes (#781): the heads of note messages read, by blob
	notes noteCache
	// push and the device list (#782): the held Pings, woken by the stores, and the devices' policy key epochs
	pings    *pingHub
	epochs   epochCache
	pingUnit time.Duration // a heartbeat second; tests shorten it
	// stop is mk-mail's context, from the extension's Start: ended, mk-mail is stopping (#2624). nil: it never is
	stop context.Context
}

// stopped is closed when mk-mail stops.
func (h *Handler) stopped() <-chan struct{} {
	if h.stop == nil {
		return nil
	}
	return h.stop.Done()
}

func (h *Handler) stopping() bool { return h.stop != nil && h.stop.Err() != nil }

// comeBack answers a held request when mk-mail stops: HTTP 503 with Retry-After, so the phone waits for the new
// process instead of asking one that is not there yet (#2624).
func (h *Handler) comeBack(req request) (*Node, int) {
	req.header().Set("Retry-After", pingRetryAfter)
	return nil, http.StatusServiceUnavailable
}

type failState struct {
	start time.Time
	n     int
}

// New returns the endpoint, or an error without a secret, an authenticator, the Host or a log. It is made during the
// extension's Start: it asks the Host for the change notifications of the mail, the calendars and the address books,
// which wake Ping (#782).
func New(cfg Config, auth Authenticator, host ext.Host, log *slog.Logger) (*Handler, error) {
	if len(cfg.Secret) < 16 || auth == nil || host == nil || log == nil {
		return nil, errors.New("eas: a secret of at least 16 bytes, an authenticator, the Host and a log are required")
	}
	if cfg.MailWindow < 0 || cfg.MailWindow > DefaultMailWindow {
		cfg.MailWindow = DefaultMailWindow
	}
	if cfg.LoginCacheEntries <= 0 {
		cfg.LoginCacheTime = 0
	}
	if cfg.MaxPings <= 0 {
		cfg.MaxPings = DefaultMaxPings
	}
	if cfg.MaxPingsPerMailbox <= 0 {
		cfg.MaxPingsPerMailbox = DefaultMaxPingsPerMailbox
	}
	h := &Handler{cfg: cfg, auth: auth, host: host, log: log, now: time.Now, sleep: sleepCtx, sources: map[netip.Prefix]*failState{},
		logins: newLoginCache(cfg.LoginCacheTime, cfg.LoginCacheEntries), pollEvery: 2 * time.Second, maxHold: maxHold,
		sent: newSentCache(), pings: newPingHub(cfg.MaxPings, cfg.MaxPingsPerMailbox), pingUnit: time.Second}
	if err := host.OnChange(h.pings.signal); err != nil { // mail and notes, calendars, to-dos and contacts (#782)
		return nil, err
	}
	return h, nil
}

// OpenPings is the number of held Pings and Syncs with Wait, for the health page and tests.
func (h *Handler) OpenPings() int { return h.pings.open() }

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

func notFound(w http.ResponseWriter) { http.Error(w, "404 page not found", http.StatusNotFound) }

// ServeHTTP answers OPTIONS and POST at Path.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if r.URL.Path != Path {
		notFound(w)
		return
	}
	if r.Method != http.MethodOptions && r.Method != http.MethodPost {
		w.Header().Set("Allow", "OPTIONS, POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if r.TLS == nil && !h.cfg.InsecureHTTP && !strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		http.Error(w, "ActiveSync is served over https only", http.StatusForbidden)
		return
	}
	user, pass, ok := basicAuth(r)
	if !ok {
		unauthorized(w)
		return
	}
	acc, ok := h.login(w, r, user, pass)
	if !ok {
		return
	}
	w.Header().Set("MS-Server-ActiveSync", "16.1")
	if r.Method == http.MethodOptions {
		w.Header().Set("Allow", "OPTIONS, POST")
		w.Header().Set("Public", "OPTIONS, POST")
		w.Header().Set("MS-ASProtocolVersions", strings.Join(Versions, ","))
		w.Header().Set("MS-ASProtocolCommands", strings.Join(Commands, ","))
		w.WriteHeader(http.StatusOK)
		return
	}
	cw := &countingWriter{ResponseWriter: w}
	w = cw
	var (
		out      *Node
		received int
		start    = time.Now()
	)
	req, err := parseQuery(r.URL.RawQuery, r.Header.Get("MS-ASProtocolVersion"), r.Header.Get("X-MS-PolicyKey"))
	req.sync = &syncFacts{}
	if err != nil {
		req = request{} // nothing of it is known to be sound, so nothing of it is logged
	} else if !served(req.Version) {
		req.Version = ""
	}
	defer func() { h.logRequest(acc, req, received, out, cw, time.Since(start)) }() // requestlog.go
	if err != nil {
		http.Error(w, "not an ActiveSync request", http.StatusBadRequest)
		return
	}
	if !served(req.Version) {
		w.Header().Set("MS-ASProtocolVersions", strings.Join(Versions, ","))
		http.Error(w, "protocol version not served", http.StatusBadRequest)
		return
	}
	var cmd func(Account, request, *Node) (*Node, int)
	switch req.Cmd {
	case "Provision":
		cmd = h.provision
	case "Settings":
		cmd = h.settings
	case "FolderSync":
		cmd = h.folderSync
	case "FolderCreate":
		cmd = h.folderCreate
	case "FolderUpdate":
		cmd = h.folderUpdate
	case "FolderDelete":
		cmd = h.folderDelete
	case "Sync":
		cmd = h.sync
	case "GetItemEstimate":
		cmd = h.getItemEstimate
	case "ItemOperations":
		cmd = h.itemOperations
	case "MoveItems":
		cmd = h.moveItems
	case "SendMail", "SmartReply", "SmartForward":
		cmd = h.compose
	case "Search":
		cmd = h.search
	case "Find":
		cmd = h.find
	case "MeetingResponse":
		cmd = h.meetingResponse
	case "ResolveRecipients":
		cmd = h.resolveRecipients
	case "Ping":
		cmd = h.ping
	default:
		http.Error(w, "this ActiveSync command is not served yet", http.StatusNotImplemented)
		return
	}
	req.ctx = r.Context()
	rc := http.NewResponseController(w)
	req.hold = func(d time.Duration) {
		t := time.Now().Add(d)
		_ = rc.SetReadDeadline(t)
		_ = rc.SetWriteDeadline(t)
	}
	req.hdr = w.Header()
	limit := int64(maxBody)
	switch req.Cmd {
	case "SendMail", "SmartReply", "SmartForward", "Sync":
		limit = maxBigBody
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	received = len(body)
	if err != nil {
		http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
		return
	}
	var in *Node
	if len(body) > 0 {
		if ct, _, _ := strings.Cut(r.Header.Get("Content-Type"), ";"); !strings.EqualFold(strings.TrimSpace(ct), contentType) {
			http.Error(w, "the body must be "+contentType, http.StatusUnsupportedMediaType)
			return
		}
		if in, err = Decode(body); err != nil {
			http.Error(w, "the body is not valid WBXML", http.StatusBadRequest)
			return
		}
	}
	var status int
	out, status = cmd(acc, req, in)
	if out == nil {
		w.WriteHeader(status)
		return
	}
	b, err := Encode(out)
	if err != nil {
		h.log.Error("activesync response could not be encoded", "command", req.Cmd, "error", err.Error())
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	_ = rc.SetWriteDeadline(time.Now().Add(timeToAnswer(len(b))))
	w.WriteHeader(status)
	_, _ = w.Write(b)
	if err := rc.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
		cw.failed = true
	}
}

func unauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Basic realm="Mailkern ActiveSync", charset="UTF-8"`)
	http.Error(w, "log in with the mailbox address and its password", http.StatusUnauthorized)
}

// login checks the credentials and answers the request itself when they do not open an account that has ActiveSync
// on. The password is never logged, nor is a user name that failed.
func (h *Handler) login(w http.ResponseWriter, r *http.Request, user, pass string) (Account, bool) {
	remote := clientAddr(r)
	if acc, ok := h.logins.get(user, pass, h.now()); ok {
		return acc, true
	}
	key, hasKey := sourceKey(remote)
	if hasKey && h.blocked(key) {
		h.sleep(r.Context(), h.cfg.FailureDelay)
		http.Error(w, "too many failed logins from your address; try again later", http.StatusTooManyRequests)
		return Account{}, false
	}
	ctx, cancel := context.WithTimeout(r.Context(), authTimeout)
	acc, err := h.auth.Authenticate(ctx, user, pass, remote)
	cancel()
	attrs := []any{"remote_ip", addrString(remote)}
	switch {
	case err == nil:
		h.log.Info("activesync login", append(attrs, "account", acc.Address, "tenant", acc.Tenant)...)
		h.logins.put(user, pass, acc, h.now())
		return acc, true
	case errors.Is(err, ErrBadLogin):
		h.log.Info("activesync login failed", attrs...)
		if hasKey {
			h.fail(key)
		}
		h.sleep(r.Context(), h.cfg.FailureDelay)
		unauthorized(w)
	case errors.Is(err, ErrNotOn):
		// The right password for a mailbox that does not have ActiveSync on: the endpoint does not exist for it.
		h.log.Info("activesync login for a mailbox without activesync", attrs...)
		notFound(w)
	case errors.Is(err, ErrRefused):
		h.log.Info("activesync login refused", attrs...)
		http.Error(w, "this mailbox may not log in now", http.StatusForbidden)
	default:
		h.log.Warn("activesync login could not be checked", append(attrs, "error", err.Error())...)
		w.Header().Set("Retry-After", "30")
		http.Error(w, "logins cannot be checked now; try again later", http.StatusServiceUnavailable)
	}
	return Account{}, false
}

func (h *Handler) blocked(key netip.Prefix) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	st, ok := h.sources[key]
	if !ok {
		return false
	}
	if h.now().Sub(st.start) >= h.cfg.FailureWindow {
		delete(h.sources, key)
		return false
	}
	return st.n >= h.cfg.FailuresPerSource
}

func (h *Handler) fail(key netip.Prefix) {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.now()
	st, ok := h.sources[key]
	if ok && now.Sub(st.start) >= h.cfg.FailureWindow {
		st.start, st.n = now, 0
	}
	if !ok {
		if len(h.sources) >= maxSources {
			for k, v := range h.sources {
				if now.Sub(v.start) >= h.cfg.FailureWindow {
					delete(h.sources, k)
				}
			}
		}
		if len(h.sources) >= maxSources {
			return
		}
		st = &failState{start: now}
		h.sources[key] = st
	}
	st.n++
}

// basicAuth reads "Authorization: Basic …" (RFC 7617).
func basicAuth(r *http.Request) (user, pass string, ok bool) {
	hv := r.Header.Values("Authorization")
	if len(hv) != 1 || len(hv[0]) > maxAuthHeader {
		return "", "", false
	}
	scheme, enc, found := strings.Cut(hv[0], " ")
	if !found || !strings.EqualFold(scheme, "Basic") {
		return "", "", false
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(enc))
	if err != nil || !utf8.Valid(raw) {
		return "", "", false
	}
	user, pass, found = strings.Cut(string(raw), ":")
	if !found || user == "" || pass == "" || len(user) > maxUsername || len(pass) > maxPassword {
		return "", "", false
	}
	// Windows clients send DOMAIN\user; the domain part means nothing here.
	if i := strings.LastIndexByte(user, '\\'); i >= 0 {
		user = user[i+1:]
	}
	for _, c := range user {
		if c <= ' ' || c == 0x7f {
			return "", "", false
		}
	}
	return user, pass, user != ""
}

// clientAddr is the last address in X-Forwarded-For, which the proxy appends, or the connection's.
func clientAddr(r *http.Request) netip.Addr {
	if xff := r.Header.Values("X-Forwarded-For"); len(xff) > 0 {
		last := xff[len(xff)-1]
		if i := strings.LastIndexByte(last, ','); i >= 0 {
			last = last[i+1:]
		}
		if a, err := netip.ParseAddr(strings.TrimSpace(last)); err == nil {
			return a.Unmap()
		}
	}
	if ap, err := netip.ParseAddrPort(r.RemoteAddr); err == nil {
		return ap.Addr().Unmap()
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		if a, err := netip.ParseAddr(host); err == nil {
			return a.Unmap()
		}
	}
	return netip.Addr{}
}

func sourceKey(a netip.Addr) (netip.Prefix, bool) {
	if !a.IsValid() {
		return netip.Prefix{}, false
	}
	if a.Is4() {
		return netip.PrefixFrom(a, 32), true
	}
	p, err := a.WithZone("").Prefix(64)
	return p, err == nil
}

func addrString(a netip.Addr) string {
	if !a.IsValid() {
		return ""
	}
	return a.String()
}

// mac is the HMAC-SHA-256 of the parts under the secret, each ended by a NUL.
func (h *Handler) mac(parts ...string) []byte {
	m := hmac.New(sha256.New, []byte(h.cfg.Secret))
	for _, p := range parts {
		m.Write([]byte(p))
		m.Write([]byte{0})
	}
	return m.Sum(nil)
}
