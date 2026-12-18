// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"bufio"
	"crypto/tls"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// pemTexts reads a fresh throwaway certificate and key (certFiles, made at run time) as the PEM text a deployment
// would put into MK_MAIL_TLS_CERT_PEM and MK_MAIL_TLS_KEY_PEM.
func pemTexts(t *testing.T) (certText, keyText, certFile, keyFile string, client *tls.Config) {
	t.Helper()
	certFile, keyFile, client = certFiles(t)
	c, err := os.ReadFile(certFile)
	if err != nil {
		t.Fatal(err)
	}
	k, err := os.ReadFile(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	return string(c), string(k), certFile, keyFile, client
}

// oneLine writes a PEM text the way an environment that keeps one line does: the two characters \n between lines.
func oneLine(s string) string { return strings.ReplaceAll(strings.TrimRight(s, "\n"), "\n", `\n`) }

// keyBody is a line from the middle of the key, to prove an error never carries the key's text.
func keyBody(keyText string) string {
	lines := strings.Split(strings.TrimSpace(keyText), "\n")
	return lines[len(lines)/2]
}

func TestTheCertificateComesFromThePEMText(t *testing.T) {
	certText, keyText, _, _, client := pemTexts(t)
	for name, pair := range map[string][2]string{
		"real newlines":           {certText, keyText},
		"no trailing newline":     {strings.TrimRight(certText, "\n"), strings.TrimRight(keyText, "\n")},
		"literal backslash n":     {oneLine(certText), oneLine(keyText)},
		"literal \\n and a final": {oneLine(certText) + `\n`, oneLine(keyText) + `\n`},
		"CRLF":                    {strings.ReplaceAll(certText, "\n", "\r\n"), strings.ReplaceAll(keyText, "\n", "\r\n")},
		"spaces around":           {"  " + certText + "\n\n", "\n" + keyText + "  "},
	} {
		cert, err := certificateFromPEM(pair[0], pair[1])
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if leaf := cert.Leaf; leaf == nil || leaf.VerifyHostname(client.ServerName) != nil {
			t.Fatalf("%s: the certificate is not for %s", name, client.ServerName)
		}
	}
}

func TestBadPEMSettingsAreRefusedWithoutShowingTheKey(t *testing.T) {
	certText, keyText, _, _, _ := pemTexts(t)
	_, otherKey, _, _, _ := pemTexts(t)
	for name, env := range map[string]map[string]string{
		"cert without key":     {envTLSCertPEM: certText},
		"key without cert":     {envTLSKeyPEM: keyText},
		"key of another cert":  {envTLSCertPEM: certText, envTLSKeyPEM: otherKey},
		"key in the cert slot": {envTLSCertPEM: keyText, envTLSKeyPEM: keyText},
		"cert in the key slot": {envTLSCertPEM: certText, envTLSKeyPEM: certText},
		"garbage":              {envTLSCertPEM: "not a certificate", envTLSKeyPEM: "not a key either"},
		"half a PEM block":     {envTLSCertPEM: certText[:len(certText)/2], envTLSKeyPEM: keyText},
		"too long":             {envTLSCertPEM: certText + strings.Repeat("x", maxTLSPEM), envTLSKeyPEM: keyText},
	} {
		_, err := fileOrEnvCertificate(func(k string) string { return env[k] }, "IMAP")
		if err == nil {
			t.Fatalf("%s: accepted", name)
		}
		msg := err.Error()
		if strings.Contains(msg, keyBody(keyText)) || strings.Contains(msg, keyBody(otherKey)) || strings.Contains(msg, "-----") {
			t.Fatalf("%s: the error shows PEM text: %s", name, msg)
		}
		if !strings.Contains(msg, "MK_MAIL_TLS_") {
			t.Fatalf("%s: the error does not name the setting: %s", name, msg)
		}
	}
}

func TestTheFilesWinOverThePEMText(t *testing.T) {
	_, _, certFile, keyFile, _ := pemTexts(t)
	env := map[string]string{envTLSCert: certFile, envTLSKey: keyFile, envTLSCertPEM: "not a certificate", envTLSKeyPEM: "not a key"}
	getenv := func(k string) string { return env[k] }
	if got := tlsSource(getenv, false); got != tlsSourceFiles {
		t.Fatalf("source %q", got)
	}
	if _, err := fileOrEnvCertificate(getenv, "IMAP"); err != nil {
		t.Fatalf("the files were not used: %v", err)
	}
	for _, c := range []struct {
		want string
		env  map[string]string
	}{
		{tlsSourceNone, map[string]string{}},
		{tlsSourceEnv, map[string]string{envTLSCertPEM: "a", envTLSKeyPEM: "b"}},
		{tlsSourceNone, map[string]string{envTLSCert: certFile, envTLSKeyPEM: "b"}}, // half of each pair is no pair
	} {
		if got := tlsSource(func(k string) string { return c.env[k] }, false); got != c.want {
			t.Fatalf("%v: source %q, want %q", c.env, got, c.want)
		}
	}
	if got := tlsSource(getenv, true); got != tlsSourceACME {
		t.Fatalf("with ACME: %q", got)
	}
}

func TestACMEAndThePEMTextAreNotBoth(t *testing.T) {
	env := map[string]string{envACMEDirectory: "https://acme.example.com/directory", envTLSCertPEM: "x"}
	if _, _, err := openCertificates(func(k string) string { return env[k] }, slog.New(slog.NewTextHandler(io.Discard, nil))); err == nil || !strings.Contains(err.Error(), envTLSCertPEM) {
		t.Fatalf("err %v", err)
	}
}

// The daemon serves IMAPS with the certificate from the environment, and the start line says where it came from.
func TestTheDaemonServesIMAPSWithThePEMText(t *testing.T) {
	certText, keyText, _, _, clientTLS := pemTexts(t)
	root := filepath.Join(t.TempDir(), "mailkern-mail")
	addrs := startIMAP(t, map[string]string{
		envHostname: imapHost, envMailboxes: mailboxFile(t), envStoreDir: root,
		envSpoolDir: filepath.Join(root, "spool", "inbound"), envTLSCertPEM: oneLine(certText), envTLSKeyPEM: keyText,
	})
	tc, err := tls.Dial("tcp", addrs.IMAPS, clientTLS)
	if err != nil {
		t.Fatal(err)
	}
	defer tc.Close()
	r := bufio.NewReader(tc)
	line, err := r.ReadString('\n')
	if err != nil || !strings.HasPrefix(line, "* OK") {
		t.Fatalf("greeting %q, %v", line, err)
	}
	if _, err := tc.Write([]byte("a1 LOGIN one@example.com mailkern-test-pw\r\n")); err != nil {
		t.Fatal(err)
	}
	for {
		line, err = r.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(line, "a1 ") {
			break
		}
	}
	if !strings.HasPrefix(line, "a1 OK") {
		t.Fatalf("login over the PEM certificate: %q", line)
	}
}

func FuzzCertificateFromPEM(f *testing.F) {
	f.Add("-----BEGIN CERTIFICATE-----\\nAAAA\\n-----END CERTIFICATE-----", "x")
	f.Add("", "")
	f.Add("\r\n\\n\\r\\n", "\\n")
	f.Fuzz(func(t *testing.T, certText, keyText string) {
		if len(certText) > 2*maxTLSPEM || len(keyText) > 2*maxTLSPEM {
			return
		}
		_, err := certificateFromPEM(certText, keyText)
		if err != nil && strings.Contains(err.Error(), "-----") {
			t.Fatalf("the error shows PEM text: %v", err)
		}
		b := pemFromEnv(certText)
		if len(b) == 0 || b[len(b)-1] != '\n' || strings.Contains(string(b), "\r\n") {
			t.Fatalf("pemFromEnv %q", b)
		}
		if again := pemFromEnv(string(b)); string(again) != string(b) {
			t.Fatalf("not stable: %q then %q", b, again)
		}
	})
}
