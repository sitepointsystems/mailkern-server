// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/backupstatus"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// A good run, a one-tenant run, a partly failed run: what each leaves in the store's backup status (#1719).
func TestBackupRecordsItsStatus(t *testing.T) {
	root := mailStore(t)
	other := store.Mailbox{Tenant: "77777777-7777-4777-8777-777777777777", ID: "66666666-6666-4666-8666-666666666666"}
	st, err := store.New(root, discard())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Open(other); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir() // the status is in the store, wherever the files go
	start := time.Date(2026, 12, 7, 5, 45, 0, 0, time.UTC)

	// one tenant: never a full backup, so nothing is recorded
	if code := backup([]string{"-store", root, "-out", out, "-tenant", adminTenant}, io.Discard, io.Discard, start.Add(-time.Hour)); code != 0 {
		t.Fatal(code)
	}
	if r := backupstatus.ReportOf(root); r.State != backupstatus.StateNone {
		t.Fatalf("%+v", r)
	}

	if code := backup([]string{"-store", root, "-out", out}, io.Discard, io.Discard, start); code != 0 {
		t.Fatal(code)
	}
	var size int64
	for _, id := range []string{adminTenant, other.Tenant} {
		info, err := os.Stat(filepath.Join(out, backupPrefix+id+"-20261207T054500Z"+backupSuffix))
		if err != nil {
			t.Fatal(err)
		}
		size += info.Size()
	}
	good := backupstatus.ReportOf(root).LastBackup
	if good == nil || !good.OK || good.Tenants != 2 || good.Failed != 0 || good.Bytes != size || !good.Started.Equal(start) || good.Finished.Before(start) {
		t.Fatalf("%+v, %d bytes written", good, size)
	}

	// a file in the way of one tenant's backup: the other is backed up, and the run has failed
	later := start.Add(6 * time.Hour)
	inTheWay := filepath.Join(out, backupPrefix+other.Tenant+"-20261207T114500Z"+backupSuffix)
	if err := os.WriteFile(inTheWay, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := backup([]string{"-store", root, "-out", out}, io.Discard, io.Discard, later); code != 1 {
		t.Fatal(code)
	}
	// a one-tenant run after it changes nothing
	if code := backup([]string{"-store", root, "-out", out, "-tenant", adminTenant}, io.Discard, io.Discard, later.Add(time.Hour)); code != 0 {
		t.Fatal(code)
	}
	r := backupstatus.ReportOf(root)
	if b := r.LastBackup; b.OK || b.Tenants != 2 || b.Failed != 1 || len(b.FailedIDs) != 1 || b.FailedIDs[0] != other.Tenant || !b.Started.Equal(later) {
		t.Fatalf("%+v", b)
	}
	if !r.LastGood.Started.Equal(start) || r.LastGood.Bytes != size {
		t.Fatalf("%+v", r.LastGood)
	}

	// the backup directory cannot be made: no tenant is covered
	blocked := filepath.Join(inTheWay, "backups")
	if code := backup([]string{"-store", root, "-out", blocked}, io.Discard, io.Discard, later); code != 1 {
		t.Fatal(code)
	}
	if r := backupstatus.ReportOf(root); r.LastBackup.OK || r.LastBackup.Failed != 2 || !r.LastGood.Started.Equal(start) {
		t.Fatalf("%+v", r)
	}
}

// A status that cannot be written is a warning: the backup and the check still pass.
func TestAStatusThatCannotBeWrittenIsAWarning(t *testing.T) {
	root := mailStore(t)
	if err := os.MkdirAll(filepath.Join(root, backupstatus.Dir, backupstatus.File), 0o700); err != nil {
		t.Fatal(err)
	}
	var o, e bytes.Buffer
	if code := backup([]string{"-store", root}, &o, &e, time.Now()); code != 0 || !strings.Contains(e.String(), "warning: the backup status was not recorded") {
		t.Fatalf("exit %d: %s", code, e.String())
	}
	files, err := backupFiles(filepath.Join(root, "backups"), adminTenant)
	if err != nil || len(files) != 1 {
		t.Fatalf("%v %v", files, err)
	}
	code, _, stderr := runAdmin(t, "verify-backup", "-tmp", t.TempDir(), "-store", root, filepath.Join(root, "backups", files[0]))
	if code != 0 || !strings.Contains(stderr, "warning: the result was not recorded") {
		t.Fatalf("exit %d: %s", code, stderr)
	}
}

func TestVerifyBackupRecordsItsResult(t *testing.T) {
	root := mailStore(t)
	out := t.TempDir()
	if code := backup([]string{"-store", root, "-out", out}, io.Discard, io.Discard, time.Now()); code != 0 {
		t.Fatal(code)
	}
	files, err := backupFiles(out, adminTenant)
	if err != nil || len(files) != 1 {
		t.Fatalf("%v %v", files, err)
	}
	file := filepath.Join(out, files[0])
	verify := func(want int, args ...string) backupstatus.Report {
		t.Helper()
		if code, _, stderr := runAdmin(t, append([]string{"verify-backup", "-tmp", t.TempDir()}, args...)...); code != want {
			t.Fatalf("%v: exit %d: %s", args, code, stderr)
		}
		return backupstatus.ReportOf(root)
	}
	if r := verify(0, file); r.LastCheck != nil {
		t.Fatalf("recorded without -store: %+v", r.LastCheck)
	}
	if r := verify(1, "-store", root, file+".mistyped"); r.LastCheck != nil {
		t.Fatalf("a missing file is recorded: %+v", r.LastCheck)
	}
	r := verify(0, "-store", root, file)
	if r.LastCheck == nil || !r.LastCheck.OK || r.LastCheck.Missing != 0 || r.LastCheck.Damaged != 0 || r.LastGoodCheck == nil {
		t.Fatalf("%+v", r)
	}
	if r.LastGood == nil {
		t.Fatal("the check dropped the backup's record")
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	cut := filepath.Join(out, "cut.tar.gz")
	if err := os.WriteFile(cut, data[:len(data)/2], 0o600); err != nil {
		t.Fatal(err)
	}
	if r := verify(1, "-store", root, cut); r.LastCheck.OK || !r.LastGoodCheck.OK {
		t.Fatalf("%+v", r)
	}
}
