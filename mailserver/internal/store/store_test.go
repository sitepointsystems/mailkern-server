package store

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

var (
	mbA  = Mailbox{Tenant: "11111111-1111-4111-8111-111111111111", ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"}
	mbB  = Mailbox{Tenant: "22222222-2222-4222-8222-222222222222", ID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"}
	blob = "0123456789abcdef0123456789abcdef"
)

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func newTestStore(t *testing.T, fsys fileSystem) *Store {
	t.Helper()
	if fsys == nil {
		fsys = osFS{}
	}
	s, err := newStore(filepath.Join(t.TempDir(), "mailkern-store"), fsys, quiet())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestPath(t *testing.T) {
	root := "/var/lib/mailkern-mail"
	got, err := Path(root, Loc{Kind: KindBlob, Mailbox: mbA, Blob: blob})
	want := filepath.Join(root, "tenants", mbA.Tenant, "mailboxes", mbA.ID, "blobs", "01", blob+".eml")
	if err != nil || got != want {
		t.Fatalf("%q %v", got, err)
	}
	if got, _ := Path(root, Loc{Kind: KindTmp, Blob: blob}); got != filepath.Join(root, "tmp", blob+".tmp") {
		t.Fatalf("tmp %q", got)
	}
	bad := []Loc{
		{Kind: KindBlob, Mailbox: mbA, Blob: "../../../../etc/passwd"},
		{Kind: KindBlob, Mailbox: mbA, Blob: strings.ToUpper(blob)},
		{Kind: KindBlob, Mailbox: mbA, Blob: blob[:31]},
		{Kind: KindMailbox, Mailbox: Mailbox{Tenant: "..", ID: mbA.ID}},
		{Kind: KindMailbox, Mailbox: Mailbox{Tenant: mbA.Tenant, ID: strings.ToUpper(mbA.ID)}},
		{Kind: KindMailbox, Mailbox: Mailbox{Tenant: mbA.Tenant, ID: "aaaaaaaa/aaaa-4aaa-8aaa-aaaaaaaaaaaa"}},
		{Kind: KindMailbox, Mailbox: Mailbox{Tenant: mbA.Tenant, ID: "aaaaaaaaaaaaa-4aaa-8aaa-aaaaaaaaaaaa"}},
		{Kind: KindMailbox, Mailbox: Mailbox{Tenant: mbA.Tenant}},
		{Kind: KindFan, Mailbox: mbA, Blob: "0"},
		{Kind: KindFan, Mailbox: mbA, Blob: ".."},
		{Kind: KindTmp, Blob: "x"},
		{Kind: Kind(99), Mailbox: mbA},
	}
	for _, l := range bad {
		if p, err := Path(root, l); err == nil {
			t.Fatalf("%+v gave %q", l, p)
		}
	}
	for _, r := range []string{"", "relative/root", "/var/lib/../lib/mailkern-mail", "/var/lib/mailkern-mail/"} {
		if _, err := Path(r, Loc{Kind: KindTmpDir}); err == nil {
			t.Fatalf("root %q accepted", r)
		}
	}
}

func TestDeliveryBlobID(t *testing.T) {
	a := DeliveryBlobID("ABCDEFGHIJKLMNOPQRSTUVWXYZ", mbA)
	if !ValidBlobID(a) || a != DeliveryBlobID("ABCDEFGHIJKLMNOPQRSTUVWXYZ", mbA) {
		t.Fatalf("%q", a)
	}
	if a == DeliveryBlobID("ABCDEFGHIJKLMNOPQRSTUVWXYZ", mbB) || a == DeliveryBlobID("ABCDEFGHIJKLMNOPQRSTUVWXY2", mbA) {
		t.Fatal("two deliveries share a blob id")
	}
}

func readBlob(t *testing.T, s *Store, mb Mailbox, id string) string {
	t.Helper()
	r, err := s.OpenBlob(mb, id)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	b, _ := io.ReadAll(r)
	return string(b)
}

func TestDeliver(t *testing.T) {
	s := newTestStore(t, nil)
	made, err := s.Deliver(mbA, blob, []byte("Received: x\r\n"), strings.NewReader("Subject: hi\r\n\r\nbody\r\n"))
	if err != nil || !made {
		t.Fatalf("%v %v", made, err)
	}
	if got := readBlob(t, s, mbA, blob); got != "Received: x\r\nSubject: hi\r\n\r\nbody\r\n" {
		t.Fatalf("%q", got)
	}
	// again: nothing written, the first copy stays
	made, err = s.Deliver(mbA, blob, []byte("Received: y\r\n"), strings.NewReader("other"))
	if err != nil || made {
		t.Fatalf("second delivery: %v %v", made, err)
	}
	if got := readBlob(t, s, mbA, blob); !strings.HasPrefix(got, "Received: x") {
		t.Fatalf("the first copy changed: %q", got)
	}
	ids, unknown, err := s.Blobs(mbA)
	if err != nil || len(ids) != 1 || ids[0] != blob || unknown != 0 {
		t.Fatalf("%v %d %v", ids, unknown, err)
	}
	// another tenant's mailbox does not see it
	if ids, _, _ := s.Blobs(mbB); len(ids) != 0 {
		t.Fatalf("mailbox B has %v", ids)
	}
	if _, err := s.OpenBlob(mbB, blob); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("mailbox B opened A's blob: %v", err)
	}
	// modes: 0600 for the message, 0700 for every directory below the root; tmp/ is empty
	final, _ := Path(s.root, Loc{Kind: KindBlob, Mailbox: mbA, Blob: blob})
	if info, _ := os.Stat(final); info.Mode().Perm() != 0o600 {
		t.Fatalf("message mode %v", info.Mode())
	}
	for d := filepath.Dir(final); d != s.root; d = filepath.Dir(d) {
		if info, _ := os.Stat(d); info.Mode().Perm() != 0o700 {
			t.Fatalf("%s mode %v", d, info.Mode())
		}
	}
	if tmp, _ := os.ReadDir(filepath.Join(s.root, "tmp")); len(tmp) != 0 {
		t.Fatalf("tmp holds %v", tmp)
	}
}

// M1.11: the quarantine is the tenant's, per mailbox, outside the mailbox's blobs.
func TestQuarantine(t *testing.T) {
	root := "/var/lib/mailkern-mail"
	if got, _ := Path(root, Loc{Kind: KindQuarantine, Mailbox: mbA}); got != filepath.Join(root, "tenants", mbA.Tenant, "quarantine", mbA.ID) {
		t.Fatalf("%q", got)
	}
	if got, _ := Path(root, Loc{Kind: KindQuarantined, Mailbox: mbA, Blob: blob}); got != filepath.Join(root, "tenants", mbA.Tenant, "quarantine", mbA.ID, blob+".eml") {
		t.Fatalf("%q", got)
	}
	for _, l := range []Loc{
		{Kind: KindQuarantined, Mailbox: mbA, Blob: "../" + blob[3:]},
		{Kind: KindQuarantined, Mailbox: Mailbox{Tenant: "..", ID: mbA.ID}, Blob: blob},
		{Kind: KindQuarantine, Mailbox: Mailbox{Tenant: mbA.Tenant}},
	} {
		if p, err := Path(root, l); err == nil {
			t.Fatalf("%+v gave %q", l, p)
		}
	}

	s := newTestStore(t, nil)
	if held, err := s.Quarantined(mbA, blob); held || err != nil {
		t.Fatalf("%v %v", held, err)
	}
	made, err := s.Quarantine(mbA, blob, []byte("X-Mailkern-Spam: yes\r\n"), strings.NewReader("Subject: hi\r\n\r\nbody\r\n"))
	if err != nil || !made {
		t.Fatalf("%v %v", made, err)
	}
	if held, err := s.Quarantined(mbA, blob); !held || err != nil {
		t.Fatalf("%v %v", held, err)
	}
	if made, err := s.Quarantine(mbA, blob, nil, strings.NewReader("other")); made || err != nil {
		t.Fatalf("held twice: %v %v", made, err)
	}
	final, _ := Path(s.root, Loc{Kind: KindQuarantined, Mailbox: mbA, Blob: blob})
	b, err := os.ReadFile(final)
	if err != nil || string(b) != "X-Mailkern-Spam: yes\r\nSubject: hi\r\n\r\nbody\r\n" {
		t.Fatalf("%q %v", b, err)
	}
	if info, _ := os.Stat(final); info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", info.Mode())
	}
	// not in the mailbox, and not another tenant's
	if ids, _, _ := s.Blobs(mbA); len(ids) != 0 {
		t.Fatalf("the mailbox has %v", ids)
	}
	if held, _ := s.Quarantined(mbB, blob); held {
		t.Fatal("mailbox B sees A's quarantine")
	}
	if tmp, _ := os.ReadDir(filepath.Join(s.root, "tmp")); len(tmp) != 0 {
		t.Fatalf("tmp holds %v", tmp)
	}
	// a directory where the message would be is an error, never a message
	other := "fedcba9876543210fedcba9876543210"
	p, _ := Path(s.root, Loc{Kind: KindQuarantined, Mailbox: mbA, Blob: other})
	if err := os.Mkdir(p, 0o700); err != nil {
		t.Fatal(err)
	}
	if held, err := s.Quarantined(mbA, other); held || err == nil {
		t.Fatalf("%v %v", held, err)
	}
}

func TestStartClearsTmp(t *testing.T) {
	s := newTestStore(t, nil)
	tmp := filepath.Join(s.root, "tmp")
	for _, name := range []string{blob + ".tmp", "foreign.txt"} {
		if err := os.WriteFile(filepath.Join(tmp, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := newStore(s.root, osFS{}, quiet()); err != nil {
		t.Fatal(err)
	}
	left, _ := os.ReadDir(tmp)
	if len(left) != 1 || left[0].Name() != "foreign.txt" {
		t.Fatalf("tmp holds %v", left)
	}
}

// What is at a blob's path is a message only when it is a regular file: a planted link is an error.
func TestBlobPathNotARegularFile(t *testing.T) {
	s := newTestStore(t, nil)
	final, _ := Path(s.root, Loc{Kind: KindBlob, Mailbox: mbA, Blob: blob})
	if err := os.MkdirAll(filepath.Dir(final), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/hostname", final); err != nil {
		t.Skip("no symbolic links here")
	}
	if _, err := s.Has(mbA, blob); err == nil {
		t.Fatal("a link counted as a message")
	}
	if _, err := s.OpenBlob(mbA, blob); err == nil {
		t.Fatal("a link was opened")
	}
	if _, err := s.Deliver(mbA, blob, nil, strings.NewReader("x")); err == nil {
		t.Fatal("delivered over a link")
	}
	if ids, unknown, _ := s.Blobs(mbA); len(ids) != 0 || unknown != 1 {
		t.Fatalf("%v %d", ids, unknown)
	}
}

var errInjected = errors.New("injected failure")

// failFS fails its n-th step, counting every change and every write to a file.
type failFS struct {
	osFS
	mu     sync.Mutex
	n, at  int
	from   int // every step from this one on fails, when above 0
	steps  []string
	failed bool
	failOn string // every step of this kind fails while set
}

func (f *failFS) step(op string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.n++
	f.steps = append(f.steps, op)
	if f.n == f.at || f.from > 0 && f.n >= f.from || f.failOn != "" && f.failOn == op {
		f.failed = true
		return errInjected
	}
	return nil
}

type failFile struct {
	fs *failFS
	f  file
}

func (w failFile) Write(p []byte) (int, error) {
	if err := w.fs.step("write"); err != nil {
		return 0, err
	}
	return w.f.Write(p)
}

func (w failFile) Sync() error {
	if err := w.fs.step("sync"); err != nil {
		return err
	}
	return w.f.Sync()
}

func (w failFile) Close() error {
	if err := w.fs.step("close"); err != nil {
		_ = w.f.Close()
		return err
	}
	return w.f.Close()
}

func (f *failFS) Create(name string) (file, error) {
	if err := f.step("create"); err != nil {
		return nil, err
	}
	fl, err := f.osFS.Create(name)
	if err != nil {
		return nil, err
	}
	return failFile{f, fl}, nil
}

func (f *failFS) Append(name string) (file, error) {
	if err := f.step("append"); err != nil {
		return nil, err
	}
	fl, err := f.osFS.Append(name)
	if err != nil {
		return nil, err
	}
	return failFile{f, fl}, nil
}

func (f *failFS) Truncate(name string, size int64) error {
	if err := f.step("truncate"); err != nil {
		return err
	}
	return f.osFS.Truncate(name, size)
}

func (f *failFS) Rename(o, n string) error {
	if err := f.step("rename"); err != nil {
		return err
	}
	return f.osFS.Rename(o, n)
}

func (f *failFS) SyncDir(name string) error {
	if err := f.step("syncdir"); err != nil {
		return err
	}
	return f.osFS.SyncDir(name)
}

func (f *failFS) Mkdir(name string) (bool, error) {
	if err := f.step("mkdir"); err != nil {
		return false, err
	}
	return f.osFS.Mkdir(name)
}

// A failure at any step of a delivery leaves either no message or the whole message, never a part, and
// nothing in tmp/; the delivery tried again then holds exactly one whole copy.
func TestFailureAtEachStep(t *testing.T) {
	body := strings.Repeat("line of the message\r\n", 5000)
	want := "Received: x\r\n" + body
	for at := 1; ; at++ {
		f := &failFS{}
		s := newTestStore(t, f)
		f.mu.Lock()
		f.n, f.at, f.steps = 0, at, nil
		f.mu.Unlock()
		made, err := s.Deliver(mbA, blob, []byte("Received: x\r\n"), strings.NewReader(body))
		if !f.failed {
			if err != nil || !made {
				t.Fatalf("no failure injected, yet %v %v", made, err)
			}
			if at < 10 {
				t.Fatalf("only %d steps: %v", at-1, f.steps)
			}
			break
		}
		if err == nil || !errors.Is(err, errInjected) {
			t.Fatalf("step %d (%s): the error is %v", at, f.steps[len(f.steps)-1], err)
		}
		if tmp, _ := os.ReadDir(filepath.Join(s.root, "tmp")); len(tmp) != 0 {
			t.Fatalf("step %d: tmp holds %v", at, tmp)
		}
		if have, _ := s.Has(mbA, blob); have && readBlob(t, s, mbA, blob) != want {
			t.Fatalf("step %d: a partial message", at)
		}
		f.at = 0
		if _, err := s.Deliver(mbA, blob, []byte("Received: x\r\n"), strings.NewReader(body)); err != nil {
			t.Fatalf("step %d: the retry failed: %v", at, err)
		}
		if ids, _, _ := s.Blobs(mbA); len(ids) != 1 || readBlob(t, s, mbA, blob) != want {
			t.Fatalf("step %d: after the retry %v", at, ids)
		}
	}
}

// A body that fails while it is read (as the delivery's check does on a damaged spool file) leaves nothing.
func TestBodyErrorLeavesNothing(t *testing.T) {
	s := newTestStore(t, nil)
	r := io.MultiReader(strings.NewReader("partial"), errReader{})
	if _, err := s.Deliver(mbA, blob, nil, r); err == nil {
		t.Fatal("no error")
	}
	if have, _ := s.Has(mbA, blob); have {
		t.Fatal("a message was kept")
	}
	if tmp, _ := os.ReadDir(filepath.Join(s.root, "tmp")); len(tmp) != 0 {
		t.Fatalf("tmp holds %v", tmp)
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errInjected }

// docs/MAILSERVER.md, section 2: only store.Path builds paths in the store. No other package names the store's
// directories.
func TestOnlyThisPackageBuildsStorePaths(t *testing.T) {
	root := filepath.Join("..", "..")
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == "testdata" || p == filepath.Join(root, "internal", "store")) {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(p, ".go") {
			return nil
		}
		src, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		// ("mailboxes" is also a field of the mailbox file, so it is not on this list)
		// eDiscovery's export (M8.4) names the files inside its ZIP .eml; it reads the store only through this package.
		zipNames := p == filepath.Join(root, "internal", "discovery", "handler.go")
		// The domain icon lookups' tenant list (#1480) is a JSON answer of the control plane whose field is "tenants".
		iconList := strings.HasPrefix(p, filepath.Join(root, "internal", "controlplane", "domainicons"))
		for _, name := range []string{`"tenants"`, `"blobs"`, `".eml"`} {
			if bytes.Contains(src, []byte(name)) && !strings.Contains(p, "spool") && !(zipNames && name == `".eml"`) && !(iconList && name == `"tenants"`) {
				t.Errorf("%s names the store's %s", p, name)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
