// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"context"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sitepointsystems/mailkern-server/mailserver/internal/controlplane"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/davauth"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/passhash"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// calendarFile is a mailbox file with one@ and two@example.com (tenant 1111…) and one@example.net (mbOther, tenant
// 2222…), all with the password mailkern-test-pw.
func calendarFile(t *testing.T) string {
	t.Helper()
	h, err := passhash.PBKDF2{Iterations: 100_000}.Hash("mailkern-test-pw")
	if err != nil {
		t.Fatal(err)
	}
	entry := func(addr string, mb store.Mailbox) string {
		return `{"address":"` + addr + `","tenant":"` + mb.Tenant + `","mailbox":"` + mb.ID + `","password_hash":"` + h + `"}`
	}
	p := filepath.Join(t.TempDir(), "mailkern-mailboxes.json")
	body := `{"version":1,"postmaster":"one@example.com","mailboxes":[` + entry("one@example.com", mbOne) + "," +
		entry("two@example.com", mbTwo) + "," + entry("one@example.net", mbOther) + `]}`
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// davClient makes CalDAV requests as one mailbox, as the proxy forwards them.
type davClient struct {
	t    *testing.T
	base string
	user string
	mb   store.Mailbox
}

func (c davClient) do(method, path, body string, hdr ...string) (int, http.Header, string) {
	c.t.Helper()
	req, err := http.NewRequest(method, c.base+path, strings.NewReader(body))
	if err != nil {
		c.t.Fatal(err)
	}
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Forwarded-For", "192.0.2.8")
	for _, h := range hdr {
		k, v, _ := strings.Cut(h, ": ")
		req.Header.Set(k, v)
	}
	if c.user != "" {
		req.SetBasicAuth(c.user, "mailkern-test-pw")
	}
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, string(b)
}

func (c davClient) calendar() string { return "/dav/calendars/" + c.mb.ID + "/calendar/" }

// events is every event of the mailbox's default calendar, by href, read with a calendar-query, as a client
// syncing its calendar reads them.
func (c davClient) events() map[string]string {
	c.t.Helper()
	status, _, body := c.do("REPORT", c.calendar(), `<C:calendar-query xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav"><D:prop><D:getetag/><C:calendar-data/></D:prop><C:filter><C:comp-filter name="VCALENDAR"><C:comp-filter name="VEVENT"/></C:comp-filter></C:filter></C:calendar-query>`,
		"Depth: 1", "Content-Type: application/xml; charset=utf-8")
	if status != http.StatusMultiStatus {
		c.t.Fatalf("calendar-query: %d %s", status, body)
	}
	var ms struct {
		Responses []struct {
			Href string `xml:"href"`
			Data string `xml:"propstat>prop>calendar-data"`
		} `xml:"response"`
	}
	if err := xml.Unmarshal([]byte(body), &ms); err != nil {
		c.t.Fatalf("%v: %s", err, body)
	}
	out := map[string]string{}
	for _, r := range ms.Responses {
		out[r.Href] = strings.ReplaceAll(r.Data, "\r\n ", "") // unfolded
	}
	return out
}

// eventWith waits until the calendar has an event with the UID whose text has every part, and returns its href
// and text.
func (c davClient) eventWith(uid string, parts ...string) (string, string) {
	c.t.Helper()
	var last map[string]string
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		last = c.events()
	next:
		for href, data := range last {
			if !strings.Contains(data, "UID:"+uid+"\r\n") {
				continue
			}
			for _, p := range parts {
				if !strings.Contains(data, p) {
					continue next
				}
			}
			return href, data
		}
	}
	c.t.Fatalf("%s: no event %s with %q in %v", c.user, uid, parts, last)
	return "", ""
}

// attendee is the unfolded ATTENDEE line of an event for addr.
func attendee(data, addr string) string {
	for _, l := range strings.Split(data, "\r\n") {
		if strings.HasPrefix(l, "ATTENDEE") && strings.HasSuffix(strings.ToLower(l), ":mailto:"+addr) {
			return l
		}
	}
	return ""
}

// The brief's test, against the daemon with its real listeners: one@example.com invites two@example.com (same
// tenant), one@example.net (another tenant, so by mail through submission and delivery) and an outside address.
// Each invitee sees the event in the calendar without opening a mail, waiting for an answer; both accept from the
// calendar and the organizer's copy shows the answers. Then an invitation from outside arrives as plain mail on
// port 25, lands in two@'s calendar, and its cancellation removes it. Nothing leaves the machine: with the mailbox
// file there is no outbound path, so the outside attendee's invitation is refused (SCHEDULE-STATUS 5.1).
func TestCalendarInvitationsEndToEnd(t *testing.T) {
	root := filepath.Join(t.TempDir(), "mailkern-mail")
	addrs := startDaemon(t, map[string]string{
		envHostname: "mx.example.com", envMailboxes: calendarFile(t), envStoreDir: root,
		envSpoolDir: filepath.Join(root, "spool", "inbound"), envCalDAVAddr: "127.0.0.1:0",
	})
	if addrs.CalDAV == "" {
		t.Fatalf("%+v", addrs)
	}
	if l := strings.Join(anyStrings(healthz(t, addrs.Internal)["listeners"]), ","); !strings.Contains(l, "caldav") {
		t.Fatalf("healthz listeners %v", l)
	}
	base := "http://" + addrs.CalDAV
	anon := davClient{t: t, base: base}
	if status, h, _ := anon.do("PROPFIND", "/dav/", "", "Depth: 0"); status != 401 || !strings.Contains(h.Get("WWW-Authenticate"), "Basic") {
		t.Fatalf("no credentials: %d", status)
	}
	if status, h, _ := anon.do(http.MethodGet, "/.well-known/caldav", ""); status != 301 || h.Get("Location") != "/dav/" {
		t.Fatalf("well-known: %d %v", status, h)
	}
	if status, _, _ := anon.do(http.MethodGet, "/healthz", ""); status != 404 {
		t.Fatalf("healthz on the CalDAV listener: %d", status)
	}
	one := davClient{t: t, base: base, user: "one@example.com", mb: mbOne}
	two := davClient{t: t, base: base, user: "Two@Example.com", mb: mbTwo}
	other := davClient{t: t, base: base, user: "one@example.net", mb: mbOther}
	// a client finds its principal and calendar home, and nothing of another account
	if status, _, body := one.do("PROPFIND", "/dav/", `<D:propfind xmlns:D="DAV:"><D:prop><D:current-user-principal/></D:prop></D:propfind>`, "Depth: 0"); status != 207 || !strings.Contains(body, "/dav/principals/"+mbOne.ID+"/") {
		t.Fatalf("%d %s", status, body)
	}
	if status, _, _ := one.do("PROPFIND", two.calendar(), "", "Depth: 0"); status != 404 {
		t.Fatalf("another account's calendar: %d", status)
	}
	for _, c := range []davClient{two, other} {
		if len(c.events()) != 0 {
			t.Fatalf("%s has events before the invitation", c.user)
		}
	}

	meeting := strings.ReplaceAll("BEGIN:VCALENDAR\nVERSION:2.0\nPRODID:-//Example//Client//EN\nBEGIN:VEVENT\nUID:meeting-1@example.com\n"+
		"DTSTAMP:20261201T090000Z\nDTSTART:20261215T100000Z\nDTEND:20261215T110000Z\nSUMMARY:Planning\nSEQUENCE:0\n"+
		"ORGANIZER;CN=One:mailto:one@example.com\nATTENDEE;PARTSTAT=ACCEPTED:mailto:one@example.com\n"+
		"ATTENDEE;RSVP=TRUE;PARTSTAT=NEEDS-ACTION:mailto:two@example.com\nATTENDEE;RSVP=TRUE;PARTSTAT=NEEDS-ACTION:mailto:one@example.net\n"+
		"ATTENDEE;RSVP=TRUE;PARTSTAT=NEEDS-ACTION:mailto:guest@example.org\nEND:VEVENT\nEND:VCALENDAR\n", "\n", "\r\n")
	if status, _, body := one.do(http.MethodPut, one.calendar()+"meeting-1.ics", meeting, "Content-Type: text/calendar; charset=utf-8", "If-None-Match: *"); status != 201 {
		t.Fatalf("PUT: %d %s", status, body)
	}
	// two@ (same tenant) has it at once, inside the server; one@example.net by mail, through the spool and the
	// delivery, which also puts the invitation mail into its Inbox. Neither is accepted for them.
	twoHref, twoCopy := two.eventWith("meeting-1@example.com", "PARTSTAT=NEEDS-ACTION")
	if !strings.Contains(attendee(twoCopy, "two@example.com"), "PARTSTAT=NEEDS-ACTION") {
		t.Fatalf("two@'s copy: %s", twoCopy)
	}
	otherHref, otherCopy := other.eventWith("meeting-1@example.com")
	if !strings.Contains(attendee(otherCopy, "one@example.net"), "PARTSTAT=NEEDS-ACTION") || strings.Contains(otherCopy, "X-MAILKERN-UNVERIFIED") {
		t.Fatalf("one@example.net's copy, by mail from an authenticated sender: %s", otherCopy)
	}
	if got := delivered(t, root, mbOther); len(got) != 1 || !strings.Contains(got[0], "Subject: Invitation: Planning\r\n") || !strings.Contains(got[0], "method=REQUEST") {
		t.Fatalf("one@example.net's Inbox: %q", got)
	}
	if got := delivered(t, root, mbTwo); len(got) != 0 {
		t.Fatalf("two@ got a mail for an invitation delivered inside the server: %q", got)
	}
	// the organizer's copy says what became of each invitation
	_, orgCopy := one.eventWith("meeting-1@example.com")
	for addr, status := range map[string]string{"two@example.com": "SCHEDULE-STATUS=1.2", "one@example.net": "SCHEDULE-STATUS=1.1", "guest@example.org": "SCHEDULE-STATUS=5.1"} {
		if !strings.Contains(attendee(orgCopy, addr), status) {
			t.Fatalf("%s: want %s in %s", addr, status, orgCopy)
		}
	}

	// Both accept in their calendar client: the client PUTs its copy with its own answer.
	accept := func(c davClient, href, copy, addr string) {
		t.Helper()
		line := attendee(copy, addr)
		answered := strings.Replace(copy, line, strings.Replace(line, "PARTSTAT=NEEDS-ACTION", "PARTSTAT=ACCEPTED", 1), 1)
		path := strings.TrimPrefix(href, base)
		if status, _, body := c.do(http.MethodPut, path, answered, "Content-Type: text/calendar; charset=utf-8"); status != 204 && status != 201 {
			t.Fatalf("%s accepts: %d %s", addr, status, body)
		}
	}
	accept(two, twoHref, twoCopy, "two@example.com")
	accept(other, otherHref, otherCopy, "one@example.net")
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		_, orgCopy = one.eventWith("meeting-1@example.com")
		if strings.Contains(attendee(orgCopy, "two@example.com"), "PARTSTAT=ACCEPTED") && strings.Contains(attendee(orgCopy, "one@example.net"), "PARTSTAT=ACCEPTED") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the organizer's copy lacks the answers: %s", orgCopy)
		}
	}
	if got := delivered(t, root, mbOne); len(got) != 1 || !strings.Contains(got[0], "Subject: Accepted: Planning\r\n") {
		t.Fatalf("the organizer's Inbox has the reply by mail, and only that: %d", len(got))
	}

	// An invitation from outside as plain mail on port 25 (SPF and DMARC pass for example.org): it is in two@'s
	// calendar without anyone opening the mail, waiting for an answer, and the mail is in the Inbox.
	before := healthz(t, addrs.Internal)["delivery"].(map[string]any)["entries"].(float64)
	sendTo(t, addrs, "two@example.com", outsideInvitation("REQUEST", "Invitation: Review"), before+1)
	_, outside := two.eventWith("outside-1@example.org", "SUMMARY:Review")
	if !strings.Contains(attendee(outside, "two@example.com"), "PARTSTAT=NEEDS-ACTION") || strings.Contains(outside, "X-MAILKERN-UNVERIFIED") {
		t.Fatalf("the outside invitation: %s", outside)
	}
	if got := delivered(t, root, mbTwo); len(got) != 1 || !strings.Contains(got[0], "Subject: Invitation: Review\r\n") {
		t.Fatalf("two@'s Inbox: %d", len(got))
	}
	// and its cancellation removes it
	sendTo(t, addrs, "two@example.com", outsideInvitation("CANCEL", "Cancelled: Review"), before+2)
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		left := false
		for _, data := range two.events() {
			left = left || strings.Contains(data, "UID:outside-1@example.org\r\n")
		}
		if !left {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the cancelled invitation is still in the calendar: %v", two.events())
		}
	}
	if len(two.events()) != 1 {
		t.Fatalf("two@'s own meeting went with the cancellation: %v", two.events())
	}

	// A meeting two@ joined from an invitation to an old address that forwards here (#2509): the organizer's change,
	// which does not name two@, moves it and keeps the answer; an older mail sent again changes nothing; the
	// cancellation removes it.
	old := func(method, line string) string {
		obj := strings.ReplaceAll(outsideInvitation(method, method+" "+line), "outside-1@example.org", "outside-2@example.org")
		obj = strings.Replace(obj, "mailto:two@example.com", "mailto:old@example.net", 1)
		if line != "" {
			obj = strings.Replace(obj, "SUMMARY:Review\r\n", "SUMMARY:Review "+line+"\r\n"+line+"\r\n", 1)
		}
		return obj
	}
	mine := "ATTENDEE;PARTSTAT=ACCEPTED:mailto:two@example.com\r\n"
	_, joined, _ := strings.Cut(strings.Replace(old("REQUEST", ""), "METHOD:REQUEST\r\n", "", 1), "\r\n\r\n")
	if status, _, body := two.do(http.MethodPut, two.calendar()+"joined.ics", strings.Replace(joined, "END:VEVENT", mine+"END:VEVENT", 1), "Content-Type: text/calendar; charset=utf-8"); status != 201 {
		t.Fatalf("PUT: %d %s", status, body)
	}
	sendTo(t, addrs, "two@example.com", old("REQUEST", "SEQUENCE:2"), before+3)
	if _, got := two.eventWith("outside-2@example.org", "SUMMARY:Review SEQUENCE:2"); !strings.Contains(got, mine) || !strings.Contains(got, "mailto:old@example.net") {
		t.Fatalf("the changed meeting: %s", got)
	}
	sendTo(t, addrs, "two@example.com", old("REQUEST", "SEQUENCE:1"), before+4)
	if _, got := two.eventWith("outside-2@example.org"); !strings.Contains(got, "SUMMARY:Review SEQUENCE:2") {
		t.Fatalf("an older mail changed the meeting: %s", got)
	}
	cancel := strings.Replace(old("CANCEL", ""), "SEQUENCE:1\r\n", "SEQUENCE:3\r\n", 1)
	sendTo(t, addrs, "two@example.com", cancel, before+5)
	for deadline := time.Now().Add(10 * time.Second); len(two.events()) != 1; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the cancelled meeting is still in the calendar: %v", two.events())
		}
	}

	// An invitation to the old address that is not in the calendar yet (#2510): from a list it stays in the mail, else
	// it is placed, waiting for two@'s answer.
	list := "List-Id: <team.example.org>\r\n" + strings.ReplaceAll(old("REQUEST", ""), "outside-2@example.org", "outside-3@example.org")
	sendTo(t, addrs, "two@example.com", list, before+6)
	sendTo(t, addrs, "two@example.com", strings.ReplaceAll(old("REQUEST", ""), "outside-2@example.org", "outside-4@example.org"), before+7)
	_, placed := two.eventWith("outside-4@example.org")
	if !strings.Contains(attendee(placed, "two@example.com"), "PARTSTAT=NEEDS-ACTION") || strings.Contains(placed, "X-MAILKERN-UNVERIFIED") {
		t.Fatalf("the forwarded invitation: %s", placed)
	}
	for _, data := range two.events() {
		if strings.Contains(data, "UID:outside-3@example.org\r\n") {
			t.Fatalf("list mail was placed: %s", data)
		}
	}
}

// outsideInvitation is an iMIP mail from sender@example.org, the organizer, to two@example.com.
func outsideInvitation(method, subject string) string {
	status := ""
	if method == "CANCEL" {
		status = "STATUS:CANCELLED\nSEQUENCE:1\n"
	}
	return strings.ReplaceAll("From: Sender <sender@example.org>\nTo: two@example.com\nSubject: "+subject+"\nDate: Tue, 08 Dec 2026 10:00:00 +0000\n"+
		"Message-ID: <outside-"+strings.ToLower(method)+"@example.org>\nMIME-Version: 1.0\nContent-Type: text/calendar; charset=utf-8; method="+method+"\n\n"+
		"BEGIN:VCALENDAR\nVERSION:2.0\nPRODID:-//Example//Other server//EN\nMETHOD:"+method+"\nBEGIN:VEVENT\nUID:outside-1@example.org\n"+
		"DTSTAMP:20261208T100000Z\nDTSTART:20261216T140000Z\nDTEND:20261216T150000Z\nSUMMARY:Review\n"+status+
		"ORGANIZER:mailto:sender@example.org\nATTENDEE;PARTSTAT=ACCEPTED:mailto:sender@example.org\n"+
		"ATTENDEE;RSVP=TRUE;PARTSTAT=NEEDS-ACTION:mailto:two@example.com\nEND:VEVENT\nEND:VCALENDAR\n", "\n", "\r\n")
}

// A calendar storage that cannot be used does not stop the daemon: CalDAV answers 503 and mail goes on.
func TestAnUnusableCalendarStorageAnswers503(t *testing.T) {
	root := filepath.Join(t.TempDir(), "mailkern-mail")
	blocked := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blocked, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	addrs := startDaemon(t, map[string]string{
		envHostname: "mx.example.com", envMailboxes: mailboxFile(t), envStoreDir: root,
		envCalDAVAddr: "127.0.0.1:0", envCalDAVDir: blocked,
	})
	sendTo(t, addrs, "one@example.com", "From: sender@example.org\r\nSubject: still delivered\r\n\r\nHello.\r\n", 1)
	c := davClient{t: t, base: "http://" + addrs.CalDAV, user: "one@example.com", mb: mbOne}
	if status, h, _ := c.do("PROPFIND", "/dav/", "", "Depth: 0"); status != 503 || h.Get("Retry-After") == "" {
		t.Fatalf("%d", status)
	}
	if got := delivered(t, root, mbOne); len(got) != 1 {
		t.Fatalf("%d", len(got))
	}
}

// CalDAV asks the control plane with protocol "caldav", so a mailbox with calendars turned off is refused.
func TestControlPlaneCalDAVLogins(t *testing.T) {
	cp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch {
		case !strings.Contains(string(body), `"protocol":"caldav"`):
			w.WriteHeader(400)
		case strings.Contains(string(body), `"username":"one@example.com"`):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"address":"one@example.com","tenant_id":"tnt_01KBQ8ZJ2M4V7T0E9XW5Y3N6RA","mailbox_id":"mbx_01KBQ8ZJ3N5W8V1F0YX6Z4P7SB",`+
				`"store":{"tenant":"`+mbOne.Tenant+`","mailbox":"`+mbOne.ID+`"},"quota":{"bytes":0,"messages":0},"protocols":["caldav"],"state":"active","accepts_mail":true}`)
		case strings.Contains(string(body), `"username":"nocalendar@example.com"`):
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(403)
			_, _ = io.WriteString(w, `{"type":"x","title":"x","status":403,"code":"protocol_not_allowed"}`)
		case strings.Contains(string(body), `"username":"down@example.com"`):
			w.WriteHeader(503)
		default:
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(401)
			_, _ = io.WriteString(w, `{"type":"x","title":"x","status":401,"code":"bad_login"}`)
		}
	}))
	defer cp.Close()
	client, err := controlplane.New(controlplane.Config{BaseURL: cp.URL, Token: testServiceToken})
	if err != nil {
		t.Fatal(err)
	}
	logins := controlPlaneDAVLogins{client}
	ip := netip.MustParseAddr("192.0.2.7")
	if acc, err := logins.Check(context.Background(), "one@example.com", "mailkern-test-pw", ip); err != nil || acc.Mailbox != mbOne || acc.Tenant != "tnt_01KBQ8ZJ2M4V7T0E9XW5Y3N6RA" {
		t.Fatalf("%+v %v", acc, err)
	}
	var refused *davauth.Refused
	if _, err := logins.Check(context.Background(), "nocalendar@example.com", "mailkern-test-pw", ip); !errors.As(err, &refused) || refused.Reason != "protocol_not_allowed" {
		t.Fatalf("CalDAV off: %v", err)
	}
	if _, err := logins.Check(context.Background(), "two@example.com", "mailkern-wrong", ip); !errors.Is(err, davauth.ErrBadLogin) {
		t.Fatalf("wrong password: %v", err)
	}
	if _, err := logins.Check(context.Background(), "down@example.com", "mailkern-test-pw", ip); !errors.Is(err, davauth.ErrUnavailable) {
		t.Fatalf("down: %v", err)
	}
}

// CalDAV settings that cannot work stop the daemon.
func TestBadCalDAVSettingsStopTheDaemon(t *testing.T) {
	file := mailboxFile(t)
	root := filepath.Join(t.TempDir(), "mailkern-mail")
	for name, env := range map[string]map[string]string{
		"not host:port": {envMailboxes: file, envStoreDir: root, envCalDAVAddr: "8444"},
		"no logins":     {envCalDAVAddr: "127.0.0.1:0"},
		"relative dir":  {envMailboxes: file, envStoreDir: root, envCalDAVAddr: "127.0.0.1:0", envCalDAVDir: "calendars"},
	} {
		t.Run(name, func(t *testing.T) {
			env[envSpoolDir] = t.TempDir()
			env[envTraceDir] = off
			var logs strings.Builder
			code := run(t.Context(), []string{"serve", "-internal-addr", "127.0.0.1:0", "-smtp-addr", "127.0.0.1:0"}, func(k string) string { return env[k] }, io.Discard, &logs, nil)
			if code != 1 || !strings.Contains(logs.String(), "the CalDAV settings are not valid") {
				t.Fatalf("exit %d: %s", code, logs.String())
			}
		})
	}
}
