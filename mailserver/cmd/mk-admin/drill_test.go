// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/backupstatus"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/carddav"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The restore drill of the go-live backup gate (docs/OPERATIONS.md, "The restore drill on a copy", #1694): the
// mk-mail-data volume is copied, `mk-admin backup` runs on the copy exactly as the cron line runs it (no -out, so
// the files go to backups/ on the volume), every file passes verify-backup with its scratch store on the volume,
// and restore puts every tenant into an empty volume whose mail, folders, held mail and contacts are those of the
// copy. The live volume and the copy's store are only read.
func TestRestoreDrillOnACopyOfTheVolume(t *testing.T) {
	// the live volume: two tenants, a second folder, a held message and a contact
	live := mailStore(t)
	withContact(t, live)
	other := store.Mailbox{Tenant: "77777777-7777-4777-8777-777777777777", ID: "66666666-6666-4666-8666-666666666666"}
	st, err := store.New(live, discard())
	if err != nil {
		t.Fatal(err)
	}
	h, err := st.Open(other)
	if err != nil {
		t.Fatal(err)
	}
	projects, err := h.CreateFolder("Projects")
	if err != nil {
		t.Fatal(err)
	}
	for i, f := range []string{h.Inbox(), projects.ID, projects.ID} {
		msg := "Subject: other " + strings.Repeat("x", i+1) + "\r\n\r\nbody\r\n"
		if _, err := h.Append(f, strings.NewReader(msg), time.Now(), 0, nil); err != nil {
			t.Fatal(err)
		}
	}
	liveBefore := treeHashes(t, live, "")

	// 1. a copy of the volume; the drill never runs on the live one
	cp := filepath.Join(t.TempDir(), "mk-mail-data-copy")
	copyTree(t, live, cp)
	copyBefore := treeHashes(t, cp, "")

	// 2. the cron line's command on the copy: `mk-admin backup` with the store's default -out
	code, stdout, stderr := runAdmin(t, "backup", "-store", cp)
	if code != 0 || strings.Count(stdout, "\n") != 2 {
		t.Fatalf("backup exit %d: %s %s", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "backup "+adminTenant+" ") || !strings.Contains(stdout, "backup "+other.Tenant+" ") {
		t.Fatal(stdout)
	}
	if got := treeHashes(t, cp, "backups"); !equalHashes(got, copyBefore) {
		t.Fatal("the backup changed the copy's store")
	}
	backups := filepath.Join(cp, "backups")
	var files []string
	for _, tenant := range []string{adminTenant, other.Tenant} {
		names, err := backupFiles(backups, tenant)
		if err != nil || len(names) != 1 {
			t.Fatalf("tenant %s: %v %v", tenant, names, err)
		}
		files = append(files, filepath.Join(backups, names[0]))
	}

	// 3. verify-backup on each file, the scratch store on the volume as in the runbook, and nothing left
	want := map[string]int{adminTenant: 3, other.Tenant: 3}
	for _, f := range files {
		code, stdout, stderr := runAdmin(t, "verify-backup", "-tmp", backups, "-store", cp, f)
		var rep store.RestoreReport
		if code != 0 || json.Unmarshal([]byte(stdout), &rep) != nil {
			t.Fatalf("verify-backup exit %d: %s %s", code, stdout, stderr)
		}
		if rep.Messages != want[rep.Tenant] || rep.Missing != 0 || len(rep.Damaged) != 0 {
			t.Fatalf("verify-backup report: %s", stdout)
		}
	}
	if entries, _ := os.ReadDir(backups); len(entries) != len(files)+1 { // the files and status.json
		t.Fatalf("verify-backup left a scratch store: %v", entries)
	}
	if r := backupstatus.ReportOf(cp); r.LastGood == nil || r.LastGood.Tenants != 2 || r.LastGoodCheck == nil {
		t.Fatalf("the drill is not recorded: %+v", r)
	}

	// 4. restore every tenant into an empty volume
	restored := filepath.Join(t.TempDir(), "mk-mail-data-restored")
	for _, f := range files {
		if code, stdout, stderr := runAdmin(t, "restore", "-store", restored, f); code != 0 {
			t.Fatalf("restore exit %d: %s %s", code, stdout, stderr)
		}
	}

	// 5. the restored volume holds what the copy held
	src, err := store.New(cp, discard())
	if err != nil {
		t.Fatal(err)
	}
	dst, err := store.New(restored, discard())
	if err != nil {
		t.Fatal(err)
	}
	if n := sameMail(t, src, dst, adminMB) + sameMail(t, src, dst, other); n != 6 {
		t.Fatalf("%d messages compared", n)
	}
	if held, err := dst.Quarantined(adminMB, strings.Repeat("cd", 16)); err != nil || !held {
		t.Fatal("the held message was not restored")
	}
	cs, err := carddav.OpenStorage(filepath.Join(restored, "contacts"), discard())
	if err != nil {
		t.Fatal(err)
	}
	d, err := carddav.NewDirect(cs, carddav.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	if snap, err := d.Snapshot(adminMB); err != nil || len(snap.Cards) != 1 {
		t.Fatalf("contacts: %v %v", snap, err)
	}

	// the live volume was never touched
	if !equalHashes(treeHashes(t, live, ""), liveBefore) {
		t.Fatal("the drill changed the live volume")
	}
}

// sameMail checks that mb has the same folders in both stores, each with the same messages (bytes and flags), and
// returns how many messages it compared.
func sameMail(t *testing.T, a, b *store.Store, mb store.Mailbox) int {
	t.Helper()
	ha, err := a.Open(mb)
	if err != nil {
		t.Fatal(err)
	}
	hb, err := b.Open(mb)
	if err != nil {
		t.Fatal(err)
	}
	fa, fb := ha.Folders(), hb.Folders()
	if len(fa) != len(fb) {
		t.Fatalf("mailbox %s: %d folders, restored %d", mb.ID, len(fa), len(fb))
	}
	n := 0
	for i := range fa {
		if fa[i].ID != fb[i].ID || fa[i].Name != fb[i].Name || fa[i].UIDValidity != fb[i].UIDValidity {
			t.Fatalf("mailbox %s: folder %+v, restored %+v", mb.ID, fa[i], fb[i])
		}
		ma, err := ha.Messages(fa[i].ID)
		if err != nil {
			t.Fatal(err)
		}
		mbm, err := hb.Messages(fb[i].ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(ma) != len(mbm) {
			t.Fatalf("folder %s: %d messages, restored %d", fa[i].Name, len(ma), len(mbm))
		}
		for j := range ma {
			if ma[j].UID != mbm[j].UID || ma[j].Blob != mbm[j].Blob || ma[j].Flags != mbm[j].Flags {
				t.Fatalf("folder %s: message %d differs", fa[i].Name, j)
			}
			if !bytes.Equal(blobBytes(t, a, mb, ma[j].Blob), blobBytes(t, b, mb, mbm[j].Blob)) {
				t.Fatalf("folder %s: message %d's bytes differ", fa[i].Name, j)
			}
			n++
		}
	}
	return n
}

func blobBytes(t *testing.T, s *store.Store, mb store.Mailbox, blob string) []byte {
	t.Helper()
	r, err := s.OpenBlob(mb, blob)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	data, err := io.ReadAll(r)
	if err != nil || len(data) == 0 {
		t.Fatalf("blob %s: %d bytes, %v", blob, len(data), err)
	}
	return data
}

// copyTree copies the regular files and directories under src to dst, as a copy of the volume would.
func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if e.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		if !e.Type().IsRegular() {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// treeHashes maps each regular file under root (but those under skip) to its content's hash.
func treeHashes(t *testing.T, root, skip string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		if skip != "" && (rel == skip || strings.HasPrefix(rel, skip+string(filepath.Separator))) {
			if e.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !e.Type().IsRegular() {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		out[filepath.ToSlash(rel)] = hex.EncodeToString(sum[:])
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func equalHashes(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}
