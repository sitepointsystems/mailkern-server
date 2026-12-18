package caldav

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func TestConfigValidate(t *testing.T) {
	if err := DefaultConfig().Validate(); err != nil {
		t.Fatal(err)
	}
	if err := Ceilings.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, mod := range []func(*Config){
		func(c *Config) { c.MaxResourceSize = 0 },
		func(c *Config) { c.MaxResourceSize = Ceilings.MaxResourceSize + 1 },
		func(c *Config) { c.MaxCalendars = -1 },
		func(c *Config) { c.MaxObjects = Ceilings.MaxObjects + 1 },
		func(c *Config) { c.MaxAccountBytes = Ceilings.MaxAccountBytes + 1 },
		func(c *Config) { c.MaxMultigetHrefs = 0 },
		func(c *Config) { c.MaxConcurrentRequests = 33 },
	} {
		c := DefaultConfig()
		mod(&c)
		if c.Validate() == nil {
			t.Errorf("accepted %+v", c)
		}
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if _, err := New(DefaultConfig(), nil, nil, nil, log); err == nil {
		t.Error("New took no authenticator and no storage")
	}
	if _, err := OpenStorage("relative/path", log); err == nil {
		t.Error("OpenStorage took a relative root")
	}
}

func TestDiscovery(t *testing.T) {
	ts := newTestServer(t, nil)
	w := ts.do(http.MethodGet, "/.well-known/caldav", "", "user: ")
	expect(t, w, http.StatusMovedPermanently)
	if w.Header().Get("Location") != "/dav/" {
		t.Fatalf("Location %q", w.Header().Get("Location"))
	}

	w = ts.do(http.MethodOptions, "/dav/", "")
	expect(t, w, http.StatusOK)
	mustContain(t, w.Header().Get("DAV"), "calendar-access")

	body := expect(t, ts.do("PROPFIND", "/dav/", `<D:propfind xmlns:D="DAV:"><D:prop><D:current-user-principal/></D:prop></D:propfind>`, "Depth: 0"), http.StatusMultiStatus)
	mustContain(t, body, "<D:current-user-principal><D:href>/dav/principals/"+accA.Mailbox.ID+"/</D:href>")

	body = expect(t, ts.do("PROPFIND", "/dav/principals/"+accA.Mailbox.ID+"/", `<propfind xmlns="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav"><prop><c:calendar-home-set/><c:calendar-user-address-set/><displayname/><resourcetype/></prop></propfind>`, "Depth: 0"), http.StatusMultiStatus)
	mustContain(t, body, "<C:calendar-home-set><D:href>"+home+"</D:href>", "<D:href>mailto:a@example.com</D:href>", "<D:principal/>", "<D:displayname>a@example.com</D:displayname>")

	body = expect(t, ts.do("PROPFIND", home, `<D:propfind xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav" xmlns:CS="http://calendarserver.org/ns/"><D:prop><D:resourcetype/><D:displayname/><CS:getctag/><C:supported-calendar-component-set/><D:current-user-privilege-set/></D:prop></D:propfind>`, "Depth: 1"), http.StatusMultiStatus)
	mustContain(t, body, "<D:href>"+defCal+"</D:href>", "<C:calendar/>", "<D:displayname>Calendar</D:displayname>", `<C:comp name="VEVENT"/><C:comp name="VTODO"/>`, "<CS:getctag>", "<D:write-content/>")
}

func TestAuthAndIsolation(t *testing.T) {
	ts := newTestServer(t, nil)
	expect(t, ts.do("PROPFIND", "/dav/", "", "user: ", "Depth: 0"), http.StatusUnauthorized)
	expect(t, ts.put(defCal+"e1.ics", event("e1@example.com", "20261210T100000Z", "20261210T110000Z")), http.StatusCreated)

	// Account b sees nothing of a, by any method; the answer is the one for a URL that does not exist.
	for _, m := range []string{"PROPFIND", "GET", "PUT", "DELETE", "REPORT", "PROPPATCH", "MKCALENDAR"} {
		for _, p := range []string{home, defCal, defCal + "e1.ics", "/dav/principals/" + accA.Mailbox.ID + "/"} {
			expect(t, ts.do(m, p, "", "user: b", "Depth: 0", ctCal), http.StatusNotFound)
		}
	}
	// b's own home has its own default calendar, without a's event.
	body := expect(t, ts.do("PROPFIND", "/dav/calendars/"+accB.Mailbox.ID+"/calendar/", "", "user: b", "Depth: 1"), http.StatusMultiStatus)
	mustNotContain(t, body, "e1.ics")

	// Without TLS and without the proxy's header, nothing is served.
	strict := newTestServer(t, func(c *Config) { c.InsecureHTTP = false })
	expect(t, strict.do("PROPFIND", "/dav/", "", "Depth: 0"), http.StatusForbidden)
	expect(t, strict.do("PROPFIND", "/dav/", "", "Depth: 0", "X-Forwarded-Proto: https"), http.StatusMultiStatus)

	for _, p := range []string{"/other", "/dav/x", "/dav/calendars/", "/dav/calendars/" + accA.Mailbox.ID + "/calendar/a/b", "/dav/calendars/" + accA.Mailbox.ID + "/%2e%2e/", "/dav/calendars/" + accA.Mailbox.ID + "/calendar/%00"} {
		expect(t, ts.do("PROPFIND", p, "", "Depth: 0"), http.StatusNotFound)
	}
}

func TestPutGetDelete(t *testing.T) {
	ts := newTestServer(t, nil)
	obj := event("e1@example.com", "20261210T100000Z", "20261210T110000Z", "SUMMARY:Planning")
	w := ts.put(defCal+"e1.ics", obj, "If-None-Match: *")
	expect(t, w, http.StatusCreated)
	etag := w.Header().Get("ETag")
	if !regexp.MustCompile(`^"[0-9a-f]{32}"$`).MatchString(etag) {
		t.Fatalf("ETag %q", etag)
	}
	w = ts.do(http.MethodGet, defCal+"e1.ics", "")
	if expect(t, w, http.StatusOK) != obj {
		t.Fatal("GET does not return the object as it was put")
	}
	if w.Header().Get("ETag") != etag || w.Header().Get("Content-Type") != "text/calendar; charset=utf-8; component=vevent" {
		t.Fatalf("headers %v", w.Header())
	}
	expect(t, ts.do(http.MethodGet, defCal+"e1.ics", "", "If-None-Match: "+etag), http.StatusNotModified)
	w = ts.do(http.MethodHead, defCal+"e1.ics", "")
	if expect(t, w, http.StatusOK) != "" || w.Header().Get("Content-Length") != "" && w.Header().Get("Content-Length") != itoa(len(obj)) {
		t.Fatalf("HEAD: %v", w.Header())
	}

	ctag := func() string {
		b := expect(t, ts.do("PROPFIND", defCal, `<D:propfind xmlns:D="DAV:" xmlns:CS="http://calendarserver.org/ns/"><D:prop><CS:getctag/></D:prop></D:propfind>`, "Depth: 0"), http.StatusMultiStatus)
		return regexp.MustCompile(`<CS:getctag>([^<]*)</CS:getctag>`).FindStringSubmatch(b)[1]
	}
	before := ctag()

	changed := event("e1@example.com", "20261210T100000Z", "20261210T120000Z", "SUMMARY:Planning, longer")
	expect(t, ts.put(defCal+"e1.ics", changed, "If-None-Match: *"), http.StatusPreconditionFailed)
	expect(t, ts.put(defCal+"e1.ics", changed, `If-Match: "00000000000000000000000000000000"`), http.StatusPreconditionFailed)
	expect(t, ts.put(defCal+"new.ics", changed, "If-Match: *"), http.StatusPreconditionFailed)
	w = ts.put(defCal+"e1.ics", changed, "If-Match: "+etag)
	expect(t, w, http.StatusNoContent)
	if w.Header().Get("ETag") == etag {
		t.Fatal("the ETag did not change")
	}
	if ctag() == before {
		t.Fatal("the CTag did not change")
	}
	if expect(t, ts.do(http.MethodGet, defCal+"e1.ics", ""), http.StatusOK) != changed {
		t.Fatal("GET does not return the new object")
	}
	// The old file is gone: one object file in the calendar's directory.
	if n := countICS(t, ts); n != 1 {
		t.Fatalf("%d object files, want 1", n)
	}

	body := expect(t, ts.do("PROPFIND", defCal, propfindAll, "Depth: 1"), http.StatusMultiStatus)
	mustContain(t, body, "<D:href>"+defCal+"e1.ics</D:href>", "<D:getetag>", "<D:getcontentlength>"+itoa(len(changed))+"</D:getcontentlength>")

	expect(t, ts.do(http.MethodDelete, defCal+"e1.ics", "", "If-Match: "+etag), http.StatusPreconditionFailed)
	expect(t, ts.do(http.MethodDelete, defCal+"e1.ics", ""), http.StatusNoContent)
	expect(t, ts.do(http.MethodGet, defCal+"e1.ics", ""), http.StatusNotFound)
	expect(t, ts.do(http.MethodDelete, defCal+"e1.ics", ""), http.StatusNotFound)
	if n := countICS(t, ts); n != 0 {
		t.Fatalf("%d object files, want 0", n)
	}

	// A name made from a UID ("a b@example.com;x.ics") with characters a path must escape.
	expect(t, ts.put(defCal+"a%20b@example.com%3Bx.ics", event("a b@example.com", "20261210T100000Z", "20261210T110000Z")), http.StatusCreated)
	body = expect(t, ts.do("PROPFIND", defCal, "", "Depth: 1"), http.StatusMultiStatus)
	mustContain(t, body, "<D:href>"+defCal+"a%20b@example.com%3Bx.ics</D:href>")
}

func itoa(n int) string { return strconv.Itoa(n) }

func countICS(t *testing.T, ts *testServer) int {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(accountDir(t, ts, accA), "*", "*.ics"))
	if err != nil {
		t.Fatal(err)
	}
	return len(matches)
}

func TestPutChecks(t *testing.T) {
	ts := newTestServer(t, func(c *Config) { c.MaxResourceSize = 4096; c.MaxObjects = 3; c.MaxAccountBytes = 2000 })
	ok := event("ok@example.com", "20261210T100000Z", "20261210T110000Z")
	cases := []struct {
		name, ct, body, cond string
	}{
		{"content type", "Content-Type: text/plain", ok, "<C:supported-calendar-data/>"},
		{"charset", "Content-Type: text/calendar; charset=iso-8859-1", ok, "<C:supported-calendar-data/>"},
		{"not iCalendar", ctCal, "hello", "<C:valid-calendar-data/>"},
		{"no PRODID", ctCal, strings.Replace(ok, "PRODID:-//Example//Test//EN\r\n", "", 1), "<C:valid-calendar-data/>"},
		{"METHOD", ctCal, strings.Replace(ok, "VERSION:2.0\r\n", "VERSION:2.0\r\nMETHOD:REQUEST\r\n", 1), "<C:valid-calendar-object-resource/>"},
		{"mixed", ctCal, strings.Replace(ok, "END:VCALENDAR", "BEGIN:VTODO\r\nUID:ok@example.com\r\nDTSTAMP:20261201T000000Z\r\nEND:VTODO\r\nEND:VCALENDAR", 1), "<C:valid-calendar-object-resource/>"},
		{"two UIDs", ctCal, strings.Replace(ok, "END:VCALENDAR", "BEGIN:VEVENT\r\nUID:other@example.com\r\nDTSTAMP:20261201T000000Z\r\nDTSTART:20261211T100000Z\r\nRECURRENCE-ID:20261211T100000Z\r\nEND:VEVENT\r\nEND:VCALENDAR", 1), "<C:valid-calendar-object-resource/>"},
		{"two masters", ctCal, strings.Replace(ok, "END:VCALENDAR", "BEGIN:VEVENT\r\nUID:ok@example.com\r\nDTSTAMP:20261201T000000Z\r\nDTSTART:20261211T100000Z\r\nEND:VEVENT\r\nEND:VCALENDAR", 1), "<C:valid-calendar-object-resource/>"},
		{"RECURRENCE-ID twice", ctCal, crlf("BEGIN:VCALENDAR\nVERSION:2.0\nPRODID:x\nBEGIN:VEVENT\nUID:r\nDTSTAMP:20261201T000000Z\nDTSTART:20261211T100000Z\nRECURRENCE-ID:20261211T100000Z\nEND:VEVENT\nBEGIN:VEVENT\nUID:r\nDTSTAMP:20261201T000000Z\nDTSTART:20261211T110000Z\nRECURRENCE-ID:20261211T100000Z\nEND:VEVENT\nEND:VCALENDAR\n"), "<C:valid-calendar-object-resource/>"},
		{"only a time zone", ctCal, crlf("BEGIN:VCALENDAR\nVERSION:2.0\nPRODID:x\nBEGIN:VTIMEZONE\nTZID:Z\nBEGIN:STANDARD\nDTSTART:19700101T000000\nTZOFFSETFROM:+0000\nTZOFFSETTO:+0000\nEND:STANDARD\nEND:VTIMEZONE\nEND:VCALENDAR\n"), "<C:valid-calendar-object-resource/>"},
		{"journal in an event calendar", ctCal, crlf("BEGIN:VCALENDAR\nVERSION:2.0\nPRODID:x\nBEGIN:VJOURNAL\nUID:j\nDTSTAMP:20261201T000000Z\nEND:VJOURNAL\nEND:VCALENDAR\n"), "<C:supported-calendar-component/>"},
		{"too large", ctCal, strings.Replace(ok, "END:VEVENT", "DESCRIPTION:"+strings.Repeat("x", 70)+"\r\n"+strings.Repeat(" "+strings.Repeat("y", 70)+"\r\n", 60)+"END:VEVENT", 1), "<C:max-resource-size/>"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			mustContain(t, expect(t, ts.do(http.MethodPut, defCal+"x.ics", c.body, c.ct), http.StatusForbidden), c.cond)
		})
	}
	expect(t, ts.do(http.MethodGet, defCal+"x.ics", ""), http.StatusNotFound)

	expect(t, ts.put(defCal+"ok.ics", ok), http.StatusCreated)
	body := expect(t, ts.put(defCal+"other.ics", ok), http.StatusForbidden)
	mustContain(t, body, "<C:no-uid-conflict><D:href>"+defCal+"ok.ics</D:href></C:no-uid-conflict>")
	expect(t, ts.put(defCal+"ok.ics", ok), http.StatusNoContent) // the same resource may be written again
	expect(t, ts.put(home+"missing/x.ics", ok), http.StatusConflict)
	expect(t, ts.put(defCal, ok), http.StatusMethodNotAllowed)

	// The account's bytes (2000): a third object of about 240 bytes fits, then the quota refuses.
	expect(t, ts.put(defCal+"t1.ics", todo("t1@example.com", "20261215T100000Z")), http.StatusCreated)
	expect(t, ts.put(defCal+"t2.ics", todo("t2@example.com", "20261215T100000Z")), http.StatusCreated)
	// The calendar holds 3, its most.
	expect(t, ts.put(defCal+"t3.ics", todo("t3@example.com", "20261215T100000Z")), http.StatusInsufficientStorage)
	big := strings.Replace(todo("t1@example.com", "20261215T100000Z"), "SUMMARY:Task", "SUMMARY:"+strings.Repeat("z", 70)+strings.Repeat("\r\n "+strings.Repeat("z", 70), 25), 1)
	mustContain(t, expect(t, ts.put(defCal+"t1.ics", big), http.StatusInsufficientStorage), "<D:quota-not-exceeded/>")
}

func TestMkcalendar(t *testing.T) {
	ts := newTestServer(t, func(c *Config) { c.MaxCalendars = 3 })
	tz := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:x\r\nBEGIN:VTIMEZONE\r\nTZID:Europe/Berlin\r\nBEGIN:STANDARD\r\nDTSTART:19701025T030000\r\nTZOFFSETFROM:+0200\r\nTZOFFSETTO:+0100\r\nEND:STANDARD\r\nEND:VTIMEZONE\r\nEND:VCALENDAR\r\n"
	mk := `<?xml version="1.0" encoding="utf-8"?>
<C:mkcalendar xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav" xmlns:A="http://apple.com/ns/ical/">
  <D:set><D:prop>
    <D:displayname>Tasks &amp; more</D:displayname>
    <C:calendar-description>Things to do</C:calendar-description>
    <A:calendar-color>#FF2968FF</A:calendar-color>
    <A:calendar-order>2</A:calendar-order>
    <C:supported-calendar-component-set><C:comp name="VTODO"/></C:supported-calendar-component-set>
    <C:calendar-timezone><![CDATA[` + tz + `]]></C:calendar-timezone>
  </D:prop></D:set>
</C:mkcalendar>`
	w := ts.do("MKCALENDAR", home+"tasks/", mk)
	expect(t, w, http.StatusCreated)
	body := expect(t, ts.do("PROPFIND", home+"tasks/", `<D:propfind xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav" xmlns:A="http://apple.com/ns/ical/"><D:prop><D:displayname/><C:calendar-description/><A:calendar-color/><A:calendar-order/><C:supported-calendar-component-set/><C:calendar-timezone/><C:max-resource-size/></D:prop></D:propfind>`, "Depth: 0"), http.StatusMultiStatus)
	mustContain(t, body, "<D:displayname>Tasks &amp; more</D:displayname>", "<C:calendar-description>Things to do</C:calendar-description>", "<A:calendar-color>#FF2968FF</A:calendar-color>", "<A:calendar-order>2</A:calendar-order>", `<C:comp name="VTODO"/></C:supported-calendar-component-set>`, "TZID:Europe/Berlin", "<C:max-resource-size>1048576</C:max-resource-size>")
	mustNotContain(t, body, "404 Not Found")

	// The new calendar takes tasks, not events.
	expect(t, ts.put(home+"tasks/t.ics", todo("t@example.com", "20261215T100000Z")), http.StatusCreated)
	mustContain(t, expect(t, ts.put(home+"tasks/e.ics", event("e@example.com", "20261210T100000Z", "20261210T110000Z")), http.StatusForbidden), "<C:supported-calendar-component/>")

	mustContain(t, expect(t, ts.do("MKCALENDAR", home+"tasks/", ""), http.StatusForbidden), "<D:resource-must-be-null/>")

	// A bad value fails the request, and the other properties get 424.
	body = expect(t, ts.do("MKCALENDAR", home+"bad/", `<C:mkcalendar xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav" xmlns:A="http://apple.com/ns/ical/"><D:set><D:prop><D:displayname>x</D:displayname><A:calendar-color>red</A:calendar-color></D:prop></D:set></C:mkcalendar>`), http.StatusForbidden)
	mustContain(t, body, "<C:mkcalendar-response ", "HTTP/1.1 409 Conflict", "HTTP/1.1 424 Failed Dependency")
	expect(t, ts.do("PROPFIND", home+"bad/", "", "Depth: 0"), http.StatusNotFound)

	// Extended MKCOL (RFC 5689) makes a calendar; a plain MKCOL does not.
	expect(t, ts.do("MKCOL", home+"plain/", ""), http.StatusForbidden)
	expect(t, ts.do("MKCOL", home+"work/", `<D:mkcol xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav"><D:set><D:prop><D:resourcetype><D:collection/><C:calendar/></D:resourcetype><D:displayname>Work</D:displayname></D:prop></D:set></D:mkcol>`), http.StatusCreated)
	expect(t, ts.do("MKCOL", home+"work/", `<D:mkcol xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav"><D:set><D:prop><D:resourcetype><D:collection/><C:calendar/></D:resourcetype></D:prop></D:set></D:mkcol>`), http.StatusMethodNotAllowed)

	// Three calendars is the most.
	expect(t, ts.do("MKCALENDAR", home+"fourth/", ""), http.StatusInsufficientStorage)
	expect(t, ts.do("MKCALENDAR", home+"bad%20name/", ""), http.StatusNotFound)

	// DELETE removes the calendar and its files.
	dir := accountDir(t, ts, accA)
	before, _ := os.ReadDir(dir)
	expect(t, ts.do(http.MethodDelete, home+"tasks/", ""), http.StatusNoContent)
	after, _ := os.ReadDir(dir)
	if len(after) != len(before)-1 {
		t.Fatalf("%d entries before, %d after", len(before), len(after))
	}
	expect(t, ts.do(http.MethodGet, home+"tasks/t.ics", ""), http.StatusNotFound)
	expect(t, ts.do("MKCALENDAR", home+"tasks/", ""), http.StatusCreated)
	body = expect(t, ts.do("PROPFIND", home+"tasks/", "", "Depth: 1"), http.StatusMultiStatus)
	mustNotContain(t, body, "t.ics")
}

func TestProppatch(t *testing.T) {
	ts := newTestServer(t, nil)
	patch := func(path, inner string) string {
		return expect(t, ts.do("PROPPATCH", path, `<D:propertyupdate xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav" xmlns:A="http://apple.com/ns/ical/" xmlns:X="urn:example:x">`+inner+`</D:propertyupdate>`), http.StatusMultiStatus)
	}
	body := patch(defCal, `<D:set><D:prop><D:displayname>Home</D:displayname><A:calendar-color>#00ff00</A:calendar-color></D:prop></D:set>`)
	mustContain(t, body, "HTTP/1.1 200 OK")
	mustNotContain(t, body, "403", "424")

	// One refused property and nothing changes.
	body = patch(defCal, `<D:set><D:prop><D:displayname>Changed</D:displayname><X:custom>v</X:custom></D:prop></D:set>`)
	mustContain(t, body, "HTTP/1.1 403 Forbidden", "HTTP/1.1 424 Failed Dependency", `<x:custom xmlns:x="urn:example:x"/>`)
	body = patch(defCal, `<D:set><D:prop><C:supported-calendar-component-set><C:comp name="VJOURNAL"/></C:supported-calendar-component-set></D:prop></D:set>`)
	mustContain(t, body, "HTTP/1.1 403 Forbidden", "<D:cannot-modify-protected-property/>")
	body = patch(defCal, `<D:set><D:prop><C:calendar-timezone>not a calendar</C:calendar-timezone></D:prop></D:set>`)
	mustContain(t, body, "HTTP/1.1 409 Conflict")

	body = expect(t, ts.do("PROPFIND", defCal, "", "Depth: 0"), http.StatusMultiStatus)
	mustContain(t, body, "<D:displayname>Home</D:displayname>")

	body = patch(defCal, `<D:remove><D:prop><D:displayname/><X:never-set/></D:prop></D:remove>`)
	mustNotContain(t, body, "403", "424")
	body = expect(t, ts.do("PROPFIND", defCal, "", "Depth: 0"), http.StatusMultiStatus)
	mustContain(t, body, "<D:displayname>calendar</D:displayname>")

	body = patch(home, `<D:set><D:prop><D:displayname>x</D:displayname></D:prop></D:set>`)
	mustContain(t, body, "HTTP/1.1 403 Forbidden")
	expect(t, ts.do("PROPPATCH", defCal, `<D:propfind xmlns:D="DAV:"/>`), http.StatusBadRequest)
}

func TestPropfind(t *testing.T) {
	ts := newTestServer(t, nil)
	mustContain(t, expect(t, ts.do("PROPFIND", defCal, ""), http.StatusForbidden), "<D:propfind-finite-depth/>")
	expect(t, ts.do("PROPFIND", defCal, "", "Depth: infinity"), http.StatusForbidden)
	expect(t, ts.do("PROPFIND", defCal, "", "Depth: 2"), http.StatusBadRequest)
	expect(t, ts.do("PROPFIND", defCal, "<D:propfind xmlns:D='DAV:'>", "Depth: 0"), http.StatusBadRequest)

	body := expect(t, ts.do("PROPFIND", defCal, `<D:propfind xmlns:D="DAV:"><D:propname/></D:propfind>`, "Depth: 0"), http.StatusMultiStatus)
	mustContain(t, body, "<D:resourcetype/>", "<CS:getctag/>", "<C:supported-calendar-data/>")
	mustNotContain(t, body, "<D:getetag/>")

	body = expect(t, ts.do("PROPFIND", defCal, `<D:propfind xmlns:D="DAV:" xmlns:Z="urn:example:z"><D:prop><D:resourcetype/><Z:unknown/><D:getetag/></D:prop></D:propfind>`, "Depth: 0"), http.StatusMultiStatus)
	mustContain(t, body, "<D:collection/><C:calendar/>", `<x:unknown xmlns:x="urn:example:z"/>`, "<D:getetag/>", "HTTP/1.1 404 Not Found")

	// allprop with include, and the supported reports.
	body = expect(t, ts.do("PROPFIND", defCal, `<D:propfind xmlns:D="DAV:"><D:allprop/><D:include><D:supported-report-set/></D:include></D:propfind>`, "Depth: 0"), http.StatusMultiStatus)
	mustContain(t, body, "<C:calendar-query/>", "<C:calendar-multiget/>")
	mustNotContain(t, body, "404")

	expect(t, ts.do("PROPFIND", defCal+"none.ics", "", "Depth: 0"), http.StatusNotFound)
	expect(t, ts.do("PROPFIND", home+"none/", "", "Depth: 0"), http.StatusNotFound)
}

func TestConcurrencyLimit(t *testing.T) {
	ts := newTestServer(t, func(c *Config) { c.MaxConcurrentRequests = 1 })
	if !ts.srv.take(accA.Mailbox) {
		t.Fatal("the first request was refused")
	}
	w := ts.do("PROPFIND", "/dav/", "", "Depth: 0")
	expect(t, w, http.StatusTooManyRequests)
	expect(t, ts.do("PROPFIND", "/dav/", "", "Depth: 0", "user: b"), http.StatusMultiStatus)
	ts.srv.release(accA.Mailbox)
	expect(t, ts.do("PROPFIND", "/dav/", "", "Depth: 0"), http.StatusMultiStatus)
	if len(ts.srv.busy) != 0 {
		t.Fatalf("busy: %v", ts.srv.busy)
	}
}

func TestBodyLimit(t *testing.T) {
	ts := newTestServer(t, nil)
	huge := `<D:propfind xmlns:D="DAV:"><D:prop>` + strings.Repeat("<D:displayname/>", MaxXMLBytes/16) + `</D:prop></D:propfind>`
	expect(t, ts.do("PROPFIND", defCal, huge, "Depth: 0"), http.StatusRequestEntityTooLarge)
	r := httptest.NewRequest("PROPFIND", "http://dav.example.com"+defCal, strings.NewReader(huge))
	r.ContentLength = -1
	r.Header.Set("Depth", "0")
	r.SetBasicAuth("a", "pw")
	w := httptest.NewRecorder()
	ts.h.ServeHTTP(w, r)
	expect(t, w, http.StatusRequestEntityTooLarge)
}

func TestStorageRefusesLinks(t *testing.T) {
	ts := newTestServer(t, nil)
	expect(t, ts.do("PROPFIND", defCal, "", "Depth: 0"), http.StatusMultiStatus)
	// A link put in place of the account's directory is refused, never followed.
	dir := accountDir(t, ts, accB)
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(accountDir(t, ts, accA), dir); err != nil {
		t.Skip("no symbolic links here:", err)
	}
	expect(t, ts.do("PROPFIND", "/dav/calendars/"+accB.Mailbox.ID+"/calendar/", "", "Depth: 1", "user: b"), http.StatusInternalServerError)
}

func TestOpenStorageCleansTmp(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	root := t.TempDir()
	st, err := OpenStorage(root, log)
	if err != nil {
		t.Fatal(err)
	}
	leftover := filepath.Join(st.tmpDir(), newBlobID()+".tmp")
	gone := filepath.Join(st.tmpDir(), "gone-"+newBlobID())
	other := filepath.Join(st.tmpDir(), "keep")
	for _, f := range []string{leftover, other} {
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(gone, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenStorage(root, log); err != nil {
		t.Fatal(err)
	}
	for f, want := range map[string]bool{leftover: false, gone: false, other: true} {
		if _, err := os.Stat(f); (err == nil) != want {
			t.Errorf("%s: exists %v, want %v", filepath.Base(f), err == nil, want)
		}
	}
}
