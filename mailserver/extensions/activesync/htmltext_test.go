// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"strings"
	"testing"
	"time"
)

// The Kelvin sign is 3 bytes and its lower case 1 ("k"), so text with it has other offsets once lowered (#779 fix).
const kelvin = "K"

// threadTopic cuts prefixes found in a lowered copy; the offsets line up with shorter lower cases in the subject.
func TestThreadTopicShorterLowerCase(t *testing.T) {
	if got := threadTopic("RE: " + kelvin + kelvin + " readings"); got != kelvin+kelvin+" readings" {
		t.Fatalf("%q", got)
	}
}

func htmlOnlyMessage(subject, html string) string {
	return "From: dave@example.com\r\nTo: phone@mail.example.com\r\nSubject: " + subject + "\r\nDate: Mon, 7 Dec 2026 11:00:00 +0000\r\n" +
		"Message-ID: <" + subject + "@example.com>\r\nMIME-Version: 1.0\r\nContent-Type: text/html; charset=utf-8\r\n\r\n" + html + "\r\n"
}

// An HTML-only message with Kelvin signs before its tags syncs as plain text with a preview, and is found by Search
// and Find with its preview.
func TestSyncSearchFindHTMLWithShorterLowerCase(t *testing.T) {
	c := newMailClient(t)
	m := c.add("INBOX", htmlOnlyMessage("Kelvin", strings.Repeat(kelvin, 10)+"<p>Kelvin readings attached</p><script>alert(1)</script>"+strings.Repeat(kelvin, 3)+"<b>end</b>"), time.Now().Add(-time.Hour), 0)
	plainOpts := E("AirSync:Options", T("AirSync:FilterType", "0"),
		E("AirSyncBase:BodyPreference", T("AirSyncBase:Type", "1"), T("AirSyncBase:TruncationSize", "5000"), T("AirSyncBase:Preview", "40")))
	key := c.prime("INBOX", plainOpts)
	got := c.syncOne(collection(c.ids["INBOX"], key))
	a := commands(got, "Add")
	if got.ChildText("AirSync:Status") != syncOK || len(a) != 1 || a[0].ChildText("AirSync:ServerId") != itemID(c.ids["INBOX"], m.UID) {
		t.Fatalf("Sync: %+v", got)
	}
	b := a[0].Child("AirSync:ApplicationData").Child("AirSyncBase:Body")
	if b.ChildText("AirSyncBase:Type") != "1" || !strings.Contains(b.ChildText("AirSyncBase:Data"), "Kelvin readings attached") ||
		strings.Contains(b.ChildText("AirSyncBase:Data"), "alert") || !strings.Contains(b.ChildText("AirSyncBase:Preview"), "Kelvin readings") {
		t.Fatalf("body: %+v", b)
	}

	and := E("Search:And", T("AirSync:Class", "Email"), T("Search:FreeText", "readings attached"))
	_, out := c.post("Search", E("Search:Search", E("Search:Store", T("Search:Name", "Mailbox"), E("Search:Query", and),
		E("Search:Options", T("Search:Range", "0-9"), E("AirSyncBase:BodyPreference", T("AirSyncBase:Type", "1"), T("AirSyncBase:TruncationSize", "100"))))))
	if st := out.Child("Search:Response").Child("Search:Store"); st.ChildText("Search:Status") != searchOK || st.ChildText("Search:Total") != "1" ||
		st.Child("Search:Result").Child("Search:Properties").ChildText("Email:Subject") != "Kelvin" {
		t.Fatalf("Search: %+v", out)
	}

	_, out = c.post("Find", E("Find:Find", T("Find:SearchId", "s1"), E("Find:ExecuteSearch", E("Find:MailBoxSearchCriterion",
		E("Find:Query", T("AirSync:Class", "Email"), T("AirSync:CollectionId", c.ids["INBOX"]), T("Find:FreeText", "readings")),
		E("Find:Options", T("Find:Range", "0-4"), E("Find:DeepTraversal"))))))
	resp := out.Child("Find:Response")
	if out.ChildText("Find:Status") != findOK || resp.ChildText("Find:Total") != "1" ||
		!strings.Contains(resp.Child("Find:Result").Child("Find:Properties").ChildText("Find:Preview"), "Kelvin readings attached") {
		t.Fatalf("Find: %+v", out)
	}
}

// A message that cannot be rendered (a panic) is skipped, not the Sync: the other messages come, the sync key moves
// on, and the next Sync does not try it again.
func TestSyncSkipsAMessageThatCannotBeRendered(t *testing.T) {
	c := newMailClient(t)
	bad := c.add("INBOX", plainMessage("Cannot render", "x"), time.Now().Add(-2*time.Hour), 0)
	good := c.add("INBOX", plainMessage("Fine", "y"), time.Now().Add(-time.Hour), 0)
	render := renderHook
	renderHook = func(mm *mailMsg, colID string, opts syncOptions, version string, drafts bool) *Node {
		if mm.m.UID == bad.UID {
			panic("render bug")
		}
		return render(mm, colID, opts, version, drafts)
	}
	t.Cleanup(func() { renderHook = render })
	key, all := c.drain("INBOX", c.prime("INBOX", nil))
	if len(all) != 1 || all[0].ChildText("AirSync:ServerId") != itemID(c.ids["INBOX"], good.UID) {
		t.Fatalf("first sync: %+v", all)
	}
	if got := c.syncOne(collection(c.ids["INBOX"], key)); got.ChildText("AirSync:Status") != syncOK || got.Child("AirSync:Commands") != nil {
		t.Fatalf("the skipped message came back: %+v", got)
	}
}
