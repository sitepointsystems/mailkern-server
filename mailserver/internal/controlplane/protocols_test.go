// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package controlplane

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
)

// #1427 S2 and S4: an extension's protocol is known once the daemon allows it: a mailbox answer that names it gives
// the mailbox that protocol, and a login for it is asked. Before, the login is refused, and the answer is read with
// the protocol left out (S4: a core without the extension still delivers that mailbox's mail).
func TestAllowProtocol(t *testing.T) {
	data := strings.Replace(string(fixture(t, "mailbox.json")), `["imap", "smtp"]`, `["imap", "cpextproto"]`, 1)
	if m, err := DecodeMailbox([]byte(data)); err != nil || m.Allows("cpextproto") || !m.Allows("imap") || len(m.Protocols) != 1 {
		t.Fatalf("a protocol no extension declared: %+v %v", m, err)
	}
	f, c := newFake(t)
	if _, err := c.Auth(context.Background(), "one@mail.example.com", "mailkern-right-password", "cpextproto", ""); err == nil || f.count("POST /internal/v1/auth") != 0 {
		t.Fatalf("a login for an unknown protocol was asked: %v", err)
	}
	AllowProtocol("cpextproto")
	m, err := DecodeMailbox([]byte(data))
	if err != nil || !m.Allows("cpextproto") {
		t.Fatalf("%+v %v", m, err)
	}
	_, _ = c.Auth(context.Background(), "one@mail.example.com", "mailkern-right-password", "cpextproto", "")
	if f.count("POST /internal/v1/auth") != 1 {
		t.Fatal("the login for the allowed protocol was not asked")
	}
	AllowProtocol("cpextproto") // again is no error
}

// #1427 S4: what is left out is only a protocol in a protocol's form that this mk-mail does not serve; a name not in
// that form, a repeat or too many still make the answer bad, as before.
func TestMailboxProtocolsStillChecked(t *testing.T) {
	many := `["imap"`
	for i := range maxProtocols {
		many += `, "p` + strconv.Itoa(i) + `"`
	}
	many += `]`
	for _, list := range []string{`["imap", "IMAP"]`, `["imap", "../x"]`, `["imap", ""]`, `["imap", "imap"]`, `["imap", "nosuchproto", "nosuchproto"]`, many} {
		data := strings.Replace(string(fixture(t, "mailbox.json")), `["imap", "smtp"]`, list, 1)
		if _, err := DecodeMailbox([]byte(data)); !errors.Is(err, ErrUnavailable) {
			t.Errorf("%s was read: %v", list, err)
		}
	}
	data := strings.Replace(string(fixture(t, "mailbox.json")), `["imap", "smtp"]`, `["imap", "notbuilt", "smtp"]`, 1)
	m, err := DecodeMailbox([]byte(data))
	if err != nil || strings.Join(m.Protocols, " ") != "imap smtp" {
		t.Fatalf("%+v %v", m, err)
	}
}
