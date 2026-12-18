// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package linked

import (
	"bufio"
	"context"
	"crypto/tls"
	"io"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate/imap"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// A provider that refuses a change, or loses the connection in the middle of one (#1033): no half state stays. What it
// refuses is undone here; a lost connection is done again.

// between stands between the sync and the other server: it answers commands that hold one of no with a NO, and ends
// the connection, once, right after it handed on the command that holds cut.
type between struct {
	mu   sync.Mutex
	no   []string
	cut  string
	seen []string
}

func (b *between) set(cut string, no ...string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.cut, b.no = cut, no
}

func (b *between) count(part string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := 0
	for _, l := range b.seen {
		if strings.Contains(l, part) {
			n++
		}
	}
	return n
}

func (b *between) start(t *testing.T, behind imap.Options) imap.Options {
	t.Helper()
	cert, pool := certFor(t, host)
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go b.session(c, behind)
		}
	}()
	return to(ln.Addr().String(), pool)
}

func (b *between) session(c net.Conn, behind imap.Options) {
	defer c.Close()
	raw, err := behind.Dial(context.Background(), "tcp", "")
	if err != nil {
		return
	}
	up := tls.Client(raw, &tls.Config{RootCAs: behind.RootCAs, ServerName: host})
	defer up.Close()
	go func() { _, _ = io.Copy(c, up); _ = c.Close() }()
	r := bufio.NewReader(c)
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		b.mu.Lock()
		b.seen = append(b.seen, line)
		refuse := slices.ContainsFunc(b.no, func(n string) bool { return strings.Contains(line, n) })
		cut := b.cut != "" && strings.Contains(line, b.cut)
		if cut {
			b.cut = ""
		}
		b.mu.Unlock()
		if refuse {
			tag, _, _ := strings.Cut(line, " ")
			_, _ = c.Write([]byte(tag + " NO [CANNOT] not here\r\n"))
			continue
		}
		if _, err := up.Write([]byte(line)); err != nil {
			return
		}
		if cut {
			time.Sleep(200 * time.Millisecond) // the server has done it; its answer may or may not be read
			return
		}
	}
}

func throughBetween(t *testing.T, subjects ...string) (here, there side, b *between, ctl *fakeControl) {
	t.Helper()
	other := newOtherServer(t)
	for _, s := range subjects {
		other.add(t, "INBOX", s, strings.ReplaceAll(s, " ", "-")+"@example.org", time.Now().UTC().Add(-time.Hour))
	}
	b = &between{}
	target, err := store.New(t.TempDir(), quiet())
	if err != nil {
		t.Fatal(err)
	}
	ctl = &fakeControl{accounts: []Account{linkedAccount()}, secret: pass}
	ctx, cancel := context.WithCancel(context.Background())
	p := newPuller(t, ctl, target, b.start(t, other.opts))
	p.ScanEvery, p.SyncAgain = 100*time.Millisecond, time.Second
	t.Cleanup(func() { cancel(); p.Wait() })
	p.Tick(ctx)
	here, there = side{t, target, linkedMB}, side{t, other.st, mb}
	eventually(t, "the first pull", func() bool {
		return !slices.ContainsFunc(subjects, func(s string) bool { return !here.in("Inbox", s) })
	})
	return here, there, b, ctl
}

func TestARefusedChangeIsUndoneHere(t *testing.T) {
	t.Parallel()
	here, there, b, ctl := throughBetween(t, "read me", "file me", "new folder", "delete me")
	settled()
	b.set("", "STORE", "UID MOVE", "UID COPY", "CREATE")
	here.flag("read me", store.FlagSeen, 0)
	here.move("file me", "Archive")
	here.move("new folder", "Not there")
	here.remove("delete me")
	eventually(t, "the flag taken back", func() bool { return here.flags("read me") == 0 })
	eventually(t, "the moves taken back", func() bool { return here.in("Inbox", "file me") && here.in("Inbox", "new folder") })
	settled()
	for _, s := range []string{"read me", "file me", "new folder", "delete me"} {
		if !there.in("Inbox", s) || there.flags(s) != 0 {
			t.Errorf("%q there: %v", s, there.all()[s])
		}
	}
	if n := b.count("UID MOVE"); n > 8 {
		t.Errorf("the refused moves were asked %d times", n)
	}
	if r := ctl.reported(); len(r) != 0 {
		t.Errorf("a refusal paused the account: %v", r)
	}

	// it takes changes again: the next one goes through
	b.set("")
	here.move("file me", "Archive")
	eventually(t, "the move there", func() bool { return there.in("Archive", "file me") && here.in("Archive", "file me") })
}

func TestAConnectionLostInTheMiddleLeavesNoHalfState(t *testing.T) {
	t.Parallel()
	for _, cut := range []string{"UID MOVE", "STORE"} {
		t.Run(cut, func(t *testing.T) {
			here, there, b, _ := throughBetween(t, "change me", "leave me")
			settled()
			b.set(cut)
			here.flag("change me", store.FlagSeen, 0)
			here.move("change me", "Archive")
			eventually(t, "the change there", func() bool { return there.in("Archive", "change me") && there.flags("change me") == store.FlagSeen })
			settled()
			if !here.in("Archive", "change me") || here.flags("change me") != store.FlagSeen || !here.in("Inbox", "leave me") || !there.in("Archive", "change me") {
				t.Errorf("here %v, there %v", here.all(), there.all())
			}
		})
	}
}
