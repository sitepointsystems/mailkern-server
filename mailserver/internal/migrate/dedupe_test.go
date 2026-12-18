// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package migrate

import (
	"bufio"
	"context"
	"io"
	"slices"
	"strings"
	"testing"
)

// A linked account's pull (Job.Dedupe, #1032): a message in several folders at the source (Gmail labels) is stored
// once, by the source's own key without downloading it again, or by its Message-ID; the Inbox is read first, so it is
// there; and after a restart nothing is stored twice.

// labelled is a source where the same message is in the Inbox and under a label, and another one under two labels.
func labelled() *fakeSource {
	s := newFake()
	s.folder("work", "", "Work", KindOther) // listed before the Inbox, as a server may
	s.folder("INBOX", "", "Inbox", KindInbox)
	s.folder("trash", "", "Trash", KindTrash)
	s.folder("travel", "", "Travel", KindOther)
	s.add("INBOX", Message{ID: "inbox-1", Keys: []string{"gmail:101"}})
	s.add("work", Message{ID: "work-1", Keys: []string{"gmail:101"}}) // the Inbox's message, under a label
	s.add("work", Message{ID: "work-2", Keys: []string{"gmail:102"}})
	s.add("travel", Message{ID: "travel-1", Keys: []string{"gmail:102"}})
	s.add("trash", Message{ID: "trash-1"})
	return s
}

func dedupe(src Source) Job { j := job(src); j.Dedupe, j.CatchUp = true, true; return j }

func TestADedupeJobStoresAMessageOnceByTheSourcesKey(t *testing.T) {
	st := newStore(t)
	e, _ := newEngine(t, st)
	src := labelled()
	p, err := e.Run(context.Background(), dedupe(src))
	if err != nil || p.State != StateFinished {
		t.Fatalf("%v %+v", err, p)
	}
	if got := len(messages(t, st, "INBOX")); got != 1 {
		t.Errorf("the Inbox holds %d, want 1", got)
	}
	// the message under two labels is under one of them (the first in the mapped order), once
	if w, tr := len(messages(t, st, "Work")), len(messages(t, st, "Travel")); w+tr != 1 {
		t.Errorf("Work holds %d and Travel %d, want one of them 1", w, tr)
	}
	if got := total(t, st); got != 3 {
		t.Errorf("%d messages stored, want 3", got)
	}
	if slices.Contains(src.opened, "work-1") || slices.Contains(src.opened, "work-2") && slices.Contains(src.opened, "travel-1") {
		t.Errorf("a message held already was downloaded again: %v", src.opened)
	}
	if p.Messages != 3 || p.Errors != 0 {
		t.Errorf("counts %+v: a duplicate is neither a message nor an error", p)
	}

	// A restart: the ledger holds the keys, so nothing is stored twice; and new mail comes in.
	src.add("INBOX", Message{ID: "inbox-2", Keys: []string{"gmail:103"}})
	src.add("travel", Message{ID: "travel-2", Keys: []string{"gmail:103"}})
	e2, _ := newEngine(t, st)
	if _, err := e2.Run(context.Background(), dedupe(src)); err != nil {
		t.Fatal(err)
	}
	if got := total(t, st); got != 4 {
		t.Errorf("%d messages after the restart, want 4", got)
	}
}

func TestADedupeJobStoresAMessageOnceByItsMessageID(t *testing.T) {
	st := newStore(t)
	e, _ := newEngine(t, st)
	src := newFake()
	src.folder("INBOX", "", "Inbox", KindInbox)
	src.folder("archive", "", "Archive", KindArchive)
	src.add("INBOX", Message{ID: "a"})
	src.add("archive", Message{ID: "b"})
	src.bodies["b"] = strings.Replace(src.bodies["a"], "Subject:", "X-Copy: yes\r\nSubject:", 1) // the same Message-ID
	src.add("archive", Message{ID: "c"})
	if _, err := e.Run(context.Background(), dedupe(src)); err != nil {
		t.Fatal(err)
	}
	if n, m := len(messages(t, st, "INBOX")), len(messages(t, st, "Archive")); n != 1 || m != 1 {
		t.Errorf("Inbox %d and Archive %d, want 1 and 1", n, m)
	}

	// An import (no dedupe) keeps every folder's copy, as the source has it.
	st2 := newStore(t)
	e2, _ := newEngine(t, st2)
	j := job(src)
	j.CatchUp = true
	if _, err := e2.Run(context.Background(), j); err != nil {
		t.Fatal(err)
	}
	if got := total(t, st2); got != 3 {
		t.Errorf("an import stored %d, want 3", got)
	}
}

func TestMessageIDsAreReadFromTheHeaderOnly(t *testing.T) {
	for raw, want := range map[string]string{
		"Message-ID: <Abc@Example.org>\r\nSubject: x\r\n\r\nbody":                 "abc@example.org",
		"Subject: x\r\nmessage-id:\r\n  <folded@example.org>\r\n\r\n":             "folded@example.org",
		"Subject: x\r\n\r\nMessage-ID: <in-the-body@example.org>\r\n":             "",
		"Message-ID: no-brackets@example.org\r\n\r\n":                             "",
		"Message-ID: <no-at-sign>\r\n\r\n":                                        "",
		"Message-ID: <a b@example.org>\r\n\r\n":                                   "",
		"Message-ID: <first@example.org>\r\nMessage-ID: <second@example.org>\n\n": "first@example.org",
		"": "",
	} {
		br := bufio.NewReaderSize(strings.NewReader(raw), maxHeaderPeek)
		if got := headerMessageID(br); got != want {
			t.Errorf("%q: %q, want %q", raw, got, want)
		}
		if rest, _ := io.ReadAll(br); string(rest) != raw {
			t.Errorf("%q: the peek took something out of the message", raw)
		}
	}
	if kindRank(KindInbox) >= kindRank(KindSent) || kindRank(KindSent) >= kindRank(KindOther) || kindRank(KindOther) >= kindRank(KindJunk) || kindRank(KindJunk) >= kindRank(KindTrash) {
		t.Error("the order of the folders")
	}
}

func TestTheLedgerTakesKeysOnlyWithAMessage(t *testing.T) {
	key := keyHash("gmail:1")
	for line, ok := range map[string]bool{
		`{"m":"` + key + `","n":3,"k":["` + key + `"]}`: true,
		`{"u":"` + key + `","k":["` + key + `"]}`:       true,
		`{"u":"` + key + `"}`:                           true,
		`{"x":"` + key + `","k":["` + key + `"]}`:       false,
		`{"c":"f","v":"1","k":["` + key + `"]}`:         false,
		`{"m":"` + key + `","k":["not-a-key"]}`:         false,
		`{"u":"` + key + `","m":"` + key + `"}`:         false,
		`{"d":"f","u":"` + key + `"}`:                   false,
		`{"m":"` + key + `","k":["` + key + `","` + key + `","` + key + `","` + key + `","` + key + `"]}`: false,
	} {
		l := &ledger{}
		err := l.load([]byte(line + "\n"))
		if (err == nil) != ok {
			t.Errorf("%s: %v, want ok %v", line, err, ok)
		}
	}
	l := &ledger{}
	if err := l.load([]byte(`{"u":"` + key + `","k":["` + key + `"]}` + "\n")); err != nil || !l.holds(key) || l.msgs != 0 || l.skipped != 0 {
		t.Errorf("a duplicate's line: %v %+v", err, l)
	}
}
