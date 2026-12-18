// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package acl

import (
	"bytes"
	"errors"
	"io/fs"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// TestGrantsOfTheOldFormatAreReadByMailbox: grants kept by address (LegacySettingName) give the same rights to the
// mailboxes that have the addresses now; a grant to an address with no mailbox, a shared one or the owner itself
// gives nothing and is dropped, counted in the log without the address. The old file is never written: a change
// writes SettingName, and the old file stays byte for byte, for the image before this one.
func TestGrantsOfTheOldFormatAreReadByMailbox(t *testing.T) {
	_, st, _ := newService(t, t.TempDir())
	inbox, drafts := folder(t, st, boxOne, "INBOX"), folder(t, st, boxOne, "Drafts")
	old := []byte(`{"version":1,"folders":{"` + inbox + `":{"two@example.com":"lr","gone@example.com":"lrs","team@example.com":"lr","one@example.com":"lr"},"` +
		drafts + `":{"three@example.com":"lrswi"}}}`)
	if err := st.WriteSetting(boxOne, LegacySettingName, old); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	svc, err := New(st, fakeDir{}, slog.New(slog.NewTextHandler(&logs, nil)))
	if err != nil {
		t.Fatal(err)
	}

	if r := svc.Rights(boxTwo, boxOne, inbox); r != Lookup|Read {
		t.Fatalf("two's right %q", r)
	}
	if r := svc.Rights(boxThree, boxOne, drafts); r.String() != "lrswi" {
		t.Fatalf("three's right %q", r)
	}
	if got := svc.Owners(boxTwo); !slices.ContainsFunc(got, func(p Principal) bool { return p.Mailbox == boxOne }) {
		t.Fatalf("two's owners %v", got)
	}
	if g := svc.Grants(boxOne, inbox); len(g) != 1 || g["two@example.com"] != Lookup|Read {
		t.Fatalf("inbox grants %v", g)
	}
	if g := held(svc, boxOne, inbox); len(g) != 1 {
		t.Fatalf("an address with no mailbox to log in is kept: %v", g)
	}
	if !strings.Contains(logs.String(), "dropped=3") || strings.Contains(logs.String(), "gone@") {
		t.Fatalf("log %s", logs.String())
	}
	if _, err := st.ReadSetting(boxOne, SettingName); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a reading wrote the grants: %v", err)
	}

	if err := svc.Grant(boxOne, inbox, "three@example.com", Read); err != nil {
		t.Fatal(err)
	}
	data, err := st.ReadSetting(boxOne, SettingName)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{boxTwo.ID, boxThree.ID, drafts} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("the grants written lack %s: %s", want, data)
		}
	}
	if strings.Contains(string(data), "@") {
		t.Fatalf("an address is written: %s", data)
	}
	if kept, err := st.ReadSetting(boxOne, LegacySettingName); err != nil || !bytes.Equal(kept, old) {
		t.Fatalf("the old file changed: %s %v", kept, err)
	}

	// Read again, SettingName is what counts: the old file's grants are not read over it.
	again := mustNew(t, st, fakeDir{})
	if r := again.Rights(boxThree, boxOne, inbox); r != Read {
		t.Fatalf("after a restart %q", r)
	}
	if err := again.Grant(boxOne, inbox, "two@example.com", 0); err != nil {
		t.Fatal(err)
	}
	if r := mustNew(t, st, fakeDir{}).Rights(boxTwo, boxOne, inbox); r != 0 {
		t.Fatalf("a right taken away comes back from the old file: %q", r)
	}
}

// TestGrantsOfTheOldFormatWaitForTheDirectory: while the directory cannot list the tenant (the control plane cannot
// be reached), grants kept by address give nothing, cannot be changed, and nothing is dropped or written; once it
// answers, they are read as they are.
func TestGrantsOfTheOldFormatWaitForTheDirectory(t *testing.T) {
	_, st, _ := newService(t, t.TempDir())
	inbox := folder(t, st, boxOne, "INBOX")
	old := []byte(`{"version":1,"folders":{"` + inbox + `":{"two@example.com":"lr"}}}`)
	if err := st.WriteSetting(boxOne, LegacySettingName, old); err != nil {
		t.Fatal(err)
	}
	dir := &listDir{list: slices.Clone(principal), down: true}
	var logs bytes.Buffer
	svc, err := New(st, dir, slog.New(slog.NewTextHandler(&logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if r := svc.Rights(boxTwo, boxOne, inbox); r != 0 {
		t.Fatalf("a right while the directory is down %q", r)
	}
	if got := svc.Owners(boxTwo); slices.ContainsFunc(got, func(p Principal) bool { return p.Mailbox == boxOne }) {
		t.Fatalf("owners while the directory is down %v", got)
	}
	if err := svc.Grant(boxOne, inbox, "three@example.com", Read); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("a grant while the directory is down: %v", err)
	}
	if _, err := st.ReadSetting(boxOne, SettingName); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("written while the directory is down: %v", err)
	}
	if strings.Contains(logs.String(), "dropped") || strings.Contains(logs.String(), "cannot be read;") {
		t.Fatalf("log %s", logs.String())
	}

	dir.down = false
	if r := svc.Rights(boxTwo, boxOne, inbox); r != Lookup|Read {
		t.Fatalf("the right once the directory answers %q", r)
	}
	if err := svc.Grant(boxOne, inbox, "three@example.com", Read); err != nil {
		t.Fatal(err)
	}
	if g := svc.Grants(boxOne, inbox); len(g) != 2 {
		t.Fatalf("grants %v", g)
	}
}

// TestTheGrantsSettingIsKnownToTheStore: both settings are mailbox settings, so both are backed up and restored with
// the mailbox's mail.
func TestTheGrantsSettingIsKnownToTheStore(t *testing.T) {
	for _, name := range []string{SettingName, LegacySettingName} {
		if !store.ValidSettingName(name) {
			t.Errorf("%s is not a mailbox setting", name)
		}
	}
}
