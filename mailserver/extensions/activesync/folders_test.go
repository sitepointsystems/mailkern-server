// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"context"
	"encoding/json"
	"net/http"
	"net/netip"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

const deviceID = "ABCDEF0123456789"

func query(cmd string) string {
	return "Cmd=" + cmd + "&User=phone%40mail.example.com&DeviceId=" + deviceID + "&DeviceType=iPhone"
}

// provisionDevice runs both Provision steps and returns the final policy key.
func provisionDevice(t *testing.T, h *Handler, info *Node) string {
	t.Helper()
	step1 := E("Provision:Provision")
	if info != nil {
		step1.Children = append(step1.Children, E("Settings:DeviceInformation", info))
	}
	step1.Children = append(step1.Children, E("Provision:Policies", E("Provision:Policy", T("Provision:PolicyType", policyType))))
	_, out := do(t, h, call{query: query("Provision"), user: testUser, pass: testPW, version: "16.1", body: step1})
	temp := out.Child("Provision:Policies").Child("Provision:Policy").ChildText("Provision:PolicyKey")
	_, out = do(t, h, call{query: query("Provision"), user: testUser, pass: testPW, version: "16.1", body: E("Provision:Provision",
		E("Provision:Policies", E("Provision:Policy", T("Provision:PolicyType", policyType), T("Provision:PolicyKey", temp), T("Provision:Status", "1"))))})
	final := out.Child("Provision:Policies").Child("Provision:Policy").ChildText("Provision:PolicyKey")
	if temp == "" || final == "" {
		t.Fatalf("provision: %+v", out)
	}
	return final
}

type folderClient struct {
	t   *testing.T
	h   *Handler
	key string // the policy key
}

func (c folderClient) post(cmd string, body *Node) *Node {
	c.t.Helper()
	w, out := do(c.t, c.h, call{query: query(cmd), user: testUser, pass: testPW, version: "16.1", policyKey: c.key, body: body})
	if w.Code != http.StatusOK || out == nil || out.Name != "FolderHierarchy:"+cmd {
		c.t.Fatalf("%s: %d %+v", cmd, w.Code, out)
	}
	return out
}

func (c folderClient) sync(key string) *Node {
	c.t.Helper()
	return c.post("FolderSync", E("FolderHierarchy:FolderSync", T("FolderHierarchy:SyncKey", key)))
}

type seen struct{ id, parent, name, typ string }

func adds(out *Node, kind string) []seen {
	var s []seen
	for _, n := range out.Child("FolderHierarchy:Changes").Children {
		if n.Name == "FolderHierarchy:"+kind {
			s = append(s, seen{n.ChildText("FolderHierarchy:ServerId"), n.ChildText("FolderHierarchy:ParentId"), n.ChildText("FolderHierarchy:DisplayName"), n.ChildText("FolderHierarchy:Type")})
		}
	}
	return s
}

func byName(s []seen, name string) seen {
	for _, e := range s {
		if e.name == name {
			return e
		}
	}
	return seen{}
}

// TestIOSSetupWalk is the order an iPhone sets an Exchange account up in: OPTIONS, Provision twice (with the device
// information), Settings, then FolderSync from key 0. The folder list carries the standard folders with their types,
// the IMAP folders and the folders that are not IMAP ones; later FolderSyncs bring only changes.
func TestIOSSetupWalk(t *testing.T) {
	h := newTestHandler(t, fakeLogins{})
	if w, _ := do(t, h, call{method: http.MethodOptions, user: testUser, pass: testPW}); w.Code != http.StatusOK ||
		!strings.Contains(w.Header().Get("MS-ASProtocolCommands"), "FolderSync") {
		t.Fatalf("OPTIONS: %d %v", w.Code, w.Header())
	}
	// before Provision, FolderSync answers the global status
	if _, out := do(t, h, call{query: query("FolderSync"), user: testUser, pass: testPW, version: "16.1",
		body: E("FolderHierarchy:FolderSync", T("FolderHierarchy:SyncKey", "0"))}); out.ChildText("FolderHierarchy:Status") != statusDeviceNotProvisioned {
		t.Fatalf("FolderSync before Provision: %+v", out)
	}
	key := provisionDevice(t, h, E("Settings:Set", T("Settings:Model", "iPhone15,2"), T("Settings:OS", "iOS 17.2"), T("Settings:Enabled", "1")))
	if _, out := do(t, h, call{query: query("FolderSync"), user: testUser, pass: testPW, version: "16.1", policyKey: "77",
		body: E("FolderHierarchy:FolderSync", T("FolderHierarchy:SyncKey", "0"))}); out.ChildText("FolderHierarchy:Status") != statusInvalidPolicyKey {
		t.Fatalf("FolderSync with a wrong key: %+v", out)
	}
	_, out := do(t, h, call{query: query("Settings"), user: testUser, pass: testPW, version: "16.1", policyKey: key, body: E("Settings:Settings",
		E("Settings:DeviceInformation", E("Settings:Set", T("Settings:Model", "iPhone15,2"), T("Settings:FriendlyName", "Work phone"), T("Settings:UserAgent", "Apple-iPhone15C2/2102.1"))),
		E("Settings:UserInformation", E("Settings:Get")))})
	if out.ChildText("Settings:Status") != "1" || out.Child("Settings:DeviceInformation").ChildText("Settings:Status") != "1" {
		t.Fatalf("Settings: %+v", out)
	}

	c := folderClient{t, h, key}
	out = c.sync("0")
	if out.ChildText("FolderHierarchy:Status") != "1" || out.ChildText("FolderHierarchy:SyncKey") == "" {
		t.Fatalf("FolderSync 0: %+v", out)
	}
	all := adds(out, "Add")
	want := map[string]string{"INBOX": "2", "Drafts": "3", "Trash": "4", "Sent": "5", "Outbox": "6", "Tasks": "7",
		"Calendar": "8", "Contacts": "9", "Notes": "10", "Junk": "12", "Archive": "12"}
	if len(all) != len(want) || out.Child("FolderHierarchy:Changes").ChildText("FolderHierarchy:Count") != "11" {
		t.Fatalf("FolderSync 0 adds %d: %+v", len(all), all)
	}
	for name, typ := range want {
		if e := byName(all, name); e.typ != typ || e.parent != "0" || e.id == "" {
			t.Errorf("%s: %+v", name, e)
		}
	}

	// the device is in the mailbox's state, with the information Provision and Settings sent
	s, err := readState(h.host, testAccount().Mailbox)
	if err != nil {
		t.Fatal(err)
	}
	d := s.Devices[strings.ToLower(deviceID)]
	if d == nil || d.Type != "iPhone" || d.Info["Model"] != "iPhone15,2" || d.Info["FriendlyName"] != "Work phone" || d.Info["Enabled"] != "" || d.Hierarchy == nil {
		t.Fatalf("device state: %+v", d)
	}

	// nothing changed: the same key, no changes
	k1 := out.ChildText("FolderHierarchy:SyncKey")
	if out := c.sync(k1); out.ChildText("FolderHierarchy:SyncKey") != k1 || out.Child("FolderHierarchy:Changes").ChildText("FolderHierarchy:Count") != "0" {
		t.Fatalf("no changes: %+v", out)
	}

	// a folder made over IMAP comes as an Add under its parent; renamed, as an Update; deleted, as a Delete
	mh, _ := h.host.Mail(testAccount().Mailbox)
	made, err := mh.CreateFolder("INBOX/Receipts")
	if err != nil {
		t.Fatal(err)
	}
	out = c.sync(k1)
	k2 := out.ChildText("FolderHierarchy:SyncKey")
	got := adds(out, "Add")
	if k2 == k1 || len(got) != 1 || got[0].name != "Receipts" || got[0].parent != byName(all, "INBOX").id || got[0].typ != "12" {
		t.Fatalf("add: %+v", out)
	}
	// the answer was lost: the device asks again with its old key and gets the same add
	if again := adds(c.sync(k1), "Add"); len(again) != 1 || again[0] != got[0] {
		t.Fatalf("resent add: %+v", again)
	}
	out = c.sync(k1)
	k2 = out.ChildText("FolderHierarchy:SyncKey")
	if err := mh.RenameFolder(made.ID, "Bills"); err != nil {
		t.Fatal(err)
	}
	out = c.sync(k2)
	k3 := out.ChildText("FolderHierarchy:SyncKey")
	if up := adds(out, "Update"); len(up) != 1 || up[0].id != got[0].id || up[0].name != "Bills" || up[0].parent != "0" {
		t.Fatalf("update: %+v", out)
	}
	if err := mh.DeleteFolder(made.ID); err != nil {
		t.Fatal(err)
	}
	out = c.sync(k3)
	if del := out.Child("FolderHierarchy:Changes").Child("FolderHierarchy:Delete"); del.ChildText("FolderHierarchy:ServerId") != got[0].id {
		t.Fatalf("delete: %+v", out)
	}
	// a key never given is refused, and 0 starts over with the same server ids
	if out := c.sync("999"); out.ChildText("FolderHierarchy:Status") != fhBadSyncKey {
		t.Fatalf("unknown key: %+v", out)
	}
	if again := adds(c.sync("0"), "Add"); byName(again, "INBOX").id != byName(all, "INBOX").id {
		t.Fatalf("server ids changed after 0: %+v", again)
	}
}

// testAccount is the account testUser logs in to.
func testAccount() Account {
	acc, _ := fakeLogins{}.Authenticate(context.Background(), testUser, testPW, netip.Addr{})
	return acc
}

// countingLogins counts the logins it is asked to check.
type countingLogins struct{ n int }

func (c *countingLogins) Authenticate(ctx context.Context, user, pass string, remote netip.Addr) (Account, error) {
	c.n++
	return fakeLogins{}.Authenticate(ctx, user, pass, remote)
}

func formatKey(k uint64) string { return strconv.FormatUint(k, 10) }

// TestFolderCommands: FolderCreate, FolderUpdate and FolderDelete on IMAP folders, the standard folders protected,
// and each giving a sync key at which the next FolderSync has nothing new.
func TestFolderCommands(t *testing.T) {
	h := newTestHandler(t, fakeLogins{})
	c := folderClient{t, h, provisionDevice(t, h, nil)}
	out := c.sync("0")
	key := out.ChildText("FolderHierarchy:SyncKey")
	all := adds(out, "Add")
	inbox, cal, trash := byName(all, "INBOX").id, byName(all, "Calendar").id, byName(all, "Trash").id

	create := func(key, parent, name, typ string) *Node {
		return c.post("FolderCreate", E("FolderHierarchy:FolderCreate", T("FolderHierarchy:SyncKey", key),
			T("FolderHierarchy:ParentId", parent), T("FolderHierarchy:DisplayName", name), T("FolderHierarchy:Type", typ)))
	}
	if out := create("5", "0", "Projects", "12"); out.ChildText("FolderHierarchy:Status") != fhBadSyncKey {
		t.Fatalf("old key: %+v", out)
	}
	out = create(key, "0", "Projects", "12")
	projects := out.ChildText("FolderHierarchy:ServerId")
	if out.ChildText("FolderHierarchy:Status") != "1" || projects == "" {
		t.Fatalf("create: %+v", out)
	}
	key = out.ChildText("FolderHierarchy:SyncKey")
	for name, tc := range map[string]struct{ parent, name, typ, status string }{
		"exists":          {"0", "Projects", "12", fhExists},
		"inside Calendar": {cal, "Mine", "12", fhSpecial},
		"no parent":       {"4242", "Mine", "12", fhNoParent},
		"a slash":         {"0", "a/b", "12", fhBadRequest},
		"a calendar":      {"0", "Team", "13", fhServerError},
		"no type":         {"0", "Mine", "x", fhBadRequest},
	} {
		if out := create(key, tc.parent, tc.name, tc.typ); out.ChildText("FolderHierarchy:Status") != tc.status {
			t.Errorf("%s: %+v", name, out)
		}
	}
	out = create(key, inbox, "Receipts", "1")
	receipts := out.ChildText("FolderHierarchy:ServerId")
	key = out.ChildText("FolderHierarchy:SyncKey")
	mh, _ := h.host.Mail(testAccount().Mailbox)
	if _, ok := mh.FolderByName("INBOX/Receipts"); !ok || receipts == "" {
		t.Fatalf("made inside INBOX: %+v", out)
	}
	if out := c.sync(key); out.Child("FolderHierarchy:Changes").ChildText("FolderHierarchy:Count") != "0" {
		t.Fatalf("FolderSync after create: %+v", out)
	}

	update := func(key, id, parent, name string) *Node {
		return c.post("FolderUpdate", E("FolderHierarchy:FolderUpdate", T("FolderHierarchy:SyncKey", key),
			T("FolderHierarchy:ServerId", id), T("FolderHierarchy:ParentId", parent), T("FolderHierarchy:DisplayName", name)))
	}
	for name, tc := range map[string]struct{ id, parent, name, status string }{
		"Inbox":         {inbox, "0", "Mail", fhExists},
		"Trash":         {trash, "0", "Bin", fhExists},
		"Calendar":      {cal, "0", "Diary", fhExists},
		"unknown":       {"4242", "0", "X", fhNoFolder},
		"taken":         {receipts, "0", "Projects", fhExists},
		"into itself":   {projects, projects, "Projects", fhNoParent},
		"under Contact": {receipts, byName(all, "Contacts").id, "X", fhNoParent},
	} {
		if out := update(key, tc.id, tc.parent, tc.name); out.ChildText("FolderHierarchy:Status") != tc.status {
			t.Errorf("update %s: %+v", name, out)
		}
	}
	out = update(key, receipts, projects, "Bills")
	if out.ChildText("FolderHierarchy:Status") != "1" {
		t.Fatalf("move: %+v", out)
	}
	key = out.ChildText("FolderHierarchy:SyncKey")
	if _, ok := mh.FolderByName("Projects/Bills"); !ok {
		t.Fatal("not moved")
	}
	if out := c.sync(key); out.Child("FolderHierarchy:Changes").ChildText("FolderHierarchy:Count") != "0" {
		t.Fatalf("FolderSync after update: %+v", out)
	}

	del := func(key, id string) *Node {
		return c.post("FolderDelete", E("FolderHierarchy:FolderDelete", T("FolderHierarchy:SyncKey", key), T("FolderHierarchy:ServerId", id)))
	}
	for name, id := range map[string]string{"Inbox": inbox, "Trash": trash, "Calendar": cal} {
		if out := del(key, id); out.ChildText("FolderHierarchy:Status") != fhSpecial {
			t.Errorf("delete %s: %+v", name, out)
		}
	}
	if out := del(key, "4242"); out.ChildText("FolderHierarchy:Status") != fhNoFolder {
		t.Fatalf("delete unknown: %+v", out)
	}
	// Projects goes with Bills below it
	out = del(key, projects)
	if out.ChildText("FolderHierarchy:Status") != "1" {
		t.Fatalf("delete: %+v", out)
	}
	key = out.ChildText("FolderHierarchy:SyncKey")
	if _, ok := mh.FolderByName("Projects/Bills"); ok {
		t.Fatal("the folder below was not deleted")
	}
	if out := c.sync(key); out.Child("FolderHierarchy:Changes").ChildText("FolderHierarchy:Count") != "0" {
		t.Fatalf("FolderSync after delete: %+v", out)
	}
	if out := c.post("FolderSync", E("FolderHierarchy:FolderCreate")); out.ChildText("FolderHierarchy:Status") != fhBadRequest {
		t.Fatalf("wrong root: %+v", out)
	}
}

// With the IMAP folder Notes (the notes' home, package applenote), that folder is the Notes folder and the stand-in
// goes; it is protected, and folders inside it are notes folders.
func TestNotesFolder(t *testing.T) {
	h := newTestHandler(t, fakeLogins{})
	mh, _ := h.host.Mail(testAccount().Mailbox)
	notes, err := mh.CreateFolder("Notes")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mh.CreateFolder("Notes/Recipes"); err != nil {
		t.Fatal(err)
	}
	c := folderClient{t, h, provisionDevice(t, h, nil)}
	out := c.sync("0")
	key := out.ChildText("FolderHierarchy:SyncKey")
	all := adds(out, "Add")
	n, r := byName(all, "Notes"), byName(all, "Recipes")
	count := 0
	for _, e := range all {
		if e.name == "Notes" {
			count++
		}
	}
	if count != 1 || n.typ != "10" || r.typ != "17" || r.parent != n.id {
		t.Fatalf("notes: %+v", all)
	}
	if out := c.post("FolderDelete", E("FolderHierarchy:FolderDelete", T("FolderHierarchy:SyncKey", key), T("FolderHierarchy:ServerId", n.id))); out.ChildText("FolderHierarchy:Status") != fhSpecial {
		t.Fatalf("delete Notes: %+v", out)
	}
	create := func(parent, name, typ string) *Node {
		return c.post("FolderCreate", E("FolderHierarchy:FolderCreate", T("FolderHierarchy:SyncKey", key),
			T("FolderHierarchy:ParentId", parent), T("FolderHierarchy:DisplayName", name), T("FolderHierarchy:Type", typ)))
	}
	if out := create(n.id, "Mail", "12"); out.ChildText("FolderHierarchy:Status") != fhSpecial {
		t.Fatalf("mail folder in Notes: %+v", out)
	}
	if out := create("0", "Ideas", "17"); out.ChildText("FolderHierarchy:Status") != fhServerError {
		t.Fatalf("notes folder outside Notes: %+v", out)
	}
	out = create(n.id, "Ideas", "17")
	if out.ChildText("FolderHierarchy:Status") != "1" {
		t.Fatalf("notes folder: %+v", out)
	}
	if got := c.sync(out.ChildText("FolderHierarchy:SyncKey")); got.Child("FolderHierarchy:Changes").ChildText("FolderHierarchy:Count") != "0" {
		t.Fatalf("after create: %+v", got)
	}
	if _, ok := mh.FolderByName(notes.Name + "/Ideas"); !ok {
		t.Fatal("not made")
	}
}

// Every new command is 404 for a mailbox without ActiveSync, as if it were not built.
func TestFolderCommandsOffByDefault(t *testing.T) {
	h := newTestHandler(t, fakeLogins{})
	for _, cmd := range []string{"FolderSync", "FolderCreate", "FolderUpdate", "FolderDelete"} {
		w, _ := do(t, h, call{query: strings.Replace(query(cmd), "phone%40", "noeas%40", 1), user: offUser, pass: testPW, version: "16.1",
			body: E("FolderHierarchy:"+cmd, T("FolderHierarchy:SyncKey", "0"))})
		if w.Code != http.StatusNotFound || w.Header().Get("MS-Server-ActiveSync") != "" {
			t.Errorf("%s: %d", cmd, w.Code)
		}
	}
}

// A right login is remembered for LoginCacheTime: the control plane is asked once, then again after it.
func TestLoginCache(t *testing.T) {
	logins := &countingLogins{}
	h := newTestHandler(t, logins)
	now := time.Now()
	h.now = func() time.Time { return now }
	for i := 0; i < 3; i++ {
		if w, _ := do(t, h, call{method: http.MethodOptions, user: testUser, pass: testPW}); w.Code != http.StatusOK {
			t.Fatal(w.Code)
		}
	}
	if w, _ := do(t, h, call{method: http.MethodOptions, user: testUser, pass: "wrong"}); w.Code != http.StatusUnauthorized {
		t.Fatalf("a wrong password is not served from the cache: %d", w.Code)
	}
	if logins.n != 2 {
		t.Fatalf("control plane asked %d times", logins.n)
	}
	now = now.Add(h.cfg.LoginCacheTime)
	do(t, h, call{method: http.MethodOptions, user: testUser, pass: testPW})
	if logins.n != 3 {
		t.Fatalf("after the cache time: %d", logins.n)
	}
}

// TestFolderHierarchyRoundTrip: the FolderHierarchy bodies survive the codec.
func TestFolderHierarchyRoundTrip(t *testing.T) {
	for _, tree := range []*Node{
		E("FolderHierarchy:FolderSync", T("FolderHierarchy:Status", "1"), T("FolderHierarchy:SyncKey", "3"),
			E("FolderHierarchy:Changes", T("FolderHierarchy:Count", "3"),
				E("FolderHierarchy:Update", T("FolderHierarchy:ServerId", "7"), T("FolderHierarchy:ParentId", "0"), T("FolderHierarchy:DisplayName", "Kvitteringer ✓"), T("FolderHierarchy:Type", "12")),
				E("FolderHierarchy:Delete", T("FolderHierarchy:ServerId", "8")),
				E("FolderHierarchy:Add", T("FolderHierarchy:ServerId", "9"), T("FolderHierarchy:ParentId", "1"), T("FolderHierarchy:DisplayName", "Bills"), T("FolderHierarchy:Type", "12")))),
		E("FolderHierarchy:FolderCreate", T("FolderHierarchy:SyncKey", "3"), T("FolderHierarchy:ParentId", "0"), T("FolderHierarchy:DisplayName", "Projects"), T("FolderHierarchy:Type", "12")),
		E("FolderHierarchy:FolderCreate", T("FolderHierarchy:Status", "1"), T("FolderHierarchy:SyncKey", "4"), T("FolderHierarchy:ServerId", "12")),
		E("FolderHierarchy:FolderUpdate", T("FolderHierarchy:SyncKey", "4"), T("FolderHierarchy:ServerId", "12"), T("FolderHierarchy:ParentId", "1"), T("FolderHierarchy:DisplayName", "P")),
		E("FolderHierarchy:FolderDelete", T("FolderHierarchy:SyncKey", "5"), T("FolderHierarchy:ServerId", "12")),
		E("FolderHierarchy:FolderDelete", T("FolderHierarchy:Status", "1"), T("FolderHierarchy:SyncKey", "6")),
	} {
		b, err := Encode(tree)
		if err != nil {
			t.Fatal(err)
		}
		got, err := Decode(b)
		if err != nil || !reflect.DeepEqual(got, tree) {
			t.Fatalf("%s: %v", tree.Name, err)
		}
	}
}

// FuzzParseState: the device state document never panics the reader, and what it accepts writes back and reads
// again the same.
func FuzzParseState(f *testing.F) {
	f.Add([]byte(`{"version":1,"devices":{}}`))
	f.Add([]byte(`{"version":1,"devices":{"abc123":{"type":"iPhone","first_seen":"2026-12-10T00:00:00Z","last_seen":"2026-12-10T00:00:00Z","info":{"Model":"x"},"hierarchy":{"key":2,"sent":{"1":{"k":"v:notes","p":"0","n":"Notes","t":10}},"prev_key":1,"counter":2,"ids":{"v:notes":"1"},"next_id":1}}}}`))
	f.Add([]byte(`{"version":1,"devices":{"ABC":null}}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		s, err := parseState(data)
		if err != nil {
			return
		}
		b, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := parseState(b); err != nil {
			t.Fatalf("written state does not read back: %v", err)
		}
	})
}

// FuzzParseSyncKey: a sync key that parses is a plain decimal number that prints back the same.
func FuzzParseSyncKey(f *testing.F) {
	for _, s := range []string{"0", "1", "18446744073709551615", "01", "", "-1", "1e3"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if k, ok := parseSyncKey(s); ok && strings.TrimSpace(s) != s || ok && formatKey(k) != s {
			t.Fatalf("%q parsed as %d", s, k)
		}
	})
}
