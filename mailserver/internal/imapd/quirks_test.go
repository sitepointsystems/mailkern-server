package imapd

import (
	"encoding/base64"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// The client-quirks regression set (docs/MAILSERVER.md section 9, risk 1). Each test replays the shape of what a
// kind of mail client sends: the command spellings, the order, the pipelining and the edge cases it relies on.
// The shapes are written from the clients' known behaviour and the RFCs, not captured from the clients
// themselves; a quirk found with a real client (the manual checks of section 8) gets a test here.

// expectLines checks that each want appears among the lines, in order.
func expectLines(t *testing.T, what string, lines []string, want ...string) {
	t.Helper()
	i := 0
	for _, l := range lines {
		if i < len(want) && strings.Contains(l, want[i]) {
			i++
		}
	}
	if i < len(want) {
		t.Fatalf("%s: %q not found in order in %q", what, want[i], lines)
	}
}

// A desktop client: pipelined ID and CAPABILITY before login, quoted credentials, lower-case commands, a flags
// sync of the whole folder, header fetches by field, LSUB, STATUS of other folders, and IDLE.
func TestQuirksDesktopClient(t *testing.T) {
	srv := newTestServer(t, nil)
	srv.deliverRaw(t, "INBOX", plainMessage, dayOne, store.FlagSeen, nil)
	srv.deliverRaw(t, "INBOX", mixedMessage, dayTwo, 0, nil)
	c, _ := greeted(t, srv)
	c.send(`1 ID ("name" "Desktop" "version" "128.0")` + "\r\n2 capability\r\n")
	u, st := c.until("1")
	expectLines(t, "ID", u, `* ID ("name" "Mailkern")`)
	if st != "OK ID completed" {
		t.Fatalf("%q", st)
	}
	u, _ = c.until("2")
	expectLines(t, "CAPABILITY", u, "IDLE")
	c.send(`3 login "` + userOne + `" "` + passOne + `"` + "\r\n")
	if _, st := c.until("3"); !strings.HasPrefix(st, "OK [CAPABILITY ") {
		t.Fatalf("%q", st)
	}
	u = c.fullOK(`lsub "" "*"`)
	expectLines(t, "LSUB", u, `"INBOX"`)
	u = c.fullOK(`list "" "*"`)
	expectLines(t, "LIST", u, `\Drafts`, `\Sent`)
	u = c.fullOK(`STATUS "Sent" (UIDNEXT MESSAGES UNSEEN RECENT)`)
	expectLines(t, "STATUS", u, `* STATUS "Sent" (UIDNEXT 1 MESSAGES 0 UNSEEN 0 RECENT 0)`)
	u = c.fullOK(`select "INBOX"`)
	expectLines(t, "SELECT", u, "2 EXISTS", "UIDVALIDITY")
	u = c.fullOK(`UID fetch 1:* (FLAGS)`)
	expectLines(t, "flags sync", u, `* 1 FETCH (UID 1 FLAGS (\Seen))`, `* 2 FETCH (UID 2 FLAGS ())`)
	u = c.fullOK(`UID fetch 2 (UID RFC822.SIZE FLAGS BODY.PEEK[HEADER.FIELDS (From To Cc Bcc Subject Date ` +
		`Message-ID Priority X-Priority References Newsgroups In-Reply-To Content-Type Reply-To)])`)
	if len(u) != 1 || !strings.Contains(u[0], "Message-ID: <m1@example.org>") || strings.Contains(u[0], `\Seen`) {
		t.Fatalf("header fetch: %q", u)
	}
	c.fullOK(`uid store 2 +Flags (\Seen)`)
	// IDLE, and the next command in the same packet as DONE.
	c.send("8 IDLE\r\n")
	if l := c.line(); !strings.HasPrefix(l, "+") {
		t.Fatalf("%q", l)
	}
	c.send("DONE\r\n9 noop\r\n")
	if _, st := c.until("8"); st != "OK IDLE terminated" {
		t.Fatalf("%q", st)
	}
	if _, st := c.until("9"); st != "OK NOOP completed" {
		t.Fatalf("%q", st)
	}
	// Saving a sent message, then moving one to the trash.
	msg := "From: one@example.com\r\nSubject: sent\r\n\r\nHi\r\n"
	c.send(`10 APPEND "Sent" (\Seen) {` + itoa(len(msg)) + "}\r\n")
	c.line()
	c.send(msg + "\r\n")
	if _, st := c.until("10"); !strings.HasPrefix(st, "OK [APPENDUID") {
		t.Fatalf("%q", st)
	}
	u = c.fullOK(`UID MOVE 1 "Trash"`)
	expectLines(t, "MOVE", u, "COPYUID", "* 1 EXPUNGE")
}

// A phone or tablet client: AUTHENTICATE PLAIN without an initial response, the new-mail probe "UID FETCH
// UIDNEXT:*", which RFC 9051 answers with the last message, and a SEARCH by UID range.
func TestQuirksMobileClient(t *testing.T) {
	srv := newTestServer(t, nil)
	srv.deliverRaw(t, "INBOX", plainMessage, dayOne, 0, nil)
	srv.deliverRaw(t, "INBOX", plainMessage, dayTwo, 0, nil)
	c, _ := greeted(t, srv)
	c.send("1 AUTHENTICATE PLAIN\r\n")
	if l := c.line(); l != "+ " {
		t.Fatalf("%q", l)
	}
	c.send(base64.StdEncoding.EncodeToString([]byte("\x00"+userOne+"\x00"+passOne)) + "\r\n")
	if _, st := c.until("1"); !strings.HasPrefix(st, "OK") {
		t.Fatalf("%q", st)
	}
	c.fullOK(`SELECT "INBOX"`)
	// UIDNEXT is 3: "3:*" is "2:3", and names UID 2. Clients that probe this way drop what they have.
	u := c.fullOK("UID FETCH 3:* (UID FLAGS)")
	if len(u) != 1 || u[0] != "* 2 FETCH (UID 2 FLAGS ())" {
		t.Fatalf("%q", u)
	}
	if u = c.fullOK("UID SEARCH UID 3:*"); len(u) != 1 || u[0] != "* SEARCH 2" {
		t.Fatalf("%q", u)
	}
	if u = c.fullOK("UID SEARCH 1:* NOT DELETED"); len(u) != 1 || u[0] != "* SEARCH 1 2" {
		t.Fatalf("%q", u)
	}
	u = c.fullOK("UID FETCH 1,2 (UID INTERNALDATE RFC822.SIZE BODY.PEEK[HEADER.FIELDS (date subject from " +
		"content-type to cc reply-to message-id references in-reply-to)])")
	if len(u) != 2 {
		t.Fatalf("%q", u)
	}
	c.fullOK(`UID STORE 1 +FLAGS.SILENT (\Deleted)`)
	if u = c.fullOK("UID EXPUNGE 1"); len(u) != 1 || u[0] != "* 1 EXPUNGE" {
		t.Fatalf("%q", u)
	}
	// ENABLE of an extension we do not offer is answered, with nothing enabled.
	if u = c.fullOK("ENABLE UTF8=ACCEPT CONDSTORE"); len(u) != 1 || u[0] != "* ENABLED" {
		t.Fatalf("%q", u)
	}
}

// A client that syncs everything in a folder it opens, including an empty one: "1:*" on an empty folder is not
// an error (a lone number is).
func TestQuirksEmptyFolder(t *testing.T) {
	srv := newTestServer(t, nil)
	c := loggedIn(t, srv)
	c.fullOK("SELECT Junk")
	for _, cmd := range []string{"FETCH 1:* (FLAGS UID)", "FETCH * FLAGS", "UID FETCH 1:* (FLAGS)", "UID SEARCH ALL",
		"SEARCH 1:*", `STORE 1:* +FLAGS (\Seen)`, "COPY 1:* Trash", "UID COPY 1:* Trash"} {
		if u := c.fullOK(cmd); len(u) != 0 && cmd != "UID SEARCH ALL" && cmd != "SEARCH 1:*" {
			t.Errorf("%s: %q", cmd, u)
		}
	}
	c.expect("FETCH 1 FLAGS", "BAD")
	c.expect("FETCH 1:2,* FLAGS", "BAD")
}

// Sequence numbers while another session expunges: no EXPUNGE is sent during FETCH, STORE or SEARCH (RFC 9051,
// 7.5.1), the numbers the client knows stay valid until it hears of the expunge, and then they move.
func TestQuirksExpungeOrdering(t *testing.T) {
	srv, c := fetchSetup(t)
	h := srv.handle(t, mailboxOne)
	if _, err := h.Expunge(h.Inbox(), []uint32{1}); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []string{"FETCH 1:* (UID)", `STORE 3 +FLAGS (\Answered)`, "SEARCH ALL", "UID FETCH 1:* (UID)"} {
		u := c.fullOK(cmd)
		for _, l := range u {
			if strings.HasSuffix(l, "EXPUNGE") {
				t.Fatalf("%s sent %q", cmd, l)
			}
		}
	}
	u := c.fullOK("FETCH 3 (UID)") // number 3 is still UID 3
	if len(u) != 1 || u[0] != "* 3 FETCH (UID 3)" {
		t.Fatalf("%q", u)
	}
	u = c.fullOK("NOOP")
	expectLines(t, "NOOP", u, "* 1 EXPUNGE")
	if u = c.fullOK("FETCH 2 (UID)"); len(u) != 1 || u[0] != "* 2 FETCH (UID 3)" {
		t.Fatalf("after the expunge: %q", u)
	}
	c.expect("FETCH 3 (UID)", "BAD")
}

// Folder names with letters outside ASCII: in modified UTF-7, as RFC 3501 says, and as plain UTF-8, as some
// clients send them. Either way the folder is named back in modified UTF-7.
func TestQuirksFolderNames(t *testing.T) {
	srv := newTestServer(t, nil)
	c := loggedIn(t, srv)
	c.fullOK(`CREATE "Entwürfe"`)
	u := c.fullOK(`LIST "" "Entw*"`)
	if len(u) != 1 || !strings.HasSuffix(u[0], `"Entw&APw-rfe"`) {
		t.Fatalf("%q", u)
	}
	c.fullOK(`SELECT "Entw&APw-rfe"`)
	c.fullOK(`STATUS "Entwürfe" (MESSAGES)`)
	c.expect(`CREATE "Entw&APw-rfe"`, "NO [ALREADYEXISTS]")
	c.fullOK("CREATE {" + itoa(len("Fächer")) + "+}\r\nFächer")
	// Refused: '&' must start a modified UTF-7 run; a control character; bytes that are not UTF-8.
	c.expect(`CREATE "a&b ü"`, "BAD")
	c.expect("CREATE \"x\u0085ü\"", "BAD")
	c.expect("CREATE \"\xff\xfe\"", "BAD")
	c.fullOK(`select inbox`) // INBOX in any case
	// The delimiter query.
	if u = c.fullOK(`LIST "" ""`); len(u) != 1 || u[0] != `* LIST (\Noselect) "/" ""` {
		t.Fatalf("%q", u)
	}
}

// Credentials as literals, as clients send passwords with quotes or backslashes in them.
func TestQuirksLiteralLogin(t *testing.T) {
	srv := newTestServer(t, nil)
	c, _ := greeted(t, srv)
	c.send("1 LOGIN {" + itoa(len(userOne)) + "}\r\n")
	if l := c.line(); !strings.HasPrefix(l, "+") {
		t.Fatalf("%q", l)
	}
	c.send(userOne + " {" + itoa(len(passOne)) + "+}\r\n" + passOne + "\r\n")
	if _, st := c.until("1"); !strings.HasPrefix(st, "OK") {
		t.Fatalf("%q", st)
	}
}

// A client that fetches bodies in pieces and closes with CLOSE, and one that reads the selected folder's STATUS.
func TestQuirksPartialFetchAndClose(t *testing.T) {
	_, c := fetchSetup(t)
	u := c.fullOK("UID FETCH 1 (UID RFC822.SIZE BODY.PEEK[]<0.20>)")
	if len(u) != 1 || !strings.Contains(u[0], "BODY[]<0> {20}") {
		t.Fatalf("%q", u)
	}
	u = c.fullOK("STATUS INBOX (MESSAGES UIDNEXT)")
	expectLines(t, "STATUS of the selected folder", u, `* STATUS "INBOX" (MESSAGES 3 UIDNEXT 4)`)
	c.fullOK(`STORE 2 +FLAGS.SILENT (\Deleted)`)
	c.fullOK("CLOSE")
	c.fullOK("EXAMINE INBOX")
	if u = c.fullOK("FETCH 1:* (UID)"); len(u) != 2 {
		t.Fatalf("CLOSE did not expunge: %q", u)
	}
}

// Pipelined commands (clients send several without waiting) are answered in order.
func TestQuirksPipelining(t *testing.T) {
	_, c := fetchSetup(t)
	c.send("p1 NOOP\r\np2 UID FETCH 1:* (FLAGS)\r\np3 UID SEARCH UNSEEN\r\np4 STATUS Sent (MESSAGES)\r\n")
	for _, tag := range []string{"p1", "p2", "p3", "p4"} {
		if _, st := c.until(tag); !strings.HasPrefix(st, "OK") {
			t.Fatalf("%s: %q", tag, st)
		}
	}
}
