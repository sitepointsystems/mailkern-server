// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package exttest

import (
	"net/http"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/ext"
)

// The in-memory Host keeps the contract, as the core's does (package server runs the same suite on its own).
func TestTheInMemoryHostKeepsTheContract(t *testing.T) {
	mb := ext.Mailbox{Tenant: "11111111-1111-4111-8111-111111111111", ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"}
	HostContract(t, func(m ext.Manifest, env map[string]string) ext.Host { return NewHost(m, env) }, mb)
}

// A mount after Start is refused, as in the core.
func TestNoMountAfterStart(t *testing.T) {
	h := NewHost(ext.Manifest{Name: "x", API: ext.API, Paths: []string{"/x/"}, Internal: []string{"c"}}, nil)
	h.Started()
	if h.MountHTTP("/x/", http.NotFoundHandler()) == nil || h.MountInternal(http.NotFoundHandler()) == nil {
		t.Fatal("a mount after Start was taken")
	}
}
