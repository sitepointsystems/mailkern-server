// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package caldav

import (
	"errors"
	"testing"
)

// countCopies is the copies and the originals in a calendar.
func countCopies(t *testing.T, ts *testServer, cal string) (copies, originals int) {
	t.Helper()
	for _, e := range eventsIn(t, ts, cal) {
		if IsCopyUID(uidOf(e)) {
			copies++
		} else {
			originals++
		}
	}
	return copies, originals
}

// A rule that goes from both ways to one way loses the other direction's copies at its next run (#1144 S2).
func TestCopyRuleDirectionNarrowed(t *testing.T) {
	ts, _, a, b := copyServer(t)
	create(t, ts, a, event("in-a", "20270105T090000Z", "20270105T100000Z"))
	create(t, ts, b, event("in-b", "20270106T090000Z", "20270106T100000Z"))
	wantReport(t, runRule(t, ts, CopyRule{ID: ruleID, A: a, B: b, Direction: CopyBoth}), CopyReport{Created: 2})

	wantReport(t, runRule(t, ts, CopyRule{ID: ruleID, A: a, B: b, Direction: CopyAToB}), CopyReport{Unchanged: 1, Removed: 1})
	if c, o := countCopies(t, ts, a); c != 0 || o != 1 {
		t.Fatalf("A has %d copies and %d originals; want 0 and 1", c, o)
	}
	if c, o := countCopies(t, ts, b); c != 1 || o != 1 {
		t.Fatalf("B has %d copies and %d originals; want 1 and 1", c, o)
	}
	wantReport(t, runRule(t, ts, CopyRule{ID: ruleID, A: a, B: b, Direction: CopyAToB}), CopyReport{Unchanged: 1})
}

// A rule removed takes every copy it made, in each direction, and leaves the originals and another rule's copies.
func TestRemoveCopyRule(t *testing.T) {
	ts, _, a, b := copyServer(t)
	create(t, ts, a, event("in-a", "20270105T090000Z", "20270105T100000Z"))
	create(t, ts, b, event("in-b", "20270106T090000Z", "20270106T100000Z"))
	wantReport(t, runRule(t, ts, CopyRule{ID: ruleID, A: a, B: b, Direction: CopyBoth}), CopyReport{Created: 2})
	c3, err := ts.srv.CreateCalendar(accA, CalendarProps{DisplayName: ptr("Third")})
	if err != nil {
		t.Fatal(err)
	}
	other := CopyRule{ID: "1e1e1e1e-1e1e-4e1e-8e1e-1e1e1e1e1e1e", A: a, B: c3.ID, Direction: CopyAToB}
	wantReport(t, runRule(t, ts, other), CopyReport{Created: 1})

	n, err := ts.srv.RemoveCopyRule(accA, ruleID)
	if err != nil || n != 2 {
		t.Fatalf("removed %d, %v; want 2", n, err)
	}
	for _, cal := range []string{a, b} {
		if c, o := countCopies(t, ts, cal); c != 0 || o != 1 {
			t.Fatalf("%s has %d copies and %d originals; want 0 and 1", cal, c, o)
		}
	}
	if c, _ := countCopies(t, ts, c3.ID); c != 1 {
		t.Fatalf("the other rule's calendar has %d copies; want 1", c)
	}
	if _, ok, err := ts.srv.CopyOf(accA, uidOf(onlyEvent(t, ts, c3.ID))); !ok || err != nil {
		t.Fatalf("the other rule's copy lost its link: %v %v", ok, err)
	}
	// a second removal, and a rule that made nothing, remove nothing
	if n, err := ts.srv.RemoveCopyRule(accA, ruleID); n != 0 || err != nil {
		t.Fatalf("again: %d, %v", n, err)
	}
	if _, err := ts.srv.RemoveCopyRule(accA, "not-an-id"); !errors.Is(err, ErrBadRule) {
		t.Fatalf("a bad id: %v", err)
	}
	// the other rule runs on as before
	wantReport(t, runRule(t, ts, other), CopyReport{Unchanged: 1})
}
