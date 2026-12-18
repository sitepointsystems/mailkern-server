// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/push/webpush"
)

func TestPushTransportSettings(t *testing.T) {
	priv, pub, err := webpush.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

	tr, key, err := pushTransport(env(nil))
	if tr != nil || key != "" || err != nil {
		t.Fatalf("no settings: %v %q %v", tr, key, err)
	}
	tr, key, err = pushTransport(env(map[string]string{envVAPIDKey: priv, envVAPIDSubject: "mailto:postmaster@example.com"}))
	if tr == nil || key != pub || err != nil {
		t.Fatalf("settings: %v %q %v", tr, key, err)
	}
	for name, m := range map[string]map[string]string{
		"no subject":     {envVAPIDKey: priv},
		"only a subject": {envVAPIDSubject: "mailto:postmaster@example.com"},
		"bad subject":    {envVAPIDKey: priv, envVAPIDSubject: "postmaster"},
		"bad key":        {envVAPIDKey: priv[:20], envVAPIDSubject: "mailto:postmaster@example.com"},
	} {
		_, _, err := pushTransport(env(m))
		if err == nil {
			t.Errorf("%s: taken", name)
		} else if strings.Contains(err.Error(), priv[:20]) {
			t.Errorf("%s: the key is in the error: %v", name, err)
		}
	}
}
