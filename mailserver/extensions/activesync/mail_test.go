// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/ext"
)

// The mail class (#779): recorded exchanges for each command against the IMAP store, and round trips (a change on
// IMAP shows on ActiveSync and back).

var pdfBytes = []byte("%PDF-1.4 a test attachment\n")

func htmlMessage(subject, msgID string) string {
	return "From: \"Alice Example\" <alice@example.com>\r\nTo: \"Phone Owner\" <phone@mail.example.com>\r\n" +
		"Cc: bob@example.com\r\nSubject: " + subject + "\r\nDate: Mon, 7 Dec 2026 09:00:00 +0000\r\n" +
		"Message-ID: <" + msgID + ">\r\nMIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=\"b1\"\r\n\r\n" +
		"--b1\r\nContent-Type: multipart/alternative; boundary=\"b2\"\r\n\r\n" +
		"--b2\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nThe numbers are in.\r\n" +
		"--b2\r\nContent-Type: text/html; charset=utf-8\r\n\r\n<p>The numbers are <b>in</b>.</p>\r\n--b2--\r\n" +
		"--b1\r\nContent-Type: application/pdf; name=\"report.pdf\"\r\nContent-Disposition: attachment; filename=\"report.pdf\"\r\n" +
		"Content-Transfer-Encoding: base64\r\n\r\n" + base64.StdEncoding.EncodeToString(pdfBytes) + "\r\n--b1--\r\n"
}

func plainMessage(subject, body string) string {
	return "From: carol@example.com\r\nTo: phone@mail.example.com\r\nSubject: " + subject +
		"\r\nDate: Mon, 7 Dec 2026 10:00:00 +0000\r\nMessage-ID: <" + strings.ReplaceAll(subject, " ", "-") + "@example.com>\r\n\r\n" + body + "\r\n"
}

// mailClient is a provisioned device that has run FolderSync.
type mailClient struct {
	t       *testing.T
	h       *Handler
	key     string
	version string
	ids     map[string]string // folder name to collection id
	mh      ext.Mail
	folders map[string]ext.FolderInfo
}

func newMailClient(t *testing.T) *mailClient {
	t.Helper()
	h := newTestHandler(t, fakeLogins{})
	c := &mailClient{t: t, h: h, key: provisionDevice(t, h, nil), version: "16.1", ids: map[string]string{}, folders: map[string]ext.FolderInfo{}}
	out := folderClient{t, h, c.key}.sync("0")
	for _, e := range adds(out, "Add") {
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
	return c
}

func (c *mailClient) post(cmd string, body *Node) (*http.Response, *Node) {
	c.t.Helper()
	w, out := do(c.t, c.h, call{query: query(cmd), user: testUser, pass: testPW, version: c.version, policyKey: c.key, body: body})
	return w.Result(), out
}

func (c *mailClient) add(folder, msg string, date time.Time, flags ext.Flag) ext.Message {
	c.t.Helper()
	m, err := c.mh.Append(c.folders[folder].ID, strings.NewReader(msg), date, flags, nil)
	if err != nil {
		c.t.Fatal(err)
	}
	return m
}

func collection(id, key string, extra ...*Node) *Node {
	return E("AirSync:Collection", append([]*Node{T("AirSync:SyncKey", key), T("AirSync:CollectionId", id)}, extra...)...)
}

func htmlOptions(filter string) *Node {
	return E("AirSync:Options", T("AirSync:FilterType", filter),
		E("AirSyncBase:BodyPreference", T("AirSyncBase:Type", "2"), T("AirSyncBase:TruncationSize", "5000"), T("AirSyncBase:Preview", "40")))
}

// syncOne syncs one collection and returns its answer.
func (c *mailClient) syncOne(coll *Node, top ...*Node) *Node {
	c.t.Helper()
	_, out := c.post("Sync", E("AirSync:Sync", append([]*Node{E("AirSync:Collections", coll)}, top...)...))
	got := out.Child("AirSync:Collections").Child("AirSync:Collection")
	if got == nil {
		c.t.Fatalf("Sync: %+v", out)
	}
	return got
}

func commands(coll *Node, kind string) []*Node {
	var out []*Node
	for _, n := range coll.Child("AirSync:Commands").childrenOrNil() {
		if n.Name == "AirSync:"+kind {
			out = append(out, n)
		}
	}
	return out
}

// prime runs the first Sync (key 0) of a collection and returns its key.
func (c *mailClient) prime(folder string, opts *Node) string {
	c.t.Helper()
	extra := []*Node{}
	if opts != nil {
		extra = append(extra, opts)
	}
	got := c.syncOne(collection(c.ids[folder], "0", extra...))
	if got.ChildText("AirSync:Status") != syncOK || got.ChildText("AirSync:SyncKey") == "0" || got.Child("AirSync:Commands") != nil {
		c.t.Fatalf("prime %s: %+v", folder, got)
	}
	return got.ChildText("AirSync:SyncKey")
}

// drain syncs until nothing more is available and returns the last key and every command.
func (c *mailClient) drain(folder, key string) (string, []*Node) {
	c.t.Helper()
	var all []*Node
	for i := 0; i < 20; i++ {
		got := c.syncOne(collection(c.ids[folder], key))
		if got.ChildText("AirSync:Status") != syncOK {
			c.t.Fatalf("drain %s: %+v", folder, got)
		}
		key = got.ChildText("AirSync:SyncKey")
		all = append(all, got.Child("AirSync:Commands").childrenOrNil()...)
		if got.Child("AirSync:MoreAvailable") == nil {
			return key, all
		}
	}
	c.t.Fatal("drain did not end")
	return "", nil
}

func (c *mailClient) message(folder string, uid uint32) (ext.Message, bool) {
	msgs, _ := c.mh.Messages(c.folders[folder].ID)
	for _, m := range msgs {
		if m.UID == uid {
			return m, true
		}
	}
	return ext.Message{}, false
}

// TestMailSyncWalk: an iPhone's first Sync of the Inbox: key 0, then the messages in the filter's window, the
// newest first, a window at a time, with the fields, the HTML body and the attachments of [MS-ASEMAIL].
func TestMailSyncWalk(t *testing.T) {
	c := newMailClient(t)
	now := time.Now()
	old := c.add("INBOX", plainMessage("Old news", "From last year."), now.AddDate(0, -2, 0), ext.FlagSeen)
	first := c.add("INBOX", htmlMessage("Quarterly report", "q1@example.com"), now.Add(-2*time.Hour), 0)
	second := c.add("INBOX", plainMessage("Lunch", "Noon?"), now.Add(-time.Hour), ext.FlagFlagged)
	key := c.prime("INBOX", htmlOptions("3"))

	got := c.syncOne(collection(c.ids["INBOX"], key, T("AirSync:WindowSize", "1")))
	key = got.ChildText("AirSync:SyncKey")
	a := commands(got, "Add")
	if len(a) != 1 || got.Child("AirSync:MoreAvailable") == nil || a[0].ChildText("AirSync:ServerId") != itemID(c.ids["INBOX"], second.UID) {
		t.Fatalf("first window: %+v", got)
	}
	d := a[0].Child("AirSync:ApplicationData")
	if d.ChildText("Email:Subject") != "Lunch" || d.ChildText("Email:Read") != "0" || d.Child("Email:Flag").ChildText("Email:FlagStatus") != "2" ||
		d.ChildText("Email:From") != "carol@example.com" || d.ChildText("Email:MessageClass") != "IPM.Note" {
		t.Fatalf("plain message: %+v", d)
	}
	// a plain message asked for as HTML is HTML
	if b := d.Child("AirSyncBase:Body"); b.ChildText("AirSyncBase:Type") != "2" || !strings.Contains(b.ChildText("AirSyncBase:Data"), "Noon?") {
		t.Fatalf("plain as HTML: %+v", b)
	}

	got = c.syncOne(collection(c.ids["INBOX"], key))
	key = got.ChildText("AirSync:SyncKey")
	a = commands(got, "Add")
	if len(a) != 1 || got.Child("AirSync:MoreAvailable") != nil || a[0].ChildText("AirSync:ServerId") != itemID(c.ids["INBOX"], first.UID) {
		t.Fatalf("second window (the old message is outside the week): %+v", got)
	}
	d = a[0].Child("AirSync:ApplicationData")
	b := d.Child("AirSyncBase:Body")
	if d.ChildText("Email:Subject") != "Quarterly report" || d.ChildText("Email:From") != `"Alice Example" <alice@example.com>` ||
		d.ChildText("Email:DisplayTo") != "Phone Owner" || d.ChildText("Email:Cc") != "bob@example.com" ||
		b.ChildText("AirSyncBase:Type") != "2" || b.ChildText("AirSyncBase:Data") != "<p>The numbers are <b>in</b>.</p>" ||
		b.ChildText("AirSyncBase:Preview") != "The numbers are in." || d.ChildText("AirSyncBase:NativeBodyType") != "2" {
		t.Fatalf("HTML message: %+v", d)
	}
	att := d.Child("AirSyncBase:Attachments").Child("AirSyncBase:Attachment")
	if att.ChildText("AirSyncBase:DisplayName") != "report.pdf" || !strings.HasPrefix(att.ChildText("AirSyncBase:FileReference"), itemID(c.ids["INBOX"], first.UID)+":") {
		t.Fatalf("attachment: %+v", att)
	}
	if d.Child("Email2:ConversationId") == nil || len(d.Child("Email2:ConversationId").Opaque) != 16 || d.ChildText("Email2:IsDraft") != "0" {
		t.Fatalf("16.1 fields: %+v", d)
	}

	// nothing new: the same key and no commands
	got = c.syncOne(collection(c.ids["INBOX"], key))
	if got.ChildText("AirSync:SyncKey") != key || got.Child("AirSync:Commands") != nil {
		t.Fatalf("nothing new: %+v", got)
	}
	c.h.cfg.MailWindow = 0 // without the cap (mailwindow.go), 0 is everything
	// a wider filter brings the old message
	got = c.syncOne(collection(c.ids["INBOX"], key, E("AirSync:Options", T("AirSync:FilterType", "0"))))
	if a := commands(got, "Add"); len(a) != 1 || a[0].ChildText("AirSync:ServerId") != itemID(c.ids["INBOX"], old.UID) {
		t.Fatalf("filter 0: %+v", got)
	}
	key = got.ChildText("AirSync:SyncKey")
	// narrowed again, the old message is a SoftDelete
	got = c.syncOne(collection(c.ids["INBOX"], key, htmlOptions("3")))
	if s := commands(got, "SoftDelete"); len(s) != 1 || s[0].ChildText("AirSync:ServerId") != itemID(c.ids["INBOX"], old.UID) {
		t.Fatalf("soft delete: %+v", got)
	}
}

// TestMailRoundTrip: changes on IMAP reach the device, and the device's changes reach IMAP.
func TestMailRoundTrip(t *testing.T) {
	c := newMailClient(t)
	now := time.Now()
	m1 := c.add("INBOX", plainMessage("One", "1"), now.Add(-3*time.Hour), 0)
	m2 := c.add("INBOX", plainMessage("Two", "2"), now.Add(-2*time.Hour), 0)
	m3 := c.add("INBOX", plainMessage("Three", "3"), now.Add(-time.Hour), 0)
	inbox := c.folders["INBOX"].ID
	key, all := c.drain("INBOX", c.prime("INBOX", nil))
	if len(all) != 3 {
		t.Fatalf("first sync: %d", len(all))
	}

	// IMAP to ActiveSync: read, flagged, expunged, moved away, a new message
	if _, err := c.mh.SetFlags(inbox, m1.UID, ext.FlagSeen|ext.FlagFlagged, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := c.mh.Expunge(inbox, []uint32{m2.UID}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.mh.Move(inbox, m3.UID, c.folders["Archive"].ID); err != nil {
		t.Fatal(err)
	}
	m4 := c.add("INBOX", plainMessage("Four", "4"), now, 0)
	got := c.syncOne(collection(c.ids["INBOX"], key))
	key = got.ChildText("AirSync:SyncKey")
	ch, del, ad := commands(got, "Change"), commands(got, "Delete"), commands(got, "Add")
	if len(ch) != 1 || ch[0].ChildText("AirSync:ServerId") != itemID(c.ids["INBOX"], m1.UID) ||
		ch[0].Child("AirSync:ApplicationData").ChildText("Email:Read") != "1" ||
		ch[0].Child("AirSync:ApplicationData").Child("Email:Flag").ChildText("Email:FlagStatus") != "2" {
		t.Fatalf("change: %+v", got)
	}
	if len(del) != 2 || len(ad) != 1 || ad[0].ChildText("AirSync:ServerId") != itemID(c.ids["INBOX"], m4.UID) {
		t.Fatalf("deletes and add: %+v", got)
	}

	// ActiveSync to IMAP: read and unflag m1, flag m4; no echo of the device's own change comes back
	got = c.syncOne(collection(c.ids["INBOX"], key, E("AirSync:Commands",
		E("AirSync:Change", T("AirSync:ServerId", itemID(c.ids["INBOX"], m1.UID)), E("AirSync:ApplicationData", T("Email:Read", "0"), E("Email:Flag"))),
		E("AirSync:Change", T("AirSync:ServerId", itemID(c.ids["INBOX"], m4.UID)), E("AirSync:ApplicationData", E("Email:Flag", T("Email:FlagStatus", "2")))),
		E("AirSync:Change", T("AirSync:ServerId", itemID(c.ids["INBOX"], 999)), E("AirSync:ApplicationData", T("Email:Read", "1"))),
	)))
	key = got.ChildText("AirSync:SyncKey")
	if r := got.Child("AirSync:Responses").Child("AirSync:Change"); r.ChildText("AirSync:Status") != syncNotFound || got.Child("AirSync:Commands") != nil {
		t.Fatalf("device changes: %+v", got)
	}
	if m, _ := c.message("INBOX", m1.UID); m.Flags != 0 {
		t.Fatalf("m1 on IMAP: %v", m.Flags)
	}
	if m, _ := c.message("INBOX", m4.UID); m.Flags != ext.FlagFlagged {
		t.Fatalf("m4 on IMAP: %v", m.Flags)
	}
	got = c.syncOne(collection(c.ids["INBOX"], key))
	if got.Child("AirSync:Commands") != nil {
		t.Fatalf("echo: %+v", got)
	}
	key = got.ChildText("AirSync:SyncKey")

	// a delete goes to the Trash, which the device's Trash collection then shows; deleted there, it is gone
	trashKey, _ := c.drain("Trash", c.prime("Trash", nil))
	got = c.syncOne(collection(c.ids["INBOX"], key, E("AirSync:Commands", E("AirSync:Delete", T("AirSync:ServerId", itemID(c.ids["INBOX"], m4.UID))))))
	key = got.ChildText("AirSync:SyncKey")
	if got.Child("AirSync:Responses") != nil || got.Child("AirSync:Commands") != nil {
		t.Fatalf("delete: %+v", got)
	}
	if _, there := c.message("INBOX", m4.UID); there {
		t.Fatal("m4 still in the Inbox")
	}
	trashed, _ := c.mh.Messages(c.folders["Trash"].ID)
	if len(trashed) != 1 {
		t.Fatalf("trash: %d", len(trashed))
	}
	got = c.syncOne(collection(c.ids["Trash"], trashKey))
	trashKey = got.ChildText("AirSync:SyncKey")
	if a := commands(got, "Add"); len(a) != 1 {
		t.Fatalf("trash add: %+v", got)
	}
	got = c.syncOne(collection(c.ids["Trash"], trashKey, E("AirSync:Commands", E("AirSync:Delete", T("AirSync:ServerId", itemID(c.ids["Trash"], trashed[0].UID))))))
	if left, _ := c.mh.Messages(c.folders["Trash"].ID); len(left) != 0 {
		t.Fatalf("deleted in the Trash: %d left", len(left))
	}
	// DeletesAsMoves 0 removes at once
	m5 := c.add("INBOX", plainMessage("Five", "5"), now, 0)
	key, _ = c.drain("INBOX", key)
	c.syncOne(collection(c.ids["INBOX"], key, T("AirSync:DeletesAsMoves", "0"), E("AirSync:Commands", E("AirSync:Delete", T("AirSync:ServerId", itemID(c.ids["INBOX"], m5.UID))))))
	if trashed, _ := c.mh.Messages(c.folders["Trash"].ID); len(trashed) != 0 {
		t.Fatal("DeletesAsMoves 0 moved to the Trash")
	}
}

// TestSyncKeys: a repeated old key is answered from where the device was; an unknown key is status 3; Fetch.
func TestSyncKeys(t *testing.T) {
	c := newMailClient(t)
	m := c.add("INBOX", htmlMessage("Keys", "k@example.com"), time.Now(), 0)
	k1 := c.prime("INBOX", nil)
	got := c.syncOne(collection(c.ids["INBOX"], k1))
	k2 := got.ChildText("AirSync:SyncKey")
	again := c.syncOne(collection(c.ids["INBOX"], k1))
	if len(commands(again, "Add")) != 1 || again.ChildText("AirSync:SyncKey") == k1 {
		t.Fatalf("repeated key: %+v", again)
	}
	_ = k2
	if got := c.syncOne(collection(c.ids["INBOX"], "4242")); got.ChildText("AirSync:Status") != syncBadKey {
		t.Fatalf("unknown key: %+v", got)
	}
	if got := c.syncOne(collection("777", "0")); got.ChildText("AirSync:Status") != syncHierarchy {
		t.Fatalf("unknown collection: %+v", got)
	}
	k3 := again.ChildText("AirSync:SyncKey")
	got = c.syncOne(collection(c.ids["INBOX"], k3, T("AirSync:GetChanges", "0"), E("AirSync:Options",
		E("AirSyncBase:BodyPreference", T("AirSyncBase:Type", "1"), T("AirSyncBase:TruncationSize", "5"))),
		E("AirSync:Commands", E("AirSync:Fetch", T("AirSync:ServerId", itemID(c.ids["INBOX"], m.UID))))))
	f := got.Child("AirSync:Responses").Child("AirSync:Fetch")
	b := f.Child("AirSync:ApplicationData").Child("AirSyncBase:Body")
	if f.ChildText("AirSync:Status") != syncOK || b.ChildText("AirSyncBase:Data") != "The n" || b.ChildText("AirSyncBase:Truncated") != "1" ||
		b.ChildText("AirSyncBase:EstimatedDataSize") != strconv.Itoa(len("The numbers are in.")) {
		t.Fatalf("fetch, truncated plain text: %+v", f)
	}
	// MIME, allowed by MIMESupport 2, is the whole message
	got = c.syncOne(collection(c.ids["INBOX"], k3, T("AirSync:GetChanges", "0"), E("AirSync:Options", T("AirSync:MIMESupport", "2"),
		E("AirSyncBase:BodyPreference", T("AirSyncBase:Type", "4"))),
		E("AirSync:Commands", E("AirSync:Fetch", T("AirSync:ServerId", itemID(c.ids["INBOX"], m.UID))))))
	b = got.Child("AirSync:Responses").Child("AirSync:Fetch").Child("AirSync:ApplicationData").Child("AirSyncBase:Body")
	if b.ChildText("AirSyncBase:Type") != "4" || b.ChildText("AirSyncBase:Data") != htmlMessage("Keys", "k@example.com") {
		t.Fatalf("MIME: %+v", b)
	}
}

// TestSyncRequestForms: the empty and the partial Sync, Wait limits, too many collections, the window cap, and
// the collections that are not mail.
func TestSyncRequestForms(t *testing.T) {
	c := newMailClient(t)
	if _, out := c.post("Sync", nil); out.ChildText("AirSync:Status") != syncIncomplete {
		t.Fatalf("empty before a full one: %+v", out)
	}
	key := c.prime("INBOX", nil)
	c.syncOne(collection(c.ids["INBOX"], key))
	m := c.add("INBOX", plainMessage("Later", "x"), time.Now(), 0)
	_, out := c.post("Sync", nil)
	inbox := out.Child("AirSync:Collections").Child("AirSync:Collection")
	if a := commands(inbox, "Add"); len(a) != 1 || a[0].ChildText("AirSync:ServerId") != itemID(c.ids["INBOX"], m.UID) {
		t.Fatalf("empty Sync: %+v", out)
	}
	// partial: the last full Sync was of the Sent folder; one naming the Inbox gets both
	c.prime("Sent", nil)
	_, out = c.post("Sync", E("AirSync:Sync", E("AirSync:Collections", collection(c.ids["INBOX"], inbox.ChildText("AirSync:SyncKey"))), E("AirSync:Partial")))
	if n := len(out.Child("AirSync:Collections").Children); n != 2 {
		t.Fatalf("partial: %+v", out)
	}
	if _, out := c.post("Sync", E("AirSync:Sync", E("AirSync:Collections", collection(c.ids["INBOX"], "0")), T("AirSync:Wait", "90"))); out.ChildText("AirSync:Status") != syncBadWait || out.ChildText("AirSync:Limit") != "59" {
		t.Fatalf("wait: %+v", out)
	}
	if _, out := c.post("Sync", E("AirSync:Sync", E("AirSync:Collections", collection(c.ids["INBOX"], "0")), T("AirSync:HeartbeatInterval", "30"))); out.ChildText("AirSync:Status") != syncBadWait || out.ChildText("AirSync:Limit") != "60" {
		t.Fatalf("heartbeat: %+v", out)
	}
	many := E("AirSync:Collections")
	for i := 0; i <= maxSyncCollections; i++ {
		many.Children = append(many.Children, collection(strconv.Itoa(i+1), "0"))
	}
	if _, out := c.post("Sync", E("AirSync:Sync", many)); out.ChildText("AirSync:Status") != syncTooMany {
		t.Fatalf("too many: %+v", out)
	}
	if parseWindow("100000", 1) != maxWindow || parseWindow("", 7) != 7 || parseWindow("-3", 7) != 7 {
		t.Fatal("window")
	}
	// Calendar is empty until its slice; a device command there is refused
	calKey := c.prime("Calendar", nil)
	got := c.syncOne(collection(c.ids["Calendar"], calKey, E("AirSync:Commands", E("AirSync:Add", T("AirSync:ClientId", "c1")))))
	if got.Child("AirSync:Commands") != nil || got.Child("AirSync:Responses").Child("AirSync:Add").ChildText("AirSync:Status") != syncConvert {
		t.Fatalf("calendar: %+v", got)
	}
}

// TestSyncWait: a Sync with a Wait is held until a message arrives.
func TestSyncWait(t *testing.T) {
	c := newMailClient(t)
	c.h.sleep, c.h.pollEvery, c.h.maxHold = sleepCtx, 5*time.Millisecond, 3*time.Second
	key, _ := c.drain("INBOX", c.prime("INBOX", nil))
	go func() {
		time.Sleep(50 * time.Millisecond)
		_, _ = c.mh.Append(c.folders["INBOX"].ID, strings.NewReader(plainMessage("Pushed", "now")), time.Now(), 0, nil)
	}()
	start := time.Now()
	got := c.syncOne(collection(c.ids["INBOX"], key), T("AirSync:Wait", "1"))
	if len(commands(got, "Add")) != 1 || time.Since(start) > 2*time.Second {
		t.Fatalf("held sync: %v %+v", time.Since(start), got)
	}
	// nothing arrives: the hold ends at maxHold with no commands
	c.h.maxHold = 30 * time.Millisecond
	got = c.syncOne(collection(c.ids["INBOX"], got.ChildText("AirSync:SyncKey")), T("AirSync:Wait", "1"))
	if got.Child("AirSync:Commands") != nil || got.ChildText("AirSync:Status") != syncOK {
		t.Fatalf("hold ran out: %+v", got)
	}
}

func TestGetItemEstimate(t *testing.T) {
	c := newMailClient(t)
	for i := 0; i < 3; i++ {
		c.add("INBOX", plainMessage("E"+strconv.Itoa(i), "x"), time.Now(), 0)
	}
	est := func(key string) *Node {
		_, out := c.post("GetItemEstimate", E("GetItemEstimate:GetItemEstimate", E("GetItemEstimate:Collections",
			E("GetItemEstimate:Collection", T("AirSync:SyncKey", key), T("GetItemEstimate:CollectionId", c.ids["INBOX"])))))
		return out.Child("GetItemEstimate:Response")
	}
	if r := est("0"); r.ChildText("GetItemEstimate:Status") != gieNotPrimed {
		t.Fatalf("not primed: %+v", r)
	}
	key := c.prime("INBOX", nil)
	if r := est(key); r.ChildText("GetItemEstimate:Status") != gieOK || r.Child("GetItemEstimate:Collection").ChildText("GetItemEstimate:Estimate") != "3" {
		t.Fatalf("estimate: %+v", r)
	}
	if r := est("99"); r.ChildText("GetItemEstimate:Status") != gieBadSyncKey {
		t.Fatalf("bad key: %+v", r)
	}
}

func TestMoveItems(t *testing.T) {
	c := newMailClient(t)
	m := c.add("INBOX", plainMessage("Move me", "x"), time.Now(), 0)
	inboxKey, _ := c.drain("INBOX", c.prime("INBOX", nil))
	archiveKey, _ := c.drain("Archive", c.prime("Archive", nil))
	_, out := c.post("MoveItems", E("Move:MoveItems",
		E("Move:Move", T("Move:SrcMsgId", itemID(c.ids["INBOX"], m.UID)), T("Move:SrcFldId", c.ids["INBOX"]), T("Move:DstFldId", c.ids["Archive"])),
		E("Move:Move", T("Move:SrcMsgId", itemID(c.ids["INBOX"], 404)), T("Move:SrcFldId", c.ids["INBOX"]), T("Move:DstFldId", c.ids["Archive"])),
		E("Move:Move", T("Move:SrcMsgId", itemID(c.ids["INBOX"], m.UID)), T("Move:SrcFldId", c.ids["INBOX"]), T("Move:DstFldId", c.ids["Calendar"]))))
	rs := out.Children
	if len(rs) != 3 || rs[0].ChildText("Move:Status") != moveOK || rs[1].ChildText("Move:Status") != moveBadSource || rs[2].ChildText("Move:Status") != moveBadDest {
		t.Fatalf("moves: %+v", out)
	}
	moved, _ := c.mh.Messages(c.folders["Archive"].ID)
	if len(moved) != 1 || rs[0].ChildText("Move:DstMsgId") != itemID(c.ids["Archive"], moved[0].UID) {
		t.Fatalf("moved: %+v %+v", moved, rs[0])
	}
	// the device already did the move: neither a Delete in the Inbox nor an Add in the Archive comes back
	if got := c.syncOne(collection(c.ids["INBOX"], inboxKey)); got.Child("AirSync:Commands") != nil {
		t.Fatalf("inbox after move: %+v", got)
	}
	if got := c.syncOne(collection(c.ids["Archive"], archiveKey)); got.Child("AirSync:Commands") != nil {
		t.Fatalf("archive after move: %+v", got)
	}
}

func TestItemOperations(t *testing.T) {
	c := newMailClient(t)
	m := c.add("INBOX", htmlMessage("Fetch", "f@example.com"), time.Now(), 0)
	key, all := c.drain("INBOX", c.prime("INBOX", nil))
	_ = key
	ref := all[0].Child("AirSync:ApplicationData").Child("AirSyncBase:Attachments").Child("AirSyncBase:Attachment").ChildText("AirSyncBase:FileReference")
	_, out := c.post("ItemOperations", E("ItemOperations:ItemOperations",
		E("ItemOperations:Fetch", T("ItemOperations:Store", "Mailbox"), T("AirSyncBase:FileReference", ref)),
		E("ItemOperations:Fetch", T("ItemOperations:Store", "Mailbox"), T("AirSyncBase:FileReference", ref), E("ItemOperations:Options", T("ItemOperations:Range", "0-3"))),
		E("ItemOperations:Fetch", T("ItemOperations:Store", "Mailbox"), T("AirSync:CollectionId", c.ids["INBOX"]), T("AirSync:ServerId", itemID(c.ids["INBOX"], m.UID)),
			E("ItemOperations:Options", T("AirSync:MIMESupport", "2"), E("AirSyncBase:BodyPreference", T("AirSyncBase:Type", "4")))),
		E("ItemOperations:Fetch", T("ItemOperations:Store", "Mailbox"), T("AirSyncBase:FileReference", ref+"9")),
		E("ItemOperations:Fetch", T("ItemOperations:Store", "DocumentLibrary"), T("AirSyncBase:FileReference", ref))))
	if out.ChildText("ItemOperations:Status") != ioOK {
		t.Fatalf("item operations: %+v", out)
	}
	f := out.Child("ItemOperations:Response").Children
	data, _ := base64.StdEncoding.DecodeString(f[0].Child("ItemOperations:Properties").ChildText("ItemOperations:Data"))
	if f[0].ChildText("ItemOperations:Status") != ioOK || !bytes.Equal(data, pdfBytes) ||
		f[0].Child("ItemOperations:Properties").ChildText("AirSyncBase:ContentType") != "application/pdf" {
		t.Fatalf("attachment: %+v", f[0])
	}
	part, _ := base64.StdEncoding.DecodeString(f[1].Child("ItemOperations:Properties").ChildText("ItemOperations:Data"))
	if string(part) != "%PDF" || f[1].Child("ItemOperations:Properties").ChildText("ItemOperations:Total") != strconv.Itoa(len(pdfBytes)) {
		t.Fatalf("range: %+v", f[1])
	}
	if b := f[2].Child("ItemOperations:Properties").Child("AirSyncBase:Body"); f[2].ChildText("ItemOperations:Status") != ioOK ||
		b.ChildText("AirSyncBase:Data") != htmlMessage("Fetch", "f@example.com") {
		t.Fatalf("message as MIME: %+v", f[2])
	}
	if f[3].ChildText("ItemOperations:Status") != ioBadAttach || f[4].ChildText("ItemOperations:Status") != ioBadStore {
		t.Fatalf("refusals: %+v %+v", f[3], f[4])
	}
	// EmptyFolderContents
	c.add("Trash", plainMessage("Junked", "x"), time.Now(), 0)
	_, out = c.post("ItemOperations", E("ItemOperations:ItemOperations", E("ItemOperations:EmptyFolderContents", T("AirSync:CollectionId", c.ids["Trash"]))))
	if out.Child("ItemOperations:Response").Child("ItemOperations:EmptyFolderContents").ChildText("ItemOperations:Status") != ioOK {
		t.Fatalf("empty: %+v", out)
	}
	if left, _ := c.mh.Messages(c.folders["Trash"].ID); len(left) != 0 {
		t.Fatal("the Trash is not empty")
	}
}

// fakeSubmitter records what it is asked to send.
type fakeSubmitter struct {
	mu     sync.Mutex
	from   string
	rcpts  []string
	msg    []byte
	refuse error
	n      int
}

func (f *fakeSubmitter) Submit(_ context.Context, _ Account, from string, rcpts []string, msg []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.refuse != nil {
		return f.refuse
	}
	f.from, f.rcpts, f.msg = from, rcpts, msg
	f.n++
	return nil
}

func sendMail(clientID, mime string, save bool) *Node {
	n := E("ComposeMail:SendMail", T("ComposeMail:ClientId", clientID))
	if save {
		n.Children = append(n.Children, E("ComposeMail:SaveInSentItems"))
	}
	n.Children = append(n.Children, &Node{Name: "ComposeMail:Mime", Opaque: []byte(mime)})
	return n
}

func TestSendMail(t *testing.T) {
	c := newMailClient(t)
	sub := &fakeSubmitter{}
	if _, out := c.post("SendMail", sendMail("s0", "To: a@example.com\r\nSubject: x\r\n\r\nx\r\n", false)); out.ChildText("ComposeMail:Status") != statusSubmissionFailed {
		t.Fatalf("without a submitter: %+v", out)
	}
	c.h.SetSubmitter(sub)
	msg := "From: phone@mail.example.com\nTo: dave@example.com\nBcc: secret@example.com\nSubject: Hello\n\nHi Dave.\n"
	w, out := c.post("SendMail", sendMail("s1", msg, true))
	if w.StatusCode != http.StatusOK || out != nil {
		t.Fatalf("send: %d %+v", w.StatusCode, out)
	}
	if sub.from != "phone@mail.example.com" || !slices.Equal(sub.rcpts, []string{"dave@example.com", "secret@example.com"}) ||
		bytes.Contains(sub.msg, []byte("Bcc:")) || !bytes.Contains(sub.msg, []byte("Subject: Hello\r\n")) {
		t.Fatalf("sent: %q %v %q", sub.from, sub.rcpts, sub.msg)
	}
	saved, _ := c.mh.Messages(c.folders["Sent"].ID)
	if len(saved) != 1 || saved[0].Flags != ext.FlagSeen {
		t.Fatalf("saved: %+v", saved)
	}
	rc, _ := c.mh.OpenMessage(saved[0])
	body, _ := io.ReadAll(rc)
	rc.Close()
	if !bytes.Contains(body, []byte("Bcc: secret@example.com")) {
		t.Fatalf("the saved copy keeps Bcc: %q", body)
	}
	// the same ClientId again is not sent twice
	if _, out := c.post("SendMail", sendMail("s1", msg, true)); out.ChildText("ComposeMail:Status") != statusPreviouslySent || sub.n != 1 {
		t.Fatalf("repeat: %+v", out)
	}
	// an alias may send; another address may not; no From gets the account's
	if _, out := c.post("SendMail", sendMail("s2", "From: Alias <alias@mail.example.com>\r\nTo: e@example.com\r\n\r\nx\r\n", false)); out != nil || sub.from != "alias@mail.example.com" {
		t.Fatalf("alias: %+v %s", out, sub.from)
	}
	if _, out := c.post("SendMail", sendMail("s3", "From: boss@example.com\r\nTo: e@example.com\r\n\r\nx\r\n", false)); out.ChildText("ComposeMail:Status") != statusSubmissionFailed {
		t.Fatalf("not owned: %+v", out)
	}
	if _, out := c.post("SendMail", sendMail("s4", "To: e@example.com\r\nSubject: no from\r\n\r\nx\r\n", false)); out != nil || !bytes.HasPrefix(sub.msg, []byte("From: <phone@mail.example.com>\r\n")) {
		t.Fatalf("no From: %+v %q", out, sub.msg)
	}
	if _, out := c.post("SendMail", sendMail("s5", "From: phone@mail.example.com\r\nSubject: nobody\r\n\r\nx\r\n", false)); out.ChildText("ComposeMail:Status") != statusNoRecipient {
		t.Fatalf("no recipients: %+v", out)
	}
	sub.refuse = &SubmitRefusal{Recipients: map[string]string{"x@example.com": "550 5.1.1 No such recipient here"}}
	if _, out := c.post("SendMail", sendMail("s6", "To: x@example.com\r\n\r\nx\r\n", false)); out.ChildText("ComposeMail:Status") != statusRecipientUnknown {
		t.Fatalf("refused recipient: %+v", out)
	}
	// refused, the ClientId may be used again
	sub.refuse = nil
	if _, out := c.post("SendMail", sendMail("s6", "To: x@example.com\r\n\r\nx\r\n", false)); out != nil {
		t.Fatalf("retry after a refusal: %+v", out)
	}
	sub.refuse = &SubmitRefusal{Code: 452, Temporary: true, Reply: "452 4.5.3 Too many recipients"}
	if _, out := c.post("SendMail", sendMail("s7", "To: x@example.com\r\n\r\nx\r\n", false)); out.ChildText("ComposeMail:Status") != statusRetryLater {
		t.Fatalf("temporary: %+v", out)
	}
}

func TestSmartReplyAndForward(t *testing.T) {
	c := newMailClient(t)
	sub := &fakeSubmitter{}
	c.h.SetSubmitter(sub)
	orig := c.add("INBOX", htmlMessage("Quarterly report", "q2@example.com"), time.Now(), ext.FlagSeen)
	c.drain("INBOX", c.prime("INBOX", nil))
	src := E("ComposeMail:Source", T("ComposeMail:FolderId", c.ids["INBOX"]), T("ComposeMail:ItemId", itemID(c.ids["INBOX"], orig.UID)))

	reply := E("ComposeMail:SmartReply", T("ComposeMail:ClientId", "r1"), src, &Node{Name: "ComposeMail:Mime",
		Opaque: []byte("From: phone@mail.example.com\r\nTo: alice@example.com\r\nSubject: Re: Quarterly report\r\n\r\nThanks!\r\n")})
	if _, out := c.post("SmartReply", reply); out != nil {
		t.Fatalf("reply: %+v", out)
	}
	if !bytes.Contains(sub.msg, []byte("In-Reply-To: <q2@example.com>\r\n")) || !bytes.Contains(sub.msg, []byte("References: <q2@example.com>\r\n")) {
		t.Fatalf("reply headers: %q", sub.msg)
	}
	if m, _ := c.message("INBOX", orig.UID); m.Flags&ext.FlagAnswered == 0 {
		t.Fatal("the original is not answered")
	}

	fwd := E("ComposeMail:SmartForward", T("ComposeMail:ClientId", "f1"), src, &Node{Name: "ComposeMail:Mime",
		Opaque: []byte("From: phone@mail.example.com\r\nTo: erin@example.com\r\nSubject: Fwd: Quarterly report\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nSee below.\r\n")})
	if _, out := c.post("SmartForward", fwd); out != nil {
		t.Fatalf("forward: %+v", out)
	}
	if !bytes.Contains(sub.msg, []byte("multipart/mixed")) || !bytes.Contains(sub.msg, []byte(base64.StdEncoding.EncodeToString(pdfBytes))) ||
		!bytes.Contains(sub.msg, []byte("See below.")) || !slices.Equal(sub.rcpts, []string{"erin@example.com"}) {
		t.Fatalf("forward with the attachment: %q", sub.msg)
	}
	if m, _ := c.message("INBOX", orig.UID); !slices.Contains(m.Keywords, forwardedKeyword) {
		t.Fatalf("the original is not $Forwarded: %v", m.Keywords)
	}
	// ReplaceMime: the device's message as it is
	fwd2 := E("ComposeMail:SmartForward", T("ComposeMail:ClientId", "f2"), src, E("ComposeMail:ReplaceMime"), &Node{Name: "ComposeMail:Mime",
		Opaque: []byte("From: phone@mail.example.com\r\nTo: erin@example.com\r\nSubject: Fwd\r\n\r\nOnly this.\r\n")})
	if _, out := c.post("SmartForward", fwd2); out != nil || bytes.Contains(sub.msg, []byte("multipart/mixed")) {
		t.Fatalf("ReplaceMime: %+v %q", out, sub.msg)
	}
	missing := E("ComposeMail:SmartReply", T("ComposeMail:ClientId", "r2"), E("ComposeMail:Source", T("ComposeMail:LongId", itemID(c.ids["INBOX"], 4040))),
		&Node{Name: "ComposeMail:Mime", Opaque: []byte("To: a@example.com\r\n\r\nx\r\n")})
	if _, out := c.post("SmartReply", missing); out.ChildText("ComposeMail:Status") != statusItemNotFound {
		t.Fatalf("missing original: %+v", out)
	}
}

func TestSearchAndFind(t *testing.T) {
	c := newMailClient(t)
	now := time.Now()
	hit1 := c.add("INBOX", plainMessage("Invoice 1001", "Please pay the invoice."), now.Add(-time.Hour), 0)
	c.add("INBOX", plainMessage("Holiday", "See you in March."), now, 0)
	hit2 := c.add("Archive", plainMessage("Old invoice", "The invoice is settled."), now.Add(-48*time.Hour), 0)
	search := func(free string, extra ...*Node) *Node {
		and := E("Search:And", append([]*Node{T("AirSync:Class", "Email"), T("Search:FreeText", free)}, extra...)...)
		_, out := c.post("Search", E("Search:Search", E("Search:Store", T("Search:Name", "Mailbox"), E("Search:Query", and),
			E("Search:Options", T("Search:Range", "0-9"), E("AirSyncBase:BodyPreference", T("AirSyncBase:Type", "1"), T("AirSyncBase:TruncationSize", "100"))))))
		return out.Child("Search:Response").Child("Search:Store")
	}
	st := search("INVOICE")
	var ids []string
	for _, r := range st.Children {
		if r.Name == "Search:Result" {
			ids = append(ids, r.ChildText("Search:LongId"))
		}
	}
	if st.ChildText("Search:Status") != searchOK || st.ChildText("Search:Total") != "2" || st.ChildText("Search:Range") != "0-1" ||
		!slices.Equal(ids, []string{itemID(c.ids["INBOX"], hit1.UID), itemID(c.ids["Archive"], hit2.UID)}) {
		t.Fatalf("search: %+v", st)
	}
	if r := st.Child("Search:Result").Child("Search:Properties"); r.ChildText("Email:Subject") != "Invoice 1001" {
		t.Fatalf("properties: %+v", r)
	}
	// in one folder
	if st := search("invoice", T("AirSync:CollectionId", c.ids["Archive"])); st.ChildText("Search:Total") != "1" {
		t.Fatalf("one folder: %+v", st)
	}
	// every word must be there
	if st := search("invoice march"); st.ChildText("Search:Total") != "0" || st.Child("Search:Result") == nil {
		t.Fatalf("no results: %+v", st)
	}
	// a result's LongId fetches the message
	_, out := c.post("ItemOperations", E("ItemOperations:ItemOperations", E("ItemOperations:Fetch", T("ItemOperations:Store", "Mailbox"), T("Search:LongId", ids[1]))))
	if f := out.Child("ItemOperations:Response").Child("ItemOperations:Fetch"); f.ChildText("ItemOperations:Status") != ioOK ||
		f.Child("ItemOperations:Properties").ChildText("Email:Subject") != "Old invoice" {
		t.Fatalf("LongId fetch: %+v", out)
	}
	// without a directory the GAL finds nothing
	_, out = c.post("Search", E("Search:Search", E("Search:Store", T("Search:Name", "GAL"), T("Search:Query", "dave"))))
	if out.Child("Search:Response").Child("Search:Store").ChildText("Search:Total") != "0" {
		t.Fatalf("GAL: %+v", out)
	}

	// Find (16.1)
	_, out = c.post("Find", E("Find:Find", T("Find:SearchId", "s1"), E("Find:ExecuteSearch", E("Find:MailBoxSearchCriterion",
		E("Find:Query", T("AirSync:Class", "Email"), T("AirSync:CollectionId", c.ids["INBOX"]), T("Find:FreeText", "invoice")),
		E("Find:Options", T("Find:Range", "0-4"), E("Find:DeepTraversal"))))))
	resp := out.Child("Find:Response")
	if out.ChildText("Find:Status") != findOK || resp.ChildText("Find:Total") != "1" ||
		resp.Child("Find:Result").ChildText("AirSync:ServerId") != itemID(c.ids["INBOX"], hit1.UID) ||
		resp.Child("Find:Result").Child("Find:Properties").ChildText("Find:Preview") != "Please pay the invoice." {
		t.Fatalf("find: %+v", out)
	}
}

// Search and Find open only the messages that the folder, the dates and the flags, known from memory, leave
// (docs/SEARCH-INDEX.md, slice 5.0). No message here has the word, so no result is read again to show it.
func TestSearchOpensOnlyWhatMemoryLeaves(t *testing.T) {
	c := newMailClient(t)
	for month := 1; month <= 12; month++ {
		for day, folder := range []string{"INBOX", "Archive"} {
			c.add(folder, plainMessage("Status", "The projektplan."), time.Date(2026, time.Month(month), 10+day, 12, 0, 0, 0, time.UTC), 0)
		}
	}
	c.add("INBOX", plainMessage("Status", "The projektplan."), time.Date(2026, 6, 20, 12, 0, 0, 0, time.UTC), ext.FlagDeleted)
	received := func(op, date string) *Node {
		return E("Search:"+op, &Node{Name: "Email:DateReceived"}, T("Search:Value", date))
	}
	june := []*Node{received("GreaterThan", "2026-06-01T00:00:00.000Z"), received("LessThan", "2026-07-01T00:00:00.000Z")}
	inbox := T("AirSync:CollectionId", c.ids["INBOX"])
	for name, tc := range map[string]struct {
		conditions []*Node
		opens      int64
	}{
		"every folder":         {nil, 24},
		"one folder":           {[]*Node{inbox}, 12},
		"a month":              {june, 2},
		"a month of a folder":  {append([]*Node{inbox}, june...), 1},
		"a month without mail": {[]*Node{received("GreaterThan", "2027-01-01T00:00:00.000Z")}, 0},
	} {
		// the free text first, as a device may send it
		and := E("Search:And", append([]*Node{T("AirSync:Class", "Email"), T("Search:FreeText", "absent")}, tc.conditions...)...)
		before := testHost(c.h).BlobOpens()
		_, out := c.post("Search", E("Search:Search", E("Search:Store", T("Search:Name", "Mailbox"), E("Search:Query", and))))
		opens := testHost(c.h).BlobOpens() - before
		if st := out.Child("Search:Response").Child("Search:Store"); st.ChildText("Search:Status") != searchOK || st.ChildText("Search:Total") != "0" || opens != tc.opens {
			t.Errorf("%s: %d files opened, want %d: %+v", name, opens, tc.opens, st)
		}
	}
	before := testHost(c.h).BlobOpens()
	_, out := c.post("Find", E("Find:Find", T("Find:SearchId", "s1"), E("Find:ExecuteSearch", E("Find:MailBoxSearchCriterion",
		E("Find:Query", T("Find:FreeText", "absent"), T("AirSync:Class", "Email"), inbox)))))
	if opens := testHost(c.h).BlobOpens() - before; out.ChildText("Find:Status") != findOK || opens != 12 {
		t.Errorf("Find: %d files opened, want 12: %+v", opens, out)
	}
}

func TestDrafts(t *testing.T) {
	c := newMailClient(t)
	sub := &fakeSubmitter{}
	c.h.SetSubmitter(sub)
	key, _ := c.drain("Drafts", c.prime("Drafts", nil))
	got := c.syncOne(collection(c.ids["Drafts"], key, E("AirSync:Commands", E("AirSync:Add", T("AirSync:ClientId", "d1"), E("AirSync:ApplicationData",
		T("Email:To", "\"Zoë\" <zoe@example.com>"), T("Email:Subject", "Plan för veckan"), T("Email:Importance", "2"),
		E("AirSyncBase:Body", T("AirSyncBase:Type", "1"), T("AirSyncBase:Data", "First draft")),
		E("AirSyncBase:Attachments", E("AirSyncBase:Add", T("AirSyncBase:ClientId", "a1"), T("AirSyncBase:DisplayName", "notes.txt"),
			T("AirSyncBase:ContentType", "text/plain"), &Node{Name: "AirSyncBase:Content", Opaque: []byte("attached text")})))))))
	key = got.ChildText("AirSync:SyncKey")
	r := got.Child("AirSync:Responses").Child("AirSync:Add")
	if r.ChildText("AirSync:Status") != syncOK || r.Child("AirSyncBase:Attachments").Child("AirSyncBase:Attachment").ChildText("AirSyncBase:FileReference") == "" {
		t.Fatalf("draft add: %+v", got)
	}
	_, uid, _ := parseItemID(r.ChildText("AirSync:ServerId"))
	m, ok := c.message("Drafts", uid)
	if !ok || m.Flags != ext.FlagSeen|ext.FlagDraft {
		t.Fatalf("draft on IMAP: %+v", m)
	}
	rc, _ := c.mh.OpenMessage(m)
	raw, _ := io.ReadAll(rc)
	rc.Close()
	if !bytes.Contains(raw, []byte("Importance: high")) || !bytes.Contains(raw, []byte("=?utf-8?q?Zo=C3=AB?= <zoe@example.com>")) ||
		!bytes.Contains(raw, []byte(base64.StdEncoding.EncodeToString([]byte("First draft")))) || !bytes.Contains(raw, []byte("notes.txt")) {
		t.Fatalf("draft message: %q", raw)
	}
	// the Add is not echoed back
	got = c.syncOne(collection(c.ids["Drafts"], key))
	if got.Child("AirSync:Commands") != nil {
		t.Fatalf("draft echo: %+v", got)
	}
	key = got.ChildText("AirSync:SyncKey")
	// 14.1 may not add drafts
	c.version = "14.1"
	got = c.syncOne(collection(c.ids["Drafts"], key, E("AirSync:Commands", E("AirSync:Add", T("AirSync:ClientId", "d2"), E("AirSync:ApplicationData")))))
	if got.Child("AirSync:Responses").Child("AirSync:Add").ChildText("AirSync:Status") != syncConvert {
		t.Fatalf("14.1 draft: %+v", got)
	}
	c.version = "16.1"
	key = got.ChildText("AirSync:SyncKey")
	// edited and sent: made again, sent, filed in Sent, the old draft gone
	got = c.syncOne(collection(c.ids["Drafts"], key, E("AirSync:Commands", E("AirSync:Change", T("AirSync:ServerId", r.ChildText("AirSync:ServerId")),
		E("AirSync:ApplicationData", E("AirSyncBase:Body", T("AirSyncBase:Type", "1"), T("AirSyncBase:Data", "Final text")), T("Email2:Send", "1"))))))
	if got.Child("AirSync:Responses") != nil {
		t.Fatalf("draft send: %+v", got)
	}
	if sub.n != 1 || !slices.Equal(sub.rcpts, []string{"zoe@example.com"}) || !bytes.Contains(sub.msg, []byte(base64.StdEncoding.EncodeToString([]byte("Final text")))) ||
		!bytes.Contains(sub.msg, []byte("notes.txt")) {
		t.Fatalf("sent draft: %v %q", sub.rcpts, sub.msg)
	}
	if left, _ := c.mh.Messages(c.folders["Drafts"].ID); len(left) != 0 {
		t.Fatalf("drafts left: %+v", left)
	}
	if sent, _ := c.mh.Messages(c.folders["Sent"].ID); len(sent) != 1 {
		t.Fatalf("sent: %+v", sent)
	}
}

// TestMailCommandsOffByDefault: every mail command answers 404 for a mailbox without ActiveSync.
func TestMailCommandsOffByDefault(t *testing.T) {
	h := newTestHandler(t, fakeLogins{})
	for _, cmd := range []string{"Sync", "GetItemEstimate", "ItemOperations", "MoveItems", "SendMail", "SmartReply", "SmartForward", "Search", "Find"} {
		w, _ := do(t, h, call{query: strings.Replace(query(cmd), "phone%40", "noeas%40", 1), user: offUser, pass: testPW, version: "16.1", body: E("AirSync:Sync")})
		if w.Code != http.StatusNotFound {
			t.Errorf("%s: %d", cmd, w.Code)
		}
	}
}

// TestMailCommandsNeedProvision: before Provision every mail command answers status 142.
func TestMailCommandsNeedProvision(t *testing.T) {
	h := newTestHandler(t, fakeLogins{})
	for cmd, body := range map[string]*Node{
		"Sync":            E("AirSync:Sync"),
		"GetItemEstimate": E("GetItemEstimate:GetItemEstimate"),
		"ItemOperations":  E("ItemOperations:ItemOperations"),
		"MoveItems":       E("Move:MoveItems"),
		"SendMail":        E("ComposeMail:SendMail"),
		"Search":          E("Search:Search"),
		"Find":            E("Find:Find"),
	} {
		_, out := do(t, h, call{query: query(cmd), user: testUser, pass: testPW, version: "16.1", body: body})
		if !strings.Contains(nodeString(out), statusDeviceNotProvisioned) {
			t.Errorf("%s: %s", cmd, nodeString(out))
		}
	}
}

func nodeString(n *Node) string {
	if n == nil {
		return ""
	}
	s := n.Name + "(" + n.Text
	for _, c := range n.Children {
		s += " " + nodeString(c)
	}
	return s + ")"
}

// TestRecordedTokens decodes WBXML assembled by hand from the token tables of [MS-ASWBXML] 2.1.2.1, so the code
// pages added for the mail class are checked against the published values, not only against the encoder.
func TestRecordedTokens(t *testing.T) {
	for name, tc := range map[string]struct {
		b    []byte
		want string
	}{
		"ItemOperations Fetch of an attachment": {
			[]byte{0x03, 0x01, 0x6A, 0x00, 0x00, 0x14, 0x45, 0x46, 0x47, 0x03, 'M', 'a', 'i', 'l', 'b', 'o', 'x', 0x00, 0x01,
				0x00, 0x11, 0x51, 0x03, '5', ':', '3', ':', '4', 0x00, 0x01, 0x01, 0x01},
			"ItemOperations:ItemOperations( ItemOperations:Fetch( ItemOperations:Store(Mailbox) AirSyncBase:FileReference(5:3:4)))",
		},
		"MoveItems": {
			[]byte{0x03, 0x01, 0x6A, 0x00, 0x00, 0x05, 0x45, 0x46, 0x47, 0x03, '2', ':', '7', 0x00, 0x01, 0x48, 0x03, '2', 0x00, 0x01,
				0x49, 0x03, '9', 0x00, 0x01, 0x01, 0x01},
			"Move:MoveItems( Move:Move( Move:SrcMsgId(2:7) Move:SrcFldId(2) Move:DstFldId(9)))",
		},
		"SendMail": {
			[]byte{0x03, 0x01, 0x6A, 0x00, 0x00, 0x15, 0x45, 0x51, 0x03, 'c', '1', 0x00, 0x01, 0x08, 0x50, 0xC3, 0x02, 'h', 'i', 0x01, 0x01},
			"ComposeMail:SendMail( ComposeMail:ClientId(c1) ComposeMail:SaveInSentItems() ComposeMail:Mime())",
		},
		"a Sync change of the read state and the flag": {
			[]byte{0x03, 0x01, 0x6A, 0x00, 0x48, 0x4D, 0x03, '2', ':', '1', 0x00, 0x01, 0x5D, 0x00, 0x02, 0x55, 0x03, '1', 0x00, 0x01,
				0x7A, 0x7B, 0x03, '2', 0x00, 0x01, 0x01, 0x01, 0x01},
			"AirSync:Change( AirSync:ServerId(2:1) AirSync:ApplicationData( Email:Read(1) Email:Flag( Email:FlagStatus(2))))",
		},
		"Search and Find": {
			[]byte{0x03, 0x01, 0x6A, 0x00, 0x00, 0x0F, 0x45, 0x47, 0x48, 0x03, 'M', 0x00, 0x01, 0x01, 0x01},
			"Search:Search( Search:Store( Search:Name(M)))",
		},
		"Find": {
			[]byte{0x03, 0x01, 0x6A, 0x00, 0x00, 0x19, 0x45, 0x46, 0x03, 's', 0x00, 0x01, 0x47, 0x48, 0x49, 0x4B, 0x03, 'x', 0x00, 0x01, 0x01, 0x01, 0x01, 0x01},
			"Find:Find( Find:SearchId(s) Find:ExecuteSearch( Find:MailBoxSearchCriterion( Find:Query( Find:FreeText(x)))))",
		},
		"Email2 and GetItemEstimate": {
			[]byte{0x03, 0x01, 0x6A, 0x00, 0x00, 0x06, 0x45, 0x47, 0x48, 0x4A, 0x03, '3', 0x00, 0x01, 0x00, 0x16, 0x55, 0x03, '1', 0x00, 0x01, 0x01, 0x01, 0x01},
			"GetItemEstimate:GetItemEstimate( GetItemEstimate:Collections( GetItemEstimate:Collection( GetItemEstimate:CollectionId(3) Email2:IsDraft(1))))",
		},
	} {
		n, err := Decode(tc.b)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if got := nodeString(n); got != tc.want {
			t.Errorf("%s:\n got %s\nwant %s", name, got, tc.want)
		}
	}
	// every element of every page encodes and decodes to itself
	for name := range tagCodes {
		b, err := Encode(T(name, "x"))
		if err != nil {
			t.Fatal(err)
		}
		if n, err := Decode(b); err != nil || n.Name != name || n.Text != "x" {
			t.Fatalf("%s: %v %+v", name, err, n)
		}
	}
}

func TestUIDSet(t *testing.T) {
	s := uidSet{1, 2, 3, 5, 9, 10}
	if s.String() != "1-3,5,9-10" {
		t.Fatal(s.String())
	}
	back, err := parseUIDSet(s.String())
	if err != nil || !slices.Equal(back, s) {
		t.Fatalf("%v %v", back, err)
	}
	for _, bad := range []string{"0", "3,2", "1-1", "2-1", "01", "1,,2", "a", "1-2-3", "4294967296"} {
		if _, err := parseUIDSet(bad); err == nil {
			t.Errorf("%q parsed", bad)
		}
	}
	if s.without(map[uint32]bool{2: true, 9: true}).String() != "1,3,5,10" || s.with([]uint32{4, 4, 11}).String() != "1-5,9-11" {
		t.Fatal("set operations")
	}
}

func TestStateShedsMailWhenTooBig(t *testing.T) {
	s := &easState{Version: stateVersion, Devices: map[string]*deviceState{
		"old": {LastSeen: time.Unix(100, 0), Mail: map[string]*collState{"f": {Key: 1, Prev: &collSnap{Key: 1}}}},
		"new": {LastSeen: time.Unix(200, 0), Mail: map[string]*collState{"f": {Key: 1}}},
	}}
	if !s.shed() || s.Devices["old"].Mail["f"].Prev != nil {
		t.Fatal("the snapshots go first")
	}
	if !s.shed() || s.Devices["old"].Mail != nil || s.Devices["new"].Mail == nil {
		t.Fatal("then the device seen longest ago")
	}
	if !s.shed() || s.shed() {
		t.Fatal("then the next, then nothing is left")
	}
}

func FuzzParseUIDSet(f *testing.F) {
	for _, s := range []string{"", "1", "1-3,5", "4294967295", "1-1000000"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		set, err := parseUIDSet(s)
		if err != nil {
			return
		}
		if again, err := parseUIDSet(set.String()); err != nil || !slices.Equal(again, set) {
			t.Fatalf("%q: %v %v", s, again, err)
		}
	})
}

// Item ids and file references are read in their canonical form only (nightly fuzz failure on "0:1:+1").
func TestItemIDsCanonical(t *testing.T) {
	for _, s := range []string{"0:1:+1", "0:1:-1", "0:1: 1", "0:1:1 ", "0:1:01", "0:1:0", "0:1:", "0:1:100001",
		"0:+1:1", "0:01:1", "0: 1:1", "0:0:1", "0:4294967296:1", "0:1:٣"} {
		if _, _, _, ok := parseFileRef(s); ok {
			t.Errorf("file reference %q accepted", s)
		}
	}
	for _, s := range []string{"0:+1", "0:-1", "0: 1", "0:1 ", "0:01", "0:0", "0:", ":1", "0:4294967296"} {
		if _, _, ok := parseItemID(s); ok {
			t.Errorf("item %q accepted", s)
		}
	}
	if col, uid, idx, ok := parseFileRef("12:4294967295:100000"); !ok || col != "12" || uid != 4294967295 || idx != 100000 {
		t.Errorf("file reference: %q %d %d %v", col, uid, idx, ok)
	}
	if col, uid, ok := parseItemID("5:3"); !ok || col != "5" || uid != 3 {
		t.Errorf("item: %q %d %v", col, uid, ok)
	}
}

func FuzzItemIDs(f *testing.F) {
	for _, s := range []string{"5:3", "5:3:4", ":", "a:b:c", "1:0", "12:4294967295:7", "0:1:+1", "0:+1", "0:1:-1", "0:1: 1"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if col, uid, ok := parseItemID(s); ok && itemID(col, uid) != s {
			t.Fatalf("item %q", s)
		}
		if col, uid, idx, ok := parseFileRef(s); ok && fileRef(col, uid, idx) != s {
			t.Fatalf("file reference %q", s)
		}
	})
}
