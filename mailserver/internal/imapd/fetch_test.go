package imapd

import (
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

const innerMessage = "From: c@example.net\r\n" +
	"Subject: inner\r\n" +
	"\r\n" +
	"Inner body\r\n"

const mixedMessage = "From: \"Ann Example\" <ann@example.org>\r\n" +
	"To: one@example.com, Team: a@example.net, b@example.net;\r\n" +
	"Subject: =?UTF-8?Q?Gr=C3=BC=C3=9Fe?= and hello\r\n" +
	"Date: Fri, 04 Dec 2026 10:00:00 +0100\r\n" +
	"Message-ID: <m1@example.org>\r\n" +
	"MIME-Version: 1.0\r\n" +
	"Content-Type: multipart/mixed; boundary=\"b1\"\r\n" +
	"\r\n" +
	"--b1\r\n" +
	"Content-Type: text/plain; charset=utf-8\r\n" +
	"Content-Transfer-Encoding: quoted-printable\r\n" +
	"\r\n" +
	"Hello caf=C3=A9 world\r\n" +
	"--b1\r\n" +
	"Content-Type: message/rfc822\r\n" +
	"Content-Disposition: attachment; filename=\"fwd.eml\"\r\n" +
	"\r\n" +
	innerMessage +
	"--b1--\r\n"

const plainMessage = "From: b@example.net\r\n" +
	"To: one@example.com\r\n" +
	"Subject: plain\r\n" +
	"Date: Thu, 03 Dec 2026 09:00:00 +0000\r\n" +
	"\r\n" +
	"Just text.\r\n"

var (
	dayOne = time.Date(2026, 12, 3, 23, 30, 0, 0, time.UTC)
	dayTwo = time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)
)

// fetchSetup: INBOX with the plain message (UID 1, \Seen), the multipart one (UID 2) and the plain one again
// (UID 3, \Flagged and $Label1); one@ logged in with INBOX selected.
func fetchSetup(t *testing.T) (*testServer, *client) {
	t.Helper()
	srv := newTestServer(t, nil)
	srv.deliverRaw(t, "INBOX", plainMessage, dayOne, store.FlagSeen, nil)
	srv.deliverRaw(t, "INBOX", mixedMessage, dayTwo, 0, nil)
	srv.deliverRaw(t, "INBOX", plainMessage, dayTwo, store.FlagFlagged, []string{"$Label1"})
	c := loggedIn(t, srv)
	c.fullOK("SELECT INBOX")
	return srv, c
}

func TestFetchAttributes(t *testing.T) {
	_, c := fetchSetup(t)
	u := c.fullOK("FETCH 1:* (UID FLAGS RFC822.SIZE INTERNALDATE)")
	want := []string{
		`* 1 FETCH (UID 1 FLAGS (\Seen) RFC822.SIZE ` + itoa(len(plainMessage)) + ` INTERNALDATE " 3-Dec-2026 23:30:00 +0000")`,
		`* 2 FETCH (UID 2 FLAGS () RFC822.SIZE ` + itoa(len(mixedMessage)) + ` INTERNALDATE " 4-Dec-2026 08:00:00 +0000")`,
		`* 3 FETCH (UID 3 FLAGS (\Flagged $Label1) RFC822.SIZE ` + itoa(len(plainMessage)) + ` INTERNALDATE " 4-Dec-2026 08:00:00 +0000")`,
	}
	if strings.Join(u, "\n") != strings.Join(want, "\n") {
		t.Fatalf("got\n%s", strings.Join(u, "\n"))
	}
	if u = c.fullOK("FETCH 2 FAST"); len(u) != 1 || !strings.HasPrefix(u[0], "* 2 FETCH (FLAGS () INTERNALDATE ") {
		t.Fatalf("%q", u)
	}

	u = c.fullOK("FETCH 2 ENVELOPE")
	wantEnv := `* 2 FETCH (ENVELOPE ("Fri, 04 Dec 2026 10:00:00 +0100" "=?UTF-8?Q?Gr=C3=BC=C3=9Fe?= and hello" ` +
		`(("Ann Example" NIL "ann" "example.org")) (("Ann Example" NIL "ann" "example.org")) (("Ann Example" NIL "ann" "example.org")) ` +
		`((NIL NIL "one" "example.com")(NIL NIL "Team" NIL)(NIL NIL "a" "example.net")(NIL NIL "b" "example.net")(NIL NIL NIL NIL)) ` +
		`NIL NIL NIL "<m1@example.org>"))`
	if len(u) != 1 || u[0] != wantEnv {
		t.Fatalf("ENVELOPE\n got %s\nwant %s", u[0], wantEnv)
	}

	u = c.fullOK("FETCH 2 BODYSTRUCTURE")
	for _, part := range []string{
		`("text" "plain" ("charset" "utf-8") NIL NIL "QUOTED-PRINTABLE" `,
		// The attached message's size leaves out the CRLF that belongs to the next boundary.
		`("message" "rfc822" NIL NIL NIL "7BIT" ` + itoa(len(innerMessage)-2) + ` (NIL "inner" ((NIL NIL "c" "example.net"))`,
		`("text" "plain" ("charset" "us-ascii") NIL NIL "7BIT" 10 1 NIL NIL NIL NIL) 4 NIL ("attachment" ("filename" "fwd.eml")) NIL NIL)`,
		` "mixed" ("boundary" "b1") NIL NIL NIL))`,
	} {
		if len(u) != 1 || !strings.Contains(u[0], part) {
			t.Errorf("BODYSTRUCTURE lacks %s:\n%s", part, u[0])
		}
	}
	if err := checkSyntax(u[0]); err != nil {
		t.Fatalf("%v: %s", err, u[0])
	}
	u = c.fullOK("FETCH 2 BODY")
	if !strings.HasSuffix(u[0], ` "mixed"))`) || strings.Contains(u[0], "boundary") {
		t.Fatalf("BODY without extension data: %s", u[0])
	}
	u = c.fullOK("FETCH 1 FULL")
	if !strings.Contains(u[0], `BODY ("text" "plain" ("charset" "us-ascii") NIL NIL "7BIT" 12 1))`) {
		t.Fatalf("%s", u[0])
	}
}

func TestFetchSections(t *testing.T) {
	_, c := fetchSetup(t)
	lit := func(s string) string { return "{" + itoa(len(s)) + "}\r\n" + s }
	headerEnd := strings.Index(mixedMessage, "\r\n\r\n") + 4
	for _, tc := range []struct{ fetch, want string }{
		{"BODY.PEEK[]", "BODY[] " + lit(mixedMessage)},
		{"BODY.PEEK[HEADER]", "BODY[HEADER] " + lit(mixedMessage[:headerEnd])},
		{"BODY.PEEK[TEXT]", "BODY[TEXT] " + lit(mixedMessage[headerEnd:])},
		{"BODY.PEEK[1]", "BODY[1] " + lit("Hello caf=C3=A9 world")},
		{"BODY.PEEK[1.MIME]", "BODY[1.MIME] " + lit("Content-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n")},
		{"BODY.PEEK[2]", "BODY[2] " + lit(strings.TrimSuffix(innerMessage, "\r\n"))},
		{"BODY.PEEK[2.HEADER]", "BODY[2.HEADER] " + lit("From: c@example.net\r\nSubject: inner\r\n\r\n")},
		{"BODY.PEEK[2.TEXT]", "BODY[2.TEXT] " + lit("Inner body")},
		{"BODY.PEEK[2.1]", "BODY[2.1] " + lit("Inner body")},
		{"BODY.PEEK[HEADER.FIELDS (Subject message-id)]", "BODY[HEADER.FIELDS (Subject message-id)] " +
			lit("Subject: =?UTF-8?Q?Gr=C3=BC=C3=9Fe?= and hello\r\nMessage-ID: <m1@example.org>\r\n\r\n")},
		{"BODY.PEEK[2.HEADER.FIELDS.NOT (FROM)]", "BODY[2.HEADER.FIELDS.NOT (FROM)] " + lit("Subject: inner\r\n\r\n")},
		{"BODY.PEEK[]<0.4>", "BODY[]<0> " + lit("From")},
		{"BODY.PEEK[TEXT]<6.4>", "BODY[TEXT]<6> " + lit(mixedMessage[headerEnd+6:headerEnd+10])},
		{"BODY.PEEK[]<99999.4>", `BODY[]<99999> ""`},
		{"BODY.PEEK[5]", `BODY[5] ""`},
		{"BODY.PEEK[1.2]", `BODY[1.2] ""`},
		{"BODY.PEEK[1.TEXT]", `BODY[1.TEXT] ""`},
		{"RFC822.HEADER", "RFC822.HEADER " + lit(mixedMessage[:headerEnd])},
	} {
		u := c.fullOK("FETCH 2 " + tc.fetch)
		want := "* 2 FETCH (" + tc.want + ")"
		if len(u) != 1 || u[0] != want {
			t.Errorf("%s:\n got %q\nwant %q", tc.fetch, u, want)
		}
	}
	// Nothing above was BODY[] without PEEK: the message is still unseen.
	if u := c.fullOK("FETCH 2 FLAGS"); u[0] != "* 2 FETCH (FLAGS ())" {
		t.Fatalf("%q", u)
	}
	for _, bad := range []string{
		"FETCH 4 FLAGS", "FETCH 0 FLAGS", "FETCH 1 BINARY[]", "FETCH 1 (FLAGS", "FETCH 1 BODY[0]", "FETCH 1 BODY[1.]",
		"FETCH 1 BODY[1HEADER]", "FETCH 1 BODY[MIME]", "FETCH 1 BODY[HEADER.FIELDS ()]", "FETCH 1 BODY[]<1.0>",
		"FETCH 1 BODY[TEXT", "FETCH 1:x FLAGS", "FETCH 1 FLAGS extra",
	} {
		if _, st := c.full(bad); !strings.HasPrefix(st, "BAD") {
			t.Errorf("%s: %q", bad, st)
		}
	}
}

func TestFetchSetsSeen(t *testing.T) {
	srv, c := fetchSetup(t)
	u := c.fullOK("FETCH 2 (BODY[1])")
	if len(u) != 1 || u[0] != "* 2 FETCH (BODY[1] {21}\r\nHello caf=C3=A9 world FLAGS (\\Seen))" {
		t.Fatalf("%q", u)
	}
	u = c.fullOK("FETCH 3 (FLAGS RFC822.TEXT)")
	if !strings.HasPrefix(u[0], `* 3 FETCH (FLAGS (\Seen \Flagged $Label1) RFC822.TEXT {12}`) {
		t.Fatalf("FLAGS shows the new \\Seen: %q", u)
	}
	// In EXAMINE nothing changes.
	srv.deliverRaw(t, "INBOX", plainMessage, dayTwo, 0, nil)
	c.fullOK("EXAMINE INBOX")
	if u = c.fullOK("FETCH 4 (BODY[] FLAGS)"); !strings.HasSuffix(u[0], "FLAGS ())") {
		t.Fatalf("%q", u)
	}
	h := srv.handle(t, mailboxOne)
	msgs, _ := h.Messages(h.Inbox())
	if msgs[3].Flags != 0 {
		t.Fatal("EXAMINE set a flag")
	}
}

func TestUIDFetch(t *testing.T) {
	srv, c := fetchSetup(t)
	u := c.fullOK("UID FETCH 2:* FLAGS")
	if len(u) != 2 || u[0] != "* 2 FETCH (UID 2 FLAGS ())" || u[1] != `* 3 FETCH (UID 3 FLAGS (\Flagged $Label1))` {
		t.Fatalf("%q", u)
	}
	if u = c.fullOK("UID FETCH 99 FLAGS"); len(u) != 0 {
		t.Fatalf("a UID not there: %q", u)
	}
	// "*" is the highest UID; 99:* still names it.
	if u = c.fullOK("UID FETCH 99:* (UID)"); len(u) != 1 || u[0] != "* 3 FETCH (UID 3)" {
		t.Fatalf("%q", u)
	}
	// A message the client has not heard of yet is not fetched, by UID or number.
	srv.deliverRaw(t, "INBOX", plainMessage, dayTwo, 0, nil)
	if u = c.fullOK("UID FETCH 4 FLAGS"); len(u) != 0 {
		t.Fatalf("%q", u)
	}
	c.expect("FETCH 4 FLAGS", "BAD")
	c.ok("NOOP")
	if u = c.fullOK("FETCH 4 UID"); len(u) != 1 || u[0] != "* 4 FETCH (UID 4)" {
		t.Fatalf("%q", u)
	}
	// One expunged by another session meanwhile is skipped.
	h := srv.handle(t, mailboxOne)
	if _, err := h.Expunge(h.Inbox(), []uint32{2}); err != nil {
		t.Fatal(err)
	}
	if u = c.fullOK("FETCH 1:4 UID"); len(u) != 3 {
		t.Fatalf("%q", u)
	}
}

func TestFetchNeedsASelectedFolder(t *testing.T) {
	srv := newTestServer(t, nil)
	c := loggedIn(t, srv)
	for _, cmd := range []string{"FETCH 1 FLAGS", "UID FETCH 1 FLAGS", "STORE 1 FLAGS ()", "SEARCH ALL", "UID SEARCH ALL"} {
		c.expect(cmd, "BAD")
	}
	c.ok("SELECT INBOX")
	c.expect("FETCH 1 FLAGS", "BAD") // the folder is empty
	if u := c.fullOK("UID FETCH 1:* FLAGS"); len(u) != 0 {
		t.Fatalf("%q", u)
	}
	if u := c.fullOK("SEARCH ALL"); len(u) != 1 || u[0] != "* SEARCH" {
		t.Fatalf("%q", u)
	}
}

func TestStore(t *testing.T) {
	srv, c := fetchSetup(t)
	u := c.fullOK(`STORE 2 +FLAGS (\Flagged $Todo)`)
	if len(u) != 3 || u[0] != `* 2 FETCH (FLAGS (\Flagged $Todo))` || !strings.HasPrefix(u[1], `* FLAGS (\Answered \Flagged \Deleted \Seen \Draft `) ||
		!strings.Contains(u[1], "$Todo") || !strings.HasPrefix(u[2], "* OK [PERMANENTFLAGS (") {
		t.Fatalf("%q", u)
	}
	// The keyword keeps the folder's spelling, whatever the case sent.
	if u = c.fullOK(`STORE 1 +FLAGS ($label1)`); len(u) != 1 || u[0] != `* 1 FETCH (FLAGS (\Seen $Label1))` {
		t.Fatalf("%q", u)
	}
	if u = c.fullOK(`STORE 1 -FLAGS.SILENT ($LABEL1 \Seen)`); len(u) != 0 {
		t.Fatalf("SILENT: %q", u)
	}
	// Replacing the flags drops $Todo, the folder's last use of it: FLAGS says so.
	if u = c.fullOK(`STORE 1:2 FLAGS \Answered \Draft`); len(u) != 4 || u[1] != `* 2 FETCH (FLAGS (\Answered \Draft))` || strings.Contains(u[2], "$Todo") {
		t.Fatalf("%q", u)
	}
	if u = c.fullOK(`UID STORE 3 +FLAGS (\Deleted)`); len(u) != 1 || u[0] != `* 3 FETCH (UID 3 FLAGS (\Flagged \Deleted $Label1))` {
		t.Fatalf("%q", u)
	}
	c.fullOK(`STORE 3 FLAGS ()`)
	h := srv.handle(t, mailboxOne)
	msgs, _ := h.Messages(h.Inbox())
	if msgs[0].Flags != store.FlagAnswered|store.FlagDraft || len(msgs[0].Keywords) != 0 || msgs[2].Flags != 0 || len(msgs[2].Keywords) != 0 {
		t.Fatalf("the store holds %+v", msgs)
	}
	for _, bad := range []string{`STORE 1 +FLAGS (\Recent)`, `STORE 1 +FLAGS (\*)`, `STORE 1 +FLAGS (\Bogus)`, `STORE 1 FLAGZ (\Seen)`,
		`STORE 1 +FLAGS (` + strings.Repeat("k", 65) + `)`, `STORE 9 +FLAGS (\Seen)`, `STORE 1 +FLAGS (\Seen`} {
		if _, st := c.full(bad); !strings.HasPrefix(st, "BAD") {
			t.Errorf("%s: %q", bad, st)
		}
	}
	c.fullOK("EXAMINE INBOX")
	c.expect(`STORE 1 +FLAGS (\Seen)`, "NO")
}

func TestStoreKeywordLimits(t *testing.T) {
	_, c := fetchSetup(t)
	var kws []string
	for i := 0; i < store.MaxKeywordsPerMessage+1; i++ {
		kws = append(kws, "k"+itoa(i))
	}
	c.expect("STORE 1 +FLAGS ("+strings.Join(kws, " ")+")", "BAD")
	c.fullOK("STORE 1 +FLAGS (" + strings.Join(kws[:store.MaxKeywordsPerMessage-1], " ") + ")")
	c.expect("STORE 1 +FLAGS (one-more extra)", "NO [LIMIT]")
}

func TestSearch(t *testing.T) {
	_, c := fetchSetup(t)
	for _, tc := range []struct{ criteria, want string }{
		{"ALL", "1 2 3"},
		{"SEEN", "1"},
		{"UNSEEN", "2 3"},
		{"FLAGGED", "3"},
		{"KEYWORD $label1", "3"},
		{"UNKEYWORD $Label1", "1 2"},
		{"NEW", ""},
		{"OLD", "1 2 3"},
		{"LARGER 300", "2"},
		{"SMALLER 300", "1 3"},
		{"2:*", "2 3"},
		{"UID 1,3", "1 3"},
		{"NOT SEEN", "2 3"},
		{"OR SEEN FLAGGED", "1 3"},
		{"(UNSEEN UNFLAGGED)", "2"},
		{"FROM ann", "2"},
		{"FROM EXAMPLE.NET", "1 3"},
		{"TO one@example.com", "1 2 3"},
		// 8-bit text comes as a literal (RFC 3501: quoted strings are 7-bit).
		{"SUBJECT {7+}\r\ngrüße", "2"},
		{`SUBJECT "and hello"`, "2"},
		{"SUBJECT plain", "1 3"},
		{"HEADER Message-ID m1@", "2"},
		{`HEADER Message-ID ""`, "2"},
		{"BODY {5+}\r\ncafé", "2"},
		{`SUBJECT "grüße"`, "2"}, // UTF-8 in a quoted string is taken, as some clients send it so
		{"BODY inner", "2"},
		{"BODY just", "1 3"},
		{"TEXT ann@example.org", "2"},
		{"TEXT nowhere", ""},
		{"SINCE 4-Dec-2026", "2 3"},
		{"BEFORE 4-Dec-2026", "1"},
		{`ON "3-Dec-2026"`, "1"},
		{"SENTON 4-Dec-2026", "2"},
		{"SENTBEFORE 4-Dec-2026", "1 3"},
		{"SENTSINCE 1-Jan-2027", ""},
		{"CHARSET UTF-8 SUBJECT {7+}\r\ngrüße", "2"},
	} {
		if tc.want == "BAD" {
			if _, st := c.full("SEARCH " + tc.criteria); !strings.HasPrefix(st, "BAD") {
				t.Errorf("SEARCH %s: %q", tc.criteria, st)
			}
			continue
		}
		u := c.fullOK("SEARCH " + tc.criteria)
		want := "* SEARCH"
		if tc.want != "" {
			want += " " + tc.want
		}
		if len(u) != 1 || u[0] != want {
			t.Errorf("SEARCH %s: %q, want %q", tc.criteria, u, want)
		}
	}
	if u := c.fullOK("UID SEARCH UNSEEN"); u[0] != "* SEARCH 2 3" {
		t.Fatalf("%q", u)
	}
	c.expect("SEARCH CHARSET KOI8-R ALL", "NO [BADCHARSET")
	for _, bad := range []string{"SEARCH", "SEARCH BOGUS", "SEARCH FROM", "SEARCH SINCE 31-Foo-2026", "SEARCH (SEEN", "SEARCH OR SEEN",
		"SEARCH LARGER x", "SEARCH " + strings.Repeat("NOT ", 40) + "ALL", "SEARCH HEADER \"\" x"} {
		if _, st := c.full(bad); !strings.HasPrefix(st, "BAD") {
			t.Errorf("%s: %q", bad, st)
		}
	}
}

// Another mailbox's messages are never reached by a sequence number or a UID.
func TestFetchStaysInTheMailbox(t *testing.T) {
	srv, _ := fetchSetup(t)
	two, _ := greeted(t, srv)
	two.ok("LOGIN " + userTwo + " " + passTwo)
	two.fullOK("SELECT INBOX")
	if u := two.fullOK("UID FETCH 1:* (FLAGS BODY.PEEK[])"); len(u) != 0 {
		t.Fatalf("%q", u)
	}
	two.expect("FETCH 1 FLAGS", "BAD")
	if u := two.fullOK("SEARCH ALL"); u[0] != "* SEARCH" {
		t.Fatalf("%q", u)
	}
}
