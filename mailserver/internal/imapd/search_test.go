// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package imapd

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/mailtext"
)

// indexMessages puts messages of mailbox one into its word index, the newest first, until it holds n.
func (ts *testServer) indexMessages(t *testing.T, n int) {
	t.Helper()
	h := ts.handle(t, mailboxOne)
	x, err := ts.store.OpenSearch(h.Mailbox())
	if err != nil {
		t.Fatal(err)
	}
	live, all := h.LiveBlobs()
	missing, err := x.Reconcile(live, all)
	if err != nil {
		t.Fatal(err)
	}
	for _, blob := range missing[:max(0, n-len(live)+len(missing))] {
		if err := x.Index(blob); err != nil {
			t.Fatal(err)
		}
	}
}

// found runs a SEARCH and gives the sequence numbers and how many message files it opened.
func (ts *testServer) found(c *client, criteria string) (string, int64) {
	c.t.Helper()
	before := ts.store.BlobOpens()
	u := c.fullOK("SEARCH " + criteria)
	if len(u) != 1 || !strings.HasPrefix(u[0], "* SEARCH") {
		c.t.Fatalf("SEARCH %s: %q", criteria, u)
	}
	return strings.TrimPrefix(strings.TrimPrefix(u[0], "* SEARCH"), " "), ts.store.BlobOpens() - before
}

func utf8Mail(from, subject, body string) string {
	return "From: " + from + "\r\nTo: one@example.com\r\nReply-To: desk@example.com\r\nSubject: " + subject +
		"\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n" + body + "\r\n"
}

// SEARCH matches as Email/query (docs/SEARCH-INDEX.md, decision D14): from the start of a word, the words anywhere,
// quotes ask for them together. It is the same without an index, with one that is half built, and with a whole one,
// which opens only the messages that have the words of a phrase, and those a key no index answers leaves open.
func TestSearchMatching(t *testing.T) {
	ts := newTestServer(t, nil)
	for day, msg := range []string{
		utf8Mail("Ada Lovelace <ada@example.com>", "Kvartalsrapport", "The annual report on the budget: a example."),
		utf8Mail("Bo <bo@example.net>", "Lunch", "Report back: annual lunch, økologisk."),
		utf8Mail("cy@example.org", "Plan B", "東京タワー is far."),
		"From: cy@example.org\r\nSubject: Budget\r\nContent-Type: text/html\r\n\r\n<p class=\"blue\">Fish &amp; chips</p>\r\n",
	} {
		ts.deliverRaw(t, "INBOX", msg, dayOne.AddDate(0, 0, day), 0, nil)
	}
	c := loggedIn(t, ts)
	c.fullOK("SELECT INBOX")
	const tokyo = "{6+}\r\n東京"
	cases := []struct {
		criteria, want string
		opens          int64 // with every message indexed
	}{
		{"TEXT kvart", "1", 0},
		{"SUBJECT KVARTALSRAPPORT", "1", 0},
		{"SUBJECT rapport", "", 0}, // inside a word: RFC 3501 would find it, decision D14 does not
		{"TEXT ample", "", 0},
		{`TEXT "annual report"`, "1 2", 0}, // the quotes are IMAP's: two words, in any order
		{`TEXT "\"annual report\""`, "1", 2},
		{`BODY "'annual report'"`, "1", 2},
		{`TEXT "\"annual rep\""`, "", 0}, // a phrase is of whole words
		{`TEXT "annual lunch bo"`, "2", 0},
		{`BODY "annual bo"`, "", 0}, // bo is in From
		{"TEXT a", "1", 0},          // one letter is the whole word
		{"BODY {8+}\r\nØkologi", "2", 0},
		{"BODY " + tokyo, "3", 1},
		{"FROM ada@example", "1", 0},
		{`FROM "\"ada lovelace\""`, "1", 1},
		{"TO one@example.com", "1 2 3", 0},
		{"CC one", "", 0},
		{"BCC one", "", 0},
		{"BODY chips", "4", 0}, // the text of the HTML, not its tags
		{"BODY blue", "", 0},
		{`TEXT "--"`, "", 0}, // no word
		{`NOT TEXT "--"`, "1 2 3 4", 0},
		{`NOT BODY "\"annual report\""`, "2 3 4", 2},
		{`OR TEXT kvart BODY "\"annual report\""`, "1", 1}, // the index settles one of the two
		{`BODY "\"annual report\"" TEXT kvart`, "1", 1},
		{`BODY "\"annual report\"" BEFORE 4-Dec-2026`, "1", 1},
		{"TEXT desk", "", 0}, // TEXT is the subject, the addresses and the text, not every header field
		{"HEADER Reply-To esk@exam", "1 2 3", 4},
		{"HEADER Reply-To desk TEXT kvart", "1", 1}, // read only where the index leaves it open
		{`BODY ""`, "1 2 3 4", 0},
		{`TEXT ""`, "1 2 3 4", 0},
		{`TO ""`, "1 2 3", 4}, // whether there is such a field
		{"SENTSINCE 5-Dec-2026 TEXT budget", "4", 2},
	}
	for _, n := range []int{0, 2, 4} {
		ts.indexMessages(t, n)
		for _, tc := range cases {
			got, opens := ts.found(c, tc.criteria)
			if got != tc.want {
				t.Errorf("%d indexed, SEARCH %s: %q, want %q", n, tc.criteria, got, tc.want)
			}
			if n == 4 && opens != tc.opens {
				t.Errorf("SEARCH %s: %d files opened, want %d", tc.criteria, opens, tc.opens)
			}
		}
	}
	if u := c.fullOK("UID SEARCH TEXT kvart"); u[0] != "* SEARCH 1" {
		t.Errorf("%q", u)
	}
}

// A string with more words than one search may have, and one whose words start too many others, are refused as a
// limit: dropping words would find messages that do not match.
func TestSearchLimits(t *testing.T) {
	ts, c := fetchSetup(t)
	words := strings.TrimSpace(strings.Repeat("just ", mailtext.MaxQueryWords))
	if got, _ := ts.found(c, `BODY "`+words+`"`); got != "1 3" {
		t.Errorf("%q", got)
	}
	c.expect(`SEARCH BODY "`+words+` just"`, "NO [LIMIT]")
	c.expect(`SEARCH OR SEEN NOT (SUBJECT "`+words+` just")`, "NO [LIMIT]")
	c.fullOK("NOOP")
}

// A phrase is looked for in the newest messages only, when more have its words than one search reads. One that was not
// read is in no result, not in that of a NOT either.
func TestSearchPhraseLimit(t *testing.T) {
	old := maxPhraseReads
	maxPhraseReads = 3
	t.Cleanup(func() { maxPhraseReads = old })
	ts := newTestServer(t, nil)
	for i := range 6 { // the last delivered is the oldest
		ts.deliverRaw(t, "INBOX", utf8Mail("a@example.com", "x", "The annual report."), dayOne.AddDate(0, 0, -i), 0, nil)
	}
	ts.indexMessages(t, 6)
	c := loggedIn(t, ts)
	c.fullOK("SELECT INBOX")
	for criteria, want := range map[string]string{
		`BODY "\"annual report\""`:     "1 2 3",
		`NOT BODY "\"annual report\""`: "",
		`BODY "\"report annual\""`:     "",
	} {
		if got, opens := ts.found(c, criteria); got != want || opens != 3 {
			t.Errorf("SEARCH %s: %q and %d files opened, want %q and 3", criteria, got, opens, want)
		}
	}
	if !strings.Contains(ts.logs.String(), `"left_out":3`) {
		t.Error("the log does not say what was left out")
	}
}

// A SEARCH whose answer is longer than the write buffer is answered also when it comes, or its search ends, longer than
// WriteTimeout after the reply before it (#1221): the deadline is the reply's own, not the one before.
func TestSearchLongAnswerAfterAWait(t *testing.T) {
	const writeTimeout = 200 * time.Millisecond
	ts := newTestServer(t, func(c *Config) { c.WriteTimeout = writeTimeout })
	h := ts.handle(t, mailboxOne)
	inbox, _ := h.FolderByName("INBOX")
	const n = 1200 // "* SEARCH 1 2 … 1200" is about 4,900 bytes, more than the buffer
	for range n {
		if _, err := h.Append(inbox.ID, strings.NewReader("From: a@example.org\r\nSubject: test\r\n\r\nHello\r\n"), dayOne, 0, nil); err != nil {
			t.Fatal(err)
		}
	}
	c := loggedIn(t, ts)
	c.fullOK("SELECT INBOX")
	time.Sleep(2 * writeTimeout)
	u := c.ok("SEARCH ALL")
	if len(u) != 1 || len(strings.Fields(u[0])) != n+2 {
		t.Fatalf("%d lines, %.100q", len(u), u)
	}
	c.fullOK("NOOP")
}

// Only the selected folder is searched, also when the index holds the same words of another.
func TestSearchStaysInTheFolder(t *testing.T) {
	ts := newTestServer(t, nil)
	ts.deliverRaw(t, "Archive", utf8Mail("a@example.com", "Budget", "x"), dayOne, 0, nil)
	ts.deliverRaw(t, "INBOX", utf8Mail("a@example.com", "Lunch", "x"), dayOne, 0, nil)
	ts.indexMessages(t, 2)
	c := loggedIn(t, ts)
	c.fullOK("SELECT INBOX")
	if got, _ := ts.found(c, "SUBJECT budget"); got != "" {
		t.Errorf("%q", got)
	}
	c.fullOK("EXAMINE Archive")
	if got, _ := ts.found(c, "SUBJECT budget"); got != "1" {
		t.Errorf("%q", got)
	}
}

// Random combinations of keys find the same without an index, with half of the messages indexed and with all.
func TestSearchIsTheSameWhileTheIndexIsBuilt(t *testing.T) {
	rnd := rand.New(rand.NewSource(988))
	words := []string{"annual", "annually", "report", "reports", "budget", "lunch", "ada", "bo"}
	pick := func() string { return words[rnd.Intn(len(words))] }
	ts := newTestServer(t, nil)
	const messages = 24
	for i := range messages {
		ts.deliverRaw(t, "INBOX", utf8Mail(pick()+"@example.com", pick()+" "+pick(), pick()+" "+pick()+" "+pick()+"."), dayOne.Add(time.Duration(i%7)*24*time.Hour), 0, nil)
	}
	var key func(depth int) string
	key = func(depth int) string {
		n := 9
		if depth == 0 {
			n = 6
		}
		switch rnd.Intn(n) {
		case 0:
			return "TEXT " + pick()[:2]
		case 1:
			return `BODY "\"` + pick() + " " + pick() + `\""`
		case 2:
			return `SUBJECT "` + pick() + " " + pick() + `"`
		case 3:
			return "FROM " + pick()
		case 4:
			return fmt.Sprintf("SINCE %d-Dec-2026", 3+rnd.Intn(7))
		case 5:
			return "HEADER Subject " + pick()[1:]
		case 6:
			return "NOT " + key(depth-1)
		case 7:
			return "OR " + key(depth-1) + " " + key(depth-1)
		}
		return "(" + key(depth-1) + " " + key(depth-1) + ")"
	}
	var programs []string
	for range 200 {
		programs = append(programs, key(3))
	}
	c := loggedIn(t, ts)
	c.fullOK("SELECT INBOX")
	want := map[string]string{}
	some := 0
	for _, n := range []int{0, messages / 2, messages} {
		ts.indexMessages(t, n)
		for _, p := range programs {
			got, _ := ts.found(c, p)
			if n == 0 {
				want[p] = got
				if got != "" && strings.Count(got, " ") < messages-1 {
					some++
				}
			} else if got != want[p] {
				t.Errorf("%d indexed, SEARCH %s: %q, want %q", n, p, got, want[p])
			}
		}
	}
	if some < 50 {
		t.Errorf("only %d of the searches found some of the messages", some)
	}
}
