package store

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// M6.1: a tenant's token database is <tenant>/bayes.db, reached by the tenant's store id only.
func TestBayesPath(t *testing.T) {
	root := "/var/lib/mailkern-mail"
	got, err := Path(root, Loc{Kind: KindBayes, Mailbox: Mailbox{Tenant: mbA.Tenant}})
	if want := filepath.Join(root, "tenants", mbA.Tenant, "bayes.db"); err != nil || got != want {
		t.Fatalf("%q %v", got, err)
	}
	for _, tenant := range []string{"", "..", strings.ToUpper(mbA.ID), "11111111-1111-4111-8111-11111111111/"} {
		if p, err := Path(root, Loc{Kind: KindBayes, Mailbox: Mailbox{Tenant: tenant}}); err == nil {
			t.Fatalf("tenant %q gave %q", tenant, p)
		}
	}
}

func TestBayesReadWrite(t *testing.T) {
	s := newTestStore(t, nil)
	if _, err := s.ReadBayes(mbA.Tenant, 1<<20); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a tenant without a database: %v", err)
	}
	if err := s.WriteBayes(mbA.Tenant, []byte("first")); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteBayes(mbA.Tenant, []byte("second")); err != nil {
		t.Fatal(err)
	}
	if got, err := s.ReadBayes(mbA.Tenant, 1<<20); err != nil || string(got) != "second" {
		t.Fatalf("%q %v", got, err)
	}
	// Tenants are apart.
	if _, err := s.ReadBayes(mbB.Tenant, 1<<20); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("tenant B sees: %v", err)
	}
	// The size limit.
	if _, err := s.ReadBayes(mbA.Tenant, 5); err == nil {
		t.Fatal("a file over the limit was read")
	}
	// No temporary file is left behind.
	tmp, _ := Path(s.root, Loc{Kind: KindTmpDir})
	if left, _ := os.ReadDir(tmp); len(left) != 0 {
		t.Fatalf("tmp holds %d files", len(left))
	}
	for _, bad := range []string{"..", "x"} {
		if _, err := s.ReadBayes(bad, 10); err == nil || errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("read with tenant %q: %v", bad, err)
		}
		if err := s.WriteBayes(bad, nil); err == nil {
			t.Fatalf("write with tenant %q", bad)
		}
	}
}

func TestBayesNotARegularFile(t *testing.T) {
	s := newTestStore(t, nil)
	p, _ := Path(s.root, Loc{Kind: KindBayes, Mailbox: Mailbox{Tenant: mbA.Tenant}})
	if err := os.MkdirAll(p, 0o700); err != nil { // a directory where the file should be
		t.Fatal(err)
	}
	if _, err := s.ReadBayes(mbA.Tenant, 1<<20); err == nil || errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a directory was read as the database: %v", err)
	}
}
