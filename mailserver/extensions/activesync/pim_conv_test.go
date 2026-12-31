// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"bytes"
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/ical"
	"github.com/sitepointsystems/mailkern-server/mailserver/vcard"
)

// The conversions of work item #780: a card or an event shown to a device and sent back unchanged leaves the stored
// object byte for byte; a field the device changes touches that field only.

// wire sends n through WBXML and back, as a device would see it and answer with it.
func wire(t testing.TB, n *Node) *Node {
	t.Helper()
	b, err := Encode(E("AirSync:Sync", n))
	if err != nil {
		t.Fatal(err)
	}
	d, err := Decode(b)
	if err != nil {
		t.Fatal(err)
	}
	return d.Child("AirSync:ApplicationData")
}

func crlfText(s string) string { return strings.ReplaceAll(strings.TrimLeft(s, "\n"), "\n", "\r\n") }

var sampleCard = crlfText(`
BEGIN:VCARD
VERSION:3.0
UID:0f1c3f5e-8f6a-4c55-9e1a-6c2a3f0b9d11
N:Example;Alex;Q.;Dr.;Jr.
FN:Dr. Alex Q. Example Jr.
NICKNAME:Lex
ORG:Example Ltd;Research
TITLE:Head of things
EMAIL;TYPE=INTERNET,WORK:alex@example.com
EMAIL;TYPE=INTERNET,HOME:alex.home@example.org
TEL;TYPE=CELL:+1 202 555 0111
TEL;TYPE=WORK,VOICE:+1 202 555 0155
TEL;TYPE=HOME,VOICE:+1 202 555 0199
ADR;TYPE=WORK:;;Example Street 1;Copenhagen;;1000;Denmark
ADR;TYPE=HOME:;;Home Road 2;Aarhus;;8000;Denmark
URL:https://www.example.com/
BDAY:1980-02-29
CATEGORIES:Friends,Work
NOTE:Two lines\nof note; with a comma\, too
X-SOCIAL;TYPE=example:alex
END:VCARD
`)

func parseCard(t testing.TB, s string) *vcard.Card {
	t.Helper()
	c, err := vcard.Parse([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func encodeCard(t testing.TB, c *vcard.Card) string {
	t.Helper()
	b, err := c.Encode()
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestContactRoundTripIsByteStable(t *testing.T) {
	c := parseCard(t, sampleCard)
	before := encodeCard(t, c)
	f := cardFields(c)
	for k, want := range map[string]string{
		"Contacts:FirstName": "Alex", "Contacts:LastName": "Example", "Contacts:MiddleName": "Q.",
		"Contacts:Title": "Dr.", "Contacts:Suffix": "Jr.", "Contacts:CompanyName": "Example Ltd",
		"Contacts:Department": "Research", "Contacts:JobTitle": "Head of things",
		"Contacts:Email1Address": "alex@example.com", "Contacts:Email2Address": "alex.home@example.org",
		"Contacts:MobilePhoneNumber": "+1 202 555 0111", "Contacts:BusinessPhoneNumber": "+1 202 555 0155",
		"Contacts:HomePhoneNumber": "+1 202 555 0199", "Contacts:BusinessAddressCity": "Copenhagen",
		"Contacts:HomeAddressPostalCode": "8000", "Contacts:Birthday": "1980-02-29T12:00:00.000Z",
		"Contacts:Categories": "Friends" + listSep + "Work", "Body": "Two lines\nof note; with a comma, too",
		"Contacts2:NickName": "Lex",
	} {
		if f[k] != want {
			t.Errorf("%s = %q, want %q", k, f[k], want)
		}
	}
	for _, opts := range []syncOptions{{}, {Body: []bodyPref{{Type: bodyHTML}}}} {
		dev := deviceContact(wire(t, contactNodes(f, opts)))
		if mergeContact(c, dev, nil) {
			t.Fatalf("an unchanged contact changed the card:\n%s", encodeCard(t, c))
		}
		if after := encodeCard(t, c); after != before {
			t.Fatalf("not byte-stable:\n%s\n---\n%s", before, after)
		}
	}
}

func TestContactEdits(t *testing.T) {
	c := parseCard(t, sampleCard)
	dev := deviceContact(wire(t, contactNodes(cardFields(c), syncOptions{})))
	dev["Contacts:MobilePhoneNumber"] = "+1 202 555 0112"
	dev["Contacts:FirstName"] = "Sam"
	delete(dev, "Contacts:JobTitle")
	dev["Contacts:Email3Address"] = `"Alex Other" <other@example.net>`
	if !mergeContact(c, dev, nil) {
		t.Fatal("no change")
	}
	out := encodeCard(t, c)
	for _, want := range []string{"TEL;TYPE=CELL:+1 202 555 0112", "N:Example;Sam;Q.;Dr.;Jr.", "FN:Dr. Sam Q. Example Jr.",
		"other@example.net", "X-SOCIAL;TYPE=example:alex", "UID:0f1c3f5e-8f6a-4c55-9e1a-6c2a3f0b9d11"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, "TITLE:") || strings.Contains(out, "+1 202 555 0111") {
		t.Errorf("an old value stayed:\n%s", out)
	}
	// and the result is stable in turn
	again := encodeCard(t, c)
	if mergeContact(c, deviceContact(wire(t, contactNodes(cardFields(c), syncOptions{}))), nil) || encodeCard(t, c) != again {
		t.Fatal("the edited card is not stable")
	}
}

// A note left out is unchanged; an empty one clears it. The same for an event's description.
func TestBodyLeftOutStays(t *testing.T) {
	c := parseCard(t, sampleCard)
	dev := deviceContact(wire(t, contactNodes(cardFields(c), syncOptions{})))
	delete(dev, "Body")
	if mergeContact(c, dev, nil) || !strings.Contains(encodeCard(t, c), "NOTE:") {
		t.Fatal("a note left out was removed")
	}
	app := contactNodes(cardFields(c), syncOptions{})
	app.Child("AirSyncBase:Body").Child("AirSyncBase:Data").Text = ""
	if !mergeContact(c, deviceContact(wire(t, app)), nil) || strings.Contains(encodeCard(t, c), "NOTE:") {
		t.Fatal("an empty note did not clear it")
	}

	cal := parseCal(t, sampleEvent)
	ev := eventNodes(eventItem(cal, me), syncOptions{}, "16.1")
	var kept []*Node
	for _, n := range ev.Children {
		if n.Name != "AirSyncBase:Body" {
			kept = append(kept, n)
		}
	}
	ev.Children = kept
	if mergeEvent(cal, deviceEvent(wire(t, ev)), me, nil) || eventItem(cal, me).Body == "" {
		t.Fatal("a description left out was removed")
	}
}

// A device that says what it supports leaves the other fields alone when it leaves them out (ghosting).
func TestContactGhostedFieldsStay(t *testing.T) {
	c := parseCard(t, sampleCard)
	dev := fields{"Contacts:FirstName": "Alex", "Contacts:LastName": "Example", "Contacts:MobilePhoneNumber": "+1 202 555 0111"}
	supported := map[string]bool{"Contacts:FirstName": true, "Contacts:LastName": true, "Contacts:MobilePhoneNumber": true}
	before := encodeCard(t, c)
	if mergeContact(c, dev, supported) || encodeCard(t, c) != before {
		t.Fatal("ghosted fields were touched")
	}
	delete(dev, "Contacts:MobilePhoneNumber")
	if !mergeContact(c, dev, supported) || strings.Contains(encodeCard(t, c), "TYPE=CELL") {
		t.Fatal("a supported field left out stayed")
	}
}

func TestContactPhotoLimit(t *testing.T) {
	small := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0xff, 0xd8, 0x01}, 100))
	big := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0xff, 0xd8, 0x01}, maxPicture))
	withPhoto := func(b64 string) string {
		return strings.Replace(sampleCard, "END:VCARD", "PHOTO;ENCODING=b;TYPE=JPEG:"+b64+"\r\nEND:VCARD", 1)
	}
	if f := cardFields(parseCard(t, withPhoto(small))); f["Contacts:Picture"] != small {
		t.Fatal("a small photo is not shown")
	}
	c := parseCard(t, withPhoto(big))
	f := cardFields(c)
	if _, ok := f["Contacts:Picture"]; ok {
		t.Fatal("a photo over the limit is shown")
	}
	// and a device that never saw it does not remove it
	before := encodeCard(t, c)
	if mergeContact(c, deviceContact(wire(t, contactNodes(f, syncOptions{}))), nil) || encodeCard(t, c) != before {
		t.Fatal("the large photo was touched")
	}
}

func TestNewCardFromADevice(t *testing.T) {
	c := newCard(fields{"Contacts:FirstName": "Kim", "Contacts:LastName": "Example", "Contacts:Email1Address": "kim@example.com",
		"Contacts:Birthday": "1990-05-31T22:00:00.000Z", "Body": "hello"})
	if err := vcard.Validate(c); err != nil {
		t.Fatal(err)
	}
	f := cardFields(c)
	if f["Contacts:FirstName"] != "Kim" || f["Contacts:Email1Address"] != "kim@example.com" || f["Contacts:Birthday"] != "1990-06-01T12:00:00.000Z" || f["Body"] != "hello" {
		t.Fatalf("%v", f)
	}
	if c.Prop("FN") == nil || c.Prop("UID") == nil {
		t.Fatal("no FN or UID")
	}
}

var sampleEvent = crlfText(`
BEGIN:VCALENDAR
VERSION:2.0
PRODID:-//Example//Test//EN
BEGIN:VTIMEZONE
TZID:Europe/Copenhagen
BEGIN:DAYLIGHT
TZOFFSETFROM:+0100
TZOFFSETTO:+0200
DTSTART:19810329T020000
RRULE:FREQ=YEARLY;BYMONTH=3;BYDAY=-1SU
TZNAME:CEST
END:DAYLIGHT
BEGIN:STANDARD
TZOFFSETFROM:+0200
TZOFFSETTO:+0100
DTSTART:19961027T030000
RRULE:FREQ=YEARLY;BYMONTH=10;BYDAY=-1SU
TZNAME:CET
END:STANDARD
END:VTIMEZONE
BEGIN:VEVENT
UID:weekly-1@example.com
DTSTAMP:20261201T090000Z
DTSTART;TZID=Europe/Copenhagen:20261207T100000
DTEND;TZID=Europe/Copenhagen:20261207T110000
SUMMARY:Weekly planning
LOCATION:Room 1
DESCRIPTION:Agenda\nfirst\, second
CATEGORIES:Work
CLASS:PRIVATE
RRULE:FREQ=WEEKLY;BYDAY=MO,WE;COUNT=10
EXDATE;TZID=Europe/Copenhagen:20261209T100000
ORGANIZER;CN=Owner:mailto:owner@example.com
ATTENDEE;CN=Owner;PARTSTAT=ACCEPTED;ROLE=CHAIR:mailto:owner@example.com
ATTENDEE;CN=Guest;PARTSTAT=NEEDS-ACTION;ROLE=REQ-PARTICIPANT;RSVP=TRUE:mailto:guest@example.org
SEQUENCE:2
X-EXAMPLE-KEEP:yes
BEGIN:VALARM
ACTION:DISPLAY
DESCRIPTION:Reminder
TRIGGER:-PT15M
END:VALARM
END:VEVENT
BEGIN:VEVENT
UID:weekly-1@example.com
DTSTAMP:20261201T090000Z
RECURRENCE-ID;TZID=Europe/Copenhagen:20261214T100000
DTSTART;TZID=Europe/Copenhagen:20261214T130000
DTEND;TZID=Europe/Copenhagen:20261214T140000
SUMMARY:Weekly planning (moved)
ORGANIZER;CN=Owner:mailto:owner@example.com
ATTENDEE;CN=Owner;PARTSTAT=ACCEPTED;ROLE=CHAIR:mailto:owner@example.com
ATTENDEE;CN=Guest;PARTSTAT=NEEDS-ACTION;ROLE=REQ-PARTICIPANT;RSVP=TRUE:mailto:guest@example.org
SEQUENCE:2
END:VEVENT
END:VCALENDAR
`)

var sampleAllDay = crlfText(`
BEGIN:VCALENDAR
VERSION:2.0
PRODID:-//Example//Test//EN
BEGIN:VEVENT
UID:holiday-1@example.com
DTSTAMP:20261201T090000Z
DTSTART;VALUE=DATE:20261224
DTEND;VALUE=DATE:20261227
SUMMARY:Holiday
TRANSP:TRANSPARENT
RRULE:FREQ=YEARLY
END:VEVENT
END:VCALENDAR
`)

func parseCal(t testing.TB, s string) *ical.Component {
	t.Helper()
	c, err := ical.Parse([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func encodeCal(t testing.TB, c *ical.Component) string {
	t.Helper()
	b, err := c.Encode()
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

const me = "owner@example.com"

func TestEventItem(t *testing.T) {
	it := eventItem(parseCal(t, sampleEvent), me)
	cph := time.FixedZone("", 3600)
	if it.Subject != "Weekly planning" || it.Location != "Room 1" || it.Body != "Agenda\nfirst, second" || it.UID != "weekly-1@example.com" {
		t.Fatalf("%+v", it)
	}
	if !it.Start.Equal(time.Date(2026, 12, 7, 10, 0, 0, 0, cph)) || !it.End.Equal(time.Date(2026, 12, 7, 11, 0, 0, 0, cph)) || it.AllDay {
		t.Fatalf("%v %v", it.Start, it.End)
	}
	if it.TZ.Bias != -60 || !it.TZ.hasDST() {
		t.Fatalf("time zone %+v", it.TZ)
	}
	if it.Sensitivity != 2 || it.Busy != 2 || it.Reminder != 15 || len(it.Categories) != 1 {
		t.Fatalf("%+v", it)
	}
	if it.Recur == nil || it.Recur.Type != 1 || it.Recur.DayOfWeek != 2|8 || it.Recur.Occurrences != 10 {
		t.Fatalf("recurrence %+v", it.Recur)
	}
	if it.OrgEmail != me || len(it.Attendees) != 2 || it.MeetingStatus != 1 {
		t.Fatalf("meeting %+v", it)
	}
	if len(it.Exceptions) != 2 || !it.Exceptions[0].Deleted || it.Exceptions[1].Subject == nil || *it.Exceptions[1].Subject != "Weekly planning (moved)" {
		t.Fatalf("exceptions %+v", it.Exceptions)
	}
	// the guest sees the meeting as one they were asked to
	g := eventItem(parseCal(t, sampleEvent), "guest@example.org")
	if g.MeetingStatus != 3 || g.ResponseType != 5 || !g.ResponseRequested {
		t.Fatalf("guest %+v", g)
	}
}

// An invitation sent to one of the account's aliases shows the account's answer on that alias (#1229); the
// account's own address, when the event names it too, comes first.
func TestEventItemReadsTheAnswerOnAnAlias(t *testing.T) {
	accepted := strings.Replace(sampleEvent, "\r\nRRULE:FREQ=WEEKLY", "\r\nATTENDEE;PARTSTAT=ACCEPTED:mailto:Desk@Example.com\r\nRRULE:FREQ=WEEKLY", 1)
	if accepted == sampleEvent {
		t.Fatal("the attendee was not added")
	}
	cal := parseCal(t, accepted)
	if it := eventItem(cal, "someone@example.com"); it.ResponseType != 0 {
		t.Fatalf("without the alias: response %d", it.ResponseType)
	}
	if it := eventItem(cal, "someone@example.com", "desk@example.com"); it.MeetingStatus != 3 || it.ResponseType != 3 {
		t.Fatalf("on the alias: %+v", it)
	}
	if it := eventItem(cal, "guest@example.org", "desk@example.com"); it.ResponseType != 5 {
		t.Fatalf("the own address first: response %d", it.ResponseType)
	}
}

// eventDiff names the fields where a device's event differs from the stored one, for a failure's message.
func eventDiff(dev, cur calItem) string {
	var d []string
	add := func(name string, same bool) {
		if !same {
			d = append(d, name)
		}
	}
	add("subject", dev.Subject == cur.Subject)
	add("location", dev.Location == cur.Location)
	add("body", dev.Body == cur.Body)
	add("start "+dev.Start.String()+" / "+cur.Start.String(), dev.Start.Equal(cur.Start))
	add("end "+dev.End.String()+" / "+cur.End.String(), dev.End.Equal(cur.End))
	add("all day", dev.AllDay == cur.AllDay)
	add("sensitivity", dev.Sensitivity == cur.Sensitivity)
	add("busy", dev.Busy == cur.Busy)
	add("reminder", dev.Reminder == cur.Reminder)
	add("categories", strings.Join(dev.Categories, ",") == strings.Join(cur.Categories, ","))
	add("recurrence", sameRecur(dev.Recur, cur.Recur))
	add("exceptions "+exceptionsText(dev)+" / "+exceptionsText(cur), sameExceptions(dev, cur))
	add("attendees", sameAttendees(dev.Attendees, cur.Attendees))
	return strings.Join(d, "; ")
}

func exceptionsText(it calItem) string {
	var b strings.Builder
	for _, x := range it.Exceptions {
		b.WriteString("[" + calTime(x.Instance))
		if x.Deleted {
			b.WriteString(" deleted")
		}
		if x.Subject != nil {
			b.WriteString(" subject=" + *x.Subject)
		}
		if x.Start != nil {
			b.WriteString(" start=" + calTime(*x.Start))
		}
		if x.End != nil {
			b.WriteString(" end=" + calTime(*x.End))
		}
		if x.Location != nil {
			b.WriteString(" location=" + *x.Location)
		}
		if x.Body != nil {
			b.WriteString(" body=" + *x.Body)
		}
		if x.Reminder != nil {
			b.WriteString(" reminder=" + itoa(*x.Reminder))
		}
		if x.Busy != nil {
			b.WriteString(" busy=" + itoa(*x.Busy))
		}
		b.WriteString("]")
	}
	return b.String()
}

func TestEventRoundTripIsByteStable(t *testing.T) {
	for name, src := range map[string]string{"weekly": sampleEvent, "all day": sampleAllDay} {
		for _, version := range []string{"14.1", "16.1"} {
			for _, who := range []string{me, "guest@example.org"} {
				cal := parseCal(t, src)
				before := encodeCal(t, cal)
				cur := eventItem(cal, who)
				dev := deviceEvent(wire(t, eventNodes(cur, syncOptions{}, version)))
				if mergeEvent(cal, dev, who, nil) {
					t.Fatalf("%s %s %s: an unchanged event changed (%s):\n%s", name, version, who, eventDiff(dev, cur), encodeCal(t, cal))
				}
				if after := encodeCal(t, cal); after != before {
					t.Fatalf("%s %s: not byte-stable:\n%s", name, version, after)
				}
			}
		}
	}
}

func TestEventEdits(t *testing.T) {
	cal := parseCal(t, sampleEvent)
	dev := deviceEvent(wire(t, eventNodes(eventItem(cal, me), syncOptions{}, "16.1")))
	dev.Subject = "Weekly planning, new name"
	dev.Start = dev.Start.Add(time.Hour)
	dev.End = dev.End.Add(time.Hour)
	dev.Reminder = 30
	if !mergeEvent(cal, dev, me, nil) {
		t.Fatal("no change")
	}
	out := encodeCal(t, cal)
	for _, want := range []string{"SUMMARY:Weekly planning\\, new name", "TRIGGER:-PT30M", "SEQUENCE:3", "X-EXAMPLE-KEEP:yes",
		"RRULE:FREQ=WEEKLY;BYDAY=MO,WE;COUNT=10", "SUMMARY:Weekly planning (moved)"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	it := eventItem(cal, me)
	if !it.Start.Equal(time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("start %v", it.Start)
	}
	// stable in turn
	again := encodeCal(t, cal)
	if mergeEvent(cal, deviceEvent(wire(t, eventNodes(it, syncOptions{}, "16.1"))), me, nil) || encodeCal(t, cal) != again {
		t.Fatal("the edited event is not stable")
	}
}

// A guest's device cannot rewrite the organizer's attendee list.
func TestEventGuestCannotChangeAttendees(t *testing.T) {
	cal := parseCal(t, sampleEvent)
	guest := "guest@example.org"
	dev := deviceEvent(wire(t, eventNodes(eventItem(cal, guest), syncOptions{}, "16.1")))
	dev.Attendees = dev.Attendees[:1]
	mergeEvent(cal, dev, guest, nil)
	if len(eventItem(cal, guest).Attendees) != 2 {
		t.Fatal("a guest removed an attendee")
	}
}

func TestNewEventFromADevice(t *testing.T) {
	cph, _ := time.LoadLocation("Europe/Copenhagen")
	start := time.Date(2026, 7, 1, 9, 0, 0, 0, cph)
	dev := calItem{Subject: "Lunch", Start: start, End: start.Add(time.Hour), TZ: blobFor(cph, 2026), Reminder: 10, Busy: 2, ResponseType: -1,
		Recur: &easRecur{Type: 0, Interval: 1, Occurrences: 3}, sent: map[string]bool{}}
	cal := newEvent(dev, me)
	if err := ical.Validate(cal); err != nil {
		t.Fatalf("%v\n%s", err, encodeCal(t, cal))
	}
	it := eventItem(cal, me)
	if it.Subject != "Lunch" || !it.Start.Equal(start) || it.Reminder != 10 || it.Recur == nil || it.Recur.Occurrences != 3 || it.UID == "" {
		t.Fatalf("%+v\n%s", it, encodeCal(t, cal))
	}
	if !strings.Contains(encodeCal(t, cal), "TZID=Europe/Copenhagen") {
		t.Fatalf("the zone is not named:\n%s", encodeCal(t, cal))
	}
}

func TestRecurrenceForms(t *testing.T) {
	start := time.Date(2026, 1, 15, 9, 0, 0, 0, time.UTC)
	sp := span{start: start, end: start.Add(time.Hour), loc: time.UTC, ok: true}
	for rule, typ := range map[string]int{
		"FREQ=DAILY;INTERVAL=2":               0,
		"FREQ=WEEKLY;BYDAY=TH":                1,
		"FREQ=MONTHLY;BYMONTHDAY=15":          2,
		"FREQ=MONTHLY;BYDAY=3TH":              3,
		"FREQ=YEARLY;BYMONTH=1;BYMONTHDAY=15": 5,
		"FREQ=YEARLY;BYMONTH=1;BYDAY=3TH":     6,
	} {
		r, err := ical.ParseRecur(rule)
		if err != nil {
			t.Fatal(err)
		}
		er := toEASRecur(r, sp)
		if er == nil || er.Type != typ {
			t.Fatalf("%s: %+v", rule, er)
		}
		back, err := ical.ParseRecur(er.rrule(false))
		if err != nil {
			t.Fatalf("%s -> %s: %v", rule, er.rrule(false), err)
		}
		if again := toEASRecur(back, sp); !sameRecur(er, again) {
			t.Fatalf("%s -> %s: %+v / %+v", rule, er.rrule(false), er, again)
		}
	}
	// a rule ActiveSync cannot say is not given
	for _, rule := range []string{"FREQ=HOURLY", "FREQ=MONTHLY;BYDAY=MO,TU", "FREQ=DAILY;BYHOUR=9,17"} {
		r, err := ical.ParseRecur(rule)
		if err != nil {
			t.Fatal(err)
		}
		if er := toEASRecur(r, sp); er != nil {
			t.Fatalf("%s: %+v", rule, er)
		}
	}
}

func TestTimeZoneBlob(t *testing.T) {
	for _, name := range []string{"Europe/Copenhagen", "America/New_York", "Australia/Sydney", "Asia/Tokyo", "UTC"} {
		loc, err := time.LoadLocation(name)
		if err != nil {
			t.Fatal(err)
		}
		b := blobFor(loc, 2026)
		raw, _ := base64.StdEncoding.DecodeString(b.encode())
		if len(raw) != tzBlobSize {
			t.Fatalf("%s: %d bytes", name, len(raw))
		}
		back, ok := decodeTZ(b.encode())
		if !ok || !sameRules(back, b) {
			t.Fatalf("%s: %+v / %+v", name, b, back)
		}
		// the blob gives the same offset as the zone through the year
		for d := 0; d < 365; d += 7 {
			at := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC).AddDate(0, 0, d)
			_, off := at.In(loc).Zone()
			if got := b.offsetAt(at); got != off {
				t.Fatalf("%s %v: %d, want %d", name, at, got, off)
			}
		}
		if iana := ianaFor(b, 2026); iana == "" && name != "UTC" {
			t.Fatalf("%s: no zone found for its own blob", name)
		}
	}
	for _, bad := range []string{"", "!!", base64.StdEncoding.EncodeToString(make([]byte, 100))} {
		if _, ok := decodeTZ(bad); ok {
			t.Fatalf("%q decoded", bad)
		}
	}
}

func FuzzDecodeTZ(f *testing.F) {
	cph, _ := time.LoadLocation("Europe/Copenhagen")
	f.Add(blobFor(cph, 2026).encode())
	f.Add(utcBlob.encode())
	f.Fuzz(func(t *testing.T, s string) {
		b, ok := decodeTZ(s)
		if !ok {
			return
		}
		at := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
		_ = b.offsetAt(at)
		_ = b.fromWall(b.wall(at))
		_ = ianaFor(b, 2026)
		if back, ok := decodeTZ(b.encode()); !ok || !sameRules(back, b) {
			t.Fatalf("%+v does not come back", b)
		}
	})
}

// FuzzMergeContact: whatever a device sends, the merge never panics, its card encodes, and the card it leaves is
// stable when sent back as it is now shown.
func FuzzMergeContact(f *testing.F) {
	f.Add("Contacts:FirstName", "Sam", "Contacts:Birthday", "1990-01-01T00:00:00.000Z")
	f.Add("Contacts:BusinessAddressStreet", "a;b\\,c", "Contacts:Email1Address", "x <y@example.com>")
	f.Add("Contacts:Categories", "a"+listSep+"b", "Contacts:Picture", "AAEC")
	f.Fuzz(func(t *testing.T, k1, v1, k2, v2 string) {
		c := parseCard(t, sampleCard)
		dev := deviceContact(wire(t, contactNodes(cardFields(c), syncOptions{})))
		dev[k1] = v1
		dev[k2] = v2
		mergeContact(c, dev, nil)
		b, err := c.Encode()
		if err != nil {
			return // a value no card can hold is refused when stored
		}
		c2, err := vcard.Parse(b)
		if err != nil {
			t.Fatalf("%v\n%s", err, b)
		}
		mergeContact(c2, deviceContact(wire(t, contactNodes(cardFields(c2), syncOptions{}))), nil)
		b2, _ := c2.Encode()
		c3, _ := vcard.Parse(b2)
		if mergeContact(c3, deviceContact(wire(t, contactNodes(cardFields(c3), syncOptions{}))), nil) {
			t.Fatalf("not stable after a second pass:\n%s", b2)
		}
	})
}

// FuzzMergeEvent: a device's event with any subject, times and recurrence never panics the merge, and what it leaves
// is stable.
func FuzzMergeEvent(f *testing.F) {
	f.Add("Moved", int64(3600), 1, 2, 5, true)
	f.Add("", int64(-86400), 0, 1, 0, false)
	f.Add("x\r\ny", int64(0), 6, 3, 2, true)
	f.Fuzz(func(t *testing.T, subject string, shift int64, rtype, interval, count int, allDay bool) {
		cal := parseCal(t, sampleEvent)
		dev := deviceEvent(wire(t, eventNodes(eventItem(cal, me), syncOptions{}, "16.1")))
		dev.Subject = subject
		dev.Start = dev.Start.Add(time.Duration(shift%(400*86400)) * time.Second)
		dev.End = dev.Start.Add(time.Hour)
		dev.AllDay = allDay
		dev.Recur = &easRecur{Type: rtype % 7, Interval: interval % 1000, Occurrences: count % 1000, DayOfWeek: 2, DayOfMonth: 7, WeekOfMonth: 1, MonthOfYear: 12}
		mergeEvent(cal, dev, me, nil)
		b, err := cal.Encode()
		if err != nil {
			return
		}
		cal2, err := ical.Parse(b)
		if err != nil {
			t.Fatalf("%v\n%s", err, b)
		}
		mergeEvent(cal2, deviceEvent(wire(t, eventNodes(eventItem(cal2, me), syncOptions{}, "16.1"))), me, nil)
		b2, _ := cal2.Encode()
		cal3, _ := ical.Parse(b2)
		if mergeEvent(cal3, deviceEvent(wire(t, eventNodes(eventItem(cal3, me), syncOptions{}, "16.1"))), me, nil) {
			t.Fatalf("not stable after a second pass:\n%s", b2)
		}
	})
}
