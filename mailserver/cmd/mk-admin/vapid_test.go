// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/push/webpush"
)

func TestVAPIDKeys(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"vapid-keys"}, strings.NewReader(""), &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	priv, ok := strings.CutPrefix(lines[0], "MK_MAIL_PUSH_VAPID_PRIVATE_KEY=")
	if len(lines) != 2 || !ok {
		t.Fatalf("%q", out.String())
	}
	key, err := webpush.ParsePrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	s, err := webpush.New(webpush.Config{PrivateKey: key, Subject: "mailto:postmaster@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(lines[1], " "+s.PublicKey()) {
		t.Fatalf("public key line %q, want %s", lines[1], s.PublicKey())
	}
	out.Reset()
	run([]string{"vapid-keys"}, strings.NewReader(""), &out, &errOut)
	if strings.Contains(out.String(), priv) {
		t.Fatal("the same key twice")
	}
	if code := run([]string{"vapid-keys", "x"}, strings.NewReader(""), &out, &errOut); code != 2 {
		t.Fatalf("an argument: exit %d", code)
	}
}
