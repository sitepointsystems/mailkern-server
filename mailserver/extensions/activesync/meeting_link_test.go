// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"encoding/base64"
	"strings"
	"testing"
	"time"
)

// A phone finds the event of an invitation mail by the event's id (#2563; [MS-ASEMAIL] 3.1.4.7): from 16.0 it compares
// the mail's calendar:UID with the UID of its events, before that it takes the UID out of the GlobalObjId. A mail with
// the id of the other version leaves the mail and the event unconnected.
func TestInvitationMailNamesItsEvent(t *testing.T) {
	for _, version := range []string{"14.1", "16.0", "16.1"} {
		t.Run(version, func(t *testing.T) {
			c := invite(t, version, testUser, true)
			_, events := c.drain("type:8", c.prime("type:8", nil))
			if len(events) != 1 {
				t.Fatalf("%d events", len(events))
			}
			uid := events[0].Child("AirSync:ApplicationData").ChildText("Calendar:UID")
			if uid != inviteUID {
				t.Fatalf("the event's UID %q", uid)
			}
			_, mails := c.drain("INBOX", c.prime("INBOX", nil))
			if len(mails) != 1 {
				t.Fatalf("%d mails", len(mails))
			}
			req := mails[0].Child("AirSync:ApplicationData").Child("Email:MeetingRequest")
			if req == nil {
				t.Fatal("no meeting request")
			}
			if isV16(version) {
				if got := req.ChildText("Calendar:UID"); got != uid {
					t.Errorf("the mail's UID %q, the event's %q", got, uid)
				}
				if req.Child("Email:GlobalObjId") != nil {
					t.Error("GlobalObjId is not part of 16.x")
				}
				return
			}
			if req.Child("Calendar:UID") != nil {
				t.Error("calendar:UID in a mail is not part of 14.x")
			}
			raw, err := base64.StdEncoding.DecodeString(req.ChildText("Email:GlobalObjId"))
			if err != nil || len(raw) < 53 || string(raw[40:48]) != "vCal-Uid" {
				t.Fatalf("GlobalObjId %x %v", raw, err)
			}
			if got := string(raw[52 : len(raw)-1]); got != uid {
				t.Errorf("GlobalObjId says %q, the event %q", got, uid)
			}
		})
	}
}

// An id longer than calendar:UID may be ([MS-ASCAL] 2.2.2.46: 300 characters) is left out of the mail, as of the event.
func TestInvitationMailWithATooLongUID(t *testing.T) {
	for n, want := range map[int]bool{300: true, 301: false} {
		c := newMailClient(t)
		c.version = "16.1"
		uid := strings.Repeat("u", n)
		c.add("INBOX", calendarMail("boss@example.org", testUser, "REQUEST",
			strings.Replace(inviteICS("REQUEST", testUser, "NEEDS-ACTION"), inviteUID, uid, 1)), time.Now(), 0)
		_, mails := c.drain("INBOX", c.prime("INBOX", nil))
		if len(mails) != 1 {
			t.Fatalf("%d mails", len(mails))
		}
		req := mails[0].Child("AirSync:ApplicationData").Child("Email:MeetingRequest")
		if req == nil {
			t.Fatal("no meeting request")
		}
		if got := req.ChildText("Calendar:UID") == uid; got != want || !want && req.Child("Calendar:UID") != nil {
			t.Errorf("%d characters: UID sent %v, want %v", n, got, want)
		}
	}
}

// The mails of a meeting have the content class of the specifications' examples ([MS-ASCMD] 4.16.3.2, [MS-ASEMAIL]
// 4.1.5.1); any other mail keeps the one of a message.
func TestContentClassOfMeetingMails(t *testing.T) {
	const meeting, message = "urn:content-classes:calendarmessage", "urn:content-classes:message"
	for _, tc := range []struct{ mail, class, content string }{
		{calendarMail("boss@example.org", testUser, "REQUEST", inviteICS("REQUEST", testUser, "NEEDS-ACTION")), "IPM.Schedule.Meeting.Request", meeting},
		{calendarMail("boss@example.org", testUser, "CANCEL", inviteICS("CANCEL", testUser, "NEEDS-ACTION")), "IPM.Schedule.Meeting.Canceled", meeting},
		{calendarMail("boss@example.org", testUser, "REPLY", inviteICS("REPLY", "boss@example.org", "ACCEPTED")), "IPM.Schedule.Meeting.Resp.Pos", meeting},
		{structured("Marker", "text/plain; charset=utf-8", "Marker-text"), "IPM.Note", message},
	} {
		c := newMailClient(t)
		c.version = "16.1"
		c.add("INBOX", tc.mail, time.Now(), 0)
		_, mails := c.drain("INBOX", c.prime("INBOX", nil))
		if len(mails) != 1 {
			t.Fatalf("%s: %d mails", tc.class, len(mails))
		}
		d := mails[0].Child("AirSync:ApplicationData")
		if got := d.ChildText("Email:MessageClass"); got != tc.class {
			t.Errorf("message class %q, want %q", got, tc.class)
		}
		if got := d.ChildText("Email:ContentClass"); got != tc.content {
			t.Errorf("%s: content class %q, want %q", tc.class, got, tc.content)
		}
	}
}
