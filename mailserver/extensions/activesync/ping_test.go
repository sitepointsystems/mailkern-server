// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/applenote"
	"github.com/sitepointsystems/mailkern-server/mailserver/ext"
)

// pingReq is a Ping with a heartbeat (0 for none) and folders as id and class pairs.
func pingReq(beat int, folders ...[2]string) *Node {
	n := E("Ping:Ping")
	if beat > 0 {
		n.Children = append(n.Children, T("Ping:HeartbeatInterval", strconv.Itoa(beat)))
	}
	if len(folders) > 0 {
		fs := E("Ping:Folders")
		for _, f := range folders {
			fs.Children = append(fs.Children, E("Ping:Folder", T("Ping:Id", f[0]), T("Ping:Class", f[1])))
		}
		n.Children = append(n.Children, fs)
	}
	return n
}

func pingIDs(out *Node) []string {
	var ids []string
	for _, f := range out.Child("Ping:Folders").childrenOrNil() {
		ids = append(ids, f.Text)
	}
	return ids
}

type pingAnswer struct {
	code int
	out  *Node
}

// pingAsync sends a Ping and returns where its answer comes.
func (c *mailClient) pingAsync(body *Node) <-chan pingAnswer {
	ch := make(chan pingAnswer, 1)
	go func() {
		w, out := do(c.t, c.h, call{query: query("Ping"), user: testUser, pass: testPW, version: c.version, policyKey: c.key, body: body})
		ch <- pingAnswer{w.Code, out}
	}()
	return ch
}

func await(t *testing.T, ch <-chan pingAnswer, within time.Duration) pingAnswer {
	t.Helper()
	select {
	case a := <-ch:
		return a
	case <-time.After(within):
		t.Fatalf("no answer within %s", within)
		return pingAnswer{}
	}
}

// waitHeld waits until n requests are held.
func waitHeld(t *testing.T, h *Handler, n int) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(2 * time.Millisecond) {
		if h.OpenPings() == n {
			return
		}
	}
	t.Fatalf("%d held, want %d", h.OpenPings(), n)
}

func pingStatus(t *testing.T, a pingAnswer, want string) {
	t.Helper()
	if a.code != http.StatusOK || a.out == nil || a.out.Name != "Ping:Ping" || a.out.ChildText("Ping:Status") != want {
		t.Fatalf("want status %s: %d %+v", want, a.code, a.out)
	}
}

// A held Ping wakes within moments of a new message in its folder; the device's own changes and changes in folders it
// does not watch leave it held; an empty Ping repeats the last one; a new Ping from the device ends its old one.
func TestPingWakesOnNewMessage(t *testing.T) {
	c := newMailClient(t)
	inbox := c.ids["INBOX"]
	key, _ := c.drain("INBOX", c.prime("INBOX", nil))
	ch := c.pingAsync(pingReq(600, [2]string{inbox, "Email"}))
	waitHeld(t, c.h, 1)
	start := time.Now()
	c.add("INBOX", plainMessage("Pushed", "now"), time.Now(), 0)
	a := await(t, ch, 5*time.Second)
	pingStatus(t, a, pingChanges)
	if ids := pingIDs(a.out); !slices.Equal(ids, []string{inbox}) || time.Since(start) > 2*time.Second {
		t.Fatalf("%v after %s", ids, time.Since(start))
	}

	// the device syncs, then sends an empty Ping: the same folders and heartbeat, held as nothing waits
	key, cmds := c.drain("INBOX", key)
	if len(cmds) != 1 {
		t.Fatalf("%+v", cmds)
	}
	ch = c.pingAsync(nil)
	waitHeld(t, c.h, 1)
	// its own change (read on the phone) and mail in a folder it does not watch do not wake it with changes
	sid := cmds[0].ChildText("AirSync:ServerId")
	key = c.syncOne(collection(inbox, key, E("AirSync:Commands", E("AirSync:Change", T("AirSync:ServerId", sid),
		E("AirSync:ApplicationData", T("Email:Read", "1")))))).ChildText("AirSync:SyncKey")
	c.add("Sent", plainMessage("Elsewhere", "not watched"), time.Now(), ext.FlagSeen)
	select {
	case a := <-ch:
		t.Fatalf("woke without changes for it: %+v", a.out)
	case <-time.After(300 * time.Millisecond):
	}
	// a new Ping from the device ends the old one with status 1
	ch2 := c.pingAsync(pingReq(0, [2]string{inbox, "Email"}))
	pingStatus(t, await(t, ch, 5*time.Second), pingExpired)
	waitHeld(t, c.h, 1)
	c.add("INBOX", plainMessage("Second", "now"), time.Now(), 0)
	pingStatus(t, await(t, ch2, 5*time.Second), pingChanges)
	waitHeld(t, c.h, 0)
	_ = key
}

// Mail that came between the device's last Sync and its Ping answers the Ping at once.
func TestPingAnswersAtOnceWhenChangesWait(t *testing.T) {
	c := newMailClient(t)
	c.drain("INBOX", c.prime("INBOX", nil))
	c.add("INBOX", plainMessage("Waiting", "already here"), time.Now(), 0)
	start := time.Now()
	a := await(t, c.pingAsync(pingReq(600, [2]string{c.ids["INBOX"], "Email"})), 5*time.Second)
	pingStatus(t, a, pingChanges)
	if time.Since(start) > time.Second || c.h.OpenPings() != 0 {
		t.Fatalf("%s, %d held", time.Since(start), c.h.OpenPings())
	}
}

// A Ping on the calendar, the notes and the tasks wakes for a changed event, a changed note and a new to-do: the
// address book and calendar storage tell every watcher (JMAP's and ActiveSync's), to-dos included.
func TestPingWakesOnEventNoteAndTask(t *testing.T) {
	c := newPIMClient(t)
	var heard atomic.Int32
	testHost(c.h).Watch(func(ext.Mailbox) { heard.Add(1) }) // a second watcher, as JMAP's is in mk-mail
	cal, notes, tasks := c.ids["type:8"], c.ids["type:10"], c.ids["type:7"]
	e, err := c.cals.CreateEvent(c.cacc, c.defaultCalendar(), []byte(sampleEvent), ext.PutOptions{})
	if err != nil {
		t.Fatal(err)
	}
	fi, ok := c.mh.FolderByName(applenote.Folder)
	if !ok {
		if fi, err = c.mh.CreateFolder(applenote.Folder); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := c.mh.Append(fi.ID, strings.NewReader(appleNoteMsg), time.Now(), ext.FlagSeen, nil); err != nil {
		t.Fatal(err)
	}
	calKey, _ := c.drain("type:8", c.prime("type:8", nil))
	notesKey, _ := c.drain("type:10", c.prime("type:10", plainOptions()))
	c.drain("type:7", c.prime("type:7", nil))
	watch := pingReq(600, [2]string{cal, "Calendar"}, [2]string{notes, "Notes"}, [2]string{tasks, "Tasks"})

	ch := c.pingAsync(watch)
	waitHeld(t, c.h, 1)
	changed := strings.Replace(c.readEvent(e.ID), "LOCATION:Room 1", "LOCATION:Room 2", 1)
	if _, err := c.cals.UpdateEvent(c.cacc, e.ID, []byte(changed), "", ext.PutOptions{}); err != nil {
		t.Fatal(err)
	}
	a := await(t, ch, 5*time.Second)
	pingStatus(t, a, pingChanges)
	if ids := pingIDs(a.out); !slices.Equal(ids, []string{cal}) || heard.Load() == 0 {
		t.Fatalf("%v, the other watcher heard %d", ids, heard.Load())
	}
	c.drain("type:8", calKey)

	ch = c.pingAsync(nil)
	waitHeld(t, c.h, 1)
	edited := strings.Replace(strings.Replace(appleNoteMsg, "12:00:00 +0100", "14:00:00 +0100", 1), "Milk", "Milk and bread", 1)
	if _, err := c.mh.Append(fi.ID, strings.NewReader(edited), time.Now(), ext.FlagSeen, nil); err != nil {
		t.Fatal(err)
	}
	a = await(t, ch, 5*time.Second)
	pingStatus(t, a, pingChanges)
	if ids := pingIDs(a.out); !slices.Equal(ids, []string{notes}) {
		t.Fatalf("%v", ids)
	}
	c.drain("type:10", notesKey)

	ch = c.pingAsync(nil)
	waitHeld(t, c.h, 1)
	if _, err := c.cals.CreateTask(c.cacc, c.taskList(), []byte(sampleTodo)); err != nil {
		t.Fatal(err)
	}
	a = await(t, ch, 5*time.Second)
	pingStatus(t, a, pingChanges)
	if ids := pingIDs(a.out); !slices.Equal(ids, []string{tasks}) {
		t.Fatalf("%v", ids)
	}
}

// The heartbeat bounds, the folder limit, a Ping without what it needs, a folder the device does not know, and the
// heartbeat running out.
func TestPingRequests(t *testing.T) {
	c := newMailClient(t)
	inbox := [2]string{c.ids["INBOX"], "Email"}
	_, out := c.post("Ping", pingReq(0, inbox))
	if out.ChildText("Ping:Status") != pingMissing {
		t.Fatalf("no heartbeat yet: %+v", out)
	}
	_, out = c.post("Ping", pingReq(59, inbox))
	if out.ChildText("Ping:Status") != pingBadBeat || out.ChildText("Ping:HeartbeatInterval") != "60" {
		t.Fatalf("too short: %+v", out)
	}
	_, out = c.post("Ping", pingReq(3541, inbox))
	if out.ChildText("Ping:Status") != pingBadBeat || out.ChildText("Ping:HeartbeatInterval") != "3540" {
		t.Fatalf("too long: %+v", out)
	}
	many := make([][2]string, maxPingFolders+1)
	for i := range many {
		many[i] = [2]string{strconv.Itoa(i + 1), "Email"}
	}
	_, out = c.post("Ping", pingReq(60, many...))
	if out.ChildText("Ping:Status") != pingTooMany || out.ChildText("Ping:MaxFolders") != strconv.Itoa(maxPingFolders) {
		t.Fatalf("too many folders: %+v", out)
	}
	_, out = c.post("Ping", pingReq(60, [2]string{c.ids["INBOX"], "SMS"}))
	if out.ChildText("Ping:Status") != pingProtocol {
		t.Fatalf("unknown class: %+v", out)
	}
	_, out = c.post("Ping", pingReq(60, [2]string{"999", "Email"}))
	if out.ChildText("Ping:Status") != pingHierarchy {
		t.Fatalf("unknown folder: %+v", out)
	}
	// the heartbeat runs out: status 1, after the heartbeat and not before
	c.h.pingUnit = 5 * time.Millisecond
	start := time.Now()
	_, out = c.post("Ping", pingReq(60, inbox))
	if out.ChildText("Ping:Status") != pingExpired || time.Since(start) < 300*time.Millisecond {
		t.Fatalf("expiry: %s %+v", time.Since(start), out)
	}
	// an empty Ping repeats it
	_, out = c.post("Ping", nil)
	if out.ChildText("Ping:Status") != pingExpired {
		t.Fatalf("empty: %+v", out)
	}
	// a device that has not provisioned gets 142
	w, out := do(t, c.h, call{query: query("Ping"), user: testUser, pass: testPW, version: "16.1", body: pingReq(60, inbox)})
	if w.Code != http.StatusOK || out.ChildText("Ping:Status") != statusDeviceNotProvisioned {
		t.Fatalf("not provisioned: %+v", out)
	}
}

// A held Ping outlives the listener's read and write timeouts (the deadlines move to the heartbeat), and is
// answered when the server shuts down.
func TestPingOutlivesListenerTimeouts(t *testing.T) {
	c := newMailClient(t)
	c.h.pingUnit = 10 * time.Millisecond // a heartbeat of 60 holds 600 ms
	srv := httptest.NewUnstartedServer(c.h)
	srv.Config.ReadTimeout = 100 * time.Millisecond
	srv.Config.WriteTimeout = 100 * time.Millisecond
	srv.Start()
	defer srv.Close()
	post := func() (int, *Node, time.Duration) {
		b, _ := Encode(pingReq(60, [2]string{c.ids["INBOX"], "Email"}))
		r, _ := http.NewRequest(http.MethodPost, srv.URL+Path+"?"+query("Ping"), strings.NewReader(string(b)))
		r.SetBasicAuth(testUser, testPW)
		r.Header.Set("MS-ASProtocolVersion", "16.1")
		r.Header.Set("X-MS-PolicyKey", c.key)
		r.Header.Set("Content-Type", contentType)
		start := time.Now()
		resp, err := srv.Client().Do(r)
		if err != nil {
			t.Fatalf("the held Ping was cut: %v", err)
		}
		defer resp.Body.Close()
		var body strings.Builder
		buf := make([]byte, 4096)
		for {
			n, err := resp.Body.Read(buf)
			body.Write(buf[:n])
			if err != nil {
				break
			}
		}
		out, err := Decode([]byte(body.String()))
		if err != nil {
			t.Fatalf("%d %q", resp.StatusCode, body.String())
		}
		return resp.StatusCode, out, time.Since(start)
	}
	code, out, took := post()
	if code != http.StatusOK || out.ChildText("Ping:Status") != pingExpired || took < 500*time.Millisecond {
		t.Fatalf("%d %s %+v", code, took, out)
	}
}

// One Ping per device, MaxPingsPerMailbox devices a mailbox: past it, 503 with Retry-After.
func TestPingLimits(t *testing.T) {
	c := newMailClient(t)
	c.h.pings.perMailb = 1
	ch := c.pingAsync(pingReq(600, [2]string{c.ids["INBOX"], "Email"}))
	waitHeld(t, c.h, 1)
	// a second device of the mailbox
	const other = "SECONDDEVICE0001"
	otherQuery := strings.Replace(query("Ping"), deviceID, other, 1)
	w, _ := do(t, c.h, call{query: strings.Replace(query("Provision"), deviceID, other, 1), user: testUser, pass: testPW, version: "16.1",
		body: E("Provision:Provision", E("Provision:Policies", E("Provision:Policy", T("Provision:PolicyType", policyType))))})
	if w.Code != http.StatusOK {
		t.Fatal(w.Code)
	}
	w, _ = do(t, c.h, call{query: otherQuery, user: testUser, pass: testPW, version: "16.1", policyKey: "1", body: pingReq(600, [2]string{c.ids["INBOX"], "Email"})})
	if w.Code == http.StatusServiceUnavailable {
		t.Fatal("an unprovisioned device was held to the limit before its key was checked")
	}
	k := c.h.policyKey(testAccount(), other, mustEpoch(t, c.h, other), "final")
	w, _ = do(t, c.h, call{query: otherQuery, user: testUser, pass: testPW, version: "16.1", policyKey: strconv.FormatUint(uint64(k), 10), body: pingReq(600, [2]string{"1", "Email"})})
	if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") == "" {
		t.Fatalf("over the mailbox's limit: %d", w.Code)
	}
	c.add("INBOX", plainMessage("Ends it", "now"), time.Now(), 0)
	pingStatus(t, await(t, ch, 5*time.Second), pingChanges)
}

func mustEpoch(t *testing.T, h *Handler, device string) string {
	t.Helper()
	e, err := h.epochOf(testAccount(), device)
	if err != nil || e == "" {
		t.Fatalf("no epoch: %q %v", e, err)
	}
	return e
}

// manyLogins opens mailbox n for user u<n>@mail.example.com.
type manyLogins struct{}

func manyMailbox(n int) ext.Mailbox {
	return ext.Mailbox{Tenant: "0b0e6a52-0000-4000-8000-0000000000aa", ID: fmt.Sprintf("0b0e6a52-0000-4000-8000-%012d", n)}
}

func (manyLogins) Authenticate(_ context.Context, user, pass string, _ netip.Addr) (Account, error) {
	var n int
	if _, err := fmt.Sscanf(user, "u%d@mail.example.com", &n); err != nil || pass != testPW {
		return Account{}, ErrBadLogin
	}
	return Account{Address: user, Tenant: "t1", Mailbox: manyMailbox(n)}, nil
}

// Many idle Pings, one per mailbox: they cost no work while nothing changes, a change in one mailbox answers only its
// Ping, and the rest run out together at the heartbeat.
func TestPingLoadManyIdle(t *testing.T) {
	const n = 300
	h := newTestHandler(t, manyLogins{})
	h.pingUnit = 50 * time.Millisecond // a heartbeat of 60 holds 3 s
	type dev struct {
		user, key, inbox string
	}
	devs := make([]dev, n)
	for i := range devs {
		user := fmt.Sprintf("u%d@mail.example.com", i)
		q := func(cmd string) string {
			return strings.Replace(query(cmd), "phone%40mail.example.com", strings.Replace(user, "@", "%40", 1), 1)
		}
		step := func(key string, body *Node, cmd string) *Node {
			_, out := do(t, h, call{query: q(cmd), user: user, pass: testPW, version: "16.1", policyKey: key, body: body})
			return out
		}
		out := step("", E("Provision:Provision", E("Provision:Policies", E("Provision:Policy", T("Provision:PolicyType", policyType)))), "Provision")
		temp := out.Child("Provision:Policies").Child("Provision:Policy").ChildText("Provision:PolicyKey")
		out = step("", E("Provision:Provision", E("Provision:Policies", E("Provision:Policy", T("Provision:PolicyType", policyType),
			T("Provision:PolicyKey", temp), T("Provision:Status", "1")))), "Provision")
		key := out.Child("Provision:Policies").Child("Provision:Policy").ChildText("Provision:PolicyKey")
		out = step(key, E("FolderHierarchy:FolderSync", T("FolderHierarchy:SyncKey", "0")), "FolderSync")
		inbox := byName(adds(out, "Add"), "Inbox").id
		if inbox == "" {
			inbox = byName(adds(out, "Add"), "INBOX").id
		}
		out = step(key, E("AirSync:Sync", E("AirSync:Collections", collection(inbox, "0"))), "Sync")
		if inbox == "" || out == nil {
			t.Fatalf("set-up of %s", user)
		}
		devs[i] = dev{user, key, inbox}
	}
	before := runtime.NumGoroutine()
	answers := make([]chan pingAnswer, n)
	var wg sync.WaitGroup
	for i, d := range devs {
		answers[i] = make(chan pingAnswer, 1)
		wg.Add(1)
		go func() {
			defer wg.Done()
			q := strings.Replace(query("Ping"), "phone%40mail.example.com", strings.Replace(d.user, "@", "%40", 1), 1)
			w, out := do(t, h, call{query: q, user: d.user, pass: testPW, version: "16.1", policyKey: d.key, body: pingReq(60, [2]string{d.inbox, "Email"})})
			answers[i] <- pingAnswer{w.Code, out}
		}()
	}
	waitHeld(t, h, n)
	// one mailbox gets mail: only its Ping answers, at once
	mh, err := h.host.Mail(manyMailbox(7))
	if err != nil {
		t.Fatal(err)
	}
	in, _ := mh.FolderByName("INBOX")
	start := time.Now()
	if _, err := mh.Append(in.ID, strings.NewReader(plainMessage("For one", "only")), time.Now(), 0, nil); err != nil {
		t.Fatal(err)
	}
	pingStatus(t, await(t, answers[7], 5*time.Second), pingChanges)
	if time.Since(start) > time.Second || h.OpenPings() != n-1 {
		t.Fatalf("%s, %d held", time.Since(start), h.OpenPings())
	}
	// the others run out with status 1
	wg.Wait()
	for i, ch := range answers {
		if i != 7 {
			pingStatus(t, <-ch, pingExpired)
		}
	}
	if h.OpenPings() != 0 {
		t.Fatalf("%d still held", h.OpenPings())
	}
	t.Logf("%d idle Pings held with %d goroutines before", n, before)
}

// The hub at its full size: a signal reaches only the mailbox's waiters, quickly, and the limits hold.
func TestPingHubAtFullSize(t *testing.T) {
	p := newPingHub(DefaultMaxPings, DefaultMaxPingsPerMailbox)
	ws := make([]*pingWaiter, 0, DefaultMaxPings)
	for i := 0; i < DefaultMaxPings; i++ {
		w, ok := p.join(manyMailbox(i/2), strconv.Itoa(i%2))
		if !ok {
			t.Fatalf("join %d refused", i)
		}
		ws = append(ws, w)
	}
	if _, ok := p.join(manyMailbox(DefaultMaxPings), "x"); ok {
		t.Fatal("over the server's limit")
	}
	start := time.Now()
	p.signal(manyMailbox(42))
	if took := time.Since(start); took > 50*time.Millisecond {
		t.Fatalf("signal took %s", took)
	}
	for i, w := range ws {
		select {
		case <-w.wake:
			if i/2 != 42 {
				t.Fatalf("waiter %d woke", i)
			}
		default:
			if i/2 == 42 {
				t.Fatalf("waiter %d did not wake", i)
			}
		}
	}
	for i, w := range ws {
		p.leave(manyMailbox(i/2), strconv.Itoa(i%2), w)
	}
	if p.open() != 0 || len(p.waiters) != 0 {
		t.Fatalf("%d left", p.open())
	}
}

// The device list shows a device with what it told; removing it ends its key and its held Ping (144), forgets its
// state, and the device sets up again from the start.
func TestDeviceListAndRemove(t *testing.T) {
	h := newTestHandler(t, fakeLogins{})
	key := provisionDevice(t, h, E("Settings:Set", T("Settings:Model", "iPhone16,1"), T("Settings:FriendlyName", "Work phone"),
		T("Settings:OS", "iOS 26.1"), T("Settings:IMEI", "000000000000000"), T("Settings:PhoneNumber", "+12025550100")))
	fc := folderClient{t, h, key}
	first := fc.sync("0")
	inbox := byName(adds(first, "Add"), "Inbox").id
	if inbox == "" {
		inbox = byName(adds(first, "Add"), "INBOX").id
	}
	mb := testAccount().Mailbox
	_, out := do(t, h, call{query: query("Sync"), user: testUser, pass: testPW, version: "16.1", policyKey: key,
		body: E("AirSync:Sync", E("AirSync:Collections", collection(inbox, "0")))})
	if out == nil {
		t.Fatal("sync")
	}
	list, err := h.Devices(mb)
	if err != nil || len(list) != 1 {
		t.Fatalf("%+v %v", list, err)
	}
	d := list[0]
	if d.ID != strings.ToLower(deviceID) || d.Type != "iPhone" || d.Model != "iPhone16,1" || d.FriendlyName != "Work phone" || d.OS != "iOS 26.1" ||
		!d.Provisioned || d.FirstSeen.IsZero() || d.LastSync.IsZero() {
		t.Fatalf("%+v", d)
	}
	c := &mailClient{t: t, h: h, key: key, version: "16.1"}
	ch := c.pingAsync(pingReq(600, [2]string{inbox, "Email"}))
	waitHeld(t, h, 1)

	if found, err := h.RemoveDevice(mb, "NOSUCHDEVICE"); found || err != nil {
		t.Fatalf("%v %v", found, err)
	}
	if found, err := h.RemoveDevice(mb, deviceID); !found || err != nil {
		t.Fatalf("%v %v", found, err)
	}
	pingStatus(t, await(t, ch, 5*time.Second), statusInvalidPolicyKey)
	if list, _ := h.Devices(mb); len(list) != 0 {
		t.Fatalf("%+v", list)
	}
	// its key no longer works, for any command
	_, out = do(t, h, call{query: query("FolderSync"), user: testUser, pass: testPW, version: "16.1", policyKey: key,
		body: E("FolderHierarchy:FolderSync", T("FolderHierarchy:SyncKey", first.ChildText("FolderHierarchy:SyncKey")))})
	if out.ChildText("FolderHierarchy:Status") != statusInvalidPolicyKey {
		t.Fatalf("old key: %+v", out)
	}
	// it provisions again with a new key, and its old folder sync key is gone: it starts over
	key2 := provisionDevice(t, h, nil)
	if key2 == key {
		t.Fatal("the same key again")
	}
	_, out = do(t, h, call{query: query("FolderSync"), user: testUser, pass: testPW, version: "16.1", policyKey: key2,
		body: E("FolderHierarchy:FolderSync", T("FolderHierarchy:SyncKey", first.ChildText("FolderHierarchy:SyncKey")))})
	if out.ChildText("FolderHierarchy:Status") != "9" {
		t.Fatalf("old sync key after removal: %+v", out)
	}
	if list, _ := h.Devices(mb); len(list) != 1 || !list[0].Provisioned {
		t.Fatalf("%+v", list)
	}
}

// A device that provisioned before the epoch existed (state without one) is asked to provision again.
func TestDeviceWithoutEpochProvisionsAgain(t *testing.T) {
	h := newTestHandler(t, fakeLogins{})
	key := provisionDevice(t, h, nil)
	err := h.withState(testAccount(), func(s *easState) (bool, error) {
		s.Devices[strings.ToLower(deviceID)].Epoch = ""
		return true, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	_, out := do(t, h, call{query: query("FolderSync"), user: testUser, pass: testPW, version: "16.1", policyKey: key,
		body: E("FolderHierarchy:FolderSync", T("FolderHierarchy:SyncKey", "0"))})
	if out.ChildText("FolderHierarchy:Status") != statusInvalidPolicyKey {
		t.Fatalf("%+v", out)
	}
}
