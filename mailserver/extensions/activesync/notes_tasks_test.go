// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/applenote"
	"github.com/sitepointsystems/mailkern-server/mailserver/ext"
	"github.com/sitepointsystems/mailkern-server/mailserver/ext/hosttest"
)

// Notes and tasks (#781): recorded exchanges through the handler against the one notes store (the IMAP messages in
// Apple's format, which IMAP serves as they are and JMAP reads as Note objects) and the CalDAV to-dos.

// appleNoteMsg is a note as the Notes app appends it over IMAP.
const appleNoteMsg = "Date: Wed, 9 Dec 2026 12:00:00 +0100\r\n" +
	"From: phone@mail.example.com\r\n" +
	"X-Uniform-Type-Identifier: com.apple.mail-note\r\n" +
	"Content-Type: text/html;\r\n\tcharset=utf-8\r\n" +
	"Content-Transfer-Encoding: 7bit\r\n" +
	"Mime-Version: 1.0 (Mac OS X Notes 4.11 \\(2817.100.1\\))\r\n" +
	"X-Universally-Unique-Identifier: 5E4A5C1B-1B7C-4C36-9C54-2A1D3F6B8E01\r\n" +
	"X-Mail-Created-Date: Wed, 9 Dec 2026 12:00:00 +0100\r\n" +
	"Subject: Shopping\r\n" +
	"Message-Id: <5E4A5C1B-1B7C-4C36-9C54-2A1D3F6B8E01@mail.example.com>\r\n" +
	"\r\n" +
	"<html><head></head><body><div>Shopping</div><div>Milk</div></body></html>\r\n"

const appleNoteUID = "5E4A5C1B-1B7C-4C36-9C54-2A1D3F6B8E01"

// jmapNotes is the core's JMAP server on the handler's mail store (package ext/hosttest), where the test mailbox
// logs in.
type jmapNotes struct {
	t   *testing.T
	srv http.Handler
	acc string
}

func newJMAPNotes(t *testing.T, h *Handler) *jmapNotes {
	t.Helper()
	acc := testAccount()
	srv := testHost(h).JMAP(t, testUser, testPW, ext.Account{Address: acc.Address, Tenant: acc.Tenant, Mailbox: acc.Mailbox})
	j := &jmapNotes{t: t, srv: srv}
	var sess struct {
		Primary map[string]string `json:"primaryAccounts"`
	}
	if err := json.Unmarshal(j.do(http.MethodGet, "/jmap/session", ""), &sess); err != nil {
		t.Fatal(err)
	}
	j.acc = sess.Primary[hosttest.JMAPNotes]
	return j
}

func (j *jmapNotes) do(method, path, body string) []byte {
	j.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("Content-Type", "application/json")
	req.SetBasicAuth(testUser, testPW)
	w := httptest.NewRecorder()
	j.srv.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		j.t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body.String())
	}
	return w.Body.Bytes()
}

// call runs one method and returns its arguments.
func (j *jmapNotes) call(method, args string) map[string]any {
	j.t.Helper()
	args = strings.ReplaceAll(args, "ACCT", j.acc)
	body := `{"using":["urn:ietf:params:jmap:core","urn:ietf:params:jmap:mail","` + hosttest.JMAPNotes + `"],"methodCalls":[["` + method + `",` + args + `,"c"]]}`
	var out struct {
		Responses [][]json.RawMessage `json:"methodResponses"`
	}
	if err := json.Unmarshal(j.do(http.MethodPost, "/jmap/api", body), &out); err != nil {
		j.t.Fatal(err)
	}
	var name string
	var res map[string]any
	_ = json.Unmarshal(out.Responses[0][0], &name)
	_ = json.Unmarshal(out.Responses[0][1], &res)
	if name != method {
		j.t.Fatalf("%s: %s %v", method, name, res)
	}
	return res
}

// note is the JMAP Note of an id.
func (j *jmapNotes) note(id string) map[string]any {
	j.t.Helper()
	list := j.call("Note/get", `{"accountId":"ACCT","ids":["`+id+`"]}`)["list"].([]any)
	if len(list) != 1 {
		j.t.Fatalf("no note %s", id)
	}
	return list[0].(map[string]any)
}

// notesMessages are the messages of the folder Notes, as IMAP serves them.
func (c *pimClient) notesMessages() []string {
	c.t.Helper()
	fi, ok := c.mh.FolderByName(applenote.Folder)
	if !ok {
		return nil
	}
	msgs, err := c.mh.Messages(fi.ID)
	if err != nil {
		c.t.Fatal(err)
	}
	var out []string
	for _, m := range msgs {
		rc, err := c.mh.OpenMessage(m)
		if err != nil {
			c.t.Fatal(err)
		}
		b, _ := io.ReadAll(rc)
		rc.Close()
		out = append(out, string(b))
	}
	return out
}

func plainOptions() *Node {
	return E("AirSync:Options", T("AirSync:Class", "Notes"), E("AirSyncBase:BodyPreference", T("AirSyncBase:Type", "1")))
}

// A note goes every way between ActiveSync, IMAP and JMAP: added on the phone (which makes the folder Notes), it is
// an Apple note message for IMAP and a Note for JMAP with its categories; a note the Notes app wrote over IMAP
// reaches the phone, comes back unchanged without a write, and an edit on the phone is a new version that JMAP reads;
// JMAP's edit and destroy reach the phone; the phone's delete removes every version.
func TestNotesBothWays(t *testing.T) {
	c := newPIMClient(t)
	j := newJMAPNotes(t, c.h)
	coll := c.ids["type:10"]
	if coll == "" {
		t.Fatalf("no Notes folder: %v", c.ids)
	}
	key := c.prime("type:10", plainOptions())

	// The phone adds a note.
	got := c.syncCommands(coll, key, E("AirSync:Add", T("AirSync:ClientId", "n-1"), E("AirSync:ApplicationData",
		E("AirSyncBase:Body", T("AirSyncBase:Type", "1"), T("AirSyncBase:Data", "Packing\r\nPassport & charger")),
		T("Notes:Subject", "Packing"), T("Notes:MessageClass", noteClass), E("Notes:Categories", T("Notes:Category", "Travel")))))
	key = got.ChildText("AirSync:SyncKey")
	resp := got.Child("AirSync:Responses").Child("AirSync:Add")
	phoneID, ok := pimID(resp.ChildText("AirSync:ServerId"), coll)
	if resp.ChildText("AirSync:Status") != syncOK || !ok {
		t.Fatalf("%+v", got)
	}
	msgs := c.notesMessages()
	if len(msgs) != 1 || !strings.Contains(msgs[0], "X-Uniform-Type-Identifier: com.apple.mail-note\r\n") || !strings.Contains(msgs[0], "Subject: Packing\r\n") ||
		!strings.Contains(msgs[0], "Keywords: Travel\r\n") || !strings.Contains(msgs[0], "<div>Passport &amp; charger</div>") {
		t.Fatalf("%q", msgs)
	}
	n := j.note(phoneID)
	if n["title"] != "Packing" || n["text"] != "Packing\nPassport & charger" || asJSONText(n["categories"]) != `["Travel"]` {
		t.Fatalf("%v", n)
	}
	if key, cmds := c.drain("type:10", key); len(cmds) != 0 {
		t.Fatalf("the phone's own note came back: %+v %s", cmds, key)
	}

	// The Notes app's note over IMAP reaches the phone.
	fi, _ := c.mh.FolderByName(applenote.Folder)
	if _, err := c.mh.Append(fi.ID, strings.NewReader(appleNoteMsg), time.Now(), ext.FlagSeen, nil); err != nil {
		t.Fatal(err)
	}
	key, cmds := c.drain("type:10", key)
	if len(cmds) != 1 || cmds[0].Name != "AirSync:Add" {
		t.Fatalf("%+v", cmds)
	}
	sid := cmds[0].ChildText("AirSync:ServerId")
	app := cmds[0].Child("AirSync:ApplicationData")
	if app.ChildText("Notes:Subject") != "Shopping" || app.ChildText("Notes:MessageClass") != "IPM.StickyNote" || app.ChildText("Notes:LastModifiedDate") != "2026-12-09T11:00:00.000Z" ||
		app.Child("AirSyncBase:Body").ChildText("AirSyncBase:Data") != "Shopping\nMilk" || sid != coll+":"+applenote.NoteID("uid:"+appleNoteUID) {
		t.Fatalf("%+v", app)
	}

	// Sent back unchanged: no write, the message stays byte for byte.
	before := c.notesMessages()
	got = c.syncCommands(coll, key, E("AirSync:Change", T("AirSync:ServerId", sid), app))
	key = got.ChildText("AirSync:SyncKey")
	if after := c.notesMessages(); strings.Join(after, "|") != strings.Join(before, "|") {
		t.Fatalf("an unchanged note was rewritten")
	}

	// Edited on the phone: a new version under the same identifier, the old one gone; JMAP reads the edit.
	app.Child("AirSyncBase:Body").Child("AirSyncBase:Data").Text = "Shopping\nMilk\nBread"
	got = c.syncCommands(coll, key, E("AirSync:Change", T("AirSync:ServerId", sid), app))
	key = got.ChildText("AirSync:SyncKey")
	if got.Child("AirSync:Responses") != nil {
		t.Fatalf("%+v", got)
	}
	msgs = c.notesMessages()
	if len(msgs) != 2 || strings.Contains(strings.Join(msgs, ""), "<div>Milk</div></body>") || strings.Count(strings.Join(msgs, ""), appleNoteUID) != 2 {
		t.Fatalf("%q", msgs)
	}
	appleID := applenote.NoteID("uid:" + appleNoteUID)
	if n := j.note(appleID); n["text"] != "Shopping\nMilk\nBread" || n["title"] != "Shopping" || n["created"] != "2026-12-09T11:00:00Z" {
		t.Fatalf("%v", n)
	}
	if key, cmds = c.drain("type:10", key); len(cmds) != 0 {
		t.Fatalf("the phone's own edit came back: %+v", cmds)
	}

	// JMAP edits the note: the phone gets the change, in HTML when it asks for HTML.
	j.call("Note/set", `{"accountId":"ACCT","update":{"`+appleID+`":{"text":"Shopping\nCheese","categories":["Food"]}}}`)
	got = c.syncOne(collection(coll, key, E("AirSync:Options", T("AirSync:Class", "Notes"), E("AirSyncBase:BodyPreference", T("AirSyncBase:Type", "2")))))
	key = got.ChildText("AirSync:SyncKey")
	ch := got.Child("AirSync:Commands").Child("AirSync:Change")
	if ch == nil || ch.ChildText("AirSync:ServerId") != sid {
		t.Fatalf("%+v", got)
	}
	data := ch.Child("AirSync:ApplicationData")
	if body := data.Child("AirSyncBase:Body"); body.ChildText("AirSyncBase:Type") != "2" || body.ChildText("AirSyncBase:Data") != "<html><head></head><body><div>Shopping</div><div>Cheese</div></body></html>" ||
		data.Child("Notes:Categories").ChildText("Notes:Category") != "Food" {
		t.Fatalf("%+v", data)
	}

	// JMAP destroys the phone's note: the phone gets the delete. The phone deletes the other: every version goes.
	j.call("Note/set", `{"accountId":"ACCT","destroy":["`+phoneID+`"]}`)
	key, cmds = c.drain("type:10", key)
	if len(cmds) != 1 || cmds[0].Name != "AirSync:Delete" || cmds[0].ChildText("AirSync:ServerId") != coll+":"+phoneID {
		t.Fatalf("%+v", cmds)
	}
	c.syncCommands(coll, key, E("AirSync:Delete", T("AirSync:ServerId", sid)))
	if msgs := c.notesMessages(); len(msgs) != 0 {
		t.Fatalf("%q", msgs)
	}
	if list := j.call("Note/get", `{"accountId":"ACCT"}`)["list"].([]any); len(list) != 0 {
		t.Fatalf("%v", list)
	}
}

// A note with an attachment, or one without an identifier, is shown but not edited (status 6); a note in a folder
// below Notes is in that folder's collection.
func TestNotesKeptAndFolders(t *testing.T) {
	c := newPIMClient(t)
	notes, err := c.mh.CreateFolder("Notes")
	if err != nil {
		t.Fatal(err)
	}
	work, err := c.mh.CreateFolder("Notes/Work")
	if err != nil {
		t.Fatal(err)
	}
	noUID := strings.Replace(appleNoteMsg, "X-Universally-Unique-Identifier: "+appleNoteUID+"\r\n", "", 1)
	if _, err := c.mh.Append(notes.ID, strings.NewReader(noUID), time.Now(), 0, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := c.mh.Append(work.ID, strings.NewReader(strings.Replace(appleNoteMsg, "Shopping", "Work item", -1)), time.Now(), 0, nil); err != nil {
		t.Fatal(err)
	}
	fc := folderClient{t, c.h, c.key}
	out := fc.sync("0")
	all := adds(out, "Add")
	notesF, workF := byName(all, "Notes"), byName(all, "Work")
	if notesF.typ != "10" || workF.typ != "17" || workF.parent != notesF.id {
		t.Fatalf("%+v", all)
	}
	c.ids["notes"], c.ids["work"] = notesF.id, workF.id
	key := c.prime("notes", plainOptions())
	key, cmds := c.drain("notes", key)
	if len(cmds) != 1 || cmds[0].Child("AirSync:ApplicationData").ChildText("Notes:Subject") != "Shopping" {
		t.Fatalf("%+v", cmds)
	}
	app := cmds[0].Child("AirSync:ApplicationData")
	app.Child("Notes:Subject").Text = "Renamed"
	got := c.syncOne(collection(notesF.id, key, E("AirSync:Commands", E("AirSync:Change", T("AirSync:ServerId", cmds[0].ChildText("AirSync:ServerId")), app))))
	if r := got.Child("AirSync:Responses").Child("AirSync:Change"); r == nil || r.ChildText("AirSync:Status") != syncConvert {
		t.Fatalf("%+v", got)
	}
	wkey := c.prime("work", plainOptions())
	if _, cmds := c.drain("work", wkey); len(cmds) != 1 || cmds[0].Child("AirSync:ApplicationData").ChildText("Notes:Subject") != "Work item" {
		t.Fatalf("%+v", cmds)
	}
}

// sampleTodo is a reminder with a date, as the iPhone's Reminders writes one over CalDAV.
const sampleTodo = "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//Apple Inc.//iOS 18.0//EN\r\nBEGIN:VTODO\r\n" +
	"UID:todo-1@example.com\r\nDTSTAMP:20261210T080000Z\r\nSUMMARY:Water the plants\r\nDUE;VALUE=DATE:20270106\r\n" +
	"PRIORITY:1\r\nSTATUS:NEEDS-ACTION\r\nX-APPLE-SORT-ORDER:3\r\nBEGIN:VALARM\r\nACTION:DISPLAY\r\nDESCRIPTION:Reminder\r\n" +
	"TRIGGER;VALUE=DATE-TIME:20270106T080000Z\r\nEND:VALARM\r\nEND:VTODO\r\nEND:VCALENDAR\r\n"

func (c *pimClient) readTask(id string) string {
	c.t.Helper()
	snap, err := c.cals.Snapshot(c.cacc)
	if err != nil {
		c.t.Fatal(err)
	}
	e := snap.Task(id)
	if e == nil {
		c.t.Fatalf("no task %s", id)
	}
	b, err := c.cals.ReadTask(c.cacc, e)
	if err != nil {
		c.t.Fatal(err)
	}
	return string(b)
}

func (c *pimClient) taskList() string {
	c.t.Helper()
	snap, err := c.cals.Snapshot(c.cacc)
	if err != nil {
		c.t.Fatal(err)
	}
	return defaultTaskList(snap)
}

// Tasks go both ways with CalDAV: a reminder made over CalDAV reaches the phone, comes back unchanged without a
// write, is completed on the phone; a task the phone adds is a VTODO CalDAV reads; a change on CalDAV reaches the
// phone; deletes go both ways. A recurring task completed on the phone moves on, and its occurrence is kept.
func TestTasksBothWays(t *testing.T) {
	c := newPIMClient(t)
	coll := c.ids["type:7"]
	if coll == "" {
		t.Fatalf("no Tasks folder: %v", c.ids)
	}
	e, err := c.cals.CreateTask(c.cacc, c.taskList(), []byte(sampleTodo))
	if err != nil {
		t.Fatal(err)
	}
	stored := c.readTask(e.ID)
	key := c.prime("type:7", nil)
	key, cmds := c.drain("type:7", key)
	if len(cmds) != 1 || cmds[0].Name != "AirSync:Add" {
		t.Fatalf("%+v", cmds)
	}
	sid := cmds[0].ChildText("AirSync:ServerId")
	app := cmds[0].Child("AirSync:ApplicationData")
	if app.ChildText("Tasks:Subject") != "Water the plants" || app.ChildText("Tasks:DueDate") != "2027-01-06T00:00:00.000Z" || app.ChildText("Tasks:Importance") != "2" ||
		app.ChildText("Tasks:ReminderTime") != "2027-01-06T08:00:00.000Z" || sid != coll+":"+e.ID {
		t.Fatalf("%+v", app)
	}
	got := c.syncCommands(coll, key, E("AirSync:Change", T("AirSync:ServerId", sid), app))
	key = got.ChildText("AirSync:SyncKey")
	if after := c.readTask(e.ID); after != stored {
		t.Fatalf("an unchanged task was rewritten:\n%s", after)
	}
	app.Child("Tasks:Complete").Text = "1"
	got = c.syncCommands(coll, key, E("AirSync:Change", T("AirSync:ServerId", sid), app))
	key = got.ChildText("AirSync:SyncKey")
	if s := c.readTask(e.ID); !strings.Contains(s, "STATUS:COMPLETED") || !strings.Contains(s, "X-APPLE-SORT-ORDER:3") {
		t.Fatalf("%s", s)
	}
	if key, cmds = c.drain("type:7", key); len(cmds) != 0 {
		t.Fatalf("the phone's own change came back: %+v", cmds)
	}

	// The phone adds a task; CalDAV reads it.
	got = c.syncCommands(coll, key, E("AirSync:Add", T("AirSync:ClientId", "t-1"), E("AirSync:ApplicationData",
		T("Tasks:Subject", "Renew passport"), T("Tasks:Importance", "1"), T("Tasks:Complete", "0"), T("Tasks:DueDate", "2027-02-01T00:00:00.000Z"),
		T("Tasks:UtcDueDate", "2027-01-31T23:00:00.000Z"), T("Tasks:ReminderSet", "1"), T("Tasks:ReminderTime", "2027-01-25T08:00:00.000Z"))))
	key = got.ChildText("AirSync:SyncKey")
	resp := got.Child("AirSync:Responses").Child("AirSync:Add")
	newID, ok := pimID(resp.ChildText("AirSync:ServerId"), coll)
	if !ok || resp.ChildText("AirSync:Status") != syncOK {
		t.Fatalf("%+v", got)
	}
	if s := c.readTask(newID); !strings.Contains(s, "SUMMARY:Renew passport") || !strings.Contains(s, "DUE;VALUE=DATE:20270201") || !strings.Contains(s, "TRIGGER;VALUE=DATE-TIME:20270125T080000Z") {
		t.Fatalf("%s", s)
	}

	// A change on CalDAV reaches the phone; CalDAV's delete too; the phone's delete reaches CalDAV.
	changed := strings.Replace(c.readTask(newID), "SUMMARY:Renew passport", "SUMMARY:Renew passport and ID", 1)
	if _, err := c.cals.UpdateTask(c.cacc, newID, []byte(changed), ""); err != nil {
		t.Fatal(err)
	}
	key, cmds = c.drain("type:7", key)
	if len(cmds) != 1 || cmds[0].Name != "AirSync:Change" || cmds[0].Child("AirSync:ApplicationData").ChildText("Tasks:Subject") != "Renew passport and ID" {
		t.Fatalf("%+v", cmds)
	}
	if err := c.cals.DestroyTask(c.cacc, e.ID); err != nil {
		t.Fatal(err)
	}
	key, cmds = c.drain("type:7", key)
	if len(cmds) != 1 || cmds[0].Name != "AirSync:Delete" || cmds[0].ChildText("AirSync:ServerId") != sid {
		t.Fatalf("%+v", cmds)
	}
	got = c.syncCommands(coll, key, E("AirSync:Delete", T("AirSync:ServerId", coll+":"+newID)))
	key = got.ChildText("AirSync:SyncKey")
	if snap, _ := c.cals.Snapshot(c.cacc); len(snap.Tasks) != 0 {
		t.Fatalf("%d tasks left", len(snap.Tasks))
	}

	// A weekly task completed on the phone: the occurrence stays as a completed task, the task moves on and the
	// phone is told both.
	weekly := strings.NewReplacer("UID:todo-1@example.com", "UID:todo-2@example.com", "DUE;VALUE=DATE:20270106",
		"DTSTART;VALUE=DATE:20270104\r\nDUE;VALUE=DATE:20270104\r\nRRULE:FREQ=WEEKLY").Replace(sampleTodo)
	w, err := c.cals.CreateTask(c.cacc, c.taskList(), []byte(weekly))
	if err != nil {
		t.Fatal(err)
	}
	key, cmds = c.drain("type:7", key)
	if len(cmds) != 1 || cmds[0].Child("AirSync:ApplicationData").Child("Tasks:Recurrence") == nil {
		t.Fatalf("%+v", cmds)
	}
	app = cmds[0].Child("AirSync:ApplicationData")
	app.Child("Tasks:Complete").Text = "1"
	got = c.syncCommands(coll, key, E("AirSync:Change", T("AirSync:ServerId", coll+":"+w.ID), app))
	key = got.ChildText("AirSync:SyncKey")
	if s := c.readTask(w.ID); !strings.Contains(s, "DTSTART;VALUE=DATE:20270111") || !strings.Contains(s, "STATUS:NEEDS-ACTION") {
		t.Fatalf("%s", s)
	}
	// the answer to the change carries both
	cmds = got.Child("AirSync:Commands").childrenOrNil()
	names := []string{}
	for _, cmd := range cmds {
		names = append(names, cmd.Name)
	}
	if strings.Join(names, ",") != "AirSync:Change,AirSync:Add" || cmds[0].Child("AirSync:ApplicationData").ChildText("Tasks:StartDate") != "2027-01-11T00:00:00.000Z" ||
		cmds[1].Child("AirSync:ApplicationData").ChildText("Tasks:Complete") != "1" {
		t.Fatalf("%v %+v", names, cmds)
	}
	if _, cmds = c.drain("type:7", key); len(cmds) != 0 {
		t.Fatalf("%+v", cmds)
	}
}

// Task lists: a calendar for to-dos only made on CalDAV is a user tasks folder; one made on the phone is a calendar
// for to-dos only; it is renamed and deleted from the phone. The default calendar, which takes events too, is not
// deleted as a task list.
func TestTaskFolders(t *testing.T) {
	c := newPIMClient(t)
	name := "Groceries"
	if _, err := c.cals.CreateTaskList(c.cacc, ext.CalendarProps{DisplayName: &name}); err != nil {
		t.Fatal(err)
	}
	fc := folderClient{t, c.h, c.key}
	out := fc.sync("0")
	all := adds(out, "Add")
	// a list for to-dos only is now the default Tasks folder; the default calendar, holding no to-do, is not a list
	if e := byName(all, "Groceries"); e.typ != "7" {
		t.Fatalf("%+v", all)
	}
	fkey := out.ChildText("FolderHierarchy:SyncKey")
	_, created := c.post("FolderCreate", E("FolderHierarchy:FolderCreate", T("FolderHierarchy:SyncKey", fkey),
		T("FolderHierarchy:ParentId", "0"), T("FolderHierarchy:DisplayName", "Garden"), T("FolderHierarchy:Type", "15")))
	if created.ChildText("FolderHierarchy:Status") != fhOK {
		t.Fatalf("%+v", created)
	}
	gid := created.ChildText("FolderHierarchy:ServerId")
	snap, _ := c.cals.Snapshot(c.cacc)
	var garden *ext.CalendarEntry
	for i := range snap.Calendars {
		if snap.Calendars[i].DisplayName == "Garden" {
			garden = &snap.Calendars[i]
		}
	}
	if garden == nil || garden.Events || !garden.Todos {
		t.Fatalf("%+v", snap.Calendars)
	}
	fkey = created.ChildText("FolderHierarchy:SyncKey")
	_, upd := c.post("FolderUpdate", E("FolderHierarchy:FolderUpdate", T("FolderHierarchy:SyncKey", fkey), T("FolderHierarchy:ServerId", gid),
		T("FolderHierarchy:ParentId", "0"), T("FolderHierarchy:DisplayName", "Yard")))
	if upd.ChildText("FolderHierarchy:Status") != fhOK {
		t.Fatalf("%+v", upd)
	}
	if snap, _ := c.cals.Snapshot(c.cacc); snap.Calendar(garden.ID).DisplayName != "Yard" {
		t.Fatalf("%+v", snap.Calendar(garden.ID))
	}
	fkey = upd.ChildText("FolderHierarchy:SyncKey")
	_, del := c.post("FolderDelete", E("FolderHierarchy:FolderDelete", T("FolderHierarchy:SyncKey", fkey), T("FolderHierarchy:ServerId", gid)))
	if del.ChildText("FolderHierarchy:Status") != fhOK {
		t.Fatalf("%+v", del)
	}
	if snap, _ := c.cals.Snapshot(c.cacc); snap.Calendar(garden.ID) != nil {
		t.Fatal("not deleted")
	}
	// A to-do in the default calendar (events too) makes it a user task list, which the phone may not delete.
	if _, err := c.cals.CreateTask(c.cacc, c.defaultCalendar(), []byte(sampleTodo)); err != nil {
		t.Fatal(err)
	}
	fkey = del.ChildText("FolderHierarchy:SyncKey")
	ch := fc.sync(fkey)
	var mixed seen
	for _, a := range adds(ch, "Add") {
		if a.typ == "15" {
			mixed = a
		}
	}
	if mixed.id == "" {
		t.Fatalf("%+v", adds(ch, "Add"))
	}
	_, del = c.post("FolderDelete", E("FolderHierarchy:FolderDelete", T("FolderHierarchy:SyncKey", ch.ChildText("FolderHierarchy:SyncKey")), T("FolderHierarchy:ServerId", mixed.id)))
	if del.ChildText("FolderHierarchy:Status") != fhSpecial {
		t.Fatalf("%+v", del)
	}
}

func asJSONText(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
