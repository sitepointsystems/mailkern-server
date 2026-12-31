// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"bytes"
	"fmt"
	"io"
	"log/slog"
	"net/textproto"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/backupstatus"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// /healthz reports the store's backup status as it is at each request, and stays ok when the backup is old and failed.
func TestTheDaemonReportsTheBackupStatus(t *testing.T) {
	root := filepath.Join(t.TempDir(), "mailkern-mail")
	addrs := startDaemon(t, map[string]string{
		envHostname: "mx.example.com", envMailboxes: mailboxFile(t), envStoreDir: root,
		envSpoolDir: filepath.Join(root, "spool", "inbound"),
	})
	c, err := textproto.Dial("tcp", addrs.SMTP) // startDaemon expects a session
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	expect(t, c, 220, "mx.example.com ESMTP")
	if b, _ := healthz(t, addrs.Internal)["backups"].(map[string]any); b["state"] != backupstatus.StateNone {
		t.Fatalf("%v", b)
	}
	long := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := backupstatus.RecordBackup(root, backupstatus.Backup{Started: long, Finished: long, Tenants: 1}, []string{mbOne.Tenant}); err != nil {
		t.Fatal(err)
	}
	// the off-site copy's file (#1720) is read at each request too, and a damaged one changes nothing else
	offsite := func(content string) map[string]any {
		t.Helper()
		if content != "" {
			if err := os.WriteFile(filepath.Join(root, backupstatus.Dir, backupstatus.OffsiteFile), []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		h := healthz(t, addrs.Internal)
		b, _ := h["backups"].(map[string]any)
		o, _ := b["offsite"].(map[string]any)
		if h["status"] != "ok" || b["state"] != backupstatus.StateRecorded || o == nil {
			t.Fatalf("%v", h)
		}
		return o
	}
	if o := offsite(""); o["state"] != backupstatus.StateNone {
		t.Fatalf("%v", o)
	}
	if o := offsite(`{"version":1,"last_copy":`); o["state"] != backupstatus.StateUnreadable {
		t.Fatalf("%v", o)
	}
	run := `{"finished_at":"2026-01-01T00:30:00Z","ok":true,"backup_finished_at":"2026-01-01T00:00:00Z"}`
	o := offsite(`{"version":1,"last_copy":` + run + `,"last_good_copy":` + run + `}`)
	if g, _ := o["last_good_copy"].(map[string]any); o["state"] != backupstatus.StateRecorded || g["ok"] != true || g["backup_finished_at"] != "2026-01-01T00:00:00Z" {
		t.Fatalf("%v", o)
	}
	h := healthz(t, addrs.Internal)
	b, _ := h["backups"].(map[string]any)
	last, _ := b["last_backup"].(map[string]any)
	if h["status"] != "ok" || b["state"] != backupstatus.StateRecorded || last["ok"] != false || last["failed"] != float64(1) || last["started_at"] != "2026-01-01T00:00:00Z" {
		t.Fatalf("%v", h)
	}
}

// The backup drill (docs/MAILSERVER.md, section 2, "Backup and restore"): the daemon takes mail over SMTP while
// backups are made of its store from outside it, as mk-admin backup does from another process. Every backup
// restores without damage or a missing message, and the last, made once the mail has settled, restores every
// delivered message byte for byte.
func TestBackupDrillWhileTheDaemonDelivers(t *testing.T) {
	root := filepath.Join(t.TempDir(), "mailkern-mail")
	addrs := startDaemon(t, map[string]string{
		envHostname: "mx.example.com", envMailboxes: mailboxFile(t), envStoreDir: root,
		envSpoolDir: filepath.Join(root, "spool", "inbound"),
	})
	const messages = 40
	sent := make(chan error, 1)
	go func() {
		c, err := textproto.Dial("tcp", addrs.SMTP)
		if err != nil {
			sent <- err
			return
		}
		defer c.Close()
		step := func(cmd string, code int) error {
			if cmd != "" {
				if err := c.PrintfLine("%s", cmd); err != nil {
					return err
				}
			}
			_, _, err := c.ReadResponse(code)
			return err
		}
		if err := step("", 220); err != nil {
			sent <- err
			return
		}
		if err := step("EHLO client.example.org", 250); err != nil {
			sent <- err
			return
		}
		for i := range messages {
			for _, s := range []struct {
				cmd  string
				code int
			}{{"MAIL FROM:<sender@example.org>", 250}, {"RCPT TO:<one@example.com>", 250}, {"RCPT TO:<two@example.com>", 250}, {"DATA", 354}} {
				if err := step(s.cmd, s.code); err != nil {
					sent <- err
					return
				}
			}
			w := c.DotWriter()
			fmt.Fprintf(w, "Subject: drill %d\r\n\r\n%s", i, bytes.Repeat([]byte("a line of the drill\r\n"), 60))
			_ = w.Close()
			if err := step("", 250); err != nil {
				sent <- err
				return
			}
		}
		sent <- step("QUIT", 221)
	}()

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	backupOnce := func() store.RestoreReport {
		t.Helper()
		st, err := store.OpenForBackup(root, log)
		if err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		if _, err := st.BackupTenant(mbOne.Tenant, &buf); err != nil {
			t.Fatal(err)
		}
		rep, err := store.RestoreTenant(filepath.Join(t.TempDir(), "restored"), &buf, log)
		if err != nil || rep.Missing != 0 || len(rep.Damaged) != 0 {
			t.Fatalf("%+v %v", rep, err)
		}
		return rep
	}
	// Backups while the mail comes in (the tenant appears with the first delivery).
	during, done := 0, false
	for giveUp := time.Now().Add(30 * time.Second); !done; {
		select {
		case err := <-sent:
			if err != nil {
				t.Fatal(err)
			}
			done = true
			continue
		default:
		}
		if time.Now().After(giveUp) {
			t.Fatal("the mail was not sent in time")
		}
		if st, err := store.OpenForBackup(root, log); err == nil {
			if tenants, _ := st.Tenants(); len(tenants) == 1 {
				backupOnce()
				during++
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	deadline := time.Now().Add(10 * time.Second)
	for healthz(t, addrs.Internal)["delivery"].(map[string]any)["entries"] != float64(messages) && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	rep := backupOnce()
	if rep.Messages != 2*messages || rep.Orphans != 0 || rep.Mailboxes != 2 {
		t.Fatalf("%+v", rep)
	}
	restored := filepath.Join(t.TempDir(), "restored")
	st, _ := store.OpenForBackup(root, log)
	var buf bytes.Buffer
	if _, err := st.BackupTenant(mbOne.Tenant, &buf); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RestoreTenant(restored, &buf, log); err != nil {
		t.Fatal(err)
	}
	for _, mb := range []store.Mailbox{mbOne, mbTwo} {
		a, b := delivered(t, root, mb), delivered(t, restored, mb)
		slices.Sort(a)
		slices.Sort(b)
		if len(a) != messages || !slices.Equal(a, b) {
			t.Fatalf("%s: %d delivered, %d restored, or the bytes differ", mb.ID, len(a), len(b))
		}
	}
	t.Logf("drill: %d backups during delivery, then %d messages in %d mailboxes restored, %d missing, %d damaged", during, rep.Messages, rep.Mailboxes, rep.Missing, len(rep.Damaged))
}
