// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The FCM relay's setting (#1504): the service-account file by its path; off when empty. The key is a test key
// made here, never the owner's.
func TestFCMSettings(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	pemKey := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	account := func(over map[string]string) []byte {
		m := map[string]string{"type": "service_account", "project_id": "example-mail-1234", "private_key": pemKey,
			"client_email": "relay@example-mail-1234.iam.gserviceaccount.com", "token_uri": "https://oauth2.googleapis.com/token"}
		for k, v := range over {
			m[k] = v
		}
		b, _ := json.Marshal(m)
		return b
	}
	dir := t.TempDir()
	write := func(name string, data []byte, mode os.FileMode) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, data, mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	env := func(v string) func(string) string {
		return func(k string) string {
			if k == envFCMAccount {
				return v
			}
			return ""
		}
	}

	for _, v := range []string{"", "off", "  "} {
		if c, err := fcmSender(env(v)); c != nil || err != nil {
			t.Fatalf("%q: %v %v", v, c, err)
		}
	}
	c, err := fcmSender(env(write("good.json", account(nil), 0o600)))
	if c == nil || err != nil || c.ProjectID() != "example-mail-1234" {
		t.Fatalf("a good file: %v %v", c, err)
	}
	cases := map[string]string{
		"a missing file":    filepath.Join(dir, "missing.json"),
		"a bad file":        write("bad.json", []byte(pemKey), 0o600),
		"another token_uri": write("uri.json", account(map[string]string{"token_uri": "https://token.example.com/"}), 0o600),
	}
	if runtime.GOOS != "windows" {
		cases["a file others may read"] = write("open.json", account(nil), 0o644)
	}
	for name, path := range cases {
		_, err := fcmSender(env(path))
		if err == nil {
			t.Errorf("%s: taken", name)
		} else if !strings.Contains(err.Error(), envFCMAccount) || strings.Contains(err.Error(), "PRIVATE KEY") || strings.Contains(err.Error(), pemKey[40:80]) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
