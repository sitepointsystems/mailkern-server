// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"strings"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/controlplane"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/directory"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/jmapd"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/push"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/push/apns"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/push/fcm"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/push/webpush"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/smtpd"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

const (
	envJMAPAddr     = "MK_MAIL_JMAP_ADDR"
	envJMAPURL      = "MK_MAIL_JMAP_URL"
	envVAPIDKey     = "MK_MAIL_PUSH_VAPID_PRIVATE_KEY"
	envVAPIDSubject = "MK_MAIL_PUSH_VAPID_SUBJECT"
	envAPNSKeyFile  = "MK_MAIL_PUSH_APNS_KEY_FILE"
	envAPNSKeyID    = "MK_MAIL_PUSH_APNS_KEY_ID"
	envAPNSTeamID   = "MK_MAIL_PUSH_APNS_TEAM_ID"
	envAPNSTopic    = "MK_MAIL_PUSH_APNS_TOPIC"
	envAPNSSandbox  = "MK_MAIL_PUSH_APNS_SANDBOX"
	envFCMAccount   = "MK_MAIL_PUSH_FCM_SERVICE_ACCOUNT_FILE"
)

// pushTransport is the push transport from the settings (#689): web push with the VAPID key, or nil when no key is
// set (push subscriptions are then refused and clients use the event source). APNs and FCM join it later, as more
// transports in a push.Mux. The key's value never appears in an error.
func pushTransport(getenv func(string) string) (push.Transport, string, error) {
	raw, subject := strings.TrimSpace(getenv(envVAPIDKey)), strings.TrimSpace(getenv(envVAPIDSubject))
	if raw == "" || raw == off {
		if subject != "" {
			return nil, "", fmt.Errorf("%s is set without %s", envVAPIDSubject, envVAPIDKey)
		}
		return nil, "", nil
	}
	key, err := webpush.ParsePrivateKey(raw)
	if err != nil {
		return nil, "", fmt.Errorf("%s: %w (make one with mk-admin vapid-keys)", envVAPIDKey, err)
	}
	if subject == "" {
		return nil, "", fmt.Errorf("%s needs %s, a mailto: address or https: URL the push services can reach the operator at", envVAPIDKey, envVAPIDSubject)
	}
	s, err := webpush.New(webpush.Config{PrivateKey: key, Subject: subject})
	if err != nil {
		return nil, "", fmt.Errorf("%s: %w", envVAPIDSubject, err)
	}
	return push.Mux{s}, s.PublicKey(), nil
}

// apnsSender is the APNs relay's client from the settings (#1477), or nil when no key file is set. The key is read
// from its path (a file only its owner may read); its contents are never in an error or a log. The relay sends to
// the production APNs only, unless MK_MAIL_PUSH_APNS_SANDBOX is on (development builds of the app).
func apnsSender(getenv func(string) string) (*apns.Client, bool, error) {
	file := strings.TrimSpace(getenv(envAPNSKeyFile))
	keyID, teamID, topic := strings.TrimSpace(getenv(envAPNSKeyID)), strings.TrimSpace(getenv(envAPNSTeamID)), strings.TrimSpace(getenv(envAPNSTopic))
	if file == "" || file == off {
		if keyID != "" || teamID != "" || topic != "" {
			return nil, false, fmt.Errorf("%s, %s or %s is set without %s", envAPNSKeyID, envAPNSTeamID, envAPNSTopic, envAPNSKeyFile)
		}
		return nil, false, nil
	}
	if keyID == "" || teamID == "" || topic == "" {
		return nil, false, fmt.Errorf("%s needs %s, %s and %s", envAPNSKeyFile, envAPNSKeyID, envAPNSTeamID, envAPNSTopic)
	}
	var sandbox bool
	switch v := strings.TrimSpace(getenv(envAPNSSandbox)); v {
	case "", off:
	case "on":
		sandbox = true
	default:
		return nil, false, fmt.Errorf("%s %q is not on or off", envAPNSSandbox, v)
	}
	key, err := apns.LoadKey(file)
	if err != nil {
		return nil, false, fmt.Errorf("%s: %w", envAPNSKeyFile, err)
	}
	c, err := apns.New(apns.Config{Key: key, KeyID: keyID, TeamID: teamID, Topic: topic})
	if err != nil {
		return nil, false, err
	}
	return c, sandbox, nil
}

// fcmSender is the relay's FCM client from the settings (#1504), or nil when no service-account file is set (empty
// or off). The file is read once from its path (only its owner may read it); its contents are never in an error or
// a log. The project is the file's.
func fcmSender(getenv func(string) string) (*fcm.Client, error) {
	file := strings.TrimSpace(getenv(envFCMAccount))
	if file == "" || file == off {
		return nil, nil
	}
	acct, err := fcm.LoadServiceAccount(file)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", envFCMAccount, err)
	}
	c, err := fcm.New(fcm.Config{Account: acct})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", envFCMAccount, err)
	}
	return c, nil
}

// fileJMAPLogins checks JMAP logins against the mailbox file.
type fileJMAPLogins struct{ dir *directory.Directory }

func (f fileJMAPLogins) Authenticate(_ context.Context, username, password string, _ netip.Addr) (jmapd.Account, error) {
	mb, ok := f.dir.Authenticate(username, password)
	if !ok {
		return jmapd.Account{}, jmapd.ErrBadLogin
	}
	return jmapd.Account{Address: strings.ToLower(username), Tenant: mb.Tenant, Mailbox: mb}, nil
}

// controlPlaneJMAPLogins checks JMAP logins with the control plane's /internal/v1/auth, protocol "jmap", so a
// mailbox with JMAP turned off is refused.
type controlPlaneJMAPLogins struct{ client *controlplane.Client }

func (c controlPlaneJMAPLogins) Authenticate(ctx context.Context, username, password string, remote netip.Addr) (jmapd.Account, error) {
	return jmapLogin(ctx, c.client.Auth, username, password, remote)
}

// AuthenticateAppPassword is the sign-in of the mailbox over MCP (#2268): protocol "jmap" too, with an app password only.
func (c controlPlaneJMAPLogins) AuthenticateAppPassword(ctx context.Context, username, password string, remote netip.Addr) (jmapd.Account, error) {
	return jmapLogin(ctx, c.client.AppPasswordAuth, username, password, remote)
}

func jmapLogin(ctx context.Context, check func(ctx context.Context, username, password, protocol, remoteIP string) (controlplane.Mailbox, error),
	username, password string, remote netip.Addr) (jmapd.Account, error) {
	ip := ""
	if remote.IsValid() {
		ip = remote.String()
	}
	m, err := check(ctx, username, password, "jmap", ip)
	var refused *controlplane.Refused
	switch {
	case err == nil && m.Paused:
		return jmapd.Account{}, &jmapd.Refused{Reason: "mailbox_paused"}
	case err == nil:
		return jmapd.Account{Address: m.Address, Aliases: m.Aliases, Tenant: m.TenantID, Mailbox: m.Store}, nil
	case errors.Is(err, controlplane.ErrBadLogin):
		return jmapd.Account{}, jmapd.ErrBadLogin
	case errors.As(err, &refused):
		return jmapd.Account{}, &jmapd.Refused{Reason: refused.Code}
	default:
		return jmapd.Account{}, jmapd.ErrUnavailable
	}
}

// controlPlaneWebSessions is the browser sign-in on the JMAP host (#687): the control plane's
// /internal/v1/web-sessions calls, in jmapd's terms.
type controlPlaneWebSessions struct{ client *controlplane.Client }

func webSession(s controlplane.WebSession) jmapd.WebSession {
	m := s.Mailbox
	return jmapd.WebSession{ID: s.ID, Device: s.Device, ExpiresAt: s.ExpiresAt, Idle: s.Idle,
		Account: jmapd.Account{Address: m.Address, Aliases: m.Aliases, Tenant: m.TenantID, Mailbox: m.Store}}
}

func webClient(c jmapd.WebClient) controlplane.WebClient {
	return controlplane.WebClient{Platform: c.Platform, DeviceName: c.DeviceName}
}

// webErr maps the control plane's answers to jmapd's.
func webErr(err error) error {
	var refused *controlplane.Refused
	var invalid *controlplane.Invalid
	switch {
	case err == nil:
		return nil
	case errors.Is(err, controlplane.ErrBadLogin):
		return jmapd.ErrBadLogin
	case errors.Is(err, controlplane.ErrNoSession):
		return jmapd.ErrNoSession
	case errors.Is(err, controlplane.ErrNotFound):
		return jmapd.ErrNotFound
	case errors.As(err, &refused):
		return &jmapd.Refused{Reason: refused.Code}
	case errors.As(err, &invalid):
		return &jmapd.FieldError{Field: strings.TrimPrefix(invalid.Pointer, "/"), Code: invalid.Code, Message: invalid.Message}
	}
	return jmapd.ErrUnavailable
}

func (c controlPlaneWebSessions) SignIn(ctx context.Context, username, password string, remote netip.Addr, client jmapd.WebClient) (string, jmapd.WebSession, error) {
	ip := ""
	if remote.IsValid() {
		ip = remote.String()
	}
	token, s, err := c.client.WebSignIn(ctx, username, password, ip, webClient(client))
	if err == nil && s.Mailbox.Paused {
		return "", jmapd.WebSession{}, &jmapd.Refused{Reason: "mailbox_paused"}
	}
	if err != nil {
		return "", jmapd.WebSession{}, webErr(err)
	}
	return token, webSession(s), nil
}

func (c controlPlaneWebSessions) Check(ctx context.Context, token string) (jmapd.WebSession, error) {
	s, err := c.client.WebCheck(ctx, token)
	if err == nil && s.Mailbox.Paused {
		return jmapd.WebSession{}, &jmapd.Refused{Reason: "mailbox_paused"}
	}
	if err != nil {
		return jmapd.WebSession{}, webErr(err)
	}
	return webSession(s), nil
}

func (c controlPlaneWebSessions) SignOut(ctx context.Context, token string) error {
	return webErr(c.client.WebSignOut(ctx, token))
}

func (c controlPlaneWebSessions) ChangePassword(ctx context.Context, token, current, next string) (int, error) {
	n, err := c.client.WebChangePassword(ctx, token, current, next)
	return n, webErr(err)
}

func (c controlPlaneWebSessions) AppPasswords(ctx context.Context, token string) ([]jmapd.AppPassword, error) {
	list, err := c.client.WebAppPasswords(ctx, token)
	if err != nil {
		return nil, webErr(err)
	}
	out := make([]jmapd.AppPassword, 0, len(list))
	for _, a := range list {
		out = append(out, jmapd.AppPassword{ID: a.ID, Name: a.Name, LastUsedAt: a.LastUsedAt, CreatedAt: a.CreatedAt})
	}
	return out, nil
}

func (c controlPlaneWebSessions) CreateAppPassword(ctx context.Context, token, current, name string) (jmapd.AppPassword, string, error) {
	a, password, err := c.client.WebCreateAppPassword(ctx, token, current, name)
	if err != nil {
		return jmapd.AppPassword{}, "", webErr(err)
	}
	return jmapd.AppPassword{ID: a.ID, Name: a.Name, LastUsedAt: a.LastUsedAt, CreatedAt: a.CreatedAt}, password, nil
}

func (c controlPlaneWebSessions) RevokeAppPassword(ctx context.Context, token, id string) error {
	return webErr(c.client.WebRevokeAppPassword(ctx, token, id))
}

func (c controlPlaneWebSessions) Sessions(ctx context.Context, token string) ([]jmapd.SessionListed, error) {
	list, err := c.client.WebSessions(ctx, token)
	if err != nil {
		return nil, webErr(err)
	}
	out := make([]jmapd.SessionListed, 0, len(list))
	for _, l := range list {
		s := jmapd.SessionListed{ID: l.ID, Kind: "browser", CreatedAt: l.CreatedAt, LastUsedAt: l.LastSeenAt, Current: l.Current}
		if l.Device {
			s.Kind = "device"
		}
		if l.Platform != "" {
			p := l.Platform
			s.Platform = &p
		}
		if l.DeviceName != "" {
			n := l.DeviceName
			s.DeviceName = &n
		}
		out = append(out, s)
	}
	return out, nil
}

func (c controlPlaneWebSessions) EndSession(ctx context.Context, token, id string) error {
	return webErr(c.client.WebEndSession(ctx, token, id))
}

// controlPlaneLinkedAccounts is the linked accounts over a mailbox's own JMAP session (#1060): the control plane's
// /internal/v1/linked-accounts calls, in jmapd's terms.
type controlPlaneLinkedAccounts struct {
	client *controlplane.Client
	// changed is called after a call that may have changed the accounts, before its answer (nil without the pull)
	changed func(context.Context)
}

func (c controlPlaneLinkedAccounts) Capability(ctx context.Context) (json.RawMessage, error) {
	v, err := c.client.LinkedCapability(ctx)
	if errors.Is(err, controlplane.ErrLinkedNotOffered) {
		return nil, jmapd.ErrLinkedNotOffered
	}
	return v, err
}

func (c controlPlaneLinkedAccounts) Call(ctx context.Context, acc jmapd.Account, method string, args json.RawMessage) (jmapd.LinkedAnswer, error) {
	a, err := c.client.LinkedCall(ctx, acc.Address, acc.Mailbox, method, args)
	var refused *controlplane.Refused
	switch {
	case errors.As(err, &refused):
		return jmapd.LinkedAnswer{}, &jmapd.Refused{Reason: refused.Code}
	case errors.Is(err, controlplane.ErrLinkedNotOffered):
		return jmapd.LinkedAnswer{}, jmapd.ErrLinkedNotOffered
	case err != nil:
		return jmapd.LinkedAnswer{}, err
	case a.Error != nil:
		e := a.Error
		return jmapd.LinkedAnswer{Error: &jmapd.LinkedError{Type: e.Type, Description: e.Description, Properties: e.Properties, RetryAfter: e.RetryAfter}}, nil
	}
	if c.changed != nil && (method == "LinkedAccount/set" || method == "LinkedAccount/signInStatus") {
		c.changed(ctx) // the Identities and the mail accounts are then as the answer says
	}
	return jmapd.LinkedAnswer{Response: a.Response}, nil
}

// controlPlaneAI is AI assist over a mailbox's own JMAP session (#1467): the control plane's /internal/v1/ai calls,
// in jmapd's terms. The arguments hold the user's text: they are sent, and never logged here.
type controlPlaneAI struct{ client *controlplane.Client }

func (c controlPlaneAI) Capability(ctx context.Context, acc jmapd.Account) (json.RawMessage, error) {
	v, err := c.client.AICapability(ctx, acc.Address, acc.Mailbox)
	var refused *controlplane.Refused
	if errors.As(err, &refused) {
		return nil, &jmapd.Refused{Reason: refused.Code}
	}
	return v, err
}

func (c controlPlaneAI) Call(ctx context.Context, acc jmapd.Account, method string, args json.RawMessage) (jmapd.LinkedAnswer, error) {
	a, err := c.client.AICall(ctx, acc.Address, acc.Mailbox, method, args)
	var refused *controlplane.Refused
	switch {
	case errors.As(err, &refused):
		return jmapd.LinkedAnswer{}, &jmapd.Refused{Reason: refused.Code}
	case err != nil:
		return jmapd.LinkedAnswer{}, err
	case a.Error != nil:
		e := a.Error
		return jmapd.LinkedAnswer{Error: &jmapd.LinkedError{Type: e.Type, Description: e.Description, Properties: e.Properties, RetryAfter: e.RetryAfter}}, nil
	}
	return jmapd.LinkedAnswer{Response: a.Response}, nil
}

// controlPlaneCopyRules is the calendar copy rules over a mailbox's own JMAP session (#1144 S2): the control plane's
// /internal/v1/calendar-copy-rules call, in jmapd's terms.
type controlPlaneCopyRules struct{ client *controlplane.Client }

func (c controlPlaneCopyRules) Call(ctx context.Context, acc jmapd.Account, method string, args json.RawMessage) (jmapd.LinkedAnswer, error) {
	a, err := c.client.CopyRulesCall(ctx, acc.Address, acc.Mailbox, method, args)
	var refused *controlplane.Refused
	switch {
	case errors.As(err, &refused):
		return jmapd.LinkedAnswer{}, &jmapd.Refused{Reason: refused.Code}
	case err != nil:
		return jmapd.LinkedAnswer{}, err
	case a.Error != nil:
		e := a.Error
		return jmapd.LinkedAnswer{Error: &jmapd.LinkedError{Type: e.Type, Description: e.Description, Properties: e.Properties, RetryAfter: e.RetryAfter}}, nil
	}
	return jmapd.LinkedAnswer{Response: a.Response}, nil
}

// controlPlaneSettings is a mailbox's settings document over its own JMAP session (#2236): the control plane's
// /internal/v1/mailbox-settings call, in jmapd's terms.
type controlPlaneSettings struct{ client *controlplane.Client }

func (c controlPlaneSettings) Call(ctx context.Context, acc jmapd.Account, method string, args json.RawMessage) (jmapd.LinkedAnswer, error) {
	a, err := c.client.SettingsCall(ctx, acc.Address, acc.Mailbox, method, args)
	var refused *controlplane.Refused
	switch {
	case errors.As(err, &refused):
		return jmapd.LinkedAnswer{}, &jmapd.Refused{Reason: refused.Code}
	case err != nil:
		return jmapd.LinkedAnswer{}, err
	case a.Error != nil:
		e := a.Error
		return jmapd.LinkedAnswer{Error: &jmapd.LinkedError{Type: e.Type, Description: e.Description, Properties: e.Properties, RetryAfter: e.RetryAfter}}, nil
	}
	return jmapd.LinkedAnswer{Response: a.Response}, nil
}

// jmapSubmitter sends JMAP's EmailSubmissions down the SMTP submission path (M4.4): an smtpd submission server
// that never listens, with SMTP's recipients and spool and the outbound path, so a message sent over JMAP is
// handled exactly as one sent on 587.
type jmapSubmitter struct{ srv *smtpd.Server }

// newJMAPSubmitter makes the submission path for JMAP; outbound is nil without the control plane, and then
// only local recipients are taken.
func newJMAPSubmitter(hostname string, recipients smtpd.Recipients, deliverer smtpd.Deliverer, outbound smtpd.Outbound, log *slog.Logger) (*jmapSubmitter, *smtpd.Server, error) {
	if recipients == nil || deliverer == nil {
		return nil, nil, errors.New("JMAP sending needs SMTP on")
	}
	srv, err := newSubmitPath(hostname, recipients, deliverer, outbound, log)
	if err != nil {
		return nil, nil, err
	}
	return &jmapSubmitter{srv: srv}, srv, nil
}

// newSubmitPath is a submission server that never listens, for mail the daemon sends for an account (JMAP's
// EmailSubmission, CalDAV's invitations): SMTP's recipients and spool, and the outbound path when there is one.
func newSubmitPath(hostname string, recipients smtpd.Recipients, deliverer smtpd.Deliverer, outbound smtpd.Outbound, log *slog.Logger) (*smtpd.Server, error) {
	srv, err := smtpd.New(smtpd.DefaultSubmissionConfig(hostname, false), recipients, deliverer, log)
	if err != nil {
		return nil, err
	}
	if outbound != nil {
		srv.SetOutbound(outbound)
	}
	return srv, nil
}

func (j *jmapSubmitter) Submit(ctx context.Context, acc jmapd.Account, from string, rcpts []string, msg []byte) (jmapd.SubmitOutcome, error) {
	account := smtpd.Account{Address: strings.ToLower(acc.Address), Aliases: acc.Aliases, Tenant: acc.Tenant,
		StoreTenant: acc.Mailbox.Tenant, StoreMailbox: acc.Mailbox.ID} // the store ids: an erasure takes its waiting outbound mail too (#1553)
	res, err := j.srv.Submit(ctx, smtpd.Submission{Account: account, From: strings.ToLower(from), To: rcpts, Message: msg})
	var refused *smtpd.RecipientsRefused
	var reply smtpd.Reply
	switch {
	case errors.As(err, &refused):
		r := &jmapd.SubmitRefusal{Recipients: map[string]string{}}
		for a, rp := range refused.Replies {
			r.Recipients[a] = rp.String()
			r.Temporary = r.Temporary || rp.Code < 500
		}
		return jmapd.SubmitOutcome{}, r
	case errors.As(err, &reply):
		return jmapd.SubmitOutcome{}, &jmapd.SubmitRefusal{Reply: reply.String(), Code: reply.Code, Temporary: reply.Code < 500}
	case err != nil:
		return jmapd.SubmitOutcome{}, err
	}
	return jmapd.SubmitOutcome{TraceID: res.TraceID, Local: res.Local, Outbound: res.Outbound, Spooled: res.Spooled}, nil
}

// jmapListener is the JMAP listener, open and ready to serve.
type jmapListener struct {
	server *jmapd.Server
	ln     net.Listener
}

// openJMAP opens the JMAP listener when MK_MAIL_JMAP_ADDR is set (off by default). It is plain HTTP for the proxy,
// which ends TLS on 443 and routes the mail host name's /.well-known/jmap and /jmap/ here; it serves nothing else,
// so /healthz stays on the internal port. It needs the mailbox file or the control plane for the logins.
// MK_MAIL_JMAP_URL, optional, is the https origin clients use, for the session's URLs.
func openJMAP(getenv func(string) string, logins jmapd.Authenticator, st *store.Store, log *slog.Logger) (*jmapListener, error) {
	addr := getenv(envJMAPAddr)
	if addr == "" || addr == off {
		return nil, nil
	}
	if _, _, err := net.SplitHostPort(addr); err != nil {
		return nil, fmt.Errorf("%s %q is not host:port or off: %w", envJMAPAddr, addr, err)
	}
	if logins == nil {
		return nil, fmt.Errorf("JMAP needs SMTP on and %s or %s for its logins", envMailboxes, envControlPlane)
	}
	cfg := jmapd.DefaultConfig()
	cfg.PublicURL = getenv(envJMAPURL)
	srv, err := jmapd.New(cfg, logins, st, log)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", envJMAPURL, err)
	}
	transport, appKey, err := pushTransport(getenv)
	if err != nil {
		return nil, err
	}
	if transport != nil {
		srv.SetPush(transport, appKey)
	}
	relay, sandbox, err := apnsSender(getenv)
	if err != nil {
		return nil, err
	}
	if relay != nil {
		srv.SetAPNs(relay, sandbox)
	}
	android, err := fcmSender(getenv)
	if err != nil {
		return nil, err
	}
	if android != nil {
		srv.SetFCM(android)
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("cannot listen on %s %q: %w", envJMAPAddr, addr, err)
	}
	return &jmapListener{server: srv, ln: ln}, nil
}
