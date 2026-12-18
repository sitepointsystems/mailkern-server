package imapd

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// folderMessages returns a folder's messages in mailbox one and their bodies.
func folderMessages(t *testing.T, srv *testServer, name string) ([]store.Message, []string) {
	t.Helper()
	h := srv.handle(t, mailboxOne)
	f, ok := h.FolderByName(name)
	if !ok {
		t.Fatalf("no folder %s", name)
	}
	msgs, err := h.Messages(f.ID)
	if err != nil {
		t.Fatal(err)
	}
	var bodies []string
	for _, m := range msgs {
		rc, err := h.OpenMessage(m)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(rc)
		rc.Close()
		bodies = append(bodies, string(b))
	}
	return msgs, bodies
}

func uidValidity(t *testing.T, srv *testServer, name string) string {
	t.Helper()
	h := srv.handle(t, mailboxOne)
	f, _ := h.FolderByName(name)
	return uidString(f.UIDValidity)
}

func TestCapabilitiesOfPart3(t *testing.T) {
	_, c := fetchSetup(t)
	u := c.ok("CAPABILITY")
	for _, want := range []string{" UIDPLUS", " MOVE", " IDLE", " APPENDLIMIT=26214400"} {
		if !strings.Contains(u[0], want) {
			t.Errorf("CAPABILITY lacks%s: %s", want, u[0])
		}
	}
}

func TestAppend(t *testing.T) {
	srv, c := fetchSetup(t)
	msg := "From: a@example.org\r\nSubject: draft\r\n\r\nNot sent yet.\r\n"
	c.send(`p1 APPEND Drafts (\Draft $Pending) " 5-Dec-2026 10:00:00 +0100" {` + itoa(len(msg)) + "}\r\n")
	if l := c.line(); !strings.HasPrefix(l, "+ ") {
		t.Fatalf("%q", l)
	}
	c.send(msg + "\r\n")
	if _, st := c.until("p1"); st != "OK [APPENDUID "+uidValidity(t, srv, "Drafts")+" 1] APPEND completed" {
		t.Fatalf("%q", st)
	}
	msgs, bodies := folderMessages(t, srv, "Drafts")
	want := time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)
	if len(msgs) != 1 || bodies[0] != msg || msgs[0].Flags != store.FlagDraft || len(msgs[0].Keywords) != 1 ||
		msgs[0].Keywords[0] != "$Pending" || !msgs[0].InternalDate.Equal(want) {
		t.Fatalf("%+v %q", msgs, bodies)
	}

	// Into the selected folder, with a non-synchronising literal and the folder as a literal: EXISTS comes first.
	c.send("p2 APPEND {5+}\r\nINBOX {" + itoa(len(msg)) + "+}\r\n" + msg + "\r\n")
	if u, st := c.until("p2"); len(u) != 1 || u[0] != "* 4 EXISTS" || !strings.HasPrefix(st, "OK [APPENDUID ") {
		t.Fatalf("%q %q", u, st)
	}

	// Refusals before the message: no "+" for a synchronising literal.
	for _, tc := range []struct{ cmd, want string }{
		{"p3 APPEND Nowhere {10}", "p3 NO [TRYCREATE]"},
		{"p4 APPEND INBOX {0}", "p4 NO"},
		{"p5 APPEND INBOX (\\Recent) {10}", "p5 BAD"},
		{"p6 APPEND INBOX \"31-Foo-2026 10:00:00 +0000\" {10}", "p6 BAD"},
	} {
		c.send(tc.cmd + "\r\n")
		if l := c.line(); !strings.HasPrefix(l, tc.want) {
			t.Errorf("%s: %q", tc.cmd, l)
		}
	}
	// A non-synchronising one is read and dropped, and the session goes on.
	c.send("p7 APPEND Nowhere {5+}\r\nhello\r\n")
	if l := c.line(); !strings.HasPrefix(l, "p7 NO [TRYCREATE]") {
		t.Fatalf("%q", l)
	}
	c.ok("NOOP")

	// A second message on the line (MULTIAPPEND) is refused, and the first is not kept.
	c.send("p8 APPEND Junk {5+}\r\nhello {5+}\r\nworld\r\n")
	if l := c.line(); !strings.HasPrefix(l, "p8 BAD") {
		t.Fatalf("%q", l)
	}
	if msgs, _ := folderMessages(t, srv, "Junk"); len(msgs) != 0 {
		t.Fatalf("MULTIAPPEND kept %d", len(msgs))
	}
}

// A message larger than a command line is streamed into the store; one over the limit is refused unread.
func TestAppendIsStreamed(t *testing.T) {
	srv := newTestServer(t, func(c *Config) { c.MaxAppendBytes = 2 << 20 })
	c := loggedIn(t, srv)
	big := "Subject: big\r\n\r\n" + strings.Repeat("0123456789abcdef\r\n", 60000) // about 1 MiB
	c.send("q1 APPEND INBOX {" + itoa(len(big)) + "}\r\n")
	if l := c.line(); !strings.HasPrefix(l, "+ ") {
		t.Fatalf("%q", l)
	}
	c.send(big + "\r\n")
	if _, st := c.until("q1"); !strings.HasPrefix(st, "OK [APPENDUID") {
		t.Fatalf("%q", st)
	}
	if _, bodies := folderMessages(t, srv, "INBOX"); len(bodies) != 1 || bodies[0] != big {
		t.Fatal("the message is not what was sent")
	}
	c.send("q2 APPEND INBOX {" + itoa(3<<20) + "}\r\n")
	if l := c.line(); !strings.HasPrefix(l, "q2 NO [TOOBIG]") {
		t.Fatalf("%q", l)
	}
	c.ok("NOOP")
}

type messageQuota int

func (q messageQuota) Quota(store.Mailbox) store.Quota { return store.Quota{Messages: int(q)} }

// Over the quota: APPEND is refused before the data, and a COPY that does not fit keeps nothing.
func TestQuota(t *testing.T) {
	srv, c := fetchSetup(t) // three messages
	srv.store.SetQuotas(messageQuota(4))
	c.send("o1 APPEND Drafts {5}\r\n")
	if l := c.line(); !strings.HasPrefix(l, "+ ") {
		t.Fatalf("%q", l)
	}
	c.send("hello\r\n")
	c.until("o1")
	c.send("o2 APPEND Drafts {5}\r\n")
	if l := c.line(); !strings.HasPrefix(l, "o2 NO [OVERQUOTA]") {
		t.Fatalf("%q", l)
	}
	srv.store.SetQuotas(messageQuota(6))
	c.expect("COPY 1:3 Trash", "NO [OVERQUOTA]")
	if msgs, _ := folderMessages(t, srv, "Trash"); len(msgs) != 0 {
		t.Fatalf("a failed COPY kept %d", len(msgs))
	}
	c.fullOK("COPY 1:2 Trash")
}

func TestCopy(t *testing.T) {
	srv, c := fetchSetup(t)
	v := uidValidity(t, srv, "Trash")
	if _, st := c.full("COPY 1:2 Trash"); st != "OK [COPYUID "+v+" 1:2 1:2] COPY completed" {
		t.Fatalf("%q", st)
	}
	if _, st := c.full("UID COPY 3 Trash"); st != "OK [COPYUID "+v+" 3 3] COPY completed" {
		t.Fatalf("%q", st)
	}
	msgs, bodies := folderMessages(t, srv, "Trash")
	if len(msgs) != 3 || bodies[1] != mixedMessage || msgs[0].Flags != store.FlagSeen || msgs[2].Keywords[0] != "$Label1" ||
		!msgs[0].InternalDate.Equal(dayOne) {
		t.Fatalf("%+v", msgs)
	}
	if src, _ := folderMessages(t, srv, "INBOX"); len(src) != 3 {
		t.Fatal("COPY removed the originals")
	}
	if u := c.fullOK("COPY 1 INBOX"); len(u) != 1 || u[0] != "* 4 EXISTS" {
		t.Fatalf("into the selected folder: %q", u)
	}
	c.expect("COPY 1 Nowhere", "NO [TRYCREATE]")
	c.expect("COPY 9 Trash", "BAD")
	if _, st := c.full("UID COPY 99 Trash"); !strings.HasPrefix(st, "OK") {
		t.Fatalf("%q", st)
	}
	c.fullOK("EXAMINE INBOX")
	c.fullOK("COPY 1 Archive") // copying out of a read-only folder is allowed
}

func TestMoveAndExpunge(t *testing.T) {
	srv, c := fetchSetup(t)
	v := uidValidity(t, srv, "Archive")
	u, st := c.full("MOVE 2 Archive")
	if len(u) != 2 || u[0] != "* OK [COPYUID "+v+" 2 1] Moved" || u[1] != "* 2 EXPUNGE" || st != "OK MOVE completed" {
		t.Fatalf("%q %q", u, st)
	}
	if moved, bodies := folderMessages(t, srv, "Archive"); len(moved) != 1 || bodies[0] != mixedMessage {
		t.Fatal("MOVE lost the message")
	}
	// INBOX now holds UIDs 1 and 3 as numbers 1 and 2.
	if u, _ = c.full("UID MOVE 3 Junk"); len(u) != 2 || u[1] != "* 2 EXPUNGE" {
		t.Fatalf("%q", u)
	}
	for i := 0; i < 3; i++ {
		srv.deliverRaw(t, "INBOX", plainMessage, dayTwo, 0, nil)
	}
	c.ok("NOOP") // the client hears of UIDs 4 to 6: numbers 2 to 4
	c.fullOK(`STORE 1,2,4 +FLAGS.SILENT (\Deleted)`)
	if u, _ = c.full("UID EXPUNGE 4"); len(u) != 1 || u[0] != "* 2 EXPUNGE" {
		t.Fatalf("UID EXPUNGE only the set: %q", u)
	}
	if u, _ = c.full("EXPUNGE"); len(u) != 2 || u[0] != "* 3 EXPUNGE" || u[1] != "* 1 EXPUNGE" {
		t.Fatalf("EXPUNGE, highest first: %q", u)
	}
	if left, _ := folderMessages(t, srv, "INBOX"); len(left) != 1 || left[0].UID != 5 {
		t.Fatalf("%+v", left)
	}
	if u = c.fullOK("FETCH 1 UID"); u[0] != "* 1 FETCH (UID 5)" {
		t.Fatalf("%q", u)
	}
	c.expect("UID EXPUNGE", "BAD")
	c.fullOK("EXAMINE INBOX")
	c.expect("EXPUNGE", "NO")
	c.expect("MOVE 1 Trash", "NO")
}

// Changes another session makes are reported at NOOP: flags too, but not the session's own.
func TestFlagChangesAreReported(t *testing.T) {
	srv, c := fetchSetup(t)
	c.fullOK(`STORE 1 +FLAGS (\Answered)`)
	if u := c.fullOK("NOOP"); len(u) != 0 {
		t.Fatalf("its own change came back: %q", u)
	}
	h := srv.handle(t, mailboxOne)
	if _, err := h.SetFlags(h.Inbox(), 2, store.FlagFlagged, []string{"$Other"}); err != nil {
		t.Fatal(err)
	}
	if u := c.fullOK("NOOP"); len(u) != 1 || u[0] != `* 2 FETCH (FLAGS (\Flagged $Other))` {
		t.Fatalf("%q", u)
	}
}

func TestIdle(t *testing.T) {
	srv, c := fetchSetup(t)
	srv.idlePoll = 20 * time.Millisecond
	c.send("i1 IDLE\r\n")
	if l := c.line(); l != "+ idling" {
		t.Fatalf("%q", l)
	}
	srv.deliverRaw(t, "INBOX", plainMessage, dayTwo, 0, nil)
	if l := c.line(); l != "* 4 EXISTS" {
		t.Fatalf("%q", l)
	}
	h := srv.handle(t, mailboxOne)
	if _, err := h.SetFlags(h.Inbox(), 4, store.FlagSeen, nil); err != nil {
		t.Fatal(err)
	}
	if l := c.line(); l != `* 4 FETCH (FLAGS (\Seen))` {
		t.Fatalf("%q", l)
	}
	if _, err := h.Expunge(h.Inbox(), []uint32{1}); err != nil {
		t.Fatal(err)
	}
	if l := c.line(); l != "* 1 EXPUNGE" {
		t.Fatalf("%q", l)
	}
	c.send("DONE\r\n")
	if l := c.line(); l != "i1 OK IDLE terminated" {
		t.Fatalf("%q", l)
	}
	c.send("i2 IDLE\r\n")
	c.line()
	c.send("STOP\r\n")
	if l := c.line(); !strings.HasPrefix(l, "i2 BAD") {
		t.Fatalf("%q", l)
	}
	c.ok("NOOP")
}

func TestIdleEnds(t *testing.T) {
	srv := newTestServer(t, func(c *Config) { c.IdleTimeout = 200 * time.Millisecond })
	c := loggedIn(t, srv)
	c.send("i1 IDLE\r\n")
	c.line()
	if lines := c.expectClosed(); len(lines) != 1 || lines[0] != "* BYE Autologout; idle for too long" {
		t.Fatalf("%q", lines)
	}

	ctx, cancel := context.WithCancel(context.Background())
	d := pipeCtx(t, ctx, srv)
	d.line()
	d.ok("LOGIN " + userOne + " " + passOne)
	d.send("i2 IDLE\r\n")
	d.line()
	cancel()
	if lines := d.expectClosed(); len(lines) != 1 || lines[0] != "* BYE Server shutting down" {
		t.Fatalf("%q", lines)
	}
}
