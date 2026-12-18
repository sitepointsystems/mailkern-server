// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package pimimport

import (
	"errors"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/ical"
	"github.com/sitepointsystems/mailkern-server/mailserver/vcard"
)

// tellInput logs a failing input (its start), where the fuzzer cannot write it into testdata.
func tellInput(t *testing.T, data []byte) {
	if t.Failed() {
		t.Logf("input: %q", data[:min(len(data), 300)])
	}
}

// Any file is refused with *Error or cut into items, each one to store that reads back as one calendar object
// (no METHOD, a UID, valid iCalendar grammar) or one with a problem and no data.
func FuzzSplitCalendar(f *testing.F) {
	f.Add([]byte(export))
	f.Add([]byte(crlf(export)))
	f.Add([]byte("BEGIN:VCALENDAR\nBEGIN:VEVENT\nUID:a\n b\nEND:VEVENT\nEND:VCALENDAR\n"))
	f.Add([]byte("BEGIN:VCALENDAR\nX-WR-CALNAME:\\n\nBEGIN:VEVENT\nEND:VEVENT\nEND:VCALENDAR\nBEGIN:VCALENDAR\nEND:VCALENDAR"))
	f.Fuzz(func(t *testing.T, data []byte) {
		defer tellInput(t, data)
		cal, err := SplitCalendar(data)
		if err != nil {
			var e *Error
			if !errors.As(err, &e) {
				t.Fatalf("not an *Error: %v", err)
			}
			return
		}
		if len(cal.Name) > maxNameBytes || len(cal.Items) > MaxItems {
			t.Fatalf("name %d bytes, %d items", len(cal.Name), len(cal.Items))
		}
		for _, it := range cal.Items {
			if (it.Data == nil) == (it.Problem == "") {
				t.Fatalf("item %+v", it)
			}
			if it.Data == nil {
				continue
			}
			obj, err := ical.Parse(it.Data)
			if err != nil {
				t.Fatalf("an item does not read back: %v", err)
			}
			if obj.Prop("METHOD") != nil || it.UID == "" {
				t.Fatalf("item %+v", it)
			}
			for _, c := range obj.Children {
				if c.Name == "VTIMEZONE" {
					continue
				}
				if u := c.Prop("UID"); c.Name != it.Comp || u == nil || u.Value != it.UID {
					t.Fatalf("a component of another type or UID in %+v", it)
				}
			}
		}
	})
}

// Any file is refused with *Error or cut into cards, each one to store a single vCard with the item's UID.
func FuzzSplitContacts(f *testing.F) {
	f.Add([]byte(cards))
	f.Add([]byte(crlf(cards)))
	f.Add([]byte("BEGIN:VCARD\nVERSION:4.0\nFN:a\n b\nEND:VCARD\n\nBEGIN:VCARD\nEND:VCARD"))
	f.Fuzz(func(t *testing.T, data []byte) {
		defer tellInput(t, data)
		items, err := SplitContacts(data)
		if err != nil {
			var e *Error
			if !errors.As(err, &e) {
				t.Fatalf("not an *Error: %v", err)
			}
			return
		}
		for _, it := range items {
			if (it.Data == nil) == (it.Problem == "") {
				t.Fatalf("item %+v", it)
			}
			if it.Data == nil {
				continue
			}
			c, err := vcard.Parse(it.Data)
			if err != nil {
				t.Fatalf("an item does not read back: %v", err)
			}
			if u := c.Prop("UID"); u == nil || u.Value != it.UID {
				t.Fatalf("item %+v", it)
			}
		}
	})
}
