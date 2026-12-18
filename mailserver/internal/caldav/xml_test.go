package caldav

import (
	"encoding/xml"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/ical"
)

func TestParseXML(t *testing.T) {
	n, err := parseXML([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<!-- a comment -->
<propfind xmlns="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav"><prop><c:calendar-home-set/><x:a xmlns:x="urn:example:x">t&amp;u</x:a></prop></propfind>`))
	if err != nil {
		t.Fatal(err)
	}
	if !n.is(nsDAV, "propfind") || n.child(nsDAV, "prop") == nil {
		t.Fatalf("%+v", n)
	}
	prop := n.child(nsDAV, "prop")
	if !prop.Children[0].is(nsCalDAV, "calendar-home-set") || !prop.Children[1].is("urn:example:x", "a") || prop.Children[1].Text != "t&u" {
		t.Fatalf("%+v %+v", prop.Children[0], prop.Children[1])
	}

	deep := strings.Repeat("<a>", MaxXMLDepth+1) + strings.Repeat("</a>", MaxXMLDepth+1)
	many := "<a>" + strings.Repeat("<b/>", MaxXMLElements) + "</a>"
	for name, doc := range map[string]string{
		"doctype":         `<?xml version="1.0"?><!DOCTYPE a [<!ENTITY e "x">]><a>&e;</a>`,
		"unknown entity":  `<a>&e;</a>`,
		"external":        `<!DOCTYPE a SYSTEM "file:///etc/passwd"><a/>`,
		"mismatch":        `<a><b></a></b>`,
		"prefix mismatch": `<x:a xmlns:x="u" xmlns:y="u"></y:a>`,
		"unknown prefix":  `<x:a/>`,
		"two roots":       `<a/><b/>`,
		"text after root": `<a/>x`,
		"text before":     `x<a/>`,
		"unclosed":        `<a>`,
		"empty":           ``,
		"deep":            deep,
		"many":            many,
		"attributes":      `<a` + attrs(MaxXMLAttrs+1) + `/>`,
		"long text":       `<a>` + strings.Repeat("x", MaxXMLText+1) + `</a>`,
		"other charset":   `<?xml version="1.0" encoding="ISO-8859-1"?><a/>`,
		"not UTF-8":       "<a>\xff</a>",
		"proc inst":       `<a><?php x?></a>`,
		"empty xmlns":     `<x:a xmlns:x=""/>`,
	} {
		if _, err := parseXML([]byte(doc)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := parseXML([]byte(strings.Repeat(" ", MaxXMLBytes+1))); err == nil {
		t.Error("accepted a body beyond the limit")
	}
	at := strings.Repeat("<a>", MaxXMLDepth) + strings.Repeat("</a>", MaxXMLDepth)
	if _, err := parseXML([]byte(at)); err != nil {
		t.Errorf("refused nesting at the limit: %v", err)
	}
}

func attrs(n int) string {
	var b strings.Builder
	for i := 0; i < n; i++ {
		b.WriteString(" a")
		b.WriteString(strings.Repeat("b", i+1))
		b.WriteString(`="v"`)
	}
	return b.String()
}

func TestXMLWriter(t *testing.T) {
	x := newXMLWriter()
	x.open(dav("multistatus"), true)
	x.text(caldav("calendar-data"), "A&B<C>\"D\"\r\nE\tF")
	x.empty(xml.Name{Space: "urn:example:\"q\"", Local: "p"})
	x.close(dav("multistatus"))
	out := x.b.String()
	for _, want := range []string{`<C:calendar-data>A&amp;B&lt;C&gt;&quot;D&quot;&#xD;` + "\nE\tF</C:calendar-data>", `<x:p xmlns:x="urn:example:&quot;q&quot;"/>`} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in %s", want, out)
		}
	}
	// What we write, we read back the same.
	n, err := parseXML(x.b.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if got := n.child(nsCalDAV, "calendar-data").Text; got != "A&B<C>\"D\"\r\nE\tF" {
		t.Fatalf("read back %q", got)
	}
	if n.Children[1].Name.Space != `urn:example:"q"` {
		t.Fatalf("namespace %q", n.Children[1].Name.Space)
	}
}

func TestParseTarget(t *testing.T) {
	id := accA.Mailbox.ID
	for p, want := range map[string]target{
		"/dav":                                      {kind: kindRoot},
		"/dav/":                                     {kind: kindRoot},
		"/dav/principals/" + id + "/":               {kind: kindPrincipal, account: id},
		"/dav/principals/" + id:                     {kind: kindPrincipal, account: id},
		"/dav/calendars/" + id + "/":                {kind: kindHome, account: id},
		"/dav/calendars/" + id + "/work/":           {kind: kindCalendar, account: id, cal: "work"},
		"/dav/calendars/" + id + "/work":            {kind: kindCalendar, account: id, cal: "work"},
		"/dav/calendars/" + id + "/work/a%20b.ics":  {kind: kindObject, account: id, cal: "work", obj: "a b.ics"},
		"/dav/calendars/" + id + "/work/%C3%A6.ics": {kind: kindObject, account: id, cal: "work", obj: "æ.ics"},
	} {
		got, ok := parseTarget(p)
		if !ok || got != want {
			t.Errorf("%s: %+v %v, want %+v", p, got, ok, want)
		}
	}
	for _, p := range []string{
		"/davx", "/dav//", "/dav/principals/", "/dav/principals/not-an-id/", "/dav/calendars/" + strings.ToUpper(id) + "/",
		"/dav/calendars/" + id + "//", "/dav/calendars/" + id + "/work//x", "/dav/calendars/" + id + "/work/x/",
		"/dav/calendars/" + id + "/.hidden/", "/dav/calendars/" + id + "/w%2Fk/", "/dav/calendars/" + id + "/work/%2e%2e",
		"/dav/calendars/" + id + "/work/a%2Fb", "/dav/calendars/" + id + "/work/a%5Cb", "/dav/calendars/" + id + "/work/%0A",
		"/dav/calendars/" + id + "/work/%ff", "/dav/calendars/" + id + "/work/%zz", "/dav/calendars/" + id + "/work/" + strings.Repeat("x", 256),
		"/dav/calendars/" + id + "/" + strings.Repeat("w", 129) + "/", "/dav/calendars/" + id + "/work/a/b",
	} {
		if got, ok := parseTarget(p); ok {
			t.Errorf("%s: accepted as %+v", p, got)
		}
	}
}

func mustCal(t *testing.T, s string) *ical.Component {
	t.Helper()
	c, err := ical.Parse([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestSpans(t *testing.T) {
	utc := func(s string) int64 {
		dt, err := ical.ParseDateTime(s)
		if err != nil {
			t.Fatal(err)
		}
		return utcUnix(dt)
	}
	ev := func(lines ...string) *ical.Component {
		return mustCal(t, crlf("BEGIN:VCALENDAR\nVERSION:2.0\nPRODID:x\nBEGIN:VEVENT\nUID:u\nDTSTAMP:20261201T000000Z\n"+strings.Join(lines, "\n")+"\nEND:VEVENT\nEND:VCALENDAR\n"))
	}
	for name, c := range map[string]struct {
		cal   *ical.Component
		want  span
		exact bool
	}{
		"start and end":  {ev("DTSTART:20261210T100000Z", "DTEND:20261210T110000Z"), span{Start: utc("20261210T100000Z"), End: utc("20261210T110000Z")}, true},
		"duration":       {ev("DTSTART:20261210T100000Z", "DURATION:PT30M"), span{Start: utc("20261210T100000Z"), End: utc("20261210T103000Z")}, true},
		"instant":        {ev("DTSTART:20261210T100000Z"), span{Start: utc("20261210T100000Z"), End: utc("20261210T100000Z")}, true},
		"Berlin, winter": {ev("DTSTART;TZID=Europe/Berlin:20261210T100000", "DTEND;TZID=Europe/Berlin:20261210T110000"), span{Start: utc("20261210T090000Z"), End: utc("20261210T100000Z")}, true},
		"Berlin, summer": {ev("DTSTART;TZID=Europe/Berlin:20260610T100000", "DTEND;TZID=Europe/Berlin:20260610T110000"), span{Start: utc("20260610T080000Z"), End: utc("20260610T090000Z")}, true},
		// The night the clocks go forward in Berlin: 02:30 does not exist and is read with the offset before.
		"Berlin, the gap": {ev("DTSTART;TZID=Europe/Berlin:20260329T023000"), span{Start: utc("20260329T013000Z"), End: utc("20260329T013000Z")}, true},
		"floating":        {ev("DTSTART:20261210T100000", "DTEND:20261210T110000"), span{Start: utc("20261210T100000Z") - widen, End: utc("20261210T110000Z") + widen}, false},
		"unknown zone":    {ev("DTSTART;TZID=W. Europe Standard Time:20261210T100000"), span{Start: utc("20261210T100000Z") - widen, End: utc("20261210T100000Z") + widen + 1}, false},
		// Recurrences: the union of the instances, to the end of time only for a rule without end.
		"until":   {ev("DTSTART:20261201T080000Z", "DTEND:20261201T083000Z", "RRULE:FREQ=WEEKLY;UNTIL=20261222T080000Z"), span{Start: utc("20261201T080000Z"), End: utc("20261222T083000Z")}, false},
		"count":   {ev("DTSTART:20261201T080000Z", "DTEND:20261201T083000Z", "RRULE:FREQ=WEEKLY;COUNT=3"), span{Start: utc("20261201T080000Z"), End: utc("20261215T083000Z")}, false},
		"rdate":   {ev("DTSTART:20261201T080000Z", "RDATE:20261205T080000Z"), span{Start: utc("20261201T080000Z"), End: utc("20261205T080000Z")}, false},
		"forever": {ev("DTSTART:20261201T080000Z", "RRULE:FREQ=DAILY"), span{Start: utc("20261201T080000Z"), End: maxTime}, false},
		// An RDATE before DTSTART and an endless rule: from the RDATE on.
		"rdate before": {ev("DTSTART:20261201T080000Z", "RRULE:FREQ=DAILY", "RDATE:20261101T080000Z"), span{Start: utc("20261101T080000Z"), End: maxTime}, false},
		"no start":     {ev("SUMMARY:x"), always, true},
		// More work than allowed: every range.
		"limit": {ev("DTSTART:20260101T000000Z", "RRULE:FREQ=SECONDLY;COUNT=1000;BYMONTH=2;BYMONTHDAY=30"), always, false},
	} {
		got, exact := objectSpan(c.cal, "VEVENT")
		if got != c.want || exact != c.exact {
			t.Errorf("%s: %+v exact %v, want %+v exact %v", name, got, exact, c.want, c.exact)
		}
	}

	in := span{Start: 100, End: 200}
	for _, c := range []struct {
		s, e int64
		want bool
	}{{0, 100, false}, {0, 101, true}, {199, 300, true}, {200, 300, false}, {minTime, maxTime, true}} {
		if in.overlaps(c.s, c.e) != c.want {
			t.Errorf("[%d,%d): %v", c.s, c.e, !c.want)
		}
	}
	at := span{Start: 100, End: 100}
	if !at.overlaps(100, 101) || at.overlaps(0, 100) || at.overlaps(101, 200) {
		t.Error("an instant")
	}
	if (span{Never: true}).overlaps(minTime, maxTime) {
		t.Error("never matched")
	}
	if got := union(span{Never: true}, in); got != in {
		t.Errorf("union with never: %+v", got)
	}
	if ical.IANALocation("Local") != nil || ical.IANALocation("/etc/localtime") != nil || ical.IANALocation("../x") != nil || ical.IANALocation("Europe/Berlin") == nil {
		t.Error("a zone resolves that should not, or not one that should")
	}
}

func TestCheckResource(t *testing.T) {
	cal := mustCal(t, crlf("BEGIN:VCALENDAR\nVERSION:2.0\nPRODID:x\nBEGIN:VTIMEZONE\nTZID:Z\nBEGIN:STANDARD\nDTSTART:19700101T000000\nTZOFFSETFROM:+0000\nTZOFFSETTO:+0000\nEND:STANDARD\nEND:VTIMEZONE\nBEGIN:VEVENT\nUID:r\nDTSTAMP:20261201T000000Z\nDTSTART:20261211T100000Z\nRRULE:FREQ=DAILY\nEND:VEVENT\nBEGIN:VEVENT\nUID:r\nDTSTAMP:20261201T000000Z\nDTSTART:20261212T110000Z\nRECURRENCE-ID:20261212T100000Z\nEND:VEVENT\nBEGIN:X-THING\nEND:X-THING\nEND:VCALENDAR\n"))
	comp, uid, err := checkResource(cal, []string{"VEVENT"})
	if err != nil || comp != "VEVENT" || uid != "r" {
		t.Fatalf("%s %s %v", comp, uid, err)
	}
}
