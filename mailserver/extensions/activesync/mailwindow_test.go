// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/ext"
	"github.com/sitepointsystems/mailkern-server/mailserver/ext/hosttest"
)

// The mail window (#2623).

// everything is what a phone set to "No limit" sends; noFilter one that names no window.
func everything() *Node { return E("AirSync:Options", T("AirSync:FilterType", "0")) }

func noFilter() *Node {
	return E("AirSync:Options", E("AirSyncBase:BodyPreference", T("AirSyncBase:Type", "1")))
}

// serverIDs are the ids of one kind of command.
func serverIDs(all []*Node, kind string) []string {
	var out []string
	for _, n := range all {
		if n.Name == "AirSync:"+kind {
			out = append(out, n.ChildText("AirSync:ServerId"))
		}
	}
	return out
}

// contents are a folder's messages on the server: the number, the flags and the date of each.
func (c *mailClient) contents(folder string) string {
	c.t.Helper()
	msgs, err := c.mh.Messages(c.folders[folder].ID)
	if err != nil {
		c.t.Fatal(err)
	}
	s := ""
	for _, m := range msgs {
		s += fmt.Sprintf("%d %d %d %s;", m.UID, m.Flags, m.ModSeq, m.InternalDate.UTC())
	}
	return s
}

// A phone that asks for everything, or says nothing, gets a month; one that asks for less gets that. The estimate and
// the Ping count what the Sync sends, or the phone would be woken again and again for mail it never gets.
func TestMailWindowIsAMonthAtMost(t *testing.T) {
	for name, tc := range map[string]struct {
		opts *Node
		cap  int
		want int // of the mails 1 hour, 10, 20, 40 and 400 days old
	}{
		"no limit":             {everything(), DefaultMailWindow, 3},
		"no filter":            {noFilter(), DefaultMailWindow, 3},
		"no options":           {nil, DefaultMailWindow, 3},
		"three months":         {E("AirSync:Options", T("AirSync:FilterType", "6")), DefaultMailWindow, 3},
		"to-dos' filter":       {E("AirSync:Options", T("AirSync:FilterType", "8")), DefaultMailWindow, 3},
		"a month":              {E("AirSync:Options", T("AirSync:FilterType", "5")), DefaultMailWindow, 3},
		"a week":               {E("AirSync:Options", T("AirSync:FilterType", "3")), DefaultMailWindow, 1},
		"a smaller cap":        {everything(), 4, 2},
		"no cap":               {everything(), 0, 5},
		"no cap, and a filter": {E("AirSync:Options", T("AirSync:FilterType", "3")), 0, 1},
	} {
		t.Run(name, func(t *testing.T) {
			c := newMailClient(t)
			c.h.cfg.MailWindow = tc.cap
			now := time.Now()
			for _, age := range []time.Duration{time.Hour, 10 * 24 * time.Hour, 20 * 24 * time.Hour, 40 * 24 * time.Hour, 400 * 24 * time.Hour} {
				c.add("INBOX", plainMessage("Mail", "Text"), now.Add(-age), 0)
			}
			key := c.prime("INBOX", tc.opts)
			if n := c.estimate("INBOX", key); n != fmt.Sprint(tc.want) {
				t.Errorf("estimate %s, want %d", n, tc.want)
			}
			key, all := c.drain("INBOX", key)
			if n := len(serverIDs(all, "Add")); n != tc.want {
				t.Errorf("%d mails, want %d", n, tc.want)
			}
			if n := c.estimate("INBOX", key); n != "0" {
				t.Errorf("estimate %s after the Sync", n)
			}
			c.pingAsync(pingReq(600, [2]string{c.ids["INBOX"], "Email"}))
			waitHeld(t, c.h, 1)
			c.h.RemoveDevice(testAccount().Mailbox, deviceID)
		})
	}
}

// When the cap comes to a phone that holds the whole mailbox, or the owner narrows the phone's window, the older mail
// leaves the phone as SoftDeletes, a window at a time, and nothing changes in the mailbox. New mail comes first.
func TestNarrowedWindowRemovesFromThePhoneOnly(t *testing.T) {
	for name, tc := range map[string]struct {
		capAfter int
		opts     *Node // the options that come with the first Sync after the change
		kept     int
	}{
		"the cap comes":                   {DefaultMailWindow, nil, 2},
		"the cap comes with 'no limit'":   {DefaultMailWindow, everything(), 2},
		"the phone is set to a week":      {0, E("AirSync:Options", T("AirSync:FilterType", "3")), 1},
		"the phone is set, under the cap": {DefaultMailWindow, E("AirSync:Options", T("AirSync:FilterType", "3")), 1},
	} {
		t.Run(name, func(t *testing.T) {
			c := newMailClient(t)
			c.h.cfg.MailWindow = 0
			now := time.Now()
			const old = 12
			var gone []string
			for i := 0; i < old; i++ {
				m := c.add("INBOX", plainMessage("Old", "Text"), now.AddDate(0, 0, -60-i), []ext.Flag{0, ext.FlagSeen, ext.FlagFlagged}[i%3])
				gone = append(gone, itemID(c.ids["INBOX"], m.UID))
			}
			tenDays := c.add("INBOX", plainMessage("Ten days", "Text"), now.AddDate(0, 0, -10), 0)
			if tc.kept == 1 {
				gone = append(gone, itemID(c.ids["INBOX"], tenDays.UID))
			}
			c.add("INBOX", plainMessage("Today", "Text"), now.Add(-time.Hour), 0)
			key, all := c.drain("INBOX", c.prime("INBOX", everything()))
			if len(serverIDs(all, "Add")) != old+2 {
				t.Fatalf("%d mails on the phone", len(serverIDs(all, "Add")))
			}
			fresh := c.add("INBOX", plainMessage("Fresh", "Text"), now, 0)
			before, trash := c.contents("INBOX"), c.contents("Trash")

			c.h.cfg.MailWindow = tc.capAfter
			var got []*Node
			for i := 0; ; i++ {
				extra := []*Node{T("AirSync:WindowSize", "5")}
				if i == 0 && tc.opts != nil {
					extra = append(extra, tc.opts)
				}
				a := c.syncOne(collection(c.ids["INBOX"], key, extra...))
				cmds := a.Child("AirSync:Commands").childrenOrNil()
				if len(cmds) > 5 {
					t.Fatalf("%d items in a window of 5", len(cmds))
				}
				if i == 0 && (len(cmds) == 0 || cmds[0].Name != "AirSync:Add" || cmds[0].ChildText("AirSync:ServerId") != itemID(c.ids["INBOX"], fresh.UID)) {
					t.Errorf("the new mail waits behind the old: %+v", cmds)
				}
				got = append(got, cmds...)
				key = a.ChildText("AirSync:SyncKey")
				if a.Child("AirSync:MoreAvailable") == nil {
					break
				}
				if i > 10 {
					t.Fatal("no end")
				}
			}
			soft := serverIDs(got, "SoftDelete")
			slices.Sort(soft)
			slices.Sort(gone)
			if !slices.Equal(soft, gone) {
				t.Errorf("soft deletes %v, want %v", soft, gone)
			}
			if n := len(serverIDs(got, "Delete")) + len(serverIDs(got, "Change")); n != 0 {
				t.Errorf("%d other commands", n)
			}
			if after := c.contents("INBOX"); after != before {
				t.Errorf("the mailbox changed:\n%s\n%s", before, after)
			}
			if after := c.contents("Trash"); after != trash {
				t.Errorf("the Trash changed: %s", after)
			}
			if a := c.syncOne(collection(c.ids["INBOX"], key)); a.Child("AirSync:Commands") != nil {
				t.Errorf("not settled: %+v", a)
			}
		})
	}
}

// A lost answer: the phone asks again with its old key and gets the same soft deletes, none left out.
func TestNarrowedWindowSurvivesALostAnswer(t *testing.T) {
	c := newMailClient(t)
	c.h.cfg.MailWindow = 0
	old := c.add("INBOX", plainMessage("Old", "Text"), time.Now().AddDate(0, 0, -60), 0)
	key, _ := c.drain("INBOX", c.prime("INBOX", everything()))
	c.h.cfg.MailWindow = DefaultMailWindow
	want := itemID(c.ids["INBOX"], old.UID)
	for i := 0; i < 2; i++ {
		got := c.syncOne(collection(c.ids["INBOX"], key))
		if s := serverIDs(got.Child("AirSync:Commands").childrenOrNil(), "SoftDelete"); len(s) != 1 || s[0] != want {
			t.Fatalf("try %d: %+v", i, got)
		}
	}
	if _, ok := c.message("INBOX", old.UID); !ok {
		t.Fatal("the mail is gone from the server")
	}
}

// The cap is for mail: an old draft stays on the phone, and so do past events when the phone asks for all of them.
func TestMailWindowLeavesDraftsAndCalendars(t *testing.T) {
	c := newMailClient(t)
	c.add("Drafts", plainMessage("Old draft", "Text"), time.Now().AddDate(-1, 0, 0), ext.FlagDraft)
	if _, all := c.drain("Drafts", c.prime("Drafts", everything())); len(serverIDs(all, "Add")) != 1 {
		t.Errorf("the draft is not sent: %+v", all)
	}
	key := c.prime("Drafts", E("AirSync:Options", T("AirSync:FilterType", "3")))
	if _, all := c.drain("Drafts", key); len(serverIDs(all, "Add")) != 0 {
		t.Errorf("the phone's own filter is not kept: %+v", all)
	}

	p := invite(t, "16.1", testUser, true)
	p.h.now = func() time.Time { return time.Date(2028, 6, 1, 0, 0, 0, 0, time.UTC) } // the event is of January 2027
	if _, all := p.drain("type:8", p.prime("type:8", everything())); len(serverIDs(all, "Add")) != 1 {
		t.Errorf("the past event is not sent: %+v", all)
	}
}

// The setting, and the profile that goes with it; a value that is not valid is a warning, and ActiveSync runs with a month.
func TestMailWindowSettingAndProfile(t *testing.T) {
	for value, want := range map[string][2]int{ // the FilterType, and the profile's days
		"": {5, 31}, "31": {5, 31}, "14": {4, 14}, "7": {3, 7}, "3": {2, 3}, "1": {1, 1}, "0": {0, 31},
		"30": {5, 31}, "-1": {5, 31}, "92": {5, 31}, "month": {5, 31},
	} {
		host := hosttest.NewFor(t, NewExtension(), map[string]string{"MK_EXT_ACTIVESYNC_MAIL_WINDOW": value})
		e := startOn(t, host)
		if got := e.h.cfg.MailWindow; got != want[0] {
			t.Errorf("%q: window %d, want %d", value, got, want[0])
		}
		acc := testAccount()
		w := serve(http.HandlerFunc(host.ServeInternal), http.MethodPost, "/internal/v1/ext/activesync/profile", `{"tenant":"`+acc.Mailbox.Tenant+`","mailbox":"`+acc.Mailbox.ID+
			`","address":"one@example.com","host":"mail.example.com","username":"one@example.com","kind":"exchange"}`)
		var out struct {
			Payload map[string]any `json:"payload"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.Payload["MailNumberOfPastDaysToSync"] != float64(want[1]) {
			t.Errorf("%q: the profile says %v, want %d (%v)", value, out.Payload["MailNumberOfPastDaysToSync"], want[1], err)
		}
		_ = e.Stop(context.Background())
	}
}
