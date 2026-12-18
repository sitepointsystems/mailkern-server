// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/jmapd"
)

// JMAP for contacts (#463) against the daemon: with JMAP, CalDAV and CardDAV on, the session offers the contacts
// capability; a card a CardDAV client puts is a ContactCard, one a JMAP client makes is a vCard a CardDAV client
// reads, and another mailbox sees none of them. Without CalDAV, JMAP offers no contacts.
func TestJMAPContactsEndToEnd(t *testing.T) {
	root := filepath.Join(t.TempDir(), "mailkern-mail")
	addrs := startDaemon(t, map[string]string{
		envHostname: "mx.example.com", envMailboxes: calendarFile(t), envStoreDir: root,
		envSpoolDir: filepath.Join(root, "spool", "inbound"), envCalDAVAddr: "127.0.0.1:0", envCardDAVAddr: "127.0.0.1:0",
		envJMAPAddr: "127.0.0.1:0",
	})
	sendTo(t, addrs, "one@example.com", "From: sender@example.org\r\nSubject: mail next to the contacts\r\n\r\nHello.\r\n", 1)
	jmap := "http://" + addrs.JMAP
	status, _, session := jmapCall(t, http.MethodGet, jmap+"/jmap/session", "", "one@example.com", "mailkern-test-pw")
	caps, _ := session["capabilities"].(map[string]any)
	if status != 200 || caps[jmapd.CapContacts] == nil {
		t.Fatalf("session: %d %v", status, session)
	}
	acct := session["primaryAccounts"].(map[string]any)[jmapd.CapContacts].(string)
	api := func(user, calls string) []any {
		t.Helper()
		status, _, v := jmapCall(t, http.MethodPost, jmap+"/jmap/api", `{"using":["urn:ietf:params:jmap:core","urn:ietf:params:jmap:contacts"],"methodCalls":`+calls+`}`, user, "mailkern-test-pw")
		if status != 200 {
			t.Fatalf("api: %d %v", status, v)
		}
		return v["methodResponses"].([]any)
	}
	args := func(r []any, i int) map[string]any { return r[i].([]any)[1].(map[string]any) }

	one := davClient{t: t, base: "http://" + addrs.CardDAV, user: "one@example.com", mb: mbOne}
	v3 := "BEGIN:VCARD\r\nVERSION:3.0\r\nN:Example;Ann;;;\r\nFN:Ann Example\r\nUID:ann-1@example.com\r\nEMAIL;TYPE=INTERNET,WORK:ann@example.org\r\nEND:VCARD\r\n"
	if status, _, body := one.do(http.MethodPut, one.home()+"contacts/ann.vcf", v3, "Content-Type: text/vcard; charset=utf-8"); status != 201 {
		t.Fatalf("PUT: %d %s", status, body)
	}
	r := api("one@example.com", `[["AddressBook/get",{"accountId":"`+acct+`"},"b"],["ContactCard/query",{"accountId":"`+acct+`","filter":{"email":"ann@"}},"q"],
		["ContactCard/get",{"accountId":"`+acct+`","#ids":{"resultOf":"q","name":"ContactCard/query","path":"/ids"}},"g"]]`)
	book := args(r, 0)["list"].([]any)[0].(map[string]any)["id"].(string)
	list := args(r, 2)["list"].([]any)
	if len(list) != 1 || list[0].(map[string]any)["uid"] != "ann-1@example.com" {
		t.Fatalf("the CardDAV card over JMAP: %v", r)
	}
	r = api("one@example.com", `[["ContactCard/set",{"accountId":"`+acct+`","create":{"bo":{"addressBookIds":{"`+book+`":true},"name":{"full":"Bo Sample"},"emails":{"e":{"address":"bo@example.net"}}}}},"s"]]`)
	created, _ := args(r, 0)["created"].(map[string]any)
	if created["bo"] == nil {
		t.Fatalf("create: %v", r)
	}
	got := one.cards("contacts", `<C:prop-filter name="EMAIL"><C:text-match collation="i;unicode-casemap" match-type="contains">bo@example</C:text-match></C:prop-filter>`)
	if len(got) != 1 {
		t.Fatalf("the JMAP card over CardDAV: %v", got)
	}
	for _, card := range got {
		if !strings.Contains(card, "VERSION:4.0\r\n") || !strings.Contains(card, "FN:Bo Sample\r\n") {
			t.Fatalf("the JMAP card: %s", card)
		}
	}
	// another mailbox sees none of them
	_, _, s2 := jmapCall(t, http.MethodGet, jmap+"/jmap/session", "", "two@example.com", "mailkern-test-pw")
	acct2 := s2["primaryAccounts"].(map[string]any)[jmapd.CapContacts].(string)
	r = api("two@example.com", `[["ContactCard/query",{"accountId":"`+acct2+`"},"q"],["ContactCard/get",{"accountId":"`+acct+`"},"g"]]`)
	if ids := args(r, 0)["ids"].([]any); len(ids) != 0 || args(r, 1)["type"] != "accountNotFound" {
		t.Fatalf("two@: %v", r)
	}

	// without CalDAV the address books are not opened, and JMAP offers no contacts
	root2 := filepath.Join(t.TempDir(), "mailkern-mail")
	addrs = startDaemon(t, map[string]string{
		envHostname: "mx.example.com", envMailboxes: calendarFile(t), envStoreDir: root2,
		envSpoolDir: filepath.Join(root2, "spool", "inbound"), envJMAPAddr: "127.0.0.1:0",
	})
	sendTo(t, addrs, "one@example.com", "From: sender@example.org\r\nSubject: mail without calendars\r\n\r\nHello.\r\n", 1)
	_, _, session = jmapCall(t, http.MethodGet, "http://"+addrs.JMAP+"/jmap/session", "", "one@example.com", "mailkern-test-pw")
	if caps, _ := session["capabilities"].(map[string]any); caps == nil || caps[jmapd.CapContacts] != nil {
		t.Fatalf("contacts without CalDAV: %v", session)
	}
}
