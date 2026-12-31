// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/ical"
)

// The conversion of a to-do (#781): VTODO to the Tasks class and back, as pim_conv_test.go does for events.

// appleTodo is a reminder as the iPhone's Reminders keeps it over CalDAV: a date, a priority, an alarm at a time,
// categories and a property ActiveSync has no field for.
const appleTodo = "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//Apple Inc.//iOS 18.0//EN\r\nBEGIN:VTODO\r\n" +
	"UID:7F1C2D3E-0000-4000-8000-000000000001\r\nDTSTAMP:20261210T080000Z\r\nCREATED:20261210T080000Z\r\n" +
	"LAST-MODIFIED:20261210T080000Z\r\nSUMMARY:Buy milk\r\nDESCRIPTION:Two litres\\, organic\r\n" +
	"DUE;VALUE=DATE:20270106\r\nPRIORITY:1\r\nCATEGORIES:Errands,Home\r\nSTATUS:NEEDS-ACTION\r\n" +
	"X-APPLE-SORT-ORDER:12\r\nBEGIN:VALARM\r\nACTION:DISPLAY\r\nDESCRIPTION:Reminder\r\n" +
	"TRIGGER;VALUE=DATE-TIME:20270106T080000Z\r\nEND:VALARM\r\nEND:VTODO\r\nEND:VCALENDAR\r\n"

var taskNow = time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)

func TestTaskFromVTODO(t *testing.T) {
	it := taskOf(parseCal(t, appleTodo))
	if it.Subject != "Buy milk" || it.Body != "Two litres, organic" || it.Importance != 2 || it.Complete ||
		!it.Due.DateOnly || !it.Due.Local.Equal(time.Date(2027, 1, 6, 0, 0, 0, 0, time.UTC)) || !it.Start.none() ||
		!it.Reminder.Equal(time.Date(2027, 1, 6, 8, 0, 0, 0, time.UTC)) || strings.Join(it.Categories, ",") != "Errands,Home" {
		t.Fatalf("%+v", it)
	}
	d := taskNodes(it, syncOptions{})
	want := map[string]string{"Tasks:Subject": "Buy milk", "Tasks:DueDate": "2027-01-06T00:00:00.000Z", "Tasks:UtcDueDate": "2027-01-06T00:00:00.000Z",
		"Tasks:Importance": "2", "Tasks:Complete": "0", "Tasks:ReminderSet": "1", "Tasks:ReminderTime": "2027-01-06T08:00:00.000Z", "Tasks:Sensitivity": "0"}
	for k, v := range want {
		if got := d.ChildText(k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
	if d.Child("Tasks:StartDate") != nil || d.Child("Tasks:Recurrence") != nil || len(d.Child("Tasks:Categories").Children) != 2 ||
		d.Child("AirSyncBase:Body").ChildText("AirSyncBase:Data") != "Two litres, organic" {
		t.Fatalf("%+v", d)
	}
	// A time in a zone: the instant in UTC, the wall clock as the local form.
	zoned := strings.Replace(appleTodo, "DUE;VALUE=DATE:20270106", "DUE;TZID=Europe/Copenhagen:20270106T170000", 1)
	it = taskOf(parseCal(t, zoned))
	if it.Due.DateOnly || !it.Due.UTC.Equal(time.Date(2027, 1, 6, 16, 0, 0, 0, time.UTC)) || !it.Due.Local.Equal(time.Date(2027, 1, 6, 17, 0, 0, 0, time.UTC)) {
		t.Fatalf("%+v", it.Due)
	}
	// Completed, low, private; an alarm relative to the due time.
	done := strings.NewReplacer("STATUS:NEEDS-ACTION", "STATUS:COMPLETED\r\nCOMPLETED:20261211T090000Z\r\nCLASS:PRIVATE", "PRIORITY:1", "PRIORITY:9",
		"TRIGGER;VALUE=DATE-TIME:20270106T080000Z", "TRIGGER;RELATED=END:-PT1H").Replace(zoned)
	it = taskOf(parseCal(t, done))
	if !it.Complete || !it.Completed.Equal(time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)) || it.Importance != 0 || it.Sensitivity != 2 ||
		!it.Reminder.Equal(time.Date(2027, 1, 6, 15, 0, 0, 0, time.UTC)) {
		t.Fatalf("%+v", it)
	}
	if d := taskNodes(it, syncOptions{}); d.ChildText("Tasks:Complete") != "1" || d.ChildText("Tasks:DateCompleted") != "2026-12-11T09:00:00.000Z" {
		t.Fatalf("%+v", d)
	}
}

// A task a device sends back as it was shown changes nothing; each field it changes is written, and what it has no
// field for stays.
func TestTaskMerge(t *testing.T) {
	for _, src := range []string{appleTodo, strings.Replace(appleTodo, "DUE;VALUE=DATE:20270106", "DUE;TZID=Europe/Copenhagen:20270106T170000", 1)} {
		cal := parseCal(t, src)
		dev := deviceTask(taskNodes(taskOf(cal), syncOptions{}))
		if changed, _ := mergeTask(cal, dev, nil, taskNow); changed {
			out, _ := cal.Encode()
			t.Fatalf("unchanged task rewritten:\n%s", out)
		}
	}
	cal := parseCal(t, appleTodo)
	app := taskNodes(taskOf(cal), syncOptions{})
	app.Child("Tasks:Subject").Text = "Buy oat milk"
	app.Child("Tasks:Complete").Text = "1"
	app.Children = append(app.Children, T("Tasks:DateCompleted", "2026-12-11T10:00:00.000Z"))
	app.Child("Tasks:Importance").Text = "1"
	app.Child("Tasks:DueDate").Text = "2027-01-08T00:00:00.000Z"
	app.Child("Tasks:UtcDueDate").Text = "2027-01-07T23:00:00.000Z"
	app.Child("Tasks:ReminderTime").Text = "2027-01-08T07:30:00.000Z"
	changed, done := mergeTask(cal, deviceTask(app), nil, taskNow)
	out, _ := cal.Encode()
	s := string(out)
	if !changed || done != nil {
		t.Fatalf("%v %v", changed, done)
	}
	for _, want := range []string{"SUMMARY:Buy oat milk", "STATUS:COMPLETED", "COMPLETED:20261211T100000Z", "PERCENT-COMPLETE:100", "DUE;VALUE=DATE:20270108",
		"TRIGGER;VALUE=DATE-TIME:20270108T073000Z", "X-APPLE-SORT-ORDER:12", "DESCRIPTION:Two litres\\, organic", "CATEGORIES:Errands,Home", "LAST-MODIFIED:20261211T120000Z"} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in\n%s", want, s)
		}
	}
	if strings.Contains(s, "PRIORITY") || strings.Contains(s, "NEEDS-ACTION") {
		t.Fatalf("%s", s)
	}
	// Left out: the body stays; a reminder, the categories and the due date go; one the device does not support stays.
	cal = parseCal(t, appleTodo)
	app = E("AirSync:ApplicationData", T("Tasks:Subject", "Buy milk"), T("Tasks:Importance", "2"), T("Tasks:Complete", "0"), T("Tasks:ReminderSet", "0"))
	mergeTask(cal, deviceTask(app), map[string]bool{"Tasks:Subject": true, "Tasks:ReminderTime": true, "Tasks:Categories": true}, taskNow)
	out, _ = cal.Encode()
	s = string(out)
	if !strings.Contains(s, "DESCRIPTION:") || strings.Contains(s, "VALARM") || strings.Contains(s, "CATEGORIES") || !strings.Contains(s, "DUE;VALUE=DATE:20270106") {
		t.Fatalf("%s", s)
	}
}

// A task added on a device: a VTODO with a UID, its fields, a time written in UTC and a date as a date.
func TestNewTask(t *testing.T) {
	app := E("AirSync:ApplicationData", E("AirSyncBase:Body", T("AirSyncBase:Type", "1"), T("AirSyncBase:Data", "call back")),
		T("Tasks:Subject", "Phone the bank"), T("Tasks:Importance", "0"), T("Tasks:UtcDueDate", "2027-01-05T14:30:00.000Z"),
		T("Tasks:DueDate", "2027-01-05T15:30:00.000Z"), T("Tasks:StartDate", "2027-01-04T00:00:00.000Z"), T("Tasks:UtcStartDate", "2027-01-03T23:00:00.000Z"),
		T("Tasks:ReminderSet", "1"), T("Tasks:ReminderTime", "2027-01-05T13:30:00.000Z"), T("Tasks:Sensitivity", "3"), T("Tasks:Complete", "0"),
		E("Tasks:Categories", T("Tasks:Category", "Money")))
	out, err := newTask(deviceTask(app), taskNow).Encode()
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	for _, want := range []string{"BEGIN:VTODO", "UID:", "DTSTAMP:20261211T120000Z", "SUMMARY:Phone the bank", "DESCRIPTION:call back", "PRIORITY:9",
		// a date start with a timed due: both times (RFC 5545), the start the instant of the device's midnight
		"DUE:20270105T143000Z", "DTSTART:20270103T230000Z", "TRIGGER;VALUE=DATE-TIME:20270105T133000Z", "CLASS:CONFIDENTIAL", "CATEGORIES:Money", "STATUS:NEEDS-ACTION"} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in\n%s", want, s)
		}
	}
	if err := ical.Validate(parseCal(t, s)); err != nil {
		t.Fatal(err)
	}
	// Added complete: completed as it is.
	app = E("AirSync:ApplicationData", T("Tasks:Subject", "Done already"), T("Tasks:Complete", "1"), T("Tasks:DateCompleted", "2026-12-10T10:00:00.000Z"))
	out, _ = newTask(deviceTask(app), taskNow).Encode()
	if !strings.Contains(string(out), "COMPLETED:20261210T100000Z") || !strings.Contains(string(out), "STATUS:COMPLETED") {
		t.Fatalf("%s", out)
	}
}

// A recurring task is shown with its Recurrence; completing it keeps the occurrence as a completed task and moves
// the task on, its COUNT one less; completing the last occurrence completes the task.
func TestTaskRecurrence(t *testing.T) {
	src := strings.Replace(appleTodo, "DUE;VALUE=DATE:20270106", "DTSTART;VALUE=DATE:20270104\r\nDUE;VALUE=DATE:20270105\r\nRRULE:FREQ=WEEKLY;BYDAY=MO;COUNT=3", 1)
	cal := parseCal(t, src)
	it := taskOf(cal)
	if it.Recur == nil || it.Recur.Type != 1 || it.Recur.DayOfWeek != 2 || it.Recur.Occurrences != 3 || !it.RecurStart.Equal(time.Date(2027, 1, 4, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("%+v %+v", it, it.Recur)
	}
	r := taskNodes(it, syncOptions{}).Child("Tasks:Recurrence")
	if r.ChildText("Tasks:Recurrence_Type") != "1" || r.ChildText("Tasks:Recurrence_Start") != "2027-01-04T00:00:00.000Z" || r.ChildText("Tasks:Recurrence_Occurrences") != "3" {
		t.Fatalf("%+v", r)
	}
	app := taskNodes(it, syncOptions{})
	app.Child("Tasks:Complete").Text = "1"
	changed, done := mergeTask(cal, deviceTask(app), nil, taskNow)
	if !changed || done == nil {
		t.Fatalf("%v %v", changed, done)
	}
	out, _ := cal.Encode()
	copyOut, _ := done.Encode()
	s, c := string(out), string(copyOut)
	if !strings.Contains(s, "DTSTART;VALUE=DATE:20270111") || !strings.Contains(s, "DUE;VALUE=DATE:20270112") || !strings.Contains(s, "COUNT=2") || !strings.Contains(s, "STATUS:NEEDS-ACTION") {
		t.Fatalf("moved on:\n%s", s)
	}
	if strings.Contains(c, "RRULE") || !strings.Contains(c, "STATUS:COMPLETED") || !strings.Contains(c, "DTSTART;VALUE=DATE:20270104") || strings.Contains(c, "7F1C2D3E-0000-4000-8000-000000000001") {
		t.Fatalf("copy:\n%s", c)
	}
	// The last occurrence.
	last := parseCal(t, strings.Replace(src, "COUNT=3", "COUNT=1", 1))
	app = taskNodes(taskOf(last), syncOptions{})
	app.Child("Tasks:Complete").Text = "1"
	if changed, done := mergeTask(last, deviceTask(app), nil, taskNow); !changed || done != nil {
		t.Fatalf("%v %v", changed, done)
	}
	out, _ = last.Encode()
	if !strings.Contains(string(out), "STATUS:COMPLETED") {
		t.Fatalf("%s", out)
	}
	// A device's new recurrence on a task without a start: DTSTART is added from the recurrence's start.
	plain := parseCal(t, appleTodo)
	app = taskNodes(taskOf(plain), syncOptions{})
	app.Children = append(app.Children, E("Tasks:Recurrence", T("Tasks:Recurrence_Type", "0"), T("Tasks:Recurrence_Start", "2027-01-06T00:00:00.000Z"), T("Tasks:Recurrence_Interval", "2")))
	mergeTask(plain, deviceTask(app), nil, taskNow)
	out, _ = plain.Encode()
	if !strings.Contains(string(out), "DTSTART;VALUE=DATE:20270106") || !strings.Contains(string(out), "RRULE:FREQ=DAILY;INTERVAL=2") {
		t.Fatalf("%s", out)
	}
}

// FuzzTaskConversion: any to-do reads, renders and is read back from a device without a panic, and sent back as it
// was shown it is not changed. Any device ApplicationData makes a to-do that parses.
func FuzzTaskConversion(f *testing.F) {
	f.Add(appleTodo, "Subject", "2027-01-06T00:00:00.000Z")
	f.Add(strings.Replace(appleTodo, "DUE;VALUE=DATE:20270106", "DTSTART;TZID=Europe/Oslo:20270104T090000\r\nDUE:20270105T100000Z\r\nRRULE:FREQ=MONTHLY;BYDAY=-1FR;UNTIL=20271231T000000Z", 1), "x", "nope")
	f.Add(strings.Replace(appleTodo, "TRIGGER;VALUE=DATE-TIME:20270106T080000Z", "TRIGGER:-P99999999D", 1), "", "20270105T100000Z")
	f.Add("BEGIN:VCALENDAR\r\nBEGIN:VTODO\r\nUID:a\r\nRRULE:FREQ=YEARLY;INTERVAL=5000\r\nDTSTART:00010101T000000Z\r\nEND:VTODO\r\nEND:VCALENDAR\r\n", "\x00", "9999-12-31T23:59:59.000Z")
	f.Fuzz(func(t *testing.T, src, subject, date string) {
		if cal, err := ical.Parse([]byte(src)); err == nil && todoMaster(cal) != nil {
			before, _ := cal.Encode()
			dev := deviceTask(taskNodes(taskOf(cal), syncOptions{}))
			if changed, _ := mergeTask(cal, dev, nil, taskNow); changed {
				after, _ := cal.Encode()
				t.Fatalf("unchanged task rewritten:\n%s\n%s", before, after)
			}
		}
		app := E("AirSync:ApplicationData", T("Tasks:Subject", subject), T("Tasks:DueDate", date), T("Tasks:UtcStartDate", date),
			T("Tasks:ReminderSet", "1"), T("Tasks:ReminderTime", date), E("Tasks:Categories", T("Tasks:Category", subject)),
			E("Tasks:Recurrence", T("Tasks:Recurrence_Type", "1"), T("Tasks:Recurrence_Start", date), T("Tasks:Recurrence_DayOfWeek", "4"), T("Tasks:Recurrence_Until", date)))
		out, err := newTask(deviceTask(app), taskNow).Encode()
		if err != nil {
			return
		}
		if c, err := ical.Parse(out); err != nil || todoMaster(c) == nil {
			t.Fatalf("%v\n%s", err, out)
		}
	})
}
