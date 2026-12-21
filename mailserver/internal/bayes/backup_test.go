// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package bayes

import (
	"bytes"
	"io"
	"log/slog"
	"math/rand/v2"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// #1556: a tenant's learned spam filter survives mk-admin backup and restore. A tenant trained in one store is
// backed up, restored into another, and the restored filter has the same messages and scores the same mail the
// same; another tenant's training is not in its backup.
func TestTheLearnedFilterSurvivesBackupAndRestore(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	src, err := store.New(t.TempDir(), log)
	if err != nil {
		t.Fatal(err)
	}
	ts, _ := NewTenants(src, DefaultSettings)
	trainTenant(t, ts, tenantA, 250)
	trainTenant(t, ts, tenantB, 10)
	r := rand.New(rand.NewPCG(9, 10))
	probe := []Text{message(r, spamWords), message(r, hamWords), message(r, commonWords)}
	before := make([]Classification, len(probe))
	for i, m := range probe {
		if before[i], err = ts.Classify(tenantA, Tokenize(m)); err != nil {
			t.Fatal(err)
		}
	}
	if !before[0].Scored || before[0].Probability < 0.99 || before[1].Probability > 0.01 {
		t.Fatalf("the source filter is not trained: %+v", before)
	}

	var buf bytes.Buffer
	st, err := src.BackupTenant(tenantA, &buf)
	if err != nil {
		t.Fatal(err)
	}
	if st.Bayes != 1 {
		t.Fatalf("bayes.db is not in the backup: %+v", st)
	}
	root := t.TempDir()
	rep, err := store.RestoreTenant(root, bytes.NewReader(buf.Bytes()), log)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Bayes != 1 || len(rep.Damaged) != 0 {
		t.Fatalf("%+v", rep)
	}
	dst, err := store.New(root, log)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := src.ReadBayes(tenantA, int64(MaxFileSize))
	if got, err := dst.ReadBayes(tenantA, int64(MaxFileSize)); err != nil || !bytes.Equal(got, want) {
		t.Fatalf("the restored file differs: %v", err)
	}
	restored, _ := NewTenants(dst, DefaultSettings)
	spam, ham, err := restored.Messages(tenantA)
	if wantSpam, wantHam, _ := ts.Messages(tenantA); err != nil || spam != wantSpam || ham != wantHam {
		t.Fatalf("restored %d spam and %d ham, trained %d and %d (%v)", spam, ham, wantSpam, wantHam, err)
	}
	for i, m := range probe {
		c, err := restored.Classify(tenantA, Tokenize(m))
		if err != nil || c != before[i] {
			t.Fatalf("message %d: restored %+v, before %+v (%v)", i, c, before[i], err)
		}
	}
	// Only the backed-up tenant came back: the other's training is not in its backup.
	if spam, ham, err := restored.Messages(tenantB); err != nil || spam != 0 || ham != 0 {
		t.Fatalf("tenant B: %d %d %v", spam, ham, err)
	}
}

// A tenant that never trained its filter is backed up and restored without one.
func TestABackupWithoutALearnedFilter(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	src, err := store.New(t.TempDir(), log)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := src.Quarantine(store.Mailbox{Tenant: tenantC, ID: tenantA}, "abababababababababababababababab", nil, bytes.NewReader([]byte("Subject: x\r\n\r\nx\r\n"))); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	st, err := src.BackupTenant(tenantC, &buf)
	if err != nil || st.Bayes != 0 {
		t.Fatalf("%+v %v", st, err)
	}
	rep, err := store.RestoreTenant(t.TempDir(), bytes.NewReader(buf.Bytes()), log)
	if err != nil || rep.Bayes != 0 {
		t.Fatalf("%+v %v", rep, err)
	}
}

// The largest file the filter writes fits what a backup copies and a restore writes.
func TestTheLargestFilterFitsABackup(t *testing.T) {
	if MaxFileSize > store.MaxBayesBackup {
		t.Fatalf("bayes.MaxFileSize %d is over store.MaxBayesBackup %d", MaxFileSize, store.MaxBayesBackup)
	}
}
