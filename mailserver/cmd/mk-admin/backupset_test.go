// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/carddav"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

const adminCard = "BEGIN:VCARD\r\nVERSION:4.0\r\nUID:urn:uuid:admin-card\r\nFN:Example Person\r\nEND:VCARD\r\n"

// withContact gives the test mailbox a contact in STORE/contacts, as mk-mail keeps them.
func withContact(t *testing.T, root string) {
	t.Helper()
	st, err := carddav.OpenStorage(filepath.Join(root, "contacts"), discard())
	if err != nil {
		t.Fatal(err)
	}
	d, err := carddav.NewDirect(st, carddav.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	snap, err := d.Snapshot(adminMB)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.CreateCard(adminMB, snap.Books[0].ID, []byte(adminCard)); err != nil {
		t.Fatal(err)
	}
}

// -target-file: a set to the target a file describes, listed and checked through it; the file must not be
// readable by others; a target that cannot be reached says why; DIR and -target-file together are refused.
func TestBackupTargetFile(t *testing.T) {
	root := mailStore(t)
	dir := filepath.Join(t.TempDir(), "sets")
	targetFile := filepath.Join(t.TempDir(), "target.json")
	if err := os.WriteFile(targetFile, []byte(`{"type":"local","path":`+strconv.Quote(dir)+`}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, stderr := runAdmin(t, "backup-target-check", "-target-file", targetFile); code != 0 || !strings.HasPrefix(out, "ok local ") {
		t.Fatalf("exit %d: %s %s", code, out, stderr)
	}
	if code, out, stderr := runAdmin(t, "backup-set", "-store", root, "-target-file", targetFile); code != 0 || !strings.Contains(out, "tenants=1") {
		t.Fatalf("exit %d: %s %s", code, out, stderr)
	}
	if code, out, stderr := runAdmin(t, "backup-sets", "-target-file", targetFile); code != 0 || !strings.HasPrefix(out, "set ") {
		t.Fatalf("exit %d: %s %s", code, out, stderr)
	}
	// a local target in the store is refused through a file as through DIR
	inStore := filepath.Join(t.TempDir(), "in-store.json")
	_ = os.WriteFile(inStore, []byte(`{"type":"local","path":`+strconv.Quote(filepath.Dir(tenantDir(t, root)))+`}`), 0o600)
	if code, _, stderr := runAdmin(t, "backup-set", "-store", root, "-target-file", inStore); code != 2 || !strings.Contains(stderr, "the target must not be") {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	// and so is a spelling of the store the guard would not see before the path is cleaned
	sep := string(filepath.Separator)
	for _, p := range []string{root + sep, root + sep + ".." + sep + filepath.Base(root) + sep + "tmp"} {
		_ = os.WriteFile(inStore, []byte(`{"type":"local","path":`+strconv.Quote(p)+`}`), 0o600)
		if code, _, stderr := runAdmin(t, "backup-set", "-store", root, "-target-file", inStore); code != 2 || !strings.Contains(stderr, "the target must not be") {
			t.Fatalf("%s: exit %d: %s", p, code, stderr)
		}
	}
	// nothing listens on the port: the check says the connection was refused, and never prints the password
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	remote := filepath.Join(t.TempDir(), "remote.json")
	_ = os.WriteFile(remote, []byte(`{"type":"webdav","url":"https://`+addr+`/mk","user":"u10001","password":"example-secret-pw"}`), 0o600)
	code, out, stderr := runAdmin(t, "backup-target-check", "-target-file", remote)
	if code != 1 || !strings.Contains(stderr, "the connection was refused") || strings.Contains(out+stderr, "example-secret-pw") {
		t.Fatalf("exit %d: %s %s", code, out, stderr)
	}
	if runtime.GOOS != "windows" {
		_ = os.Chmod(remote, 0o644)
		if code, _, stderr := runAdmin(t, "backup-target-check", "-target-file", remote); code != 2 || !strings.Contains(stderr, "chmod 600") {
			t.Fatalf("exit %d: %s", code, stderr)
		}
	}
	bad := filepath.Join(t.TempDir(), "bad.json")
	_ = os.WriteFile(bad, []byte(`{"type":"webdav","password":"example-secret-pw"`), 0o600)
	for _, args := range [][]string{
		{"backup-target-check"},
		{"backup-target-check", "-target-file", targetFile, dir},
		{"backup-sets", "-target-file", targetFile, dir},
		{"backup-set", "-store", root, "-target-file", targetFile, dir},
		{"backup-target-check", "-target-file", bad},
		{"backup-target-check", "-target-file", filepath.Join(t.TempDir(), "none.json")},
	} {
		if code, out, stderr := runAdmin(t, args...); code != 2 || strings.Contains(out+stderr, "example-secret-pw") {
			t.Fatalf("%v: exit %d: %s", args, code, stderr)
		}
	}
}

// backup-key, backup-set with that key, backup-sets, and a restore of the set's file: refused without the key's
// file, done with it, the contact back with the mail. backup carries the contacts too.
func TestBackupSetCommands(t *testing.T) {
	root := mailStore(t)
	withContact(t, root)
	code, keyOut, _ := runAdmin(t, "backup-key")
	if code != 0 || !strings.HasPrefix(keyOut, "mkbackup1-") {
		t.Fatal(keyOut)
	}
	keyFile := filepath.Join(t.TempDir(), "backup.key")
	if err := os.WriteFile(keyFile, []byte(keyOut), 0o600); err != nil { // the comment line after it is ignored
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "sets")
	at := time.Date(2026, 12, 15, 3, 30, 0, 0, time.UTC)
	var o, e bytes.Buffer
	if code := backupSet([]string{"-store", root, "-key-file", keyFile, "-days", "7", target}, &o, &e, func() time.Time { return at }); code != 0 {
		t.Fatalf("exit %d: %s", code, e.String())
	}
	if !strings.Contains(o.String(), "set 20261215T033000Z tenants=1") || !strings.Contains(o.String(), "encrypted=true") {
		t.Fatal(o.String())
	}
	code, list, stderr := runAdmin(t, "backup-sets", target)
	if code != 0 || !strings.HasPrefix(list, "set 20261215T033000Z tenants=1 ") || !strings.Contains(list, " key=") {
		t.Fatalf("exit %d: %s %s", code, list, stderr)
	}
	file := filepath.Join(target, "20261215T033000Z", "mail-"+adminTenant+".tar.gz.enc")
	dst := filepath.Join(t.TempDir(), "restored")
	if code, _, stderr := runAdmin(t, "restore", "-store", dst, file); code != 1 || !strings.Contains(stderr, "backup key is needed") {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	code, out, stderr := runAdmin(t, "restore", "-store", dst, "-key-file", keyFile, file)
	var rep store.RestoreReport
	if code != 0 || json.Unmarshal([]byte(out), &rep) != nil || rep.Messages != 3 || rep.ContactCheck == nil || rep.ContactCheck.Objects != 1 {
		t.Fatalf("exit %d: %s %s", code, out, stderr)
	}
	cards, _ := filepath.Glob(filepath.Join(dst, "contacts", "accounts", adminTenant, adminMB.ID, "*", "*.vcf"))
	if len(cards) != 1 {
		t.Fatal(cards)
	}
	if data, _ := os.ReadFile(cards[0]); string(data) != adminCard {
		t.Fatalf("%q", data)
	}
	if code, out, stderr := runAdmin(t, "verify-backup", "-tmp", t.TempDir(), "-key-file", keyFile, file); code != 0 || !strings.Contains(out, `"contactCheck"`) {
		t.Fatalf("exit %d: %s %s", code, out, stderr)
	}

	// mk-admin backup holds the contacts by default, and leaves them out with -contacts off.
	if code, out, _ := runAdmin(t, "backup", "-store", root, "-out", t.TempDir()); code != 0 || !strings.Contains(out, "contact-accounts=1 contact-files=") {
		t.Fatal(out)
	}
	if code, out, _ := runAdmin(t, "backup", "-store", root, "-out", t.TempDir(), "-contacts", "off"); code != 0 || strings.Contains(out, "contact-") {
		t.Fatal(out)
	}

	for _, c := range []struct {
		args []string
		err  string
	}{
		{[]string{"backup-set", "-store", root}, "mk-admin backup-set:"},
		{[]string{"backup-set", "-store", root, "-days", "0", target}, "mk-admin backup-set:"},
		{[]string{"backup-set", "-store", root, filepath.Dir(tenantDir(t, root))}, "the target must not be"},
		{[]string{"backup-set", "-store", root, "-key-file", filepath.Join(t.TempDir(), "none"), target}, "-key-file"},
		{[]string{"backup-set", "-store", root, "-calendars", target, "-contacts", target, target}, "the same directory"},
		{[]string{"backup-sets"}, "mk-admin backup-sets:"},
		{[]string{"backup-sets", "a", "b"}, "mk-admin backup-sets:"},
		{[]string{"restore", "-store", dst, "-key-file", os.Args[0], file}, "-key-file"},
	} {
		if code, _, stderr := runAdmin(t, c.args...); code != 2 || !strings.Contains(stderr, c.err) {
			t.Fatalf("%v: exit %d, %s", c.args, code, stderr)
		}
	}
}
