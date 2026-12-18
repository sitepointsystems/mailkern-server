// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"log/slog"
	"net/smtp"
	"path/filepath"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// A message delivered by SMTP is indexed, /healthz says so, and the check mk-admin runs finds it in the index.
func TestTheDaemonIndexesWhatItDelivers(t *testing.T) {
	root := filepath.Join(t.TempDir(), "mailkern-mail")
	addrs := startDaemon(t, map[string]string{
		envHostname: "mx.example.com", envMailboxes: mailboxFile(t), envStoreDir: root,
		envSpoolDir: filepath.Join(root, "spool", "inbound"), envSearchMemory: "33554432",
	})
	if st := healthz(t, addrs.Internal)["search_indexing"].(map[string]any); st["indexed"] != float64(0) || st["memory_max_bytes"] != float64(32<<20) {
		t.Fatalf("%v", st)
	}
	if err := smtp.SendMail(addrs.SMTP, nil, "sender@example.org", []string{"one@example.com"}, []byte("Subject: quarterly report\r\n\r\nbudget\r\n")); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		st := healthz(t, addrs.Internal)["search_indexing"].(map[string]any)
		if st["indexed"] == float64(1) && st["waiting"] == float64(0) {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("%v", st)
		}
	}
	st, err := store.OpenForBackup(root, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if rep, err := st.CheckSearch(mbOne); err != nil || !rep.Exists || rep.Messages != 1 || rep.Indexed != 1 || len(rep.Damaged) != 0 {
		t.Fatalf("%+v %v", rep, err)
	}
}

func TestTheSearchMemoryIsCheckedAtTheStart(t *testing.T) {
	st, err := store.New(filepath.Join(t.TempDir(), "store"), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	for value, ok := range map[string]bool{"": true, "16777216": true, "16777215": false, "0": false, "-1": false, "256M": false, "68719476737": false} {
		_, err := searchIndexer(func(string) string { return value }, st, slog.New(slog.DiscardHandler))
		if (err == nil) != ok {
			t.Errorf("%q: %v", value, err)
		}
	}
}
