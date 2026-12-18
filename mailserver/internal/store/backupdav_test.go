// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The calendar and contact storages' account directories in a backup (backupdav.go), with files of their forms:
// the store does not read their contents, so plain files stand in for them here. The formats' own checks are
// internal/backup's tests, with the real storages.

const (
	davBlobA = "0123456789abcdef0123456789abcdef"
	davBlobB = "fedcba9876543210fedcba9876543210"
	davCal   = "88888888-8888-4888-8888-888888888888"
)

// davFiles writes files under <root>/accounts/<tenant>/<mailbox>/.
func davFiles(t *testing.T, root string, mb Mailbox, files map[string]string) {
	t.Helper()
	for rel, content := range files {
		p := filepath.Join(root, "accounts", mb.Tenant, mb.ID, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func davRead(t *testing.T, root string, mb Mailbox, rel string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, "accounts", mb.Tenant, mb.ID, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func tarNames(t *testing.T, data []byte) []string {
	t.Helper()
	var names []string
	tr := tar.NewReader(bytes.NewReader(data))
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return names
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, h.Name)
	}
}

// The calendars and contacts go into the tenant's backup and come back under the roots the restore is given, with
// the mail, after the check; what is not of the storages' forms is left out.
func TestBackupCarriesCalendarsAndContacts(t *testing.T) {
	src := newTestStore(t, nil)
	fillStore(t, src)
	cal, card := filepath.Join(t.TempDir(), "calendars"), filepath.Join(t.TempDir(), "contacts")
	davFiles(t, cal, bkOne, map[string]string{
		"calendars.json":                    `{"version":1}`,
		davCal + "/index.json":              `{"objects":"one"}`,
		davCal + "/" + davBlobA + ".ics":    "BEGIN:VCALENDAR",
		"comments/index.json":               `{}`,
		"comments/" + davBlobB + ".json":    `[]`,
		davCal + "/.hidden":                 "not ours",
		davCal + "/deep/deeper/toodeep.ics": "too deep",
	})
	davFiles(t, card, bkTwo, map[string]string{
		"addressbooks.json":              `{"version":1}`,
		davCal + "/index.json":           `{"cards":"one"}`,
		davCal + "/" + davBlobB + ".vcf": "BEGIN:VCARD",
	})
	var buf bytes.Buffer
	st, err := src.BackupTenantWith(bkTenant, &buf, BackupOptions{CalDAVRoot: cal, CardDAVRoot: card})
	if err != nil {
		t.Fatal(err)
	}
	if st.Calendars == nil || st.Calendars.Accounts != 1 || st.Calendars.Files != 5 || st.Contacts == nil || st.Contacts.Files != 3 || st.Unknown != 2 {
		t.Fatalf("%+v %+v %+v", st, st.Calendars, st.Contacts)
	}
	names := tarNames(t, buf.Bytes())
	if !slices.Contains(names, "calendars/"+bkOne.ID+"/"+davCal+"/"+davBlobA+".ics") || !slices.Contains(names, "contacts/"+bkTwo.ID+"/addressbooks.json") {
		t.Fatal(names)
	}
	// a collection's index is written after its files
	if slices.Index(names, "calendars/"+bkOne.ID+"/"+davCal+"/index.json") < slices.Index(names, "calendars/"+bkOne.ID+"/"+davCal+"/"+davBlobA+".ics") {
		t.Fatal(names)
	}
	if names[len(names)-1] != backupEnd {
		t.Fatal(names)
	}

	root := t.TempDir()
	rcal, rcard := filepath.Join(t.TempDir(), "calendars"), filepath.Join(t.TempDir(), "contacts")
	var checked []string
	check := func(kind, stage, tenant string, mailboxes []string) (DAVCheck, error) {
		checked = append(checked, kind+":"+strings.Join(mailboxes, ","))
		if _, err := os.Stat(filepath.Join(stage, "accounts", tenant)); err != nil {
			t.Errorf("the check does not find the staged %s: %v", kind, err)
		}
		return DAVCheck{Collections: 1, Objects: 1}, nil
	}
	rep, err := RestoreTenantWith(root, bytes.NewReader(buf.Bytes()), quiet(), RestoreOptions{CalDAVRoot: rcal, CardDAVRoot: rcard, Check: check})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Messages != 11 || len(rep.Damaged) != 0 || rep.Calendars == nil || rep.Calendars.Files != 5 || rep.Contacts.Files != 3 ||
		rep.CalendarCheck == nil || rep.CalendarCheck.Objects != 1 || rep.ContactCheck == nil {
		t.Fatalf("%+v", rep)
	}
	if !slices.Equal(checked, []string{"calendars:" + bkOne.ID, "contacts:" + bkTwo.ID}) {
		t.Fatal(checked)
	}
	if davRead(t, rcal, bkOne, davCal+"/"+davBlobA+".ics") != "BEGIN:VCALENDAR" || davRead(t, rcal, bkOne, "comments/"+davBlobB+".json") != "[]" ||
		davRead(t, rcard, bkTwo, davCal+"/"+davBlobB+".vcf") != "BEGIN:VCARD" {
		t.Fatal("the restored files")
	}
	if _, err := os.Stat(filepath.Join(rcal, "accounts", bkTenant, bkOne.ID, davCal, ".hidden")); err == nil {
		t.Fatal("a file not of the storage's forms was restored")
	}
	for _, r := range []string{rcal, rcard} {
		if entries, _ := os.ReadDir(filepath.Join(r, "tmp")); len(entries) != 0 {
			t.Fatalf("the staging directory is left in %s", r)
		}
	}

	// Again: the mail store, the calendars and the contacts each refuse a tenant they hold.
	for _, o := range []RestoreOptions{
		{CalDAVRoot: rcal, CardDAVRoot: filepath.Join(t.TempDir(), "c")},
		{CalDAVRoot: filepath.Join(t.TempDir(), "c"), CardDAVRoot: rcard},
	} {
		if _, err := RestoreTenantWith(t.TempDir(), bytes.NewReader(buf.Bytes()), quiet(), o); !errors.Is(err, ErrTenantExists) {
			t.Fatal(err)
		}
	}
	// A backup with calendars needs their root.
	if _, err := RestoreTenantWith(t.TempDir(), bytes.NewReader(buf.Bytes()), quiet(), RestoreOptions{CardDAVRoot: filepath.Join(t.TempDir(), "c")}); err == nil || !strings.Contains(err.Error(), "calendars") {
		t.Fatal(err)
	}
}

// A failed check of the calendars puts nothing in place: not the calendars, not the contacts, not the mail.
func TestRestoreMovesNothingWhenTheCalendarCheckFails(t *testing.T) {
	src := newTestStore(t, nil)
	fillStore(t, src)
	cal := filepath.Join(t.TempDir(), "calendars")
	davFiles(t, cal, bkOne, map[string]string{"calendars.json": `{}`})
	var buf bytes.Buffer
	if _, err := src.BackupTenantWith(bkTenant, &buf, BackupOptions{CalDAVRoot: cal}); err != nil {
		t.Fatal(err)
	}
	root, rcal := t.TempDir(), filepath.Join(t.TempDir(), "calendars")
	_, err := RestoreTenantWith(root, bytes.NewReader(buf.Bytes()), quiet(), RestoreOptions{CalDAVRoot: rcal, Check: func(string, string, string, []string) (DAVCheck, error) {
		return DAVCheck{}, errors.New("broken")
	}})
	if err == nil {
		t.Fatal("restored")
	}
	if _, err := os.Stat(filepath.Join(root, "tenants", bkTenant)); err == nil {
		t.Fatal("the mail moved into place")
	}
	if _, err := os.Stat(filepath.Join(rcal, "accounts", bkTenant)); err == nil {
		t.Fatal("the calendars moved into place")
	}
}

// A calendar changed while it is copied: a new event's file is written, the index names it instead of the old
// one, and the old file goes, as a PUT does. The backup reads the directory again and holds the new index with the
// file it names.
func TestBackupOfACalendarThatChangesWhileItIsRead(t *testing.T) {
	src := newTestStore(t, nil)
	cal := filepath.Join(t.TempDir(), "calendars")
	davFiles(t, cal, bkOne, map[string]string{
		"calendars.json":                 `{"v":1}`,
		davCal + "/index.json":           `{"names":"A"}`,
		davCal + "/" + davBlobA + ".ics": "event A",
	})
	if err := os.MkdirAll(filepath.Join(src.root, "tenants", bkTenant), 0o700); err != nil {
		t.Fatal(err)
	}
	calDir := filepath.Join(cal, "accounts", bkTenant, bkOne.ID, davCal)
	changed := false
	davReadHook = func(dir string) {
		if dir == calDir && !changed {
			changed = true
			davFiles(t, cal, bkOne, map[string]string{davCal + "/" + davBlobB + ".ics": "event B", davCal + "/index.json": `{"names":"B"}`})
			if err := os.Remove(filepath.Join(calDir, davBlobA+".ics")); err != nil {
				t.Error(err)
			}
		}
	}
	t.Cleanup(func() { davReadHook = nil })
	var buf bytes.Buffer
	if _, err := src.BackupTenantWith(bkTenant, &buf, BackupOptions{CalDAVRoot: cal}); err != nil {
		t.Fatal(err)
	}
	rcal := filepath.Join(t.TempDir(), "calendars")
	if _, err := RestoreTenantWith(t.TempDir(), bytes.NewReader(buf.Bytes()), quiet(), RestoreOptions{CalDAVRoot: rcal}); err != nil {
		t.Fatal(err)
	}
	if davRead(t, rcal, bkOne, davCal+"/index.json") != `{"names":"B"}` || davRead(t, rcal, bkOne, davCal+"/"+davBlobB+".ics") != "event B" {
		t.Fatal("the new index and its file")
	}

	// One that never stops changing fails the backup instead of giving a copy that is not consistent.
	n := 0
	davReadHook = func(dir string) {
		if dir == calDir {
			n++
			davFiles(t, cal, bkOne, map[string]string{davCal + "/index.json": strings.Repeat("x", n)})
		}
	}
	if _, err := src.BackupTenantWith(bkTenant, io.Discard, BackupOptions{CalDAVRoot: cal}); err == nil || !strings.Contains(err.Error(), "kept changing") {
		t.Fatal(err)
	}
}

// A restore refuses an entry under calendars/ or contacts/ that is not of the storages' forms, and reads a backup
// of format version 1 (mail only) as before.
func TestRestoreRefusesCalendarEntriesOutOfForm(t *testing.T) {
	manifest := `{"format":"mailkern-mail-backup","version":2,"tenant":"` + bkTenant + `","created":"2026-12-15T00:00:00Z"}`
	for _, name := range []string{
		"calendars/" + bkOne.ID + "/../x.ics",
		"calendars/" + bkOne.ID + "/.x",
		"calendars/not-an-id/a.ics",
		"contacts/" + bkOne.ID,
		"calendars/" + bkOne.ID + "/a/b/c/d.ics",
		"tasks/" + bkOne.ID + "/a.ics",
	} {
		data := tarOf(t, [2]string{backupManifest, manifest}, [2]string{name, "x"}, [2]string{backupEnd, `{"mailboxes":0,"folders":0,"blobs":0,"quarantined":0,"files":1,"bytes":1}`})
		_, err := RestoreTenantWith(t.TempDir(), bytes.NewReader(data), quiet(), RestoreOptions{CalDAVRoot: filepath.Join(t.TempDir(), "c"), CardDAVRoot: filepath.Join(t.TempDir(), "d")})
		if err == nil || !strings.Contains(err.Error(), "not the store's") {
			t.Fatalf("%s: %v", name, err)
		}
	}
	// version 1 has no calendars: such an entry in it is refused too
	v1 := strings.Replace(manifest, `"version":2`, `"version":1`, 1)
	data := tarOf(t, [2]string{backupManifest, v1}, [2]string{"calendars/" + bkOne.ID + "/calendars.json", "x"})
	if _, err := RestoreTenantWith(t.TempDir(), bytes.NewReader(data), quiet(), RestoreOptions{CalDAVRoot: filepath.Join(t.TempDir(), "c")}); err == nil {
		t.Fatal("a version 1 backup with calendars")
	}
	data = tarOf(t, [2]string{backupManifest, v1}, [2]string{backupEnd, `{"mailboxes":0,"folders":0,"blobs":0,"quarantined":0,"files":0,"bytes":0}`})
	if _, err := RestoreTenant(t.TempDir(), bytes.NewReader(data), quiet()); err != nil {
		t.Fatal(err)
	}
}
