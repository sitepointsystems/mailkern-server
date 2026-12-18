// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"encoding/xml"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/carddav"
)

// home is the mailbox's address book home on the CardDAV listener.
func (c davClient) home() string { return carddav.HomeHref(c.mb.ID) }

// cards is every card of an address book of the mailbox, by href, read with an addressbook-query whose filter is
// inner (empty: every card).
func (c davClient) cards(book, inner string) map[string]string {
	c.t.Helper()
	status, _, body := c.do("REPORT", c.home()+book+"/", `<C:addressbook-query xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:carddav"><D:prop><D:getetag/><C:address-data/></D:prop>`+
		`<C:filter>`+inner+`</C:filter></C:addressbook-query>`, "Depth: 1", "Content-Type: application/xml; charset=utf-8")
	if status != http.StatusMultiStatus {
		c.t.Fatalf("%s: addressbook-query: %d %s", c.user, status, body)
	}
	return cardData(c.t, body)
}

// cardData reads the hrefs and address data of a multistatus; a response without data (a 404) is left out.
func cardData(t *testing.T, body string) map[string]string {
	t.Helper()
	var ms struct {
		Responses []struct {
			Href string `xml:"href"`
			Data string `xml:"propstat>prop>address-data"`
		} `xml:"response"`
	}
	if err := xml.Unmarshal([]byte(body), &ms); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	out := map[string]string{}
	for _, r := range ms.Responses {
		if r.Data != "" {
			out[r.Href] = r.Data
		}
	}
	return out
}

// The brief's test (#683), against the daemon with its real listeners and the mailbox file's logins: discovery
// through /.well-known/carddav and the principal's addressbook-home-set, an address book made with extended MKCOL,
// a vCard 3.0 and a 4.0 card PUT, found with addressbook-query and addressbook-multiget, and deleted; another
// mailbox, of the same tenant or another, sees none of them, and a wrong password is refused.
func TestContactsEndToEnd(t *testing.T) {
	root := filepath.Join(t.TempDir(), "mailkern-mail")
	addrs := startDaemon(t, map[string]string{
		envHostname: "mx.example.com", envMailboxes: calendarFile(t), envStoreDir: root,
		envSpoolDir: filepath.Join(root, "spool", "inbound"), envCalDAVAddr: "127.0.0.1:0", envCardDAVAddr: "127.0.0.1:0",
	})
	if addrs.CardDAV == "" || addrs.CardDAV == addrs.CalDAV {
		t.Fatalf("%+v", addrs)
	}
	sendTo(t, addrs, "one@example.com", "From: sender@example.org\r\nSubject: mail next to the contacts\r\n\r\nHello.\r\n", 1)
	if l := strings.Join(anyStrings(healthz(t, addrs.Internal)["listeners"]), ","); !strings.Contains(l, "carddav") || !strings.Contains(l, "caldav") {
		t.Fatalf("healthz listeners %v", l)
	}
	base := "http://" + addrs.CardDAV
	anon := davClient{t: t, base: base}
	one := davClient{t: t, base: base, user: "one@example.com", mb: mbOne}
	two := davClient{t: t, base: base, user: "Two@Example.com", mb: mbTwo}
	other := davClient{t: t, base: base, user: "one@example.net", mb: mbOther}

	// discovery: the well-known URL, then the principal (CalDAV's, one for both) names the address book home
	if status, h, _ := anon.do(http.MethodGet, "/.well-known/carddav", ""); status != 301 || h.Get("Location") != "/dav/" {
		t.Fatalf("well-known: %d %v", status, h)
	}
	if status, h, _ := anon.do("PROPFIND", one.home(), "", "Depth: 0"); status != 401 || !strings.Contains(h.Get("WWW-Authenticate"), `realm="Mailkern CardDAV"`) {
		t.Fatalf("no credentials: %d %v", status, h)
	}
	if status, _, _ := one.do("PROPFIND", one.home(), "", "Depth: 0", "X-Forwarded-Proto: http"); status != 403 {
		t.Fatalf("credentials without https: %d", status)
	}
	for _, p := range []string{"/dav/", "/dav/principals/" + mbOne.ID + "/", "/dav/calendars/" + mbOne.ID + "/", "/healthz"} {
		if status, _, _ := one.do("PROPFIND", p, "", "Depth: 0"); status != 404 {
			t.Fatalf("%s on the CardDAV listener: %d", p, status)
		}
	}
	cal := davClient{t: t, base: "http://" + addrs.CalDAV, user: one.user, mb: mbOne}
	status, _, body := cal.do("PROPFIND", "/dav/principals/"+mbOne.ID+"/", `<D:propfind xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:carddav"><D:prop><C:addressbook-home-set/></D:prop></D:propfind>`, "Depth: 0")
	if status != 207 || !strings.Contains(body, "<D:href>"+one.home()+"</D:href>") {
		t.Fatalf("the principal's addressbook-home-set: %d %s", status, body)
	}
	if status, _, _ := cal.do("PROPFIND", one.home(), "", "Depth: 0"); status != 404 {
		t.Fatalf("the address books on the CalDAV listener: %d", status)
	}

	// an address book, made the way a client makes one
	mk := `<D:mkcol xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:carddav"><D:set><D:prop><D:resourcetype><D:collection/><C:addressbook/></D:resourcetype>` +
		`<D:displayname>Work</D:displayname></D:prop></D:set></D:mkcol>`
	if status, _, body := one.do("MKCOL", one.home()+"work/", mk, "Content-Type: application/xml; charset=utf-8"); status != 201 {
		t.Fatalf("MKCOL: %d %s", status, body)
	}
	status, _, body = one.do("PROPFIND", one.home(), `<D:propfind xmlns:D="DAV:"><D:prop><D:displayname/><D:resourcetype/></D:prop></D:propfind>`, "Depth: 1")
	if status != 207 || !strings.Contains(body, one.home()+"work/") || !strings.Contains(body, "<D:displayname>Work</D:displayname>") {
		t.Fatalf("the home: %d %s", status, body)
	}

	// a vCard 3.0, as most contact programs write it, and a 4.0
	v3 := strings.ReplaceAll("BEGIN:VCARD\nVERSION:3.0\nPRODID:-//Example//Client//EN\nN:Example;Ann;;;\nFN:Ann Example\nUID:ann-1@example.com\n"+
		"EMAIL;TYPE=INTERNET,WORK:ann@example.org\nTEL;TYPE=CELL:+45 12 34 56 78\nEND:VCARD\n", "\n", "\r\n")
	v4 := strings.ReplaceAll("BEGIN:VCARD\nVERSION:4.0\nUID:urn:uuid:4f0d6c1e-8f6b-4c0a-9b1e-2a3b4c5d6e7f\nFN:Bo Sample\nN:Sample;Bo;;;\n"+
		"EMAIL;TYPE=home:bo@example.net\nEND:VCARD\n", "\n", "\r\n")
	for name, card := range map[string]string{"ann.vcf": v3, "bo.vcf": v4} {
		if status, _, body := one.do(http.MethodPut, one.home()+"work/"+name, card, "Content-Type: text/vcard; charset=utf-8", "If-None-Match: *"); status != 201 {
			t.Fatalf("PUT %s: %d %s", name, status, body)
		}
	}
	if status, h, body := one.do(http.MethodGet, one.home()+"work/ann.vcf", ""); status != 200 || body != v3 || h.Get("ETag") == "" {
		t.Fatalf("GET: %d %q", status, body)
	}

	// addressbook-query: every card, then a filter on the address
	if got := one.cards("work", ""); len(got) != 2 || got[one.home()+"work/ann.vcf"] != v3 || got[one.home()+"work/bo.vcf"] != v4 {
		t.Fatalf("every card: %v", got)
	}
	got := one.cards("work", `<C:prop-filter name="EMAIL"><C:text-match collation="i;unicode-casemap" match-type="contains">ANN@EXAMPLE</C:text-match></C:prop-filter>`)
	if len(got) != 1 || got[one.home()+"work/ann.vcf"] != v3 {
		t.Fatalf("the query on EMAIL: %v", got)
	}

	// addressbook-multiget: both cards, and a card that is not there is a 404 in the answer
	multiget := `<C:addressbook-multiget xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:carddav"><D:prop><D:getetag/><C:address-data/></D:prop>` +
		`<D:href>` + one.home() + `work/ann.vcf</D:href><D:href>` + one.home() + `work/bo.vcf</D:href><D:href>` + one.home() + `work/none.vcf</D:href></C:addressbook-multiget>`
	status, _, body = one.do("REPORT", one.home()+"work/", multiget, "Depth: 1", "Content-Type: application/xml; charset=utf-8")
	if status != 207 || !strings.Contains(body, "HTTP/1.1 404") {
		t.Fatalf("multiget: %d %s", status, body)
	}
	if got := cardData(t, body); len(got) != 2 || got[one.home()+"work/bo.vcf"] != v4 {
		t.Fatalf("multiget: %v", got)
	}

	// another mailbox, of the same tenant or another, sees nothing of them, not even with the right URLs
	for _, c := range []davClient{two, other} {
		for _, p := range []string{one.home(), one.home() + "work/", one.home() + "work/ann.vcf"} {
			if status, _, _ := c.do("PROPFIND", p, "", "Depth: 0"); status != 404 {
				t.Fatalf("%s: PROPFIND %s: %d", c.user, p, status)
			}
		}
		if status, _, _ := c.do(http.MethodGet, one.home()+"work/ann.vcf", ""); status != 404 {
			t.Fatalf("%s: GET another's card: %d", c.user, status)
		}
		if status, _, body := c.do("REPORT", one.home()+"work/", multiget, "Depth: 1", "Content-Type: application/xml; charset=utf-8"); status != 404 || strings.Contains(body, "Ann") {
			t.Fatalf("%s: multiget of another's cards: %d %s", c.user, status, body)
		}
		if got := c.cards(carddav.DefaultBookName, ""); len(got) != 0 {
			t.Fatalf("%s has cards: %v", c.user, got)
		}
	}
	// a wrong password is refused, and so is a right one for an address that is not there
	for _, user := range []string{"one@example.com", "nobody@example.com"} {
		req, _ := http.NewRequest("PROPFIND", base+one.home(), nil)
		req.Header.Set("X-Forwarded-Proto", "https")
		req.Header.Set("Depth", "0")
		pw := "mailkern-wrong-pw"
		if user == "nobody@example.com" {
			pw = "mailkern-test-pw"
		}
		req.SetBasicAuth(user, pw)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 401 || strings.Contains(string(b), "Ann") {
			t.Fatalf("%s with a wrong password: %d", user, resp.StatusCode)
		}
	}

	// the cards are on disk under <store>/contacts, by ids only
	vcfs := 0
	_ = filepath.WalkDir(filepath.Join(root, "contacts"), func(p string, d os.DirEntry, err error) error {
		if err == nil && strings.HasSuffix(p, ".vcf") {
			vcfs++
			if strings.Contains(p, "ann") || strings.Contains(p, "work") {
				t.Errorf("a client's name on disk: %s", p)
			}
		}
		return nil
	})
	if vcfs != 2 {
		t.Fatalf("%d cards on disk", vcfs)
	}

	// delete: a card, then the address book
	if status, _, _ := one.do(http.MethodDelete, one.home()+"work/ann.vcf", ""); status != 204 {
		t.Fatalf("DELETE card: %d", status)
	}
	if status, _, _ := one.do(http.MethodGet, one.home()+"work/ann.vcf", ""); status != 404 {
		t.Fatalf("GET a deleted card: %d", status)
	}
	if got := one.cards("work", ""); len(got) != 1 || got[one.home()+"work/bo.vcf"] != v4 {
		t.Fatalf("after the DELETE: %v", got)
	}
	if status, _, _ := one.do(http.MethodDelete, one.home()+"work/", ""); status != 204 {
		t.Fatalf("DELETE address book: %d", status)
	}
	if status, _, _ := one.do("PROPFIND", one.home()+"work/", "", "Depth: 0"); status != 404 {
		t.Fatalf("PROPFIND a deleted address book: %d", status)
	}
}

// Without the CardDAV listener the principal names no address book home: nothing would serve it.
func TestWithoutCardDAVThePrincipalNamesNoAddressBooks(t *testing.T) {
	root := filepath.Join(t.TempDir(), "mailkern-mail")
	addrs := startDaemon(t, map[string]string{
		envHostname: "mx.example.com", envMailboxes: mailboxFile(t), envStoreDir: root, envCalDAVAddr: "127.0.0.1:0",
	})
	if addrs.CardDAV != "" {
		t.Fatalf("%+v", addrs)
	}
	sendTo(t, addrs, "one@example.com", "From: sender@example.org\r\nSubject: hello\r\n\r\nHello.\r\n", 1)
	c := davClient{t: t, base: "http://" + addrs.CalDAV, user: "one@example.com", mb: mbOne}
	status, _, body := c.do("PROPFIND", "/dav/principals/"+mbOne.ID+"/", `<D:propfind xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:carddav"><D:prop><C:addressbook-home-set/></D:prop></D:propfind>`, "Depth: 0")
	if status != 207 || strings.Contains(body, "/dav/addressbooks/") {
		t.Fatalf("%d %s", status, body)
	}
}

// An address book storage that cannot be used does not stop the daemon: CardDAV answers 503, and the calendars
// and the mail go on.
func TestAnUnusableContactsStorageAnswers503(t *testing.T) {
	root := filepath.Join(t.TempDir(), "mailkern-mail")
	blocked := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blocked, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	addrs := startDaemon(t, map[string]string{
		envHostname: "mx.example.com", envMailboxes: mailboxFile(t), envStoreDir: root,
		envCalDAVAddr: "127.0.0.1:0", envCardDAVAddr: "127.0.0.1:0", envCardDAVDir: blocked,
	})
	sendTo(t, addrs, "one@example.com", "From: sender@example.org\r\nSubject: still delivered\r\n\r\nHello.\r\n", 1)
	c := davClient{t: t, base: "http://" + addrs.CardDAV, user: "one@example.com", mb: mbOne}
	if status, h, _ := c.do("PROPFIND", c.home(), "", "Depth: 0"); status != 503 || h.Get("Retry-After") == "" {
		t.Fatalf("CardDAV: %d", status)
	}
	cal := davClient{t: t, base: "http://" + addrs.CalDAV, user: "one@example.com", mb: mbOne}
	if status, _, _ := cal.do("PROPFIND", "/dav/", "", "Depth: 0"); status != 207 {
		t.Fatalf("CalDAV: %d", status)
	}
	if got := delivered(t, root, mbOne); len(got) != 1 {
		t.Fatalf("%d", len(got))
	}
}

// CardDAV settings that cannot work stop the daemon.
func TestBadCardDAVSettingsStopTheDaemon(t *testing.T) {
	file := mailboxFile(t)
	root := filepath.Join(t.TempDir(), "mailkern-mail")
	for name, env := range map[string]map[string]string{
		"not host:port": {envMailboxes: file, envStoreDir: root, envCalDAVAddr: "127.0.0.1:0", envCardDAVAddr: "8445"},
		"no CalDAV":     {envMailboxes: file, envStoreDir: root, envCardDAVAddr: "127.0.0.1:0"},
		"CalDAV off":    {envMailboxes: file, envStoreDir: root, envCalDAVAddr: off, envCardDAVAddr: "127.0.0.1:0"},
	} {
		t.Run(name, func(t *testing.T) {
			env[envSpoolDir] = t.TempDir()
			env[envTraceDir] = off
			var logs strings.Builder
			code := run(t.Context(), []string{"serve", "-internal-addr", "127.0.0.1:0", "-smtp-addr", "127.0.0.1:0"}, func(k string) string { return env[k] }, io.Discard, &logs, nil)
			if code != 1 || !strings.Contains(logs.String(), "the CardDAV settings are not valid") {
				t.Fatalf("exit %d: %s", code, logs.String())
			}
		})
	}
}
