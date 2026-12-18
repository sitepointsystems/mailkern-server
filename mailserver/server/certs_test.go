// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/textproto"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/acme"
)

const acmeNames = "mx.example.com,mail.example.com"

// storedCertificate puts a certificate for the ACME names into a new store, as the ACME client would have left
// it, issued by a CA made here; it returns the store and a client config that trusts that CA.
func storedCertificate(t *testing.T) (string, *tls.Config) {
	t.Helper()
	caKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	caTmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "mailkern test CA"}, NotBefore: time.Now().Add(-time.Hour),
		NotAfter: time.Now().Add(100 * 24 * time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, _ := x509.ParseCertificate(caDER)
	leafTmpl := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "mx.example.com"}, DNSNames: strings.Split(acmeNames, ","),
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(90 * 24 * time.Hour), ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, ca, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	chain := append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER}), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})...)
	cert, err := acme.ParseChain(chain, &key.PublicKey, strings.Split(acmeNames, ","), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "acme")
	store, err := acme.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveBundle(key, cert); err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	return dir, &tls.Config{RootCAs: roots, ServerName: "mx.example.com", MinVersion: tls.VersionTLS12}
}

func acmeEnv(dir string) map[string]string {
	// The CA is not reachable: with a stored certificate that is not due, the daemon must not need it.
	return map[string]string{envHostname: "mx.example.com", envACMEDirectory: "https://127.0.0.1:1/directory", envACMENames: acmeNames,
		envACMEAgree: "yes", envACMEDir: dir}
}

// With ACME on and its certificate stored, port 25 offers STARTTLS with it, /healthz shows it, and the challenge
// path is ours.
func TestTheDaemonServesTheACMECertificate(t *testing.T) {
	dir, clientTLS := storedCertificate(t)
	addrs := startDaemon(t, acmeEnv(dir))
	raw, err := net.Dial("tcp", addrs.SMTP)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	c := textproto.NewConn(raw)
	expect(t, c, 220, "ESMTP")
	_ = c.PrintfLine("EHLO client.example.org")
	_, text, err := c.ReadResponse(250)
	if err != nil || !strings.Contains(text, "STARTTLS") {
		t.Fatalf("%q %v", text, err)
	}
	_ = c.PrintfLine("STARTTLS")
	expect(t, c, 220, "")
	conn := tls.Client(raw, clientTLS)
	if err := conn.Handshake(); err != nil {
		t.Fatalf("handshake: %v", err)
	}
	tc := textproto.NewConn(conn)
	_ = tc.PrintfLine("QUIT")
	if _, _, err := tc.ReadResponse(221); err != nil {
		t.Fatal(err)
	}

	cs := healthz(t, addrs.Internal)["certificates"].(map[string]any)
	if cs["state"] != "ok" || cs["alarm"] != false || cs["days_left"].(float64) < 88 {
		t.Fatalf("%v", cs)
	}
	resp, err := http.Get("http://" + addrs.Internal + "/.well-known/acme-challenge/mailkern-probe")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("%d", resp.StatusCode)
	}
}

// Without a certificate yet (and a CA that cannot be reached) port 25 takes mail without offering STARTTLS, and
// /healthz raises the alarm.
func TestWithoutTheCertificateSMTPWaits(t *testing.T) {
	addrs := startDaemon(t, acmeEnv(filepath.Join(t.TempDir(), "acme")))
	c, err := textproto.Dial("tcp", addrs.SMTP)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	expect(t, c, 220, "ESMTP")
	_ = c.PrintfLine("EHLO client.example.org")
	if _, text, err := c.ReadResponse(250); err != nil || strings.Contains(text, "STARTTLS") {
		t.Fatalf("%q %v", text, err)
	}
	_ = c.PrintfLine("STARTTLS")
	expect(t, c, 502, "")
	var cs map[string]any
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cs = healthz(t, addrs.Internal)["certificates"].(map[string]any); cs["state"] == "failing" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if cs["state"] != "failing" || cs["alarm"] != true || cs["last_error"] == "" {
		t.Fatalf("%v", cs)
	}
}

func TestBadACMESettingsStopTheDaemon(t *testing.T) {
	certFile, keyFile, _ := certFiles(t)
	for name, change := range map[string]func(map[string]string){
		"terms not agreed": func(e map[string]string) { e[envACMEAgree] = "" },
		"terms not yes":    func(e map[string]string) { e[envACMEAgree] = "true" },
		"no names":         func(e map[string]string) { e[envACMENames] = "" },
		"a wildcard":       func(e map[string]string) { e[envACMENames] = "*.example.com" },
		"http directory":   func(e map[string]string) { e[envACMEDirectory] = "http://127.0.0.1:1/directory" },
		"relative store":   func(e map[string]string) { e[envACMEDir] = "acme" },
		"with TLS files":   func(e map[string]string) { e[envTLSCert], e[envTLSKey] = certFile, keyFile },
	} {
		env := acmeEnv(filepath.Join(t.TempDir(), "acme"))
		env[envSpoolDir] = t.TempDir()
		change(env)
		var logs bytes.Buffer
		getenv := func(k string) string { return env[k] }
		if code := run(context.Background(), []string{"-internal-addr", "127.0.0.1:0", "-smtp-addr", "127.0.0.1:0"}, getenv, &bytes.Buffer{}, &logs, nil); code != 1 {
			t.Fatalf("%s: exit %d", name, code)
		}
		if !strings.Contains(logs.String(), "the ACME settings are not valid") {
			t.Fatalf("%s: %s", name, logs.String())
		}
	}
}
