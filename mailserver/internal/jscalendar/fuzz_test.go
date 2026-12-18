// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package jscalendar

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/ical"
)

// FuzzFromICal: any event object the parser and the rules accept converts, writes back as an object they accept,
// and after one round converts the same each time (nothing is lost twice).
func FuzzFromICal(f *testing.F) {
	for _, s := range []string{meeting, weekly} {
		f.Add([]byte(crlf(s)))
	}
	f.Add([]byte("BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:x\r\nBEGIN:VEVENT\r\nUID:u\r\nDTSTAMP:20270101T000000Z\r\nDTSTART;VALUE=DATE:20270101\r\nJSPROP;JSPTR=links:{\"l\":{\"href\":\"https://example.com\"}}\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		c, err := ical.Parse(data)
		if err != nil || ical.Validate(c) != nil {
			return
		}
		ev, err := FromICal(c)
		if err != nil {
			return
		}
		round := func(js map[string]any, old *ical.Component) (map[string]any, *ical.Component) {
			b, err := json.Marshal(js)
			if err != nil {
				t.Fatalf("not JSON: %v", err)
			}
			var m map[string]any
			if err := json.Unmarshal(b, &m); err != nil {
				t.Fatal(err)
			}
			out, err := ToICal(m, old, Options{Now: time.Unix(1800000000, 0), Self: "mailto:me@example.com"})
			if err != nil {
				return nil, nil // FromICal shows values ToICal does not take (a vendor STATUS, …): refused, not broken
			}
			text, err := out.Encode()
			if err != nil {
				return nil, nil
			}
			back, err := ical.Parse(text)
			if err != nil {
				t.Fatalf("the object written does not parse: %v\n%s", err, text)
			}
			next, err := FromICal(back)
			if err != nil {
				t.Fatalf("the object written has no event: %v\n%s", err, text)
			}
			return next, back
		}
		second, back := round(ev, c)
		if second == nil {
			return
		}
		third, _ := round(second, back)
		if third == nil {
			t.Fatalf("refused after a round: %s", Canon(second))
		}
		if a, b := Canon(second), Canon(third); a != b {
			t.Fatalf("not stable after a round:\n%s\n%s", a, b)
		}
	})
}

// FuzzToICal: whatever JSON a client sends is refused or written as an object that parses.
func FuzzToICal(f *testing.F) {
	f.Add([]byte(`{"uid":"x","start":"2027-01-01T10:00:00","timeZone":"Europe/Berlin","duration":"PT1H","recurrenceRule":{"frequency":"weekly","byDay":[{"day":"mo"}]},"recurrenceOverrides":{"2027-01-08T10:00:00":{"title":"y"}}}`))
	f.Add([]byte(`{"uid":"x","start":"2027-01-01T00:00:00","showWithoutTime":true,"participants":{"a":{"calendarAddress":"mailto:a@example.com","role":"chair"}},"alerts":{"b":{"trigger":{"offset":"-P1D"}}}}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		var m map[string]any
		if json.Unmarshal(data, &m) != nil || m == nil {
			return
		}
		out, err := ToICal(m, nil, Options{Now: time.Unix(1800000000, 0), Self: "mailto:me@example.com"})
		if err != nil {
			return
		}
		text, err := out.Encode()
		if err != nil {
			return // a parameter value Encode cannot quote: the caller refuses it
		}
		if _, err := ical.Parse(text); err != nil {
			t.Fatalf("written but does not parse: %v\n%s", err, text)
		}
	})
}
