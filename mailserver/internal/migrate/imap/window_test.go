// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package imap

import (
	"bytes"
	"context"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/migrate"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// A linked account's window (#1032): only the mail received since its first day is listed, a listing keeps the window
// it began with as the days go by, and a window made wider lists the folder from its start again, storing nothing
// twice. IDLE wakes on new mail in the INBOX.

func TestTheWindowListsRecentMailAndAWiderOneListsAgain(t *testing.T) {
	srv := newServer(t, srcHost)
	now := time.Now().UTC()
	srv.add(t, "Inbox", "this week", 0, now.Add(-72*time.Hour))
	srv.add(t, "Inbox", "last year", 0, now.AddDate(-1, -1, 0))
	srv.add(t, "Inbox", "long ago", 0, now.AddDate(-5, 0, 0))

	tg := newTarget(t)
	o := srv.options()
	o.Since = now.AddDate(0, -12, 0)
	if _, err := tg.run(t, account(), o); err != nil {
		t.Fatal(err)
	}
	if got := tg.folder(t, "Inbox"); !mapsEqual(got, map[string]store.Flag{"this week": 0}) {
		t.Errorf("within 12 months: %v", got)
	}
	// a day later the window starts a day later; the listing keeps its own, and new mail comes in
	srv.add(t, "Inbox", "today", 0, now)
	o.Since = o.Since.Add(24 * time.Hour)
	if _, err := tg.run(t, account(), o); err != nil {
		t.Fatal(err)
	}
	if got := tg.folder(t, "Inbox"); !mapsEqual(got, map[string]store.Flag{"this week": 0, "today": 0}) {
		t.Errorf("the next day: %v", got)
	}
	// 24 months: the folder is listed again, and what is held is not stored twice
	o.Since = now.AddDate(-2, 0, 0)
	if _, err := tg.run(t, account(), o); err != nil {
		t.Fatal(err)
	}
	if got := tg.folder(t, "Inbox"); !mapsEqual(got, map[string]store.Flag{"this week": 0, "today": 0, "last year": 0}) {
		t.Errorf("within 24 months: %v", got)
	}
	// all of it
	o.Since = time.Time{}
	if _, err := tg.run(t, account(), o); err != nil {
		t.Fatal(err)
	}
	if got := len(tg.folder(t, "Inbox")); got != 4 {
		t.Errorf("all of the mail: %d messages, want 4", got)
	}
}

func TestListCursors(t *testing.T) {
	day1 := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		cur      string
		validity uint32
		last     uint32
		since    time.Time
		ok       bool
	}{
		{"7:42", 7, 42, time.Time{}, true},
		{"7:42:20260102", 7, 42, day1, true},
		{"7:42:2026-01-02", 0, 0, time.Time{}, false},
		{"7:42:20261302", 0, 0, time.Time{}, false},
		{"0:42:20260102", 0, 0, time.Time{}, false},
		{"", 0, 0, time.Time{}, false},
	} {
		v, l, s, ok := parseListCursor(c.cur)
		if ok != c.ok || ok && (v != c.validity || l != c.last || !s.Equal(c.since)) {
			t.Errorf("%q: %d %d %v %v", c.cur, v, l, s, ok)
		}
		if ok && listCursor(v, l, s) != c.cur {
			t.Errorf("%q written back as %q", c.cur, listCursor(v, l, s))
		}
	}
	if !wider(time.Time{}, day1) || !wider(day1.Add(-time.Hour), day1) || wider(day1, day1) || wider(day1.Add(time.Hour), day1) || wider(day1, time.Time{}) {
		t.Error("wider")
	}
}

func TestAGmailServersMessageIDsAreTheKeysAndAllMailIsLeftOut(t *testing.T) {
	var mu sync.Mutex
	var searches []string
	o := scripted(t, func(tag, cmd string, w io.Writer, _ *bytes.Buffer) bool {
		mu.Lock()
		defer mu.Unlock()
		up := strings.ToUpper(cmd)
		say := func(lines ...string) {
			for _, l := range lines {
				_, _ = io.WriteString(w, l+"\r\n")
			}
		}
		const caps = "IMAP4rev1 X-GM-EXT-1 IDLE"
		switch {
		case up == "CAPABILITY":
			say("* CAPABILITY "+caps, tag+" OK done")
		case strings.HasPrefix(up, "LOGIN "):
			say(tag + " OK [CAPABILITY " + caps + "] in")
		case up == `LIST "" "*"`:
			say(`* LIST (\HasNoChildren) "/" "INBOX"`, `* LIST (\HasChildren \Noselect) "/" "[Gmail]"`,
				`* LIST (\All \HasNoChildren) "/" "[Gmail]/All Mail"`, `* LIST (\HasNoChildren \Sent) "/" "[Gmail]/Sent Mail"`,
				`* LIST (\Flagged \HasNoChildren) "/" "[Gmail]/Starred"`, `* LIST (\HasNoChildren) "/" "Work"`, tag+" OK done")
		case strings.HasPrefix(up, "EXAMINE "):
			say("* 2 EXISTS", "* OK [UIDVALIDITY 9] ok", tag+" OK [READ-ONLY] done")
		case strings.HasPrefix(up, "UID SEARCH UID "):
			searches = append(searches, cmd)
			say("* SEARCH 1 2", tag+" OK done")
		case strings.HasPrefix(up, "UID FETCH ") && strings.Contains(up, "X-GM-MSGID"):
			say(`* 1 FETCH (X-GM-MSGID 1278455344230334865 UID 1 FLAGS () INTERNALDATE "09-Feb-2026 10:11:12 +0000" RFC822.SIZE 20)`,
				`* 2 FETCH (UID 2 FLAGS (\Seen) INTERNALDATE "10-Feb-2026 10:11:12 +0000" RFC822.SIZE 20)`, tag+" OK done")
		case up == "LOGOUT":
			say("* BYE bye", tag+" OK done")
			return false
		default:
			say(tag + " BAD what")
		}
		return true
	})
	a := account()
	since := time.Date(2025, 12, 13, 15, 0, 0, 0, time.UTC)
	o.Since = since
	src, err := New(a, o)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	folders, err := src.Folders(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, f := range folders {
		ids = append(ids, f.ID)
	}
	slices.Sort(ids)
	if !slices.Equal(ids, []string{"INBOX", "Work", "[Gmail]", "[Gmail]/Sent Mail"}) {
		t.Errorf("the folders %v: All Mail and Starred show other folders' mail again", ids)
	}
	page, err := src.Messages(context.Background(), migrate.Folder{ID: "Work", Name: "Work"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Messages) != 2 || !slices.Equal(page.Messages[0].Keys, []string{"gmail:1278455344230334865"}) || page.Messages[1].Keys != nil {
		t.Errorf("the keys: %+v", page.Messages)
	}
	if page.Next != "9:2:20251213" {
		t.Errorf("the cursor %q keeps the window's first day", page.Next)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(searches) != 1 || searches[0] != "UID SEARCH UID 1:* SINCE 13-Dec-2025" {
		t.Errorf("the search %v", searches)
	}
	if !src.CanIdle() {
		t.Error("the server offers IDLE")
	}
}

func TestIdleWakesOnNewMailInTheInbox(t *testing.T) {
	srv := newServer(t, srcHost)
	src, err := New(account(), srv.options())
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if _, err := src.Folders(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !src.CanIdle() {
		t.Fatal("our IMAP server offers IDLE")
	}
	// nothing new: the IDLE ends at its time
	start := time.Now()
	woke, err := src.Idle(context.Background(), 300*time.Millisecond)
	if err != nil || woke || time.Since(start) < 250*time.Millisecond {
		t.Fatalf("an idle with nothing new: %v %v after %v", woke, err, time.Since(start))
	}
	// a new message wakes it
	go func() {
		time.Sleep(200 * time.Millisecond)
		srv.add(t, "Inbox", "new", 0, time.Now())
	}()
	woke, err = src.Idle(context.Background(), 20*time.Second)
	if err != nil || !woke {
		t.Fatalf("an idle with new mail: %v %v", woke, err)
	}
	// the connection goes on after it
	if _, err := src.Folders(context.Background()); err != nil {
		t.Errorf("after the IDLE: %v", err)
	}
	// a cancelled wait ends at once
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := src.Idle(ctx, time.Minute); err == nil {
		t.Error("a cancelled IDLE")
	}
}
