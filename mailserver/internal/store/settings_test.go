// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package store

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// A setting is written whole and read back; only the names in SettingNames reach the file system, and a link in a
// setting's place is refused.
func TestSettings(t *testing.T) {
	s := newTestStore(t, nil)
	open(t, s, bkOne)
	if _, err := s.ReadSetting(bkOne, "identities"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a setting never written: %v", err)
	}
	if err := s.WriteSetting(bkOne, "identities", []byte(`{"version":1}`)); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteSetting(bkOne, "identities", []byte(`{"version":2}`)); err != nil {
		t.Fatal(err)
	}
	if got, err := s.ReadSetting(bkOne, "identities"); err != nil || string(got) != `{"version":2}` {
		t.Fatalf("%q %v", got, err)
	}
	if _, err := s.ReadSetting(bkTwo, "identities"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("another mailbox sees the setting: %v", err)
	}
	for _, name := range []string{"", "other", "../identities", "identities/x", "IDENTITIES"} {
		if err := s.WriteSetting(bkOne, name, []byte("{}")); err == nil {
			t.Fatalf("the setting %q was written", name)
		}
		if _, err := Path(s.root, Loc{Kind: KindSetting, Mailbox: bkOne, Setting: name}); err == nil {
			t.Fatalf("a path for the setting %q", name)
		}
	}
	if err := s.WriteSetting(bkOne, "identities", bytes.Repeat([]byte("x"), MaxSetting+1)); err == nil {
		t.Fatal("a setting over the limit was written")
	}
	p, _ := Path(s.root, Loc{Kind: KindSetting, Mailbox: bkTwo, Setting: "identities"})
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(s.root, "elsewhere.json"), p); err != nil {
		t.Skip("no symbolic links here:", err)
	}
	if _, err := s.ReadSetting(bkTwo, "identities"); err == nil || errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a link read as a setting: %v", err)
	}
}

// A mailbox's settings are in its backup and come back with the restore.
func TestSettingsInTheBackup(t *testing.T) {
	src := newTestStore(t, nil)
	fillStore(t, src)
	doc := `{"version":1,"identities":{"i1":{"htmlSignature":"<p>Regards</p>"}}}`
	if err := src.WriteSetting(bkTwo, "identities", []byte(doc)); err != nil {
		t.Fatal(err)
	}
	data, st := backup(t, src)
	if !bytes.Contains(data, []byte("mailboxes/"+bkTwo.ID+"/settings/identities.json")) || st.Unknown != 0 {
		t.Fatalf("the setting is not in the backup: %+v", st)
	}
	root := t.TempDir()
	rep, err := RestoreTenant(root, bytes.NewReader(data), quiet())
	if err != nil {
		t.Fatal(err)
	}
	if rep.Files != st.Files || rep.Bytes != st.Bytes || len(rep.Damaged) != 0 {
		t.Fatalf("%+v", rep)
	}
	dst := reopenStore(t, &Store{root: root})
	if got, err := dst.ReadSetting(bkTwo, "identities"); err != nil || string(got) != doc {
		t.Fatalf("%q %v", got, err)
	}
	if _, err := dst.ReadSetting(bkOne, "identities"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a setting appeared: %v", err)
	}
	// A backup entry under settings/ with a name that is not a setting is not the store's.
	for _, name := range []string{"mailboxes/" + bkTwo.ID + "/settings/other.json", "mailboxes/" + bkTwo.ID + "/settings/identities", "mailboxes/x/settings/identities.json"} {
		if _, _, ok := backupEntry(bkTenant, name); ok {
			t.Fatalf("%s taken as an entry", name)
		}
	}
	if _, _, ok := backupEntry(bkTenant, "mailboxes/"+bkTwo.ID+"/settings/identities.json"); !ok {
		t.Fatal("the setting's entry is refused")
	}
}

// #1427 S2: an extension's namespace is "ext-<name>-<key>": only names of that form are its settings, they are
// written and read as the core's, and the backup carries them and the restore brings them back.
func TestExtensionSettings(t *testing.T) {
	for _, c := range []struct {
		extension, key, want string
	}{{"example", "note", "ext-example-note"}, {"a", "0", "ext-a-0"}, {"ex2", "device-state", "ext-ex2-device-state"}} {
		if got, ok := ExtSettingName(c.extension, c.key); !ok || got != c.want || !ValidSettingName(got) {
			t.Errorf("%s %s: %q %v", c.extension, c.key, got, ok)
		}
	}
	for _, c := range [][2]string{{"", "k"}, {"Ex", "k"}, {"e-x", "k"}, {"1x", "k"}, {"x", ""}, {"x", "-k"}, {"x", "K"}, {"x", "a/b"}, {"x", "a.b"},
		{"x", string(bytes.Repeat([]byte("k"), 65))}, {string(bytes.Repeat([]byte("e"), 33)), "k"}} {
		if got, ok := ExtSettingName(c[0], c[1]); ok {
			t.Errorf("%q %q: %q", c[0], c[1], got)
		}
	}
	for _, name := range []string{"ext-", "ext-x", "ext-x-", "ext--k", "ext-X-k", "ext-x-../k", "extx-k"} {
		if ValidSettingName(name) {
			t.Errorf("%q is a setting", name)
		}
	}

	src := newTestStore(t, nil)
	fillStore(t, src)
	name, _ := ExtSettingName("example", "note")
	if err := src.WriteSetting(bkTwo, name, []byte(`{"text":"kept"}`)); err != nil {
		t.Fatal(err)
	}
	// a file in the settings directory whose name is not a setting is not carried
	stray, _ := Path(src.root, Loc{Kind: KindSettings, Mailbox: bkTwo})
	if err := os.WriteFile(filepath.Join(stray, "ext-Bad-name.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	data, _ := backup(t, src)
	if !bytes.Contains(data, []byte("mailboxes/"+bkTwo.ID+"/settings/"+name+".json")) || bytes.Contains(data, []byte("ext-Bad-name")) {
		t.Fatal("the extension's setting is not in the backup, or a stray file is")
	}
	root := t.TempDir()
	if _, err := RestoreTenant(root, bytes.NewReader(data), quiet()); err != nil {
		t.Fatal(err)
	}
	dst := reopenStore(t, &Store{root: root})
	if got, err := dst.ReadSetting(bkTwo, name); err != nil || string(got) != `{"text":"kept"}` {
		t.Fatalf("%q %v", got, err)
	}
	if names, err := src.extSettingNames(bkOne); err != nil || len(names) != 0 {
		t.Fatalf("a mailbox without settings: %v %v", names, err)
	}
}

// #1197: the label list is a setting of its own, so the backup carries it and the restore brings it back.
func TestLabelsSettingInTheBackup(t *testing.T) {
	src := newTestStore(t, nil)
	fillStore(t, src)
	doc := `{"version":1,"seq":2,"labels":[{"id":"a1b2c3d4","name":"Customers/Æble Co","color":"blue","sortOrder":0}]}`
	if err := src.WriteSetting(bkTwo, "labels", []byte(doc)); err != nil {
		t.Fatal(err)
	}
	data, st := backup(t, src)
	if !bytes.Contains(data, []byte("mailboxes/"+bkTwo.ID+"/settings/labels.json")) || st.Unknown != 0 {
		t.Fatalf("the label list is not in the backup: %+v", st)
	}
	root := t.TempDir()
	if _, err := RestoreTenant(root, bytes.NewReader(data), quiet()); err != nil {
		t.Fatal(err)
	}
	dst := reopenStore(t, &Store{root: root})
	if got, err := dst.ReadSetting(bkTwo, "labels"); err != nil || string(got) != doc {
		t.Fatalf("%q %v", got, err)
	}
}
