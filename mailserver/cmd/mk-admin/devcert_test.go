package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func runDevCert(t *testing.T, now time.Time, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := devCert(args, &out, &errOut, now)
	return code, out.String(), errOut.String()
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// dev-cert makes a self-signed leaf for localhost, 127.0.0.1 and ::1 that a TLS client trusting it accepts, keeps
// the key to itself and prints only the fingerprint.
func TestDevCertMakesAUsableCertificate(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "mailkern-dev-tls")
	now := time.Now()
	code, out, errOut := runDevCert(t, now, "-dir", dir)
	if code != 0 || !strings.HasPrefix(out, "made ") || errOut != "" {
		t.Fatalf("%d %q %q", code, out, errOut)
	}
	certPEM, keyPEM := readFile(t, filepath.Join(dir, devCertFile)), readFile(t, filepath.Join(dir, devKeyFile))
	if strings.Contains(out, "PRIVATE") || strings.Contains(out, string(keyPEM[40:80])) {
		t.Fatal("the key was printed")
	}
	block, _ := pem.Decode(certPEM)
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, fingerprint(cert.Raw)) || len(fingerprint(cert.Raw)) != 95 {
		t.Fatalf("fingerprint missing: %q", out)
	}
	if cert.IsCA || !cert.BasicConstraintsValid || len(cert.ExtKeyUsage) != 1 || cert.ExtKeyUsage[0] != x509.ExtKeyUsageServerAuth {
		t.Fatal("not a server leaf")
	}
	if pub, ok := cert.PublicKey.(*ecdsa.PublicKey); !ok || pub.Curve != elliptic.P256() {
		t.Fatal("not P-256")
	}
	if d := cert.NotAfter.Sub(now); d < 29*24*time.Hour || d > 31*24*time.Hour {
		t.Fatalf("validity %s", d)
	}
	if runtime.GOOS != "windows" {
		if fi, err := os.Stat(filepath.Join(dir, devKeyFile)); err != nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("key mode %v %v", fi.Mode(), err)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".dev-cert-*")); len(left) != 0 {
		t.Fatalf("temporary files left: %v", left)
	}

	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	for _, name := range []string{"localhost", "127.0.0.1", "::1"} {
		c, s := net.Pipe()
		go func() {
			srv := tls.Server(s, &tls.Config{Certificates: []tls.Certificate{pair}})
			_ = srv.Handshake()
			srv.Close()
		}()
		cl := tls.Client(c, &tls.Config{RootCAs: pool, ServerName: name})
		if err := cl.Handshake(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		cl.Close()
	}
	if cert.VerifyHostname("mail.example.com") == nil {
		t.Fatal("valid for a name that is not this machine")
	}
}

// A valid certificate is kept, so a client that trusted it keeps trusting it; one that expires within a day, is
// damaged or does not match its key is replaced, and -force always replaces.
func TestDevCertKeepsOrReplaces(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "mailkern-dev-tls")
	certPath, keyPath := filepath.Join(dir, devCertFile), filepath.Join(dir, devKeyFile)
	now := time.Now()
	if code, _, _ := runDevCert(t, now, "-dir", dir, "-days", "3"); code != 0 {
		t.Fatal(code)
	}
	first := readFile(t, certPath)

	code, out, _ := runDevCert(t, now.Add(time.Hour), "-dir", dir)
	if code != 0 || !strings.HasPrefix(out, "kept ") || !bytes.Equal(readFile(t, certPath), first) {
		t.Fatalf("not kept: %d %q", code, out)
	}
	code, out, _ = runDevCert(t, now.Add(2*24*time.Hour+time.Hour), "-dir", dir)
	if code != 0 || !strings.HasPrefix(out, "made ") || bytes.Equal(readFile(t, certPath), first) {
		t.Fatalf("a certificate expiring within a day was kept: %q", out)
	}
	second := readFile(t, certPath)
	code, out, _ = runDevCert(t, now, "-dir", dir, "-force")
	if code != 0 || !strings.HasPrefix(out, "made ") || bytes.Equal(readFile(t, certPath), second) {
		t.Fatalf("-force kept it: %q", out)
	}

	// another key next to the certificate
	other := filepath.Join(t.TempDir(), "mailkern-other")
	if code, _, _ := runDevCert(t, now, "-dir", other); code != 0 {
		t.Fatal(code)
	}
	if err := os.WriteFile(keyPath, readFile(t, filepath.Join(other, devKeyFile)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, out, _ = runDevCert(t, now, "-dir", dir); !strings.HasPrefix(out, "made ") {
		t.Fatalf("a mismatched key was kept: %q", out)
	}
	for _, damaged := range [][]byte{[]byte("not a certificate"), bytes.Repeat([]byte("A"), maxDevPEM+1)} {
		if err := os.WriteFile(certPath, damaged, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, out, _ = runDevCert(t, now, "-dir", dir); !strings.HasPrefix(out, "made ") {
			t.Fatalf("a damaged certificate was kept: %q", out)
		}
		if _, ok := usableDevCert(certPath, keyPath, now); !ok {
			t.Fatal("the new one is not usable")
		}
	}
}

func TestDevCertRefusesBadArguments(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "mailkern-dev-tls")
	for _, args := range [][]string{{"-days", "0"}, {"-days", "398"}, {"-days", "x"}, {"extra"}, {"-unknown"}} {
		if code, _, _ := runDevCert(t, time.Now(), append([]string{"-dir", dir}, args...)...); code != 2 {
			t.Fatalf("%v: exit %d", args, code)
		}
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("a refused call wrote something")
	}
	// a directory that cannot be made
	blocker := filepath.Join(t.TempDir(), "mailkern-file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := runDevCert(t, time.Now(), "-dir", filepath.Join(blocker, "sub")); code != 1 || errOut == "" {
		t.Fatalf("exit %d %q", code, errOut)
	}
}
