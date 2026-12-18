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
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/pop3d"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

const (
	envPOP3Addr  = "MK_MAIL_POP3_ADDR"
	envPOP3SAddr = "MK_MAIL_POP3S_ADDR"
)

// filePOP3Logins checks POP3 logins against the mailbox file.
type filePOP3Logins struct{ dir *directory.Directory }

func (f filePOP3Logins) Authenticate(_ context.Context, username, password string, _ netip.Addr) (pop3d.Account, error) {
	mb, ok := f.dir.Authenticate(username, password)
	if !ok {
		return pop3d.Account{}, pop3d.ErrBadLogin
	}
	return pop3d.Account{Address: strings.ToLower(username), Tenant: mb.Tenant, Mailbox: mb}, nil
}

// controlPlanePOP3Logins checks POP3 logins with the control plane's /internal/v1/auth, protocol "pop3", so a
// mailbox with POP3 turned off is refused.
type controlPlanePOP3Logins struct{ client *controlplane.Client }

func (c controlPlanePOP3Logins) Authenticate(ctx context.Context, username, password string, remote netip.Addr) (pop3d.Account, error) {
	ip := ""
	if remote.IsValid() {
		ip = remote.String()
	}
	m, err := c.client.Auth(ctx, username, password, "pop3", ip)
	var refused *controlplane.Refused
	switch {
	case err == nil && m.Paused:
		return pop3d.Account{}, &pop3d.Refused{Reason: "mailbox_paused"}
	case err == nil:
		return pop3d.Account{Address: m.Address, Tenant: m.TenantID, Mailbox: m.Store}, nil
	case errors.Is(err, controlplane.ErrBadLogin):
		return pop3d.Account{}, pop3d.ErrBadLogin
	case errors.As(err, &refused):
		return pop3d.Account{}, &pop3d.Refused{Reason: refused.Code}
	default:
		return pop3d.Account{}, pop3d.ErrUnavailable
	}
}

// pop3Listener is one POP3 listener, open and ready to serve.
type pop3Listener struct {
	name   string // "pop3" or "pop3s", for /healthz
	server *pop3d.Server
	ln     net.Listener
}

// pop3Listeners opens the POP3 listeners that are on: 110 with STLS (MK_MAIL_POP3_ADDR) and 995 with implicit TLS
// (MK_MAIL_POP3S_ADDR). Both are off unless set. Either needs the certificate, since a password is never taken
// without TLS, and the mailbox file or the control plane for the logins. st may be nil when the store cannot be
// opened: logins then answer -ERR [SYS/TEMP].
func pop3Listeners(getenv func(string) string, hostname string, logins pop3d.Authenticator, st *store.Store, certs *acme.Manager, log *slog.Logger) ([]pop3Listener, error) {
	addrs := []struct{ name, env string }{{"pop3", envPOP3Addr}, {"pop3s", envPOP3SAddr}}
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
		return nil, fmt.Errorf("POP3 needs SMTP on and %s or %s for its logins", envMailboxes, envControlPlane)
	}
	tlsCfg, err := loadTLS(getenv, "POP3", certs)
	if err != nil {
		return nil, err
	}

	var out []pop3Listener
	closeAll := func() {
		for _, l := range out {
			_ = l.ln.Close()
		}
	}
	for _, o := range on {
		cfg := pop3d.DefaultConfig(hostname)
		cfg.TLS = tlsCfg
		cfg.ImplicitTLS = o.name == "pop3s"
		srv, err := pop3d.New(cfg, logins, st, log)
		if err != nil {
			closeAll()
			return nil, err
		}
		if len(out) > 0 {
			// 110 and 995 are one budget for failed logins, and one POP3 session per mailbox over both.
			out[0].server.ShareLimits(srv)
		}
		ln, err := net.Listen("tcp", o.addr)
		if err != nil {
			closeAll()
			return nil, fmt.Errorf("cannot listen on %s %q: %w", o.env, o.addr, err)
		}
		out = append(out, pop3Listener{name: o.name, server: srv, ln: ln})
	}
	return out, nil
}
