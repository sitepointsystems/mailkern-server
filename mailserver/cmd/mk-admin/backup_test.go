package main

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

var (
	adminTenant = "88888888-8888-4888-8888-888888888888"
	adminMB     = store.Mailbox{Tenant: adminTenant, ID: "99999999-9999-4999-8999-999999999999"}
)

func discard() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// mailStore makes a store with one mailbox, three messages and one held message.
func mailStore(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "mailkern-mail")
	st, err := store.New(root, discard())
	if err != nil {
		t.Fatal(err)
	}
	h, err := st.Open(adminMB)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		if _, err := h.Append(h.Inbox(), strings.NewReader("Subject: "+strings.Repeat("m", i+1)+"\r\n\r\nbody\r\n"), time.Now(), store.FlagSeen, nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.Quarantine(adminMB, strings.Repeat("cd", 16), nil, strings.NewReader("Subject: held\r\n\r\nx\r\n")); err != nil {
		t.Fatal(err)
	}
	return root
}

func runAdmin(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := run(args, strings.NewReader(""), &out, &errOut)
	return code, out.String(), errOut.String()
}

// backup writes a gzipped tar per tenant (mode 0600, in a 0700 directory), keeps the newest -keep, and restore
// puts the tenant into another store, whose messages are the same bytes.
func TestBackupRestoreVerify(t *testing.T) {
	root := mailStore(t)
	out := filepath.Join(t.TempDir(), "backups")
	start := time.Date(2026, 12, 7, 6, 0, 0, 0, time.UTC)
	for i := range 3 {
		var o, e bytes.Buffer
		if code := backup([]string{"-store", root, "-out", out}, &o, &e, start.Add(time.Duration(i)*6*time.Hour)); code != 0 {
			t.Fatalf("exit %d: %s", code, e.String())
		}
		if !strings.Contains(o.String(), "backup "+adminTenant+" ") || !strings.Contains(o.String(), "messages=3 held=1") {
			t.Fatal(o.String())
		}
	}
	files, err := backupFiles(out, adminTenant)
	if err != nil || len(files) != 2 || !strings.Contains(files[1], "20261207T180000Z") {
		t.Fatalf("%v %v", files, err)
	}
	newest := filepath.Join(out, files[1])
	info, _ := os.Stat(newest)
	dir, _ := os.Stat(out)
	if info.Mode().Perm() != 0o600 || dir.Mode().Perm() != 0o700 {
		t.Fatalf("%v %v", info.Mode(), dir.Mode())
	}

	// verify-backup: a scratch store, then nothing left.
	scratch := t.TempDir()
	code, stdout, stderr := runAdmin(t, "verify-backup", "-tmp", scratch, newest)
	var rep store.RestoreReport
	if code != 0 || json.Unmarshal([]byte(stdout), &rep) != nil || rep.Messages != 3 || rep.Quarantined != 1 || rep.Missing != 0 {
		t.Fatalf("exit %d: %s %s", code, stdout, stderr)
	}
	if entries, _ := os.ReadDir(scratch); len(entries) != 0 {
		t.Fatalf("scratch left: %v", entries)
	}

	// restore into a new store; again is refused.
	dst := filepath.Join(t.TempDir(), "restored")
	if code, stdout, stderr := runAdmin(t, "restore", "-store", dst, newest); code != 0 || !strings.Contains(stdout, `"messages": 3`) {
		t.Fatalf("exit %d: %s %s", code, stdout, stderr)
	}
	if code, _, stderr := runAdmin(t, "restore", "-store", dst, newest); code != 1 || !strings.Contains(stderr, "the tenant exists") {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	a, _ := store.New(root, discard())
	b, _ := store.New(dst, discard())
	ha, _ := a.Open(adminMB)
	hb, _ := b.Open(adminMB)
	ma, _ := ha.Messages(ha.Inbox())
	mbm, _ := hb.Messages(hb.Inbox())
	if len(ma) != 3 || len(mbm) != 3 {
		t.Fatalf("%d %d", len(ma), len(mbm))
	}
	for i := range ma {
		ra, _ := a.OpenBlob(adminMB, ma[i].Blob)
		rb, _ := b.OpenBlob(adminMB, mbm[i].Blob)
		ba, _ := io.ReadAll(ra)
		bb, _ := io.ReadAll(rb)
		ra.Close()
		rb.Close()
		if !bytes.Equal(ba, bb) || len(ba) == 0 {
			t.Fatalf("message %d differs", i)
		}
	}
	if held, err := b.Quarantined(adminMB, strings.Repeat("cd", 16)); err != nil || !held {
		t.Fatal("held message")
	}
}

// A cut or damaged backup file is refused by restore and verify-backup, and leaves no tenant.
func TestDamagedBackupFiles(t *testing.T) {
	root := mailStore(t)
	out := t.TempDir()
	if code := backup([]string{"-store", root, "-out", out}, io.Discard, io.Discard, time.Now()); code != 0 {
		t.Fatal(code)
	}
	files, _ := backupFiles(out, adminTenant)
	data, err := os.ReadFile(filepath.Join(out, files[0]))
	if err != nil {
		t.Fatal(err)
	}
	flipped := bytes.Clone(data)
	flipped[len(flipped)-6] ^= 0xff // in the gzip trailer: the CRC
	for name, content := range map[string][]byte{
		"cut":       data[:len(data)/2],
		"crc":       flipped,
		"not gzip":  []byte("plain text"),
		"empty":     nil,
		"gzip only": data[:10],
	} {
		p := filepath.Join(t.TempDir(), "b.tar.gz")
		if err := os.WriteFile(p, content, 0o600); err != nil {
			t.Fatal(err)
		}
		dst := filepath.Join(t.TempDir(), "restored")
		if code, _, _ := runAdmin(t, "restore", "-store", dst, p); code != 1 {
			t.Fatalf("%s: restore exit %d", name, code)
		}
		if name != "crc" {
			if _, err := os.Stat(tenantDir(t, dst)); err == nil {
				t.Fatalf("%s: a tenant is left", name)
			}
		}
		if code, _, _ := runAdmin(t, "verify-backup", "-tmp", t.TempDir(), p); code != 1 {
			t.Fatalf("%s: verify exit %d", name, code)
		}
	}
}

func TestBackupArguments(t *testing.T) {
	root := mailStore(t)
	for _, c := range []struct {
		args []string
		code int
		err  string
	}{
		{[]string{"backup", "-store", root, "-out", filepath.Join(filepath.Dir(tenantDir(t, root)), "x")}, 2, "-out must not be"},
		{[]string{"backup", "-store", root, "-out", root}, 2, "-out must not be"},
		{[]string{"backup", "-store", root, "-out", filepath.Join(root, "tmp")}, 2, "-out must not be"},
		{[]string{"backup", "-store", root, "-keep", "0"}, 2, "mk-admin backup:"},
		{[]string{"backup", "-store", root, "-tenant", "../x"}, 2, "mk-admin backup:"},
		{[]string{"backup", "-store", root, "extra"}, 2, "mk-admin backup:"},
		{[]string{"backup", "-store", filepath.Join(t.TempDir(), "none")}, 1, "no store"},
		{[]string{"backup", "-store", root, "-tenant", "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", "-out", t.TempDir()}, 1, "no tenant"},
		{[]string{"restore"}, 2, "mk-admin restore:"},
		{[]string{"restore", "-store", t.TempDir(), filepath.Join(t.TempDir(), "missing.tar.gz")}, 1, "mk-admin restore:"},
		{[]string{"verify-backup", "a", "b"}, 2, "mk-admin verify-backup:"},
	} {
		code, _, stderr := runAdmin(t, c.args...)
		if code != c.code || !strings.Contains(stderr, c.err) {
			t.Fatalf("%v: exit %d, %s", c.args, code, stderr)
		}
	}
	// The default -out is STORE/backups; an empty store has nothing to back up.
	if code, stdout, _ := runAdmin(t, "backup", "-store", root); code != 0 || !strings.Contains(stdout, "backup "+adminTenant) {
		t.Fatal(stdout)
	}
	if files, _ := backupFiles(filepath.Join(root, "backups"), adminTenant); len(files) != 1 {
		t.Fatal(files)
	}
	empty := filepath.Join(t.TempDir(), "empty")
	if _, err := store.New(empty, discard()); err != nil {
		t.Fatal(err)
	}
	if code, stdout, _ := runAdmin(t, "backup", "-store", empty); code != 0 || !strings.Contains(stdout, "no tenant") {
		t.Fatal(stdout)
	}
}

// A backup leaves tmp/ alone (mk-mail may be writing there), and removes only its own day-old partial files.
func TestBackupLeavesTmpAndOldPartials(t *testing.T) {
	root := mailStore(t)
	inFlight := filepath.Join(root, "tmp", strings.Repeat("ef", 16)+".tmp")
	if err := os.WriteFile(inFlight, []byte("a delivery being written"), 0o600); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	old := filepath.Join(out, backupPrefix+adminTenant+"-20260101T000000Z"+backupSuffix+".partial")
	fresh := filepath.Join(out, backupPrefix+adminTenant+"-20261207T000000Z"+backupSuffix+".partial")
	other := filepath.Join(out, "notes.txt")
	for _, p := range []string{old, fresh, other} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	if err := os.Chtimes(old, now.Add(-48*time.Hour), now.Add(-48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if code := backup([]string{"-store", root, "-out", out}, io.Discard, io.Discard, now); code != 0 {
		t.Fatal(code)
	}
	if _, err := os.Stat(inFlight); err != nil {
		t.Fatal("the delivery in tmp/ was touched")
	}
	if _, err := os.Stat(old); err == nil {
		t.Fatal("the old partial is still there")
	}
	for _, p := range []string{fresh, other} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("%s removed", p)
		}
	}
}

// tenantDir is where a store keeps the test tenant (store.Path builds every path in a store).
func tenantDir(t *testing.T, root string) string {
	t.Helper()
	p, err := store.Path(root, store.Loc{Kind: store.KindTenant, Mailbox: store.Mailbox{Tenant: adminTenant}})
	if err != nil {
		t.Fatal(err)
	}
	return p
}
