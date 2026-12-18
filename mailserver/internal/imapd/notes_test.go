package imapd

import (
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/applenote"
)

// A note written through JMAP (work item #730) is the message applenote.Build makes; jmapd's TestNoteCreate shows
// those are the bytes in the store. Over IMAP it is found as the Notes app finds notes and served byte for byte,
// a non-ASCII one too, and the Notes app's edit of it (append under the same identifier, expunge) works as on
// any note.
func TestNotesWrittenByJMAP(t *testing.T) {
	srv := newTestServer(t, nil)
	h := srv.handle(t, mailboxOne)
	fi, err := h.CreateFolder(applenote.Folder)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 10, 8, 30, 15, 0, time.UTC)
	var written []string
	for _, n := range []applenote.Note{
		{UID: "AB-1", Title: "Groceries", HTML: applenote.FromText("Groceries\n\nEggs & ham")},
		{UID: "AB-2", Title: "Käse für Freitag", HTML: applenote.FromText("Käse für Freitag\n" + strings.Repeat("Gouda ", 30))},
	} {
		n.Created, n.Updated, n.From, n.Domain = at, at, "one@example.com", "example.com"
		msg, err := applenote.Build(n)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.Append(fi.ID, strings.NewReader(string(msg)), at, 0, nil); err != nil {
			t.Fatal(err)
		}
		written = append(written, string(msg))
	}
	c := loggedIn(t, srv)
	c.fullOK("SELECT Notes")
	if u := c.ok("UID SEARCH HEADER X-Uniform-Type-Identifier com.apple.mail-note"); len(u) != 1 || u[0] != "* SEARCH 1 2" {
		t.Fatalf("%q", u)
	}
	for i, msg := range written {
		uid := itoa(i + 1)
		if u := c.fullOK("UID FETCH " + uid + " BODY.PEEK[]"); len(u) != 1 || !strings.Contains(u[0], "{"+itoa(len(msg))+"}\r\n"+msg+")") {
			t.Fatalf("%q", u)
		}
	}
	u := c.fullOK("UID FETCH 2 BODY.PEEK[HEADER.FIELDS (SUBJECT X-UNIVERSALLY-UNIQUE-IDENTIFIER)]")
	if len(u) != 1 || !strings.Contains(u[0], "X-Universally-Unique-Identifier: AB-2\r\n") || !strings.Contains(u[0], "Subject: =?utf-8?q?") {
		t.Fatalf("%q", u)
	}
	edited := strings.Replace(written[0], "Eggs &amp; ham", "Eggs", 1)
	c.send(`e1 APPEND Notes (\Seen) {` + itoa(len(edited)) + "}\r\n")
	if l := c.line(); !strings.HasPrefix(l, "+ ") {
		t.Fatalf("%q", l)
	}
	c.send(edited + "\r\n")
	c.until("e1")
	c.ok(`UID STORE 1 +FLAGS.SILENT (\Deleted)`)
	c.ok("UID EXPUNGE 1")
	if u := c.ok("UID SEARCH HEADER X-Universally-Unique-Identifier AB-1"); len(u) != 1 || u[0] != "* SEARCH 3" {
		t.Fatalf("%q", u)
	}
}

// appleNote is a note as Apple's Notes app stores it on an IMAP account (work item #728, slice 4): a message in
// the folder "Notes" with the type header com.apple.mail-note, a stable X-Universally-Unique-Identifier that
// stays the same across edits, the creation date of the note, the title as Subject and the text as HTML. The
// header set is the one documented captures of the Notes app show; it is not from a trace of a device of ours.
const appleNote = "Date: Wed, 9 Dec 2026 12:00:00 +0100\r\n" +
	"From: one@example.com\r\n" +
	"X-Uniform-Type-Identifier: com.apple.mail-note\r\n" +
	"Content-Type: text/html;\r\n\tcharset=utf-8\r\n" +
	"Content-Transfer-Encoding: 7bit\r\n" +
	"Mime-Version: 1.0 (Mac OS X Notes 4.11 \\(2817.100.1\\))\r\n" +
	"X-Universally-Unique-Identifier: 5E4A5C1B-1B7C-4C36-9C54-2A1D3F6B8E01\r\n" +
	"X-Mail-Created-Date: Wed, 9 Dec 2026 12:00:00 +0100\r\n" +
	"Subject: Shopping\r\n" +
	"Message-Id: <5E4A5C1B-1B7C-4C36-9C54-2A1D3F6B8E01@example.com>\r\n" +
	"\r\n" +
	"<html><head></head><body><div>Shopping</div><div>Milk</div></body></html>\r\n"

// The Notes switch of an IMAP account, walked as the Notes app does it: it makes the folder "Notes" when there is
// none, appends a note, finds notes by their type header and reads their identifiers and bodies, and edits a note
// by appending the new version and expunging the old one. What it reads back is the bytes it wrote.
func TestAppleNotesOverIMAP(t *testing.T) {
	srv := newTestServer(t, nil)
	c := loggedIn(t, srv)

	// No Notes folder in a new mailbox: the Notes app makes it.
	if u := c.ok(`LIST "" "Notes"`); len(u) != 0 {
		t.Fatalf("a new mailbox has Notes already: %q", u)
	}
	c.ok("CREATE Notes")
	if u := c.ok(`LIST "" "Notes"`); len(u) != 1 || u[0] != `* LIST (\HasNoChildren) "/" "Notes"` {
		t.Fatalf("%q", u)
	}
	c.fullOK("SELECT Notes")

	// A new note.
	c.send(`n1 APPEND Notes (\Seen) " 9-Dec-2026 12:00:00 +0100" {` + itoa(len(appleNote)) + "}\r\n")
	if l := c.line(); !strings.HasPrefix(l, "+ ") {
		t.Fatalf("%q", l)
	}
	c.send(appleNote + "\r\n")
	if _, st := c.until("n1"); !strings.HasPrefix(st, "OK [APPENDUID "+uidValidity(t, srv, "Notes")+" 1]") {
		t.Fatalf("%q", st)
	}

	// Found by its type, its identifier read from the header, its body byte for byte.
	if u := c.ok("UID SEARCH HEADER X-Uniform-Type-Identifier com.apple.mail-note"); len(u) != 1 || u[0] != "* SEARCH 1" {
		t.Fatalf("%q", u)
	}
	u := c.fullOK("UID FETCH 1 (FLAGS BODY.PEEK[HEADER.FIELDS (X-UNIVERSALLY-UNIQUE-IDENTIFIER X-UNIFORM-TYPE-IDENTIFIER SUBJECT)])")
	want := "X-Uniform-Type-Identifier: com.apple.mail-note\r\nX-Universally-Unique-Identifier: 5E4A5C1B-1B7C-4C36-9C54-2A1D3F6B8E01\r\nSubject: Shopping\r\n\r\n"
	if len(u) != 1 || !strings.Contains(u[0], want) || !strings.Contains(u[0], `FLAGS (\Seen)`) {
		t.Fatalf("%q", u)
	}
	if u := c.fullOK("UID FETCH 1 BODY.PEEK[]"); len(u) != 1 || !strings.Contains(u[0], "{"+itoa(len(appleNote))+"}\r\n"+appleNote+")") {
		t.Fatalf("%q", u)
	}
	if msgs, bodies := folderMessages(t, srv, "Notes"); len(msgs) != 1 || bodies[0] != appleNote {
		t.Fatalf("the store holds %q", bodies)
	}

	// An edit: the new version under the same identifier, then the old one goes.
	edited := strings.Replace(appleNote, "<div>Milk</div>", "<div>Milk</div><div>Bread</div>", 1)
	c.send(`n2 APPEND Notes (\Seen) {` + itoa(len(edited)) + "}\r\n")
	if l := c.line(); !strings.HasPrefix(l, "+ ") {
		t.Fatalf("%q", l)
	}
	c.send(edited + "\r\n")
	if u, st := c.until("n2"); !strings.HasPrefix(st, "OK [APPENDUID ") || !contains(u, "* 2 EXISTS") {
		t.Fatalf("%q %q", u, st)
	}
	c.ok(`UID STORE 1 +FLAGS.SILENT (\Deleted)`)
	if u := c.ok("UID EXPUNGE 1"); len(u) != 1 || u[0] != "* 1 EXPUNGE" {
		t.Fatalf("%q", u)
	}
	if u := c.ok("UID SEARCH HEADER X-Universally-Unique-Identifier 5E4A5C1B-1B7C-4C36-9C54-2A1D3F6B8E01"); len(u) != 1 || u[0] != "* SEARCH 2" {
		t.Fatalf("%q", u)
	}
	if msgs, bodies := folderMessages(t, srv, "Notes"); len(msgs) != 1 || bodies[0] != edited {
		t.Fatalf("after the edit the store holds %q", bodies)
	}

	// A deleted note goes the same way.
	c.ok(`UID STORE 2 +FLAGS.SILENT (\Deleted)`)
	c.ok("EXPUNGE")
	if msgs, _ := folderMessages(t, srv, "Notes"); len(msgs) != 0 {
		t.Fatalf("%d notes left", len(msgs))
	}
}
