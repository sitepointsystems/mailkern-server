// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"strings"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/acme"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/controlplane"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/directory"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/smtpd"
)

// Submission (M2.1): 587 with STARTTLS (MK_MAIL_SUBMISSION_ADDR) and 465 with implicit TLS
// (MK_MAIL_SUBMISSIONS_ADDR). Both are off unless set, and both need SMTP on (they hand messages to its spool),
// the mailbox file or the control plane for the logins, and the certificate.
const (
	envSubmissionAddr  = "MK_MAIL_SUBMISSION_ADDR"
	envSubmissionsAddr = "MK_MAIL_SUBMISSIONS_ADDR"
)

// fileSubmitLogins checks submission logins against the mailbox file.
type fileSubmitLogins struct{ dir *directory.Directory }

func (f fileSubmitLogins) Authenticate(_ context.Context, username, password string, _ netip.Addr) (smtpd.Account, error) {
	mb, ok := f.dir.Authenticate(username, password)
	if !ok {
		return smtpd.Account{}, smtpd.ErrBadLogin
	}
	return smtpd.Account{Address: strings.ToLower(username), Tenant: mb.Tenant}, nil
}

// controlPlaneSubmitLogins checks submission logins with the control plane's /internal/v1/auth, protocol
// "smtp": a mailbox that may not use SMTP is refused there. An API key with smtp:send as the password logs in too
// (M2.8, the logins Haraka took), with any user name.
type controlPlaneSubmitLogins struct{ client *controlplane.Client }

func (c controlPlaneSubmitLogins) Authenticate(ctx context.Context, username, password string, remote netip.Addr) (smtpd.Account, error) {
	ip := ""
	if remote.IsValid() {
		ip = remote.String()
	}
	m, key, err := c.client.SubmissionAuth(ctx, username, password, ip)
	var refused *controlplane.Refused
	switch {
	case err == nil && key != nil:
		// the policy for the mail it sends (V4) comes with the answer, as the auth answer's virus_policy
		return smtpd.Account{APIKey: key.KeyID, Tenant: key.TenantID, AnyDomain: key.AnyDomain, Domains: key.Domains, Virus: &key.VirusSent}, nil
	case err == nil && m.Paused:
		return smtpd.Account{}, &smtpd.Refused{Reason: "mailbox_paused"}
	case err == nil:
		return smtpd.Account{Address: m.Address, Aliases: m.Aliases, Tenant: m.TenantID, Virus: &m.VirusSent, SendLimitHour: m.SendLimitHour,
			StoreTenant: m.Store.Tenant, StoreMailbox: m.Store.ID}, nil
	case errors.Is(err, controlplane.ErrBadLogin):
		return smtpd.Account{}, smtpd.ErrBadLogin
	case errors.As(err, &refused):
		return smtpd.Account{}, &smtpd.Refused{Reason: refused.Code}
	default:
		return smtpd.Account{}, errors.New("the control plane cannot check logins now")
	}
}

// submissionListener is one submission listener, open and ready to serve.
type submissionListener struct {
	name   string // "submission" (587) or "submissions" (465), for /healthz
	server *smtpd.Server
	ln     net.Listener
}

// loadTLS is the TLS config IMAP, POP3 and submission use: the ACME client's certificate when it is on (M1.21), else
// the files, else the PEM text in the environment (#663, tlspem.go). The error names the settings, never their
// contents.
func loadTLS(getenv func(string) string, what string, certs *acme.Manager) (*tls.Config, error) {
	if certs != nil {
		return certs.TLSConfig(), nil
	}
	cert, err := fileOrEnvCertificate(getenv, what)
	if err != nil {
		return nil, err
	}
	return &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}, nil
}

// submissionListeners opens the submission listeners that are on. recipients and deliverer are SMTP's: a
// submitted message goes through the same spool and delivery as received mail.
func submissionListeners(getenv func(string) string, hostname string, logins smtpd.Authenticator, recipients smtpd.Recipients,
	deliverer smtpd.Deliverer, outbound smtpd.Outbound, certs *acme.Manager, log *slog.Logger) ([]submissionListener, error) {
	addrs := []struct{ name, env string }{{"submission", envSubmissionAddr}, {"submissions", envSubmissionsAddr}}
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
	if logins == nil || recipients == nil || deliverer == nil {
		return nil, fmt.Errorf("submission needs SMTP on and %s or %s for its logins", envMailboxes, envControlPlane)
	}
	tlsCfg, err := loadTLS(getenv, "submission", certs)
	if err != nil {
		return nil, err
	}
	var out []submissionListener
	closeAll := func() {
		for _, l := range out {
			_ = l.ln.Close()
		}
	}
	for _, o := range on {
		cfg := smtpd.DefaultSubmissionConfig(hostname, o.name == "submissions")
		cfg.TLS = tlsCfg
		srv, err := smtpd.NewSubmission(cfg, logins, recipients, deliverer, log)
		if err != nil {
			closeAll()
			return nil, err
		}
		if outbound != nil {
			srv.SetOutbound(outbound)
		}
		if len(out) > 0 {
			// 587 and 465 are one budget for failed logins.
			out[0].server.ShareLimits(srv)
		}
		ln, err := net.Listen("tcp", o.addr)
		if err != nil {
			closeAll()
			return nil, fmt.Errorf("cannot listen on %s %q: %w", o.env, o.addr, err)
		}
		out = append(out, submissionListener{name: o.name, server: srv, ln: ln})
	}
	return out, nil
}
