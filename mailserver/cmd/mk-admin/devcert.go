package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// dev-cert (work item #483, the demo path): a self-signed certificate for the local stack, so a mail client on
// this PC can use IMAPS, STARTTLS and submission. It is for 127.0.0.1 only: real certificates come from the ACME
// client (decision D2), never from here. The key is ECDSA P-256 from crypto/rand, written with mode 0600; it is
// never printed. A certificate that is still valid for a day and matches its key is kept, so running it before
// every start changes nothing and a client that trusted it once keeps trusting it.

const (
	devCertFile    = "cert.pem"
	devKeyFile     = "key.pem"
	devCertDays    = 30
	devCertMaxDays = 397 // the longest validity clients accept for a server certificate
	devCertMargin  = 24 * time.Hour
	maxDevPEM      = 64 << 10
)

// devCertNames are the names the certificate is for: this machine only.
var devCertNames = []string{"localhost", "127.0.0.1", "::1"}

func devCert(args []string, stdout, stderr io.Writer, now time.Time) int {
	fs := flag.NewFlagSet("dev-cert", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dir := fs.String("dir", filepath.Join("var", "dev-tls"), "the directory for cert.pem and key.pem")
	days := fs.Int("days", devCertDays, "the validity in days (1 to 397)")
	force := fs.Bool("force", false, "make a new certificate even when the present one is still valid")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "mk-admin dev-cert: unexpected argument %q\n", fs.Arg(0))
		return 2
	}
	if *days < 1 || *days > devCertMaxDays {
		fmt.Fprintf(stderr, "mk-admin dev-cert: -days must be 1 to %d\n", devCertMaxDays)
		return 2
	}
	certPath, keyPath := filepath.Join(*dir, devCertFile), filepath.Join(*dir, devKeyFile)
	if !*force {
		if cert, ok := usableDevCert(certPath, keyPath, now); ok {
			fmt.Fprintf(stdout, "kept %s: valid until %s, SHA-256 fingerprint %s\n", certPath, cert.NotAfter.UTC().Format(time.DateOnly), fingerprint(cert.Raw))
			return 0
		}
	}
	certPEM, keyPEM, err := makeDevCert(now, time.Duration(*days)*24*time.Hour)
	if err != nil {
		fmt.Fprintf(stderr, "mk-admin dev-cert: %v\n", err)
		return 1
	}
	if err := os.MkdirAll(*dir, 0o700); err != nil {
		fmt.Fprintf(stderr, "mk-admin dev-cert: %v\n", err)
		return 1
	}
	// The key first: a certificate is never left next to a key that is not its own.
	if err := writeFileAtomic(keyPath, keyPEM, 0o600); err != nil {
		fmt.Fprintf(stderr, "mk-admin dev-cert: %v\n", err)
		return 1
	}
	if err := writeFileAtomic(certPath, certPEM, 0o644); err != nil {
		fmt.Fprintf(stderr, "mk-admin dev-cert: %v\n", err)
		return 1
	}
	block, _ := pem.Decode(certPEM)
	fmt.Fprintf(stdout, "made %s and %s for %s: valid until %s, SHA-256 fingerprint %s\n", certPath, keyPath,
		strings.Join(devCertNames, ", "), now.Add(time.Duration(*days)*24*time.Hour).UTC().Format(time.DateOnly), fingerprint(block.Bytes))
	return 0
}

// makeDevCert returns a self-signed server certificate for devCertNames and its key, both PEM.
func makeDevCert(now time.Time, validity time.Duration) (certPEM, keyPEM []byte, err error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return nil, nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial.Add(serial, big.NewInt(1)),
		Subject:      pkix.Name{CommonName: "localhost", Organization: []string{"Mailkern local demo"}},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(validity),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		// A leaf, not a CA: some clients refuse a CA certificate used as a server's.
		BasicConstraintsValid: true,
	}
	for _, n := range devCertNames {
		if ip := net.ParseIP(n); ip != nil {
			tmpl.IPAddresses = append(tmpl.IPAddresses, ip)
		} else {
			tmpl.DNSNames = append(tmpl.DNSNames, n)
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, nil, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), nil
}

// usableDevCert reports whether the files hold a certificate and its key that a server can load, for all of
// devCertNames, valid now and for at least another day.
func usableDevCert(certPath, keyPath string, now time.Time) (*x509.Certificate, bool) {
	certPEM, err1 := readSmall(certPath)
	keyPEM, err2 := readSmall(keyPath)
	if err1 != nil || err2 != nil {
		return nil, false
	}
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil || len(pair.Certificate) == 0 {
		return nil, false
	}
	cert, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil || now.Before(cert.NotBefore) || now.Add(devCertMargin).After(cert.NotAfter) {
		return nil, false
	}
	for _, n := range devCertNames {
		if cert.VerifyHostname(n) != nil {
			return nil, false
		}
	}
	return cert, true
}

func readSmall(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxDevPEM+1))
	if err == nil && len(b) > maxDevPEM {
		err = errors.New(path + " is too large")
	}
	return b, err
}

// writeFileAtomic writes through a temporary file in the same directory and renames it into place.
func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".dev-cert-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(mode); err != nil && !errors.Is(err, errors.ErrUnsupported) {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// fingerprint is the certificate's SHA-256 in the colon form clients show, to compare before trusting it.
func fingerprint(der []byte) string {
	sum := sha256.Sum256(der)
	var b bytes.Buffer
	for i, c := range sum {
		if i > 0 {
			b.WriteByte(':')
		}
		fmt.Fprintf(&b, "%02X", c)
	}
	return b.String()
}
