// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jmapd

import (
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Subscription/archive (#1306, slice S4): a sender's mail to Archive, and back. The rule for the mail still to come is
// the rules' own (delivery's TestRuleArchivesASender).

func (ts *testServer) archive(t *testing.T, mb store.Mailbox, extra string) map[string]any {
	t.Helper()
	return args(t, ts.subscriptions(t, `["Subscription/archive",{"accountId":"`+acct(mb)+`"`+extra+`},"a"]`), 0, "Subscription/archive")
}

func countIn(t *testing.T, h *store.Handle, folder string) int {
	t.Helper()
	msgs, err := h.Messages(folder)
	if err != nil {
		t.Fatal(err)
	}
	return len(msgs)
}

// The sender's mail in the Inbox and the person's own folders goes to Archive, by the From address exactly and
// without case; Junk, Trash, Sent and Drafts are left alone, and so is everyone else's mail. Undo puts each message
// back where it came from, the Inbox when that folder is gone, and leaves one the person moved since where it is.
// The log names no address.
func TestSubscriptionArchiveAndUndo(t *testing.T) {
	ts := newTestServer(t, nil)
	_, _, h, folders := senderSetup(t, ts)
	work, err := h.CreateFolder("Newsletters")
	if err != nil {
		t.Fatal(err)
	}
	if folders["archive"] == "" || folders["sent"] == "" || folders["drafts"] == "" {
		t.Fatalf("%v", folders)
	}
	inbox, archive := folders["inbox"], folders["archive"]
	appendFrom(t, h, inbox, `"Shop" <Shop@Example.com>`)
	appendFrom(t, h, inbox, `shop@example.com`, "$important")
	appendFrom(t, h, work.ID, `shop@example.com`)
	appendFrom(t, h, inbox, `shop@mail.example.com`)              // another address
	appendFrom(t, h, inbox, `"shop@example.com" <x@example.org>`) // the name is not the address
	for _, role := range []string{"junk", "trash", "sent", "drafts"} {
		appendFrom(t, h, folders[role], `shop@example.com`)
	}

	if c := ts.archive(t, mbOne, `,"sender":"SHOP@example.com","onlyCount":true`); c["found"] != float64(3) || c["undoable"] != float64(0) ||
		c["sender"] != "shop@example.com" || c["archiveMailboxId"] != mailboxID(archive) || c["rulesApply"] != true {
		t.Fatalf("count: %v", c)
	}
	if countIn(t, h, archive) != 0 {
		t.Fatal("onlyCount moved mail")
	}

	a := ts.archive(t, mbOne, `,"sender":"shop@example.com"`)
	if a["archived"] != float64(3) || a["failed"] != float64(0) || a["more"] != false || a["undoable"] != float64(3) {
		t.Fatalf("archive: %v", a)
	}
	if countIn(t, h, archive) != 3 || countIn(t, h, inbox) != 2 || countIn(t, h, work.ID) != 0 {
		t.Fatalf("archive %d, inbox %d, newsletters %d", countIn(t, h, archive), countIn(t, h, inbox), countIn(t, h, work.ID))
	}
	for _, role := range []string{"junk", "trash", "sent", "drafts"} {
		if countIn(t, h, folders[role]) != 1 {
			t.Fatalf("%s changed", role)
		}
	}
	if again := ts.archive(t, mbOne, `,"sender":"shop@example.com"`); again["archived"] != float64(0) || again["undoable"] != float64(3) {
		t.Fatalf("again: %v", again)
	}

	u := ts.archive(t, mbOne, `,"sender":"shop@example.com","undo":true`)
	if u["restored"] != float64(3) || u["notRestored"] != float64(0) || u["undoable"] != float64(0) || u["more"] != false {
		t.Fatalf("undo: %v", u)
	}
	if countIn(t, h, archive) != 0 || countIn(t, h, inbox) != 4 || countIn(t, h, work.ID) != 1 {
		t.Fatalf("after the undo: archive %d, inbox %d, newsletters %d", countIn(t, h, archive), countIn(t, h, inbox), countIn(t, h, work.ID))
	}
	marked := 0
	msgs, _ := h.Messages(inbox)
	for _, m := range msgs {
		if hasKeyword(m, "$important") {
			marked++
		}
	}
	if marked != 1 {
		t.Fatalf("the keywords did not come back: %d marked", marked)
	}
	if u := ts.archive(t, mbOne, `,"sender":"shop@example.com","undo":true`); u["restored"] != float64(0) {
		t.Fatalf("a second undo: %v", u)
	}

	// archived again; the person takes one out of Archive, and the folder one came from is removed
	ts.archive(t, mbOne, `,"sender":"shop@example.com"`)
	if err := h.DeleteEmptyFolder(work.ID); err != nil {
		t.Fatal(err)
	}
	msgs, _ = h.Messages(archive)
	if _, err := h.Move(archive, msgs[0].UID, folders["trash"]); err != nil {
		t.Fatal(err)
	}
	u = ts.archive(t, mbOne, `,"sender":"shop@example.com","undo":true`)
	if u["restored"] != float64(2) || u["notRestored"] != float64(1) || u["undoable"] != float64(0) {
		t.Fatalf("undo: %v", u)
	}
	if countIn(t, h, archive) != 0 || countIn(t, h, folders["trash"]) != 2 {
		t.Fatalf("archive %d, trash %d", countIn(t, h, archive), countIn(t, h, folders["trash"]))
	}

	logs := ts.logs.String()
	if !strings.Contains(logs, `"msg":"jmap subscription archive"`) || strings.Contains(strings.ToLower(logs), "shop@") {
		t.Fatalf("%s", logs)
	}
}

// A call moves at most maxArchiveMoves and says there is more; an undo takes the newest moves first.
func TestSubscriptionArchivePages(t *testing.T) {
	old := maxArchiveMoves
	maxArchiveMoves = 2
	t.Cleanup(func() { maxArchiveMoves = old })
	ts := newTestServer(t, nil)
	_, _, h, folders := senderSetup(t, ts)
	for range 3 {
		appendFrom(t, h, folders["inbox"], `shop@example.com`)
	}
	if a := ts.archive(t, mbOne, `,"sender":"shop@example.com"`); a["archived"] != float64(2) || a["more"] != true {
		t.Fatalf("%v", a)
	}
	if a := ts.archive(t, mbOne, `,"sender":"shop@example.com"`); a["archived"] != float64(1) || a["more"] != false || a["undoable"] != float64(3) {
		t.Fatalf("%v", a)
	}
	if u := ts.archive(t, mbOne, `,"sender":"shop@example.com","undo":true`); u["restored"] != float64(2) || u["more"] != true || u["undoable"] != float64(1) {
		t.Fatalf("%v", u)
	}
	if u := ts.archive(t, mbOne, `,"sender":"shop@example.com","undo":true`); u["restored"] != float64(1) || u["more"] != false || u["undoable"] != float64(0) {
		t.Fatalf("%v", u)
	}
	if countIn(t, h, folders["inbox"]) != 3 {
		t.Fatal("not all back")
	}
}

// The arguments that are refused, an account without Archive, and the accounts: a linked account's mail is moved
// but its rules do not apply; a shared account is not one of these.
func TestSubscriptionArchiveRefuses(t *testing.T) {
	ts, _ := newSharingServer(t)
	ts.handle(t, mbTeam)
	for _, extra := range []string{``, `,"sender":"not an address"`, `,"sender":"a\"b@example.com"`, `,"sender":"shop@example.com","onlyCount":true,"undo":true`} {
		if got := errType(t, ts.subscriptions(t, `["Subscription/archive",{"accountId":"`+acct(mbOne)+`"`+extra+`},"a"]`), 0); got != "invalidArguments" {
			t.Errorf("%s: %s", extra, got)
		}
	}
	if got := errType(t, ts.subscriptions(t, `["Subscription/archive",{"accountId":"`+acct(mbTeam)+`","sender":"shop@example.com"},"a"]`), 0); got != "accountNotSupportedByMethod" {
		t.Errorf("shared: %s", got)
	}

	ts.SetLinkedMail(fakeLinkedMail{mbOne: {{ID: linkedLnk, Store: mbLinked, Address: linkedAddr, Name: "A Person", Active: true}}})
	linked := ts.handle(t, mbLinked)
	put(t, linked, linked.Inbox(), listed("deals@example.com", "x", ""), time.Now().Add(-time.Hour), 0)
	if a := ts.archive(t, mbLinked, `,"sender":"deals@example.com"`); a["archived"] != float64(1) || a["rulesApply"] != false {
		t.Fatalf("linked: %v", a)
	}

	h := ts.handle(t, mbOne)
	for _, f := range h.Folders() {
		if f.Role == "archive" {
			if err := h.DeleteFolder(f.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	if got := errType(t, ts.subscriptions(t, `["Subscription/archive",{"accountId":"`+acct(mbOne)+`","sender":"shop@example.com"},"a"]`), 0); got != "noArchive" {
		t.Errorf("no Archive: %s", got)
	}
}
