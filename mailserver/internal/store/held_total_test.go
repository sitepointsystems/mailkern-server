// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"path/filepath"
	"strings"
	"testing"
)

// #1549: the held total per tenant. A repeated Quarantine of the same blob counts once, a release and a removal take
// the size off, a restart counts from the files, and two tenants do not mix.
func TestHeldBytes(t *testing.T) {
	root := filepath.Join(t.TempDir(), "mailkern-store")
	s, err := newStore(root, osFS{}, quiet())
	if err != nil {
		t.Fatal(err)
	}
	held := func(st *Store, tenant string) int64 {
		t.Helper()
		n, err := st.HeldBytes(tenant)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := held(s, mbA.Tenant); n != 0 {
		t.Fatalf("empty: %d", n)
	}
	const prefix, body = "X-Mailkern-Spam: yes\r\n", "Subject: hi\r\n\r\nbody\r\n"
	size := int64(len(prefix) + len(body))
	blob2 := "fedcba9876543210fedcba9876543210"
	mbA2 := Mailbox{Tenant: mbA.Tenant, ID: "cccccccc-cccc-4ccc-8ccc-cccccccccccc"}
	for _, q := range []struct {
		mb   Mailbox
		blob string
	}{{mbA, blob}, {mbA, blob}, {mbA, blob2}, {mbA2, blob}, {mbB, blob}} {
		if _, err := s.Quarantine(q.mb, q.blob, []byte(prefix), strings.NewReader(body)); err != nil {
			t.Fatal(err)
		}
	}
	if a, b := held(s, mbA.Tenant), held(s, mbB.Tenant); a != 3*size || b != size {
		t.Fatalf("A %d, B %d, one copy %d", a, b, size)
	}
	// a restart counts the same from the files, also for a tenant first asked for after its copies were written
	s2, err := newStore(root, osFS{}, quiet())
	if err != nil {
		t.Fatal(err)
	}
	if a := held(s2, mbA.Tenant); a != 3*size {
		t.Fatalf("after a restart: %d", a)
	}
	if _, err := s.Release(mbA, blob); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.DeleteHeld(mbA2, blob); err != nil || !ok {
		t.Fatalf("%v %v", ok, err)
	}
	if a, b := held(s, mbA.Tenant), held(s, mbB.Tenant); a != size || b != size {
		t.Fatalf("after a release and a removal: A %d, B %d", a, b)
	}
	// a file written behind the counter's back (a crash between the file and the count) is right after a restart
	s3, err := newStore(root, osFS{}, quiet())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Quarantine(mbA2, blob2, []byte(prefix), strings.NewReader(body)); err != nil {
		t.Fatal(err)
	}
	if a := held(s3, mbA.Tenant); a != 2*size {
		t.Fatalf("counted from the files: %d", a)
	}
	if _, err := s.HeldBytes("not-a-tenant"); err == nil {
		t.Fatal("a bad tenant id was counted")
	}
}
