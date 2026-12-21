package store

import (
	"archive/tar"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

var (
	bkTenant = "55555555-5555-4555-8555-555555555555"
	bkOne    = Mailbox{Tenant: bkTenant, ID: "66666666-6666-4666-8666-666666666666"}
	bkTwo    = Mailbox{Tenant: bkTenant, ID: "77777777-7777-4777-8777-777777777777"}
)

// fillStore makes a tenant with two mailboxes: folders, messages with flags and keywords, an expunge, a folder
// snapshot and a held message.
func fillStore(t *testing.T, s *Store) {
	t.Helper()
	for _, mb := range []Mailbox{bkOne, bkTwo} {
		h := open(t, s, mb)
		for i := range 5 {
			appendText(t, h, h.Inbox(), fmt.Sprintf("Subject: %s %d\r\n\r\nbody %d\r\n", mb.ID[:4], i, i))
		}
		work, err := h.CreateFolder("Work/2026")
		if err != nil {
			t.Fatal(err)
		}
		m := appendText(t, h, work.ID, "Subject: work\r\n\r\nwork\r\n")
		if _, err := h.SetFlags(work.ID, m.UID, FlagSeen|FlagFlagged, []string{"$Work"}); err != nil {
			t.Fatal(err)
		}
		if _, err := h.Expunge(h.Inbox(), []uint32{2}); err != nil {
			t.Fatal(err)
		}
	}
	h := open(t, s, bkOne)
	inbox := h.Inbox()
	h.mu.Lock()
	f, _ := h.folder(inbox)
	err := h.snapshot(f)
	h.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	appendText(t, h, h.Inbox(), "Subject: after the snapshot\r\n\r\nx\r\n")
	if _, err := s.Quarantine(bkTwo, strings.Repeat("ab", 16), []byte("X-Held: yes\r\n"), strings.NewReader("Subject: held\r\n\r\nheld\r\n")); err != nil {
		t.Fatal(err)
	}
}

func backup(t *testing.T, s *Store) ([]byte, BackupStats) {
	t.Helper()
	var buf bytes.Buffer
	st, err := s.BackupTenant(bkTenant, &buf)
	if err != nil {
		t.Fatal(err)
	}
	return buf.Bytes(), st
}

// sameMailbox compares two stores' copies of a mailbox: folders, messages and every message's bytes.
func sameMailbox(t *testing.T, a, b *Store, mb Mailbox) {
	t.Helper()
	ha, hb := open(t, a, mb), open(t, b, mb)
	if !reflect.DeepEqual(ha.Folders(), hb.Folders()) {
		t.Fatalf("folders differ:\n%+v\n%+v", ha.Folders(), hb.Folders())
	}
	for _, fi := range ha.Folders() {
		ma, err := ha.Messages(fi.ID)
		if err != nil {
			t.Fatal(err)
		}
		mbm, err := hb.Messages(fi.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(ma) != len(mbm) {
			t.Fatalf("%s: %d messages, restored %d", fi.Name, len(ma), len(mbm))
		}
		for i := range ma {
			if ma[i].UID != mbm[i].UID || ma[i].Blob != mbm[i].Blob || ma[i].Flags != mbm[i].Flags || !reflect.DeepEqual(ma[i].Keywords, mbm[i].Keywords) ||
				ma[i].ModSeq != mbm[i].ModSeq || !ma[i].InternalDate.Equal(mbm[i].InternalDate) {
				t.Fatalf("%s: %+v, restored %+v", fi.Name, ma[i], mbm[i])
			}
			if readBlob(t, a, mb, ma[i].Blob) != readBlob(t, b, mb, mbm[i].Blob) {
				t.Fatalf("%s: the bytes of %s differ", fi.Name, ma[i].Blob)
			}
		}
		sa, _ := ha.Status(fi.ID)
		sb, _ := hb.Status(fi.ID)
		if sa.UIDNext != sb.UIDNext || sa.HighestModSeq != sb.HighestModSeq || sa.UIDValidity != sb.UIDValidity {
			t.Fatalf("%s: %+v, restored %+v", fi.Name, sa, sb)
		}
	}
}

// A backup restored into another store gives the same mailboxes, folders, messages, flags and bytes, and the
// same held messages; the check finds nothing missing.
func TestBackupAndRestore(t *testing.T) {
	src := newTestStore(t, nil)
	fillStore(t, src)
	data, st := backup(t, src)
	if st.Mailboxes != 2 || st.Folders != 16 || st.Blobs != 11 || st.Quarantined != 1 || st.Vanished != 0 || st.Unknown != 0 {
		t.Fatalf("%+v", st)
	}
	root := t.TempDir()
	rep, err := RestoreTenant(root, bytes.NewReader(data), quiet())
	if err != nil {
		t.Fatal(err)
	}
	if rep.Tenant != bkTenant || rep.Messages != 11 || rep.Missing != 0 || rep.Orphans != 0 || len(rep.Damaged) != 0 ||
		rep.Files != st.Files || rep.Bytes != st.Bytes || rep.Mailboxes != 2 || rep.Folders != 16 {
		t.Fatalf("%+v", rep)
	}
	dst := reopenStore(t, &Store{root: root})
	for _, mb := range []Mailbox{bkOne, bkTwo} {
		sameMailbox(t, src, dst, mb)
	}
	if held, err := dst.Quarantined(bkTwo, strings.Repeat("ab", 16)); err != nil || !held {
		t.Fatal("the held message")
	}
	// Restoring the same tenant again is refused, and leaves nothing in tmp/.
	if _, err := RestoreTenant(root, bytes.NewReader(data), quiet()); !errors.Is(err, ErrTenantExists) {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(filepath.Join(root, "tmp")); len(entries) != 0 {
		t.Fatalf("left in tmp: %v", entries)
	}
	// The restored store takes new mail.
	h := open(t, dst, bkOne)
	m := appendText(t, h, h.Inbox(), "Subject: new\r\n\r\nnew\r\n")
	if m.UID != 7 {
		t.Fatalf("uid %d", m.UID)
	}
}

// A snapshot made between the reads of a folder's snapshot and its log is seen, and the folder read again;
// without that check the backup would hold the old snapshot and the cut log, and lose the messages since.
func TestBackupSeesASnapshotDuringTheCopy(t *testing.T) {
	src := newTestStore(t, nil)
	fillStore(t, src)
	h := open(t, src, bkOne)
	inbox := h.Inbox()
	appendText(t, h, inbox, "Subject: in the log\r\n\r\nx\r\n")
	var once sync.Once
	fired := false
	indexReadHook = func() {
		once.Do(func() {
			h.mu.Lock()
			defer h.mu.Unlock()
			f := h.folders[inbox]
			if err := h.snapshot(f); err != nil {
				t.Error(err)
			}
			fired = true
		})
	}
	t.Cleanup(func() { indexReadHook = nil })
	data, _ := backup(t, src)
	if !fired {
		t.Fatal("the hook did not run")
	}
	root := t.TempDir()
	rep, err := RestoreTenant(root, bytes.NewReader(data), quiet())
	if err != nil || rep.Missing != 0 || len(rep.Damaged) != 0 {
		t.Fatalf("%+v %v", rep, err)
	}
	sameMailbox(t, src, reopenStore(t, &Store{root: root}), bkOne)
}

// A backup made while messages are delivered restores without damage: every indexed message has its file, and
// what came in during the copy is either whole in the backup or not in it at all.
func TestBackupWhileDelivering(t *testing.T) {
	src := newTestStore(t, nil)
	fillStore(t, src)
	h := open(t, src, bkTwo)
	stop := make(chan struct{})
	done := make(chan int)
	go func() {
		n := 0
		for {
			select {
			case <-stop:
				done <- n
				return
			default:
			}
			if _, err := h.Append(h.Inbox(), strings.NewReader(fmt.Sprintf("Subject: live %d\r\n\r\n%s\r\n", n, strings.Repeat("x", 5000))), time.Now(), 0, nil); err != nil {
				t.Error(err)
			}
			n++
		}
	}()
	var reps []RestoreReport
	for range 5 {
		data, _ := backup(t, src)
		rep, err := RestoreTenant(t.TempDir(), bytes.NewReader(data), quiet())
		if err != nil || rep.Missing != 0 || len(rep.Damaged) != 0 {
			t.Fatalf("%+v %v", rep, err)
		}
		reps = append(reps, rep)
	}
	close(stop)
	if n := <-done; n == 0 {
		t.Fatal("nothing delivered during the backups")
	}
	if reps[4].Messages < reps[0].Messages {
		t.Fatalf("%d then %d", reps[0].Messages, reps[4].Messages)
	}
}

// tarOf builds a backup stream from entries, for the refusals.
func tarOf(t *testing.T, entries ...[2]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range entries {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: e[0], Size: int64(len(e[1])), Mode: 0o600}); err != nil {
			t.Fatal(err)
		}
		io.WriteString(tw, e[1])
	}
	tw.Close()
	return buf.Bytes()
}

// What is not a whole backup of the store's own files is refused, and leaves no tenant and nothing in tmp/.
func TestRestoreRefuses(t *testing.T) {
	src := newTestStore(t, nil)
	fillStore(t, src)
	good, _ := backup(t, src)
	manifest := `{"format":"mailkern-mail-backup","version":1,"tenant":"` + bkTenant + `","created":"2026-12-07T00:00:00Z"}`
	end := `{"mailboxes":0,"folders":0,"blobs":0,"quarantined":0,"files":0,"bytes":0}`
	symlink := func() []byte {
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: backupManifest, Size: int64(len(manifest)), Mode: 0o600})
		io.WriteString(tw, manifest)
		tw.WriteHeader(&tar.Header{Typeflag: tar.TypeSymlink, Name: "mailboxes/" + bkOne.ID + "/folders.json", Linkname: "/etc/passwd"})
		tw.Close()
		return buf.Bytes()
	}()
	for name, data := range map[string][]byte{
		"cut":               good[:len(good)/2],
		"cut at the end":    good[:len(good)-2048],
		"empty":             nil,
		"not a tar":         []byte("hello"),
		"no manifest":       tarOf(t, [2]string{"mailboxes/" + bkOne.ID + "/folders.json", "{}"}),
		"other format":      tarOf(t, [2]string{backupManifest, strings.Replace(manifest, "mailkern-mail-backup", "x", 1)}),
		"bad tenant":        tarOf(t, [2]string{backupManifest, strings.Replace(manifest, bkTenant, "../x", 1)}),
		"unknown field":     tarOf(t, [2]string{backupManifest, strings.Replace(manifest, `"version"`, `"x":1,"version"`, 1)}),
		"no end":            tarOf(t, [2]string{backupManifest, manifest}),
		"dot dot":           tarOf(t, [2]string{backupManifest, manifest}, [2]string{"mailboxes/../../x", "x"}, [2]string{backupEnd, end}),
		"absolute":          tarOf(t, [2]string{backupManifest, manifest}, [2]string{"/etc/x", "x"}, [2]string{backupEnd, end}),
		"blob in wrong fan": tarOf(t, [2]string{backupManifest, manifest}, [2]string{"mailboxes/" + bkOne.ID + "/blobs/ff/" + strings.Repeat("ab", 16) + ".eml", "x"}, [2]string{backupEnd, end}),
		"twice":             tarOf(t, [2]string{backupManifest, manifest}, [2]string{"quarantine/" + bkOne.ID + "/" + strings.Repeat("ab", 16) + ".eml", "x"}, [2]string{"quarantine/" + bkOne.ID + "/" + strings.Repeat("ab", 16) + ".eml", "y"}, [2]string{backupEnd, end}),
		"after the end":     tarOf(t, [2]string{backupManifest, manifest}, [2]string{backupEnd, end}, [2]string{"quarantine/" + bkOne.ID + "/" + strings.Repeat("ab", 16) + ".eml", "x"}),
		"counts differ":     tarOf(t, [2]string{backupManifest, manifest}, [2]string{"quarantine/" + bkOne.ID + "/" + strings.Repeat("ab", 16) + ".eml", "x"}, [2]string{backupEnd, end}),
		"big folder list":   tarOf(t, [2]string{backupManifest, manifest}, [2]string{"mailboxes/" + bkOne.ID + "/folders.json", strings.Repeat(" ", maxFolderList+1)}, [2]string{backupEnd, end}),
		"a link":            symlink,
	} {
		root := t.TempDir()
		if _, err := RestoreTenant(root, bytes.NewReader(data), quiet()); err == nil {
			t.Fatalf("%s: restored", name)
		}
		if _, err := os.Lstat(filepath.Join(root, "tenants", bkTenant)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s: a tenant is left", name)
		}
		if entries, _ := os.ReadDir(filepath.Join(root, "tmp")); len(entries) != 0 {
			t.Fatalf("%s: left in tmp: %v", name, entries)
		}
	}
	if _, err := RestoreTenant("relative", bytes.NewReader(good), quiet()); err == nil {
		t.Fatal("a relative root")
	}
}

// The learned spam filter (#1556) is in format version 3 only, once, counted in the end marker and within its
// bound; a version after 3 is refused. Each leaves no tenant and nothing in tmp/. (The round trip of a trained
// filter is in package bayes.)
func TestRestoreRefusesABadLearnedFilter(t *testing.T) {
	v1 := `{"format":"mailkern-mail-backup","version":1,"tenant":"` + bkTenant + `","created":"2026-12-20T00:00:00Z"}`
	v3 := strings.Replace(v1, `"version":1`, `"version":3`, 1)
	v4 := strings.Replace(v1, `"version":1`, `"version":4`, 1)
	end := func(files, size, bayes int) string {
		return fmt.Sprintf(`{"mailboxes":0,"folders":0,"blobs":0,"quarantined":0,"files":%d,"bytes":%d,"bayes":%d}`, files, size, bayes)
	}
	cases := []struct {
		name string
		data []byte
	}{
		{"in version 1", tarOf(t, [2]string{backupManifest, v1}, [2]string{"bayes.db", "x"}, [2]string{backupEnd, end(1, 1, 1)})},
		{"twice", tarOf(t, [2]string{backupManifest, v3}, [2]string{"bayes.db", "x"}, [2]string{"bayes.db", "y"}, [2]string{backupEnd, end(2, 2, 2)})},
		{"not counted", tarOf(t, [2]string{backupManifest, v3}, [2]string{"bayes.db", "x"}, [2]string{backupEnd, end(1, 1, 0)})},
		{"too large", tarOf(t, [2]string{backupManifest, v3}, [2]string{"bayes.db", strings.Repeat("x", MaxBayesBackup+1)}, [2]string{backupEnd, end(1, MaxBayesBackup+1, 1)})},
		{"in a folder", tarOf(t, [2]string{backupManifest, v3}, [2]string{"mailboxes/bayes.db", "x"}, [2]string{backupEnd, end(1, 1, 0)})},
		{"version 4", tarOf(t, [2]string{backupManifest, v4}, [2]string{backupEnd, end(0, 0, 0)})},
	}
	for _, c := range cases {
		root := t.TempDir()
		if _, err := RestoreTenant(root, bytes.NewReader(c.data), quiet()); err == nil {
			t.Fatalf("%s: restored", c.name)
		}
		if _, err := os.Lstat(filepath.Join(root, "tenants", bkTenant)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s: a tenant is left", c.name)
		}
		if entries, _ := os.ReadDir(filepath.Join(root, "tmp")); len(entries) != 0 {
			t.Fatalf("%s: left in tmp: %v", c.name, entries)
		}
	}
	// The same stream with one bayes.db, counted, is restored, and the file is where the filter reads it.
	root := t.TempDir()
	rep, err := RestoreTenant(root, bytes.NewReader(tarOf(t, [2]string{backupManifest, v3}, [2]string{"bayes.db", "trained"}, [2]string{backupEnd, end(1, 7, 1)})), quiet())
	if err != nil || rep.Bayes != 1 {
		t.Fatalf("%+v %v", rep, err)
	}
	if got, err := reopenStore(t, &Store{root: root}).ReadBayes(bkTenant, 1<<20); err != nil || string(got) != "trained" {
		t.Fatalf("%q %v", got, err)
	}
}

// A damaged folder index is restored as it is and named by the check; a blob missing from the backup is counted.
func TestRestoreCheckNamesDamage(t *testing.T) {
	src := newTestStore(t, nil)
	fillStore(t, src)
	h := open(t, src, bkTwo)
	work := must(h.FolderByName("Work/2026"))
	m, _ := h.Messages(work.ID)
	// The message's file goes, as an expunge racing the backup would leave it.
	p, _ := Path(src.root, Loc{Kind: KindBlob, Mailbox: bkTwo, Blob: m[0].Blob})
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	logp := logPath(t, h, h.Inbox())
	data, err := os.ReadFile(logp)
	if err != nil {
		t.Fatal(err)
	}
	data[20] ^= 0xff // in the middle of the first record: damage, not a torn tail
	if err := os.WriteFile(logp, data, 0o600); err != nil {
		t.Fatal(err)
	}
	b, _ := backup(t, src)
	rep, err := RestoreTenant(t.TempDir(), bytes.NewReader(b), quiet())
	if err != nil {
		t.Fatal(err)
	}
	if rep.Missing != 1 || len(rep.Damaged) != 1 || !strings.HasPrefix(rep.Damaged[0], bkTwo.ID+"/"+h.Inbox()) {
		t.Fatalf("%+v", rep)
	}
}

func must(fi FolderInfo, ok bool) FolderInfo {
	if !ok {
		panic("no such folder")
	}
	return fi
}

// FuzzRestore: any stream either restores a tenant or is refused, and a refusal leaves no tenant and nothing in
// tmp/.
func FuzzRestore(f *testing.F) {
	src, err := New(f.TempDir(), quiet())
	if err != nil {
		f.Fatal(err)
	}
	h, err := src.Open(bkOne)
	if err != nil {
		f.Fatal(err)
	}
	if _, err := h.Append(h.Inbox(), strings.NewReader("Subject: x\r\n\r\nx\r\n"), time.Now(), FlagSeen, []string{"$k"}); err != nil {
		f.Fatal(err)
	}
	var buf bytes.Buffer
	if _, err := src.BackupTenant(bkTenant, &buf); err != nil {
		f.Fatal(err)
	}
	f.Add(buf.Bytes())
	f.Add(buf.Bytes()[:600])
	f.Fuzz(func(t *testing.T, data []byte) {
		root := t.TempDir()
		_, err := RestoreTenant(root, bytes.NewReader(data), quiet())
		if entries, _ := os.ReadDir(filepath.Join(root, "tmp")); len(entries) != 0 {
			t.Fatalf("left in tmp: %v", entries)
		}
		if err != nil {
			if entries, _ := os.ReadDir(filepath.Join(root, "tenants")); len(entries) != 0 {
				t.Fatal("a refused restore left a tenant")
			}
		}
	})
}
