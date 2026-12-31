// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/ext"
)

// vacationDoc is the mailbox's vacation response as the core keeps it (the setting "vacation"), with the sequence
// number JMAP's state is made of.
type vacationDoc struct {
	Version   int        `json:"version"`
	Seq       uint64     `json:"seq"`
	IsEnabled bool       `json:"isEnabled"`
	FromDate  *time.Time `json:"fromDate,omitempty"`
	ToDate    *time.Time `json:"toDate,omitempty"`
	Subject   *string    `json:"subject,omitempty"`
	TextBody  *string    `json:"textBody,omitempty"`
	HTMLBody  *string    `json:"htmlBody,omitempty"`
}

// saveVacation writes the response as JMAP's VacationResponse/set does; loadVacation reads what the core holds.
func saveVacation(c *mailClient, mb ext.Mailbox, r vacationDoc) error {
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return testHost(c.h).SetCoreSetting(mb, "vacation", data)
}

func loadVacation(c *mailClient, mb ext.Mailbox) (vacationDoc, error) {
	data, err := testHost(c.h).CoreSetting(mb, "vacation")
	var r vacationDoc
	if err == nil {
		err = json.Unmarshal(data, &r)
	}
	return r, err
}

func oofGet(bodyType string) *Node {
	return E("Settings:Settings", E("Settings:Oof", E("Settings:Get", T("Settings:BodyType", bodyType))))
}

// Settings' out-of-office is the mailbox's vacation response, both ways: the phone reads what JMAP set, and what the
// phone sets is what JMAP and the delivery read. One reply for everyone; a reply sent as HTML is kept as text.
func TestOutOfOffice(t *testing.T) {
	c := newMailClient(t)
	mb := testAccount().Mailbox
	post := func(body *Node) *Node {
		t.Helper()
		_, out := c.post("Settings", body)
		oof := out.Child("Settings:Oof")
		if out.ChildText("Settings:Status") != settingsOK || oof == nil {
			t.Fatalf("%+v", out)
		}
		return oof
	}
	// nothing set: off
	got := post(oofGet("Text")).Child("Settings:Get")
	if got.ChildText("Settings:OofState") != oofOff || len(got.Children) != 4 {
		t.Fatalf("%+v", got)
	}

	// set on JMAP's side: on, with an end only, and an HTML reply
	to := time.Date(2027, 1, 4, 8, 0, 0, 0, time.UTC)
	htm := "<p>Away until <b>Monday</b>.</p>"
	if err := saveVacation(c, mb, vacationDoc{Version: 1, Seq: 3, IsEnabled: true, ToDate: &to, HTMLBody: &htm}); err != nil {
		t.Fatal(err)
	}
	got = post(oofGet("Text")).Child("Settings:Get")
	msg := got.Child("Settings:OofMessage")
	if got.ChildText("Settings:OofState") != oofTimed || got.ChildText("Settings:StartTime") != "2000-01-01T00:00:00.000Z" ||
		got.ChildText("Settings:EndTime") != "2027-01-04T08:00:00.000Z" || msg.Child("Settings:AppliesToInternal") == nil ||
		msg.ChildText("Settings:Enabled") != "1" || msg.ChildText("Settings:ReplyMessage") != "Away until Monday." || msg.ChildText("Settings:BodyType") != "Text" {
		t.Fatalf("%+v", got)
	}
	if got = post(oofGet("HTML")).Child("Settings:Get"); got.Child("Settings:OofMessage").ChildText("Settings:ReplyMessage") != htm {
		t.Fatalf("%+v", got)
	}

	// the phone sets a timed reply: the external one counts when the internal one is off; HTML is kept as text
	set := func(state string, rest ...*Node) *Node {
		return E("Settings:Settings", E("Settings:Oof", E("Settings:Set", append([]*Node{T("Settings:OofState", state)}, rest...)...)))
	}
	message := func(aud, enabled, text, typ string) *Node {
		return E("Settings:OofMessage", E(aud), T("Settings:Enabled", enabled), T("Settings:ReplyMessage", text), T("Settings:BodyType", typ))
	}
	oof := post(set(oofTimed, T("Settings:StartTime", "2026-12-20T00:00:00.000Z"), T("Settings:EndTime", "2027-01-02T00:00:00.000Z"),
		message("Settings:AppliesToInternal", "0", "Internal, off", "Text"),
		message("Settings:AppliesToExternalKnown", "1", "<div>Back on <i>2 January</i></div>", "HTML")))
	if oof.ChildText("Settings:Status") != settingsOK {
		t.Fatalf("%+v", oof)
	}
	r, err := loadVacation(c, mb)
	if err != nil {
		t.Fatal(err)
	}
	if !r.IsEnabled || r.Seq != 4 || r.FromDate == nil || !r.FromDate.Equal(time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)) ||
		r.ToDate == nil || !r.ToDate.Equal(time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)) || r.HTMLBody != nil ||
		r.TextBody == nil || *r.TextBody != "Back on 2 January" {
		t.Fatalf("%+v", r)
	}

	// on without dates, then off: the text and dates of "off" stay
	post(set(oofOn))
	if r, _ = loadVacation(c, mb); !r.IsEnabled || r.FromDate != nil || r.ToDate != nil || *r.TextBody != "Back on 2 January" {
		t.Fatalf("%+v", r)
	}
	post(set(oofOff))
	if r, _ = loadVacation(c, mb); r.IsEnabled || r.Seq != 6 || *r.TextBody != "Back on 2 January" {
		t.Fatalf("%+v", r)
	}
	// the same again changes nothing
	post(set(oofOff))
	if r, _ = loadVacation(c, mb); r.Seq != 6 {
		t.Fatalf("%+v", r)
	}

	// refused: an end before the start, no state
	if oof := post(set(oofTimed, T("Settings:StartTime", "2027-01-02T00:00:00.000Z"), T("Settings:EndTime", "2026-12-20T00:00:00.000Z"))); oof.ChildText("Settings:Status") != settingsBadArguments {
		t.Fatalf("%+v", oof)
	}
	if oof := post(set("7")); oof.ChildText("Settings:Status") != settingsProtocolError {
		t.Fatalf("%+v", oof)
	}
	if r, _ = loadVacation(c, mb); r.Seq != 6 {
		t.Fatalf("a refused set wrote: %+v", r)
	}
}
