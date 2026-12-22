// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// Browser sessions of mailbox owners (work item #687; openapi/internal.yaml, the /internal/v1/web-sessions calls;
// docs/MAILSERVER.md section 7, "Browser sign-in"). The control plane makes and keeps the sessions; mk-mail holds a
// session's token only in the browser's cookie and in the request it is checking. Nothing here is cached: the JMAP
// server caches a live check for at most a minute itself.

// The browser-session answers that are not a session.
var (
	// ErrNoSession: the token names no live session (unknown, ended or signed out). The browser signs in again.
	ErrNoSession = errors.New("controlplane: no live browser session")
	// ErrNotFound: the thing asked for (an app password) is not the session mailbox's.
	ErrNotFound = errors.New("controlplane: not found")
)

// Invalid is a refusal of what the owner filled in (422 or 409): Pointer names the field ("/current_password",
// "/new_password", "/name"), Code the reason ("wrong", "weak", "limit_reached", …), and Message a sentence for the
// owner, which the control plane writes without quoting what was sent.
type Invalid struct {
	Pointer string
	Code    string
	Message string
}

func (e *Invalid) Error() string { return "controlplane: not valid: " + e.Pointer + " " + e.Code }

// WebSession is a live browser or device session and its mailbox.
type WebSession struct {
	ID string // the session's public id, for logs
	// Device: a Mailkern app's session (#1648), which time never ends; ExpiresAt is then when its cookie runs out if
	// it is not used again (400 days), and Idle that too.
	Device    bool
	ExpiresAt time.Time // the latest it ends, however much it is used
	Idle      time.Duration
	Mailbox   Mailbox
}

// WebClient is what mk-mail tells the control plane about the client that signs in or checks (#1648): the platform of
// a Mailkern app's MailkernApp/<platform> user agent marker ("" for a browser), and the device name the app gave.
type WebClient struct {
	Platform   string
	DeviceName string
}

// WebSessionListed is one of a mailbox's live sessions in its device list (#1648), never a token.
type WebSessionListed struct {
	ID         string
	Device     bool
	Platform   string // "" when none
	DeviceName string // "" when none
	CreatedAt  time.Time
	LastSeenAt time.Time
	Current    bool // the session of the token asked with
}

// PlatformForm is a platform's form in the MailkernApp/<platform> marker and the control plane's calls.
var PlatformForm = regexp.MustCompile(`^[a-z][a-z0-9-]{0,15}$`)

// MaxDeviceName is the longest device name the control plane keeps, in characters.
const MaxDeviceName = 100

// WebAppPassword is one of the session mailbox's app passwords, never the password itself.
type WebAppPassword struct {
	ID         string
	Name       string
	LastUsedAt *time.Time
	CreatedAt  time.Time
}

// Limits of what the browser-session calls send and take.
const (
	MaxWebToken        = 128
	MaxAppPasswordName = 400 // bytes; the control plane takes 1 to 100 characters
	maxMessage         = 300
	maxAppPasswords    = 10
)

var (
	webTokenForm    = regexp.MustCompile(`^mks_[0-9a-f]{64}$`)
	appPasswordForm = regexp.MustCompile(`^map_[0-9A-Z]{26}$`)
)

// ValidWebToken reports whether s has the form of a session token, so a cookie that does not is never sent on.
func ValidWebToken(s string) bool { return webTokenForm.MatchString(s) }

type wireSessionInfo struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"` // absent from a control plane before #1648: browser
	ExpiresAt   string `json:"expires_at"`
	IdleSeconds int64  `json:"idle_seconds"`
}

type wireSessionListed struct {
	ID         string  `json:"id"`
	Kind       string  `json:"kind"`
	Platform   *string `json:"platform"`
	DeviceName *string `json:"device_name"`
	CreatedAt  string  `json:"created_at"`
	LastSeenAt string  `json:"last_seen_at"`
	Current    bool    `json:"current"`
}

// maxListedSessions: 20 devices and 20 browser sessions a mailbox.
const maxListedSessions = 40

// webClientFields are the sign-in's and the check's client fields: none for a browser, so an answer to a browser is
// exactly what it was before #1648.
func webClientFields(cl WebClient, withName bool) map[string]string {
	if !PlatformForm.MatchString(cl.Platform) {
		return nil
	}
	m := map[string]string{"platform": cl.Platform}
	if name := cleanDeviceName(cl.DeviceName); withName && name != "" {
		m["device_name"] = name
	}
	return m
}

// cleanDeviceName keeps a device name for the control plane: valid UTF-8 without control characters, trimmed, at most
// MaxDeviceName characters; "" when nothing is left.
func cleanDeviceName(s string) string {
	if !utf8.ValidString(s) {
		return ""
	}
	var b strings.Builder
	n := 0
	for _, r := range strings.TrimSpace(s) {
		if n == MaxDeviceName {
			break
		}
		if r < 0x20 || r == 0x7f {
			r = ' '
		}
		b.WriteRune(r)
		n++
	}
	return strings.TrimSpace(b.String())
}

type wireWebSession struct {
	Token   string          `json:"token,omitempty"`
	Session wireSessionInfo `json:"session"`
	Mailbox json.RawMessage `json:"mailbox"`
}

type wireAppPassword struct {
	ID         string  `json:"id"`
	Name       string  `json:"name"`
	LastUsedAt *string `json:"last_used_at"`
	CreatedAt  string  `json:"created_at"`
}

// WebSignIn signs a mailbox owner in with the mailbox's own password (an app password is ErrBadLogin). It gives the
// new session's token, which goes into the browser's cookie and nowhere else.
func (c *Client) WebSignIn(ctx context.Context, username, password, remoteIP string, cl WebClient) (string, WebSession, error) {
	if username == "" || password == "" || len(username) > maxAddress || len(password) > maxPassword {
		return "", WebSession{}, ErrBadLogin
	}
	fields := map[string]string{"username": username, "password": password, "remote_ip": remoteIP}
	for k, v := range webClientFields(cl, true) {
		fields[k] = v
	}
	body, _ := json.Marshal(fields)
	status, answer, err := c.do(ctx, http.MethodPost, "/internal/v1/web-sessions", body)
	switch {
	case err != nil:
		return "", WebSession{}, err
	case status == http.StatusCreated:
		token, s, err := DecodeWebSession(answer, true)
		if err == nil && !s.Mailbox.Allows("jmap") {
			err = fmt.Errorf("%w: the answer does not allow jmap", ErrUnavailable)
		}
		return token, s, err
	case status == http.StatusUnauthorized || status == http.StatusUnprocessableEntity:
		return "", WebSession{}, ErrBadLogin
	case status == http.StatusForbidden:
		return "", WebSession{}, refusal(answer)
	}
	return "", WebSession{}, fmt.Errorf("%w: status %d", ErrUnavailable, status)
}

// WebCheck gives the live session of a token and its mailbox: ErrNoSession when there is none, *Refused while the
// mailbox may not log in. A live browser session checked by a Mailkern app (cl.Platform) becomes a device session.
func (c *Client) WebCheck(ctx context.Context, token string, cl WebClient) (WebSession, error) {
	status, answer, err := c.webCall(ctx, "/internal/v1/web-sessions/check", token, webClientFields(cl, false))
	switch {
	case err != nil:
		return WebSession{}, err
	case status == http.StatusOK:
		_, s, err := DecodeWebSession(answer, false)
		if err == nil && !s.Mailbox.Allows("jmap") {
			err = fmt.Errorf("%w: the answer does not allow jmap", ErrUnavailable)
		}
		return s, err
	}
	return WebSession{}, webError(status, answer)
}

// WebSignOut ends the token's session; a token with no live session is no error.
func (c *Client) WebSignOut(ctx context.Context, token string) error {
	if !ValidWebToken(token) {
		return nil
	}
	status, answer, err := c.webCall(ctx, "/internal/v1/web-sessions/sign-out", token, nil)
	switch {
	case err != nil:
		return err
	case status == http.StatusNoContent:
		return nil
	}
	return webError(status, answer)
}

// WebChangePassword changes the session mailbox's password, the current one asked again (*Invalid on
// "/current_password" when it is wrong). It returns how many of the mailbox's other sessions ended.
func (c *Client) WebChangePassword(ctx context.Context, token, current, next string) (int, error) {
	if current == "" || len(current) > maxPassword {
		return 0, &Invalid{Pointer: "/current_password", Code: "wrong", Message: "The current password is wrong."}
	}
	if next == "" || len(next) > maxPassword {
		return 0, &Invalid{Pointer: "/new_password", Code: "length", Message: "The new password must be 12 to 1024 bytes long."}
	}
	status, answer, err := c.webCall(ctx, "/internal/v1/web-sessions/password", token, map[string]string{"current_password": current, "new_password": next})
	switch {
	case err != nil:
		return 0, err
	case status == http.StatusOK:
		var w struct {
			Ended *int `json:"web_sessions_ended"`
		}
		if err := decodeStrict(answer, &w); err != nil || w.Ended == nil || *w.Ended < 0 {
			return 0, fmt.Errorf("%w: a bad password answer", ErrUnavailable)
		}
		return *w.Ended, nil
	}
	return 0, webError(status, answer)
}

// WebAppPasswords lists the session mailbox's app passwords, newest first.
func (c *Client) WebAppPasswords(ctx context.Context, token string) ([]WebAppPassword, error) {
	status, answer, err := c.webCall(ctx, "/internal/v1/web-sessions/app-passwords/list", token, nil)
	switch {
	case err != nil:
		return nil, err
	case status == http.StatusOK:
		var w struct {
			List []wireAppPassword `json:"app_passwords"`
		}
		if err := decodeStrict(answer, &w); err != nil || w.List == nil || len(w.List) > maxAppPasswords {
			return nil, fmt.Errorf("%w: a bad app password list", ErrUnavailable)
		}
		out := make([]WebAppPassword, 0, len(w.List))
		for _, a := range w.List {
			p, err := decodeAppPassword(a)
			if err != nil {
				return nil, err
			}
			out = append(out, p)
		}
		return out, nil
	}
	return nil, webError(status, answer)
}

// WebCreateAppPassword makes an app password for the session's mailbox, the current password asked again (#1778):
// *Invalid on "/current_password" with the code "wrong" when it is wrong and "required" when none is given. The new
// password is in this answer only. A control plane of another version refuses the field itself, which says nothing
// about the password: nothing is made, and that is ErrUnavailable.
func (c *Client) WebCreateAppPassword(ctx context.Context, token, current, name string) (WebAppPassword, string, error) {
	if current == "" {
		return WebAppPassword{}, "", &Invalid{Pointer: "/current_password", Code: "required", Message: "Give your current password."}
	}
	if len(current) > maxPassword {
		return WebAppPassword{}, "", &Invalid{Pointer: "/current_password", Code: "wrong", Message: "The current password is wrong."}
	}
	if name == "" || len(name) > MaxAppPasswordName || !utf8.ValidString(name) {
		return WebAppPassword{}, "", &Invalid{Pointer: "/name", Code: "length", Message: "Give the app password a name of 1 to 100 characters."}
	}
	status, answer, err := c.webCall(ctx, "/internal/v1/web-sessions/app-passwords/create", token, map[string]string{"current_password": current, "name": name})
	switch {
	case err != nil:
		return WebAppPassword{}, "", err
	case status == http.StatusCreated:
		var w struct {
			AppPassword wireAppPassword `json:"app_password"`
			Password    string          `json:"password"`
		}
		if err := decodeStrict(answer, &w); err != nil || len(w.Password) != 24 || !printable(w.Password) {
			return WebAppPassword{}, "", fmt.Errorf("%w: a bad app password answer", ErrUnavailable)
		}
		p, err := decodeAppPassword(w.AppPassword)
		return p, w.Password, err
	}
	err = webError(status, answer)
	var inv *Invalid
	if errors.As(err, &inv) && inv.Pointer == "/current_password" && inv.Code != "wrong" {
		err = fmt.Errorf("%w: the control plane does not take the current password (%s)", ErrUnavailable, inv.Code)
	}
	return WebAppPassword{}, "", err
}

// WebRevokeAppPassword revokes one of the session mailbox's app passwords: ErrNotFound for any other id.
func (c *Client) WebRevokeAppPassword(ctx context.Context, token, id string) error {
	if !appPasswordForm.MatchString(id) {
		return ErrNotFound
	}
	status, answer, err := c.webCall(ctx, "/internal/v1/web-sessions/app-passwords/revoke", token, map[string]string{"id": id})
	switch {
	case err != nil:
		return err
	case status == http.StatusNoContent:
		return nil
	}
	return webError(status, answer)
}

// WebSessions lists the session mailbox's live sessions (#1648): devices first, each by last use, then browsers.
func (c *Client) WebSessions(ctx context.Context, token string) ([]WebSessionListed, error) {
	status, answer, err := c.webCall(ctx, "/internal/v1/web-sessions/list", token, nil)
	switch {
	case err != nil:
		return nil, err
	case status == http.StatusOK:
		var w struct {
			List []wireSessionListed `json:"sessions"`
		}
		if err := decodeStrict(answer, &w); err != nil || w.List == nil || len(w.List) > maxListedSessions {
			return nil, fmt.Errorf("%w: a bad session list", ErrUnavailable)
		}
		out := make([]WebSessionListed, 0, len(w.List))
		for _, s := range w.List {
			l, err := decodeListed(s)
			if err != nil {
				return nil, err
			}
			out = append(out, l)
		}
		return out, nil
	}
	return nil, webError(status, answer)
}

// WebEndSession signs one session of the session mailbox out (#1648): ErrNotFound for an id that is not one of its
// live sessions.
func (c *Client) WebEndSession(ctx context.Context, token, id string) error {
	if !validID(id, "wss") {
		return ErrNotFound
	}
	status, answer, err := c.webCall(ctx, "/internal/v1/web-sessions/end", token, map[string]string{"id": id})
	switch {
	case err != nil:
		return err
	case status == http.StatusNoContent:
		return nil
	}
	return webError(status, answer)
}

func decodeListed(s wireSessionListed) (WebSessionListed, error) {
	created, err1 := time.Parse(time.RFC3339Nano, s.CreatedAt)
	seen, err2 := time.Parse(time.RFC3339Nano, s.LastSeenAt)
	if err1 != nil || err2 != nil || !validID(s.ID, "wss") || (s.Kind != "browser" && s.Kind != "device") {
		return WebSessionListed{}, fmt.Errorf("%w: a bad listed session", ErrUnavailable)
	}
	l := WebSessionListed{ID: s.ID, Device: s.Kind == "device", CreatedAt: created, LastSeenAt: seen, Current: s.Current}
	if s.Platform != nil {
		if !PlatformForm.MatchString(*s.Platform) {
			return WebSessionListed{}, fmt.Errorf("%w: a bad listed session", ErrUnavailable)
		}
		l.Platform = *s.Platform
	}
	if s.DeviceName != nil {
		l.DeviceName = cleanDeviceName(*s.DeviceName)
	}
	return l, nil
}

// webCall posts the token and the fields. A token not in the token's form is ErrNoSession without a call.
func (c *Client) webCall(ctx context.Context, path, token string, fields map[string]string) (int, []byte, error) {
	if !ValidWebToken(token) {
		return 0, nil, ErrNoSession
	}
	m := map[string]string{"token": token}
	for k, v := range fields {
		m[k] = v
	}
	body, _ := json.Marshal(m)
	return c.do(ctx, http.MethodPost, path, body)
}

// webError maps a refusal of a session call.
func webError(status int, answer []byte) error {
	switch status {
	case http.StatusUnauthorized:
		return ErrNoSession
	case http.StatusForbidden:
		return refusal(answer)
	case http.StatusNotFound:
		return ErrNotFound
	case http.StatusConflict, http.StatusUnprocessableEntity:
		return invalid(answer)
	}
	return fmt.Errorf("%w: status %d", ErrUnavailable, status)
}

func refusal(answer []byte) error {
	code, err := problemCode(answer)
	if err != nil {
		return err
	}
	return &Refused{Code: code}
}

// invalid reads a 422's first field error, or a 409's code and detail.
func invalid(answer []byte) error {
	var p struct {
		Code   string `json:"code"`
		Detail string `json:"detail"`
		Errors []struct {
			Pointer string `json:"pointer"`
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(answer, &p); err != nil || p.Code == "" {
		return fmt.Errorf("%w: not a problem answer", ErrUnavailable)
	}
	e := &Invalid{Code: p.Code, Message: p.Detail}
	if len(p.Errors) > 0 {
		e.Pointer, e.Code, e.Message = p.Errors[0].Pointer, p.Errors[0].Code, p.Errors[0].Message
	}
	if len(e.Pointer) > 64 || !printable(e.Pointer) || e.Code == "" || len(e.Code) > 64 || !printable(e.Code) {
		return fmt.Errorf("%w: a bad field error", ErrUnavailable)
	}
	if len(e.Message) > maxMessage || !utf8.ValidString(e.Message) || strings.ContainsAny(e.Message, "\r\n\x00") {
		e.Message = ""
	}
	return e
}

// DecodeWebSession reads and checks a session answer; withToken for a sign-in's, which carries the token.
func DecodeWebSession(data []byte, withToken bool) (string, WebSession, error) {
	var w wireWebSession
	if err := decodeStrict(data, &w); err != nil {
		return "", WebSession{}, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	if withToken != (w.Token != "") || (withToken && !ValidWebToken(w.Token)) {
		return "", WebSession{}, fmt.Errorf("%w: a bad session token", ErrUnavailable)
	}
	expires, err := time.Parse(time.RFC3339Nano, w.Session.ExpiresAt)
	device := w.Session.Kind == "device"
	maxIdle := int64(30 * 86400)
	if device {
		maxIdle = 400 * 86400 // a device session: the cookie's 400 days
	}
	if err != nil || !validID(w.Session.ID, "wss") || w.Session.IdleSeconds < 60 || w.Session.IdleSeconds > maxIdle ||
		(w.Session.Kind != "" && w.Session.Kind != "browser" && !device) {
		return "", WebSession{}, fmt.Errorf("%w: a bad session", ErrUnavailable)
	}
	m, err := DecodeMailbox(w.Mailbox)
	if err != nil {
		return "", WebSession{}, err
	}
	return w.Token, WebSession{ID: w.Session.ID, Device: device, ExpiresAt: expires, Idle: time.Duration(w.Session.IdleSeconds) * time.Second, Mailbox: m}, nil
}

func decodeAppPassword(a wireAppPassword) (WebAppPassword, error) {
	created, err := time.Parse(time.RFC3339Nano, a.CreatedAt)
	if err != nil || !appPasswordForm.MatchString(a.ID) || a.Name == "" || len(a.Name) > MaxAppPasswordName || !utf8.ValidString(a.Name) {
		return WebAppPassword{}, fmt.Errorf("%w: a bad app password", ErrUnavailable)
	}
	p := WebAppPassword{ID: a.ID, Name: a.Name, CreatedAt: created}
	if a.LastUsedAt != nil {
		t, err := time.Parse(time.RFC3339Nano, *a.LastUsedAt)
		if err != nil {
			return WebAppPassword{}, fmt.Errorf("%w: a bad app password", ErrUnavailable)
		}
		p.LastUsedAt = &t
	}
	return p, nil
}
