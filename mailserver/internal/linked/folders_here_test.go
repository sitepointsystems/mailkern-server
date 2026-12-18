// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package linked

import (
	"bufio"
	"context"
	"crypto/tls"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate/imap"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Folders changed here follow at the other server (#1155, S3b), with our own IMAP server as the other server. The tests
// run side by side: each has its own servers and mailboxes.

// destroy deletes a folder here the way Mailbox/set destroy does on a linked account: its mail to the Archive first.
func (s side) destroy(name string) {
	s.t.Helper()
	h := s.handle()
	f, ok := h.FolderByName(name)
	if !ok {
		s.t.Fatalf("no folder %s", name)
	}
	archive, _ := h.FolderByName("Archive")
	for _, uid := range uidsOf(s.t, s, f.ID) {
		if _, err := h.Move(f.ID, uid, archive.ID); err != nil {
			s.t.Fatal(err)
		}
	}
	if err := h.DeleteEmptyFolder(f.ID); err != nil {
		s.t.Fatal(err)
	}
}

func (s side) has(names ...string) bool {
	for _, n := range names {
		if _, ok := s.named(n); !ok {
			return false
		}
	}
	return true
}

func (s side) hasNone(names ...string) bool {
	for _, n := range names {
		if _, ok := s.named(n); ok {
			return false
		}
	}
	return true
}

// A folder made, renamed or deleted here is made, renamed or deleted there, with the folders below it; the mail of
// the deleted ones is not deleted there, and nothing comes back here.
func TestFoldersChangedHereFollowAtTheOtherServer(t *testing.T) {
	t.Parallel()
	here, there, p, _ := linkedPair(t, "inbox mail")
	there.add("Work", "work mail", "work@example.org")
	there.add("Work/Sub", "sub mail", "sub@example.org")
	there.add("Old", "old mail", "old@example.org")
	there.add("Old/Deep", "deep mail", "deep@example.org")
	eventually(t, "the labels here", func() bool {
		return here.in("Work", "work mail") && here.in("Work/Sub", "sub mail") && here.in("Old", "old mail") && here.in("Old/Deep", "deep mail")
	})
	booked(t, p, "Work", "Work/Sub", "Old", "Old/Deep")
	work, _ := here.named("Work")
	sub, _ := here.named("Work/Sub")

	here.folder("Projects")
	here.folder("Projects/Plans")
	if err := here.handle().RenameFolder(work.ID, "Clients"); err != nil {
		t.Fatal(err)
	}
	here.destroy("Old/Deep")
	here.destroy("Old")

	eventually(t, "the changes there", func() bool {
		return there.has("Projects", "Projects/Plans", "Clients", "Clients/Sub") && there.hasNone("Work", "Work/Sub", "Old", "Old/Deep") &&
			there.in("Clients", "work mail") && there.in("Clients/Sub", "sub mail") && there.in("Archive", "old mail") && there.in("Archive", "deep mail")
	})
	settled()
	if !there.has("Projects", "Projects/Plans", "Clients", "Clients/Sub") || !there.hasNone("Work", "Work/Sub", "Old", "Old/Deep") {
		t.Errorf("there after the sync: %v", there.handle().Folders())
	}
	if !there.in("Archive", "old mail") || !there.in("Archive", "deep mail") || !there.in("INBOX", "inbox mail") {
		t.Errorf("the mail there: %v", there.all())
	}
	if !here.hasNone("Work", "Work/Sub", "Old", "Old/Deep") || !here.has("Projects", "Projects/Plans") {
		t.Errorf("a folder came back here, or went: %v", here.handle().Folders())
	}
	if here.byID(work.ID) != "Clients" || here.byID(sub.ID) != "Clients/Sub" || !here.in("Clients", "work mail") || !here.in("Clients/Sub", "sub mail") {
		t.Errorf("the renamed folders here: %v", here.all())
	}
	if !here.in("Archive", "old mail") || !here.in("Archive", "deep mail") {
		t.Errorf("the mail of the deleted folders here: %v", here.all())
	}
}

// refusing is the way to the other server through a proxy that answers NO to each command refuse picks, and counts
// those. The worker speaks TLS with the proxy, the proxy with the server.
type refusing struct {
	mu      sync.Mutex
	refuse  func(line string) bool
	refused map[string]int
}

func (r *refusing) count(what string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.refused[what]
}

func (r *refusing) via(t *testing.T) func(imap.Options) imap.Options {
	return func(inner imap.Options) imap.Options {
		cert, pool := certFor(t, host)
		out := inner
		out.RootCAs = pool
		out.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
			raw, err := inner.Dial(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			up := tls.Client(raw, &tls.Config{RootCAs: inner.RootCAs, ServerName: host})
			mine, theirs := net.Pipe()
			down := tls.Server(theirs, &tls.Config{Certificates: []tls.Certificate{cert}})
			go r.relay(up, down)
			return mine, nil
		}
		return out
	}
}

func (r *refusing) relay(up, down net.Conn) {
	defer up.Close()
	defer down.Close()
	var wmu sync.Mutex // the server's answers and the proxy's own, one at a time
	go func() {
		buf := make([]byte, 32*1024)
		for {
			n, err := up.Read(buf)
			if n > 0 {
				wmu.Lock()
				_, werr := down.Write(buf[:n])
				wmu.Unlock()
				if werr != nil {
					break
				}
			}
			if err != nil {
				break
			}
		}
		_ = down.Close()
	}()
	in := bufio.NewReader(down)
	for {
		line, err := in.ReadString('\n')
		if err != nil {
			if err != io.EOF || line == "" {
				return
			}
		}
		if f := strings.Fields(line); len(f) > 2 && r.refuse(line) {
			r.mu.Lock()
			r.refused[strings.ToUpper(f[1])]++
			r.mu.Unlock()
			wmu.Lock()
			_, err = down.Write([]byte(f[0] + " NO [CANNOT] The test refuses this\r\n"))
			wmu.Unlock()
			if err != nil {
				return
			}
			continue
		}
		if _, err := up.Write([]byte(line)); err != nil {
			return
		}
	}
}

// A folder the other server refuses to delete is made again here, one it refuses to rename is renamed back here, and
// one it refuses to make stays here only: each is asked once, and the sync goes on.
func TestAFolderChangeTheOtherServerRefusesIsUndoneHereOnce(t *testing.T) {
	t.Parallel()
	r := &refusing{refused: map[string]int{}, refuse: func(line string) bool {
		return strings.Contains(line, ` DELETE "Keep"`) || strings.Contains(line, ` RENAME "Work"`) || strings.Contains(line, ` CREATE "Local"`)
	}}
	here, there, p, _ := linkedPairVia(t, r.via(t), "inbox mail")
	there.add("Work", "work mail", "work@example.org")
	there.add("Keep", "keep mail", "keep@example.org")
	eventually(t, "the labels here", func() bool { return here.in("Work", "work mail") && here.in("Keep", "keep mail") })
	booked(t, p, "Work", "Keep")
	work, _ := here.named("Work")

	if err := here.handle().RenameFolder(work.ID, "Clients"); err != nil {
		t.Fatal(err)
	}
	here.destroy("Keep")
	here.folder("Local")

	eventually(t, "the refusals undone here", func() bool {
		return here.byID(work.ID) == "Work" && here.has("Keep") && r.count("DELETE") > 0 && r.count("CREATE") > 0
	})
	settled()
	settled()
	if r.count("DELETE") != 1 || r.count("RENAME") != 1 || r.count("CREATE") != 1 {
		t.Errorf("refused DELETE %d, RENAME %d, CREATE %d times, want once each", r.count("DELETE"), r.count("RENAME"), r.count("CREATE"))
	}
	if here.byID(work.ID) != "Work" || !here.in("Work", "work mail") || !here.has("Keep", "Local") || !here.hasNone("Clients") {
		t.Errorf("here: %v %v", here.handle().Folders(), here.all())
	}
	if !there.has("Work", "Keep") || !there.hasNone("Clients", "Local") || !there.in("Work", "work mail") {
		t.Errorf("there: %v", there.handle().Folders())
	}
	if !there.in("Archive", "keep mail") || !here.in("Archive", "keep mail") {
		t.Errorf("the mail of the folder kept: here %v, there %v", here.all(), there.all())
	}
	// the sync goes on
	there.add("INBOX", "later mail", "later@example.org")
	eventually(t, "new mail after the refusals", func() bool { return here.in("Inbox", "later mail") })
}

// Gmail's own folders and the folders with a role are never renamed or deleted there: renamed here, they are renamed
// back; deleted here, the pull makes them again.
func TestProtectedFoldersChangedHereAreNotChangedThere(t *testing.T) {
	t.Parallel()
	here, there, p, _ := linkedPair(t, "inbox mail")
	there.add("[Gmail]/Starred", "starred", "starred@example.org")
	there.folder("[GoogleMail]/Notes")
	eventually(t, "the folders here", func() bool { return here.in("[Gmail]/Starred", "starred") && here.has("[GoogleMail]/Notes") })
	booked(t, p, "[Gmail]/Starred", "[GoogleMail]/Notes")
	starred, _ := here.named("[Gmail]/Starred")
	sent, _ := here.named("Sent")

	h := here.handle()
	if err := h.RenameFolder(starred.ID, "Starred"); err != nil {
		t.Fatal(err)
	}
	if err := h.RenameFolder(sent.ID, "Outbox"); err != nil {
		t.Fatal(err)
	}
	here.destroy("[GoogleMail]/Notes")
	here.destroy("Junk")

	eventually(t, "the protected folders back here", func() bool {
		return here.byID(starred.ID) == "[Gmail]/Starred" && here.byID(sent.ID) == "Sent" && here.has("[GoogleMail]/Notes", "Junk")
	})
	settled()
	if !there.has("[Gmail]/Starred", "[GoogleMail]/Notes", "Sent", "Junk") || !there.hasNone("Starred", "Outbox") || !there.in("[Gmail]/Starred", "starred") {
		t.Errorf("there: %v", there.handle().Folders())
	}
	if here.byID(starred.ID) != "[Gmail]/Starred" || here.byID(sent.ID) != "Sent" || !here.hasNone("Starred", "Outbox") {
		t.Errorf("here: %v", here.handle().Folders())
	}
}

// More than half of the folders deleted here at once is not followed there: the folders are made again here.
func TestMostFoldersDeletedHereAtOnceDeleteNoFolderThere(t *testing.T) {
	t.Parallel()
	other := newOtherServer(t)
	other.add(t, "INBOX", "inbox mail", "inbox@example.org", time.Now().UTC().Add(-time.Hour))
	labels := []string{"One", "Two", "Three", "Four", "Five", "Six", "Seven", "Eight"}
	there := side{t, other.st, mb}
	for _, l := range labels {
		there.folder(l)
	}
	target, err := store.New(t.TempDir(), quiet())
	if err != nil {
		t.Fatal(err)
	}
	here := side{t, target, linkedMB}
	ctl := &fakeControl{accounts: []Account{linkedAccount()}, secret: pass}
	start := func() (*Puller, context.CancelFunc) {
		ctx, cancel := context.WithCancel(context.Background())
		p := newPuller(t, ctl, target, other.opts)
		p.ScanEvery, p.SyncAgain = 100*time.Millisecond, time.Second
		p.Tick(ctx)
		return p, cancel
	}
	p, stop := start()
	eventually(t, "the labels here", func() bool { return here.has(labels...) && here.in("Inbox", "inbox mail") })
	booked(t, p, labels...)
	settled()
	stop()
	p.Wait()

	// with the worker stopped, so that the sync sees them all gone at once: 8 of the 14 folders
	for _, l := range labels {
		here.destroy(l)
	}
	p, stop = start()
	t.Cleanup(func() { stop(); p.Wait() })
	eventually(t, "the labels made again here", func() bool { return here.has(labels...) })
	settled()
	if !there.has(labels...) {
		t.Errorf("a label was deleted there: %v", there.handle().Folders())
	}
	if !here.has(labels...) {
		t.Errorf("a label is missing here: %v", here.handle().Folders())
	}
}
