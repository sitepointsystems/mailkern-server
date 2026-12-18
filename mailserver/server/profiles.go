// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"crypto/tls"
	"log/slog"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/acme"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/profilesign"
)

// profileSigning is the certificate set-up profiles are signed with (work item #728): the ACME manager's current
// one, else the configured files or PEM text (read once at the start, as the TLS listeners read them), else nil,
// and the signing call answers 503 signing_unavailable. The control plane then serves the profile unsigned.
func profileSigning(getenv func(string) string, certs *acme.Manager, log *slog.Logger) profilesign.Certificate {
	if certs != nil {
		return func() (*tls.Certificate, error) { return certs.GetCertificate(nil) }
	}
	if tlsSource(getenv, false) == tlsSourceNone {
		return nil
	}
	cert, err := fileOrEnvCertificate(getenv, "profile signing")
	if err != nil {
		log.Warn("set-up profiles are not signed: the certificate cannot be read", "error", err.Error())
		return nil
	}
	return func() (*tls.Certificate, error) { return &cert, nil }
}
