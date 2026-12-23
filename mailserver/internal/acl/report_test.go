// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package acl

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// boxGone is a mailbox in the store that the directory no longer lists: deleted, not erased.
var boxGone = store.Mailbox{Tenant: tenantA, ID: "88888888-8888-4888-8888-888888888888"}

// TestTheStoredGrantsAreCountedByFormat (#1325 S2): over a store with mailboxes on the old format alone, on the new
// one alone, on both, unreadable and deleted, the count says how many are on each, how many old grants there are and
// how many of them the read drops, and the log line says it per tenant with no address in it.
func TestTheStoredGrantsAreCountedByFormat(t *testing.T) {
	_, st, _ := newService(t, t.TempDir())
	inbox := folder(t, st, boxOne, "INBOX")
	write := func(mb store.Mailbox, name, data string) {
		t.Helper()
		if err := st.WriteSetting(mb, name, []byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	v1 := func(grants string) string { return `{"version":1,"folders":{"` + inbox + `":{` + grants + `}}}` }
	v2 := `{"version":2,"folders":{"` + inbox + `":{"` + boxThree.ID + `":"lr"}}}`
	// one: old format alone, four grants, of which an address with no mailbox, a shared one and itself are dropped.
	write(boxOne, LegacySettingName, v1(`"two@example.com":"lr","gone@example.com":"lrs","team@example.com":"lr","one@example.com":"lr"`))
	// two: both files; the new one counts.
	write(boxTwo, SettingName, v2)
	write(boxTwo, LegacySettingName, v1(`"orphan@example.com":"lr"`))
	// three: the new format alone.
	write(boxThree, SettingName, v2)
	// team: an old file that is not valid.
	write(boxTeam, LegacySettingName, `{"version":1,"folders":{"x":{}}}`)
	// gone: old format alone, not listed; its grants are not counted.
	write(boxGone, LegacySettingName, v1(`"two@example.com":"lr","lost@example.com":"lr"`))
	// another tenant's mailbox, counted on its own line.
	write(boxOther, LegacySettingName, v1(`"nobody@example.net":"lr"`))

	var logs bytes.Buffer
	svc, err := New(st, fakeDir{}, slog.New(slog.NewTextHandler(&logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	got, err := svc.CountFormats(tenantA)
	if err != nil {
		t.Fatal(err)
	}
	want := FormatCount{Mailboxes: 5, Current: 1, Both: 1, LegacyOnly: 2, LegacyUnlisted: 1, LegacyGrants: 4, Dropped: 3, Unreadable: 1}
	if got != want {
		t.Fatalf("count %+v, want %+v", got, want)
	}
	if got, err := svc.CountFormats(tenantB); err != nil || got != (FormatCount{Mailboxes: 1, LegacyOnly: 1, LegacyGrants: 1, Dropped: 1}) {
		t.Fatalf("other tenant %+v %v", got, err)
	}

	svc.ReportFormats(context.Background())
	lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("want one line per tenant: %s", logs.String())
	}
	for _, want := range []string{"tenant=" + tenantA, "mailboxes=5", "by_mailbox=1", "both=1", "old_only=2", "old_only_unlisted=1",
		"old_grants=4", "old_grants_dropped=3", "unreadable=1"} {
		if !strings.Contains(lines[0]+lines[1], want) {
			t.Fatalf("the log lacks %s: %s", want, logs.String())
		}
	}
	if strings.Contains(logs.String(), "@") {
		t.Fatalf("an address in the log: %s", logs.String())
	}
	// Counting only reads.
	if _, err := st.ReadSetting(boxOne, SettingName); err == nil {
		t.Fatal("the count wrote the new format")
	}
}

// TestTheCountWaitsForTheDirectory: while the directory lists none of a tenant's mailboxes, the tenant is not counted
// (an address with no mailbox cannot be told from one not answered); it is counted once the directory answers, and
// logged as not counted after reportTries.
func TestTheCountWaitsForTheDirectory(t *testing.T) {
	_, st, _ := newService(t, t.TempDir())
	inbox := folder(t, st, boxOne, "INBOX")
	if err := st.WriteSetting(boxOne, LegacySettingName, []byte(`{"version":1,"folders":{"`+inbox+`":{"two@example.com":"lr"}}}`)); err != nil {
		t.Fatal(err)
	}
	dir := &listDir{list: slices.Clone(principal), down: true}
	var logs bytes.Buffer
	svc, err := New(st, dir, slog.New(slog.NewTextHandler(&logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	svc.retry = time.Millisecond
	if _, err := svc.CountFormats(tenantA); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("a count while the directory is down: %v", err)
	}

	svc.ReportFormats(context.Background())
	if !strings.Contains(logs.String(), "not counted") || strings.Contains(logs.String(), "old_grants") {
		t.Fatalf("log while the directory stays down: %s", logs.String())
	}

	logs.Reset()
	dir.down = false
	svc.ReportFormats(context.Background())
	if !strings.Contains(logs.String(), "old_grants=1") || strings.Contains(logs.String(), "old_grants_dropped=1") {
		t.Fatalf("log once the directory answers: %s", logs.String())
	}

	// ctx ends the wait.
	dir.down = true
	svc.retry = time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	done := make(chan struct{})
	go func() { svc.ReportFormats(ctx); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("ReportFormats did not return when ctx ended")
	}
}
