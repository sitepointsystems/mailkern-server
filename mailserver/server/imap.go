// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"strings"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/acme"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/controlplane"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/directory"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/imapd"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

const (
	envIMAPAddr  = "MK_MAIL_IMAP_ADDR"
	envIMAPSAddr = "MK_MAIL_IMAPS_ADDR"
	envTLSCert   = "MK_MAIL_TLS_CERT_FILE"
	envTLSKey    = "MK_MAIL_TLS_KEY_FILE"
)

// fileLogins checks IMAP logins against the mailbox file.
type fileLogins struct{ dir *directory.Directory }

func (f fileLogins) Authenticate(_ context.Context, username, password string, _ netip.Addr) (imapd.Account, error) {
	mb, ok := f.dir.Authenticate(username, password)
	if !ok {
		return imapd.Account{}, imapd.ErrBadLogin
	}
	return imapd.Account{Address: strings.ToLower(username), Tenant: mb.Tenant, Mailbox: mb}, nil
}

// controlPlaneLogins checks IMAP logins with the control plane's /internal/v1/auth, protocol "imap".
type controlPlaneLogins struct{ client *controlplane.Client }

func (c controlPlaneLogins) Authenticate(ctx context.Context, username, password string, remote netip.Addr) (imapd.Account, error) {
	ip := ""
	if remote.IsValid() {
		ip = remote.String()
	}
	m, err := c.client.Auth(ctx, username, password, "imap", ip)
	var refused *controlplane.Refused
	switch {
	case err == nil && m.Paused:
		return imapd.Account{}, &imapd.Refused{Reason: "mailbox_paused"}
	case err == nil:
		return imapd.Account{Address: m.Address, Tenant: m.TenantID, Mailbox: m.Store}, nil
	case errors.Is(err, controlplane.ErrBadLogin):
		return imapd.Account{}, imapd.ErrBadLogin
	case errors.As(err, &refused):
		return imapd.Account{}, &imapd.Refused{Reason: refused.Code}
	default:
		return imapd.Account{}, imapd.ErrUnavailable
	}
}

// imapListener is one IMAP listener, open and ready to serve.
type imapListener struct {
	name   string // "imap" or "imaps", for /healthz
	server *imapd.Server
	ln     net.Listener
}

// imapListeners opens the IMAP listeners that are on: 143 with STARTTLS (MK_MAIL_IMAP_ADDR) and 993 with implicit
// TLS (MK_MAIL_IMAPS_ADDR). Both are off unless set. Either needs the certificate, since a password is never taken
// without TLS, and the mailbox file or the control plane for the logins. st may be nil when the store cannot be
// opened: logins then answer NO [UNAVAILABLE].
func imapListeners(getenv func(string) string, hostname string, logins imapd.Authenticator, st *store.Store, certs *acme.Manager, log *slog.Logger) ([]imapListener, error) {
	addrs := []struct{ name, env string }{{"imap", envIMAPAddr}, {"imaps", envIMAPSAddr}}
	var on []struct{ name, env, addr string }
	for _, a := range addrs {
		if v := getenv(a.env); v != "" && v != off {
			if _, _, err := net.SplitHostPort(v); err != nil {
				return nil, fmt.Errorf("%s %q is not host:port or off: %w", a.env, v, err)
			}
			on = append(on, struct{ name, env, addr string }{a.name, a.env, v})
		}
	}
	if len(on) == 0 {
		return nil, nil
	}
	if logins == nil {
		return nil, fmt.Errorf("IMAP needs SMTP on and %s or %s for its logins", envMailboxes, envControlPlane)
	}
	tlsCfg, err := loadTLS(getenv, "IMAP", certs)
	if err != nil {
		return nil, err
	}

	var out []imapListener
	closeAll := func() {
		for _, l := range out {
			_ = l.ln.Close()
		}
	}
	for _, o := range on {
		cfg := imapd.DefaultConfig(hostname)
		cfg.TLS = tlsCfg
		cfg.ImplicitTLS = o.name == "imaps"
		srv, err := imapd.New(cfg, logins, st, log)
		if err != nil {
			closeAll()
			return nil, err
		}
		if len(out) > 0 {
			// 143 and 993 are one budget for failed logins and for sessions per mailbox.
			out[0].server.ShareLimits(srv)
		}
		ln, err := net.Listen("tcp", o.addr)
		if err != nil {
			closeAll()
			return nil, fmt.Errorf("cannot listen on %s %q: %w", o.env, o.addr, err)
		}
		out = append(out, imapListener{name: o.name, server: srv, ln: ln})
	}
	return out, nil
}
