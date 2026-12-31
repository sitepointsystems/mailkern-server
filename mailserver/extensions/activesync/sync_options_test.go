// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"strings"
	"testing"
	"time"
)

// The options of a collection (#2622): what a Sync stores, and what a fetch must leave alone.

// mimeFetch are the options an iPhone opens a mail with: the whole message as MIME, and no FilterType.
func mimeFetch() *Node {
	return E("AirSync:Options", T("AirSync:MIMESupport", "2"), E("AirSyncBase:BodyPreference", T("AirSyncBase:Type", "4"), T("AirSyncBase:TruncationSize", "100000")))
}

func plainWeek() *Node {
	return E("AirSync:Options", T("AirSync:FilterType", "3"), E("AirSyncBase:BodyPreference", T("AirSyncBase:Type", "1"), T("AirSyncBase:TruncationSize", "500")))
}

// stored are the options in the device's state for a folder.
func (c *mailClient) stored(folder string) syncOptions {
	c.t.Helper()
	s, err := readState(c.h.host, testAccount().Mailbox)
	if err != nil {
		c.t.Fatal(err)
	}
	for key, cs := range s.Devices[strings.ToLower(deviceID)].Mail {
		if key == c.folders[folder].ID {
			return cs.Opts
		}
	}
	c.t.Fatalf("no state for %s", folder)
	return syncOptions{}
}

func (c *mailClient) estimate(folder, key string) string {
	c.t.Helper()
	_, out := c.post("GetItemEstimate", E("GetItemEstimate:GetItemEstimate", E("GetItemEstimate:Collections", E("GetItemEstimate:Collection",
		T("AirSync:SyncKey", key), T("GetItemEstimate:CollectionId", c.ids[folder])))))
	return out.Child("GetItemEstimate:Response").Child("GetItemEstimate:Collection").ChildText("GetItemEstimate:Estimate")
}

// A Sync that only fetches mails uses its own Options for them and leaves the folder's as they were: the Sync, the
// estimate and the Ping after it keep the week and the plain text.
func TestFetchLeavesTheOptionsOfTheFolder(t *testing.T) {
	for _, tc := range []struct {
		name  string
		extra []*Node
	}{
		{"without changes", []*Node{T("AirSync:GetChanges", "0")}},
		{"with changes", nil}, // a missing GetChanges asks for them
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newMailClient(t)
			now := time.Now()
			old := c.add("INBOX", plainMessage("Old", "Old-text"), now.AddDate(0, 0, -20), 0)
			m := c.add("INBOX", plainMessage("New", "New-text"), now.Add(-time.Hour), 0)
			key, first := c.drain("INBOX", c.prime("INBOX", plainWeek()))
			if len(first) != 1 {
				t.Fatalf("%d mails in the week", len(first))
			}
			before := c.stored("INBOX")

			got := c.syncOne(collection(c.ids["INBOX"], key, append(tc.extra, mimeFetch(),
				E("AirSync:Commands", E("AirSync:Fetch", T("AirSync:ServerId", itemID(c.ids["INBOX"], m.UID)))))...))
			f := got.Child("AirSync:Responses").Child("AirSync:Fetch")
			body := f.Child("AirSync:ApplicationData").Child("AirSyncBase:Body")
			if f.ChildText("AirSync:Status") != syncOK || body.ChildText("AirSyncBase:Type") != "4" || !strings.Contains(body.ChildText("AirSyncBase:Data"), "Subject: New") {
				t.Fatalf("the fetch did not use its own options: %+v", f)
			}
			if a := commands(got, "Add"); len(a) != 0 {
				t.Fatalf("the fetch sent %d older mails", len(a))
			}
			if after := c.stored("INBOX"); !optsEqual(before, after) || after.Filter != 3 {
				t.Fatalf("stored options %+v, before %+v", after, before)
			}

			if n := c.estimate("INBOX", key); n != "0" {
				t.Errorf("the estimate after the fetch: %s", n)
			}
			ch := c.pingAsync(pingReq(600, [2]string{c.ids["INBOX"], "Email"}))
			waitHeld(t, c.h, 1) // held: nothing is waiting; the old mail would have answered it at once
			next := c.add("INBOX", plainMessage("Next", "Next-text"), now, 0)
			if a := await(t, ch, 10*time.Second); a.out.ChildText("Ping:Status") != pingChanges {
				t.Errorf("Ping: %+v", a.out)
			}
			got = c.syncOne(collection(c.ids["INBOX"], key))
			a := commands(got, "Add")
			if len(a) != 1 || a[0].ChildText("AirSync:ServerId") != itemID(c.ids["INBOX"], next.UID) {
				t.Fatalf("the Sync after the fetch (old is %d): %+v", old.UID, got)
			}
			if b := a[0].Child("AirSync:ApplicationData").Child("AirSyncBase:Body"); b.ChildText("AirSyncBase:Type") != "1" {
				t.Errorf("the body form after the fetch: %+v", b)
			}
		})
	}
}

// Contacts and calendars take the same way: an event fetched as HTML does not change the form of the next one.
func TestFetchLeavesTheOptionsOfACalendar(t *testing.T) {
	c := invite(t, "16.1", testUser, true)
	html := E("AirSync:Options", E("AirSyncBase:BodyPreference", T("AirSyncBase:Type", "2")))
	week := E("AirSync:Options", T("AirSync:FilterType", "4"), E("AirSyncBase:BodyPreference", T("AirSyncBase:Type", "1")))
	c.key, _ = c.drain("type:8", c.prime("type:8", week))
	got := c.syncOne(collection(c.coll, c.key, html, E("AirSync:Commands", E("AirSync:Fetch", T("AirSync:ServerId", c.event)))))
	if got.Child("AirSync:Responses").Child("AirSync:Fetch").ChildText("AirSync:Status") != syncOK {
		t.Fatalf("%+v", got)
	}
	s, err := readState(c.h.host, testAccount().Mailbox)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, cs := range s.Devices[strings.ToLower(deviceID)].Mail {
		if cs.Opts.Filter == 4 && len(cs.Opts.Body) == 1 && cs.Opts.Body[0].Type == bodyPlain {
			found = true
		}
	}
	if !found {
		t.Error("the calendar's options are gone")
	}
}

// Options that come with any other request replace the stored ones whole, as [MS-ASCMD] 2.2.3.125.6 asks: without a
// FilterType there is no filter of the device's.
func TestOptionsReplaceTheStoredOnes(t *testing.T) {
	c := newMailClient(t)
	m := c.add("INBOX", plainMessage("One", "1"), time.Now(), 0)
	key, _ := c.drain("INBOX", c.prime("INBOX", plainWeek()))
	fetch := E("AirSync:Fetch", T("AirSync:ServerId", itemID(c.ids["INBOX"], m.UID)))
	change := E("AirSync:Change", T("AirSync:ServerId", itemID(c.ids["INBOX"], m.UID)), E("AirSync:ApplicationData", T("Email:Read", "1")))
	c.syncOne(collection(c.ids["INBOX"], key, mimeFetch(), E("AirSync:Commands", fetch, change)))
	if o := c.stored("INBOX"); o.Filter != 0 || o.MIMESupport != 2 || len(o.Body) != 1 || o.Body[0].Type != bodyMIME {
		t.Errorf("stored: %+v", o)
	}
}
