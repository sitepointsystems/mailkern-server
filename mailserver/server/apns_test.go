// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The APNs relay's settings: the key by its path, its ids, and production only unless sandbox is on. The key is a
// test key made here, never the owner's.
func TestAPNsSettings(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	pemKey := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	file := filepath.Join(t.TempDir(), "AuthKey_ABCDE12345.p8")
	if err := os.WriteFile(file, pemKey, 0o600); err != nil {
		t.Fatal(err)
	}
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	full := func(extra map[string]string) map[string]string {
		m := map[string]string{envAPNSKeyFile: file, envAPNSKeyID: "ABCDE12345", envAPNSTeamID: "TEAM123456", envAPNSTopic: "com.example.mail"}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}

	c, sandbox, err := apnsSender(env(nil))
	if c != nil || sandbox || err != nil {
		t.Fatalf("no settings: %v %v %v", c, sandbox, err)
	}
	c, sandbox, err = apnsSender(env(full(nil)))
	if c == nil || sandbox || err != nil || c.Topic() != "com.example.mail" {
		t.Fatalf("settings: %v %v %v", c, sandbox, err)
	}
	if _, sandbox, err = apnsSender(env(full(map[string]string{envAPNSSandbox: "on"}))); !sandbox || err != nil {
		t.Fatalf("sandbox on: %v %v", sandbox, err)
	}
	for name, m := range map[string]map[string]string{
		"ids without a key file": {envAPNSKeyID: "ABCDE12345", envAPNSTeamID: "TEAM123456", envAPNSTopic: "com.example.mail"},
		"no team id":             full(map[string]string{envAPNSTeamID: ""}),
		"a bad key id":           full(map[string]string{envAPNSKeyID: "abc"}),
		"a missing key file":     full(map[string]string{envAPNSKeyFile: filepath.Join(t.TempDir(), "missing.p8")}),
		"a bad sandbox value":    full(map[string]string{envAPNSSandbox: "yes"}),
	} {
		if _, _, err := apnsSender(env(m)); err == nil {
			t.Errorf("%s: taken", name)
		} else if strings.Contains(err.Error(), "PRIVATE KEY") || strings.Contains(err.Error(), string(pemKey[30:60])) {
			t.Errorf("%s: the key is in the error: %v", name, err)
		}
	}
}
