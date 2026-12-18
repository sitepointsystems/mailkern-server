// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"crypto/tls"
	"fmt"
	"strings"
)

// The certificate as PEM text in the environment (#663): for deployments where a platform keeps secrets as
// variables, not files. MK_MAIL_TLS_CERT_PEM holds the chain, MK_MAIL_TLS_KEY_PEM its private key. The files
// (MK_MAIL_TLS_CERT_FILE, MK_MAIL_TLS_KEY_FILE) win when both pairs are set; one pair must be complete. A value
// may arrive with real newlines or with the two characters \n between its lines, with or without a trailing
// newline. Neither the key nor its text is ever logged or put into an error.
const (
	envTLSCertPEM = "MK_MAIL_TLS_CERT_PEM"
	envTLSKeyPEM  = "MK_MAIL_TLS_KEY_PEM"

	// maxTLSPEM bounds each value: a chain of a few certificates is a few KiB, an RSA-4096 key about 3 KiB.
	maxTLSPEM = 64 << 10
)

// Where the certificate came from, for the start line.
const (
	tlsSourceNone  = ""
	tlsSourceACME  = "acme"
	tlsSourceFiles = "files"
	tlsSourceEnv   = "environment"
)

// tlsSource says which certificate setting is in use, without reading any of them: acme, files, environment, or
// "" when none is complete.
func tlsSource(getenv func(string) string, acmeOn bool) string {
	switch {
	case acmeOn:
		return tlsSourceACME
	case getenv(envTLSCert) != "" && getenv(envTLSKey) != "":
		return tlsSourceFiles
	case getenv(envTLSCertPEM) != "" && getenv(envTLSKeyPEM) != "":
		return tlsSourceEnv
	default:
		return tlsSourceNone
	}
}

// fileOrEnvCertificate is the certificate from the files, else from the PEM text. what names the listener for the
// error when neither pair is complete.
func fileOrEnvCertificate(getenv func(string) string, what string) (tls.Certificate, error) {
	switch tlsSource(getenv, false) {
	case tlsSourceFiles:
		cert, err := tls.LoadX509KeyPair(getenv(envTLSCert), getenv(envTLSKey))
		if err != nil {
			return tls.Certificate{}, fmt.Errorf("%s, %s: %w", envTLSCert, envTLSKey, err)
		}
		return cert, nil
	case tlsSourceEnv:
		return certificateFromPEM(getenv(envTLSCertPEM), getenv(envTLSKeyPEM))
	}
	return tls.Certificate{}, fmt.Errorf("%s needs %s and %s, or %s and %s, or %s: passwords are only taken over TLS",
		what, envTLSCert, envTLSKey, envTLSCertPEM, envTLSKeyPEM, envACMEDirectory)
}

// certificateFromPEM parses the chain and its key from the environment's text. The errors name the settings and
// what is wrong, never the text.
func certificateFromPEM(certText, keyText string) (tls.Certificate, error) {
	if len(certText) > maxTLSPEM || len(keyText) > maxTLSPEM {
		return tls.Certificate{}, fmt.Errorf("%s, %s: each must be at most %d bytes", envTLSCertPEM, envTLSKeyPEM, maxTLSPEM)
	}
	cert, err := tls.X509KeyPair(pemFromEnv(certText), pemFromEnv(keyText))
	if err != nil {
		// crypto/tls's messages describe the problem (no PEM data, a key that does not match) without the data.
		return tls.Certificate{}, fmt.Errorf("%s, %s: %w", envTLSCertPEM, envTLSKeyPEM, err)
	}
	return cert, nil
}

// pemFromEnv turns a PEM value from the environment into PEM bytes: the two characters \n become a newline when
// the value has no real newline (an environment that keeps one line), every carriage return goes (PEM needs none;
// this turns \r\n into \n), and the text ends in one newline.
func pemFromEnv(v string) []byte {
	v = strings.ReplaceAll(v, "\r", "")
	if !strings.Contains(v, "\n") {
		v = strings.ReplaceAll(v, `\r`, "")
		v = strings.ReplaceAll(v, `\n`, "\n")
	}
	return []byte(strings.TrimSpace(v) + "\n")
}
