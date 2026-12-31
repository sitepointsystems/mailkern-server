// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/ext"
)

// Contacts, calendars, meetings and the directory (#780): recorded exchanges through the handler against the real
// CardDAV and CalDAV stores, and round trips between the stores' other doors (CalDAV, CardDAV, JMAP all use the
// direct API this test writes with) and a device.

// fakeDir is a tenant directory: t1 has two mailboxes, t2 one that t1 must never find.
type fakeDir struct{ asked []string }

func (d *fakeDir) Search(_ context.Context, tenant, q string, max int) ([]DirEntry, error) {
	d.asked = append(d.asked, tenant+":"+q)
	all := map[string][]DirEntry{
		"t1": {{Address: "dana@mail.example.com", Name: "Dana Example"}, {Address: "dave@mail.example.com", Aliases: []string{"sales@mail.example.com"}}},
		"t2": {{Address: "dax@other.example.org"}},
	}
	var out []DirEntry
	for _, e := range all[tenant] {
		if strings.Contains(e.Address, strings.ToLower(q)) || strings.Contains(strings.ToLower(e.Name), strings.ToLower(q)) || strings.Contains(strings.Join(e.Aliases, ","), strings.ToLower(q)) {
			out = append(out, e)
		}
	}
	if len(out) > max {
		out = out[:max]
	}
	return out, nil
}

type pimClient struct {
	*mailClient
	cals  ext.Calendars
	cards ext.Contacts
	dir   *fakeDir
	cacc  ext.Account
	mb    ext.Mailbox
}

func newPIMClient(t *testing.T) *pimClient {
	t.Helper()
	h := newTestHandler(t, fakeLogins{})
	cals, err := testHost(h).Calendars()
	if err != nil {
		t.Fatal(err)
	}
	cards, err := testHost(h).Contacts()
	if err != nil {
		t.Fatal(err)
	}
	dir := &fakeDir{}
	h.SetCalendars(cals)
	h.SetContacts(cards)
	h.SetDirectory(dir)
	c := &mailClient{t: t, h: h, key: provisionDevice(t, h, nil), version: "16.1", ids: map[string]string{}, folders: map[string]ext.FolderInfo{}}
	out := folderClient{t, h, c.key}.sync("0")
	for _, e := range adds(out, "Add") {
		c.ids["type:"+e.typ] = e.id
		c.ids[e.name] = e.id
	}
	mh, err := h.host.Mail(testAccount().Mailbox)
	if err != nil {
		t.Fatal(err)
	}
	c.mh = mh
	for _, f := range mh.Folders() {
		c.folders[f.Name] = f
	}
	acc := testAccount()
	return &pimClient{mailClient: c, cals: cals, cards: cards, dir: dir, cacc: calAccount(acc), mb: acc.Mailbox}
}

func (c *pimClient) defaultCalendar() string {
	c.t.Helper()
	snap, err := c.cals.Snapshot(c.cacc)
	if err != nil {
		c.t.Fatal(err)
	}
	return defaultEventCalendar(snap)
}

func (c *pimClient) defaultBook() string {
	c.t.Helper()
	snap, err := c.cards.Snapshot(c.mb)
	if err != nil {
		c.t.Fatal(err)
	}
	for _, b := range snap.Books {
		if b.Default {
			return b.ID
		}
	}
	c.t.Fatal("no default book")
	return ""
}

func (c *pimClient) readEvent(id string) string {
	c.t.Helper()
	snap, err := c.cals.Snapshot(c.cacc)
	if err != nil {
		c.t.Fatal(err)
	}
	e := snap.Event(id)
	if e == nil {
		c.t.Fatalf("no event %s", id)
	}
	b, err := c.cals.ReadEvent(c.cacc, e)
	if err != nil {
		c.t.Fatal(err)
	}
	return string(b)
}

func (c *pimClient) readCard(id string) string {
	c.t.Helper()
	snap, err := c.cards.Snapshot(c.mb)
	if err != nil {
		c.t.Fatal(err)
	}
	e := snap.Card(id)
	if e == nil {
		c.t.Fatalf("no card %s", id)
	}
	b, err := c.cards.Read(c.mb, e)
	if err != nil {
		c.t.Fatal(err)
	}
	return string(b)
}

// syncCommands sends commands to a collection and returns the answer.
func (c *pimClient) syncCommands(coll, key string, cmds ...*Node) *Node {
	c.t.Helper()
	got := c.syncOne(collection(coll, key, E("AirSync:Commands", cmds...)))
	if got.ChildText("AirSync:Status") != syncOK {
		c.t.Fatalf("sync: %+v", got)
	}
	return got
}

func TestPIMFoldersComeFromTheStores(t *testing.T) {
	c := newPIMClient(t)
	if c.ids["type:8"] == "" || c.ids["type:9"] == "" {
		t.Fatalf("no calendar or contacts folder: %v", c.ids)
	}
	// a second calendar made on CalDAV or JMAP shows as a user calendar at the next FolderSync
	team := "Team"
	if _, err := c.cals.CreateCalendar(c.cacc, ext.CalendarProps{DisplayName: &team}); err != nil {
		t.Fatal(err)
	}
	fc := folderClient{t, c.h, c.key}
	first := fc.sync("0")
	if a := adds(fc.sync(first.ChildText("FolderHierarchy:SyncKey")), "Add"); len(a) != 0 {
		t.Fatalf("%+v", a)
	}
	if e := byName(adds(first, "Add"), "Team"); e.typ != "13" {
		t.Fatalf("%+v", adds(first, "Add"))
	}
}

func TestCalendarBothWays(t *testing.T) {
	c := newPIMClient(t)
	coll := c.ids["type:8"]
	e, err := c.cals.CreateEvent(c.cacc, c.defaultCalendar(), []byte(sampleEvent), ext.PutOptions{})
	if err != nil {
		t.Fatal(err)
	}
	stored := c.readEvent(e.ID)

	key := c.prime("type:8", nil)
	key, cmds := c.drain("type:8", key)
	if len(cmds) != 1 || cmds[0].Name != "AirSync:Add" {
		t.Fatalf("%+v", cmds)
	}
	sid := cmds[0].ChildText("AirSync:ServerId")
	app := cmds[0].Child("AirSync:ApplicationData")
	if app.ChildText("Calendar:Subject") != "Weekly planning" || app.ChildText("Calendar:UID") != "weekly-1@example.com" || app.Child("Calendar:Recurrence") == nil {
		t.Fatalf("%+v", app)
	}

	// the device sends it back unchanged: the stored object stays byte for byte
	got := c.syncCommands(coll, key, E("AirSync:Change", T("AirSync:ServerId", sid), app))
	key = got.ChildText("AirSync:SyncKey")
	if after := c.readEvent(e.ID); after != stored {
		t.Fatalf("an unchanged event was rewritten:\n%s", after)
	}

	// the device renames it: the store has the new subject, and the device is not sent its own change back
	app.Child("Calendar:Subject").Text = "Planning from the phone"
	got = c.syncCommands(coll, key, E("AirSync:Change", T("AirSync:ServerId", sid), app))
	key = got.ChildText("AirSync:SyncKey")
	if !strings.Contains(c.readEvent(e.ID), "SUMMARY:Planning from the phone") {
		t.Fatalf("not stored:\n%s", c.readEvent(e.ID))
	}
	key, cmds = c.drain("type:8", key)
	if len(cmds) != 0 {
		t.Fatalf("the device's own change came back: %+v", cmds)
	}

	// a change on CalDAV shows on the device
	changed := strings.Replace(c.readEvent(e.ID), "LOCATION:Room 1", "LOCATION:Room 2", 1)
	if _, err := c.cals.UpdateEvent(c.cacc, e.ID, []byte(changed), "", ext.PutOptions{}); err != nil {
		t.Fatal(err)
	}
	key, cmds = c.drain("type:8", key)
	if len(cmds) != 1 || cmds[0].Name != "AirSync:Change" || cmds[0].Child("AirSync:ApplicationData").Child("AirSyncBase:Location").ChildText("AirSyncBase:DisplayName") != "Room 2" {
		t.Fatalf("%+v", cmds)
	}

	// the device adds an event; a replay of the same Add makes no second one
	add := E("AirSync:Add", T("AirSync:ClientId", "phone-1"), E("AirSync:ApplicationData",
		T("Calendar:TimeZone", utcBlob.encode()), T("Calendar:StartTime", "20261220T090000Z"), T("Calendar:EndTime", "20261220T100000Z"),
		T("Calendar:Subject", "Dentist"), T("Calendar:Reminder", "30"), T("Calendar:BusyStatus", "2"), T("Calendar:AllDayEvent", "0")))
	got = c.syncCommands(coll, key, add)
	key = got.ChildText("AirSync:SyncKey")
	resp := got.Child("AirSync:Responses").Child("AirSync:Add")
	if resp.ChildText("AirSync:Status") != syncOK || resp.ChildText("AirSync:ServerId") == "" {
		t.Fatalf("%+v", got)
	}
	newID, ok := pimID(resp.ChildText("AirSync:ServerId"), coll)
	if !ok || !strings.Contains(c.readEvent(newID), "SUMMARY:Dentist") || !strings.Contains(c.readEvent(newID), "TRIGGER:-PT30M") {
		t.Fatalf("%s", resp.ChildText("AirSync:ServerId"))
	}

	// a delete on CalDAV shows on the device; the device's delete reaches the store
	if err := c.cals.DestroyEvent(c.cacc, e.ID, ext.PutOptions{}); err != nil {
		t.Fatal(err)
	}
	key, cmds = c.drain("type:8", key)
	if len(cmds) != 1 || cmds[0].Name != "AirSync:Delete" || cmds[0].ChildText("AirSync:ServerId") != sid {
		t.Fatalf("%+v", cmds)
	}
	c.syncCommands(coll, key, E("AirSync:Delete", T("AirSync:ServerId", resp.ChildText("AirSync:ServerId"))))
	if snap, _ := c.cals.Snapshot(c.cacc); len(snap.Events) != 0 {
		t.Fatalf("%d events left", len(snap.Events))
	}
}

func TestContactsBothWays(t *testing.T) {
	c := newPIMClient(t)
	coll := c.ids["type:9"]
	e, err := c.cards.CreateCard(c.mb, c.defaultBook(), []byte(sampleCard))
	if err != nil {
		t.Fatal(err)
	}
	stored := c.readCard(e.ID)

	key := c.prime("type:9", nil)
	key, cmds := c.drain("type:9", key)
	if len(cmds) != 1 || cmds[0].Name != "AirSync:Add" {
		t.Fatalf("%+v", cmds)
	}
	sid := cmds[0].ChildText("AirSync:ServerId")
	app := cmds[0].Child("AirSync:ApplicationData")
	if app.ChildText("Contacts:FirstName") != "Alex" || app.ChildText("Contacts:MobilePhoneNumber") != "+1 202 555 0111" {
		t.Fatalf("%+v", app)
	}
	got := c.syncCommands(coll, key, E("AirSync:Change", T("AirSync:ServerId", sid), app))
	key = got.ChildText("AirSync:SyncKey")
	if after := c.readCard(e.ID); after != stored {
		t.Fatalf("an unchanged contact was rewritten:\n%s", after)
	}
	app.Child("Contacts:JobTitle").Text = "Chief of things"
	got = c.syncCommands(coll, key, E("AirSync:Change", T("AirSync:ServerId", sid), app))
	key = got.ChildText("AirSync:SyncKey")
	if !strings.Contains(c.readCard(e.ID), "TITLE:Chief of things") {
		t.Fatalf("not stored:\n%s", c.readCard(e.ID))
	}
	if key, cmds = c.drain("type:9", key); len(cmds) != 0 {
		t.Fatalf("the device's own change came back: %+v", cmds)
	}
	got = c.syncCommands(coll, key, E("AirSync:Add", T("AirSync:ClientId", "phone-c1"), E("AirSync:ApplicationData",
		T("Contacts:FirstName", "Kim"), T("Contacts:Email1Address", "kim@example.com"))))
	key = got.ChildText("AirSync:SyncKey")
	resp := got.Child("AirSync:Responses").Child("AirSync:Add")
	newID, ok := pimID(resp.ChildText("AirSync:ServerId"), coll)
	if resp.ChildText("AirSync:Status") != syncOK || !ok || !strings.Contains(c.readCard(newID), "kim@example.com") {
		t.Fatalf("%+v", got)
	}
	c.syncCommands(coll, key, E("AirSync:Delete", T("AirSync:ServerId", sid)))
	if snap, _ := c.cards.Snapshot(c.mb); len(snap.Cards) != 1 {
		t.Fatalf("%d cards", len(snap.Cards))
	}
}

// An invitation in the calendar (as CalDAV scheduling puts it there) accepted on the phone.
func TestMeetingResponseAccepts(t *testing.T) {
	c := newPIMClient(t)
	invite := strings.NewReplacer("ORGANIZER;CN=Owner:mailto:owner@example.com", "ORGANIZER;CN=Boss:mailto:boss@example.org",
		"ATTENDEE;CN=Owner;PARTSTAT=ACCEPTED;ROLE=CHAIR:mailto:owner@example.com", "ATTENDEE;CN=Boss;PARTSTAT=ACCEPTED;ROLE=CHAIR:mailto:boss@example.org",
		"mailto:guest@example.org", "mailto:"+testUser).Replace(sampleEvent)
	e, err := c.cals.CreateEvent(c.cacc, c.defaultCalendar(), []byte(invite), ext.PutOptions{})
	if err != nil {
		t.Fatal(err)
	}
	coll := c.ids["type:8"]
	key := c.prime("type:8", nil)
	_, cmds := c.drain("type:8", key)
	if len(cmds) != 1 {
		t.Fatalf("%+v", cmds)
	}
	app := cmds[0].Child("AirSync:ApplicationData")
	if app.ChildText("Calendar:MeetingStatus") != "3" || app.ChildText("Calendar:ResponseType") != "5" {
		t.Fatalf("%+v", app)
	}
	sid := cmds[0].ChildText("AirSync:ServerId")
	_, out := c.post("MeetingResponse", E("MeetingResponse:MeetingResponse", E("MeetingResponse:Request",
		T("MeetingResponse:UserResponse", "1"), T("MeetingResponse:CollectionId", coll), T("MeetingResponse:RequestId", sid))))
	res := out.Child("MeetingResponse:Result")
	if res.ChildText("MeetingResponse:Status") != mrOK || res.ChildText("MeetingResponse:CalendarId") != sid {
		t.Fatalf("%+v", out)
	}
	if it := eventItem(parseCal(t, c.readEvent(e.ID)), testUser); it.ResponseType != 3 {
		t.Fatalf("not accepted:\n%s", c.readEvent(e.ID))
	}
	// an answer that is not one of the three is refused
	_, out = c.post("MeetingResponse", E("MeetingResponse:MeetingResponse", E("MeetingResponse:Request",
		T("MeetingResponse:UserResponse", "9"), T("MeetingResponse:CollectionId", coll), T("MeetingResponse:RequestId", sid))))
	if out.Child("MeetingResponse:Result").ChildText("MeetingResponse:Status") != mrInvalid {
		t.Fatalf("%+v", out)
	}
}

func TestDirectoryLookupStaysInTheTenant(t *testing.T) {
	c := newPIMClient(t)
	if _, err := c.cards.CreateCard(c.mb, c.defaultBook(), []byte(sampleCard)); err != nil {
		t.Fatal(err)
	}
	_, out := c.post("Search", E("Search:Search", E("Search:Store", T("Search:Name", "GAL"), T("Search:Query", "da"))))
	store := out.Child("Search:Response").Child("Search:Store")
	if store.ChildText("Search:Status") != searchOK || store.ChildText("Search:Total") != "2" {
		t.Fatalf("%+v", out)
	}
	var found []string
	for _, r := range store.Children {
		if r.Name == "Search:Result" {
			found = append(found, r.Child("Search:Properties").ChildText("GAL:EmailAddress"))
		}
	}
	if strings.Join(found, ",") != "dana@mail.example.com,dave@mail.example.com" {
		t.Fatalf("%v", found)
	}
	for _, q := range c.dir.asked {
		if !strings.HasPrefix(q, "t1:") {
			t.Fatalf("asked another tenant: %v", c.dir.asked)
		}
	}

	// ResolveRecipients: a directory address, a contact, and nobody
	_, out = c.post("ResolveRecipients", E("ResolveRecipients:ResolveRecipients",
		T("ResolveRecipients:To", "dave@mail.example.com"), T("ResolveRecipients:To", "alex@example.com"), T("ResolveRecipients:To", "dax@other.example.org")))
	if out.ChildText("ResolveRecipients:Status") != "1" {
		t.Fatalf("%+v", out)
	}
	var statuses, addrs []string
	for _, r := range out.Children {
		if r.Name != "ResolveRecipients:Response" {
			continue
		}
		statuses = append(statuses, r.ChildText("ResolveRecipients:Status"))
		addrs = append(addrs, r.Child("ResolveRecipients:Recipient").ChildText("ResolveRecipients:EmailAddress"))
	}
	if strings.Join(statuses, ",") != "1,1,4" || addrs[0] != "dave@mail.example.com" || addrs[1] != "alex@example.com" {
		t.Fatalf("%v %v %+v", statuses, addrs, out)
	}
}

// deadlineDir is a directory that keeps the deadline of each search it is asked.
type deadlineDir struct {
	fakeDir
	deadlines []time.Time
}

func (d *deadlineDir) Search(ctx context.Context, tenant, q string, max int) ([]DirEntry, error) {
	dl, _ := ctx.Deadline()
	d.deadlines = append(d.deadlines, dl)
	return d.fakeDir.Search(ctx, tenant, q, max)
}

// #891: a ResolveRecipients request asks the directory each query once, every search under one deadline, and parses
// the account's contacts once, however many To elements it has.
func TestResolveRecipientsLooksUpOncePerRequest(t *testing.T) {
	c := newPIMClient(t)
	const cards = 5
	for i := range cards {
		card := strings.NewReplacer("alex@example.com", fmt.Sprintf("alex%d@example.com", i), "UID:", fmt.Sprintf("UID:n%d-", i)).Replace(sampleCard)
		if _, err := c.cards.CreateCard(c.mb, c.defaultBook(), []byte(card)); err != nil {
			t.Fatal(err)
		}
	}
	dir := &deadlineDir{}
	c.h.SetDirectory(dir)
	tos := []*Node{}
	for _, to := range []string{"dave@mail.example.com", "dave@mail.example.com", "Dave@Mail.Example.com", "alex3@example.com", "da", "da", "nobody"} {
		tos = append(tos, T("ResolveRecipients:To", to))
	}
	_, out := c.post("ResolveRecipients", E("ResolveRecipients:ResolveRecipients", tos...))
	var statuses []string
	for _, r := range out.Children {
		if r.Name == "ResolveRecipients:Response" {
			statuses = append(statuses, r.ChildText("ResolveRecipients:Status"))
		}
	}
	if out.ChildText("ResolveRecipients:Status") != "1" || strings.Join(statuses, ",") != "1,1,1,1,2,2,4" {
		t.Fatalf("%v %+v", statuses, out)
	}
	if strings.Join(dir.asked, ",") != "t1:dave@mail.example.com,t1:alex3@example.com,t1:da,t1:nobody" {
		t.Fatalf("the directory was asked %v", dir.asked)
	}
	for _, dl := range dir.deadlines {
		if dl.IsZero() || !dl.Equal(dir.deadlines[0]) || time.Until(dl) > directoryTimeout {
			t.Fatalf("not one deadline for the request: %v", dir.deadlines)
		}
	}

	// the contacts are parsed once for all the To elements of a request, at most maxContactsLooked
	look := c.h.newRecipientLookup(context.Background(), testAccount())
	for i := range maxRecipients {
		if _, _, err := look.resolveOne(fmt.Sprintf("someone%d", i), maxAmbiguous); err != nil {
			t.Fatal(err)
		}
	}
	if look.parsed != cards {
		t.Fatalf("%d vCards parsed for %d To elements and %d contacts", look.parsed, maxRecipients, cards)
	}
	if hits, status, _ := look.resolveOne("alex", maxAmbiguous); status != rrAmbiguous || len(hits) != cards || look.parsed != cards {
		t.Fatalf("%s %+v, %d parsed", status, hits, look.parsed)
	}
}

// #891: an invitation sent to one of the account's aliases is answered on the phone, for that attendee; one for
// another person still is not.
func TestMeetingResponseToAnAlias(t *testing.T) {
	c := newPIMClient(t)
	const alias = "alias@mail.example.com"
	invite := strings.NewReplacer("ORGANIZER;CN=Owner:mailto:owner@example.com", "ORGANIZER;CN=Boss:mailto:boss@example.org",
		"ATTENDEE;CN=Owner;PARTSTAT=ACCEPTED;ROLE=CHAIR:mailto:owner@example.com", "ATTENDEE;CN=Boss;PARTSTAT=ACCEPTED;ROLE=CHAIR:mailto:boss@example.org",
		"mailto:guest@example.org", "mailto:"+strings.ToUpper(alias)).Replace(sampleEvent)
	e, err := c.cals.CreateEvent(c.cacc, c.defaultCalendar(), []byte(invite), ext.PutOptions{})
	if err != nil {
		t.Fatal(err)
	}
	coll := c.ids["type:8"]
	_, cmds := c.drain("type:8", c.prime("type:8", nil))
	if len(cmds) != 1 {
		t.Fatalf("%+v", cmds)
	}
	sid := cmds[0].ChildText("AirSync:ServerId")
	answer := func(resp string) string {
		_, out := c.post("MeetingResponse", E("MeetingResponse:MeetingResponse", E("MeetingResponse:Request",
			T("MeetingResponse:UserResponse", resp), T("MeetingResponse:CollectionId", coll), T("MeetingResponse:RequestId", sid))))
		return out.Child("MeetingResponse:Result").ChildText("MeetingResponse:Status")
	}
	partstat := func(who string) string {
		for _, p := range master(parseCal(t, c.readEvent(e.ID))).Props {
			if p.Name == "ATTENDEE" && calAddr(p.Value) == who {
				v, _ := p.Param("PARTSTAT")
				return v
			}
		}
		return ""
	}
	if st := answer("2"); st != mrOK || partstat(alias) != "TENTATIVE" {
		t.Fatalf("status %s, alias %q:\n%s", st, partstat(alias), c.readEvent(e.ID))
	}
	if partstat("boss@example.org") != "ACCEPTED" {
		t.Fatalf("another attendee changed:\n%s", c.readEvent(e.ID))
	}

	// an invitation for someone else is still refused
	// from the invitation as written: the stored event may fold its long lines
	other := strings.ReplaceAll(invite, "mailto:"+strings.ToUpper(alias), "mailto:someone@example.org")
	if _, err := c.cals.UpdateEvent(c.cacc, e.ID, []byte(other), "", ext.PutOptions{}); err != nil {
		t.Fatal(err)
	}
	if st := answer("1"); st != mrInvalid {
		t.Fatalf("answered for someone else: %s", st)
	}
}
