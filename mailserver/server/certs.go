// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/acme"
)

// The ACME client for the mail ports (M1.20 and M1.21, decision D2). Off unless MK_MAIL_ACME_DIRECTORY_URL is set,
// and then only with the names and an explicit yes to the CA's terms: agreeing to them is the operator's decision,
// never a default.
const (
	envACMEDirectory = "MK_MAIL_ACME_DIRECTORY_URL"
	envACMENames     = "MK_MAIL_ACME_NAMES"
	envACMEAgree     = "MK_MAIL_ACME_AGREE_TERMS"
	envACMEContact   = "MK_MAIL_ACME_CONTACT"
	envACMEDir       = "MK_MAIL_ACME_DIR"
)

// openCertificates makes the certificate manager when ACME is on: nil, nil, nil when it is off. A setting that is
// not valid stops the daemon. The manager loads what is stored and calls the CA only from Run.
func openCertificates(getenv func(string) string, log *slog.Logger) (*acme.Manager, *acme.Responder, error) {
	dirURL := getenv(envACMEDirectory)
	if dirURL == "" || dirURL == off {
		return nil, nil, nil
	}
	if getenv(envTLSCert) != "" || getenv(envTLSKey) != "" || getenv(envTLSCertPEM) != "" || getenv(envTLSKeyPEM) != "" {
		return nil, nil, fmt.Errorf("set %s or the certificate (%s and %s, or %s and %s), not both: with ACME the certificate is its own",
			envACMEDirectory, envTLSCert, envTLSKey, envTLSCertPEM, envTLSKeyPEM)
	}
	if getenv(envACMEAgree) != "yes" {
		return nil, nil, fmt.Errorf("%s must be yes: the account agrees to the CA's terms of service", envACMEAgree)
	}
	names := splitList(getenv(envACMENames))
	if len(names) == 0 {
		return nil, nil, fmt.Errorf("%s names the mail host names, commas between", envACMENames)
	}
	store, err := acme.Open(setting("", getenv(envACMEDir), acme.DefaultDir))
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", envACMEDir, err)
	}
	responder := acme.NewResponder()
	m, err := acme.NewManager(acme.ManagerConfig{
		Store: store, Names: names, Responder: responder, Log: log,
		Client: acme.Config{DirectoryURL: dirURL, AgreeTerms: true, Contact: splitList(getenv(envACMEContact))},
	})
	if err != nil {
		return nil, nil, errors.Join(fmt.Errorf("%s, %s, %s", envACMEDirectory, envACMENames, envACMEContact), err)
	}
	return m, responder, nil
}

func splitList(s string) []string {
	var out []string
	for _, v := range strings.Split(s, ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}
