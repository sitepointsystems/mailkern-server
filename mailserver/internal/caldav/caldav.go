// Package caldav is the CalDAV server core (RFC 4791 on WebDAV, RFC 4918), M7.3 of docs/MAILSERVER.md section 7
// (work item #458). It stands on the iCalendar parser of M7.1 (package ical) and the Go standard library only.
//
// What it serves, under /dav, for the account a login opened (and nothing of any other account: another
// account's URL is answered 404, as one that does not exist):
//
//	/.well-known/caldav                   a redirect to /dav/ (RFC 6764)
//	/dav/                                 the root: DAV:current-user-principal
//	/dav/principals/<mailbox id>/         the principal: CALDAV:calendar-home-set, calendar-user-address-set
//	/dav/calendars/<mailbox id>/          the calendar home: the account's calendars
//	/dav/calendars/<mailbox id>/<name>/   a calendar collection: MKCALENDAR, extended MKCOL, PROPPATCH, DELETE
//	/dav/calendars/<mailbox id>/<name>/<resource>   a calendar object resource: GET, HEAD, PUT, DELETE
//
// with OPTIONS, PROPFIND (depth 0 and 1), PROPPATCH (display name, description, colour, order, time zone) and
// the REPORTs calendar-query (comp-filter, prop-filter, param-filter, time-range, text-match with i;ascii-casemap
// and i;octet, is-not-defined) and calendar-multiget. A PUT is checked by the rules of section 4.1 and the
// preconditions of section 5.3.2.1: an iCalendar object that ical.Parse and ical.Validate accept, without METHOD,
// with one type of component (besides VTIMEZONE) the calendar supports, one UID, at most one master and distinct
// RECURRENCE-IDs, a UID no other resource of the calendar has, and within the sizes below. If-Match and
// If-None-Match are honoured on GET, PUT and DELETE.
//
// Limits: each is a setting with a hard ceiling (Config, Ceilings): the size of a resource, the calendars of an
// account, the objects of a calendar, the bytes of an account, the hrefs of one multiget and the requests at once
// per account; and constants for the XML of a request (xml.go). The calendars are kept on disk by ids only
// (storage.go).
//
// Recurrences and time zones (M7.4): a time range is tested on every instance of a recurring component
// (ical.Expand, timerange.go), with the TZIDs resolved through Go's zone database or the object's VTIMEZONE and
// floating times in the query's CALDAV:timezone or the calendar's CALDAV:calendar-timezone; CALDAV:expand and
// CALDAV:limit-recurrence-set shape the calendar data (expand.go).
//
// Scheduling (M7.5, RFC 6638; schedule.go, freebusy.go): every account has a scheduling inbox
// (/dav/calendars/<mailbox id>/inbox/) and outbox (.../outbox/); a stored change of an organizer's or attendee's
// event sends its invitations, updates, cancellations and replies, delivered inside the server into the inbox and
// straight into the calendar of a recipient of the same tenant; the outbox answers free-busy requests and a
// calendar the free-busy-query REPORT.
//
// mk-mail serves it (M7.5c, #657): its own listener behind the proxy, the logins of the mailbox file or the control
// plane (protocol "caldav", package davauth), the directory of the map of mailboxes, the Mailer over the submission
// path and ReceiveMail from the delivery.
//
// Not here yet: limit-freebusy-set (answered 501), partial calendar-data, sync-collection (RFC 6578), COPY and MOVE, dead
// properties and sharing. The calendars are in the tenant's backup since #1146 (internal/store, backupdav.go; the
// restore's check is CheckAccount, backupcheck.go).
//
// iMIP (M7.5b, RFC 6047; imip.go): with a Mailer, the scheduling messages for other servers and other tenants go
// by mail; ReceiveMail applies the invitations, cancellations and replies that come by mail to the recipient's
// calendar, with the checks of trust described there.
package caldav

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/sitepointsystems/mailkern-server/mailserver/ical"
	"github.com/sitepointsystems/mailkern-server/mailserver/internal/store"
)

// Account is the mailbox a login opened.
type Account struct {
	Address string
	// Aliases are the mailbox's other addresses. An invitation sent to one is the account's: its answer is read and
	// set on that attendee, and its reply to the organizer goes from that address, as Exchange does.
	Aliases []string
	Mailbox store.Mailbox
}

// Authenticator checks a request's credentials. When they do not open an account it answers the request itself
// (401, 403, 429 or 503) and returns false. The daemon adapts the mailbox file or the control plane to it; that
// is the slice that wires the server in.
type Authenticator interface {
	Authenticate(w http.ResponseWriter, r *http.Request) (Account, bool)
}

// Config holds the server's settings. Validate refuses a value of zero, a negative value or one above its ceiling.
type Config struct {
	// InsecureHTTP lets requests come without TLS. Only tests set it. Otherwise a request must come over TLS, or
	// from the proxy with "X-Forwarded-Proto: https".
	InsecureHTTP bool

	MaxResourceSize       int   // bytes of one calendar object resource (CALDAV:max-resource-size)
	MaxCalendars          int   // calendars of one account
	MaxObjects            int   // objects of one calendar
	MaxAccountBytes       int64 // bytes of every object of one account
	MaxMultigetHrefs      int   // hrefs of one calendar-multiget
	MaxConcurrentRequests int   // requests at once per account
	MaxAttendees          int   // attendees of one scheduling object, and recipients of one free-busy request
	MaxInboxItems         int   // scheduling messages one inbox keeps
}

// DefaultConfig returns the M7.3 values, and those of M7.5 for scheduling.
func DefaultConfig() Config {
	return Config{
		MaxResourceSize:       1 << 20,
		MaxCalendars:          50,
		MaxObjects:            10_000,
		MaxAccountBytes:       256 << 20,
		MaxMultigetHrefs:      1000,
		MaxConcurrentRequests: 4,
		MaxAttendees:          100,
		MaxInboxItems:         1000,
	}
}

// Ceilings are the hard upper limits of the settings.
var Ceilings = Config{
	MaxResourceSize:       ical.MaxBytes,
	MaxCalendars:          1000,
	MaxObjects:            100_000,
	MaxAccountBytes:       16 << 30,
	MaxMultigetHrefs:      10_000,
	MaxConcurrentRequests: 32,
	MaxAttendees:          1000,
	MaxInboxItems:         10_000,
}

// Validate checks every setting against its ceiling.
func (c Config) Validate() error {
	ints := []struct {
		name       string
		value, max int64
	}{
		{"MaxResourceSize", int64(c.MaxResourceSize), int64(Ceilings.MaxResourceSize)},
		{"MaxCalendars", int64(c.MaxCalendars), int64(Ceilings.MaxCalendars)},
		{"MaxObjects", int64(c.MaxObjects), int64(Ceilings.MaxObjects)},
		{"MaxAccountBytes", c.MaxAccountBytes, Ceilings.MaxAccountBytes},
		{"MaxMultigetHrefs", int64(c.MaxMultigetHrefs), int64(Ceilings.MaxMultigetHrefs)},
		{"MaxConcurrentRequests", int64(c.MaxConcurrentRequests), int64(Ceilings.MaxConcurrentRequests)},
		{"MaxAttendees", int64(c.MaxAttendees), int64(Ceilings.MaxAttendees)},
		{"MaxInboxItems", int64(c.MaxInboxItems), int64(Ceilings.MaxInboxItems)},
	}
	for _, s := range ints {
		if s.value < 1 || s.value > s.max {
			return fmt.Errorf("caldav: %s is %d; it must be 1 to %d", s.name, s.value, s.max)
		}
	}
	return nil
}

// Server is the CalDAV server.
type Server struct {
	cfg  Config
	auth Authenticator
	dir  Directory
	// mailer takes the scheduling messages for other servers and tenants (iMIP, M7.5b); nil sends none.
	mailer Mailer
	// abHome gives a mailbox's CardDAV address book home (M7.6), for the principal's
	// CARDDAV:addressbook-home-set; nil when CardDAV is not served.
	abHome func(mailboxID string) string
	st     *Storage
	log    *slog.Logger
	now    func() time.Time

	busyMu sync.Mutex
	busy   map[store.Mailbox]int

	// The todos (todos.go, todowrite.go): what their files say, and one change of a mailbox's todos at a time.
	todoCache todoCache
	todoLock  keyedMutex
	todoSync  keyedMutex // one look at a mailbox's todos for their state at a time (todostate.go)
}

// New returns a server, or an error when the config is not valid. dir finds the recipients of scheduling
// messages; nil delivers none inside the server.
func New(cfg Config, auth Authenticator, dir Directory, st *Storage, log *slog.Logger) (*Server, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if auth == nil || st == nil || log == nil {
		return nil, errors.New("caldav: an authenticator, the storage and a log are required")
	}
	return &Server{cfg: cfg, auth: auth, dir: dir, st: st, log: log, now: time.Now, busy: map[store.Mailbox]int{}}, nil
}

// SetAddressBookHome makes the principal give CARDDAV:addressbook-home-set (RFC 6352 section 7.1.1), home of a
// mailbox id, so a contacts client finds its address books through the same principal (carddav.HomeHref). Call it
// before the server takes requests.
func (s *Server) SetAddressBookHome(home func(mailboxID string) string) { s.abHome = home }

// Prefix is the path the server is served under.
const Prefix = "/dav"

const allowCollection = "OPTIONS, PROPFIND, PROPPATCH, REPORT, MKCALENDAR, MKCOL, DELETE"
const allowObject = "OPTIONS, GET, HEAD, PUT, DELETE, PROPFIND, PROPPATCH, REPORT"
const allowOther = "OPTIONS, PROPFIND, PROPPATCH, REPORT"
const allowInbox = "OPTIONS, PROPFIND, PROPPATCH, REPORT"
const allowInboxItem = "OPTIONS, GET, HEAD, DELETE, PROPFIND, PROPPATCH, REPORT"
const allowOutbox = "OPTIONS, PROPFIND, PROPPATCH, POST"

// davHeader is the DAV header of OPTIONS: WebDAV classes 1 and 3, CalDAV and scheduling (RFC 6638 section 2).
const davHeader = "1, 3, calendar-access, calendar-auto-schedule"

// Handler is the CalDAV HTTP handler: /.well-known/caldav and everything under /dav.
func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		p := r.URL.EscapedPath()
		if p == "/.well-known/caldav" || p == "/.well-known/caldav/" {
			w.Header().Set("Location", Prefix+"/")
			w.WriteHeader(http.StatusMovedPermanently)
			return
		}
		if p != Prefix && !strings.HasPrefix(p, Prefix+"/") {
			http.Error(w, "Not found.", http.StatusNotFound)
			return
		}
		if !s.secure(r) {
			http.Error(w, "CalDAV is served over https only.", http.StatusForbidden)
			return
		}
		acc, ok := s.auth.Authenticate(w, r)
		if !ok {
			return
		}
		if !acc.Mailbox.Valid() {
			s.log.Error("caldav: the authenticator gave an account without valid store ids")
			http.Error(w, "The account cannot be opened.", http.StatusInternalServerError)
			return
		}
		if !s.take(acc.Mailbox) {
			w.Header().Set("Retry-After", "5")
			http.Error(w, "Too many requests at once for this account.", http.StatusTooManyRequests)
			return
		}
		defer s.release(acc.Mailbox)
		t, ok := parseTarget(p)
		if !ok || !t.belongsTo(acc) {
			http.Error(w, "Not found.", http.StatusNotFound)
			return
		}
		s.serve(w, r, acc, t)
	})
}

func (s *Server) secure(r *http.Request) bool {
	return r.TLS != nil || s.cfg.InsecureHTTP || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

func (s *Server) take(mb store.Mailbox) bool {
	s.busyMu.Lock()
	defer s.busyMu.Unlock()
	if s.busy[mb] >= s.cfg.MaxConcurrentRequests {
		return false
	}
	s.busy[mb]++
	return true
}

func (s *Server) release(mb store.Mailbox) {
	s.busyMu.Lock()
	defer s.busyMu.Unlock()
	if s.busy[mb] <= 1 {
		delete(s.busy, mb)
		return
	}
	s.busy[mb]--
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request, acc Account, t target) {
	inbox := t.cal == inboxName
	allow := allowOther
	switch {
	case t.kind == kindCalendar && inbox:
		allow = allowInbox
	case t.kind == kindObject && inbox:
		allow = allowInboxItem
	case t.kind == kindCalendar:
		allow = allowCollection
	case t.kind == kindObject:
		allow = allowObject
	case t.kind == kindOutbox:
		allow = allowOutbox
	}
	switch r.Method {
	case http.MethodOptions:
		w.Header().Set("DAV", davHeader)
		w.Header().Set("Allow", allow)
		w.WriteHeader(http.StatusOK)
		return
	case "PROPFIND":
		s.propfind(w, r, acc, t)
		return
	case "PROPPATCH":
		s.proppatch(w, r, acc, t)
		return
	case "REPORT":
		s.report(w, r, acc, t)
		return
	}
	switch {
	case t.kind == kindOutbox && r.Method == http.MethodPost:
		s.outboxPost(w, r, acc)
	case inbox && t.kind == kindObject && (r.Method == http.MethodGet || r.Method == http.MethodHead):
		s.get(w, r, acc, t)
	case inbox && t.kind == kindObject && r.Method == http.MethodDelete:
		s.deleteObject(w, r, acc, t)
	case inbox || t.kind == kindOutbox:
		// The scheduling collections are the server's: no PUT, no MKCALENDAR over them, no DELETE of them.
		w.Header().Set("Allow", allow)
		http.Error(w, "The method is not allowed here.", http.StatusMethodNotAllowed)
	case t.kind == kindCalendar && (r.Method == "MKCALENDAR" || r.Method == "MKCOL"):
		s.mkcalendar(w, r, acc, t)
	case t.kind == kindCalendar && r.Method == http.MethodDelete:
		s.deleteCalendar(w, r, acc, t)
	case t.kind == kindObject && (r.Method == http.MethodGet || r.Method == http.MethodHead):
		s.get(w, r, acc, t)
	case t.kind == kindObject && r.Method == http.MethodPut:
		s.put(w, r, acc, t)
	case t.kind == kindObject && r.Method == http.MethodDelete:
		s.deleteObject(w, r, acc, t)
	default:
		w.Header().Set("Allow", allow)
		http.Error(w, "The method is not allowed here.", http.StatusMethodNotAllowed)
	}
}

// The kinds of resource a path names.
type kind int

const (
	kindRoot kind = iota + 1
	kindPrincipal
	kindHome
	kindCalendar // a calendar, or the scheduling inbox (cal is inboxName)
	kindObject   // a calendar object, or a message in the scheduling inbox
	kindOutbox   // the scheduling outbox
)

// target is a parsed request path. Segments are decoded.
type target struct {
	kind    kind
	account string // the mailbox's store id
	cal     string
	obj     string
}

func (t target) belongsTo(acc Account) bool { return t.kind == kindRoot || t.account == acc.Mailbox.ID }

// parseTarget reads an escaped path under Prefix. A segment that is empty (but a final slash), not valid
// percent-encoding or UTF-8, "." or "..", or holds a control character, names nothing.
func parseTarget(p string) (target, bool) {
	rest, ok := strings.CutPrefix(p, Prefix)
	if !ok || len(p) > 2048 {
		return target{}, false
	}
	if rest == "" || rest == "/" {
		return target{kind: kindRoot}, true
	}
	if rest[0] != '/' {
		return target{}, false
	}
	rest = rest[1:]
	slash := strings.HasSuffix(rest, "/")
	rest = strings.TrimSuffix(rest, "/")
	raw := strings.Split(rest, "/")
	segs := make([]string, len(raw))
	for i, r := range raw {
		seg, err := url.PathUnescape(r)
		if err != nil || seg == "" || seg == "." || seg == ".." || !utf8.ValidString(seg) || strings.ContainsAny(seg, "/\\") || hasControl(seg) {
			return target{}, false
		}
		segs[i] = seg
	}
	switch {
	case len(segs) == 2 && segs[0] == "principals" && store.ValidStoreID(segs[1]):
		return target{kind: kindPrincipal, account: segs[1]}, true
	case len(segs) == 2 && segs[0] == "calendars" && store.ValidStoreID(segs[1]):
		return target{kind: kindHome, account: segs[1]}, true
	case len(segs) == 3 && segs[0] == "calendars" && store.ValidStoreID(segs[1]) && segs[2] == outboxName:
		return target{kind: kindOutbox, account: segs[1]}, true
	case len(segs) >= 3 && segs[0] == "calendars" && segs[2] == outboxName:
		return target{}, false // the outbox holds nothing
	case len(segs) == 3 && segs[0] == "calendars" && store.ValidStoreID(segs[1]) && checkCalendarName(segs[2]) == nil:
		return target{kind: kindCalendar, account: segs[1], cal: segs[2]}, true
	case len(segs) == 4 && !slash && segs[0] == "calendars" && store.ValidStoreID(segs[1]) && checkCalendarName(segs[2]) == nil && checkObjectName(segs[3]) == nil:
		return target{kind: kindObject, account: segs[1], cal: segs[2], obj: segs[3]}, true
	}
	return target{}, false
}

func hasControl(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f || r >= 0x80 && r < 0xa0 {
			return true
		}
	}
	return false
}

// checkCalendarName: a calendar's URL segment is 1 to 128 bytes of letters, digits and "._~@+=-", not starting
// with a dot (clients choose UUIDs or short names).
func checkCalendarName(name string) error {
	if name == "" || len(name) > 128 || name[0] == '.' {
		return errors.New("caldav: not a calendar name")
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || strings.IndexByte("._~@+=-", c) >= 0) {
			return errors.New("caldav: not a calendar name")
		}
	}
	return nil
}

// checkObjectName: a resource's name is 1 to 255 bytes of UTF-8 without control characters or a slash, and
// not "." or "..". Clients often make it from the UID, so it is liberal; it never reaches the file system.
func checkObjectName(name string) error {
	if name == "" || len(name) > 255 || name == "." || name == ".." || !utf8.ValidString(name) || hasControl(name) || strings.ContainsAny(name, "/\\") {
		return errors.New("caldav: not a resource name")
	}
	return nil
}

// The hrefs of the resources.
func rootHref() string                 { return Prefix + "/" }
func principalHref(acc Account) string { return Prefix + "/principals/" + acc.Mailbox.ID + "/" }
func homeHref(acc Account) string      { return Prefix + "/calendars/" + acc.Mailbox.ID + "/" }
func calendarHref(acc Account, cal string) string {
	return homeHref(acc) + url.PathEscape(cal) + "/"
}
func objectHref(acc Account, cal, obj string) string {
	return calendarHref(acc, cal) + url.PathEscape(obj)
}

// davError answers status with a DAV:error body naming the precondition that failed (RFC 4918 section 16).
// inner, when not empty, is written inside the precondition element (an href for no-uid-conflict).
func davError(w http.ResponseWriter, status int, cond xml.Name, inner string) {
	x := newXMLWriter()
	x.open(dav("error"), true)
	if inner == "" {
		x.empty(cond)
	} else {
		x.open(cond, false)
		x.text(dav("href"), inner)
		x.close(cond)
	}
	x.close(dav("error"))
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(x.b.Bytes())
}

// internalError logs err and answers 500 without saying why.
func (s *Server) internalError(w http.ResponseWriter, acc Account, what string, err error) {
	s.log.Error("caldav: "+what, "tenant", acc.Mailbox.Tenant, "mailbox", acc.Mailbox.ID, "err", err)
	http.Error(w, "The calendar store failed.", http.StatusInternalServerError)
}

// readBody reads at most max bytes of the request body. ok is false when it is longer (413 has been answered).
func readBody(w http.ResponseWriter, r *http.Request, max int64) ([]byte, bool) {
	if r.ContentLength > max {
		http.Error(w, "The request body is too large.", http.StatusRequestEntityTooLarge)
		return nil, false
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, max))
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			http.Error(w, "The request body is too large.", http.StatusRequestEntityTooLarge)
		} else {
			http.Error(w, "The request body could not be read.", http.StatusBadRequest)
		}
		return nil, false
	}
	return data, true
}

// readXML reads an XML request body; an empty body gives nil. ok is false when it has been answered.
func readXML(w http.ResponseWriter, r *http.Request) (*node, bool) {
	data, ok := readBody(w, r, MaxXMLBytes)
	if !ok {
		return nil, false
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return nil, true
	}
	n, err := parseXML(data)
	if err != nil {
		http.Error(w, "The request body is not XML we read.", http.StatusBadRequest)
		return nil, false
	}
	return n, true
}
