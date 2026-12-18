package ical

import (
	"errors"
	"strings"
	"testing"
)

const alarm = "BEGIN:VALARM\r\nACTION:DISPLAY\r\nDESCRIPTION:Reminder\r\nTRIGGER:-PT15M\r\nEND:VALARM\r\n"

func TestValidateRules(t *testing.T) {
	s := sample()
	timezone := s[strings.Index(s, "BEGIN:VTIMEZONE"):strings.Index(s, "BEGIN:VEVENT")]
	cases := []struct {
		name, in, path, reason string
	}{
		{"no PRODID", mustReplace(t, s, "PRODID:-//Example//Calendar 1.0//EN\r\n", ""), "VCALENDAR", "needs exactly one PRODID"},
		{"two VERSIONs", mustReplace(t, s, "VERSION:2.0\r\n", "VERSION:2.0\r\nVERSION:2.0\r\n"), "VCALENDAR", "needs exactly one VERSION"},
		{"VERSION 1.0", mustReplace(t, s, "VERSION:2.0", "VERSION:1.0"), "VCALENDAR", "VERSION must be 2.0"},
		{"another calendar scale", mustReplace(t, s, "CALSCALE:GREGORIAN", "CALSCALE:JULIAN"), "VCALENDAR", "only CALSCALE:GREGORIAN"},
		{"no components", "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:x\r\nEND:VCALENDAR\r\n", "VCALENDAR", "without components"},
		{"event without UID", mustReplace(t, s, "UID:20261208T120000Z-1@example.com\r\n", ""), "VCALENDAR/VEVENT#1", "needs exactly one UID"},
		{"UID too long", mustReplace(t, s, "UID:todo-1@example.com", "UID:"+strings.Repeat("u", MaxUIDBytes+1)), "VCALENDAR/VTODO#1", "UID"},
		{"two SUMMARY", mustReplace(t, s, "SUMMARY:Weekly", "SUMMARY:x\r\nSUMMARY:Weekly"), "VCALENDAR/VEVENT#1", "more than one SUMMARY"},
		{"two RRULE", mustReplace(t, s, "RRULE:FREQ=WEEKLY", "RRULE:FREQ=DAILY\r\nRRULE:FREQ=WEEKLY"), "VCALENDAR/VEVENT#1", "more than one RRULE"},
		{"DTEND before DTSTART", mustReplace(t, s, "DTEND;TZID=Europe/Berlin:20261210T110000", "DTEND;TZID=Europe/Berlin:20261210T090000"), "VCALENDAR/VEVENT#1", "DTEND before DTSTART"},
		{"DTEND a date", mustReplace(t, s, "DTEND;TZID=Europe/Berlin:20261210T110000", "DTEND;VALUE=DATE:20261211"), "VCALENDAR/VEVENT#1", "not both dates"},
		{"DTEND and DURATION", mustReplace(t, s, "SUMMARY:Weekly", "DURATION:PT1H\r\nSUMMARY:Weekly"), "VCALENDAR/VEVENT#1", "DTEND and DURATION together"},
		{"DTSTAMP local", mustReplace(t, s, "DTSTAMP:20261208T120000Z\r\nDTSTART", "DTSTAMP:20261208T120000\r\nDTSTART"), "VCALENDAR/VEVENT#1", "DTSTAMP: must be in UTC"},
		{"DTSTAMP a date", mustReplace(t, s, "DTSTAMP:20261208T120000Z\r\nDTSTART", "DTSTAMP;VALUE=DATE:20261208\r\nDTSTART"), "VCALENDAR/VEVENT#1", "must be a date-time"},
		{"TZID and Z", mustReplace(t, s, "DTSTART;TZID=Europe/Berlin:20261210T100000", "DTSTART;TZID=Europe/Berlin:20261210T100000Z"), "VCALENDAR/VEVENT#1", "TZID on a date or a UTC time"},
		{"bad EXDATE", mustReplace(t, s, "20261231T100000", "20261231"), "VCALENDAR/VEVENT#1", "EXDATE"},
		{"numbered BYDAY in WEEKLY", mustReplace(t, s, "BYDAY=TH;", "BYDAY=1TH;"), "VCALENDAR/VEVENT#1", "RRULE: a numbered BYDAY"},
		{"UNTIL a date", mustReplace(t, s, "UNTIL=20270311T090000Z", "UNTIL=20270311"), "VCALENDAR/VEVENT#1", "UNTIL and DTSTART"},
		{"STATUS of another component", mustReplace(t, s, "STATUS:NEEDS-ACTION", "STATUS:DRAFT"), "VCALENDAR/VTODO#1", "a STATUS this component cannot have"},
		{"PRIORITY 10", mustReplace(t, s, "PRIORITY:1", "PRIORITY:10"), "VCALENDAR/VTODO#1", "PRIORITY: out of range"},
		{"PERCENT-COMPLETE 101", mustReplace(t, s, "PERCENT-COMPLETE:0", "PERCENT-COMPLETE:101"), "VCALENDAR/VTODO#1", "PERCENT-COMPLETE"},
		{"SEQUENCE negative", mustReplace(t, s, "PRIORITY:1", "SEQUENCE:-1"), "VCALENDAR/VTODO#1", "SEQUENCE"},
		{"DUE and DURATION", mustReplace(t, s, "PRIORITY:1", "DTSTART;VALUE=DATE:20261201\r\nDURATION:P1D"), "VCALENDAR/VTODO#1", "DUE and DURATION together"},
		{"DUE before DTSTART", mustReplace(t, s, "PRIORITY:1", "DTSTART;VALUE=DATE:20261216"), "VCALENDAR/VTODO#1", "DUE before DTSTART"},
		{"TRANSP", mustReplace(t, s, "CATEGORIES:", "TRANSP:SOLID\r\nCATEGORIES:"), "VCALENDAR/VEVENT#1", "TRANSP"},
		{"GEO out of range", mustReplace(t, s, "CATEGORIES:", "GEO:91;0\r\nCATEGORIES:"), "VCALENDAR/VEVENT#1", "GEO out of range"},
		{"GEO not numbers", mustReplace(t, s, "CATEGORIES:", "GEO:NaN;0\r\nCATEGORIES:"), "VCALENDAR/VEVENT#1", "GEO"},
		{"display alarm without text", mustReplace(t, s, "DESCRIPTION:Reminder\r\n", ""), "VCALENDAR/VEVENT#1/VALARM#1", "needs DESCRIPTION"},
		{"alarm DURATION alone", mustReplace(t, s, "TRIGGER:-PT15M", "TRIGGER:-PT15M\r\nDURATION:PT5M"), "VCALENDAR/VEVENT#1/VALARM#1", "DURATION and REPEAT go together"},
		{"absolute trigger local", mustReplace(t, s, "TRIGGER:-PT15M", "TRIGGER;VALUE=DATE-TIME:20261210T090000"), "VCALENDAR/VEVENT#1/VALARM#1", "must be in UTC"},
		{"bad trigger", mustReplace(t, s, "TRIGGER:-PT15M", "TRIGGER:-15M"), "VCALENDAR/VEVENT#1/VALARM#1", "TRIGGER"},
		{"email alarm without attendee", mustReplace(t, s, "ACTION:DISPLAY", "ACTION:EMAIL\r\nSUMMARY:s"), "VCALENDAR/VEVENT#1/VALARM#1", "needs ATTENDEE"},
		{"alarm without TRIGGER", mustReplace(t, s, "TRIGGER:-PT15M\r\n", ""), "VCALENDAR/VEVENT#1/VALARM#1", "needs exactly one TRIGGER"},
		{"alarm in a calendar", mustReplace(t, s, "END:VCALENDAR", alarm+"END:VCALENDAR"), "VCALENDAR/VALARM#1", "VALARM cannot be inside VCALENDAR"},
		{"alarm in a journal", mustReplace(t, s, "END:VCALENDAR", "BEGIN:VJOURNAL\r\nUID:j\r\nDTSTAMP:20261208T120000Z\r\n"+alarm+"END:VJOURNAL\r\nEND:VCALENDAR"), "VCALENDAR/VJOURNAL#1/VALARM#1", "VALARM cannot be inside VJOURNAL"},
		{"event in an event", mustReplace(t, s, "BEGIN:VALARM", "BEGIN:VEVENT\r\nEND:VEVENT\r\nBEGIN:VALARM"), "VCALENDAR/VEVENT#1/VEVENT#1", "VEVENT cannot be inside VEVENT"},
		{"event in an unknown component", mustReplace(t, s, "END:VCALENDAR", "BEGIN:X-WRAP\r\nBEGIN:VEVENT\r\nEND:VEVENT\r\nEND:X-WRAP\r\nEND:VCALENDAR"), "VCALENDAR/X-WRAP#1/VEVENT#1", "VEVENT cannot be inside X-WRAP"},
		{"bad offset", mustReplace(t, s, "TZOFFSETTO:+0200", "TZOFFSETTO:+2500"), "VCALENDAR/VTIMEZONE#1/DAYLIGHT#1", "TZOFFSETTO"},
		{"observance in UTC", mustReplace(t, s, "DTSTART:19701025T030000", "DTSTART:19701025T030000Z"), "VCALENDAR/VTIMEZONE#1/STANDARD#1", "local date-time"},
		{"observance without offset", mustReplace(t, s, "TZOFFSETFROM:+0200\r\n", ""), "VCALENDAR/VTIMEZONE#1/STANDARD#1", "needs exactly one TZOFFSETFROM"},
		{"time zone without observance", mustReplace(t, s, timezone, "BEGIN:VTIMEZONE\r\nTZID:X\r\nEND:VTIMEZONE\r\n"), "VCALENDAR/VTIMEZONE#1", "without STANDARD or DAYLIGHT"},
		{"time zone twice", mustReplace(t, s, timezone, timezone+timezone), "VCALENDAR/VTIMEZONE#2", "same TZID"},
		{"event without DTSTART", wrap("VERSION:2.0\r\nPRODID:x\r\nBEGIN:VEVENT\r\nUID:a\r\nDTSTAMP:20261208T120000Z\r\nEND:VEVENT\r\n"), "VCALENDAR/VEVENT#1", "needs DTSTART"},
		{"RRULE without DTSTART", wrap("VERSION:2.0\r\nPRODID:x\r\nMETHOD:REQUEST\r\nBEGIN:VEVENT\r\nUID:a\r\nDTSTAMP:20261208T120000Z\r\nRRULE:FREQ=DAILY\r\nEND:VEVENT\r\n"), "VCALENDAR/VEVENT#1", "RRULE without DTSTART"},
		{"hours after a date", wrap("VERSION:2.0\r\nPRODID:x\r\nBEGIN:VEVENT\r\nUID:a\r\nDTSTAMP:20261208T120000Z\r\nDTSTART;VALUE=DATE:20261210\r\nDURATION:PT1H\r\nEND:VEVENT\r\n"), "VCALENDAR/VEVENT#1", "DURATION of hours"},
		{"free/busy local", wrap("VERSION:2.0\r\nPRODID:x\r\nBEGIN:VFREEBUSY\r\nUID:a\r\nDTSTAMP:20261208T120000Z\r\nFREEBUSY:20261210T100000/PT1H\r\nEND:VFREEBUSY\r\n"), "VCALENDAR/VFREEBUSY#1", "must be in UTC"},
		{"free/busy DTSTART local", wrap("VERSION:2.0\r\nPRODID:x\r\nBEGIN:VFREEBUSY\r\nUID:a\r\nDTSTAMP:20261208T120000Z\r\nDTSTART:20261210T100000\r\nEND:VFREEBUSY\r\n"), "VCALENDAR/VFREEBUSY#1", "DTSTART must be in UTC"},
		{"RDATE period with TZID on UTC", mustReplace(t, s, "CATEGORIES:", "RDATE;VALUE=PERIOD;TZID=Europe/Berlin:20261210T100000Z/PT1H\r\nCATEGORIES:"), "VCALENDAR/VEVENT#1", "RDATE"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := Validate(mustParse(t, c.in))
			var p *Problem
			if !errors.As(err, &p) {
				t.Fatalf("want a problem, got %v", err)
			}
			if p.Path != c.path || !strings.Contains(p.Reason, c.reason) {
				t.Errorf("%s: %s, want %s: %s", p.Path, p.Reason, c.path, c.reason)
			}
		})
	}
}

func TestValidateAccepts(t *testing.T) {
	head := "VERSION:2.0\r\nPRODID:x\r\n"
	for name, in := range map[string]string{
		"sample":                 sample(),
		"METHOD without DTSTART": wrap(head + "METHOD:REQUEST\r\nBEGIN:VEVENT\r\nUID:a\r\nDTSTAMP:20261208T120000Z\r\nEND:VEVENT\r\n"),
		"all-day event": wrap(head + "BEGIN:VEVENT\r\nUID:a\r\nDTSTAMP:20261208T120000Z\r\nDTSTART;VALUE=DATE:20261210\r\nDURATION:P1D\r\n" +
			"RRULE:FREQ=YEARLY;UNTIL=20301210\r\nEND:VEVENT\r\n"),
		"zero-length event":    wrap(head + "BEGIN:VEVENT\r\nUID:a\r\nDTSTAMP:20261208T120000Z\r\nDTSTART:20261210T100000Z\r\nDTEND:20261210T100000Z\r\nEND:VEVENT\r\n"),
		"ends in another zone": wrap(head + "BEGIN:VEVENT\r\nUID:a\r\nDTSTAMP:20261208T120000Z\r\nDTSTART;TZID=A:20261210T100000\r\nDTEND;TZID=B:20261210T090000\r\nEND:VEVENT\r\n"),
		"unknown components kept": wrap(head + "BEGIN:X-THING\r\nBEGIN:X-INNER\r\nX:1\r\nEND:X-INNER\r\nEND:X-THING\r\n" +
			"BEGIN:VEVENT\r\nUID:a\r\nDTSTAMP:20261208T120000Z\r\nDTSTART:20261210T100000Z\r\nBEGIN:VLOCATION\r\nUID:l\r\nEND:VLOCATION\r\nEND:VEVENT\r\n"),
		"journal with two descriptions": wrap(head + "BEGIN:VJOURNAL\r\nUID:j\r\nDTSTAMP:20261208T120000Z\r\nDESCRIPTION:a\r\nDESCRIPTION:b\r\nSTATUS:final\r\nEND:VJOURNAL\r\n"),
		"free/busy": wrap(head + "BEGIN:VFREEBUSY\r\nUID:a\r\nDTSTAMP:20261208T120000Z\r\nDTSTART:20261210T000000Z\r\nDTEND:20261211T000000Z\r\n" +
			"FREEBUSY;FBTYPE=BUSY:20261210T100000Z/PT1H,20261210T140000Z/20261210T150000Z\r\nEND:VFREEBUSY\r\n"),
		"email and audio alarms": wrap(head + "BEGIN:VTODO\r\nUID:t\r\nDTSTAMP:20261208T120000Z\r\nDTSTART:20261210T100000Z\r\n" +
			"BEGIN:VALARM\r\nACTION:EMAIL\r\nTRIGGER;RELATED=END:PT0S\r\nSUMMARY:s\r\nDESCRIPTION:d\r\nATTENDEE:mailto:one@example.com\r\nEND:VALARM\r\n" +
			"BEGIN:VALARM\r\nACTION:AUDIO\r\nTRIGGER;VALUE=DATE-TIME:20261210T090000Z\r\nDURATION:PT5M\r\nREPEAT:2\r\nATTACH:https://example.com/a.wav\r\nEND:VALARM\r\nEND:VTODO\r\n"),
		"RDATE periods": wrap(head + "BEGIN:VEVENT\r\nUID:a\r\nDTSTAMP:20261208T120000Z\r\nDTSTART:20261210T100000Z\r\n" +
			"RDATE;VALUE=PERIOD:20261211T100000Z/PT1H\r\nRDATE:20261212T100000Z,20261213T100000Z\r\nGEO:55.6761;12.5683\r\nEND:VEVENT\r\n"),
	} {
		if err := Validate(mustParse(t, in)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := Validate(nil); err == nil {
		t.Error("nil accepted")
	}
	if err := Validate(&Component{Name: "VEVENT"}); err == nil {
		t.Error("a VEVENT accepted as a calendar")
	}
}

func TestProblemText(t *testing.T) {
	err := Validate(mustParse(t, mustReplace(t, sample(), "PRIORITY:1", "PRIORITY:secret-value")))
	if err == nil || strings.Contains(err.Error(), "secret-value") {
		t.Fatalf("got %v", err)
	}
	if !strings.HasPrefix(err.Error(), "ical: invalid: VCALENDAR/VTODO#1: PRIORITY: ") {
		t.Error(err)
	}
}
