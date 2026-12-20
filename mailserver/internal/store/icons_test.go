// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// The domain icons (#1480) are kept per tenant, named by IconKey, never by the domain.
func TestIconsArePerTenant(t *testing.T) {
	s := newTestStore(t, nil)
	other := "33333333-3333-4333-8333-333333333333"
	if _, err := s.ReadIcon(mbA.Tenant, "example.com"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("%v", err)
	}
	if err := s.WriteIcon(mbA.Tenant, "example.com", []byte("png")); err != nil {
		t.Fatal(err)
	}
	if got, err := s.ReadIcon(mbA.Tenant, "example.com"); err != nil || string(got) != "png" {
		t.Fatalf("%q %v", got, err)
	}
	if _, err := s.ReadIcon(other, "example.com"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("another tenant reads it: %v", err)
	}
	want := filepath.Join(s.root, "tenants", mbA.Tenant, "icons", IconKey("example.com")+".png")
	if p, _ := Path(s.root, Loc{Kind: KindIcon, Mailbox: Mailbox{Tenant: mbA.Tenant}, Blob: IconKey("example.com")}); p != want {
		t.Fatal(p)
	}
	if _, err := Path(s.root, Loc{Kind: KindIcon, Mailbox: Mailbox{Tenant: mbA.Tenant}, Blob: "example.com"}); err == nil {
		t.Fatal("a domain name reaches the file system")
	}
	if err := s.WriteIcon(mbA.Tenant, "example.com", make([]byte, MaxIconBytes+1)); err == nil {
		t.Fatal("an icon over the limit is written")
	}
	// what the JMAP capability reads (#1481): by key, whether one domain has an icon, whether the tenant has any
	if got, err := s.ReadIconByKey(mbA.Tenant, IconKey("example.com")); err != nil || string(got) != "png" {
		t.Fatalf("by key: %q %v", got, err)
	}
	if _, err := s.ReadIconByKey(mbA.Tenant, "../state"); err == nil {
		t.Fatal("a key out of form is read")
	}
	if _, err := s.ReadIconByKey(other, IconKey("example.com")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("another tenant reads it by key: %v", err)
	}
	for _, c := range []struct {
		tenant, domain string
		want           bool
	}{{mbA.Tenant, "example.com", true}, {mbA.Tenant, "example.org", false}, {other, "example.com", false}} {
		if got, err := s.HasIcon(c.tenant, c.domain); err != nil || got != c.want {
			t.Errorf("HasIcon(%s, %s): %v %v", c.tenant, c.domain, got, err)
		}
		if got, err := s.HasIcons(c.tenant); err != nil || got != (c.tenant == mbA.Tenant) {
			t.Errorf("HasIcons(%s): %v %v", c.tenant, got, err)
		}
	}
	if err := s.RemoveIcon(mbA.Tenant, "example.com"); err != nil {
		t.Fatal(err)
	}
	if got, err := s.HasIcons(mbA.Tenant); err != nil || got {
		t.Fatalf("HasIcons after the last icon went: %v %v", got, err)
	}
	if err := s.RemoveIcon(mbA.Tenant, "example.com"); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteIconState(mbA.Tenant, []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if got, err := s.ReadIconState(mbA.Tenant, 10); err != nil || string(got) != `{}` {
		t.Fatalf("%q %v", got, err)
	}
}

// Remove icons (#1495): Empty removes every icon and the state of one store, and then its directory, so nothing of
// it is left on disk; another tenant's store and what is not the store's own stay.
func TestEmptyRemovesEveryIconAndTheState(t *testing.T) {
	s := newTestStore(t, nil)
	other := "33333333-3333-4333-8333-333333333333"
	for _, d := range []string{"example.com", "example.org"} {
		if err := s.WriteIcon(mbA.Tenant, d, []byte("png")); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.WriteIconState(mbA.Tenant, []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteIcon(other, "example.com", []byte("png")); err != nil {
		t.Fatal(err)
	}
	n, err := s.TenantIcons(mbA.Tenant).Empty()
	if err != nil || n != 2 {
		t.Fatalf("%d %v", n, err)
	}
	dir := filepath.Join(s.root, "tenants", mbA.Tenant, "icons")
	if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the icons directory is still there: %v", err)
	}
	if ok, _ := s.HasIcon(other, "example.com"); !ok {
		t.Fatal("another tenant's icon went")
	}
	// again, and on a store that never had any: nothing to do, no error
	if n, err := s.TenantIcons(mbA.Tenant).Empty(); err != nil || n != 0 {
		t.Fatalf("%d %v", n, err)
	}
	// a file that is not the store's own is left, and keeps the directory
	if err := s.WriteIcon(mbA.Tenant, "example.com", []byte("png")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if n, err := s.TenantIcons(mbA.Tenant).Empty(); err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "notes.txt")); err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.HasIcon(mbA.Tenant, "example.com"); ok {
		t.Fatal("the icon is still there")
	}
}
