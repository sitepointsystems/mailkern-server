// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package backup

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/caldav"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/carddav"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

var (
	tenantA = "11111111-1111-4111-8111-111111111111"
	tenantB = "22222222-2222-4222-8222-222222222222"
	mbA     = store.Mailbox{Tenant: tenantA, ID: "33333333-3333-4333-8333-333333333333"}
	mbB     = store.Mailbox{Tenant: tenantB, ID: "44444444-4444-4444-8444-444444444444"}
	day0    = time.Date(2026, 12, 1, 3, 30, 0, 0, time.UTC)
)

const (
	event = "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//example//test//EN\r\nBEGIN:VEVENT\r\nUID:backup-event@example.com\r\n" +
		"DTSTAMP:20261201T090000Z\r\nDTSTART:20261216T090000Z\r\nDTEND:20261216T100000Z\r\nSUMMARY:Planning\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
	card    = "BEGIN:VCARD\r\nVERSION:4.0\r\nUID:urn:uuid:backup-card\r\nFN:Example Person\r\nEMAIL:person@example.com\r\nEND:VCARD\r\n"
	message = "From: sender@example.com\r\nTo: a@example.com\r\nSubject: kept in the backup\r\n\r\nThe body of the message.\r\n"
)

func quiet() *slog.Logger { return slog.New(slog.DiscardHandler) }

type noAuth struct{}

func (noAuth) Authenticate(http.ResponseWriter, *http.Request) (caldav.Account, bool) {
	return caldav.Account{}, false
}

// installation is a store with two tenants: each a mailbox with a message, an event and a contact.
type installation struct {
	root, cal, card string
}

func (in installation) dav() store.BackupOptions {
	return store.BackupOptions{CalDAVRoot: in.cal, CardDAVRoot: in.card}
}

func (in installation) source(t *testing.T) Source {
	t.Helper()
	st, err := store.OpenForBackup(in.root, quiet())
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func newInstallation(t *testing.T) installation {
	t.Helper()
	root := filepath.Join(t.TempDir(), "store")
	in := installation{root: root, cal: filepath.Join(root, "calendars"), card: filepath.Join(root, "contacts")}
	st, err := store.New(root, quiet())
	if err != nil {
		t.Fatal(err)
	}
	cst, err := caldav.OpenStorage(in.cal, quiet())
	if err != nil {
		t.Fatal(err)
	}
	srv, err := caldav.New(caldav.DefaultConfig(), noAuth{}, nil, cst, quiet())
	if err != nil {
		t.Fatal(err)
	}
	kst, err := carddav.OpenStorage(in.card, quiet())
	if err != nil {
		t.Fatal(err)
	}
	cards, err := carddav.NewDirect(kst, carddav.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	for _, mb := range []store.Mailbox{mbA, mbB} {
		h, err := st.Open(mb)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.Append(h.Inbox(), strings.NewReader(message), day0, 0, nil); err != nil {
			t.Fatal(err)
		}
		acc := caldav.Account{Address: "a@example.com", Mailbox: mb}
		snap, err := srv.Snapshot(acc)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := srv.CreateEvent(acc, snap.Calendars[0].ID, []byte(event), caldav.PutOptions{}); err != nil {
			t.Fatal(err)
		}
		books, err := cards.Snapshot(mb)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cards.CreateCard(mb, books.Books[0].ID, []byte(card)); err != nil {
			t.Fatal(err)
		}
	}
	return in
}

func localTarget(t *testing.T) *Local {
	t.Helper()
	l, err := NewLocal(filepath.Join(t.TempDir(), "target"))
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func clock(at *time.Time) func() time.Time { return func() time.Time { return *at } }

// readBack restores a tenant from a set into a new store and returns its message, event and card.
func readBack(t *testing.T, tg Target, setID string, mb store.Mailbox, key *Key) (store.RestoreReport, string, string, string) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "restored")
	dav := store.RestoreOptions{CalDAVRoot: filepath.Join(root, "calendars"), CardDAVRoot: filepath.Join(root, "contacts")}
	rep, err := RestoreTenant(context.Background(), tg, setID, mb.Tenant, key, root, dav, t.TempDir(), quiet())
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.New(root, quiet())
	if err != nil {
		t.Fatal(err)
	}
	h, err := st.Open(mb)
	if err != nil {
		t.Fatal(err)
	}
	msgs, err := h.Messages(h.Inbox())
	if err != nil || len(msgs) != 1 {
		t.Fatalf("%d messages, %v", len(msgs), err)
	}
	rc, err := st.OpenBlob(mb, msgs[0].Blob)
	if err != nil {
		t.Fatal(err)
	}
	msg, _ := io.ReadAll(rc)
	rc.Close()
	cst, err := caldav.OpenStorage(dav.CalDAVRoot, quiet())
	if err != nil {
		t.Fatal(err)
	}
	srv, _ := caldav.New(caldav.DefaultConfig(), noAuth{}, nil, cst, quiet())
	acc := caldav.Account{Address: "a@example.com", Mailbox: mb}
	snap, err := srv.Snapshot(acc)
	if err != nil || len(snap.Events) != 1 {
		t.Fatalf("%+v %v", snap, err)
	}
	ev, err := srv.ReadEvent(acc, &snap.Events[0])
	if err != nil {
		t.Fatal(err)
	}
	kst, err := carddav.OpenStorage(dav.CardDAVRoot, quiet())
	if err != nil {
		t.Fatal(err)
	}
	cards, _ := carddav.NewDirect(kst, carddav.DefaultConfig())
	books, err := cards.Snapshot(mb)
	if err != nil || len(books.Cards) != 1 {
		t.Fatalf("%+v %v", books, err)
	}
	c, err := cards.Read(mb, &books.Cards[0])
	if err != nil {
		t.Fatal(err)
	}
	return rep, string(msg), string(ev), string(c)
}

// A set is written with a file per tenant and its set.json, listed, and restored: the message, the event and the
// contact come back byte for byte, and the restore's check found them all.
func TestASetIsWrittenListedAndRestored(t *testing.T) {
	in := newInstallation(t)
	tg := localTarget(t)
	now := day0
	res, err := Run(context.Background(), tg, Options{Source: in.source(t), DAV: in.dav(), Days: DefaultDays, Now: clock(&now), Log: quiet()})
	if err != nil {
		t.Fatal(err)
	}
	if res.Set.ID != "20261201T033000Z" || len(res.Set.Files) != 2 || res.Set.Encrypted || len(res.Pruned) != 0 {
		t.Fatalf("%+v", res)
	}
	f, ok := res.Set.File(KindMail, tenantA)
	if !ok || f.Stats == nil || f.Stats.Blobs != 1 || f.Stats.Calendars == nil || f.Stats.Contacts == nil || f.Size == 0 || len(f.SHA256) != 64 {
		t.Fatalf("%+v", f)
	}
	sets, incomplete, err := Sets(context.Background(), tg)
	if err != nil || len(sets) != 1 || len(incomplete) != 0 || sets[0].ID != res.Set.ID || sets[0].Size() != res.Set.Size() {
		t.Fatalf("%+v %v %v", sets, incomplete, err)
	}
	for _, mb := range []store.Mailbox{mbA, mbB} {
		rep, msg, ev, c := readBack(t, tg, res.Set.ID, mb, nil)
		if msg != message || ev != event || c != card {
			t.Fatalf("restored:\n%q\n%q\n%q", msg, ev, c)
		}
		if rep.Messages != 1 || rep.Missing != 0 || len(rep.Damaged) != 0 ||
			rep.CalendarCheck == nil || rep.CalendarCheck.Objects != 1 || rep.CalendarCheck.Missing != 0 ||
			rep.ContactCheck == nil || rep.ContactCheck.Objects != 1 || rep.ContactCheck.Collections != 1 {
			t.Fatalf("%+v %+v %+v", rep, rep.CalendarCheck, rep.ContactCheck)
		}
	}
	// A restore into a store that holds the tenant is refused.
	if _, err := RestoreTenant(context.Background(), tg, res.Set.ID, tenantA, nil, in.root, store.RestoreOptions{CalDAVRoot: in.cal, CardDAVRoot: in.card}, t.TempDir(), quiet()); !errors.Is(err, store.ErrTenantExists) {
		t.Fatal(err)
	}
	// A second run in the same second is refused instead of mixing two sets.
	if _, err := Run(context.Background(), tg, Options{Source: in.source(t), DAV: in.dav(), Days: DefaultDays, Now: clock(&now), Log: quiet()}); err == nil {
		t.Fatal("a second set of the same second")
	}
}

// A damaged calendar is reported by the restore's check, not passed over.
func TestTheRestoreCheckFindsADamagedEvent(t *testing.T) {
	in := newInstallation(t)
	// the event's file changes behind the index's back
	matches, _ := filepath.Glob(filepath.Join(in.cal, "accounts", tenantA, mbA.ID, "*", "*.ics"))
	if len(matches) != 1 {
		t.Fatal(matches)
	}
	if err := os.WriteFile(matches[0], []byte(strings.Replace(event, "Planning", "Changed!", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	tg := localTarget(t)
	now := day0
	res, err := Run(context.Background(), tg, Options{Source: in.source(t), DAV: in.dav(), Days: 1, Now: clock(&now), Log: quiet()})
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(t.TempDir(), "restored")
	rep, err := RestoreTenant(context.Background(), tg, res.Set.ID, tenantA, nil, root,
		store.RestoreOptions{CalDAVRoot: filepath.Join(root, "calendars"), CardDAVRoot: filepath.Join(root, "contacts")}, t.TempDir(), quiet())
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Damaged) != 1 || !strings.HasPrefix(rep.Damaged[0], "calendars/"+mbA.ID+"/") || !strings.Contains(rep.Damaged[0], "does not match") {
		t.Fatalf("%q", rep.Damaged)
	}
}

// An encrypted set cannot be read without its key, nor with another one; with it, it restores. Nothing of the mail
// is readable on the target, and set.json names the key by its id only.
func TestAnEncryptedSetNeedsItsKey(t *testing.T) {
	in := newInstallation(t)
	tg := localTarget(t)
	key := NewKey()
	now := day0
	res, err := Run(context.Background(), tg, Options{Source: in.source(t), DAV: in.dav(), Key: &key, Days: DefaultDays, Now: clock(&now), Log: quiet()})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Set.Encrypted || res.Set.KeyID != key.ID() || !strings.HasSuffix(res.Set.Files[0].Name, ".tar.gz.enc") {
		t.Fatalf("%+v", res.Set)
	}
	f, _ := res.Set.File(KindMail, tenantA)
	raw, err := os.ReadFile(filepath.Join(tg.dir, res.Set.ID, f.Name))
	if err != nil {
		t.Fatal(err)
	}
	if !IsEncrypted(raw) || bytes.HasPrefix(raw[headerSize+1:], []byte{0x1f, 0x8b}) {
		t.Fatal("the file is not encrypted")
	}
	manifest, _ := os.ReadFile(filepath.Join(tg.dir, res.Set.ID, setManifest))
	if bytes.Contains(manifest, []byte(key.String()[len(keyPrefix):])) {
		t.Fatal("set.json holds the key")
	}
	root := filepath.Join(t.TempDir(), "restored")
	dav := store.RestoreOptions{CalDAVRoot: filepath.Join(root, "calendars"), CardDAVRoot: filepath.Join(root, "contacts")}
	if _, err := RestoreTenant(context.Background(), tg, res.Set.ID, tenantA, nil, root, dav, t.TempDir(), quiet()); !errors.Is(err, ErrNeedKey) {
		t.Fatal(err)
	}
	other := NewKey()
	if _, err := RestoreTenant(context.Background(), tg, res.Set.ID, tenantA, &other, root, dav, t.TempDir(), quiet()); !errors.Is(err, ErrWrongKey) {
		t.Fatal(err)
	}
	// the file alone, read with the wrong key or none, as mk-admin restore reads one
	if _, err := Reader(bytes.NewReader(raw), nil); !errors.Is(err, ErrNeedKey) {
		t.Fatal(err)
	}
	if _, err := Reader(bytes.NewReader(raw), &other); !errors.Is(err, ErrWrongKey) {
		t.Fatal(err)
	}
	if _, err := os.Stat(tenantPath(t, root, tenantA)); err == nil {
		t.Fatal("a refused restore left the tenant")
	}
	_, msg, ev, c := readBack(t, tg, res.Set.ID, mbA, &key)
	if msg != message || ev != event || c != card {
		t.Fatal("restored with the key")
	}
}

// Retention keeps the sets of the last N days and removes older ones after a new set is written; never fewer than
// MinSets, whatever their age.
func TestRetentionKeepsNDaysAndNeverFewerThanThree(t *testing.T) {
	in := newInstallation(t)
	tg := localTarget(t)
	now := day0
	var removed []string
	for d := range 20 {
		now = day0.AddDate(0, 0, d)
		res, err := Run(context.Background(), tg, Options{Source: in.source(t), DAV: in.dav(), Days: 14, Now: clock(&now), Log: quiet()})
		if err != nil || res.PruneErr != nil {
			t.Fatal(err, res.PruneErr)
		}
		removed = append(removed, res.Pruned...)
	}
	sets, _, _ := Sets(context.Background(), tg)
	// day 19's run keeps day 5 (exactly 14 days old) to day 19
	if len(sets) != 15 || sets[0].ID != "20261220T033000Z" || sets[14].ID != "20261206T033000Z" || len(removed) != 5 || removed[0] != "20261201T033000Z" {
		t.Fatalf("%d sets, newest %s, oldest %s, removed %q", len(sets), sets[0].ID, sets[len(sets)-1].ID, removed)
	}

	// A month without a run, then one: the three newest stay, however old.
	tg2 := localTarget(t)
	for d := range 5 {
		now = day0.AddDate(0, 0, d)
		if _, err := Run(context.Background(), tg2, Options{Source: in.source(t), DAV: in.dav(), Days: 1, Now: clock(&now), Log: quiet()}); err != nil {
			t.Fatal(err)
		}
	}
	if sets, _, _ := Sets(context.Background(), tg2); len(sets) != MinSets {
		t.Fatalf("%d sets", len(sets))
	}
	removedNow, err := Prune(context.Background(), tg2, day0.AddDate(0, 2, 0), 1)
	if err != nil || len(removedNow) != 0 {
		t.Fatal(removedNow, err)
	}
}

// failing is a target whose Put fails for names that match, after the bytes it was told to let through.
type failing struct {
	Target
	mu    sync.Mutex
	match string
	after int64
	puts  []string
}

func (f *failing) Put(ctx context.Context, name string, r io.Reader) (int64, error) {
	f.mu.Lock()
	f.puts = append(f.puts, name)
	match := f.match != "" && strings.Contains(name, f.match)
	f.mu.Unlock()
	if match {
		n, _ := io.CopyN(io.Discard, r, f.after)
		return n, errors.New("the connection broke")
	}
	return f.Target.Put(ctx, name, r)
}

type failingSource struct {
	Source
	tenant string
}

func (f failingSource) BackupTenantWith(tenant string, w io.Writer, opts store.BackupOptions) (store.BackupStats, error) {
	if tenant == f.tenant {
		_, _ = w.Write([]byte("half"))
		return store.BackupStats{}, errors.New("the disk failed")
	}
	return f.Source.BackupTenantWith(tenant, w, opts)
}

// A run that fails (an upload, or reading the store) leaves the older sets alone, even those retention would
// remove, and leaves no set of its own: what it wrote is removed, and it is never listed as a set.
func TestAFailedRunLeavesTheOlderSetsAlone(t *testing.T) {
	in := newInstallation(t)
	local := localTarget(t)
	now := day0
	var ids []string
	for d := range 4 {
		now = day0.AddDate(0, 0, d)
		res, err := Run(context.Background(), local, Options{Source: in.source(t), DAV: in.dav(), Days: 1, Now: clock(&now), Log: quiet()})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, res.Set.ID)
	}
	before, _, _ := Sets(context.Background(), local)
	if len(before) != MinSets {
		t.Fatalf("%d sets", len(before))
	}
	cases := []struct {
		name   string
		target Target
		source Source
	}{
		{"the second tenant's upload", &failing{Target: local, match: "mail-" + tenantB, after: 100}, in.source(t)},
		{"the set.json", &failing{Target: local, match: setManifest}, in.source(t)},
		{"reading the store", local, failingSource{Source: in.source(t), tenant: tenantA}},
	}
	for i, c := range cases {
		now = day0.AddDate(0, 1, i)
		_, err := Run(context.Background(), c.target, Options{Source: c.source, DAV: in.dav(), Days: 1, Now: clock(&now), Log: quiet()})
		if err == nil {
			t.Fatalf("%s: no error", c.name)
		}
		after, incomplete, err := Sets(context.Background(), local)
		if err != nil || len(incomplete) != 0 || len(after) != len(before) || after[0].ID != before[0].ID {
			t.Fatalf("%s: %d sets, incomplete %q, %v", c.name, len(after), incomplete, err)
		}
		if top, _ := local.List(context.Background(), ""); slices.ContainsFunc(top, func(e Entry) bool { return e.Name == now.Format(idLayout) }) {
			t.Fatalf("%s: the failed set is left", c.name)
		}
	}
	// the next good run prunes as usual
	now = day0.AddDate(0, 2, 0)
	res, err := Run(context.Background(), local, Options{Source: in.source(t), DAV: in.dav(), Days: 1, Now: clock(&now), Log: quiet()})
	if err != nil || len(res.Pruned) != 1 || res.Pruned[0] != ids[1] {
		t.Fatal(res.Pruned, err)
	}
}

// What a run that died left (a directory without set.json) is not a set, and goes once it is a day old.
func TestAnIncompleteSetGoesAfterADay(t *testing.T) {
	tg := localTarget(t)
	id := day0.Format(idLayout)
	if _, err := tg.Put(context.Background(), id+"/mail-"+tenantA+".tar.gz", strings.NewReader("half")); err != nil {
		t.Fatal(err)
	}
	sets, incomplete, err := Sets(context.Background(), tg)
	if err != nil || len(sets) != 0 || !slices.Equal(incomplete, []string{id}) {
		t.Fatal(sets, incomplete, err)
	}
	if gone, _ := Prune(context.Background(), tg, day0.Add(2*time.Hour), 14); len(gone) != 0 {
		t.Fatal(gone)
	}
	if gone, _ := Prune(context.Background(), tg, day0.Add(25*time.Hour), 14); !slices.Equal(gone, []string{id}) {
		t.Fatal(gone)
	}
	// a set.json that does not read is incomplete too, and a file that is not a set's is left alone
	if _, err := tg.Put(context.Background(), id+"/"+setManifest, strings.NewReader("{")); err != nil {
		t.Fatal(err)
	}
	if _, err := tg.Put(context.Background(), "notes.txt", strings.NewReader("the operator's")); err != nil {
		t.Fatal(err)
	}
	if gone, _ := Prune(context.Background(), tg, day0.Add(25*time.Hour), 14); !slices.Equal(gone, []string{id}) {
		t.Fatal(gone)
	}
	if top, _ := tg.List(context.Background(), ""); len(top) != 1 || top[0].Name != "notes.txt" {
		t.Fatal(top)
	}
}

// A file whose bytes on the target changed after the set was written is refused before anything is restored.
func TestAChangedFileIsRefused(t *testing.T) {
	in := newInstallation(t)
	tg := localTarget(t)
	now := day0
	res, err := Run(context.Background(), tg, Options{Source: in.source(t), DAV: in.dav(), Days: 1, Now: clock(&now), Log: quiet()})
	if err != nil {
		t.Fatal(err)
	}
	f, _ := res.Set.File(KindMail, tenantA)
	p := filepath.Join(tg.dir, res.Set.ID, f.Name)
	data, _ := os.ReadFile(p)
	data[len(data)/2] ^= 1
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(t.TempDir(), "restored")
	_, err = RestoreTenant(context.Background(), tg, res.Set.ID, tenantA, nil, root, store.RestoreOptions{CalDAVRoot: filepath.Join(root, "c"), CardDAVRoot: filepath.Join(root, "d")}, t.TempDir(), quiet())
	if err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatal(err)
	}
	if _, err := os.Stat(tenantPath(t, root, tenantA)); err == nil {
		t.Fatal("restored")
	}
}

// tenantPath is where a store keeps a tenant (store.Path builds every path in a store).
func tenantPath(t *testing.T, root, tenant string) string {
	t.Helper()
	p, err := store.Path(root, store.Loc{Kind: store.KindTenant, Mailbox: store.Mailbox{Tenant: tenant}})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// The local target: names out of form are refused, an upload that fails leaves nothing listed, Delete removes a
// set whole.
func TestLocalTarget(t *testing.T) {
	tg := localTarget(t)
	ctx := context.Background()
	for _, name := range []string{"", "..", "a/../b", "a/b/c", ".hidden", "a/.b", "a b", "/a", strings.Repeat("a", 129)} {
		if _, err := tg.Put(ctx, name, strings.NewReader("x")); err == nil {
			t.Fatalf("%q was written", name)
		}
	}
	if _, err := NewLocal("relative"); err == nil {
		t.Fatal("a relative target")
	}
	_, err := tg.Put(ctx, "set/file", io.MultiReader(strings.NewReader("part"), errReader{}))
	if err == nil {
		t.Fatal("no error")
	}
	if entries, _ := tg.List(ctx, "set"); len(entries) != 0 {
		t.Fatalf("%+v", entries)
	}
	if all, _ := os.ReadDir(filepath.Join(tg.dir, "set")); len(all) != 0 {
		t.Fatalf("%d files left", len(all))
	}
	if n, err := tg.Put(ctx, "set/file", strings.NewReader("whole")); err != nil || n != 5 {
		t.Fatal(n, err)
	}
	if _, err := tg.Get(ctx, "set/none"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if err := tg.Delete(ctx, "set"); err != nil {
		t.Fatal(err)
	}
	if top, _ := tg.List(ctx, ""); len(top) != 0 {
		t.Fatal(top)
	}
	if err := tg.Delete(ctx, "set"); err != nil {
		t.Fatal("a missing name is not an error:", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := tg.Put(cancelled, "x/y", strings.NewReader("z")); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("the source broke") }

// The encryption: every length round-trips; a changed byte, a file cut at any chunk's end or within one, chunks
// swapped, and data after the end are all refused.
func TestEncryption(t *testing.T) {
	key := NewKey()
	parsed, err := ParseKey("  " + key.String() + "\n")
	if err != nil || parsed != key || parsed.ID() != key.ID() || len(key.ID()) != 16 {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "mkbackup1-", "mkbackup2-" + key.String()[len(keyPrefix):], key.String() + "AA", key.String()[:len(key.String())-1]} {
		if _, err := ParseKey(bad); err == nil {
			t.Fatalf("%q parsed", bad)
		}
	}
	enc := func(plain []byte) []byte {
		var buf bytes.Buffer
		w, err := Encrypt(&buf, key)
		if err != nil {
			t.Fatal(err)
		}
		// in uneven writes
		for len(plain) > 0 {
			n := min(len(plain), 7777)
			if _, err := w.Write(plain[:n]); err != nil {
				t.Fatal(err)
			}
			plain = plain[n:]
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	dec := func(data []byte, k Key) ([]byte, error) {
		r, err := Decrypt(bytes.NewReader(data), k)
		if err != nil {
			return nil, err
		}
		return io.ReadAll(r)
	}
	for _, n := range []int{0, 1, chunkSize - 1, chunkSize, chunkSize + 1, 3 * chunkSize, 3*chunkSize + 17} {
		plain := bytes.Repeat([]byte("mailkern"), n/8+1)[:n]
		data := enc(plain)
		got, err := dec(data, key)
		if err != nil || !bytes.Equal(got, plain) {
			t.Fatalf("%d bytes: %v", n, err)
		}
		if n >= chunkSize && bytes.Contains(data, plain[:64]) {
			t.Fatalf("%d bytes: plain text in the file", n)
		}
		if _, err := dec(data, NewKey()); !errors.Is(err, ErrWrongKey) {
			t.Fatalf("%d bytes, another key: %v", n, err)
		}
		changed := bytes.Clone(data)
		changed[len(changed)-1] ^= 1
		if _, err := dec(changed, key); !errors.Is(err, ErrDamaged) {
			t.Fatalf("%d bytes, changed: %v", n, err)
		}
		if _, err := dec(append(bytes.Clone(data), 0), key); !errors.Is(err, ErrDamaged) {
			t.Fatalf("%d bytes, data after the end: %v", n, err)
		}
		for cut := headerSize; cut < len(data); cut += chunkSize/3 + 1 {
			if _, err := dec(data[:cut], key); !errors.Is(err, ErrDamaged) {
				t.Fatalf("%d bytes cut at %d: %v", n, cut, err)
			}
		}
		// cut at each chunk's end: the last chunk is missing
		for cut := headerSize + 1 + chunkSize + 16; cut < len(data); cut += 1 + chunkSize + 16 {
			if _, err := dec(data[:cut], key); !errors.Is(err, ErrDamaged) {
				t.Fatalf("%d bytes cut after a chunk at %d: %v", n, cut, err)
			}
		}
	}
	// two chunks swapped
	data := enc(bytes.Repeat([]byte{1}, 2*chunkSize+5))
	c := 1 + chunkSize + 16
	swapped := bytes.Clone(data)
	copy(swapped[headerSize:], data[headerSize+c:headerSize+2*c])
	copy(swapped[headerSize+c:], data[headerSize:headerSize+c])
	if _, err := dec(swapped, key); !errors.Is(err, ErrDamaged) {
		t.Fatal(err)
	}
	// a chunk moved from another file of the same key
	other := enc(bytes.Repeat([]byte{1}, 2*chunkSize+5))
	moved := bytes.Clone(data)
	copy(moved[headerSize:], other[headerSize:headerSize+c])
	if _, err := dec(moved, key); !errors.Is(err, ErrDamaged) {
		t.Fatal(err)
	}
	if _, err := dec([]byte("MKBK"), key); !errors.Is(err, ErrDamaged) {
		t.Fatal(err)
	}
}
