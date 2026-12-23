// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

// Package graph is the Microsoft 365 source of an import (M8.5 slice I3, docs/MAILSERVER.md section 7): a mailbox
// read over Microsoft Graph with the Go standard library only.
//
// The sign-in is OAuth 2.0 device authorisation (RFC 8628) as a public client, with the delegated permissions
// Mail.Read and offline_access (and openid and profile, which only say who signed in), Contacts.Read for an import
// that brings the contacts too (Config.Contacts, #1147), Calendars.Read for one that brings the calendars too
// (Config.Calendar, #1697) and ShortNotes.Read for one that brings the notes too (Config.Notes, #1697): BeginSignIn
// gives the person who owns the mailbox a short code to enter at Microsoft's address, PollSignIn asks whether they
// approved and then gives the refresh token, which the control plane seals. An import's run trades that refresh token for access
// tokens as it goes (Tokens), never writing them anywhere.
//
// The source (Source) lists the folders and their children, each folder's messages by its delta query (so a catch-up
// fetches only what came since), and each message as MIME ($value), always with the immutable id (Prefer:
// IdType="ImmutableId"), so a message moved at the source keeps its id. At most 4 requests are under way at once for
// a mailbox, a 429 or 503 waits for its Retry-After, and an expired access token is refreshed once and the request
// sent again.
//
// An import with Config.Archive reads the Online Archive too, through Graph's beta API (archive.go, #1116): the
// sign-in and the tokens then ask User.Read.All besides, and the archive's folders are a part of their own to the
// engine, which an unexpected answer ends without ending the import.
//
// An import with Config.Mailbox reads a shared mailbox instead of the signed-in person's own (#1855): the sign-in and
// the tokens then ask Mail.Read.Shared besides, and every address is that mailbox's (/users/{address}, not /me). It
// brings the mail only.
//
// No token, code, message content, folder name or address is ever put in an error or a log line: the engine logs a
// source's errors as they are.
package graph

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

// The addresses of Microsoft's identity platform and of Graph.
const (
	DefaultAuthority = "https://login.microsoftonline.com"
	DefaultGraph     = "https://graph.microsoft.com/v1.0"
	// DefaultTenant lets any work or school account sign in; a single-tenant app names its own tenant instead.
	DefaultTenant = "organizations"
)

// Scope is what the sign-in asks for: reading mail, a refresh token, and who signed in.
const Scope = "https://graph.microsoft.com/Mail.Read offline_access openid profile"

// ArchiveScope is Scope and the permission that finds the Online Archive (User.Read.All, Microsoft's page "Use mail
// APIs with Exchange archive mailboxes"; delegated, it needs an administrator's consent): asked only by a sign-in and
// an import that read the archive (Config.Archive).
const ArchiveScope = Scope + " https://graph.microsoft.com/User.Read.All"

// ContactsPermission is the permission that reads the contacts (#1147 S4; delegated, no administrator's consent): asked
// besides Scope only by a sign-in and an import that bring the contacts too (Config.Contacts). A sign-in that did not
// ask it gave a refresh token that cannot ask it either, so an import keeps the kinds it was signed in with.
const ContactsPermission = "https://graph.microsoft.com/Contacts.Read"

// CalendarsPermission is the permission that reads the person's own calendars (#1697 S4; delegated, no administrator's
// consent), asked as ContactsPermission is, by a sign-in and an import that bring the calendars too (Config.Calendar).
// Calendars.Read.Shared, which reads other people's, is never asked.
const CalendarsPermission = "https://graph.microsoft.com/Calendars.Read"

// NotesPermission is the permission that reads the person's own short notes, Outlook's Notes folder (#1697 S2b;
// delegated, no administrator's consent), asked as ContactsPermission is, by a sign-in and an import that bring the
// notes too (Config.Notes). Notes.Read, which is OneNote's, is never asked.
const NotesPermission = "https://graph.microsoft.com/ShortNotes.Read"

// SharedMailPermission is the permission that reads the mail of the mailboxes the person has access to (#1855;
// delegated, no administrator's consent), asked besides Scope only by a sign-in and an import of a shared mailbox
// (Config.Mailbox).
const SharedMailPermission = "https://graph.microsoft.com/Mail.Read.Shared"

// DefaultGraphBeta is Graph's beta address, which only the Online Archive is read at.
const DefaultGraphBeta = "https://graph.microsoft.com/beta"

// maxTokenAnswer bounds an answer of the identity platform.
const maxTokenAnswer = 64 << 10

// Errors of the sign-in and of the tokens.
var (
	// ErrNotConfigured is a Config without a client id.
	ErrNotConfigured = errors.New("graph: no Microsoft 365 app is configured (client id)")
	// ErrClientID and ErrTenant are an app whose client id or tenant is not one: nothing is sent to Microsoft.
	ErrClientID = errors.New("graph: the client id is the app's id, a GUID")
	ErrTenant   = errors.New("graph: the tenant is its id (a GUID), its domain, organizations or common")
	// ErrMailbox is a shared mailbox whose address is not one: nothing is sent to Microsoft.
	ErrMailbox = errors.New("graph: the shared mailbox is named by its e-mail address")
	// ErrMailboxRefused is a shared mailbox Graph does not open for the person who signed in: they have no access to
	// it, or there is none with that address. It is migrate.Fatal, with the reason mailbox_refused.
	ErrMailboxRefused error = mailboxRefused{}
	// ErrSignInRevoked is a refresh token the identity platform no longer takes (revoked, expired, the password
	// changed, consent withdrawn): a new sign-in is needed, and no retry mends it. It is migrate.Fatal, with the
	// reason sign_in_revoked.
	ErrSignInRevoked error = revoked{}
	// ErrUnavailable is the identity platform or Graph not answering as it should; a later try may work.
	ErrUnavailable = errors.New("graph: Microsoft 365 is not answering as it should")
)

type mailboxRefused struct{}

func (mailboxRefused) Error() string {
	return "graph: the shared mailbox does not open for the person who signed in"
}
func (mailboxRefused) FatalReason() string { return "mailbox_refused" }

type revoked struct{}

func (revoked) Error() string       { return "graph: the sign-in is no longer valid; sign in again" }
func (revoked) FatalReason() string { return "sign_in_revoked" }

var (
	clientIDForm = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	tenantForm   = regexp.MustCompile(`^(?:[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}|[a-z0-9][a-z0-9.-]{0,252})$`)
)

// Config is the app registered in Microsoft Entra (a public client: no secret, no redirect address) and where the
// identity platform and Graph are; tests point Authority and Graph at a fake server.
type Config struct {
	ClientID string
	// Tenant is the Entra tenant's id or domain, DefaultTenant when empty.
	Tenant string
	// Authority, Graph and GraphBeta default to Microsoft's; HTTP to a client with a 60 s timeout per request.
	Authority, Graph, GraphBeta string
	HTTP                        *http.Client
	// Archive is a sign-in or an import that reads the Online Archive too, at Graph's beta address (a Microsoft
	// preview): the sign-in and the tokens ask ArchiveScope instead of Scope. Off, nothing is asked of the beta
	// address, and the import is as it was.
	Archive bool
	// Contacts is a sign-in or an import that brings the contacts too (#1147 S4): the sign-in and the tokens ask
	// ContactsPermission besides. Off, the scope is as it was, and so is a refresh of an import signed in before.
	Contacts bool
	// Calendar is a sign-in or an import that brings the calendars too (#1697 S4): the sign-in and the tokens ask
	// CalendarsPermission besides. Off, the scope is as it was, as for Contacts.
	Calendar bool
	// Notes is a sign-in or an import that brings the notes too (#1697 S2b): the sign-in and the tokens ask
	// NotesPermission besides. Off, the scope is as it was, as for Contacts.
	Notes bool
	// Mailbox is the address of the shared mailbox a sign-in or an import reads instead of the person's own (#1855):
	// the sign-in and the tokens ask SharedMailPermission besides. Empty, it is the person's own, as it was.
	Mailbox string
	// Now is the clock (time.Now when nil); Sleep waits (a timer when nil). Tests set both.
	Now   func() time.Time
	Sleep func(ctx context.Context, d time.Duration) error
}

// WithApp is c with another app, checked: the sign-in's or the import's own instead of the installation's. The
// tenant goes with the client id, so an empty one is DefaultTenant and never c's; without a client id it is
// ErrClientID, not c's app.
func (c Config) WithApp(clientID, tenant string) (Config, error) {
	if clientID == "" {
		return c, ErrClientID
	}
	c.ClientID, c.Tenant = clientID, tenant
	return c.Check()
}

// Check fills in the defaults and checks the settings.
func (c Config) Check() (Config, error) {
	if c.ClientID == "" {
		return c, ErrNotConfigured
	}
	if !clientIDForm.MatchString(c.ClientID) {
		return c, ErrClientID
	}
	if c.Tenant == "" {
		c.Tenant = DefaultTenant
	}
	if !tenantForm.MatchString(c.Tenant) {
		return c, ErrTenant
	}
	if c.Mailbox != "" && !accountForm.MatchString(c.Mailbox) {
		return c, ErrMailbox
	}
	if c.Authority == "" {
		c.Authority = DefaultAuthority
	}
	if c.Graph == "" {
		c.Graph = DefaultGraph
	}
	if c.GraphBeta == "" {
		c.GraphBeta = DefaultGraphBeta
	}
	for _, u := range []string{c.Authority, c.Graph, c.GraphBeta} {
		p, err := url.Parse(u)
		if err != nil || p.Host == "" || p.User != nil || p.RawQuery != "" || p.Fragment != "" || (p.Scheme != "https" && !(p.Scheme == "http" && loopback(p.Hostname()))) {
			return c, errors.New("graph: the identity and Graph addresses are https (http only on a loopback address, for tests)")
		}
	}
	c.Authority, c.Graph, c.GraphBeta = strings.TrimRight(c.Authority, "/"), strings.TrimRight(c.Graph, "/"), strings.TrimRight(c.GraphBeta, "/")
	if c.HTTP == nil {
		c.HTTP = &http.Client{Timeout: 60 * time.Second, CheckRedirect: noRedirect}
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.Sleep == nil {
		c.Sleep = sleep
	}
	return c, nil
}

func loopback(host string) bool { return host == "127.0.0.1" || host == "::1" || host == "localhost" }

// mailbox is the Graph address of the mailbox whose mail is read: the signed-in person's own, or the shared one.
func (c Config) mailbox() string {
	if c.Mailbox != "" {
		return c.Graph + "/users/" + url.PathEscape(c.Mailbox)
	}
	return c.Graph + "/me"
}

// scope is what the sign-in and the tokens ask for: Scope, and the archive's, the contacts', the calendars', the
// notes' and the shared mailbox's permission when asked.
func (c Config) scope() string {
	s := Scope
	if c.Archive {
		s = ArchiveScope
	}
	if c.Contacts {
		s += " " + ContactsPermission
	}
	if c.Calendar {
		s += " " + CalendarsPermission
	}
	if c.Notes {
		s += " " + NotesPermission
	}
	if c.Mailbox != "" {
		s += " " + SharedMailPermission
	}
	return s
}

// noRedirect keeps the bearer token on the host it was meant for.
func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (c Config) tokenURL(path string) string {
	return c.Authority + "/" + url.PathEscape(c.Tenant) + "/oauth2/v2.0/" + path
}

// SignIn is a device sign-in under way: the person enters UserCode at VerificationURI before Expires. DeviceCode is
// the handle only the control plane keeps, sealed; Interval is how often to ask.
type SignIn struct {
	UserCode, VerificationURI string
	Expires                   time.Time
	ExpiresIn, Interval       time.Duration
	DeviceCode                string
}

// The answers PollSignIn gives.
type SignInState string

// The states of a sign-in.
const (
	SignInPending  SignInState = "pending"
	SignInApproved SignInState = "approved"
	SignInDeclined SignInState = "declined"
	SignInExpired  SignInState = "expired"
	SignInRefused  SignInState = "refused"
	// SignInConsentRequired is a sign-in Microsoft ended because an administrator of the organisation has to consent to
	// a permission the app asks for first (#1117): User.Read.All, which an Online Archive import asks, always needs it.
	SignInConsentRequired SignInState = "consent_required"
)

// consentCodes are the identity platform's error codes (error_codes, the number of an AADSTS message) that mean an
// administrator's consent is needed: 65001 the consent is not given, 90094 the permission needs an administrator,
// 90095 an administrator's approval has been asked for.
var consentCodes = map[int]bool{65001: true, 90094: true, 90095: true}

// consentNeeded reports whether a token answer says an administrator has to consent first.
func consentNeeded(data []byte) bool {
	var w struct {
		Error      string `json:"error"`
		ErrorCodes []int  `json:"error_codes"`
	}
	if json.Unmarshal(data, &w) != nil {
		return false
	}
	if w.Error == "consent_required" {
		return true
	}
	for _, c := range w.ErrorCodes {
		if consentCodes[c] {
			return true
		}
	}
	return false
}

// Grant is what an approved sign-in gives: the refresh token, and the account that signed in ("" when the identity
// platform does not say).
type Grant struct {
	RefreshToken string
	Account      string
}

// BeginSignIn starts a device sign-in.
func BeginSignIn(ctx context.Context, cfg Config) (SignIn, error) {
	cfg, err := cfg.Check()
	if err != nil {
		return SignIn{}, err
	}
	status, data, err := postForm(ctx, cfg, cfg.tokenURL("devicecode"), url.Values{"client_id": {cfg.ClientID}, "scope": {cfg.scope()}})
	if err != nil {
		return SignIn{}, err
	}
	if status != http.StatusOK {
		return SignIn{}, fmt.Errorf("%w: the sign-in did not start (status %d, %s)", ErrUnavailable, status, oauthError(data))
	}
	var w struct {
		DeviceCode      string `json:"device_code"`
		UserCode        string `json:"user_code"`
		VerificationURI string `json:"verification_uri"`
		ExpiresIn       int    `json:"expires_in"`
		Interval        int    `json:"interval"`
	}
	if json.Unmarshal(data, &w) != nil || w.DeviceCode == "" || len(w.DeviceCode) > 4096 || !userCodeForm.MatchString(w.UserCode) ||
		!strings.HasPrefix(w.VerificationURI, "https://") || len(w.VerificationURI) > 255 || w.ExpiresIn <= 0 {
		return SignIn{}, fmt.Errorf("%w: a sign-in answer that cannot be used", ErrUnavailable)
	}
	interval := time.Duration(min(max(w.Interval, 1), 60)) * time.Second
	life := time.Duration(min(w.ExpiresIn, 3600)) * time.Second
	return SignIn{UserCode: w.UserCode, VerificationURI: w.VerificationURI, Expires: cfg.Now().Add(life), ExpiresIn: life,
		Interval: interval, DeviceCode: w.DeviceCode}, nil
}

var userCodeForm = regexp.MustCompile(`^[A-Za-z0-9-]{4,32}$`)

// PollSignIn asks whether the person approved the sign-in of deviceCode. The grant is set only when approved.
func PollSignIn(ctx context.Context, cfg Config, deviceCode string) (SignInState, Grant, error) {
	cfg, err := cfg.Check()
	if err != nil {
		return "", Grant{}, err
	}
	if deviceCode == "" || len(deviceCode) > 4096 {
		return SignInRefused, Grant{}, nil
	}
	status, data, err := postForm(ctx, cfg, cfg.tokenURL("token"), url.Values{
		"grant_type": {"urn:ietf:params:oauth:grant-type:device_code"}, "client_id": {cfg.ClientID}, "device_code": {deviceCode},
	})
	if err != nil {
		return "", Grant{}, err
	}
	if status == http.StatusOK {
		tok, err := decodeToken(data)
		if err != nil {
			return "", Grant{}, err
		}
		if tok.RefreshToken == "" {
			return SignInRefused, Grant{}, nil // offline_access was not granted: nothing to import with
		}
		return SignInApproved, Grant{RefreshToken: tok.RefreshToken, Account: tok.account()}, nil
	}
	if consentNeeded(data) {
		return SignInConsentRequired, Grant{}, nil
	}
	switch oauthError(data) {
	case "authorization_pending", "slow_down":
		return SignInPending, Grant{}, nil
	case "authorization_declined", "access_denied":
		return SignInDeclined, Grant{}, nil
	case "expired_token", "code_expired", "bad_verification_code":
		return SignInExpired, Grant{}, nil
	case "invalid_grant", "invalid_client", "unauthorized_client", "invalid_scope", "invalid_request":
		return SignInRefused, Grant{}, nil
	}
	if status >= 500 || status == http.StatusTooManyRequests {
		return "", Grant{}, fmt.Errorf("%w: status %d", ErrUnavailable, status)
	}
	return SignInRefused, Grant{}, nil
}

type wireToken struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int    `json:"expires_in"`
	IDToken      string `json:"id_token"`
}

func decodeToken(data []byte) (wireToken, error) {
	var w wireToken
	if json.Unmarshal(data, &w) != nil || w.AccessToken == "" || len(w.AccessToken) > 16384 || len(w.RefreshToken) > 16384 {
		return wireToken{}, fmt.Errorf("%w: a token answer that cannot be used", ErrUnavailable)
	}
	return w, nil
}

// account is who signed in, from the id token's claims. The id token came straight from the identity platform over
// TLS in answer to this client, so its signature is not checked (OpenID Connect Core 3.1.3.7); it names, it grants
// nothing.
func (w wireToken) account() string {
	parts := strings.Split(w.IDToken, ".")
	if len(parts) != 3 {
		return ""
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return ""
	}
	var claims struct {
		PreferredUsername string `json:"preferred_username"`
		Email             string `json:"email"`
		UPN               string `json:"upn"`
	}
	if json.Unmarshal(payload, &claims) != nil {
		return ""
	}
	for _, a := range []string{claims.PreferredUsername, claims.Email, claims.UPN} {
		if a = strings.ToLower(strings.TrimSpace(a)); accountForm.MatchString(a) {
			return a
		}
	}
	return ""
}

var accountForm = regexp.MustCompile(`^[a-z0-9._%+'!#$&*/=?^{|}~-]{1,64}@[a-z0-9.-]{1,189}$`)

// oauthError is the error code of an OAuth error answer ("" when there is none): a code from a fixed list of
// letters and underscores, never the description, which may quote what was sent.
func oauthError(data []byte) string {
	var w struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(data, &w) != nil || len(w.Error) > 64 || !oauthCodeForm.MatchString(w.Error) {
		return ""
	}
	return w.Error
}

var oauthCodeForm = regexp.MustCompile(`^[a-z_]+$`)

func postForm(ctx context.Context, cfg Config, u string, form url.Values) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, strings.NewReader(form.Encode()))
	if err != nil {
		return 0, nil, errors.New("graph: a bad identity address")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := cfg.HTTP.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return 0, nil, ctx.Err()
		}
		return 0, nil, fmt.Errorf("%w: the identity platform cannot be reached", ErrUnavailable)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxTokenAnswer+1))
	if err != nil || len(data) > maxTokenAnswer {
		return 0, nil, fmt.Errorf("%w: the identity platform's answer could not be read", ErrUnavailable)
	}
	return resp.StatusCode, data, nil
}

// Tokens hands out access tokens for one import's run, from its refresh token: refreshed a minute before they
// expire, or at once after Graph refused one. A refresh token the identity platform rotates is kept for the rest of
// the run, in memory only.
type Tokens struct {
	cfg Config

	mu      sync.Mutex
	refresh string
	access  string
	expires time.Time
	revoked bool // the identity platform refused the refresh token: asked no more
}

// NewTokens makes the access tokens of a refresh token.
func NewTokens(cfg Config, refreshToken string) (*Tokens, error) {
	cfg, err := cfg.Check()
	if err != nil {
		return nil, err
	}
	if refreshToken == "" {
		return nil, ErrSignInRevoked
	}
	return &Tokens{cfg: cfg, refresh: refreshToken}, nil
}

// Access is a valid access token. stale is one Graph refused: a token still the same is refreshed.
func (t *Tokens) Access(ctx context.Context, stale string) (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.revoked {
		return "", ErrSignInRevoked
	}
	if t.access != "" && t.access != stale && t.cfg.Now().Before(t.expires) {
		return t.access, nil
	}
	status, data, err := postForm(ctx, t.cfg, t.cfg.tokenURL("token"), url.Values{
		"grant_type": {"refresh_token"}, "client_id": {t.cfg.ClientID}, "refresh_token": {t.refresh}, "scope": {t.cfg.scope()},
	})
	if err != nil {
		return "", err
	}
	if status != http.StatusOK {
		switch oauthError(data) {
		case "invalid_grant", "interaction_required", "consent_required", "invalid_client", "unauthorized_client":
			t.revoked, t.access = true, ""
			return "", ErrSignInRevoked
		}
		return "", fmt.Errorf("%w: a token refresh answered status %d", ErrUnavailable, status)
	}
	tok, err := decodeToken(data)
	if err != nil {
		return "", err
	}
	life := time.Duration(min(max(tok.ExpiresIn, 120), 86400)) * time.Second
	t.access, t.expires = tok.AccessToken, t.cfg.Now().Add(life-time.Minute)
	if tok.RefreshToken != "" {
		t.refresh = tok.RefreshToken
	}
	return t.access, nil
}
